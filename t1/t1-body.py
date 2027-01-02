from pathlib import Path
body_path = Path("/legion/scratch/tmp/i10495/bodies/t1.md")
old_body = body_path.read_text()
marker = "## Contract change census"
assert marker in old_body
owned_suffix = old_body[old_body.index(marker):]
import re, subprocess, sys
lists = subprocess.run([sys.executable, "-I", "runs/t1-lists.py", "runs/t1-take.txt"], capture_output=True, text=True, check=True).stdout
part = {}
for line in [l for l in lists.split("\n") if not l.startswith("NOT TAKEN")]:
    m = re.match(r"(COMMENT ONLY|SEEDS|ASSERTS|MIXED|NEW) ?(.*)", line)
    if m: key = m.group(1); part[key] = [m.group(2)] if m.group(2) else []
    elif line: part[key].append(line)
take = [l for l in open("runs/t1-take.txt").read().split("\n") if l]
stays = [l for l in open("runs/t1-stays.txt").read().split("\n") if l and l.split("\t")[0] not in take]
proof = open("runs/t1-proof.md").read().strip()
new = part.get("NEW", [])
body = f"""**Outcome:** {len(take)} test files of Dispatch write a post of an older build as the comment that release 1 makes of it, no longer as a row of the message tables. Nothing that ships changes.

**Why:** dispatch://INFRA-10495 takes the message tables away in #22191. That pull request is large and conflicts with `main` several times an hour. These files already pass without its product code, so they can merge first, and #22191 gets that much smaller.

**Change:** Each file is as #22191 has it, or will have it once it repairs the same line of `textversions/reread_bench_test.go`, where a benchmark still ran `analyze messages`. One `BUILD.bazel` file changes too, by the line that Gazelle writes for the new test. Paths without `packages/` are under `packages/envoy/internal/dispatch/`. No file is renamed.

- **Only the seed or a name changes ({int(part['SEEDS'][0]) + part['COMMENT ONLY'][0].count('`') // 2} files).** The test asserts what it asserted. Where it wrote a message with SQL, it now writes the comment with `moved` set, its mention and its delivery. Those are the rows that the trigger of release 1 writes for such a message. In {part['COMMENT ONLY'][0]} only a comment changes.
{chr(10).join(part['SEEDS'][1:])}
- **Assertions change ({part['ASSERTS'][0]} files):**
{chr(10).join(part['ASSERTS'][1:])}
- **Only the hunks that hold on release 1 ({part['MIXED'][0]} files).** #22191 keeps the other hunks of these files.
{chr(10).join(part['MIXED'][1:])}
{"- **New (" + str(len(new)) + " file" + ("s" if len(new) > 1 else "") + "):**" + chr(10) + chr(10).join(l.replace(": new: ", ": ") for l in new) if new else ""}

{len(stays)} changed test files stay in #22191. Some are red without its product code. Others would pass here, but would stop proving something that release 1 still does, such as its fill of the keys of the message tables, its search index of messages, or the trigger that writes a comment for each message.

{proof}
"""
body_path.write_text(body.rstrip() + "\n\n" + owned_suffix)
