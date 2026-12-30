import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";

export class DuplicateWindow<Value> {
  readonly #held = new Map<string, { readonly at: number; readonly value: Value }>();
  readonly #lasting: (value: Value) => boolean;

  constructor(lasting: (value: Value) => boolean = () => false) {
    this.#lasting = lasting;
  }

  get size(): number {
    this.#forget();
    return this.#held.size;
  }

  has(key: string): boolean {
    this.#forget();
    return this.#held.has(key);
  }

  get(key: string): Value | undefined {
    this.#forget();
    return this.#held.get(key)?.value;
  }

  set(key: string, value: Value): this {
    this.#held.delete(key);
    this.#held.set(key, { at: performance.now(), value });
    this.#forget();
    return this;
  }

  delete(key: string): boolean {
    return this.#held.delete(key);
  }

  #forget(): void {
    const passed = performance.now() - DELIVERY_DUPLICATE_WINDOW_MS;
    for (const [key, { at, value }] of this.#held) {
      if (this.#lasting(value)) continue;
      if (at > passed) return;
      this.#held.delete(key);
    }
  }
}
