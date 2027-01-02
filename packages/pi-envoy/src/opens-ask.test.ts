import { expect, test } from "bun:test";
import { opensAsk } from "./opens-ask";

test("a dispatch_ask that was refused as a likely repeat opened no ask", () => {
  const refused = { not_asked: true, comparison: "3f2c9a1e-0000-4000-8000-000000000001" };
  expect(opensAsk({ toolName: "dispatch_ask", details: refused })).toBe(false);
  expect(opensAsk({ toolName: "dispatch_ask", details: { ask: "ask-1" } })).toBe(true);
});
