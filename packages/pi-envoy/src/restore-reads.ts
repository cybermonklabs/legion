/** The reads of the children's own sessions one restore began, those such a read began of the
 *  children it named, and the looks they began for the children an open `task` call requests,
 *  while any is under way: `reads` counts them, and the restore's own pass until it ends. */
interface Batch {
  reads: number;
  readonly done: PromiseWithResolvers<void>;
}

const NOTHING_TO_END = (): void => undefined;

/**
 * The reads the newest restore of a session's records began, counted until none is under way,
 * so a replay can wait for them (`OmpAgentStreamTools.restored`). Each begin and join hands back
 * the one call that ends that read.
 */
export class RestoreReads {
  /** The newest restore's reads, until none is under way. */
  #newest: Batch | undefined;

  /** A restore begins, its own pass counted as one read until it ends. */
  begin(): () => void {
    const batch: Batch = { done: Promise.withResolvers<void>(), reads: 1 };
    this.#newest = batch;
    return () => this.#ended(batch);
  }

  /** A read begins, one of the newest restore's where its reads are under way. */
  join(): () => void {
    const batch = this.#newest;
    if (batch === undefined) return NOTHING_TO_END;
    batch.reads += 1;
    return () => this.#ended(batch);
  }

  /** Settles once no read of the newest restore is under way, nor one of a restore that follows
   *  meanwhile; undefined where none is. */
  settled(): Promise<void> | undefined {
    return this.#newest === undefined ? undefined : this.#waited();
  }

  /** Lets go of a wait for the newest restore's reads. */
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

  /** One read of `batch` ended: the last lets its waiters go. */
  #ended(batch: Batch): void {
    batch.reads -= 1;
    if (batch.reads > 0) return;
    if (this.#newest === batch) this.#newest = undefined;
    batch.done.resolve();
  }
}
