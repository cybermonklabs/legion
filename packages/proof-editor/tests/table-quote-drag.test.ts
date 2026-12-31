import { expect, spyOn, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import { CellSelection } from "@milkdown/kit/prose/tables";
import type { EditorView } from "@milkdown/kit/prose/view";
import { serverBlockSchema } from "./block-schema-fixture";
import { withMarksEditor } from "./marks-editor";
import { endOfText, withDomGlobals } from "./paste";

const TABLE =
  "| First | Second |\n| --- | --- |\n| Left amber tail | Right cobalt tail |\n| Lower violet end | Lower green end |\n";
const [FROM, TO] = ["Left amber tail", "Lower violet end"] as const;

function rows(view: EditorView): string[][] {
  return (view.state.doc.firstChild?.children ?? []).map((row) =>
    row.children.map((cell) => cell.textContent)
  );
}

function dragDownTheFirstColumn(view: EditorView): void {
  const places = [FROM, TO].map((words) => endOfText(view.state.doc, words));
  const cells = [FROM, TO].map((words) => {
    const cell = [...view.dom.querySelectorAll("td")].find((one) => one.textContent === words);
    if (cell === undefined) throw new Error(`no cell holds ${words}`);
    return cell;
  });
  const point = spyOn(view, "posAtCoords").mockImplementation(({ left }) => ({
    inside: -1,
    pos: places[left] ?? 0,
  }));
  const boxes = spyOn(window.Range.prototype, "getClientRects").mockReturnValue([
    new window.DOMRect(0, 0, places.length, 1),
  ] as never);
  const mouse = (type: string, at: 0 | 1) =>
    cells[at]?.dispatchEvent(
      new window.MouseEvent(type, { bubbles: true, button: 0, cancelable: true, clientX: at })
    );
  try {
    withDomGlobals(["CSSStyleRule", "Element", "HTMLElement", "NodeFilter"], () => {
      mouse("mousedown", 0);
      mouse("mousemove", 1);
      mouse("mouseup", 1);
    });
  } finally {
    point.mockRestore();
    boxes.mockRestore();
  }
}

test("where a document can be edited, a drag from one cell's words to another's selects the cells, offers no quote and clears only them", async () => {
  await withMarksEditor(
    TABLE,
    ({ press, view }) => {
      dragDownTheFirstColumn(view);
      expect(view.state.selection).toBeInstanceOf(CellSelection);
      expect(view.dom.querySelectorAll(".selectedCell")).toHaveLength(2);
      const quote = [
        ...view.dom.ownerDocument.querySelectorAll<HTMLButtonElement>(
          ".dispatch-action-bar button"
        ),
      ].find((button) => button.textContent?.startsWith("Quote reply"));
      expect(quote?.hidden).toBe(true);

      withDomGlobals(["Element", "HTMLElement"], () => press("Backspace"));
      expect(rows(view)).toEqual([
        ["First", "Second"],
        ["", "Right cobalt tail"],
        ["", "Lower green end"],
      ]);
    },
    { access: "edit", blockSchema: serverBlockSchema, onQuoteReply: () => {} }
  );
});

test.each(["comment", "read"] as const)(
  "where a document allows only %s access, such a drag leaves the browser's selection of words",
  async (access) => {
    await withMarksEditor(
      TABLE,
      ({ view }) => {
        dragDownTheFirstColumn(view);
        expect(view.state.selection).toBeInstanceOf(TextSelection);
        expect(view.dom.querySelectorAll(".selectedCell")).toHaveLength(0);
      },
      { access, blockSchema: serverBlockSchema, onQuoteReply: () => {} }
    );
  }
);
