import { messageTag } from "@legion/pi-shared/injected-user-turns";
import type { ImageContent } from "@legion/pi-shared/pi-types";

export interface TypedPictureTurn {
  readonly body: string;
  readonly sessionID: string;
  readonly addresses: readonly string[];
  readonly images: readonly ImageContent[];
}

interface Admission {
  readonly body: string;
  readonly sessionID: string;
  readonly addresses: readonly string[];
  images: readonly ImageContent[] | undefined;
}

export class TypedPictures {
  readonly #admissions = new Map<string, Admission>();

  admit(messageId: string, turn: TypedPictureTurn): void {
    this.#admissions.set(messageId, {
      addresses: turn.addresses,
      body: turn.body,
      images: turn.images,
      sessionID: turn.sessionID,
    });
  }

  handOver(text: string): readonly ImageContent[] | undefined {
    for (const admission of this.#admissions.values()) {
      if (admission.images === undefined || admission.body !== text) continue;
      const { images } = admission;
      admission.images = undefined;
      return images;
    }
    return undefined;
  }

  withdraw(messageId: string): void {
    this.#admissions.delete(messageId);
  }

  inputPassed(messageId: string): void {
    if (this.#admissions.get(messageId)?.images !== undefined) this.#admissions.delete(messageId);
  }

  started(message: unknown): readonly string[] | undefined {
    const tag = messageTag(message);
    if (tag === undefined) return undefined;
    const admission = this.#admissions.get(tag);
    if (admission === undefined) return undefined;
    this.#admissions.delete(tag);
    return admission.images === undefined ? admission.addresses : undefined;
  }

  dropOtherSessions(sessionID: string): void {
    for (const [messageId, admission] of this.#admissions) {
      if (admission.sessionID !== sessionID && admission.images === undefined) {
        this.#admissions.delete(messageId);
      }
    }
  }
}
