import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import { type HandledIdentity, identityKeys } from "@legion/envoy-client/host/identity";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
import type { HandledOutcome } from "./host-records";
import type { HeldReplayNotice } from "./missed-messages";

export type CardDelivery = "card" | "aside" | "inert";

/** How long a Stop waits for the save of a withdrawal, without which it names no message. */
const STOP_SAVE_WAIT_MS = 1_500;

/** A frame's one end: what became of its message, or its return to the stream. */
export interface FrameClaim {
  /** Resolves to whether the session's records hold the outcome. */
  settle(outcome: HandledOutcome): Promise<boolean>;
  release(): void;
}

/** The claim of a person's turn, which a Stop can end before the records hold what it did. */
export interface TurnClaim extends FrameClaim {
  /**
   * Lets a claim that settled as withdrawn settle once more. The records then hold that outcome in
   * the withdrawal's place, and the frame is answered only after that.
   */
  reopen(): void;
}

interface Unwritten {
  readonly sessionID: string;
  readonly identity: HandledIdentity;
  readonly claim: FrameClaim;
}

interface UnwrittenCard extends Unwritten {
  readonly keys: readonly string[];
  readonly content: string | readonly ContentBlock[];
  readonly deliverAs: CardDelivery;
  readonly dispatchMessageId: string | undefined;
  readonly handedAt: number | undefined;
  /** The host took the card into its journal, so it hands the card over itself. */
  readonly taken: boolean;
}

export interface HandedTurn extends Unwritten {
  readonly claim: TurnClaim;
  readonly via: "text" | "typed";
  readonly delivery: DispatchDelivery;
}

interface UnwrittenTurn extends HandedTurn {
  handedAt: number | undefined;
  /** A Stop found the turn neither queued nor written, or could not save its withdrawal in time. */
  stopped: "unplaced" | "withdrawn" | undefined;
}

interface HeldNotice extends HeldReplayNotice {
  readonly sessionID: string;
  recorded: boolean;
}

export interface UnwrittenFramesHost {
  sessionID(): string;
  hostIsOn(id: string): boolean;
  settled(): boolean;
  /** Hands a card over. A host that confirms its rows answers with the saved row's outcome. */
  handCard(
    content: string | readonly ContentBlock[],
    deliverAs: CardDelivery,
    identity: HandledIdentity,
    dispatchMessageId: string | undefined
  ): Promise<HandledOutcome> | undefined;
  cardNotShown(sessionID: string, identity: HandledIdentity): void;
  handNotice(content: string): void;
  cardOf(message: unknown): HandledIdentity | undefined;
  matchTurn(message: unknown): string | undefined;
  written(identity: HandledIdentity): Promise<HandledOutcome>;
  /** Tells Dispatch what is known of a turn that a Stop could not place, or not save as withdrawn. */
  tellStopped(turn: HandedTurn, withdrawn: boolean): Promise<HandledOutcome>;
  turnWithdrawn(sessionID: string, messageID: string): void;
  handBackFailed(identity: HandledIdentity, error: unknown): void;
  tellStoppedFailed(messageID: string, error: unknown): void;
  handNoticeFailed(error: unknown): void;
  recordNotice(id: string, content: string): void;
  noticeHanded(id: string): void;
  recordNoticeFailed(error: unknown): void;
}

export class UnwrittenFrames {
  readonly #host: UnwrittenFramesHost;
  readonly #cards = new Map<string, UnwrittenCard>();
  readonly #turns = new Map<string, UnwrittenTurn>();
  #notices: HeldNotice[] = [];
  readonly #handedNotices = new Set<string>();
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
    dispatchMessageId?: string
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
      keys: identityKeys(identity),
      content,
      deliverAs,
      dispatchMessageId,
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

  waitsOnCard(identity: HandledIdentity): boolean {
    return identityKeys(identity).some((key) => this.#cards.has(key));
  }

  sendNotice(content: string): void {
    const notice: HeldNotice = {
      id: crypto.randomUUID(),
      sessionID: this.#host.sessionID(),
      content,
      recorded: false,
    };
    this.#notices.push(notice);
    if (this.#host.settled()) this.#handNotices();
    if (!this.#notices.includes(notice)) return;
    try {
      this.#host.recordNotice(notice.id, content);
      notice.recorded = true;
    } catch (error) {
      this.#host.recordNoticeFailed(error);
    }
  }

  requeueNotices(notices: readonly HeldReplayNotice[]): void {
    const sessionID = this.#host.sessionID();
    for (const { id, content } of notices) {
      if (
        this.#handedNotices.has(JSON.stringify([sessionID, id])) ||
        this.#notices.some((held) => held.sessionID === sessionID && held.id === id)
      ) {
        continue;
      }
      this.#notices.push({ id, sessionID, content, recorded: true });
    }
  }

  awaitTurn(messageID: string, turn: HandedTurn): void {
    this.#turns.set(messageID, {
      ...turn,
      handedAt: turn.via === "text" ? this.#moments : undefined,
      stopped: undefined,
    });
  }

  typedTurns(sessionID: string): string[] {
    const turns: string[] = [];
    for (const [messageID, turn] of this.#turns) {
      if (turn.via === "typed" && turn.sessionID === sessionID) turns.push(messageID);
    }
    return turns;
  }

  turnSubmitted(messageID: string): void {
    const turn = this.#turns.get(messageID);
    if (turn !== undefined) turn.handedAt = this.#moments;
  }

  turnStopped(messageID: string): void {
    const turn = this.#turns.get(messageID);
    if (turn !== undefined) turn.stopped ??= "unplaced";
  }

  /** Ends a turn that gets no row: the host ran it as a command, or refused it. */
  async turnEnded(messageID: string, outcome: HandledOutcome): Promise<void> {
    await this.#takeTurn(messageID)?.claim.settle(outcome);
  }

  async turnWithdrawn(messageID: string, reason: string): Promise<boolean> {
    const turn = this.#takeTurn(messageID);
    if (turn === undefined) return false;
    return await this.withdrawUnhanded(messageID, turn, reason);
  }

  /** Resolves to whether the records hold the withdrawal in time. If not, the turn ends as not known. */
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
    this.#tellStopped(messageID, { ...turn, handedAt: this.#moments, stopped: "withdrawn" });
    return false;
  }

  releaseTurn(messageID: string): void {
    const turn = this.#takeTurn(messageID);
    if (turn === undefined) return;
    this.#host.turnWithdrawn(turn.sessionID, messageID);
    turn.claim.release();
  }

  async written(message: unknown): Promise<void> {
    const card = this.#host.cardOf(message);
    const waiting =
      card === undefined
        ? undefined
        : identityKeys(card)
            .map((key) => this.#cards.get(key))
            .find((found) => found !== undefined);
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
    this.#handNotices();
    const sessionID = this.#host.sessionID();
    for (const card of new Set(this.#cards.values())) {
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
      if (turn.stopped !== undefined) this.#tellStopped(messageID, turn);
      else this.releaseTurn(messageID);
    }
  }

  releaseOtherSessions(sessionID: string): void {
    for (const pending of [this.#cards, this.#turns]) {
      for (const [key, frame] of pending) {
        if (frame.sessionID === sessionID) continue;
        // Oh My Pi can still write a card that it took, so only its receipt ends that frame.
        if ("taken" in frame && frame.taken) continue;
        pending.delete(key);
        frame.claim.release();
      }
    }
    this.#notices = this.#notices.filter((notice) => notice.sessionID === sessionID);
  }

  #handNotices(): void {
    const sessionID = this.#host.sessionID();
    for (let index = 0; index < this.#notices.length; ) {
      const notice = this.#notices[index];
      if (notice === undefined || notice.sessionID !== sessionID) {
        index += 1;
        continue;
      }
      try {
        this.#host.handNotice(notice.content);
      } catch (error) {
        this.#host.handNoticeFailed(error);
        return;
      }
      this.#notices.splice(index, 1);
      if (!notice.recorded) continue;
      this.#handedNotices.add(JSON.stringify([notice.sessionID, notice.id]));
      try {
        this.#host.noticeHanded(notice.id);
      } catch (error) {
        this.#host.recordNoticeFailed(error);
      }
    }
  }

  #hand(card: UnwrittenCard): void {
    const handed: UnwrittenCard = { ...card, handedAt: this.#moments };
    // The host can report the card as written before `handCard` returns.
    this.#awaitWrite(handed);
    let saved: Promise<HandledOutcome> | undefined;
    try {
      saved = this.#host.handCard(
        card.content,
        card.deliverAs,
        card.identity,
        card.dispatchMessageId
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

  /** Keeps the turn until Dispatch has the answer, so that a later pass asks again. */
  #tellStopped(messageID: string, turn: UnwrittenTurn): void {
    this.#turns.delete(messageID);
    void this.#host.tellStopped(turn, turn.stopped === "withdrawn").then(
      (outcome) => {
        this.#host.turnWithdrawn(turn.sessionID, messageID);
        void turn.claim.settle(outcome);
      },
      (error: unknown) => {
        if (this.#host.sessionID() === turn.sessionID) this.#turns.set(messageID, turn);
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
    for (const key of card.keys) this.#cards.set(key, card);
  }

  #stopAwaitingWrite(card: UnwrittenCard): void {
    for (const key of card.keys) {
      if (this.#cards.get(key) === card) this.#cards.delete(key);
    }
  }
}
