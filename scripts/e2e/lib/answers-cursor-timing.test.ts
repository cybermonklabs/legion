import { expect, test } from "bun:test";
import { includeAnswersTiming } from "./answers-cursor-timing";

test("after reads count for timing only when they named a change", () => {
  const read = (body: unknown, group = "after-edit") => ({ after: true, body, group, status: 200 });

  expect(includeAnswersTiming(read({ changed: [], removed: [] }), "after-edit")).toBe(false);
  expect(includeAnswersTiming(read({ changed: [{ id: "c" }], removed: [] }), "after-edit")).toBe(
    true
  );
  expect(includeAnswersTiming(read({ changed: [], removed: [{ id: "a" }] }), "after-edit")).toBe(
    true
  );
  expect(
    includeAnswersTiming(
      read({ changed: [], removed: [] }, "after-nothing-new"),
      "after-nothing-new"
    )
  ).toBe(true);
  expect(
    includeAnswersTiming(
      { after: false, body: { items: [] }, group: "full-read", status: 200 },
      "full-read"
    )
  ).toBe(true);
});
