(() => {
    'use strict';

    const HLS_JS = '/static/js/hls-1.7.5.light.min.js';
    const { slug, title, poster, cueMaxSize } = window.VIDEO;
    const source = `/hls/${slug}/playlist.m3u8`;
    const video = document.getElementById('video');
    const $ = id => document.getElementById(id);

    // Storage can be unavailable (private mode, some in-app browsers)
    const store = {
        get(key) { try { return localStorage.getItem('vshare:' + key); } catch { return null; } },
        set(key, value) { try { localStorage.setItem('vshare:' + key, value); } catch { /* ignore */ } },
        remove(key) { try { localStorage.removeItem('vshare:' + key); } catch { /* ignore */ } },
    };

    let toastTimer;
    function toast(text, action, onAction, ms = 5000) {
        $('toastText').textContent = text;
        $('toastAction').textContent = action || '';
        $('toastAction').onclick = () => { $('toast').hidden = true; onAction && onAction(); };
        $('toast').hidden = false;
        clearTimeout(toastTimer);
        if (ms) toastTimer = setTimeout(() => { $('toast').hidden = true; }, ms);
    }

    function formatTime(t) {
        const s = Math.floor(t), h = Math.floor(s / 3600);
        const mm = String(Math.floor(s / 60) % 60), ss = String(s % 60).padStart(2, '0');
        return h ? `${h}:${mm.padStart(2, '0')}:${ss}` : `${mm}:${ss}`;
    }

    // --- Playback -----------------------------------------------------------

    // Safari and every iOS browser play HLS natively, which also keeps AirPlay
    // and the system player working. Everything else uses hls.js.
    const ua = navigator.userAgent;
    const isApple = /iPhone|iPad|iPod/.test(ua) ||
        (/Macintosh/.test(ua) && /Safari\//.test(ua) && !/Chrome|Chromium|Edg|Firefox/.test(ua));

    function autoplay() {
        // Phones refuse to start with sound; the poster and play button stay up.
        const started = video.play();
        if (started) started.catch(() => {});
    }

    function playNative() {
        video.src = source;
        video.addEventListener('error', () => {
            toast('播放出错', '重试', () => { const t = video.currentTime; video.load(); video.currentTime = t; autoplay(); }, 0);
        });
        autoplay();
    }

    function playWithHlsJs() {
        const hls = new Hls({ backBufferLength: 60 });
        let recoveries = 0;
        hls.on(Hls.Events.MANIFEST_PARSED, autoplay);
        hls.on(Hls.Events.FRAG_BUFFERED, () => { recoveries = 0; });
        hls.on(Hls.Events.ERROR, (_, data) => {
            if (!data.fatal) return;
            if (data.type === Hls.ErrorTypes.MEDIA_ERROR && recoveries++ < 2) {
                hls.recoverMediaError();
                return;
            }
            const network = data.type === Hls.ErrorTypes.NETWORK_ERROR;
            toast(network ? '网络中断' : '播放出错', '重试', () => {
                const t = video.currentTime;
                hls.loadSource(source);
                hls.once(Hls.Events.MANIFEST_PARSED, () => { if (t) video.currentTime = t; });
            }, 0);
        });
        hls.loadSource(source);
        hls.attachMedia(video);
    }

    if (isApple) {
        playNative();
    } else {
        const script = document.createElement('script');
        script.src = HLS_JS;
        script.onload = () => {
            if (Hls.isSupported()) playWithHlsJs();
            else if (video.canPlayType('application/vnd.apple.mpegurl')) playNative();
            else toast('此浏览器不支持播放，请换 Chrome 或 Safari 打开', '', null, 0);
        };
        script.onerror = () => toast('播放器加载失败', '刷新', () => location.reload(), 0);
        document.head.append(script);
    }

    // --- Resume -------------------------------------------------------------

    const positionKey = 'pos:' + slug;
    const saved = parseFloat(store.get(positionKey));
    let restored = false;

    video.addEventListener('loadedmetadata', () => {
        if (restored) return;
        restored = true;
        if (saved > 10 && saved < video.duration - 10) {
            video.currentTime = saved;
            toast(`已从 ${formatTime(saved)} 继续`, '从头播放', () => { video.currentTime = 0; autoplay(); });
        }
    });

    let lastSaved = 0;
    function savePosition() {
        if (!restored || !video.duration) return;
        if (video.ended || video.currentTime > video.duration - 10) store.remove(positionKey);
        else if (video.currentTime > 10) store.set(positionKey, video.currentTime.toFixed(1));
    }
    video.addEventListener('timeupdate', () => {
        if (Math.abs(video.currentTime - lastSaved) < 5) return;
        lastSaved = video.currentTime;
        savePosition();
    });
    video.addEventListener('pause', savePosition);
    video.addEventListener('ended', savePosition);
    window.addEventListener('pagehide', savePosition);

    // --- Speed --------------------------------------------------------------

    const speed = $('speed');
    function setSpeed(value) {
        video.defaultPlaybackRate = value; // survives a source reload
        video.playbackRate = value;
    }
    const savedSpeed = store.get('speed');
    if (savedSpeed && [...speed.options].some(o => o.value === savedSpeed)) {
        speed.value = savedSpeed;
        setSpeed(+savedSpeed);
    }
    speed.addEventListener('change', () => { setSpeed(+speed.value); store.set('speed', speed.value); });
    // Follow changes made in the browser's own menu
    video.addEventListener('ratechange', () => {
        const value = String(video.playbackRate);
        if ([...speed.options].some(o => o.value === value)) speed.value = value;
    });

    // --- Subtitles ----------------------------------------------------------

    const mode = $('subtitleMode');
    if (mode) {
        const element = video.querySelector('track');
        const originals = new Map();
        const chineseOnly = text => {
            const match = text.match(/<v chinese>([\s\S]*?)<\/v>/);
            return match ? match[0] : text;
        };

        function applyMode() {
            const track = element.track;
            if (mode.value === 'off') { track.mode = 'disabled'; return; }
            // Hidden while editing: a line already on screen is not redrawn otherwise
            track.mode = 'hidden';
            requestAnimationFrame(() => { if (mode.value !== 'off') track.mode = 'showing'; });
            if (!track.cues) return;
            for (const cue of track.cues) {
                if (!originals.has(cue)) originals.set(cue, cue.text);
                const text = originals.get(cue);
                cue.text = mode.value === 'zh' ? chineseOnly(text) : text;
            }
        }
        let ready = false;
        function onLoaded() {
            if (ready || !element.track.cues) return;
            ready = true;
            // Single-language subtitles have nothing to switch between
            if (![...element.track.cues].some(cue => cue.text.includes('<v chinese>'))) {
                mode.querySelector('[value=zh]').remove();
                mode.querySelector('[value=both]').textContent = '显示字幕';
                if (!mode.value) mode.value = 'both';
            }
            applyMode();
        }
        element.addEventListener('load', onLoaded);

        const savedMode = store.get('subtitle');
        if (['both', 'zh', 'off'].includes(savedMode)) mode.value = savedMode;
        applyMode();
        if (element.readyState === 2) onLoaded(); // finished before this script ran
        mode.addEventListener('change', () => { store.set('subtitle', mode.value); applyMode(); });

        // A fixed size covers half the picture on a phone, so scale with the video.
        const style = document.head.appendChild(document.createElement('style'));
        const max = parseFloat(cueMaxSize) || 20;
        new ResizeObserver(() => {
            const width = Math.min(video.clientWidth, video.clientHeight * 16 / 9);
            const size = Math.max(12, Math.min(width * 0.036, Math.max(max, width * 0.022)));
            style.textContent = `video::cue { font-size: ${size.toFixed(1)}px; }`;
        }).observe(video);
    }

    // --- Share --------------------------------------------------------------

    $('share').addEventListener('click', async () => {
        const url = location.origin + location.pathname;
        if (navigator.share && matchMedia('(pointer: coarse)').matches) {
            try { await navigator.share({ title, url }); return; }
            catch (e) { if (e.name === 'AbortError') return; }
        }
        try {
            await navigator.clipboard.writeText(url);
            toast('链接已复制');
        } catch {
            prompt('复制链接：', url);
        }
    });

    // Title and picture on the lock screen
    if ('mediaSession' in navigator && window.MediaMetadata) {
        navigator.mediaSession.metadata = new MediaMetadata({
            title,
            artwork: poster ? [{ src: poster, type: 'image/jpeg' }] : [],
        });
        for (const [action, offset] of [['seekbackward', -10], ['seekforward', 10]]) {
            try {
                navigator.mediaSession.setActionHandler(action, () => {
                    video.currentTime = Math.max(0, Math.min(video.duration || 0, video.currentTime + offset));
                });
            } catch { /* unsupported action */ }
        }
    }
})();
