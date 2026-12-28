import { randomUUID } from "node:crypto";
import { jsonLineRecord } from "@legion/envoy-client/json-line-record";
import { type EnvoyPluginInterface, LOCAL_ENVOY_NOTICE } from "@legion/pi-shared/interface";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { shorterInterval } from "@legion/pi-shared/shorter-interval";
import { TURN_ASK_REASK_MS } from "@legion/pi-shared/turn-ask";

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
  readonly askTurn?: ((ask: string) => Promise<boolean> | undefined) | undefined;
  readonly forgetTurn?: ((ask: string) => void) | undefined;
  readonly reaskMs?: number | undefined;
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

export class CardWake {
  readonly #deps: CardWakeDeps;
  #run = 0;
  #runActive = false;
  #startupPhase = true;
  readonly #unseenStartup = new Map<string, number>();
  #seen: SeenCard[] = [];
  readonly #owed = new Set<string>();
  #checkDue: number | undefined;
  #checkGeneration = 0;
  #heldWake: { readonly ask: string; readonly unread: number } | undefined;

  constructor(deps: CardWakeDeps) {
    this.#deps = deps;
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

  startsTurn(context: CardWakeContext | undefined): boolean {
    if (context?.isIdle?.() === false) return false;
    return !(
      this.#startupPhase &&
      context?.isIdle?.() === true &&
      (context.mode === "rpc" || this.#startTurnHold() !== undefined)
    );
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
      message.customType !== "envoy-message" ||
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
    this.#heldWake = undefined;
  }

  agentEnd(context: CardWakeContext): void {
    this.#runActive = false;
    if (this.#unseenStartup.size > 0 || this.#seen.some((card) => card.startup)) {
      this.#arm(context);
    }
  }

  noteIfIdle(context: Pick<CardWakeContext, "isIdle">): void {
    if (context.isIdle?.() === true) this.#runActive = false;
  }

  cancel(): void {
    this.#checkGeneration += 1;
    this.#checkDue = undefined;
    this.#seen = [];
    this.#unseenStartup.clear();
    this.#owed.clear();
    this.#heldWake = undefined;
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
      if (idle === false && !this.#runActive && this.#seen.length > 0) {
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
      if (this.#seen.length > 0) {
        this.#deps.record?.({ heldFor: held, at: now });
        this.#arm(context, held);
      }
      return;
    }
    const pending = new Set(
      this.#seen.filter((card) => card.startup || card.run === this.#run).map((card) => card.id)
    );
    const unread =
      pending.size === 0
        ? 0
        : unreadCards(context.sessionManager.getBranch?.() ?? [], pending, this.#owed);
    this.#seen = [];
    this.#owed.clear();
    this.#startupPhase = false;
    if (unread === 0) return;
    this.#wake({ ask: `card-wake:${randomUUID()}`, unread }, context);
  }

  #wake(wake: { readonly ask: string; readonly unread: number }, context: CardWakeContext): void {
    const asking = this.#deps.askTurn?.(wake.ask);
    if (asking === undefined) {
      this.#sendWake(wake.unread);
      return;
    }
    this.#heldWake = wake;
    void asking.then((start) => {
      if (this.#heldWake !== wake) {
        if (start) this.#deps.forgetTurn?.(wake.ask);
        return;
      }
      if (start && context.isIdle?.() !== false) {
        this.#heldWake = undefined;
        this.#sendWake(wake.unread, wake.ask);
        return;
      }
      if (start) this.#deps.forgetTurn?.(wake.ask);
      context.setTimeout(() => {
        if (this.#heldWake === wake) this.#wake(wake, context);
      }, this.#deps.reaskMs ?? TURN_ASK_REASK_MS);
    });
  }

  #sendWake(unread: number, ask?: string): void {
    this.#deps.record?.({ woke: unread });
    const sent = this.#deps.sendMessage(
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
    if (ask !== undefined) {
      void Promise.resolve(sent).catch(() => this.#deps.forgetTurn?.(ask));
    }
  }
}
