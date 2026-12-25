## A. Tester at 52ecfcac (build Jobs, `-count=1`)

**Where the runs ran.** I ran at scratch ref e3eb4b68 (scratch/INFRA-9372-tester-ci2), which is 52ecfcac plus main's last .github/ci-images.yaml from 2bb25204. That file is the one `git diff --stat 52ecfcac e3eb4b68` lists, and the runner starts PostgreSQL and NATS only at a ref that has it (INFRA-9954). The logs show the services line (PostgreSQL 18.6, nats-server 2.15.4).

**Run-or-carry** (h8/run-carry.md). c-guard runs, because both changed files are its named test's. c-senders-skip carries from my runs at 4095448d's tree (1f952a16), including the extra wrong-key relay control. c-message-replay, c-no-route-closes and c-edge-frames carry from 57e7ed01. An independent reader confirmed that the two guard test files reach none of those four: no production file changed, no init or package var was added, and the senders and replay tests use none of the 67 names the two files define.

**Clean** (run 20261225T000555Z-e3eb4b68cdbf-842a). 3 passed, 0 failed, 0 skipped: TestEveryCommentRouteRefusesAnOwnerlessComment 29.60 s, TestTheReferenceReadsSkipAnOwnerlessComment 7.75 s, TestAShortIDSkipsAnOwnerlessComment 3.86 s.

**Controls.** V34's 25 c-guard controls ran as 27 mutations. Each was applied alone at e3eb4b68 with the guard tests run, then reversed, with the tree checked clean after each reversal. Every one makes its named test fail with no build error and prints the row it names. No control log has a `--- SKIP` or a 'must be set' line (h8/judge-all.txt; per-control first failing lines in h8/ledger-52ec.tsv). The rows that the refs.BlockRef swap touches (k03, k04 and k05: K's references, the backlinks, and the to= reads) fail as before. R4's control fails only R4's row, now W:653. Control 20 fails B:169 with 409 KEY_IN_FLIGHT.

**Findings.** None of mine at this head.

**CI at 52ecfcac.** Attempt 1 of run 51690325721 hit 'Build and test''s 20-minute bound while still building, at [33,863 / 58,870] actions with 'Analyzed 5154 targets' and no test results in the log. Attempt 2, the head's one rerun, is running.
