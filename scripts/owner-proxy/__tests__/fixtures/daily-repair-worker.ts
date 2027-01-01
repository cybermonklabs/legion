import { parentPort, workerData } from "node:worker_threads";
import type { ProxyConfig } from "../../../../skills/owner-proxy/scripts/lib/config.ts";
import type { ReviewComment } from "../../../../skills/owner-proxy/scripts/lib/daily-review-comments.ts";
import {
  dailyReviewRepairDelivery,
  type ReviewRepairResult,
  repairDailyReviewAct,
} from "../../../../skills/owner-proxy/scripts/lib/daily-review-repair.ts";
import { processReviewComment } from "../../../../skills/owner-proxy/scripts/lib/daily-review-worker.ts";
import { newEntry, type ProxyEntry } from "../../../../skills/owner-proxy/scripts/lib/entry.ts";
import { sendFailure } from "../../../../skills/owner-proxy/scripts/lib/failure-delivery.ts";
import { deliverFailure } from "../../../../skills/owner-proxy/scripts/lib/failure-report.ts";
import { openLedger } from "../../../../skills/owner-proxy/scripts/lib/ledger.ts";
import { runReportPath } from "../../../../skills/owner-proxy/scripts/lib/run-report-file.ts";
import { runWake } from "../../../../skills/owner-proxy/scripts/lib/wake-engine.ts";
import { dispatchRepairFixture } from "./daily-repair-dispatch.ts";
import { installFixtureCommandSpawn } from "./fixture-command-spawn.ts";
import { withFullR13ReplayBudget } from "./r13-replay-ceiling.ts";

export type RepairWorkerData = {
  config: ProxyConfig;
  act: ProxyEntry;
  feedback: ProxyEntry;
  comment: ReviewComment;
  wakeSession: string;
  exhaustedBudget?: boolean;
};

export type RepairWorkerCommand =
  | { action: "repair" }
  | { action: "processComment"; id: string; now: Date }
  | { action: "flushNotices"; now: Date }
  | { action: "reportPath" };

export type RepairWorkerInvocation = RepairWorkerCommand & { session: string; stateHome: string };

export type RepairWorkerResults = {
  repair: ReviewRepairResult;
  processComment: unknown;
  flushNotices: undefined;
  reportPath: string;
};

export type RepairWorkerReply = { result: unknown } | { error: Error };

const { config, act, feedback, comment, wakeSession, exhaustedBudget } =
  workerData as RepairWorkerData;
const review = {
  async readComments() {
    return [comment];
  },
};

async function invoke(input: RepairWorkerInvocation) {
  process.env.OMP_SESSION_ID = input.session;
  process.env.XDG_STATE_HOME = input.stateHome;
  if (input.action === "reportPath") return runReportPath();

  const ledger = openLedger(config.ledger);
  switch (input.action) {
    case "repair": {
      const repair = () =>
        repairDailyReviewAct(
          config,
          act,
          feedback,
          ledger,
          dailyReviewRepairDelivery(config, review, ledger)
        );
      return exhaustedBudget ? withFullR13ReplayBudget(config, repair) : repair();
    }
    case "processComment":
      return processReviewComment({
        config,
        id: input.id,
        ledger,
        now: input.now,
        session: input.session,
        delivery: dailyReviewRepairDelivery(config, review, ledger),
      });
    case "flushNotices": {
      const empty = { ok: true as const, items: [], count: 0, emptyConfirmed: true as const };
      await runWake({
        config,
        now: input.now,
        records: await ledger.readDays(),
        append: (fields) =>
          ledger.append(newEntry({ ...fields, session: wakeSession, actor: wakeSession })),
        alwaysAsk: [],
        sources: [
          {
            kind: "questions",
            mode: () => "shadow",
            waiting: async () => empty,
            full: async () => empty,
          },
        ],
        report: (failure, previous) =>
          deliverFailure(config, failure, undefined, sendFailure, previous),
      });
      return undefined;
    }
  }
}

const port = parentPort;
if (!port) throw new Error("Daily repair fixture requires a worker thread");
installFixtureCommandSpawn({
  dispatch(args, stdin, env) {
    if (env.DISPATCH_TOKEN || env.OWNER_PROXY_ACT_CREDENTIAL) {
      return { code: 77, stderr: "Owner repair must run Dispatch in the credentialed child\n" };
    }
    return dispatchRepairFixture(args, stdin, env);
  },
});
port.on("message", async (input: RepairWorkerInvocation) => {
  try {
    port.postMessage({ result: await invoke(input) } satisfies RepairWorkerReply);
  } catch (error) {
    port.postMessage({
      error: error instanceof Error ? error : new Error(String(error)),
    } satisfies RepairWorkerReply);
  }
});
