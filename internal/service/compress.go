package service

import (
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

const (
	// maxCompressRatio is the largest compressed/original size worth re-encoding for.
	maxCompressRatio = 0.5

	compressSamples      = 12
	compressSampleLength = 10.0 // seconds
)

// ConvertToHLSCompressed is ConvertToHLS for batch imports: a video that can
// lose more than half of its size at a similar quality is re-encoded, any
// other video is converted as usual. It returns whether it was re-encoded.
// onStage is told what is being done, since re-encoding takes hours.
func (s *HLSService) ConvertToHLSCompressed(inputPath, outputDir string, source *VideoInfo, onStage func(string)) (string, bool, error) {
	name := filepath.Base(inputPath)
	codecInfo, err := s.getDetailedCodecInfo(inputPath)
	if err != nil {
		return "", false, fmt.Errorf("failed to detect codec: %w", err)
	}

	onStage("评估压缩效果")
	ratio, err := s.estimateCompression(inputPath, codecInfo, source)
	if err != nil {
		log.Printf("compress: %s: estimate failed, converting as usual: %v", name, err)
	} else {
		log.Printf("compress: %s: estimated %.0f%% of the original size", name, ratio*100)
	}

	if err == nil && ratio < maxCompressRatio {
		onStage("压缩并切片")
		playlist, err := s.compressToHLS(inputPath, outputDir, codecInfo, source)
		if err == nil {
			return playlist, true, nil
		}
		log.Printf("compress: %s: converting as usual: %v", name, err)
		if err := os.RemoveAll(outputDir); err != nil {
			return "", false, err
		}
	}

	onStage("切片")
	playlist, err := s.ConvertToHLS(inputPath, outputDir)
	return playlist, false, err
}

// compressArgs keeps the resolution. The level is left to x264, as it depends
// on the resolution; refs 4 keeps 1080p within what every device can decode.
func compressArgs(info *VideoCodecInfo) []string {
	args := []string{
		"-c:v", "libx264", "-preset", "slow", "-crf", "26",
		"-profile:v", "high", "-refs", "4", "-pix_fmt", "yuv420p",
	}
	if info.FrameRate > 60 {
		args = append(args, "-r", "60")
	}
	if info.AudioCodec == "aac" {
		return append(args, "-c:a", "copy")
	}
	return append(args, "-c:a", "aac", "-b:a", "128k")
}

// runLowPriority runs ffmpeg so that playback and Jellyfin come first.
func (s *HLSService) runLowPriority(args ...string) error {
	args = append([]string{"-n", "19", s.config.FFmpeg.Path, "-v", "error", "-nostdin", "-y"}, args...)
	if output, err := exec.Command("nice", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg error: %w: %s", err, tail(string(output), 300))
	}
	return nil
}

// estimateCompression encodes samples spread over the video and returns the
// expected compressed/original size.
func (s *HLSService) estimateCompression(inputPath string, codecInfo *VideoCodecInfo, source *VideoInfo) (float64, error) {
	if source.Duration <= 0 || source.Size <= 0 {
		return 0, fmt.Errorf("unknown duration or size")
	}
	dir, err := os.MkdirTemp("", "videoshare-compress-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)

	samples, length := compressSamples, compressSampleLength
	if source.Duration <= float64(samples)*length {
		samples, length = 1, source.Duration
	}
	sample := filepath.Join(dir, "sample.ts")
	var bytes, seconds float64
	for i := 0; i < samples; i++ {
		start := source.Duration*(float64(i)+0.5)/float64(samples) - length/2
		args := []string{
			"-ss", strconv.FormatFloat(start, 'f', 3, 64), "-i", inputPath,
			"-t", strconv.FormatFloat(length, 'f', 3, 64), "-sn", "-dn",
		}
		args = append(args, compressArgs(codecInfo)...)
		if err := s.runLowPriority(append(args, "-f", "mpegts", sample)...); err != nil {
			return 0, err
		}
		info, err := s.GetVideoInfo(sample)
		if err != nil {
			return 0, err
		}
		if info.Duration < length/2 {
			return 0, fmt.Errorf("sample at %.0fs has only %.1fs", start, info.Duration)
		}
		bytes += float64(info.Size)
		seconds += info.Duration
	}
	return bytes / seconds * source.Duration / float64(source.Size), nil
}

// compressToHLS re-encodes the video, and fails if the result is incomplete or
// did not get as small as estimated.
func (s *HLSService) compressToHLS(inputPath, outputDir string, codecInfo *VideoCodecInfo, source *VideoInfo) (string, error) {
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create output dir: %w", err)
	}
	playlist := filepath.Join(outputDir, "playlist.m3u8")
	hlsTime := s.config.FFmpeg.HLSTime
	args := append([]string{"-i", inputPath}, compressArgs(codecInfo)...)
	args = append(args,
		"-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", hlsTime),
		"-hls_time", strconv.Itoa(hlsTime),
		"-hls_list_size", "0",
		"-hls_segment_filename", filepath.Join(outputDir, s.config.FFmpeg.HLSSegmentFilename),
		"-f", "hls", playlist,
	)
	if err := s.runLowPriority(args...); err != nil {
		return "", err
	}

	result, err := s.GetVideoInfo(playlist)
	if err != nil {
		return "", err
	}
	if math.Abs(result.Duration-source.Duration) > math.Max(2, source.Duration*0.005) {
		return "", fmt.Errorf("result lasts %.1fs, the original %.1fs", result.Duration, source.Duration)
	}
	size, err := dirSize(outputDir)
	if err != nil {
		return "", err
	}
	if ratio := float64(size) / float64(source.Size); ratio >= maxCompressRatio {
		return "", fmt.Errorf("result is %.0f%% of the original size", ratio*100)
	}
	return playlist, nil
}

func dirSize(dir string) (int64, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, err
	}
	var size int64
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			return 0, err
		}
		size += info.Size()
	}
	return size, nil
}
