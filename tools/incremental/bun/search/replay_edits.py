#!/usr/bin/env python3
"""replay_edits.py SEED STEPS WALK_LOG MAKER: replays the edits of a ts walk (the same rng, the same undo rule) with
plain `bun test` after each edit in place of the three runs, prints each step's description next to the one in
WALK_LOG, and prints the traceback of the step that raises."""
import os
import random
import re
import subprocess
import sys
import tempfile
import traceback

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import walk  # noqa: E402

seed, steps, log, maker = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3], sys.argv[4]
want = {}
for line in open(log):
    m = re.match(r"^step (\d+) (\[.*?)(?: \| kept| \| .*)", line)
    if m:
        want[int(m.group(1))] = m.group(2).split(" | ")[0]
tmp = tempfile.mkdtemp()
W = os.path.join(tmp, "ws", "project")
os.makedirs(os.path.dirname(W))
scene = walk.TsScene(maker, 100, False)
scene.make(W)
rng = random.Random(seed)
w = walk.Walker(W, rng)
weights = {k: 1.0 for k in scene.kinds}
weights.update({"change": 4.0, "mode": 1.5})


def plain():
    env = {"PATH": os.environ["PATH"]}
    env.update({k: v for k, v in w.env.items() if v is not None})
    subprocess.run(["bun", "test"], cwd=W, env=env, capture_output=True, timeout=300)


plain()
stack = []
for step in range(1, steps + 1):
    try:
        undo = stack and (len(stack) >= 5 or rng.random() < 0.3)
        if undo:
            edit = stack.pop()
            w.undo(edit)
            desc = f"[{edit.kind}] undo of step {edit.step}: {edit.what}"
        else:
            edit = None
            for _ in range(50):
                kind = rng.choices(scene.kinds, [weights[k] for k in scene.kinds])[0]
                edit = scene.edit(w, kind)
                if edit is not None:
                    break
            if edit is None:
                print(f"step {step}: no edit applies")
                break
            edit.step = step
            stack.append(edit)
            desc = f"[{kind}] {edit.what}"
    except Exception:
        print(f"step {step}: RAISES (the walk log has {want.get(step, 'no line')!r}); the stack: "
              f"{[(e.step, e.kind, e.what) for e in stack]}")
        traceback.print_exc()
        break
    same = "same" if want.get(step) == desc else f"DIFFERS from the log: {want.get(step)!r}"
    print(f"step {step} {desc[:150]} | {same}")
    # no run per step: the edits alone (out/ was written once, by the run before step 1)
print(f"workspace {W}")
