/**
 * The inputs of the first-line HTML tests, as pmdoc's Go test writes them
 * (`TestEachWriterKeepsABlockThatOpensWithHTML` in packages/envoy/internal/dispatch/pmdoc, into
 * testdata/html-first-line-grid.json), and the files tests/html-first-line.test.ts writes: the
 * browser golden (testdata/html-first-line-grid-browser.json) and the browser writers' writings at
 * main (testdata/html-first-line-main-browser.json). Each tree is built from the Go golden by its
 * rule (`firstLineTree`): the container's tree with the text PHX replaced by the row's node and
 * its follower's nodes, the follower's tail at the document's end, and the text nodes that stand
 * side by side under the same marks joined, as both readers join them. The head comment of
 * pmdoc's html_first_line_grid_test.go says what each field holds and in which order the files
 * are written.
 */

import { createHash } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import type { DocumentJSON } from "../src/document-json";

/** pmdoc's test data, where the goldens and the lists they rest on stand. */
export const PMDOC_TESTDATA = new URL(
  "../../envoy/internal/dispatch/pmdoc/testdata/",
  import.meta.url
);

const GRID_PATH = new URL("html-first-line-grid.json", PMDOC_TESTDATA);
export const BROWSER_GRID_PATH = new URL("html-first-line-grid-browser.json", PMDOC_TESTDATA);
export const MAIN_BROWSER_PATH = new URL("html-first-line-main-browser.json", PMDOC_TESTDATA);
export const MARK_SPANS_PATH = new URL("html-mark-spans.json", PMDOC_TESTDATA);
const ORIGINALS_PATH = new URL("html-first-line-original-inputs.json", PMDOC_TESTDATA);

/** The original inventory's SHA-256 (`htmlFirstLineOriginalsSHA256` in pmdoc): its rows are read
 *  only as they were recorded. */
const ORIGINALS_SHA256 = "3c7ba1c0113b5fc5fb2b9dcfff0e80bfbed5e87eab17c8d1a5cb8a07576e157a";

/** The commit whose writers wrote the pins. */
export const MAIN_BASE = "49c6a355c8d3758573cd917e23fd7599fdb0198b";

/** The values of the original inputs the guard keeps (`htmlFirstLineGuardedOriginals`). */
export const GUARDED_ORIGINALS: readonly string[] = ["</pre>", "<pre>", "<script>"];

/** The empty link the guard writes before a node. */
export const EMPTY_LINK = "[]()";

const PLACEHOLDER = "PHX";

/** A verdict per follower: absent where no follower's is true, true where every one's is, else
 *  one per follower. */
export type Verdicts = true | readonly boolean[] | undefined;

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
  readonly class?: "composite" | "unclosed" | "markSpan" | "readerDependent";
  readonly every?: boolean;
  readonly goKeeps?: boolean;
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
}

export interface GridControl {
  readonly name: string;
  readonly pm_json: DocumentJSON;
}

/** testdata/html-first-line-grid.json, as far as this package reads it. */
export interface GoGrid {
  readonly inputs: string;
  readonly html: DocumentJSON;
  readonly probe: DocumentJSON;
  readonly containers: readonly GridContainer[];
  readonly followers: readonly GridFollower[];
  readonly values: readonly GridValue[];
  readonly enter: {
    readonly input: string;
    readonly caret: string;
    readonly tree: DocumentJSON;
    readonly probe: string;
    readonly markdown: string;
  };
  readonly controls: readonly GridControl[];
  readonly originals: readonly string[];
  readonly probes: readonly GridProbe[];
  readonly rows: readonly GridRow[];
}

/** A writer's writings of each input at main, by digest for a row (`writingsDigest`). */
export interface WriterPins {
  readonly enter: string;
  readonly controls: readonly string[];
  readonly originals: readonly string[];
  readonly rows: readonly string[];
}

/** testdata/html-first-line-main-browser.json. */
export interface BrowserPins {
  readonly base: string;
  readonly inputs: string;
  readonly live: WriterPins;
  readonly headless: WriterPins;
}

/** A row of the original inventory. */
export interface OriginalRow {
  readonly key: string;
  readonly tree: DocumentJSON;
  readonly browserMarkdown?: string;
  readonly baselineMarkdown?: string;
}

export function readGoGrid(): GoGrid {
  return JSON.parse(readFileSync(GRID_PATH, "utf8"));
}

/** The browser golden as it stands, or undefined where it does not exist yet. */
export function readBrowserGrid(): Record<string, unknown> | undefined {
  return existsSync(BROWSER_GRID_PATH)
    ? JSON.parse(readFileSync(BROWSER_GRID_PATH, "utf8"))
    : undefined;
}

/** The browser pins, or undefined where they do not exist yet. */
export function readBrowserPins(): BrowserPins | undefined {
  return existsSync(MAIN_BROWSER_PATH)
    ? JSON.parse(readFileSync(MAIN_BROWSER_PATH, "utf8"))
    : undefined;
}

/** The original inventory, refused where it is not the recorded file. */
export function readOriginals(): OriginalRow[] {
  const raw = readFileSync(ORIGINALS_PATH);
  const digest = createHash("sha256").update(raw).digest("hex");
  if (digest !== ORIGINALS_SHA256) {
    throw new Error(`the original inventory's SHA-256 is ${digest}, want ${ORIGINALS_SHA256}`);
  }
  return JSON.parse(raw.toString("utf8"));
}

/** The value of the first html node of `tree`, in document order. */
export function firstHtmlValue(tree: DocumentJSON): string | undefined {
  if (tree.type === "html") return typeof tree.attrs?.value === "string" ? tree.attrs.value : "";
  for (const child of tree.content ?? []) {
    const found = firstHtmlValue(child);
    if (found !== undefined) return found;
  }
  return undefined;
}

export function followersOf(
  grid: GoGrid,
  entry: { readonly followers?: readonly number[] }
): readonly number[] {
  return entry.followers ?? grid.followers.map((_, index) => index);
}

/** `verdicts` as the goldens hold them (`hardBreakGridHeld` in pmdoc). */
export function held(verdicts: readonly boolean[]): Verdicts {
  if (!verdicts.includes(true)) return undefined;
  if (!verdicts.includes(false)) return true;
  return verdicts;
}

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

function firstLineTree(
  grid: GoGrid,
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

function followerAt(grid: GoGrid, follower: number): GridFollower {
  const found = grid.followers[follower];
  if (found === undefined) throw new Error(`the grid holds no follower ${follower}`);
  return found;
}

export function valueAt(grid: GoGrid, value: number): GridValue {
  const found = grid.values[value];
  if (found === undefined) throw new Error(`the grid holds no value ${value}`);
  return found;
}

function htmlNode(grid: GoGrid, value: string): DocumentJSON {
  return { ...grid.html, attrs: { ...grid.html.attrs, value } };
}

export function rowTree(grid: GoGrid, row: GridRow, follower: number): DocumentJSON {
  const before = followerAt(grid, follower);
  return firstLineTree(
    grid,
    row.container,
    htmlNode(grid, valueAt(grid, row.value).html),
    before.after,
    before.tail
  );
}

export function probeTree(grid: GoGrid, container: number, follower: number): DocumentJSON {
  const before = followerAt(grid, follower);
  return firstLineTree(grid, container, grid.probe, before.after, before.tail);
}

/** The tree a writer's guarded writing of `row` before `follower` must read back as: Go's
 *  writer's where `editor` is false, the browser editor's writers' where it is true. */
export function wantTree(
  grid: GoGrid,
  row: GridRow,
  follower: number,
  editor: boolean
): DocumentJSON {
  const before = followerAt(grid, follower);
  return firstLineTree(
    grid,
    row.container,
    htmlNode(grid, valueAt(grid, row.value).html),
    editor ? before.editorRead : before.read,
    before.tail
  );
}

/** The tree after Enter with the probe's text in the place of `</kbd>`, the one node of the
 *  paragraph its second item opens with (`htmlFirstLineEnterProbe`). */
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

/** What `writing`, a writer's writing of a probe, holds after the probe's text on that text's
 *  line, which must hold it once (`htmlFirstLineRest`). */
export function firstLineRest(grid: GoGrid, writing: string): string {
  const probe = grid.probe.text ?? "";
  const at = writing.indexOf(probe);
  if (at < 0 || writing.indexOf(probe, at + 1) >= 0) {
    throw new Error(
      `${JSON.stringify(writing)} does not hold the probe's text ${JSON.stringify(probe)} once`
    );
  }
  return writing.slice(at + probe.length).split("\n", 1)[0] ?? "";
}

/** The first line of the node of `value` as `writing` writes it, past a `[]()` before it
 *  (`htmlFirstLineOriginalLine`). */
export function originalLine(writing: string, value: string): string {
  const guard = writing.indexOf(EMPTY_LINK + value);
  const unguarded =
    guard < 0 ? writing : writing.slice(0, guard) + writing.slice(guard + EMPTY_LINK.length);
  const at = unguarded.indexOf(value);
  return at < 0 ? "" : (unguarded.slice(at).split("\n", 1)[0] ?? "");
}

/** `markdown` with `[]()` right before the first occurrence of `value` (`htmlFirstLineGuarded`). */
export function guarded(markdown: string, value: string): string {
  const at = markdown.indexOf(value);
  return at < 0 ? markdown : markdown.slice(0, at) + EMPTY_LINK + markdown.slice(at);
}

export function rowName(
  grid: GoGrid,
  value: number | undefined,
  container: number,
  follower: number
): string {
  const what = value === undefined ? "the probe" : JSON.stringify(valueAt(grid, value).html);
  return `${what} ${followerAt(grid, follower).name} ${grid.containers[container]?.name ?? container}`;
}

/** Writings as a pin names them (`htmlFirstLineDigest`): the first 16 hex digits of the SHA-256
 *  of the writings, each ended by a U+0000. */
export function writingsDigest(writings: readonly string[]): string {
  const hash = createHash("sha256");
  for (const writing of writings) hash.update(writing).update("\u0000");
  return hash.digest("hex").slice(0, 16);
}

/** The record of the engine's reading of a writing: the first 16 hex digits of the SHA-256 of
 *  its JSON, block ids left out, or `refused: ` and the engine's message where it refuses it. */
export function readingRecord(reading: string | { readonly refused: string }): string {
  return typeof reading === "string"
    ? createHash("sha256").update(reading).digest("hex").slice(0, 16)
    : `refused: ${reading.refused}`;
}
