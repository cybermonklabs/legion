import type { ProxyConfig } from "./config.ts";
import { dispatchGet } from "./dispatch-ask.ts";
import {
  JudgeReadHttpFailure,
  PersistentJudgeReadFailure,
  UnreadableJudgeFact,
  withJudgeRead,
} from "./judge-read-failures.ts";
import type { JudgeWork } from "./judge-work.ts";
import { WakeDeadlineExceeded } from "./wake-deadline.ts";

export class RequiredReadFailed extends Error {}

export function trackDispatchRead(
  config: ProxyConfig,
  work: JudgeWork,
  phase = "",
  historyKey: (path: string) => string = (path) => path
): typeof dispatchGet {
  return async (path, cut) => {
    const suffix = cut ? `${path.includes("?") ? "&" : "?"}as_of=${encodeURIComponent(cut)}` : "";
    const read = `${path}${suffix}`;
    try {
      return await withJudgeRead(
        config,
        work,
        `${phase}${historyKey(read)}`,
        () => dispatchGet(read),
        undefined,
        (error) => !(error instanceof WakeDeadlineExceeded)
      );
    } catch (error) {
      if (error instanceof PersistentJudgeReadFailure) {
        const required = `${phase}${read}`;
        if (error.read === required) throw error;
        throw new PersistentJudgeReadFailure(
          required,
          error.firstFailureAt,
          error.lastFailureAt,
          error.status
        );
      }
      if (error instanceof UnreadableJudgeFact || error instanceof WakeDeadlineExceeded)
        throw error;
      const status = error instanceof JudgeReadHttpFailure ? error.status : undefined;
      const detail = status === 401 || status === 403 ? ` (HTTP ${status})` : "";
      throw new RequiredReadFailed(`Could not read ${read} with Dispatch${detail}`, {
        cause: error,
      });
    }
  };
}

export function trackPacketReads(config: ProxyConfig, work: JudgeWork) {
  return {
    readFacts: trackDispatchRead(config, work),
    readClosing: trackDispatchRead(config, work, "closing request check "),
    readArgument: trackDispatchRead(config, work, "dated argument "),
  };
}
