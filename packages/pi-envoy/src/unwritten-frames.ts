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
import { type CardForm, cardBytes, cardForm, eventCardForm, fitCard } from "./card-room";
import type { CardIdentity, HandledOutcome } from "./host-records";
import { type HeldReplayNotice, type ReplayNotices, writtenNoticeId } from "./missed-messages";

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
  readonly content: string | readonly ContentBlock[];
  readonly deliverAs: CardDelivery;
  readonly delivery: DispatchDelivery | undefined;
  readonly isPersons: boolean;
  readonly turn: HandedTurn | undefined;
  readonly tag: string | undefined;
  readonly hostTag: string | undefined;
  readonly handedAt: number | undefined;
  readonly handedBytes: number | undefined;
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
  ): void;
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
  linesUnder(tag: string): readonly unknown[];
  turnWithdrawn(sessionID: string, messageID: string): void;
  handBackFailed(identity: HandledIdentity, error: unknown): void;
  tellStoppedFailed(messageID: string, error: unknown): void;
  handNoticeFailed(error: unknown): void;
  recordNotice(notice: HeldReplayNotice): void;
  noticeHanded(id: string): void;
  recordNoticeFailed(error: unknown): void;
  scheduleHandBack?(run: () => void): (() => void) | undefined;
  keepWholeCard?(sessionID: string, identity: HandledIdentity, text: string): string | undefined;
}

function cardMessageId(delivery: DispatchDelivery | undefined): string | undefined {
  return isTargetedPost(delivery) ? delivery.id : undefined;
}

const EVENT_SOURCES: ReadonlySet<string> = new Set([
  "github",
  "program",
  "dispatch",
  "dispatch-repair",
]);

function mayWait({ deliverAs, isPersons, turn, identity }: UnwrittenCard): boolean {
  return (
    (deliverAs === "card" || deliverAs === "aside") &&
    !isPersons &&
    turn === undefined &&
    identity.person === undefined &&
    identity.sessionMail !== true &&
    EVENT_SOURCES.has(identity.source)
  );
}

const noticeKey = (sessionID: string, id: string): string => JSON.stringify([sessionID, id]);

export class UnwrittenFrames {
  readonly #host: UnwrittenFramesHost;
  #cards: UnwrittenCard[] = [];
  readonly #turns = new Map<string, UnwrittenTurn>();
  readonly #untold = new Set<WithdrawnFrame>();
  readonly #stopReports = new Map<string, Promise<HandledOutcome>>();
  readonly #unread = new Set<HandedTurn>();
  readonly #unreadStopped = new Set<HandedTurn>();
  #notices: HeldNotice[] = [];
  readonly #handedNotices = new Set<string>();
  readonly #unwrittenNotices = new Set<string>();
  #moments = 0;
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
    taken?: HandedTurn | { readonly tag: string }
  ): "queued" | "closed" {
    if (!this.#host.hostIsOn(session)) {
      this.#host.cardNotShown(session, identity);
      claim.release();
      return "closed";
    }
    const turn = taken !== undefined && "claim" in taken ? taken : undefined;
    const tag =
      taken !== undefined && "tag" in taken
        ? taken.tag
        : turn && handledAttemptKey(turn.delivery.id, turn.delivery.attempt);
    const card: UnwrittenCard = {
      sessionID: session,
      identity,
      claim,
      content,
      deliverAs,
      delivery,
      isPersons,
      turn,
      tag,
      hostTag: tag ?? this.#host.cardTag(),
      handedAt: undefined,
      handedBytes: undefined,
      isStopped: false,
      stop: undefined,
    };
    this.#handWaiting();
    this.#awaitWrite(card);
    const isInert = deliverAs === "inert" || deliverAs === "notice";
    if (isInert && !this.#host.settled()) return "queued";
    try {
      this.#hand(card);
    } catch (error) {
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
    const card = this.#cards.find((waiting) => isWaiting(waiting) && !waiting.isStopped);
    if (card === undefined) return undefined;
    const adopted = {
      ...card,
      claim,
      tag: card.tag ?? card.hostTag ?? tag,
      turn: undefined,
      isPersons: false,
    };
    this.#cards = this.#cards.map((waiting) => (waiting === card ? adopted : waiting));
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
    for (const card of this.#cards) {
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
    return this.#cards.flatMap((card) => {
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
    const card = this.#cards.find((waiting) => waiting.tag === tag);
    const turn = this.#turns.get(tag);
    if (card === undefined && turn === undefined) return "seen";
    const isWithProgram = card === undefined || card.handedAt !== undefined;
    if (isWithProgram && this.#host.withdraw(tag, forStop) !== "given-back") {
      if (card !== undefined) card.stop = "asked-back";
      return "not-known";
    }
    if (card !== undefined) {
      this.#stopAwaitingWrite(card);
      this.#handWaiting();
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
    const waiting =
      card === undefined
        ? undefined
        : (this.#cards.find(({ identity }) => joins(identity, card)) ??
          this.#cards.find(({ identity }) => repeats(heldAs(identity, STILL_HELD), card, 0)));
    if (waiting !== undefined) {
      this.#stopAwaitingWrite(waiting);
      this.#handWaiting();
      if (waiting.turn !== undefined && this.#host.settled()) this.#unread.add(waiting.turn);
      if (!waiting.isStopped) await this.#settleWritten(waiting);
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
    if (!this.#host.settled()) return;
    this.handNotices();
    const sessionID = this.#host.sessionID();
    const canHand = this.#host.recordsAnswer();
    const answers = new Map<string, HostAnswer>();
    const admits = this.#host.admitsTurns?.() !== false;
    for (const card of [...this.#cards]) {
      if (card.sessionID !== sessionID) continue;
      if (card.handedAt !== undefined && card.handedAt >= since) continue;
      if (card.stop === "saved" && card.turn !== undefined) {
        void this.#tellUnplacedCard(card, card.turn);
      }
      const isAskedBack = card.stop === "asked-back";
      if (!isAskedBack && (card.stop !== undefined || !canHand)) continue;
      if (!isAskedBack && !admits && card.deliverAs !== "inert" && card.deliverAs !== "notice")
        continue;
      try {
        const place = this.#takeBackCard(card, answers);
        if (place === "in-session") this.#settleShown(card);
        else if (place === "free" && isAskedBack) {
          this.#stopAwaitingWrite(card);
          card.claim.release();
        } else if (place === "free") this.#hand(card);
      } catch (error) {
        this.#awaitWrite(card);
        this.#host.handBackFailed(card.identity, error);
      }
    }
    this.#handWaiting();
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
    return this.#cards.length + this.#turns.size;
  }

  releaseOtherSessions(sessionID: string): void {
    const leaves = (frame: Unwritten): boolean => frame.sessionID !== sessionID;
    const cards = this.#cards.filter(leaves);
    const turns = [...this.#turns].filter(([, turn]) => leaves(turn));
    const withdrawn = [...this.#untold].filter(leaves);
    this.#cards = this.#cards.filter((card) => !leaves(card));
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
        result = this.#host.handNotice(notice);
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
      this.#cards.length > 0 ||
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
    { hostTag, handedAt, identity }: UnwrittenCard,
    answers: Map<string, HostAnswer>
  ): "free" | "in-session" | "with-run" {
    if (hostTag === undefined || handedAt === undefined) return "free";
    const answer = answers.get(hostTag) ?? this.#host.withdraw(hostTag, false);
    answers.set(hostTag, answer);
    if (answer === "taken") return "with-run";
    const isShown =
      answer === "gone" &&
      this.#host.linesUnder(hostTag).some((line) => {
        const shown = this.#host.cardOf(line);
        return shown !== undefined && joins(identity, shown);
      });
    return isShown ? "in-session" : "free";
  }

  #settleShown(card: UnwrittenCard): void {
    this.#stopAwaitingWrite(card);
    if (card.isStopped) return;
    this.#settleWritten(card).catch((error: unknown) =>
      this.#host.handBackFailed(card.identity, error)
    );
  }

  #hand(card: UnwrittenCard): void {
    const form = this.#formFor(card);
    if (form === undefined) {
      if (card.handedAt !== undefined) {
        this.#awaitWrite({ ...card, handedAt: undefined, handedBytes: undefined });
      }
      return;
    }
    const content = fitCard(card.content, form, (text) =>
      this.#host.keepWholeCard?.(card.sessionID, card.identity, text)
    );
    const handed: UnwrittenCard = {
      ...card,
      handedAt: this.#moments,
      handedBytes: cardBytes(content),
    };
    this.#awaitWrite(handed);
    try {
      this.#host.handCard(
        content,
        card.deliverAs,
        card.identity,
        cardMessageId(card.delivery),
        card.hostTag
      );
    } catch (error) {
      this.#stopAwaitingWrite(handed);
      throw error;
    }
  }

  #formFor(card: UnwrittenCard): CardForm | undefined {
    const bytes = cardBytes(card.content);
    if (!mayWait(card)) return cardForm(bytes);
    const at = this.#cards.findIndex(({ claim }) => claim === card.claim);
    let unwritten = 0;
    for (const [index, other] of this.#cards.entries()) {
      if (other.sessionID !== card.sessionID || other.claim === card.claim) continue;
      if (other.handedAt !== undefined) unwritten += other.handedBytes ?? 0;
      else if (
        (at === -1 || index < at) &&
        mayWait(other) &&
        other.stop === undefined &&
        !other.isStopped
      ) {
        return undefined;
      }
    }
    return eventCardForm(bytes, unwritten);
  }

  #handWaiting(): void {
    const sessionID = this.#host.sessionID();
    if (!this.#host.hostIsOn(sessionID) || this.#host.admitsTurns?.() === false) return;
    for (const card of [...this.#cards]) {
      if (card.sessionID !== sessionID || card.handedAt !== undefined || !mayWait(card)) continue;
      if (card.stop !== undefined || card.isStopped) continue;
      if (this.#formFor(card) === undefined) return;
      try {
        this.#hand(card);
      } catch (error) {
        this.#awaitWrite(card);
        this.#host.handBackFailed(card.identity, error);
        return;
      }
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
    return this.#cards.flatMap((card) =>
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
    await claim.settle(await this.#host.written(identity));
  }

  #awaitWrite(card: UnwrittenCard): void {
    const earlier = this.#cards.findIndex(({ claim }) => claim === card.claim);
    if (earlier === -1) this.#cards.push(card);
    else this.#cards[earlier] = card;
    this.#syncHandBack();
  }

  #stopAwaitingWrite(card: Unwritten): void {
    this.#cards = this.#cards.filter((waiting) => waiting !== card);
    this.#syncHandBack();
  }
}
