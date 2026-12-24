import { rename } from "node:fs/promises";
import { join } from "node:path";

const work = process.env.LEGION_E2E_RUN;
const issue = process.env.LEGION_ISSUE;
const [op, ...args] = process.argv.slice(2);
if (!work || !issue || !/^[A-Z][A-Z0-9]*-[1-9][0-9]*$/.test(issue)) {
  throw new Error("run the delivery helper in a scratch Legion pane");
}
const config = await Bun.file(join(work, "delivery-context.json")).json();
const clientSource = join(config.source, "packages/envoy-client/src");
const { callDispatch, callSession } = await import(join(clientSource, "dispatch-commands/host-session.ts"));
const { DispatchClient } = await import(join(clientSource, "dispatch-http.ts"));
const env = Object.fromEntries(Object.entries(process.env).filter(([, value]) => value));
const session = callSession(false, env.DISPATCH_HOST ?? "omp", env);
if ("problem" in session) throw new Error(session.problem);
const context = await callDispatch(session, env, { cwd: process.cwd(), command: "delivery fixture" });
if ("problem" in context) throw new Error(context.problem);
if (context.config.url !== config.url || !Object.values(config.issues).includes(issue)) {
  throw new Error("the pane is not connected to a delivery fixture issue in scratch Dispatch");
}
const client = new DispatchClient(context.config.url, context.config.credential);
const [label, ...rest] = args;
if (!label || !/^[a-z_]+$/.test(label)) throw new Error("invalid fixture action label");
const origin = op === "foreign-close" ? config.issues.root : issue;
const path = `/api/v2/issues/${origin}`;
const [response, item] = await Promise.all([client.readRoute(`${path}/work-record`), client.getIssue(origin)]);
if (!("payload" in response)) throw new Error(JSON.stringify(response));
const record = response.payload;
const envelope = {
  request_id: crypto.randomUUID(), run_epoch: record.run_epoch, mode_epoch: record.mode_epoch,
  expected_revision: item.last_seq, authority_epoch: record.authority_epoch,
};
let method = "POST";
let route: string;
let data: Record<string, unknown>;
let action: Record<string, unknown> | undefined;
if (op === "close" || op === "foreign-close") {
  const [target, result, reason] = rest;
  if (!Object.values(config.issues).includes(target) || !["verified", "cancelled"].includes(result)) {
    throw new Error("expected a fixture issue key and verified or cancelled");
  }
  action = { action_id: crypto.randomUUID(), kind: "close", target_issue: target, result, reason: reason ?? null };
  route = `${path}/work-record/decisions`;
  data = { ...envelope, expected_record_revision: record.record_revision, obligation_ids: [], defer: [], actions: [action] };
} else if (op === "bind") {
  const pull_requests = rest.map((part) => {
    const [task, number, carrier = issue] = part.split(":");
    if (!/^(left|right|build)$/.test(task) || !/^[1-9][0-9]*$/.test(number) || !Object.values(config.issues).includes(carrier)) {
      throw new Error("expected task:PR[:carrier-issue] for each member");
    }
    return { repo: config.repo, number: Number(number), task_id: task, carrier_issue: carrier };
  });
  method = "PUT";
  route = `${path}/work-record/delivery-set`;
  data = { ...envelope, expected_record_revision: record.record_revision, verification_version: 1, delivers: "repository", pull_requests };
} else if (op === "accept") {
  const [task_id, accepted_commit, round = "1"] = rest;
  if (!/^(left|right|build)$/.test(task_id) || !/^[a-f0-9]{40}$/.test(accepted_commit) || !/^[1-9][0-9]*$/.test(round)) {
    throw new Error("expected task, exact head and work round");
  }
  route = `${path}/acceptances`;
  data = { ...envelope, task_id, accepted_commit, work_round: Number(round), session_request_id: null, session_attempt: null };
} else {
  throw new Error("expected close, foreign-close, bind or accept");
}
const answer = await client.sendRoute(method, route, JSON.stringify(data), { engineAnswer: true });
if (!("payload" in answer)) throw new Error(JSON.stringify(answer));
const observed = { origin, actor: session.sessionId, custodian: record.custodian, action, answer: answer.payload };
if (action && ["committed", "close_basis_unmet", "writer_not_permitted"].includes(answer.payload.reason ?? answer.payload.answer)) {
  const output = join(work, `delivery-close-${label}.json`);
  await Bun.write(`${output}.new`, JSON.stringify(observed));
  await rename(`${output}.new`, output);
}
console.log(JSON.stringify(observed));
