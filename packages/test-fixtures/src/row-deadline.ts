import { afterEach, beforeAll, beforeEach, jest } from "bun:test";
import { endRow, markRow, startRow } from "./deadline";

function mark(): void {
  if (!jest.isFakeTimers()) markRow();
}

function concurrentRefusal(error: unknown): boolean {
  return error instanceof Error && error.message.includes("inside a concurrent test");
}

let concurrentRows = 0;

beforeAll(mark);
beforeEach(() => {
  startRow();
  mark();
  try {
    afterEach(() => {
      endRow();
      mark();
    });
  } catch (error) {
    if (!concurrentRefusal(error)) {
      endRow();
      throw error;
    }
    concurrentRows += 1;
  }
});
afterEach(() => {
  if (concurrentRows > 0) {
    concurrentRows -= 1;
    endRow();
  }
  mark();
});
