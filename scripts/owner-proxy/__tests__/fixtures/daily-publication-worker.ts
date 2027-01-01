import { parentPort, workerData } from "node:worker_threads";
import type { ProxyConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import { dailyReviewDispatch } from "../../../../skills/owner-proxy/scripts/lib/daily-review-dispatch.ts";
import { type FixtureCommand, installFixtureCommandSpawn } from "./fixture-command-spawn.ts";
import { withFullR13ReplayBudget } from "./r13-replay-ceiling.ts";

export type PublicationAction =
  | {
      ask: { key: string; question: string; options?: readonly string[]; recoverUnknown?: boolean };
    }
  | { review: { day: string; markdown: string } }
  | { report: { key: string; body: string } };

export interface PublicationWorkerData {
  issue: string;
  recipient: string;
  action: PublicationAction;
  exhaustBudget: boolean;
  at: number;
}

export type PublicationWorkerReply =
  | { id?: string; link: string }
  | { document: string; sections: Record<string, string> }
  | { error: string }
  | undefined;

const dispatch: FixtureCommand = async ([command, ...args], stdin, env) => {
  const flag = (name: string) => (args.includes(name) ? args[args.indexOf(name) + 1] : undefined);
  const path = flag("--path");
  if (command !== "api" || !path || !env.DISPATCH_URL) {
    return {
      code: 2,
      stderr: `Unexpected publication fixture command: ${[command, ...args].join(" ")}`,
    };
  }
  const method = flag("--method") ?? "GET";
  const key = flag("--idempotency-key");
  const answer = await fetch(env.DISPATCH_URL + path, {
    method,
    body: method === "POST" ? stdin : undefined,
    headers: key ? { "Idempotency-Key": key } : {},
  });
  if (answer.headers.has("x-fixture-in-flight")) {
    await answer.body?.cancel();
    return { code: 1 };
  }
  const text = await answer.text();
  if (args.includes("--keyed-outcome")) {
    if (answer.ok) {
      const status = answer.headers.has("x-fixture-replayed") ? "replayed" : "created";
      return { code: 0, stdout: JSON.stringify({ status, receipt: JSON.parse(text) }) };
    }
    const { code } = JSON.parse(text);
    if (code === "KEY_COMMITTED_NO_RECEIPT" || code === "KEY_IN_FLIGHT") {
      const status = code === "KEY_IN_FLIGHT" ? "in_flight" : "committed_no_receipt";
      return { code: 0, stdout: JSON.stringify({ status }) };
    }
    if (code === "FORBIDDEN") {
      return { code: 1, stdout: JSON.stringify({ status: "refused", code }) };
    }
  }
  if (answer.ok) return { code: 0, stdout: text };
  if (text.startsWith("ARTIFACT_NOT_FOUND:")) return { code: 1, stdout: text };
  return { code: 1, stderr: `dispatch: status: ${answer.status}` };
};

const session = process.env.OMP_SESSION_ID;
if (!parentPort || !session)
  throw new Error("Daily publication fixture requires a publisher worker");
const { issue, recipient, action, exhaustBudget, at } = workerData as PublicationWorkerData;
Date.now = () => at;
installFixtureCommandSpawn({ dispatch });
const config = { report_to: `dispatch://${issue}`, owner: { email: recipient } } as ProxyConfig;
const delivery = dailyReviewDispatch(config, session);
const invoke = (): Promise<PublicationWorkerReply> => {
  if ("ask" in action) return delivery.openAsk(action.ask);
  if ("review" in action) return delivery.publishReview(action.review.day, action.review.markdown);
  return delivery.postReport(action.report.key, action.report.body);
};
let reply: PublicationWorkerReply;
try {
  reply = await (exhaustBudget ? withFullR13ReplayBudget(config, invoke) : invoke());
} catch (error) {
  reply = { error: error instanceof Error ? error.message : String(error) };
}
parentPort.postMessage(reply);
