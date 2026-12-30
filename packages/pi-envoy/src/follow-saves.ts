export const FOLLOW_SAVE_WAIT_MS = 600_000;

export const FOLLOW_NOT_SAVED =
  "Not saved yet: this change counts now, and a restart before the session's records answer can undo it.";

export class FollowSaves {
  readonly #signal: AbortSignal | undefined;
  #leftMs = FOLLOW_SAVE_WAIT_MS;
  #isLate = false;

  constructor(signal?: AbortSignal) {
    this.#signal = signal;
  }

  get isLate(): boolean {
    return this.#isLate;
  }

  async settle(save: Promise<void> | undefined): Promise<void> {
    if (save === undefined || this.#isLate) return;
    const began = Date.now();
    const ended = Promise.withResolvers<boolean>();
    const end = (): void => ended.resolve(false);
    const timer = setTimeout(end, this.#leftMs);
    this.#signal?.addEventListener("abort", end, { once: true });
    if (this.#signal?.aborted) end();
    try {
      this.#isLate = !(await Promise.race([save.then(() => true), ended.promise]));
    } finally {
      clearTimeout(timer);
      this.#signal?.removeEventListener("abort", end);
    }
    this.#leftMs = Math.max(0, this.#leftMs - (Date.now() - began));
  }
}
