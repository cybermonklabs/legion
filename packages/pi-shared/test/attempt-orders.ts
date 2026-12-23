import { isDeepStrictEqual } from "node:util";
import type { AgentStreamInterruptAnswer } from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { executeDispatchTool } from "@legion/envoy-client/dispatch-execute";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { keyedLayer } from "@legion/envoy-client/test/keyed-layer";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import {
  type AttemptExpectation,
  type AttemptHandoffMode,
  type AttemptHost,
  type AttemptKind,
  type AttemptOrder,
  type AttemptOutcomeExpectation,
  advanceOrderState,
  answersOutcome,
  cellBefore,
  expectedOutcome,
  formatOrderStep,
  handoffModesFor,
  initialOrderState,
  modelExpectation,
  modelStateName,
  nextOrderSteps,
  ORDER_DRIVERS,
  type OrderModelState,
  type OrderStep,
  type OrderVariant,
  orderArrivals,
  orderStateKey,
  type SessionAnswerCommand,
} from "./attempt-table";

export type {
  AttemptHandoffMode,
  AttemptHost,
  AttemptKind,
  AttemptOrder,
  OrderStep,
  SessionAnswerCommand,
} from "./attempt-table";
export const ATTEMPT_MESSAGE_ID = "00000000-0000-4000-8000-000000000001";
export const ATTEMPT_SESSION_ID = "attempt-order-session";
/** Relay text is deliberately stale; only Dispatch's accepted body may reach the host. */
export const ATTEMPT_BODY = { plain: "A person's Send", command: "/example" } as const;
export const ATTEMPT_FRAME_BODY = {
  plain: "A stale relay copy of the Send",
  command: "/wrong-frame-command",
} as const;
const timestamp = "2026-09-30T00:00:00Z";
/** Where every client of an order reaches the fake, and the fixture's token, never a credential. */
const ORDER_DISPATCH_URL = "http://dispatch.test";
const orderToken = fixtureSecret("ord");
/** What the agent writes back when it answers the Send itself (`HostDriver.agentReply`). */
export const AGENT_REPLY_BODY = "The agent's own answer to the Send";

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

export type DispatchRoute =
  | "accept"
  | "recover"
  | "written"
  | "reply"
  | "stop-answer"
  | "agent-reply";
/** The route each POST path of the message is, by its version and last segment: the accept and
 *  the reply are /api/v1 routes, and the recovery and the write receipt are /api/v2 rows. */
const POSTED_ROUTES: Readonly<
  Record<string, Extract<DispatchRoute, "accept" | "recover" | "written" | "reply"> | undefined>
> = {
  "v1 accept": "accept",
  "v2 recover": "recover",
  "v2 write-receipts": "written",
  "v1 reply": "reply",
};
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
  withdrawn_attempts?: unknown;
}
type StopAnswer = Extract<AgentStreamInterruptAnswer, { outcome: "stopped" }>;
interface HttpAnswer {
  readonly status: number;
  readonly body: JsonObject;
}
interface HeldRequest {
  readonly sequence: number;
  readonly route: DispatchRoute;
  readonly generation: number;
  /** The attempt the request's path or body names; a stopped answer names none (0). */
  readonly attempt: number;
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
  /** The attempt the request names: Dispatch may store a body reply on a later one. */
  readonly attempt: number;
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
  readonly writeReceipt: "written" | "taken" | "none";
  readonly commandResult: string | null;
  readonly stored: "none" | "withdrawn" | "stop-error" | "reply" | "refusal";
  readonly commandOutcome: "ran" | "refused" | "not_sent" | null;
}
/** One delivery attempt of the message, as a row of `message_deliveries` holds it. */
interface AttemptRecord {
  readonly attempt: number;
  readonly sessionID: string;
  /** The mode the attempt was sent in: the person's Send steers, and their retry is an Aside. */
  readonly delivery: "steer" | "aside";
  accepted: boolean;
  /** `taken`: the host reported the Send taken (`taken` in the write receipt's body) and its
   *  written receipt has not come yet. */
  writeReceipt: "pending" | "taken" | "written" | null;
  writtenAt: string | null;
  withdrawn: boolean;
  error: string | null;
  reply: JsonObject | undefined;
  readonly followUps: Map<string, JsonObject>;
  commandOutcome: DispatchObservation["commandOutcome"];
  commandResult: string | null;
}
function attemptRecord(
  attempt: number,
  sessionID: string,
  delivery: AttemptRecord["delivery"]
): AttemptRecord {
  return {
    attempt,
    sessionID,
    delivery,
    accepted: false,
    writeReceipt: null,
    writtenAt: null,
    withdrawn: false,
    error: null,
    reply: undefined,
    followUps: new Map(),
    commandOutcome: null,
    commandResult: null,
  };
}
/** `stoppedBeforeCommand` in `sessionanswers/commands.go`: an older host's stopped receipt. */
const STOPPED_BEFORE_COMMAND =
  "The message was not sent: this session closed before the command ran.";
/** `commandWaitingSuffix` in `sessionanswers/commands.go`: Claude Code's notice of a command still
 *  running, whose output follows as a follow-up reply. */
const COMMAND_WAITING_SUFFIX =
  " is still running: it waits for the turn this session is in, or for an answer at the session's own terminal. Its output follows in another reply.";
/**
 * `legacyReplyOutcome` in `sessionanswers/commands.go`: the outcome a host reply's words show of
 * the command `head` names, or null where they show none. Its rules for a shell line and for
 * `/model`, `/effort`, `/session` and `/compact` read no command these orders send, and are left
 * out.
 */
export function legacyReplyOutcome(
  head: string,
  reply: string
): "ran" | "refused" | "not_sent" | null {
  if (
    reply === STOPPED_BEFORE_COMMAND ||
    reply === "The message was not sent: this session is no longer the one open here."
  )
    return "not_sent";
  const refusedOutput = "Your command ran, and Dispatch refused its output: ";
  if (reply.startsWith(refusedOutput) && reply.length > refusedOutput.length) return "ran";
  if (
    head === "/" &&
    reply ===
      "This message was not run: the mod could not command.run: claude-envoy: $.command.run takes { command, args? } (the command's name without the slash)"
  )
    return "refused";
  const notRun = `${head} was not run: `;
  const request = `${notRun}the mod request `;
  if (
    reply === `${notRun}the mod link is closed` ||
    reply === `${notRun}the mod link closed before the request was sent` ||
    (reply.startsWith(request) &&
      /^[a-z.-]+ was not sent before its [0-9]+ ms timeout$/.test(reply.slice(request.length)))
  )
    return "not_sent";
  if (
    reply.startsWith(`${notRun}the mod did not answer `) ||
    reply === `${notRun}the mod link closed before the mod answered`
  )
    return null;
  if (
    reply === `${head} runs only in the session's own terminal; nothing was sent.` ||
    (reply.startsWith(notRun) && reply !== notRun)
  )
    return "refused";
  if (reply === `${head} ran in this session and printed nothing.`) return "ran";
  return null;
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
 *
 * The message has one attempt, and a second after the person's retry (`openRetry`), an Aside to
 * the same session. Dispatch accepts one attempt of a message, and only its latest one
 * (`acceptDeliveryAs`). A body follow-up naming attempt 1 with no command outcome, the earlier
 * CLI's request, moves off attempt 1 to the session's later attempt where the session cannot
 * answer attempt 1 (`answerMessageDelivery`); every other reply is judged on the attempt it names.
 * A stopped answer withdraws the attempt each entry names, and the newest one at the press for an
 * entry that names none (`recordWithdrawals`).
 * The retry's requests, and the agent's own (`agentFetch`), are answered at arrival. The
 * session's answers list (`GET /api/v1/agents/{session}/answers`) reads the message's command
 * outcome as `itemRows` in sessionanswers.go does, and the message's conversation
 * (`GET /api/v1/messages/{id}`) shows each attempt as Dispatch holds it (`readableThreadAs`).
 */
export class FakeDispatch {
  readonly messageID: string;
  readonly sessionID: string;
  readonly attempt: number;
  readonly body: string;
  readonly posts: DispatchPost[] = [];
  /** Each handoff record and clear the session asked for, in the order it asked, as `record
   *  <attempt>` or `clear <attempt>`. */
  readonly handoffs: string[] = [];
  /** A request from a dead runtime is a driver/process-isolation failure. */
  failure: Error | undefined;
  #generation = 0;
  #stopWindowClosed = false;
  #held: HeldRequest[] = [];
  /** The message's attempts, oldest first: the person's Send, then their retry. */
  readonly #attempts: AttemptRecord[];
  /** How many attempts there were when the person pressed Stop (`pressStop`). */
  #pressed: number | undefined;
  #arrivalWaiters: { route: DispatchRoute; count: number; resolve: () => void }[] = [];
  /** The last reply id this Dispatch made (`nextReplyID`): the message's own id holds 1. */
  #replyIDs = 1;

  constructor(options: FakeDispatchOptions = {}) {
    this.messageID = options.messageID ?? ATTEMPT_MESSAGE_ID;
    this.sessionID = options.sessionID ?? ATTEMPT_SESSION_ID;
    this.attempt = options.attempt ?? 1;
    this.body = options.body ?? "A person's Send";
    this.#attempts = [attemptRecord(this.attempt, this.sessionID, "steer")];
  }

  /** A reply id no other reply of this Dispatch holds, a first reply's and a follow-up's alike,
   *  whatever the attempt: the message id's form with the next count. */
  #nextReplyID(): string {
    this.#replyIDs++;
    return `00000000-0000-4000-8000-${String(this.#replyIDs).padStart(12, "0")}`;
  }

  get generation(): number {
    return this.#generation;
  }
  /** The replies posted with a body or an error, the agent's own among them. */
  get replyPosts(): number {
    return this.posts.filter(
      (post) =>
        (post.route === "reply" || post.route === "agent-reply") &&
        (typeof post.body.body === "string" || typeof post.body.error === "string")
    ).length;
  }
  get bodyPosts(): number {
    return this.posts.filter(
      (post) =>
        (post.route === "reply" || post.route === "agent-reply") &&
        typeof post.body.body === "string"
    ).length;
  }
  get pending(): number {
    return this.#held.filter((request) => !request.released).length;
  }
  /** Whether Dispatch holds the first attempt withdrawn. */
  get withdrawn(): boolean {
    return this.#attempts[0]?.withdrawn === true;
  }
  /** The attempts Dispatch holds withdrawn. */
  get withdrawnAttempts(): readonly number[] {
    return this.#attempts.filter((record) => record.withdrawn).map((record) => record.attempt);
  }
  /** The message's one accepted attempt, if any. */
  get acceptedAttempt(): number | undefined {
    return this.#accepted()?.attempt;
  }
  /** The attempts of the message, oldest first. */
  get attempts(): readonly number[] {
    return this.#attempts.map((record) => record.attempt);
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

  /** The fetch of the plugin's own Dispatch client in this process generation. */
  get fetch(): typeof fetch {
    return this.#fetchOf("plugin");
  }
  /** The fetch of the agent's own `dispatch` command in this process generation: its replies
   *  are the agent's (`agent-reply`), which Dispatch answers at arrival. */
  get agentFetch(): typeof fetch {
    return this.#fetchOf("agent");
  }

  #fetchOf(source: "plugin" | "agent"): typeof fetch {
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
        if (request.method === "GET") return this.#read(url);
        if (request.method !== "POST")
          return Response.json(
            { code: "NOT_FOUND", error: "Unknown delivery route" },
            { status: 404 }
          );
        // A session that keeps records asks for a handoff record before each hand-over and clears
        // the record of a Send its host refused having written nothing. Dispatch answers each at
        // once, holding no request of it, and keeps the order it got them in (`handoffs`).
        const handoff =
          /^\/api\/v2\/messages\/([^/]+)\/deliveries\/([^/]+)\/(handoffs|handoff-clears)$/.exec(
            url.pathname
          );
        if (handoff !== null) {
          this.handoffs.push(`${handoff[3] === "handoffs" ? "record" : "clear"} ${handoff[2]}`);
          return Response.json({
            message_id: decodeURIComponent(handoff[1] ?? ""),
            body: this.body,
            delivery: "steer",
          });
        }
        const match =
          /^\/api\/(v1|v2)\/messages\/([^/]+)\/(?:deliveries\/([^/]+)\/(accept|recover|write-receipts)|(reply))$/.exec(
            url.pathname
          );
        const route =
          match === null ? undefined : POSTED_ROUTES[`${match[1]} ${match[4] ?? match[5]}`];
        const named = match?.[3] === undefined ? undefined : Number(match[3]);
        if (
          match === null ||
          route === undefined ||
          match[2] === undefined ||
          decodeURIComponent(match[2]) !== this.messageID ||
          (named !== undefined && this.#record(named) === undefined)
        ) {
          return Response.json(
            { code: "MESSAGE_NOT_FOUND", error: "message delivery not found" },
            { status: 404 }
          );
        }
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
          (typeof body.attempt !== "number" ||
            !Number.isInteger(body.attempt) ||
            body.attempt < 1 ||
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
          route: source === "agent" && route === "reply" ? "agent-reply" : route,
          generation,
          attempt: named ?? (body.attempt as number),
          body,
          requiredReceipt: url.searchParams.get("write_receipt") === "required",
          followUp: url.searchParams.get("follow_up") === "true",
          resolve,
          committed: false,
          released: false,
        };
        if (route === "recover") held.answer = this.#recoverAnswer(held.attempt);
        this.#arrived(held);
        // Dispatch answers the retry's requests, and the agent's own, as they arrive.
        if (held.route === "agent-reply" || held.attempt !== this.attempt) {
          if (route === "accept") this.#commitAccept(held);
          else if (route !== "recover") this.#commitReply(held);
          this.#release(held);
        }
        return promise;
      },
      { judged: () => true }
    );
    return Object.assign(handler, { preconnect: globalThis.fetch.preconnect });
  }

  #record(attempt: number): AttemptRecord | undefined {
    return this.#attempts.find((record) => record.attempt === attempt);
  }
  #accepted(): AttemptRecord | undefined {
    return this.#attempts.find((record) => record.accepted);
  }

  /** The person retries the Send as an Aside: Dispatch opens the message's next attempt to the same
   *  session (`retryMessageDelivery`, `insertMessageDeliveryAttempt`), which its frame then
   *  carries. A retry in the same mode would repeat the first frame's dedupe key, which the
   *  stream and the host drop as a repeat (`DELIVERY_DUPLICATE_WINDOW_MS`). */
  openRetry(): number {
    const attempt = (this.#attempts.at(-1)?.attempt ?? this.attempt) + 1;
    this.#attempts.push(attemptRecord(attempt, this.sessionID, "aside"));
    return attempt;
  }
  /** The person presses Stop: the attempts there are now are the ones its answer can withdraw. */
  pressStop(): void {
    this.#pressed = this.#attempts.length;
  }

  #arrived(request: HeldRequest): void {
    this.#held.push(request);
    this.posts.push({
      sequence: request.sequence,
      route: request.route,
      generation: request.generation,
      attempt: request.attempt,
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
      attempt: 0,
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

  #attemptJson(record: AttemptRecord): JsonObject {
    return {
      accepted_as: record.accepted ? "user_turn" : null,
      accepted_at: record.accepted ? timestamp : null,
      attempt: record.attempt,
      created_at: timestamp,
      delivery: record.delivery,
      duplicate: false,
      envelope_id: null,
      error: record.error,
      message_id: this.messageID,
      reply_id: record.reply?.id ?? null,
      requested_by: { id: "person", kind: "user" },
      session_id: record.sessionID,
      state: record.reply !== undefined ? "sent" : record.error !== null ? "failed" : "pending",
      ...(record.writeReceipt === null ? {} : { write_receipt: record.writeReceipt }),
      ...(record.writtenAt === null ? {} : { written_at: record.writtenAt }),
      ...(record.withdrawn ? { withdrawn_at: timestamp } : {}),
    };
  }
  #acceptedAnswer(record: AttemptRecord): HttpAnswer {
    return {
      status: 200,
      body: {
        ...this.#attemptJson(record),
        body: this.body,
        ...(record.withdrawn || record.reply !== undefined || record.error !== null
          ? { answered: true }
          : {}),
      },
    };
  }
  /** `/recover` reads at arrival: this session's acceptance of the attempt, another attempt's
   *  acceptance (409 ACCEPT_ALREADY_ACCEPTED), or none (409 RECOVER_NO_ACCEPTANCE). */
  #recoverAnswer(attempt: number): HttpAnswer {
    const taken = this.#accepted();
    if (taken !== undefined && taken.attempt === attempt) return this.#acceptedAnswer(taken);
    if (taken !== undefined)
      return {
        status: 409,
        body: {
          code: "ACCEPT_ALREADY_ACCEPTED",
          error: `attempt ${taken.attempt} of this message was already accepted`,
        },
      };
    return {
      status: 409,
      body: {
        code: "RECOVER_NO_ACCEPTANCE",
        error: "this session has no acceptance of this attempt to recover",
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
    this.#commitAccept(request);
    return true;
  }
  /** One acceptance per message, of its latest attempt; a repeat of the accepted attempt's
   *  required-receipt accept answers 200 (`acceptDeliveryAs`). */
  #commitAccept(request: HeldRequest): void {
    const record = this.#record(request.attempt);
    if (record === undefined) throw new Error(`No attempt ${request.attempt} to accept`);
    const taken = this.#accepted();
    if (taken === record && request.requiredReceipt) request.answer = this.#acceptedAnswer(record);
    else if (taken !== undefined)
      request.answer = {
        status: 409,
        body: {
          code: "ACCEPT_ALREADY_ACCEPTED",
          error: `attempt ${taken.attempt} of this message was already accepted`,
        },
      };
    else if (record !== this.#attempts.at(-1))
      request.answer = {
        status: 409,
        body: {
          code: "ACCEPT_SUPERSEDED",
          error: `attempt ${record.attempt} is not this message's latest attempt`,
        },
      };
    else {
      record.accepted = true;
      record.writeReceipt = request.requiredReceipt ? "pending" : null;
      request.answer = this.#acceptedAnswer(record);
    }
    request.committed = true;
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

  /**
   * `recordWithdrawals`: each entry of `withdrawn` that names the message chooses one attempt of it
   * to this session that existed at the press: the attempt its `withdrawn_attempts` entry names, or
   * the newest such attempt where that entry is null or the answer carries no `withdrawn_attempts`.
   * Each chosen attempt is read once, however many entries chose it, and one the session already
   * answered with a reply or a command outcome is skipped.
   */
  #recordWithdrawals(answer: JsonObject): void {
    const ids = Array.isArray(answer.withdrawn) ? answer.withdrawn : [];
    const named = Array.isArray(answer.withdrawn_attempts) ? answer.withdrawn_attempts : undefined;
    const pressed = this.#attempts
      .slice(0, this.#pressed ?? this.#attempts.length)
      .filter((record) => record.sessionID === this.sessionID);
    const chosen = new Set<AttemptRecord>();
    for (const [index, id] of ids.entries()) {
      if (id !== this.messageID) continue;
      const attempt: unknown = named?.[index] ?? null;
      const record =
        attempt === null ? pressed.at(-1) : pressed.find((other) => other.attempt === attempt);
      if (record !== undefined) chosen.add(record);
    }
    for (const record of chosen) {
      if (record.reply === undefined && record.commandOutcome === null) record.withdrawn = true;
    }
  }

  #commitReply(request: HeldRequest): void {
    if (request.route === "stop-answer") {
      this.#recordWithdrawals(request.body);
      request.released = true;
      return;
    }
    request.committed = true;
    let record = this.#record(request.attempt);
    if (record === undefined) {
      request.answer = {
        status: 404,
        body: { code: "MESSAGE_NOT_FOUND", error: "message delivery not found" },
      };
      return;
    }
    const actor = (request.body.actor as { id?: unknown } | undefined)?.id;
    // Dispatch moves only the earlier CLI's request (`answerMessageDelivery`): a body follow-up
    // naming attempt 1 with no command outcome, where the session cannot answer attempt 1 because
    // a Stop withdrew it or it is another session's (this fake has no role holder, so no session
    // may answer another's attempt). It lands on the session's later attempt: its accepted one no
    // Stop withdrew, else its highest no Stop withdrew, else its highest. An error, a command
    // outcome, a reply without `follow_up` or one naming another attempt keeps its attempt.
    if (
      request.route !== "written" &&
      request.attempt === 1 &&
      request.followUp &&
      typeof request.body.body === "string" &&
      request.body.command_outcome === undefined &&
      (record.withdrawn || record.sessionID !== actor)
    ) {
      const later = this.#attempts.filter(
        (other) => other.sessionID === actor && other.attempt > 1
      );
      const open = later.filter((other) => !other.withdrawn);
      record = open.find((other) => other.accepted) ?? open.at(-1) ?? later.at(-1) ?? record;
    }
    if (record.sessionID !== actor) {
      request.answer = {
        status: 403,
        body: { code: "REPLY_FORBIDDEN", error: "session may act only on its own delivery" },
      };
      return;
    }
    if (
      request.route !== "written" &&
      request.body.command_outcome !== undefined &&
      (!record.accepted || !this.body.startsWith("/"))
    ) {
      request.answer = {
        status: 403,
        body: {
          code: "REPLY_FORBIDDEN",
          error:
            "command_outcome requires the original session of an accepted direct command Send or Aside",
        },
      };
      return;
    }
    // A recorded withdrawal is terminal even for a later body or a command outcome Dispatch takes:
    // as in `answerMessageDelivery`, a command outcome it would refuse is refused first.
    if (record.withdrawn && request.route !== "written") {
      request.answer = { status: 200, body: this.#attemptJson(record) };
      return;
    }
    if (request.route === "written") {
      if (!record.accepted)
        request.answer = {
          status: 403,
          body: {
            code: "ACCEPT_FORBIDDEN",
            error: "only the accepting session may confirm its transcript write",
          },
        };
      else {
        const { taken } = request.body;
        if (typeof taken !== "object" || taken === null) {
          record.writeReceipt = "written";
          record.writtenAt ??= timestamp;
        } else if (record.writeReceipt !== "written") record.writeReceipt = "taken";
        request.answer = this.#acceptedAnswer(record);
      }
    } else if (record.reply !== undefined) {
      const reply = record.reply;
      const body = request.body.body;
      const previous = typeof body === "string" ? record.followUps.get(body) : undefined;
      if (
        request.followUp &&
        typeof body === "string" &&
        body !== reply.body &&
        previous === undefined
      ) {
        const followUp = {
          ...reply,
          id: this.#nextReplyID(),
          body,
          in_reply_to: reply.id,
        };
        record.followUps.set(body, followUp);
        record.commandOutcome ??=
          (request.body.command_outcome as DispatchObservation["commandOutcome"]) ?? null;
        if (request.body.command_outcome === "ran") record.commandResult = body;
        request.answer = { status: 201, body: followUp };
      } else request.answer = { status: 200, body: { ...(previous ?? reply), duplicate: true } };
    } else if (typeof request.body.error === "string") {
      if (record.error === null) {
        record.error = request.body.error;
        record.commandOutcome =
          (request.body.command_outcome as DispatchObservation["commandOutcome"]) ?? null;
      }
      request.answer = { status: 200, body: this.#attemptJson(record) };
    } else {
      record.reply = {
        id: this.#nextReplyID(),
        body: request.body.body,
        author: { kind: "session", id: record.sessionID },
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
      record.error = null;
      record.commandOutcome ??=
        (request.body.command_outcome as DispatchObservation["commandOutcome"]) ?? null;
      if (request.body.command_outcome === "ran")
        record.commandResult = request.body.body as string;
      request.answer = { status: 201, body: record.reply };
    }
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

  /** What Dispatch holds of `attempt`, the first one unless named. */
  observation(attempt = this.attempt): DispatchObservation {
    const record = this.#record(attempt);
    if (record === undefined) throw new Error(`The message has no attempt ${attempt}`);
    let stored: DispatchObservation["stored"] = "none";
    if (record.withdrawn) stored = "withdrawn";
    else if (record.commandOutcome === "refused") stored = "refusal";
    else if (record.reply !== undefined) stored = "reply";
    else if (record.error !== null) stored = "stop-error";
    return {
      accepted: record.accepted,
      writeReceipt:
        record.writeReceipt === "written" || record.writeReceipt === "taken"
          ? record.writeReceipt
          : "none",
      stored,
      commandOutcome: record.commandOutcome,
      commandResult: record.commandOutcome === "ran" ? record.commandResult : null,
    };
  }

  /**
   * The command outcome the session's answers list reads (`itemRows`): the accepted attempt's
   * recorded outcome, else not sent where a Stop withdrew it before any reply or it holds the
   * older stopped receipt, else what its reply's words show (`legacyReplyOutcome`, through the
   * follow-up a waiting notice points to), else not known. With no accepted attempt, the latest
   * attempt the session took reads not sent where a Stop withdrew it before any reply, else not
   * known. A message that is no command reads none.
   */
  answersOutcome(): "ran" | "refused" | "not_sent" | "not_known" | undefined {
    const head = /^[/!]\S*/.exec(this.body)?.[0];
    if (head === undefined) return undefined;
    const withdrawn = (record: AttemptRecord): boolean =>
      record.withdrawn && record.reply === undefined && record.commandOutcome === null;
    const accepted = this.#attempts.find(
      (record) => record.accepted && record.sessionID === this.sessionID
    );
    if (accepted === undefined) {
      const taken = this.#attempts.filter((record) => record.sessionID === this.sessionID).at(-1);
      return taken !== undefined && withdrawn(taken) ? "not_sent" : "not_known";
    }
    if (accepted.commandOutcome !== null) return accepted.commandOutcome;
    if (accepted.error === STOPPED_BEFORE_COMMAND || withdrawn(accepted)) return "not_sent";
    const reply = typeof accepted.reply?.body === "string" ? accepted.reply.body : undefined;
    const replies =
      reply === `${head}${COMMAND_WAITING_SUFFIX}`
        ? [...accepted.followUps.values()].map((followUp) => String(followUp.body)).reverse()
        : reply === undefined
          ? []
          : [reply];
    for (const words of replies) {
      const outcome = legacyReplyOutcome(head, words);
      if (outcome !== null) return outcome;
    }
    return "not_known";
  }

  /** The two reads this Dispatch serves: the message's conversation (`#threadRead`) and the
   *  session's answers list, `GET /api/v1/agents/{session}/answers`, which holds the message. */
  #read(url: URL): Response {
    const thread = /^\/api\/v1\/messages\/([^/]+)$/.exec(url.pathname)?.[1];
    if (thread !== undefined) return this.#threadRead(decodeURIComponent(thread), url);
    if (url.pathname !== `/api/v1/agents/${encodeURIComponent(this.sessionID)}/answers`)
      return Response.json({ code: "NOT_FOUND", error: "Unknown read route" }, { status: 404 });
    const outcome =
      url.searchParams.get("command_outcomes") === "true" ? this.answersOutcome() : undefined;
    return Response.json({
      items: [
        {
          at: timestamp,
          author: { kind: "user", id: "person" },
          href: `/agents/${this.sessionID}`,
          id: this.messageID,
          kind: "message",
          owner: null,
          ref: null,
          relation: "sent_you_a_message",
          text: this.body,
          ...(outcome === undefined ? {} : { command_outcome: outcome }),
        },
      ],
      session_id: this.sessionID,
      since: timestamp,
      total: 1,
    });
  }

  /**
   * `GET /api/v1/messages/{id}?session=` (`readableThreadAs`): the conversation that message
   * `id` belongs to, read as the session the query names. It is the person's direct message
   * with each of its attempts as Dispatch holds it now, and every reply Dispatch stored in the
   * conversation, first replies and follow-ups, oldest first. As for any credential without the
   * person scope, a read that names no session is refused (400 SESSION_REQUIRED), and so is a
   * session that is not in the conversation: the message targets another session, and it
   * replied in none of it (403 THREAD_FORBIDDEN).
   */
  #threadRead(id: string, url: URL): Response {
    const replies = this.#attempts
      .flatMap((record) =>
        record.reply === undefined ? [] : [record.reply, ...record.followUps.values()]
      )
      .sort((first, second) => String(first.id).localeCompare(String(second.id)));
    if (id !== this.messageID && !replies.some((reply) => reply.id === id))
      return Response.json(
        { code: "MESSAGE_NOT_FOUND", error: "message not found" },
        { status: 404 }
      );
    const session = url.searchParams.get("session")?.trim() ?? "";
    if (session === "")
      return Response.json(
        {
          code: "SESSION_REQUIRED",
          error: "a direct conversation is read as a session in it: name yours in ?session=",
        },
        { status: 400 }
      );
    const replied = this.#attempts.some(
      (record) => record.reply !== undefined && record.sessionID === session
    );
    if (session !== this.sessionID && !replied)
      return Response.json(
        {
          code: "THREAD_FORBIDDEN",
          error: `session ${session} is not in this direct conversation`,
        },
        { status: 403 }
      );
    return Response.json({
      message: {
        author: { kind: "user", id: "person" },
        body: this.body,
        broadcast_id: null,
        created_at: timestamp,
        deleted_at: null,
        deleted_by: null,
        deliveries: this.#attempts.map((record) => this.#attemptJson(record)),
        edited_at: null,
        id: this.messageID,
        in_reply_to: null,
        issue_key: null,
        reply_block: null,
        target: `session:${this.sessionID}`,
      },
      replies,
    });
  }
}

/**
 * The agent's `dispatch message --in-reply-to <message>` from the session's shell, as the
 * `dispatch` command runs it (`executeDispatchTool`, `messageCommand`), on `dispatch.agentFetch`.
 * The command reads the message's conversation first (`GET /api/v1/messages/{id}`, which this
 * Dispatch answers from its attempt records), names the attempt its own rule picks from this
 * session's deliveries there, and posts as a follow-up (`follow_up=true`); Dispatch then decides
 * which attempt the reply lands on (`answerMessageDelivery`).
 */
export async function agentReplyThrough(dispatch: FakeDispatch, host: AttemptHost): Promise<void> {
  await executeDispatchTool({
    tool: "dispatch_message",
    args: { body: AGENT_REPLY_BODY, in_reply_to: dispatch.messageID },
    cwd: "/workspace",
    host: host === "pi" ? "omp" : host,
    sessionId: dispatch.sessionID,
    config: { url: ORDER_DISPATCH_URL, credential: bearerCredential(orderToken) },
    env: {},
    exec: async (file, args) => {
      if (file === "jj" && args.join(" ") === "git remote list")
        return { stdout: "origin https://github.com/cybermonklabs/legion.git\n" };
      throw new Error(`the agent's dispatch command ran ${file} ${args.join(" ")}`);
    },
    fetchImpl: dispatch.agentFetch,
  });
}

/** The command outcome the session's answers list reads of the message, as `dispatch answers`
 *  reads it (`sessionAnswers` with `command_outcomes`); undefined where the item carries none. */
export async function answersThrough(
  dispatch: FakeDispatch
): Promise<SessionAnswerCommand | undefined> {
  const client = new DispatchClient(
    ORDER_DISPATCH_URL,
    bearerCredential(orderToken),
    dispatch.agentFetch
  );
  const read = await client.sessionAnswers(dispatch.sessionID, { commandOutcomes: true });
  return read.items?.find((item) => item.id === dispatch.messageID)?.command_outcome;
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
 * the runner holds. Unsent Stop answers are lost, and the injected Stop clock is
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
  /** The attempts of the message the session showed a frame of as a card. */
  readonly cards: number;
  readonly commandRuns: number;
  /** Actual text at every native prompt or command boundary, cumulative across restart. */
  readonly nativeInputs: readonly string[];
  /** The attempts the real session store saved as withdrawn, including before Dispatch records
   *  them. */
  readonly withdrawnAttempts: readonly number[];
  frame(): Promise<void>;
  /** Deliver the same attempt under a new envelope, without resetting its owner or store. */
  redeliver(): Promise<void>;
  /** Deliver the person's retry, the message's next attempt, under a frame of its own to the
   *  live process, after `dispatch.openRetry()` opened it. */
  retry(): Promise<void>;
  /** The agent answers the Send through the session's `dispatch message --in-reply-to`, on a
   *  client over `dispatch.agentFetch`, whose replies Dispatch answers at arrival. */
  agentReply(): Promise<void>;
  /** The command outcome the session's answers list reads of the message, through the
   *  `dispatch answers` read; undefined where the item carries none. */
  answers(): Promise<SessionAnswerCommand | undefined>;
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
  /** Restart as `restart` does, before the bound of any Send the dead process handed over has
   *  passed. A named event (`OrderDriver.namedEvents`). */
  restartWithinBound?(): Promise<void>;
  /** Move the host's clock past the bound of every Send handed over so far. A named event. */
  passBound?(): Promise<void>;
  /** End the host's write of the plain Send it was handed with no answer. A named event. */
  writeUnanswered?(): Promise<void>;
  /** The released bridge answers the Send's line not taken after it may have written it. */
  writeNotTaken?(): Promise<void>;
  /** Refuse every save of the session's state, then press Stop as `stop` does. A named event. */
  stopSaveFails?(): Promise<void>;
  /** Take the session's saves again, so the Stop's next save lands. A named event. */
  savesLand?(): Promise<void>;
  /** Hold every save of the session's state in flight until `handedSaveLands`. A named event. */
  handedSaveHeld?(): Promise<void>;
  /** Land the saves `handedSaveHeld` held. A named event. */
  handedSaveLands?(): Promise<void>;
  /** The bridge that takes receipts answers the Send's line taken under a row id of its own,
   *  whose save fails once, then sends its settled line. A named event. */
  takenRowUnsaved?(): Promise<void>;
  /** The bridge that takes receipts refuses the Send's line with no code, having written nothing
   *  of it. A named event. */
  lineRefused?(): Promise<void>;
  /** Restart as `restartWithinBound` does, where the restore's read of the host's transcript
   *  fails and the next read succeeds. A named event. */
  restartReadFails?(): Promise<void>;
  /** Put the host's line of the Send out of a Stop's reach. A named event. */
  lineUnreached?(): Promise<void>;
  /** Fail the host's write request of the plain Send it was handed as one that never reached the
   *  host. A named event. */
  requestNotSent?(): Promise<void>;
  /** The broker's redelivery of attempt 1's oldest unacknowledged frame, under that frame's own
   *  event id, in the live process. A named event. */
  brokerRedeliver?(): Promise<void>;
  /** A frame of attempt 1 that carries no Envoy event id, in the live process. A named event. */
  redeliverUnnamed?(): Promise<void>;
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
  /** What the person sees of one attempt Dispatch holds, as the expectation names it. */
  const seen = (stored: DispatchObservation): AttemptOutcomeExpectation => {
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
        // A plain Send's reply with no command outcome is the agent's own answer.
        sees =
          stored.commandOutcome !== null
            ? "command-answered"
            : kind === "plain"
              ? "answered"
              : "result-unknown";
        break;
      case "none":
        sees = "delivered";
        break;
    }
    return { sees, dispatch: stored };
  };
  const observed = (answers: SessionAnswerCommand | null): AttemptExpectation => {
    const retried = dispatch.attempts[1];
    return {
      ...seen(dispatch.observation()),
      written: driver.written as 0 | 1,
      cards: driver.cards,
      replyPosts: dispatch.replyPosts,
      commandRuns: driver.commandRuns as 0 | 1,
      retry: retried === undefined ? null : seen(dispatch.observation(retried)),
      answers,
    };
  };
  /** The most attempts the host may have shown a card of so far: the reference's, and the
   *  settled order's at settlement, since a host can show a card later than the reference does. */
  let cards = 0;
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
    if (driver.cards > cards)
      throw new Error(`cards = ${driver.cards}, where the reference has shown ${cards}`);
    if (driver.commandRuns > 1)
      throw new Error(`command runs = ${driver.commandRuns}, expected at most one`);
    // The host writes or runs only the attempt Dispatch accepted, which no withdrawal may precede.
    const held = dispatch.acceptedAttempt ?? dispatch.attempt;
    if (
      (driver.withdrawnAttempts.includes(held) || dispatch.withdrawnAttempts.includes(held)) &&
      (driver.written !== 0 || driver.commandRuns !== 0)
    ) {
      throw new Error("a recorded withdrawal was followed by a native write or command execution");
    }
  };
  /** The session's answers list must read what the reference's Dispatch holds of a slash Send. */
  const checkAnswers = async (state: OrderModelState): Promise<SessionAnswerCommand | null> => {
    const want = answersOutcome(state, kind);
    if (want === null) return null;
    const got = (await driver.answers()) ?? null;
    if (got !== want)
      throw new Error(`the answers list reads ${got}, where Dispatch holds ${want}`);
    return got;
  };
  try {
    for (step of order) {
      let requestID: number | undefined;
      if (step.request !== undefined) {
        const identity = step.request;
        requestID = dispatch.posts.filter(
          (post) =>
            post.generation === identity.generation &&
            post.route === identity.route &&
            post.attempt === dispatch.attempt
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
        case "restart-within-bound":
          if (driver.restartWithinBound === undefined)
            throw new Error("The host has no restart within the bound");
          dispatch.restartProcess();
          await driver.restartWithinBound();
          break;
        case "clock":
          if (driver.passBound === undefined) throw new Error("The host has no clock step");
          await driver.passBound();
          break;
        case "write-unanswered":
          if (driver.writeUnanswered === undefined)
            throw new Error("The host has no write that ends unanswered");
          await driver.writeUnanswered();
          break;
        case "write-not-taken":
          if (driver.writeNotTaken === undefined)
            throw new Error("The host has no not-taken answer after a write");
          await driver.writeNotTaken();
          break;
        case "stop-save-fails":
          if (driver.stopSaveFails === undefined)
            throw new Error("The host has no Stop whose save fails");
          dispatch.pressStop();
          await driver.stopSaveFails();
          break;
        case "saves-land":
          if (driver.savesLand === undefined) throw new Error("The host has no saves that land");
          await driver.savesLand();
          break;
        case "handed-save-held":
          if (driver.handedSaveHeld === undefined) throw new Error("The host has no held save");
          await driver.handedSaveHeld();
          break;
        case "handed-save-lands":
          if (driver.handedSaveLands === undefined) throw new Error("The host has no held save");
          await driver.handedSaveLands();
          break;
        case "taken-row-unsaved":
          if (driver.takenRowUnsaved === undefined)
            throw new Error("The host has no taken answer whose row save fails");
          await driver.takenRowUnsaved();
          break;
        case "line-refused":
          if (driver.lineRefused === undefined) throw new Error("The host has no refused line");
          await driver.lineRefused();
          break;
        case "restart-read-fails":
          if (driver.restartReadFails === undefined)
            throw new Error("The host has no restart whose read fails");
          dispatch.restartProcess();
          await driver.restartReadFails();
          break;
        case "line-unreached":
          if (driver.lineUnreached === undefined)
            throw new Error("The host has no line out of a Stop's reach");
          await driver.lineUnreached();
          break;
        case "request-not-sent":
          if (driver.requestNotSent === undefined)
            throw new Error("The host has no write request that is not sent");
          await driver.requestNotSent();
          break;
        case "broker-redeliver":
          if (driver.brokerRedeliver === undefined)
            throw new Error("The host has no live redelivery by the broker");
          await driver.brokerRedeliver();
          break;
        case "redeliver-unnamed":
          if (driver.redeliverUnnamed === undefined)
            throw new Error("The host has no frame without an event id");
          await driver.redeliverUnnamed();
          break;
        case "stop":
          dispatch.pressStop();
          await driver.stop();
          break;
        case "retry":
          dispatch.openRetry();
          await driver.retry();
          break;
        case "agent-reply":
          await driver.agentReply();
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
      reference = advanceOrderState(reference, step, variant);
      cards = modelExpectation(reference, kind).cards;
      invariant();
      if (driver.relayAckCommitted)
        throw new Error("The broker-observed relay ACK committed before the finite prefix ended");
      const ordinals = new Map<string, number>();
      const arrived = dispatch.posts
        .map((post) => {
          const retry =
            post.route !== "stop-answer" &&
            post.route !== "agent-reply" &&
            post.attempt !== dispatch.attempt
              ? "#2"
              : "";
          const slot = `${post.generation}/${post.route}${retry}`;
          const ordinal = (ordinals.get(slot) ?? 0) + 1;
          ordinals.set(slot, ordinal);
          return `${slot}/${ordinal}`;
        })
        .sort();
      const expected = orderArrivals(reference);
      if (!isDeepStrictEqual(arrived, expected))
        throw new Error(
          `arrived at Dispatch [${arrived.join(", ")}], where the reference's prefix has arrived [${expected.join(", ")}]`
        );
      if (step.event === "stop-answer") await checkAnswers(reference);
      prefix.push(step);
    }
    const expected = expectedOutcome(order, host, kind, mode, reference);
    cards = expected.expect.cards;
    dispatch.loseStopAnswers();
    if (driver.withdrawnAttempts.length > 0) await driver.expireStopAnswerWindow();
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
    const actual = observed(
      expected.expect.answers === null ? null : ((await driver.answers()) ?? null)
    );
    if (!isDeepStrictEqual(actual, expected.expect))
      throw new Error(
        `outcome ${expected.key}\nexpected ${JSON.stringify(expected.expect)}\nobserved ${JSON.stringify(actual)}`
      );
    return { key: expected.key, observed: actual };
  } catch (error) {
    const before = prefix.length === order.length ? prefix.slice(0, -1) : prefix;
    // A named event's step is no cell of the enumerated table (`OrderDriver.namedEvents`).
    const where = (ORDER_DRIVERS[host].namedEvents as readonly string[]).includes(step.event)
      ? `state before ${modelStateName(before.reduce((state, each) => advanceOrderState(state, each, variant), initialOrderState()))}; a named event`
      : (() => {
          const cell = cellBefore(before, step, host, kind, mode);
          return `state before ${cell.state}; cell ${cell.key}\n${cell.outcome}`;
        })();
    throw new Error(
      `${host}/${kind}/${mode} order [${order.map(formatOrderStep).join(" → ")}]\nevent ${formatOrderStep(step)}; ${where}\nobserved ${JSON.stringify(observed(null))}\n${error instanceof Error ? error.message : String(error)}`,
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
    "Bounds: initial frame 1; live redelivery 1 per generation; restart 1 (including a tagged write whose save death interrupts, on Claude's bridge and Oh My Pi); passes 1 before and 2 after restart; Stop 1; each native/command effect gate 1; each request commit/answer 1; one retry to the same session, its one frame, its requests answered at arrival; one agent reply, of a plain Send once Dispatch holds attempt 1 withdrawn.",
    ...generated.excluded.map(
      (rule) => `${rule.key}: ${rule.count} rejected causal extensions — ${rule.reason}`
    ),
  ].join("\n");
}

/** One order as the failure messages print it. */
export function formatOrder(order: AttemptOrder): string {
  return order.map(formatOrderStep).join(" → ");
}

/** Build an order from printed step labels, rejecting the first disallowed extension. A named
 *  order may take the events its host's driver drives in named orders alone
 *  (`OrderDriver.namedEvents`). */
export function labelledOrder(variant: OrderVariant, labels: readonly string[]): AttemptOrder {
  let state = initialOrderState();
  const order: OrderStep[] = [];
  for (const label of labels) {
    const step = nextOrderSteps(state, variant, true).steps.find(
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
