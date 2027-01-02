import { randomUUID } from "node:crypto";
import { type HandledIdentity, HandledIdentitySchema } from "@legion/envoy-client/host/identity";
import { decodeHostRecord } from "@legion/envoy-client/host/records";
import { jsonLineRecord } from "@legion/envoy-client/json-line-record";
import { hostRecordsFromEntry } from "@legion/pi-shared/dispatch-user-turn";
import { type EnvoyPluginInterface, LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import {
  type StoredFacts,
  storedFacts,
  storedTag,
  stringField,
} from "@legion/pi-shared/read-once";
import { shorterInterval } from "@legion/pi-shared/shorter-interval";
import { ENVOY_MESSAGE } from "./missed-messages";

export const STARTUP_CARD_CAP_MS = 30_000;

export const STARTUP_TURN_CAP_MS = 30_000;

export const STARTUP_TURN_POLL_MS = 1_000;

const BUSY_CHECK_POLL_MS = 1_000;

type EnvoyCardEntryMarker = {
  readonly envoyCard: string;
  readonly wake?: "startup" | "fold";
};

export type CardHandOver = "startup" | "run-active" | "prompt-setup" | "idle" | "inert" | "unknown";

export type EnvoyCardMarker = EnvoyCardEntryMarker & { readonly handOver: CardHandOver };

function envoyCardMarker(details: unknown): EnvoyCardEntryMarker | undefined {
  if (typeof details !== "object" || details === null || !("envoyCard" in details)) {
    return undefined;
  }
  const { envoyCard } = details;
  if (typeof envoyCard !== "string") return undefined;
  const wake = "wake" in details ? details.wake : undefined;
  return wake === "startup" || wake === "fold" ? { envoyCard, wake } : { envoyCard };
}

export interface CardWakeContext {
  readonly isIdle?: SessionContext["isIdle"];
  readonly mode?: SessionContext["mode"];
  readonly setTimeout: SessionContext["setTimeout"];
  readonly sessionManager: {
    readonly getBranch?: SessionContext["sessionManager"]["getBranch"];
  };
}

export interface CardDelivery {
  readonly deliverAs: "aside" | "followUp";
  readonly triggerTurn: boolean;
  readonly details: EnvoyCardMarker;
}

export interface CardWakeDeps {
  readonly sendMessage: PiApi["sendMessage"];
  readonly now: () => number;
  readonly startupTurn: () => EnvoyPluginInterface["startupTurn"];
  readonly isOwnSession: (session: string) => boolean;
  readonly startupTurnCapMs?: number | undefined;
  readonly record?: ((step: CardWakeStep) => void) | undefined;
  readonly cardTypes?: readonly string[] | undefined;
}

export type CardWakeStep =
  | { readonly heldFor: number; readonly at: number }
  | { readonly unseenFor: number; readonly at: number; readonly sentAt: number }
  | {
      readonly startupReleased: true;
      readonly sentAt: number;
      readonly capMs: number;
      readonly at: number;
    }
  | { readonly woke: number };

export const CARD_WAKE_RECORD_FILE = "ENVOY_CARD_WAKE_RECORD_FILE";

export function cardWakeRecord(
  env: Record<string, string | undefined>
): ((step: CardWakeStep) => void) | undefined {
  return jsonLineRecord<CardWakeStep>(env, CARD_WAKE_RECORD_FILE);
}

const STARTUP_TURN_CAP_VARIABLE = "ENVOY_STARTUP_TURN_CAP_MS";

export function startupTurnCap(
  env: Readonly<Record<string, string | undefined>>,
  warn: (text: string) => void
): number {
  return shorterInterval(env, STARTUP_TURN_CAP_VARIABLE, STARTUP_TURN_CAP_MS, warn);
}

interface SeenCard {
  readonly id: string;
  readonly run: number;
  readonly startup: boolean;
}

function endsModelTurn(message: object): boolean {
  if (!("stopReason" in message) || typeof message.stopReason !== "string") return false;
  return message.stopReason !== "toolUse" && message.stopReason !== "error";
}

const NO_CARDS: ReadonlySet<string> = new Set();

export function unreadCards(
  branch: readonly unknown[],
  cards: ReadonlySet<string>,
  owed: ReadonlySet<string> = NO_CARDS
): number {
  const unplaced = new Set(cards);
  let unread = 0;
  let replied = false;
  let repliedAfterTurn = false;
  for (let index = branch.length - 1; index >= 0 && unplaced.size > 0; index -= 1) {
    const entry = branch[index];
    if (typeof entry !== "object" || entry === null || !("type" in entry)) continue;
    if (entry.type === "message" && "message" in entry) {
      const { message } = entry;
      if (typeof message === "object" && message !== null && "role" in message) {
        if (message.role !== "assistant") continue;
        repliedAfterTurn ||= replied && endsModelTurn(message);
        replied = true;
      }
    } else if (entry.type === "custom_message" && "details" in entry) {
      const marker = envoyCardMarker(entry.details);
      if (marker === undefined || !unplaced.delete(marker.envoyCard)) continue;
      if (!(owed.has(marker.envoyCard) ? repliedAfterTurn : replied)) unread += 1;
    }
  }
  return unread + unplaced.size;
}

const PROGRAM_STOPPED = "Previous OMP process exited before completing the turn.";

const field = (holder: unknown, key: string): unknown =>
  typeof holder === "object" && holder !== null ? Reflect.get(holder, key) : undefined;

const PROGRAM_ENTRIES = ["session_exit", "session_activation"];

function isProgramStopping(before: readonly unknown[]): boolean {
  const last = before.findLast((entry) =>
    PROGRAM_ENTRIES.includes(stringField(entry, "customType") ?? "")
  );
  return stringField(last, "customType") === "session_exit";
}

function sinceModelOutput(branch: readonly unknown[]): readonly unknown[] {
  const last = branch.findLastIndex((entry, index) => {
    const message = field(entry, "message");
    if (stringField(message, "role") !== "assistant") return false;
    const end = stringField(message, "stopReason");
    if (end !== "aborted") return end !== "error";
    return (
      stringField(message, "errorMessage") !== PROGRAM_STOPPED &&
      !isProgramStopping(branch.slice(0, index))
    );
  });
  return branch.slice(last + 1);
}

const isSamePost = (one: HandledIdentity, other: HandledIdentity): boolean =>
  one.person === undefined
    ? one.eventId !== undefined && one.eventId === other.eventId
    : one.person.id === other.person?.id && one.person.attempt === other.person.attempt;

interface SavedPosts {
  readonly typed: readonly HandledIdentity[];
  readonly stopped: readonly HandledIdentity[];
}

const STOP_ENDS: readonly unknown[] = ["withdrawn", "stop-not-known"];

function savedPosts(branch: readonly unknown[], sessionId: string): SavedPosts {
  const typed: HandledIdentity[] = [];
  const stopped: HandledIdentity[] = [];
  for (const stored of branch.flatMap((entry) => hostRecordsFromEntry(entry) ?? [])) {
    const isAttempt = field(stored, "kind") === "acceptance-attempt";
    const outcome = field(field(stored, "payload"), "outcome");
    if (!isAttempt && !STOP_ENDS.includes(field(outcome, "kind"))) continue;
    const decoded = decodeHostRecord(stored);
    const record = decoded.kind === "found" ? decoded.value.record : undefined;
    if (record?.sessionId !== sessionId) continue;
    if (record.kind === "completion") stopped.push(record.payload.identity);
    else if (record.kind === "acceptance-attempt") {
      const { identity, stoppedAt } = record.payload;
      (stoppedAt === undefined ? typed : stopped).push(identity);
    }
  }
  return { typed, stopped };
}

function leftUnread(branch: readonly unknown[], sessionId: string): ReadonlySet<unknown> {
  const lines = sinceModelOutput(branch).filter(
    (entry) =>
      field(entry, "type") === "custom_message" ||
      stringField(field(entry, "message"), "role") === "user"
  );
  if (lines.length === 0) return new Set();
  const { typed, stopped } = savedPosts(branch, sessionId);
  const isOpen = (identity: HandledIdentity): boolean =>
    !stopped.some((post) => isSamePost(post, identity));
  const openIds = new Set(typed.filter(isOpen).map(({ person }) => person?.id));
  const isOwnCard = (details: StoredFacts["details"]): boolean => {
    const card = HandledIdentitySchema.safeParse(details?.envoyIdentity);
    return (
      envoyCardMarker(details) !== undefined &&
      card.success &&
      card.data.sessionId === sessionId &&
      isOpen(card.data)
    );
  };
  const isUnread = (line: object): boolean =>
    stringField(line, "customType") === ENVOY_MESSAGE
      ? isOwnCard(storedFacts(line).details)
      : openIds.size > 0 && openIds.has(storedTag(field(line, "message") ?? line));
  return new Set(
    lines.flatMap((line) =>
      typeof line === "object" && line !== null && isUnread(line) ? [field(line, "id")] : []
    )
  );
}

function readableBranch({ sessionManager }: CardWakeContext): readonly unknown[] | undefined {
  try {
    return sessionManager.getBranch?.() ?? [];
  } catch {
    return undefined;
  }
}

export class CardWake {
  readonly #deps: CardWakeDeps;
  readonly #cardTypes: ReadonlySet<string>;
  #run = 0;
  #runActive = false;
  #startupPhase = true;
  readonly #unseenStartup = new Map<string, number>();
  #seen: SeenCard[] = [];
  readonly #owed = new Set<string>();
  #left: ReadonlySet<unknown> = new Set();
  #unreadable: string | undefined;
  #checkDue: number | undefined;
  #checkGeneration = 0;

  constructor(deps: CardWakeDeps) {
    this.#deps = deps;
    this.#cardTypes = new Set(deps.cardTypes ?? ["envoy-message"]);
  }

  deliveryFor(targetedAside: boolean, context: CardWakeContext | undefined): CardDelivery {
    const idle = context?.isIdle?.();
    if (idle === true) this.#runActive = false;
    const held =
      this.#startupPhase &&
      idle === true &&
      (context?.mode === "rpc" || this.#startTurnHold() !== undefined);
    const handOver = this.#handOverOf(idle, held);
    const setup = handOver === "prompt-setup";
    const wake = held ? "startup" : setup || targetedAside ? undefined : "fold";
    const details: EnvoyCardMarker = {
      envoyCard: randomUUID(),
      handOver,
      ...(wake !== undefined && { wake }),
    };
    if (held) {
      this.#unseenStartup.set(details.envoyCard, this.#deps.now());
      return { deliverAs: "followUp", triggerTurn: false, details };
    }
    return { deliverAs: "aside", triggerTurn: true, details };
  }

  #handOverOf(idle: boolean | undefined, held: boolean): CardHandOver {
    if (typeof idle !== "boolean") return "unknown";
    if (held) return "startup";
    if (idle) return "idle";
    return this.#runActive ? "run-active" : "prompt-setup";
  }

  messageEnd(message: unknown, context: CardWakeContext): void {
    if (typeof message !== "object" || message === null || !("role" in message)) return;
    if (
      message.role !== "custom" ||
      !("customType" in message) ||
      typeof message.customType !== "string" ||
      !this.#cardTypes.has(message.customType) ||
      !("details" in message)
    ) {
      return;
    }
    const marker = envoyCardMarker(message.details);
    if (marker?.wake === undefined) return;
    if (marker.wake === "startup") {
      this.#unseenStartup.delete(marker.envoyCard);
      if (this.#startTurnHold() !== undefined) this.#owed.add(marker.envoyCard);
    }
    this.#seen.push({ id: marker.envoyCard, run: this.#run, startup: marker.wake === "startup" });
    this.#arm(context);
  }

  agentStart(): void {
    this.#run += 1;
    this.#runActive = true;
  }

  agentEnd(context: CardWakeContext): void {
    this.#runActive = false;
    if (
      this.#unseenStartup.size > 0 ||
      this.#left.size > 0 ||
      this.#seen.some((card) => card.startup)
    ) {
      this.#arm(context);
    }
  }

  resumed(context: CardWakeContext, sessionId: string): void {
    const branch = readableBranch(context);
    this.#unreadable = branch === undefined ? sessionId : undefined;
    if (branch !== undefined) this.#left = leftUnread(branch, sessionId);
    const waiting = this.#left.size + this.#seen.length + this.#unseenStartup.size;
    if (branch === undefined || waiting > 0) this.#arm(context, STARTUP_TURN_POLL_MS);
  }

  noteIfIdle(context: Pick<CardWakeContext, "isIdle">): void {
    if (context.isIdle?.() === true) this.#runActive = false;
  }

  cancel(): void {
    this.#checkGeneration += 1;
    this.#checkDue = undefined;
    this.#seen = [];
    this.#left = new Set();
    this.#unreadable = undefined;
    this.#unseenStartup.clear();
    this.#owed.clear();
  }

  #startTurnHold(now = this.#deps.now(), recordRelease = false): number | undefined {
    const mark = this.#deps.startupTurn();
    if (mark === undefined || !this.#deps.isOwnSession(mark.session)) return undefined;
    const sentAt = mark.sentAt;
    if (sentAt === undefined) return STARTUP_TURN_POLL_MS;
    const capMs = this.#deps.startupTurnCapMs ?? STARTUP_TURN_CAP_MS;
    const left = sentAt + capMs - now;
    if (left > 0) return Math.min(left, STARTUP_TURN_POLL_MS);
    if (recordRelease) {
      this.#deps.record?.({ startupReleased: true, sentAt, capMs, at: now });
    }
    return undefined;
  }

  #arm(context: CardWakeContext, delayMs = 0): void {
    const due = this.#deps.now() + delayMs;
    if (this.#checkDue !== undefined && this.#checkDue <= due) return;
    this.#checkGeneration += 1;
    this.#checkDue = due;
    const generation = this.#checkGeneration;
    context.setTimeout(() => {
      if (generation !== this.#checkGeneration) return;
      this.#checkDue = undefined;
      this.#check(context);
    }, delayMs);
  }

  #check(context: CardWakeContext): void {
    if (this.#unreadable !== undefined) {
      this.resumed(context, this.#unreadable);
      return;
    }
    let wait: { readonly ms: number; readonly sentAt: number } | undefined;
    const now = this.#deps.now();
    for (const [id, sentAt] of this.#unseenStartup) {
      const left = sentAt + STARTUP_CARD_CAP_MS - now;
      if (left <= 0) this.#unseenStartup.delete(id);
      else if (wait === undefined || left < wait.ms) wait = { ms: left, sentAt };
    }
    if (wait !== undefined) {
      this.#deps.record?.({ unseenFor: wait.ms, at: now, sentAt: wait.sentAt });
      this.#arm(context, wait.ms);
      return;
    }
    const idle = context.isIdle?.();
    if (idle !== true) {
      if (idle === false && !this.#runActive && this.#seen.length + this.#left.size > 0) {
        this.#arm(context, BUSY_CHECK_POLL_MS);
        return;
      }
      this.#seen = this.#seen.filter((card) => card.startup);
      return;
    }
    this.#runActive = false;
    const held = this.#startTurnHold(now, this.#startupPhase);
    if (held !== undefined) {
      for (const card of this.#seen) {
        if (card.startup) this.#owed.add(card.id);
      }
      if (this.#seen.length + this.#left.size > 0) {
        this.#deps.record?.({ heldFor: held, at: now });
        this.#arm(context, held);
      }
      return;
    }
    const pending = new Set(
      this.#seen.filter((card) => card.startup || card.run === this.#run).map((card) => card.id)
    );
    const left = this.#left;
    const branch = pending.size + left.size === 0 ? [] : readableBranch(context);
    if (branch === undefined) {
      this.#arm(context, BUSY_CHECK_POLL_MS);
      return;
    }
    const unread =
      (pending.size === 0 ? 0 : unreadCards(branch, pending, this.#owed)) +
      sinceModelOutput(branch).filter((line) => left.has(field(line, "id"))).length;
    this.#seen = [];
    this.#left = new Set();
    this.#owed.clear();
    this.#startupPhase = false;
    if (unread === 0) return;
    this.#deps.record?.({ woke: unread });
    this.#deps.sendMessage(
      {
        customType: "envoy-message",
        content:
          unread === 1
            ? "1 Envoy message above arrived with no turn to read it: read it and act on it."
            : `${unread} Envoy messages above arrived with no turn to read them: read them and act on them.`,
        display: false,
        details: LOCAL_ENVOY_NOTICE,
      },
      { deliverAs: "nextTurn", triggerTurn: true }
    );
  }
}
