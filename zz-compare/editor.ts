// The Proof editor's side of the comparison: the checkout's editor harness and textarea helper,
// imported by path at run time (--root names the checkout, so neither can be imported
// statically); the editor's document read as `listItems` and `listBlocks` read Markdown; and words
// put into the editor along each typing path (`Editor.put`).
import { existsSync } from "node:fs";
import { join } from "node:path";
import { type CaseSpec, editorPlace, type ItemPlaces, type Key, PLACEHOLDER, type Place, r7Offset } from "./cases.ts";
import { type Block, type GfmItem, HARD_BREAK, htmlBlockValue, HTML_PARAGRAPH, inlineOffset, type Leaf, serializeLeaves, type SourceLeaf, tableWords, withBodyRow } from "./items.ts";
import type { TypingHelper, TypingPath } from "./typing.ts";

// ProseMirror, as far as this tool reads and drives it.
interface PmMark {
  readonly type: { readonly name: string };
  readonly attrs: Readonly<Record<string, unknown>>;
}
export interface PmNode {
  readonly type: { readonly name: string };
  readonly attrs: Readonly<Record<string, unknown>>;
  readonly firstChild: PmNode | null;
  readonly textContent: string;
  readonly isLeaf: boolean;
  readonly isText: boolean;
  readonly text?: string;
  readonly marks: readonly PmMark[];
  readonly content: { readonly size: number };
  forEach(f: (child: PmNode, offset: number) => void): void;
  toJSON(): unknown;
}

/** A paragraph's inline content as leaves, with the marks and atoms `markdownLeaves` reads from
 *  Markdown: strong, emphasis, strikethrough (`delete`), inline code (`code`), a link with its
 *  address; a picture, an HTML node, a hard break and a footnote call (its label) as atoms. */
function editorLeaves(paragraph: PmNode): Leaf[] {
  const mark = ({ type, attrs }: PmMark) =>
    ({ emphasis: "emphasis", inlineCode: "code", strike_through: "delete", strong: "strong" })[type.name] ??
    (type.name === "link" ? `link:${String(attrs.href ?? "")}` : `mark:${type.name}`);
  const leaves: Leaf[] = [];
  paragraph.forEach((child) => {
    const marks = child.marks.map(mark);
    if (child.isText) leaves.push({ kind: "text", marks, value: child.text ?? "" });
    else if (child.type.name === "image")
      leaves.push({ kind: "atom", marks, value: `![${String(child.attrs.alt ?? "")}](${String(child.attrs.src ?? "")})` });
    else if (child.type.name === "html") leaves.push({ kind: "atom", marks, value: String(child.attrs.value ?? "") });
    else if (child.type.name === "hardbreak") leaves.push({ kind: "atom", marks, value: HARD_BREAK });
    else if (child.type.name === "footnote_reference") leaves.push({ kind: "atom", marks, value: `[^${String(child.attrs.label ?? "")}]` });
    else leaves.push({ kind: "atom", marks, value: `{${child.type.name}}` });
  });
  return leaves;
}
interface PmTransaction {
  setSelection(selection: unknown): PmTransaction;
  delete(from: number, to: number): PmTransaction;
  setMeta(key: string, value: unknown): PmTransaction;
  replaceSelection(slice: unknown): PmTransaction;
  replaceSelectionWith(node: unknown, inheritMarks?: boolean): PmTransaction;
}
interface PmSlice {
  readonly openStart: number;
  readonly openEnd: number;
  readonly content: { readonly childCount: number; readonly firstChild: unknown };
}
/** The editor's state: immutable, so a state kept after the key is that moment whole, the
 *  plugins' own states included. */
export interface PmState {
  readonly doc: PmNode;
  readonly tr: PmTransaction;
  readonly selection: { readonly $from: unknown };
}
export interface PmView {
  readonly state: PmState;
  readonly dom: { focus(): void };
  dispatch(transaction: PmTransaction): void;
  updateState(state: PmState): void;
  someProp(name: "handlePaste", f: (handle: (view: PmView, event: unknown, slice: PmSlice) => boolean) => boolean): boolean;
}
export interface MarksEditor {
  readonly view: PmView;
  readonly handle: { getMarkdown(): string };
}
export interface Editor {
  /** Runs `run` in a fresh editor over `seed`, each item whose words are `PLACEHOLDER` emptied
   *  first (`emptyPlaceholders`). */
  open(seed: string, run: (editor: MarksEditor) => void): Promise<void>;
  pressKey(view: PmView, chord: "Enter" | "Tab" | "Shift-Tab"): { readonly defaultPrevented: boolean };
  select(view: PmView, from: number, to: number): void;
  /** Puts `words` in at the editor's selection through the handling for `path`. */
  put(view: PmView, path: TypingPath, words: string): void;
}

// textarea-list-tab.ts's edits, as far as this tool applies them.
export interface TabEdit {
  readonly start: number;
  readonly end: number;
  readonly replacement: string;
  /** Where an offset of the old text stands in the new one. */
  map(position: number): number;
}
export interface NewlineEdit {
  readonly start: number;
  readonly end: number;
  readonly text: string;
  readonly caret: number;
}
export interface Helper extends TypingHelper {
  listTabEdit(text: string, caret: number, outdent: boolean): TabEdit | undefined;
  listSelectionTabEdit(text: string, from: number, to: number, outdent: boolean): TabEdit | undefined;
  listNewlineEdit(text: string, caret: number): NewlineEdit | undefined;
}

/** The checkout's textarea helper, imported by path at run time: every module of the list helper
 *  the checkout has, merged, so a checkout from before the helper was split into modules
 *  (`textarea-list-tab.ts` alone) and one after both answer the same names. */
export async function loadHelper(root: string): Promise<Helper> {
  const dir = join(root, "packages", "dispatch", "web", "src", "features", "conversation");
  const names = ["textarea-list-tab.ts", "textarea-list-newline.ts", "textarea-list-typing.ts", "textarea-list-keys.ts"];
  const modules = await Promise.all(
    names.filter((name) => existsSync(join(dir, name))).map((name) => import(join(dir, name)))
  );
  return Object.assign({}, ...modules) as Helper;
}

/** The checkout's editor harness and textarea helper, imported by path at run time. */
export async function loadEditor(root: string): Promise<{ editor: Editor; helper: Helper }> {
  const proofEditor = join(root, "packages", "proof-editor");
  const { withMarksEditor, pressKey, typeText } = await import(join(proofEditor, "tests", "marks-editor.ts"));
  const { TextSelection } = await import(join(proofEditor, "src", "testing.ts"));
  // The editor's own prosemirror-view and model, through the kit the editor is built on, so the
  // clipboard parser and the slice are the ones the editor's view runs.
  const { __parseFromClipboard: parseFromClipboard } = await import(
    Bun.resolveSync("@milkdown/kit/prose/view", proofEditor)
  );
  const { Slice } = await import(Bun.resolveSync("@milkdown/kit/prose/model", proofEditor));
  const helper = await loadHelper(root);
  const select = (view: PmView, from: number, to: number) => {
    view.dom.focus();
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, from, to)));
  };
  const open = (seed: string, run: (editor: MarksEditor) => void): Promise<void> =>
    withMarksEditor(
      seed,
      (editor: MarksEditor) => {
        emptyPlaceholders(editor.view);
        run(editor);
      },
      { proofMarks: false }
    );
  /** A browser's paste of plain text, as prosemirror-view's `doPaste` makes it: the clipboard
   *  parsed into a slice, offered to every `handlePaste` (the view's own first, which takes a
   *  paste into a table, then the Proof editor's clipboard plugin, which parses text/plain as
   *  Markdown, `src/clipboard-paste.ts`), and put in as it is where none takes it. The event
   *  carries text/plain alone, as a paste from a plain-text box does. Each `handleDOMEvents.paste`
   *  ProseMirror asks first, the file intake's, declines a clipboard with no files, so it is not
   *  asked. The plugin's DOM round trip asks `instanceof HTMLElement`, a global a browser has, so
   *  the paste runs with the window's. */
  const paste = (view: PmView, text: string) =>
    withWindowGlobals(["HTMLElement"], () => {
      const event = { clipboardData: { getData: (type: string) => (type === "text/plain" ? text : "") } };
      const slice: PmSlice | null = parseFromClipboard(view, text, "", false, view.state.selection.$from);
      if (view.someProp("handlePaste", (handle) => handle(view, event, slice ?? Slice.empty))) return;
      if (slice === null) return;
      const single = slice.openStart === 0 && slice.openEnd === 0 && slice.content.childCount === 1;
      const transaction = single
        ? view.state.tr.replaceSelectionWith(slice.content.firstChild, false)
        : view.state.tr.replaceSelection(slice);
      view.dispatch(transaction.setMeta("paste", true).setMeta("uiEvent", "paste"));
    });
  const put = (view: PmView, path: TypingPath, words: string) => {
    if (path === "keys") {
      // Each key at the caret the one before left: a character through ProseMirror's typing path
      // (its input rules among the `handleTextInput` props), a line break as the Enter key.
      for (const key of words) {
        if (key === "\n") pressKey(view, "Enter");
        else typeText(view, key);
      }
    } else if (path === "insert-text" || path === "composition") typeText(view, words);
    // For both transfer paths, compare the supplied plain text at the caret through the editor's
    // clipboard handler. Pointer-based placement by the drop indicator is outside this set.
    else paste(view, words);
  };
  return { editor: { open, pressKey, put, select }, helper };
}

/** Runs `run` with each of the window's `names` installed as a global, as a page's code sees
 *  them, and puts back what was there after. The harness installs only `document` and `window`. */
function withWindowGlobals<T>(names: readonly string[], run: () => T): T {
  const scope = globalThis as unknown as Record<string, unknown> & { window: Record<string, unknown> };
  const previous = names.map((name) => [name, Object.getOwnPropertyDescriptor(scope, name)] as const);
  for (const name of names) scope[name] = scope.window[name];
  try {
    return run();
  } finally {
    for (const [name, descriptor] of previous) {
      if (descriptor === undefined) Reflect.deleteProperty(scope, name);
      else Object.defineProperty(scope, name, descriptor);
    }
  }
}

export interface EditorItem {
  readonly item: GfmItem;
  /** Where the content of the item's first paragraph starts, or undefined when the item opens
   *  with another block; and that content's size. */
  readonly paragraphStart: number | undefined;
  readonly paragraphSize: number;
  readonly ownParagraphs: readonly { readonly block: number; readonly start: number }[];
  /** Whether that paragraph holds HTML nodes alone (`htmlOnly`). */
  readonly htmlOnly: boolean;
  /** Where that paragraph is other inline nodes followed by unmarked HTML nodes to its end, the
   *  editor's hold of words typed at the start of an HTML block (plan v129): the words before the
   *  first of those HTML nodes, read as an item's words are, and the HTML nodes' joined value.
   *  Undefined for any other paragraph, an HTML-only one included (`htmlTail`). */
  readonly htmlTail: { readonly words: string; readonly html: string } | undefined;
  /** The leaves of the item's first paragraph, read from the document (`editorLeaves`); none
   *  where the item opens with another block. */
  readonly leaves: readonly Leaf[];
}

/** Whether `paragraph` holds HTML nodes alone, with no words or marks outside them: how the editor
 *  holds an HTML block. */
function htmlOnly(paragraph: PmNode): boolean {
  let only = paragraph.firstChild !== null;
  paragraph.forEach((inline) => {
    only &&= inline.type.name === "html" && inline.marks.length === 0;
  });
  return only;
}

/** `EditorItem.htmlTail` of `paragraph`, from its own inline nodes. */
function htmlTail(paragraph: PmNode): EditorItem["htmlTail"] {
  const html: boolean[] = [];
  paragraph.forEach((inline) => html.push(inline.type.name === "html" && inline.marks.length === 0));
  const start = html.findLastIndex((each) => !each) + 1;
  if (start === 0 || start === html.length) return undefined;
  const leaves = editorLeaves(paragraph);
  return { html: serializeLeaves(leaves.slice(start)), words: serializeLeaves(leaves.slice(0, start)) };
}

/** Each cell's paragraph of each row of `table`: a table holds rows, a row cells (`table_header`
 *  or `table_cell`), a cell a paragraph. */
function tableParagraphs(table: PmNode): (PmNode | null)[][] {
  const rows: (PmNode | null)[][] = [];
  table.forEach((row) => {
    const cells: (PmNode | null)[] = [];
    row.forEach((cell) => cells.push(cell.firstChild?.type.name === "paragraph" ? cell.firstChild : null));
    rows.push(cells);
  });
  return rows;
}

/** The document's list items in document order, read as `listItems` reads Markdown: an item's own
 *  words are its first paragraph's leaves with their marks, its depth counts the list items
 *  around it and itself, and `checked` is its box. */
export function editorItems(doc: PmNode): EditorItem[] {
  const items: EditorItem[] = [];
  const visit = (node: PmNode, contentStart: number, parent: string | null, depth: number) => {
    node.forEach((child, offset) => {
      const at = contentStart + offset;
      if (child.type.name === "list_item") {
        const first = child.firstChild;
        const paragraph = first?.type.name === "paragraph" ? first : null;
        const leaves = paragraph === null ? [] : editorLeaves(paragraph);
        const words = serializeLeaves(leaves);
        const checked = child.attrs.checked;
        const ownParagraphs: { block: number; start: number }[] = [];
        let block = 0;
        child.forEach((node, offset) => {
          if (node.type.name === "paragraph") ownParagraphs.push({ block, start: at + offset + 2 });
          block++;
        });
        items.push({
          htmlOnly: paragraph !== null && htmlOnly(paragraph),
          htmlTail: paragraph === null ? undefined : htmlTail(paragraph),
          item: [words, parent, depth + 1, typeof checked === "boolean" ? checked : null],
          leaves,
          paragraphSize: paragraph?.content.size ?? 0,
          paragraphStart: paragraph === null ? undefined : at + 2,
          ownParagraphs,
        });
        visit(child, at + 1, words, depth + 1);
      } else if (!child.isLeaf) visit(child, at + 1, parent, depth);
    });
  };
  visit(doc, 0, null, 0);
  return items;
}

/** The editor's place for `place` of `text`, whose items stand at `items` and are `editor` in the
 *  editor, for `key` and `scope`: where R7 puts the place's offset (`r7Offset`), mapped into the
 *  item's paragraph (`editorPlace`). The newline key's caret at the end of a line that ends in a
 *  hard break takes the break's later edge (O2, plans v202, v220 and v222), so the editor is
 *  pressed after the break. R2 touches an item whose words are empty where a selection's
 *  end reaches them, but the editor's Tab touches a paragraph with content only where the
 *  selection overlaps that content (`touchesParagraph` in `list-tab.ts`). So where GFM reads the
 *  item's words as empty and the editor's first paragraph of the item still holds content (the
 *  HTML block it holds as that paragraph), a selection's `end` there stands at that paragraph's
 *  end; its start and a caret stand at its start. Where the editor started from the box's
 *  difference (2) reading (`boxReadingSeed`), its items are the seed's (`seed.places`): the offset
 *  is mapped into the seed (`seed.offsetIn`) and stands in the seed item whose line holds it, the
 *  inner item of a line of two markers only past its marker's first character: table v44 puts a
 *  caret between the two markers, right before the inner marker included, in the outer item. */
export function editorPlaceOf(
  text: string,
  items: readonly ItemPlaces[],
  editor: readonly EditorItem[],
  place: Place,
  key: Key,
  scope: CaseSpec["scope"],
  emptyTasks: boolean,
  end = false,
  seed?: { readonly places: readonly ItemPlaces[]; readonly offsetIn: (offset: number) => number }
): number {
  const read = r7Offset(text, items, place, key, scope);
  const offset = seed === undefined ? read : seed.offsetIn(read);
  let index = place.item;
  if (seed !== undefined) {
    const lineStart = Math.max(...seed.places.filter((each) => each.lineStart <= offset).map((each) => each.lineStart));
    const onLine = seed.places.flatMap((each, at) => (each.lineStart === lineStart ? [at] : []));
    index = onLine.findLast((at) => seed.places[at].markerAt < offset) ?? onLine[0];
  }
  const item = (seed?.places ?? items)[index];
  const own = editor[index];
  const laterEdge = (leaves: readonly SourceLeaf[]) =>
    key !== "Enter"
      ? offset
      : leaves.find((leaf) => leaf.kind === "atom" && leaf.value === HARD_BREAK && leaf.start < offset && leaf.source[offset - leaf.start] === "\n")?.end ?? offset;
  if (key === "Enter") {
    const paragraph = item.ownParagraphs?.find((paragraph) => paragraph.from <= offset && offset <= paragraph.to);
    if (paragraph !== undefined) {
      const target = own.ownParagraphs.find((each) => each.block === paragraph.block);
      if (target === undefined) throw new Error(`no editor paragraph ${paragraph.block} at ${JSON.stringify({ text, offset, item: index })}`);
      return target.start + inlineOffset(paragraph.leaves, laterEdge(paragraph.leaves));
    }
  }
  const start = own.paragraphStart ?? 0;
  // GFM starts a task's words right after the one blank that ends its box, so further blanks open
  // the words; for the newline key a caret anywhere in those blanks is at the start of the words
  // (table v45, T-task-start-spaces), where the editor's Enter keeps them in the split item.
  const first = item.leaves[0];
  const opening = key === "Enter" && first?.kind === "text" && first.start === item.wordsStart ? (/^[ \t]*/.exec(first.source)?.[0].length ?? 0) : 0;
  const at = editorPlace(item, start, offset <= item.wordsStart + opening ? item.wordsStart : laterEdge(item.leaves), emptyTasks);
  return end && item.paragraphSize === 0 && own.paragraphStart !== undefined && at === start ? start + own.paragraphSize : at;
}

/** The document's blocks that are no list item's first paragraph, read as `listBlocks` reads
 *  Markdown (`Block`), with the editor's node names read as GFM's block kinds. An empty paragraph
 *  is no block: Markdown cannot write one, so neither box's Markdown holds it. */
export function editorBlocks(doc: PmNode): Block[] {
  const blocks: Block[] = [];
  let items = 0;
  const visit = (node: PmNode, parent: string | null, depth: number, quotes: number, inItem: boolean) => {
    let index = 0;
    node.forEach((child) => {
      const first = index++ === 0;
      const name = child.type.name;
      const at = (kind: string, words: string) => blocks.push([kind, words, parent, depth, quotes, items]);
      if (name === "list_item") {
        const paragraph = child.firstChild?.type.name === "paragraph" ? child.firstChild : null;
        items++;
        visit(child, paragraph === null ? "" : serializeLeaves(editorLeaves(paragraph)), depth + 1, quotes, true);
      } else if (inItem && first && name === "paragraph") return;
      else if (name === "bullet_list" || name === "ordered_list") visit(child, parent, depth, quotes, false);
      else if (name === "blockquote") {
        at("blockquote", "");
        visit(child, parent, depth, quotes + 1, false);
      } else if (name === "footnote_definition") {
        at("footnoteDefinition", String(child.attrs.label ?? ""));
        visit(child, parent, depth, quotes, false);
      } else if (name === "paragraph") {
        const words = serializeLeaves(editorLeaves(child));
        if (words !== "") at(htmlOnly(child) ? HTML_PARAGRAPH : "paragraph", words);
      } else if (name === "heading") at(`heading-${String(child.attrs.level ?? 0)}`, serializeLeaves(editorLeaves(child)));
      else if (name === "code_block") at("code", child.textContent);
      else if (name === "hr") at("thematicBreak", "");
      else if (name === "html") at("html", htmlBlockValue(String(child.attrs.value ?? "")));
      else if (name === "table")
        at("table", tableWords(withBodyRow(tableParagraphs(child).map((row) => row.map((paragraph) => (paragraph === null ? [] : editorLeaves(paragraph)))))));
      else at(name, child.textContent);
    });
  };
  visit(doc, null, 0, 0, false);
  return blocks;
}

/** Empties the first paragraph of each item whose words are `PLACEHOLDER`, so that each stands
 *  for a box-only line as an empty task item. One transaction, kept out of the undo history,
 *  before any key. */
function emptyPlaceholders(view: PmView): void {
  const spots = editorItems(view.state.doc).filter((each) => each.item[0] === PLACEHOLDER);
  if (spots.length === 0) return;
  let transaction = view.state.tr;
  for (const spot of spots.reverse()) {
    const at = spot.paragraphStart ?? 0;
    transaction = transaction.delete(at, at + PLACEHOLDER.length);
  }
  view.dispatch(transaction.setMeta("addToHistory", false));
}
