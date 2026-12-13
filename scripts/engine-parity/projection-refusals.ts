// projection-refusals.ts - for each row of fixtures/projection-read-errors.jsonl, what each
// revision's writer writes for the formula-free projection and how its reader reads that writing
// back, and how each revision's readers read the browser bytes the row recorded. Go's reader
// refused those bytes at both revisions of the matrix that recorded them, which says nothing of
// the browser's reading or of a final caller's: each row's answers are reported as they stand,
// with no class beyond what they show. The rows are fixture data, so their ids and bytes are
// printed; it never runs on production texts.
//
//   bun projection-refusals.ts --root <head tree> --reference <base dump> --candidate <head dump>
//       [--browser <base engine dump>] --out <rows.jsonl>
import { parseArgs } from "node:util";
import { canonicalTree, stableJSON } from "./canonical.ts";
import { createParityEngine, type JSONNode } from "./engine.ts";
import { jsonlWriter, records } from "./jsonl.ts";

const SOURCE = "inherited:projection-read-error";

interface Row {
  id: string;
  family: string;
  projectionTree: JSONNode;
  headBrowserWriting: string;
  headGoReadError: string;
}

interface Read {
  tree?: JSONNode;
  refusal?: { message: string };
  unsupported?: string;
}

interface DumpRecord {
  id: string;
  reads?: Record<string, Read>;
  write?: { markdown?: string; refusal?: { message: string }; read_back?: Read };
  decode?: { message: string };
}

export type Reading = "projection" | "a code block" | "another tree" | "refused" | "no answer";

export interface Answer {
  reading: Reading;
  refusal?: string;
  tree?: JSONNode;
}

export interface Writing {
  markdown?: string;
  /** Three or more tildes in a row: the struck space's spelling a reader can take as a fence. */
  tildeRun?: boolean;
  readBack?: Answer;
}

export interface Side {
  write?: Writing;
  reads: Record<string, Answer>;
}

export interface ProjectionRow {
  id: string;
  family: string;
  recorded: { writing: string; goError: string };
  main: Side;
  head: Side;
  browser?: Side;
  headBrowser?: Side;
}

function hasCodeBlock(node: JSONNode): boolean {
  return node.type === "code_block" || (node.content ?? []).some(hasCodeBlock);
}

export function readingOf(
  read: Read | undefined,
  projection: JSONNode,
  same: (left: JSONNode, right: JSONNode) => boolean
): Answer {
  if (read?.refusal) return { reading: "refused", refusal: read.refusal.message };
  if (!read?.tree) return { reading: "no answer" };
  if (same(read.tree, projection)) return { reading: "projection", tree: read.tree };
  return {
    reading: hasCodeBlock(read.tree) && !hasCodeBlock(projection) ? "a code block" : "another tree",
    tree: read.tree,
  };
}
function sideOf(
  tree: DumpRecord | undefined,
  text: DumpRecord | undefined,
  projection: JSONNode,
  same: (left: JSONNode, right: JSONNode) => boolean
): Side {
  const side: Side = { reads: {} };
  const write = tree?.write;
  if (tree?.decode) side.write = { refusal: tree.decode.message };
  else if (write?.refusal) side.write = { refusal: write.refusal.message };
  else if (write?.markdown !== undefined) {
    side.write = {
      markdown: write.markdown,
      tildeRun: /~{3,}/.test(write.markdown),
      readBack: readingOf(write.read_back, projection, same),
    };
  }
  for (const [name, read] of Object.entries(text?.reads ?? {}).sort(([a], [b]) =>
    a < b ? -1 : 1
  )) {
    side.reads[name] = readingOf(read, projection, same);
  }
  return side;
}

/** Each fixture row's answers from the dumps, which hold the run's records of the row's
 *  projection tree and of its recorded browser bytes. */
export function projectionRows(
  rows: Iterable<Row>,
  dumps: {
    main: DumpRecord[];
    head: DumpRecord[];
    browser?: DumpRecord[];
    headBrowser?: DumpRecord[];
  },
  same: (left: JSONNode, right: JSONNode) => boolean
): ProjectionRow[] {
  const index = (records: DumpRecord[]) => new Map(records.map((record) => [record.id, record]));
  const main = index(dumps.main);
  const head = index(dumps.head);
  const browser = dumps.browser ? index(dumps.browser) : undefined;
  const headBrowser = dumps.headBrowser ? index(dumps.headBrowser) : undefined;
  const out: ProjectionRow[] = [];
  for (const row of rows) {
    const treeID = `${SOURCE}:${row.id}`;
    const textID = `${SOURCE}-written:${row.id}`;
    const answer: ProjectionRow = {
      id: row.id,
      family: row.family,
      recorded: { writing: row.headBrowserWriting, goError: row.headGoReadError },
      main: sideOf(main.get(treeID), main.get(textID), row.projectionTree, same),
      head: sideOf(head.get(treeID), head.get(textID), row.projectionTree, same),
    };
    if (browser) {
      answer.browser = sideOf(browser.get(treeID), browser.get(textID), row.projectionTree, same);
    }
    if (headBrowser) {
      answer.headBrowser = sideOf(
        headBrowser.get(treeID),
        headBrowser.get(textID),
        row.projectionTree,
        same
      );
    }
    out.push(answer);
  }
  return out;
}

/** How many rows got each answer: for each side, its writing (tildes or not, and its read-back)
 *  and each of its reads of the recorded bytes. */
export function tally(rows: ProjectionRow[]): Map<string, number> {
  const counts = new Map<string, number>();
  const add = (key: string) => counts.set(key, (counts.get(key) ?? 0) + 1);
  for (const row of rows) {
    for (const [name, side] of [
      ["main", row.main],
      ["head", row.head],
      ["browser at main", row.browser],
      ["browser at head", row.headBrowser],
    ] as const) {
      if (!side) continue;
      const write = side.write;
      if (write?.refusal !== undefined) add(`${name}\twrite\trefused`);
      else if (write?.markdown !== undefined) {
        add(
          `${name}\twrite\t${write.tildeRun ? "a tilde run" : "no tilde run"}, ` +
            `${write.markdown === row.recorded.writing ? "the recorded bytes" : "other bytes"}, ` +
            `read back as ${write.readBack?.reading}`
        );
      }
      for (const [read, answer] of Object.entries(side.reads)) {
        add(`${name}\t${read} of the recorded bytes\t${answer.reading}`);
      }
    }
  }
  return new Map([...counts].sort(([a], [b]) => (a < b ? -1 : 1)));
}

if (import.meta.main) {
  const { values } = parseArgs({
    options: {
      root: { type: "string" },
      reference: { type: "string" },
      candidate: { type: "string" },
      browser: { type: "string" },
      "head-browser": { type: "string" },
      out: { type: "string" },
    },
  });
  if (!values.root || !values.reference || !values.candidate || !values.out) {
    console.error(
      "usage: bun projection-refusals.ts --root <head tree> --reference <base dump> " +
        "--candidate <head dump> [--browser <base engine dump>] " +
        "[--head-browser <head engine dump>] --out <rows.jsonl>"
    );
    process.exit(2);
  }
  const { schema } = await createParityEngine(values.root, "headless");
  const options = { dropIds: true, dropMarker: true };
  const same = (left: JSONNode, right: JSONNode) =>
    stableJSON(canonicalTree(left, schema, options)) ===
    stableJSON(canonicalTree(right, schema, options));
  const ours = (path: string) => {
    const held: DumpRecord[] = [];
    for (const record of records<DumpRecord>(path)) {
      if (record.id.startsWith(SOURCE)) held.push(record);
    }
    return held;
  };
  const rows = projectionRows(
    records<Row>(new URL("./fixtures/projection-read-errors.jsonl", import.meta.url).pathname),
    {
      main: ours(values.reference),
      head: ours(values.candidate),
      browser: values.browser ? ours(values.browser) : undefined,
      headBrowser: values["head-browser"] ? ours(values["head-browser"]) : undefined,
    },
    same
  );
  const out = jsonlWriter(values.out);
  for (const row of rows) out.write(row);
  out.close();
  console.log(`projection refusals: ${rows.length} rows`);
  console.log("side\tanswer\treading\trows");
  for (const [key, count] of tally(rows)) console.log(`${key}\t${count}`);
}
