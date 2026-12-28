import type {
  DedupeIdentity,
  DeliveryClaim,
  DispatchDelivery,
} from "@legion/envoy-client/delivery";
import { ledgerIdentity } from "@legion/envoy-client/delivery-ledger";
import { isTargetedPost } from "@legion/pi-shared/dispatch-user-turn";
import type { ContentBlock } from "@legion/pi-shared/pi-types";
import { type HeldReplayNotice, writtenCardIdentity } from "./missed-messages";

export type CardDelivery = "card" | "aside" | "inert";

interface Unwritten {
  readonly sessionID: string;
  readonly identity: DedupeIdentity;
  readonly claim: DeliveryClaim | undefined;
}

interface UnwrittenCard extends Unwritten {
  readonly keys: readonly string[];
  readonly content: string | readonly ContentBlock[];
  readonly deliverAs: CardDelivery;
  readonly delivery: DispatchDelivery | undefined;
  readonly handedAt: number | undefined;
}

interface UnwrittenTurn extends Unwritten {
  readonly via: "text" | "typed";
  handedAt: number | undefined;
}

export interface HandedTurn {
  readonly sessionID: string;
  readonly identity: DedupeIdentity | undefined;
  readonly claim: DeliveryClaim | undefined;
  readonly via: "text" | "typed";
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
  recordDelivered(sessionID: string, identity: DedupeIdentity): Promise<void>;
  handCard(
    content: string | readonly ContentBlock[],
    deliverAs: CardDelivery,
    identity: DedupeIdentity | undefined,
    dispatchMessageId: string | undefined
  ): void;
  cardNotShown(sessionID: string, identity: DedupeIdentity | undefined): void;
  recordTake(sessionID: string, postID: string, message: unknown): void;
  handNotice(content: string): void | PromiseLike<void>;
  matchTurn(message: unknown): string | undefined;
  turnWithdrawn(sessionID: string, messageID: string): void;
  handBackFailed(identity: DedupeIdentity, error: unknown): void;
  handNoticeFailed(error: unknown): void;
  recordNotice(id: string, content: string): void;
  noticeHanded(id: string): void;
  recordNoticeFailed(error: unknown): void;
}

export function unwrittenCardKeys(identity: {
  readonly event_id?: string;
  readonly dedupe_key?: string;
}): string[] {
  return [
    ...(identity.event_id === undefined ? [] : [`event:${identity.event_id}`]),
    ...(identity.dedupe_key === undefined ? [] : [`key:${identity.dedupe_key}`]),
  ];
}

function cardTag(delivery: DispatchDelivery | undefined): string | undefined {
  return isTargetedPost(delivery) ? delivery.id : undefined;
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
    identity: DedupeIdentity | undefined,
    claim: DeliveryClaim | undefined,
    delivery?: DispatchDelivery
  ): "queued" | "shown" | "closed" {
    if (!this.#host.hostIsOn(session)) {
      this.#host.cardNotShown(session, identity);
      claim?.release();
      return "closed";
    }
    const hand = deliverAs !== "inert" || this.#host.settled();
    const keys = identity === undefined ? [] : unwrittenCardKeys(ledgerIdentity(identity));
    const card: UnwrittenCard | undefined =
      identity === undefined || keys.length === 0
        ? undefined
        : {
            sessionID: session,
            identity,
            claim,
            keys,
            content,
            deliverAs,
            delivery,
            handedAt: hand ? this.#moments : undefined,
          };
    if (card !== undefined) this.#awaitWrite(card);
    if (!hand) {
      if (card === undefined) claim?.release();
      return "queued";
    }
    try {
      this.#host.handCard(content, deliverAs, identity, cardTag(delivery));
    } catch (error) {
      if (card !== undefined) this.#stopAwaitingWrite(card);
      claim?.release();
      throw error;
    }
    if (card !== undefined) return "queued";
    claim?.settle();
    return "shown";
  }

  waitsOnCard(identity: DedupeIdentity): boolean {
    return unwrittenCardKeys(ledgerIdentity(identity)).some((key) => this.#cards.has(key));
  }

  sendNotice(content: string): void {
    const notice: HeldNotice = {
      id: crypto.randomUUID(),
      sessionID: this.#host.sessionID(),
      content,
      recorded: false,
      pending: false,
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
      this.#notices.push({ id, sessionID, content, recorded: true, pending: false });
    }
  }

  awaitTurn(messageID: string, turn: HandedTurn): void {
    const { identity } = turn;
    if (identity === undefined) {
      turn.claim?.settle();
      return;
    }
    this.#turns.set(messageID, {
      ...turn,
      identity,
      handedAt: turn.via === "text" ? this.#moments : undefined,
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

  async turnHandled(messageID: string): Promise<void> {
    const turn = this.#turns.get(messageID);
    if (turn === undefined) return;
    this.#turns.delete(messageID);
    await this.#recordWritten(turn);
  }

  async turnWithdrawn(messageID: string): Promise<void> {
    const turn = this.#turns.get(messageID);
    if (turn === undefined) return;
    this.#turns.delete(messageID);
    this.#host.turnWithdrawn(turn.sessionID, messageID);
    await this.#recordWritten(turn);
  }

  async withdrawUnhanded(messageID: string, turn: Omit<HandedTurn, "via">): Promise<void> {
    this.#host.turnWithdrawn(turn.sessionID, messageID);
    if (turn.identity === undefined) turn.claim?.settle();
    else await this.#recordWritten({ ...turn, identity: turn.identity });
  }

  releaseTurn(messageID: string): void {
    const turn = this.#turns.get(messageID);
    if (turn === undefined) return;
    this.#turns.delete(messageID);
    this.#host.turnWithdrawn(turn.sessionID, messageID);
    turn.claim?.release();
  }

  async written(message: unknown): Promise<void> {
    const card = writtenCardIdentity(message);
    const waiting = unwrittenCardKeys(card ?? {})
      .map((key) => this.#cards.get(key))
      .find((found) => found !== undefined);
    if (waiting !== undefined) {
      this.#stopAwaitingWrite(waiting);
      const { delivery } = waiting;
      if (delivery !== undefined && cardTag(delivery) === undefined) {
        this.#host.recordTake(waiting.sessionID, delivery.id, message);
      }
      await this.#recordWritten(waiting);
    }
    if (this.#turns.size === 0) return;
    const turn = this.#host.matchTurn(message);
    if (turn !== undefined) await this.turnHandled(turn);
  }

  runAborted(): void {
    this.#moments += 1;
  }

  async textTurnsEnded(): Promise<void> {
    for (const [messageID, turn] of this.#turns) {
      if (turn.via === "text" && turn.sessionID === this.#host.sessionID()) {
        await this.turnHandled(messageID);
      }
    }
  }

  handBackWithdrawn(): void {
    const since = this.#moments;
    this.#moments += 1;
    if (!this.#host.settled()) return;
    this.#handNotices();
    const sessionID = this.#host.sessionID();
    for (const card of new Set(this.#cards.values())) {
      if (card.sessionID !== sessionID) continue;
      if (card.handedAt !== undefined && card.handedAt >= since) continue;
      const again: UnwrittenCard = { ...card, handedAt: this.#moments };
      this.#awaitWrite(again);
      try {
        this.#host.handCard(card.content, card.deliverAs, card.identity, cardTag(card.delivery));
      } catch (error) {
        this.#stopAwaitingWrite(again);
        this.#awaitWrite(card);
        this.#host.handBackFailed(card.identity, error);
      }
    }
    for (const [messageID, turn] of this.#turns) {
      if (turn.sessionID !== sessionID || turn.handedAt === undefined || turn.handedAt >= since) {
        continue;
      }
      this.releaseTurn(messageID);
    }
  }

  releaseOtherSessions(sessionID: string): void {
    for (const pending of [this.#cards, this.#turns]) {
      for (const [key, frame] of pending) {
        if (frame.sessionID === sessionID) continue;
        pending.delete(key);
        frame.claim?.release();
      }
    }
    this.#notices = this.#notices.filter((notice) => notice.sessionID === sessionID);
  }

  #handNotices(): void {
    const sessionID = this.#host.sessionID();
    for (let index = 0; index < this.#notices.length; ) {
      const notice = this.#notices[index];
      if (notice === undefined || notice.sessionID !== sessionID || notice.pending) {
        index += 1;
        continue;
      }
      let result: void | PromiseLike<void>;
      try {
        result = this.#host.handNotice(notice.content);
      } catch (error) {
        this.#host.handNoticeFailed(error);
        return;
      }
      if (result !== undefined && typeof (result as PromiseLike<void>).then === "function") {
        // The host returned a promise; keep the notice queued until it settles.
        notice.pending = true;
        (result as PromiseLike<void>).then(
          () => {
            const at = this.#notices.indexOf(notice);
            if (at < 0) return;
            // The host may have switched sessions while the promise was in flight.
            // hostIsOn reads the real host, not the cached vars.sessionID which
            // may lag behind during reconciliation or rebind.
            if (!this.#host.hostIsOn(notice.sessionID)) return;
            this.#notices.splice(at, 1);
            if (notice.recorded) {
              this.#handedNotices.add(JSON.stringify([notice.sessionID, notice.id]));
              try {
                this.#host.noticeHanded(notice.id);
              } catch (error) {
                this.#host.recordNoticeFailed(error);
              }
            }
          },
          (error: unknown) => {
            // Late failure after session switch or removal: ignore.
            if (!this.#notices.includes(notice)) return;
            notice.pending = false;
            this.#host.handNoticeFailed(error);
          }
        );
        index += 1;
        continue;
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


  async #recordWritten(frame: Unwritten): Promise<void> {
    await this.#host.recordDelivered(frame.sessionID, frame.identity);
    frame.claim?.settle();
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
