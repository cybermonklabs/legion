import { expect, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { MarkRange } from "proof-sdk-upstream/src/editor/plugins/marks";
import { comment, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import { createAskMark } from "../src/dispatch-marks";
import { markIdAt } from "../src/record-mark-target";
import { withMarksEditor } from "./marks-editor";
import { cellHolding, endOfText, selectCells } from "./paste";

const SENTENCE = "The quick brown fox";
const WIDE = { from: 5, to: 16 };
const NARROW = { from: 11, to: 16 };
const IN_BROWN = 13;

type Kind = "comment" | "suggestion" | "ask";

function mark(view: EditorView, kind: Kind, range: MarkRange): string {
  const quote = view.state.doc.textBetween(range.from, range.to);
  if (kind === "comment") return comment(view, quote, "alice", "", range).id;
  const created =
    kind === "suggestion"
      ? suggestReplace(view, quote, "alice", "", range)
      : createAskMark(view, [range], "alice");
  if (created === null) throw new Error(`the ${kind} over "${quote}" was not written`);
  return created.id;
}

function clickTarget(view: EditorView, pos: number): HTMLElement {
  const { node } = view.domAtPos(pos);
  expect(node.nodeType).toBe(3);
  if (node.parentElement === null) throw new Error("the text has no element around it");
  return node.parentElement;
}

for (const kind of ["comment", "suggestion", "ask"] as const) {
  test(`a click on text a wider and a narrower ${kind} both cover names the narrower, whichever was made first`, async () => {
    const innermost: string[] = [];
    for (const first of ["wider", "narrower"] as const) {
      await withMarksEditor(SENTENCE, ({ view }) => {
        const ranges = first === "wider" ? [WIDE, NARROW] : [NARROW, WIDE];
        const [firstId, secondId] = ranges.map((range) => mark(view, kind, range));
        const [wide, narrow] = first === "wider" ? [firstId, secondId] : [secondId, firstId];
        const target = clickTarget(view, IN_BROWN);
        innermost.push(
          target.closest("[data-id]")?.getAttribute("data-id") === wide ? "wider" : "narrower"
        );

        expect(markIdAt(view, target)).toBe(narrow);
        expect(markIdAt(view, clickTarget(view, 7))).toBe(wide);
      });
    }
    expect([...innermost].sort()).toEqual(["narrower", "wider"]);
  });
}

test("of two marks over the same text, a click names the innermost span's", async () => {
  await withMarksEditor(SENTENCE, ({ view }) => {
    const ids = [mark(view, "comment", NARROW), mark(view, "ask", NARROW)];
    const target = clickTarget(view, IN_BROWN);
    const inner = target.closest("[data-id]")?.getAttribute("data-id");
    expect(ids).toContain(inner ?? "");

    expect(markIdAt(view, target)).toBe(inner ?? "");
  });
});

test("a comment over a column is as wide as its cells' text, not as all that stands between them", async () => {
  const long = "a cell of many more words";
  await withMarksEditor(
    `| a1 | b1 |\n| --- | --- |\n| a2 | ${long} |\n| a3 | b3 |`,
    ({ handle, view }) => {
      const { doc } = view.state;
      const row = mark(view, "comment", {
        from: endOfText(doc, "a2") - 2,
        to: endOfText(doc, long),
      });
      selectCells(view, cellHolding(doc, "a1"), cellHolding(doc, "a3"));
      expect(handle.commentOnSelection()).toBe(true);
      const column = clickTarget(view, endOfText(doc, "a1") - 1)
        .closest("[data-id]")
        ?.getAttribute("data-id");
      expect(column).toBeString();
      expect(column).not.toBe(row);

      expect(markIdAt(view, clickTarget(view, endOfText(doc, "a2") - 1))).toBe(column ?? null);
      expect(markIdAt(view, clickTarget(view, endOfText(doc, long) - 1))).toBe(row);
    }
  );
});
