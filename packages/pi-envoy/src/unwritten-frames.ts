import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import {
  type HandledIdentity,
  heldAs,
  joins,
  repeats,
  STILL_HELD,
} from "@legion/envoy-client/host/identity";
import { isTargetedPost } from "@legion/pi-shared/dispatch-user-turn";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
import type { HandledOutcome } from "./host-records";
import {
  type HeldReplayNotice,
  hasLastingId,
  type ReplayNotices,
  writtenNoticeId,
} from "./missed-messages";

export type CardDelivery = "card" | "aside" | "inert";

/** How long a Stop waits for the save of a withdrawal before the person is told instead. */
export const STOP_SAVE_WAIT_MS = 1_500;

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
  readonly handedAt: number | undefined;
  readonly taken: boolean;
}

export interface HandedTurn extends Unwritten {
  readonly claim: TurnClaim;
  readonly via: "text" | "typed";
  readonly delivery: DispatchDelivery;
}

interface UnwrittenTurn extends HandedTurn {
  handedAt: number | undefined;
  stopped: boolean;
}

interface WithdrawnTurn extends HandedTurn {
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
  recordsAnswer(): boolean;
  handCard(
    content: string | readonly ContentBlock[],
    deliverAs: CardDelivery,
    identity: HandledIdentity,
    dispatchMessageId: string | undefined
  ): Promise<HandledOutcome> | undefined;
  cardNotShown(sessionID: string, identity: HandledIdentity): void;
  handNotice(id: string, content: string): void;
  cardOf(message: unknown): HandledIdentity | undefined;
  matchTurn(message: unknown): string | undefined;
  written(identity: HandledIdentity): Promise<HandledOutcome>;
  tellStopped(turn: HandedTurn, withdrawn: boolean): Promise<HandledOutcome>;
  turnWithdrawn(sessionID: string, messageID: string): void;
  handBackFailed(identity: HandledIdentity, error: unknown): void;
  tellStoppedFailed(messageID: string, error: unknown): void;
  handNoticeFailed(error: unknown): void;
  recordNotice(id: string, content: string): void;
  noticeHanded(id: string): void;
  recordNoticeFailed(error: unknown): void;
}

function cardTag(delivery: DispatchDelivery | undefined): string | undefined {
  return isTargetedPost(delivery) ? delivery.id : undefined;
}

const noticeKey = (sessionID: string, id: string): string => JSON.stringify([sessionID, id]);

export class UnwrittenFrames {
  readonly #host: UnwrittenFramesHost;
  #cards: UnwrittenCard[] = [];
  readonly #turns = new Map<string, UnwrittenTurn>();
  readonly #untold = new Set<WithdrawnTurn>();
  #notices: HeldNotice[] = [];
  readonly #handedNotices = new Set<string>();
  readonly #unwrittenNotices = new Set<string>();
  #moments = 0;

  constructor(host: UnwrittenFramesHost) {
    this.#host = host;
  }

  sendCard(
    session: string,
    content: string | readonly ContentBlock[],
    deliverAs: CardDelivery,
    identity: HandledIdentity,
    claim: FrameClaim,
    delivery?: DispatchDelivery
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
      handedAt: undefined,
      taken: false,
    };
    this.#awaitWrite(card);
    if (deliverAs === "inert" && !this.#host.settled()) return "queued";
    try {
      this.#hand(card);
    } catch (error) {
      claim.release();
      throw error;
    }
    return "queued";
  }

  waitsOnCard(next: HandledIdentity): boolean {
    return this.#cards.some(({ identity }) => repeats(heldAs(identity, STILL_HELD), next, 0));
  }

  sendNotice(content: string, onceAs?: string): boolean {
    const sessionID = this.#host.sessionID();
    const id = onceAs ?? crypto.randomUUID();
    if (this.#handedNotices.has(noticeKey(sessionID, id))) return true;
    let notice = this.#heldNotice(sessionID, id);
    if (notice === undefined) {
      notice = { id, sessionID, content, recorded: false };
      this.#notices.push(notice);
    }
    if (onceAs !== undefined) this.#saveNotice(notice);
    this.handNotices();
    if (!this.#notices.includes(notice)) return true;
    if (onceAs === undefined) this.#saveNotice(notice);
    return notice.recorded;
  }

  restoreNotices({ held, handed }: ReplayNotices): void {
    const sessionID = this.#host.sessionID();
    for (const id of handed) this.#handedNotices.add(noticeKey(sessionID, id));
    for (const { id, content } of held) {
      if (this.#handedNotices.has(noticeKey(sessionID, id))) continue;
      if (this.#heldNotice(sessionID, id) !== undefined) continue;
      this.#notices.push({ id, sessionID, content, recorded: true });
    }
  }

  #heldNotice(sessionID: string, id: string): HeldNotice | undefined {
    return this.#notices.find((held) => held.sessionID === sessionID && held.id === id);
  }

  #saveNotice(notice: HeldNotice): void {
    if (notice.recorded) return;
    try {
      this.#host.recordNotice(notice.id, notice.content);
      notice.recorded = true;
    } catch (error) {
      this.#host.recordNoticeFailed(error);
    }
  }

  awaitTurn(messageID: string, turn: HandedTurn): void {
    this.#turns.set(messageID, {
      ...turn,
      handedAt: turn.via === "text" ? this.#moments : undefined,
      stopped: false,
    });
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
  }

  turnStopped(messageID: string): HandedTurn | undefined {
    const turn = this.#turns.get(messageID);
    if (turn !== undefined) turn.stopped = true;
    return turn;
  }

  async turnEnded(messageID: string, outcome: HandledOutcome): Promise<void> {
    await this.#takeTurn(messageID)?.claim.settle(outcome);
  }

  async turnWithdrawn(messageID: string, reason: string): Promise<boolean> {
    const turn = this.#takeTurn(messageID);
    if (turn === undefined) return false;
    return await this.withdrawUnhanded(messageID, turn, reason);
  }

  async withdrawUnhanded(messageID: string, turn: HandedTurn, reason: string): Promise<boolean> {
    this.#host.turnWithdrawn(turn.sessionID, messageID);
    const late = Promise.withResolvers<undefined>();
    const timer = setTimeout(() => late.resolve(undefined), STOP_SAVE_WAIT_MS);
    const saved = await Promise.race([
      turn.claim.settle({ kind: "withdrawn", shown: false, reason }),
      late.promise,
    ]).finally(() => clearTimeout(timer));
    if (saved !== undefined) return saved;
    turn.claim.reopen();
    this.tellWithdrawn(messageID, turn);
    return false;
  }

  tellWithdrawn(messageID: string, turn: HandedTurn): void {
    this.#tellWithdrawn({ ...turn, messageID, withdrawnAt: this.#moments });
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
    if (
      noticeId !== undefined &&
      this.#unwrittenNotices.delete(noticeKey(this.#host.sessionID(), noticeId))
    ) {
      this.#recordHanded(noticeId);
    }
    const waiting =
      card === undefined
        ? undefined
        : (this.#cards.find(({ identity }) => joins(identity, card)) ??
          this.#cards.find(({ identity }) => repeats(heldAs(identity, STILL_HELD), card, 0)));
    if (waiting !== undefined && !waiting.taken) {
      this.#stopAwaitingWrite(waiting);
      await this.#settleWritten(waiting);
    }
    if (this.#turns.size === 0) return;
    const messageID = this.#host.matchTurn(message);
    const turn = messageID === undefined ? undefined : this.#takeTurn(messageID);
    if (turn !== undefined) await this.#settleWritten(turn);
  }

  runAborted(): void {
    this.#moments += 1;
  }

  async textTurnsEnded(): Promise<void> {
    for (const [messageID, turn] of this.#turns) {
      if (turn.via !== "text" || turn.sessionID !== this.#host.sessionID()) continue;
      this.#turns.delete(messageID);
      await this.#settleWritten(turn);
    }
  }

  handBackWithdrawn(): void {
    const since = this.#moments;
    this.#moments += 1;
    if (!this.#host.settled()) return;
    this.handNotices();
    const sessionID = this.#host.sessionID();
    const cards = this.#host.recordsAnswer() ? [...this.#cards] : [];
    for (const card of cards) {
      if (card.sessionID !== sessionID || card.taken) continue;
      if (card.handedAt !== undefined && card.handedAt >= since) continue;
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
      if (turn.stopped) this.#tellUnplaced(messageID, turn);
      else this.releaseTurn(messageID);
    }
    for (const turn of this.#untold) {
      if (turn.sessionID === sessionID && turn.withdrawnAt < since) this.#tellWithdrawn(turn);
    }
  }

  releaseOtherSessions(sessionID: string): void {
    const leaves = (frame: Unwritten): boolean =>
      frame.sessionID !== sessionID && !("taken" in frame && frame.taken);
    const cards = this.#cards.filter(leaves);
    const turns = [...this.#turns].filter(([, turn]) => leaves(turn));
    const withdrawn = [...this.#untold].filter(leaves);
    this.#cards = this.#cards.filter((card) => !leaves(card));
    for (const [messageID] of turns) this.#turns.delete(messageID);
    for (const turn of withdrawn) this.#untold.delete(turn);
    for (const { claim } of [...cards, ...turns.map(([, turn]) => turn), ...withdrawn]) {
      claim.release();
    }
    this.#notices = this.#notices.filter((notice) => notice.sessionID === sessionID);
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
      const isLasting = hasLastingId(notice.id);
      const key = noticeKey(notice.sessionID, notice.id);
      if (isLasting) this.#unwrittenNotices.add(key);
      try {
        this.#host.handNotice(notice.id, notice.content);
      } catch (error) {
        this.#unwrittenNotices.delete(key);
        this.#host.handNoticeFailed(error);
        return;
      }
      this.#notices.splice(index, 1);
      if (!notice.recorded && !isLasting) continue;
      this.#handedNotices.add(key);
      if (!isLasting) this.#recordHanded(notice.id);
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
    let saved: Promise<HandledOutcome> | undefined;
    try {
      saved = this.#host.handCard(
        card.content,
        card.deliverAs,
        card.identity,
        cardTag(card.delivery)
      );
    } catch (error) {
      this.#stopAwaitingWrite(handed);
      throw error;
    }
    if (saved === undefined) return;
    const taken: UnwrittenCard = { ...handed, taken: true };
    this.#awaitWrite(taken);
    void saved.then(
      (outcome) => {
        this.#stopAwaitingWrite(taken);
        void card.claim.settle(outcome);
      },
      (error: unknown) => {
        this.#stopAwaitingWrite(taken);
        card.claim.release();
        this.#host.handBackFailed(card.identity, error);
      }
    );
  }

  #tellUnplaced(messageID: string, turn: UnwrittenTurn): void {
    this.#turns.delete(messageID);
    this.#tellStopped(messageID, turn, false, () => this.#turns.set(messageID, turn));
  }

  #tellWithdrawn(turn: WithdrawnTurn): void {
    this.#untold.delete(turn);
    this.#tellStopped(turn.messageID, turn, true, () => this.#untold.add(turn));
  }

  #tellStopped(messageID: string, turn: HandedTurn, withdrawn: boolean, keep: () => void): void {
    void this.#host.tellStopped(turn, withdrawn).then(
      (outcome) => {
        this.#host.turnWithdrawn(turn.sessionID, messageID);
        void turn.claim.settle(outcome);
      },
      (error: unknown) => {
        if (this.#host.sessionID() === turn.sessionID) keep();
        else turn.claim.release();
        this.#host.tellStoppedFailed(messageID, error);
      }
    );
  }

  #takeTurn(messageID: string): UnwrittenTurn | undefined {
    const turn = this.#turns.get(messageID);
    this.#turns.delete(messageID);
    return turn;
  }

  async #settleWritten({ identity, claim }: Unwritten): Promise<void> {
    await claim.settle(await this.#host.written(identity));
  }

  #awaitWrite(card: UnwrittenCard): void {
    const earlier = this.#cards.findIndex(({ claim }) => claim === card.claim);
    if (earlier === -1) this.#cards.push(card);
    else this.#cards[earlier] = card;
  }

  #stopAwaitingWrite(card: UnwrittenCard): void {
    this.#cards = this.#cards.filter((waiting) => waiting !== card);
  }
}
