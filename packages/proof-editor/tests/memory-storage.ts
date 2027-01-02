export class MemoryStorage extends Map<string, string> implements Storage {
  refuses = false;
  [name: string]: unknown;
  get length(): number {
    return this.size;
  }
  getItem(key: string): string | null {
    return this.get(key) ?? null;
  }
  key(index: number): string | null {
    return [...this.keys()][index] ?? null;
  }
  removeItem(key: string): void {
    this.delete(key);
  }
  setItem(key: string, value: string): void {
    if (this.refuses) throw new DOMException("The quota is spent.", "QuotaExceededError");
    this.set(key, value);
  }
}
