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
  modelStateName,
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
/** Relay text is deliberately stale; only Dispatch's accepted body may reach the host. */
export const ATTEMPT_BODY = { plain: "A person's Send", command: "/example" } as const;
export const ATTEMPT_FRAME_BODY = {
  plain: "A stale relay copy of the Send",
  command: "/wrong-frame-command",
} as const;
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
  readonly parent?: OrderGraphNode | undefined;
  readonly via?: OrderStep | undefined;
}
export interface GeneratedOrders extends OrderVariant {
  /** Lazy and exhaustive: equivalent outcomes or reference states never deduplicate paths. */
  readonly orders: Iterable<AttemptOrder>;
  readonly count: bigint;
  readonly excluded: readonly ExcludedOrders[];
  /** The state before the initial frame; its one edge is that frame. */
  readonly root: OrderGraphNode;
  readonly graph: readonly OrderGraphNode[];
  readonly buildMs: number;
}

/** Claude has two handoff modes and the other hosts one; refuse any other pairing. */
function orderVariant(
  host: AttemptHost,
  kind: AttemptKind,
  mode: AttemptHandoffMode
): OrderVariant {
  if (!handoffModesFor(host).includes(mode))
    throw new Error(`Invalid handoff mode ${host}/${mode}`);
  return { host, kind, mode };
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
  const started = performance.now();
  const variant = orderVariant(host, kind, mode);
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
    root,
    graph: [...memo.values()],
    buildMs: performance.now() - started,
  };
}

/** One link of a prefix chain: the state an order leaves and the step it takes there. */
export interface OrderPrefixLink {
  readonly parent?: OrderGraphNode | undefined;
  readonly via?: OrderStep | undefined;
}

/**
 * The order that reaches `node`, following `link` back to the root. The default link
 * is the node's own first-visit parent; the covers pass breadth-first parents.
 */
export function witnessOrder(
  node: OrderGraphNode,
  link: (node: OrderGraphNode) => OrderPrefixLink = (node) => node
): AttemptOrder {
  const order: OrderStep[] = [];
  for (
    let cursor = link(node);
    cursor.parent !== undefined && cursor.via !== undefined;
    cursor = link(cursor.parent)
  )
    order.push(cursor.via);
  return order.reverse();
}

export type DispatchRoute = "accept" | "recover" | "written" | "reply" | "stop-answer";
/** A JSON object. The fields this fake reads are named, so a reader under
 *  `noPropertyAccessFromIndexSignature` takes them by name. */
interface JsonObject {
  [key: string]: unknown;
  actor?: unknown;
  attempt?: unknown;
  body?: unknown;
  command_outcome?: unknown;
  error?: unknown;
  id?: unknown;
  withdrawn?: unknown;
}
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
  readonly commandResult: string | null;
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
  /** Negative control: corrupt wire text without changing Dispatch's stored accepted body. */
  acceptedBody: string | undefined;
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
  #commandResult: string | null = null;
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
          match[1] === undefined ||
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
        body: this.acceptedBody ?? this.body,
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
        if (request.body.command_outcome === "ran") this.#commandResult = body;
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
      if (request.body.command_outcome === "ran") this.#commandResult = request.body.body as string;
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
      commandResult: this.#commandOutcome === "ran" ? this.#commandResult : null,
    };
  }
}

/**
 * A thin adapter over the host's REAL state store, attempt owner and DispatchClient.
 * Keep one state directory across restart, but instantiate a new runtime/client.
 * `frame`, `redeliver`, `stop` and `restart` enqueue work and return at the next external gate;
 * they must not await an HTTP answer this runner is holding. `flush` drains tracked
 * runnable host tasks to their next boundary, without sleeps or unbounded polling.
 * After each step's flush the runner compares every operation that has arrived at Dispatch,
 * named by generation, route and ordinal (the Stop's stream answer among them), with what the
 * reference's prefix has arrived: a request sent early or extra fails at the step it follows.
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
 * and starts the new process as the host starts it: Oh My Pi's start runs its startup
 * recovery, and the other hosts restore only. It must neither redeliver nor call the public
 * recovery entry. Those are separate controls, allowing Stop before the first new pass and
 * overlapping new passes.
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
  /** Actual text at every native prompt or command boundary, cumulative across restart. */
  readonly nativeInputs: readonly string[];
  /** Read the real session store's saved withdrawal, including before Dispatch records it. */
  readonly withdrawn: boolean;
  frame(): Promise<void>;
  /** Deliver the same attempt under a new envelope, without resetting its owner or store. */
  redeliver(): Promise<void>;
  stop(): Promise<void>;
  write(): Promise<void>;
  /** Write the held Send's tagged row, then restart without notifying the plugin of the write.
   *  Only the Claude bridge and Oh My Pi enumerate this crash point. */
  unsavedWrite?(): Promise<void>;
  /** Release the real frame's native handoff return, separately from its transcript row. */
  hostHandoffComplete(): Promise<void>;
  commandStart(): Promise<void>;
  commandResult(): Promise<void>;
  restart(): Promise<void>;
  /**
   * Call the host's public recovery entry (its heartbeat pass) once, even while another pass
   * runs: the host's own guard decides whether this pass coalesces into the earlier one.
   */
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

/**
 * Run one order and fail at the first broken cell, always disposing the host runtime. After
 * each step, what has arrived at Dispatch must be what the reference's prefix has arrived.
 */
export async function runOrder(order: AttemptOrder, driver: HostDriver): Promise<OrderResult> {
  const { host, kind, mode, dispatch } = driver;
  const variant = { host, kind, mode };
  const prefix: OrderStep[] = [];
  let step: OrderStep = { event: "frame", generation: 0, occurrence: 1 };
  let reference = initialOrderState();
  /** Each operation the reference's prefix has arrived, as generation/route/ordinal. */
  const referenceArrivals = new Set<string>();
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
    for (const input of driver.nativeInputs) {
      if (input !== dispatch.body)
        throw new Error(
          `native host input ${JSON.stringify(input)} differs from the accepted body ${JSON.stringify(dispatch.body)}`
        );
    }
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
        case "unsaved-write":
          if (driver.unsavedWrite === undefined)
            throw new Error("The host has no unsaved-write gate");
          dispatch.restartProcess();
          await driver.unsavedWrite();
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
      reference = advanceOrderState(reference, step, variant);
      for (const { id } of reference.requests)
        referenceArrivals.add(`${id.generation}/${id.route}/${id.ordinal}`);
      if (reference.stopAnswerPending)
        referenceArrivals.add(`${reference.stopGeneration}/stop-answer/1`);
      const ordinals = new Map<string, number>();
      const arrived = dispatch.posts
        .map((post) => {
          const slot = `${post.generation}/${post.route}`;
          const ordinal = (ordinals.get(slot) ?? 0) + 1;
          ordinals.set(slot, ordinal);
          return `${slot}/${ordinal}`;
        })
        .sort();
      const expected = [...referenceArrivals].sort();
      if (!isDeepStrictEqual(arrived, expected))
        throw new Error(
          `arrived at Dispatch [${arrived.join(", ")}], where the reference's prefix has arrived [${expected.join(", ")}]`
        );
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
    if (!driver.relayAckCommitted) throw new Error("No final broker-observed relay ACK");
    const expected = expectedOutcome(order, host, kind, mode, reference);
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
    "Bounds: initial frame 1; live redelivery 1 per generation; restart 1 (including a tagged write whose save death interrupts, on Claude's bridge and Oh My Pi); passes 1 before and 2 after restart; Stop 1; each native/command effect gate 1; each request commit/answer 1.",
    ...generated.excluded.map(
      (rule) => `${rule.key}: ${rule.count} rejected causal extensions — ${rule.reason}`
    ),
  ].join("\n");
}

/** One order as the failure messages print it. */
export function formatOrder(order: AttemptOrder): string {
  return order.map(formatOrderStep).join(" → ");
}

/** Build an order from printed step labels, rejecting the first disallowed extension. */
export function labelledOrder(variant: OrderVariant, labels: readonly string[]): AttemptOrder {
  let state = initialOrderState();
  const order: OrderStep[] = [];
  for (const label of labels) {
    const step = nextOrderSteps(state, variant).steps.find(
      (next) => formatOrderStep(next) === label
    );
    if (step === undefined)
      throw new Error(`${label} is no allowed step after [${formatOrder(order)}]`);
    order.push(step);
    state = advanceOrderState(state, step, variant);
  }
  return order;
}

/** The two covers take every target of their kind; a random selection is a seeded sample. */
export interface CoverSelection extends OrderVariant {
  /** `transition-cover` targets every reference-DAG edge; `cell-cover` every reached `/order` cell. */
  readonly selection: "transition-cover" | "cell-cover";
  /** Complete orders for `runOrder`, each starting with the initial frame. */
  readonly orders: readonly AttemptOrder[];
  /** Wall time of the cover alone; the graph's own is `GeneratedOrders.buildMs`. */
  readonly buildMs: number;
}
export interface RandomSelection extends OrderVariant {
  readonly selection: "random";
  readonly seed: number;
  /** `orders[index]` is `randomOrder(variant, seed, index)`. */
  readonly orders: readonly AttemptOrder[];
  readonly buildMs: number;
}
export type OrderSelection = CoverSelection | RandomSelection;
export interface RandomOrderOptions {
  /** An unsigned 32-bit integer, which the host test prints. */
  readonly seed: number;
  readonly count: number;
}
export interface CoverageCount {
  readonly covered: number;
  readonly total: number;
}
export interface OrderCoverage {
  readonly orders: number;
  readonly steps: number;
  readonly longest: number;
  readonly transitions: CoverageCount;
  /** Reference states, the root before the initial frame included. */
  readonly states: CoverageCount;
  readonly cells: CoverageCount;
}

/** The `/order` table cell an edge takes: the table state it leaves and the event it runs. */
function orderCell(state: OrderModelState, step: OrderStep): string {
  return `${modelStateName(state)}/${step.event}/order`;
}

/** `items[index]` at an index its caller has bounded; a miss is a defect of this file. */
function at<T>(items: readonly T[], index: number): T {
  const item = items[index];
  if (item === undefined) throw new RangeError(`index ${index} is outside ${items.length} items`);
  return item;
}

/** Walk `order` through the graph from its root, handing each edge it takes to `take`. */
function follow(
  generated: GeneratedOrders,
  order: AttemptOrder,
  take: (node: OrderGraphNode, index: number) => void
): OrderGraphNode {
  if (order.length === 0) throw new Error("An empty order has no initial frame");
  let node = generated.root;
  for (const [position, step] of order.entries()) {
    let index = node.edges.findIndex((edge) => edge.step === step);
    if (index < 0) index = node.edges.findIndex((edge) => isDeepStrictEqual(edge.step, step));
    if (index < 0)
      throw new Error(
        `${generated.host}/${generated.kind}/${generated.mode}: ${formatOrderStep(step)} is no allowed step after [${formatOrder(order.slice(0, position))}]`
      );
    take(node, index);
    node = at(node.edges, index).target;
  }
  return node;
}

/**
 * A greedy path cover of the targets `ids` gives each edge. Take the first edge, in
 * breadth-first order, whose target no order has taken; reach it by a shortest prefix;
 * extend through the first successor edge that takes a new target; stop when none does.
 * Each order takes at least one new target, and the loop leaves no state while one of
 * its edges' targets is untaken, so the orders together take every target.
 */
function greedyCover(
  generated: GeneratedOrders,
  selection: CoverSelection["selection"],
  ids: ReadonlyMap<OrderGraphNode, readonly number[]>,
  targets: number,
  started: number
): CoverSelection {
  const links = new Map<OrderGraphNode, OrderPrefixLink>([[generated.root, {}]]);
  const nodes = [generated.root];
  for (let position = 0; position < nodes.length; position++) {
    const node = at(nodes, position);
    for (const edge of node.edges) {
      if (links.has(edge.target)) continue;
      links.set(edge.target, { parent: node, via: edge.step });
      nodes.push(edge.target);
    }
  }
  if (nodes.length !== generated.graph.length)
    throw new Error(
      `${generated.host}/${generated.kind}/${generated.mode}: the breadth-first walk reached ${nodes.length} of ${generated.graph.length} reference states`
    );
  const idsOf = (node: OrderGraphNode): readonly number[] => {
    const found = ids.get(node);
    if (found === undefined) throw new Error("A cover reached a state outside its graph");
    return found;
  };
  const taken = new Uint8Array(targets);
  const take = (node: OrderGraphNode, index: number): void => {
    taken[at(idsOf(node), index)] = 1;
  };
  const untaken = (node: OrderGraphNode): number => idsOf(node).findIndex((id) => taken[id] === 0);
  const orders: AttemptOrder[] = [];
  for (const node of nodes) {
    for (let index = untaken(node); index >= 0; index = untaken(node)) {
      const order = [
        ...witnessOrder(node, (state) => links.get(state) ?? {}),
        at(node.edges, index).step,
      ];
      let cursor = follow(generated, order, take);
      for (let next = untaken(cursor); next >= 0; next = untaken(cursor)) {
        take(cursor, next);
        const edge = at(cursor.edges, next);
        order.push(edge.step);
        cursor = edge.target;
      }
      orders.push(order);
    }
  }
  const { host, kind, mode } = generated;
  return { host, kind, mode, selection, orders, buildMs: performance.now() - started };
}

/** Complete orders that together take every edge of the variant's reference DAG. */
export function transitionCover(generated: GeneratedOrders): CoverSelection {
  const started = performance.now();
  let transitions = 0;
  const ids = new Map(
    generated.graph.map((node) => [node, node.edges.map(() => transitions++)] as const)
  );
  return greedyCover(generated, "transition-cover", ids, transitions, started);
}

/** Complete orders that together take every `/order` cell the variant's DAG reaches. */
export function cellCover(generated: GeneratedOrders): CoverSelection {
  const started = performance.now();
  const cells = new Map<string, number>();
  const ids = new Map(
    generated.graph.map(
      (node) =>
        [
          node,
          node.edges.map((edge) => {
            const cell = orderCell(node.state, edge.step);
            const id = cells.get(cell) ?? cells.size;
            cells.set(cell, id);
            return id;
          }),
        ] as const
    )
  );
  return greedyCover(generated, "cell-cover", ids, cells.size, started);
}

const UINT32 = 2 ** 32;
function uint32(name: string, value: number): number {
  if (!Number.isInteger(value) || value < 0 || value >= UINT32)
    throw new RangeError(`${name} ${value} is not an unsigned 32-bit integer`);
  return value;
}
/** murmur3's 32-bit finalizer, a bijection on unsigned 32-bit integers. */
function mix32(value: number): number {
  let word = value >>> 0;
  word = Math.imul(word ^ (word >>> 16), 0x85ebca6b);
  word = Math.imul(word ^ (word >>> 13), 0xc2b2ae35);
  return (word ^ (word >>> 16)) >>> 0;
}
/**
 * Mulberry32 from a state that mixes the seed and the index, so order `index` needs
 * no draw of an earlier order. `below(options)` is exactly uniform on 0..options-1:
 * it rejects the top `2^32 mod options` words.
 */
function draws(seed: number, index: number): (options: number) => number {
  let state = mix32(mix32(seed) ^ Math.imul(index, 0x9e3779b9));
  const word = (): number => {
    state = (state + 0x6d2b79f5) | 0;
    let mixed = Math.imul(state ^ (state >>> 15), state | 1);
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61);
    return (mixed ^ (mixed >>> 14)) >>> 0;
  };
  return (options) => {
    const limit = UINT32 - (UINT32 % options);
    for (;;) {
      const drawn = word();
      if (drawn < limit) return drawn % options;
    }
  };
}

/**
 * Rebuild random order `index` of `seed`: a full order, a walk from the initial state over
 * `nextOrderSteps` that takes the initial frame, then one next step drawn uniformly at each
 * state, until the model offers none. The bounds make every such walk finite.
 */
export function randomOrder(variant: OrderVariant, seed: number, index: number): AttemptOrder {
  const checked = orderVariant(variant.host, variant.kind, variant.mode);
  const below = draws(uint32("seed", seed), uint32("index", index));
  let state = initialOrderState();
  const order: OrderStep[] = [];
  for (;;) {
    const { steps } = nextOrderSteps(state, checked);
    if (steps.length === 0) return order;
    const step = at(steps, below(steps.length));
    order.push(step);
    state = advanceOrderState(state, step, checked);
  }
}

/** `count` random orders of `seed`; order `index` replays alone through `randomOrder`. */
export function randomOrders(
  variant: OrderVariant,
  { seed, count }: RandomOrderOptions
): RandomSelection {
  const started = performance.now();
  const checked = orderVariant(variant.host, variant.kind, variant.mode);
  uint32("seed", seed);
  const orders = Array.from({ length: uint32("count", count) }, (_, index) =>
    randomOrder(checked, seed, index)
  );
  return {
    ...checked,
    selection: "random",
    seed,
    orders,
    buildMs: performance.now() - started,
  };
}

/** Name selected order `index` for a failure message, with the call that replays it. */
export function formatSelectedOrder(selection: OrderSelection, index: number): string {
  const order = selection.orders[index];
  if (order === undefined)
    throw new RangeError(
      `${selection.selection} has no order ${index} of ${selection.orders.length}`
    );
  const { host, kind, mode } = selection;
  const [name, replay] =
    selection.selection === "random"
      ? [
          `random seed ${selection.seed}`,
          `randomOrder(${JSON.stringify({ host, kind, mode })}, ${selection.seed}, ${index})`,
        ]
      : [
          selection.selection,
          `${selection.selection === "transition-cover" ? "transitionCover" : "cellCover"}(ordersFor("${host}", "${kind}", "${mode}")).orders[${index}]`,
        ];
  return `${host}/${kind}/${mode} ${name} order ${index} of ${selection.orders.length}; replay ${replay}\n[${formatOrder(order)}]`;
}

/** What `orders` take of the variant's graph; refuses a step the graph does not allow. */
export function orderCoverage(
  generated: GeneratedOrders,
  orders: readonly AttemptOrder[]
): OrderCoverage {
  const transitions = new Set<object>();
  const states = new Set<OrderGraphNode>();
  const cells = new Set<string>();
  let steps = 0;
  let longest = 0;
  for (const order of orders) {
    states.add(generated.root);
    follow(generated, order, (node, index) => {
      const edge = at(node.edges, index);
      transitions.add(edge);
      states.add(edge.target);
      cells.add(orderCell(node.state, edge.step));
    });
    steps += order.length;
    longest = Math.max(longest, order.length);
  }
  let total = 0;
  const reached = new Set<string>();
  for (const node of generated.graph) {
    total += node.edges.length;
    for (const edge of node.edges) reached.add(orderCell(node.state, edge.step));
  }
  return {
    orders: orders.length,
    steps,
    longest,
    transitions: { covered: transitions.size, total },
    states: { covered: states.size, total: generated.graph.length },
    cells: { covered: cells.size, total: reached.size },
  };
}

/** Print once per selection a host test runs: what it takes of the graph, and its build time. */
export function selectionSummary(generated: GeneratedOrders, selection: OrderSelection): string {
  const { host, kind, mode } = selection;
  if (generated.host !== host || generated.kind !== kind || generated.mode !== mode)
    throw new Error(
      `A ${host}/${kind}/${mode} selection summarized against the ${generated.host}/${generated.kind}/${generated.mode} graph`
    );
  const coverage = orderCoverage(generated, selection.orders);
  const name =
    selection.selection === "random" ? `random seed ${selection.seed}` : selection.selection;
  const share = ({ covered, total }: CoverageCount): string => `${covered}/${total}`;
  return `${host}/${kind}/${mode} ${name}: ${coverage.orders} orders, ${coverage.steps} steps, longest ${coverage.longest}; transitions ${share(coverage.transitions)}, states ${share(coverage.states)}, cells ${share(coverage.cells)}; built in ${selection.buildMs.toFixed(2)} ms`;
}
