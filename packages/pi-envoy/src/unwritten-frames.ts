import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import { refusedForGood } from "@legion/envoy-client/dispatch-http";
import {
  type HandledIdentity,
  heldAs,
  isSameMessage,
  joins,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity";
import type { TakenBack } from "@legion/envoy-client/host/session-mail-host";
import { handledAttemptKey, isTargetedPost } from "@legion/pi-shared/dispatch-user-turn";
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
import { newestResetBoundary } from "./transcript-branch";

export type CardDelivery = "card" | "aside" | "inert" | "notice";

export const STOP_SAVE_WAIT_MS = 1_500;

const TEXT_TURN_RAN: HandledOutcome = {
  kind: "passed-over",
  shown: false,
  reason: "this Oh My Pi took the message as text and does not say which line holds it",
};

export interface FrameClaim {
  settle(outcome: HandledOutcome): Promise<boolean>;
  release(): void;
}

export interface TurnClaim extends FrameClaim {
  reopen(): void;
}

interface Unwritten {
  readonly sessionID: string;
  readonly identity: HandledIdentity;
  readonly claim: FrameClaim;
}

type StopState = "saving" | "saved" | "asked-back" | undefined;

type HostAnswer = "given-back" | "taken" | "gone";

interface UnwrittenCard extends Unwritten {
  readonly originalClaim: FrameClaim;
  readonly bytes: number;
  readonly content: string | readonly ContentBlock[];
  readonly deliverAs: CardDelivery;
  readonly delivery: DispatchDelivery | undefined;
  readonly isPersons: boolean;
  readonly byPerson: boolean;
  readonly turn: HandedTurn | undefined;
  readonly tag: string | undefined;
  readonly hostTag: string | undefined;
  readonly topic: string | undefined;
  readonly isCurrent: (() => boolean) | undefined;
  readonly handed:
    | {
        readonly at: number;
        readonly resetSeen: { readonly id: unknown } | undefined;
        readonly bytes: number;
        readonly inertRoom: { bytes: number } | undefined;
        readonly orderUntilPass: number;
        pending: boolean;
        isCleared: boolean;
      }
    | undefined;
  isStopped: boolean;
  stop: StopState;
}

export interface StoppedFrame extends Unwritten {
  readonly delivery: DispatchDelivery;
  readonly isCard?: true;
  readonly mayBeRepeat?: boolean;
}

export interface HandedTurn extends StoppedFrame {
  readonly claim: TurnClaim;
  readonly via: "card" | "text" | "typed";
  readonly isCommand?: boolean;
  readonly isNative?: boolean;
}

interface UnwrittenTurn extends HandedTurn {
  claim: TurnClaim;
  handedAt: number | undefined;
  typeAgain: (() => Promise<unknown>) | undefined;
  stop: StopState;
}

interface WithdrawnFrame extends StoppedFrame {
  readonly messageID: string;
  readonly withdrawnAt: number;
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
  tellStopped(frame: StoppedFrame, withdrawn: boolean): Promise<HandledOutcome>;
  tellUnreadStopped(card: HandedTurn): Promise<void>;
  takesCardsBack(): boolean;
  cardTag(): string | undefined;
  withdraw(tag: string, forStop: boolean): HostAnswer;
  linesUnder(tag: string | undefined): readonly unknown[];
  turnWithdrawn(sessionID: string, messageID: string): void;
  handBackFailed(identity: HandledIdentity, error: unknown): void;
  tellStoppedFailed(messageID: string, error: unknown): void;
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

const RESERVED: FrameClaim = { settle: async () => true, release: () => undefined };

function eventBudget({
  deliverAs,
  isPersons,
  byPerson,
  turn,
  identity,
}: UnwrittenCard): EventCardBudget | undefined {
  if (
    deliverAs === "notice" ||
    isPersons ||
    turn !== undefined ||
    !isEventCardIdentity(identity, byPerson)
  ) {
    return undefined;
  }
  return deliverAs === "inert" ? "inert" : "turn";
}

function waitsForRoom(card: UnwrittenCard): boolean {
  return (
    card.handed === undefined &&
    card.stop === undefined &&
    !card.isStopped &&
    eventBudget(card) !== undefined
  );
}

const noticeKey = (sessionID: string, id: string): string => JSON.stringify([sessionID, id]);

export class UnwrittenFrames {
  readonly #host: UnwrittenFramesHost;
  readonly #cards = new Map<FrameClaim, UnwrittenCard>();
  readonly #handedBytes = new Map<string, number>();
  readonly #inertSinceRun = new Map<string, { bytes: number }>();
  readonly #drainingCards = new Set<EventCardBudget>();
  readonly #turns = new Map<string, UnwrittenTurn>();
  readonly #untold = new Set<WithdrawnFrame>();
  readonly #stopReports = new Map<string, Promise<HandledOutcome>>();
  readonly #unread = new Set<HandedTurn>();
  readonly #unreadStopped = new Set<HandedTurn>();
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
    isPersons = false,
    handoff?:
      | HandedTurn
      | {
          readonly tag?: string | undefined;
          readonly topic?: string | undefined;
          readonly byPerson?: boolean | undefined;
          readonly turn?: HandedTurn | undefined;
          readonly isCurrent?: (() => boolean) | undefined;
        }
  ): "queued" | "closed" {
    if (!this.#host.hostIsOn(session)) {
      this.#host.cardNotShown(session, identity);
      claim.release();
      return "closed";
    }
    const options = handoff !== undefined && "claim" in handoff ? { turn: handoff } : handoff;
    const turn = options?.turn;
    const tag =
      options?.tag ?? (turn && handledAttemptKey(turn.delivery.id, turn.delivery.attempt));
    const card: UnwrittenCard = {
      sessionID: session,
      identity,
      claim,
      originalClaim: claim,
      bytes: cardBytes(content),
      content,
      deliverAs,
      delivery,
      isPersons,
      byPerson: options?.byPerson === true,
      turn,
      tag,
      hostTag: tag ?? this.#host.cardTag(),
      topic: options?.topic,
      isCurrent: options?.isCurrent,
      handed: undefined,
      isStopped: false,
      stop: undefined,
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
      handedAt: turn.via === "text" ? this.#moments : undefined,
      typeAgain: undefined,
      stop: undefined,
    });
    this.#syncHandBack();
  }

  adopt(identity: HandledIdentity, claim: TurnClaim, tag: string): string | undefined {
    const isWaiting = (frame: UnwrittenCard | UnwrittenTurn): boolean =>
      frame.stop === undefined && isSameMessage(frame.identity, identity);
    for (const [messageID, turn] of this.#turns) {
      if (!isWaiting(turn)) continue;
      turn.claim = claim;
      return messageID;
    }
    const card = this.#findCard((waiting) => isWaiting(waiting) && !waiting.isStopped);
    if (card === undefined) return undefined;
    if (card.handed === undefined && card.isCurrent?.() === false) {
      this.#stopAwaitingWrite(card);
      card.claim.release();
      return undefined;
    }
    const adopted = {
      ...card,
      claim,
      tag: card.tag ?? card.hostTag ?? tag,
      turn: undefined,
      isPersons: false,
      isCurrent: undefined,
    };
    this.#awaitWrite(adopted);
    return adopted.tag;
  }

  takeCommands(sessionID: string): readonly {
    readonly identity: HandledIdentity;
    readonly end: Promise<HandledOutcome>;
  }[] {
    return [...this.#turns.values()].flatMap((turn) => {
      const isOfRelay = turn.isCommand === true && turn.isNative !== true;
      if (turn.sessionID !== sessionID || !isOfRelay || turn.stop !== undefined) return [];
      const end = Promise.withResolvers<HandledOutcome>();
      turn.claim = {
        async settle(outcome) {
          end.resolve(outcome);
          return true;
        },
        release: () => end.reject(new Error("Oh My Pi gave the command back unwritten")),
        reopen: () => undefined,
      };
      return [{ identity: turn.identity, end: end.promise }];
    });
  }

  taggedTurns(sessionID: string): ReadonlyMap<string, HandedTurn> {
    const tagged = new Map<string, HandedTurn>();
    for (const [messageID, turn] of this.#turns) {
      if (turn.via === "typed" && turn.sessionID === sessionID) tagged.set(messageID, turn);
    }
    for (const card of this.#cards.values()) {
      const { tag, turn } = card;
      if (tag === undefined || turn === undefined || card.sessionID !== sessionID) continue;
      tagged.set(tag, turn);
    }
    return tagged;
  }

  turnSubmitted(messageID: string, typeAgain?: () => Promise<unknown>): void {
    const turn = this.#turns.get(messageID);
    if (turn === undefined) return;
    turn.handedAt = this.#moments;
    turn.typeAgain = typeAgain;
    this.#syncHandBack();
  }

  async turnStopped(tag: string, save: (turn: HandedTurn) => Promise<void>): Promise<void> {
    await Promise.all(
      this.#tagged(tag).map(async ({ turn, waiting }) => {
        waiting.stop = "saving";
        await save(turn);
        waiting.stop = "saved";
      })
    );
  }

  cardsStopped(
    sessionID: string,
    save: (card: StoppedFrame) => Promise<void>
  ): readonly Promise<void>[] {
    return [...this.#cards.values()].flatMap((card) => {
      const { identity, claim, delivery } = card;
      if (card.sessionID !== sessionID || !card.isPersons || card.isStopped) return [];
      if (delivery === undefined || card.tag !== undefined) return [];
      card.isStopped = true;
      const frame: StoppedFrame = {
        sessionID,
        identity,
        claim,
        delivery,
        isCard: true,
        mayBeRepeat: true,
      };
      return [this.#saveThenTell(delivery.id, frame, save)];
    });
  }

  async turnEnded(messageID: string, outcome: HandledOutcome): Promise<void> {
    await this.#takeTurn(messageID)?.claim.settle(outcome);
  }

  async turnWithdrawn(
    tag: string,
    reason: string,
    save: (turn: HandedTurn) => Promise<void>
  ): Promise<boolean> {
    const found = this.#tagged(tag);
    this.#takeTurn(tag);
    for (const { waiting } of found) this.#stopAwaitingWrite(waiting);
    this.#handWaiting();
    const mayBeRepeat = found.some(({ turn }) => turn.mayBeRepeat === true);
    const ends = await Promise.all(
      found.map(({ turn }) =>
        this.withdrawUnhanded(turn.delivery.id, { ...turn, mayBeRepeat }, reason, save)
      )
    );
    return ends.length > 0 && ends.every((isSaved) => isSaved);
  }

  async withdrawUnhanded(
    messageID: string,
    turn: HandedTurn,
    reason: string,
    save: (turn: HandedTurn) => Promise<void>
  ): Promise<boolean> {
    this.#dropTyped(messageID, turn);
    if (turn.mayBeRepeat) {
      await this.#saveThenTell(messageID, turn, save);
      return false;
    }
    const late = Promise.withResolvers<undefined>();
    const timer = setTimeout(() => late.resolve(undefined), STOP_SAVE_WAIT_MS);
    try {
      const settled = turn.claim.settle({ kind: "withdrawn", shown: false, reason });
      const saved = await Promise.race([settled, late.promise]);
      if (saved !== undefined) return saved;
    } finally {
      clearTimeout(timer);
    }
    turn.claim.reopen();
    void this.tellWithdrawn(messageID, turn);
    return false;
  }

  tellWithdrawn(messageID: string, turn: HandedTurn): Promise<void> {
    return this.#tellWithdrawn({ ...turn, messageID, withdrawnAt: this.#moments });
  }

  releaseTurn(messageID: string): void {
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
      if (card !== undefined) card.stop = "asked-back";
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
      if (waiting.turn !== undefined && this.#host.settled()) this.#unread.add(waiting.turn);
      const settled = waiting.isStopped ? undefined : this.#settleWritten(waiting);
      this.#handWaiting();
      if (eventBudget(waiting) === "inert") this.#handWaiting("inert");
      if (settled !== undefined) await settled;
    }
    if (this.#turns.size === 0) return;
    const messageID = this.#host.matchTurn(message);
    const turn = messageID === undefined ? undefined : this.#takeTurn(messageID);
    if (turn !== undefined) await this.#settleTurn(turn);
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
    for (const card of this.#unread) if (card.sessionID === sessionID) this.#unread.delete(card);
  }

  unreadStopped(sessionID: string): void {
    const told = new Set<string>();
    for (const card of this.#unread) {
      if (card.sessionID !== sessionID) continue;
      this.#unread.delete(card);
      const attempt = handledAttemptKey(card.delivery.id, card.delivery.attempt);
      if (told.has(attempt)) continue;
      told.add(attempt);
      void this.#tellUnreadStopped(card);
    }
  }

  contextCleared(sessionID: string): void {
    if (sessionID !== this.#host.sessionID() || this.#host.takesCardsBack()) return;
    const reset = newestResetBoundary(this.#host.linesUnder(undefined));
    if (reset === undefined) return;
    const lines: CardLines = new Map();
    for (const card of [...this.#cards.values()]) {
      if (card.sessionID !== sessionID || this.#cards.get(card.originalClaim) !== card) continue;
      const { handed } = card;
      if (handed?.resetSeen === undefined || handed.resetSeen.id === reset) continue;
      if (handed.pending) handed.isCleared = true;
      else this.#giveBackCleared(card, lines);
    }
    this.#handWaiting();
    this.#handWaiting("inert");
  }

  #giveBackCleared(card: UnwrittenCard, lines: CardLines): void {
    if (card.stop !== undefined || (card.isStopped && card.claim !== RESERVED)) return;
    try {
      if (this.#savedLine(card.hostTag, card.identity, lines)) {
        this.#settleShown(card);
        return;
      }
      if (card.handed?.inertRoom !== undefined) card.handed.inertRoom.bytes -= card.handed.bytes;
      if (card.claim === RESERVED || card.isCurrent?.() === false) {
        this.#stopAwaitingWrite(card);
        card.claim.release();
        return;
      }
      const waiting = { ...card, handed: undefined };
      this.#awaitWrite(waiting);
      const admits = this.#host.admitsTurns?.() !== false;
      if (!admits && card.deliverAs !== "inert" && card.deliverAs !== "notice") return;
      if (eventBudget(waiting) === undefined) this.#hand(waiting);
    } catch (error) {
      this.#host.handBackFailed(card.identity, error);
    }
  }

  runAborted(): void {
    this.#moments += 1;
  }

  async textTurnsEnded(): Promise<void> {
    for (const [messageID, turn] of this.#turns) {
      if (turn.via !== "text" || turn.sessionID !== this.#host.sessionID()) continue;
      this.#turns.delete(messageID);
      this.#syncHandBack();
      await this.#settleTurn(turn);
    }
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
      if (card.stop === "saved" && card.turn !== undefined) {
        void this.#tellUnplacedCard(card, card.turn);
      }
      const isAskedBack = card.stop === "asked-back";
      if (!isAskedBack && (card.stop !== undefined || !canHand)) continue;
      if (!isAskedBack && !admits && card.deliverAs !== "inert" && card.deliverAs !== "notice")
        continue;
      try {
        const place = this.#takeBackCard(card, answers, lines);
        if (place === "in-session") this.#settleShown(card);
        else if (place === "free" && (isAskedBack || card.isCurrent?.() === false)) {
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
      if (turn.stop === "saving") continue;
      if (turn.stop === "saved") {
        void this.#tellUnplaced(messageID, turn);
        continue;
      }
      try {
        const { typeAgain } = turn;
        const isAsked = givesBack && (turn.isCommand !== true || typeAgain !== undefined);
        const answer = isAsked ? this.#host.withdraw(messageID, false) : "gone";
        if (answer === "taken") continue;
        if (answer === "given-back" && typeAgain !== undefined) {
          void this.#typeAgain(messageID, turn, typeAgain);
        } else this.releaseTurn(messageID);
      } catch (error) {
        this.#host.handBackFailed(turn.identity, error);
      }
    }
    for (const turn of this.#untold) {
      if (turn.sessionID === sessionID && turn.withdrawnAt < since) void this.#tellWithdrawn(turn);
    }
    for (const card of this.#unreadStopped) {
      if (card.sessionID === sessionID) void this.#tellUnreadStopped(card);
    }
  }

  /** Cards waiting for the host to write them and turns waiting for their outcome. */
  waiting(): number {
    let cards = 0;
    for (const card of this.#cards.values()) if (card.claim !== RESERVED) cards += 1;
    return cards + this.#turns.size;
  }

  waitingForRequest(): readonly {
    readonly claim: FrameClaim;
    readonly identity: HandledIdentity;
  }[] {
    const sessionID = this.#host.sessionID();
    const waiting: { readonly claim: FrameClaim; readonly identity: HandledIdentity }[] = [];
    let isFull = false;
    for (const card of this.#cards.values()) {
      if (card.sessionID !== sessionID || eventBudget(card) !== "inert") continue;
      if (!waitsForRoom(card) || card.isCurrent?.() === false) continue;
      isFull ||= this.#formFor(card) === "wait";
      if (isFull) waiting.push({ claim: card.originalClaim, identity: card.identity });
    }
    return waiting;
  }

  releaseOtherSessions(sessionID: string): void {
    const leaves = (frame: Unwritten): boolean => frame.sessionID !== sessionID;
    const cards = [...this.#cards.values()].filter(leaves);
    const turns = [...this.#turns].filter(([, turn]) => leaves(turn));
    const withdrawn = [...this.#untold].filter(leaves);
    for (const card of cards) this.#stopAwaitingWrite(card);
    for (const [messageID] of turns) this.#turns.delete(messageID);
    for (const turn of withdrawn) this.#untold.delete(turn);
    for (const cards of [this.#unread, this.#unreadStopped]) {
      for (const card of cards) if (leaves(card)) cards.delete(card);
    }
    for (const { claim } of [...cards, ...turns.map(([, turn]) => turn), ...withdrawn]) {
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
      this.#untold.size > 0 ||
      this.#unreadStopped.size > 0 ||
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
    { hostTag, handed, identity, claim }: UnwrittenCard,
    answers: Map<string, HostAnswer>,
    lines: CardLines
  ): "free" | "in-session" | "with-run" {
    if (handed === undefined) return "free";
    if (hostTag === undefined || handed.pending) {
      if (this.#savedLine(hostTag, identity, lines)) return "in-session";
      return handed.pending || claim === RESERVED ? "with-run" : "free";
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
    if (card.isStopped) return;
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
    const inertRoom =
      budget === "inert" ? (this.#inertSinceRun.get(card.sessionID) ?? { bytes: 0 }) : undefined;
    const placement = {
      at: this.#moments,
      resetSeen: this.#host.takesCardsBack()
        ? undefined
        : { id: newestResetBoundary(this.#host.linesUnder(undefined)) },
      bytes: content === card.content ? card.bytes : cardBytes(content),
      inertRoom,
      orderUntilPass: this.#handBackPass + ORDER_WAIT_PASSES,
      pending: budget !== undefined,
      isCleared: false,
    };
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
      if (latest.claim === RESERVED) this.#stopAwaitingWrite(latest);
      else this.#awaitWrite(latest === handed ? card : { ...latest, handed: undefined });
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
            const latest = this.#cards.get(card.originalClaim);
            if (
              budget === undefined ||
              this.#host.sessionID() !== card.sessionID ||
              latest?.handed !== placement
            ) {
              return;
            }
            if (placement.isCleared) this.#giveBackCleared(latest, new Map());
            this.#handWaiting(budget);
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
    if (
      card.isPersons ||
      card.turn !== undefined ||
      isPersonCardIdentity(card.identity, card.byPerson)
    ) {
      return { kind: "whole" };
    }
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
        if (card.isCurrent?.() === false) {
          if (card.claim === RESERVED) continue;
          if (pending !== undefined)
            this.#awaitWrite({ ...card, claim: RESERVED, isStopped: true });
          else this.#stopAwaitingWrite(card);
          card.claim.release();
          continue;
        }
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

  #tellUnplaced(messageID: string, turn: UnwrittenTurn): Promise<void> {
    this.#turns.delete(messageID);
    this.#syncHandBack();
    return this.#tellStopped(messageID, turn, false, () => {
      this.#turns.set(messageID, turn);
      this.#syncHandBack();
    });
  }

  #tellUnplacedCard(card: UnwrittenCard, turn: HandedTurn): Promise<void> {
    this.#stopAwaitingWrite(card);
    return this.#tellStopped(turn.delivery.id, turn, false, () => this.#awaitWrite(card));
  }

  async #saveThenTell<Frame extends StoppedFrame>(
    messageID: string,
    frame: Frame,
    save: (frame: Frame) => Promise<void>
  ): Promise<void> {
    const late = Promise.withResolvers<void>();
    const timer = setTimeout(() => late.resolve(), STOP_SAVE_WAIT_MS);
    try {
      await save(frame);
      const told = this.#tellWithdrawn({ ...frame, messageID, withdrawnAt: this.#moments });
      await Promise.race([told, late.promise]);
    } finally {
      clearTimeout(timer);
    }
  }

  #tellWithdrawn(turn: WithdrawnFrame): Promise<void> {
    this.#untold.delete(turn);
    this.#syncHandBack();
    return this.#tellStopped(turn.messageID, turn, turn.mayBeRepeat !== true, () => {
      this.#untold.add(turn);
      this.#syncHandBack();
    });
  }

  async #tellUnreadStopped(card: HandedTurn): Promise<void> {
    this.#unreadStopped.delete(card);
    try {
      await this.#host.tellUnreadStopped(card);
    } catch (error) {
      if (this.#host.sessionID() === card.sessionID && !refusedForGood(error)) {
        this.#unreadStopped.add(card);
      }
      this.#host.tellStoppedFailed(card.delivery.id, error);
    }
    this.#syncHandBack();
  }

  #reportStop(turn: StoppedFrame, withdrawn: boolean): Promise<HandledOutcome> {
    const attempt = handledAttemptKey(turn.delivery.id, turn.delivery.attempt);
    const earlier = this.#stopReports.get(attempt);
    if (earlier !== undefined) return earlier;
    const report = this.#host.tellStopped(turn, withdrawn);
    this.#stopReports.set(attempt, report);
    report.catch(() => this.#stopReports.delete(attempt));
    return report;
  }

  async #tellStopped(
    messageID: string,
    turn: StoppedFrame,
    withdrawn: boolean,
    keep: () => void
  ): Promise<void> {
    try {
      const outcome = await this.#reportStop(turn, withdrawn);
      this.#dropTyped(messageID, turn);
      await turn.claim.settle(outcome);
    } catch (error) {
      if (this.#host.sessionID() === turn.sessionID) keep();
      else turn.claim.release();
      this.#host.tellStoppedFailed(messageID, error);
    }
  }

  #dropTyped(messageID: string, frame: StoppedFrame | HandedTurn): void {
    if (frame.isCard === true || ("via" in frame && frame.via === "card")) return;
    this.#host.turnWithdrawn(frame.sessionID, messageID);
  }

  #tagged(
    tag: string
  ): readonly { readonly turn: HandedTurn; readonly waiting: UnwrittenCard | UnwrittenTurn }[] {
    const typed = this.#turns.get(tag);
    if (typed !== undefined) return [{ turn: typed, waiting: typed }];
    return [...this.#cards.values()].flatMap((card) =>
      card.tag !== tag || card.turn === undefined ? [] : [{ turn: card.turn, waiting: card }]
    );
  }

  #takeTurn(messageID: string): UnwrittenTurn | undefined {
    const turn = this.#turns.get(messageID);
    this.#turns.delete(messageID);
    this.#syncHandBack();
    return turn;
  }

  async #settleTurn(turn: UnwrittenTurn): Promise<void> {
    if (turn.via === "text") await turn.claim.settle(TEXT_TURN_RAN);
    else await this.#settleWritten(turn);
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
    const matches = [
      (identity: HandledIdentity) => joins(identity, card),
      (identity: HandledIdentity) => repeats(heldAs(identity, STILL_HELD), card, 0),
    ];
    for (const match of matches) {
      for (const isReserved of [false, true]) {
        const found = this.#findCard(
          (held) =>
            held.handed !== undefined &&
            (held.claim === RESERVED) === isReserved &&
            match(held.identity)
        );
        if (found !== undefined) return found;
      }
    }
    return undefined;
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

  #stopAwaitingWrite(frame: UnwrittenCard | UnwrittenTurn): void {
    if (!("originalClaim" in frame) || this.#cards.get(frame.originalClaim) !== frame) return;
    this.#cards.delete(frame.originalClaim);
    if (eventBudget(frame) !== "inert") {
      this.#adjustHandedBytes(frame.sessionID, -(frame.handed?.bytes ?? 0));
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
