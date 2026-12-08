import { expect, test } from "bun:test";

// A test of a fork drill's head (scripts/e2e/fork-drill/README.md).
test("fork drill: a selected test that passes", () => {
  expect("fork drill").toBe("fork drill");
});
