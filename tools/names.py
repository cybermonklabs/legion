import re, subprocess, sys
repo, commit = sys.argv[1:3]
listing = subprocess.run(["git","-C",repo,"ls-tree","-r",commit,"--",*sys.argv[3:]],capture_output=True,text=True,check=True).stdout.splitlines()
want = [(l.split()[2], l.split("\t",1)[1]) for l in listing if l.endswith((".go",".sql",".ts",".tsx",".md",".txt",".json",".yaml"))]
p = subprocess.Popen(["git","-C",repo,"cat-file","--batch"],stdin=subprocess.PIPE,stdout=subprocess.PIPE)
pat = re.compile(rb"merge_window_(?:verdicts|post_attempts)|\bj\.named\(\)|^(?:<<<<<<<|>>>>>>>) ")
n = 0
for blob, path in want:
    p.stdin.write(blob.encode()+b"\n"); p.stdin.flush()
    size = int(p.stdout.readline().split()[2])
    data = p.stdout.read(size+1)
    n += 1
    hits = [i for i, line in enumerate(data.split(b"\n"),1) if pat.search(line)]
    if hits: print(f"{path}: {len(hits)} lines, first {hits[0]}", flush=True)
print("files read:", n, "of", len(want))
