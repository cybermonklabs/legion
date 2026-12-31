import { messageTag } from "@legion/pi-shared/injected-user-turns";
import type { ImageContent } from "@legion/pi-shared/pi-types";

const PENDING_PICTURE_BYTES = 16 * 1024 * 1024;
const HANDED_PICTURE_TURNS = 256;

export interface TypedPictureTurn {
  readonly body: string;
  readonly sessionID: string;
  readonly addresses: readonly string[];
  readonly images: readonly ImageContent[];
  readonly closed?: AbortSignal;
}

interface Admission {
  readonly body: string;
  readonly images: readonly ImageContent[];
  readonly bytes: number;
  readonly untrack: () => void;
  readonly sessionID: string;
  readonly addresses: readonly string[];
}

interface HandedTurn {
  readonly sessionID: string;
  readonly addresses: readonly string[];
}

export type PictureAdmission = "admitted" | "closed" | "full";

export class TypedPictures {
  readonly #admissions = new Map<string, Admission>();
  readonly #handed = new Map<string, HandedTurn>();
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
    this.#admissions.set(messageId, { addresses, body, bytes, images, sessionID, untrack });
    return "admitted";
  }

  handOver(text: string): readonly ImageContent[] | undefined {
    for (const [messageId, admission] of this.#admissions) {
      if (admission.body !== text) continue;
      this.#release(messageId, admission);
      const { addresses, sessionID } = admission;
      this.#handed.set(messageId, { addresses, sessionID });
      const oldest = this.#handed.keys().next();
      if (this.#handed.size > HANDED_PICTURE_TURNS && oldest.done !== true) {
        this.#handed.delete(oldest.value);
      }
      return admission.images;
    }
    return undefined;
  }

  withdraw(messageId: string): void {
    this.inputPassed(messageId);
    this.#handed.delete(messageId);
  }

  inputPassed(messageId: string): void {
    const admission = this.#admissions.get(messageId);
    if (admission !== undefined) this.#release(messageId, admission);
  }

  started(message: unknown): readonly string[] | undefined {
    const tag = messageTag(message);
    if (tag === undefined) return undefined;
    const handed = this.#handed.get(tag);
    this.withdraw(tag);
    return handed?.addresses;
  }

  dropOtherSessions(sessionID: string): void {
    for (const [messageId, admission] of this.#admissions) {
      if (admission.sessionID !== sessionID) this.#release(messageId, admission);
    }
    for (const [messageId, handed] of this.#handed) {
      if (handed.sessionID !== sessionID) this.#handed.delete(messageId);
    }
  }

  #release(messageId: string, admission: Admission): void {
    admission.untrack();
    this.#pendingBytes -= admission.bytes;
    this.#admissions.delete(messageId);
  }
}
