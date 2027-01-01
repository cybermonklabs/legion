import { parseDispatchFrame, readInboundEnvelope } from "@legion/envoy-client/delivery";
import {
  DispatchCheckInsUnsupportedError,
  type DispatchClient,
  DispatchNoRouteError,
  isNoRoute,
} from "@legion/envoy-client/dispatch-http";
import { messageFor } from "@legion/envoy-client/errors";
import { CHECK_IN_CHANGED, CheckInTimer } from "@legion/pi-shared/check-in-timer";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import type { CardDelivery } from "../src/card-wake";

export const CHECK_IN_MESSAGE = "dispatch-check-in";

const DISPATCH_DEADLINE_MS = 30_000;

interface CheckInLogger {
  readonly warn: (message: string, context?: Record<string, unknown>) => void;
  readonly info: (message: string, context?: Record<string, unknown>) => void;
}

export interface CheckInRemindersDeps {
  readonly pi: PiApi;
  readonly logger: CheckInLogger;
  readonly ownDispatchClient: (
    ms: number,
    session: () => string
  ) => Promise<DispatchClient | undefined>;
  readonly legionManaged: (session: string) => boolean;
  readonly cardDelivery: () => CardDelivery;
}

function launchedByLegion(): boolean {
  return (process.env.LEGION_ROLE ?? "").trim() !== "";
}

export class CheckInReminders {
  readonly #deps: CheckInRemindersDeps;
  readonly #timer: CheckInTimer;
  #session: string | undefined;
  #context: Pick<SessionContext, "sessionManager"> | undefined;
  #starts = 0;

  constructor(deps: CheckInRemindersDeps) {
    this.#deps = deps;
    this.#timer = new CheckInTimer({
      dispatch: {
        list: async (session) => (await this.#client(session)).sessionCheckIns(session),
        record: async (session, issueKey, id, dueAt, key, signal) => {
          const start = this.#starts;
          const client = await this.#client(session);
          if (start !== this.#starts || this.#active() !== session) {
            throw new Error(
              `session ${session} stopped serving check-ins during credential lookup`
            );
          }
          signal.throwIfAborted();
          return client.recordCheckInReminder(session, issueKey, id, dueAt, key, signal);
        },
      },
      host: {
        give: (text) => this.#give(text),
        setTimeout: (run, ms) => {
          const handle = setTimeout(run, ms);
          handle.unref?.();
          return handle;
        },
        clearTimeout: (handle) => clearTimeout(handle as Timer),
      },
      session: () => this.#active(),
      log: (line) => deps.logger.warn(line),
      info: (line) => deps.logger.info(line),
      unrouted: (error) =>
        error instanceof DispatchCheckInsUnsupportedError ||
        error instanceof DispatchNoRouteError ||
        isNoRoute(error),
    });
  }

  start(context: Pick<SessionContext, "mode" | "hasUI" | "sessionManager">): void {
    const terminal = context.mode === undefined ? context.hasUI : context.mode === "tui";
    if (!terminal || launchedByLegion()) {
      this.stop();
      return;
    }
    const session = context.sessionManager.getSessionId();
    this.#context = context;
    if (session !== "" && session === this.#session) {
      this.#background(this.#timer.start());
      return;
    }
    this.stop();
    if (session === "") return;
    this.#background(this.#begin(session, this.#starts));
  }

  stop(): void {
    this.#starts += 1;
    this.#timer.stop();
    this.#session = undefined;
  }

  inbound(raw: string, session: string): void {
    if (session !== this.#session || !raw.includes(CHECK_IN_CHANGED)) return;
    const reading = readInboundEnvelope(raw);
    if (reading.kind !== "envelope" || reading.envelope.source !== "dispatch") return;
    const { payload } = reading.envelope;
    if (payload === undefined) return;
    const frame = parseDispatchFrame(payload);
    if (!("event" in frame) || frame.event.type !== CHECK_IN_CHANGED) return;
    const notice: unknown = frame.event.payload;
    if (typeof notice !== "object" || notice === null) return;
    const {
      session_id: assigned,
      previous_session_id: previous,
      state,
      check_in_id: id,
    } = notice as Record<string, unknown>;
    if (assigned !== session && previous !== session) return;
    const canceled = assigned !== session || state === "paused" || state === "removed";
    this.#timer.onNotice(CHECK_IN_CHANGED, canceled && typeof id === "string" ? id : undefined);
  }

  connected(): void {
    this.#timer.onConnection();
  }

  async #begin(session: string, start: number): Promise<void> {
    const configured = await this.#deps
      .ownDispatchClient(DISPATCH_DEADLINE_MS, () => session)
      .then(
        (client) => client !== undefined,
        // The timer retries credential errors in its list path.
        () => true
      );
    if (start !== this.#starts || !configured) return;
    this.#session = session;
    await this.#timer.start();
  }

  #active(): string | undefined {
    const session = this.#session;
    return session === undefined ||
      this.#deps.legionManaged(session) ||
      this.#context?.sessionManager.getSessionId() !== session
      ? undefined
      : session;
  }

  async #client(session: string): Promise<DispatchClient> {
    const client = await this.#deps.ownDispatchClient(DISPATCH_DEADLINE_MS, () => session);
    if (client === undefined) throw new Error(`Dispatch is not set up for session ${session}`);
    return client;
  }

  async #give(text: string): Promise<void> {
    const { details, ...options } = this.#deps.cardDelivery();
    await this.#deps.pi.sendMessage(
      { customType: CHECK_IN_MESSAGE, content: text, display: true, details },
      options
    );
  }

  #background(work: Promise<void>): void {
    void work.catch((error: unknown) =>
      this.#deps.logger.warn(`check-in reminders: ${messageFor(error)}`)
    );
  }
}
