# Cross-check of a tester's planned pass verdict, INFRA-9372, head 52ecfcac97afe95568b2cdb4f31f48fab842d8a9 (PR cybermonklabs/legion#11323)

Repository: /legion/workspaces/cybermonklabs/legion/infra-9372 (read with `git -C ... show/diff <commit>`; never the working tree). The PR's own change is `git diff 66469b7f8144b34fbf57b9094bd89edfaf6be6cc 52ecfcac97afe95568b2cdb4f31f48fab842d8a9` (66469b7f is main at the last merge).

Requirements: spec v39, /legion/scratch/tmp/ev/r3-0NqU/spec39.md. Checks: Verification v34, /legion/scratch/tmp/t9372/map/verification-v34.md: five before_merge checks (c-guard, c-senders-skip, c-message-replay, c-no-route-closes, c-edge-frames) and one after_merge (c-guard-deployed, not this phase).

Evidence, read it before the planned verdict:
- At 52ecfcac (via scratch ref e3eb4b68 = 52ecfcac + .github/ci-images.yaml): c-guard runs, /legion/scratch/tmp/t9372/h8/ (section-a.md, judge-all.txt, ledger-52ec.tsv, clean.log, run-carry.md). The result texts to record are in /legion/scratch/tmp/t9372/h8/results/ (run-*, obs-*, neg-*).
- At 4095448d (via scratch ref 1f952a16): c-senders-skip runs including the extra wrong-key control tkeyx (h7 batch x2), /legion/scratch/tmp/t9372/h7/ (section-a.md, judge-all.txt, ledger-4095.tsv, clean.log, findings.md), carried to 52ecfcac per h8/run-carry.md.
- Carried checks: c-message-replay, c-no-route-closes, c-edge-frames from runs at 57e7ed01: /legion/scratch/tmp/t9372/h4/ (clean.log, clean-edge.log, judge-all.txt, surface.log, section-a.md) and the carry chain /legion/scratch/tmp/t9372/h5/run-carry.md, h6/run-carry.md, h7/run-carry.md.
- The mutations: /legion/scratch/tmp/t9372/h4/muts/*.json (each entry's control words, edits and expected rows); V34 controls numbered in /legion/scratch/tmp/t9372/h4/<check>.controls.txt.

Planned verdict: pass at 52ecfcac. Every check that is the tester's passed there (c-guard run, four carried); no defect stands. (CI is pending separately; not part of this question.)

Questions:
1. Which requirement of spec v39, or which row of a check's run text, did the tester pass with no run that drove its behaviour (a row no clean test asserts, or a control the evidence does not show failing at its own row)?
2. Which test has a fault: a break no test catches, a test that cannot fail, a circular test, a mock that makes it pointless, a flaky wait, a test at the wrong level?
3. Is any carry unjustified by the diff since its run?

Answer with evidence (file:line, log line). At most 15 lines, most severe first, or 'none' per question. No praise, no summary.
