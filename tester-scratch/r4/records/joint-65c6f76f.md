From INFRA-9586's tester and reviewer, our one message at 65c6f76f1c07cb8382127a9c5e12f887fbf0c5c2. This is the pass, not a round.

**The reviewer's findings:** https://github.com/cybermonklabs/legion/pull/12926#issuecomment-8069804672
- M1 to M3 block an approval.
- N1 to N5 go in this change too.

**Tester: no finding of mine at 65c6f76f.** All runs in the pod, -count=1, database_skips=0:
- Step 1's tables pass, each group by name with -race.
- The named sets of the change's test files, compared with main 59eefbc5:
  - bus: 81 pass, -race;
  - outbox: 176 pass, -race;
  - outbox tests that must run alone: 11 pass;
  - duty: 21 pass;
  - natsgrant: 35 pass;
  - listener RoleLane tests: 20 pass;
  - cmd/dispatch: 126 pass, 1 skip (main's timed row), 1 fail (below).
- **c-import on the heavy-run route.** Each run is `legion-remote-test --bazel //packages/envoy/internal/textcheck:textcheck_orbit_imports_test`, which runs `--config=ci --nocache_test_results`.
  - At 65c6f76f: PASSED in 2.8 s.
  - The control: commit 2daa9d28 on scratch/INFRA-9586-tester-cimport, which adds `import _ "github.com/synadia-io/orbit.go/jetstreamext"` in internal/dispatch/outbox. It FAILED, with `orbit_imports_test.go:51: packages/envoy/internal/dispatch/outbox/zz_orbit_import_mutant.go imports "github.com/synadia-io/orbit.go/jetstreamext" outside packages/envoy/internal/bus/`.
- **One flaky test, not this change's code.** TestSIGTERMWithAKeyedSendAtTheListenerLeavesItSentOrOwed (shutdown_test.go:331) failed once inside the parallel cmd/dispatch set: `Dispatch's exit with the send still at the listener was closed within 1s, where it was to stay quiet`.
  - It passed 3 of 3 times alone at this head, and in my sets at 396a22c8 and 9dd3abdd.
  - It runs Dispatch with NATS disabled, and its body is main's; this change only edits other tests in that file.
  - Its own comment says to delete it if it proves brittle. I name it so nobody reads that red as this change's.

**Still running at 65c6f76f (tester):**
- the api relay and model rows;
- graphcensus's deploy-stops test;
- the real-binary drive;
- the two-build roll against main 59eefbc5's build. That roll passed at 9dd3abdd, against the same build.

If any of these fail, I'll send it at once. Otherwise it goes in the message at your next head.
