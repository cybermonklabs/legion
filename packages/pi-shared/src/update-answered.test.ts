import { expect, test } from "bun:test";
import type * as UpdateAnsweredModule from "./update-answered";
import { clearUpdateAnswered, hasUpdateAnswered, markUpdateAnswered } from "./update-answered";

test("a mark answers for its own session alone, and a clear drops that session's mark alone", () => {
  try {
    markUpdateAnswered("ses_answered_a");
    expect(hasUpdateAnswered("ses_answered_a")).toBe(true);
    expect(hasUpdateAnswered("ses_answered_b")).toBe(false);

    markUpdateAnswered("ses_answered_b");
    clearUpdateAnswered("ses_answered_a");
    expect(hasUpdateAnswered("ses_answered_a")).toBe(false);
    expect(hasUpdateAnswered("ses_answered_b")).toBe(true);

    clearUpdateAnswered("ses_answered_never");
    expect(hasUpdateAnswered("ses_answered_never")).toBe(false);
    expect(hasUpdateAnswered("ses_answered_b")).toBe(true);
  } finally {
    clearUpdateAnswered("ses_answered_a");
    clearUpdateAnswered("ses_answered_b");
  }
});

test("two copies of the module share one record: a mark through one is seen and cleared through the other", async () => {
  const secondCopy = "./update-answered.ts?copy";
  const copy: typeof UpdateAnsweredModule = await import(secondCopy);
  expect(copy.markUpdateAnswered).not.toBe(markUpdateAnswered);
  try {
    markUpdateAnswered("ses_answered_shared");
    expect(copy.hasUpdateAnswered("ses_answered_shared")).toBe(true);
    copy.clearUpdateAnswered("ses_answered_shared");
    expect(hasUpdateAnswered("ses_answered_shared")).toBe(false);

    copy.markUpdateAnswered("ses_answered_shared");
    expect(hasUpdateAnswered("ses_answered_shared")).toBe(true);
  } finally {
    clearUpdateAnswered("ses_answered_shared");
  }
});
