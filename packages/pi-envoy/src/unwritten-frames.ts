import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import {
  type HandledIdentity,
  heldAs,
  joins,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity";
import { handledAttemptKey, isTargetedPost } from "@legion/pi-shared/dispatch-user-turn";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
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

interface UnwrittenCard extends Unwritten {
  readonly content: string | readonly ContentBlock[];
  readonly deliverAs: CardDelivery;
  readonly delivery: DispatchDelivery | undefined;
  readonly isPersons: boolean;
  readonly handedAt: number | undefined;
  isStopped: boolean;
}

export interface StoppedFrame extends Unwritten {
  readonly delivery: DispatchDelivery;
  readonly isCard?: true;
  readonly mayBeRepeat?: boolean;
}

export interface HandedTurn extends StoppedFrame {
  readonly claim: TurnClaim;
  readonly via: "text" | "typed";
}

interface UnwrittenTurn extends HandedTurn {
  handedAt: number | undefined;
  stop: "saving" | "saved" | undefined;
}

interface WithdrawnFrame extends StoppedFrame {
  readonly messageID: string;
  readonly withdrawnAt: number;
}

interface HeldNotice extends HeldReplayNotice {
  readonly sessionID: string;
  recorded: boolean;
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
    dispatchMessageId: string | undefined
  ): void;
  cardNotShown(sessionID: string, identity: HandledIdentity): void;
  handNotice(notice: HeldReplayNotice): void;
  cardOf(message: unknown): HandledIdentity | undefined;
  matchTurn(message: unknown): string | undefined;
  written(identity: HandledIdentity): Promise<HandledOutcome>;
  tellStopped(frame: StoppedFrame, withdrawn: boolean): Promise<HandledOutcome>;
  turnWithdrawn(sessionID: string, messageID: string): void;
  handBackFailed(identity: HandledIdentity, error: unknown): void;
  tellStoppedFailed(messageID: string, error: unknown): void;
  handNoticeFailed(error: unknown): void;
  recordNotice(notice: HeldReplayNotice): void;
  noticeHanded(id: string): void;
  recordNoticeFailed(error: unknown): void;
  scheduleHandBack?(run: () => void): (() => void) | undefined;
}

function cardTag(delivery: DispatchDelivery | undefined): string | undefined {
  return isTargetedPost(delivery) ? delivery.id : undefined;
}

const noticeKey = (sessionID: string, id: string): string => JSON.stringify([sessionID, id]);

export class UnwrittenFrames {
  readonly #host: UnwrittenFramesHost;
  #cards: UnwrittenCard[] = [];
  readonly #turns = new Map<string, UnwrittenTurn>();
  readonly #untold = new Set<WithdrawnFrame>();
  readonly #stopReports = new Map<string, Promise<HandledOutcome>>();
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
    isPersons = false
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
      isPersons,
      handedAt: undefined,
      isStopped: false,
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

  sendNotice(content: string, onceAs?: string): "stored" | undefined {
    const sessionID = this.#host.sessionID();
    const id = onceAs ?? crypto.randomUUID();
    if (this.#handedNotices.has(noticeKey(sessionID, id))) return "stored";
    let notice = this.#heldNotice(sessionID, id);
    if (notice === undefined) {
      notice = { id, sessionID, content, once: onceAs !== undefined, recorded: false };
      this.#notices.push(notice);
    }
    if (onceAs !== undefined) this.#saveNotice(notice);
    this.handNotices();
    if (this.#notices.includes(notice) && onceAs === undefined) this.#saveNotice(notice);
    this.#syncHandBack();
    return notice.recorded ? "stored" : undefined;
  }

  restoreNotices({ held, handed }: ReplayNotices): void {
    const sessionID = this.#host.sessionID();
    for (const id of handed) this.#handedNotices.add(noticeKey(sessionID, id));
    for (const { id, content, once } of held) {
      if (this.#handedNotices.has(noticeKey(sessionID, id))) continue;
      if (this.#heldNotice(sessionID, id) !== undefined) continue;
      this.#notices.push({ id, sessionID, content, once, recorded: true });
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
      stop: undefined,
    });
    this.#syncHandBack();
  }

  typedTurns(sessionID: string): ReadonlyMap<string, number> {
    const attempts = new Map<string, number>();
    for (const [messageID, turn] of this.#turns) {
      if (turn.via === "typed" && turn.sessionID === sessionID) {
        attempts.set(messageID, turn.delivery.attempt);
      }
    }
    return attempts;
  }

  turnSubmitted(messageID: string): void {
    const turn = this.#turns.get(messageID);
    if (turn !== undefined) turn.handedAt = this.#moments;
    this.#syncHandBack();
  }

  async turnStopped(messageID: string, save: (turn: HandedTurn) => Promise<void>): Promise<void> {
    const turn = this.#turns.get(messageID);
    if (turn === undefined) return;
    turn.stop = "saving";
    await save(turn);
    turn.stop = "saved";
  }

  cardsStopped(
    sessionID: string,
    save: (card: StoppedFrame) => Promise<void>
  ): readonly Promise<void>[] {
    return this.#cards.flatMap((card) => {
      const { identity, claim, delivery } = card;
      if (card.sessionID !== sessionID || !card.isPersons || card.isStopped) return [];
      if (delivery === undefined) return [];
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
    messageID: string,
    reason: string,
    save: (turn: HandedTurn) => Promise<void>
  ): Promise<boolean> {
    const turn = this.#takeTurn(messageID);
    if (turn === undefined) return false;
    return await this.withdrawUnhanded(messageID, turn, reason, save);
  }

  async withdrawUnhanded(
    messageID: string,
    turn: HandedTurn,
    reason: string,
    save: (turn: HandedTurn) => Promise<void>
  ): Promise<boolean> {
    this.#host.turnWithdrawn(turn.sessionID, messageID);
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
    const cards = this.#host.recordsAnswer() ? [...this.#cards] : [];
    const admits = this.#host.admitsTurns?.() !== false;
    for (const card of cards) {
      if (card.sessionID !== sessionID) continue;
      if (card.handedAt !== undefined && card.handedAt >= since) continue;
      if (!admits && card.deliverAs !== "inert" && card.deliverAs !== "notice") continue;
      try {
        this.#hand(card);
      } catch (error) {
        this.#awaitWrite(card);
        this.#host.handBackFailed(card.identity, error);
      }
    }
    for (const [messageID, turn] of this.#turns) {
      if (turn.sessionID !== sessionID || turn.handedAt === undefined || turn.handedAt >= since) {
        continue;
      }
      if (turn.stop === "saving") continue;
      if (turn.stop === "saved") void this.#tellUnplaced(messageID, turn);
      else this.releaseTurn(messageID);
    }
    for (const turn of this.#untold) {
      if (turn.sessionID === sessionID && turn.withdrawnAt < since) void this.#tellWithdrawn(turn);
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
      if (notice === undefined || notice.sessionID !== sessionID) {
        index += 1;
        continue;
      }
      const key = noticeKey(notice.sessionID, notice.id);
      if (this.#unwrittenNotices.has(key)) {
        index += 1;
        continue;
      }
      if (notice.once) this.#unwrittenNotices.add(key);
      try {
        this.#host.handNotice(notice);
      } catch (error) {
        this.#unwrittenNotices.delete(key);
        this.#host.handNoticeFailed(error);
        return;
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

  #hand(card: UnwrittenCard): void {
    const handed: UnwrittenCard = { ...card, handedAt: this.#moments };
    this.#awaitWrite(handed);
    try {
      this.#host.handCard(card.content, card.deliverAs, card.identity, cardTag(card.delivery));
    } catch (error) {
      this.#stopAwaitingWrite(handed);
      throw error;
    }
  }

  #tellUnplaced(messageID: string, turn: UnwrittenTurn): Promise<void> {
    this.#turns.delete(messageID);
    this.#syncHandBack();
    return this.#tellStopped(messageID, turn, false, () => {
      this.#turns.set(messageID, turn);
      this.#syncHandBack();
    });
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
      if (turn.isCard !== true) this.#host.turnWithdrawn(turn.sessionID, messageID);
      await turn.claim.settle(outcome);
    } catch (error) {
      if (this.#host.sessionID() === turn.sessionID) keep();
      else turn.claim.release();
      this.#host.tellStoppedFailed(messageID, error);
    }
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

  #stopAwaitingWrite(card: UnwrittenCard): void {
    this.#cards = this.#cards.filter((waiting) => waiting !== card);
    this.#syncHandBack();
  }
}
