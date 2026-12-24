# Cross-check brief: INFRA-9586 tester verdict FAIL at head 2b49c616319f6f6939cc3fbf94549c9f0279a03e

You are a fresh reader. You did not write this change or this testing. Read only: files, `git -C <repo> show/diff/log`, grep, jq. Run no test and no build, because the pod is shared and memory-bound.

- Repository (git): /legion/scratch/tmp/infra9586-tester/tbclone (detached at the head, sparse packages/envoy) and /legion/scratch/tmp/infra9586-tester/fullclone (the whole tree at the head).
- The checks (requirements): /legion/scratch/tmp/infra9586-tester/verification-v28.md, with c-order's run and controls split into /legion/scratch/tmp/infra9586-tester/v28-corder-run.txt and v28-corder-negative_control.txt.
- Spec: /legion/scratch/tmp/infra9586-tester/spec-v19.md.
- The tester's evidence, all under /legion/scratch/tmp/infra9586-tester/:
  - r2/corder-obs.txt, r2/corder-nc.txt, r2/cstream-obs.txt, r2/cstream-nc.txt, r2/cburst-obs.txt, r2/cimport-obs.txt, r2/cimport-nc.txt;
  - run reports runs/r2-*.json and runs/r2-*.summary (go test -json);
  - the scripts r2/unmut.sh, r2/mut.sh, r2/after.sh, and the mutant overlays mutants3/<n>/;
  - r2/after.out with the c-import label logs r2/cimport-label*.log, the real-binary run real2/real-run.out and the e2e script output r2/archkinds.out, and the run with the machine id added, r2/archkinds-fixed.out;
  - the planned return to the implementer, r2/round2-findings.md, and the reviewer's findings, r2/reviewer-r2.md;
  - the run-or-carry list, r2/run-or-carry-2b49c616.md.

Answer four questions, citing file:line or report lines:
1. Which sentence of a check's `run` passes in the tester's records without a run of the tester's that drove it? Name the sentence and what is missing.
2. Which control in a check's `negative_control` has no run that fails as the control says, other than the 24th, which the tester already reports? Check each mutant's overlay against its words: is it the mutation the control names, and does it fail the named case?
3. Which test of the change has a fault: it cannot fail, it is circular, it reads its own product's internals instead of the outside signal the check names, it is slow, or it is flaky? Name only what the return does not already list.
4. Is any finding in r2/round2-findings.md wrong, or not a defect of the change? Give your strongest alternative reading.

"none" is a valid answer. Stay under 900 words.
