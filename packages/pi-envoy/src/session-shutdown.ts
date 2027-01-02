import { messageFor } from "@legion/envoy-client/errors";

export const HOST_SHUTDOWN_HANDLER_MS = 2_000;

const HOST_SHUTDOWN_MARGIN_MS = 1_000;

export const SHUTDOWN_RELEASE_MS = 250;

export const SHUTDOWN_DELETE_MS = 500;

export const SHUTDOWN_DEADLINE_MS = HOST_SHUTDOWN_HANDLER_MS - HOST_SHUTDOWN_MARGIN_MS;

export type ShutdownWarn = (
  message: string,
  context: { readonly sessionID: string; readonly detail: string }
) => void;

export async function deregisterAndDrain(input: {
  readonly sessionID: string;
  readonly deregistration: Promise<void>;
  readonly draining: Promise<void>;
  readonly deadline: Promise<void>;
  readonly warn: ShutdownWarn;
}): Promise<void> {
  const { sessionID, warn } = input;
  let state: "pending" | "settled" | "given up" = "pending";
  const deregistered = input.deregistration.then(
    () => {
      state = "settled";
    },
    (error: unknown) => {
      if (state === "given up") return;
      state = "settled";
      warn("envoy: this session could not be deregistered at shutdown", {
        sessionID,
        detail: messageFor(error),
      });
    }
  );
  await Promise.race([
    Promise.allSettled([deregistered, input.draining.catch(() => undefined)]),
    input.deadline,
  ]);
  if (state !== "pending") return;
  state = "given up";
  warn("envoy: this session's deregistration was given up at the shutdown deadline", {
    sessionID,
    detail: `the DELETE was still pending ${SHUTDOWN_DEADLINE_MS} ms into the shutdown, so the session reads live until the listener's live window passes`,
  });
}
