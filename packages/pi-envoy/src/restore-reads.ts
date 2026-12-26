interface Batch {
  reads: number;
  readonly done: PromiseWithResolvers<void>;
}

const NOTHING_TO_END = (): void => undefined;

export class RestoreReads {
  #newest: Batch | undefined;

  begin(): () => void {
    const batch: Batch = { done: Promise.withResolvers<void>(), reads: 1 };
    this.#newest = batch;
    return () => this.#ended(batch);
  }

  join(): () => void {
    const batch = this.#newest;
    if (batch === undefined) return NOTHING_TO_END;
    batch.reads += 1;
    return () => this.#ended(batch);
  }

  settled(): Promise<void> | undefined {
    return this.#newest === undefined ? undefined : this.#waited();
  }

  stop(): void {
    const batch = this.#newest;
    this.#newest = undefined;
    batch?.done.resolve();
  }

  async #waited(): Promise<void> {
    for (let batch = this.#newest; batch !== undefined; batch = this.#newest) {
      await batch.done.promise;
    }
  }

  #ended(batch: Batch): void {
    batch.reads -= 1;
    if (batch.reads > 0) return;
    if (this.#newest === batch) this.#newest = undefined;
    batch.done.resolve();
  }
}
