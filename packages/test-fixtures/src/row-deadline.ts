import { afterEach, beforeAll, beforeEach, jest } from "bun:test";
import { markRow, startRow } from "./deadline";

function mark(): void {
  if (!jest.isFakeTimers()) markRow();
}

function concurrentRefusal(error: unknown): boolean {
  return error instanceof Error && error.message.includes("inside a concurrent test");
}

const concurrentEnds: (() => void)[] = [];

beforeAll(mark);
beforeEach(() => {
  const end = startRow();
  mark();
  try {
    afterEach(() => {
      end();
      mark();
    });
  } catch (error) {
    if (!concurrentRefusal(error)) {
      end();
      throw error;
    }
    concurrentEnds.push(end);
  }
});
afterEach(() => {
  concurrentEnds.shift()?.();
  mark();
});
