/**
 * The grid of textblocks that open with inline HTML, as Go's test of the rule writes it
 * (`TestEachWriterKeepsABlockThatOpensWithHTML` in packages/envoy/internal/dispatch/pmdoc, into
 * testdata/html-first-line-grid.json), and the browser editor's writers' writing of each of its
 * probes and rows (testdata/html-first-line-grid-browser.json), which
 * tests/html-first-line.test.ts writes in its update mode. A Bun test, a browser row and a
 * comparison of two checkouts read both through this module, which builds each tree from the Go
 * golden by its rule (`firstLineTree`): the container's tree with the text PHX replaced by the
 * row's first node and its follower's nodes, the follower's tail at the document's end, and the
 * text nodes that stand side by side under the same marks joined, as both readers join them.
 *
 * A row is in R1 for a writer where that writer's line opens a block of HTML in either reader with
 * no task item's box before the node; the Go golden holds that verdict for Go's line (`r1`) and,
 * once its test has read the browser golden (`editorVerdicts`), for the browser writers' line
 * (`editorR1`), with Go's reader's verdict on that line alone (`goOpens`). Only a writer's
 * writing of a row in R1 has a tree it must read back as (`wantTree`): the row's tree, the
 * follower as that writer's writing of it reads back (`read` for Go's writer, `editorRead` for the
 * browser editor's, which differ where a soft break or a line feed in text follows the node), and
 * the node as text of its characters where the value's class is one of the three accepted ones.
 */

import { createHash } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import type { DocumentJSON } from "../src/document-json";

/** pmdoc's test data, where both goldens and the lists they rest on stand. */
export const PMDOC_TESTDATA = new URL(
  "../../envoy/internal/dispatch/pmdoc/testdata/",
  import.meta.url
);

/** The Go golden, which Go's test writes. */
const GRID_PATH = new URL("html-first-line-grid.json", PMDOC_TESTDATA);

/** The browser golden, which tests/html-first-line.test.ts writes in its update mode. */
export const BROWSER_GRID_PATH = new URL("html-first-line-grid-browser.json", PMDOC_TESTDATA);

/** The shared list of spans both writers' mark-span rule is held to. */
export const MARK_SPANS_PATH = new URL("html-mark-spans.json", PMDOC_TESTDATA);

/** The shapes outside R1 (`comparisonFixtures`), which keep main's bytes. */
export const CONTROLS_PATH = new URL("html-first-line.json", PMDOC_TESTDATA);

/** Main's browser writings of the controls, recorded at the base before the change. */
export const CONTROLS_MAIN_BROWSER_PATH = new URL(
  "html-first-line-controls-main-browser.json",
  PMDOC_TESTDATA
);

/** The fixture table and the span escape table, which a comparison of writers reads first. */
const FIXTURES_PATH = new URL("fixtures.json", PMDOC_TESTDATA);
const SPAN_ESCAPE_PATH = new URL("span-escape.json", PMDOC_TESTDATA);

/** The files a comparison of writers (`gen/compare-writers.ts`) writes whole and block by block,
 *  in its order, before the grid's inputs. */
export const COMPARISON_FIXTURE_PATHS: readonly URL[] = [
  FIXTURES_PATH,
  SPAN_ESCAPE_PATH,
  CONTROLS_PATH,
];

/** The text that stands alone at the start of each container's textblock. */
const PLACEHOLDER = "PHX";

/** A verdict per follower: absent where no follower's is true, true where every one's is, else
 *  one per follower. */
export type Verdicts = true | readonly boolean[] | null | undefined;

export interface GridContainer {
  readonly name: string;
  readonly tree: DocumentJSON;
  readonly taskBox?: boolean;
  readonly base?: number;
  readonly block?: number;
  readonly depth?: number;
}

export interface GridFollower {
  readonly name: string;
  readonly after: readonly DocumentJSON[];
  readonly read: readonly DocumentJSON[];
  readonly editorRead: readonly DocumentJSON[];
  readonly tail?: readonly DocumentJSON[];
  readonly breaks?: boolean;
}

export interface GridValue {
  readonly html: string;
  readonly class?: "composite" | "unclosed" | "markSpan";
  readonly every?: boolean;
}

export interface GridProbe {
  readonly container: number;
  readonly followers?: readonly number[];
  readonly markdown: readonly string[];
}

export interface GridRow {
  readonly value: number;
  readonly container: number;
  readonly followers?: readonly number[];
  readonly markdown: readonly string[];
  readonly again?: readonly string[];
  readonly r1?: Verdicts;
  readonly editorR1?: Verdicts;
  readonly goOpens?: Verdicts;
}

/** testdata/html-first-line-grid.json, whose head comment (`htmlFirstLineGolden` in pmdoc's
 *  html_first_line_grid_test.go) says what each field holds. */
export interface GoGrid {
  readonly accepted: string;
  readonly inputs: string;
  readonly editorVerdicts: boolean;
  readonly html: DocumentJSON;
  readonly probe: DocumentJSON;
  readonly containers: readonly GridContainer[];
  readonly followers: readonly GridFollower[];
  readonly blocks: readonly string[];
  readonly values: readonly GridValue[];
  readonly enter: {
    readonly corpus: string;
    readonly caret: string;
    readonly tree: DocumentJSON;
    readonly probe: string;
    readonly markdown: string;
    readonly r1: boolean;
  };
  readonly probes: readonly GridProbe[];
  readonly rows: readonly GridRow[];
}

/** The fields of a Go golden the tree builders below read, which the first-line population's Go
 *  golden (testdata/html-first-line-population.json) holds too. */
export type GridShape = Pick<GoGrid, "html" | "probe" | "containers" | "followers" | "values">;

/** A node of the engine's syntax tree (mdast), as far as `htmlBlockStartLines` reads one. */
export interface HTMLSyntaxNode {
  readonly type: string;
  readonly children?: readonly HTMLSyntaxNode[];
  readonly position?: { readonly start: { readonly line: number } };
}

/** The syntax nodes whose children are blocks: an html node among them is a block of HTML, where
 *  one among a paragraph's, a heading's or a cell's children is inline. */
const HTML_BLOCK_PARENTS: Record<string, true> = {
  root: true,
  blockquote: true,
  listItem: true,
  footnoteDefinition: true,
  containerDirective: true,
};

/** The number, from 1, of each line a block of HTML starts on in `root`, the engine's syntax tree
 *  of a Markdown (its parse list's `parse`, before any transform runs), in document order: the
 *  engine's own reading of which lines open a block of HTML, as gen/compare-writers.ts reads it,
 *  and no writer's rule. */
export function htmlBlockStartLines(root: HTMLSyntaxNode): number[] {
  const lines: number[] = [];
  const visit = (node: HTMLSyntaxNode): void => {
    for (const child of node.children ?? []) {
      if (child.type === "html" && HTML_BLOCK_PARENTS[node.type] === true && child.position) {
        lines.push(child.position.start.line);
      }
      visit(child);
    }
  };
  visit(root);
  return lines;
}

/** Each browser writer's writing of a probe or a row, one per follower of it: `live` the live
 *  editor's (`setDocumentJSON`, then `getMarkdown`), `headless` the headless engine's
 *  (`serializeMarkdown`); `liveAgain` and `headlessAgain` each writer's writing of the engine's
 *  reading of its first writing, "" where that is the first, the list left out where every one is.
 *  A row's `engine` holds the engine's reading of each writing outside R1, of the Go golden's
 *  (`go`) and of each browser writer's, as `readingRecord` records it, and "" for a writing in R1,
 *  which is held to its tree instead; it is left out where every one is "". It records the head's
 *  reading and decides nothing about main's. */
export interface BrowserWritings {
  readonly live: readonly string[];
  readonly headless: readonly string[];
  readonly liveAgain?: readonly string[];
  readonly headlessAgain?: readonly string[];
  readonly engine?: {
    readonly go: readonly string[];
    readonly live: readonly string[];
    readonly headless: readonly string[];
  };
}

/** testdata/html-first-line-grid-browser.json: the Go golden's `inputs` it was written from, and
 *  the browser writers' writing of each probe and row of that golden, in its order, and of the tree
 *  after Enter and its probe. `enter.second` is the tree the live editor holds after a second
 *  Enter (block ids left out), with each writer's writing of it, for Go's reader. */
export interface BrowserGrid {
  readonly inputs: string;
  readonly probes: readonly BrowserWritings[];
  readonly rows: readonly BrowserWritings[];
  readonly enter: {
    readonly live: string;
    readonly headless: string;
    readonly liveAgain?: string;
    readonly headlessAgain?: string;
    readonly probeLive: string;
    readonly probeHeadless: string;
    readonly second?: {
      readonly tree: DocumentJSON;
      readonly live: string;
      readonly headless: string;
    };
  };
}

export function readGoGrid(): GoGrid {
  return JSON.parse(readFileSync(GRID_PATH, "utf8"));
}

/** The browser golden, or undefined where it does not exist yet. */
export function readBrowserGrid(): BrowserGrid | undefined {
  return existsSync(BROWSER_GRID_PATH)
    ? JSON.parse(readFileSync(BROWSER_GRID_PATH, "utf8"))
    : undefined;
}

/** The browser golden, refused by name where it does not exist: a writer held to it has nothing
 *  to be held to without it. */
export function requireBrowserGrid(): BrowserGrid {
  const browser = readBrowserGrid();
  if (browser === undefined) {
    throw new Error(
      `${fileURLToPath(BROWSER_GRID_PATH)} does not exist: write it with HTML_FIRST_LINE_UPDATE=1 bun test tests/html-first-line.test.ts in packages/proof-editor`
    );
  }
  return browser;
}

/** Each follower `entry`, a probe or a row, stands before: every follower, in order, where it names
 *  none. */
export function followersOf(
  grid: Pick<GoGrid, "followers">,
  entry: { readonly followers?: readonly number[] }
): readonly number[] {
  return entry.followers ?? grid.followers.map((_, index) => index);
}

/** The verdict at `at`, the index of a follower among an entry's followers. */
export function verdictAt(verdicts: Verdicts, at: number): boolean {
  return verdicts === true || (Array.isArray(verdicts) && verdicts[at] === true);
}

/** `nodes` with each run of text nodes under the same marks written as one, as both readers join
 *  them. */
function joinTexts(nodes: readonly DocumentJSON[]): DocumentJSON[] {
  const joined: DocumentJSON[] = [];
  for (const node of nodes) {
    const last = joined[joined.length - 1];
    if (
      node.type === "text" &&
      last?.type === "text" &&
      JSON.stringify(last.marks ?? []) === JSON.stringify(node.marks ?? [])
    ) {
      joined[joined.length - 1] = { ...last, text: `${last.text ?? ""}${node.text ?? ""}` };
    } else {
      joined.push(node);
    }
  }
  return joined;
}

/** `node` with the textblock the text PHX opens holding `nodes` in PHX's place, or undefined
 *  where no textblock under it does. */
function withPlaceholder(
  node: DocumentJSON,
  nodes: readonly DocumentJSON[]
): DocumentJSON | undefined {
  const content = node.content ?? [];
  const [first, ...rest] = content;
  if (first?.type === "text" && first.text === PLACEHOLDER) {
    return { ...node, content: joinTexts([...nodes, ...rest]) };
  }
  for (const [at, child] of content.entries()) {
    const replaced = withPlaceholder(child, nodes);
    if (replaced !== undefined) {
      return { ...node, content: [...content.slice(0, at), replaced, ...content.slice(at + 1)] };
    }
  }
  return undefined;
}

/** Container `container`'s tree with `first` and `after` in the place of the text PHX and `tail`
 *  at the document's end. */
function firstLineTree(
  grid: Pick<GridShape, "containers">,
  container: number,
  first: DocumentJSON,
  after: readonly DocumentJSON[],
  tail: readonly DocumentJSON[] = []
): DocumentJSON {
  const place = grid.containers[container];
  if (place === undefined) throw new Error(`the grid holds no container ${container}`);
  const tree = withPlaceholder(place.tree, [first, ...after]);
  if (tree === undefined) throw new Error(`${place.name}: no textblock opens with ${PLACEHOLDER}`);
  return { ...tree, content: [...(tree.content ?? []), ...tail] };
}

function followerAt(grid: Pick<GridShape, "followers">, follower: number): GridFollower {
  const found = grid.followers[follower];
  if (found === undefined) throw new Error(`the grid holds no follower ${follower}`);
  return found;
}

function valueAt(grid: Pick<GridShape, "values">, value: number): GridValue {
  const found = grid.values[value];
  if (found === undefined) throw new Error(`the grid holds no value ${value}`);
  return found;
}

/** The html node holding `value`. */
function htmlNode(grid: Pick<GridShape, "html">, value: string): DocumentJSON {
  return { ...grid.html, attrs: { ...grid.html.attrs, value } };
}

/** A row's tree before its follower `follower`: the value's html node, then the follower. */
export function rowTree(
  grid: GridShape,
  row: Pick<GridRow, "value" | "container">,
  follower: number
): DocumentJSON {
  const before = followerAt(grid, follower);
  return firstLineTree(
    grid,
    row.container,
    htmlNode(grid, valueAt(grid, row.value).html),
    before.after,
    before.tail
  );
}

/** The probe's tree in container `container` before follower `follower`: the probe's text in the
 *  html node's place. */
export function probeTree(grid: GridShape, container: number, follower: number): DocumentJSON {
  const before = followerAt(grid, follower);
  return firstLineTree(grid, container, grid.probe, before.after, before.tail);
}

/** The tree a writer's writing of `row` before `follower` must read back as where that writer's
 *  line puts the row in R1: Go's writer's where `editor` is false, the browser editor's writers'
 *  where it is true. */
export function wantTree(
  grid: GridShape,
  row: Pick<GridRow, "value" | "container">,
  follower: number,
  editor: boolean
): DocumentJSON {
  const value = valueAt(grid, row.value);
  const before = followerAt(grid, follower);
  const first: DocumentJSON =
    value.class === undefined ? htmlNode(grid, value.html) : { type: "text", text: value.html };
  return firstLineTree(
    grid,
    row.container,
    first,
    editor ? before.editorRead : before.read,
    before.tail
  );
}

/** The tree after Enter with the probe's text in the place of `</kbd>`, the one node of the
 *  paragraph its second item opens with, as Go's test builds it (`htmlFirstLineEnterProbe`). */
export function enterProbe(grid: GoGrid, tree: DocumentJSON): DocumentJSON {
  const [list, ...blocks] = tree.content ?? [];
  const [first, item, ...items] = list?.content ?? [];
  const [paragraph, ...rest] = item?.content ?? [];
  const node = paragraph?.content?.length === 1 ? paragraph.content[0] : undefined;
  if (
    list === undefined ||
    first === undefined ||
    item === undefined ||
    paragraph === undefined ||
    node?.type !== "html" ||
    node.attrs?.value !== "</kbd>"
  ) {
    throw new Error("after Enter, no second item's paragraph is the html node </kbd> alone");
  }
  const probed = { ...item, content: [{ ...paragraph, content: [grid.probe] }, ...rest] };
  return { ...tree, content: [{ ...list, content: [first, probed, ...items] }, ...blocks] };
}

/** One input of both goldens as the live editor writes it: its tree and the bytes the browser
 *  golden pins for it. The engine's reading of those bytes is held to `want` where the browser
 *  writers' line is in R1, which the golden records as an empty engine record, and to the golden's
 *  record of that reading (`record`) outside it. A probe and the tree after Enter's probe are
 *  held to their bytes alone, as tests/html-first-line.test.ts holds them. */
export interface GridInput {
  readonly name: string;
  readonly tree: DocumentJSON;
  readonly live: string;
  readonly want?: DocumentJSON;
  readonly record?: string;
}

/** The live editor's writings of `entry`'s followers in the browser golden, refused where the
 *  golden holds a writing or an engine record for another number of followers. */
function pinnedWritings(
  what: string,
  writings: BrowserWritings | undefined,
  followers: readonly number[]
): BrowserWritings {
  const lengths = [writings?.live.length, writings?.engine?.live.length ?? followers.length];
  if (writings === undefined || lengths.some((length) => length !== followers.length)) {
    throw new Error(
      `${what}: the browser golden holds ${lengths.join(" and ")} writings for ${followers.length} followers`
    );
  }
  return writings;
}

/** Every input of both goldens, in their order: each probe before each of its followers, each row
 *  before each of its followers, the tree after Enter, its probe, and the tree after a second
 *  Enter, which the browser golden alone holds. Throws where the two goldens disagree on their
 *  inputs, rather than leave one out. */
export function gridInputs(grid: GoGrid, browser: BrowserGrid): GridInput[] {
  if (
    browser.inputs !== grid.inputs ||
    browser.probes.length !== grid.probes.length ||
    browser.rows.length !== grid.rows.length
  ) {
    throw new Error("the browser golden was not written from the Go golden's inputs");
  }
  const second = browser.enter.second;
  if (second === undefined)
    throw new Error("the browser golden holds no tree after a second Enter");
  const inputs: GridInput[] = [];
  for (const [index, probe] of grid.probes.entries()) {
    const followers = followersOf(grid, probe);
    const { live } = pinnedWritings(`probe ${index + 1}`, browser.probes[index], followers);
    for (const [at, follower] of followers.entries()) {
      inputs.push({
        name: `probe ${index + 1}, ${rowName(grid, undefined, probe.container, follower)}`,
        tree: probeTree(grid, probe.container, follower),
        live: live[at],
      });
    }
  }
  for (const [index, row] of grid.rows.entries()) {
    const followers = followersOf(grid, row);
    const { live, engine } = pinnedWritings(`row ${index + 1}`, browser.rows[index], followers);
    for (const [at, follower] of followers.entries()) {
      const record = engine?.live[at] ?? "";
      inputs.push({
        name: `row ${index + 1}, ${rowName(grid, row.value, row.container, follower)}`,
        tree: rowTree(grid, row, follower),
        live: live[at],
        ...(record === "" ? { want: wantTree(grid, row, follower, true) } : { record }),
      });
    }
  }
  inputs.push(
    {
      name: "the tree after Enter",
      tree: grid.enter.tree,
      live: browser.enter.live,
      want: grid.enter.tree,
    },
    {
      name: "the tree after Enter's probe",
      tree: enterProbe(grid, grid.enter.tree),
      live: browser.enter.probeLive,
    },
    {
      name: "the tree after a second Enter",
      tree: second.tree,
      live: second.live,
      want: second.tree,
    }
  );
  return inputs;
}

/** A document a comparison of writers writes whole and then block by block. */
export interface ComparisonEntry {
  readonly name: string;
  readonly pm_json: DocumentJSON;
}

/** The entries of a fixture file: a list of them, or an object whose `comparisonFixtures` is
 *  one, as `gen/compare-writers.ts` reads it. */
export function readComparisonFixtures(path: URL): ComparisonEntry[] {
  const file: unknown = JSON.parse(readFileSync(path, "utf8"));
  const entries = Array.isArray(file)
    ? file
    : file !== null && typeof file === "object" && "comparisonFixtures" in file
      ? file.comparisonFixtures
      : undefined;
  if (!Array.isArray(entries)) {
    throw new Error(
      `${fileURLToPath(path)} is neither a list of fixtures nor an object whose comparisonFixtures is one`
    );
  }
  return entries.map(({ name, pm_json }: ComparisonEntry) => ({ name, pm_json }));
}

/** A grid input as a comparison entry, named apart from every fixture file's entries. */
export function gridEntry({ name, tree }: GridInput): ComparisonEntry {
  return { name: `html-first-line-grid: ${name}`, pm_json: tree };
}

/** What `writing`, a writer's writing of a probe, holds after the probe's text on that text's
 *  line, which must hold it once: what that writer writes after the node there. */
export function firstLineRest(grid: Pick<GridShape, "probe">, writing: string): string {
  const probe = grid.probe.text ?? "";
  const at = writing.indexOf(probe);
  if (at < 0 || writing.indexOf(probe, at + 1) >= 0) {
    throw new Error(
      `${JSON.stringify(writing)} does not hold the probe's text ${JSON.stringify(probe)} once`
    );
  }
  return writing.slice(at + probe.length).split(/\r?\n|\r/, 1)[0] ?? "";
}

/** A row's or a probe's name in a failure: its value, or the probe, its follower and its
 *  container. */
export function rowName(
  grid: GridShape,
  value: number | undefined,
  container: number,
  follower: number
): string {
  const what = value === undefined ? "the probe" : JSON.stringify(valueAt(grid, value).html);
  return `${what} ${followerAt(grid, follower).name} ${grid.containers[container]?.name ?? container}`;
}

/** The record of the engine's reading of a writing outside R1 (`BrowserWritings.engine`): the
 *  first 16 hex digits of the SHA-256 of its JSON, block ids left out, or `refused: ` and the
 *  engine's message where it refuses the writing. */
export function readingRecord(reading: string | { readonly refused: string }): string {
  return typeof reading === "string"
    ? createHash("sha256").update(reading).digest("hex").slice(0, 16)
    : `refused: ${reading.refused}`;
}
