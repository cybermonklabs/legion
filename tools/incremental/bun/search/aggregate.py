#!/usr/bin/env python3
"""aggregate.py RUN_DIR...: the counts of several walks of walk.py together, from their summary.json and steps.jsonl."""

import json
import os
import sys


def main():
    dirs = sys.argv[1:]
    tot = {"steps": 0, "wrong_keeps": 0, "unjudged": 0, "changed_answer": 0, "changed_nothing": 0, "undo": 0,
           "left_out": 0, "disagree_after_run": 0, "oracle_vs_nothing": 0, "oracle_problems": 0, "unknown_mode_steps": 0}
    classes, kinds, edits, keeps, nokeep, signal, ran_reasons = {}, {}, {}, {"kept": 0, "ran": 0, "steps_with_no_keep": 0}, {}, {}, {}
    uids, rights, opts = set(), set(), set()
    for d in dirs:
        s = json.load(open(os.path.join(d, "summary.json")))
        uids.add(s["uid"])
        rights.add(s["rights"])
        opts.add((s["engine_opts"], " ".join(s["give"])))
        for k in tot:
            tot[k] += s.get(k, 0)
        for k, v in s["wrong_by_class"].items():
            classes[k] = classes.get(k, 0) + v
        for k in ("kept", "ran", "steps_with_no_keep"):
            keeps[k] += s["keeps"][k]
        for k, v in s["keeps"]["no_keep_steps_by_reason"].items():
            nokeep[k] = nokeep.get(k, 0) + v
        for k, v in s["by_kind"].items():
            a = kinds.setdefault(k, {})
            for f, n in v.items():
                a[f] = a.get(f, 0) + n
        for k, v in s["by_edit"].items():
            a = edits.setdefault(k, {})
            for f, n in v.items():
                a[f] = a.get(f, 0) + n
        for k, v in s["signal_by_unit"].items():
            signal[k] = signal.get(k, 0) + v
        for k, v in s["ran_reasons"].items():
            ran_reasons[k] = ran_reasons.get(k, 0) + v
    print(f"walks: {len(dirs)}; uid of the walks {sorted(uids)}; rights {sorted(rights)}; options {sorted(opts)}")
    print("totals " + json.dumps(tot))
    print("wrong keeps by class " + json.dumps(classes))
    print(f"keeps: {keeps['kept']} units kept, {keeps['ran']} ran; {keeps['steps_with_no_keep']} of {tot['steps']} steps kept nothing")
    print("steps that kept nothing, by the main reason " + json.dumps(dict(sorted(nokeep.items(), key=lambda kv: -kv[1]))))
    print("why units ran " + json.dumps(ran_reasons))
    print(f"runs for a signal: {sum(signal.values())} over {len(signal)} units: " + json.dumps(dict(sorted(signal.items(), key=lambda kv: -kv[1]))))
    print("kind | steps | undo | changed an answer | kept | ran | steps that kept nothing | wrong keeps")
    for k, v in kinds.items():
        print(f"{k} | {v['steps']} | {v['undo']} | {v['changed']} | {v['kept']} | {v['ran']} | {v['no_keep_steps']} | {v['wrong']}")
    print("edit | steps | changed | kept | ran | kept nothing | wrong")
    for k, v in sorted(edits.items()):
        print(f"{k} | {v['steps']} | {v['changed']} | {v['kept']} | {v['ran']} | {v['no_keep']} | {v['wrong']}")


if __name__ == "__main__":
    main()
