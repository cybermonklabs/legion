import { afterEach, beforeAll, beforeEach, jest } from "bun:test";
import { markRow } from "./deadline";

function mark(): void {
  if (!jest.isFakeTimers()) markRow();
}

function concurrentRefusal(error: unknown): boolean {
  return error instanceof Error && error.message.includes("inside a concurrent test");
}

beforeAll(mark);
beforeEach(() => {
  mark();
  try {
    afterEach(mark);
  } catch (error) {
    if (!concurrentRefusal(error)) throw error;
  }
});
afterEach(mark);
