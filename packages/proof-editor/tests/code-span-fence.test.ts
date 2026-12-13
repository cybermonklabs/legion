/**
 * The writer fences a code span with the shortest run of backticks no run in its text is exactly as
 * long as (`fenceOf`, ../src/code-span-lines.ts). mdast-util-to-markdown's `inlineCode` handler
 * finds the same fence by testing for a run of each length in turn; `fenceOf` measures each run once
 * and must give the same fence for every text.
 */
import { expect, test } from "bun:test";
import { fenceOf } from "../src/code-span-lines.js";

/** The fence as mdast-util-to-markdown's `inlineCode` handler finds it. */
function upstreamFence(value: string): string {
  let sequence = "`";
  while (new RegExp(`(^|[^\`])${sequence}([^\`]|$)`).test(value)) sequence += "`";
  return sequence;
}

test("the fence is the one upstream's search finds, for texts of runs of every length", () => {
  let seed = 7;
  const next = (below: number) => {
    seed = (Math.imul(seed, 1103515245) + 12345) >>> 0;
    return seed % below;
  };
  const texts = ["", "a", "`", "``", "a`b", "`a`", "a``b`c", "```", "a\n`\nb"];
  for (let index = 0; index < 2_000; index += 1) {
    let text = "";
    for (let piece = next(12); piece > 0; piece -= 1) {
      text += next(3) === 0 ? "`".repeat(1 + next(6)) : ["a", " ", "\n", "|", "\\"][next(5)];
    }
    texts.push(text);
  }
  texts.push(Array.from({ length: 40 }, (_, length) => "`".repeat(length + 1)).join("a"));
  for (const text of texts) expect(fenceOf(text), JSON.stringify(text)).toBe(upstreamFence(text));
});
