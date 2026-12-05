// shift-enter.ts: the editor's answer to the question `shift-enter`, kept apart from engine.ts so
// that differential.ts, which imports engine.ts for its markdown reader, does not load the whole
// browser editor, happy-dom and the harness with it.
import { setBlockIdGenerator } from "../../../../../proof-editor/src/editor/schema/block-ids";
import { select, withMarksEditor } from "../../../../../proof-editor/tests/marks-editor";
import { countedBlockId } from "./engine.ts";

/**
 * The update the browser editor's Y.Doc holds after one Shift-Enter at the end of a textblock, as
 * a base64 string. `input` is the JSON of `{ markdown, at }`: the editor proof-editor's headless
 * harness builds (tests/marks-editor.ts's withMarksEditor, the whole stack and its collab
 * binding) opens the markdown, puts the caret at the end of its first or last textblock (`at`),
 * and presses Shift-Enter as a person does (the harness's press, which offers the keydown to every
 * plugin's handleKeyDown). The binding writes each transaction to the Y.Doc as it is dispatched,
 * so the update holds what the keydown left. It throws unless that textblock then ends in a hard
 * break, since the update would not hold the tree it is asked for. The Y.Doc's client and the
 * blocks' ids are fixed, so the same input gives the same bytes on every run.
 */
export async function shiftEnterUpdate(input: string): Promise<string> {
  const { markdown, at } = JSON.parse(input) as { markdown: string; at: "first" | "last" };
  let blockNumber = 0;
  setBlockIdGenerator(() => countedBlockId(++blockNumber));
  try {
    let update: Uint8Array | undefined;
    await withMarksEditor(
      markdown,
      (editor) => {
        const { view } = editor;
        const ends: number[] = [];
        view.state.doc.descendants((node, position) => {
          if (node.isTextblock) ends.push(position + node.nodeSize - 1);
          return !node.isTextblock;
        });
        const end = at === "first" ? ends[0] : ends[ends.length - 1];
        if (end === undefined) throw new Error(`no textblock in ${JSON.stringify(markdown)}`);
        select(view, end);
        editor.press("Shift-Enter");
        const block = view.state.doc.resolve(view.state.selection.from).parent;
        if (block.lastChild?.type.name !== "hardbreak") {
          throw new Error(
            `Shift-Enter left ${JSON.stringify(block.toJSON())}, with no hard break at its end`
          );
        }
        update = editor.update();
      },
      { clientID: 1 }
    );
    if (update === undefined) throw new Error("the harness ran no edit");
    return Buffer.from(update).toString("base64");
  } finally {
    setBlockIdGenerator(null);
  }
}
