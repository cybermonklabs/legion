import { afterEach, beforeAll, beforeEach } from "bun:test";
import { markRow } from "./deadline";

function concurrentRefusal(error: unknown): boolean {
  return error instanceof Error && error.message.includes("inside a concurrent test");
}

beforeAll(markRow);
beforeEach(() => {
  markRow();
  try {
    afterEach(markRow);
  } catch (error) {
    if (!concurrentRefusal(error)) throw error;
  }
});
afterEach(markRow);
