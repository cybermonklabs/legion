import { randomUUID } from "node:crypto";
import { roleToken, roleTopic } from "@legion/contracts";
import type { LegionOwed } from "@legion/contracts/legion-api";
import { messageFor } from "@legion/envoy-client/errors";
import type { KeyTakenResult, PublishInput, PublishResult } from "@legion/envoy-client/transport";
import { OWED_READ_BOUND_MS, type ReadOwed, readOwedWithin } from "./claim-owed";
import { createFailureLogGate } from "./daemon-client";
import type { ClaimCapability } from "./legion-phase-ops";
import type { WaitNews } from "./wait-news";

export const WORKER_TURN_PROMPT = "legion-phase-reminder";

export type EnvoyPublish = (
  input: PublishInput
) => Promise<Pick<PublishResult, "kept" | "keptUntil"> | KeyTakenResult>;

export interface TurnEndLog {
  readonly debug: (message: string, context?: Record<string, unknown>) => void;
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
}

type TurnEndProgress =
  | { readonly stage: "prompted"; readonly notice: PublishInput | undefined }
  | { readonly stage: "publishing" | "notified" };

interface WorkerTurnEndState {
  readonly claimToken: string;
  readonly generation: number;
  readonly workId: string | undefined;
  readonly progress?: TurnEndProgress;
}

interface WorkerTurnEndDeps {
  readonly readOwed: ReadOwed;
  readonly waitNews: Pick<WaitNews, "flush" | "readWait">;
  readonly publisher: () => Promise<EnvoyPublish | undefined>;
  readonly project: string | undefined;
  readonly log: TurnEndLog;
}

const TOOL_CALL_SHAPED = /<(?:[\w-]+:)?(?:function_calls\b|invoke\s+name\s*=|parameter\s+name\s*=)/;

function workerTurnPrompt(work: string, lastText: string): string {
  const correction = TOOL_CALL_SHAPED.test(lastText)
    ? "Your last message holds a tool call written as text, so it did not run: make it a real tool call. "
    : "";
  return (
    correction +
    `Your turn ended with ${work} still owed: the Legion daemon's record holds it open for your ` +
    "role. If that work is done, call the `legion` tool now with op `handoff_complete` and the " +
    "fields your role's instructions give. If you are waiting on something (CI, a review, a " +
    "person), call the `legion` tool once with op `declare_wait`, naming what you wait on in " +
    "`waiting_on` and when to look again in `wake_at`: the wait ends at that time or when new " +
    "work comes. If the daemon refuses your " +
    "`handoff_complete` `HANDOFF_NOT_CURRENT_PHASE` or `HANDOFF_NOT_CURRENT_STEP`, do nothing more for that work: the daemon " +
    "sends you any next task itself. If it refuses your check report `CHECK_NOT_OPEN`, read its " +
    "answer: when the answer says that the issue has no open production check, do nothing more " +
    "for that report, and when the answer names an open check that opened at another time than " +
    "the `check_opened_at` you gave, report again with `check_opened_at` and `look_id` from your " +
    "newest task of that check's current look, which the answer names, or, if you hold no task " +
    "of that look, do nothing more for that report, since the daemon sends you any next task of " +
    "the check itself. If it refuses your " +
    "check report `CHECK_LOOK_NOT_OPEN`, the `look_id` you gave is not the id of the current " +
    "look: if your newest task of that check's current look, which the answer names, gives a " +
    "`look_id` other than the one you gave, report again with `check_opened_at` and `look_id` from " +
    "that task, and otherwise do nothing more for that report, since the daemon sends you any " +
    "next task of the check itself. If it answers `HANDOFF_ALREADY_RECORDED` while this work " +
    "is still owed, it keeps the refusal of an earlier completion at the same commit and " +
    "took none: read your record with the `legion` tool's `read_record` and the refusal your " +
    "first completion got, and tell your architect."
  );
}

export function createWorkerTurnEnd(deps: WorkerTurnEndDeps) {
  const mayLogUnread = createFailureLogGate(Date.now);
  const settledResponses = new Set<string>();
  let state: WorkerTurnEndState | undefined;

  const currentWork = (claim: ClaimCapability, workId?: string): WorkerTurnEndState =>
    state?.claimToken === claim.claimToken &&
    state.generation === claim.generation &&
    (workId === undefined || state.workId === workId)
      ? state
      : { claimToken: claim.claimToken, generation: claim.generation, workId };

  return {
    async workAtStepStart(claim: ClaimCapability): Promise<string | undefined> {
      if (claim.role === "architect") return undefined;
      try {
        const answer = await readOwedWithin(deps.readOwed, claim, OWED_READ_BOUND_MS);
        return answer.owes ? answer.workId : undefined;
      } catch {
        return undefined;
      }
    },
    waitDeclared(claim: ClaimCapability): void {
      const { progress, ...remaining } = currentWork(claim);
      if (progress !== undefined) state = remaining;
    },
    async settle(
      claim: ClaimCapability,
      lastText: string,
      options: {
        readonly current: () => boolean;
        readonly responseId: string | undefined;
        readonly workId: string | undefined;
        readonly signal?: AbortSignal;
        readonly completing?: boolean;
      }
    ): Promise<string | undefined> {
      if (claim.role === "architect") return undefined;
      await deps.waitNews.flush();
      if (!options.current()) return undefined;
      const response =
        options.completing === false || options.responseId === undefined
          ? undefined
          : JSON.stringify([claim.sessionID, options.responseId]);
      if (response !== undefined && settledResponses.has(response)) return undefined;
      const readWait = deps.waitNews.readWait();
      const checkedWork = state;
      let answer: LegionOwed;
      try {
        answer = await readOwedWithin(deps.readOwed, claim, OWED_READ_BOUND_MS, options.signal);
      } catch (error) {
        if (options.current() && mayLogUnread(claim.claimToken)) {
          deps.log.warn(
            "legion: the daemon did not say what this claim owes; no reminder is sent",
            {
              claimToken: claim.claimToken,
              issue: claim.issue,
              cause: messageFor(error),
            }
          );
        }
        return undefined;
      }
      if (!options.current() || state !== checkedWork) return undefined;
      if (response !== undefined) {
        if (settledResponses.has(response)) return undefined;
        settledResponses.add(response);
      }
      const waiting = readWait(answer.wait?.id);
      if (!answer.owes || waiting) {
        const { progress, ...identity } = currentWork(claim);
        if (progress !== undefined) state = identity;
        return undefined;
      }
      if (
        response === undefined ||
        options.workId === undefined ||
        options.workId !== answer.workId
      ) {
        return undefined;
      }
      const { progress, ...identity } = currentWork(claim, options.workId);
      if (progress === undefined) {
        state = { ...identity, progress: { stage: "prompted", notice: undefined } };
        return workerTurnPrompt(answer.work, lastText);
      }
      if (progress.stage !== "prompted") return undefined;
      const publishing = { ...identity, progress: { stage: "publishing" } } as const;
      state = publishing;
      let notice = progress.notice;
      try {
        if (notice === undefined) {
          const architect =
            answer.architect ?? roleToken(deps.project ?? "", claim.tree, "architect");
          notice = {
            topic: roleTopic(architect),
            message: `The ${claim.role} of ${claim.issue} is idle with ${answer.work} still unreported.`,
            payload: JSON.stringify({
              issue: claim.issue,
              role: claim.role,
              work: answer.work,
              lastMessage: lastText.slice(0, 500),
            }),
            idempotencyKey: randomUUID(),
            sourceSessionID: claim.sessionID,
          };
        }
        const publish = await deps.publisher();
        if (publish === undefined || !options.current() || state !== publishing) return undefined;
        const result = await publish(notice);
        if ("keyTaken" in result || (result.kept === true && result.keptUntil === undefined)) {
          deps.log.warn("legion: Envoy did not accept the worker's idle notice", {
            issue: claim.issue,
          });
        } else if (state === publishing) {
          state = { ...identity, progress: { stage: "notified" } };
        }
      } catch (error) {
        deps.log.warn(
          "legion: the architect was not told its worker is idle with work unreported",
          {
            issue: claim.issue,
            error: messageFor(error),
          }
        );
      } finally {
        if (state === publishing) {
          state = { ...identity, progress: { stage: "prompted", notice } };
        }
      }
      return undefined;
    },
  };
}
