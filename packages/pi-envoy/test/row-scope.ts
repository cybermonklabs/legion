import { AsyncLocalStorage } from "node:async_hooks";

const rowBody = new AsyncLocalStorage<number>();

export let rowGeneration = 0;

export function advanceRowGeneration(): void {
  rowGeneration += 1;
}

export function rowCheck(): () => boolean {
  const generation = rowBody.getStore() ?? rowGeneration;
  return () => generation === rowGeneration;
}

export function stillOn(ownRow: () => boolean, what: string): void {
  if (!ownRow()) throw new Error(`stopped ${what}: the row ended`);
}

export function fromEndedRow(): boolean {
  return !rowCheck()();
}

export { rowBody as rowScope, rowGeneration as currentRow };

export function inRow(body: () => Promise<unknown>): () => Promise<unknown> {
  return () => rowBody.run(rowGeneration, body);
}
