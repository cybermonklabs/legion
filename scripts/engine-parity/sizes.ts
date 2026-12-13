// sizes.ts - the sizes-only read of production's stored texts (README.md, "The sizes read"): for
// each source class of the production read, its texts and their bytes, and its distinct texts
// and their bytes, by the MD5 of each text in the database. It prints counts alone: no text, hash,
// key or revision.
//
//   bun sizes.ts --scratch <dir> [--budget <seconds>]
//   bun sizes.ts --scratch <dir> --explain
//
// The classes are the production read's (production.ts, SOURCES), with the same rows: each
// document's latest version, each approved version of a document, each comment, reply, message,
// ask and priority description. Each class is read in its table's physical order, one read-only
// statement a page through production.sh's one connection. A page scans one window of at most
// ENGINE_PARITY_SIZES_BLOCKS heap blocks after the last row read (a TID range scan, which needs
// no index and no sort of the table), takes at most ENGINE_PARITY_SIZES_ROWS of its rows and
// hashes the texts of those rows before their running bytes pass ENGINE_PARITY_SIZES_BYTES, and
// one more text. So each statement's work is bounded under the login's statement timeout, each
// heap block is read once a class, and no statement reads a class's population again. The MD5
// of every page's texts joins its class's set, held across pages and invocations, so a text is
// distinct once in its class however the pages fall; the classes' sets give the distinct texts
// across classes at the end. MD5 is a sizing statistic here: the comparison keys its texts by
// SHA-256.
//
// Each invocation reads what fits in --budget seconds and stops, resumable, between two pages;
// <scratch>/state holds the classes' sets and counts and the position to go on from: a block and
// an offset (and an approved version's number), never a row's id or name. Before each statement
// it waits while the database reads at or above 80% CPU and stops at 85% (database.ts).
// --explain prints each class's first page's plan (EXPLAIN, which runs nothing) for review.
//
// A row moved or added while a class is read can be missed or counted twice, and a row added past
// the table's size at the class's start is not read: a sizing statistic, not the comparison's
// population.
//
// Exit status: 0 complete (the state is removed), 3 resumable, 2 a state this script cannot
// resume, 1 a failure.
import {
  closeSync,
  existsSync,
  fsyncSync,
  mkdirSync,
  openSync,
  readFileSync,
  renameSync,
  rmSync,
  statSync,
  truncateSync,
  writeFileSync,
  writeSync,
} from "node:fs";
import { join } from "node:path";
import { parseArgs } from "node:util";
import type { Subprocess } from "bun";
import { gate, query, ReadFailed, StatementTimeout } from "./database.ts";
import { lines as fileLines } from "./jsonl.ts";

const { values } = parseArgs({
  options: {
    scratch: { type: "string" },
    budget: { type: "string", default: "170" },
    explain: { type: "boolean", default: false },
  },
});
if (!values.scratch) {
  console.error("usage: bun sizes.ts --scratch <dir> [--budget <seconds>] [--explain]");
  process.exit(2);
}
const started = performance.now();
const budget = Number(values.budget) * 1000;
const stateDir = join(values.scratch, "state");
const answer = join(values.scratch, "page.tsv");
const env = (name: string, fallback: number) => Number(process.env[name] ?? fallback);
const ROWS = env("ENGINE_PARITY_SIZES_ROWS", 10_000);
const CAP = env("ENGINE_PARITY_SIZES_BYTES", 128_000_000);
const BLOCKS = env("ENGINE_PARITY_SIZES_BLOCKS", 4_096);
for (const limit of [ROWS, CAP, BLOCKS]) {
  if (!Number.isInteger(limit) || limit < 1) {
    console.error("sizes: ENGINE_PARITY_SIZES_ROWS, _BYTES and _BLOCKS are whole numbers above 0");
    process.exit(2);
  }
}
/** The time a statement may take: the login's 30-second statement timeout and the connection. */
const PAGE_MS = 35_000;

function say(line: string) {
  console.error(`sizes: ${line}`);
}

// ---------------------------------------------------------------------------------------------
// The statements. A class's first statement reads its table's size in blocks. Each page returns
// the window's rows from :'from' (inclusive) to :'end' (exclusive) in physical order, at most
// :rows of them, each with its position, its text's bytes and, while the running bytes before it
// stay under :cap, its text's MD5; a row past the cap comes back with no MD5 and starts the next
// page. The window's stored lengths are summed without reading the texts (octet_length reads a
// stored value's length without decompressing it), and a text past the cap is never read.

interface Source {
  /** The table whose blocks the class is read in. */
  table: string;
  statement: string;
  /** Whether a row's position has an approved version's number after its block and offset. */
  versioned: boolean;
}

function page(from: string, where: string, text: string, versioned: boolean): string {
  const order = versioned ? "o.ctid, r.version" : "o.ctid";
  const keys = versioned ? "p.ctid::text, p.version" : "p.ctid::text";
  return `SELECT ${keys},
    CASE WHEN p.running - p.bytes < :cap THEN pg_catalog.md5(p.t) END, p.bytes
  FROM (SELECT o.ctid,${versioned ? " r.version," : ""} ${text} AS t,
      pg_catalog.octet_length(${text}) AS bytes,
      pg_catalog.sum(pg_catalog.octet_length(${text})) OVER (ORDER BY ${order} ROWS UNBOUNDED PRECEDING) AS running
    FROM ${from}
    WHERE ${where} AND o.ctid >= :'from'::tid AND o.ctid < :'end'::tid${
      versioned ? "\n      AND (o.ctid, r.version) > (:'from'::tid, :version)" : ""
    }
    ORDER BY ${order} LIMIT :rows) p
  ORDER BY ${versioned ? "p.ctid, p.version" : "p.ctid"};`;
}

function rowSource(table: string, column: string, where: string): Source {
  return {
    table,
    statement: page(`${table} o`, `${where} AND o.${column} IS NOT NULL`, `o.${column}`, false),
    versioned: false,
  };
}

const SOURCES: Record<string, Source> = {
  "document-latest": {
    table: "public.artifacts",
    statement: page(
      `public.artifacts o
    CROSS JOIN LATERAL (SELECT markdown FROM public.artifact_versions
      WHERE artifact_id = o.id ORDER BY number DESC LIMIT 1) v`,
      "o.kind = 'doc' AND v.markdown IS NOT NULL",
      "v.markdown",
      false
    ),
    versioned: false,
  },
  "document-approved": {
    table: "public.artifacts",
    statement: page(
      `public.artifacts o
    CROSS JOIN LATERAL (SELECT DISTINCT ar.version FROM public.artifact_reviews ar
      WHERE ar.artifact_id = o.id AND ar.state = 'approved') r
    JOIN public.artifact_versions v ON v.artifact_id = o.id AND v.number = r.version`,
      "v.markdown IS NOT NULL",
      "v.markdown",
      true
    ),
    versioned: true,
  },
  comment: rowSource(
    "public.comments",
    "body",
    "o.reply_to IS NULL AND o.ask_id IS NULL AND o.answers IS NULL"
  ),
  reply: rowSource(
    "public.comments",
    "body",
    "(o.reply_to IS NOT NULL OR o.ask_id IS NOT NULL OR o.answers IS NOT NULL)"
  ),
  message: rowSource("public.messages", "body", "true"),
  ask: rowSource("public.asks", "question", "true"),
  "priority-description": {
    table: "public.priority_nodes",
    statement: page(
      "public.priority_nodes o",
      "o.kind = 'priority' AND COALESCE(o.attributes->>'description', '') <> ''",
      "(o.attributes->>'description')",
      false
    ),
    versioned: false,
  },
};
const CLASSES = Object.keys(SOURCES);
const SIZE = `SELECT pg_catalog.pg_relation_size(:'table'::regclass)
    / pg_catalog.current_setting('block_size')::bigint;`;

/** A row's position: its block, its offset and, for an approved version, the version's number. */
interface Position {
  block: number;
  offset: number;
  version: number;
}
const FIRST: Position = { block: 0, offset: 0, version: -1 };
const tid = (block: number, offset: number) => `(${block},${offset})`;

function variables(position: Position): Record<string, string> {
  return {
    from: tid(position.block, position.offset),
    end: tid(position.block + BLOCKS, 0),
    version: String(position.version),
    rows: String(ROWS),
    cap: String(CAP),
  };
}

// ---------------------------------------------------------------------------------------------
// The database and the files.

let reading: Subprocess | undefined;
async function read(statement: string, given: Record<string, string>): Promise<string[]> {
  try {
    return await query(answer, statement, given, (proc) => {
      reading = proc;
    });
  } catch (error) {
    if (error instanceof ReadFailed) {
      rmSync(answer, { force: true });
      process.exit(1);
    }
    throw error;
  }
}

for (const signal of ["SIGTERM", "SIGINT", "SIGHUP"] as const) {
  process.on(signal, () => {
    reading?.kill("SIGKILL");
    rmSync(answer, { force: true });
    process.exit(143);
  });
}

function stop(): never {
  reading?.kill("SIGKILL");
  rmSync(answer, { force: true });
  say("resumable: run the same command again");
  process.exit(3);
}

function writeAtomic(path: string, text: string) {
  const part = `${path}.part`;
  const handle = openSync(part, "w");
  writeSync(handle, text);
  fsyncSync(handle);
  closeSync(handle);
  renameSync(part, path);
}

function appendSynced(path: string, text: string) {
  if (text === "") return;
  const handle = openSync(path, "a");
  writeSync(handle, text);
  fsyncSync(handle);
  closeSync(handle);
}

if (values.explain) {
  mkdirSync(values.scratch, { recursive: true });
  for (const name of CLASSES) {
    const plan = await read(`EXPLAIN ${(SOURCES[name] as Source).statement}`, variables(FIRST));
    console.log(`== ${name}`);
    for (const line of plan) console.log(line);
  }
  process.exit(0);
}

// ---------------------------------------------------------------------------------------------
// The state.

interface ClassSizes {
  texts: number;
  bytes: number;
  distinct: number;
  distinctBytes: number;
  pages: number;
}
interface State {
  format: 2;
  /** The statements' hash: a resume refuses another script's state. */
  identity: string;
  /** The class in progress, its table's size in blocks once read, and the position to go on
   *  from. */
  cls: number;
  blocks: number | undefined;
  position: Position;
  classes: Record<string, ClassSizes>;
  /** The committed length of each class's set file. */
  lengths: number[];
  statements: number;
  seconds: number;
  largestPage: number;
}

const identity = new Bun.CryptoHasher("sha256")
  .update([SIZE, ...CLASSES.map((name) => (SOURCES[name] as Source).statement)].join("\0"))
  .digest("hex");
const statePath = join(stateDir, "state.json");
const setPath = (cls: number) => join(stateDir, `class-${cls}.tsv`);
const emptySizes = (): ClassSizes => ({
  texts: 0,
  bytes: 0,
  distinct: 0,
  distinctBytes: 0,
  pages: 0,
});

let state: State;
if (existsSync(statePath)) {
  state = JSON.parse(readFileSync(statePath, "utf8")) as State;
  if (state.format !== 2 || state.identity !== identity) {
    say("refuses to resume: the state is another script's");
    process.exit(2);
  }
  for (const [cls, length] of state.lengths.entries()) {
    if (!existsSync(setPath(cls)) || statSync(setPath(cls)).size < length) {
      say("refuses to resume: the state is incomplete");
      process.exit(2);
    }
    truncateSync(setPath(cls), length);
  }
  say(`resumes in class ${state.cls + 1} of ${CLASSES.length}`);
} else {
  rmSync(stateDir, { recursive: true, force: true });
  mkdirSync(stateDir, { recursive: true });
  for (const cls of CLASSES.keys()) writeFileSync(setPath(cls), "");
  state = {
    format: 2,
    identity,
    cls: 0,
    blocks: undefined,
    position: FIRST,
    classes: {},
    lengths: CLASSES.map(() => 0),
    statements: 0,
    seconds: 0,
    largestPage: 0,
  };
  writeAtomic(statePath, JSON.stringify(state));
}

/** Each class's set: the MD5 of each distinct text and its bytes. */
const sets = CLASSES.map((_, cls) => {
  const set = new Map<string, number>();
  for (const line of fileLines(setPath(cls))) {
    const [md5, bytes] = line.split("\t");
    set.set(md5 as string, Number(bytes));
  }
  return set;
});

// ---------------------------------------------------------------------------------------------
// The pages.

const stopAfter = env("ENGINE_PARITY_STOP_AFTER_PAGES", Number.POSITIVE_INFINITY);
const secondsBefore = state.seconds;
let statementsThisInvocation = 0;
const POSITION = /^\((\d+),(\d+)\)$/;
const VERSION = /^\d+$/;
const MD5 = /^([0-9a-f]{32})?$/;
const BYTES = /^\d+$/;

/** One statement, within the budget and past the CPU gate; a statement timeout stops the read. */
async function statement(text: string, given: Record<string, string>): Promise<string[]> {
  if (statementsThisInvocation >= stopAfter) stop();
  if (performance.now() - started + PAGE_MS > budget) stop();
  await gate(
    say,
    stop,
    (milliseconds) => performance.now() - started + PAGE_MS + milliseconds < budget
  );
  try {
    const rows = await read(text, given);
    statementsThisInvocation++;
    state.statements++;
    return rows;
  } catch (error) {
    if (error instanceof StatementTimeout) {
      say(
        "stopped: a statement timed out; smaller ENGINE_PARITY_SIZES_BYTES or _BLOCKS give smaller pages"
      );
      stop();
    }
    throw error;
  }
}

function refuseRow(): never {
  say("a statement gave a row of another shape");
  rmSync(answer, { force: true });
  process.exit(1);
}

function commit() {
  state.seconds = secondsBefore + (performance.now() - started) / 1000;
  writeAtomic(statePath, JSON.stringify(state));
}

while (state.cls < CLASSES.length) {
  const cls = state.cls;
  const name = CLASSES[cls] as string;
  const source = SOURCES[name] as Source;
  const set = sets[cls] as Map<string, number>;
  if (state.blocks === undefined) {
    const [size, ...rest] = await statement(SIZE, { table: source.table });
    if (rest.length > 0 || !BYTES.test(size ?? "")) refuseRow();
    state.blocks = Number(size);
    commit();
  }
  while (state.position.block < state.blocks) {
    const rows = await statement(source.statement, variables(state.position));
    const sizes = state.classes[name] ?? emptySizes();
    let hashed = 0;
    let counted = 0;
    let largest = 0;
    let lines = "";
    let next: Position | undefined;
    let last: Position | undefined;
    for (const row of rows) {
      const fields = row.split("\t");
      const keys = source.versioned ? 2 : 1;
      const [position, version] = fields;
      const [md5, bytesText] = fields.slice(keys);
      const place = POSITION.exec(position ?? "");
      if (
        fields.length !== keys + 2 ||
        !place ||
        (source.versioned && !VERSION.test(version ?? "")) ||
        !MD5.test(md5 ?? "") ||
        !BYTES.test(bytesText ?? "")
      ) {
        refuseRow();
      }
      const here: Position = {
        block: Number(place[1]),
        offset: Number(place[2]),
        version: source.versioned ? Number(version) : -1,
      };
      if (md5 === "") {
        // Past the cap: the next page starts at this row.
        next = source.versioned ? { ...here, version: here.version - 1 } : here;
        break;
      }
      const bytes = Number(bytesText);
      hashed += bytes;
      counted++;
      largest = Math.max(largest, bytes);
      sizes.texts++;
      sizes.bytes += bytes;
      if (!set.has(md5 as string)) {
        set.set(md5 as string, bytes);
        sizes.distinct++;
        sizes.distinctBytes += bytes;
        lines += `${md5}\t${bytes}\n`;
      }
      last = here;
    }
    if (!next) {
      // A full page goes on after its last row; a page that ended its window, at the next window.
      next =
        rows.length >= ROWS && last
          ? source.versioned
            ? last
            : { ...last, offset: last.offset + 1 }
          : { block: state.position.block + BLOCKS, offset: 0, version: -1 };
    }
    sizes.pages++;
    state.largestPage = Math.max(state.largestPage, hashed);
    if (process.env.ENGINE_PARITY_SIZES_PAGE_LOG) {
      appendSynced(
        process.env.ENGINE_PARITY_SIZES_PAGE_LOG,
        `${name}\t${counted}\t${hashed}\t${largest}\n`
      );
    }
    // The page's commit: the set's appends, then the state that names their length.
    appendSynced(setPath(cls), lines);
    state.lengths[cls] = statSync(setPath(cls)).size;
    state.classes[name] = sizes;
    state.position = next;
    commit();
  }
  const sizes = state.classes[name] ?? emptySizes();
  state.classes[name] = sizes;
  say(
    `${name}: ${sizes.texts} texts, ${sizes.bytes} bytes; ${sizes.distinct} distinct texts, ` +
      `${sizes.distinctBytes} bytes; ${sizes.pages} pages`
  );
  state.cls++;
  state.blocks = undefined;
  state.position = FIRST;
  commit();
}

// ---------------------------------------------------------------------------------------------
// The sizes.

rmSync(answer, { force: true });
const union = new Map<string, number>();
for (const set of sets) for (const [md5, bytes] of set) union.set(md5, bytes);
const lines = [
  "sizes: production's stored texts by class; distinct by the MD5 of each text, a sizing statistic",
  "class\ttexts\tbytes\tdistinct texts\tdistinct bytes",
];
const total = emptySizes();
for (const name of CLASSES) {
  const sizes = state.classes[name] ?? emptySizes();
  lines.push(`${name}\t${sizes.texts}\t${sizes.bytes}\t${sizes.distinct}\t${sizes.distinctBytes}`);
  total.texts += sizes.texts;
  total.bytes += sizes.bytes;
  total.distinct += sizes.distinct;
  total.distinctBytes += sizes.distinctBytes;
}
const unionBytes = [...union.values()].reduce((sum, bytes) => sum + bytes, 0);
lines.push(
  `all classes, distinct within each class\t${total.texts}\t${total.bytes}\t${total.distinct}\t${total.distinctBytes}`,
  `all classes, distinct across classes\t${total.texts}\t${total.bytes}\t${union.size}\t${unionBytes}`
);
say(
  `${state.statements} statements in ${state.seconds.toFixed(1)} s; the largest page hashed ` +
    `${state.largestPage} bytes`
);
console.log(lines.join("\n"));
rmSync(stateDir, { recursive: true, force: true });
process.exit(0);
