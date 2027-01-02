export const FOLLOW_SAVE_WAIT_MS = 3_000;

export const CHANGE_WAIT_MS = 15_000;

export class UnchangedError extends Error {}

export class FollowSaves {
  readonly #signal: AbortSignal | undefined;
  #waitLeftMs: number | undefined;
  #leftMs = FOLLOW_SAVE_WAIT_MS;
  #isLate = false;

  constructor(signal?: AbortSignal, waitMs?: number) {
    this.#signal = signal;
    this.#waitLeftMs = waitMs;
  }

  get isLate(): boolean {
    return this.#isLate;
  }

  recordsAreShut(): void {
    this.#isLate = true;
  }

  async untilTurn(earlier: Promise<unknown>): Promise<void> {
    await this.#beforeTheChange(earlier, "an earlier change of the same topics");
  }

  async untilRead(read: Promise<unknown> | undefined): Promise<void> {
    if (read !== undefined) await this.#beforeTheChange(read, "the session's saved records");
  }

  async #beforeTheChange(wait: Promise<unknown>, what: string): Promise<void> {
    const began = Date.now();
    const given = Promise.withResolvers<never>();
    const giveUp = (why: string) => (): void =>
      given.reject(new UnchangedError(`the call ${why} for ${what}, so the session changed nothing`));
    const stop = giveUp("was stopped while it waited");
    const timer =
      this.#waitLeftMs === undefined
        ? undefined
        : setTimeout(giveUp(`waited ${CHANGE_WAIT_MS / 1_000} seconds`), this.#waitLeftMs);
    this.#signal?.addEventListener("abort", stop, { once: true });
    if (this.#signal?.aborted) stop();
    try {
      await Promise.race([wait, given.promise]);
    } finally {
      clearTimeout(timer);
      this.#signal?.removeEventListener("abort", stop);
    }
    if (this.#waitLeftMs !== undefined)
      this.#waitLeftMs = Math.max(0, this.#waitLeftMs - (Date.now() - began));
  }

  async settle(save: Promise<unknown> | undefined): Promise<void> {
    if (save === undefined || this.#isLate) return;
    const began = Date.now();
    const ended = Promise.withResolvers<boolean>();
    const end = (): void => ended.resolve(false);
    const timer = setTimeout(end, this.#leftMs);
    this.#signal?.addEventListener("abort", end, { once: true });
    if (this.#signal?.aborted) end();
    try {
      const landed = save.then((saved) => saved !== false);
      this.#isLate = !(await Promise.race([landed, ended.promise]));
    } finally {
      clearTimeout(timer);
      this.#signal?.removeEventListener("abort", end);
    }
    this.#leftMs = Math.max(0, this.#leftMs - (Date.now() - began));
  }
}
