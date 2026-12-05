/**
 * A markdown text as Dispatch reads it in top-level blocks, and the doc-edit ops applied to those
 * blocks (docs/edits.go applyOperation): what the replay stand-in's answered writes hold of a
 * document (replay-writes.ts), the one fence rule every reader of this directory uses
 * (`fenceOpener`, `closesFence`), and the one reader of a typed block's opening line
 * (`typedOpenerOf`, `typedBlocks`).
 */
import { randomUUID } from "node:crypto";
import { askOpenerBlockId } from "@legion/contracts";

type Json = Record<string, unknown>;

/** The fence that opens a fenced code block, as CommonMark reads one: at most 3 spaces of
 *  indentation, then 3 or more backticks or tildes. A line indented 4 spaces or more is indented
 *  code, and opens no fence. */
const OPENING_FENCE = /^ {0,3}(`{3,}|~{3,})/;

/** The run of backticks or tildes that opens a fenced code block on `line` (OPENING_FENCE), or
 *  undefined for a line that opens none. */
export function fenceOpener(line: string): string | undefined {
  return OPENING_FENCE.exec(line)?.[1];
}

/** Whether `line` closes the fenced code block that `opener` opened, as CommonMark reads a closing
 *  fence: at most 3 spaces of indentation, at least as many of the opener's character, and
 *  nothing after them but white space. */
export function closesFence(line: string, opener: string): boolean {
  const fence = OPENING_FENCE.exec(line);
  const run = fence?.[1];
  return (
    fence !== null &&
    run !== undefined &&
    run[0] === opener[0] &&
    run.length >= opener.length &&
    line.slice(fence[0].length).trim() === ""
  );
}

/** A `:::` container's opening line: at most 3 spaces of indentation, 3 colons or more, and its
 *  name, a letter and then letters, digits, `_` and `-`. */
const CONTAINER = /^ {0,3}(:{3,})([A-Za-z][\w-]*)/;

/** The line that closes a `:::` container whose opener has `colons` colons: at most 3 spaces of
 *  indentation, that many colons, and nothing after them but white space. */
function containerCloser(colons: number): RegExp {
  return new RegExp(`^ {0,3}:{${colons}}\\s*$`);
}

/** The index past the last line of the top-level block that starts at line `start`: a fenced code
 *  block through its closing fence, a `:::` container through the closer of its own colon count, a
 *  front matter through its closing `---`, any other block to the next blank line. */
function blockEnd(lines: readonly string[], start: number): number {
  const opener = fenceOpener(lines[start] ?? "");
  if (opener !== undefined) {
    for (let at = start + 1; at < lines.length; at++) {
      if (closesFence(lines[at] ?? "", opener)) return at + 1;
    }
    return lines.length;
  }
  const container = CONTAINER.exec(lines[start] ?? "");
  if (container?.[1] !== undefined) {
    const colons = container[1].length;
    const closer = containerCloser(colons);
    let depth = 1;
    let at = start + 1;
    while (at < lines.length) {
      const inner = lines[at] ?? "";
      if (fenceOpener(inner) !== undefined) {
        at = blockEnd(lines, at);
        continue;
      }
      if (CONTAINER.exec(inner)?.[1]?.length === colons) depth++;
      else if (closer.test(inner) && --depth === 0) return at + 1;
      at++;
    }
    return lines.length;
  }
  let at = start + 1;
  while (at < lines.length && (lines[at] ?? "").trim() !== "") at++;
  return at;
}

/** The index past the front matter `lines` open with, a `---` line through the next one, or 0 for
 *  a text that opens none. */
function frontMatterEnd(lines: readonly string[]): number {
  return lines[0] === "---" ? lines.indexOf("---", 1) + 1 : 0;
}

/** A text's top-level blocks, each its markdown as written. */
export function splitBlocks(markdown: string): string[] {
  const lines = markdown.replaceAll("\r\n", "\n").split("\n");
  const blocks: string[] = [];
  let at = frontMatterEnd(lines);
  if (at > 0) blocks.push(lines.slice(0, at).join("\n"));
  while (at < lines.length) {
    if ((lines[at] ?? "").trim() === "") {
      at++;
      continue;
    }
    const end = blockEnd(lines, at);
    blocks.push(lines.slice(at, end).join("\n"));
    at = end;
  }
  return blocks;
}

/** A typed block's opening line as `typedOpenerOf` reads it: the count of its fence's colons, its
 *  name, its id, and each attribute it writes `name="value"`, by name, the value as written. */
export type TypedOpener = {
  readonly colons: number;
  readonly name: string;
  readonly id: string | undefined;
  readonly attributes: ReadonlyMap<string, string>;
};

/** Each attribute between an opener's braces, as written: white space ends one, and a quoted value
 *  runs to its next quote, so a space inside it ends nothing. */
const OPENER_ATTRIBUTE = /(?:[^\s"]|"[^"]*")+/g;

/**
 * The opener of the block `markdown` starts with, read from its first line: a container
 * (CONTAINER), and the attributes between the `{` right after its name and the `}` that ends the
 * line. The id is the attribute written `#id` or `id="…"`, read by @legion/contracts'
 * askOpenerBlockId wherever it stands, so it reads as Dispatch writes an id
 * (`typedBlockIdAttribute`): `#q:1` names `q:1`, `id="R&amp;D"` names `R&D`, and a spelling
 * Dispatch writes no id in names none. Any other value is kept as written; the first of two of one
 * name is kept. Undefined where the line opens no container.
 */
export function typedOpenerOf(markdown: string): TypedOpener | undefined {
  const line = markdown.split("\n", 1)[0] ?? "";
  const container = CONTAINER.exec(line);
  const colons = container?.[1];
  const name = container?.[2];
  if (container === null || colons === undefined || name === undefined) return undefined;
  const braces = line.slice(container[0].length).trimEnd();
  let id: string | undefined;
  const attributes = new Map<string, string>();
  if (braces.startsWith("{") && braces.endsWith("}")) {
    for (const [written] of braces.slice(1, -1).matchAll(OPENER_ATTRIBUTE)) {
      if (written.startsWith("#") || written.startsWith('id="')) {
        id ??= askOpenerBlockId(`{${written}}`);
        continue;
      }
      const [, key, value] = /^([\w-]+)="(.*)"$/s.exec(written) ?? [];
      if (key !== undefined && value !== undefined && !attributes.has(key)) {
        attributes.set(key, value);
      }
    }
  }
  return { colons: colons.length, name, id, attributes };
}

/**
 * The opener of each `:::` container in `markdown` (typedOpenerOf), in document order: each
 * top-level block as splitBlocks reads it, and inside a container each block between its opener
 * and its closer, at any depth. A fenced code block, the front matter and any other block hold
 * none.
 */
export function typedBlocks(markdown: string): TypedOpener[] {
  const lines = markdown.replaceAll("\r\n", "\n").split("\n");
  const found: TypedOpener[] = [];
  const read = (start: number, end: number): void => {
    let at = start;
    while (at < end) {
      const line = lines[at] ?? "";
      if (line.trim() === "") {
        at++;
        continue;
      }
      const next = Math.min(blockEnd(lines, at), end);
      const opener = typedOpenerOf(line);
      if (opener !== undefined) {
        found.push(opener);
        const closed = next - 1 > at && containerCloser(opener.colons).test(lines[next - 1] ?? "");
        read(at + 1, closed ? next - 1 : next);
      }
      at = next;
    }
  };
  read(frontMatterEnd(lines), lines.length);
  return found;
}

/** One top-level block of a document: its id and its markdown. */
export type HeldBlock = { readonly id: string; readonly markdown: string };

/** The id a typed block's opener names (`:::check{#c-id …}` or `id="…"`, typedOpenerOf), if any. */
export function openerId(markdown: string): string | undefined {
  return typedOpenerOf(markdown)?.id;
}

/** A block's type as Dispatch's block read names it. */
export function blockType(markdown: string): string {
  const typed = typedOpenerOf(markdown)?.name;
  if (typed !== undefined) return typed;
  if (fenceOpener(markdown) !== undefined) return "code_block";
  if (/^ {0,3}#{1,6}(\s|$)/.test(markdown)) return "heading";
  if (/^ {0,3}\|/.test(markdown)) return "table";
  if (/^ {0,3}>/.test(markdown)) return "blockquote";
  if (/^ {0,3}\d+[.)]\s/.test(markdown)) return "ordered_list";
  if (/^ {0,3}[-*+]\s/.test(markdown)) return "bullet_list";
  return "paragraph";
}

/** Blocks of `markdown`, each named by its opener's id, else a new id. */
export function newBlocks(markdown: string): HeldBlock[] {
  return splitBlocks(markdown).map((block) => ({
    id: openerId(block) ?? randomUUID(),
    markdown: block,
  }));
}

/** The text `blocks` make, a blank line between two. */
export function joinBlocks(blocks: readonly HeldBlock[]): string {
  return blocks.length === 0 ? "" : `${blocks.map((block) => block.markdown).join("\n\n")}\n`;
}

/** Dispatch's refusal of an edit batch, which writes nothing: the status and the body it answers
 *  the edit with. */
export class EditRefused extends Error {
  readonly answer: { readonly status: number; readonly body: Json };
  constructor(status: number, code: string, error: string, extra: Json = {}) {
    super(`Dispatch refuses the edit: ${status}`);
    this.answer = { status, body: { code, error, ...extra } };
  }
}

/** An op Dispatch applies and this engine does not: a table edit. */
export class EditNotApplied extends Error {}

/** A doc-edit op as the route takes it (EditOp, packages/contracts dispatch-api.generated.ts). */
type EditOp = {
  readonly op?: unknown;
  readonly find?: unknown;
  readonly with?: unknown;
  readonly markdown?: unknown;
  readonly block?: unknown;
  readonly after?: unknown;
  readonly before?: unknown;
  readonly occurrence?: unknown;
  readonly type?: unknown;
  readonly attributes?: unknown;
};

function stringOf(value: unknown): string | undefined {
  return typeof value === "string" ? value : undefined;
}

function invalidOp(index: number, reason: string): EditRefused {
  return new EditRefused(400, "INVALID_OP", `operation ${index}: ${reason}`);
}

/** Where `quote` stands among `blocks` (pmdoc's QuoteFinder.Find, read on each block's markdown):
 *  the one match, the `occurrence`-th from 0, else Dispatch's refusal of a quote it cannot place. */
function locate(
  blocks: readonly HeldBlock[],
  quote: string,
  occurrence: number | undefined
): { readonly index: number; readonly at: number; readonly block: HeldBlock } {
  const matches: { index: number; at: number; block: HeldBlock }[] = [];
  blocks.forEach((block, index) => {
    for (
      let at = block.markdown.indexOf(quote);
      at !== -1;
      at = block.markdown.indexOf(quote, at + 1)
    ) {
      matches.push({ index, at, block });
    }
  });
  if (occurrence === undefined && matches.length > 1) {
    throw new EditRefused(
      409,
      "TARGET_AMBIGUOUS",
      `${JSON.stringify(quote)} matches ${matches.length} places; pass a zero-based occurrence, or quote more of the surrounding text`,
      {
        candidates: matches.map(({ at, block }) => ({
          from: at,
          to: at + quote.length,
          context: block.markdown.slice(Math.max(0, at - 20), at + quote.length + 20),
        })),
      }
    );
  }
  const match = matches[occurrence ?? 0];
  if (match === undefined) {
    throw new EditRefused(404, "TARGET_NOT_FOUND", "target not found; nearest blocks: none");
  }
  return match;
}

/** The position among `blocks` an insert's or a move's anchor names: before or after the block
 *  that `block:<id>` or a quote of its text names, or the document's `start` or `end`. */
function anchorAt(blocks: readonly HeldBlock[], op: EditOp, index: number): number {
  const after = stringOf(op.after);
  const before = stringOf(op.before);
  const anchor = after ?? before;
  if (!anchor || (after !== undefined && before !== undefined)) {
    throw invalidOp(index, "after or before is required, not both");
  }
  if (anchor === "start") return 0;
  if (anchor === "end") return blocks.length;
  const id = anchor.startsWith("block:") ? anchor.slice("block:".length) : undefined;
  const target =
    id === undefined
      ? locate(blocks, anchor, typeof op.occurrence === "number" ? op.occurrence : undefined).index
      : blocks.findIndex((block) => block.id === id);
  if (target === -1) throw new EditRefused(404, "TARGET_NOT_FOUND", `block ${id} not found`);
  return after === undefined ? target : target + 1;
}

/** The opener of a typed block of `type` with `attributes`, `#id` first. */
function typedOpener(type: string, id: string, attributes: Json): string {
  const written = Object.entries(attributes)
    .filter(([name]) => name !== "id")
    .map(
      ([name, value]) =>
        `${name}=${JSON.stringify(typeof value === "string" ? value : JSON.stringify(value))}`
    );
  return `:::${type}{${[`#${id}`, ...written].join(" ")}}`;
}

/**
 * `ops` applied in order to `blocks` (docs/edits.go applyOperation, on the document's top-level
 * blocks): `replace` (find, with), `insert` (markdown before or after start, end, `block:<id>` or
 * a quote), `delete` (block or find), `move` (block before or after an anchor) and `retype` (block
 * to type with attributes). A refusal (`EditRefused`) refuses the batch, which writes nothing; a
 * table edit (`delete_row`, `delete_column`) is not applied (`EditNotApplied`).
 */
export function applyOps(
  start: readonly HeldBlock[],
  ops: readonly EditOp[]
): { readonly blocks: HeldBlock[]; readonly unchanged: number[]; readonly written: string[] } {
  let blocks = [...start];
  const unchanged: number[] = [];
  const written: string[] = [];
  ops.forEach((op, index) => {
    const before = joinBlocks(blocks);
    const occurrence = typeof op.occurrence === "number" ? op.occurrence : undefined;
    switch (op.op) {
      case "replace": {
        const find = stringOf(op.find);
        if (!find) throw invalidOp(index, "replace takes find");
        const replacement = stringOf(op.with);
        if (replacement === undefined) throw invalidOp(index, "replace takes with");
        const { index: at, at: offset, block } = locate(blocks, find, occurrence);
        const changed = `${block.markdown.slice(0, offset)}${replacement}${block.markdown.slice(offset + find.length)}`;
        const [first, ...rest] = splitBlocks(changed);
        const replaced =
          first === undefined
            ? []
            : [
                { id: block.id, markdown: first },
                ...rest.map((markdown) => ({ id: openerId(markdown) ?? randomUUID(), markdown })),
              ];
        blocks = [...blocks.slice(0, at), ...replaced, ...blocks.slice(at + 1)];
        written.push(...replaced.map((entry) => entry.markdown));
        break;
      }
      case "insert": {
        const markdown = stringOf(op.markdown);
        if (!markdown) throw invalidOp(index, "insert takes markdown");
        const position = anchorAt(blocks, op, index);
        const inserted = newBlocks(markdown);
        blocks = [...blocks.slice(0, position), ...inserted, ...blocks.slice(position)];
        written.push(...inserted.map((entry) => entry.markdown));
        break;
      }
      case "delete": {
        const id = stringOf(op.block);
        const find = stringOf(op.find);
        if ((id === undefined) === (find === undefined)) {
          throw invalidOp(index, "delete takes find or block, not both");
        }
        if (find !== undefined) {
          const { index: at, at: offset, block } = locate(blocks, find, occurrence);
          const left = `${block.markdown.slice(0, offset)}${block.markdown.slice(offset + find.length)}`;
          const emptied = left.trim() === "";
          blocks = emptied
            ? blocks.filter((_, position) => position !== at)
            : blocks.map((entry, position) =>
                position === at ? { id: entry.id, markdown: left } : entry
              );
          written.push(emptied ? `removed block ${block.id}` : left);
          break;
        }
        const at = blocks.findIndex((block) => block.id === id);
        if (at === -1) throw new EditRefused(404, "TARGET_NOT_FOUND", `block ${id} not found`);
        blocks = blocks.filter((_, position) => position !== at);
        written.push(`removed block ${id}`);
        break;
      }
      case "move": {
        const id = stringOf(op.block);
        if (!id) throw invalidOp(index, "move takes block");
        const moved = blocks.find((block) => block.id === id);
        if (moved === undefined) {
          throw new EditRefused(404, "TARGET_NOT_FOUND", `block ${id} not found`);
        }
        const rest = blocks.filter((block) => block.id !== id);
        const position = anchorAt(rest, op, index);
        blocks = [...rest.slice(0, position), moved, ...rest.slice(position)];
        written.push(moved.markdown);
        break;
      }
      case "retype": {
        const id = stringOf(op.block);
        const type = stringOf(op.type);
        if (!id) throw invalidOp(index, "retype takes block");
        if (!type) throw invalidOp(index, "retype takes type");
        const block = blocks.find((entry) => entry.id === id);
        if (block === undefined) {
          throw new EditRefused(404, "TARGET_NOT_FOUND", `block ${id} not found`);
        }
        const attributes =
          typeof op.attributes === "object" &&
          op.attributes !== null &&
          !Array.isArray(op.attributes)
            ? (op.attributes as Json)
            : {};
        const lines = block.markdown.split("\n");
        const container = CONTAINER.exec(lines[0] ?? "");
        const markdown =
          container?.[1] === undefined
            ? `${typedOpener(type, id, attributes)}\n${block.markdown}\n:::`
            : [
                `${container[1]}${typedOpener(type, id, attributes).slice(3)}`,
                ...lines.slice(1),
              ].join("\n");
        blocks = blocks.map((entry) => (entry.id === id ? { id, markdown } : entry));
        written.push(markdown);
        break;
      }
      case "delete_row":
      case "delete_column":
        throw new EditNotApplied(
          `doc-edit's ${op.op} is a table edit, which the stand-in does not apply`
        );
      default:
        throw invalidOp(index, "op");
    }
    if (joinBlocks(blocks) === before) unchanged.push(index);
  });
  return { blocks, unchanged, written };
}
