R = "/legion/scratch/tmp/i10462/"
EDIT = {"wip/as-of-our-reads/" + p.split("/")[-1]: (lambda text: lambda t: text)(open(R + p).read())
        for p in ("body/as-of-our-reads.md", "f/asof/solve1.py", "f/asof/e9.py", "f/asof/e10.py", "f/asof/ctlA.py", "f/asof/ctlB.py", "f/asof/ctlC.py",
                  "f/asof/take.sh", "f/asof/own.py", "f/asof/text.py", "f/asof/runsjson.py", "f/asof/text.src.md", "f/asof/head.txt", "f/asof/wip.py")}
