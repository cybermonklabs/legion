import { type GraphEntry, GraphEntryError, parseGraphEntry, renderGraphEntry } from "./entry.ts";
import { field, stringField } from "./json.ts";
import { type DispatchGet, Unreadable } from "./source.ts";

/**
 * The day's record document of the records project, `owner-proxy-record-<date>.md`, as the
 * graph_items kind keeps it: each entry goes under the kind's own `## graph_items` heading in
 * `renderGraphEntry`'s form, and is read back only from that section. Other writers keep their own
 * sections of the same document; the kind only adds after its last block.
 */

/** What a `dispatch` write command answered: its output on exit 0, else its error. */
export interface CommandText {
  ok: boolean;
  text: string;
}

/** One `dispatch doc-edit` insert, guarded by the document token of the read it follows. */
export interface DocumentInsert {
  project: string;
  slug: string;
  /** `block:<id>` of the block the markdown goes after, or `end`. */
  after: string;
  markdown: string;
  token: string;
}

export interface RecordDeps {
  dispatchGet: DispatchGet;
  /** `dispatch artifact --project <P> --name <name> --content <text>`, never with `--force`. */
  dispatchArtifact: (project: string, name: string, content: string) => Promise<CommandText>;
  /** `dispatch doc-edit --project <P> --artifact <slug>` with one insert, guarded by its token. */
  dispatchDocEdit: (insert: DocumentInsert) => Promise<CommandText>;
}

type RecordAppend =
  | { ok: true; sends: number }
  /** `full`: Dispatch refused the entry as too large to store, as it would any later insert. */
  | { ok: false; sends: number; reason: string; full: boolean };

export interface RecordEntries {
  entries: GraphEntry[];
  /** Each block of a `**graph_items**` line that holds no entry, by its line in the document. */
  bad: { line: number; raw: unknown; why: string }[];
}

interface Block {
  id: string;
  type: string;
  /** Byte offsets of the block in the document's UTF-8 markdown. */
  from: number;
  to: number;
}

interface RecordDocument {
  markdown: string;
  token: string;
  blocks: Block[];
}

const SECTION = "## graph_items";
const KIND_LINE = "**graph_items**";
const NO_BLOCK = "no json block follows the **graph_items** line";
const MAX_SENDS = 3;
/**
 * How `dispatch doc-edit` prints Dispatch's refusal of a write that would make the document larger
 * than it stores (413 CAP_EXCEEDED, ErrDocumentTooLarge). CAP_EXCEEDED alone also names a field
 * past its cap, which another send can still pass.
 */
const TOO_LARGE = /^CAP_EXCEEDED: document too large to store\b/;

/**
 * Whether an entry goes to its day's record document. An `in_progress` entry stays in the runner's
 * own log: every judgement writes one, and an item that never settles would fill the document.
 */
export function inRecord(entry: GraphEntry): boolean {
  return entry.state !== "in_progress";
}

/** The UTC day of an entry's `at`, which names the record document it belongs to. */
export function recordDay(at: string): string {
  return at.slice(0, 10);
}

export function recordName(day: string): string {
  return `owner-proxy-record-${day}.md`;
}

export function recordSlug(day: string): string {
  return `owner-proxy-record-${day}-md`;
}

function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function isBlock(value: unknown): value is Block {
  return (
    typeof field(value, "id") === "string" &&
    typeof field(value, "type") === "string" &&
    typeof field(value, "from") === "number" &&
    typeof field(value, "to") === "number"
  );
}

/**
 * The day's document through Dispatch's API, or null when the project holds none under its slug.
 * `dispatch doc-read --blocks` cuts each block to its opening words, so it cannot show an entry.
 */
async function readRecordDocument(
  get: DispatchGet,
  project: string,
  day: string
): Promise<RecordDocument | null> {
  const name = `${recordName(day)} of project ${project}`;
  const ask = async (path: string): Promise<unknown> => {
    let answer: { status: number; body: unknown };
    try {
      answer = await get(path);
    } catch (error) {
      throw new Unreadable(`${name} cannot be read: ${path} failed: ${message(error)}`);
    }
    if (answer.status === 200) return answer.body;
    const error = stringField(answer.body, "error");
    // Only this code says the slug names no document; NOT_FOUND alone can be a route Dispatch lacks.
    if (error.startsWith("ARTIFACT_NOT_FOUND:")) return null;
    throw new Unreadable(
      `${name} cannot be read: ${path} answered ${answer.status}${error === "" ? "" : `: ${error}`}`
    );
  };
  const metaPath = `/api/v1/projects/${project}/artifacts/${recordSlug(day)}`;
  const meta = await ask(metaPath);
  if (meta === null) return null;
  const id = stringField(meta, "id");
  if (id === "" || field(meta, "kind") !== "doc") {
    throw new Unreadable(`${name} cannot be read: ${metaPath} answered no document`);
  }
  const textPath = `/api/v1/artifacts/${id}/text?blocks=true`;
  const text = await ask(textPath);
  const markdown = field(text, "markdown");
  const token = field(text, "token");
  const blocks = field(text, "blocks");
  if (
    typeof markdown !== "string" ||
    typeof token !== "string" ||
    !Array.isArray(blocks) ||
    !blocks.every(isBlock)
  ) {
    throw new Unreadable(
      `${name} cannot be read: ${textPath} answered no markdown, token and blocks`
    );
  }
  return { markdown, token, blocks };
}

/** True when `line` closes a fenced block opened by `marks`: the same character, no fewer. */
function closes(line: string, marks: string): boolean {
  const trimmed = line.trim();
  return trimmed.length >= marks.length && trimmed === (marks[0] as string).repeat(trimmed.length);
}

/** The entry of one fenced json block that starts at `line`, or the reason it holds none. */
function readBlock(body: string, line: number, read: RecordEntries): void {
  let raw: unknown;
  try {
    raw = JSON.parse(body);
  } catch (error) {
    read.bad.push({ line, raw: null, why: `the block is not JSON: ${message(error)}` });
    return;
  }
  try {
    read.entries.push(parseGraphEntry(raw));
  } catch (error) {
    if (!(error instanceof GraphEntryError)) throw error;
    read.bad.push({ line, raw, why: error.message });
  }
}

/**
 * Each entry of a document's `## graph_items` sections: the fenced `json` block after each
 * `**graph_items**` line there. A line of another writer's section is not the kind's, whatever it
 * says. Dispatch fences a block whose text holds three backticks with four, so a fence is any run of
 * three or more.
 */
export function readRecordEntries(markdown: string): RecordEntries {
  const read: RecordEntries = { entries: [], bad: [] };
  const lines = markdown.split("\n");
  let inSection = false;
  let kindLine: number | null = null;
  const noBlock = () => {
    if (kindLine !== null) read.bad.push({ line: kindLine + 1, raw: null, why: NO_BLOCK });
    kindLine = null;
  };
  for (let i = 0; i < lines.length; i++) {
    const line = (lines[i] as string).trim();
    const fence = /^(`{3,}|~{3,})(.*)$/.exec(line);
    if (fence === null) {
      if (/^#{1,2}\s/.test(line)) {
        noBlock();
        inSection = line === SECTION;
      } else if (inSection && line.startsWith(KIND_LINE)) {
        noBlock();
        kindLine = i;
      }
      continue;
    }
    let close = i + 1;
    while (close < lines.length && !closes(lines[close] as string, fence[1] as string)) close++;
    if (kindLine !== null) {
      if ((fence[2] as string).trim() === "json") {
        readBlock(lines.slice(i + 1, close).join("\n"), i + 1, read);
        kindLine = null;
      } else {
        noBlock();
      }
    }
    i = close;
  }
  noBlock();
  return read;
}

/** Where an entry goes: after the last block of the kind's section, or a new section at the end. */
function placement(doc: RecordDocument, rendered: string): { after: string; markdown: string } {
  const bytes = Buffer.from(doc.markdown);
  const text = (block: Block) => bytes.subarray(block.from, block.to).toString().trim();
  // A nested block lies within the span of the block before it.
  const top: Block[] = [];
  for (const block of doc.blocks) {
    if (top.length === 0 || block.from >= (top.at(-1) as Block).to) top.push(block);
  }
  const start = top.findIndex((block) => block.type === "heading" && text(block) === SECTION);
  if (start === -1) return { after: "end", markdown: `${SECTION}\n\n${rendered}` };
  let last = top[start] as Block;
  for (const block of top.slice(start + 1)) {
    if (block.type === "heading" && /^#{1,2}\s/.test(text(block))) break;
    last = block;
  }
  return { after: `block:${last.id}`, markdown: rendered };
}

function held(doc: RecordDocument | null): Set<string> {
  return new Set(
    doc === null ? [] : readRecordEntries(doc.markdown).entries.map((e) => JSON.stringify(e))
  );
}

/**
 * Appends `entry` to its day's document in `project`, making the document when the project holds
 * none. Each send names the token of the read before it, so another writer's version in between
 * refuses it; each read first looks for the entry, since a send whose answer was lost may have
 * landed. At most three sends, and none after Dispatch refuses one as too large to store.
 */
export async function appendRecordEntry(
  deps: RecordDeps,
  project: string,
  entry: GraphEntry
): Promise<RecordAppend> {
  const canonical = parseGraphEntry(entry);
  const wanted = JSON.stringify(canonical);
  const rendered = renderGraphEntry(canonical);
  const day = recordDay(entry.at);
  let sends = 0;
  let created: CommandText | null = null;
  let refused = "";
  for (;;) {
    let doc: RecordDocument | null;
    try {
      doc = await readRecordDocument(deps.dispatchGet, project, day);
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      return { ok: false, sends, full: false, reason: error.message };
    }
    if (doc === null && created !== null) {
      const why = created.ok ? "it was made, yet no read finds it" : created.text.split("\n")[0];
      return { ok: false, sends, full: false, reason: `${recordName(day)} cannot be made: ${why}` };
    }
    if (doc === null) {
      // Without --force the command refuses a name another writer made meanwhile, and the read
      // after it finds that writer's document.
      created = await deps.dispatchArtifact(
        project,
        recordName(day),
        `# Owner proxy record ${day}\n\n${SECTION}\n`
      );
      continue;
    }
    if (held(doc).has(wanted)) return { ok: true, sends };
    if (sends === MAX_SENDS) {
      return {
        ok: false,
        sends,
        full: false,
        reason: `${sends} sends were refused, the last: ${refused}`,
      };
    }
    sends += 1;
    const answer = await deps.dispatchDocEdit({
      project,
      slug: recordSlug(day),
      ...placement(doc, rendered),
      token: doc.token,
    });
    if (answer.ok) {
      // An accepted send is done only when the entry reads back: one Dispatch stores in a form
      // the reader cannot parse would otherwise read as written while it is lost.
      let after: RecordDocument | null;
      try {
        after = await readRecordDocument(deps.dispatchGet, project, day);
      } catch (error) {
        if (!(error instanceof Unreadable)) throw error;
        return {
          ok: false,
          sends,
          full: false,
          reason: `the send was accepted, but the read back failed: ${error.message}`,
        };
      }
      if (after !== null && held(after).has(wanted)) return { ok: true, sends };
      return {
        ok: false,
        sends,
        full: false,
        reason: "the send was accepted, but the entry does not read back",
      };
    }
    const tooLarge = answer.text.split("\n").find((line) => TOO_LARGE.test(line.trim()));
    if (tooLarge !== undefined) {
      // The document cannot take this insert, nor any later one: no send of its day goes again.
      return {
        ok: false,
        sends,
        full: true,
        reason: `${recordName(day)} is full: ${tooLarge.trim()}`,
      };
    }
    refused = answer.text.split("\n")[0] as string;
  }
}

/** The entries their day's document lacks, in their order; a day with no document lacks them all. */
export async function missingFromRecord(
  get: DispatchGet,
  project: string,
  entries: readonly GraphEntry[]
): Promise<GraphEntry[]> {
  const days = new Map<string, Set<string>>();
  const missing: GraphEntry[] = [];
  for (const entry of entries.filter(inRecord)) {
    const day = recordDay(entry.at);
    let have = days.get(day);
    if (have === undefined) {
      have = held(await readRecordDocument(get, project, day));
      days.set(day, have);
    }
    if (!have.has(JSON.stringify(parseGraphEntry(entry)))) missing.push(entry);
  }
  return missing;
}

/** What the audit reads of one day: its entries, or null when the project holds no document. */
export async function readDayRecord(
  get: DispatchGet,
  project: string,
  day: string
): Promise<RecordEntries | null> {
  const doc = await readRecordDocument(get, project, day);
  return doc === null ? null : readRecordEntries(doc.markdown);
}
