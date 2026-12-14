import subprocess, tempfile, os, sys
sys.path.insert(0, os.path.dirname(os.path.dirname(__file__)))
from sgai.captions import LocalAgreement
from sgai.video import breaks, classify, detect

def test_local_agreement():
    la = LocalAgreement()
    w = lambda s, e, t: (s, e, t)
    new, tent = la.update([w(0,300,"welcome"), w(300,600,"to"), w(600,900,"somethin")])
    assert new == [] and len(tent) == 3
    new, tent = la.update([w(0,300,"welcome"), w(300,600,"to"), w(600,900,"something"), w(900,1200,"good.")])
    assert [x[2] for x in new] == ["welcome", "to"]
    new, tent = la.update([w(600,900,"something"), w(900,1200,"good."), w(1300,1500,"Today")])
    assert [x[2] for x in la.committed] == ["welcome", "to", "something", "good."]
    line = la.pop_line()
    assert line["text"] == "welcome to something good." and line["startMs"] == 0

def test_markers_on_synthetic_video():
    d = tempfile.mkdtemp()
    parts = []
    # programme 20 s, then three 12 s "spots" separated by black+silence, then programme
    def seg(name, dur, color, tone):
        p = os.path.join(d, name)
        subprocess.run(["ffmpeg","-hide_banner","-loglevel","error","-y","-f","lavfi","-i",f"color=c={color}:s=320x180:r=25","-f","lavfi","-i",
                        (f"sine=frequency={tone}:sample_rate=48000" if tone else "anullsrc=r=48000:cl=stereo"),"-t",str(dur),
                        "-c:v","libx264","-preset","ultrafast","-pix_fmt","yuv420p","-c:a","aac","-ac","2","-ar","48000",p], check=True)
        parts.append(p)
    seg("a.mp4", 20, "blue", 440); seg("g1.mp4", 1, "black", 0)
    for i, c in enumerate(["red", "green", "yellow"]):
        seg(f"s{i}.mp4", 12, c, 600 + i*100); seg(f"g{i+2}.mp4", 1, "black", 0)
    seg("b.mp4", 20, "blue", 440)
    lst = os.path.join(d, "l.txt"); open(lst, "w").write("".join(f"file '{p}'\n" for p in parts))
    out = os.path.join(d, "all.mp4")
    subprocess.run(["ffmpeg","-hide_banner","-loglevel","error","-y","-f","concat","-safe","0","-i",lst,"-c","copy",out], check=True)
    black, silence, scenes = detect(out)
    bks = breaks(black, silence)
    assert len(bks) == 4, bks
    marks = classify(bks, programme_starts=[0.0])
    kinds = [m["kind"] for m in marks]
    assert "commercial" in kinds, marks
    com = [m for m in marks if m["kind"] == "commercial"][0]
    assert 19 <= com["start"] <= 22 and 58 <= com["end"] <= 61, com
    assert any(m["kind"] == "intro" for m in marks)
