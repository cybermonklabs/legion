import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import type { StallWatchdogAborter } from "@legion/pi-shared/stall-watchdog";

export const STALL_RESTART_MESSAGE = "legion-stall-restart";

export interface StallAborterDeps {
  readonly context: () => SessionContext | undefined;
  readonly sendMessage: PiApi["sendMessage"];
}

export function createStallAborter(deps: StallAborterDeps): StallWatchdogAborter {
  return {
    abortTurn: async (): Promise<void> => {
      const context = deps.context();
      if (context === undefined) {
        throw new Error("this session has no handler context, so it has no turn to end");
      }
      const { abort } = context;
      if (typeof abort !== "function") {
        throw new Error("this host has no ctx.abort(), so the turn could not be ended");
      }
      await abort.call(context);
    },

    sendMessage: (text: string): void => {
      void deps.sendMessage(
        { customType: STALL_RESTART_MESSAGE, content: text, display: true },
        { deliverAs: "steer", triggerTurn: true }
      );
    },
  };
}
