import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import {
  type HandledIdentity,
  heldAs,
  isSameMessage,
  joins,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity";
import type { TakenBack } from "@legion/envoy-client/host/session-mail-host";
import { isTargetedPost } from "@legion/pi-shared/dispatch-user-turn";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
import {
  type CardForm,
  cardBytes,
  cardForm,
  eventCardForm,
  fitCard,
  isEventCardIdentity,
  isPersonCardIdentity,
} from "./card-room";
import type { CardIdentity, HandledOutcome } from "./host-records";
import { type HeldReplayNotice, type ReplayNotices, writtenNoticeId } from "./missed-messages";

export type CardDelivery = "card" | "aside" | "inert" | "notice";

export interface FrameClaim {
  settle(outcome: HandledOutcome): Promise<boolean>;
  release(): void;
}

interface Unwritten {
  readonly sessionID: string;
  readonly identity: HandledIdentity;
  readonly claim: FrameClaim;
}

type HostAnswer = "given-back" | "taken" | "gone";

interface UnwrittenCard extends Unwritten {
  readonly originalClaim: FrameClaim;
  readonly bytes: number;
  readonly content: string | readonly ContentBlock[];
  readonly deliverAs: CardDelivery;
  readonly delivery: DispatchDelivery | undefined;
  readonly byPerson: boolean;
  readonly tag: string | undefined;
  readonly hostTag: string | undefined;
  readonly topic: string | undefined;
  readonly handed:
    | {
        readonly at: number;
        readonly atMs: number;
        readonly bytes: number;
        readonly orderUntilPass: number;
        pending: boolean;
      }
    | undefined;
  isAskedBack: boolean;
}

interface CardOrigin {
  readonly tag?: string | undefined;
  readonly topic?: string | undefined;
  readonly byPerson?: boolean | undefined;
}

export interface HandedTurn extends Unwritten {
  readonly delivery: DispatchDelivery;
  readonly isCommand?: boolean;
}

interface UnwrittenTurn extends HandedTurn {
  claim: FrameClaim;
  handedAt: number | undefined;
  typeAgain: (() => Promise<unknown>) | undefined;
}

interface HeldNotice extends HeldReplayNotice {
  readonly sessionID: string;
  recorded: boolean;
  pending: boolean;
}

export interface UnwrittenFramesHost {
  sessionID(): string;
  hostIsOn(id: string): boolean;
  settled(): boolean;
  /** Whether a card may start a turn now; while not, a hand-back keeps such cards for later. */
  admitsTurns?(): boolean;
  recordsAnswer(): boolean;
  handCard(
    content: string | readonly ContentBlock[],
    deliverAs: CardDelivery,
    identity: HandledIdentity,
    dispatchMessageId: string | undefined,
    tag: string | undefined
  ): void | PromiseLike<void>;
  cardNotShown(sessionID: string, identity: HandledIdentity): void;
  handNotice(notice: HeldReplayNotice): void | PromiseLike<void>;
  cardOf(message: unknown): HandledIdentity | undefined;
  matchTurn(message: unknown): string | undefined;
  written(identity: HandledIdentity): Promise<HandledOutcome>;
  takesCardsBack(): boolean;
  cardTag(): string | undefined;
  withdraw(tag: string, forStop: boolean): HostAnswer;
  linesUnder(tag: string | undefined): readonly unknown[];
  turnWithdrawn(sessionID: string, messageID: string): void;
  handBackFailed(identity: HandledIdentity, error: unknown): void;
  handNoticeFailed(error: unknown): void;
  recordNotice(notice: HeldReplayNotice): void;
  noticeHanded(id: string): void;
  recordNoticeFailed(error: unknown): void;
  scheduleHandBack?(run: () => void): (() => void) | undefined;
  keepWholeCard(sessionID: string, identity: HandledIdentity, text: string): string | undefined;
}

function cardMessageId(delivery: DispatchDelivery | undefined): string | undefined {
  return isTargetedPost(delivery) ? delivery.id : undefined;
}

type EventCardBudget = "turn" | "inert";
type CardLines = Map<string | undefined, readonly HandledIdentity[]>;

const ORDER_WAIT_PASSES = 2;

function eventBudget({
  deliverAs,
  byPerson,
  identity,
}: UnwrittenCard): EventCardBudget | undefined {
  if (deliverAs === "notice" || !isEventCardIdentity(identity, byPerson)) return undefined;
  return deliverAs === "inert" ? "inert" : "turn";
}

function waitsForRoom(card: UnwrittenCard): boolean {
  return card.handed === undefined && !card.isAskedBack && eventBudget(card) !== undefined;
}

const noticeKey = (sessionID: string, id: string): string => JSON.stringify([sessionID, id]);

export class UnwrittenFrames {
  readonly #host: UnwrittenFramesHost;
  readonly #cards = new Map<FrameClaim, UnwrittenCard>();
  readonly #handedBytes = new Map<string, number>();
  readonly #inertSinceRun = new Map<string, { bytes: number }>();
  readonly #drainingCards = new Set<EventCardBudget>();
  readonly #turns = new Map<string, UnwrittenTurn>();
  #notices: HeldNotice[] = [];
  readonly #handedNotices = new Set<string>();
  readonly #unwrittenNotices = new Set<string>();
  #moments = 0;
  #handBackPass = 0;
  #cancelHandBack: (() => void) | undefined;

  constructor(host: UnwrittenFramesHost) {
    this.#host = host;
  }

  sendCard(
    session: string,
    content: string | readonly ContentBlock[],
    deliverAs: CardDelivery,
    identity: CardIdentity,
    claim: FrameClaim,
    delivery?: DispatchDelivery,
    origin?: CardOrigin
  ): "queued" | "closed" {
    if (!this.#host.hostIsOn(session)) {
      this.#host.cardNotShown(session, identity);
      claim.release();
      return "closed";
    }
    const card: UnwrittenCard = {
      sessionID: session,
      identity,
      claim,
      originalClaim: claim,
      bytes: cardBytes(content),
      content,
      deliverAs,
      delivery,
      byPerson: origin?.byPerson === true,
      tag: origin?.tag,
      hostTag: origin?.tag ?? this.#host.cardTag(),
      topic: origin?.topic,
      handed: undefined,
      isAskedBack: false,
    };
    this.#awaitWrite(card);
    const isInert = deliverAs === "inert" || deliverAs === "notice";
    if (isInert && !this.#host.settled()) return "queued";
    try {
      const budget = eventBudget(card);
      if (budget !== undefined) this.#handWaiting(budget, card);
      else this.#hand(card);
    } catch (error) {
      this.#stopAwaitingWrite(card);
      claim.release();
      throw error;
    }
    return "queued";
  }

  sendNotice(content: string, onceAs?: string): "stored" | "handed" | undefined {
    const sessionID = this.#host.sessionID();
    const id = onceAs ?? crypto.randomUUID();
    if (this.#handedNotices.has(noticeKey(sessionID, id))) return "stored";
    let notice = this.#heldNotice(sessionID, id);
    if (notice === undefined) {
      notice = {
        id,
        sessionID,
        content,
        once: onceAs !== undefined,
        recorded: false,
        pending: false,
      };
      this.#notices.push(notice);
    }
    if (onceAs !== undefined) this.#saveNotice(notice);
    this.handNotices();
    const held = this.#notices.includes(notice);
    if (held && onceAs === undefined) this.#saveNotice(notice);
    this.#syncHandBack();
    if (notice.recorded) return "stored";
    return held ? undefined : "handed";
  }

  restoreNotices({ held, handed }: ReplayNotices): void {
    const sessionID = this.#host.sessionID();
    for (const id of handed) this.#handedNotices.add(noticeKey(sessionID, id));
    for (const { id, content, once } of held) {
      if (this.#handedNotices.has(noticeKey(sessionID, id))) continue;
      if (this.#heldNotice(sessionID, id) !== undefined) continue;
      this.#notices.push({ id, sessionID, content, once, recorded: true, pending: false });
    }
    this.#syncHandBack();
  }

  #heldNotice(sessionID: string, id: string): HeldNotice | undefined {
    return this.#notices.find((held) => held.sessionID === sessionID && held.id === id);
  }

  #saveNotice(notice: HeldNotice): void {
    if (notice.recorded) return;
    try {
      this.#host.recordNotice(notice);
      notice.recorded = true;
    } catch (error) {
      this.#host.recordNoticeFailed(error);
    }
  }

  awaitTurn(messageID: string, turn: HandedTurn): void {
    this.#turns.set(messageID, {
      ...turn,
      handedAt: undefined,
      typeAgain: undefined,
    });
    this.#syncHandBack();
  }

  adopt(identity: HandledIdentity, claim: FrameClaim, tag: string): string | undefined {
    for (const [messageID, turn] of this.#turns) {
      if (!isSameMessage(turn.identity, identity)) continue;
      turn.claim = claim;
      return messageID;
    }
    const card = this.#findCard(
      (waiting) => !waiting.isAskedBack && isSameMessage(waiting.identity, identity)
    );
    if (card === undefined) return undefined;
    const adopted = { ...card, claim, tag: card.tag ?? card.hostTag ?? tag };
    this.#awaitWrite(adopted);
    return adopted.tag;
  }

  turnSubmitted(messageID: string, typeAgain?: () => Promise<unknown>): void {
    const turn = this.#turns.get(messageID);
    if (turn === undefined) return;
    turn.handedAt = this.#moments;
    turn.typeAgain = typeAgain;
    this.#syncHandBack();
  }

  #releaseTurn(messageID: string): void {
    const turn = this.#takeTurn(messageID);
    if (turn === undefined) return;
    this.#host.turnWithdrawn(turn.sessionID, messageID);
    turn.claim.release();
  }

  forgetTurn(messageID: string): void {
    this.#takeTurn(messageID);
  }

  takeBackTagged(tag: string, forStop: boolean): TakenBack {
    const card = this.#findCard((waiting) => waiting.tag === tag);
    const turn = this.#turns.get(tag);
    if (card === undefined && turn === undefined) return "seen";
    const isWithProgram = card === undefined || card.handed !== undefined;
    if (isWithProgram && this.#host.withdraw(tag, forStop) !== "given-back") {
      if (card !== undefined) card.isAskedBack = true;
      return "not-known";
    }
    if (card !== undefined) {
      this.#stopAwaitingWrite(card);
      if (!forStop) {
        this.#handWaiting();
        if (eventBudget(card) === "inert") this.#handWaiting("inert");
      }
    }
    if (turn !== undefined) {
      this.#takeTurn(tag);
      this.#host.turnWithdrawn(turn.sessionID, tag);
    }
    return "taken";
  }

  async written(message: unknown): Promise<void> {
    const card = this.#host.cardOf(message);
    const noticeId = writtenNoticeId(message);
    if (noticeId !== undefined) this.#noticeWritten(this.#host.sessionID(), noticeId);
    const waiting = card === undefined ? undefined : this.#writtenCard(card);
    if (waiting !== undefined) {
      this.#stopAwaitingWrite(waiting);
      const settled = this.#settleWritten(waiting);
      this.#handWaiting();
      if (eventBudget(waiting) === "inert") this.#handWaiting("inert");
      await settled;
    }
    if (this.#turns.size === 0) return;
    const messageID = this.#host.matchTurn(message);
    const turn = messageID === undefined ? undefined : this.#takeTurn(messageID);
    if (turn !== undefined) await this.#settleWritten(turn);
  }

  #noticeWritten(sessionID: string, id: string): void {
    const key = noticeKey(sessionID, id);
    if (!this.#unwrittenNotices.delete(key)) return;
    this.#notices = this.#notices.filter((held) => noticeKey(held.sessionID, held.id) !== key);
    this.#syncHandBack();
    this.#handedNotices.add(key);
    this.#recordHanded(id);
  }

  requestSent(sessionID: string): void {
    this.#inertSinceRun.delete(sessionID);
  }

  contextCleared(sessionID: string, resetAtMs: number | undefined): void {
    if (sessionID !== this.#host.sessionID() || this.#host.takesCardsBack()) return;
    if (resetAtMs === undefined) return;
    const admits = this.#host.admitsTurns?.() !== false;
    const lines: CardLines = new Map();
    for (const card of [...this.#cards.values()]) {
      if (card.sessionID !== sessionID || this.#cards.get(card.originalClaim) !== card) continue;
      if (card.handed === undefined || card.handed.pending || card.isAskedBack) continue;
      if (card.handed.atMs > resetAtMs) continue;
      try {
        if (this.#savedLine(card.hostTag, card.identity, lines)) {
          this.#settleShown(card);
          continue;
        }
        if (!admits && card.deliverAs !== "inert" && card.deliverAs !== "notice") continue;
        const waiting = { ...card, handed: undefined };
        this.#awaitWrite(waiting);
        if (eventBudget(waiting) === undefined) this.#hand(waiting);
      } catch (error) {
        this.#host.handBackFailed(card.identity, error);
      }
    }
    this.#handWaiting();
    this.#handWaiting("inert");
  }

  runAborted(): void {
    this.#moments += 1;
  }

  handBackWithdrawn(): void {
    const since = this.#moments;
    this.#moments += 1;
    this.#handBackPass += 1;
    const sessionID = this.#host.sessionID();
    const canHand = this.#host.recordsAnswer();
    const lines: CardLines = new Map();
    if (!this.#host.settled()) {
      if (canHand && this.#host.hostIsOn(sessionID)) {
        this.#confirmCardsWhileBusy(sessionID, lines);
        this.#handWaiting();
      }
      return;
    }
    this.handNotices();
    const answers = new Map<string, HostAnswer>();
    const admits = this.#host.admitsTurns?.() !== false;
    for (const card of [...this.#cards.values()]) {
      if (card.sessionID !== sessionID || this.#cards.get(card.originalClaim) !== card) continue;
      if (waitsForRoom(card)) continue;
      if (card.handed !== undefined && card.handed.at >= since) continue;
      if (!card.isAskedBack && !canHand) continue;
      if (!card.isAskedBack && !admits && card.deliverAs !== "inert" && card.deliverAs !== "notice")
        continue;
      try {
        const place = this.#takeBackCard(card, answers, lines);
        if (place === "in-session") this.#settleShown(card);
        else if (place === "free" && card.isAskedBack) {
          this.#stopAwaitingWrite(card);
          card.claim.release();
        } else if (place === "free") {
          const waiting = { ...card, handed: undefined };
          this.#awaitWrite(waiting);
          if (eventBudget(waiting) === undefined) this.#hand(waiting);
        }
      } catch (error) {
        this.#host.handBackFailed(card.identity, error);
      }
    }
    this.#handWaiting();
    this.#handWaiting("inert");
    const givesBack = this.#host.takesCardsBack();
    for (const [messageID, turn] of this.#turns) {
      if (turn.sessionID !== sessionID || turn.handedAt === undefined || turn.handedAt >= since) {
        continue;
      }
      try {
        const { typeAgain } = turn;
        const isAsked = givesBack && (turn.isCommand !== true || typeAgain !== undefined);
        const answer = isAsked ? this.#host.withdraw(messageID, false) : "gone";
        if (answer === "taken") continue;
        if (answer === "given-back" && typeAgain !== undefined) {
          void this.#typeAgain(messageID, turn, typeAgain);
        } else this.#releaseTurn(messageID);
      } catch (error) {
        this.#host.handBackFailed(turn.identity, error);
      }
    }
  }

  /** Cards waiting for the host to write them and turns waiting for their outcome. */
  waiting(): number {
    return this.#cards.size + this.#turns.size;
  }

  waitingForRequest(): readonly HandledIdentity[] {
    const sessionID = this.#host.sessionID();
    const waiting: HandledIdentity[] = [];
    let isFull = false;
    for (const card of this.#cards.values()) {
      if (card.sessionID !== sessionID || eventBudget(card) !== "inert") continue;
      if (!waitsForRoom(card)) continue;
      isFull ||= this.#formFor(card) === "wait";
      if (isFull) waiting.push(card.identity);
    }
    return waiting;
  }

  releaseOtherSessions(sessionID: string): void {
    const leaves = (frame: Unwritten): boolean => frame.sessionID !== sessionID;
    const cards = [...this.#cards.values()].filter(leaves);
    const turns = [...this.#turns].filter(([, turn]) => leaves(turn));
    for (const card of cards) this.#stopAwaitingWrite(card);
    for (const [messageID] of turns) this.#turns.delete(messageID);
    for (const { claim } of [...cards, ...turns.map(([, turn]) => turn)]) {
      claim.release();
    }
    for (const notice of this.#notices.filter((held) => held.sessionID !== sessionID)) {
      this.#unwrittenNotices.delete(noticeKey(notice.sessionID, notice.id));
    }
    this.#notices = this.#notices.filter((notice) => notice.sessionID === sessionID);
    this.#syncHandBack();
  }

  handNotices(): void {
    if (!this.#host.settled()) return;
    const sessionID = this.#host.sessionID();
    for (let index = 0; index < this.#notices.length; ) {
      const notice = this.#notices[index];
      if (notice === undefined || notice.sessionID !== sessionID || notice.pending) {
        index += 1;
        continue;
      }
      const key = noticeKey(notice.sessionID, notice.id);
      if (this.#unwrittenNotices.has(key)) {
        index += 1;
        continue;
      }
      if (notice.once) this.#unwrittenNotices.add(key);
      let result: void | PromiseLike<void>;
      try {
        const identity = { sessionId: notice.sessionID, source: "envoy", eventId: notice.id };
        const fitted = fitCard(
          notice.content,
          cardForm(cardBytes(notice.content)),
          (text) => this.#host.keepWholeCard(notice.sessionID, identity, text),
          { eventId: notice.id, topic: "envoy notice" }
        );
        result = this.#host.handNotice({ ...notice, content: fitted });
      } catch (error) {
        this.#unwrittenNotices.delete(key);
        this.#host.handNoticeFailed(error);
        return;
      }
      if (result !== undefined && typeof (result as PromiseLike<void>).then === "function") {
        notice.pending = true;
        (result as PromiseLike<void>).then(
          () => {
            const at = this.#notices.indexOf(notice);
            if (at < 0) return;
            if (!this.#host.hostIsOn(notice.sessionID)) return;
            notice.pending = false;
            if (notice.once) return;
            this.#notices.splice(at, 1);
            if (notice.recorded) {
              this.#handedNotices.add(key);
              this.#recordHanded(notice.id);
            }
          },
          (error: unknown) => {
            if (!this.#notices.includes(notice)) return;
            notice.pending = false;
            this.#unwrittenNotices.delete(key);
            this.#host.handNoticeFailed(error);
          }
        );
        index += 1;
        continue;
      }
      if (notice.once) {
        index += 1;
        continue;
      }
      this.#notices.splice(index, 1);
      if (!notice.recorded) continue;
      this.#handedNotices.add(key);
      this.#recordHanded(notice.id);
    }
    this.#syncHandBack();
  }

  stopHandBack(): void {
    this.#cancelHandBack?.();
    this.#cancelHandBack = undefined;
  }

  #syncHandBack(): void {
    if (this.#host.scheduleHandBack === undefined) return;
    const pending =
      this.#cards.size > 0 ||
      this.#notices.length > 0 ||
      [...this.#turns.values()].some((turn) => turn.handedAt !== undefined);
    if (pending) {
      this.#cancelHandBack ??= this.#host.scheduleHandBack(() => this.handBackWithdrawn());
    } else {
      this.stopHandBack();
    }
  }

  #recordHanded(id: string): void {
    try {
      this.#host.noticeHanded(id);
    } catch (error) {
      this.#host.recordNoticeFailed(error);
    }
  }

  #takeBackCard(
    { hostTag, handed, identity }: UnwrittenCard,
    answers: Map<string, HostAnswer>,
    lines: CardLines
  ): "free" | "in-session" | "with-run" {
    if (handed === undefined) return "free";
    if (hostTag === undefined || handed.pending) {
      if (this.#savedLine(hostTag, identity, lines)) return "in-session";
      return handed.pending ? "with-run" : "free";
    }
    const answer = answers.get(hostTag) ?? this.#host.withdraw(hostTag, false);
    answers.set(hostTag, answer);
    if (answer === "taken") return "with-run";
    return answer === "gone" && this.#savedLine(hostTag, identity, lines) ? "in-session" : "free";
  }

  #savedLine(tag: string | undefined, identity: HandledIdentity, lines: CardLines): boolean {
    let cards = lines.get(tag);
    if (cards === undefined) {
      cards = this.#host.linesUnder(tag).flatMap((line) => {
        const shown = this.#host.cardOf(line);
        return shown === undefined ? [] : [shown];
      });
      lines.set(tag, cards);
    }
    return cards.some((shown) => joins(identity, shown));
  }

  #confirmCardsWhileBusy(sessionID: string, lines: CardLines): void {
    const waiting = this.#findCard(
      (card) => card.sessionID === sessionID && waitsForRoom(card) && eventBudget(card) === "turn"
    );
    if (waiting === undefined) return;
    for (const card of this.#cards.values()) {
      const { handed, hostTag, identity } = card;
      if (card.sessionID !== sessionID || handed === undefined) continue;
      try {
        if (this.#savedLine(hostTag, identity, lines)) this.#settleShown(card);
      } catch (error) {
        this.#host.handBackFailed(identity, error);
      }
    }
  }

  #settleShown(card: UnwrittenCard): void {
    this.#stopAwaitingWrite(card);
    this.#settleWritten(card).catch((error: unknown) =>
      this.#host.handBackFailed(card.identity, error)
    );
  }

  #hand(card: UnwrittenCard): boolean {
    const form = this.#formFor(card);
    if (form === "wait") return false;
    const content = fitCard(
      card.content,
      form,
      (text) => this.#host.keepWholeCard(card.sessionID, card.identity, text),
      { eventId: card.identity.eventId, topic: card.topic, sender: card.identity.sender }
    );
    const budget = eventBudget(card);
    const placement = {
      at: this.#moments,
      atMs: Date.now(),
      bytes: content === card.content ? card.bytes : cardBytes(content),
      orderUntilPass: this.#handBackPass + ORDER_WAIT_PASSES,
      pending: budget !== undefined,
    };
    const inertRoom =
      budget === "inert" ? (this.#inertSinceRun.get(card.sessionID) ?? { bytes: 0 }) : undefined;
    if (inertRoom !== undefined) {
      inertRoom.bytes += placement.bytes;
      this.#inertSinceRun.set(card.sessionID, inertRoom);
    }
    const handed = { ...card, handed: placement };
    this.#awaitWrite(handed);
    const retry = () => {
      const latest = this.#cards.get(card.originalClaim);
      if (latest?.handed !== placement) return;
      if (inertRoom !== undefined) inertRoom.bytes -= placement.bytes;
      const isAsSent = latest === handed && !latest.isAskedBack;
      this.#awaitWrite(isAsSent ? card : { ...latest, handed: undefined });
    };
    try {
      const sent = this.#host.handCard(
        content,
        card.deliverAs,
        card.identity,
        cardMessageId(card.delivery),
        card.hostTag
      );
      if (sent === undefined) {
        placement.pending = false;
      } else {
        void Promise.resolve(sent).then(
          () => {
            placement.pending = false;
            if (
              budget !== undefined &&
              this.#host.sessionID() === card.sessionID &&
              this.#cards.get(card.originalClaim)?.handed === placement
            ) {
              this.#handWaiting(budget);
            }
          },
          (error: unknown) => {
            retry();
            this.#host.handBackFailed(card.identity, error);
          }
        );
      }
    } catch (error) {
      retry();
      throw error;
    }
    return !placement.pending || this.#cards.get(card.originalClaim)?.handed !== placement;
  }

  #formFor(card: UnwrittenCard): CardForm | "wait" {
    if (isPersonCardIdentity(card.identity, card.byPerson)) return { kind: "whole" };
    const budget = eventBudget(card);
    if (budget === undefined) return cardForm(card.bytes);
    const bytes =
      budget === "inert"
        ? this.#inertSinceRun.get(card.sessionID)?.bytes
        : this.#handedBytes.get(card.sessionID);
    return eventCardForm(card.bytes, bytes ?? 0) ?? "wait";
  }

  #handWaiting(budget: EventCardBudget = "turn", arrived?: UnwrittenCard): void {
    if (this.#drainingCards.has(budget)) return;
    const sessionID = this.#host.sessionID();
    this.#drainingCards.add(budget);
    try {
      for (const card of this.#cards.values()) {
        if (card.sessionID !== sessionID || eventBudget(card) !== budget) continue;
        const pending = card.handed?.pending ? card.handed : undefined;
        if (pending === undefined && !waitsForRoom(card)) continue;
        if (pending !== undefined) {
          if (this.#handBackPass < pending.orderUntilPass) return;
          continue;
        }
        if (
          !this.#host.hostIsOn(sessionID) ||
          !this.#host.recordsAnswer() ||
          (budget === "inert" ? !this.#host.settled() : this.#host.admitsTurns?.() === false)
        ) {
          return;
        }
        try {
          if (!this.#hand(card)) return;
        } catch (error) {
          if (card === arrived) throw error;
          this.#host.handBackFailed(card.identity, error);
          return;
        }
      }
    } finally {
      this.#drainingCards.delete(budget);
    }
  }

  async #typeAgain(
    messageID: string,
    turn: UnwrittenTurn,
    typeAgain: () => Promise<unknown>
  ): Promise<void> {
    turn.handedAt = undefined;
    turn.typeAgain = undefined;
    try {
      this.#host.turnWithdrawn(turn.sessionID, messageID);
      await typeAgain();
    } catch (error) {
      this.#host.handBackFailed(turn.identity, error);
    }
    turn.handedAt ??= this.#moments;
    this.#syncHandBack();
  }

  #takeTurn(messageID: string): UnwrittenTurn | undefined {
    const turn = this.#turns.get(messageID);
    this.#turns.delete(messageID);
    this.#syncHandBack();
    return turn;
  }

  async #settleWritten({ identity, claim }: Unwritten): Promise<void> {
    try {
      await claim.settle(await this.#host.written(identity));
    } catch (error) {
      claim.release();
      throw error;
    }
  }

  #findCard(matches: (card: UnwrittenCard) => boolean): UnwrittenCard | undefined {
    for (const card of this.#cards.values()) if (matches(card)) return card;
    return undefined;
  }

  #writtenCard(card: HandledIdentity): UnwrittenCard | undefined {
    const handed = (matches: (identity: HandledIdentity) => boolean) =>
      this.#findCard((held) => held.handed !== undefined && matches(held.identity));
    return (
      handed((identity) => joins(identity, card)) ??
      handed((identity) => repeats(heldAs(identity, STILL_HELD), card, 0))
    );
  }

  #awaitWrite(card: UnwrittenCard): void {
    const previous = this.#cards.get(card.originalClaim);
    this.#cards.set(card.originalClaim, card);
    const before =
      previous !== undefined && eventBudget(previous) !== "inert"
        ? (previous.handed?.bytes ?? 0)
        : 0;
    const after = eventBudget(card) === "inert" ? 0 : (card.handed?.bytes ?? 0);
    this.#adjustHandedBytes(card.sessionID, after - before);
    this.#syncHandBack();
  }

  #stopAwaitingWrite(card: UnwrittenCard): void {
    if (this.#cards.get(card.originalClaim) !== card) return;
    this.#cards.delete(card.originalClaim);
    if (eventBudget(card) !== "inert") {
      this.#adjustHandedBytes(card.sessionID, -(card.handed?.bytes ?? 0));
    }
    this.#syncHandBack();
  }

  #adjustHandedBytes(session: string, delta: number): void {
    if (delta === 0) return;
    const bytes = (this.#handedBytes.get(session) ?? 0) + delta;
    if (bytes === 0) this.#handedBytes.delete(session);
    else this.#handedBytes.set(session, bytes);
  }
}
