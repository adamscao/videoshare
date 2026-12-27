#!/usr/bin/env python3
"""把体积过大的 HLS 视频用 CPU H.264 重新压小（分辨率不变），可随时中断、继续。

  tools/recompress.py start     在后台开始 / 继续
  tools/recompress.py stop      中断（已完成的分块会保留）
  tools/recompress.py status    查看进度
  tools/recompress.py rollback <slug>   线上恢复旧版

在本机编码，再传到服务器同一目录：新切片叫 r1_*.ts，旧切片不动，
旧播放列表另存为 playlist.old.m3u8。本脚本从不删除服务器上的旧切片。
"""
import concurrent.futures as cf, json, os, pathlib, re, shutil, subprocess, sys, threading, time

HOST = "vshare"
REMOTE = "/home/adams/videoshare/data/videos/hls"
WORK = pathlib.Path.home() / ".cache/videoshare-recompress"
UNIT = "vshare-recompress"
MIN_BYTES = 4_000_000_000
MAX_RATIO = 0.5          # 新体积必须低于旧体积的这个比例
CHUNK = 18               # 每块的源切片数，约 3 分钟
WORKERS, THREADS = 4, 4
FIRST = "ZCFCVrFpGA"
X264 = ["-c:v", "libx264", "-preset", "slow", "-crf", "26", "-profile:v", "high", "-level", "4.1",
        "-refs", "4", "-pix_fmt", "yuv420p", "-g", "300", "-threads", str(THREADS),
        "-force_key_frames", "expr:if(isnan(prev_forced_t),1,gte(t,prev_forced_t+10))"]
STATE = WORK / "state.json"
SLUG = re.compile(r"^[A-Za-z0-9_-]+$")


def run(cmd, **kw):
    r = subprocess.run(cmd, stdin=kw.pop("stdin", subprocess.DEVNULL), capture_output=True, **kw)
    if r.returncode:
        raise RuntimeError(f"{cmd[0]} 退出码 {r.returncode}: {r.stderr.decode(errors='replace')[-600:]}")
    return r.stdout.decode()


def ssh(script):
    return run(["ssh", "-o", "BatchMode=yes", "-o", "ConnectTimeout=15", HOST, script])


def load():
    return json.loads(STATE.read_text()) if STATE.exists() else {}


def save(st):
    tmp = STATE.with_suffix(".tmp")
    tmp.write_text(json.dumps(st, indent=1, ensure_ascii=False))
    tmp.replace(STATE)


def log(*a):
    print(time.strftime("%m-%d %H:%M:%S"), *a, flush=True)


def packets(f, sel, cwd=None):
    out = run(["ffprobe", "-v", "error", "-select_streams", sel, "-show_entries", "packet=size", "-of", "csv=p=0", f], cwd=cwd)
    v = [int(x.strip(",")) for x in out.split() if x.strip(",").isdigit()]
    return len(v), sum(v)


def playlist_segments(d):
    return [l.strip() for l in (d / "playlist.m3u8").read_text().splitlines() if l.strip() and not l.startswith("#")]


def fetch(slug, names, dst):
    """下载缺少或大小不符的文件。"""
    dst.mkdir(parents=True, exist_ok=True)
    sizes = dict(reversed(l.split(" ", 1)) for l in ssh(f"cd {REMOTE}/{slug} && find . -maxdepth 1 -type f -printf '%s %f\\n'").splitlines())
    need = [n for n in names if not (dst / n).exists() or (dst / n).stat().st_size != int(sizes[n])]
    if need:
        p = subprocess.Popen(["ssh", "-o", "BatchMode=yes", HOST, f"cd {REMOTE}/{slug} && tar cf - -T -"], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
        t = subprocess.Popen(["tar", "xf", "-", "-C", str(dst)], stdin=p.stdout)
        p.stdout.close(); p.stdin.write("\n".join(need).encode()); p.stdin.close()
        if t.wait() or p.wait():
            raise RuntimeError("下载失败")
    for n in names:
        if (dst / n).stat().st_size != int(sizes[n]):
            raise RuntimeError(f"下载不完整: {n}")


def encode(src, names, out):
    """编码连续的几个源切片；保留绝对时间戳，完成后才改成正式文件名。"""
    if out.exists():
        return
    joined, tmp = out.with_suffix(".in"), out.with_suffix(".part")
    with open(joined, "wb") as w:
        for n in names:
            with open(src / n, "rb") as r:
                shutil.copyfileobj(r, w)
    run(["ffmpeg", "-v", "error", "-y", "-copyts", "-threads", "2", "-i", str(joined), "-map", "0:v:0", "-fps_mode", "passthrough",
         *X264, "-muxdelay", "0", "-muxpreload", "0", "-f", "mpegts", str(tmp)])
    a, b = packets(str(joined), "v:0")[0], packets(str(tmp), "v:0")[0]
    joined.unlink()
    if a != b or not a:
        tmp.unlink()
        raise RuntimeError(f"{out.name}: 帧数不符 {a} -> {b}")
    tmp.replace(out)


def audio_args(f):
    n, size = packets(f, "a:0")
    if not n:
        return ["-an"], 0
    rate = int(run(["ffprobe", "-v", "error", "-select_streams", "a:0", "-show_entries", "stream=sample_rate", "-of", "csv=p=0", f]).split()[0].strip(","))
    bps = size * 8 / (n * 1024 / rate)
    return (["-c:a", "copy"], bps) if bps < 150_000 else (["-c:a", "aac", "-b:a", "128k"], 128_000)


def probe(slug, old):
    """均匀抽 6 段试编码，估算新旧体积比。"""
    d = WORK / "probe" / slug
    fetch(slug, ["playlist.m3u8"], d)
    segs = playlist_segments(d)
    pick = [segs[int(len(segs) * (i + .5) / 6)] for i in range(6)]
    fetch(slug, pick, d)
    with cf.ThreadPoolExecutor(WORKERS) as ex:
        list(ex.map(lambda n: encode(d, [n], d / f"p_{n}"), pick))
    ov = sum(packets(str(d / n), "v:0")[1] for n in pick)
    oa = sum(packets(str(d / n), "a:0")[1] for n in pick)
    nv = sum(packets(str(d / f"p_{n}"), "v:0")[1] for n in pick)
    na = oa if audio_args(str(d / pick[0]))[0][-1] == "copy" else oa * 128_000 / audio_bps(d / pick[0])
    shutil.rmtree(d)
    return (nv + na) / (ov + oa)


def audio_bps(f):
    n, size = packets(str(f), "a:0")
    rate = int(run(["ffprobe", "-v", "error", "-select_streams", "a:0", "-show_entries", "stream=sample_rate", "-of", "csv=p=0", str(f)]).split()[0].strip(","))
    return size * 8 / (n * 1024 / rate)


def build(src, work, progress=lambda i, n: None):
    """源目录 -> work/hls 下的新 HLS，返回新切片总字节数。"""
    segs = playlist_segments(src)
    groups = [segs[i:i + CHUNK] for i in range(0, len(segs), CHUNK)]
    chunks = work / "chunks"; chunks.mkdir(parents=True, exist_ok=True)
    outs = [chunks / f"c{i:04d}.ts" for i in range(len(groups))]
    lock, done = threading.Lock(), [sum(o.exists() for o in outs)]
    progress(done[0], len(outs))

    def one(i):
        if outs[i].exists():
            return
        encode(src, groups[i], outs[i])
        with lock:
            done[0] += 1; progress(done[0], len(outs))
    ex = cf.ThreadPoolExecutor(WORKERS)
    try:
        for f in cf.as_completed([ex.submit(one, i) for i in range(len(outs))]):
            f.result()
    finally:
        ex.shutdown(wait=True, cancel_futures=True)

    hls = work / "hls"
    shutil.rmtree(hls, ignore_errors=True); hls.mkdir()
    # 绝对时间戳前后连续，按字节拼接即可；音频取自同一时间轴的源切片
    run(["ffmpeg", "-v", "error", "-copyts", "-i", "concat:" + "|".join(str(o.relative_to(work)) for o in outs),
         "-i", "concat:" + "|".join(os.path.relpath(src / s, work) for s in segs),
         "-map", "0:v:0", "-map", "1:a:0?", "-c:v", "copy", *audio_args(str(src / segs[len(segs) // 2]))[0],
         "-hls_time", "10", "-hls_list_size", "0", "-hls_segment_filename", "hls/r1_%05d.ts", "-f", "hls", "hls/playlist.m3u8"], cwd=work)
    # 总帧数和总时长都要与源一致
    want = sum(packets(str(o), "v:0")[0] for o in outs)
    new = playlist_segments(hls)
    got = packets("concat:" + "|".join(new), "v:0", cwd=hls)[0]
    dur = lambda d: sum(map(float, re.findall(r"#EXTINF:([\d.]+)", (d / "playlist.m3u8").read_text())))
    if got != want or abs(dur(src) - dur(hls)) > 1:
        raise RuntimeError(f"成品校验不符: 帧 {want}->{got}, 时长 {dur(src):.1f}->{dur(hls):.1f}")
    return sum((hls / n).stat().st_size for n in new)


def publish(slug, hls):
    """上传新切片并核对大小，最后原子切换播放列表。"""
    names = playlist_segments(hls)
    have = dict(reversed(l.split(" ", 1)) for l in ssh(f"cd {REMOTE}/{slug} && find . -maxdepth 1 -name 'r1_*.ts' -printf '%s %f\\n'").splitlines())
    todo = [n for n in names if have.get(n) != str((hls / n).stat().st_size)]
    t = subprocess.Popen(["tar", "cf", "-", "-C", str(hls), *todo, "playlist.m3u8", "--transform", "s/^playlist.m3u8$/playlist.new.m3u8/"], stdout=subprocess.PIPE)
    run(["ssh", "-o", "BatchMode=yes", HOST, f"tar xf - -C {REMOTE}/{slug}"], stdin=t.stdout)
    if t.wait():
        raise RuntimeError("上传失败")
    have = dict(reversed(l.split(" ", 1)) for l in ssh(f"cd {REMOTE}/{slug} && find . -maxdepth 1 -name 'r1_*.ts' -printf '%s %f\\n'").splitlines())
    if any(have.get(n) != str((hls / n).stat().st_size) for n in names):
        raise RuntimeError("上传后大小不符")
    ssh(f"cd {REMOTE}/{slug} && {{ [ -e playlist.old.m3u8 ] || cp -p playlist.m3u8 playlist.old.m3u8; }} && mv playlist.new.m3u8 playlist.m3u8")


def worker():
    WORK.mkdir(parents=True, exist_ok=True)
    st = load()
    if not st:
        for l in ssh(f"find {REMOTE} -name 'segment_*.ts' -printf '%s %h\\n' | awk '{{s[$2]+=$1}}END{{for(k in s)printf \"%.0f %s\\n\",s[k],k}}'").splitlines():
            size, slug = int(l.split()[0]), l.split()[1].rsplit("/", 1)[1]
            if size >= MIN_BYTES and SLUG.match(slug):
                st[slug] = {"old": size, "status": "new"}
        save(st)
        log(f"4G 以上共 {len(st)} 部")
    for v in st.values():      # 每次 start 都重试之前失败的
        if v["status"] == "failed":
            v["status"] = "todo"; v.pop("error", None)
    for slug, v in st.items():
        if v["status"] == "new":
            v["ratio"] = round(probe(slug, v["old"]), 3)
            v["status"] = "todo" if v["ratio"] < MAX_RATIO else "skip"
            save(st)
            log(f"预估 {slug}: {v['old']/1e9:.1f}G -> {v['old']*v['ratio']/1e9:.1f}G ({v['ratio']:.0%}) {'处理' if v['status']=='todo' else '跳过'}")
    order = sorted((s for s in st if st[s]["status"] == "todo"), key=lambda s: (s != FIRST, -st[s]["old"] * (1 - st[s]["ratio"])))
    for slug in order:
        v, w = st[slug], WORK / slug
        try:
            log(f"开始 {slug} ({v['old']/1e9:.1f}G)")
            src = w / "src"
            fetch(slug, ["playlist.m3u8"], src)
            fetch(slug, playlist_segments(src), src)

            def prog(i, n):
                v["chunks"] = [i, n]; save(st)
            size = build(src, w, prog)
            v["new"] = size
            if size >= v["old"] * MAX_RATIO:
                v["status"] = "skip"
                log(f"{slug} 实际只能压到 {size/v['old']:.0%}，保留旧版")
            else:
                publish(slug, w / "hls")
                v["status"] = "done"
                log(f"完成 {slug}: {v['old']/1e9:.1f}G -> {size/1e9:.1f}G")
            save(st)
            shutil.rmtree(w)
        except Exception as e:
            v["error"] = str(e)[-600:]; save(st)
            log(f"出错 {slug}: {e}")
            try:
                ssh("true")
            except Exception:
                sys.exit("连不上服务器，先停下；稍后 start 可继续")
            v["status"] = "failed"; save(st)
    log("全部处理完")


def status():
    st = load()
    act = subprocess.run(["systemctl", "--user", "is-active", UNIT], capture_output=True, text=True).stdout.strip()
    print("运行状态:", "运行中" if act == "active" else "未运行")
    names = {"new": "待估算", "todo": "待处理", "done": "已完成", "skip": "跳过(省不到一半)", "failed": "失败"}
    for s, v in sorted(st.items(), key=lambda x: list(names).index(x[1]["status"])):
        size = f"{v['old']/1e9:5.1f}G" + (f" -> {v['new']/1e9:.1f}G" if "new" in v else f" -> 约{v['old']*v['ratio']/1e9:.1f}G" if "ratio" in v else "")
        c = v.get("chunks"); extra = f" 进度 {c[0]}/{c[1]}" if c and v["status"] == "todo" else ""
        print(f"  {s}  {size}  {names[v['status']]}{extra} {v.get('error', '') if v['status'] == 'failed' else ''}")
    d = [v for v in st.values() if v["status"] == "done"]
    print(f"已完成 {len(d)}/{sum(v['status'] in ('todo','done','failed') for v in st.values())} 部，删掉旧版后可省 {sum(v['old']-v['new'] for v in d)/1e9:.0f}G")


def main():
    cmd = sys.argv[1] if len(sys.argv) > 1 else "status"
    if cmd == "start":
        WORK.mkdir(parents=True, exist_ok=True)
        subprocess.run(["systemctl", "--user", "reset-failed", UNIT], capture_output=True)
        subprocess.run(["systemd-run", "--user", f"--unit={UNIT}", "--collect", "-p", "Nice=19", "-p", "CPUWeight=idle", "-p", "TimeoutStopSec=5",
                        "-p", "LimitNOFILE=65536",   # 拼接时会同时打开全部切片
                        "-p", f"StandardOutput=append:{WORK}/log.txt", "-p", f"StandardError=append:{WORK}/log.txt",
                        f"--setenv=PATH={os.environ['PATH']}", f"--setenv=SSH_AUTH_SOCK={os.environ.get('SSH_AUTH_SOCK', '')}",
                        sys.executable, os.path.abspath(__file__), "worker"], check=True)
    elif cmd == "stop":
        subprocess.run(["systemctl", "--user", "stop", UNIT], check=True); print("已中断，start 可继续")
    elif cmd == "rollback" and len(sys.argv) == 3 and SLUG.match(sys.argv[2]):
        ssh(f"cd {REMOTE}/{sys.argv[2]} && cp -p playlist.old.m3u8 playlist.tmp && mv playlist.tmp playlist.m3u8"); print("已恢复旧版")
    elif cmd == "worker":
        worker()
    elif cmd == "status":
        status()
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main()
