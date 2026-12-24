import { join } from "node:path";

const [source, operation, task, head] = process.argv.slice(2);
const { LEGION_E2E_RUN: work, LEGION_ISSUE: issue, LEGION_ROLE: role } = process.env;
if (
  !source ||
  !work ||
  !issue ||
  role !== "architect" ||
  operation !== "accept" ||
  !/^(left|right)$/.test(task ?? "") ||
  !/^[a-f0-9]{40}$/.test(head ?? "")
) {
  throw new Error("run the fixture's accept command as its architect with a task and commit");
}
const clientSource = join(source, "packages/envoy-client/src");
const { callDispatch, callSession } = await import(
  join(clientSource, "dispatch-commands/host-session.ts")
);
const { DispatchClient } = await import(join(clientSource, "dispatch-http.ts"));
const env = Object.fromEntries(Object.entries(process.env).filter(([, value]) => value));
const session = callSession(false, env.DISPATCH_HOST ?? "omp", env);
if ("problem" in session) throw new Error(session.problem);
const context = await callDispatch(session, env, { cwd: process.cwd(), command: "fixture accept" });
if ("problem" in context) throw new Error(context.problem);
if (context.config.url !== (await Bun.file(join(work, "e3-worker/dispatch-url")).text()).trim()) {
  throw new Error("the architect is not connected to the scratch Dispatch");
}
const client = new DispatchClient(context.config.url, context.config.credential);
const path = `/api/v2/issues/${issue}`;
const [record, item] = await Promise.all([
  client.readRoute(`${path}/work-record`),
  client.getIssue(issue),
]);
if (!("payload" in record) || record.payload.custodian !== session.sessionId) {
  throw new Error("the fixture architect does not hold custody");
}
const { run_epoch, mode_epoch, authority_epoch } = record.payload;
const answer = await client.sendRoute(
  "POST",
  `${path}/acceptances`,
  JSON.stringify({
    request_id: crypto.randomUUID(),
    run_epoch,
    mode_epoch,
    authority_epoch,
    expected_revision: item.last_seq,
    task_id: task,
    accepted_commit: head,
    work_round: 1,
    session_request_id: null,
    session_attempt: null,
  }),
  { engineAnswer: true }
);
if (
  !("payload" in answer) ||
  answer.payload.answer !== "committed" ||
  answer.payload.result?.standing !== "holds" ||
  !answer.payload.result?.evidence_id
) {
  throw new Error("Dispatch did not commit acceptance of the current bound head");
}
console.log(JSON.stringify(answer.payload));
