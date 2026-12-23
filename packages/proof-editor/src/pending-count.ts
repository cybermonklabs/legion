export interface CountedRow {
  readonly at: number;
  readonly kept: boolean;
}

export class PendingCount {
  private readonly rows = new Map<string, CountedRow>();
  private readonly byTime: [at: number, key: string][] = [];
  count = 0;
  kept = 0;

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

  remove(key: string): void {
    const row = this.rows.get(key);
    if (row === undefined) return;
    this.rows.delete(key);
    if (row.kept) this.kept -= 1;
    else this.count -= 1;
  }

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
