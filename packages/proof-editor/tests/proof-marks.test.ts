import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import type { MarkAction, ProofEditorHandle } from "../src/lib";
import { withMarksEditor } from "./marks-editor";

const SENTENCE = "The quick brown fox";
const RANGE = { from: 5, to: 16 };

function select(view: EditorView, from: number, to: number): void {
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
}

function type(view: EditorView, at: number, text: string): boolean {
  select(view, at, at);
  const insert = () => view.state.tr.insertText(text, at, at);
  const taken =
    view.someProp("handleTextInput", (handleTextInput) =>
      handleTextInput(view, at, at, text, insert)
    ) ?? false;
  if (!taken) view.dispatch(insert());
  return taken;
}

function recordMarks(view: EditorView): string[] {
  const names: string[] = [];
  view.state.doc.descendants((node) => {
    for (const mark of node.marks) {
      if (["dispatchAsk", "proofComment", "proofSuggestion"].includes(mark.type.name)) {
        names.push(mark.type.name);
      }
    }
    return true;
  });
  return names;
}

function offered(view: EditorView, handle: ProofEditorHandle) {
  const document = view.dom.ownerDocument;
  const bar = document.querySelector<HTMLElement>(".dispatch-action-bar");
  select(view, RANGE.from, RANGE.to);
  const buttons = [...(bar?.querySelectorAll("button") ?? [])].map((button) => button.textContent);
  const barShown = bar !== null && bar.style.display !== "none";
  const commented = handle.commentOnSelection();
  const marks = recordMarks(view);
  type(view, view.state.doc.content.size - 1, " ok");
  const authored = handle.getMarkdown().includes('data-proof="authored"');
  return { authored, barShown, buttons, commented, marks };
}

test("an editor built with proofMarks off offers no mark action and writes no mark of its own", async () => {
  const actions: MarkAction[] = [];
  await withMarksEditor(
    SENTENCE,
    ({ handle, view }) => {
      expect(view.editable).toBe(true);
      expect(offered(view, handle)).toEqual({
        authored: false,
        barShown: false,
        buttons: [],
        commented: false,
        marks: [],
      });
      expect(view.dom.ownerDocument.querySelector(".dispatch-action-bar")).toBeNull();
      expect(handle.getMarkdown()).toBe(`${SENTENCE} ok\n`);
      expect(actions).toEqual([]);
    },
    { onMarkAction: (action) => void actions.push(action), proofMarks: false }
  );
});

test("an editor built without the setting still offers every mark action and records authorship", async () => {
  const actions: MarkAction[] = [];
  await withMarksEditor(
    SENTENCE,
    ({ handle, view }) => {
      expect(offered(view, handle)).toEqual({
        authored: true,
        barShown: true,
        buttons: ["Comment", "Suggest", "Ask"],
        commented: true,
        marks: ["proofComment"],
      });
      expect(view.state.doc.textContent).toBe(`${SENTENCE} ok`);
      expect(actions).toMatchObject([{ kind: "comment", quote: "quick brown" }]);
    },
    { onMarkAction: (action) => void actions.push(action) }
  );
});
