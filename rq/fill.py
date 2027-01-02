import sys
d = "/legion/scratch/tmp/rq/"
head, main = sys.argv[1], sys.argv[2]
body = open(d + "body.md").read()
for key, name in (("PROVEN", "proven.md"), ("NOTPROVEN", "notproven.md"), ("CENSUS", "census.md"), ("VERIFICATION", "verification.md"), ("LARGER", "larger.md")):
    body = body.replace("@@" + key + "@@", open(d + name).read().strip())
body = body.replace("@@HEAD@@", head).replace("@@MAIN@@", main)
import re, os
for line in [*open(d + "slots.txt"), *open(d + "slots.pending")]:
    key, _, value = line.rstrip("\n").partition("=")
    if key: body = body.replace("@@" + key + "@@", value)
left = sorted(set(re.findall(r"@@[A-Z0-9]+@@", body))); assert not left, left
open(d + "body.out.md", "w").write(body)
