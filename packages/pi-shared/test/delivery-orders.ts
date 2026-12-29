import { MOVED_ACCEPTED_SEND_REPLY } from "@legion/contracts/agent-stream";
import { ShortestOrders } from "@legion/envoy-client/test/shortest-orders";
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer";
import { RecordedDispatch } from "./recorded-dispatch";

export type Subject = "message" | "post" | "question" | "command";

/** What today's release has handled before the first start of the new build. */
export type Today =
  | "today's message"
  | "today's stopped message"
  | "today's command"
  | "today's question"
  | "today's mail"
  | "today's message, noted again"
  | "today's message, noted twice";

export type Step =
  | Today
  | Subject
  | "copy"
  | "other mode"
  | "corrected"
  | "Retry"
  | "Retry in another mode"
  | "Retry comes late"
  | "corrected Retry"
  | "another message"
  | "mail"
  | "mail again"
  | "mail after a loss"
  | "all sent again"
  | "turn starts"
  | "a tool runs"
  | "turn ends"
  | "turn ends unseen"
  | "Stop"
  | "link breaks"
  | "a while"
  | "three days"
  | "sign-in refused"
  | "writes fail"
  | "writes land unanswered"
  | "Dispatch is slow"
  | "Dispatch answers"
  | "ten minutes"
  | "it finishes"
  | "store silent"
  | "store refuses"
  | "one line saved"
  | "store answers"
  | "answers refused for good"
  | "killed"
  | "killed, unsaved lines kept"
  | "killed, old mail comes late"
  | "killed, started two minutes later"
  | "two minutes"
  | "message as an aside"
  | "message behind another"
  | "another message with a picture"
  | "the picture comes"
  | "a third message with a picture"
  | "the third's picture comes"
  | "command in a comment"
  | "copy for another session"
  | "the queue loses it"
  | "the follows change"
  | "message, retried at once"
  | "killed at the next line"
  | "other session"
  | "back";

export type Order = readonly Step[];

const SUBJECTS: Readonly<Record<Subject, string>> = {
  message: "a person's message",
  post: "a person's post",
  question: "a side question",
  command: "a command",
};

const isSubject = (step: Step): step is Subject => Object.hasOwn(SUBJECTS, step);

const TODAY: Readonly<Record<Today, Subject | undefined>> = {
  "today's message": "message",
  "today's stopped message": "message",
  "today's command": "command",
  "today's question": "question",
  "today's mail": undefined,
  "today's message, noted again": "message",
  "today's message, noted twice": "message",
};
/** Today's release noted a second attempt too, but wrote one line only: it belongs to the first. */
const isNotedOnly = (step: Step | undefined): boolean =>
  step === "today's message, noted again" || step === "today's message, noted twice";
const isToday = (step: Step | undefined): step is Today =>
  step !== undefined && Object.hasOwn(TODAY, step);

/** Whether a step is the first copy of the order's one message, question or command. */
const isOrigin = (step: Step): boolean =>
  isSubject(step) || (isToday(step) && TODAY[step] !== undefined);

const isRetry = (step: Step): boolean => step.includes("Retry");

export const TODAY_TOPIC = "notifications.team.orders.all";
export const LATER_TOPIC = "notifications.team.orders.later";

/**
 * Every step but those that only `HOST_ORDER_ONLY` and an order by name can take:
 * - a kill as soon as the harness has written a message's line, before the plugin has recorded anything of it;
 * - a message that waits for another one, whose picture is on its way or which is a steer before it;
 * - a message whose Retry is at Dispatch before the host asks for it, or was noted by today's release only;
 * - a copy that Dispatch does not send, and a message that the harness drops from its queue.
 */
export const ORDER_STEPS: readonly Step[] = [
  "today's message",
  "today's stopped message",
  "today's command",
  "today's question",
  "today's mail",
  "message",
  "post",
  "question",
  "command",
  "copy",
  "other mode",
  "corrected",
  "Retry",
  "Retry in another mode",
  "Retry comes late",
  "corrected Retry",
  "another message",
  "mail",
  "mail again",
  "mail after a loss",
  "all sent again",
  "turn starts",
  "a tool runs",
  "turn ends",
  "turn ends unseen",
  "Stop",
  "link breaks",
  "a while",
  "three days",
  "sign-in refused",
  "writes fail",
  "writes land unanswered",
  "Dispatch is slow",
  "Dispatch answers",
  "ten minutes",
  "it finishes",
  "store silent",
  "one line saved",
  "store answers",
  "answers refused for good",
  "killed",
  "killed, unsaved lines kept",
  "killed, old mail comes late",
  "other session",
  "back",
];

const RESTORES: Readonly<Partial<Record<Step, true>>> = {
  "turn ends": true,
  "turn ends unseen": true,
  "Dispatch answers": true,
  "it finishes": true,
  "store answers": true,
  "the picture comes": true,
  "the third's picture comes": true,
  "three days": true,
  back: true,
};

const TROUBLES = [
  "sign-in refused",
  "writes fail",
  "writes land unanswered",
  "Dispatch is slow",
] as const;
type Trouble = (typeof TROUBLES)[number];
const isTrouble = (step: Step | undefined): step is Trouble =>
  TROUBLES.some((trouble) => trouble === step);

/** What lasts until another step ends it, so that an order counts it apart from what happens. */
const STATES: readonly Step[] = ["turn starts", "store silent", "store refuses", ...TROUBLES];

const isMail = (step: Step): boolean => step.startsWith("mail") || step === "today's mail";

interface Shape {
  readonly subject: Subject | undefined;
  readonly used: ReadonlySet<Step>;
  readonly mails: number;
  readonly turn: boolean;
  readonly trouble: boolean;
  readonly silent: boolean;
  readonly away: boolean;
  readonly finished: boolean;
}

const FIRST: Shape = {
  subject: undefined,
  used: new Set(),
  mails: 0,
  turn: false,
  trouble: false,
  silent: false,
  away: false,
  finished: false,
};

const isRetried = ({ used }: Shape): boolean => [...used].some(isRetry);

function after(shape: Shape, step: Step, last: Step | undefined): Shape | undefined {
  const used = new Set(shape.used).add(step);
  const next = { ...shape, used };
  if (isToday(step)) {
    if (isNotedOnly(step)) used.add("Retry");
    const mails = Number(isMail(step));
    return last === undefined ? { ...next, subject: TODAY[step], mails } : undefined;
  }
  if (isSubject(step)) return shape.subject === undefined ? { ...next, subject: step } : undefined;
  if (STATES.includes(step) && last !== undefined && STATES.indexOf(last) > STATES.indexOf(step))
    return undefined;
  if (isTrouble(step)) return shape.trouble ? undefined : { ...next, trouble: true };
  switch (step) {
    case "another message with a picture":
      return used.has("another message")
        ? undefined
        : { ...next, used: used.add("another message") };
    case "the picture comes":
      return shape.used.has("another message with a picture") && !shape.used.has(step)
        ? next
        : undefined;
    case "a third message with a picture":
      return shape.used.has("another message") && !shape.used.has(step) ? next : undefined;
    case "the third's picture comes":
      return shape.used.has("a third message with a picture") && !shape.used.has(step)
        ? next
        : undefined;
    case "command in a comment":
      return shape.subject === undefined ? { ...next, subject: "command" } : undefined;
    case "copy for another session":
      return shape.subject === "command" && !shape.used.has(step) ? next : undefined;
    case "the queue loses it":
      return shape.subject === "message" && shape.turn && !shape.used.has(step) ? next : undefined;
    case "the follows change":
      return shape.used.has(step) || shape.away ? undefined : next;
    case "message behind another":
      return shape.subject === undefined
        ? { ...next, subject: "message", used: used.add("another message") }
        : undefined;
    case "message as an aside":
      return shape.subject === undefined ? { ...next, subject: "message" } : undefined;
    case "message, retried at once":
      return shape.subject === undefined
        ? { ...next, subject: "message", used: used.add("Retry in another mode") }
        : undefined;
    case "killed at the next line":
      return shape.used.has(step) || shape.away ? undefined : next;
    case "link breaks":
      return (shape.mails > 0 || shape.subject !== undefined) && !shape.used.has(step)
        ? next
        : undefined;
    case "copy":
    case "other mode":
    case "another message":
      return shape.subject !== undefined && !shape.used.has(step) ? next : undefined;
    case "Retry":
    case "Retry in another mode":
    case "Retry comes late":
      return shape.subject !== undefined && !isRetried(shape) ? next : undefined;
    case "corrected Retry":
      return (shape.subject === "message" || shape.subject === "post") && !isRetried(shape)
        ? next
        : undefined;
    case "corrected":
      return (shape.subject === "post" || shape.used.has("command in a comment")) &&
        !shape.used.has(step)
        ? next
        : undefined;
    case "mail":
    case "mail after a loss":
      return shape.mails < 2 ? { ...next, mails: shape.mails + 1 } : undefined;
    case "mail again":
      return shape.mails > 0 && !shape.used.has(step) ? next : undefined;
    case "all sent again":
      return (shape.mails > 0 || shape.subject !== undefined) && !shape.used.has(step)
        ? next
        : undefined;
    case "turn starts":
      return shape.turn || shape.away ? undefined : { ...next, turn: true };
    case "turn ends":
    case "turn ends unseen":
      return shape.turn && last !== "turn starts" ? { ...next, turn: false } : undefined;
    case "a tool runs":
      return shape.turn && last !== "turn starts" && last !== step ? next : undefined;
    case "Stop":
      return shape.turn && last !== "turn starts" ? { ...next, turn: false } : undefined;
    case "Dispatch answers":
      return shape.trouble && !isTrouble(last) ? { ...next, trouble: false } : undefined;
    case "two minutes":
      return shape.silent && !shape.used.has(step) ? next : undefined;
    case "ten minutes":
      return shape.trouble && !shape.used.has(step) ? next : undefined;
    case "it finishes":
      return !shape.finished && (shape.subject === "question" || shape.subject === "command")
        ? { ...next, finished: true }
        : undefined;
    case "store silent":
    case "store refuses":
      return shape.silent || shape.away ? undefined : { ...next, silent: true };
    case "one line saved":
      return shape.silent && last !== "store silent" ? next : undefined;
    case "store answers":
      return shape.silent && last !== "store silent" ? { ...next, silent: false } : undefined;
    case "answers refused for good":
      return shape.used.has(step) || shape.subject === "message" || shape.subject === "post"
        ? undefined
        : next;
    case "killed":
    case "killed, unsaved lines kept":
    case "killed, old mail comes late":
    case "killed, started two minutes later":
      return last === undefined || last.startsWith("killed")
        ? undefined
        : { ...next, turn: false, silent: false, away: false };
    case "other session":
      return shape.away ? undefined : { ...next, turn: false, silent: false, away: true };
    case "back":
      return shape.away ? { ...next, away: false } : undefined;
    case "three days": {
      const isSeen =
        last === "message" ||
        last === "post" ||
        last === "today's message" ||
        last === "today's command";
      const isAtRest = !(shape.turn || shape.trouble || shape.silent || shape.away);
      return isSeen && isAtRest ? next : undefined;
    }
    case "a while":
      return (shape.trouble || shape.used.has("Stop")) && last !== step ? next : undefined;
  }
}

export interface Width {
  /** The most steps in all. */
  readonly steps: number;
  /** The most of them that put something into a state that lasts. */
  readonly states: number;
  /** The most of them that do not. */
  readonly events: number;
}

/** Every order within `width`, the short ones first, but those whose last step ends each order anyway. */
export function* ordersOf(width: Width, steps: readonly Step[]): Iterable<Order> {
  function* from(order: Order, shape: Shape, states: number, length: number): Iterable<Order> {
    const last = order.at(-1);
    if (order.length === length) {
      const isEnd =
        last === "turn starts" || last === "store silent" || last === "killed at the next line";
      if (last !== undefined && RESTORES[last] !== true && !isEnd) yield order;
      return;
    }
    for (const step of steps) {
      const isState = STATES.includes(step);
      if (isState ? states === width.states : order.length - states === width.events) continue;
      const next = after(shape, step, last);
      if (next !== undefined) yield* from([...order, step], next, states + Number(isState), length);
    }
  }
  for (let length = 1; length <= width.steps; length += 1) yield* from([], FIRST, 0, length);
}

/** The shortest orders of the faults that the wide walk has found: an ordinary run is too narrow for some of them. */
const FOUND: readonly Order[] = [
  ["question", "Retry", "mail"],
  ["message", "other mode"],
  ["question", "other session"],
  ["post", "corrected", "other mode"],
  ["store silent", "post", "corrected"],
  ["turn starts", "mail", "Stop", "message"],
  ["turn starts", "writes fail", "message", "Stop"],
  ["turn starts", "mail", "turn ends unseen", "mail"],
  ["turn starts", "message", "Retry in another mode"],
  ["turn starts", "post", "corrected Retry"],
  ["command", "turn starts", "other mode", "Stop"],
  ["turn starts", "message", "Stop", "Retry"],
  ["turn starts", "store silent", "message", "Stop", "a while", "writes fail", "killed"],
  ["turn starts", "message", "Retry", "store silent", "writes fail", "Stop", "a while"],
  ["turn starts", "message", "writes fail", "Retry in another mode", "Stop"],
  ["writes land unanswered", "message", "turn starts", "other mode", "Stop"],
  ["turn starts", "message", "writes fail", "Retry comes late", "Stop"],
  ["turn starts", "message", "Dispatch is slow", "Retry in another mode", "Stop"],
  ["turn starts", "Dispatch is slow", "message", "Stop"],
  ["turn starts", "message", "Retry in another mode", "Stop"],
  [
    "another message with a picture",
    "command in a comment",
    "a third message with a picture",
    "corrected",
    "it finishes",
    "the picture comes",
    "the third's picture comes",
  ],
  ["turn starts", "another message with a picture", "command", "Stop", "the picture comes"],
  ["turn starts", "another message with a picture", "message", "Stop", "the picture comes"],
  ["command", "killed", "copy for another session"],
  ["turn starts", "message", "the queue loses it", "Stop", "other session", "back"],
  ["today's message, noted again"],
  ["today's message, noted twice"],
  ["today's mail", "the follows change", "killed"],
  ["turn starts", "store silent", "message", "Retry comes late", "Stop", "store answers"],
  ["turn starts", "store silent", "message", "Stop", "Retry", "store answers"],
  ["turn starts", "message, retried at once", "killed at the next line", "a tool runs"],
  ["turn starts", "message behind another", "Retry in another mode", "a tool runs", "Stop"],
  ["turn starts", "message", "store silent", "Stop", "Dispatch is slow", "Retry"],
  ["other session", "message", "mail", "sign-in refused"],
  ["message", "three days", "Retry"],
  ["today's message", "three days", "Retry"],
  ["today's message", "three days", "Retry in another mode"],
  ["today's command", "three days", "Retry in another mode"],
  ["today's mail", "message", "Retry in another mode"],
];

export interface OrderPlan {
  /** One order alone, which prints what it did. */
  readonly one: Order | undefined;
  readonly isWide: boolean;
  readonly orders: Iterable<Order>;
}

/** The orders that `HOST_ORDER...` asks for, or those of an ordinary run. */
export function orderPlan(host: OrderHost, env: NodeJS.ProcessEnv): OrderPlan {
  const ordered = (text: string | undefined) => text?.split(" > ") as Order | undefined;
  const wide = env["HOST_ORDER_WIDTH"];
  const [events = 2, states = 1] = wide?.split("+").map(Number) ?? [];
  const steps = wide === undefined ? 2 : events + states;
  const [part = 0, parts = 1] = (env["HOST_ORDER_PART"] ?? "0/1").split("/").map(Number);
  const without = ordered(env["HOST_ORDER_WITHOUT"]) ?? [];
  const only = ordered(env["HOST_ORDER_ONLY"]) ?? host.steps;
  const taken = only.filter((step) => !without.includes(step));
  const known = [...taken, ...(host.rareSteps ?? [])];
  const needed = env["HOST_ORDER_WITH"];
  function* chosen(): Iterable<Order> {
    let at = 0;
    const found = wide === undefined ? FOUND : [];
    for (const order of found)
      if (order.every((step) => known.includes(step)) && at++ % parts === part) yield order;
    for (const order of ordersOf({ steps, events, states }, taken))
      if ((needed === undefined || order.some((step) => step === needed)) && at++ % parts === part)
        yield order;
  }
  return { one: ordered(env["HOST_ORDER"]), isWide: wide !== undefined, orders: chosen() };
}

export interface Line {
  readonly text: string;
  /** Whether the plugin says it of itself, so that the line is no message. */
  readonly isNotice: boolean;
}

/** What a frame's reply address was told. */
export type FrameAnswer = "done" | "nak";

export interface FrameSent {
  readonly sequence: number;
  readonly raw: string;
  readonly delivered: number;
  readonly storedAt: number;
  /** The loss that the listener reports with it, by the number of the first message that is still there. */
  readonly loss: number | undefined;
}

/** A message that today's release handled, or a command that it started and whose result nobody has. */
export interface TodayRecord {
  readonly step: Today;
  readonly raw: string;
  readonly event: string;
  readonly id: string;
  readonly words: string;
}

/** One host's program and its plugin, on a clock, a store and a conversation that the walk holds. */
export interface OrderProgram {
  /** Starts the new build, on what today's release wrote where `today` names something. */
  start(today?: TodayRecord): Promise<void>;
  /** The topics that the session last registered at the listener. */
  follows(): readonly string[];
  /** The relay that is open now, as a value that is another one after each new subscription. */
  relay(): object | undefined;
  send(frame: FrameSent, answered: (answer: FrameAnswer) => void): void;
  turnStarts(): Promise<void>;
  /** A tool of the running turn ends: some hosts then take what waits for the turn. */
  toolRuns(): Promise<void>;
  /** `isSeen` says whether the plugin notices it at once, or only when something makes it look. */
  turnEnds(isSeen: boolean): Promise<void>;
  stop(): Promise<void>;
  /** The plugin's link to what writes into the conversation breaks. A host with that step has it. */
  linkBreaks?(): void;
  finish(): Promise<void>;
  storeFallsSilent(): void;
  /** Each save fails until the store answers again. A host with that step has it. */
  storeRefuses?(): void;
  storeSavesOneLine(): void;
  storeAnswers(): void;
  /** `awayMs` lies between the two programs. */
  killAndStart(unsaved: "lost" | "kept", awayMs?: number): Promise<void>;
  /** Follows `LATER_TOPIC` and no longer `TODAY_TOPIC`. A host with that step has it. */
  changeFollows?(): Promise<void>;
  /** The harness drops a person's message that it had queued, and says nothing. */
  loseQueued?(id: string): boolean;
  /** What the plugin handed to the harness, and when. A host that notes it has it. */
  readonly handed?: readonly { readonly text: string; readonly at: number }[];
  /** The next line that the harness writes for a message is the last thing that the program does. */
  diesAtNextLine?(): void;
  isDead?(): boolean;
  /** The lines and records that a kill has taken because the host had not written them yet. */
  dropped?(): readonly string[];
  leave(): Promise<void>;
  comeBack(): Promise<void>;
  pass(ms: number): Promise<void>;
  /** The machine sleeps: its clock goes on, and no timer runs. */
  sleep(ms: number): void;
  now(): number;
  /** Whether the store has saved a line or a record that names one of these. */
  isSaved(names: readonly string[]): boolean;
  conversation(): readonly Line[];
  otherConversation(): readonly Line[];
  readonly ran: readonly string[];
  readonly asked: readonly string[];
  readonly finished: number;
  end(): Promise<void>;
}

/** What the model answers a side question, and what a command prints. */
export const SIDE_ANSWER = "the side answer";
export const COMMAND_OUTPUT = "the command output";

const unavailable = (): Response =>
  Response.json({ code: "UNAVAILABLE", error: "no answer" }, { status: 503 });

/** A slow answer: longer than a Stop waits for a save, and shorter than the plugin waits for an accept. */
const SLOW_MS = 2_000;
const ANSWER_MS = Number(process.env["HOST_ORDER_ANSWER_MS"] ?? 0);
const PICTURE = "order-picture";
const THIRD_PICTURE = "order-third";

async function delayed<T>(ms: number, value: T | Promise<T>): Promise<T> {
  const settled = await value;
  await new Promise((resolve) => setTimeout(resolve, ms));
  return settled;
}

type Attempt = NonNullable<ReturnType<RecordedDispatch["stores"]>>;

interface Request {
  readonly call: string;
  readonly from: number;
  to: number | undefined;
}

export class OrderDispatch extends RecordedDispatch {
  readonly requests: Request[] = [];
  readonly #newest = new Map<string, Attempt>();
  #atPress = new Map<string, Attempt>();
  readonly #made = new Map<string, Attempt>();
  readonly #pictures = new Map(
    [PICTURE, THIRD_PICTURE].map((name) => [name, Promise.withResolvers<void>()] as const)
  );
  trouble: Trouble | undefined;
  refusesAnswers = false;
  heard: (path: string, reply: Reply["body"]) => void = () => undefined;
  named: (ids: readonly string[]) => void = () => undefined;
  /** The losses that each session has not confirmed, by the number of the first message that is still there. */
  readonly losses = new Map<string, Set<number>>();
  constructor() {
    super();
    this.oncePerMessage = true;
  }

  override stores(raw: string): Attempt | undefined {
    const stored = super.stores(raw);
    if (stored === undefined) return undefined;
    this.#newest.set(stored.id, stored);
    this.#made.set(`${stored.id}#${stored.attempt}`, stored);
    if (this.#atPress.get(stored.id)?.attempt === stored.attempt)
      this.#atPress.set(stored.id, stored);
    return stored;
  }

  /** The attempt that Dispatch gave the session: it gives one of a message, and a typed line is its. */
  given(id: string): Attempt | undefined {
    return [...this.#made.values()].find(
      (attempt) => attempt.id === id && attempt.acceptKey !== undefined
    );
  }

  pictureComes(name: string): void {
    this.#pictures.get(name)?.resolve();
  }

  async #sendsPicture(
    comes: Promise<void>,
    signal: AbortSignal | null | undefined
  ): Promise<Response> {
    const givenUp = new Promise<never>((_, reject) => {
      signal?.addEventListener("abort", () => reject(signal.reason));
    });
    await Promise.race([comes, givenUp]);
    return Response.json({ code: "NOT_FOUND", error: "no such picture" }, { status: 404 });
  }

  /** What a Stop takes back is the newest attempt that Dispatch has when a person presses it. */
  pressStop(): void {
    this.#atPress = new Map(this.#newest);
  }

  override takesStop(withdrawn: readonly string[]): void {
    for (const id of withdrawn) {
      const attempt = this.#atPress.get(id);
      if (attempt !== undefined) attempt.withdrawn = true;
    }
    this.named(withdrawn);
  }

  override answer(url: URL, init: RequestInit | undefined) {
    if (!url.pathname.startsWith("/api/")) return super.answer(url, init);
    const call = `${init?.method ?? "GET"} ${url.pathname}`;
    const request: Request = { call, from: Date.now(), to: undefined };
    this.requests.push(request);
    const direct = this.#answer(url, init);
    const answered =
      direct === undefined || ANSWER_MS === 0 ? direct : delayed(ANSWER_MS, direct);
    const ends = (): void => {
      request.to = Date.now();
    };
    if (answered instanceof Promise) answered.then(ends, ends);
    else ends();
    return answered;
  }

  /** Whether the session was waiting then for Dispatch to give or refuse it this attempt. */
  isAskedFor(id: string, attempt: number, at: number): boolean {
    const accept = `/${id}/deliveries/${attempt}/accept`;
    return this.requests.some(
      ({ call, from, to = Infinity }) => call.endsWith(accept) && from <= at && at < to
    );
  }

  #answer(url: URL, init: RequestInit | undefined) {
    for (const [name, { promise }] of this.#pictures)
      if (url.pathname.includes(name)) return this.#sendsPicture(promise, init?.signal);
    const isWrite = (init?.method ?? "GET") !== "GET";
    if (this.trouble === "sign-in refused") {
      return Response.json(
        { code: "UNAUTHENTICATED", error: "the sign-in is not accepted" },
        { status: 401 }
      );
    }
    if (this.trouble === "writes fail" && isWrite) return unavailable();
    const answered = this.#take(url, init);
    if (!isWrite || answered === undefined) return answered;
    if (this.trouble === "Dispatch is slow") return delayed(SLOW_MS, answered);
    return this.trouble === "writes land unanswered" ? unavailable() : answered;
  }

  #take(url: URL, init: RequestInit | undefined) {
    if (init?.method !== "POST" || !/repl(y|ies)$/.test(url.pathname)) {
      return super.answer(url, init);
    }
    if (this.refusesAnswers) {
      return Response.json({ code: "NOT_FOUND", error: "no such message" }, { status: 404 });
    }
    const reply = JSON.parse(String(init.body)) as Reply["body"];
    if (this.#isKnown(url, reply)) {
      const key = new Headers(init.headers).get("Idempotency-Key");
      const headers: Record<string, string> = key === null ? {} : { "Idempotency-Key": key };
      return Response.json({ duplicate: true }, { headers });
    }
    const answered = super.answer(url, init);
    this.heard(url.pathname, reply);
    return answered;
  }

  /** Dispatch keeps one answer to an attempt: after it, only other text sent as a follow-up is a post. */
  #isKnown(url: URL, { attempt, body, error }: Reply["body"]): boolean {
    const known = (this.replies as readonly Reply[]).filter(
      (reply) => reply.path === url.pathname && reply.body.attempt === attempt
    );
    const answers = known.filter((reply) => reply.body.body !== undefined);
    if (answers.length === 0) return error !== undefined && known.length > 0;
    const isFollowUp = url.searchParams.get("follow_up") === "true" && body !== undefined;
    return !isFollowUp || answers.some((reply) => reply.body.body === body);
  }
}

export interface Mail {
  readonly id: string;
  readonly event: string;
  readonly words: string;
  readonly attempt: number;
  readonly mode: "aside" | "btw" | "steer";
  readonly isPost: boolean;
  readonly editedAt: number | undefined;
  /** The session that the copy names, where that is not the one that it is sent to. */
  readonly elsewhere?: string;
}

export interface OrderHost {
  readonly program: (dispatch: OrderDispatch) => OrderProgram;
  /** The session that the mail goes to. */
  readonly session: string;
  readonly steps: readonly Step[];
  readonly rareSteps?: readonly Step[];
  /** How a command begins that this host runs or refuses, and what its answer holds. */
  readonly command: {
    readonly mark: "!" | "/";
    readonly result: string;
    /** What the host says before the answer, while the command runs. */
    readonly meanwhile?: string;
  };
  /** What the spec lets this host do after a break, which is a kill or a change of session. */
  readonly allows: {
    readonly repeatAfterBreak: boolean;
    readonly questionLostAtBreak: boolean;
    /** A message counts as seen though a Stop ended its turn unread, so its Retry is a repeat. */
    readonly unreadCountsAsSeen: boolean;
    /** Mail that waited in the program at a Stop comes back later, and can show after newer mail. */
    readonly waitingMailMovesAtStop: boolean;
    /** Into a running turn the harness takes one waiting Send at a time, and each time all waiting cards behind it. */
    readonly takesSendsOneByOne: boolean;
    /** Nobody tells a person that a Retry stays hidden because today's release had shown the message. */
    readonly hiddenRetryUntold: boolean;
  };
}

/** A person's message as Dispatch sends it to a session: each attempt and each text under one key. */
function personFrame(session: string, mail: Mail, now: number): string {
  const { attempt, editedAt, event, id, isPost, mode, words } = mail;
  const person = { id: "alice", kind: "user" };
  const target = `session:${mail.elsewhere ?? session}`;
  const owner = isPost
    ? {
        artifact_id: null,
        artifact_name: "",
        ask_id: null,
        direct_session_id: session,
        mentions: [{ target, delivery: mode, session_id: session }],
        reply_to: null,
      }
    : { in_reply_to: null, target };
  return JSON.stringify({
    event_id: event,
    source: "dispatch",
    source_event_id: event,
    topic: `notifications.agent.${session}`,
    dedupe_key: `agent.${session}.${id}:${mail.elsewhere ?? mode}`,
    issued_at: now,
    payload_summary: words,
    trace_id: `trace-${event}`,
    payload: JSON.stringify({
      event: {
        actor: person,
        issue_key: null,
        payload: {
          author: person,
          body: words,
          created_at: new Date(now).toISOString(),
          deliveries: [],
          id,
          issue_key: null,
          ...owner,
          ...(editedAt === undefined ? {} : { edited_at: new Date(editedAt).toISOString() }),
        },
        type: isPost ? "comment.created" : "message.created",
      },
      delivery: { attempt, mode, ...(isPost && { comment_id: id, target }) },
    }),
  });
}

/** A message of another session as the listener stores it. */
function sessionFrame(session: string, label: string, words: string, now: number): string {
  return JSON.stringify({
    event_id: `evt-${label}`,
    source: "agent",
    source_event_id: `source-${label}`,
    source_session: "ses_sender",
    topic: `notifications.agent.${session}`,
    dedupe_key: `agent.ses_sender.${label}`,
    issued_at: now,
    payload_summary: words,
    trace_id: `trace-${label}`,
  });
}

/** What the listener answers a session's requests, or undefined for another service's. */
export function listenerAnswer(
  url: URL,
  init: RequestInit | undefined,
  streamID: string,
  losses: OrderDispatch["losses"],
  registers: (session: string, topics: readonly string[]) => void
): Response | undefined {
  if (!url.pathname.startsWith("/v1/")) return undefined;
  const body = JSON.parse(init?.body?.toString() || "{}") as {
    readonly dir?: string;
    readonly session_id?: string;
    readonly topics?: readonly string[];
    readonly delivery?: { readonly confirmed_gap?: { readonly sequence: number } };
  };
  const id = body.session_id ?? decodeURIComponent(url.pathname.split("/").at(-1) ?? "");
  const row = { session_id: id, machine_id: "test", dir: body.dir ?? "/tmp" };
  if (url.pathname === "/v1/interests/subscribe") {
    const open = losses.get(id) ?? new Set<number>();
    open.delete(body.delivery?.confirmed_gap?.sequence ?? -1);
    const [sequence] = open;
    const delivery = {
      ...consumerDelivery(id, { streamID, gap: sequence !== undefined }),
      ...(sequence === undefined ? {} : { gap_key: { stream_id: streamID, sequence } }),
    };
    registers(id, body.topics ?? []);
    return Response.json({ ...row, topics: body.topics ?? [], delivery });
  }
  return Response.json(url.pathname.startsWith("/v1/interests/") ? { ...row, topics: [] } : {});
}

interface Stored {
  readonly step: Step;
  readonly sequence: number;
  readonly id: string;
  readonly raw: string;
  readonly words: string;
  readonly event: string;
  readonly attempt: number;
  readonly isInTurn: boolean;
  readonly storedAt: number;
  delivered: number;
  relay: object | undefined;
  dueAt: number | undefined;
  /** Its place among the first sends to the host's program that runs now. */
  firstSent: number | undefined;
  wasSentBack: boolean;
  /** Dispatch refused the sign-in, so the host could not ask it whether a Stop took this message back. */
  isStopUnknown: boolean;
  isDone: boolean;
}

interface Reply {
  readonly path: string;
  readonly body: {
    readonly attempt?: number;
    readonly body?: unknown;
    readonly error?: unknown;
    readonly command_outcome?: unknown;
  };
}

/** What a person read of a message, and how often it had shown, run and been asked by then. */
interface Telling {
  readonly text: string;
  readonly isError: boolean;
  readonly attempt: number;
  readonly stored: number;
  readonly shown: number;
  readonly ran: number;
  readonly asked: number;
  /** An earlier attempt had no answer yet, so it can still show after this one. */
  readonly isEarlierOpen: boolean;
}

const NAK_DELAY_MS = 1_000;
const NAK_DELAY_MAX_MS = 30_000;
const ACK_WAIT_MS = 60_000;
const STEP_MS = 100;
/** Between Dispatch's write of a late Retry and its frame: some steps fit in, such as a Stop. */
const LATE_MS = Number(process.env["HOST_ORDER_LATE_MS"] ?? 1_000);
const WHILE_MS = 3_000;
const MINUTE_MS = 60_000;
/** What a Stop said "not run" of: Dispatch marks the newest attempt that it had when the Stop was pressed. */
interface Naming {
  /** How many messages the stream had at the press. */
  readonly at: number;
  /** How many lines the conversation had then. */
  readonly lines: number;
  readonly attempt: number;
}

/** What a person's Stop found: the attempts that the session had, and how far it had come. */
interface Press {
  readonly attempts: ReadonlySet<number>;
  readonly at: number;
  readonly lines: number;
  readonly ran: number;
  readonly breaks: number;
  readonly kills: number;
  /** The harness had dropped the message before, so the Stop could not find it. */
  readonly isLost: boolean;
}

/** Longer than the 72 hours for which a later attempt under the same key is a repeat. */
const DAYS_MS = 73 * 60 * MINUTE_MS;
/** Longer than the 18.75 s in which Dispatch has to answer the accept of a post. */
const HELD_UP_MS = [5_000, 5_000, 5_000, 5_000, 5_000];
const END_MS = [1_000, 2_000, 5_000, 10_000, 30_000, 60_000, 60_000, 60_000, 60_000, 60_000];

let orders = 0;

class World {
  readonly dispatch = new OrderDispatch();
  readonly program: OrderProgram;
  readonly stream: Stored[] = [];
  readonly taken = new Set<Step>();
  readonly stops: number[] = [];
  readonly namings = new Map<string, Naming>();
  /** A Stop came before the person's words had shown, so it can have ended the first attempt unseen. */
  isStoppedUnseen = false;
  #waitsLong = false;
  /** The mode of the first message: a steer goes into the running turn, an aside waits for its end. */
  #own: "steer" | "aside" = "steer";
  #hasTurn = false;
  /** The running turn ended with its program. */
  #isTurnOver = false;
  #linesAtPress = 0;
  press: Press | undefined;
  #isInComment = false;
  /** Between two copies that the listener sends again: each comes when its own time is up. */
  #copyGapMs = 0;
  isLostInQueue = false;
  /** How many commands had run when a wait began in which the session could not start the one it had. */
  ranBeforeWait: number | undefined;
  /** How many messages the stream had when the machine slept for three days. */
  sleptAt: number | undefined;
  readonly tellings: Telling[] = [];
  readonly faults = new Set<string>();
  readonly id: string;
  /** Of the person's second message, which says other words. */
  readonly anotherId: string;
  readonly host: OrderHost;
  readonly #label: string;
  subject: Subject | undefined;
  kills = 0;
  breaks = 0;
  startedBefore = 0;
  answeredBefore = 0;
  /** Dispatch sends the words as they are then, so all that it sends after a correction has the corrected ones. */
  #editedAt: number | undefined;
  #relay: object | undefined;
  #putBackMs = 0;
  #sends = 0;

  constructor(host: OrderHost) {
    this.host = host;
    this.program = host.program(this.dispatch);
    orders += 1;
    this.#label = `order-${orders}`;
    this.id = `44444444-4444-4444-8444-${orders.toString(16).padStart(12, "0")}`;
    this.anotherId = this.id.replace(/^4{8}/, "55555555");
    this.dispatch.named = (ids) => {
      const at = this.stops.at(-1) ?? 0;
      const attempt = Math.max(1, ...this.stream.slice(0, at).map((stored) => stored.attempt));
      for (const id of ids) this.namings.set(id, { at, attempt, lines: this.#linesAtPress });
    };
    this.dispatch.heard = (path, { attempt = 1, body, error, command_outcome: outcome }) => {
      if (!path.includes(this.id)) return;
      const text = String(error ?? body);
      const isResult = outcome === "ran" || text === SIDE_ANSWER;
      if (isResult || text === MOVED_ACCEPTED_SEND_REPLY || this.#isMeanwhile(text)) return;
      this.tellings.push({
        text,
        isError: error !== undefined,
        attempt,
        stored: this.stream.length,
        shown: this.shown(this.words()).length + this.shown(this.words(true)).length,
        ran: this.program.ran.length,
        asked: this.program.asked.length,
        isEarlierOpen: this.stream.some(
          (stored) => !stored.isDone && stored.attempt > 0 && stored.attempt < attempt
        ),
      });
    };
  }

  #store(
    step: Step,
    raw: string,
    mail: { words: string; event: string; attempt: number; id?: string }
  ): void {
    this.stream.push({
      step,
      raw,
      id: mail.id ?? this.id,
      words: mail.words,
      event: mail.event,
      attempt: mail.attempt,
      sequence: this.stream.length + 1,
      storedAt: this.program.now(),
      isInTurn: this.#hasTurn,
      delivered: 0,
      relay: undefined,
      dueAt: step === "Retry comes late" ? this.program.now() + LATE_MS : 0,
      firstSent: undefined,
      wasSentBack: false,
      isStopUnknown: false,
      isDone: false,
    });
  }

  words(isCorrected = false): string {
    const mark = isCorrected ? "corrected" : "first";
    return `${this.subject === "command" ? this.host.command.mark : ""}say ${this.#label} ${mark} words`;
  }

  #mail(step: Step): void {
    const last = this.stream.findLast((stored) => isMail(stored.step));
    if (step === "mail again" && last !== undefined) {
      this.#store(step, last.raw, last);
      return;
    }
    const label = `${this.#label}-mail-${this.stream.length + 1}`;
    const words = `say ${label} words`;
    const raw = sessionFrame(this.host.session, label, words, this.program.now());
    this.#store(step, raw, {
      words,
      event: `evt-${label}`,
      attempt: 0,
    });
  }

  #another(picture?: string): void {
    const isThird = picture === THIRD_PICTURE;
    const id = isThird ? this.id.replace(/^4{8}/, "66666666") : this.anotherId;
    const words = `say ${this.#label} ${isThird ? "third" : "other"} words`;
    const event = `${this.#label}-${isThird ? "third" : "another"}`;
    const link = picture && `\n\n![${picture}.png](dispatch://LEGION-1/artifact/${picture}@v1)`;
    const now = this.program.now();
    const raw = personFrame(
      this.host.session,
      {
        id,
        event,
        words: `${words}${link ?? ""}`,
        attempt: 1,
        mode: "steer",
        isPost: false,
        editedAt: undefined,
      },
      now
    );
    this.dispatch.stores(raw);
    this.#store("another message", raw, { words, event, attempt: 0, id });
  }

  #person(step: Step): void {
    const isFirst = isSubject(step) || isToday(step);
    if (isSubject(step)) this.subject = step;
    const own = this.subject === "question" ? "btw" : this.#own;
    const now = this.program.now();
    const isInOtherMode = step === "other mode" || step === "Retry in another mode";
    if (step.startsWith("corrected")) this.#editedAt ??= now;
    const editedAt = step === "copy" ? undefined : this.#editedAt;
    const mail: Mail = {
      id: this.id,
      event: `${this.#label}-${isFirst || step === "copy" ? "first" : step.replace(" ", "-")}`,
      words: this.words(editedAt !== undefined),
      attempt: isRetry(step) ? 2 : 1,
      mode: isInOtherMode ? (own === "steer" ? "aside" : "steer") : own,
      isPost: this.subject === "post" || this.#isInComment,
      editedAt,
      ...(step === "copy for another session" && { elsewhere: "ses_elsewhere" }),
    };
    const first = this.stream.find(({ step: kind }) => isOrigin(kind));
    const raw =
      step === "copy" && first !== undefined ? first.raw : personFrame(this.host.session, mail, now);
    const isSentByDispatch = step !== "copy" && step !== "other mode" && mail.elsewhere === undefined;
    if (isSentByDispatch) this.dispatch.stores(raw);
    this.#store(step, raw, mail);
  }

  /** Sends what is due, in stored order, as the listener does; a new relay gets all that is not done. */
  #pump(): void {
    const relay = this.program.relay();
    if (relay === undefined) return;
    if (relay !== this.#relay) {
      this.#relay = relay;
      let wait = this.#putBackMs;
      for (const stored of this.stream) {
        if (stored.isDone) continue;
        stored.dueAt = stored.delivered === 0 ? 0 : this.program.now() + wait;
        if (stored.delivered > 0) wait += this.#copyGapMs;
        stored.firstSent = undefined;
      }
      this.#putBackMs = 0;
      this.#copyGapMs = 0;
    }
    for (const stored of this.stream) {
      if (stored.isDone || stored.dueAt === undefined || stored.dueAt > this.program.now()) continue;
      this.#sends += 1;
      stored.firstSent ??= this.#sends;
      stored.delivered += 1;
      stored.relay = relay;
      stored.dueAt = undefined;
      const { sequence, raw, delivered, storedAt } = stored;
      const loss = stored.step === "mail after a loss" ? sequence : undefined;
      if (loss !== undefined && delivered === 1) this.#lose(loss);
      this.program.send({ sequence, raw, delivered, storedAt, loss }, (answer) => {
        if (stored.relay !== relay || stored.delivered !== delivered) return;
        if (answer === "done") {
          const names = isMail(stored.step) ? [stored.event] : [stored.event, stored.id];
          if (!this.program.isSaved(names))
            this.faults.add("a message is answered as handled before the store saved it");
          stored.isDone = true;
          stored.dueAt = undefined;
          return;
        }
        stored.wasSentBack = true;
        stored.isStopUnknown ||= !isMail(stored.step) && this.dispatch.trouble === "sign-in refused";
        const wait = Math.min(NAK_DELAY_MS * 2 ** (delivered - 1), NAK_DELAY_MAX_MS);
        stored.dueAt = this.program.now() + wait;
      });
    }
  }

  async pass(ms: number): Promise<void> {
    await this.#startAgain();
    this.#pump();
    await this.program.pass(0);
    await this.program.pass(ms);
    await this.#startAgain();
    this.#pump();
    await this.program.pass(0);
  }

  /** Behind an open picture nothing asks the store, so its silence can end without the host having seen it. */
  #isPictureOpen(): boolean {
    return this.taken.has("another message with a picture") && !this.taken.has("the picture comes");
  }

  #noteWait(): void {
    if (this.dispatch.given(this.id) !== undefined) this.ranBeforeWait ??= this.program.ran.length;
  }

  #notePress(): void {
    const { breaks, kills, isLostInQueue: isLost } = this;
    const held = this.stream.filter(
      ({ attempt, delivered, isDone, dueAt }) =>
        attempt > 0 && delivered > 0 && (isDone || dueAt === undefined)
    );
    this.press = {
      attempts: new Set(held.map(({ attempt }) => attempt)),
      at: this.stream.length,
      lines: this.#linesAtPress,
      ran: this.program.ran.length,
      breaks,
      kills,
      isLost,
    };
  }

  async #startAgain(): Promise<void> {
    if (this.program.isDead?.() !== true) return;
    this.kills += 1;
    this.breaks += 1;
    this.#isTurnOver = true;
    this.#copyGapMs = Number(process.env["HOST_ORDER_GAP_MS"] ?? 0);
    await this.program.killAndStart("kept");
  }

  #lose(sequence: number): void {
    const { losses } = this.dispatch;
    losses.set(this.host.session, (losses.get(this.host.session) ?? new Set()).add(sequence));
  }

  /** Puts into the stream what today's release was sent: a command that it had not answered comes again. */
  today(step: Today): TodayRecord {
    this.subject = TODAY[step];
    if (step === "today's mail") this.#mail(step);
    else this.#person(step);
    const stored = this.stream[0];
    if (stored === undefined) throw new Error(`${step} was not stored`);
    const { raw, event, words } = stored;
    const isStarted = step === "today's command";
    if (this.subject !== undefined && this.subject !== "question") this.dispatch.storesAccepted(raw);
    if (step === "today's stopped message") {
      this.stops.push(this.stream.length);
      this.dispatch.pressStop();
      this.dispatch.takesStop([this.id]);
    }
    this.answeredBefore = Number(step === "today's question");
    Object.assign(stored, { isDone: !isStarted, delivered: 1 });
    this.startedBefore = Number(isStarted);
    if (step === "today's message, noted again") this.sleptAt = this.stream.length;
    if (isNotedOnly(step)) this.#person("Retry");
    return { step, raw, event, words, id: this.id };
  }

  async take(step: Step): Promise<void> {
    this.taken.add(step);
    if (/^(turn ends|Stop$|killed$|killed,|other session)/.test(step)) this.#hasTurn = false;
    const { program } = this;
    if (isToday(step)) {
      await this.pass(STEP_MS);
      return;
    }
    if (isSubject(step)) this.#person(step);
    else
      switch (step) {
        case "copy":
        case "other mode":
        case "corrected":
        case "Retry":
        case "Retry in another mode":
        case "Retry comes late":
        case "corrected Retry":
          this.#person(step);
          break;
        case "copy for another session":
          this.#person(step);
          break;
        case "command in a comment":
          this.#isInComment = true;
          this.#person("command");
          break;
        case "another message":
          this.#another();
          break;
        case "another message with a picture":
          this.#another(PICTURE);
          break;
        case "the picture comes":
          this.dispatch.pictureComes(PICTURE);
          break;
        case "a third message with a picture":
          this.#another(THIRD_PICTURE);
          break;
        case "the third's picture comes":
          this.dispatch.pictureComes(THIRD_PICTURE);
          break;
        case "the queue loses it":
          this.isLostInQueue ||= program.loseQueued?.(this.id) === true;
          break;
        case "the follows change":
          await program.changeFollows?.();
          break;
        case "mail":
        case "mail again":
        case "mail after a loss":
          this.#mail(step);
          break;
        case "all sent again":
          for (const stored of this.stream)
            Object.assign(stored, { isDone: false, delivered: 0, dueAt: 0, firstSent: undefined });
          break;
        case "turn starts":
          this.#isTurnOver = false;
          this.#hasTurn = true;
          await program.turnStarts();
          break;
        case "a tool runs":
          await program.toolRuns();
          break;
        case "turn ends":
          await program.turnEnds(true);
          break;
        case "turn ends unseen":
          await program.turnEnds(false);
          return;
        case "Stop":
          if (this.#isTurnOver) break;
          this.stops.push(this.stream.length);
          this.isStoppedUnseen ||= this.subject !== undefined && !this.#isFirstShown();
          this.dispatch.pressStop();
          this.#linesAtPress = program.conversation().length;
          this.#notePress();
          await program.stop();
          break;
        case "link breaks":
          program.linkBreaks?.();
          break;
        case "three days":
          await this.pass(WHILE_MS);
          this.sleptAt = this.stream.length;
          program.sleep(DAYS_MS);
          break;
        case "a while":
          await this.pass(WHILE_MS);
          break;
        case "sign-in refused":
        case "writes fail":
        case "writes land unanswered":
        case "Dispatch is slow":
          this.dispatch.trouble = step;
          break;
        case "Dispatch answers":
          this.dispatch.trouble = undefined;
          break;
        case "two minutes":
          if (this.host.steps.includes("store silent")) this.#noteWait();
          for (let minute = 0; minute < 2; minute += 1) await this.pass(MINUTE_MS);
          break;
        case "killed, started two minutes later":
          this.#noteWait();
          this.kills += 1;
          this.breaks += 1;
          await program.killAndStart("lost", 2 * MINUTE_MS);
          break;
        case "ten minutes":
          for (let minute = 0; minute <= 10; minute += 1) await this.pass(MINUTE_MS);
          this.#noteTheWait();
          break;
        case "it finishes":
          await program.finish();
          break;
        case "store silent":
          program.storeFallsSilent();
          break;
        case "store refuses":
          program.storeRefuses?.();
          break;
        case "one line saved":
          program.storeSavesOneLine();
          break;
        case "store answers":
          if (this.#isPictureOpen() && !this.taken.has("killed, started two minutes later"))
            this.ranBeforeWait = undefined;
          program.storeAnswers();
          break;
        case "answers refused for good":
          this.dispatch.refusesAnswers = true;
          break;
        case "message behind another":
          this.#another();
          this.#person("message");
          break;
        case "message as an aside":
          this.#own = "aside";
          this.#person("message");
          break;
        case "message, retried at once":
          this.#own = "aside";
          this.#person("message");
          this.#person("Retry in another mode");
          break;
        case "killed at the next line":
          program.diesAtNextLine?.();
          break;
        case "killed":
        case "killed, unsaved lines kept":
        case "killed, old mail comes late":
          this.kills += 1;
          this.breaks += 1;
          if (step === "killed, old mail comes late") this.#putBackMs = ACK_WAIT_MS;
          await program.killAndStart(step === "killed, unsaved lines kept" ? "kept" : "lost");
          break;
        case "other session":
          this.breaks += 1;
          await program.leave();
          break;
        case "back":
          await program.comeBack();
          break;
      }
    await this.pass(STEP_MS);
  }

  /** Each request to Dispatch and each hand-over to the harness, in ms since the first one. */
  moments(): string {
    const { requests } = this.dispatch;
    const handed = this.program.handed ?? [];
    const start = Math.min(...requests.map(({ from }) => from), ...handed.map(({ at }) => at));
    const lines = [
      ...requests.map(({ call, from, to }) => ({
        at: from,
        line: `${from - start}-${to === undefined ? "open" : to - start} ${call.replace("/api/v1", "")}`,
      })),
      ...handed.map(({ text, at }) => ({
        at,
        line: `${at - start} hands over ${/ id: (\S+?)\\n/.exec(text)?.[1] ?? text.slice(0, 60).replaceAll("\n", " ")}`,
      })),
    ];
    return lines
      .toSorted((left, right) => left.at - right.at)
      .map(({ line }) => line)
      .join(" | ");
  }

  state(): string {
    const { ran, asked, finished } = this.program;
    return JSON.stringify({
      stream: this.stream.map(
        ({ step, delivered, isDone, wasSentBack }) =>
          `${step} ${isDone ? "done" : wasSentBack ? "sent back" : "open"} (sent ${delivered})`
      ),
      shown: this.program
        .conversation()
        .map(({ text, isNotice }) => `${isNotice ? "notice " : ""}${text.slice(0, 220)}`),
      replies: this.replies(),
      withdrawn: [...this.namings.keys()],
      ran: ran.length,
      asked: asked.length,
      finished,
    });
  }

  shown(words: string): number[] {
    return this.program
      .conversation()
      .flatMap(({ text, isNotice }, at) => (!isNotice && text.includes(words) ? [at] : []));
  }

  /** The person's message that a line shows: a card names its event, and a typed line is what Dispatch gave. */
  attemptAt(line: number): number | undefined {
    const text = this.program.conversation()[line]?.text ?? "";
    const card = this.stream
      .filter((stored) => stored.attempt > 0 && text.includes(`id: ${stored.event}`))
      .toSorted((left, right) => right.event.length - left.event.length)[0];
    return card?.attempt ?? this.dispatch.given(this.id)?.attempt;
  }

  #isFirstShown(): boolean {
    const lines = [...this.shown(this.words()), ...this.shown(this.words(true))];
    return lines.some((line) => (this.attemptAt(line) ?? 1) === 1);
  }

  /** How often one text may show. */
  mostShows(): number {
    return 1 + (this.host.allows.repeatAfterBreak ? this.breaks : 0);
  }

  /** What the plugin told its agent of this person's message in words of its own. */
  notices(): string[] {
    return this.program
      .conversation()
      .flatMap(({ text, isNotice }) => (isNotice && text.includes(this.id) ? [text] : []));
  }

  /** Whether the answer to a Stop named this message as not run. */
  isNamed(): boolean {
    return this.namings.has(this.id);
  }

  /** Where the agent was told not to act on this message, although the answer to the Stop did not name it. */
  disownedAt(): number | undefined {
    const words = this.words();
    const at = this.program
      .conversation()
      .findLastIndex(({ text, isNotice }) => isNotice && text.includes("withdrew") && text.includes(words));
    return at === -1 || this.isNamed() ? undefined : at;
  }

  isNoticed(): boolean {
    return this.notices().length > 0;
  }

  /** Whether the agent does not know of a wait of ten minutes. It cannot read before its running turn ends. */
  hidesTheWait(): boolean {
    return this.#waitsLong && !this.isNoticed();
  }

  #noteTheWait(): void {
    const { finished } = this.program;
    const isWaiting = finished > 0 && this.replies().length === 0 && this.kills === 0;
    if (this.dispatch.trouble !== "sign-in refused" || !isWaiting) return;
    this.#waitsLong = this.program.relay() !== undefined;
  }

  #isMeanwhile(text: unknown): boolean {
    const { meanwhile } = this.host.command;
    return meanwhile !== undefined && String(text).includes(meanwhile);
  }

  replies(): Reply["body"][] {
    return (this.dispatch.replies as readonly Reply[])
      .filter(({ path, body }) => path.includes(this.id) && !this.#isMeanwhile(body.body))
      .map(({ body }) => body);
  }
}

function heldUp(world: World): string[] {
  const waits = world.subject === undefined ? "nothing" : SUBJECTS[world.subject];
  const isTakenBack =
    world.namings.has(world.anotherId) ||
    (world.dispatch.replies as readonly Reply[]).some(({ path }) => path.includes(world.anotherId));
  const isPictureOpen =
    world.taken.has("another message with a picture") && !world.taken.has("the picture comes");
  const mayWait = isTakenBack || isPictureOpen || world.dispatch.trouble !== undefined;
  return world.stream
    .filter(
      ({ step, words, firstSent }) =>
        (isMail(step) || (step === "another message" && !mayWait)) &&
        firstSent !== undefined &&
        world.shown(words).length === 0
    )
    .slice(0, 1)
    .map(() => `mail is held up while ${waits} waits`);
}

function judgeAnother(world: World): string[] {
  const another = world.stream.find(({ step }) => step === "another message");
  if (another === undefined) return [];
  const name = "a person's second message";
  const count = world.shown(another.words).length;
  const isNamed = world.namings.has(world.anotherId);
  const isTold = (world.dispatch.replies as readonly Reply[]).some(({ path }) =>
    path.includes(world.anotherId)
  );
  if (count > world.mostShows()) return [`${name} shows twice`];
  if (count === 0) return isNamed || isTold ? [] : [`${name} is lost untold`];
  return isNamed ? [`a Stop says "not run" of ${name} that shows`] : [];
}

function judgeMail(world: World): string[] {
  const lines = world.program.conversation();
  return world.stream.flatMap(({ step, words, event }) => {
    if (!isMail(step) || step === "mail again") return [];
    const count = world.shown(words).length;
    if (count > world.mostShows()) return ["mail shows twice"];
    return count > 0 || lines.some(({ text }) => text.includes(event))
      ? []
      : ["mail is lost untold"];
  });
}

/** A Retry in another mode has an event id and a key of its own, so it is a message of its own. */
const hasOwnRetry = (world: World): boolean =>
  world.stream.some(({ step }) => step === "Retry in another mode");

/**
 * The record of today's release does not say in which mode it took a message or a command, so it hides
 * a Retry in both: of a message for 72 hours, and of a command as long as the record stands.
 */
const isSeenByToday = ({ stream: [first] }: World): boolean =>
  first?.step === "today's message" || isNotedOnly(first?.step);

const hidesBothModes = (world: World): boolean =>
  world.stream[0]?.step === "today's command" ||
  (isSeenByToday(world) && world.sleptAt === undefined);

/** A Retry under the first one's key is a repeat for 72 hours, and after that a message to show. */
const isLateRetry = ({ sleptAt, stream }: World): boolean =>
  sleptAt !== undefined &&
  stream.slice(sleptAt).some(({ step }) => step === "Retry" || step === "Retry comes late");

function judgeOwnRetry(world: World, name: string): string[] {
  if (!hasOwnRetry(world) || hidesBothModes(world)) return [];
  const { stream } = world;
  const shows = world.shown(world.words()).length + world.shown(world.words(true)).length;
  const isAnswered = world.replies().some(({ attempt }) => attempt === 2);
  const isStopped = world.isNamed();
  const isFirstSeen =
    !world.isStoppedUnseen && stream.some(({ step, isDone }) => isOrigin(step) && isDone);
  const least = world.subject === "message" || world.subject === "post" ? 1 + Number(isFirstSeen) : 1;
  return shows < least && !isAnswered && !isStopped && !world.isNoticed()
    ? [`the Retry of ${name} in another mode is lost untold`]
    : [];
}

/** Whether one of these lines came from the attempt that a Stop named: a card has its event's id, a typed line has none. */
function showsNamed(world: World, lines: readonly number[]): boolean {
  const { namings, id, stream, program, dispatch } = world;
  const naming = namings.get(id);
  if (naming === undefined) return false;
  const { at, attempt } = naming;
  const own = stream
    .filter((stored) => stored.attempt > 0 && stored.step !== "another message")
    .toSorted((left, right) => right.event.length - left.event.length);
  const isRetriedLater = stream.slice(at).some((stored) => stored.attempt > attempt);
  return lines.some((line) => {
    const text = program.conversation()[line]?.text ?? "";
    const card = own.find(({ event }) => text.includes(`id: ${event}`));
    if (card !== undefined) return card.attempt === attempt && card.sequence <= at;
    const given = dispatch.given(id)?.attempt;
    if (given !== undefined) return given === attempt;
    return !isRetriedLater && (line >= naming.lines || attempt === 1);
  });
}

const isShownByToday = (world: World, text: string): boolean =>
  isSeenByToday(world) && text.includes("before its plugin was updated");

/** What waited in the session at a Stop does not go on after it: no line of a person's, and no command. */
function judgeWaitAtStop(world: World, name: string): string[] {
  const { press, id, dispatch, program, stream } = world;
  if (press === undefined || press.kills !== world.kills) return [];
  const lines = [...world.shown(world.words()), ...world.shown(world.words(true))]
    .filter((at) => at >= press.lines)
    .map((at) => program.conversation()[at]?.text ?? "");
  const isRetried = stream.slice(press.at).some(({ attempt }) => attempt > 1);
  if (press.isLost && lines.length > 0 && !isRetried)
    return [`${name} that the host had lost comes back after a Stop`];
  const given = dispatch.given(id)?.attempt;
  if (press.breaks !== world.breaks || given === undefined || !press.attempts.has(given)) return [];
  const goesOn = program.ran.length > press.ran || lines.some((text) => !text.includes("envoy:"));
  return goesOn ? [`${name} runs after a Stop that came while it waited`] : [];
}

function judgeHiddenRetry(world: World, name: string): string[] {
  const { stream, sleptAt, dispatch, host, program } = world;
  const at = stream.findIndex(({ step }) => isRetry(step));
  const retry = stream[at];
  if (!isSeenByToday(world) || retry === undefined) return [];
  const isLate = sleptAt !== undefined && at >= sleptAt;
  if (isLate || dispatch.refusesAnswers || host.allows.hiddenRetryUntold) return [];
  const isShown = program.conversation().some(({ text }) => text.includes(`id: ${retry.event}`));
  const isTold = world.isNamed() || world.replies().some(({ attempt }) => attempt === 2);
  if (isShown && !isTold && sleptAt === undefined && stream[0]?.step === "today's message, noted twice")
    return [`the Retry of ${name} shows again within three days`];
  return isShown || isTold
    ? []
    : [`the person is not told that the Retry of ${name} stays hidden`];
}

function judgeWords(world: World, name: string): string[] {
  const faults: string[] = [];
  const old = world.shown(world.words());
  const corrected = world.shown(world.words(true));
  const replies = world.replies();
  const isNamed = world.isNamed();
  const lastStop = world.stops.at(-1) ?? 0;
  const retry = world.stream.findIndex(({ step }) => isRetry(step));
  const isRetriedLater = retry !== -1 && retry >= lastStop;
  const isTold = isNamed || replies.length > 0;
  if (old.length + corrected.length === 0 && !isTold) faults.push(`${name} is lost untold`);
  if (world.stops.length > 0 && isRetriedLater && old.length + corrected.length === 0) {
    if (!replies.some(({ attempt }) => attempt === 2))
      faults.push(`the Retry of ${name} that a Stop took back is lost untold`);
  }
  if (
    world.stream.some(({ step }) => step === "corrected") &&
    corrected.length === 0 &&
    old.length > 0 &&
    !isTold
  )
    faults.push(`the corrected words of ${name} are lost untold`);
  const most = world.mostShows();
  if (isLateRetry(world) && old.length + replies.length < 2)
    faults.push(`the Retry of ${name} after three days is lost untold`);
  const disownedAt = world.disownedAt();
  const showsAgain = [...old, ...corrected].some((at) => at > (disownedAt ?? -1));
  const isHidden = disownedAt !== undefined && isRetriedLater && !showsAgain;
  if (isHidden && replies.length === 0 && !world.host.allows.unreadCountsAsSeen)
    faults.push(`the agent is told not to act on ${name}, and its Retry does not show`);
  const mayShowAgain =
    retry !== -1 &&
    (isTold || hasOwnRetry(world) || isLateRetry(world) || disownedAt !== undefined);
  if (old.length > most + Number(mayShowAgain)) faults.push(`${name} shows twice`);
  // The answer to a take holds the corrected words without their time, so their own copy shows once more.
  const isCorrected = world.stream.some(({ step }) => step.startsWith("corrected"));
  for (const { text, isError, shown } of world.tellings)
    if (isError && shown > 0 && !text.includes("not known") && !isShownByToday(world, text))
      faults.push(`${name} shows, and its person was told "${short(text)}"`);
  if (corrected.length > most + Number(mayShowAgain) + Number(isCorrected)) faults.push(`the corrected words of ${name} show twice`);
  if (showsNamed(world, [...old, ...corrected]))
    faults.push(`a Stop says "not run" of ${name} that shows`);
  const [newest] = corrected;
  if (newest !== undefined && old.some((at) => at > newest))
    faults.push(`the older words of ${name} show after the newer ones`);
  return faults;
}

function judgeCommand(world: World, name: string): string[] {
  const faults: string[] = [];
  const { program } = world;
  const runs = program.ran.length + world.startedBefore;
  const replies = world.replies();
  const answers = replies.filter(({ body }) => body !== undefined);
  const refusals = replies.filter(
    ({ error, command_outcome: outcome }) =>
      error !== undefined || outcome === "not_sent" || outcome === "refused"
  );
  const attempts = new Set(
    world.stream.flatMap(({ attempt }) => (attempt === 0 ? [] : [attempt]))
  );
  const isNamed = world.isNamed();
  if (runs > 1) faults.push(`${name} runs twice`);
  if (world.ranBeforeWait !== undefined && program.ran.length > world.ranBeforeWait && attempts.size === 1)
    faults.push(`${name} runs more than a minute after the session got it`);
  if (runs > 0 && refusals.length > 0 && runs + refusals.length > attempts.size)
    faults.push(`the person is told that ${name} did not run, and it ran`);
  const named = world.namings.get(world.id)?.attempt;
  const ranNamed = replies.some(
    ({ attempt = 1, command_outcome: outcome }) => attempt === named && outcome === "ran"
  );
  if (ranNamed || (runs > 0 && isNamed && attempts.size === 1))
    faults.push(`a Stop says "not run" of ${name} that ran`);
  if (runs > 0 && answers.length === 0 && !world.isNoticed())
    faults.push(`the result of ${name} is lost untold`);
  if (
    runs === 0 &&
    replies.length === 0 &&
    !world.isNoticed() &&
    !isNamed &&
    world.shown(world.words()).length === 0
  )
    faults.push(`${name} is lost untold`);
  for (const attempt of attempts)
    if (answers.filter((answer) => answer.attempt === attempt).length > 1)
      faults.push(`the person gets two answers to one attempt of ${name}`);
  if (
    world.kills === 0 &&
    program.finished === attempts.size &&
    answers.some(({ command_outcome: outcome }) => outcome === undefined)
  )
    faults.push(`the person is told "not known" of a result of ${name} that the session has`);
  return faults;
}

function judgeQuestion(world: World, name: string): string[] {
  const faults: string[] = [];
  const { program } = world;
  const cards = world.shown(world.words()).length;
  const replies = world.replies();
  const answers = replies.filter(({ body }) => body !== undefined);
  const mayAsk = 1 + world.kills + Number(world.dispatch.refusesAnswers);
  if (program.asked.length > mayAsk) faults.push(`${name} is asked twice`);
  const isAskedAsSend =
    world.answeredBefore > 0 && world.stream.some(({ step }) => step === "other mode");
  const own = Number(hasOwnRetry(world) || isAskedAsSend);
  if (cards > world.mostShows() + own) faults.push(`${name} shows twice`);
  if (new Set(answers.map(({ attempt }) => attempt)).size < answers.length)
    faults.push(`the person gets two answers to one attempt of ${name}`);
  if (answers.length > 0 && cards > own) faults.push(`${name} shows, and it was answered`);
  const isNoticed = world.isNoticed();
  const isNamed = world.isNamed();
  const mayBeLost = world.host.allows.questionLostAtBreak && world.breaks > 0;
  const isAnswered = replies.length + world.answeredBefore > 0;
  if (cards === 0 && !isAnswered && !isNoticed && !isNamed && !mayBeLost)
    faults.push(`${name} is lost untold`);
  if (world.kills === 0 && program.finished > 0 && answers.length === 0 && !isNoticed)
    faults.push(`an answer to ${name} that the session has is dropped`);
  return faults;
}

interface Shown {
  readonly name: string;
  readonly from: number;
  readonly to: number;
  readonly at: number;
  readonly sentFrom: number;
  readonly sentTo: number;
  readonly isBack: boolean;
  readonly isStopUnknown: boolean;
  readonly isCard: boolean;
  /** Dispatch sent it while a turn ran. */
  readonly isInTurn: boolean;
  readonly words: string;
  readonly id: string;
  /** Which attempt the line shows; none for a session's mail. */
  readonly attempt: number | undefined;
}

function judgeOrder(world: World): string[] {
  const shows = new Map<string, Shown>();
  const first = world.stream.find(({ step }) => isOrigin(step));
  for (const stored of world.stream) {
    const { step, words, sequence, firstSent = 0, wasSentBack } = stored;
    const isFromAgent = isMail(step);
    const isAnother = step === "another message";
    const isShown = world.subject === "message" || world.subject === "post";
    if (!isFromAgent && !isAnother && !isShown) continue;
    const [at] = world.shown(words);
    if (at === undefined) continue;
    const known = shows.get(words);
    // Dispatch's answer to the first take can already hold the corrected words.
    const origin = isFromAgent || isAnother || first === undefined ? { sequence, firstSent } : first;
    shows.set(words, {
      name: isFromAgent
        ? "mail"
        : isAnother || world.subject === undefined
          ? "a person's second message"
          : SUBJECTS[world.subject],
      from: known?.from ?? origin.sequence,
      to: sequence,
      at,
      sentFrom: known?.sentFrom ?? origin.firstSent ?? 0,
      sentTo: firstSent,
      isBack: wasSentBack || known?.isBack === true,
      isStopUnknown: stored.isStopUnknown || known?.isStopUnknown === true,
      isCard: (world.program.conversation()[at]?.text ?? "").includes("envoy:"),
      isInTurn: stored.isInTurn || known?.isInTurn === true,
      words,
      id: stored.id,
      attempt: isFromAgent ? undefined : isAnother ? 1 : world.attemptAt(at),
    });
  }
  const placed = [...shows.values()];
  const mayMove = world.stops.length > 0 && world.host.allows.waitingMailMovesAtStop;
  const isSend = ({ isCard, isInTurn }: Shown): boolean => isInTurn && !isCard;
  const passes = (later: Shown, earlier: Shown): boolean =>
    world.host.allows.takesSendsOneByOne &&
    (earlier.isCard
      ? isSend(later)
      : later.isCard && isSend(earlier) && placed.some((send) => isSend(send) && send.at < earlier.at));
  /** While Dispatch has not said whether the session gets an attempt, later mail does not wait for it. */
  const isUndecided = (later: Shown, { id, attempt }: Shown): boolean => {
    const handed = world.program.handed?.find(({ text }) => text.includes(later.words))?.at;
    return (
      attempt !== undefined &&
      handed !== undefined &&
      world.dispatch.isAskedFor(id, attempt, handed)
    );
  };
  return placed.flatMap((earlier) =>
    placed.flatMap((later) =>
      !(mayMove && earlier.isBack) &&
      !passes(later, earlier) &&
      !isUndecided(later, earlier) &&
      !earlier.isStopUnknown &&
      earlier.to < later.from &&
      earlier.sentTo < later.sentFrom &&
      earlier.at > later.at
        ? [
            `${later.name} shows before ${earlier.name} that came first${earlier.isBack ? ", which the host had sent back" : ""}`,
          ]
        : []
    )
  );
}

const short = (text: string): string => (text.length > 60 ? `${text.slice(0, 60)}...` : text);

/** Whether what a person read stayed true: a message comes back only through a Retry (R11). */
function judgeTellings(world: World, name: string): string[] {
  const { program, stream, tellings } = world;
  const shown = world.shown(world.words()).length + world.shown(world.words(true)).length;
  return tellings.flatMap((telling) => {
    const isRetried = stream.some(
      ({ step, attempt }, at) =>
        attempt > telling.attempt || (isRetry(step) && at >= telling.stored)
    );
    if (isRetried || telling.isEarlierOpen) return [];
    const after = `after its person read "${short(telling.text)}"`;
    return [
      ...(shown > telling.shown ? [`${name} shows ${after}`] : []),
      ...(program.ran.length > telling.ran ? [`${name} runs ${after}`] : []),
      ...(program.asked.length > telling.asked ? [`${name} is asked ${after}`] : []),
    ];
  });
}

function judgeNotices(world: World, name: string): string[] {
  const notices = world.notices();
  const faults: string[] = [];
  const { refusesAnswers } = world.dispatch;
  const result = world.subject === "command" ? world.host.command.result : SIDE_ANSWER;
  if (notices.length > (refusesAnswers ? 2 : 1))
    faults.push(`the agent is told more than once that its answer to ${name} waits`);
  const isStored = world.replies().some(({ body }) => String(body).includes(result));
  const hasResult = world.kills === 0 && world.program.finished > 0;
  // Known: a command that runs after a change of session has the notice name of the report that said "not run",
  // so where Dispatch refuses both for good, the agent hears of the first alone.
  const isKnownGap =
    world.subject === "command" &&
    (["Dispatch is slow", "answers refused for good", "other session"] as const).every((step) =>
      world.taken.has(step)
    );
  if (
    hasResult &&
    !isStored &&
    !isKnownGap &&
    notices.length > 0 &&
    !notices.join("\n").includes(result)
  )
    faults.push(`the agent is told of its answer to ${name} without the answer`);
  if (isStored && notices.some((text) => text.includes("Dispatch did not store")))
    faults.push(`the agent is told that Dispatch did not store an answer to ${name} that it has`);
  return faults;
}

function judgeLoss(world: World): string[] {
  const reports = world.stream.filter(({ step }) => step === "mail after a loss").length;
  const told = world.program
    .conversation()
    .filter(({ text, isNotice }) => isNotice && text.includes("notification stream")).length;
  const again = world.host.allows.repeatAfterBreak ? world.breaks : 0;
  if (told > reports + again) return ["the agent is told twice of one loss"];
  if (told >= reports) return [];
  return [`the agent is not told of ${reports === 1 ? "a loss" : "a second loss"}`];
}

function judge(world: World): string[] {
  const { subject, stream } = world;
  const faults = [
    ...world.faults,
    ...judgeMail(world),
    ...judgeAnother(world),
    ...judgeOrder(world),
    ...judgeLoss(world),
  ];
  const follows = world.program.follows();
  if (world.taken.has("the follows change")) {
    if (follows.includes(TODAY_TOPIC)) faults.push("a follow that the session ended is back");
    if (!follows.includes(LATER_TOPIC)) faults.push("a follow that the session began is gone");
  } else if (isToday(stream[0]?.step) && !follows.includes(TODAY_TOPIC))
    faults.push("a follow of today's release is gone");
  if (stream.some(({ isDone }) => !isDone)) faults.push("a message is never answered");
  if (world.program.otherConversation().some(({ text }) => text.includes("say order-")))
    faults.push("a message shows in another session");
  if (subject === undefined) return faults;
  const name = SUBJECTS[subject];
  faults.push(...judgeTellings(world, name), ...judgeOwnRetry(world, name));
  if (subject === "message" || subject === "post")
    faults.push(...judgeHiddenRetry(world, name));
  if (subject !== "question") faults.push(...judgeWaitAtStop(world, name));
  switch (subject) {
    case "message":
    case "post":
      return [...faults, ...judgeWords(world, name)];
    case "command":
      return [...faults, ...judgeCommand(world, name), ...judgeNotices(world, name)];
    case "question":
      return [...faults, ...judgeQuestion(world, name), ...judgeNotices(world, name)];
  }
}

/** Takes the steps, ends what they left open, and names each of the five sentences that does not hold. */
/** Known: no Dispatch lets a person correct a direct post yet, and a Stop does not reach its corrected copy. */
function withoutKnown({ subject, taken }: World, faults: readonly string[]): readonly string[] {
  const isCorrected = taken.has("corrected") || taken.has("corrected Retry");
  if (subject !== "post" || !isCorrected || !taken.has("Stop")) return faults;
  return faults.filter(
    (fault) => !/says "not run"|corrected words .* lost untold|shows after its person/.test(fault)
  );
}

/**
 * Where the host confirms nothing, a kill can take what the plugin had written about a message, and the
 * plugin cannot know it. Then only a line that stands counts: it still hides each repeat.
 */
function withoutDropped(world: World, faults: readonly string[]): readonly string[] {
  const names = [world.id, world.anotherId, "messages may be missing"];
  for (const { event, words } of world.stream) names.push(event, words);
  const isTaken = (world.program.dropped?.() ?? []).some((line) =>
    names.some((name) => line.includes(name))
  );
  return isTaken ? faults.filter((fault) => /shows? (twice|in another session)/.test(fault)) : faults;
}

export async function faultsOf(
  host: OrderHost,
  order: Order,
  tell: (line: string) => void = () => undefined
): Promise<readonly string[]> {
  const world = new World(host);
  const { program, dispatch } = world;
  const { random } = Math;
  Math.random = () => 0.5;
  try {
    const [first] = order;
    await program.start(isToday(first) ? world.today(first) : undefined);
    await world.pass(STEP_MS);
    for (const step of order) {
      await world.take(step);
      tell(`${step}: ${world.state()}`);
    }
    const open = order.reduce<Shape>(
      (shape, step, at) => after(shape, step, order[at - 1]) ?? shape,
      FIRST
    );
    if (open.silent) program.storeAnswers();
    if (open.away) await program.comeBack();
    if (open.turn) await program.turnEnds(true);
    for (const ms of HELD_UP_MS)
      if (world.stream.some(({ isDone }) => !isDone)) await world.pass(ms);
    tell(`all but Dispatch and the person's work goes on: ${world.state()}`);
    const faults = heldUp(world);
    if (world.hidesTheWait())
      faults.push("the agent is not told after ten minutes that its answer waits");
    dispatch.trouble = undefined;
    for (const name of [PICTURE, THIRD_PICTURE]) dispatch.pictureComes(name);
    await program.finish();
    for (const ms of END_MS) {
      await world.pass(ms);
      const isLossOpen = (dispatch.losses.get(host.session)?.size ?? 0) > 0;
      if (!isLossOpen && world.stream.every(({ isDone }) => isDone)) break;
    }
    await world.pass(STEP_MS);
    tell(`the end: ${world.state()}`);
    tell(`the moments: ${world.moments()}`);
    return withoutKnown(world, withoutDropped(world, [...new Set([...faults, ...judge(world)])]));
  } finally {
    Math.random = random;
    await program.end();
  }
}

export interface Walk {
  readonly orders: number;
  readonly faults: ShortestOrders<Step>;
  /** The orders that gave another answer when they ran again, with both answers. None of them counts. */
  readonly unstable: readonly string[];
}

export async function walkOrders(host: OrderHost, orders: Iterable<Order>): Promise<Walk> {
  const faults = new ShortestOrders<Step>();
  const unstable: string[] = [];
  let count = 0;
  for (const order of orders) {
    count += 1;
    const found = await faultsOf(host, order);
    const news = found.filter((fault) => !faults.isKnown(fault, order));
    if (news.length === 0) continue;
    const again = await faultsOf(host, order);
    if (found.join() !== again.join()) {
      unstable.push(`${order.join(" > ")}: [${found.join()}], then [${again.join()}]`);
      continue;
    }
    for (const fault of news) faults.add(fault, order);
  }
  return { orders: count, faults, unstable };
}
