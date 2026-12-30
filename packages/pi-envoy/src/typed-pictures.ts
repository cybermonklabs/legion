import { messageTag } from "@legion/pi-shared/injected-user-turns";
import type { ImageContent } from "@legion/pi-shared/pi-types";

const PENDING_PICTURE_BYTES = 16 * 1024 * 1024;

export interface TypedPictureTurn {
  readonly body: string;
  readonly sessionID: string;
  readonly addresses: readonly string[];
  readonly images: readonly ImageContent[];
  readonly closed?: AbortSignal;
}

interface Admission {
  pending?: {
    readonly body: string;
    readonly images: readonly ImageContent[];
    readonly bytes: number;
    readonly untrack: () => void;
  };
  readonly sessionID: string;
  readonly addresses: readonly string[];
}

export type PictureAdmission = "admitted" | "closed" | "full";

export class TypedPictures {
  readonly #admissions = new Map<string, Admission>();
  #pendingBytes = 0;

  admit(messageId: string, turn: TypedPictureTurn): PictureAdmission {
    this.withdraw(messageId);
    const { addresses, body, images, sessionID, closed } = turn;
    const bytes = images.reduce((sum, image) => sum + image.data.length, Buffer.byteLength(body));
    if (closed?.aborted) return "closed";
    if (this.#pendingBytes + bytes > PENDING_PICTURE_BYTES) return "full";

    const withdraw = () => this.withdraw(messageId);
    const untrack = () => closed?.removeEventListener("abort", withdraw);
    closed?.addEventListener("abort", withdraw, { once: true });
    this.#pendingBytes += bytes;
    this.#admissions.set(messageId, {
      addresses,
      sessionID,
      pending: { body, images, bytes, untrack },
    });
    return "admitted";
  }

  handOver(text: string): readonly ImageContent[] | undefined {
    for (const admission of this.#admissions.values()) {
      const { pending } = admission;
      if (pending === undefined || pending.body !== text) continue;
      this.#release(admission);
      return pending.images;
    }
    return undefined;
  }

  withdraw(messageId: string): void {
    const admission = this.#admissions.get(messageId);
    if (admission !== undefined) this.#release(admission);
    this.#admissions.delete(messageId);
  }

  inputPassed(messageId: string): void {
    if (this.#admissions.get(messageId)?.pending !== undefined) this.withdraw(messageId);
  }

  started(message: unknown): readonly string[] | undefined {
    const tag = messageTag(message);
    if (tag === undefined) return undefined;
    const admission = this.#admissions.get(tag);
    if (admission === undefined) return undefined;
    const handed = admission.pending === undefined;
    this.withdraw(tag);
    return handed ? admission.addresses : undefined;
  }

  dropOtherSessions(sessionID: string): void {
    for (const [messageId, admission] of this.#admissions) {
      if (admission.sessionID !== sessionID) this.withdraw(messageId);
    }
  }

  #release(admission: Admission): void {
    const { pending } = admission;
    if (pending === undefined) return;
    pending.untrack();
    this.#pendingBytes -= pending.bytes;
    delete admission.pending;
  }
}
