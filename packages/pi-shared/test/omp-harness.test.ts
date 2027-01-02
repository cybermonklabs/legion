import { describe, expect, test } from "bun:test";
import { toolResultJSON } from "./omp-harness";

const address = { session_id: "subagent~parent~child", subagent: { session_id: "child" } };
const result = (text: string) => ({ tool_use_id: "toolu_1", is_error: false, text });

describe("toolResultJSON", () => {
  test.each([
    ["a quick tool", JSON.stringify(address, null, 2)],
    [
      "a tool that took a second, as Oh My Pi notes it",
      `${JSON.stringify(address, null, 2)}\n\n\n[took 1.14s]`,
    ],
  ])("reads the JSON of %s", (_, text) => {
    expect(toolResultJSON(result(text))).toEqual(address);
  });

  test("keeps any other text after the JSON an error", () => {
    expect(() => toolResultJSON(result(`${JSON.stringify(address)}\n\nmore words`))).toThrow();
  });
});
