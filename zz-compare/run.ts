// Compares a textarea's list keys (textarea-list-tab.ts) with the Proof editor's over the generated
// set (cases.ts). Two steps, each run with bun from <root>/packages/proof-editor:
//
//   bun run.ts collect --root <checkout> --out <dir> [--shard i/n] [--texts <regex>]
//   bun run.ts compare --root <checkout> --out <dir> (--stand-in | --go) [--partial] [--list n] [--match <regex>]
//
// collect presses each case's key in both boxes, then, where the key changed both boxes, puts each
// word shape in along each typing path, and writes records-i-of-n.jsonl, and the editor's
// documents, each once, documents-i-of-n.json, with each one's own items and blocks and
// getMarkdown() beside it, states-i-of-n.json; shard 1 also holds the validation readings and each
// text's starting document. The Go step renders each documents file into renderings-i-of-n.json
// (run-job.sh).
// compare reads every shard in the directory, checks that they hold the whole generated set once
// (else the gate fails, or with --partial reads PARTIAL), and writes compare-<mode>/:
// results.jsonl, summary.txt and differs.txt. README.md says more.
import { closeSync, mkdirSync, openSync, readdirSync, readFileSync, writeFileSync, writeSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import {
  type CaseSpec,
  dimensionMatrix,
  type ItemPlaces,
  itemPlaces,
  type Key,
  type MdNode,
  offsetOf,
  pieceFamilyErrors,
  pieceMatrix,
  r7Offset,
  seededPlaces,
  placeLabel,
  planSet,
  type TextSpec,
  withPlaceholders,
} from "./cases.ts";
import {
  asTasks,
  type Block,
  blankItemWrittenBare,
  blocksAsTasks,
  codeSpanAsFence,
  definitionsOf,
  type CheckedHtml,
  type GfmItem,
  checkedHtmlBlocks,
  emptyItemHoldsMore,
  type HtmlReading,
  htmlStartAsBlock,
  htmlValuesOf,
  type HtmlTail,
  joinLinksSplitAtBreaks,
  laterBlockReadAsLazyLine,
  leadingLineFeedsWritten,
  leadingSpaceAsPadding,
  linkEdgeNbspMoved,
  linkEndSpaceDropped,
  linkSplitAlike,
  keyCaretAt,
  type Leaf,
  listBlocks,
  listItems,
  markdownLeaves,
  markEdgeDelimitersAsText,
  marksLostOnLoad,
  paragraphOwnership,
  personCaret,
  quotedEmptyItemAsWords,
  restoreHtmlPrefixes,
  sameBlocks,
  sameItems,
  startHtmlFails,
  terminalItemRunsBackslashed,
  terminalItemRunsDropped,
  terminalLinkBreakDropped,
  wordsAndHtmlOnOneLine,
  wordsBeforeHtml,
} from "./items.ts";
import {
  editorBlocks,
  type EditorItem,
  editorItems,
  editorPlaceOf,
  type Helper,
  loadEditor,
  loadHelper,
  type MarksEditor,
  type PmView,
} from "./editor.ts";
import { hangingKey, hangPressNamed } from "./hang-key.ts";
import {
  againstOwnDocument,
  BOX_THREW,
  CLASSES,
  type Compared,
  blankBeforeMarkerOnlyLines,
  blankParagraphCarried,
  boxReadingSeed,
  boxSplitColumnKept,
  classify,
  EDITOR_DEFECT,
  FAILING,
  HELD_EDITOR_MOVED,
  HELD_NO_OP,
  HELD_UNWITNESSED,
  htmlReadingOfBox,
  INTERLOCKED_CHAINS,
  interlockedChains,
  judgedClass,
  keptWords,
  type KeptWords,
  MARK_LOST_ON_LOAD,
  MODEL_THREW,
  NAMED,
  NATIVE_EDIT_BREACH,
  NO_OP_CHANGED,
  pathsDiffering,
  type ReadBackWitness,
  UNNEEDED_DROP,
  UNNEEDED_RESPELLING,
} from "./named.ts";
import { boxEmptySinkColumns, type DropJudgment, dropJudgment, movedEmptyMarkersAt, movedLinesAt, movedQuoteLinesAt, newItemLineAt, NO_OP_KINDS, type NoOpKind, noOpDecision, plainMoveAt, plainNewlineAt, READ_BACK_REASONS, type ReadBackRefusal, readBackRefusalAt, type RespellingJudgment, respellingJudgment } from "./noop.ts";
import { boundRule, boundsInWords, countWholeReads, type Overran, type Overrun, PRESS_CHILD, PressChild, READS_PER_PRESS, readTally, servePresses, type TimeAndMemory, wholeReads } from "./presses.ts";
import {
  type BoxConduct,
  holdsShapesAndPaths,
  type KeyPressed,
  openTyping,
  type PathTyped,
  shapesAt,
  textareaKey,
  TYPING_PATHS,
  type TypingListener,
  typingListener,
  type TypingPath,
  type TypedWords,
  type TypingTarget,
  newItemAbove,
  typedStage,
  WORD_SHAPES,
} from "./typing.ts";

const usage = `usage:
  bun run.ts collect --root <checkout> --out <dir> [--shard i/n] [--texts <regex>]
  bun run.ts compare --root <checkout> --out <dir> (--stand-in | --go) [--partial] [--list n] [--match <regex>]`;

function fail(message: string): never {
  console.error(message);
  process.exit(2);
}

interface Args {
  readonly command: "collect" | "compare";
  readonly list: number;
  /** compare lists on the console only the distinct cases whose `<text id> <key> <scope>` this
   *  matches. */
  readonly match: RegExp | undefined;
  readonly mode: "go" | "stand-in";
  /** compare reads a run that holds part of the set: its gate reads PARTIAL, never PASS. */
  readonly partial: boolean;
  readonly out: string;
  readonly root: string;
  readonly shard: { readonly index: number; readonly count: number };
  /** collect presses the keys only in the texts whose id this matches. */
  readonly texts: RegExp | undefined;
}

function parseArgs(argv: readonly string[]): Args {
  const [command, ...rest] = argv;
  const values = new Map<string, string>();
  const switches = new Set<string>();
  for (let index = 0; index < rest.length; index++) {
    const arg = rest[index];
    if (!arg.startsWith("--")) fail(`unexpected argument ${arg}\n${usage}`);
    const name = arg.slice(2);
    if (name === "go" || name === "stand-in" || name === "partial") {
      switches.add(name);
      continue;
    }
    const value = rest[++index];
    if (value === undefined) fail(`--${name} needs a value\n${usage}`);
    values.set(name, value);
  }
  const root = values.get("root");
  const out = values.get("out");
  if ((command !== "collect" && command !== "compare") || root === undefined || out === undefined)
    fail(usage);
  const shardFlag = values.get("shard") ?? "1/1";
  const shard = /^(\d+)\/(\d+)$/.exec(shardFlag);
  if (shard === null || Number(shard[1]) < 1 || Number(shard[1]) > Number(shard[2]))
    fail(`--shard takes i/n with 1 <= i <= n, not ${shardFlag}`);
  if (command === "compare" && Number(switches.has("go")) + Number(switches.has("stand-in")) !== 1)
    fail(`compare takes one of --go and --stand-in\n${usage}`);
  const texts = values.get("texts");
  return {
    command,
    list: Number(values.get("list") ?? 40),
    match: values.has("match") ? new RegExp(values.get("match") ?? "") : undefined,
    mode: switches.has("go") ? "go" : "stand-in",
    partial: switches.has("partial"),
    out: resolve(out),
    root: resolve(root),
    shard: { count: Number(shard[2]), index: Number(shard[1]) },
    texts: texts === undefined ? undefined : new RegExp(texts),
  };
}

interface Readers {
  /** The repository's reader, for the validation readings and the reading as parsed. */
  readonly gfmItems: (markdown: string) => readonly GfmItem[];
  /** GFM's tree of a text (task items, strikethrough, autolink literals, tables, footnotes), with
   *  positions, as the editor's Markdown is GFM. */
  readonly parse: (text: string) => MdNode;
  /** The list items of a text in that tree, their words with their marks (`listItems`). */
  readonly items: (markdown: string) => readonly GfmItem[];
  /** The blocks of a text outside its items' first paragraphs (`listBlocks`). */
  readonly blocks: (markdown: string) => readonly Block[];
  /** Each item's first paragraph as leaves, in document order. */
  readonly leaves: (markdown: string) => readonly (readonly Leaf[])[];
  /** Whether a name is one of HTML's character references (the checkout's
   *  `decodeNamedCharacterReference`), for R7's units. */
  readonly isReference: (name: string) => boolean;
}

/** The checkout's readers: `gfmItems`, and the `fromMarkdown` and GFM extensions, resolved from
 *  `gfmItems`'s directory, and `decodeNamedCharacterReference`, resolved from the directory of
 *  that `fromMarkdown`, whose own dependency it is (a checkout need not declare it itself). The
 *  checkout is named at run time (--root), so its modules cannot be imported statically. */
async function loadReaders(root: string): Promise<Readers> {
  const tests = join(root, "packages", "dispatch", "web", "src", "__tests__");
  const { gfmItems } = await import(join(tests, "markdown-list-items.ts"));
  const parser = Bun.resolveSync("mdast-util-from-markdown", tests);
  const { fromMarkdown } = await import(parser);
  const { gfm } = await import(Bun.resolveSync("micromark-extension-gfm", tests));
  const { gfmFromMarkdown } = await import(Bun.resolveSync("mdast-util-gfm", tests));
  const { decodeNamedCharacterReference } = await import(
    Bun.resolveSync("decode-named-character-reference", dirname(parser))
  );
  const parse = (text: string): MdNode =>
    fromMarkdown(text, { extensions: [gfm()], mdastExtensions: [gfmFromMarkdown()] });
  return {
    blocks: (markdown) => listBlocks(markdown, parse(markdown)),
    gfmItems,
    isReference: (name) => decodeNamedCharacterReference(name) !== false,
    items: (markdown) => listItems(markdown, parse(markdown)),
    leaves: (markdown) => {
      const tree = parse(markdown);
      const definitions = definitionsOf(tree);
      const out: Leaf[][] = [];
      const visit = (node: MdNode) => {
        if (node.type === "listItem") {
          const first = node.children?.[0];
          out.push(first?.type === "paragraph" ? markdownLeaves(markdown, first.children ?? [], definitions) : []);
        }
        for (const child of node.children ?? []) visit(child);
      };
      visit(tree);
      return out;
    },
    parse,
  };
}

/** Why the editor's items of a text do not stand for `expected`, its items as the textarea reads
 *  them, or undefined when they do: their count, words with their marks, parents, depths and
 *  boxes; the blocks outside the items' first paragraphs (`expectedBlocks` beside the editor's
 *  `blocks`); and each item's paragraph taking the inline size GFM's words of it take, so that the
 *  places of its marker line map into it. With `emptyTasks`, a box-only line's item has an empty
 *  paragraph. `linkSplit` says the items read alike only with each link a hard break splits read
 *  as one (`joinLinksSplitAtBreaks`), as Dispatch's tree holds them; the text's cases are then
 *  compared through that reading. `markLost` says the editor's loaded document holds fewer marks
 *  or words than GFM's reading (`expectedLeaves`), item by item at the same depths with the same
 *  boxes (`marksLostOnLoad`): the text's cases are still pressed, and judged by GFM's reading
 *  (`MARK_LOST_ON_LOAD`). */
function baselineDiffers(
  expected: readonly GfmItem[],
  expectedLeaves: readonly (readonly Leaf[])[],
  expectedBlocks: readonly Block[],
  items: readonly ItemPlaces[],
  editor: readonly EditorItem[],
  checked: Pick<CheckedHtml, "blocks" | "firstHtml" | "items">,
  emptyTasks: boolean
): { readonly reason: string | undefined; readonly linkSplit: boolean; readonly markLost: boolean } {
  const editorItemList = checked.items ?? editor.map((each) => each.item);
  const linkSplit = linkSplitAlike(expected, editorItemList);
  const markLost = !linkSplit && !sameItems(expected, editorItemList) && expected.length === editorItemList.length &&
    expected.every(([, , depth, box], index) => depth === editorItemList[index][2] && box === editorItemList[index][3]) &&
    marksLostOnLoad(expectedLeaves, editor.map((each) => each.leaves));
  const differs = (reason: string) => ({ linkSplit, markLost, reason });
  if (!linkSplit && !markLost && !sameItems(expected, editorItemList)) return differs("items differ");
  if (!sameBlocks(expectedBlocks, checked.blocks)) return differs("blocks differ");
  if (items.length !== expected.length) return differs("item places and the items read differ in count");
  for (const [index, item] of items.entries()) {
    const own = editor[index];
    const size = emptyTasks && item.box !== undefined ? 0 : item.paragraphSize;
    // A first paragraph read as GFM's HTML block holds none of the item's words, so every place
    // of the item's words maps to that paragraph's start.
    const ownSize = checked.firstHtml.includes(index) ? 0 : own.paragraphSize;
    if (own.paragraphStart === undefined) return differs(`item ${index + 1} opens with no paragraph`);
    if (ownSize !== size)
      return differs(`item ${index + 1}'s paragraph takes ${own.paragraphSize} places, GFM's words of it ${size}`);
  }
  return { linkSplit, markLost, reason: undefined };
}

/** The indices of `items` whose first paragraph holds HTML alone. */
function htmlFirstOf(items: readonly EditorItem[]): number[] {
  return items.flatMap((each, index) => (each.htmlOnly ? [index] : []));
}

/** The textarea's key (`KeyPressed`) and the whole-text GFM reads of the helper's call of it
 *  (`wholeReads`), the box's own call through its key handler left out. The box keeps its last
 *  readings, and the press child makes a text's cases one after another, so a key can find its
 *  text read by the press before it and count one read fewer than on a fresh text. */
interface KeyRead extends KeyPressed {
  readonly reads: number;
}

/** The textarea's key (`KeyRead`) and the words typed after it. */
interface TextareaPress extends KeyRead {
  /** For Enter and a caret Tab or Shift+Tab whose key changed both the textarea's text and the
   *  editor's document (`typedStage`), `text` with the word shapes of that caret (`shapesAt`) put
   *  in there along each path (`TYPING_PATHS`), each from `text` and the caret afresh; undefined
   *  for any other case. */
  readonly typed: readonly TypedWords[] | undefined;
  /** For Enter on a kept-box line, `Zed` typed at the end of the new item above the kept caret
   *  along each path (`newItemAbove`), a second typed stage; undefined for any other case. */
  readonly newItem?: { readonly caret: number; readonly typed: readonly TypedWords[] };
}

interface ValidationRecord {
  readonly type: "validation";
  readonly source: string;
  readonly before: string;
  /** The Markdown the browser stored before the key and after it. */
  readonly start: string;
  readonly after: string;
  /** Whether the caret stood after the first item's words on its marker line. */
  readonly placed: boolean;
  readonly taken: boolean;
  /** The editor's documents before the key and after it (`DocumentStore`). */
  readonly startDoc: number;
  readonly doc: number;
}

interface Baseline {
  readonly baseline: "ok" | "baseline-differs";
  readonly reason: string | undefined;
  /** The items read alike only with each link a hard break splits read as one link, as Dispatch's
   *  tree holds them (`joinLinksSplitAtBreaks`, `baselineDiffers`). */
  readonly linkSplit?: boolean;
  /** The editor's loaded document holds fewer marks or words than GFM's reading of the text, and
   *  nothing else reads otherwise (`marksLostOnLoad`, `baselineDiffers`). */
  readonly markLost?: boolean;
  /** The editor's starting items and blocks, read from its document. */
  readonly editorItems: readonly GfmItem[];
  readonly editorBlocks: readonly Block[];
  /** The editor's HTML-only paragraphs, read against the text and the editor's stored Markdown
   *  (`checkedHtmlBlocks`, plan v98 item 31). */
  readonly html?: HtmlReading;
}

interface TextRecord {
  readonly type: "text";
  readonly textId: string;
  readonly kind: TextSpec["kind"];
  readonly shape: string;
  readonly text: string;
  /** What the editor loads: `text` with a placeholder after each box-only line's box, or, for a
   *  text whose difference (2) empty item holds a later block, the box's reading of it with that
   *  item filled (`boxReadingSeed`), each placeholder emptied in the editor before any key. */
  readonly seed: string;
  /** Whether the seed is the box's difference (2) reading (`boxReadingSeed`). */
  readonly boxReadingSeed: boolean;
  readonly cases: number;
  readonly gfm: readonly GfmItem[];
  /** The text's items and blocks as the textarea reads them (`asTasks`, `blocksAsTasks`), which
   *  the editor's starting items and blocks are checked against. */
  readonly expected: readonly GfmItem[];
  readonly expectedBlocks: readonly Block[];
  readonly current: Baseline;
  /** For a text with a box-only line, the editor over the text as it parses it, the box being
   *  its paragraph's text, checked against `gfm`: the comparison as it stood before box-only
   *  lines were empty tasks. */
  readonly asParsed: Baseline | undefined;
  /** The editor's untouched document (`DocumentStore`). */
  readonly startDoc: number;
  /** The checkout's listener the textarea's typing ran (`TypingListener`). */
  readonly typingListener: TypingListener;
}

/** What a document of the editor's holds: its own items and blocks, the indices of its items
 *  whose first paragraph holds HTML alone (`EditorItem.htmlOnly`), each item whose first
 *  paragraph holds words and then HTML nodes as `[index, words, html]` (`EditorItem.htmlTail`),
 *  and its `getMarkdown()`. */
interface EditorState {
  readonly docItems: readonly GfmItem[];
  readonly docBlocks: readonly Block[];
  readonly docHtmlFirst: readonly number[];
  readonly docHtmlTails: readonly HtmlTail[];
  /** Each item's first-paragraph leaves (`EditorItem.leaves`), which difference (9)'s test reads
   *  where a comparison is judged against the document (plan v256). */
  readonly docLeaves: readonly (readonly Leaf[])[];
  readonly standIn: string;
}

/** A shard's documents of the editor's, each once, however many presses gave it: `documents`
 *  (`doc.toJSON()`) for Go to render, and beside each its `EditorState`. A record names a document
 *  by its index in both. */
interface DocumentStore {
  readonly documents: unknown[];
  readonly states: EditorState[];
  keep(view: PmView, handle: MarksEditor["handle"]): number;
}

function documentStore(): DocumentStore {
  const documents: unknown[] = [];
  const states: EditorState[] = [];
  const known = new Map<string, number>();
  const keep = (view: PmView, handle: MarksEditor["handle"]) => {
    const json = view.state.doc.toJSON();
    const key = JSON.stringify(json);
    const index = known.get(key);
    if (index !== undefined) return index;
    known.set(key, documents.length);
    const own = editorItems(view.state.doc);
    states.push({
      docBlocks: editorBlocks(view.state.doc),
      docHtmlFirst: htmlFirstOf(own),
      docHtmlTails: own.flatMap((each, index) => (each.htmlTail === undefined ? [] : [[index, each.htmlTail.words, each.htmlTail.html] as const])),
      docItems: own.map((item) => item.item),
      docLeaves: own.map((item) => item.leaves),
      standIn: handle.getMarkdown(),
    });
    return documents.push(json) - 1;
  };
  return { documents, keep, states };
}

interface EditorPress {
  /** The document right before the key and right after it (`DocumentStore`): equal documents
   *  share an index, so the key changed the document where the two differ. */
  readonly before: number;
  readonly doc: number;
  readonly selection: readonly [number, number];
  readonly taken: boolean;
  /** For Enter and a caret Tab or Shift+Tab whose key changed the textarea's text and this
   *  document (`typedStage`), the document after each word shape is put in along each path at the
   *  caret the key left, each from the editor's state right after the key; undefined otherwise. */
  readonly typed: readonly EditorTypedWords[] | undefined;
  /** For Enter on a kept-box line whose key changed both boxes, `Zed` put in along each path at
   *  the end of the first paragraph of the item at the kept box's index after the key, the new
   *  item above it, each from the editor's state right after the key. */
  readonly newItem?: { readonly selection: number; readonly typed: readonly EditorTypedWords[] };
}

interface EditorTypedWords {
  readonly words: string;
  readonly paths: readonly { readonly path: TypingPath; readonly doc: number }[];
}

interface CaseRecord {
  readonly type: "case";
  readonly id: number;
  readonly textId: string;
  readonly kind: TextSpec["kind"];
  readonly shape: string;
  readonly text: string;
  readonly key: Key;
  readonly scope: CaseSpec["scope"];
  readonly place: string;
  readonly textarea: TextareaPress;
  readonly editor: EditorPress;
  /** For a text with a box-only line, the same press in the editor over the text as it parses it
   *  (`TextRecord.asParsed`). */
  readonly editorAsParsed: EditorPress | undefined;
  /** Whether Enter's caret, or an end of a Tab or Shift+Tab selection, stood inside a construct the
   *  editor holds as one unit, so that R7 reads it at its nearer edge in both boxes (`r7Offset`).
   *  Never for a Tab or Shift+Tab caret, which R7 keeps inside the words. */
  readonly r7Edge: boolean;
}

/** A case one of whose textarea presses passed a bound (presses.ts), kept in its place and
 *  compared with nothing: the gate counts it as a failing case. */
interface HangRecord {
  readonly type: "hang";
  readonly class: Overrun;
  readonly id: number;
  readonly textId: string;
  readonly kind: TextSpec["kind"];
  readonly shape: string;
  readonly text: string;
  readonly key: Key;
  readonly scope: CaseSpec["scope"];
  readonly place: string;
  /** The press: the case's key at its caret, or over its selection, or words typed after it at
   *  `caret` in the text the key left. */
  readonly press:
    | { readonly stage: "key"; readonly from: number; readonly to?: number }
    | { readonly stage: "typing"; readonly target: TypingTarget; readonly text: string; readonly caret: number; readonly words: string };
  /** The press child's one GFM read of the pressed text before its presses, and the bounds it set. */
  readonly read: TimeAndMemory;
  readonly bound: TimeAndMemory;
}

type CollectedRecord = ValidationRecord | TextRecord | CaseRecord | HangRecord;

/** One textarea press in collect's press child: a case's key (`textareaKey`), or one word shape
 *  typed along every path (`Typing.type`). */
type TextareaPressing = { readonly key: Key; readonly from: number; readonly to?: number } | { readonly caret: number; readonly words: string };
type TextareaPressed = KeyRead | readonly PathTyped[];

// SHARDS=4 collections share a compare Job's 22Gi container (jobs/launch.sh), which their whole-set
// run filled to 19.61 GiB with the presses inside them; their four press children hold about 0.3 GiB
// each, so a runaway press is stopped within about 0.2 GiB of its own, in the room left. A text
// whose read takes more memory than the generated set's texts raises its presses' bound above it.
const PRESS_MEBIBYTES = 512;

/** collect's press child: the checkout's helper (with the hang control's key where HANG_PRESS
 *  named a press) and its box, pressed as collect would press them in its own process, each key's
 *  whole-text reads counted (`KeyRead`). */
async function textareaPress({ hang, root }: { readonly hang?: { readonly text: string; readonly caret: number }; readonly root: string }) {
  const loaded = await loadHelper(root);
  const helper = hang === undefined ? loaded : { ...loaded, listNewlineEdit: hangingKey(loaded.listNewlineEdit, hang.text, hang.caret) };
  const typing = await openTyping(Bun.resolveSync("happy-dom", join(root, "packages", "proof-editor")), helper);
  let reads = 0;
  const counted = <A extends unknown[], R>(key: (text: string, ...rest: A) => R) => (text: string, ...rest: A): R =>
    wholeReads(text, () => key(text, ...rest), (made) => {
      reads = made;
    });
  const keys: Helper = {
    ...helper,
    listNewlineEdit: counted(helper.listNewlineEdit),
    listSelectionTabEdit: counted(helper.listSelectionTabEdit),
    listTabEdit: counted(helper.listTabEdit),
  };
  return (text: string, each: TextareaPressing): TextareaPressed => {
    if (!("key" in each)) return typing.type(text, each.caret, each.words);
    reads = 0;
    return { ...textareaKey(keys, typing, text, each.key, each.from, each.to), reads };
  };
}

const validationFiles = ["enter-blank-stored.jsonl", "enter-task-stored.jsonl"];

async function collect(args: Args) {
  const started = performance.now();
  const { index: shard, count: shards } = args.shard;
  const readers = await loadReaders(args.root);
  const { editor, helper } = await loadEditor(args.root);
  const { documents, keep, states } = documentStore();
  const records: CollectedRecord[] = [];

  // Case ids run over the whole set, so they are the same whatever --texts and --shard pick.
  const set = planSet((text) => itemPlaces(text, readers.parse(text), readers.isReference));
  const total = set.total;
  const plans = set.plans.map(({ cases, items, spec }) => {
    const boxSeed = boxReadingSeed(spec.text, readers.parse);
    return {
      boxOnly: items.some((item) => item.box !== undefined),
      boxSeed: boxSeed === undefined ? undefined : {
        offsetIn: boxSeed.offsetIn,
        places: seededPlaces(itemPlaces(boxSeed.seed, readers.parse(boxSeed.seed), readers.isReference), boxSeed.filled),
      },
      cases,
      gfm: readers.gfmItems(spec.text),
      items,
      seed: boxSeed?.seed ?? withPlaceholders(spec.text, items),
      spec,
    };
  });
  const chosen = plans.filter((plan) => args.texts === undefined || args.texts.test(plan.spec.id));
  const named = hangPressNamed(fail);
  let hang: { readonly text: string; readonly caret: number } | undefined;
  if (named !== undefined) {
    const plan = chosen.find((each) => each.spec.id === named.textId);
    if (plan === undefined || !plan.cases.some((each) => each.key === "Enter" && offsetOf(plan.items, each.from) === named.caret))
      fail(`HANG_PRESS ${named.textId}@${named.caret} names no Enter press of the chosen texts`);
    hang = { caret: named.caret, text: plan.spec.text };
  }
  const boxPresses = new PressChild<TextareaPressing, TextareaPressed>(
    [process.execPath, import.meta.path, PRESS_CHILD, JSON.stringify({ hang, root: args.root })], PRESS_MEBIBYTES);
  const listener = typingListener(helper);

  // The validation readings: the editor's Enter after the first item's words on its marker line,
  // no typing.
  if (shard === 1) {
    for (const file of validationFiles) {
      const lines = readFileSync(join(import.meta.dir, "validation", file), "utf8").trim().split("\n");
      for (const [index, line] of lines.entries()) {
        const reading: { before: string; start: string; after: string } = JSON.parse(line);
        const items = itemPlaces(reading.before, readers.parse(reading.before), readers.isReference);
        await editor.open(reading.before, ({ view, handle }) => {
          const startDoc = keep(view, handle);
          const own = editorItems(view.state.doc);
          const placed =
            own[0]?.paragraphStart !== undefined && own[0].item[0].startsWith(items[0].firstLine);
          const at = editorPlaceOf(reading.before, items, own, { item: 0, name: "line-end" }, "Enter", "caret", false);
          editor.select(view, at, at);
          const taken = editor.pressKey(view, "Enter").defaultPrevented;
          records.push({
            after: reading.after,
            before: reading.before,
            doc: keep(view, handle),
            placed,
            source: `${file}:${index + 1}`,
            start: reading.start,
            startDoc,
            taken,
            type: "validation",
          });
        });
      }
    }
  }

  // Each text's starting items in the editor, beside the textarea's reading of the text; for a
  // text with a box-only line, also the editor over the text as it parses it, beside GFM's.
  const start = async (
    seed: string,
    expected: readonly GfmItem[],
    expectedLeaves: readonly (readonly Leaf[])[],
    expectedBlocks: readonly Block[],
    items: readonly ItemPlaces[],
    emptyTasks: boolean
  ) => {
    let result: { baseline: Baseline; doc: number } | undefined;
    await editor.open(seed, ({ view, handle }) => {
      const own = editorItems(view.state.doc);
      const readBlocks = (markdown: string) =>
        emptyTasks ? blocksAsTasks(readers.blocks(markdown)) : readers.blocks(markdown);
      const markdown = handle.getMarkdown();
      const checked = checkedHtmlBlocks(
        editorBlocks(view.state.doc), expectedBlocks, readBlocks(markdown), markdown, own.map((item) => item.item), htmlFirstOf(own),
        (source) => ({ items: emptyTasks ? asTasks(readers.items(source)) : readers.items(source), blocks: readBlocks(source) })
      );
      const { linkSplit, markLost, reason } = baselineDiffers(expected, expectedLeaves, expectedBlocks, items, own, checked, emptyTasks);
      result = {
        baseline: {
          baseline: reason === undefined ? "ok" : "baseline-differs",
          editorBlocks: checked.blocks,
          html: checked.reading,
          editorItems: checked.items ?? own.map((each) => each.item),
          linkSplit,
          markLost: reason === undefined && markLost,
          reason,
        },
        doc: emptyTasks && shard === 1 ? keep(view, handle) : -1,
      };
    });
    if (result === undefined) throw new Error(`the editor never ran over ${JSON.stringify(seed)}`);
    return result;
  };
  const baselines = new Map<string, { current: Baseline; asParsed: Baseline | undefined }>();
  for (const plan of chosen) {
    // The textarea's reading: GFM with marks, box-only lines as empty tasks; for a text the editor
    // starts from the box's difference (2) reading, that reading, each marker-only line under
    // words read as its empty items.
    const boxText = plan.boxSeed === undefined ? plan.spec.text : blankBeforeMarkerOnlyLines(plan.spec.text, readers.parse);
    const expected = asTasks(readers.items(boxText));
    const expectedBlocks = blocksAsTasks(readers.blocks(boxText));
    const current = await start(plan.seed, expected, readers.leaves(boxText), expectedBlocks, plan.boxSeed?.places ?? plan.items, true);
    const asParsed = plan.boxOnly
      ? (await start(plan.spec.text, plan.gfm, readers.leaves(plan.spec.text), readers.blocks(plan.spec.text), plan.items, false)).baseline
      : undefined;
    baselines.set(plan.spec.id, { asParsed, current: current.baseline });
    if (shard !== 1) continue;
    records.push({
      asParsed,
      boxReadingSeed: plan.boxSeed !== undefined,
      cases: plan.cases.length,
      current: current.baseline,
      expected,
      expectedBlocks,
      gfm: plan.gfm,
      kind: plan.spec.kind,
      seed: plan.seed,
      shape: plan.spec.shape,
      startDoc: current.doc,
      text: plan.spec.text,
      textId: plan.spec.id,
      type: "text",
      typingListener: listener,
    });
  }

  // Each case in a fresh editor, as a person's press meets the document they opened. The document
  // is kept right before the key and right after it, so that the store's indices tell whether the
  // key changed it (`typedStage`). Each word shape `shapesAfter` gives for those two documents
  // (`shapesAt`) and each path then starts from the editor's state right after the key, put back
  // whole (`updateState`), so that every one meets the same document, selection and plugin states,
  // as a fresh editor's press would give.
  const press = async (
    seed: string,
    text: string,
    items: readonly ItemPlaces[],
    each: CaseSpec,
    emptyTasks: boolean,
    shapesAfter: (before: number, doc: number) => readonly string[] | undefined,
    newItemAt: number | undefined,
    boxSeed?: { readonly places: readonly ItemPlaces[]; readonly offsetIn: (offset: number) => number }
  ) => {
    let result: EditorPress | undefined;
    await editor.open(seed, ({ view, handle }) => {
      const own = editorItems(view.state.doc);
      const from = editorPlaceOf(text, items, own, each.from, each.key, each.scope, emptyTasks, false, boxSeed);
      const to =
        each.to === undefined ? from : editorPlaceOf(text, items, own, each.to, each.key, each.scope, emptyTasks, true, boxSeed);
      editor.select(view, from, to);
      const before = keep(view, handle);
      const taken = editor.pressKey(view, each.key).defaultPrevented;
      const doc = keep(view, handle);
      const afterKey = view.state;
      const typedFrom = (words: string, at?: number) => ({
        paths: TYPING_PATHS.map((path) => {
          view.updateState(afterKey);
          if (at !== undefined) editor.select(view, at, at);
          editor.put(view, path, words);
          return { doc: keep(view, handle), path };
        }),
        words,
      });
      const typed = shapesAfter(before, doc)?.map((words) => typedFrom(words));
      const slot = newItemAt === undefined ? undefined : editorItems(afterKey.doc)[newItemAt];
      const newItem =
        typed === undefined || slot?.paragraphStart === undefined
          ? undefined
          : { selection: slot.paragraphStart + slot.paragraphSize, typed: [typedFrom("Zed", slot.paragraphStart + slot.paragraphSize)] };
      result = { before, doc, newItem, selection: [from, to], taken, typed };
    });
    if (result === undefined) throw new Error(`the editor never ran over ${JSON.stringify(seed)}`);
    return result;
  };
  let pressed = 0;
  for (const { boxOnly, boxSeed, spec, items, cases, seed } of chosen) {
    const baseline = baselines.get(spec.id);
    if (baseline?.current.baseline !== "ok") continue;
    for (const each of cases) {
      if (each.id % shards !== shard - 1) continue;
      const overrun = (press: HangRecord["press"], { bound, overrun: passed, read }: Overran): HangRecord => ({
        bound, class: passed, id: each.id, key: each.key, kind: spec.kind, place: placeLabel(each), press, read, scope: each.scope, shape: spec.shape, text: spec.text, textId: spec.id, type: "hang",
      });
      const from = offsetOf(items, each.from);
      const to = each.to === undefined ? undefined : offsetOf(items, each.to);
      const [keyed] = await boxPresses.all(spec.text, [{ from, key: each.key, to }]);
      if (keyed.overrun !== undefined) {
        records.push(overrun({ from, stage: "key", to }, keyed));
        continue;
      }
      const key = keyed.result as KeyRead;
      const caret = key.caretAfterKey;
      const above = newItemAbove(spec.text, items, each, key, readers.parse);
      // The word shapes go in only where the key changed both the textarea's text and the
      // editor's document; the editor over the text as it parses it types the same ones there.
      const pressedEditor = await press(
        seed,
        spec.text,
        items,
        each,
        true,
        (before, doc) =>
          caret !== undefined && typedStage(spec.text, key.text, { before, doc })
            ? shapesAt(key.text, caret, readers.parse)
            : undefined,
        above?.item,
        boxSeed
      );
      const shapes = pressedEditor.typed?.map((typed) => typed.words);
      const typings = [
        ...(above === undefined || shapes === undefined ? [] : [{ caret: above.caret, target: "new-item" as const, words: "Zed" }]),
        ...(caret === undefined || shapes === undefined ? [] : shapes.map((words) => ({ caret, target: "key-caret" as const, words }))),
      ];
      const typed = await boxPresses.all(key.text, typings.map(({ caret, words }) => ({ caret, words })));
      const over = typed.findIndex((outcome) => outcome.overrun !== undefined);
      if (over >= 0) {
        records.push(overrun({ ...typings[over], stage: "typing", text: key.text }, typed[over] as Overran));
        continue;
      }
      const paths = typed.map((outcome) => outcome.result as readonly PathTyped[]);
      const newItem = above === undefined || shapes === undefined ? undefined : { caret: above.caret, typed: [{ paths: paths[0], words: "Zed" }] };
      const textarea: TextareaPress = {
        ...key,
        newItem,
        typed:
          caret === undefined
            ? undefined
            : shapes?.map((words, index) => ({ paths: paths[index + (newItem === undefined ? 0 : 1)], words })),
      };
      records.push({
        editor: pressedEditor,
        editorAsParsed:
          boxOnly && baseline.asParsed?.baseline === "ok"
            ? await press(spec.text, spec.text, items, each, false, () => shapes, above?.item)
            : undefined,
        id: each.id,
        key: each.key,
        kind: spec.kind,
        place: placeLabel(each),
        r7Edge: [each.from, each.to].some(
          (place) =>
            place !== undefined && r7Offset(spec.text, items, place, each.key, each.scope) !== offsetOf(items, place)
        ),
        scope: each.scope,
        shape: spec.shape,
        text: spec.text,
        textarea,
        textId: spec.id,
        type: "case",
      });
      pressed++;
    }
  }

  mkdirSync(args.out, { recursive: true });
  const name = `${shard}-of-${shards}`;
  writeFileSync(
    join(args.out, `records-${name}.jsonl`),
    `${records.map((record) => JSON.stringify(record)).join("\n")}\n`
  );
  writeFileSync(join(args.out, `documents-${name}.json`), JSON.stringify(documents));
  writeFileSync(join(args.out, `states-${name}.json`), JSON.stringify(states));
  // The input model runs even for a baseline-differs text: no skipped key loses its witness. Where
  // the model throws, the case's line holds its error, and compare lists it as `model-threw`.
  type Witness = { readonly input: string; readonly spec: CaseSpec } & ((ReadBackRefusal & { readonly plainMove: string }) | { readonly modelError: string });
  const witnesses = chosen.flatMap((plan) =>
    plan.cases.flatMap((spec): Witness[] => {
      if (spec.id % shards !== shard - 1) return [];
      try {
        const refusal = readBackRefusalAt(plan.spec.text, readers.parse, plan.items, spec);
        return refusal === undefined ? [] : [{
          ...refusal,
          input: plan.spec.text,
          plainMove: plainMoveAt(plan.spec.text, readers.parse, plan.items, spec),
          spec,
        }];
      } catch (error) {
        return [{ input: plan.spec.text, modelError: error instanceof Error ? error.message : String(error), spec }];
      }
    })
  );
  writeFileSync(join(args.out, `read-back-witnesses-${name}.jsonl`), witnesses.map((witness) => `${JSON.stringify(witness)}\n`).join(""));
  if (shard === 1) {
    const byId = new Map(plans.map((plan) => [plan.spec.id, plan]));
    const cells = [
      ...dimensionMatrix().cells,
      ...plans.filter((plan) => /\/(tab-after-nested-marker|new-item-marker|outer-quote-tab|move-regressions|reviewer-item37|empty-first-block|reviewer-v10|reviewer-v12|reviewer-v14|spec-v84|reviewer-v15|reviewer-v17|spec-v92|same-line-quote|definition-quote|h-chain|raw-intent)\//.test(plan.spec.id)).map((plan) => ({
        kind: plan.spec.kind,
        shape: plan.spec.id.split("/").at(-1) ?? plan.spec.shape,
        dimension: plan.spec.id.split("/")[2],
        textId: plan.spec.id,
        reused: false,
      })),
      ...pieceMatrix().cells.map(({ textId, ...piece }) => ({ dimension: "pieces", kind: byId.get(textId)?.spec.kind, piece, reused: false, shape: textId.split("/").at(-1), textId })),
    ];
    const matrix = cells.map((cell) => {
      const plan = byId.get(cell.textId);
      if (plan === undefined) throw new Error(`dimension cell has no text: ${cell.textId}`);
      return { ...cell, text: plan.spec.text, cases: plan.cases.length, ids: plan.cases.map((spec) => spec.id) };
    });
    writeFileSync(join(args.out, "dimension-matrix.json"), JSON.stringify(matrix));
  }
  console.log(`input-model read-back refusals in shard ${shard}/${shards}: ${witnesses.length}; case ids 0–${total - 1}, dimension cases 99134–${total - 1}`);
  await boxPresses.close();
  const seconds = ((performance.now() - started) / 1000).toFixed(1);
  const hangs = records.filter((record): record is HangRecord => record.type === "hang");
  const overran = hangs.map((hang) => `case ${hang.id} ${hang.class}: ${boundsInWords(hang)}`).join("; ");
  const tally = readTally(records.flatMap((record) => (record.type === "case" ? [record.textarea.reads] : [])));
  console.log(
    `shard ${shard}/${shards}: pressed ${pressed} of the set's ${total} cases (${chosen.length} of ${plans.length} texts)${hangs.length > 0 ? `, ${hangs.length} more over a bound (${overran}; ${boundRule(PRESS_MEBIBYTES)})` : ""}, whole-text reads of a key at most ${tally.max} ${JSON.stringify(tally.distribution)}, ${documents.length} distinct documents, in ${seconds} s -> ${args.out}`
  );
}

type Rendering = { readonly markdown: string; readonly error?: undefined } | { readonly error: string; readonly markdown?: undefined };

/** A document of the editor's as the comparison reads it: its rendering (Go's, or the stand-in's
 *  `getMarkdown()`) and its own items and blocks (`EditorState`). */
interface EditorAt {
  readonly rendering: Rendering;
  readonly state: EditorState;
}

/** The readers a case's comparisons use, each text read once per case (`readingOf` in
 *  `compare`): GFM with marks and box-only lines as empty tasks (`read`, `readBlocks`), and the
 *  reading as parsed (`gfmItems`, `plainBlocks`). */
interface Reading {
  readonly gfmItems: (text: string) => readonly GfmItem[];
  readonly plainBlocks: (text: string) => readonly Block[];
  readonly read: (text: string) => readonly GfmItem[];
  readonly readBlocks: (text: string) => readonly Block[];
}

/** Plan v248: c-list-continue judges the textarea's text against the editor's own document, not
 *  against its stored Markdown, so a comparison still fails only once judged against that document
 *  (`judge`). Each that does is the textarea's (`textarea`), whether its text reads otherwise than
 *  the document or both read alike and a byte rule, a refused move or a key only one box took
 *  fails it; or the writer's (`writer`) where the writer refused the document. `difference` names
 *  what differs, by kind and not by position, so one cause groups its cases (`readingDifference`).
 *  `document` is the editor's own document as GFM reads it (`asGfm`). */
interface Split {
  readonly side: "textarea" | "writer";
  readonly difference: string;
  readonly document: { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] };
}

type ItemsAndBlocks = { readonly items: readonly GfmItem[]; readonly blocks: readonly Block[] };

function sameReading(left: ItemsAndBlocks, right: ItemsAndBlocks): boolean {
  return sameItems(left.items, right.items) && sameBlocks(left.blocks, right.blocks);
}

/** What differs between `left` and the document `right`, by kind: the count of items or blocks
 *  (with the block kinds only one side holds), and else each item's words, parent, depth or box,
 *  and each block's kind, words or place (its holder, depth, quotes and items before it). */
function readingDifference(left: ItemsAndBlocks, right: ItemsAndBlocks): string {
  const parts = new Set<string>();
  const signed = (value: number) => (value > 0 ? `+${value}` : `${value}`);
  if (left.items.length !== right.items.length) parts.add(`items ${signed(left.items.length - right.items.length)}`);
  else
    for (const [index, [words, parent, depth, checked]] of left.items.entries()) {
      const [otherWords, otherParent, otherDepth, otherChecked] = right.items[index];
      if (!sameItems([[words, null, 1, null]], [[otherWords, null, 1, null]])) parts.add("item words");
      if (!sameItems([["", parent, 1, null]], [["", otherParent, 1, null]])) parts.add("item parent");
      if (depth !== otherDepth) parts.add("item depth");
      if (checked !== otherChecked) parts.add("item box");
    }
  if (left.blocks.length !== right.blocks.length) {
    const kinds = (blocks: readonly Block[]) => blocks.map(([kind]) => kind);
    const only = (from: readonly Block[], other: readonly Block[]) => {
      const rest = [...kinds(other)];
      return kinds(from).filter((kind) => (rest.includes(kind) ? (rest.splice(rest.indexOf(kind), 1), false) : true));
    };
    parts.add(`blocks ${signed(left.blocks.length - right.blocks.length)} (${[...only(left.blocks, right.blocks).map((kind) => `+${kind}`), ...only(right.blocks, left.blocks).map((kind) => `-${kind}`)].join(" ")})`);
  } else
    for (const [index, block] of left.blocks.entries()) {
      const other = right.blocks[index];
      if (block[0] !== other[0]) parts.add(`block ${other[0]} read as ${block[0]}`);
      else {
        if (!sameBlocks([block], [[block[0], other[1], block[2], block[3], block[4], block[5]]])) parts.add(`${block[0]} words`);
        if (!sameBlocks([block], [[block[0], block[1], other[2], other[3], other[4], other[5]]])) parts.add(`${block[0]} place`);
      }
    }
  return [...parts].join(", ") || "none";
}

/** A comparison's class: `same`, a named difference or a failing class (`CLASSES`, named.ts). */
type Class = string;

/** One comparison of the two boxes' items and blocks: right after the key, or after one word shape
 *  is put in along one path at the caret the key left (`typing`). The items and blocks of both
 *  boxes are kept where the comparison is not `same`, now or as parsed. */
interface Comparison {
  readonly class: Class;
  /** The class as the comparison stood before box-only lines were empty tasks: the editor over
   *  the text as it parses it, and both boxes read by plain `gfmItems`. */
  readonly classAsParsed: Class | "baseline-differs";
  /** After typing: the word shape, the path, and the textarea's caret after it. */
  readonly typing?: { readonly words: string; readonly path: TypingPath; readonly caret: number; readonly target: TypingTarget };
  readonly textarea: {
    readonly text: string;
    readonly items?: readonly GfmItem[];
    readonly blocks?: readonly Block[];
  };
  /** For the typed stage of a caret Tab or Shift+Tab, the person's caret (`personCaret`). */
  readonly personCaret?: Compared["personCaret"];
  readonly editor: {
    readonly markdown: string | undefined;
    readonly error: string | undefined;
    readonly items?: readonly GfmItem[] | null;
    readonly blocks?: readonly Block[] | null;
    /** Whether the rendering reads as the editor's own list items and blocks, read from its
     *  document (no writer's change). */
    readonly renderingReadsAsDocument: boolean;
    /** For an editor defect, the recorded issue that carries each of its writer paths. */
    readonly carrier?: string;
    /** Those writer paths, as `WRITER_PATHS` words them. */
    readonly writerPaths?: readonly string[];
    /** How many HTML values' later lines LINUX-3831 R1's located loss left without their
     *  container's prefix where the class is the one with that loss alone undone (plan v256). */
    readonly prefixLossUndone?: number;
  };
  /** The editor's rendering over the text as it parses it, for a text with a box-only line. */
  readonly editorAsParsed: { readonly markdown: string | undefined } | undefined;
  /** Plan item 37, L3: words the textarea holds as an item's own words and the editor's document
   *  only as a later paragraph, or the reverse (`paragraphOwnership`); absent where there are none. */
  readonly ownership?: readonly string[];
  /** For a failing comparison, whose it is under plan v248 (`Split`). */
  readonly split?: Split;
  /** Where the box's own code threw or broke one native edit per change at this stage, what it
   *  did (`BoxConduct`): the key's right after the key, the path's after typing. */
  readonly box?: BoxConduct;
  /** For an `interlocked-chains` comparison, the words both boxes had to keep (`keptWords`). */
  readonly words?: KeptWords;
  /** For a `model-threw` case, the independent model's error on the text the key met. */
  readonly modelError?: string;
  /** For an `unneeded-drop` or `unneeded-respelling` case, the class it has otherwise (`judgedClass`). */
  readonly classOtherwise?: Class;
}

/** A case: its comparison right after the key (for Enter, at the key), and for Enter and a caret
 *  Tab or Shift+Tab one comparison per word shape and path after typing (`typed`). */
interface Result {
  readonly id: number;
  readonly textId: string;
  readonly kind: string;
  readonly shape: string;
  readonly text: string;
  readonly key: Key;
  readonly scope: CaseSpec["scope"];
  readonly place: string;
  readonly textarea: Pick<TextareaPress, "range" | "taken" | "noChange" | "caretAfterKey">;
  readonly editor: { readonly selection: readonly [number, number]; readonly taken: boolean };
  readonly editorAsParsed: { readonly taken: boolean } | undefined;
  readonly afterKey: Comparison;
  readonly typed: readonly Comparison[];
  /** Enter's caret or a selection end stood inside a construct the editor holds as one unit (R7;
   *  `CaseRecord`). */
  readonly r7Edge: boolean;
  /** Where the modelled no-change condition holds on the text the key met (`noOpDecision`): its kind,
   *  whether the editor's document changed, and for a read-back refusal its plain-move evidence. */
  readonly noOp:
    | { readonly kind: NoOpKind; readonly editorChanged: boolean; readonly readBack: (ReadBackRefusal & { readonly input: string; readonly spec: CaseSpec; readonly plainMove: string }) | undefined }
    | undefined;
  /** The box took the key and kept its text and caret or selection. Where the model says act,
   *  such a refusal is compared with the editor, never held. */
  readonly boxKept: boolean;
  /** Where difference (2)'s lines of the text interlock, the model's own result of the key
   *  (`Compared.plainResult`). */
  readonly plain?: Compared["plainResult"];
  /** For Enter, where the box's result drops a mark of the person's text, the drops on each side
   *  of the cut beside the independent model's, and the model's verdict (`dropJudgment`). */
  readonly drops?: DropJudgment;
  /** For Enter, where the box's result respells a mark or writes an escape inside the words, each
   *  of them and whether undoing it alone changes GFM's reading (`respellingJudgment`). */
  readonly respellings?: RespellingJudgment;
}

/** A case record with each document it names read (`EditorAt`): right before the key and right
 *  after it, and after each word shape and path, in the editor and in the editor over the text as
 *  it parses it. */
type ReadCase = CaseRecord & {
  readonly before: EditorAt;
  readonly at: EditorAt;
  readonly asParsedAt: EditorAt | undefined;
  readonly editorTyped: readonly TypedAt[] | undefined;
  readonly asParsedTyped: readonly TypedAt[] | undefined;
  readonly editorNewItem: readonly TypedAt[] | undefined;
  readonly asParsedNewItem: readonly TypedAt[] | undefined;
};
interface TypedAt {
  readonly words: string;
  readonly paths: readonly { readonly path: TypingPath; readonly at: EditorAt }[];
}

/** Each shard's records in `out`, with each document they name read: its rendering, Go's from
 *  renderings-i-of-n.json or the stand-in's `getMarkdown()` from states-i-of-n.json, and its own
 *  items and blocks from states-i-of-n.json. A document's reading is one object, however many
 *  records name it. */
function readShards(out: string, mode: Args["mode"]) {
  const names = readdirSync(out)
    .map((file) => /^records-(\d+)-of-(\d+)\.jsonl$/.exec(file)?.[2])
    .filter((count) => count !== undefined);
  const counts = new Set(names);
  if (counts.size !== 1)
    fail(`want the records of one sharding in ${out}, found ${[...counts].join(", ") || "none"}`);
  const shards = Number(names[0]);
  const validations: (ValidationRecord & { rendering: Rendering; startRendering: Rendering })[] = [];
  const texts: (TextRecord & { startRendering: Rendering; startState: EditorState })[] = [];
  const cases: ReadCase[] = [];
  const hangs: HangRecord[] = [];
  for (let shard = 1; shard <= shards; shard++) {
    const name = `${shard}-of-${shards}`;
    const readShard = (file: string) => {
      try {
        return readFileSync(join(out, file), "utf8");
      } catch {
        return fail(`${out} has no ${file}: every shard of ${shards} must be collected (and rendered, for --go)`);
      }
    };
    const lines = readShard(`records-${name}.jsonl`).trim().split("\n");
    const states: EditorState[] = JSON.parse(readShard(`states-${name}.json`));
    const go: { markdown: string; error?: string }[] | undefined =
      mode === "go" ? JSON.parse(readShard(`renderings-${name}.json`)) : undefined;
    const read: EditorAt[] = [];
    const at = (doc: number): EditorAt => {
      const known = read[doc];
      if (known !== undefined) return known;
      const state = states[doc];
      if (state === undefined) fail(`states-${name}.json has no document ${doc}`);
      let rendering: Rendering = { markdown: state.standIn };
      if (go !== undefined) {
        const rendered = go[doc];
        if (rendered === undefined) fail(`renderings-${name}.json has no document ${doc}`);
        rendering = rendered.error ? { error: rendered.error } : { markdown: rendered.markdown };
      }
      read[doc] = { rendering, state };
      return read[doc];
    };
    const typedAt = (typed: readonly EditorTypedWords[] | undefined) =>
      typed?.map(({ words, paths }) => ({
        paths: paths.map(({ path, doc }) => ({ at: at(doc), path })),
        words,
      }));
    for (const line of lines) {
      const record: CollectedRecord = JSON.parse(line);
      if (record.type === "validation")
        validations.push({
          ...record,
          rendering: at(record.doc).rendering,
          startRendering: at(record.startDoc).rendering,
        });
      else if (record.type === "text") texts.push({ ...record, startRendering: at(record.startDoc).rendering, startState: at(record.startDoc).state });
      else if (record.type === "hang") hangs.push(record);
      else
        cases.push({
          ...record,
          asParsedAt: record.editorAsParsed === undefined ? undefined : at(record.editorAsParsed.doc),
          asParsedNewItem: typedAt(record.editorAsParsed?.newItem?.typed),
          asParsedTyped: typedAt(record.editorAsParsed?.typed),
          at: at(record.editor.doc),
          before: at(record.editor.before),
          editorNewItem: typedAt(record.editor.newItem?.typed),
          editorTyped: typedAt(record.editor.typed),
        });
    }
  }
  cases.sort((left, right) => left.id - right.id);
  hangs.sort((left, right) => left.id - right.id);
  return { cases, hangs, texts, validations };
}

async function compare(args: Args) {
  const readers = await loadReaders(args.root);
  const { gfmItems } = readers;
  const { cases, hangs, texts: collectedTexts, validations } = readShards(args.out, args.mode);
  // Collection can check only getMarkdown(). Check the selected writer's round trip again here,
  // so a Go rendering that changes HTML is read as the writer's (plan v255): the text's cases are
  // compared against the editor's document, and only a start whose own reading fails is skipped.
  const texts = collectedTexts.map((text) => {
    const stored = text.startRendering.error === undefined ? blocksAsTasks(readers.blocks(text.startRendering.markdown)) : null;
    const checked = checkedHtmlBlocks(
      text.startState.docBlocks, text.expectedBlocks, stored, text.startRendering.markdown, text.startState.docItems, text.startState.docHtmlFirst,
      (source) => ({ items: asTasks(readers.items(source)), blocks: blocksAsTasks(readers.blocks(source)) })
    );
    const failed = startHtmlFails(checked.reading);
    return {
      prefixesRestored: checked.prefixesRestored,
      ...text,
      current: {
        ...text.current,
        baseline: failed ? "baseline-differs" as const : text.current.baseline,
        editorBlocks: checked.blocks,
        html: checked.reading,
        reason: failed ? "checked HTML paragraph reading failed" : text.current.reason,
      },
    };
  });
  const report: string[] = [];
  const say = (line = "") => report.push(line);
  const show = (rendering: Rendering) =>
    rendering.error === undefined ? JSON.stringify(rendering.markdown) : `error ${JSON.stringify(rendering.error)}`;
  const yes = (value: boolean) => (value ? "yes" : "NO ");
  const writer = args.mode === "go" ? "pmdoc.Render" : "handle.getMarkdown() (stand-in)";

  // The validation readings first.
  say(`VALIDATION (${writer}): the editor's Enter after the first item's words on its marker line,`);
  say(`no typing, against the Markdown a browser stored. "items" compares gfmItems as read, "squashed"`);
  say(`after each white space run is one space; "start" compares the untouched document's rendering`);
  say(`with the Markdown the browser stored before the key.`);
  const tally = { exact: 0, items: 0, squashed: 0, start: 0 };
  for (const [index, reading] of validations.entries()) {
    const markdown = reading.rendering.markdown;
    const exact = markdown === reading.after;
    const items =
      markdown !== undefined && JSON.stringify(gfmItems(markdown)) === JSON.stringify(gfmItems(reading.after));
    const squashedSame = markdown !== undefined && sameItems(gfmItems(markdown), gfmItems(reading.after));
    const start = reading.startRendering.markdown === reading.start;
    tally.exact += Number(exact);
    tally.items += Number(items);
    tally.squashed += Number(squashedSame);
    tally.start += Number(start);
    say(
      `${String(index + 1).padStart(2)} ${reading.source.padEnd(28)} exact ${yes(exact)} items ${yes(items)} squashed ${yes(squashedSame)} start ${yes(start)} editor took Enter ${yes(reading.taken)}${reading.placed ? "" : " CARET NOT AFTER THE FIRST ITEM'S WORDS"}`
    );
    say(`     before          ${JSON.stringify(reading.before)}`);
    if (!exact) {
      say(`     browser stored  ${JSON.stringify(reading.after)}`);
      say(`     rendered        ${show(reading.rendering)}`);
      if (!squashedSame) {
        say(`     browser items   ${JSON.stringify(gfmItems(reading.after))}`);
        say(`     rendered items  ${markdown === undefined ? "-" : JSON.stringify(gfmItems(markdown))}`);
      }
    }
    if (!start) {
      say(`     stored start    ${JSON.stringify(reading.start)}`);
      say(`     rendered start  ${show(reading.startRendering)}`);
    }
  }
  say(
    `validation: ${validations.length} readings; exact ${tally.exact}, items ${tally.items}, squashed ${tally.squashed}, start exact ${tally.start}`
  );
  say();

  // The texts: the editor's starting items and blocks beside the textarea's reading, and how that
  // reading takes the writer's rendering of the untouched document.
  const read = (markdown: string) => asTasks(readers.items(markdown));
  const readBlocks = (markdown: string) => blocksAsTasks(readers.blocks(markdown));
  const shapeOrder = [...new Set(texts.map((text) => text.shape))];
  say(`TEXTS: ${texts.length}`);
  for (const text of texts) {
    if (text.current.baseline !== "ok") {
      say(`baseline-differs ${text.textId} (${text.current.reason}): ${JSON.stringify(text.seed)}`);
      say(`  expected ${JSON.stringify(text.expected)} blocks ${JSON.stringify(text.expectedBlocks)}`);
      say(`  editor   ${JSON.stringify(text.current.editorItems)} blocks ${JSON.stringify(text.current.editorBlocks)}`);
    }
    if (text.asParsed !== undefined && text.asParsed.baseline !== "ok")
      say(`as parsed, baseline-differs ${text.textId} (${text.asParsed.reason}): no earlier class for its cases`);
    const start = text.startRendering;
    if (
      start.error !== undefined ||
      !sameItems(read(start.markdown), text.expected) ||
      !sameBlocks(readBlocks(start.markdown), text.expectedBlocks)
    )
      say(`the untouched document's rendering reads otherwise: ${text.textId} ${JSON.stringify(text.text)} -> ${show(start)}`);
  }
  const skipped = texts.filter((text) => text.current.baseline !== "ok");
  say(
    `baseline-differs: ${skipped.length} texts, whose ${skipped.reduce((sum, text) => sum + text.cases, 0)} cases are not compared`
  );
  const restoredTexts = texts.filter((text) => text.prefixesRestored > 0);
  say(
    `HTML PREFIXES RESTORED at the baseline (plan v248, LINUX-3831 R1): ${restoredTexts.length} texts whose untouched document's stored Markdown reads as the document only with a multiline HTML value's later lines given back their container's prefix; compared, the loss counted apart`
  );
  const writerStarts = texts.filter((text) => text.current.baseline === "ok" && (text.current.html?.roundTripDiffers ?? 0) > 0);
  say(
    `START ROUND TRIP (plan v255): ${writerStarts.length} texts whose untouched document's stored Markdown fails the checked HTML reading's round trip alone, the writer's: compared case by case against the editor's document (${writerStarts.map((text) => text.textId).join(", ")})`
  );
  const placeholderTexts = texts.filter((text) => text.asParsed !== undefined);
  say(
    `texts with a box-only line, whose editor is seeded with placeholders: ${placeholderTexts.length} (${placeholderTexts.map((text) => text.textId).join(", ")})`
  );
  const boxSeeded = texts.filter((text) => text.boxReadingSeed);
  say(
    `texts whose editor starts from the box's difference (2) reading (plan v139), their marker line's empty item holding a later block: ${boxSeeded.length} (${boxSeeded.map((text) => text.textId).join(", ")})`
  );
  say();

  const asParsedFailed = new Set(
    texts.filter((text) => text.asParsed !== undefined && text.asParsed.baseline !== "ok").map((text) => text.textId)
  );
  const linkSplitTexts = new Set(texts.filter((text) => text.current.linkSplit).map((text) => text.textId));
  const markLostTexts = new Set(texts.filter((text) => text.current.markLost).map((text) => text.textId));
  // Each writer path an editor defect is carried by, and the recorded issue that carries it: the
  // empty-task ejection and the marker alone before a later paragraph LINUX-3425 (plan v101 item
  // 33, plan v126), words written onto an HTML block's first line LINUX-3729 and item words that
  // begin with line feeds LINUX-3468 (the carrier placement of plan v129's two readings, and by
  // its subject for one line feed, plan v254), and a hard break that ends a link's words, which the
  // editor holds unmarked after the link, LINUX-3425 R4's final break, which its writers write none
  // of (plan v138), renderer 10's literal backslash at the end of such a run, which R4 also removes
  // (plan v247), and the Go renderer's multiline HTML value written with no prefix on its later
  // lines, LINUX-3831 R1 (plan v248). Plan v254 adds LINUX-3425 R5 and R6, LINUX-3461 R3 and R4,
  // LINUX-3568 R1, and LINUX-3461 by its subject for the three shapes recorded on it
  // (dispatch://LINUX-3461/comment/157f1f76-b014-462a-8887-1233abef9252).
  const WRITER_EJECTION_CARRIER = "LINUX-3425";
  const WRITER_PATHS = {
    blankParagraph: ["LINUX-3425", "an item's marker written alone before its later paragraph"],
    ejection: [WRITER_EJECTION_CARRIER, "an emptied task written as its marker alone, then its box alone on the next line"],
    leadingBreaks: ["LINUX-3468", "an item's words that begin with line feeds, written as they are"],
    oneLine: ["LINUX-3729", "words written onto an HTML block's first line"],
    terminalLinkBreak: ["LINUX-3425", "R4 final break: a hard break that ends a link's words, not written"],
    terminalBreakRun: ["LINUX-3425", "R4 final hard-break run not written"],
    terminalBreakBackslash: ["LINUX-3425", "R4 final hard-break run written with a literal backslash at its end"],
    htmlPrefix: ["LINUX-3831", "R1: a multiline HTML value's later lines written without its container's prefix"],
    emptyItemBlocks: ["LINUX-3425", "R1: an empty item's later blocks, or a deleted task's box, not written to read back inside it"],
    quotedEmptyItem: ["LINUX-3425", "an empty item first in a quote right after its parent's words, before its sibling, written as its marker alone (`> *`), which reads as the quote's words"],
    laterBlockLazy: ["LINUX-3425", "R5: an item's paragraph after its sublist written with no blank line before it, read as a lazy line of the sublist's last item"],
    blankItemBare: ["LINUX-3425", "R6: an item whose words hold only spaces or tabs written as its marker and those blanks, read as the words above"],
    leadingSpace: ["LINUX-3461", "R4: an item's words that begin with a space written right after its marker, read as the marker's padding"],
    markEdge: ["LINUX-3461", "R3: a strong, emphasis or strikethrough range that starts or ends with U+0009, U+00A0, U+3000 or U+FEFF written with its delimiters beside it, read as text"],
    htmlStart: ["LINUX-3568", "R1: a paragraph whose first inline is an HTML node that opens an HTML block written at its line's start, read as an HTML block"],
    linkEndSpace: ["LINUX-3461", "by its subject: a link whose text ends in a space at its paragraph's end, the space written outside the link"],
    linkEdgeNbsp: ["LINUX-3461", "by its subject: a U+00A0 at a link's edge written outside the link"],
    codeSpanFence: ["LINUX-3461", "by its subject: a code span that starts a paragraph written with a fence of three or more backticks over its lines, read as fenced code"],
  } as const;
  const terminalLinkBreakTexts = new Set<string>();
  // Plan v98 item 31's checked HTML reading, tallied over every comparison it met.
  const htmlTally = { admitted: 0, carried: 0, comparisons: 0, leadingBreaks: 0, notHtmlOnly: 0, roundTripDiffers: 0, valueDiffers: 0 };
  const htmlCaseIds = new Set<number>();
  const htmlTextIds = new Set<string>();
  const countHtml = (html: HtmlReading, record: ReadCase) => {
    if (html.admitted + html.notHtmlOnly + html.valueDiffers + html.roundTripDiffers === 0) return;
    htmlTally.comparisons++;
    htmlCaseIds.add(record.id);
    htmlTextIds.add(record.textId);
    htmlTally.admitted += html.admitted;
    htmlTally.carried += html.carried;
    htmlTally.leadingBreaks += html.leadingBreaks;
    htmlTally.notHtmlOnly += html.notHtmlOnly;
    htmlTally.valueDiffers += html.valueDiffers;
    htmlTally.roundTripDiffers += html.roundTripDiffers;
  };
  // Plan v129's two readings, each comparison counted by its class: an editor paragraph of the
  // textarea's words then HTML nodes (`wordsBeforeHtml`), and an HTML round trip lost only
  // through an item's words that begin with blank lines (`HtmlReading.leadingBreaks`); and the
  // carried editor defects by carrier and writer path.
  const v129 = { carried: new Map<string, number>(), leadingBreaks: new Map<string, number>(), wordsBeforeHtml: new Map<string, number>() };
  const countUp = (counts: Map<string, number>, name: string) => counts.set(name, (counts.get(name) ?? 0) + 1);
  // Comparisons whose stored Markdown read as the document only with LINUX-3831 R1's loss undone,
  // by class: editor-defect where the textarea reads as the document, else its own class.
  const htmlPrefixRestored = new Map<string, number>();
  // Failing comparisons that pass once LINUX-3831 R1's located loss alone is undone in their stored
  // Markdown (plan v256), by the class the ordinary classifier then gives.
  const htmlPrefixUndone = new Map<string, number>();
  // Failing comparisons that pass once judged against the editor's own document (plan v248), by
  // the class that judgment gives; and editor defects no writer path or requirement carries, by
  // key, stage and family, which come to the architect.
  const againstDocumentClasses = new Map<string, number>();
  const uncarried = new Map<string, number>();
  const countV129 = (wordsBefore: boolean, leadingBreaks: number, current: string, carried: readonly (readonly [string, string])[]) => {
    if (wordsBefore) countUp(v129.wordsBeforeHtml, current);
    if (leadingBreaks > 0) countUp(v129.leadingBreaks, current);
    for (const [carrier, path] of carried) countUp(v129.carried, `${carrier} (${path})`);
  };
  const classCounts = (counts: ReadonlyMap<string, number>) =>
    [...counts].sort(([left], [right]) => left.localeCompare(right)).map(([name, count]) => `${name} ${count}`).join(", ") || "none";
  const htmlTexts = texts.filter((text) => text.current.html !== undefined && Object.values(text.current.html).some((count) => count > 0));
  const baselineHtml = (key: keyof HtmlReading) => htmlTexts.reduce((sum, text) => sum + (text.current.html?.[key] ?? 0), 0);
  say(
    `HTML reading (plan v98 item 31) at the baseline: ${htmlTexts.length} texts with an editor paragraph facing a GFM HTML block or holding HTML alone; ${baselineHtml("admitted")} paragraphs read as GFM's HTML block, ${baselineHtml("notHtmlOnly")} hold words or marks besides HTML, ${baselineHtml("valueDiffers")} differ from GFM's value, ${baselineHtml("roundTripDiffers")} change in the editor's stored Markdown`
  );
  for (const text of texts.filter((text) => text.current.linkSplit))
    say(`link split at a hard break: ${text.textId}, ${text.cases} cases, compared with each link a hard break splits read as one link, as Dispatch's tree holds it (marks on text only, a hard break unmarked)`);
  for (const text of texts.filter((text) => text.current.markLost))
    say(`mark lost on load: ${text.textId}, ${text.cases} cases, whose editor's loaded document holds fewer marks or words than GFM's reading of the text, each case judged by GFM's reading (${MARK_LOST_ON_LOAD})`);
  // The tree of each text the keys met, for where the key's caret stands among its marks.
  const trees = new Map<string, MdNode>();
  const treeOf = (text: string) => {
    const tree = trees.get(text) ?? readers.parse(text);
    trees.set(text, tree);
    return tree;
  };
  const keyCaretOf = (record: ReadCase) =>
    record.key === "Enter" ? keyCaretAt(record.text, treeOf(record.text), record.textarea.range[0]) : undefined;
  /** For Enter: the textarea's last item whose marker starts at or before its caret right after
   *  the key (`Compared.keyItem`), in the order the readers read items. */
  const keyItemOf = (record: ReadCase) => {
    const caret = record.textarea.caretAfterKey;
    if (record.key !== "Enter" || caret === undefined) return undefined;
    const starts: number[] = [];
    const visit = (node: MdNode) => {
      if (node.type === "listItem") starts.push(node.position?.start.offset ?? 0);
      for (const child of node.children ?? []) visit(child);
    };
    visit(treeOf(record.textarea.text));
    const index = starts.findLastIndex((at) => at <= caret);
    return index === -1 ? undefined : index;
  };
  /** For the typed stage of a caret Tab or Shift+Tab: the person's caret (`personCaret`). No rule
   *  moves a caret Tab or Shift+Tab kept, so it is kept wherever the box left it as the person put it. */
  const personCaretOf = (record: ReadCase, typedCaret: number) =>
    personCaret({
      after: record.textarea.text,
      afterCaret: typedCaret,
      caret: record.textarea.range[0],
      isReference: readers.isReference,
      text: record.text,
      tree: treeOf(record.text),
    });
  /** The readers a case's comparisons use, each text read once per case: its comparisons meet
   *  the same texts again and again (one rendering for several paths, one text for several). */
  const readingOf = (linkSplit: boolean): Reading => {
    const memo = <T>(reader: (text: string) => T) => {
      const known = new Map<string, T>();
      return (text: string): T => {
        const value = known.get(text) ?? reader(text);
        known.set(text, value);
        return value;
      };
    };
    const normalized = (reader: (text: string) => readonly GfmItem[]) =>
      (text: string) => linkSplit ? joinLinksSplitAtBreaks(reader(text)) : reader(text);
    return { gfmItems: memo(normalized(gfmItems)), plainBlocks: memo(readers.blocks), read: memo(normalized(read)), readBlocks: memo(readBlocks) };
  };
  /** The two boxes compared at one stage of a case: the textarea's text, and the editor's
   *  document (`at`: its rendering, its own items and blocks), and the editor's over the text as
   *  it parses it. Whether each box took the key is the key's, at any stage. An Enter case's tests
   *  also see the two boxes right after the key (`atKey`). */
  const judge = (
    record: ReadCase,
    reading: Reading,
    stage: {
      readonly afterTyping: boolean;
      readonly typedAt: number | undefined;
      readonly beforeTyping: Compared["beforeTyping"];
      readonly personCaret?: Compared["personCaret"];
      readonly typing?: Compared["typing"];
      /** Right after the key: R2's or R7's condition for a key that changes nothing, where it
       *  holds (`Compared.noOp`), and for a read-back refusal its witness on the text the key met. */
      readonly noOp?: Compared["noOp"];
      readonly witness?: ReadBackWitness;
      /** What the box's own code did besides its text: during the key right after it, along this
       *  path after typing. */
      readonly conduct: BoxConduct;
      readonly refusedMove?: boolean;
      /** Right after a Tab: R2's sink column into a box-only empty item (`Compared.boxEmptySink`). */
      readonly boxEmptySink?: Compared["boxEmptySink"];
      readonly newItemLine?: Compared["newItemLine"];
      readonly splitColumn?: Compared["splitColumn"];
      readonly movedQuoteLines?: Compared["movedQuoteLines"];
      readonly movedEmptyMarkers?: Compared["movedEmptyMarkers"];
      readonly movedLines?: Compared["movedLines"];
      readonly plainResult?: Compared["plainResult"];
      readonly textareaCaret?: Compared["textareaCaret"];
      /** Whether this path differs as the editor over the text as it parses it reads it. */
      readonly pathDiffersAsParsed?: boolean;
    },
    textareaText: string,
    at: EditorAt,
    asParsedAt: EditorAt | undefined
  ): Comparison => {
    const { read: readItems, readBlocks: readOwnBlocks } = reading;
    const { rendering, state } = at;
    const normalize = (items: readonly GfmItem[]) =>
      linkSplitTexts.has(record.textId) ? joinLinksSplitAtBreaks(items) : items;
    const textareaItems = readItems(textareaText);
    const textareaBlocks = readOwnBlocks(textareaText);
    const atKeyOf = (editorAtKey: EditorAt | undefined) =>
      record.key !== "Enter" || editorAtKey?.rendering.markdown === undefined
        ? undefined
        : {
            editorDocItems: normalize(editorAtKey.state.docItems),
            editorMarkdown: editorAtKey.rendering.markdown,
            textareaText: record.textarea.text,
          };
    const { conduct, pathDiffersAsParsed, typing, witness, ...rest } = stage;
    // A key the box held is held to the editor's own command (`judgedClass`).
    const heldBy = (editor: EditorPress) =>
      stage.noOp === undefined ? undefined : { ...stage.noOp, editorChanged: editor.doc !== editor.before, witness };
    // The comparison with `markdown` as the stored Markdown: the editor's checked HTML reading of
    // its document against the textarea, the document so read, and the ordinary classifier's class.
    const readAt = (markdown: string | undefined) => {
      const document = htmlReadingOfBox(textareaText, readers.parse, readOwnBlocks, (gfmBlocks) => checkedHtmlBlocks(
        state.docBlocks, gfmBlocks, markdown === undefined ? null : readOwnBlocks(markdown), markdown, state.docItems, state.docHtmlFirst,
        (source) => ({ items: readItems(source), blocks: readOwnBlocks(source) })
      ), { typedAt: stage.typedAt, typing: stage.typing });
      const typedBeforeHtml = wordsBeforeHtml({ blocks: document.blocks, items: document.items ?? state.docItems }, state.docHtmlTails, { blocks: textareaBlocks, items: textareaItems });
      const docItems = normalize(typedBeforeHtml.items);
      const docBlocks = typedBeforeHtml.blocks;
      // The stored Markdown with LINUX-3831 R1's located loss undone, where only that loss kept it
      // from reading as the document (`checkedHtmlBlocks`); else the Markdown as given.
      const storedMarkdown = markdown === undefined ? undefined : document.markdown;
      const items = storedMarkdown === undefined ? null : readItems(storedMarkdown);
      const blocks = storedMarkdown === undefined ? null : readOwnBlocks(storedMarkdown);
      const compared = {
        ...rest,
        beforeKey: record.text,
        docItems,
        key: record.key,
        keyCaret: keyCaretOf(record),
        keyItem: keyItemOf(record),
        leaves: readers.leaves,
        markLostOnLoad: markLostTexts.has(record.textId),
        parse: readers.parse,
        scope: record.scope,
        shape: record.shape,
        textareaText,
      };
      const classifiedOf = (editor: Parameters<typeof classify>[1], htmlReading = document.reading) => judgedClass(classify(
        {
          ...compared,
          htmlReading,
          atKey: atKeyOf(record.at),
          read: readItems,
          readBlocks: readOwnBlocks,
          textareaBlocks,
          textareaItems,
          typing,
        },
        editor,
        record.textarea.taken,
        record.editor.taken
      ), conduct, heldBy(record.editor));
      const classified = classifiedOf({ blocks: document.stored, document: { blocks: docBlocks, items: docItems }, items, markdown: storedMarkdown });
      return { blocks, classified, classifiedOf, compared, docBlocks, docItems, document, items, storedMarkdown, typedBeforeHtml };
    };
    const written = readAt(rendering.error === undefined ? rendering.markdown : undefined);
    // Plan v256: where the comparison fails and the stored Markdown holds LINUX-3831 R1's located
    // loss, the ordinary classifier runs again on that Markdown with that loss alone undone, and
    // the case takes the class it gives where it passes; the loss is counted apart, that issue
    // its carrier. Every other part of the writer's Markdown stays as it wrote it.
    const undone = written.storedMarkdown !== undefined && FAILING.includes(written.classified)
      ? restoreHtmlPrefixes(written.storedMarkdown, htmlValuesOf(state.docBlocks, state.docItems, state.docHtmlFirst))
      : undefined;
    const retried = undone === undefined ? undefined : readAt(undone.markdown);
    const chosen = retried !== undefined && !FAILING.includes(retried.classified) ? retried : written;
    const lossUndone = chosen === retried ? (undone?.restored ?? 0) : 0;
    const { blocks, classified, classifiedOf, compared, docBlocks, docItems, document, items, storedMarkdown, typedBeforeHtml } = chosen;
    countHtml(document.reading, record);
    const renderedAsDocument = (renderedItems: readonly GfmItem[], renderedBlocks: readonly Block[]) => {
      const rendered = checkedHtmlBlocks(
        state.docBlocks, renderedBlocks, renderedBlocks, undefined, state.docItems, state.docHtmlFirst,
        (source) => ({ items: readItems(source), blocks: readOwnBlocks(source) })
      );
      return sameItems(renderedItems, rendered.items ?? state.docItems) && sameBlocks(renderedBlocks, rendered.blocks);
    };
    // The editor's own document as GFM reads it, an HTML-only paragraph as the block it faces, with
    // the textarea's and the stored Markdown's readings beside it (plan v248).
    const own = wordsBeforeHtml({ blocks: document.asGfm, items: document.items ?? state.docItems }, state.docHtmlTails, { blocks: textareaBlocks, items: textareaItems });
    const ownDocument = { items: normalize(own.items), blocks: own.blocks };
    const textareaReading = { items: normalize(textareaItems), blocks: textareaBlocks };
    const storedReading = items === null || blocks === null ? null : { items: normalize(items), blocks };
    // Plan v248 and v250: c-list-continue judges the textarea against the editor's own document.
    // Where the comparison fails and the stored Markdown reads otherwise than that document, it is
    // judged again with the document in the stored Markdown's place, the HTML round trip being the
    // writer's (`againstOwnDocument`), and difference (9)'s test reading the document's own leaves
    // (plan v256): a pass there is the writer's defect, the same as editor-defect and a named
    // difference as its class, counted apart (`JUDGED AGAINST THE DOCUMENT`).
    const again = againstOwnDocument(ownDocument, storedMarkdown, document.reading, state.docLeaves);
    const againstDocument = !FAILING.includes(classified) || storedReading === null || sameReading(storedReading, ownDocument)
      ? classified
      : classifiedOf(again.editor, again.htmlReading);
    const judgedAgainstDocument = FAILING.includes(classified) && !FAILING.includes(againstDocument);
    // Plan v248: a textarea that reads as the document whose stored Markdown read so only with
    // LINUX-3831 R1's loss undone is an editor defect, counted apart with that carrier.
    const restored = document.prefixesRestored > 0;
    const current = (restored && classified === "same") || (judgedAgainstDocument && againstDocument === "same")
      ? EDITOR_DEFECT
      : judgedAgainstDocument ? againstDocument : classified;
    if (restored) countUp(htmlPrefixRestored, current);
    if (lossUndone > 0) countUp(htmlPrefixUndone, current);
    if (judgedAgainstDocument) countUp(againstDocumentClasses, current);
    // Before: plain gfmItems and blocks on both sides, and the editor over the text as it parses it,
    // with that editor's own document.
    const beforeAt = asParsedAt ?? at;
    const before = beforeAt.rendering;
    const asParsedDocument = checkedHtmlBlocks(
      beforeAt.state.docBlocks, reading.plainBlocks(textareaText), before.error === undefined ? reading.plainBlocks(before.markdown) : null, before.markdown, beforeAt.state.docItems, beforeAt.state.docHtmlFirst,
      (source) => ({ items: reading.gfmItems(source), blocks: reading.plainBlocks(source) })
    );
    const asParsedTyped = wordsBeforeHtml(
      { blocks: asParsedDocument.blocks, items: asParsedDocument.items ?? beforeAt.state.docItems },
      beforeAt.state.docHtmlTails,
      { blocks: reading.plainBlocks(textareaText), items: reading.gfmItems(textareaText) }
    );
    const beforeDocument = { blocks: asParsedTyped.blocks, items: normalize(asParsedTyped.items) };
    const classAsParsed = asParsedFailed.has(record.textId)
      ? "baseline-differs"
      : judgedClass(classify(
          {
            ...compared,
            htmlReading: asParsedDocument.reading,
            atKey: atKeyOf(record.asParsedAt ?? record.at),
            read: reading.gfmItems,
            readBlocks: reading.plainBlocks,
            textareaBlocks: reading.plainBlocks(textareaText),
            textareaItems: reading.gfmItems(textareaText),
            typing: typing && { ...typing, pathDiffers: pathDiffersAsParsed ?? typing.pathDiffers },
          },
          before.error === undefined && asParsedDocument.markdown !== undefined
            ? {
                blocks: asParsedDocument.stored,
                document: beforeDocument,
                items: reading.gfmItems(asParsedDocument.markdown),
                markdown: asParsedDocument.markdown,
              }
            : { blocks: null, document: beforeDocument, items: null, markdown: undefined },
          record.textarea.taken,
          (record.editorAsParsed ?? record.editor).taken
        ), conduct, heldBy(record.editorAsParsed ?? record.editor));
    const kept = current !== "same" || classAsParsed !== "same";
    const markdown = storedMarkdown;
    const carriedPaths: (readonly [carrier: string, writerPath: string])[] =
      current !== EDITOR_DEFECT || markdown === undefined
        ? []
        : [
            ...(restored ? [WRITER_PATHS.htmlPrefix] : []),
            ...(document.reading.carried > 0 ? [WRITER_PATHS.ejection] : []),
            ...(blankParagraphCarried({ ...compared, textareaItems, textareaBlocks }, judgedAgainstDocument ? again.editor.document : { blocks: docBlocks, items: docItems }, markdown)
              ? [WRITER_PATHS.blankParagraph]
              : []),
            ...(document.reading.leadingBreaks > 0 ? [WRITER_PATHS.leadingBreaks] : []),
            ...(typedBeforeHtml.read.some((tail) => wordsAndHtmlOnOneLine(markdown, tail)) ? [WRITER_PATHS.oneLine] : []),
            ...(items !== null && document.stored !== null && terminalItemRunsDropped({ blocks: docBlocks, items: docItems }, { blocks: document.stored, items })
              ? [terminalLinkBreakDropped({ blocks: docBlocks, items: docItems }, { blocks: document.stored, items })
                ? WRITER_PATHS.terminalLinkBreak
                : WRITER_PATHS.terminalBreakRun]
              : []),
            ...(items !== null && document.stored !== null && terminalItemRunsBackslashed({ blocks: docBlocks, items: docItems }, { blocks: document.stored, items })
              ? [WRITER_PATHS.terminalBreakBackslash]
              : []),
          ];
    // LINUX-3425 carries what no named path above does: its R1 (plan v250), where the document holds
    // an item whose first paragraph is empty, a task whose words were deleted or one followed by a
    // block of its own or a sublist; and by its subject (plan v251), an empty item before its sibling
    // as the first items of a quote's list right after the parent's words, whose marker the writer
    // writes alone; each where the stored Markdown does not read back as the document.
    if (current === EDITOR_DEFECT && carriedPaths.length === 0 && storedReading !== null && !sameReading(storedReading, ownDocument)) {
      if (quotedEmptyItemAsWords(ownDocument, storedReading)) carriedPaths.push(WRITER_PATHS.quotedEmptyItem);
      else if (emptyItemHoldsMore(ownDocument)) carriedPaths.push(WRITER_PATHS.emptyItemBlocks);
    }
    // Plan v254: the losses no path above names, each carried by the requirement whose words cover
    // it, or by an issue's subject where its recorded shape names it; each found only where undoing
    // exactly that loss reads the stored Markdown back as the document.
    if (current === EDITOR_DEFECT && carriedPaths.length === 0 && markdown !== undefined && storedReading !== null && !sameReading(storedReading, ownDocument)) {
      const readStored = (source: string) => ({ items: normalize(readItems(source)), blocks: readOwnBlocks(source) });
      const found: [path: readonly [carrier: string, writerPath: string], carried: boolean][] = [
        [WRITER_PATHS.laterBlockLazy, laterBlockReadAsLazyLine(ownDocument, storedReading)],
        [WRITER_PATHS.leadingBreaks, leadingLineFeedsWritten(ownDocument, markdown, readStored)],
        [WRITER_PATHS.blankItemBare, blankItemWrittenBare(ownDocument, markdown, readStored)],
        [WRITER_PATHS.leadingSpace, leadingSpaceAsPadding(ownDocument, markdown, readStored)],
        [WRITER_PATHS.markEdge, markEdgeDelimitersAsText(ownDocument, storedReading)],
        [WRITER_PATHS.htmlStart, htmlStartAsBlock(ownDocument, markdown, readStored)],
        [WRITER_PATHS.linkEndSpace, linkEndSpaceDropped(ownDocument, storedReading)],
        [WRITER_PATHS.linkEdgeNbsp, linkEdgeNbspMoved(ownDocument, storedReading)],
        [WRITER_PATHS.codeSpanFence, codeSpanAsFence(ownDocument, markdown, readStored)],
      ];
      for (const [path, carried] of found) if (carried) carriedPaths.push(path);
    }
    if (current === EDITOR_DEFECT && carriedPaths.length === 0) countUp(uncarried, `${record.key} ${record.scope}${stage.typing === undefined ? "" : " typed"} | ${record.textId.includes("/dimensions/") ? record.textId.split("/").slice(0, 3).join("/") : record.textId}`);
    // Plan v256: LINUX-3831 R1 carries the loss undone before the class was given, counted apart;
    // the editor defect that remains with that loss undone needs a carrier of its own above.
    if (current === EDITOR_DEFECT && lossUndone > 0) carriedPaths.unshift(WRITER_PATHS.htmlPrefix);
    if (carriedPaths.includes(WRITER_PATHS.terminalLinkBreak)) terminalLinkBreakTexts.add(record.textId);
    countV129(typedBeforeHtml.read.length > 0, document.reading.leadingBreaks, current, carriedPaths);
    const ownership = paragraphOwnership({ blocks: textareaBlocks, items: textareaItems }, { blocks: docBlocks, items: docItems });
    let split: Split | undefined;
    if (FAILING.includes(current))
      split = storedReading === null
        ? { side: "writer", difference: "the writer refused the document", document: ownDocument }
        : {
            side: "textarea",
            difference: sameReading(textareaReading, ownDocument) ? `${current} where both read as the document` : readingDifference(textareaReading, ownDocument),
            document: ownDocument,
          };
    return {
      class: current,
      classAsParsed,
      editor: {
        error: rendering.error,
        markdown: rendering.markdown,
        renderingReadsAsDocument:
          items !== null && blocks !== null && renderedAsDocument(items, blocks),
        ...(kept ? { blocks, items } : {}),
        ...(carriedPaths.length > 0
          ? { carrier: [...new Set(carriedPaths.map(([carrier]) => carrier))].join(", "), writerPaths: carriedPaths.map(([, path]) => path) }
          : {}),
        ...(lossUndone > 0 ? { prefixLossUndone: lossUndone } : {}),
      },
      editorAsParsed: asParsedAt === undefined ? undefined : { markdown: asParsedAt.rendering.markdown },
      ...(ownership.length > 0 ? { ownership } : {}),
      personCaret: stage.personCaret,
      textarea: { text: textareaText, ...(kept ? { blocks: textareaBlocks, items: textareaItems } : {}) },
      ...(split === undefined ? {} : { split }),
      ...(conduct.errors === undefined && conduct.breaches === undefined ? {} : { box: { breaches: conduct.breaches, errors: conduct.errors } }),
      ...(current === INTERLOCKED_CHAINS
        ? {
            words: keptWords({
              ...written.compared,
              atKey: atKeyOf(record.at),
              editorBlocks: written.blocks ?? [],
              editorItems: written.items ?? [],
              editorMarkdown: written.storedMarkdown ?? "",
              read: readItems,
              readBlocks: readOwnBlocks,
              textareaBlocks,
              textareaItems,
              typing,
            }),
          }
        : {}),
    };
  };
  /** A case's comparisons after typing: each word shape along each path, the textarea's text that
   *  path gave beside the editor's document that path gave. Where textarea paths disagree but the
   *  editor results read alike, both paths are `path-differs` (`pathsDiffering`). A path the editor
   *  has no document for is not compared; the coverage counts it. */
  const typedOf = (record: ReadCase, reading: Reading, target: TypingTarget, movedEmptyMarkers: Compared["movedEmptyMarkers"], plainResult: Compared["plainResult"]): Comparison[] => {
    const stage =
      target === "key-caret"
        ? { asParsed: record.asParsedTyped, caret: record.textarea.caretAfterKey, editor: record.editorTyped, typed: record.textarea.typed }
        : { asParsed: record.asParsedNewItem, caret: record.textarea.newItem?.caret, editor: record.editorNewItem, typed: record.textarea.newItem?.typed };
    const { caret, typed } = stage;
    if (typed === undefined || caret === undefined) return [];
    const beforeTyping = { caret, text: record.textarea.text };
    const personCaret = record.key === "Enter" ? undefined : personCaretOf(record, caret);
    return typed.flatMap(({ words, paths }) => {
      const editorPaths = stage.editor?.find((each) => each.words === words)?.paths;
      const asParsedPaths = stage.asParsed?.find((each) => each.words === words)?.paths;
      const joined = paths.flatMap((each) => {
        const at = editorPaths?.find((one) => one.path === each.path)?.at;
        const asParsedAt = asParsedPaths?.find((one) => one.path === each.path)?.at;
        return at === undefined ? [] : [{ ...each, asParsedAt, at }];
      });
      const differing = pathsDiffering(
        joined.map(({ at, path, text }) => ({ markdown: at.rendering.markdown, path, text })),
        reading.read,
        reading.readBlocks
      );
      const differingAsParsed = pathsDiffering(
        joined.map(({ asParsedAt, at, path, text }) => ({ markdown: (asParsedAt ?? at).rendering.markdown, path, text })),
        reading.gfmItems,
        reading.plainBlocks
      );
      return joined.map(({ asParsedAt, at, breaches, caret: pathCaret, errors, path, text }) => {
        // The typed `Zed` in this path's text, which every word shape holds once, at or after the
        // caret the words went in at: a text's own words can hold `Zed` before it.
        const zed = text.indexOf("Zed", caret) === -1 ? text.indexOf("Zed") : text.indexOf("Zed", caret);
        const comparison = judge(
          record,
          reading,
          {
            afterTyping: true,
            beforeTyping,
            conduct: { breaches, errors },
            movedEmptyMarkers,
            pathDiffersAsParsed: differingAsParsed.has(path),
            personCaret,
            plainResult,
            typedAt: zed === -1 ? undefined : zed,
            typing: { path, pathDiffers: differing.has(path), words },
          },
          text,
          at,
          asParsedAt
        );
        return { ...comparison, typing: { caret: pathCaret, path, target, words } };
      });
    });
  };
  // Each case's places in the set, read again with the checkout's parser, for R2's and R7's
  // conditions for a key that changes nothing (`noOpDecision`): from the editor's own items right before
  // and right after its key, and from the text the key met.
  const planned = new Map(
    planSet((text) => itemPlaces(text, readers.parse(text), readers.isReference)).plans.flatMap((plan) =>
      plan.cases.map((each) => [each.id, { items: plan.items, spec: each }] as const)
    )
  );
  // Whether each text's difference (2) lines interlock, read once per text: there the model's own
  // result of each key judges the box (`INTERLOCKED_CHAINS`).
  const interlocked = new Map<string, boolean>();
  const results: Result[] = cases.map((record) => {
    const reading = readingOf(linkSplitTexts.has(record.textId));
    const plan = planned.get(record.id);
    if (!interlocked.has(record.text)) interlocked.set(record.text, interlockedChains(record.text, readers.parse));
    // Held: the box took the key and left its text and its caret or selection as they were.
    const [start, end] = record.textarea.selectionAfterKey;
    const kept =
      record.textarea.taken &&
      record.textarea.text === record.text &&
      start === record.textarea.range[0] &&
      end === record.textarea.range[1];
    const caret = record.textarea.taken ? record.textarea.caretAfterKey : undefined;
    const text = record.textarea.text;
    const modelled = () => {
      const plain = plan === undefined || interlocked.get(record.text) !== true
        ? undefined
        : record.key === "Enter"
          ? plainNewlineAt(record.text, readers.parse, plan.items, plan.spec)
          : { caret: undefined, text: plainMoveAt(record.text, readers.parse, plan.items, plan.spec) };
      const decision =
        plan === undefined
          ? undefined
          : noOpDecision(record.text, readers.parse, plan.items, plan.spec, {
              after: record.at.state.docItems,
              before: record.before.state.docItems,
              taken: record.editor.taken,
            });
      const readBack =
        plan === undefined || decision?.kind !== "read-back-refusal" ? undefined : readBackRefusalAt(record.text, readers.parse, plan.items, plan.spec);
      return {
        boxEmptySink: plan === undefined ? undefined : boxEmptySinkColumns(record.text, readers.parse, plan.items, plan.spec),
        decision,
        drops: plan === undefined || caret === undefined ? undefined : dropJudgment(record.text, readers.parse, plan.items, plan.spec, { caret, text }),
        respellings: plan === undefined || caret === undefined ? undefined : respellingJudgment(record.text, readers.parse, plan.items, plan.spec, { caret, text }),
        movedEmptyMarkers: plan === undefined ? undefined : movedEmptyMarkersAt(record.text, readers.parse, plan.items, plan.spec),
        movedLines: plan === undefined ? undefined : movedLinesAt(record.text, readers.parse, plan.items, plan.spec),
        movedQuoteLines: plan === undefined ? undefined : movedQuoteLinesAt(record.text, readers.parse, plan.items, plan.spec),
        newItemLine: plan === undefined ? undefined : newItemLineAt(record.text, readers.parse, plan.items, plan.spec, text, caret),
        plain,
        witness: readBack === undefined || plan === undefined
          ? undefined
          : { ...readBack, input: record.text, plainMove: plainMoveAt(record.text, readers.parse, plan.items, plan.spec) },
      };
    };
    const { model, modelError } = (() => {
      try {
        return { model: modelled(), modelError: undefined };
      } catch (error) {
        return { model: undefined, modelError: error instanceof Error ? error.message : String(error) };
      }
    })();
    const kind = model?.decision?.kind;
    const splitColumn = record.key !== "Enter" || plan === undefined || caret === undefined
      ? undefined
      : boxSplitColumnKept(record.text, offsetOf(plan.items, plan.spec.from), text, caret, readers.parse);
    const judged = judge(
      record,
      reading,
      {
        afterTyping: false,
        beforeTyping: undefined,
        conduct: record.textarea,
        noOp: model?.decision === undefined ? undefined : { byBox: model.decision.byBox, kept, kind: model.decision.kind },
        witness: model?.witness,
        refusedMove: model !== undefined && kind === undefined && record.key !== "Enter" && kept && record.editor.doc !== record.editor.before,
        boxEmptySink: model?.boxEmptySink,
        newItemLine: model?.newItemLine,
        splitColumn,
        movedQuoteLines: model?.movedQuoteLines,
        movedEmptyMarkers: model?.movedEmptyMarkers,
        movedLines: model?.movedLines,
        plainResult: model?.plain,
        textareaCaret: caret,
        typedAt: undefined,
      },
      record.textarea.text,
      record.at,
      record.asParsedAt
    );
    // Right after the key, a newline key's result that drops more marks than the independent
    // model's split must, or writes a respelling or an escape GFM reads alike without, takes a class
    // of its own, the class it has otherwise kept beside it.
    const written = judgedClass(judged.class, record.textarea, undefined, { drops: model?.drops, respellings: model?.respellings });
    return {
      // The independent model threw on the text the key met: the case is listed under a class of
      // its own, which fails the gate, and judged no further, but where the box's own code threw or
      // broke one native edit, which come before every other class.
      afterKey: modelError !== undefined && judged.class !== BOX_THREW && judged.class !== NATIVE_EDIT_BREACH
        ? { ...judged, class: MODEL_THREW, modelError }
        : written === judged.class ? judged : { ...judged, class: written, classOtherwise: judged.class },
      boxKept: kept,
      ...(model?.drops === undefined ? {} : { drops: model.drops }),
      ...(model?.respellings === undefined ? {} : { respellings: model.respellings }),
      ...(model?.plain === undefined ? {} : { plain: model.plain }),
      editor: { selection: record.editor.selection, taken: record.editor.taken },
      editorAsParsed: record.editorAsParsed === undefined ? undefined : { taken: record.editorAsParsed.taken },
      id: record.id,
      key: record.key,
      kind: record.kind,
      noOp: kind === undefined ? undefined : {
        editorChanged: record.editor.doc !== record.editor.before,
        kind,
        readBack: model?.witness === undefined || plan === undefined ? undefined : { ...model.witness, spec: plan.spec },
      },
      place: record.place,
      r7Edge: record.r7Edge,
      scope: record.scope,
      shape: record.shape,
      text: record.text,
      textarea: {
        caretAfterKey: record.textarea.caretAfterKey,
        noChange: record.textarea.noChange,
        range: record.textarea.range,
        taken: record.textarea.taken,
      },
      textId: record.textId,
      typed: model === undefined ? [] : [...typedOf(record, reading, "key-caret", model.movedEmptyMarkers, model.plain), ...typedOf(record, reading, "new-item", model.movedEmptyMarkers, model.plain)],
    };
  });
  const dir = join(args.out, `compare-${args.mode}`);
  mkdirSync(dir, { recursive: true });
  // One line per case, and one for each text whose cases were not compared and each case whose
  // press passed a bound, written a line at a time: a whole run's lines are too many for one string.
  const resultsFile = openSync(join(dir, "results.jsonl"), "w");
  for (const text of skipped)
    writeSync(
      resultsFile,
      `${JSON.stringify({
        class: "baseline-differs",
        editorBlocks: text.current.editorBlocks,
        editorItems: text.current.editorItems,
        expected: text.expected,
        expectedBlocks: text.expectedBlocks,
        kind: text.kind,
        reason: text.current.reason,
        seed: text.seed,
        shape: text.shape,
        text: text.text,
        textId: text.textId,
      })}\n`
    );
  for (const { type, ...hang } of hangs) writeSync(resultsFile, `${JSON.stringify(hang)}\n`);
  for (const result of results) writeSync(resultsFile, `${JSON.stringify(result)}\n`);
  closeSync(resultsFile);
  // Every refusal of this run with the model's own evidence, so a widened set keeps its witnesses.
  writeFileSync(
    join(dir, "read-back-witnesses.jsonl"),
    results
      .flatMap((result) => (result.noOp?.readBack === undefined ? [] : [JSON.stringify({ id: result.id, place: result.place, textId: result.textId, ...result.noOp.readBack })]))
      .map((line) => `${line}\n`)
      .join("")
  );
  // Each case one of whose comparisons the model's own result judges (`INTERLOCKED_CHAINS`), with
  // what a person needs to judge it by hand: the box's text and caret right after the key, the
  // model's own result, the editor's Markdown, and each such comparison's word check.
  const interlockedCases = results.filter((result) =>
    result.afterKey.class === INTERLOCKED_CHAINS || result.typed.some((comparison) => comparison.class === INTERLOCKED_CHAINS));
  writeFileSync(
    join(dir, "interlocked-chains.jsonl"),
    interlockedCases
      .map((result) => JSON.stringify({
        box: { caret: result.textarea.caretAfterKey, text: result.afterKey.textarea.text },
        editor: result.afterKey.editor.markdown,
        id: result.id,
        key: result.key,
        keyStage: { class: result.afterKey.class, words: result.afterKey.words },
        place: result.place,
        plain: result.plain,
        scope: result.scope,
        text: result.text,
        textId: result.textId,
        typed: result.typed.filter((comparison) => comparison.class === INTERLOCKED_CHAINS).map((comparison) => ({
          box: comparison.textarea.text,
          editor: comparison.editor.markdown,
          path: comparison.typing?.path,
          target: comparison.typing?.target,
          words: comparison.words,
          shape: comparison.typing?.words,
        })),
      }))
      .map((line) => `${line}\n`)
      .join("")
  );

  // Each case right after its key (an Enter case's at the key), and each Enter case and caret Tab
  // and Shift+Tab after typing: one comparison per word shape and path (`typing`).
  type View = { readonly result: Result; readonly comparison: Comparison };
  const afterKey: View[] = results.map((result) => ({ comparison: result.afterKey, result }));
  const afterTyping: View[] = results.flatMap((result) => result.typed.map((comparison) => ({ comparison, result })));
  const column = (value: string | number, width = 14) => String(value).padStart(width);
  const widths = CLASSES.map((name) => Math.max(14, name.length + 2));
  const classColumns = CLASSES.map((name, index) => column(name, widths[index])).join("");
  const countColumns = (counts: readonly number[]) => counts.map((value, index) => column(value, widths[index])).join("");
  say(
    `CASES: ${results.length} compared (${writer}); rows without ", typed" are right after the key, rows with it after typing, one comparison per word shape and path`
  );
  // `r7-edge` counts, beside the classes and not among them, the comparisons whose Enter caret or
  // selection end stood inside a construct the editor holds as one unit (R7), which reads it at
  // its nearer edge.
  say(`${"key".padEnd(24)}${classColumns}${column("total")}${column("r7-edge")}`);
  const row = (label: string, views: readonly View[]) => {
    const values = CLASSES.map((verdict) => views.filter((view) => view.comparison.class === verdict).length);
    const r7 = views.filter((view) => view.result.r7Edge).length;
    say(`${label.padEnd(24)}${countColumns(values)}${column(views.length)}${column(r7)}`);
  };
  const labels = ["Enter caret", "Enter mid-line", "Tab caret", "Tab selection", "Shift-Tab caret", "Shift-Tab selection"];
  for (const label of labels) row(label, afterKey.filter((view) => `${view.result.key} ${view.result.scope}` === label));
  row("total", afterKey);
  for (const label of ["Enter caret", "Enter mid-line", "Tab caret", "Shift-Tab caret"])
    row(`${label}, typed`, afterTyping.filter((view) => view.comparison.typing?.target === "key-caret" && `${view.result.key} ${view.result.scope}` === label));
  for (const label of ["Enter caret", "Enter mid-line"])
    row(`${label}, new item`, afterTyping.filter((view) => view.comparison.typing?.target === "new-item" && `${view.result.key} ${view.result.scope}` === label));
  row("total, typed", afterTyping);
  const all = [...afterKey, ...afterTyping];
  const r7Failing = all.filter((view) => view.result.r7Edge && FAILING.includes(view.comparison.class)).length;
  say(`r7-edge comparisons (Enter's caret or a selection end at a unit's nearer edge) of a failing class: ${r7Failing}`);
  const unread = all.filter((view) => view.comparison.editor.error === undefined && !view.comparison.editor.renderingReadsAsDocument);
  say(`comparisons whose rendering GFM reads otherwise than the editor's own list items and blocks: ${unread.length}`);
  say(
    `HTML reading (plan v98 item 31) of the editor's documents: ${htmlTextIds.size} texts, ${htmlCaseIds.size} cases, ${htmlTally.comparisons} comparisons met it; ${htmlTally.admitted} paragraphs read as GFM's HTML block, ${htmlTally.notHtmlOnly} hold words or marks besides HTML, ${htmlTally.valueDiffers} differ from GFM's value, ${htmlTally.roundTripDiffers} change in the editor's stored Markdown`
  );
  say(
    `HTML writer ejection: ${htmlTally.carried} admitted document paragraphs with the exact empty-task writer loss, counted as editor-defect where the document agrees, carrier ${WRITER_EJECTION_CARRIER}`
  );
  say(
    `HTML item words opening with blank lines (plan v129): ${htmlTally.leadingBreaks} admitted document paragraphs whose stored Markdown wrote an item's words that begin with blank lines as they are, counted as editor-defect where the document agrees; comparisons by class: ${classCounts(v129.leadingBreaks)}`
  );
  say(
    `HTML words before an HTML block (plan v129): comparisons where the editor's paragraph of exactly the textarea's words then HTML nodes read as those words and GFM's HTML block right after them, by class: ${classCounts(v129.wordsBeforeHtml)}`
  );
  say(`EDITOR DEFECT CARRIERS: carried editor-defect comparisons by recorded carrier and writer path: ${classCounts(v129.carried)}`);
  say(`HTML PREFIXES RESTORED (plan v248, LINUX-3831 R1): comparisons whose stored Markdown read as the editor's document only with a multiline HTML value's later lines given back their container's prefix, by class: ${classCounts(htmlPrefixRestored)}`);
  say(`HTML PREFIX LOSS UNDONE (plan v256, LINUX-3831 R1): failing comparisons that the ordinary classifier passes once that located loss alone is undone in their stored Markdown, the loss counted apart, by class: ${classCounts(htmlPrefixUndone)}`);
  say(`JUDGED AGAINST THE DOCUMENT (plan v248): failing comparisons whose stored Markdown reads otherwise than the editor's own document and that pass judged against that document, by the class that gives: ${classCounts(againstDocumentClasses)}`);
  const uncarriedTotal = [...uncarried.values()].reduce((sum, count) => sum + count, 0);
  say(`EDITOR DEFECT UNCARRIED: ${uncarriedTotal} editor-defect comparisons no writer path or requirement carries, by key, stage and family: ${[...uncarried].sort(([, a], [, b]) => b - a).map(([group, count]) => `${group} ${count}`).join("; ") || "none"}`);
  say(`TERMINAL LINK BREAK (plan v138): the writer wrote no hard break that ends a link's words, counted under LINUX-3425 R4 final break, in ${terminalLinkBreakTexts.size} texts: ${[...terminalLinkBreakTexts].sort().join(", ") || "none"}`);
  // Plan item 37, L3: a paragraph that changes owner between the boxes is named on each such
  // comparison, whatever its class; difference (3)'s key-stage state, the one reading plan v126
  // allows, shows as editor-defect with the writer path's carrier.
  const owned = all.filter((view) => view.comparison.ownership !== undefined);
  say(
    `PARAGRAPH_OWNERSHIP: ${owned.length} comparisons where one box holds words as an item's own and the editor's document only as a later paragraph, or the reverse; classes: ${[...new Set(owned.map((view) => view.comparison.class))].sort().join(", ") || "none"}; ${owned.filter((view) => view.comparison.editor.carrier !== undefined).length} carried`
  );
  for (const view of owned.slice(0, 40))
    say(`  ${view.result.textId} ${view.result.key} ${view.result.scope} ${view.result.place}${view.comparison.typing === undefined ? "" : ` typed ${JSON.stringify(view.comparison.typing.words)} ${view.comparison.typing.path}`}: ${JSON.stringify(view.comparison.ownership)} -> ${view.comparison.class}${view.comparison.editor.carrier === undefined ? "" : ` carrier ${view.comparison.editor.carrier}`}`);
  // Plan v248: every failing comparison by whose it is, and on each side by what differs, the
  // key and the stage; split.txt gives each group's first comparison with its three readings.
  const splitGroups = new Map<string, View[]>();
  for (const view of all) {
    const split = view.comparison.split;
    if (split === undefined) continue;
    const group = `${split.side} | ${view.result.key} ${view.result.scope} ${view.comparison.typing === undefined ? "key" : "typed"} | ${split.difference}`;
    const views = splitGroups.get(group);
    if (views === undefined) splitGroups.set(group, [view]);
    else views.push(view);
  }
  const sideOf = (side: Split["side"]) => [...splitGroups].filter(([group]) => group.startsWith(`${side} |`)).flatMap(([, views]) => views);
  const casesOf = (views: readonly View[]) => new Set(views.map((view) => view.result.id)).size;
  const textareaSide = sideOf("textarea");
  const writerSide = sideOf("writer");
  say(
    `SPLIT (plan v248): ${textareaSide.length + writerSide.length} failing comparisons, each judged against the editor's own document; the textarea's text reads otherwise than that document, or fails where both read alike, in ${textareaSide.length} (${casesOf(textareaSide)} cases); the writer refused the document in ${writerSide.length} (${casesOf(writerSide)} cases)`
  );
  const ranked = [...splitGroups].sort(([left, a], [right, b]) => b.length - a.length || left.localeCompare(right));
  for (const [group, views] of ranked)
    say(`  ${String(views.length).padStart(7)} ${group} (${casesOf(views)} cases, ${new Set(views.map((view) => view.result.textId)).size} texts; e.g. ${views[0].result.textId} ${views[0].result.place})`);
  say(
    `SPLIT BASELINE (plan v255): ${skipped.length} baseline-differs texts, each failing its start's reading in the text or the editor's document: ${[...new Set(skipped.map((text) => text.textId))].sort().join(", ") || "none"}`
  );
  writeFileSync(
    join(dir, "split.txt"),
    `${ranked
      .map(([group, views]) => {
        const { comparison, result } = views[0];
        return [
          `${views.length} ${group}`,
          `  case            ${result.textId} ${result.key} ${result.scope} ${result.place}${comparison.typing === undefined ? "" : ` typed ${JSON.stringify(comparison.typing.words)} ${comparison.typing.path}`}`,
          `  text            ${JSON.stringify(result.text)}`,
          `  textarea        ${JSON.stringify(comparison.textarea.text)}`,
          `  stored          ${JSON.stringify(comparison.editor.markdown)}`,
          `  textarea items  ${JSON.stringify(comparison.textarea.items)} blocks ${JSON.stringify(comparison.textarea.blocks)}`,
          `  document items  ${JSON.stringify(comparison.split?.document.items)} blocks ${JSON.stringify(comparison.split?.document.blocks)}`,
          `  stored items    ${JSON.stringify(comparison.editor.items)} blocks ${JSON.stringify(comparison.editor.blocks)}`,
        ].join("\n");
      })
      .join("\n")}\n`
  );
  // What reading box-only lines as empty tasks changes: the editor's seed for a text with one,
  // and the reading of both boxes wherever one appears.
  // Only the texts with a box-only line: elsewhere the reading as parsed (plain `gfmItems`) also
  // drops the words under marks, which says nothing about box-only lines.
  const changed = all.filter(
    (view) => view.result.editorAsParsed !== undefined && view.comparison.classAsParsed !== view.comparison.class
  );
  const transitions = new Map<string, number>();
  for (const view of changed) {
    const step = `${view.comparison.classAsParsed} -> ${view.comparison.class}`;
    transitions.set(step, (transitions.get(step) ?? 0) + 1);
  }
  const changedTyped = changed.filter((view) => view.comparison.typing !== undefined).length;
  say(
    `box-only lines as empty tasks: ${results.filter((result) => result.editorAsParsed !== undefined).length} cases on texts seeded with placeholders; ${changed.length} comparisons (${changed.length - changedTyped} right after the key, ${changedTyped} after typing) change class from the reading as parsed (${[...transitions].map(([step, count]) => `${step} ${count}`).join(", ") || "none"})`
  );
  say(`named differences (named.ts), which pass the gate, in R7's order:`);
  for (const named of NAMED) say(`  (${named.number}) ${named.id}: ${named.reason}`);
  say();
  // R7's named differences, each count on its own line: every comparison of that class, right
  // after the key and after typing.
  for (const named of NAMED) {
    const views = all.filter((view) => view.comparison.class === named.id);
    const typed = views.filter((view) => view.comparison.typing !== undefined).length;
    const where =
      named.id === "typed-in-delimiters"
        ? `; ${views.filter((view) => view.comparison.personCaret?.where === "inside").length} inside a delimiter run, ${views.filter((view) => view.comparison.personCaret?.where === "unit").length} inside a unit, ${views.filter((view) => view.comparison.personCaret?.where !== "inside" && view.comparison.personCaret?.where !== "unit").length} at the edge of a run the typed words turn`
        : "";
    say(`(${named.number}) ${named.id}: ${views.length} (${views.length - typed} right after the key, ${typed} after typing${where})`);
  }
  // The editor's stored Markdown losing what the textarea keeps, counted apart: neither failing nor
  // named.
  const lost = all.filter((view) => view.comparison.class === EDITOR_DEFECT);
  const lostTyped = lost.filter((view) => view.comparison.typing !== undefined).length;
  say(
    `${EDITOR_DEFECT} (counted apart, does not fail the gate): ${lost.length} (${lost.length - lostTyped} right after the key, ${lostTyped} after typing) comparisons where the editor's stored Markdown loses words or items the textarea keeps: the textarea reads as the editor's own document and the stored Markdown otherwise, or the textarea holds the typed \`Zed\` and the stored Markdown none`
  );
  const loadLost = all.filter((view) => view.comparison.class === MARK_LOST_ON_LOAD);
  const loadLostTyped = loadLost.filter((view) => view.comparison.typing !== undefined).length;
  say(
    `${MARK_LOST_ON_LOAD} (an editor defect, counted apart, does not fail the gate): ${loadLost.length} (${loadLost.length - loadLostTyped} right after the key, ${loadLostTyped} after typing) comparisons on the ${markLostTexts.size} texts whose editor loses a mark or a word when it loads them, where the box keeps every word and mark of GFM's reading of the text the key met`
  );
  // Where difference (2)'s lines interlock, the model's own result judges the box's structure and
  // both boxes must keep every word; each such case is in `interlocked-chains.jsonl`.
  const chained = all.filter((view) => view.comparison.class === INTERLOCKED_CHAINS);
  const chainedTyped = chained.filter((view) => view.comparison.typing !== undefined).length;
  say(
    `${INTERLOCKED_CHAINS} (judged by the model's plain result and words, R7 (2)): ${interlockedCases.length} cases (${chained.length - chainedTyped} right after the key, ${chainedTyped} comparisons after typing), each in interlocked-chains.jsonl`
  );
  // The modelled no-change keys: held where the box kept text and caret and the editor's own
  // command left its document unchanged, or a read-back refusal's witness holds; failing where the
  // box changed them, or where the editor moved without that witness. A box refusal where the
  // model says act is compared with the editor instead.
  const byKind = (list: readonly Result[]) =>
    NO_OP_KINDS.map((kind) => `${list.filter((result) => result.noOp?.kind === kind).length} ${kind}`).join(", ");
  const byReason = (list: readonly Result[]) =>
    READ_BACK_REASONS
      .map((reason) => `${list.filter((result) => result.noOp?.readBack?.reason === reason).length} ${reason}`)
      .join(", ");
  const held = results.filter((result) => result.afterKey.class === HELD_NO_OP);
  const heldMoved = held.filter((result) => result.noOp?.editorChanged === true);
  say(
    `${HELD_NO_OP} (counted apart, does not fail the gate): ${held.length} cases right after the key (${byKind(held)}; read-back: ${byReason(held)}), where the model's no-change condition holds on the text the key met, the box took the key and kept its text and caret, nothing typed after, and the editor's own command left its document unchanged or the read-back refusal's witness holds; ${heldMoved.length} of them where the editor's document changed:`
  );
  for (const result of heldMoved)
    say(
      `  [${result.textId}] ${result.key} ${result.scope} at ${result.place} (${result.noOp?.kind}${result.noOp?.readBack === undefined ? "" : ` ${result.noOp.readBack.reason} ${result.noOp.readBack.unit}`}): text ${JSON.stringify(result.text)}, editor ${JSON.stringify(result.afterKey.editor.markdown ?? result.afterKey.editor.error)}`
    );
  const heldEditorMoved = results.filter((result) => result.afterKey.class === HELD_EDITOR_MOVED);
  const heldUnwitnessed = results.filter((result) => result.afterKey.class === HELD_UNWITNESSED);
  for (const [verdict, list, where] of [
    [HELD_EDITOR_MOVED, heldEditorMoved, "the first-item or first-level condition holds and the box kept its text and caret, but the editor's own command changed its document"],
    [HELD_UNWITNESSED, heldUnwitnessed, "the read-back refusal holds and the box kept its text and caret, but the editor's own command changed its document and the refusal's witness does not hold"],
  ] as const) {
    say(`${verdict} (fails the gate): ${list.length} cases right after the key (${byKind(list)}; read-back: ${byReason(list)}), where ${where}:`);
    for (const result of list.slice(0, args.list))
      say(
        `  [${result.textId}] ${result.key} ${result.scope} at ${result.place} (${result.noOp?.kind}${result.noOp?.readBack === undefined ? "" : ` ${result.noOp.readBack.reason} ${result.noOp.readBack.unit}`}): text ${JSON.stringify(result.text)}, editor ${JSON.stringify(result.afterKey.editor.markdown ?? result.afterKey.editor.error)}`
      );
  }
  const broken = results.filter((result) => result.afterKey.class === NO_OP_CHANGED);
  say(`${NO_OP_CHANGED} (fails the gate): ${broken.length} cases right after the key (${byKind(broken)}; read-back: ${byReason(broken)}), where that condition holds and the box changed its text or caret, or did not take the key`);
  const unjustified = results.filter((result) => result.noOp === undefined && result.boxKept);
  const unjustifiedPassing = unjustified.filter((result) => !FAILING.includes(result.afterKey.class));
  say(
    `box refusals where the model says the key acts (compared with the editor): ${unjustified.length} cases, ${unjustified.length - unjustifiedPassing.length} of a failing class; ${unjustifiedPassing.length} not failing:`
  );
  for (const result of unjustifiedPassing)
    say(`  [${result.textId}] ${result.key} ${result.scope} at ${result.place}: ${result.afterKey.class}`);
  for (const [verdict, where, what] of [
    [BOX_THREW, "the box's own code threw during the key or the input", "errors"],
    [NATIVE_EDIT_BREACH, "the box changed its text otherwise than by exactly one native command that gives the change, or issued one where its text did not change", "breaches"],
  ] as const) {
    const views = all.filter((view) => view.comparison.class === verdict);
    const typed = views.filter((view) => view.comparison.typing !== undefined).length;
    say(`${verdict} (fails the gate): ${views.length} comparisons (${views.length - typed} right after the key, ${typed} after typing) in ${casesOf(views)} cases, where ${where}:`);
    for (const { comparison, result } of views.slice(0, args.list)) {
      const { typing } = comparison;
      const typedHere = typing === undefined
        ? ""
        : `, typed ${JSON.stringify(typing.words)} by ${typing.path} ${typing.target === "new-item" ? "at the new item above" : `at ${result.textarea.caretAfterKey}`}`;
      say(`  [${result.textId}] ${result.key} ${result.scope} at ${result.place} (${result.textarea.range.join("..")})${typedHere}: text ${JSON.stringify(result.text)}, textarea ${JSON.stringify(comparison.textarea.text)}: ${(comparison.box?.[what] ?? []).join("; ")}`);
    }
  }
  const modelThrew = results.filter((result) => result.afterKey.class === MODEL_THREW);
  say(`${MODEL_THREW} (fails the gate): ${modelThrew.length} cases, where the independent model threw on the text the key met:`);
  for (const result of modelThrew.slice(0, args.list))
    say(`  [${result.textId}] ${result.key} ${result.scope} at ${result.place}: text ${JSON.stringify(result.text)}: ${result.afterKey.modelError?.slice(0, 300)}`);
  const dropping = results.filter((result) => result.drops !== undefined);
  say(`Enter cases where the key drops a mark: ${dropping.length}`);
  say(`of them confirmed by the model as the fewest: ${dropping.filter((result) => result.drops?.verdict === "confirmed").length}`);
  const unneeded = results.filter((result) => result.afterKey.class === UNNEEDED_DROP);
  say(`${UNNEEDED_DROP} (fails the gate): ${unneeded.length} cases, where the key's result drops more marks than the independent model's split must, or a mark that split keeps (marks by kind, left and right of the cut):`);
  for (const result of unneeded.slice(0, args.list))
    say(`  [${result.textId}] ${result.key} ${result.scope} at ${result.place}: text ${JSON.stringify(result.text)}, textarea ${JSON.stringify(result.afterKey.textarea.text)}: key drops ${JSON.stringify(result.drops?.keyDrops)}, model drops ${JSON.stringify(result.drops?.modelDrops)}; otherwise ${result.afterKey.classOtherwise}`);
  const respelling = results.filter((result) => result.respellings !== undefined);
  say(`Enter cases where the key respells a mark or writes an escape inside the words: ${respelling.length}`);
  say(`of them with each respelling and escape needed: ${respelling.filter((result) => result.respellings?.verdict === "needed").length}`);
  const unneededRespellings = results.filter((result) => result.afterKey.class === UNNEEDED_RESPELLING);
  say(`${UNNEEDED_RESPELLING} (fails the gate): ${unneededRespellings.length} cases, where the key's result writes a respelling or an escape that GFM reads alike without (each change at its offset in the textarea's text):`);
  for (const result of unneededRespellings.slice(0, args.list))
    say(`  [${result.textId}] ${result.key} ${result.scope} at ${result.place}: text ${JSON.stringify(result.text)}, textarea ${JSON.stringify(result.afterKey.textarea.text)}: ${result.respellings?.changes.map(({ at, kind, needed }) => `${kind} at ${at} ${needed ? "needed" : "unneeded"}`).join(", ")}; otherwise ${result.afterKey.classOtherwise}`);
  say();
  // The typing: which listener of the checkout's the textarea ran, then the classes of the typed
  // comparisons per word shape and path, per word shape, and per path, counted in one pass.
  const rulePlaces = results.filter((result) => result.typed.some((comparison) => comparison.typing?.words !== "Zed")).length;
  say(
    `typing: the textarea ran the checkout's ${texts[0]?.typingListener ?? "(no text recorded)"} listener; ${WORD_SHAPES.length} word shapes (${WORD_SHAPES.map((words) => JSON.stringify(words)).join(", ")}) where the typing rule rewrites words, the outer item of a line of two markers (${rulePlaces} typed cases), and \`Zed\` alone at every other caret (${results.filter((result) => result.typed.length > 0).length - rulePlaces} typed cases), each along ${TYPING_PATHS.length} paths (${TYPING_PATHS.join(", ")}) at the caret each Enter and each caret Tab or Shift+Tab left`
  );
  const tallies = new Map<string, number[]>();
  const bump = (label: string, verdict: Class) => {
    const counts = tallies.get(label) ?? CLASSES.map(() => 0);
    counts[CLASSES.indexOf(verdict)]++;
    tallies.set(label, counts);
  };
  const wordsLabel = (words: string) => JSON.stringify(words).padEnd(14);
  for (const { comparison } of afterTyping) {
    if (comparison.typing === undefined) continue;
    const { words, path, target } = comparison.typing;
    if (target === "new-item") {
      bump(`new item ${path}`, comparison.class);
      continue;
    }
    bump(`${wordsLabel(words)}${path}`, comparison.class);
    bump(`${wordsLabel(words)}(every path)`, comparison.class);
    bump(`${"(every word shape)".padEnd(12)} ${path}`, comparison.class);
  }
  const tallyRow = (label: string) => {
    const counts = tallies.get(label) ?? CLASSES.map(() => 0);
    say(`${label.padEnd(32)}${countColumns(counts)}${column(counts.reduce((sum, count) => sum + count, 0))}`);
  };
  say(`typed comparisons per word shape and path, by class:`);
  say(`${`${"words".padEnd(14)}path`.padEnd(32)}${classColumns}${column("total")}`);
  for (const words of WORD_SHAPES) for (const path of TYPING_PATHS) tallyRow(`${wordsLabel(words)}${path}`);
  say(`per word shape, every path:`);
  for (const words of WORD_SHAPES) tallyRow(`${wordsLabel(words)}(every path)`);
  say(`per path, every word shape:`);
  for (const path of TYPING_PATHS) tallyRow(`${"(every word shape)".padEnd(12)} ${path}`);
  say(`new-item target, Zed along every path:`);
  for (const path of TYPING_PATHS) tallyRow(`new item ${path}`);
  // Per path, how often its text or Markdown is another than one insertText's of the same words.
  const other = new Map<TypingPath, { textarea: number; editor: number }>();
  for (const result of results) {
    for (const comparison of result.typed) {
      const { typing } = comparison;
      if (typing === undefined) continue;
      const one = result.typed.find((each) => each.typing?.words === typing.words && each.typing.target === typing.target && each.typing.path === "insert-text");
      const counts = other.get(typing.path) ?? { editor: 0, textarea: 0 };
      counts.textarea += Number(comparison.textarea.text !== one?.textarea.text);
      counts.editor += Number(comparison.editor.markdown !== one?.editor.markdown);
      other.set(typing.path, counts);
    }
  }
  for (const path of TYPING_PATHS) {
    const counts = other.get(path) ?? { editor: 0, textarea: 0 };
    say(
      `  ${path.padEnd(12)} another text than one insertText of the same words in ${counts.textarea} typed comparisons; in the editor, another Markdown in ${counts.editor}`
    );
  }
  say(
    `  path-differs: ${afterTyping.filter((view) => view.comparison.class === "path-differs").length} typed comparisons, whose textarea text differs from another path's while the editor results read alike`
  );
  say();

  const kinds = ["bullet", "numbered", "task", "mixed"];
  const perShape: readonly (readonly [string, Class, readonly View[]])[] = [
    ["differs per shape, right after the key:", "differs", afterKey],
    ["differs per shape, after typing:", "differs", afterTyping],
    ["path-differs per shape, after typing:", "path-differs", afterTyping],
  ];
  for (const [title, verdict, views] of perShape) {
    say(title);
    say(`${"shape".padEnd(24)}${kinds.map((kind) => column(kind)).join("")}${column("total")}`);
    for (const shape of shapeOrder) {
      const byKind = kinds.map(
        (kind) =>
          views.filter((view) => view.comparison.class === verdict && view.result.shape === shape && view.result.kind === kind).length
      );
      say(`${shape.padEnd(24)}${byKind.map((count) => column(count)).join("")}${column(byKind.reduce((a, b) => a + b, 0))}`);
    }
    say();
  }

  // Distinct cases: one text, key and scope, and after typing one word shape, with the same two
  // results, whichever places and paths gave them, grouped by shape.
  type Entry = { readonly first: View; readonly places: Set<string>; readonly paths: Set<TypingPath> };
  const distinct = (views: readonly View[], verdict: Class) => {
    const groups = new Map<string, Map<string, Entry>>();
    for (const view of views) {
      const { result, comparison } = view;
      if (comparison.class !== verdict) continue;
      const shape = groups.get(result.shape) ?? new Map<string, Entry>();
      groups.set(result.shape, shape);
      const key = JSON.stringify([
        result.textId,
        result.key,
        result.scope,
        comparison.typing?.words ?? null,
        comparison.typing?.target ?? null,
        comparison.textarea.text,
        comparison.editor.markdown ?? comparison.editor.error,
      ]);
      const entry = shape.get(key) ?? { first: view, paths: new Set(), places: new Set() };
      entry.places.add(result.place);
      if (comparison.typing !== undefined) entry.paths.add(comparison.typing.path);
      shape.set(key, entry);
    }
    return shapeOrder.flatMap((shape) => {
      const entries = groups.get(shape);
      return entries === undefined ? [] : [[shape, [...entries.values()]] as const];
    });
  };
  // The console names a distinct case's first few places; differs.txt names them all.
  const describe = (entry: Entry, shownPlaces?: number) => {
    const { result, comparison } = entry.first;
    const { typing } = comparison;
    const places = [...entry.places];
    const shownCount = shownPlaces ?? places.length;
    const shown = (markdown: string | undefined, error: string | undefined) =>
      markdown === undefined ? `error ${error}` : JSON.stringify(markdown);
    const { afterKey: atKey } = result;
    return [
      `[${result.textId}] ${result.key} ${result.scope}${typing === undefined ? "" : `, typed ${JSON.stringify(typing.words)}${typing.target === "new-item" ? " at the new item above" : ""} by ${[...entry.paths].join(", ")},`} at ${places[0]}${places.length > 1 ? ` (also ${places.slice(1, shownCount).join(", ")}${places.length > shownCount ? `, and ${places.length - shownCount} more` : ""})` : ""}${result.r7Edge ? " [r7-edge]" : ""}`,
      `  text            ${JSON.stringify(result.text)}`,
      // After typing, the two boxes right after the key too.
      ...(typing === undefined
        ? []
        : [
            `  textarea key    ${JSON.stringify(atKey.textarea.text)}`,
            `  editor key      ${shown(atKey.editor.markdown, atKey.editor.error)}`,
          ]),
      `  textarea        ${JSON.stringify(comparison.textarea.text)}  took the key: ${result.textarea.taken}${result.textarea.noChange ? " (no change)" : ""}`,
      `  editor          ${shown(comparison.editor.markdown, comparison.editor.error)}  took the key: ${result.editor.taken}`,
      // Where the paths disagree, each path's text and Markdown for these words.
      ...(comparison.class === "path-differs" && typing !== undefined
        ? result.typed
            .filter((each) => each.typing?.words === typing.words && each.typing.target === typing.target)
            .map(
              (each) =>
                `  path ${String(each.typing?.path).padEnd(12)}textarea ${JSON.stringify(each.textarea.text)}  editor ${shown(each.editor.markdown, each.editor.error)}`
            )
        : []),
      `  textarea items  ${JSON.stringify(comparison.textarea.items)}`,
      `  editor items    ${JSON.stringify(comparison.editor.items)}`,
      ...((comparison.textarea.blocks?.length ?? 0) > 0 || (comparison.editor.blocks?.length ?? 0) > 0
        ? [
            `  textarea blocks ${JSON.stringify(comparison.textarea.blocks)}`,
            `  editor blocks   ${JSON.stringify(comparison.editor.blocks)}`,
          ]
        : []),
      `  as parsed       ${comparison.classAsParsed}${typing === undefined ? "" : `; right after the key: ${atKey.class}`}`,
      ...(comparison.box?.errors ?? []).map((error) => `  box error       ${error}`),
      ...(comparison.box?.breaches ?? []).map((breach) => `  native edit     ${breach}`),
    ];
  };
  const listedHere = (entry: Entry) =>
    args.match === undefined ||
    args.match.test(`${entry.first.result.textId} ${entry.first.result.key} ${entry.first.result.scope}`);
  const file: string[] = [];
  for (const [stage, views] of [["", afterKey], [" after typing", afterTyping]] as const) {
    let listed = 0;
    for (const verdict of CLASSES.filter((name) => name !== "same")) {
      const grouped = distinct(views, verdict);
      const count = grouped.reduce((sum, [, entries]) => sum + entries.length, 0);
      const named = NAMED.find((difference) => difference.id === verdict);
      file.push(`# ${verdict}${stage}: ${count} distinct${named === undefined ? "" : `; named: ${named.reason}`}`, "");
      // The console lists the classes that fail the gate.
      const fails = FAILING.includes(verdict);
      if (fails) {
        const matching = grouped.reduce((sum, [, entries]) => sum + entries.filter(listedHere).length, 0);
        const room = Math.max(0, args.list - listed);
        say(
          `DISTINCT ${verdict.toUpperCase()}${stage.toUpperCase()}: ${count}${args.match === undefined ? "" : `, ${matching} of them matching ${args.match}`}${matching > room ? `, ${room} listed here (all in differs.txt)` : ""}`
        );
      }
      for (const [shape, entries] of grouped) {
        file.push(`## ${shape}: ${entries.length}`, "");
        const shown = fails ? entries.filter(listedHere) : [];
        if (shown.length > 0 && listed < args.list) say(`## ${shape}: ${shown.length} distinct`);
        for (const entry of entries) file.push(...describe(entry), "");
        for (const entry of shown) {
          if (listed >= args.list) break;
          report.push(...describe(entry, 6));
          listed++;
        }
      }
    }
    say();
  }

  // The gate: a case fails it when any of its comparisons (right after the key, or after any word
  // shape along any path) is of a failing class, and so does each case of a text whose starting
  // items differ, which is not compared, and each case whose textarea press passed a bound.
  const failed = results.filter((result) =>
    [result.afterKey, ...result.typed].some((comparison) => FAILING.includes(comparison.class))
  ).length;
  const uncompared = skipped.reduce((sum, text) => sum + text.cases, 0);
  if (uncompared > 0)
    say(`the gate counts the ${uncompared} cases of the ${skipped.length} baseline-differs texts as unnamed differing cases`);
  if (hangs.length > 0) {
    say(`the gate counts the ${hangs.length} cases whose textarea press passed a bound (${boundRule(PRESS_MEBIBYTES)}) as unnamed differing cases:`);
    for (const hang of hangs) {
      const { class: passed, id, key, place, press, scope, text, textId } = hang;
      const where = press.stage === "key"
        ? `the key ${press.to === undefined ? `at ${press.from}` : `over ${press.from}..${press.to}`} of ${JSON.stringify(text)}`
        : `${JSON.stringify(press.words)} typed (${press.target}) at ${press.caret} of ${JSON.stringify(press.text)}`;
      say(`  ${passed}: case ${id} ${textId} ${key} ${scope} ${place}, ${where}; ${boundsInWords(hang)}`);
    }
  }
  const unnamed = failed + uncompared + hangs.length;
  // A key press over `READS_PER_PRESS` whole-text reads fails the gate apart from the unnamed
  // differing cases, so a control's failing gate still needs a differing case of its own.
  const keyReads = readTally(cases.map((each) => each.textarea.reads));
  const overRead = cases.filter((each) => each.textarea.reads > READS_PER_PRESS);
  say(`READS: whole-text GFM reads of a case's key press at most ${keyReads.max} ${JSON.stringify(keyReads.distribution)}; ${overRead.length} over ${READS_PER_PRESS}`);
  for (const { id, key, place, scope, text, textId, textarea } of overRead) {
    const [from, to] = textarea.range;
    say(`  too-many-reads: case ${id} ${textId} ${key} ${scope} ${place}, the key ${from === to ? `at ${from}` : `over ${from}..${to}`} of ${JSON.stringify(text)}; ${textarea.reads} reads`);
  }
  const overReadWords = overRead.length > 0 ? [`${overRead.length} key presses over ${READS_PER_PRESS} whole-text reads`] : [];
  // And it passes only on the whole generated set, each case once (`coverage`).
  const covered = coverage(readers, texts, cases, hangs);
  say(covered.line);
  const modelled = results.filter((result) => result.noOp !== undefined);
  say(
    `NO-OP: ${modelled.length} cases where the model says the key changes nothing (${byKind(modelled)}; read-back: ${byReason(modelled)}); ${held.length} ${HELD_NO_OP}, ${heldEditorMoved.length} ${HELD_EDITOR_MOVED}, ${heldUnwitnessed.length} ${HELD_UNWITNESSED}, ${broken.length} ${NO_OP_CHANGED}; ${unjustified.length} box refusals where the model says act, ${unjustifiedPassing.length} of them not failing`
  );
  let gate: string;
  let status: number;
  if (covered.errors.length > 0 || (!args.partial && covered.missing.length > 0)) {
    gate = `GATE: FAIL (${[`${unnamed} unnamed differing cases`, ...overReadWords, `coverage: ${[...covered.errors, ...(args.partial ? [] : covered.missing)].join("; ")}`].join("; ")})`;
    status = 1;
  } else if (args.partial) {
    gate = `GATE: PARTIAL (${[covered.missing.join("; ") || "no case missing, but --partial never passes", ...overReadWords, `${unnamed} unnamed differing cases among those compared`].join("; ")})`;
    status = unnamed > 0 || overRead.length > 0 ? 1 : 3;
  } else if (unnamed > 0 || overRead.length > 0) {
    gate = `GATE: FAIL (${[`${unnamed} unnamed differing cases`, ...overReadWords].join("; ")})`;
    status = 1;
  } else {
    gate = "GATE: PASS";
    status = 0;
  }
  say(gate);
  writeFileSync(join(dir, "differs.txt"), `${file.join("\n")}\n`);
  writeFileSync(join(dir, "summary.txt"), `${report.join("\n")}\n`);
  console.log(report.join("\n"));
  console.log(`\nwrote ${dir}/results.jsonl, summary.txt, differs.txt`);
  if (status !== 0) process.exit(status);
}

/** The key families every text's cases hold: a caret Enter, Tab and Shift+Tab; and, where the
 *  text has two items or more, Tab and Shift+Tab over a selection. */
const FAMILIES = ["Enter caret", "Tab caret", "Shift-Tab caret"];
const SELECTION_FAMILIES = ["Tab selection", "Shift-Tab selection"];

/** Whether the shards' records (`texts`, `cases`, and `hangs`, the cases whose press passed a
 *  bound) hold the generated set, read with this checkout's parser, once: every text's record,
 *  each once, and every case of each text whose starting items matched, each once, with no case
 *  or text the set does not hold, and each text holding every key family (`FAMILIES`, and
 *  `SELECTION_FAMILIES` where two of its items have places); and each case typed after (Enter, a
 *  caret Tab or Shift+Tab whose key changed both the
 *  textarea's text and the editor's document, `typedStage`, read again from the record's texts and
 *  document indices) holding its caret's word shapes (`shapesAt`, read from GFM's tree of the
 *  text after the key: every shape at a line of two markers, `Zed` alone elsewhere), each along every path
 *  once, in the textarea and in each editor, and no other case holding any
 *  (`holdsShapesAndPaths`). `errors` are records no run of the set could write (duplicates,
 *  strangers, a text whose case count or families differ from the set's, a typed case with other
 *  shapes or paths, typing after a key that changed nothing); `missing` is what a run of part of
 *  the set leaves out. */
function coverage(
  readers: Readers,
  texts: readonly { readonly textId: string; readonly cases: number; readonly current: Baseline }[],
  cases: readonly Pick<CaseRecord, "id" | "textId" | "textarea" | "editor" | "editorAsParsed">[],
  hangs: readonly Pick<HangRecord, "id" | "textId">[]
): { readonly errors: string[]; readonly missing: string[]; readonly line: string } {
  const set = planSet((text) => itemPlaces(text, readers.parse(text), readers.isReference));
  const total = set.total;
  const plans = set.plans.map(({ cases, items, spec }) => ({ items, spec, specs: cases }));
  // Plan item 37's closed piece-family gate: a generator that drops a cell fails the gate.
  const errors: string[] = pieceFamilyErrors(set.plans);
  const owner = new Map<number, string>();
  for (const { spec, specs, items } of plans) {
    for (const each of specs) owner.set(each.id, spec.id);
    const families = new Set(specs.map((each) => `${each.key} ${each.scope}`));
    const placed = items.filter((item) => item.places.size > 0).length;
    const wanted = [...FAMILIES, ...(placed > 1 ? SELECTION_FAMILIES : [])];
    const lacking = wanted.filter((family) => !families.has(family));
    if (lacking.length > 0) errors.push(`${spec.id} has no ${lacking.join(", ")} case`);
  }
  const recorded = new Map<string, number>();
  for (const text of texts) recorded.set(text.textId, (recorded.get(text.textId) ?? 0) + 1);
  const byId = new Map(plans.map((plan) => [plan.spec.id, plan]));
  for (const [textId, count] of recorded) {
    const plan = byId.get(textId);
    if (plan === undefined) errors.push(`text ${textId} is not in the set`);
    else if (count > 1) errors.push(`text ${textId} recorded ${count} times`);
  }
  for (const text of texts) {
    const plan = byId.get(text.textId);
    if (plan !== undefined && plan.specs.length !== text.cases)
      errors.push(`text ${text.textId} recorded with ${text.cases} cases, the set has ${plan.specs.length}`);
  }
  const seen = new Map<number, number>();
  for (const each of [...cases, ...hangs]) seen.set(each.id, (seen.get(each.id) ?? 0) + 1);
  const duplicates = [...seen].filter(([, count]) => count > 1).length;
  if (duplicates > 0) errors.push(`${duplicates} cases recorded more than once`);
  const strangers = [...cases, ...hangs].filter((each) => owner.get(each.id) !== each.textId).length;
  if (strangers > 0) errors.push(`${strangers} case records name no case of the set`);
  if (cases.length === 0) errors.push("no case compared");
  const specById = new Map(plans.flatMap((plan) => plan.specs.map((each) => [each.id, each] as const)));
  let typedComparisons = 0;
  let rulePlaces = 0;
  let otherPlaces = 0;
  let untyped = 0;
  let newItemCases = 0;
  let newItemComparisons = 0;
  const badNewItem = cases.filter((each) => {
    const spec = specById.get(each.id);
    const plan = spec === undefined ? undefined : byId.get(spec.textId);
    if (spec === undefined || plan === undefined) return false;
    const sides = [each.textarea.newItem, each.editor.newItem, ...(each.editorAsParsed === undefined ? [] : [each.editorAsParsed.newItem])];
    const eligible =
      newItemAbove(plan.spec.text, plan.items, spec, each.textarea, readers.parse) !== undefined &&
      typedStage(plan.spec.text, each.textarea.text, each.editor);
    if (!eligible) return sides.some((side) => side !== undefined);
    if (!sides.every((side) => side !== undefined && holdsShapesAndPaths(side.typed, ["Zed"]))) return true;
    newItemCases++;
    newItemComparisons += TYPING_PATHS.length;
    return false;
  }).length;
  if (badNewItem > 0)
    errors.push(`${badNewItem} Enter cases on a kept-box line lack the new-item stage in a box, or other cases hold one`);
  const badTyping = cases.filter((each) => {
    const spec = specById.get(each.id);
    // A stranger is counted above.
    if (spec === undefined) return false;
    const { caretAfterKey } = each.textarea;
    const sides = [each.textarea.typed, each.editor.typed, ...(each.editorAsParsed === undefined ? [] : [each.editorAsParsed.typed])];
    if (spec.key !== "Enter" && spec.to !== undefined)
      return caretAfterKey !== undefined || sides.some((side) => side !== undefined);
    if (caretAfterKey === undefined) return true;
    const text = byId.get(spec.textId)?.spec.text;
    if (text === undefined || !typedStage(text, each.textarea.text, each.editor)) {
      untyped++;
      return sides.some((side) => side !== undefined);
    }
    const shapes = shapesAt(each.textarea.text, caretAfterKey, readers.parse);
    if (!sides.every((side) => side !== undefined && holdsShapesAndPaths(side, shapes))) return true;
    typedComparisons += shapes.length * TYPING_PATHS.length;
    if (shapes.length > 1) rulePlaces++;
    else otherPlaces++;
    return false;
  }).length;
  if (badTyping > 0)
    errors.push(`${badTyping} cases lack a typed caret, hold other word shapes or paths than their caret's, or hold typing where none belongs`);
  // A text whose starting items differ is pressed nowhere, and the gate counts its cases apart.
  const pressable = plans.filter((plan) => texts.some((text) => text.textId === plan.spec.id && text.current.baseline === "ok"));
  const missingTexts = plans.filter((plan) => !recorded.has(plan.spec.id)).length;
  const missingCases = pressable.reduce((sum, plan) => sum + plan.specs.filter((each) => !seen.has(each.id)).length, 0);
  const missing = [
    ...(missingTexts > 0 ? [`${missingTexts} of the set's ${plans.length} texts not recorded`] : []),
    ...(missingCases > 0 ? [`${missingCases} cases of recorded texts not pressed`] : []),
  ];
  const line = `COVERAGE: ${seen.size} of the set's ${total} cases, ${recorded.size} of its ${plans.length} texts${
    errors.length + missing.length === 0 ? ", each once" : `; ${[...errors, ...missing].join("; ")}`
  }; ${typedComparisons} typed comparisons: the ${WORD_SHAPES.length} word shapes where the typing rule rewrites words, the outer item of a line of two markers (${rulePlaces} typed cases), \`Zed\` alone at every other caret (${otherPlaces} typed cases), each along each of the ${TYPING_PATHS.length} paths${badTyping === 0 ? ", each once" : ""}; new-item stage: ${newItemCases} Enter cases on a kept-box line, ${newItemComparisons} comparisons, \`Zed\` at the end of the new item above along each of the ${TYPING_PATHS.length} paths${badNewItem === 0 ? ", each once" : ""}; ${untyped} Enter and caret Tab or Shift+Tab cases not typed after, their key having changed the textarea's text or the editor's document not at all`;
  return { errors, line, missing };
}

if (process.argv[2] === PRESS_CHILD) {
  countWholeReads();
  const child: Parameters<typeof textareaPress>[0] = JSON.parse(process.argv[3]);
  await servePresses(await textareaPress(child), (await loadReaders(child.root)).parse);
} else {
  const args = parseArgs(process.argv.slice(2));
  if (args.command === "collect") await collect(args);
  else await compare(args);
}
