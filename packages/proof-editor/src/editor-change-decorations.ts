import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import { type EditorState, Plugin, PluginKey } from "@milkdown/kit/prose/state";
import { Decoration, DecorationSet, type EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import {
  type BlockWidget,
  type ChangeDecorations,
  positionAt,
  type TextDecoration,
  type TextRun,
  textRuns,
  topLevelBlocks,
  widgetPlacement,
} from "./display-decorations";

export type { BlockWidget, ChangeDecorations, TextDecoration };

interface ChangeDecorationsState extends ChangeDecorations {
  decorations: DecorationSet;
}

const changeDecorationsKey = new PluginKey<ChangeDecorationsState>(
  "dispatch-editor-change-decorations"
);
const noChangeDecorations: ChangeDecorationsState = {
  text: [],
  widgets: [],
  decorations: DecorationSet.empty,
};

function widgetElement(view: EditorView, widget: BlockWidget, inline: boolean): HTMLElement {
  // A widget drawn inside a block's text stands among that text, where only an inline element
  // belongs; one drawn before a whole block stands among the blocks.
  const element = view.dom.ownerDocument.createElement(inline ? "span" : "div");
  element.className = widget.className;
  element.textContent = widget.text;
  // The widget is drawn beside the document, not in it: a caret must not walk into it and a
  // redraw must not read it back as content.
  element.setAttribute("contenteditable", "false");
  return element;
}

/** The set the entries draw over `doc`. An entry naming a block the document does not hold, or
 *  offsets its text does not reach, names nothing to draw and is dropped; a widget naming a
 *  block that holds no text at all is drawn before that block instead (`widgetPlacement`).
 *
 *  Each block's inline content is walked once for the whole set, however many entries and
 *  widgets name it: a rewritten paragraph carries an entry for every run of words it gained and
 *  a widget for every run it lost, and the set is rebuilt on every change of the document. */
function changeDecorations(doc: ProseMirrorNode, value: ChangeDecorations): DecorationSet {
  if (value.text.length === 0 && value.widgets.length === 0) return DecorationSet.empty;
  const blocks = topLevelBlocks(doc);
  const walked = new Map<number, readonly TextRun[]>();
  const runsOf = (blockIndex: number): readonly TextRun[] => {
    const cached = walked.get(blockIndex);
    if (cached !== undefined) return cached;
    const runs = textRuns(blocks[blockIndex]);
    walked.set(blockIndex, runs);
    return runs;
  };
  const decorations: Decoration[] = [];
  for (const entry of value.text) {
    const block = blocks[entry.blockIndex];
    if (block === undefined) continue;
    if (entry.range === undefined) {
      const to = block.start + block.node.nodeSize;
      decorations.push(Decoration.node(block.start, to, { class: entry.className }));
      continue;
    }
    const runs = runsOf(entry.blockIndex);
    const from = positionAt(runs, entry.range.from, "from");
    const to = positionAt(runs, entry.range.to, "to");
    if (from === undefined || to === undefined || from >= to) continue;
    decorations.push(Decoration.inline(from, to, { class: entry.className }));
  }
  for (const widget of value.widgets) {
    const placement = widgetPlacement(doc, blocks, widget, runsOf);
    if (placement === undefined) continue;
    const { inline, position } = placement;
    decorations.push(
      Decoration.widget(position, (view) => widgetElement(view, widget, inline), {
        ignoreSelection: true,
        side: -1,
      })
    );
  }
  return DecorationSet.create(doc, decorations);
}

/**
 * Presentation-only marks a host draws over a read-only document: the runs of text a change
 * touched, and the text it removed - a whole block, or a run of words inside one - drawn where it
 * stood. A host that writes classes into mark or block DOM makes ProseMirror read that DOM back
 * as a document edit, so these classes are decorations computed from editor state.
 *
 * The entries name a block by its index among the document's top-level blocks, a run by character
 * offsets into that block's text and a widget by the offset it stands at, so a host computes them
 * from text alone and never from document positions. The editor this serves is read-only and
 * `setMarkdown` replaces its whole document, so a document change recomputes the set from the
 * entries rather than mapping positions that no longer name the same text.
 */
export const editorChangeDecorationsPlugin = $prose(
  () =>
    new Plugin<ChangeDecorationsState>({
      key: changeDecorationsKey,
      state: {
        init: () => noChangeDecorations,
        apply(transaction, value) {
          const change = transaction.getMeta(changeDecorationsKey) as ChangeDecorations | undefined;
          if (change === undefined) {
            if (!transaction.docChanged) return value;
            if (value.text.length === 0 && value.widgets.length === 0) return value;
            return { ...value, decorations: changeDecorations(transaction.doc, value) };
          }
          return { ...change, decorations: changeDecorations(transaction.doc, change) };
        },
      },
      props: {
        decorations: (state: EditorState) =>
          (changeDecorationsKey.getState(state) ?? noChangeDecorations).decorations,
      },
    })
);

/** Draws `decorations` over and beside the document, in place of whatever was drawn before. An
 *  empty set draws nothing. */
export function setChangeDecorations(view: EditorView, decorations: ChangeDecorations): void {
  // A host writes its change decorations from an effect, which can run after the effect that
  // tore this editor down (INFRA-2409).
  if (view.isDestroyed) return;
  view.dispatch(
    view.state.tr.setMeta(changeDecorationsKey, decorations).setMeta("addToHistory", false)
  );
}
