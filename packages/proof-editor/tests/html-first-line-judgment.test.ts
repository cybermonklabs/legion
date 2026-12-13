import { expect, test } from "bun:test";
import remarkParse from "remark-parse";
import { unified } from "unified";
import { opensGoldmarkOnlyFirstLine } from "../src/hard-break-before-html";
import { firstLineJudge } from "../src/html-first-line";
import { applyParseRemarkPlugins } from "../src/remark-plugins";

test("the judgment policy keeps unknown kinds in the canonical mark-span union without changing ordinary reads", () => {
  const options = {
    rawHtml: "refuse",
    softBreaks: "space",
    typedBlocks: { mode: "none" },
  } as const;
  const ordinary = applyParseRemarkPlugins(unified().use(remarkParse), options);
  const judgment = applyParseRemarkPlugins(unified().use(remarkParse), {
    ...options,
    firstLineJudgment: true,
  });
  const unknown = '<span data-proof="future" data-id="x1" data-by="ai:x">';
  const ordinaryJudge = firstLineJudge(ordinary, opensGoldmarkOnlyFirstLine);
  const canonicalJudge = firstLineJudge(judgment, opensGoldmarkOnlyFirstLine);
  expect(ordinaryJudge.htmlMarkSpan(unknown)).toBe(false);
  expect(canonicalJudge.htmlMarkSpan(unknown)).toBe(true);
  expect(canonicalJudge.keptAfterEmptyLink(unknown)).toBe(false);
  expect(ordinaryJudge.htmlMarkSpan(unknown)).toBe(false);
});
