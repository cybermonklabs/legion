import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  ATTEMPT_MESSAGE_ID,
  ATTEMPT_SESSION_ID,
  type DispatchRoute,
  FakeDispatch,
  type HostDriver,
} from "./attempt-orders";
import {
  type AttemptHandoffMode,
  type AttemptHost,
  type AttemptKind,
  advanceOrderState,
  beginOrderSettlement,
  initialOrderState,
  modelExpectation,
  ORDER_COMMAND_OUTPUT,
  type OrderEvent,
  type OrderModelState,
  type OrderRequestID,
  type OrderVariant,
  observeRetryArrivals,
  type RetryArrival,
  type SessionAnswerCommand,
  settleOrderStep,
} from "./attempt-table";

export const actor = { kind: "session", id: ATTEMPT_SESSION_ID } as const;
const messages = `http://dispatch.test/api/v1/messages/${ATTEMPT_MESSAGE_ID}`;
const messagesV2 = `http://dispatch.test/api/v2/messages/${ATTEMPT_MESSAGE_ID}`;
export const fixtureToken = fixtureSecret("ord");

/** Raw HTTP leaves dead-generation awaits inert, without a real client's deadline timer. */
export function post(
  dispatch: FakeDispatch,
  route: Exclude<DispatchRoute, "stop-answer" | "agent-reply">,
  body: Record<string, unknown> = {},
  fetcher = dispatch.fetch,
  followUp = false,
  attempt = 1
): Promise<Response> {
  // The accept and the reply are /api/v1 routes, and the recovery and the write receipt /api/v2 rows.
  const url =
    route === "reply"
      ? `${messages}/reply${followUp ? "?follow_up=true" : ""}`
      : route === "accept"
        ? `${messages}/deliveries/${attempt}/accept?write_receipt=required`
        : `${messagesV2}/deliveries/${attempt}/${route === "written" ? "write-receipts" : route}`;
  return fetcher(url, {
    method: "POST",
    headers: {
      Authorization: `Bearer ${fixtureToken}`,
      "Content-Type": "application/json",
      "Idempotency-Key": `${route}-${dispatch.posts.length}`,
    },
    body: JSON.stringify({ actor, ...(route === "reply" ? { attempt } : {}), ...body }),
  });
}

/** Dispatch that tells its stand-in host when `runOrder` starts to settle, which it does by
 *  losing the Stop answers not yet sent. */
class SettlingDispatch extends FakeDispatch {
  settling: () => void = () => undefined;
  override loseStopAnswers(): void {
    super.loseStopAnswers();
    this.settling();
  }
}

/** How a stand-in host departs from the reference: a write's receipt posted at the write while
 *  another request holds the attempt (`early-written`), one `/recover` at the handoff's return
 *  (`extra-recover`), a relay acknowledgement it never commits (`no-ack`), a native input of the
 *  stale frame's body (`wrong-body`) or of another command (`wrong-command`) in place of what
 *  Dispatch stored, or a corrupt saved result in the reply of a command that ran
 *  (`corrupt-result`). */
type Misbehaviour =
  | "early-written"
  | "extra-recover"
  | "no-ack"
  | "wrong-body"
  | "wrong-command"
  | "corrupt-result";
/** The body a stand-in host posts for a request the reference makes. */
function requestBody(
  route: OrderRequestID["route"],
  purpose: OrderModelState["requests"][number]["purpose"]
): Record<string, unknown> {
  if (route !== "reply") return {};
  switch (purpose) {
    case "stop-error":
      return { error: "The Stop withdrew this Send." };
    case "ran":
      return { body: ORDER_COMMAND_OUTPUT, command_outcome: "ran" };
    case "not-sent":
      return { body: "the command was not sent", command_outcome: "not_sent" };
    case "refused":
      return { body: "the command was refused", command_outcome: "refused" };
    case "unknown":
      return { body: "the command was interrupted" };
    case "cannot-tell":
      return {
        error: "Claude Code cannot tell whether this message reached the session.",
        reason: "transcript_unread",
      };
    default:
      throw new Error(`No reply posts the outcome ${purpose}`);
  }
}

/**
 * A stand-in host that does what the reference does. It follows the model through each host
 * control and through each Dispatch boundary the runner releases, posts each request the model
 * makes at the flush after it makes it, and settles by the model's own settlement. A
 * misbehaviour departs from it in the one way `Misbehaviour` names.
 */
export class ReferenceDriver implements HostDriver {
  readonly host: AttemptHost;
  readonly kind: AttemptKind;
  readonly mode: AttemptHandoffMode;
  readonly dispatch: SettlingDispatch;
  get cards(): number {
    return modelExpectation(this.#state, this.kind).cards;
  }
  #state = initialOrderState();
  #fetch: typeof fetch;
  /** The retry's requests the reference answered at arrival since the last flush. */
  readonly #retryArrivals: RetryArrival[] = [];
  /** The arrival sequence of each request the model made, by generation/route/ordinal. */
  readonly #posted = new Map<string, number>();
  /** A request posted before the model made it, by generation/route. */
  readonly #early = new Map<string, number>();
  #stopAnswer: number | undefined;

  constructor(
    readonly variant: OrderVariant,
    readonly misbehaviour?: Misbehaviour
  ) {
    this.host = variant.host;
    this.kind = variant.kind;
    this.mode = variant.mode;
    this.dispatch = new SettlingDispatch({
      body: variant.kind === "command" ? "/example" : "A person's Send",
    });
    this.dispatch.settling = () => {
      this.#state = beginOrderSettlement(this.#state, variant);
    };
    this.#fetch = this.dispatch.fetch;
  }

  get relayAckCommitted(): boolean {
    return this.misbehaviour !== "no-ack" && this.#state.relayAckCommitted;
  }
  get written(): number {
    return this.#state.written || this.#state.retry?.written === true ? 1 : 0;
  }
  get commandRuns(): number {
    return this.#state.commandRuns;
  }
  get withdrawnAttempts(): readonly number[] {
    const retry = this.#state.retry;
    return [
      ...(this.#state.withdrawn ? [this.dispatch.attempt] : []),
      ...(retry?.withdrawn === true ? [this.dispatch.attempt + 1] : []),
    ];
  }

  get nativeInputs(): readonly string[] {
    if (this.written === 0 && this.#state.commandRuns === 0) return [];
    return [
      this.misbehaviour === "wrong-body"
        ? "the stale frame body"
        : this.misbehaviour === "wrong-command"
          ? "/wrong-frame-command"
          : this.dispatch.body,
    ];
  }

  #take(event: OrderEvent, occurrence = 1, request?: OrderRequestID): void {
    const generation = request?.generation ?? this.#state.generation;
    this.#state = observeRetryArrivals(
      (arrival) => this.#retryArrivals.push(arrival),
      () =>
        advanceOrderState(
          this.#state,
          { event, generation, occurrence, ...(request === undefined ? {} : { request }) },
          this.variant
        )
    );
  }

  /** Post one request and wait for it to arrive; its answer is the model's to read. */
  async #send(
    route: Exclude<DispatchRoute, "stop-answer" | "agent-reply">,
    body: Record<string, unknown>,
    attempt = this.dispatch.attempt
  ) {
    const count = this.dispatch.posts.filter((posted) => posted.route === route).length + 1;
    void post(this.dispatch, route, body, this.#fetch, false, attempt).catch(() => undefined);
    await this.dispatch.arrived(route, count);
    const arrived = this.dispatch.posts.filter((posted) => posted.route === route).at(-1);
    if (arrived === undefined) throw new Error(`No ${route} request arrived`);
    return arrived.sequence;
  }

  /** Take the one Dispatch boundary the runner released since the last flush, if any. */
  #sync(): boolean {
    const held = new Map(
      this.dispatch.pendingRequests().map((request) => [request.id, request.committed])
    );
    for (const request of this.#state.requests) {
      const { id } = request;
      const sequence = this.#posted.get(`${id.generation}/${id.route}/${id.ordinal}`);
      if (sequence === undefined) continue;
      const committed = held.get(sequence);
      if (id.route !== "recover" && !request.committed && committed !== false) {
        this.#take(id.route === "accept" ? "accept" : "reply", 1, id);
        return true;
      }
      if (committed === undefined) {
        const answer =
          id.route === "accept" ? "answer" : id.route === "recover" ? "recover" : "reply-answer";
        this.#take(answer, 1, id);
        return true;
      }
    }
    if (
      this.#state.stopAnswerPending &&
      this.#stopAnswer !== undefined &&
      !held.has(this.#stopAnswer)
    ) {
      this.#take("stop-answer");
      return true;
    }
    return false;
  }

  frame(): Promise<void> {
    this.#take("frame");
    return Promise.resolve();
  }
  redeliver(): Promise<void> {
    this.#take("redeliver");
    return Promise.resolve();
  }
  retry(): Promise<void> {
    this.#take("retry");
    return Promise.resolve();
  }
  /** The agent's reply names attempt 1, as the CLI's does where its thread read finds none. */
  async agentReply(): Promise<void> {
    this.#take("agent-reply");
    const count = this.dispatch.posts.filter((posted) => posted.route === "agent-reply").length;
    void post(
      this.dispatch,
      "reply",
      { body: "The agent's answer." },
      this.dispatch.agentFetch,
      true
    ).catch(() => undefined);
    await this.dispatch.arrived("agent-reply", count + 1);
  }
  /** The answers list as the session reads it, through the read's route. */
  async answers(): Promise<SessionAnswerCommand | undefined> {
    const response = await this.dispatch.fetch(
      `http://dispatch.test/api/v1/agents/${ATTEMPT_SESSION_ID}/answers?command_outcomes=true`
    );
    const read = (await response.json()) as {
      items: { command_outcome?: SessionAnswerCommand }[];
    };
    return read.items[0]?.command_outcome;
  }
  stop(): Promise<void> {
    this.#take("stop");
    return Promise.resolve();
  }
  async write(): Promise<void> {
    this.#take("write");
    const generation = this.#state.generation;
    if (this.misbehaviour === "early-written" && this.#state.queue.includes("written"))
      this.#early.set(`${generation}/written`, await this.#send("written", {}));
  }
  async hostHandoffComplete(): Promise<void> {
    this.#take("handoff-complete");
    if (this.misbehaviour === "extra-recover") await this.#send("recover", {});
  }
  commandStart(): Promise<void> {
    this.#take("command-start");
    return Promise.resolve();
  }
  commandResult(): Promise<void> {
    this.#take("command-result");
    return Promise.resolve();
  }
  unsavedWrite(): Promise<void> {
    this.#take("unsaved-write");
    this.#fetch = this.dispatch.fetch;
    return Promise.resolve();
  }
  restart(): Promise<void> {
    this.#take("restart");
    this.#fetch = this.dispatch.fetch;
    return Promise.resolve();
  }
  recoverPass(occurrence: number): Promise<void> {
    this.#take("pass", occurrence);
    return Promise.resolve();
  }
  /** The settling hook has already moved the model past the Stop's answer window. */
  expireStopAnswerWindow(): Promise<void> {
    return Promise.resolve();
  }
  async flush(): Promise<void> {
    while (this.#sync());
    const state = this.#state;
    if (state.stopAnswerPending && this.#stopAnswer === undefined) {
      const withdrawn = this.withdrawnAttempts;
      this.#stopAnswer = this.dispatch.holdStopAnswer({
        v: 1,
        outcome: "stopped",
        withdrawn: withdrawn.map(() => this.dispatch.messageID),
        withdrawn_attempts: [...withdrawn],
      });
    }
    for (const request of state.requests) {
      const { generation, route, ordinal } = request.id;
      const key = `${generation}/${route}/${ordinal}`;
      if (this.#posted.has(key)) continue;
      const early = this.#early.get(`${generation}/${route}`);
      this.#early.delete(`${generation}/${route}`);
      const body = requestBody(route, request.purpose);
      if (this.misbehaviour === "corrupt-result" && request.purpose === "ran")
        body.body = "a corrupt saved command result";
      this.#posted.set(key, early ?? (await this.#send(route, body)));
    }
    for (const arrival of this.#retryArrivals.splice(0))
      await this.#send(
        arrival.route,
        requestBody(arrival.route, arrival.purpose),
        this.dispatch.attempt + 1
      );
  }
  /** Held HTTP settles at Dispatch, in arrival order (`releaseNext`); then the host steps. */
  settle(): Promise<boolean> {
    if (this.#state.requests.length > 0) return Promise.resolve(false);
    const next = observeRetryArrivals(
      (arrival) => this.#retryArrivals.push(arrival),
      () => settleOrderStep(this.#state, this.variant)
    );
    this.#state = next.state;
    return Promise.resolve(!next.settled);
  }
  close(): Promise<void> {
    return Promise.resolve();
  }
}
