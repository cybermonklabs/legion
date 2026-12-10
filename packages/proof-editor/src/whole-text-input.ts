import { customInputRulesKey } from "@milkdown/kit/prose";
import { Mark, type Node, type Schema } from "@milkdown/kit/prose/model";
import {
  type EditorState,
  Plugin,
  PluginKey,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { cellAround } from "@milkdown/kit/prose/tables";
import { canSplit, Mapping, ReplaceStep, type Step } from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { diffSpans } from "./editor/schema/block-ids-plugin";
import { lineFeedText } from "./line-feeds";
import { docViewOf, isTheDocumentsOwn } from "./progressive-build";

/**
 * Puts in, itself, a text that arrives in one piece and holds a line break, so that every
 * character of it stays and each engine stores the same document; `putWholeText` says what each
 * line break becomes in each text block.
 *
 * An input method's commit, autocorrect, dictation or a browser's insert hands the editor such a
 * text as one `beforeinput` of `insertText`. Left to the browser, each engine edits the page its
 * own way, and ProseMirror reads back what the engine made: Firefox makes the line break a space,
 * WebKit drops a leading one, and Chromium splits the block. So the plugin takes that event, as
 * `./trailing-newline-input.ts` takes another: it offers the text to the `handleTextInput` props,
 * as ProseMirror's own typing does, all but the input rules', since no rule runs on a text that
 * holds a line break (the patch of `@milkdown/prose`, `docs/upstream.md`); when none takes it, it
 * dispatches one transaction that puts the text in, and it prevents the browser's edit.
 *
 * A Chromium input method's composition cannot be prevented: the browser edits the page while it
 * composes, and ProseMirror reads each edit back. A composition whose text holds a line break
 * splits the block there, and those reads can double the words or lose the block after them. So
 * the plugin records every step from the composition's first read, and once ProseMirror has read
 * the commit it takes back the editor's own steps and puts the committed text in, joined to the
 * composition's undo event. A collaborator's change that came in meanwhile stays: the steps taken
 * back are mapped over it, as prosemirror-history maps an undo over remote changes. Where a step
 * taken back no longer applies, the plugin leaves the document as it stands. Chromium can lose
 * such a composition when ProseMirror draws its blocks again, and then commits the text as a plain
 * `insertText` with no `compositionend`; the plugin takes that insert as the commit.
 */

/** A line break as a text holds it: CR LF, CR or LF. Each is one line break. */
const LINE_BREAK = /\r\n|\r|\n/;

/** `lines`, each with `marks`, joined by `lineBreak`, or by a space where it is null. */
function joinedLines(
  schema: Schema,
  lines: readonly string[],
  marks: readonly Mark[],
  lineBreak: Node | null
): Node[] {
  if (lineBreak === null) {
    const text = lines.join(" ");
    return text ? [schema.text(text, marks)] : [];
  }
  const nodes: Node[] = [];
  lines.forEach((line, index) => {
    if (index > 0) nodes.push(lineBreak);
    if (line) nodes.push(schema.text(line, marks));
  });
  return nodes;
}

/**
 * Replaces `from`-`to` of `tr`'s document, two positions in one text block, with `text`, and puts
 * the caret after it. Each line break of `text` (CR LF, CR or LF) becomes what that text block
 * can hold of one:
 * - in a code block, a line feed of the code text;
 * - in a heading, the end of the heading, as Enter ends it: the words after the first line break
 *   go into a new paragraph after the heading, which also takes the heading's words after `to`,
 *   and each later line break is a hard break there;
 * - in a text block inside a table cell, a space, since a cell holds one line;
 * - in any other text block that can hold a hard break, a hard break (`isInline: false`), which
 *   carries no mark, as no inline leaf does (`./editor/schema/leaf-marks.ts`);
 * - in any other text block, a space.
 * Its words take the marks an insert there gives a text: `storedMarks`, else the marks at `from`,
 * or those across the range.
 */
function putWholeText(
  tr: Transaction,
  from: number,
  to: number,
  text: string,
  storedMarks: readonly Mark[] | null
): Transaction {
  const steps = tr.steps.length;
  const { doc } = tr;
  const { schema } = doc.type;
  const { hardbreak, paragraph } = schema.nodes;
  const $from = doc.resolve(from);
  const block = $from.parent;
  const lines = text.split(LINE_BREAK);
  const marks =
    storedMarks ?? (from === to ? $from.marks() : $from.marksAcross(doc.resolve(to))) ?? Mark.none;
  const newParagraph = [{ type: paragraph }];
  if (block.type.spec.code) {
    tr.insertText(lines.join("\n"), from, to);
  } else if (
    block.type.name === "heading" &&
    lines.length > 1 &&
    canSplit(doc, from, 1, newParagraph)
  ) {
    const [first, ...rest] = lines;
    tr.replaceWith(from, to, first ? schema.text(first, marks) : []);
    const end = from + first.length;
    tr.split(end, 1, newParagraph);
    tr.insert(end + 2, joinedLines(schema, rest, marks, hardbreak.create({ isInline: false })));
  } else {
    const index = $from.index();
    const lineBreak =
      cellAround($from) === null && block.canReplaceWith(index, index, hardbreak)
        ? hardbreak.create({ isInline: false })
        : null;
    tr.replaceWith(from, to, joinedLines(schema, lines, marks, lineBreak));
  }
  return tr.setSelection(TextSelection.create(tr.doc, tr.mapping.slice(steps).map(to)));
}

/** A step applied during a composition. */
interface RecordedStep {
  readonly step: Step;
  /** The document the editor's own step applied to, which it is inverted against; null for a
   *  collaborator's change, which stays, and which the steps taken back are mapped over. */
  readonly doc: Node | null;
}

/** Every step applied from a composition's first read on. */
interface Recording {
  /** The composition it belongs to: the token that composition's `compositionstart` made. */
  readonly composition: object;
  /** The value of ProseMirror's `"composition"` meta on that first read. */
  readonly meta: unknown;
  /** The state before that first read. */
  readonly before: Pick<EditorState, "doc" | "selection" | "storedMarks">;
  /** The steps of the first read and of every transaction applied after it, in order. */
  readonly steps: readonly RecordedStep[];
}

const wholeTextInputKey = new PluginKey<Recording | null>("LEGION_WHOLE_TEXT_INPUT");

/**
 * One step that turns `before` into `after`, over the least range that differs (`diffSpans`);
 * null where the two are equal.
 */
function diffStep(before: Node, after: Node): ReplaceStep | null {
  const {
    before: [changed],
    after: [made],
  } = diffSpans(before, after);
  return changed && made
    ? new ReplaceStep(changed.from, changed.to, after.slice(made.from, made.to))
    : null;
}

/**
 * The steps `tr` applied. y-prosemirror applies a collaborator's change as one step that replaces
 * the whole document, over which every position is deleted, so such a change is recorded as the
 * one step over the least range it changed (`diffStep`), or as none where it changed nothing.
 */
function recordedSteps(tr: Transaction): RecordedStep[] {
  if (!isTheDocumentsOwn(tr)) return tr.steps.map((step, index) => ({ doc: tr.docs[index], step }));
  const step = diffStep(tr.before, tr.doc);
  return step === null ? [] : [{ doc: null, step }];
}

/**
 * Takes back the editor's own steps of `recording`, newest first, each inverted and mapped over
 * every step after it, and puts `text` in place of the selection from before the composition,
 * mapped the same way. The text joins the composition's undo event through its `"composition"`
 * meta. Does nothing where a step taken back maps to nothing or no longer applies, where the
 * selection lands across text blocks, or where, with no collaborator's change among the steps,
 * taking them back does not give the document from before the composition.
 *
 * Where no collaborator's change came in, one transaction takes the steps back and puts the text
 * in, and Undo takes back the composition and the repair together. Where one did, the steps go
 * back in a transaction of their own that stays out of the undo history (`addToHistory: false`),
 * and the text goes in after it: prosemirror-history maps the composition's own steps over the
 * collaborator's change, which y-prosemirror applies over the whole document, and drops them, so
 * Undo then takes back the text alone, which gives back the document from before the composition
 * with the collaborator's change kept.
 */
function repair(view: EditorView, recording: Recording, text: string): void {
  const { before, meta, steps } = recording;
  const mapping = new Mapping(steps.map(({ step }) => step.getMap()));
  const tr = view.state.tr;
  for (let index = steps.length - 1; index >= 0; index -= 1) {
    const { doc, step } = steps[index];
    if (doc === null) continue;
    const inverse = step.invert(doc).map(mapping.slice(index + 1));
    if (inverse === null || tr.maybeStep(inverse).failed) return;
    mapping.appendMap(inverse.getMap(), index);
  }
  const theirs = steps.some(({ doc }) => doc === null);
  if (!theirs && !tr.doc.eq(before.doc)) return;
  let from = mapping.map(before.selection.from);
  let to = Math.max(from, mapping.map(before.selection.to, -1));
  const $from = tr.doc.resolve(from);
  if (!$from.parent.isTextblock || !$from.sameParent(tr.doc.resolve(to))) return;
  // Chromium's edits of such a composition can take out of the page a text node ProseMirror still
  // takes as drawn, so a repair written into it would show nowhere and the browser's own text
  // would stay in sight. ProseMirror draws again what lies in the range the composition changed.
  const {
    after: [composed],
  } = diffSpans(before.doc, view.state.doc);
  if (composed) docViewOf(view).markDirty(composed.from, composed.to);
  let insert = tr;
  if (theirs) {
    const unreverted = view.state.doc;
    const reverted = tr.doc;
    view.dispatch(tr.setMeta("addToHistory", false));
    // A plugin may refuse the transaction, which leaves the document as it stands, or append one
    // that changes the document, over which the selection is mapped.
    if (view.state.doc === unreverted) return;
    const moved = diffStep(reverted, view.state.doc)?.getMap();
    if (moved) {
      from = moved.map(from);
      to = Math.max(from, moved.map(to, -1));
    }
    insert = view.state.tr;
  }
  putWholeText(insert, from, to, text, before.storedMarks);
  // ProseMirror's own transaction flag, as the insert of the `beforeinput` path below sets it: the
  // editor keeps the caret in sight on the text the reader has just composed, as a typed key does.
  view.dispatch(insert.setMeta("composition", meta).scrollIntoView());
}

export const wholeTextInputPlugin = $prose(() => {
  // The composition being recorded: the token its `compositionstart` made, until the recording
  // ends. A recording of an earlier composition, one that never ended, carries another token.
  let composition: object | null = null;
  // The composition this plugin ends itself, while the `compositionend` it sends ProseMirror for
  // it is dispatched: this plugin's own handler leaves that event alone.
  let endedHere: object | null = null;
  /** Ends the recording of the composition `ending` a task later and repairs it with `text`, the
   *  text it committed. ProseMirror reads a commit's last edit after its `compositionend`, in a
   *  microtask (`editHandlers.compositionend`), with the composition's meta: the recording goes on
   *  until then, so that read is in it. */
  const commit = (view: EditorView, ending: object, text: string): void => {
    setTimeout(() => {
      if (composition === ending) composition = null;
      if (view.isDestroyed || view.composing) return;
      const recording = wholeTextInputKey.getState(view.state);
      if (recording?.composition === ending) repair(view, recording, text);
    });
  };
  return new Plugin<Recording | null>({
    key: wholeTextInputKey,
    state: {
      init: () => null,
      apply(tr, recording, before) {
        if (composition === null) return null;
        if (recording?.composition === composition) {
          if (!tr.docChanged) return recording;
          return { ...recording, steps: [...recording.steps, ...recordedSteps(tr)] };
        }
        const meta: unknown = tr.getMeta("composition");
        if (meta === undefined) return null;
        const { doc, selection, storedMarks } = before;
        const steps = recordedSteps(tr);
        return { before: { doc, selection, storedMarks }, composition, meta, steps };
      },
    },
    props: {
      handleDOMEvents: {
        beforeinput(view, event) {
          const { data } = event;
          if (event.inputType !== "insertText" || !data || !LINE_BREAK.test(data)) return false;
          if (view.composing) {
            // Chromium loses a composition whose text holds a line break once ProseMirror draws
            // the blocks it split again, and then commits that text as this plain insert, with no
            // `compositionend`: ProseMirror would stay composing, and the browser's edit would put
            // the text in a second time beside the composition's own reads. So, for a composition
            // this plugin records, the insert is its commit: the plugin prevents the browser's
            // edit, repairs the composition as at its end, and sends ProseMirror the
            // `compositionend` the browser did not.
            const ending = composition;
            if (ending === null || wholeTextInputKey.getState(view.state)?.composition !== ending)
              return false;
            event.preventDefault();
            commit(view, ending, data);
            const { ownerDocument } = view.dom;
            const Ended = ownerDocument.defaultView?.CompositionEvent ?? CompositionEvent;
            endedHere = ending;
            try {
              view.dom.dispatchEvent(new Ended("compositionend", { data }));
            } finally {
              endedHere = null;
            }
            return true;
          }
          const { $from, $to, from, to } = view.state.selection;
          if (!$from.parent.isTextblock || !$from.sameParent($to)) return false;
          const { text } = lineFeedText(data);
          const insert = () => putWholeText(view.state.tr, from, to, text, view.state.storedMarks);
          const inputRules = customInputRulesKey.get(view.state)?.props.handleTextInput;
          const handled = view.someProp("handleTextInput", (handle) =>
            handle === inputRules ? undefined : handle(view, from, to, text, insert)
          );
          // ProseMirror's own transaction flag, as `./trailing-newline-input.ts` sets it: applying
          // this insert scrolls the caret's ancestors to keep it in sight, on the text the reader
          // has just put in.
          if (!handled) view.dispatch(insert().scrollIntoView());
          event.preventDefault();
          return true;
        },
        compositionstart() {
          composition = {};
          return false;
        },
        compositionend(view, event) {
          const ending = composition;
          if (ending !== null && ending === endedHere) return false;
          const { data } = event;
          if (ending === null || !data || !LINE_BREAK.test(data)) {
            composition = null;
            return false;
          }
          commit(view, ending, data);
          return false;
        },
      },
    },
  });
});
