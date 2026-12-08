import { isDeepStrictEqual } from "node:util";
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer";
import {
  type AttemptExpectation,
  type AttemptHandoffMode,
  type AttemptHost,
  type AttemptKind,
  type AttemptOrder,
  advanceOrderState,
  cellBefore,
  expectedOutcome,
  formatOrderStep,
  handoffModesFor,
  initialOrderState,
  nextOrderSteps,
  type OrderModelState,
  type OrderStep,
  type OrderVariant,
  orderStateKey,
} from "../src/attempt-table";

export type {
  AttemptHandoffMode,
  AttemptHost,
  AttemptKind,
  AttemptOrder,
  OrderStep,
} from "../src/attempt-table";
export const ATTEMPT_MESSAGE_ID = "00000000-0000-4000-8000-000000000001";
export const ATTEMPT_SESSION_ID = "attempt-order-session";
const timestamp = "2026-09-30T00:00:00Z";

export interface ExcludedOrders {
  readonly key: string;
  readonly reason: string;
  /** Rejected next-step extensions, weighted by every distinct prefix reaching the state. */
  readonly count: bigint;
}
export interface OrderGraphNode {
  readonly state: OrderModelState;
  readonly edges: readonly { step: OrderStep; target: OrderGraphNode }[];
  readonly paths: bigint;
  readonly excluded: readonly ExcludedOrders[];
  readonly parent?: OrderGraphNode;
  readonly via?: OrderStep;
}
export interface GeneratedOrders extends OrderVariant {
  /** Lazy and exhaustive: equivalent outcomes or reference states never deduplicate paths. */
  readonly orders: Iterable<AttemptOrder>;
  readonly count: bigint;
  readonly excluded: readonly ExcludedOrders[];
  readonly graph: readonly OrderGraphNode[];
  readonly buildMs: number;
}

/**
 * Build the finite DAG once and count its path tree with exact integers. A node
 * represents a reference state, NOT an order: iteration revisits the node for each
 * prefix that reached it. Thus every subset/permutation of in-bound controls and
 * every individually identified arrived request remains a distinct emitted order.
 * Causal exclusions count rejected next-step prefixes, not a fictitious fixed
 * alphabet of HTTP requests that have not arrived. Occurrence bounds are separate.
 */
export function ordersFor(
  host: AttemptHost,
  kind: AttemptKind,
  mode: AttemptHandoffMode = handoffModesFor(host)[0]
): GeneratedOrders {
  if (!handoffModesFor(host).includes(mode))
    throw new Error(`Invalid handoff mode ${host}/${mode}`);
  const started = performance.now();
  const variant = { host, kind, mode };
  const memo = new Map<string, OrderGraphNode>();
  const visit = (
    state: OrderModelState,
    parent?: OrderGraphNode,
    via?: OrderStep
  ): OrderGraphNode => {
    const key = orderStateKey(state);
    const saved = memo.get(key);
    if (saved !== undefined) return saved;
    const choices = nextOrderSteps(state, variant);
    const edges: { step: OrderStep; target: OrderGraphNode }[] = [];
    const node = {
      state,
      edges,
      paths: state.framed ? 1n : 0n,
      excluded: [] as ExcludedOrders[],
      parent,
      via,
    };
    memo.set(key, node);
    const excluded = new Map<string, { key: string; reason: string; count: bigint }>();
    for (const rejected of choices.excluded) {
      const total = excluded.get(rejected.key) ?? {
        key: rejected.key,
        reason: rejected.reason,
        count: 0n,
      };
      total.count++;
      excluded.set(rejected.key, total);
    }
    for (const step of choices.steps) {
      const target = visit(advanceOrderState(state, step, variant), node, step);
      edges.push({ step, target });
      node.paths += target.paths;
      for (const rejection of target.excluded) {
        const total = excluded.get(rejection.key) ?? {
          key: rejection.key,
          reason: rejection.reason,
          count: 0n,
        };
        total.count += rejection.count;
        excluded.set(rejection.key, total);
      }
    }
    node.excluded.push(...excluded.values());
    return node;
  };
  const root = visit(initialOrderState());
  function* walk(node: OrderGraphNode, prefix: OrderStep[]): Generator<AttemptOrder> {
    if (node.state.framed) yield [...prefix];
    for (const edge of node.edges) {
      prefix.push(edge.step);
      yield* walk(edge.target, prefix);
      prefix.pop();
    }
  }
  return {
    ...variant,
    orders: { [Symbol.iterator]: () => walk(root, []) },
    count: root.paths,
    excluded: root.excluded,
    graph: [...memo.values()],
    buildMs: performance.now() - started,
  };
}

export type DispatchRoute = "accept" | "recover" | "written" | "reply" | "stop-answer";
type JsonObject = Record<string, unknown>;
type StopAnswer = {
  readonly v: 1;
  readonly outcome: "stopped";
  readonly withdrawn: readonly string[];
};
interface HttpAnswer {
  readonly status: number;
  readonly body: JsonObject;
}
interface HeldRequest {
  readonly sequence: number;
  readonly route: DispatchRoute;
  readonly generation: number;
  readonly body: JsonObject;
  readonly requiredReceipt: boolean;
  readonly followUp: boolean;
  readonly resolve?: (answer: Response) => void;
  answer?: HttpAnswer;
  committed: boolean;
  released: boolean;
}
export interface DispatchPost {
  readonly sequence: number;
  readonly route: DispatchRoute;
  readonly generation: number;
  readonly body: Readonly<JsonObject>;
}
export interface FakeDispatchOptions {
  readonly messageID?: string;
  readonly sessionID?: string;
  readonly attempt?: number;
  readonly body?: string;
}
export interface DispatchObservation {
  readonly accepted: boolean;
  readonly writeReceipt: "written" | "none";
  readonly stored: "none" | "withdrawn" | "stop-error" | "reply" | "refusal";
  readonly commandOutcome: "ran" | "refused" | "not_sent" | null;
}

/**
 * Dispatch at the HTTP boundary of the host's real DispatchClient. Pass `fetch` to
 * the client constructor (or an isolated fetch seam), never replace client methods.
 * Each getter read captures the current process generation. Retain that function in
 * that process's client; obtain a new one only after `restartProcess()`.
 *
 * Requests that have arrived survive process death. Their answers do not: a dead
 * generation's promises are never resolved, so a late old accept can commit without
 * waking the restored runtime. The driver must abandon its old tasks/timers as a
 * process would; do not await them. All state, request queues and native observations
 * belong to one test order; this fake changes no global fetch or environment value.
 *
 * `/recover` snapshots at arrival, accept snapshots at commit, `/written` and replies
 * mutate only at release. The JSON/status rules mirror message_delivery.go,
 * message_write_receipts.go and AcceptedMessageDelivery in dispatch-openapi.json.
 * Stop answers arrive on the agent stream, not a deliveryReply HTTP route; feed their
 * real decoded frames to `holdStopAnswer`, which models agent_interrupts.go's store.
 */
export class FakeDispatch {
  readonly messageID: string;
  readonly sessionID: string;
  readonly attempt: number;
  readonly body: string;
  readonly posts: DispatchPost[] = [];
  /** A request from a dead runtime is a driver/process-isolation failure. */
  failure: Error | undefined;
  #generation = 0;
  #stopWindowClosed = false;
  #held: HeldRequest[] = [];
  #accepted = false;
  #writeReceipt: "pending" | "written" | null = null;
  #writtenAt: string | null = null;
  #withdrawn = false;
  #error: string | null = null;
  #reply: JsonObject | undefined;
  #followUps = new Map<string, JsonObject>();
  #commandOutcome: DispatchObservation["commandOutcome"] = null;
  #arrivalWaiters: { route: DispatchRoute; count: number; resolve: () => void }[] = [];

  constructor(options: FakeDispatchOptions = {}) {
    this.messageID = options.messageID ?? ATTEMPT_MESSAGE_ID;
    this.sessionID = options.sessionID ?? ATTEMPT_SESSION_ID;
    this.attempt = options.attempt ?? 1;
    this.body = options.body ?? "A person's Send";
  }

  get generation(): number {
    return this.#generation;
  }
  get replyPosts(): number {
    return this.posts.filter(
      (post) =>
        post.route === "reply" &&
        (typeof post.body.body === "string" || typeof post.body.error === "string")
    ).length;
  }
  get bodyPosts(): number {
    return this.posts.filter((post) => post.route === "reply" && typeof post.body.body === "string")
      .length;
  }
  get pending(): number {
    return this.#held.filter((request) => !request.released).length;
  }
  get withdrawn(): boolean {
    return this.#withdrawn;
  }

  /** Request IDs are the arrival sequence, stable across commit, answer and restart. */
  pendingRequests(): readonly {
    id: number;
    route: DispatchRoute;
    generation: number;
    committed: boolean;
  }[] {
    return this.#held
      .filter((request) => !request.released)
      .map((request) => ({
        id: request.sequence,
        route: request.route,
        generation: request.generation,
        committed: request.committed,
      }));
  }

  get fetch(): typeof fetch {
    const generation = this.#generation;
    const handler = keyedLayer(
      async (input: Request | string | URL, init?: RequestInit) => {
        if (generation !== this.#generation) {
          this.failure = new Error(
            `Dead generation ${generation} issued a request after generation ${this.#generation} started`
          );
          throw this.failure;
        }
        const request =
          input instanceof Request
            ? init === undefined
              ? input
              : new Request(input, init)
            : new Request(input.toString(), init);
        const url = new URL(request.url);
        if (request.method !== "POST")
          return Response.json(
            { code: "NOT_FOUND", error: "Unknown delivery route" },
            { status: 404 }
          );
        const match =
          /^\/api\/v1\/messages\/([^/]+)\/(?:deliveries\/([^/]+)\/(accept|recover|written)|(reply))$/.exec(
            url.pathname
          );
        if (
          match === null ||
          decodeURIComponent(match[1]) !== this.messageID ||
          (match[2] !== undefined && Number(match[2]) !== this.attempt)
        ) {
          return Response.json(
            { code: "MESSAGE_NOT_FOUND", error: "message delivery not found" },
            { status: 404 }
          );
        }
        const route = (match[3] ?? match[4]) as "accept" | "recover" | "written" | "reply";
        if (!request.headers.get("Authorization")?.trim())
          return Response.json(
            {
              code: route === "reply" ? "REPLY_FORBIDDEN" : "ACCEPT_FORBIDDEN",
              error: "an agent bearer token is required",
            },
            { status: 403 }
          );
        const parsed: unknown = await request.json();
        if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed))
          return Response.json(
            { code: "MESSAGE_INPUT", error: "an object body is required" },
            { status: 400 }
          );
        const body = parsed as JsonObject;
        const actor = body.actor as { kind?: unknown; id?: unknown } | undefined;
        if (actor?.kind !== "session" || actor.id !== this.sessionID)
          return Response.json(
            {
              code: route === "reply" ? "REPLY_FORBIDDEN" : "ACCEPT_FORBIDDEN",
              error: "session may act only on its own delivery",
            },
            { status: 403 }
          );
        if (
          route === "reply" &&
          (body.attempt !== this.attempt ||
            (typeof body.body === "string") === (typeof body.error === "string"))
        )
          return Response.json(
            {
              code: "REPLY_FORBIDDEN",
              error: "reply requires one body or error for a delivery attempt",
            },
            { status: 403 }
          );
        if (
          route === "accept" &&
          url.searchParams.has("write_receipt") &&
          url.searchParams.get("write_receipt") !== "required"
        )
          return Response.json(
            { code: "MESSAGE_INPUT", error: "write_receipt must be required or absent" },
            { status: 400 }
          );
        if (
          route === "reply" &&
          body.command_outcome !== undefined &&
          !["ran", "refused", "not_sent"].includes(String(body.command_outcome))
        )
          return Response.json(
            {
              code: "INVALID_MESSAGE",
              error: "command_outcome must be one of ran, refused, not_sent",
            },
            { status: 400 }
          );
        const { promise, resolve } = Promise.withResolvers<Response>();
        const held: HeldRequest = {
          sequence: this.posts.length + 1,
          route,
          generation,
          body,
          requiredReceipt: url.searchParams.get("write_receipt") === "required",
          followUp: url.searchParams.get("follow_up") === "true",
          resolve,
          committed: false,
          released: false,
        };
        if (route === "recover")
          held.answer = this.#accepted
            ? this.#acceptedAnswer()
            : {
                status: 409,
                body: {
                  code: "RECOVER_NO_ACCEPTANCE",
                  error: "this session has no acceptance of this attempt to recover",
                },
              };
        this.#arrived(held);
        return promise;
      },
      { judged: () => true }
    );
    return Object.assign(handler, { preconnect: globalThis.fetch.preconnect });
  }

  #arrived(request: HeldRequest): void {
    this.#held.push(request);
    this.posts.push({
      sequence: request.sequence,
      route: request.route,
      generation: request.generation,
      body: request.body,
    });
    for (const waiter of this.#arrivalWaiters.splice(0)) {
      if (this.posts.filter((post) => post.route === waiter.route).length >= waiter.count)
        waiter.resolve();
      else this.#arrivalWaiters.push(waiter);
    }
  }

  /** A fact-based wait for a request, not a sleep or a microtask-count guess. */
  arrived(route: DispatchRoute, count = 1): Promise<void> {
    if (this.posts.filter((post) => post.route === route).length >= count) return Promise.resolve();
    const { promise, resolve } = Promise.withResolvers<void>();
    this.#arrivalWaiters.push({ route, count, resolve });
    return promise;
  }

  /** Feed the session's actual stopped answer, including only its recorded message IDs. */
  holdStopAnswer(answer: StopAnswer, generation = this.#generation): number {
    if (generation !== this.#generation) {
      this.failure = new Error(
        `Dead generation ${generation} sent a Stop answer after generation ${this.#generation} started`
      );
      throw this.failure;
    }
    this.#arrived({
      sequence: this.posts.length + 1,
      route: "stop-answer",
      generation,
      body: { ...answer },
      requiredReceipt: false,
      followUp: false,
      committed: false,
      released: this.#stopWindowClosed,
    });
    return this.posts.length;
  }

  /** Kill answers, not already-arrived HTTP requests; Stop's unrecorded stream answer is lost. */
  restartProcess(): void {
    this.#generation++;
    for (const request of this.#held) {
      if (request.route === "stop-answer") request.released = true;
    }
  }

  #attempt(): JsonObject {
    return {
      accepted_as: this.#accepted ? "user_turn" : null,
      accepted_at: this.#accepted ? timestamp : null,
      attempt: this.attempt,
      created_at: timestamp,
      delivery: "steer",
      duplicate: false,
      envelope_id: null,
      error: this.#error,
      message_id: this.messageID,
      reply_id: this.#reply?.id ?? null,
      requested_by: { id: "person", kind: "user" },
      session_id: this.sessionID,
      state: this.#reply !== undefined ? "sent" : this.#error !== null ? "failed" : "pending",
      ...(this.#writeReceipt === null ? {} : { write_receipt: this.#writeReceipt }),
      ...(this.#writtenAt === null ? {} : { written_at: this.#writtenAt }),
      ...(this.#withdrawn ? { withdrawn_at: timestamp } : {}),
    };
  }
  #acceptedAnswer(): HttpAnswer {
    return {
      status: 200,
      body: {
        ...this.#attempt(),
        body: this.body,
        ...(this.#withdrawn || this.#reply !== undefined || this.#error !== null
          ? { answered: true }
          : {}),
      },
    };
  }

  /** Commit exactly the first held accept, including one sent by a dead process. */
  commitAccept(requestID?: number): boolean {
    const request = this.#held.find(
      (held) =>
        held.route === "accept" &&
        !held.committed &&
        !held.released &&
        (requestID === undefined || held.sequence === requestID)
    );
    if (request === undefined) return false;
    if (this.#accepted && !request.requiredReceipt)
      request.answer = {
        status: 409,
        body: { code: "ACCEPT_ALREADY_ACCEPTED", error: "this message was already accepted" },
      };
    else {
      if (!this.#accepted) {
        this.#accepted = true;
        this.#writeReceipt = request.requiredReceipt ? "pending" : null;
      }
      request.answer = this.#acceptedAnswer();
    }
    request.committed = true;
    return true;
  }

  #release(request: HeldRequest): void {
    request.released = true;
    if (request.generation === this.#generation && request.answer !== undefined)
      request.resolve?.(Response.json(request.answer.body, { status: request.answer.status }));
  }

  /** The first committed answer belongs to its original sender, never the new generation. */
  answerAccept(requestID?: number): boolean {
    const request = this.#held.find(
      (held) =>
        held.route === "accept" &&
        held.committed &&
        !held.released &&
        (requestID === undefined || held.sequence === requestID)
    );
    if (request === undefined) return false;
    this.#release(request);
    return true;
  }

  answerRecover(requestID?: number): boolean {
    const request = this.#held.find(
      (held) =>
        held.route === "recover" &&
        !held.released &&
        (requestID === undefined || held.sequence === requestID)
    );
    if (request === undefined) return false;
    this.#release(request);
    return true;
  }

  #commitReply(request: HeldRequest): void {
    if (request.route === "stop-answer") {
      if (
        this.#reply === undefined &&
        this.#commandOutcome === null &&
        Array.isArray(request.body.withdrawn) &&
        request.body.withdrawn.includes(this.messageID)
      )
        this.#withdrawn = true;
      request.released = true;
      return;
    }
    // A recorded withdrawal is terminal even for a later body or command outcome.
    if (this.#withdrawn && request.route === "reply") {
      request.answer = { status: 200, body: this.#attempt() };
      request.committed = true;
      return;
    }
    if (
      request.route === "reply" &&
      request.body.command_outcome !== undefined &&
      (!this.#accepted || !this.body.startsWith("/"))
    ) {
      request.answer = {
        status: 403,
        body: {
          code: "REPLY_FORBIDDEN",
          error:
            "command_outcome requires the original session of an accepted direct command Send or Aside",
        },
      };
      request.committed = true;
      return;
    }
    if (request.route === "written") {
      if (!this.#accepted)
        request.answer = {
          status: 403,
          body: {
            code: "ACCEPT_FORBIDDEN",
            error: "only the accepting session may confirm its transcript write",
          },
        };
      else {
        this.#writeReceipt = "written";
        this.#writtenAt ??= timestamp;
        request.answer = this.#acceptedAnswer();
      }
    } else if (this.#reply !== undefined) {
      const body = request.body.body;
      const previous = typeof body === "string" ? this.#followUps.get(body) : undefined;
      if (
        request.followUp &&
        typeof body === "string" &&
        body !== this.#reply.body &&
        previous === undefined
      ) {
        const reply = {
          ...this.#reply,
          id: `00000000-0000-4000-8000-${String(this.#followUps.size + 3).padStart(12, "0")}`,
          body,
          in_reply_to: this.#reply.id,
        };
        this.#followUps.set(body, reply);
        this.#commandOutcome ??=
          (request.body.command_outcome as DispatchObservation["commandOutcome"]) ?? null;
        request.answer = { status: 201, body: reply };
      } else
        request.answer = { status: 200, body: { ...(previous ?? this.#reply), duplicate: true } };
    } else if (typeof request.body.error === "string") {
      if (!this.#withdrawn && this.#error === null) {
        this.#error = request.body.error;
        this.#commandOutcome =
          (request.body.command_outcome as DispatchObservation["commandOutcome"]) ?? null;
      }
      request.answer = { status: 200, body: this.#attempt() };
    } else {
      this.#reply = {
        id: "00000000-0000-4000-8000-000000000002",
        body: request.body.body,
        author: { kind: "session", id: this.sessionID },
        created_at: timestamp,
        in_reply_to: this.messageID,
        issue_key: null,
        target: null,
        broadcast_id: null,
        edited_at: null,
        deleted_at: null,
        deleted_by: null,
        reply_block: null,
        deliveries: [],
      };
      this.#error = null;
      this.#commandOutcome ??=
        (request.body.command_outcome as DispatchObservation["commandOutcome"]) ?? null;
      request.answer = { status: 201, body: this.#reply };
    }
    request.committed = true;
  }

  /** Commit one arrived HTTP reply/receipt without releasing its answer. */
  commitReply(requestID: number): boolean {
    const request = this.#held.find(
      (held) =>
        held.sequence === requestID &&
        !held.released &&
        !held.committed &&
        (held.route === "reply" || held.route === "written")
    );
    if (request === undefined) return false;
    this.#commitReply(request);
    return true;
  }

  answerReply(requestID: number): boolean {
    const request = this.#held.find(
      (held) =>
        held.sequence === requestID &&
        !held.released &&
        held.committed &&
        (held.route === "reply" || held.route === "written")
    );
    if (request === undefined) return false;
    this.#release(request);
    return true;
  }

  /** Record exactly one stopped answer at its agent-stream boundary, not as HTTP. */
  answerStop(requestID?: number): boolean {
    const request = this.#held.find(
      (held) =>
        held.route === "stop-answer" &&
        !held.released &&
        (requestID === undefined || held.sequence === requestID)
    );
    if (request === undefined) return false;
    this.#commitReply(request);
    return true;
  }

  /** At settlement an answer not explicitly sent was lost, even without a restart. */
  loseStopAnswers(): void {
    this.#stopWindowClosed = true;
    for (const request of this.#held) {
      if (request.route === "stop-answer") request.released = true;
    }
  }

  /** Convenience for HTTP-only self-tests; order drivers target one request at a time. */
  commitReplies(): number {
    const held = this.#held.filter(
      (request) => !request.released && (request.route === "written" || request.route === "reply")
    );
    for (const request of held) {
      if (!request.committed) this.#commitReply(request);
      this.#release(request);
    }
    return held.length;
  }

  /** Settlement releases one boundary at a time so host continuations preserve arrival order. */
  releaseNext(): boolean {
    const request = this.#held.find((held) => !held.released);
    if (request === undefined) return false;
    if (request.route === "accept") {
      if (!request.committed) this.commitAccept(request.sequence);
      else this.#release(request);
    } else if (request.route === "recover") this.#release(request);
    else if (request.route === "stop-answer" || !request.committed) this.#commitReply(request);
    else this.#release(request);
    return true;
  }

  observation(): DispatchObservation {
    let stored: DispatchObservation["stored"] = "none";
    if (this.#withdrawn) stored = "withdrawn";
    else if (this.#commandOutcome === "refused") stored = "refusal";
    else if (this.#reply !== undefined) stored = "reply";
    else if (this.#error !== null) stored = "stop-error";
    return {
      accepted: this.#accepted,
      writeReceipt: this.#writeReceipt === "written" ? "written" : "none",
      stored,
      commandOutcome: this.#commandOutcome,
    };
  }
}

/**
 * A thin adapter over the host's REAL state store, attempt owner and DispatchClient.
 * Keep one state directory across restart, but instantiate a new runtime/client.
 * `frame`, `redeliver`, `stop` and `restart` enqueue work and return at the next external gate;
 * they must not await an HTTP answer this runner is holding. `flush` drains tracked
 * runnable host tasks to their next boundary, without sleeps or unbounded polling.
 *
 * `write` attempts native progress even after Stop; do not implement it by consulting
 * expectedOutcome. Gate the actual transcript API. Likewise `commandStart` invokes
 * the actual host command API and holds its result until `commandResult` or settle.
 * Count real API invocations, not a saved state marker. Codex implements neither
 * command gate because it refuses slash Sends without an execution API call.
 *
 * Feed actual stopped stream answers to dispatch.holdStopAnswer with their captured
 * generation. `restart` abandons old continuations and timers, resets the shared
 * process-wide attempt owner (`resetUserTurnAcceptsForTests`) and host singletons,
 * and restores only. It must neither redeliver nor run a pass. Those are separate
 * controls, allowing Stop before the first new pass and overlapping new passes.
 * Delay only broker-observed relay ACK delivery through the prefix. Never delay the
 * plugin's done/started callbacks or handoffEnds lifetime: those must run at their
 * actual points. `hostHandoffComplete` and `relayAckCommitted` are distinct seams.
 *
 * `settle` advances held host effects, unsettled relay frames and recovery passes
 * until nothing changes. It returns at each HTTP boundary, never awaiting an answer
 * the runner holds. Unsents Stop answers are lost, and the injected Stop clock is
 * advanced beyond its answer window before owed-answer recovery.
 * The runner alternates this with arrival-ordered HTTP releases until a fixed point.
 * Readers are cumulative across restart, so a duplicate effect cannot disappear.
 * `close` must dispose the live runtime and timers even after a failing invariant.
 */
export interface HostDriver {
  readonly host: AttemptHost;
  readonly kind: AttemptKind;
  readonly mode: AttemptHandoffMode;
  readonly dispatch: FakeDispatch;
  readonly relayAckCommitted: boolean;
  readonly written: number;
  readonly cards: number;
  readonly commandRuns: number;
  /** Read the real session store's saved withdrawal, including before Dispatch records it. */
  readonly withdrawn: boolean;
  frame(): Promise<void>;
  /** Deliver the same attempt under a new envelope, without resetting its owner or store. */
  redeliver(): Promise<void>;
  stop(): Promise<void>;
  write(): Promise<void>;
  /** Release the real frame's native handoff return, separately from its transcript row. */
  hostHandoffComplete(): Promise<void>;
  commandStart(): Promise<void>;
  commandResult(): Promise<void>;
  restart(): Promise<void>;
  /** Enqueue this pass independently, even if another pass currently owns the attempt. */
  recoverPass(occurrence: number): Promise<void>;
  expireStopAnswerWindow(): Promise<void>;
  flush(): Promise<void>;
  settle(): Promise<boolean>;
  close(): Promise<void>;
}
export interface OrderResult {
  readonly key: string;
  readonly observed: AttemptExpectation;
}

/** Run one order and fail at the first broken cell, always disposing the host runtime. */
export async function runOrder(order: AttemptOrder, driver: HostDriver): Promise<OrderResult> {
  const { host, kind, mode, dispatch } = driver;
  const prefix: OrderStep[] = [];
  let step: OrderStep = { event: "frame", generation: 0, occurrence: 1 };
  const observed = (): AttemptExpectation => {
    const stored = dispatch.observation();
    let sees: AttemptExpectation["sees"];
    switch (stored.stored) {
      case "withdrawn":
        sees = "not-run";
        break;
      case "stop-error":
        sees = "stop-failed";
        break;
      case "refusal":
        sees = "refused";
        break;
      case "reply":
        sees = stored.commandOutcome === null ? "result-unknown" : "command-answered";
        break;
      case "none":
        sees = "delivered";
        break;
    }
    return {
      sees,
      dispatch: stored,
      written: driver.written as 0 | 1,
      cards: driver.cards as 0,
      replyPosts: dispatch.replyPosts,
      commandRuns: driver.commandRuns as 0 | 1,
    };
  };
  const invariant = (): void => {
    if (dispatch.failure !== undefined) throw dispatch.failure;
    if (driver.written > 1)
      throw new Error(`native writes = ${driver.written}, expected at most one`);
    if (driver.cards !== 0) throw new Error(`cards = ${driver.cards}, expected zero`);
    if (driver.commandRuns > 1)
      throw new Error(`command runs = ${driver.commandRuns}, expected at most one`);
    if (
      (driver.withdrawn || dispatch.withdrawn) &&
      (driver.written !== 0 || driver.commandRuns !== 0)
    ) {
      throw new Error("a recorded withdrawal was followed by a native write or command execution");
    }
  };
  try {
    for (step of order) {
      let requestID: number | undefined;
      if (step.request !== undefined) {
        const identity = step.request;
        requestID = dispatch.posts.filter(
          (post) => post.generation === identity.generation && post.route === identity.route
        )[identity.ordinal - 1]?.sequence;
        if (requestID === undefined)
          throw new Error(`No arrived HTTP request for ${formatOrderStep(step)}`);
      }
      switch (step.event) {
        case "accept":
          if (!dispatch.commitAccept(requestID)) throw new Error("No held accept to commit");
          break;
        case "answer":
          if (!dispatch.answerAccept(requestID)) throw new Error("No committed accept answer");
          break;
        case "recover":
          if (!dispatch.answerRecover(requestID)) throw new Error("No held recover answer");
          break;
        case "reply":
          if (requestID === undefined || !dispatch.commitReply(requestID))
            throw new Error("No held reply/receipt to commit");
          break;
        case "reply-answer":
          if (requestID === undefined || !dispatch.answerReply(requestID))
            throw new Error("No committed reply/receipt answer");
          break;
        case "stop-answer":
          if (!dispatch.answerStop()) throw new Error("No live stopped stream answer");
          break;
        case "restart":
          dispatch.restartProcess();
          await driver.restart();
          break;
        case "pass":
          await driver.recoverPass(step.occurrence);
          break;
        case "command-start":
          await driver.commandStart();
          break;
        case "command-result":
          await driver.commandResult();
          break;
        case "handoff-complete":
          await driver.hostHandoffComplete();
          break;
        default:
          await driver[step.event]();
      }
      await driver.flush();
      invariant();
      if (driver.relayAckCommitted)
        throw new Error("The broker-observed relay ACK committed before the finite prefix ended");
      prefix.push(step);
    }
    dispatch.loseStopAnswers();
    if (driver.withdrawn) await driver.expireStopAnswerWindow();
    await driver.flush();
    invariant();
    // No artificial pass limit: the driver reports a fixed point, not elapsed time.
    for (;;) {
      const released = dispatch.releaseNext();
      await driver.flush();
      invariant();
      const advanced = await driver.settle();
      await driver.flush();
      invariant();
      if (!released && !advanced && dispatch.pending === 0) break;
    }
    const expected = expectedOutcome(order, host, kind, mode);
    const actual = observed();
    if (!isDeepStrictEqual(actual, expected.expect))
      throw new Error(
        `outcome ${expected.key}\nexpected ${JSON.stringify(expected.expect)}\nobserved ${JSON.stringify(actual)}`
      );
    return { key: expected.key, observed: actual };
  } catch (error) {
    const before = prefix.length === order.length ? prefix.slice(0, -1) : prefix;
    const cell = cellBefore(before, step, host, kind, mode);
    throw new Error(
      `${host}/${kind}/${mode} order [${order.map(formatOrderStep).join(" → ")}]\nevent ${formatOrderStep(step)}; state before ${cell.state}; cell ${cell.key}\n${cell.outcome}\nobserved ${JSON.stringify(observed())}\n${error instanceof Error ? error.message : String(error)}`,
      { cause: error }
    );
  } finally {
    await driver.close();
  }
}

/** Print once per variant; exact path counts do not claim those paths were all executed. */
export function orderSummary(generated: GeneratedOrders, ordersRun?: bigint | number): string {
  const work =
    ordersRun === undefined
      ? `${generated.count} orders generated (not iterated)`
      : `${ordersRun} orders run of ${generated.count}`;
  return [
    `${generated.host}/${generated.kind}/${generated.mode}: ${work}; ${generated.graph.length} reference states; graph/count ${generated.buildMs.toFixed(2)} ms`,
    "Bounds: initial frame 1; live redelivery 1 per generation; restart 1; passes 1 before and 2 after restart; Stop 1; each native/command effect gate 1; each request commit/answer 1.",
    ...generated.excluded.map(
      (rule) => `${rule.key}: ${rule.count} rejected causal extensions — ${rule.reason}`
    ),
  ].join("\n");
}
