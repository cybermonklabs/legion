import { expect, test } from "bun:test";
import { countElements } from "../src/element-budget.js";
import type { SyntaxNode } from "../src/engine-host.js";

test("a text weight stops reading at the first byte past its budget", () => {
  const bytes = new TextEncoder().encode("[".repeat(1 << 20));
  let inspected = 0;
  const counted = new Proxy(bytes, {
    get(target, key) {
      if (typeof key === "string" && /^\d+$/.test(key)) inspected++;
      return Reflect.get(target, key, target);
    },
  });
  const text: SyntaxNode = { type: "text", from: 0, to: bytes.length };
  const result = countElements(
    text,
    counted,
    {
      remaining: 4,
      server: 0,
      limit: 65_536,
      nodes: 0,
      padding: 10_000,
    },
    (node) => node
  );
  expect(result.passedAt).toBe(3);
  expect(inspected).toBeLessThan(16);
});
