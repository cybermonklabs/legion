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
  readonly content: string | readonly ContentBlock[];
  readonly deliverAs: CardDelivery;
  readonly delivery: DispatchDelivery | undefined;
  readonly tag: string | undefined;
  readonly hostTag: string | undefined;
  readonly handedAt: number | undefined;
  isAskedBack: boolean;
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
  ): void;
  cardNotShown(sessionID: string, identity: HandledIdentity): void;
  handNotice(notice: HeldReplayNotice): void | PromiseLike<void>;
  cardOf(message: unknown): HandledIdentity | undefined;
  matchTurn(message: unknown): string | undefined;
  written(identity: HandledIdentity): Promise<HandledOutcome>;
  takesCardsBack(): boolean;
  cardTag(): string | undefined;
  withdraw(tag: string, forStop: boolean): HostAnswer;
  linesUnder(tag: string): readonly unknown[];
  turnWithdrawn(sessionID: string, messageID: string): void;
  handBackFailed(identity: HandledIdentity, error: unknown): void;
  handNoticeFailed(error: unknown): void;
  recordNotice(notice: HeldReplayNotice): void;
  noticeHanded(id: string): void;
  recordNoticeFailed(error: unknown): void;
  scheduleHandBack?(run: () => void): (() => void) | undefined;
}

function cardMessageId(delivery: DispatchDelivery | undefined): string | undefined {
  return isTargetedPost(delivery) ? delivery.id : undefined;
}

const noticeKey = (sessionID: string, id: string): string => JSON.stringify([sessionID, id]);

export class UnwrittenFrames {
  readonly #host: UnwrittenFramesHost;
  #cards: UnwrittenCard[] = [];
  readonly #turns = new Map<string, UnwrittenTurn>();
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
    tag?: string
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
      content,
      deliverAs,
      delivery,
      tag,
      hostTag: tag ?? this.#host.cardTag(),
      handedAt: undefined,
      isAskedBack: false,
    };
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
    const card = this.#cards.find(
      (waiting) => !waiting.isAskedBack && isSameMessage(waiting.identity, identity)
    );
    if (card === undefined) return undefined;
    const adopted = { ...card, claim, tag: card.tag ?? card.hostTag ?? tag };
    this.#cards = this.#cards.map((waiting) => (waiting === card ? adopted : waiting));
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
    const card = this.#cards.find((waiting) => waiting.tag === tag);
    const turn = this.#turns.get(tag);
    if (card === undefined && turn === undefined) return "seen";
    const isWithProgram = card === undefined || card.handedAt !== undefined;
    if (isWithProgram && this.#host.withdraw(tag, forStop) !== "given-back") {
      if (card !== undefined) card.isAskedBack = true;
      return "not-known";
    }
    if (card !== undefined) this.#stopAwaitingWrite(card);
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
      await this.#settleWritten(waiting);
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

  runAborted(): void {
    this.#moments += 1;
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
      if (!card.isAskedBack && !canHand) continue;
      if (!card.isAskedBack && !admits && card.deliverAs !== "inert" && card.deliverAs !== "notice")
        continue;
      try {
        const place = this.#takeBackCard(card, answers);
        if (place === "in-session") this.#settleShown(card);
        else if (place === "free" && card.isAskedBack) {
          this.#stopAwaitingWrite(card);
          card.claim.release();
        } else if (place === "free") this.#hand(card);
      } catch (error) {
        this.#awaitWrite(card);
        this.#host.handBackFailed(card.identity, error);
      }
    }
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
    return this.#cards.length + this.#turns.size;
  }

  releaseOtherSessions(sessionID: string): void {
    const leaves = (frame: Unwritten): boolean => frame.sessionID !== sessionID;
    const cards = this.#cards.filter(leaves);
    const turns = [...this.#turns].filter(([, turn]) => leaves(turn));
    this.#cards = this.#cards.filter((card) => !leaves(card));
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
    this.#settleWritten(card).catch((error: unknown) =>
      this.#host.handBackFailed(card.identity, error)
    );
  }

  #hand(card: UnwrittenCard): void {
    const handed: UnwrittenCard = { ...card, handedAt: this.#moments };
    this.#awaitWrite(handed);
    try {
      this.#host.handCard(
        card.content,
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
