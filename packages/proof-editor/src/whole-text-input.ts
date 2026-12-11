import { customInputRulesKey } from "@milkdown/kit/prose";
import { baseKeymap, chainCommands } from "@milkdown/kit/prose/commands";
import { closeHistory, undoNoScroll } from "@milkdown/kit/prose/history";
import { type Fragment, Mark, type Node, Slice } from "@milkdown/kit/prose/model";
import { splitListItem } from "@milkdown/kit/prose/schema-list";
import {
  AllSelection,
  EditorState,
  NodeSelection,
  Plugin,
  PluginKey,
  Selection,
  TextSelection,
  type Transaction,
} from "@milkdown/kit/prose/state";
import { cellAround } from "@milkdown/kit/prose/tables";
import {
  AddMarkStep,
  AttrStep,
  liftTarget,
  type Mappable,
  Mapping,
  RemoveMarkStep,
  ReplaceAroundStep,
  ReplaceStep,
  type Step,
} from "@milkdown/kit/prose/transform";
import type { EditorView } from "@milkdown/kit/prose/view";
import { $prose } from "@milkdown/kit/utils";
import { markAsTyped } from "./authored-tracker";
import { composedTextPlugin } from "./composed-text";
import { diffSpans } from "./editor/schema/block-ids-plugin";
import { lineFeedText } from "./line-feeds";
import {
  diffStep,
  historyKeeps,
  holdLocalCompositionStep,
  type LocalCompositionStep,
  NO_WRITES,
} from "./local-composition-step";
import { docViewOf, domObserverOf, isTheDocumentsOwn } from "./progressive-build";
import { type CompositionStep, holdCompositionStep, separateUndoStep } from "./shared-undo";

/**
 * Puts in, itself, a text that arrives in one piece and holds a line break, so that every
 * character of it stays and each engine stores the same document; `putWholeText` and
 * `putLineBreak` say what each line break becomes where it lands: a hard break in a paragraph
 * where words of that paragraph follow it, a line feed in a code block, a space in a table cell,
 * and what Enter does where Markdown holds no line break, in a heading and at the end of a
 * paragraph.
 *
 * An input method's commit, autocorrect, dictation or a browser's insert hands the editor such a
 * text as one `beforeinput` of `insertText`. Left to the browser, each engine edits the page its
 * own way, and ProseMirror reads back what the engine made: Firefox makes the line break a space,
 * WebKit drops a leading one, and Chromium splits the block. So the plugin takes that event, as
 * `./trailing-newline-input.ts` takes another: it offers the text to the `handleTextInput` props,
 * as ProseMirror's own typing does, all but the input rules', since no rule runs on a text that
 * holds a line break (the patch of `@milkdown/prose`, `docs/upstream.md`); when none takes it, it
 * dispatches one transaction that puts the text in, and it prevents the browser's edit. Over a
 * selection that runs across text blocks, or over the whole document, that transaction deletes the
 * selection first and puts the text in where the deletion leaves the caret. Each character it puts
 * in carries the authorship mark a typed character carries (`markAsTyped`), and a hard break none:
 * `./authored-tracker.ts` marks a keystroke's text only where that text stands as it was typed, in
 * one text block, and a line break that does what Enter does splits the text across blocks.
 *
 * A Chromium input method's composition cannot be prevented: the browser edits the page while it
 * composes, and ProseMirror reads each edit back. A composition whose text holds a line break
 * splits the block there, and those reads can double the words or lose the block after them. So
 * the plugin records every step from the first change after `compositionstart`, and once
 * ProseMirror has read the commit it takes back the editor's own steps and puts the committed
 * text in as it puts an inserted text in, authorship mark included, joined to the composition's
 * undo event. A collaborator's change that came in meanwhile stays: the steps taken back are
 * mapped over it, as prosemirror-history maps an undo over remote changes, and what the
 * collaborator put in inside the range a step taken back changes goes back in, so that every
 * character they put in stays, under its marks. Their words before the composition's, and those
 * after all of its words, stay where they are. Their words among the composition's own have no
 * place in the committed text, so they stand where the composition stood, and the committed text
 * goes in after them. A write of the editor's host made meanwhile, such as an upload's answer,
 * stays as a collaborator's change does (`asTheHost`), and what a collaborator put in inside such a
 * write stays where they put it (`repair`). A DOM read triggered by a host call, such as Define
 * (`defineSelection`), still belongs to the reader: the view's DOM observer reads outside the
 * outer host scope (`asTheReader`), so the repair takes back the composition's pending edits along
 * with its other reads.
 * A composition that held a line break at one of its updates and ends with no text, as when the
 * person cancels it, is taken back the same way, and no text goes in: what the composition replaced
 * comes back, with what a collaborator put in meanwhile, and nothing else changes. The cancel
 * leaves nothing for Undo to take back, so the next Undo takes back the edit before it.
 * Where a step taken back no longer applies, the plugin leaves the document as it stands.
 * Chromium can lose such a composition when ProseMirror draws its blocks again. It then commits
 * the text as a plain `insertText` with no `compositionend`, which the plugin takes as the commit;
 * or, while the composition still grows, it starts the composition again with no `compositionend`
 * for the one it lost, and the plugin's recording goes on through it. The commit of a lost
 * composition that held a line break carries its line break: a plain insert of a text with none
 * during such a composition that Chromium never started again, as an emoji picker or dictation
 * sends, commits the composition's last update first and then goes in at the caret through the
 * input rules, as the same insert a task later does. A cancel of a composition it lost sends no
 * event at all, and the Escape the person then presses reaches the editor as a key the browser
 * marks as no part of a composition (`isComposing` false) while ProseMirror still
 * composes: the plugin takes that Escape as the cancel, and no handler of the editor after it, nor
 * any listener on the page the key would bubble up to, gets it. An Escape the browser marks as
 * part of a composition, one it still holds, stays the browser's. Another key outside the
 * composition, other than a lone modifier or a dead key, commits its last update first, and so does
 * an edit the browser marks as no part of a composition, other than an insert or a clipboard/drag
 * edit. A paste, cut or drop and its browser input commit nothing: Chromium can still hold the
 * composition after a press and commit it itself, which a commit first would double. Their changes
 * stay as separate Undo steps. A replacement inside the composed range goes in after the repaired
 * text, from the act's own steps, at the same place in the committed text, so the repair never
 * restores characters the act removed, even where the commit differs from the last update
 * (`keepTheAct`, `actChange`). A press commits nothing, since nothing tells whether the browser
 * still holds the composition: Chromium commits one it holds itself, with its `compositionend`,
 * and ProseMirror stops composing at the press either way, so the key after the press commits one
 * Chromium lost, and where no key comes, the editable's blur does, a task later, where no end of
 * the browser's has reached the plugin by then (`endAtTheBlur`). The repair runs before keys and
 * the browser's other outside acts, at the page's selection. Each end outside the composed range
 * maps over the repair; each inside it uses its offset in the committed text where that offset can
 * be found (`endBeforeAnAct`). A new native composition after a press, or one that starts while
 * the end of the composition before it waits, instead defers the repair until its end, outside act
 * or blur: redrawing its paragraph at its start would lose its native anchor. Its reads are taken
 * back then, and its committed text goes at its original selection, mapped over the transactions
 * the repair applied, or at the same place in a committed text its selection lay in, as a
 * separate, newer Undo step.
 * The insert of a key that commits a dropped composition still runs no input rule, as when
 * ProseMirror read it while composing; later keys, an insert with no key, and an insert that comes
 * in a later task run the rules normally. The repair alone runs the composed text's whole-match
 * rules.
 * In an editor with shared Undo, whose history Yjs groups by time, every composition opens a step
 * of its own there, apart from the edit before it however soon it follows (`holdCompositionStep`).
 * However long the person pauses, the reads of a composition that needs no repair are that one
 * step, and so are a committed composition's reads and its repair. Where a collaborator's change
 * came in, the reads and the step that takes them back leave no step of their own, and the
 * committed text goes in as a step of its own; a cancelled composition leaves no step of its own
 * either (`repair` says why).
 * A host write that adds history keeps its own step below the composition's. Shared Undo marks
 * and excludes the host's items from the hold's join and fold. Local Undo closes history around
 * the host's writes and rebuilds interleaved events on a scratch state (`holdLocalCompositionStep`).
 * A repair rebuilds after reverting the reads, using the saved history and the settled document:
 * its broad replacement must not map the host's Undo steps away. Only history metadata is
 * published, so the live document and selection see no temporary Undos or replays.
 * A host write that changes the blocks the composition reads into, as a callout a host menu
 * inserts at the caret does, cannot stay as a collaborator's change: it splits the composition's
 * own blocks, and Chromium starts the composition again after it and writes its words there once
 * more. The repair takes that write back with the reads, puts it in again over the document from
 * before the composition, as an Undo step of its own, and puts the composed text in once, as the
 * next. Any composition Chromium started again is repaired, whatever its text: a text of one line
 * goes in through the input rules, which keep the rule's change in the text's Undo step.
 * A host write that ends ProseMirror's composition with no `compositionend`, as a reference pick's
 * stored marks do, ends the recording as the write returns: the composition's reads become one
 * Undo step below the write's, which stays open for the next key. A multiline composition, or one
 * Chromium started again, is repaired then with the text of its last update, and the write goes
 * in again over that text, as the newest Undo step.
 * A composition's end waits for ProseMirror's read of its last edit, which ProseMirror makes after
 * its `compositionend`, in a microtask: its repair, or for a composition that needs none the end of
 * its step, comes a task later, or right before the next act of the reader's on the editable where
 * that comes first - another composition, a key, a press of the mouse, an edit the browser makes,
 * a paste, a cut or a drop. The plugin then has ProseMirror read the page first, so that the
 * composition's last edit is in its recording and in its step, and the act goes in after the
 * repair, none of it in the composition. ProseMirror reads the page before every new composition,
 * whether or not an end waits, and before the composition's recording and its step begin: an edit
 * of the reader's made before it that ProseMirror has not read yet goes in apart from it, and its
 * repair keeps that edit.
 */

/** A line break as a text holds it: CR LF, CR or LF. Each is one line break. */
const LINE_BREAK = /\r\n|\r|\n/;

/**
 * Enter at `pos`, a position in a text block of `tr`'s document, as the editor's own Enter there
 * makes it: in a block whose parent is a list item, `splitListItem`, which `./list-tab.ts` runs for
 * Enter there, and where it declines, as on an empty last item, the keymap's Enter after it; elsewhere
 * that Enter, the base keymap's (`baseKeymap.Enter`, which Milkdown installs unchanged). The base
 * Enter lifts an empty block out of its list item or quote (`liftEmptyBlock`) and otherwise splits
 * the block, so a heading split in its middle stays two headings and a block's end starts a
 * paragraph. Appends its steps to `tr` and answers the caret after it, or null where it declines.
 */
function enterAt(tr: Transaction, pos: number): number | null {
  const state = EditorState.create({ doc: tr.doc, selection: TextSelection.create(tr.doc, pos) });
  const $pos = state.selection.$from;
  const itemType = state.schema.nodes.list_item;
  const inItem = itemType !== undefined && $pos.depth > 0 && $pos.node(-1).type === itemType;
  const enter = inItem
    ? chainCommands(splitListItem(itemType), baseKeymap.Enter)
    : baseKeymap.Enter;
  let made: Transaction | null = null;
  if (!enter(state, (entered) => (made = entered)) || made === null) return null;
  const { steps, selection } = made as Transaction;
  for (const step of steps) tr.step(step);
  return selection.from;
}

/**
 * Puts one line break at `pos`, a position in a text block of `tr`'s document, as that place can
 * hold one, and answers the caret after it. `wordsFollow` says whether more words of the text come
 * after this line break.
 * - In a text block inside a table cell, a space, since a cell holds one line.
 * - In a heading, Enter, since Markdown holds no line break in a heading.
 * - In any other text block, a hard break (`isInline: false`) where words of the block follow it,
 *   from the text or after `pos`; a hard break carries no mark, as no inline leaf does
 *   (`./editor/schema/leaf-marks.ts`). Where nothing of the block follows it, Enter, since
 *   CommonMark reads a hard break at the end of a paragraph as no break. Where the block holds no
 *   hard break, a space.
 * A space stands for a character the person put in, so it takes `marks` and the authorship mark a
 * typed character carries in `state`'s editor (`markAsTyped`), as the text's words do.
 */
function putLineBreak(
  state: EditorState,
  tr: Transaction,
  pos: number,
  wordsFollow: boolean,
  marks: readonly Mark[]
): number {
  const $pos = tr.doc.resolve(pos);
  const block = $pos.parent;
  const { hardbreak } = tr.doc.type.schema.nodes;
  const space = (): number => {
    tr.insert(pos, tr.doc.type.schema.text(" ", marks));
    markAsTyped(state, tr, pos, pos + 1);
    return pos + 1;
  };
  if (cellAround($pos) !== null) return space();
  const follows = wordsFollow || $pos.parentOffset < block.content.size;
  if (block.type.name !== "heading" && follows) {
    const index = $pos.index();
    if (!block.canReplaceWith(index, index, hardbreak)) return space();
    tr.insert(pos, hardbreak.create({ isInline: false }));
    return pos + 1;
  }
  return enterAt(tr, pos) ?? space();
}

/**
 * Replaces `from`-`to` of `tr`'s document, two positions in one text block, with `text`, and puts
 * the caret after it. In a code block each line break of `text` (CR LF, CR or LF) is a line feed of
 * the code text; elsewhere each is what `putLineBreak` makes of it where it lands. Its words take
 * the marks an insert there gives a text: `storedMarks`, else the marks at `from`, or those across
 * the range. Each of its characters also carries the authorship mark a typed character carries in
 * `state`'s editor, the editor `tr` starts from (`markAsTyped`): `./authored-tracker.ts` marks a
 * keystroke's text only where it stands in one text block as it was typed, and a line break that
 * becomes a space, or does what Enter does, leaves it standing otherwise.
 */
function putWholeText(
  state: EditorState,
  tr: Transaction,
  from: number,
  to: number,
  text: string,
  storedMarks: readonly Mark[] | null
): Transaction {
  const { doc } = tr;
  const { schema } = doc.type;
  const $from = doc.resolve(from);
  const lines = text.split(LINE_BREAK);
  const marks =
    storedMarks ?? (from === to ? $from.marks() : $from.marksAcross(doc.resolve(to))) ?? Mark.none;
  if ($from.parent.type.spec.code) {
    const code = lines.join("\n");
    tr.insertText(code, from, to);
    markAsTyped(state, tr, from, from + code.length);
    return tr.setSelection(TextSelection.create(tr.doc, from + code.length));
  }
  const [first, ...rest] = lines;
  tr.replaceWith(from, to, first ? schema.text(first, marks) : []);
  if (first) markAsTyped(state, tr, from, from + first.length);
  let caret = from + first.length;
  // The index in `rest` of the last line that holds words, -1 where none does: words follow each
  // line break up to the one before that line.
  let lastWords = rest.length - 1;
  while (lastWords >= 0 && !rest[lastWords]) lastWords -= 1;
  rest.forEach((line, index) => {
    caret = putLineBreak(state, tr, caret, index <= lastWords, marks);
    if (!line) return;
    tr.insert(caret, schema.text(line, marks));
    markAsTyped(state, tr, caret, caret + line.length);
    caret += line.length;
  });
  return tr.setSelection(TextSelection.create(tr.doc, caret));
}

/**
 * Whether `putOver` takes the place of `selection`: one inside a text block, a text selection that
 * runs across text blocks, or the whole document (`AllSelection`, the editor's select-all).
 */
function canPutOver(selection: Selection): boolean {
  const { $from, $to } = selection;
  if (selection instanceof AllSelection) return true;
  if ($from.sameParent($to)) return $from.parent.isTextblock;
  return selection instanceof TextSelection;
}

/**
 * Puts `text` in place of `from`-`to` of `tr`'s document, as `putWholeText` does in `state`'s
 * editor. A range that runs across text blocks, or the whole document (`all`), is deleted first, as
 * the browser's own edit deletes a selection, and the text goes in where the deletion leaves the
 * caret: the blocks the range ran across become one, which holds the text.
 */
function putOver(
  state: EditorState,
  tr: Transaction,
  from: number,
  to: number,
  all: boolean,
  text: string,
  storedMarks: readonly Mark[] | null
): Transaction {
  if (!all && tr.doc.resolve(from).sameParent(tr.doc.resolve(to)))
    return putWholeText(state, tr, from, to, text, storedMarks);
  tr.setSelection(all ? new AllSelection(tr.doc) : TextSelection.create(tr.doc, from, to));
  tr.deleteSelection();
  const at = tr.selection.from;
  return putWholeText(state, tr, at, at, text, storedMarks);
}

/** A step applied during a composition. */
interface RecordedStep {
  readonly step: Step;
  /** The document the editor's own step applied to, which it is inverted against; null for a
   *  collaborator's change, which stays, and which the steps taken back are mapped over. */
  readonly doc: Node | null;
  /** Whether prosemirror-history keeps an undo step for the editor's own step (`historyKeeps`).
   *  False for a collaborator's change. */
  readonly undoable: boolean;
  /** The write of the host's the step belongs to (`asTheHost`), for a step of the host's the
   *  repair takes back with the composition's own (`repair`). */
  readonly write?: number;
}

/** A change applied during a composition that stays, a collaborator's or a write of the editor's
 *  host (`asTheHost`), as the document before it and the one it made: `resolvedSteps` reads its
 *  steps (`theirChanges`) only where a repair needs them. */
interface TheirChange {
  readonly before: Node;
  readonly after: Node;
}

/** A write of the editor's host made during a composition (`asTheHost`): a change that stays, as a
 *  collaborator's does, unless the repair takes it back with the composition's own steps and puts
 *  it in again (`repair`), for which it keeps its steps (`own`) and the write they belong to, one
 *  for each outermost call of `asTheHost`, its appended transactions with it. */
interface HostChange extends TheirChange {
  readonly write: number;
  readonly own: readonly RecordedStep[];
  readonly selection: Selection;
  /** Whether ProseMirror appended the transaction to another (`appendedTransaction`). */
  readonly appended: boolean;
}

/** A composition the plugin records, made at its `compositionstart`. */
interface Composition {
  /** Its own step of the editor's shared history (`holdCompositionStep`), which its end joins or
   *  folds; null in an editor whose Undo is ProseMirror history's. */
  readonly step: CompositionStep | null;
  /** Its place in the editor's own history (`holdLocalCompositionStep`), settled after the reads
   *  are reverted or at an end that needs no repair; null in an editor with shared Undo. */
  readonly history: LocalCompositionStep | null;
}

/** Every step applied from the first change after a composition's `compositionstart` on. */
interface Recording {
  /** The composition it belongs to. */
  readonly composition: Composition;
  /** The value of ProseMirror's newest `"composition"` meta, which joins the repair to the
   *  composition's undo event; undefined until a recorded transaction carries one. */
  readonly meta: unknown;
  /** The state before the first transaction that changed the document after `compositionstart`. */
  readonly before: Pick<EditorState, "doc" | "selection" | "storedMarks">;
  /** The steps of that transaction and of every transaction applied after it, in order, each
   *  collaborator's change among them as the documents it changed (`TheirChange`). */
  readonly steps: readonly RecordedChange[];
}

/** An edit made on the displayed reads that must go after the repaired text. A clipboard edit
 * keeps its actual replacement; a new native composition keeps its own committed text and place.
 * Its reads stay recorded until that composition ends, so no redraw removes its native anchor. */
interface FollowingWrite {
  readonly before: Recording["before"];
  readonly index: number;
  readonly range: Span | null;
  readonly originalText: string;
  readonly write: number;
  /** For a new composition, the text it commits, empty for a cancel; null for a kept act. */
  text: string | null;
  /** For a new composition, the text of its last update, which its reads show. */
  update: string;
}

type RecordedChange = RecordedStep | TheirChange | HostChange;

const wholeTextInputKey = new PluginKey<Recording | null>("LEGION_WHOLE_TEXT_INPUT");

/** The meta key of the transaction that takes a composition's reads back in one step
 *  (`revertStep`): the mapping of the steps that took them back one by one, from the same
 *  document to the same one, which the plugin maps a caret over in that step's place
 *  (`endBeforeAnAct`). */
const takenBackKey = new PluginKey<Mapping>("LEGION_WHOLE_TEXT_INPUT_TAKEN_BACK");

/**
 * The range each of the editor's own steps of `steps` that prosemirror-history keeps put in,
 * mapped over the recorded steps after it (`mapping`, whose first maps are the recorded steps'):
 * its start after what another step puts in at it and its end before. Answers every such range in
 * order, one that holds no position too, as where a later step took the range out or the step put
 * nothing in; the start of such a range can map after its end.
 */
function ownRanges(steps: readonly RecordedStep[], mapping: Mapping): Span[] {
  const own: Span[] = [];
  steps.forEach(({ step, undoable }, index) => {
    if (!undoable) return;
    const later = mapping.slice(index + 1, steps.length);
    step.getMap().forEach((_oldStart, _oldEnd, newStart, newEnd) => {
      own.push({ from: later.map(newStart, 1), to: later.map(newEnd, -1) });
    });
  });
  return own;
}

/**
 * One step that turns `before`, the document as it stands, into `after`, the document with the
 * editor's own steps taken back: it puts what `after` holds in place of the least range that holds
 * the range that differs (`diffSpans`) and, with a position to spare on each side, each range of
 * `own`, the range each of the editor's own steps that prosemirror-history keeps put in
 * (`ownRanges`). The step deletes both ends of the undo step of each of those steps that lies
 * inside the document, so prosemirror-history, mapping those undo steps over it, drops them, and
 * the Undo that then takes the composition's undo event off the history (`repair`) changes nothing
 * for them. Null where the two documents are equal.
 */
function revertStep(before: Node, after: Node, own: readonly Span[]): ReplaceStep | null {
  const {
    before: [changed],
    after: [made],
  } = diffSpans(before, after);
  if (!changed || !made) return null;
  let from = changed.from;
  let to = changed.to;
  for (const range of own) {
    from = Math.min(from, range.from - 1);
    to = Math.max(to, range.to + 1);
  }
  from = Math.max(0, from);
  to = Math.min(before.content.size, to);
  return new ReplaceStep(from, to, after.slice(from, to - changed.to + made.to));
}

/**
 * A position of a document as `diffTokens` compares it: a character under its marks, a leaf, the
 * start of any other node, or the end of one.
 */
type Token =
  | { readonly code: number; readonly marks: readonly Mark[] }
  | { readonly leaf: Node }
  | { readonly start: Node }
  | { readonly end: Node };

/**
 * Whether two tokens are the same: characters by their code, and by their marks where `marks` says
 * so, leaves by their type and attributes, and those marks, and the start and the end of a node by
 * its type alone, since a change of its attributes moves no position. The editor marks the text a
 * person types as theirs, so under `marks` a character one person wrote is never the same as one
 * another wrote.
 */
function sameToken(one: Token, other: Token, marks: boolean): boolean {
  if ("code" in one)
    return (
      "code" in other && one.code === other.code && (!marks || Mark.sameSet(one.marks, other.marks))
    );
  if ("leaf" in one) {
    if (!("leaf" in other)) return false;
    const { leaf } = other;
    return one.leaf.hasMarkup(leaf.type, leaf.attrs, marks ? leaf.marks : one.leaf.marks);
  }
  if ("start" in one) return "start" in other && one.start.type === other.start.type;
  return "end" in other && one.end.type === other.end.type;
}

/** Appends to `into` the token of each position of `fragment` from `from` to `to`, in order. */
function tokensOf(fragment: Fragment, from: number, to: number, into: Token[]): Token[] {
  fragment.forEach((child, offset) => {
    const end = offset + child.nodeSize;
    const start = Math.max(offset, from);
    const stop = Math.min(end, to);
    if (start >= stop) return;
    if (child.isText) {
      const text = child.text ?? "";
      for (let at = start; at < stop; at += 1)
        into.push({ code: text.charCodeAt(at - offset), marks: child.marks });
    } else if (child.isLeaf) {
      into.push({ leaf: child });
    } else {
      if (start === offset) into.push({ start: child });
      const inside = offset + 1;
      tokensOf(
        child.content,
        Math.max(start, inside) - inside,
        Math.min(stop, end - 1) - inside,
        into
      );
      if (stop === end) into.push({ end: child });
    }
  });
  return into;
}

/** A change `diffTokens` finds: tokens `fromA`-`toA` of the old ones, in place of which it puts
 *  tokens `fromB`-`toB` of the new ones. */
interface Edit {
  readonly fromA: number;
  readonly toA: number;
  readonly fromB: number;
  readonly toB: number;
}

/** Appends `edit` to `into`, joined to the last change there where the two touch. */
function addEdit(into: Edit[], edit: Edit): void {
  const last = into.at(-1);
  if (last !== undefined && last.toA === edit.fromA && last.toB === edit.fromB)
    into[into.length - 1] = { fromA: last.fromA, toA: edit.toA, fromB: last.fromB, toB: edit.toB };
  else into.push(edit);
}

/**
 * Where tokens `fromShort`-`toShort` of `short` are tokens `fromLong`-`toLong` of `long` with some
 * taken out, appends to `into` the runs of `long` they leave out, as changes that put those runs in
 * (`deleted` false: `short` is the old tokens) or take them out (`deleted` true: `long` is the old
 * tokens), and answers true; otherwise appends nothing and answers false. Each token of `short` is
 * matched to the first token of `long` after the one before that is the same (`sameToken` under
 * `marks`), so the runs are as few tokens as the two differ by.
 */
function within(
  short: readonly Token[],
  fromShort: number,
  toShort: number,
  long: readonly Token[],
  fromLong: number,
  toLong: number,
  deleted: boolean,
  marks: boolean,
  into: Edit[]
): boolean {
  const runs: Edit[] = [];
  const run = (from: number, to: number, at: number): Edit =>
    deleted
      ? { fromA: from, toA: to, fromB: at, toB: at }
      : { fromA: at, toA: at, fromB: from, toB: to };
  let next = fromShort;
  let left = -1;
  for (let at = fromLong; at < toLong; at += 1) {
    if (next < toShort && sameToken(short[next], long[at], marks)) {
      if (left >= 0) runs.push(run(left, at, next));
      left = -1;
      next += 1;
    } else if (left < 0) left = at;
  }
  if (next < toShort) return false;
  if (left >= 0) runs.push(run(left, toLong, next));
  for (const edit of runs) addEdit(into, edit);
  return true;
}

/**
 * Where the shortest edit script that turns tokens `fromA`-`toA` of `a` into `fromB`-`toB` of `b`
 * (`sameToken` under `marks`) passes: the end of the forward half of its middle snake, found as
 * Myers' linear-space bisection finds it, from both ends at once. Null where the two share no
 * token.
 */
function bisect(
  a: readonly Token[],
  fromA: number,
  toA: number,
  b: readonly Token[],
  fromB: number,
  toB: number,
  marks: boolean
): { x: number; y: number } | null {
  const n = toA - fromA;
  const m = toB - fromB;
  const most = Math.ceil((n + m) / 2);
  const forward = new Int32Array(2 * most + 2).fill(-1);
  const backward = new Int32Array(2 * most + 2).fill(-1);
  forward[most + 1] = 0;
  backward[most + 1] = 0;
  const delta = n - m;
  const odd = delta % 2 !== 0;
  let forwardStart = 0;
  let forwardEnd = 0;
  let backwardStart = 0;
  let backwardEnd = 0;
  for (let d = 0; d < most; d += 1) {
    for (let k = -d + forwardStart; k <= d - forwardEnd; k += 2) {
      const at = most + k;
      let x =
        k === -d || (k !== d && forward[at - 1] < forward[at + 1])
          ? forward[at + 1]
          : forward[at - 1] + 1;
      let y = x - k;
      while (x < n && y < m && sameToken(a[fromA + x], b[fromB + y], marks)) {
        x += 1;
        y += 1;
      }
      forward[at] = x;
      if (x > n) forwardEnd += 2;
      else if (y > m) forwardStart += 2;
      else if (odd) {
        const other = most + delta - k;
        if (
          other >= 0 &&
          other < forward.length &&
          backward[other] !== -1 &&
          x >= n - backward[other]
        )
          return { x: fromA + x, y: fromB + y };
      }
    }
    for (let k = -d + backwardStart; k <= d - backwardEnd; k += 2) {
      const at = most + k;
      let x =
        k === -d || (k !== d && backward[at - 1] < backward[at + 1])
          ? backward[at + 1]
          : backward[at - 1] + 1;
      let y = x - k;
      while (x < n && y < m && sameToken(a[toA - x - 1], b[toB - y - 1], marks)) {
        x += 1;
        y += 1;
      }
      backward[at] = x;
      if (x > n) backwardEnd += 2;
      else if (y > m) backwardStart += 2;
      else if (!odd) {
        const other = most + delta - k;
        if (other >= 0 && other < forward.length && forward[other] !== -1) {
          const forwardX = forward[other];
          if (forwardX >= n - x)
            return { x: fromA + forwardX, y: fromB + forwardX - (other - most) };
        }
      }
    }
  }
  return null;
}

/**
 * Appends to `into` the changes that turn tokens `fromA`-`toA` of `a` into `fromB`-`toB` of `b`
 * (`sameToken` under `marks`), in order: those of a shortest edit script, so that no token the two
 * share in it counts as changed, however close two changes lie and however far apart. A change
 * that puts tokens in alone, or takes them out alone, takes one pass (`within`); any other, Myers'
 * bisection, which recurses on either side of where the script passes.
 */
function diffTokens(
  a: readonly Token[],
  fromA: number,
  toA: number,
  b: readonly Token[],
  fromB: number,
  toB: number,
  marks: boolean,
  into: Edit[]
): void {
  let startA = fromA;
  let startB = fromB;
  let endA = toA;
  let endB = toB;
  while (startA < endA && startB < endB && sameToken(a[startA], b[startB], marks)) {
    startA += 1;
    startB += 1;
  }
  while (startA < endA && startB < endB && sameToken(a[endA - 1], b[endB - 1], marks)) {
    endA -= 1;
    endB -= 1;
  }
  if (startA === endA && startB === endB) return;
  if (startA === endA || startB === endB) {
    addEdit(into, { fromA: startA, toA: endA, fromB: startB, toB: endB });
    return;
  }
  if (within(a, startA, endA, b, startB, endB, false, marks, into)) return;
  if (within(b, startB, endB, a, startA, endA, true, marks, into)) return;
  const split = bisect(a, startA, endA, b, startB, endB, marks);
  if (split === null) {
    addEdit(into, { fromA: startA, toA: endA, fromB: startB, toB: endB });
    return;
  }
  diffTokens(a, startA, split.x, b, startB, split.y, marks, into);
  diffTokens(a, split.x, endA, b, split.y, endB, marks, into);
}

/**
 * The changes a collaborator's change made in turning `before` into `after`, as steps that apply
 * one after another, each over a range it changed. One change of y-prosemirror can carry two edits
 * of theirs, and the least range that differs (`diffSpans`) then holds what lay between them
 * unchanged, the composition's words among it, so the tokens of that range are diffed
 * (`diffTokens`) into the places that changed, with none of the tokens the two share among them.
 * The diff tells characters apart by their marks first, so that their characters are not taken for
 * the same characters of the composition's beside them, and then each change it finds is diffed
 * again by the characters alone, so that marks they put on characters, which move nothing, are no
 * change; where nothing but marks or attributes changed, a change that moves nothing is recorded.
 * The steps are read for their maps alone; none is applied.
 */
function theirChanges(before: Node, after: Node): ReplaceStep[] {
  const {
    before: [changed],
    after: [made],
  } = diffSpans(before, after);
  if (!changed || !made) return [];
  const was = tokensOf(before.content, changed.from, changed.to, []);
  const is = tokensOf(after.content, made.from, made.to, []);
  const marked: Edit[] = [];
  diffTokens(was, 0, was.length, is, 0, is.length, true, marked);
  const edits: Edit[] = [];
  for (const edit of marked) {
    if (edit.fromA === edit.toA || edit.fromB === edit.toB) addEdit(edits, edit);
    else diffTokens(was, edit.fromA, edit.toA, is, edit.fromB, edit.toB, false, edits);
  }
  if (edits.length === 0) return [new ReplaceStep(changed.from, changed.from, Slice.empty)];
  return edits.map((edit) => {
    const at = made.from + edit.fromB;
    return new ReplaceStep(at, at + edit.toA - edit.fromA, after.slice(at, made.from + edit.toB));
  });
}

/** How many writes of the editor's host are in progress (`asTheHost`): while ProseMirror reads the
 *  page, only those begun inside that read (`asTheReader`). */
let hostWrites = 0;

/** How many calls of `asTheHost` are in progress, which a read of the page does not reset: the
 *  outermost one alone begins and ends a write of the host's for the plugin's views. */
let hostDepth = 0;

/** The write of the editor's host the outermost call of `asTheHost` in progress makes, or made
 *  last: one number for each such call, its nested calls and its appended transactions with it. */
let currentHostWrite = 0;

/** The write of the editor's host in progress (`currentHostWrite`), or null where none is
 *  (`hostWrites`): what a composition's hold of either history asks of each write it sees
 *  (`holdCompositionStep`, `holdLocalCompositionStep`), and what the recording keeps with it. */
const hostWrite = (): number | null => (hostWrites > 0 ? currentHostWrite : null);

/** The plugin's views, each told when an outermost write of the host's begins and when it ends,
 *  with the write it was. */
const hostListeners = new Set<{ begin(): void; end(write: number): void }>();

/**
 * Begins a write of the editor's host, as `asTheHost` does, and answers the function that ends it:
 * for a write that runs as one call, `asTheHost`, and for one that runs across the listeners of
 * one event of the page, the reader's paste, cut or drop that the plugin keeps (`keepTheAct` in the
 * plugin's view), which ends after them.
 */
function beginHostWrite(): () => void {
  const outer = hostDepth === 0;
  if (outer) {
    currentHostWrite += 1;
    for (const listener of hostListeners) listener.begin();
  }
  // A listener's end can dispatch, and a host write made in that dispatch is a write of its own.
  const made = currentHostWrite;
  hostDepth += 1;
  hostWrites += 1;
  return () => {
    hostWrites -= 1;
    hostDepth -= 1;
    if (outer) for (const listener of [...hostListeners]) listener.end(made);
  };
}

/**
 * Runs `write`, a write of the editor's host, and answers what it answers. A host write can land
 * while a composition is open or while its end waits, as an upload's answer can, and the repair
 * takes back only the reader's composition: each change of the document the write makes stays, as
 * a collaborator's change does (`recordedSteps`). Where the write adds to the history, it keeps an
 * Undo step of its own there, below the composition's, so that the first Undo after the
 * composition takes back the composition and the next one the write; a write that changes blocks
 * the composition reads into goes in again over the repaired document (`repair`). A write that
 * ends ProseMirror's composition, as a reference pick does, ends the plugin's recording of it as
 * the outermost call returns, and its Undo step stays above the composition's. A DOM read
 * triggered by the write belongs to the reader, not the host (`asTheReader` in the plugin's view).
 */
export function asTheHost<T>(write: () => T): T {
  const end = beginHostWrite();
  try {
    return write();
  } finally {
    end();
  }
}

/** `handle` with each of its functions run as a write of the host's (`asTheHost`), and each of its
 *  other members, such as the view, as it is. */
export function writesOfTheHost<T extends object>(handle: T): T {
  const members = Object.entries(handle).map(([name, member]) => [
    name,
    typeof member === "function"
      ? function (this: unknown, ...args: unknown[]) {
          return asTheHost(() => Reflect.apply(member, this, args));
        }
      : member,
  ]);
  return Object.fromEntries(members);
}

/**
 * What `tr` applied: the editor's own steps, or a change that stays, a collaborator's or the
 * host's. y-prosemirror applies a collaborator's change as one step that replaces the whole
 * document, over which every position is deleted, so such a change is recorded as the documents
 * before and after it (`TheirChange`), and so is each change a write of the host's makes
 * (`asTheHost`), whose appended transactions ProseMirror applies within the same dispatch, with
 * its own steps beside them (`HostChange`).
 */
function recordedSteps(
  tr: Transaction,
  before: EditorState,
  write: number | null
): RecordedChange[] {
  if (isTheDocumentsOwn(tr)) return [{ after: tr.doc, before: tr.before }];
  const undoable = historyKeeps(tr);
  if (write === null)
    return tr.steps.map((step, index) => ({ doc: tr.docs[index], step, undoable }));
  const own = tr.steps.map((step, index) => ({ doc: tr.docs[index], step, undoable, write }));
  const appended = tr.getMeta("appendedTransaction") !== undefined;
  return [{ after: tr.doc, appended, before: tr.before, own, selection: before.selection, write }];
}

/**
 * The steps `recorded` holds, in order, each collaborator's change as the steps over the ranges it
 * changed (`theirChanges`), or as none where it changed nothing, and so each write of the host's
 * but those of `taken`, whose own steps the repair takes back. A repair alone reads them, so a
 * composition that needs no repair diffs no change of theirs.
 */
function resolvedSteps(
  recorded: readonly RecordedChange[],
  taken: ReadonlySet<number>
): RecordedStep[] {
  const steps: RecordedStep[] = [];
  for (const entry of recorded) {
    if ("step" in entry) {
      steps.push(entry);
      continue;
    }
    if ("own" in entry && taken.has(entry.write)) {
      steps.push(...entry.own);
      continue;
    }
    for (const step of theirChanges(entry.before, entry.after))
      steps.push({ doc: null, step, undoable: false });
  }
  return steps;
}

/**
 * Where `step`, which applied to `doc`, changes nothing but the attributes of one node, as a block
 * id stamp's `setNodeMarkup` keeping the node's type and marks does: the steps that put back each
 * attribute it changed; null for any other step. The stamp's own inverse replaces the whole node
 * around a gap, and a host's or a collaborator's later block split makes that gap no flat range,
 * where an attribute step still maps through the split.
 */
function attributeSteps(step: Step, doc: Node): AttrStep[] | null {
  if (!(step instanceof ReplaceAroundStep) || step.insert !== 1) return null;
  const { from, gapFrom, gapTo, slice, to } = step;
  if (gapFrom !== from + 1 || gapTo !== to - 1 || slice.openStart !== 0 || slice.openEnd !== 0)
    return null;
  const was = doc.nodeAt(from);
  const made = slice.content.childCount === 1 ? slice.content.firstChild : null;
  if (was === null || made === null || was.type !== made.type || made.content.size > 0) return null;
  if (!Mark.sameSet(was.marks, made.marks)) return null;
  return Object.keys(was.attrs)
    .filter((key) => was.attrs[key] !== made.attrs[key])
    .map((key) => new AttrStep(from, key, was.attrs[key]));
}

/** Whether `step`, which applied to `doc`, changes the document's blocks: it puts in or takes out
 *  a block or a block boundary, or replaces a range that is not inside one text block. A change
 *  of a node's attributes alone, or of marks, changes none. */
function changesBlocks(step: Step, doc: Node): boolean {
  if (step instanceof ReplaceAroundStep) return attributeSteps(step, doc) === null;
  if (!(step instanceof ReplaceStep)) return false;
  const { content, openEnd, openStart } = step.slice;
  if (openStart > 0 || openEnd > 0) return true;
  const blocks = content.content.some((node) => !node.isInline);
  const $from = doc.resolve(step.from);
  return blocks || !$from.parent.inlineContent || !$from.sameParent(doc.resolve(step.to));
}

/** The host writes the repair takes back and replays. With local Undo, the undoable block
 *  changes, which split the composition's reads: the history rebuild keeps each other host
 *  write's event in its place (`holdLocalCompositionStep`). With shared Undo, every undoable host
 *  write but `ending`, the write that ended the composition, which goes in again over the composed
 *  text instead (`putBackTheEnding`). There a write's original Yjs entry can name characters of
 *  the reads, which the repair writes again as new ones: the Undo of a replacement among them
 *  would give back the composed characters it deleted and leave its own text, and that of an
 *  insertion among them would find nothing to take back. And a write put in again goes above each
 *  entry left in place, which would put an older write's Undo before a newer one's. Replaying them
 *  all, oldest first, gives each its own entry over the settled document, in the order they were
 *  made, with no composed character in its inverse. */
function replayedWrites(
  recorded: readonly RecordedChange[],
  shared: boolean,
  ending: number | undefined
): Set<number> {
  const writes = new Set<number>();
  for (const entry of recorded) {
    if (!("own" in entry) || (shared && entry.write === ending)) continue;
    if (
      entry.own.some(
        ({ doc, step, undoable }) => undoable && doc && (shared || changesBlocks(step, doc))
      )
    )
      writes.add(entry.write);
  }
  return writes;
}

/** A write of the host's that ended ProseMirror's composition (`asTheHost`), as a reference
 *  pick's stored marks do: the state before it and the one it left. */
interface HostEnding {
  readonly write: number;
  readonly before: Pick<EditorState, "doc" | "selection">;
  readonly after: Pick<EditorState, "doc" | "selection" | "storedMarks">;
}

/** The change a write of the host's that ended ProseMirror's composition made (`HostEnding`), as
 *  `putBackTheEnding` finds it again: one step over the range of `ending.before` it replaced
 *  (`diffStep`), which ends where the caret stood before it or before the caret, in the caret's
 *  text block, and the words of that range up to the caret. */
interface EndingChange {
  readonly change: ReplaceStep;
  readonly ending: HostEnding;
  readonly words: string;
}

/** `ending`'s change (`EndingChange`); null where it changed nothing, or where the range it
 *  replaced does not end at or before the caret, in the caret's text block. */
function endingChange(ending: HostEnding): EndingChange | null {
  const { after, before } = ending;
  const change = diffStep(before.doc, after.doc);
  const caret = before.selection.head;
  if (change === null || caret < change.to) return null;
  if (!before.doc.resolve(caret).sameParent(before.doc.resolve(change.from))) return null;
  return { change, ending, words: before.doc.textBetween(change.from, caret, "", "\uFFFC") };
}

/**
 * Appends to `tr` the change `found` holds (`endingChange`), put in again over the composed text,
 * whose end is `head`: its range is found from that end in `tr`'s document, where the same words
 * must stand, and what the step puts in goes there, with the caret and the stored marks the write
 * left. The range can start before the composed text, as a trigger typed before the composition
 * does. Answers false, and appends nothing, where those words do not stand there.
 */
function putBackTheEnding(tr: Transaction, found: EndingChange, head: number): boolean {
  const { change, ending, words } = found;
  const from = head - (ending.before.selection.head - change.from);
  if (from < 0 || !tr.doc.resolve(from).sameParent(tr.doc.resolve(head))) return false;
  if (tr.doc.textBetween(from, head, "", "\uFFFC") !== words) return false;
  tr.replace(from, from + change.to - change.from, change.slice);
  const moved = ending.after.selection.head - change.from;
  if (moved >= 0 && from + moved <= tr.doc.content.size)
    tr.setSelection(TextSelection.create(tr.doc, from + moved));
  tr.setStoredMarks(ending.after.storedMarks);
  return true;
}

/** A range of a document, from `from` to `to`. */
interface Span {
  readonly from: number;
  readonly to: number;
}

/**
 * Where the content a collaborator put in stands, in the document `mapping` maps to through its
 * maps before `end`, all of them unless given. For each map of `theirs`, the indices of their maps
 * in `mapping`, after the map at `index`, the range it put in is mapped over each map after it, its
 * start after what another step puts in at it and its end before, so that a span holds their
 * content alone. Content of theirs that one of the editor's own steps took out, and that the step
 * taking that step back put in again, maps back onto itself through the mirror of that step.
 * Answers the spans in order, with those that touch joined.
 */
function theirSpans(
  mapping: Mapping,
  theirs: readonly number[],
  index: number,
  end = mapping.maps.length
): Span[] {
  const spans: Span[] = [];
  for (const at of theirs) {
    if (at <= index || at >= end) continue;
    const after = mapping.slice(at + 1, end);
    mapping.maps[at].forEach((_oldStart, _oldEnd, newStart, newEnd) => {
      const from = after.map(newStart, 1);
      const to = after.map(newEnd, -1);
      if (from < to) spans.push({ from, to });
    });
  }
  spans.sort((one, other) => one.from - other.from);
  const joined: Span[] = [];
  for (const span of spans) {
    const last = joined.at(-1);
    if (last !== undefined && span.from <= last.to)
      joined[joined.length - 1] = { from: last.from, to: Math.max(last.to, span.to) };
    else joined.push(span);
  }
  return joined;
}

/**
 * The parts of `step`'s range around `spans`, the spans of what a collaborator put in, in order:
 * before the first span inside it, between spans, and after the last. Empty parts are kept so
 * the first can receive what the inverse puts back. Null where no span intersects the range.
 */
function partsAround(step: ReplaceStep, spans: readonly Span[]): Span[] | null {
  const parts: Span[] = [];
  let start = step.from;
  for (const span of spans) {
    const from = Math.max(span.from, step.from);
    const to = Math.min(span.to, step.to);
    if (from >= to) continue;
    parts.push({ from: start, to: from });
    start = to;
  }
  if (parts.length === 0) return null;
  parts.push({ from: start, to: step.to });
  return parts;
}

/**
 * Applies to `tr` `inverse`, which takes back the editor's own step at `index` of the recording and
 * is mapped onto `tr`'s document, so that what a collaborator put in stays, under its marks, and
 * appends to `mapping` the map of each step it applies. A mark step marks or unmarks each part of
 * its range outside their spans. A replace applies whole, so that it mirrors the step it takes
 * back, and `ReplaceStep.map` maps the ends of its range alone, so it takes out their content
 * inside that range too: that content then goes back in where the range starts, in order, or at
 * the end of the text block before, where the range starts between blocks, and the maps of what
 * goes back in join `theirs`. A part of theirs that is the start or the end of a block alone, as a
 * change of a block's type gives, holds none of their words and would split a block where it went
 * back in, so it does not go back in. Any other step applies as it is. Answers false where a step
 * does not apply, or where their content cannot go back in.
 *
 * `keptSpans` is given for a host write the repair replays. The replace removes its own pieces
 * around every collaborator span, newest first, fitting each replacement across block boundaries.
 * A host wrapper left around their content goes where its parent takes that content in its place,
 * and is otherwise lifted out with every wrapper above it that cannot hold the content
 * (`liftTarget`). Inverting those steps puts the host's text and blocks back around each span, at
 * its original place. Where no valid step takes a wrapper out, as from a table's cell, the replace
 * applies whole instead, as below, their content goes back in where the range starts, and
 * `keptSpans` takes its offsets in the range, which the replay leaves out.
 */
function takeBack(
  tr: Transaction,
  mapping: Mapping,
  index: number,
  inverse: Step,
  theirs: number[],
  keptSpans?: Span[]
): boolean {
  const spans = theirs.length > 0 ? theirSpans(mapping, theirs, index) : [];
  if (inverse instanceof AddMarkStep || inverse instanceof RemoveMarkStep) {
    let start = inverse.from;
    for (const span of [...spans, { from: inverse.to, to: inverse.to }]) {
      const end = Math.min(span.from, inverse.to);
      if (start < end) {
        const part =
          inverse instanceof AddMarkStep
            ? new AddMarkStep(start, end, inverse.mark)
            : new RemoveMarkStep(start, end, inverse.mark);
        if (tr.maybeStep(part).failed) return false;
        mapping.appendMap(part.getMap());
      }
      start = Math.max(start, span.to);
      if (start >= inverse.to) break;
    }
    return true;
  }
  if (keptSpans !== undefined && inverse instanceof ReplaceStep) {
    const parts = partsAround(inverse, spans);
    if (parts !== null) {
      const plan = EditorState.create({ doc: tr.doc }).tr;
      for (let at = parts.length - 1; at >= 0; at -= 1) {
        const { from, to } = parts[at];
        if (from === to && (at !== 0 || inverse.slice.size === 0)) continue;
        plan.replace(
          plan.mapping.map(from, 1),
          plan.mapping.map(to, -1),
          at === 0 ? inverse.slice : Slice.empty
        );
      }
      const wrappers: Span[] = [];
      tr.doc.nodesBetween(inverse.from, inverse.to, (node, pos) => {
        if (
          !node.isTextblock &&
          !node.isLeaf &&
          pos >= inverse.from &&
          pos + node.nodeSize <= inverse.to &&
          !spans.some(({ from, to }) => from <= pos && to > pos)
        )
          wrappers.push({ from: pos + 1, to: pos + node.nodeSize - 1 });
      });
      let lifted = true;
      for (const wrapper of wrappers.reverse()) {
        const from = plan.mapping.map(wrapper.from, 1);
        const to = plan.mapping.map(wrapper.to, -1);
        if (from >= to) continue;
        const range = plan.doc.resolve(from).blockRange(plan.doc.resolve(to));
        if (range === null || range.depth === 0) continue;
        const start = range.$from.start(range.depth);
        const end = range.$from.end(range.depth);
        const place = range.$from.index(range.depth - 1);
        if (range.$from.node(range.depth - 1).canReplace(place, place + 1, range.parent.content)) {
          plan.step(new ReplaceAroundStep(start - 1, end + 1, start, end, Slice.empty, 0));
          continue;
        }
        const target = liftTarget(range);
        if (target === null) {
          lifted = false;
          break;
        }
        plan.lift(range, target);
      }
      if (lifted) {
        for (const part of plan.steps) {
          if (tr.maybeStep(part).failed) return false;
          mapping.appendMap(part.getMap());
        }
        return true;
      }
    }
  }
  const kept: Slice[] = [];
  if (inverse instanceof ReplaceStep) {
    for (const span of spans) {
      const from = Math.max(span.from, inverse.from);
      const to = Math.min(span.to, inverse.to);
      const slice = from < to ? tr.doc.slice(from, to) : Slice.empty;
      const words = slice.content.textBetween(0, slice.content.size, "", "\uFFFC");
      if (slice.openStart === slice.openEnd ? slice.size > 0 : words !== "") {
        kept.push(slice);
        keptSpans?.push({ from: from - inverse.from, to: to - inverse.from });
      }
    }
  }
  if (tr.maybeStep(inverse).failed) return false;
  // An attribute step moves nothing, and its empty map has nothing a mirror could recover.
  mapping.appendMap(inverse.getMap(), inverse instanceof AttrStep ? undefined : index);
  if (!(inverse instanceof ReplaceStep)) return true;
  let at = inverse.from;
  for (const slice of kept) {
    const $at = tr.doc.resolve(at);
    if (!$at.parent.inlineContent && slice.openStart === 0 && slice.content.firstChild?.isInline)
      at = (Selection.findFrom($at, -1, true) ?? Selection.findFrom($at, 1, true))?.from ?? at;
    const count = tr.steps.length;
    tr.replace(at, at, slice);
    if (tr.steps.length === count) return false;
    for (let made = count; made < tr.steps.length; made += 1) {
      const map = tr.steps[made].getMap();
      mapping.appendMap(map);
      theirs.push(mapping.maps.length - 1);
      at = map.map(at, 1);
    }
  }
  return true;
}

/**
 * Where the text of a composition that began at `caret`, a caret of the document from before it,
 * goes in `doc`, the document with the editor's own steps taken back (`mapping`, whose first
 * `recorded` maps are the recorded steps'). The caret mapped over every step lands after what a
 * collaborator put in at it or among the composition's own words, the ranges of `own`
 * (`ownRanges`) that hold a position. Their words that stood after all of the composition's own
 * when it was committed, with none of its words after them, came in after it, so the text goes in
 * before those of them it would follow.
 */
function composedAt(
  doc: Node,
  recorded: number,
  mapping: Mapping,
  theirs: readonly number[],
  own: readonly Span[],
  caret: number
): number {
  const among = own.filter(({ from, to }) => from < to);
  const after = theirSpans(mapping, theirs, -1, recorded).filter(
    ({ to }) => !among.some((span) => span.from <= to && to < span.to)
  );
  const reverted = mapping.slice(recorded);
  let at = mapping.map(caret);
  for (let index = after.length - 1; index >= 0; index -= 1) {
    const from = reverted.map(after[index].from, 1);
    const to = reverted.map(after[index].to, -1);
    if (to === at && from < to && doc.resolve(from).parent.isTextblock) at = from;
  }
  return at;
}

/**
 * Moves each part of `spans` that lies inside `from`-`to` of `tr`'s document to `from`, in order,
 * and answers the range left after them, which `putOver` deletes; null where a part cannot move.
 * What a collaborator put in among the composition's own words goes back in where the step taking
 * back the composition's first read starts, which can lie inside the selection it replaced.
 */
function moveOut(tr: Transaction, from: number, to: number, spans: readonly Span[]): Span | null {
  const inside: Span[] = [];
  for (const span of spans) {
    const start = Math.max(span.from, from);
    const end = Math.min(span.to, to);
    if (start < end) inside.push({ from: start, to: end });
  }
  const slices = inside.map((span) => tr.doc.slice(span.from, span.to));
  const first = tr.steps.length;
  for (let index = inside.length - 1; index >= 0; index -= 1) {
    const count = tr.steps.length;
    tr.delete(inside[index].from, inside[index].to);
    if (tr.steps.length === count) return null;
  }
  let at = tr.mapping.slice(first).map(from, -1);
  for (const slice of slices) {
    const count = tr.steps.length;
    tr.replace(at, at, slice);
    if (tr.steps.length === count) return null;
    at = tr.mapping.slice(count).map(at, 1);
  }
  return { from: at, to: Math.max(at, tr.mapping.slice(first).map(to, -1)) };
}

/** Where `repair` puts a composition's text: in place of `from`-`to`, or of the whole document
 *  where `all`, under `marks` where they are given, as `putOver` takes them. */
interface Place {
  all: boolean;
  from: number;
  marks: readonly Mark[] | null;
  to: number;
}

/** Moves `place` over `map`: its start after what `map` puts in at it, and its end before, never
 *  before its start. */
function movePlace(place: Place, map: Mappable): void {
  place.from = map.map(place.from);
  place.to = Math.max(place.from, map.map(place.to, -1));
}

/**
 * Where the text of a composition goes in `tr`'s document, which has the editor's own steps taken
 * back (`mapping`, whose first `recorded` maps are the recorded steps', `theirMaps`, the indices of
 * a collaborator's among them, and `own`, the ranges the editor's own steps put in, `ownRanges`):
 * in place of the selection of `before`, the state from before the composition, mapped the same
 * way. Where a collaborator's change came in, a caret's text goes in at `composedAt`, under the
 * marks the caret had before the composition, which their words beside it do not change, and the
 * text over a selection goes in after their words that came in inside it, which `moveOut` moves
 * there in `tr`. Over the whole document it goes over what lies from its first text position to
 * its last, since `putOver` over the whole document would delete their words. Null where `putOver`
 * takes no such selection, or where their words cannot move.
 */
function placeOf(
  tr: Transaction,
  before: Recording["before"],
  recorded: number,
  mapping: Mapping,
  theirMaps: readonly number[],
  own: readonly Span[]
): Place | null {
  const theirs = theirMaps.length > 0;
  const { selection } = before;
  if (!canPutOver(selection)) return null;
  let all = selection instanceof AllSelection;
  let from: number;
  let to: number;
  let marks = before.storedMarks;
  if (theirs && selection.empty) {
    from = composedAt(tr.doc, recorded, mapping, theirMaps, own, selection.from);
    to = from;
    marks ??= before.doc.resolve(selection.from).marks();
  } else {
    let { from: start, to: end } = selection;
    if (theirs && all) {
      const first = Selection.findFrom(before.doc.resolve(0), 1, true);
      const last = Selection.findFrom(before.doc.resolve(before.doc.content.size), -1, true);
      if (first && last) {
        all = false;
        start = first.from;
        end = last.to;
      }
    }
    from = mapping.map(start);
    to = Math.max(from, mapping.map(end, -1));
    if (theirs && !all) {
      const left = moveOut(tr, from, to, theirSpans(mapping, theirMaps, -1));
      if (left === null) return null;
      ({ from, to } = left);
    }
  }
  const $from = tr.doc.resolve(from);
  if (!all && $from.sameParent(tr.doc.resolve(to)) && !$from.parent.isTextblock) return null;
  return { all, from, marks, to };
}

/**
 * Appends `steps`, which apply one after another to a document `change` maps from, to `tr`, whose
 * document `change` maps to: each is mapped over the steps before it taken back, over `change`,
 * and over those steps put in again, as prosemirror-collab rebases steps. Answers that mapping,
 * from the document after `steps` to `tr`'s, where `change` moves no position an identity, or null
 * where a step no longer applies.
 */
function stepsOnto(tr: Transaction, steps: readonly Step[], change: Mapping): Mapping | null {
  let moves = false;
  for (const map of change.maps) {
    map.forEach(() => {
      moves = true;
    });
  }
  if (!moves) return steps.every((step) => !tr.maybeStep(step).failed) ? new Mapping() : null;
  const mapping = new Mapping(steps.map((step) => step.getMap().invert()).reverse());
  mapping.appendMapping(change);
  for (const [index, step] of steps.entries()) {
    const mapped = step.map(mapping.slice(steps.length - index));
    if (mapped === null || tr.maybeStep(mapped).failed) return null;
    mapping.appendMap(mapped.getMap(), steps.length - 1 - index);
  }
  return mapping;
}

/** While above zero, the plugin's `appendTransaction` records each state it sees (`madeBy`). */
let tracking = 0;

/** Each state the plugin's `appendTransaction` saw while `tracking` was above zero, or while the
 *  repair of a composition an act of the reader's ended ran: the state before it, and the
 *  transactions that made it from that one. */
const madeBy = new WeakMap<
  EditorState,
  { readonly before: EditorState; readonly transactions: readonly Transaction[] }
>();

/** The transactions that turned `since` into `view`'s state, oldest first, appended ones among
 *  them; null where a state between them was made by no transaction the plugin saw. */
function appliedSince(view: EditorView, since: EditorState): Transaction[] | null {
  const made: (readonly Transaction[])[] = [];
  for (let state = view.state; state !== since; ) {
    const by = madeBy.get(state);
    if (by === undefined) return null;
    made.push(by.transactions);
    state = by.before;
  }
  return made.reverse().flat();
}

/**
 * Takes back the editor's own steps of `recording`, newest first, each inverted and mapped over
 * every step after it, keeping what a collaborator's change after it put in (`takeBack`), and
 * puts its committed `text` in where `placeOf` says (`putOver`). The text joins the composition's
 * undo event through its `"composition"` meta, as a key typed right after a composition joins its
 * undo step. An empty text, that of a cancelled composition, goes nowhere: nothing is put in, so
 * nothing of the selection the composition began over is deleted, and that selection, mapped the
 * same way, comes back with what the composition replaced. Does nothing where a step taken back
 * maps to nothing or no longer applies, where `placeOf` finds no place for a text, or where, with
 * no collaborator's change among the steps, taking them back does not give the document from
 * before the composition.
 *
 * Where no collaborator's change came in, one transaction takes the steps back and puts the text
 * in, and Undo takes back the composition and the repair together. After a cancelled composition
 * that undo event holds the composition's reads and the steps that took them back, and changes
 * nothing, so an Undo would be spent on it: it is taken off the history with prosemirror-history's
 * own Undo, kept out of y-prosemirror's undo (`addToHistory: false`), and the next Undo takes back
 * the edit before the composition. An undo event that changes something stays, as where the
 * composition's reads joined the event of an edit just before it, whose Undo takes back that edit.
 * Where a collaborator's change came in, the document with the steps taken back goes in first,
 * as one step (`revertStep`) in a transaction of its own that stays out of the undo history
 * (`addToHistory: false`). prosemirror-history maps each of the composition's own undo steps over
 * the collaborator's change, which y-prosemirror applies over the whole document, or over that
 * step, and drops it, but one that reaches the start or the end of the document has neither of its
 * ends deleted and stays. So the composition's undo event is then taken off the history with
 * prosemirror-history's own Undo, kept out of y-prosemirror's undo (`addToHistory: false`), and
 * what that Undo changed goes back in a transaction out of the history. The text goes in after it,
 * as an undo event of its own, so Undo takes back the text alone, which gives back the document
 * from before the composition with the collaborator's change kept. A cancelled composition's
 * repair ends before that, and leaves no undo event of its own.
 *
 * A write of the host's that changed the document's blocks meanwhile (`replayedWrites`), as a block
 * the host inserts at the caret does, can split the very blocks the composition read into, which
 * no mapping of the reads over it keeps apart. Its steps are taken back with the composition's
 * reads, and put in again over the document from before the composition, oldest first, each over
 * what the take-back left at that point and over the steps already put in again, so that the
 * block goes in at the composition's caret. Its undo step goes with the reads, and the write put
 * in again is an undo step of its own, below the text, which goes in after the block. So the first
 * Undo takes back the text, the next one the block, and the paragraph the block split is whole
 * again: the step of the write's own Undo would have put the words it moved back into a block the
 * reads made, which the repair took out. With shared Undo, every write of the host's that adds to
 * the history is taken back and put in again the same way, but the one that ended the composition
 * (`replayedWrites`), so that each keeps a step of its own there, below the text, in the order the
 * host made them. What a collaborator put inside a replayed write stays where they put it, outside
 * the write's Undo step. The write's own pieces are taken back around every collaborator span,
 * fitting across block boundaries; any remaining host wrapper is removed around its content.
 * Replaying the inverses restores the host's words and blocks around those spans (`takeBack`).
 *
 * A text of one line, as a composition Chromium starts again after such a write commits, goes in
 * through the input rules' `handleTextInput`, which runs a rule only where its match covers all of
 * the text (the patch of `@milkdown/prose`, `docs/upstream.md`), and the rule's change joins the
 * text's undo step. No rule runs on a text that holds a line break, or one a host write replaces:
 * that write must find the same query in the dry run and in the dispatched insert.
 *
 * `ending`, the write of the host's that ended ProseMirror's composition (`HostEnding`), as a
 * reference pick does, is taken back with the reads too, and its undo step goes with them. After
 * the text, and an undo step's boundary, it goes in again over the composed text, where its words
 * stand (`putBackTheEnding`), as the newest undo step, which the capture leaves open so that a
 * key typed right after it joins it, as it joins a pick of typed words. So the first Undo takes
 * back the pick, and the next one the composed text. Where its words cannot be found again, the
 * repair does nothing.
 *
 * In an editor with shared Undo, Undo keys never reach prosemirror-history (`withSharedUndoKeys`),
 * so the repair takes nothing off that history, and each of its transactions goes into the shared
 * history, whose Undo keeps a collaborator's change itself. The composition's own step there
 * (`CompositionStep`) holds its reads and then the repair. Where no collaborator's change came in,
 * the plugin's `finish` makes the reads and the one transaction of the repair one step, which one
 * Undo takes back. Where one came in, the reads and the step that takes them back leave no step of
 * their own (`CompositionStep.fold`), and the text goes in as a step of its own, so that Undo takes
 * back the text alone. A cancelled composition's reads and the steps that took them back leave no
 * step either, so the next Undo takes back the edit before the composition. The steps of the
 * host's writes taken back fold with the reads.
 */
function repair(
  view: EditorView,
  recording: Recording,
  text: string,
  ending: HostEnding | null = null,
  scroll = true,
  following: readonly FollowingWrite[] = []
): number | undefined {
  tracking += 1;
  try {
    return repairNow(view, recording, text, ending, scroll, following);
  } finally {
    tracking -= 1;
  }
}

/** `repair`, while the plugin records each state the view takes (`tracking`). Answers where the
 *  composition's own committed text ends in the document the repair leaves, after any text that
 *  `following` puts in after it; undefined where the repair put in no text. */
function repairNow(
  view: EditorView,
  recording: Recording,
  text: string,
  ending: HostEnding | null,
  scroll: boolean,
  following: readonly FollowingWrite[]
): number | undefined {
  const { before, meta } = recording;
  const shared = recording.composition.step;
  const replay = replayedWrites(recording.steps, shared !== null, ending?.write);
  for (const entry of following) replay.delete(entry.write);
  const taken = new Set(replay);
  if (ending !== null) taken.add(ending.write);
  for (const entry of following) taken.add(entry.write);
  const steps = resolvedSteps(recording.steps, taken);
  const theirMaps: number[] = [];
  steps.forEach(({ doc }, index) => {
    if (doc === null) theirMaps.push(index);
  });
  const theirs = theirMaps.length > 0;
  const mapping = new Mapping(steps.map(({ step }) => step.getMap()));
  const tr = view.state.tr;
  // The steps that put the host's writes in again, newest first, each as it applies after the
  // step of `tr` at `at`, the one that took it back, and the host call it belongs to. `kept` holds
  // offsets in a replacement's slice that belong to a collaborator, already kept by `takeBack`.
  const writes: { at: number; kept: readonly Span[]; step: Step; write: number }[] = [];
  for (let index = steps.length - 1; index >= 0; index -= 1) {
    const { doc, step, write } = steps[index];
    if (doc === null) continue;
    const later = mapping.slice(index + 1);
    const attrs = attributeSteps(step, doc);
    for (const undo of attrs ?? [step.invert(doc)]) {
      const inverse = undo.map(later);
      // An attribute of a node another change took out has nowhere to go back to.
      if (inverse === null && undo instanceof AttrStep) continue;
      const at = tr.steps.length;
      const kept: Span[] | undefined = write !== undefined && replay.has(write) ? [] : undefined;
      if (inverse === null || !takeBack(tr, mapping, index, inverse, theirMaps, kept)) return;
      if (write === undefined || kept === undefined) continue;
      // A replace taken back whole puts their words back in after it, which are no part of the
      // write; one taken back around their words leaves them where they are.
      const end = kept.length > 0 ? at + 1 : tr.steps.length;
      for (let made = at; made < end; made += 1)
        writes.push({ at: made, kept, step: tr.steps[made].invert(tr.docs[made]), write });
    }
  }
  if (!theirs && !tr.doc.eq(before.doc)) return;
  const ruled = ending === null && text !== "" && !LINE_BREAK.test(text);
  const apart = theirs || taken.size > 0 || ruled;
  // Where the repair goes apart from the reads, `placeOf` and `revertStep` both read these ranges.
  const own = apart ? ownRanges(steps, mapping) : [];
  let place: Place | null = null;
  if (text) {
    place = placeOf(tr, before, steps.length, mapping, theirMaps, own);
    if (place === null) return;
  }
  // Chromium's edits of such a composition can take out of the page a text node ProseMirror still
  // takes as drawn, so a repair written into it would show nowhere and the browser's own text
  // would stay in sight. ProseMirror draws again what lies in the range the composition changed.
  const {
    after: [composed],
  } = diffSpans(before.doc, view.state.doc);
  if (composed) docViewOf(view).markDirty(composed.from, composed.to);
  if (!apart) {
    if (place !== null) {
      putOver(view.state, tr, place.from, place.to, place.all, text, place.marks);
      // ProseMirror's own transaction flag, as the insert of the `beforeinput` path below sets it:
      // the editor keeps the caret in sight on the text the reader has just composed, as a typed
      // key does.
      tr.setMeta("composition", meta);
      view.dispatch(scroll ? tr.scrollIntoView() : tr);
      return;
    }
    // A cancelled composition with no collaborator's change: `tr` holds the document from before
    // it, and gets the selection it began with back, in the composition's undo event.
    const reads = view.state.doc;
    view.dispatch(
      tr.setSelection(before.selection.map(tr.doc, mapping)).setMeta("composition", meta)
    );
    if (shared !== null) {
      // A plugin may refuse the transaction, which leaves the composition's reads as they stand.
      if (view.state.doc !== reads) shared.fold();
      return;
    }
    const cancelled = view.state;
    undoNoScroll(cancelled, (undo) => {
      if (!undo.doc.eq(cancelled.doc)) return;
      // The undo puts back the caret its event began with; the caret stays where the cancel put it.
      undo.setSelection(cancelled.selection.getBookmark().resolve(undo.doc));
      view.dispatch(undo.setMeta("addToHistory", false));
    });
    return;
  }
  const unreverted = view.state.doc;
  const reverted = tr.doc;
  const first = tr.steps.length;
  const hostSteps: { steps: Step[]; write: number }[] = [];
  if (writes.length > 0) {
    // The host's writes go in again over the reverted document, oldest first: each maps over
    // the steps taken back after it and over the steps already put in again, which mirror the
    // steps that took them back, so a step inside a block an earlier one put in finds that block
    // again. A copy: `tr` appends the map of each step put in again to its own maps as well.
    const again = new Mapping(tr.mapping.maps.slice());
    for (let index = writes.length - 1; index >= 0; index -= 1) {
      const { at, kept, step, write } = writes[index];
      const remap = again.slice(at + 1);
      let mapped = step.map(remap);
      if (mapped === null && step instanceof ReplaceStep) {
        // A replacement of characters that went with the reads keeps its inserted content alone.
        const from = remap.map(step.from, 1);
        mapped = new ReplaceStep(from, Math.max(from, remap.map(step.to, -1)), step.slice);
      }
      const start = tr.steps.length;
      if (mapped === null || tr.maybeStep(mapped).failed) return;
      again.appendMap(mapped.getMap(), at);
      if (mapped instanceof ReplaceStep) {
        // The inverse of the take-back holds their text too. That copy goes out of the replay,
        // and their kept text stays outside the host's Undo step; later writes map over it.
        for (let index = kept.length - 1; index >= 0; index -= 1) {
          const span = kept[index];
          const removed = tr.steps.length;
          tr.delete(mapped.from + span.from, mapped.from + span.to);
          for (let made = removed; made < tr.steps.length; made += 1)
            again.appendMap(tr.steps[made].getMap());
        }
      }
      const made = tr.steps.slice(start);
      const last = hostSteps.at(-1);
      if (last?.write === write) last.steps.push(...made);
      else hostSteps.push({ steps: made, write });
    }
  }
  if (place !== null) movePlace(place, tr.mapping.slice(first));
  // The maps of the writes put in again over the reverted document, which a position kept in
  // that document maps over before it maps over what the view applies (`live`).
  const replays = new Mapping(tr.mapping.maps.slice(first));
  let pick: EndingChange | null = null;
  if (ending !== null && !replay.has(ending.write)) {
    // The pick must find its words again over the composed text before anything is dispatched.
    pick = endingChange(ending);
    if (pick === null || place === null) return;
    putOver(view.state, tr, place.from, place.to, place.all, text, place.marks);
    if (!putBackTheEnding(tr, pick, tr.selection.head)) return;
  }
  const revert = revertStep(unreverted, reverted, own);
  // From the document the repair builds in `tr` to the view's, over the transactions the view
  // really applies from here on (`appliedSince`), appended ones among them, but those `live`
  // maps over already: the take-back in one step and each write put in again over it, whose
  // rebase (`stepsOnto`) takes its place. A position the repair keeps maps over these and not
  // over a diff of two documents, which can put an insertion that begins with the words after a
  // position before that position. Where a state the view took was made by no transaction the
  // plugin saw, the changes from `shown`, the document `live` maps to, stand in (`theirChanges`).
  let live = new Mapping();
  let seen = view.state;
  let shown = reverted;
  const catchUp = (own: Transaction | null = null): Mapping => {
    const made = new Mapping();
    const applied = appliedSince(view, seen);
    if (applied === null) {
      for (const step of theirChanges(own?.doc ?? shown, view.state.doc))
        made.appendMap(step.getMap());
    } else {
      for (const one of applied)
        if (one !== own && one.getMeta(takenBackKey) === undefined) made.appendMapping(one.mapping);
    }
    live.appendMapping(made);
    seen = view.state;
    shown = view.state.doc;
    return made;
  };
  if (revert !== null) {
    const back = view.state.tr;
    if (back.maybeStep(revert).failed) return;
    // The one step maps every position inside its range to an end of it; the caret an act of the
    // reader's found is mapped over the steps that took the reads back one by one instead, which
    // turn the same document into the same one (`endBeforeAnAct`). A mapping of their own, since
    // `appendMapping` reads every map of a sliced one, those of the writes put in again too.
    back.setMeta(takenBackKey, new Mapping(tr.mapping.maps.slice(0, first)));
    view.dispatch(shared ? back : back.setMeta("addToHistory", false));
    // A plugin may refuse the transaction, which leaves the document as it stands, or append one
    // that changes the document, over which the selection is mapped.
    if (view.state.doc === unreverted) return;
  }
  catchUp();
  if (shared === null) {
    if (hostSteps.length > 0) {
      const writesAgain = view.state.tr;
      const rebased = stepsOnto(
        writesAgain,
        hostSteps.flatMap(({ steps }) => steps),
        live
      );
      if (rebased === null) return;
      if (writesAgain.docChanged) view.dispatch(writesAgain.setMeta("addToHistory", false));
      live = rebased;
      catchUp(writesAgain);
    }
    // The rebuilt history puts the host's block writes in again below as events of their own, up
    // to the document as it now stands, and drops the pick, which goes in again after the text.
    const discard = new Set(following.map(({ write }) => write));
    if (pick !== null) discard.add(pick.ending.write);
    if (!recording.composition.history?.end(view, true, discard)) {
      const settled = view.state.doc;
      const popped = (undo: Transaction) => view.dispatch(undo.setMeta("addToHistory", false));
      if (steps.some(({ undoable }) => undoable) && undoNoScroll(view.state, popped)) {
        const undone = diffStep(view.state.doc, settled);
        const restore = view.state.tr;
        if (undone !== null && !restore.maybeStep(undone).failed)
          view.dispatch(restore.setMeta("addToHistory", false));
      }
    }
    catchUp();
  } else {
    // An Undo of the reads would give back each character they deleted where it stood, which can
    // be before the collaborator's words that now stand before the composed text.
    shared.fold(taken);
    // Each host write the repair replays (`replayedWrites`) goes in again as a step of its own,
    // oldest first, in place of its original entry, which the fold took with the reads, since that
    // entry can name characters of theirs.
    for (const { steps } of hostSteps) {
      catchUp();
      const write = view.state.tr;
      const rebased = stepsOnto(write, steps, live);
      if (rebased === null) return;
      view.dispatch(write);
      separateUndoStep(view);
      live = rebased;
      catchUp(write);
    }
  }
  // Each text put in so far, the composition's own and then each new composition's, with where
  // its last character now stands, which `locate` finds a place inside its reads again from. A
  // cancelled composition puts in none, and what follows it still goes in.
  const placed: { end: number; entry: FollowingWrite | null }[] = [];
  const committed = lineFeedText(text).text;
  if (place !== null) {
    const at = place;
    movePlace(at, live);
    const insert = closeHistory(view.state.tr);
    // ProseMirror's own transaction flag, as the insert of the `beforeinput` path below sets it:
    // the editor keeps the caret in sight on the text the reader has just composed, as a typed
    // key does.
    const put = () => {
      putOver(view.state, insert, at.from, at.to, at.all, text, at.marks).setMeta(
        "composition",
        meta
      );
      return scroll ? insert.scrollIntoView() : insert;
    };
    const rules = ruled ? customInputRulesKey.get(view.state) : undefined;
    if (!rules?.props.handleTextInput?.call(rules, view, at.from, at.to, text, put))
      view.dispatch(put());
    catchUp();
    placed.push({ end: view.state.selection.head, entry: null });
  }
  // Where `pos`, a position of `doc`, the document after the first `index` changes of the
  // recording, stands now. At or inside the range a text put in so far read into, where those
  // reads show the text of the composition's last update (for the composition's own text,
  // `update`), it goes to the same place in the committed text: the offset of the update maps
  // onto the committed text through a diff of the two (`offsetIn`), where `assoc` says whether a
  // place among characters the commit put in goes after (1) or before (-1) them. Elsewhere it
  // maps over the steps taken back and what the view applied since (`live`).
  const locate = (pos: number, doc: Node, index: number, update: string, assoc: -1 | 1) => {
    const recorded = recording.steps.slice(0, index);
    let side: -1 | 1 = 1;
    for (const { end, entry } of placed) {
      const range = composedRange(recorded, entry?.write);
      if (range === null || pos < range.from || pos > range.to) continue;
      if (pos === range.from) side = -1;
      const shown = entry === null ? update : lineFeedText(entry.update).text;
      if (wordsBetween(doc, range.from, range.to) !== shown) continue;
      const words = entry === null ? committed : lineFeedText(entry.text ?? "").text;
      const offset = offsetIn(shown, words, wordsBetween(doc, range.from, pos).length, assoc);
      const found = offsetInto(view.state.doc, end, words, offset);
      if (found !== null) return found;
    }
    const old = composedRange(recorded);
    if (old !== null && pos <= old.from) side = -1;
    const reverted = mapping.slice(resolvedSteps(recorded, taken).length).map(pos, side);
    return live.map(replays.map(reverted, side), side);
  };
  for (const entry of following) {
    const next = closeHistory(view.state.tr);
    if (entry.text !== null) {
      if (!entry.text) continue;
      const { doc } = entry.before;
      const { from, to } = entry.before.selection;
      const start = locate(from, doc, entry.index, entry.originalText, 1);
      const stop = Math.max(start, locate(to, doc, entry.index, entry.originalText, -1));
      const words = lineFeedText(entry.text).text;
      const putNew = () => {
        putOver(
          view.state,
          next,
          start,
          stop,
          entry.before.selection instanceof AllSelection,
          words,
          entry.before.storedMarks
        );
        return scroll ? next.scrollIntoView() : next;
      };
      separateUndoStep(view);
      const ruleOf = !LINE_BREAK.test(words) ? customInputRulesKey.get(view.state) : undefined;
      if (!ruleOf?.props.handleTextInput?.call(ruleOf, view, start, stop, words, putNew))
        view.dispatch(putNew());
    } else {
      const change = actChange(recording.steps, entry.write);
      if (change === null) continue;
      const start = locate(change.from, change.before, change.index, entry.originalText, 1);
      const stop = Math.max(
        start,
        locate(change.to, change.before, change.index, entry.originalText, -1)
      );
      next.replace(start, stop, change.slice);
      next.setSelection(TextSelection.near(next.doc.resolve(next.mapping.map(stop, 1))));
      separateUndoStep(view);
      view.dispatch(scroll ? next.scrollIntoView() : next);
    }
    const made = catchUp();
    for (const text of placed) text.end = made.map(text.end, -1);
    if (entry.text !== null) placed.push({ end: view.state.selection.head, entry });
  }
  const ownText = placed[0]?.entry === null ? placed[0] : undefined;
  if (pick !== null && ownText !== undefined) {
    separateUndoStep(view);
    const picked = view.state.tr;
    if (putBackTheEnding(picked, pick, view.state.selection.head)) view.dispatch(picked);
    ownText.end = catchUp().map(ownText.end, -1);
  }
  return ownText?.end;
}

/** Where `offset`, a place in `from`, stands in `to`: past the characters the two share before
 *  it, through a diff of their characters (`diffTokens`). A place at or inside characters `to`
 *  puts in place of `from`'s goes before them where `assoc` is -1 and after them where it is 1. */
function offsetIn(from: string, to: string, offset: number, assoc: -1 | 1): number {
  if (from === to) return offset;
  const tokens = (text: string): Token[] =>
    Array.from({ length: text.length }, (_, at) => ({
      code: text.charCodeAt(at),
      marks: Mark.none,
    }));
  const a = tokens(from);
  const b = tokens(to);
  const edits: Edit[] = [];
  diffTokens(a, 0, a.length, b, 0, b.length, false, edits);
  let shift = 0;
  for (const edit of edits) {
    if (offset < edit.fromA) break;
    if (offset > edit.toA) {
      shift = edit.toB - edit.toA;
      continue;
    }
    return assoc < 0 ? edit.fromB : edit.toB;
  }
  return offset + shift;
}

/**
 * The change a reader's paste, cut or drop that the repair puts in again made (`keepTheAct`),
 * from the steps recorded for its write: the range of the document before it, `before`, the
 * document after the first `index` changes of the recording, that the act's own transactions
 * replaced, those ProseMirror appended to them left out, and the slice of the document after the
 * act's last change that stands in that range's place, mapped over every step of the act. So a
 * paste ProseMirror widened to the blocks around it replaces those blocks, and an appended change
 * elsewhere does not change what goes in. Null where the act changed nothing.
 */
function actChange(
  recorded: readonly RecordedChange[],
  write: number
): { before: Node; from: number; index: number; slice: Slice; to: number } | null {
  const index = recorded.findIndex((entry) => "own" in entry && entry.write === write);
  if (index < 0) return null;
  const changes = recorded.filter(
    (entry): entry is HostChange => "own" in entry && entry.write === write
  );
  const steps = changes.flatMap(({ appended, own }) => own.map((step) => ({ appended, ...step })));
  const maps = new Mapping(steps.map(({ step }) => step.getMap()));
  let from = Number.POSITIVE_INFINITY;
  let to = Number.NEGATIVE_INFINITY;
  steps.forEach(({ appended, doc, step }, at) => {
    if (appended || doc === null || attributeSteps(step, doc) !== null) return;
    // A sliced mapping's `invert` reads every map of it, so the earlier maps go in a mapping of
    // their own.
    const back = new Mapping(maps.maps.slice(0, at)).invert();
    step.getMap().forEach((start, end) => {
      from = Math.min(from, back.map(start, -1));
      to = Math.max(to, back.map(end, 1));
    });
  });
  if (from > to) return null;
  const slice = changes[changes.length - 1].after.slice(maps.map(from, -1), maps.map(to, 1));
  return { before: changes[0].before, from, index, slice, to };
}

/** The end of a composition that has ended, while it waits for ProseMirror's read of the
 *  composition's last edit (the plugin's `end`). */
interface WaitingEnd {
  /** The composition that ended. */
  readonly composition: Composition;
  /** The text `repair` puts in for it, empty for a cancel; null for a composition that needs no
   *  repair, whose end only ends its step of the shared history. */
  readonly text: string | null;
}

/** The input types of a `beforeinput` that belongs to a composition: an edit an input method makes
 *  while it composes, or one of its commit. */
const COMPOSITION_INPUT: Readonly<Record<string, true>> = {
  insertCompositionText: true,
  deleteCompositionText: true,
  insertFromComposition: true,
};

/** The events an act of the reader's on the editable begins with: a key, a mouse press, an edit
 *  the browser makes (`beforeinput`), and the paste, the cut and the drop ProseMirror makes itself.
 *  A composition begins with a `compositionstart`, which the plugin's own handler of it takes.
 *  Each finishes an end that waits first (`finishFirst`), a press of the mouse too, so that the
 *  repair's caret goes in before the press puts the reader's. */
const ACTS = ["keydown", "mousedown", "beforeinput", "paste", "cut", "drop"] as const;

/** The acts whose changes a recorded composition keeps, as it keeps a write of the host's
 *  (`keepTheAct` in the plugin's view): a paste, a cut and a drop, which carry no mark of a
 *  composition the browser still holds and so commit none first. */
const KEPT_ACTS = ["paste", "cut", "drop"] as const;

/** Browser edits of a clipboard or drag event follow the same no-commit route as that event. */
const KEPT_INPUT: Readonly<Record<string, true>> = {
  insertFromPaste: true,
  insertFromDrop: true,
  deleteByCut: true,
  deleteByDrag: true,
};

/** Keys that start no act outside a composition on their own. Escape has its own cancel route. */
const COMPOSITION_KEYS: Readonly<Record<string, true>> = {
  Escape: true,
  Process: true,
  Dead: true,
  Shift: true,
  Control: true,
  Alt: true,
  Meta: true,
  CapsLock: true,
  AltGraph: true,
  Fn: true,
};

/**
 * Whether `event`, one of `ACTS`, acts outside a composition the browser may have dropped, which
 * it then commits first (`endBeforeAnAct`): a key the browser marks as no part of a composition,
 * neither by `isComposing` nor by key code 229, other than `COMPOSITION_KEYS`; or an edit the
 * browser marks as no part of a composition, other than a composition's own input
 * (`COMPOSITION_INPUT`) and an insert, which the plugin's `beforeinput` handler reads. A press of
 * the mouse acts outside none: it carries no mark of a composition the browser still holds, which
 * Chromium commits itself after the press, and ProseMirror's own handler of the press stops its
 * composing, so the key after it commits a composition Chromium lost. Nor do a paste, a cut and a
 * drop (`KEPT_ACTS`), which carry no such mark either: Chromium can still hold the composition
 * after a press, as when a context menu's Paste follows its right-click, and its own commit after
 * the act would put the text in a second time once a commit first had ended the recording.
 */
function actsOutside(event: Event): boolean {
  switch (event.type) {
    case "keydown": {
      const key = event as KeyboardEvent;
      return !key.isComposing && key.keyCode !== 229 && COMPOSITION_KEYS[key.key] !== true;
    }
    case "beforeinput": {
      const { inputType, isComposing } = event as InputEvent;
      return (
        !isComposing &&
        inputType !== "insertText" &&
        COMPOSITION_INPUT[inputType] !== true &&
        KEPT_INPUT[inputType] !== true
      );
    }
    default:
      return false;
  }
}

/**
 * The range of the document after `recorded` that the editor's own steps among them put in
 * (`ownRanges`), from the first such range's start to the last one's end: the text a composition
 * shows on the page. Host writes and collaborator changes stay outside it. Attribute-only steps
 * move no text, so their node-boundary maps contribute no range. With `write`, the range that
 * write's own steps put in instead, as a new composition that follows the recorded one reads
 * into the page (`FollowingWrite`). Null where no range holds a position.
 */
function composedRange(recorded: readonly RecordedChange[], write?: number): Span | null {
  const taken = write === undefined ? NO_WRITES : new Set([write]);
  const steps = resolvedSteps(recorded, taken).map((entry) => ({
    ...entry,
    undoable:
      entry.doc !== null &&
      entry.write === write &&
      attributeSteps(entry.step, entry.doc) === null &&
      (write !== undefined || entry.undoable),
  }));
  const mapping = new Mapping(steps.map(({ step }) => step.getMap()));
  let range: Span | null = null;
  for (const { from, to } of ownRanges(steps, mapping)) {
    if (from >= to) continue;
    range =
      range === null
        ? { from, to }
        : { from: Math.min(range.from, from), to: Math.max(range.to, to) };
  }
  return range;
}

/** The words of `doc` from `from` to `to` as a committed text holds them: a line feed for each
 *  hard break, line feed of a code block's text and boundary between two text blocks, and `￼` for
 *  any other inline leaf. */
function wordsBetween(doc: Node, from: number, to: number): string {
  const { hardbreak } = doc.type.schema.nodes;
  return doc.textBetween(from, to, "\n", (leaf) => (leaf.type === hardbreak ? "\n" : "\uFFFC"));
}

/**
 * The position of `doc` `offset` characters into `text`, a committed text that ends at `end`, as
 * `wordsBetween` reads it: the last position before `end` from which the words up to `end` are the
 * `text.length - offset` last characters of `text`, which lies in a text block. Null where the
 * words that end at `end` are not `text`, as where an input rule changed it, or where that
 * position lies in no text block.
 */
function offsetInto(doc: Node, end: number, text: string, offset: number): number | null {
  let at: number | null = null;
  for (let pos = end; pos >= 0; pos -= 1) {
    const words = wordsBetween(doc, pos, end);
    if (words.length > text.length) return null;
    if (at === null && words.length === text.length - offset) at = pos;
    if (words === text) return at !== null && doc.resolve(at).parent.inlineContent ? at : null;
  }
  return null;
}

/**
 * Puts `data`, the text of `event`, a `beforeinput` of `insertText`, in place of the selection
 * itself, and prevents the browser's edit: it offers the text to the `handleTextInput` props, as
 * ProseMirror's own typing does, all but the input rules' where no rule may run on it, and
 * dispatches `putOver`'s insert where none takes it. No rule runs on a text that holds a line
 * break, nor, where `unruled` says so, on the insert of the key that ended a dropped composition,
 * as when ProseMirror read that key while composing. Answers false, and leaves the event to the
 * browser, where the selection is none that `putOver` takes.
 */
function putInsertedText(
  view: EditorView,
  event: InputEvent,
  data: string,
  unruled: boolean
): boolean {
  const { selection } = view.state;
  if (!canPutOver(selection)) return false;
  const { from, to } = selection;
  const all = selection instanceof AllSelection;
  const { text } = lineFeedText(data);
  const insert = () =>
    putOver(view.state, view.state.tr, from, to, all, text, view.state.storedMarks);
  const inputRules =
    unruled || LINE_BREAK.test(text)
      ? customInputRulesKey.get(view.state)?.props.handleTextInput
      : undefined;
  const handled = view.someProp("handleTextInput", (handle) =>
    handle === inputRules ? undefined : handle(view, from, to, text, insert)
  );
  // ProseMirror's own transaction flag, as `./trailing-newline-input.ts` sets it: applying this
  // insert scrolls the caret's ancestors to keep it in sight, on the text the reader has just put
  // in.
  if (!handled) view.dispatch(insert().scrollIntoView());
  event.preventDefault();
  return true;
}

/**
 * Which handling of an input method's composition the plugin runs. `"recording repair"` is the
 * repair this file holds (`repair` and the plugin below), which records every read of a
 * composition and takes those reads back at its end. `"held end, restarted write"` is the
 * prototype of `./composed-text.ts`, which leaves a composition Chromium still holds alone until
 * its end and writes its text then, and writes the text of a composition Chromium started again
 * after each of its updates. The repair stays in this file, unused, so that the two can be
 * compared.
 */
const COMPOSITION_HANDLING: "recording repair" | "held end, restarted write" =
  "held end, restarted write";

export const wholeTextInputPlugin = $prose(() => {
  if (COMPOSITION_HANDLING === "held end, restarted write")
    return composedTextPlugin({
      canPutOver,
      hostWrite,
      putInsertedText: (view, event, data) => putInsertedText(view, event, data, false),
      putOver,
    });
  // The composition being recorded, as its `compositionstart` made it, until the recording ends. A
  // recording of an earlier composition, one that never ended, belongs to another composition.
  let composition: Composition | null = null;
  // The composition this plugin ends itself, while the `compositionend` it sends ProseMirror for
  // it is dispatched: this plugin's own handler leaves that event alone.
  let endedHere: Composition | null = null;
  // The composition whose text held a line break at one of its updates, until that composition
  // ends: its end with no text, as when the person cancels it, is repaired as a commit of no
  // text. A later composition is another one, so it never ends as this one.
  let heldLineBreak: Composition | null = null;
  // The composition Chromium started again at least once, with no `compositionend` for the one it
  // lost, as after a write of the host's that ProseMirror drew in its blocks: its reads can stand
  // twice in the document, before that write and after it, so its end is repaired whatever its
  // text, as a commit or as a cancel.
  let restarted: Composition | null = null;
  // The text the composition being recorded held at its last update, which a write of the host's
  // that ends ProseMirror's composition, with no `compositionend`, leaves it with.
  let lastUpdate = "";
  let following: FollowingWrite[] = [];
  let nativeFollowing: FollowingWrite | null = null;
  const recordedWrite = (): number | null =>
    hostWrite() ??
    nativeFollowing?.write ??
    (keptAct?.event.type === "beforeinput" ? keptAct.write : null);
  const followingAt = (view: EditorView, write: number, text: string | null): FollowingWrite => ({
    before: {
      doc: view.state.doc,
      selection: view.state.selection,
      storedMarks: view.state.storedMarks,
    },
    index: wholeTextInputKey.getState(view.state)?.steps.length ?? 0,
    range: composedRange(wholeTextInputKey.getState(view.state)?.steps ?? []),
    originalText: lineFeedText(lastUpdate).text,
    text,
    update: "",
    write,
  });
  // The composition ProseMirror composed as the outermost write of the host's in progress began
  // (`asTheHost`), until that write ends. Its recorded changes supply the state before the write,
  // after any DOM read the host call flushed.
  let hostBegan: Composition | null = null;
  // The keydown that ended a dropped composition before it acted (`endBeforeAnAct`): its own
  // insert runs no input rule, as when ProseMirror read it while composing. The key's
  // `beforeinput` comes in the key's own task; the end of that task, and any other act, clear it,
  // so that a key no insert follows, as one a keymap takes, leaves no unruled insert behind.
  let unruledKey: KeyboardEvent | null = null;
  // While the repair of a composition an act of the reader's ended runs (`endBeforeAnAct`), the
  // changes of every transaction the view applies, over which the caret the act found is mapped:
  // `mapping`, up to the view's state `seen`, and `whole` false where a state the view took was
  // made by no transaction this plugin saw. The rebuild of a local history applies transactions
  // to states of its own, which `appendTransaction` sees as well: it keeps the transactions that
  // made each state (`madeBy`), and the view's `update` appends those of the states the view took.
  let repairing: { readonly mapping: Mapping; seen: EditorState; whole: boolean } | null = null;
  // The end of the composition that ended last, while it waits (`end`), until `finish` finishes
  // it. There is one at a time: a later end, composition or act finishes it first.
  let waiting: WaitingEnd | null = null;
  // The reader's paste, cut or drop made while a composition is recorded, counted as a write of
  // the host's from the capture of its event until the listeners of that event have run
  // (`keepTheAct`), with the function that ends that write.
  let keptAct: { readonly event: Event; readonly end: () => void; readonly write: number } | null =
    null;
  /** Finishes the end that waits, where one does: ends its composition's recording, puts the
   *  host's undo events made meanwhile below the composition's in an editor whose Undo is
   *  ProseMirror history's, repairs the composition with its text where it needs a repair and
   *  ProseMirror no longer composes, and ends its step of the shared history. A destroyed view
   *  gets neither. Answers where the repair's committed text ends (`repair`), undefined where it
   *  put in none. */
  const finish = (view: EditorView, scroll = true): number | undefined => {
    const ended = waiting;
    if (ended === null) return;
    waiting = null;
    const { composition: ending, text } = ended;
    if (composition === ending) composition = null;
    if (view.isDestroyed || view.composing) {
      ending.step?.join();
      return;
    }
    const after = following;
    following = [];
    nativeFollowing = null;
    const recording = text === null ? null : wholeTextInputKey.getState(view.state);
    const end =
      text !== null && recording?.composition === ending
        ? repair(view, recording, text, null, scroll, after)
        : undefined;
    // A repair with host history settles that history after reverting its reads. A composition
    // that needs no repair, or whose repair could not apply, still ends its hold here.
    ending.history?.end(view);
    // The composition's reads and its repair's writes are one step, unless the repair has folded
    // them already.
    ending.step?.join();
    return end;
  };
  /**
   * Ends the composition `ending`, with `text` to repair it with: the text it committed, empty for
   * a composition that held a line break and was cancelled, and null for one that needs no repair.
   * ProseMirror reads the composition's last edit after its `compositionend`, in a microtask, with
   * the composition's meta (`editHandlers.compositionend`): the end waits, and the recording and
   * the composition's step of the shared history go on, so that the read is in them. `finish`
   * finishes the end a task later, unless a later composition or act of the reader's finishes it
   * first (`finishFirst`). An end that still waits is finished first.
   */
  const end = (view: EditorView, ending: Composition, text: string | null): void => {
    finish(view);
    const ended: WaitingEnd = { composition: ending, text };
    waiting = ended;
    setTimeout(() => {
      if (waiting === ended) finish(view);
    });
  };
  /**
   * Has ProseMirror read the page, and then finishes the end that waits, where one does, right
   * before a composition or an act of the reader's that would replace its recording or its step of
   * the shared history, or go into them. ProseMirror reads the page with its DOM observer's
   * `flush`, as its own `compositionstart` does before anything else, and its keydown before the
   * key's `handleKeyDown` (`patches/prosemirror-view@1.42.3.patch`): the composition's last edit
   * can still wait unread there, in the observer's queue, where `compositionend` put it for its
   * microtask's read, as where no microtask ran between the end and this act. That read is then
   * the composition's: the repair takes it back with the composition's other reads, and its write
   * is in the composition's step. `readThePage` reads nothing while such a change waits, which
   * would leave it to a read after the act. `flush` itself leaves a read ProseMirror has put off on
   * purpose (`flushSoon`), as on Android after a Backspace, to ProseMirror's own timer, as its
   * `compositionstart` does. A new composition has the page read where no end waits too: an edit
   * of the reader's that ProseMirror has not read yet, such as a key typed right before the
   * composition, is read before the composition opens its recording and its step of the shared
   * history, so that its repair keeps that edit and its Undo takes back the composition alone.
   * The listener before an act (`beforeAnAct`) calls this only where an end waits. While
   * ProseMirror composes it reads each change as its `MutationObserver` delivers it, and nothing
   * is read here, as at its own `compositionstart`.
   */
  const finishFirst = (view: EditorView): void => {
    if (!view.composing) domObserverOf(view).flush();
    finish(view);
  };
  /** Ends the composition `ending`, which the browser lost and sends no `compositionend` for, as
   *  at its end with `data` (`end`), and sends ProseMirror the `compositionend` the browser did
   *  not, which this plugin's own handler leaves alone, so that ProseMirror composes no more.
   *  Before an act, the event carries no text for a deferred input-rule pass: the repair runs the
   *  composed text's rules itself, and that later pass would read the act's text instead. */
  const endLost = (
    view: EditorView,
    ending: Composition,
    data: string,
    beforeAct = false
  ): void => {
    end(view, ending, data);
    const { ownerDocument } = view.dom;
    const Ended = ownerDocument.defaultView?.CompositionEvent ?? CompositionEvent;
    endedHere = ending;
    try {
      view.dom.dispatchEvent(new Ended("compositionend", { data: beforeAct ? "" : data }));
    } finally {
      endedHere = null;
    }
  };
  /**
   * Ends `ending`, a composition the browser may have dropped, right before an act of the reader's
   * outside it (`actsOutside`), or as the editor loses focus, as a commit of its last update
   * (`endLost`), and repairs it at once (`finish`), so that the act acts on the repaired document.
   * ProseMirror reads the page first, as its own keydown does: the composition's last edit goes
   * into the recording, and the selection is the page's, as a click put it. The repair puts the
   * caret after the committed text, and the page's selection then goes back where the reader put
   * it, so that the act acts there, as with no composition. The text the composition showed is the
   * range its own steps put in (`composedRange`), which takes in no change of a collaborator's or
   * of the host's made meanwhile. Each end of the selection at or outside that range is mapped
   * over the repair: an end at or before the range's start stays before what the repair puts in
   * there, and an end at or after its end goes after it. An end strictly inside the range goes to
   * the same offset of the committed text, where the range shows that text; where its offset
   * cannot be found, only that end falls back to after the committed text.
   */
  const endBeforeAnAct = (view: EditorView, ending: Composition, scroll = true): void => {
    const text = lineFeedText(lastUpdate).text;
    endLost(view, ending, lastUpdate, true);
    domObserverOf(view).flush();
    const caret = view.state.selection;
    const reads = view.state.doc;
    const recording = wholeTextInputKey.getState(view.state);
    const composed = recording?.composition === ending ? composedRange(recording.steps) : null;
    const mapping = new Mapping();
    const repaired = { mapping, seen: view.state, whole: true };
    repairing = repaired;
    let end: number | undefined;
    try {
      end = finish(view, scroll);
    } finally {
      repairing = null;
    }
    if (view.isDestroyed || view.state.doc === reads || !repaired.whole) return;
    // Where the composition's own committed text ends, which a new composition's text put in
    // after it does not move (`repair`).
    const committedEnd = end ?? view.state.selection.head;
    const sameWords = composed !== null && wordsBetween(reads, composed.from, composed.to) === text;
    const mappedEnd = (pos: number): number => {
      if (composed === null || pos <= composed.from || pos >= composed.to)
        return mapping.map(pos, composed !== null && pos <= composed.from ? -1 : 1);
      const offset = wordsBetween(reads, composed.from, pos).length;
      return (
        (sameWords ? offsetInto(view.state.doc, committedEnd, text, offset) : null) ?? committedEnd
      );
    };
    let selection: Selection;
    if (caret instanceof TextSelection) {
      selection = TextSelection.between(
        view.state.doc.resolve(mappedEnd(caret.anchor)),
        view.state.doc.resolve(mappedEnd(caret.head))
      );
    } else {
      selection = caret.map(view.state.doc, {
        map: mappedEnd,
        mapResult: (pos) =>
          mapping.mapResult(pos, composed !== null && pos <= composed.from ? -1 : 1),
      });
      // A node selected inside the composed text is a node of the committed text too, as a hard
      // break is: it stays selected there, where the text shows the committed text.
      if (
        caret instanceof NodeSelection &&
        sameWords &&
        composed !== null &&
        caret.from >= composed.from &&
        caret.to <= composed.to
      ) {
        const offset = wordsBetween(reads, composed.from, caret.from).length;
        const at = offsetInto(view.state.doc, committedEnd, text, offset);
        if (at !== null && view.state.doc.nodeAt(at)?.type === caret.node.type)
          selection = NodeSelection.create(view.state.doc, at);
      }
    }
    if (!selection.eq(view.state.selection)) view.dispatch(view.state.tr.setSelection(selection));
  };
  /**
   * Ends the composition `ending`, which the host's write `write` ended with no `compositionend`:
   * ProseMirror stops composing where a transaction sets stored marks, as a reference pick does
   * (`updateStateInner`), before the plugins' views see the write, so this runs once the write
   * returns, outside its dispatch. A composition of one line that Chromium never started again
   * needs no repair: its reads are one undo step, below the write's, which stays open for a key
   * typed right after it, as a pick of typed words does. Any other, multiline or started again, is
   * repaired with the text of its last update, and the write goes in again over that text
   * (`repair`). Its end waits for nothing: ProseMirror composes no more, and no read of it is due.
   */
  const endedByTheHost = (view: EditorView, ending: Composition, write: number): void => {
    composition = null;
    const again = restarted === ending;
    heldLineBreak = null;
    restarted = null;
    const text = lastUpdate;
    const recording = wholeTextInputKey.getState(view.state);
    if (text !== "" && (again || LINE_BREAK.test(text)) && recording?.composition === ending) {
      const changed = recording.steps.find(
        (entry): entry is HostChange => "own" in entry && entry.write === write
      );
      if (changed !== undefined) {
        const { doc, selection, storedMarks } = view.state;
        repair(view, recording, text, {
          after: { doc, selection, storedMarks },
          before: { doc: changed.before, selection: changed.selection },
          write,
        });
      }
    }
    // A repair settles both holds itself; these end the hold of a composition it did not repair,
    // with the write's undo step above the composition's.
    ending.history?.keep(view);
    ending.step?.join(write);
  };
  /** The composition the plugin records that the browser may have lost: one Chromium started
   *  again, or whose text held a line break, which no end has reached yet, whether ProseMirror
   *  still composes it or stopped composing at a press of the mouse; null where there is none. */
  const mayBeLost = (view: EditorView): Composition | null => {
    const ending = composition;
    if (
      ending === null ||
      (restarted !== ending && heldLineBreak !== ending && nativeFollowing === null)
    )
      return null;
    return wholeTextInputKey.getState(view.state)?.composition === ending ? ending : null;
  };
  /** Ends the write of the host's a kept act counts as (`keepTheAct`), where one is open. */
  const endTheKeptAct = (): void => {
    const act = keptAct;
    if (act === null) return;
    keptAct = null;
    act.end();
  };
  /**
   * Counts `event`, the reader's paste, cut or drop (`KEPT_ACTS`) while the plugin records a
   * composition, as a write of the host's (`beginHostWrite`) until the listeners of the event
   * have run, ProseMirror's own among them, which make its change: the change stays through the
   * composition's repair as a separate Undo step. An act wholly outside the composed range stays
   * below the text's step. A replacement touching that range goes in after the text, over the
   * range its own steps changed (`actChange`), so its deletion is not restored by the commit. The
   * act commits nothing first, so a later commit of a composition the browser still held repairs
   * it once, and one the browser dropped is committed by the act after it, or as the editor loses
   * focus. While ProseMirror still composes, ProseMirror leaves a paste to the browser, as with no
   * plugin. The write ends at the plugin's listener of the event's bubble on the editable, which
   * comes after ProseMirror's own; where a listener before it stops the event, it ends at the next
   * act or a task later.
   */
  const keepTheAct = (view: EditorView, event: Event): void => {
    const overlapping = !view.composing && mayBeLost(view) !== null;
    const entry = followingAt(view, -1, null);
    const end = beginHostWrite();
    const act = { end, event, write: currentHostWrite };
    keptAct = act;
    const { from, to } = entry.before.selection;
    if (overlapping && entry.range !== null && from < entry.range.to && to > entry.range.from)
      following.push({ ...entry, write: currentHostWrite });
    setTimeout(() => {
      if (keptAct === act) endTheKeptAct();
    });
  };
  /**
   * Ends a composition the browser may have dropped as the editor loses focus, where ProseMirror
   * stopped composing it at a press of the mouse and no end of it has reached the plugin: with
   * no act after the press to commit it (`actsOutside`), its reads would stay unrepaired, doubled
   * or split, until the reader came back. The browser gives a composition it still holds its
   * `compositionend` as the focus leaves, which the plugin repairs as at any end, so the plugin
   * looks a task after the blur, once those events have run, and commits only a composition that
   * is still recorded with no end, with its last update, as before an act (`endBeforeAnAct`),
   * which leaves the reader's selection where it was and requests no scroll after focus has left.
   */
  const endAtTheBlur = (view: EditorView): void => {
    setTimeout(() => {
      if (view.isDestroyed || view.composing) return;
      const lost = mayBeLost(view);
      if (lost !== null) endBeforeAnAct(view, lost, false);
    });
  };
  return new Plugin<Recording | null>({
    key: wholeTextInputKey,
    filterTransaction(tr) {
      (waiting?.composition ?? composition)?.history?.separate(tr);
      return true;
    },
    appendTransaction(transactions, before, after) {
      (waiting?.composition ?? composition)?.history?.count(transactions, before, after);
      // Each state a repair leaves, with the transactions that made it (`appliedSince`).
      if (repairing !== null || tracking > 0) madeBy.set(after, { before, transactions });
      return null;
    },
    state: {
      init: () => null,
      apply(tr, recording, before) {
        if (composition === null || !tr.docChanged) {
          return recording?.composition === composition ? recording : null;
        }
        // ProseMirror reads a block split the composition made as Enter, through the Enter key's
        // handlers, with no `"composition"` meta, so the recording starts at the first change
        // after `compositionstart`, whichever transaction makes it.
        const meta: unknown = tr.getMeta("composition");
        const steps = recordedSteps(tr, before, recordedWrite());
        if (recording?.composition === composition) {
          return {
            ...recording,
            meta: meta ?? recording.meta,
            steps: [...recording.steps, ...steps],
          };
        }
        const { doc, selection, storedMarks } = before;
        return { before: { doc, selection, storedMarks }, composition, meta, steps };
      },
    },
    // Each act of the reader's on the editable finds the end before it finished (`finishFirst`):
    // its handlers, Undo's among them, and the browser's own edit act on the repaired document,
    // and nothing of the act goes into the composition's recording, whose repair would take it
    // back, or into its step. A listener of the capture phase on the editable runs before every
    // listener ProseMirror adds there for the bubble phase, and so before the view's and each
    // plugin's `handleDOMEvents` and ProseMirror's own handlers, whatever the order of the plugins
    // (`./caret-before-enter.ts`). An act outside a composition the browser may have dropped
    // (`actsOutside`) first commits its last update (`endBeforeAnAct`). Keys and edits the browser
    // marks as part of a composition, and a `beforeinput` of a composition's input, belong to it
    // and finish nothing. A paste, a cut or a drop while a composition is recorded commits nothing
    // and is kept, as a write of the host's is (`keepTheAct`), and the editable's blur ends a
    // composition the browser may have dropped that no act after a press has ended (`endAtTheBlur`).
    view(view) {
      // The host's writes, while ProseMirror composes, as `asTheHost` begins and ends each.
      const host = {
        begin: () => {
          hostBegan = composition !== null && view.composing ? composition : null;
        },
        end: (write: number) => {
          const began = hostBegan;
          hostBegan = null;
          if (began === null || view.isDestroyed || view.composing) return;
          const ending = began;
          if (composition !== ending || waiting?.composition === ending) return;
          endedByTheHost(view, ending, write);
        },
      };
      hostListeners.add(host);
      const editable = view.dom;
      const beforeAnAct = (event: Event): void => {
        endTheKeptAct();
        if (event.type !== "beforeinput") unruledKey = null;
        const ending = actsOutside(event) ? mayBeLost(view) : null;
        if (ending !== null) {
          endBeforeAnAct(view, ending);
          if (event.type === "keydown") {
            const key = event as KeyboardEvent;
            unruledKey = key;
            setTimeout(() => {
              if (unruledKey === key) unruledKey = null;
            });
          }
        }
        const { inputType, isComposing } = event as Partial<InputEvent>;
        const ofTheComposition =
          isComposing === true ||
          (inputType !== undefined && COMPOSITION_INPUT[inputType] === true);
        if (waiting !== null && !view.composing && !ofTheComposition) finishFirst(view);
        const kept =
          (KEPT_ACTS as readonly string[]).includes(event.type) ||
          (event.type === "beforeinput" &&
            inputType !== undefined &&
            KEPT_INPUT[inputType] === true);
        if (composition !== null && kept) keepTheAct(view, event);
      };
      const afterAnAct = (event: Event): void => {
        if (keptAct?.event === event) endTheKeptAct();
      };
      const onBlur = (): void => endAtTheBlur(view);
      for (const type of ACTS) editable.addEventListener(type, beforeAnAct, { capture: true });
      for (const type of KEPT_ACTS) editable.addEventListener(type, afterAnAct);
      editable.addEventListener("blur", onBlur);
      // ProseMirror's native handlers, microtasks, timers and MutationObserver callback look up
      // this observer's `flush` at each read, as `readThePage` and `finishFirst` do. A read belongs
      // to the reader even inside a host call: its dispatches, including synthetic Enter and
      // Backspace with no composition meta and appended transactions, remain reader-owned.
      // Suspend only the outer host scope: an explicit `asTheHost` inside the read still counts.
      const observer = domObserverOf(view);
      const inherited = !Object.hasOwn(observer, "flush");
      const { flush } = observer;
      const asTheReader = function (this: unknown, ...args: unknown[]) {
        const writes = hostWrites;
        hostWrites = 0;
        try {
          return Reflect.apply(flush, this, args);
        } finally {
          hostWrites = writes;
        }
      };
      observer.flush = asTheReader;
      return {
        // Each state the view took during a repair an act ended, from the last one seen: the
        // mappings that made them, in order. An update inside another plugin view's update is
        // seen first, and the outer one then finds nothing new.
        update: () => {
          const repair = repairing;
          if (repair === null || !repair.whole) return;
          const made: (readonly Mapping[])[] = [];
          for (let state = view.state; state !== repair.seen; ) {
            const by = madeBy.get(state);
            if (by === undefined) {
              repair.whole = false;
              return;
            }
            // A transaction that takes the reads back in one step carries the finer mapping of
            // the steps that took them back one by one (`takenBackKey`).
            made.push(by.transactions.map((tr) => tr.getMeta(takenBackKey) ?? tr.mapping));
            state = by.before;
          }
          for (let index = made.length - 1; index >= 0; index -= 1)
            for (const mapping of made[index]) repair.mapping.appendMapping(mapping);
          repair.seen = view.state;
        },
        destroy: () => {
          endTheKeptAct();
          hostListeners.delete(host);
          hostBegan = null;
          for (const type of ACTS) {
            editable.removeEventListener(type, beforeAnAct, { capture: true });
          }
          for (const type of KEPT_ACTS) editable.removeEventListener(type, afterAnAct);
          editable.removeEventListener("blur", onBlur);
          if (observer.flush !== asTheReader) return;
          if (inherited) Reflect.deleteProperty(observer, "flush");
          else observer.flush = flush;
        },
      };
    },
    props: {
      handleDOMEvents: {
        beforeinput(view, event) {
          const { data } = event;
          const unruled = unruledKey !== null;
          unruledKey = null;
          if (event.inputType !== "insertText" || data === null) return false;
          let committed = false;
          if (view.composing || mayBeLost(view) !== null) {
            // Chromium loses a composition whose text holds a line break once ProseMirror draws
            // the blocks it split again, or one it started again after a write of the host's, and
            // then commits that text as this plain insert, with no `compositionend`: ProseMirror
            // would stay composing, and the browser's edit would put the text in a second time
            // beside the composition's own reads. So, for a composition this plugin records, an
            // insert holding a line break is its commit: the plugin prevents the browser's edit,
            // repairs the composition as at its end, and sends ProseMirror the `compositionend`
            // the browser did not. A composition Chromium started again takes any plain insert as
            // its commit: an input method can commit a candidate no update carried. The commit of
            // one that held a line break and was never started again carries its line break, so
            // an insert with none, as an emoji picker or dictation sends, is no commit of it: its
            // last update is committed first (`endBeforeAnAct`), and the insert goes in after it
            // as an insert a task later would, through the input rules: it came with no key, and
            // only the key that ends a dropped composition runs no rule on its own insert. The
            // plugin still puts it in itself, through every `handleTextInput` as ProseMirror's read
            // of the browser's edit would, so that the browser's edit does not land in the blocks
            // the repair has just drawn again in this very event. So too where ProseMirror stopped
            // composing at a press of the mouse with no end of it reaching the plugin
            // (`mayBeLost`). A typed key ended the dropped composition in the capture listener
            // already and reaches this handler with the composition ended.
            const ending = composition;
            if (ending === null || wholeTextInputKey.getState(view.state)?.composition !== ending)
              return false;
            if (nativeFollowing !== null) {
              nativeFollowing.text = data;
              event.preventDefault();
              endLost(view, ending, lastUpdate);
              return true;
            }
            if (LINE_BREAK.test(data) || restarted === ending) {
              event.preventDefault();
              endLost(view, ending, data);
              return true;
            }
            if (heldLineBreak !== ending) return false;
            endBeforeAnAct(view, ending);
            committed = true;
          }
          if (!data || (!unruled && !committed && !LINE_BREAK.test(data))) return false;
          return putInsertedText(view, event, data, unruled);
        },
        compositionstart(view) {
          unruledKey = null;
          // Chromium starts a composition again, with no `compositionend` for the one it lost, once
          // ProseMirror draws again the blocks a growing composition split: ProseMirror still
          // composes, and the new composition goes on with the same words. The recording goes on
          // too, as the same composition's, so that the repair takes back every read of those
          // words, and a line break the lost composition held still makes an end with no text a
          // cancel. Any other composition opens a step of its own in a shared history, which the
          // one Chromium starts again goes on in. ProseMirror reads the page first, and the end of
          // the composition before it, where it still waits, is finished first (`finishFirst`), so
          // that the new composition takes neither an edit made before it nor that composition's
          // recording or step. After a press left a dropped composition recorded, repairing here
          // would redraw the paragraph that holds the new native anchor before ProseMirror's own
          // compositionstart handler can protect it. Keep the new reads as a separate write and
          // defer the repair until its end; both committed texts then get their own Undo steps.
          // So too where the composition before it has ended and its repair still waits, as where
          // an input method commits and starts the next composition in one task: the repair
          // waits for the new composition's end, with the text the earlier one committed.
          if (composition === null || !view.composing) {
            const lost = mayBeLost(view);
            const held =
              waiting !== null &&
              waiting.text !== null &&
              waiting.composition === composition &&
              wholeTextInputKey.getState(view.state)?.composition === composition
                ? waiting
                : null;
            if ((lost !== null && waiting === null) || held !== null) {
              domObserverOf(view).flush();
              currentHostWrite += 1;
              nativeFollowing = followingAt(view, currentHostWrite, "");
              following.push(nativeFollowing);
              // The reads show the earlier composition's last update; its end commits its text.
              if (held !== null && held.text !== null) {
                waiting = null;
                lastUpdate = held.text;
              }
              return false;
            }
            finishFirst(view);
            const step = holdCompositionStep(view, {
              endedTheComposition: () => hostBegan !== null && !view.composing,
              write: recordedWrite,
            });
            composition = {
              history: step === null ? holdLocalCompositionStep(view, recordedWrite) : null,
              step,
            };
            heldLineBreak = null;
            restarted = null;
            lastUpdate = "";
          } else {
            restarted = composition;
          }
          return false;
        },
        compositionupdate(_view, event) {
          // An update carries the whole text the composition holds at that point.
          if (composition === null) return false;
          if (nativeFollowing !== null) {
            nativeFollowing.text = event.data;
            nativeFollowing.update = event.data;
            return false;
          }
          lastUpdate = event.data;
          if (LINE_BREAK.test(event.data)) heldLineBreak = composition;
          return false;
        },
        compositionend(view, event) {
          const ending = composition;
          const held = ending !== null && heldLineBreak === ending;
          const again = ending !== null && restarted === ending;
          heldLineBreak = null;
          restarted = null;
          if (ending !== null && ending === endedHere) return false;
          if (nativeFollowing !== null && ending !== null) {
            nativeFollowing.text = event.data;
            end(view, ending, lastUpdate);
            return false;
          }
          const { data } = event;
          // A text that holds a line break is a commit to repair, and so is no text at all where
          // the composition held a line break earlier: the person cancelled it, and the repair
          // takes back what the browser left of it. A composition Chromium started again is
          // repaired whatever its text.
          if (ending === null || !(again || (data ? LINE_BREAK.test(data) : held))) {
            // A composition that needs no repair is recorded no further. Its end still waits, so
            // that ProseMirror's read of its last edit after the end is in its step (`end`).
            composition = null;
            if (ending !== null) end(view, ending, null);
            return false;
          }
          end(view, ending, data);
          return false;
        },
        keydown(view, event) {
          // Once the browser has lost a composition whose text holds a line break, as Chromium
          // can when ProseMirror draws the split blocks again, the input method's cancel sends no
          // update, input or `compositionend`: ProseMirror stays composing, and the composition's
          // reads stay in the document. The browser marks the Escape the person presses then as
          // no part of a composition (`isComposing` false), where ProseMirror still composes: that
          // Escape is the cancel of such a composition this plugin records, and the plugin repairs
          // it as an end with no text and sends ProseMirror the `compositionend` the browser did
          // not. It prevents the key and answers true, so that no handler of the editor after this
          // one takes it, and stops its propagation, so that no listener on the page it would
          // bubble up to takes it as a key of its own. A listener that ran before the editor's,
          // as one the page set to capture keys, has seen the key already. An Escape the browser
          // marks as part of a composition belongs to a composition the browser still holds,
          // which ends it itself.
          const ending = composition;
          if (
            event.key !== "Escape" ||
            event.isComposing ||
            !view.composing ||
            ending === null ||
            heldLineBreak !== ending ||
            wholeTextInputKey.getState(view.state)?.composition !== ending
          )
            return false;
          event.preventDefault();
          event.stopPropagation();
          if (nativeFollowing !== null) {
            nativeFollowing.text = "";
            endLost(view, ending, lastUpdate);
          } else endLost(view, ending, "");
          return true;
        },
      },
    },
  });
});
