/**
 * The count a store of unsent edits answers its page with (`PendingEdits.tally`), kept in memory
 * so a tally reads no row: a page asks for one after every row it stores and every row the server
 * acknowledges, and a tally that read the whole document cost each keystroke of a long offline
 * session a read of every row before it. `pending-edits.ts` builds it from one read of the
 * document's rows and changes it as its own records and clears change the store, and reads the
 * document again where something it does not follow changed it.
 */

/** A row the count holds: when it was recorded, and whether the reader keeps it unsent. */
export interface CountedRow {
  readonly at: number;
  readonly kept: boolean;
}

/** The rows of one document a reader can see, by key, with the counts a tally answers. */
export class PendingCount {
  private readonly rows = new Map<string, CountedRow>();
  /** The sendable rows by the time each was recorded, oldest first, as a binary heap. A row
   *  that has gone, or that the reader now keeps, stays until it reaches the top (`oldestAt`). */
  private readonly byTime: [at: number, key: string][] = [];
  count = 0;
  kept = 0;

  /** Holds the row `key` names, unless the count holds it already. */
  add(key: string, row: CountedRow): void {
    if (this.rows.has(key)) return;
    this.rows.set(key, row);
    if (row.kept) {
      this.kept += 1;
      return;
    }
    this.count += 1;
    this.push([row.at, key]);
  }

  /** Lets go of the row `key` names, where the count holds it. */
  remove(key: string): void {
    const row = this.rows.get(key);
    if (row === undefined) return;
    this.rows.delete(key);
    if (row.kept) this.kept -= 1;
    else this.count -= 1;
  }

  /** When the oldest sendable row was recorded, or undefined where none is held. */
  oldestAt(): number | undefined {
    for (;;) {
      const top = this.byTime[0];
      if (top === undefined) return undefined;
      const row = this.rows.get(top[1]);
      if (row !== undefined && !row.kept && row.at === top[0]) return top[0];
      this.pop();
    }
  }

  private push(entry: [number, string]): void {
    const heap = this.byTime;
    heap.push(entry);
    let index = heap.length - 1;
    while (index > 0) {
      const parent = (index - 1) >> 1;
      const above = heap[parent] as [number, string];
      if (above[0] <= entry[0]) break;
      heap[index] = above;
      index = parent;
    }
    heap[index] = entry;
  }

  private pop(): void {
    const heap = this.byTime;
    const last = heap.pop();
    if (last === undefined || heap.length === 0) return;
    let index = 0;
    for (;;) {
      const left = 2 * index + 1;
      if (left >= heap.length) break;
      const right = left + 1;
      const child =
        right < heap.length &&
        (heap[right] as [number, string])[0] < (heap[left] as [number, string])[0]
          ? right
          : left;
      const below = heap[child] as [number, string];
      if (below[0] >= last[0]) break;
      heap[index] = below;
      index = child;
    }
    heap[index] = last;
  }
}
