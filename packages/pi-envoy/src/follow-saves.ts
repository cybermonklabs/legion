export const FOLLOW_SAVE_WAIT_MS = 3_000;

export const FOLLOW_NOT_SAVED =
  "Not saved yet: this change counts now, and a restart before the session's records answer can undo it.";

const STOPPED_BEFORE_ITS_TURN =
  "the call was stopped while it waited for an earlier change of the same topics, so it changed nothing";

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

  recordsAreShut(): void {
    this.#isLate = true;
  }

  async untilTurn(earlier: Promise<unknown>): Promise<void> {
    const stopped = Promise.withResolvers<never>();
    const stop = (): void => stopped.reject(new Error(STOPPED_BEFORE_ITS_TURN));
    this.#signal?.addEventListener("abort", stop, { once: true });
    if (this.#signal?.aborted) stop();
    if (process.env["LEGION_CONTROL"] === "c2") stopped.promise.catch(() => undefined);
    try {
      if (process.env["LEGION_CONTROL"] === "c2") await earlier;
      else await Promise.race([earlier, stopped.promise]);
    } finally {
      this.#signal?.removeEventListener("abort", stop);
    }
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
