import { DELIVERY_DUPLICATE_WINDOW_MS } from "@legion/contracts";

const MOST_NOTES = 10_000;

export function sweepAt<Owner extends object>(
  owner: Owner,
  at: number,
  sweep: (owner: Owner) => void
): void {
  const held = new WeakRef(owner);
  const timer = setTimeout(
    () => {
      const kept = held.deref();
      if (kept !== undefined) sweep(kept);
    },
    Math.max(0, at - performance.now())
  );
  timer.unref?.();
}

export class DuplicateWindow<Value> {
  readonly #held = new Map<string, { readonly at: number; readonly value: Value }>();
  readonly #lasting: (value: Value) => boolean;
  #sweeping = false;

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

  *values(): Generator<Value, void, undefined> {
    this.#forget();
    for (const { value } of this.#held.values()) yield value;
  }

  set(key: string, value: Value): this {
    this.#held.delete(key);
    this.#held.set(key, { at: performance.now(), value });
    this.#forget();
    if (this.#held.size > MOST_NOTES) this.#dropOldest();
    return this;
  }

  delete(key: string): boolean {
    return this.#held.delete(key);
  }

  static #sweep<Held>(window: DuplicateWindow<Held>): void {
    window.#sweeping = false;
    window.#forget();
  }

  #forget(): void {
    const passed = performance.now() - DELIVERY_DUPLICATE_WINDOW_MS;
    for (const [key, { at, value }] of this.#held) {
      if (this.#lasting(value)) continue;
      if (at > passed) {
        if (!this.#sweeping) {
          this.#sweeping = true;
          sweepAt(this, at + DELIVERY_DUPLICATE_WINDOW_MS, DuplicateWindow.#sweep);
        }
        return;
      }
      this.#held.delete(key);
    }
  }

  #dropOldest(): void {
    for (const [key, { value }] of this.#held) {
      if (this.#lasting(value)) continue;
      this.#held.delete(key);
      return;
    }
  }
}
