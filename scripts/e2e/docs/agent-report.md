# agent-report.sh

The script shows on staging that a report of a real agent arrives once when Dispatch does not answer it.
It judges what Dispatch, the pod and the agents' own records say, and never what an agent answers in words.

Call it as `scripts/e2e/agent-report.sh --program NAME --case CASE --spec-file FILE --run-dir DIR`, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue.
`NAME` is a label for the agent program that the staging daemon runs the implementer with.
`FILE` must lead to one task of an implementer.

- `away`: no report of the issue gets an answer of Dispatch for `AGENT_REPORT_HOLD` seconds (900 by default), neither from the pod nor from the daemon, and every other request works.
  Dispatch must then take the report of the first launch once, and no agent may start again for the same work in the next two minutes.

- `refused`: the same, and `FILE` asks for a report whose content Dispatch refuses.
  The worker must hear of each refused report once, with the code and the text that Dispatch gave.
  The architect must hear in the same way of the report that waited in that time, and of each later one whose attempt does not count in the end.

- `replaced`: the same, and a planned replacement of the pod is due in that time.
  The daemon must hold the replacement because of the report, and replace the pod after the report has its answer.
  A pod whose disk outlives it is replaced at once, so the run shows nothing about the case and exits 2.

`AGENT_REPORT_FAULT` is an absolute executable of the staging environment.
It starts and ends the fault, and it reads the workflow from the staging Dispatch, the reports on the pod's disk, the daemon's reason for keeping the pod and what each agent was told; the head of the script has its calls.

The script exits 0 when the case holds and 1 when it does not.
It exits 2 when the run did not show the case or an observation is missing, for example because no report was saved during the fault or no replacement was due.
`scripts/e2e/agent-report.sh --self-test` gives the judge a good run and one run for each fault that it must name.
Each run of a case starts with the same check.
