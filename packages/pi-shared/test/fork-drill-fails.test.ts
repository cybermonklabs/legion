import { expect, test } from "bun:test";

// A test of a fork drill's head (scripts/e2e/fork-drill/README.md).
test("fork drill D7: a selected test that fails", () => {
  expect("fork drill").toBe("a pass");
});
