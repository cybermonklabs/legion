export const endOrder = ["harness", "pods", "broker"] as const;
export type Part = (typeof endOrder)[number];

export class Ends {
  readonly #steps = new Map<Part, () => Promise<unknown>>();

  add(part: Part, step: () => Promise<unknown>) {
    if (this.#steps.has(part)) throw new Error(`the end of ${part} is set already`);
    this.#steps.set(part, step);
  }

  async run(failed: (part: Part, error: unknown) => void) {
    for (const part of endOrder) {
      const step = this.#steps.get(part);
      if (step) await step().catch((error) => failed(part, error));
    }
  }
}
