v-public-take notes (check file version 146, sha 42dd7f4de5e6d4a1265d5c984987249f480907401752e746d8955e88f28cd84e)
(a) Struck or merged guesses: none struck and none merged; listed fault 6 is split in two (6 and 7) because the control names two process traces.
(b) Faults the approved words require: 7 (faults 1 to 7).
(c) Of those, seen failing at the intended assertion: 7 (faults 1 to 7), each green again on the clean tree.
Readings taken:
- Fault 1: the token response is the repository answer that Dispatch reads from GitHub with the installation token when it records a project repository. No existing case plants an answer without an id, so a patch in the GitHub client zeroes the id.
- Faults 2 to 5 are product mutants, not control cases: the control names system behaviour (accept, treat, admit, attribute) and the test trials are treatment inputs that the clean tree refuses.
- Fault 2: an invisible repository is read as GitHub answering 404 (hidden). A 403 is denied access and is a different trial of the same test.
- Fault 3: a separate patch from fault 2, because it fails a different trial assertion (outage answered as a refusal).
- Fault 4: the mutant has the same shape as the repository's own live-manager control of the composed workflows, widened to every task.
- Fault 5: the list named the live_team subtest, but the stale-report trial is in revoked_team (a released team's worker reports and Dispatch must refuse it). The row names revoked_team; live_team passes with the mutant.
- Faults 6 and 7 (added fault 7): the two process traces are the worker process start observation and the authored Dispatch report. Fault 6 omits the launch identity from the daemon's delivery to the worker, so the start trace is missing; fault 7 omits the reporting session from Dispatch's report answer, so the report trace no longer names its author. Each fails its own assertion in the unplanned-takeover case. The test's final evidence guard (the UNKNOWN line that needs both starts and reports) cannot be reached by a product change alone, because the per-trace checks fail first; reaching it needs a harness change, which the method forbids.
- Fault 6 and 7 ran locally with the Bazel target's arguments: the e2e build tag, the test run pattern of the composed target, the case selected by its environment variable and a scratch evidence directory. The subset case also passes clean locally.
Logs:
- 3.clean.log is a copy of 2.clean.log (same test, clean tree).
- 6.clean.log and 7.clean.log are copies of the clean unplanned-takeover run.
