import { messageTag } from "@legion/pi-shared/injected-user-turns";
import type { ImageContent } from "@legion/pi-shared/pi-types";

const PICTURE_HANDOFF_MS = 30_000;
const PENDING_PICTURE_BYTES = 16 * 1024 * 1024;

export interface TypedPictureTurn {
  readonly body: string;
  readonly sessionID: string;
  readonly addresses: readonly string[];
  readonly images: readonly ImageContent[];
}

interface Admission {
  pending?: {
    readonly body: string;
    readonly images: readonly ImageContent[];
    readonly bytes: number;
    readonly expiresAt: number;
    readonly timer: ReturnType<typeof setTimeout>;
  };
  readonly sessionID: string;
  readonly addresses: readonly string[];
}

export class TypedPictures {
  readonly #admissions = new Map<string, Admission>();
  readonly #onExpired?: (messageId: string, sessionID: string) => void;
  #pendingBytes = 0;

  constructor(onExpired?: (messageId: string, sessionID: string) => void) {
    this.#onExpired = onExpired;
  }

  admit(messageId: string, turn: TypedPictureTurn): boolean {
    this.withdraw(messageId);
    const { addresses, body, images, sessionID } = turn;
    const bytes = images.reduce((sum, image) => sum + image.data.length, Buffer.byteLength(body));
    if (this.#pendingBytes + bytes > PENDING_PICTURE_BYTES) return false;

    const expiresAt = performance.now() + PICTURE_HANDOFF_MS;
    const timer = setTimeout(() => this.#expire(messageId, sessionID), PICTURE_HANDOFF_MS);
    timer.unref?.();
    this.#pendingBytes += bytes;
    this.#admissions.set(messageId, {
      addresses,
      sessionID,
      pending: { body, images, bytes, expiresAt, timer },
    });
    return true;
  }

  handOver(text: string): readonly ImageContent[] | undefined {
    const now = performance.now();
    for (const [messageId, admission] of this.#admissions) {
      const { pending } = admission;
      if (pending === undefined) continue;
      if (pending.expiresAt <= now) {
        this.#expire(messageId, admission.sessionID);
        continue;
      }
      if (pending.body !== text) continue;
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

  #expire(messageId: string, sessionID: string): void {
    this.withdraw(messageId);
    this.#onExpired?.(messageId, sessionID);
  }

  #release(admission: Admission): void {
    const { pending } = admission;
    if (pending === undefined) return;
    clearTimeout(pending.timer);
    this.#pendingBytes -= pending.bytes;
    delete admission.pending;
  }
}
