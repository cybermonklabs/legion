// reading-change-census.ts - every stored text of a Dispatch database whose reading a change to
// Dispatch's Markdown readers changes, counted by what changes.
//
// Each stored text is read by every reader twice: once in a tree of the base and once in a tree of
// the change (a revision, or the base with a patch applied). The readers are the readers
// themselves, run through harnesses that judge nothing:
//
//   - Go's, `TestReadingCensusDump` (packages/envoy/internal/dispatch/readingcensus), which
//     writes pmdoc's display read (and a document's newest version's again in the latest mode, as
//     its head is shown), Parse, ParseForWrite and QuestionBlocks, itemblocks' Split and Check,
//     the references and mentions each display tree shows and whether it shows them in code, and
//     each live document's tree as a room load folds its stored updates;
//   - the browser editor's engine, editing and read-only, through pmdoc's `createEngine`, each
//     throw kept as the engine's refusal of the text or as no reading (refused,
//     `reading-change-census-engine.ts`);
//   - AskGate's reader of question blocks, `questionBlocks` (envoy-client's src/markdown.ts), read
//     as AskGate's `newAsks` reads an artifact upload's whole text; each block is compared by its
//     id and the attributes its opening line writes, so a change to a block's body alone is no
//     change of which asks are recognized (`reading-change-census-asks.ts`).
//
// Go's readers run the editor's engine bundle in V8 (packages/envoy/internal/dispatch/mdengine),
// so each tree is the whole repository with its packages installed and its engine bundle built,
// and every Go run is a cgo build (goEnvironment). The harnesses in this checkout, this file
// among them, are copied into both trees, so both run the same harnesses. `--base` must therefore
// be the one-engine switch or later, whose trees hold what the harnesses call
// (pmdoc.HoldSharedReads, EngineFailed, ErrPanic, ParseWithSourceStarts and LineFeeds,
// texttrees.ModeOfKind, and questionBlocks' attributes). A text a reader did not read in either
// tree (the engine stopped even at its raised limits, threw or is not in the build, the reader
// panicked, or Bun's runtime ran out of stack or heap) has no reading to compare: none of its
// readers' readings is counted, and the report lists it as unknown exposure. What a reader
// returns is its reading, its own fallbacks included: where the engine host or a reader answers a
// failed piece with literal text, a refusal or no card, production shows that answer, and the
// census counts it as production would show it.
//
// Each tree's engine runs with its limits raised out of any stored text's reach (ENGINE_LIMITS,
// raiseEngineLimits; the report states them): a call stopped at its CPU time or heap limit gives
// no reading, and whether one stops depends on the machine's load and the isolate's state, so a
// limit could stop a reader's own call and not the harness's probe of it, or stop one tree's
// reading and not the other's. With the limits out of reach, the engine failures left are its
// script's throws and a build without it, which repeat on the same text, so the probes and
// Check's second call see them. mdengine reports no call's CPU time, so a text that takes longer
// or more heap than production's limits allow is read here all the same, and its reading counted,
// though production may show it as its literal text in both builds.
//
// ## Reading the database
//
// `--print-sql` prints one SELECT that returns every source as JSON rows, one a line under
// `psql -At`. At read committed, PostgreSQL gives one statement one snapshot, so every source is
// read as of one moment, Yjs state included; its first row records the transaction's start time,
// the snapshot (pg_current_snapshot), whether the transaction was read-only and, read in the same
// statement, how many rows each source holds. `--rows FILE` takes psql's output and refuses a file
// without that row, one whose transaction was not read-only, or one whose rows fall short of its
// counts: a statement cancelled at its timeout prints no row, and fails the census rather than
// counting part of it. Yjs updates that a room holds in memory and has not stored, and edits that
// a tab holds and has not sent, are in no snapshot, and the report names both as unknown exposure.
// The production read writes its rows under $TMPDIR, readable by their owner alone:
//
//   umask 077 && rows=$(mktemp "$TMPDIR/census-rows.XXXXXX") && \
//     PGOPTIONS='-c default_transaction_read_only=on' psql "$DSN" -X -At -v ON_ERROR_STOP=1 \
//     -f census.sql > "$rows"
//
// ## Running it
//
//   bun scripts/dispatch/reading-change-census.ts --print-sql > census.sql
//   bun scripts/dispatch/reading-change-census.ts --rows "$rows" --base <rev> \
//     --corrected <rev> [--corrected-patch <file>] [--work <dir>] [--json]
//   bun scripts/dispatch/reading-change-census.ts --seeded <seed.json> --server <postgres-url> \
//     --base <rev> --corrected <rev> [--corrected-patch <file>] [--work <dir>] [--json]
//
// `--corrected` or `--corrected-patch` is required, and without a patch `--corrected` must name
// another commit than `--base`: else both trees are the base. The `--rows` file holds every
// stored text, so the census removes it as the run ends; a rerun reads the database again. The
// work directory stands under $TMPDIR. Every file that holds stored
// text (the rows, and the work directory's texts.jsonl, issues.txt and shards/, and the seeded
// run's rows.txt) is its owner's alone (mode 0600, its directories 0700, every child under umask
// 077) and is removed as the run ends, whether it passed, failed or was stopped by SIGINT or
// SIGTERM; the report holds counts and kinds only. A kill no process can handle, SIGKILL or the
// kernel's out-of-memory killer, leaves them: remove them with
// `rm -rf "$work/texts.jsonl" "$work/issues.txt" "$work/shards" "$work/rows.txt" "$rows"`, $work
// being the work directory (`$TMPDIR/reading-change-census` unless `--work` names another).
import { createHash } from "node:crypto";
import {
  appendFileSync,
  chmodSync,
  closeSync,
  cpSync,
  mkdirSync,
  openSync,
  readFileSync,
  readSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, isAbsolute, join, relative, resolve, sep } from "node:path";
import { StringDecoder } from "node:string_decoder";
import { parseArgs } from "node:util";

const REPO = join(import.meta.dir, "..", "..");
const ENVOY = "packages/envoy";
const ENGINE_BUILD = "packages/proof-editor";
const HARNESS = "packages/envoy/internal/dispatch/readingcensus/dump_test.go";
const SEEDER = "packages/envoy/internal/dispatch/readingcensus/seed_test.go";
const ASK_READER = "scripts/dispatch/reading-change-census-asks.ts";
const ENGINE_READER = "scripts/dispatch/reading-change-census-engine.ts";
/** What is copied into each tree: the harnesses, and this file, whose jsonLines the readers use. */
const HARNESSES = [
  HARNESS,
  ASK_READER,
  ENGINE_READER,
  "scripts/dispatch/reading-change-census.ts",
] as const;
/** How much stored text one shard of reader input holds: each reader takes a shard whole. */
const SHARD_BYTES = 32 << 20;
/** The work directory's files and directories that hold stored text, which a run removes as it
 *  ends (census). */
const TEXTS = "texts.jsonl";
const ISSUES = "issues.txt";
const SHARDS = "shards";
/** Every path of stored text this process has on disk: a run removes each as it ends, and the
 *  handler of SIGINT and SIGTERM removes them all before the process exits (main). */
const storedText = new Set<string>();
/** The process id of every child running, each the leader of a process group of its own (run),
 *  so that a signal's handler can stop all a child started. */
const children = new Set<number>();

export const SOURCES = [
  "document-version",
  "issue-comment",
  "document-comment",
  "issue-message",
  "direct-message",
  "ask-question",
  "ask-option-label",
  "ask-option-description",
  "ask-answer",
  "ask-resolution",
  "approval-reason",
  "priority-description",
  "live-document",
] as const;

export type Source = (typeof SOURCES)[number];

/** R6's classes. A text can fall in more than one. */
export const CLASSES = [
  "block type or nesting",
  "list start number",
  "block starts or rows",
  "reply whose block is removed or reworded",
  "reference or mention moved into or out of code",
  "ask recognized or no longer",
  "write refused or accepted",
  "approved version",
  "earlier version",
  "live document",
] as const;

export type ReadingClass = (typeof CLASSES)[number];

/** The kind Go's harness reads a source's text as. */
function dumpKind(source: Source): string {
  if (source === "issue-comment" || source === "document-comment") return "comment";
  if (source === "issue-message" || source === "direct-message") return "message";
  return source;
}

/** One stored text, as the corpus holds it. */
export interface StoredText {
  readonly id: string;
  readonly source: Source;
  readonly md?: string;
  /** A live document's stored updates at or below its head, base64, in version order. */
  readonly updates?: readonly string[];
  readonly artifact?: string;
  readonly latest?: boolean;
  readonly approved?: boolean;
  /** The node id of the block a reply answers (`<kind>/<id>#<block>`). */
  readonly repliesTo?: string;
}

/** A block a reply names, as the block index stores it. */
export interface RepliedBlock {
  readonly node: string;
  readonly owner: string;
  readonly type: string;
  readonly hash: string;
}

export interface Snapshot {
  readonly database: string;
  readonly transactionStarted: string;
  readonly snapshot: string;
  readonly counts: Readonly<Record<string, number>>;
}

/** A ProseMirror tree as a reader writes it as JSON. */
export interface PmNode {
  readonly type: string;
  readonly text?: string;
  readonly attrs?: Record<string, unknown>;
  readonly marks?: readonly PmMark[];
  readonly content?: readonly PmNode[];
}

interface PmMark {
  readonly type: string;
  readonly attrs?: Record<string, unknown>;
}

// --- files and processes --------------------------------------------------------------------

/**
 * Reads a JSONL file one line at a time, holding one line rather than the file: the corpus and
 * each reader's output run to hundreds of megabytes. `T` is the shape the census or one of its
 * harnesses wrote into the file; nothing else writes one, so each line is read as that shape
 * unchecked, and a file that is not theirs fails where its fields are used.
 */
export function* jsonLines<T>(path: string): Generator<T> {
  const handle = openSync(path, "r");
  try {
    const chunk = Buffer.allocUnsafe(1 << 20);
    const decoder = new StringDecoder("utf8");
    let buffer = "";
    while (true) {
      const read = readSync(handle, chunk, 0, chunk.length, null);
      if (read === 0) break;
      buffer += decoder.write(chunk.subarray(0, read));
      let start = 0;
      let newline = buffer.indexOf("\n", start);
      while (newline !== -1) {
        const line = buffer.slice(start, newline);
        if (line.trim() !== "") yield JSON.parse(line) as T;
        start = newline + 1;
        newline = buffer.indexOf("\n", start);
      }
      buffer = buffer.slice(start);
    }
    buffer += decoder.end();
    if (buffer.trim() !== "") yield JSON.parse(buffer) as T;
  } finally {
    closeSync(handle);
  }
}

/**
 * Runs command in cwd with its output in log, in a process group of its own, so that a signal's
 * handler stops all it started (main). A failure is thrown with its log's class (failureClass),
 * and names its log where kept is set: a shard's log is removed with its shard.
 */
async function run(
  command: readonly string[],
  cwd: string,
  log: string,
  environment: Readonly<Record<string, string>> = {},
  kept = true
): Promise<void> {
  const handle = openSync(log, "w", 0o600);
  try {
    const child = Bun.spawn([...command], {
      cwd,
      stdout: handle,
      stderr: handle,
      env: { ...process.env, ...environment },
      detached: true,
    });
    children.add(child.pid);
    const code = await child.exited;
    children.delete(child.pid);
    if (code !== 0) {
      throw new Error(
        `${command.join(" ")} exited ${code}: ${failureClass(readFileSync(log, "utf8"))}${kept ? `; see ${log}` : ""}`
      );
    }
  } finally {
    closeSync(handle);
  }
}

/** The classes failureClass names a log by, the first that matches; none quotes the log. */
const FAILURES: readonly [RegExp, string][] = [
  [
    /logs its display fallbacks in other words/,
    "the tree's pmdoc logs a display fallback in other words than the harness reads",
  ],
  [/the engine does not read Markdown in this build/, "the engine reads no Markdown in this build"],
  [/^panic: /m, "a panic"],
  [/^# \S|\[build failed\]/m, "a build failure"],
  [/^--- FAIL: /m, "a failed test"],
  [/\bRangeError: Maximum call stack size exceeded/, "Bun's runtime ran out of call stack"],
  [/\bRangeError: Out of memory/, "Bun's runtime ran out of memory"],
  [/^(?:error: |\w*Error: )/m, "a thrown error"],
  [/\bsignal: killed\b|^Killed\b/m, "a kill"],
];

/**
 * The class of a failed step's log, in this script's own words: a log can quote stored text, and
 * a failure's message is printed where no stored text may be.
 */
export function failureClass(log: string): string {
  return FAILURES.find(([pattern]) => pattern.test(log))?.[1] ?? "no class this script knows";
}

/** Makes path an empty file its owner alone can read, in place of any file there. */
function privateFile(path: string): void {
  rmSync(path, { force: true });
  writeFileSync(path, "", { mode: 0o600 });
}

/** Makes directory, and each directory above it that it makes, its owner's alone. */
function privateDirectory(directory: string): void {
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  chmodSync(directory, 0o700);
}

/**
 * The environment of every Go run the census starts. Go's readers run the engine through cgo, and
 * a build without it answers every read alike in both trees, so each run is a cgo build: CC and
 * CXX as the caller sets them, else clang and clang++, as scripts/engine-parity builds.
 */
function goEnvironment(): Record<string, string> {
  const cc = process.env.CC || "clang";
  if (Bun.which(cc) === null) {
    throw new Error(
      `Go's readers need a cgo build, and no C compiler ${cc} is found: set CC and CXX`
    );
  }
  return { GOWORK: "off", CGO_ENABLED: "1", CC: cc, CXX: process.env.CXX || "clang++" };
}

// --- the database read ----------------------------------------------------------------------

/** What each row kind of the statement counts in its first row, by the same predicate. */
const PARTS = {
  version: {
    from: `public.artifact_versions av join public.artifacts a on a.id = av.artifact_id
      where a.kind = 'doc' and av.markdown is not null`,
    row: `json_build_object('k', 'version', 'id', av.id, 'artifact', av.artifact_id,
      'latest', av.number = (select max(l.number) from public.artifact_versions l
        where l.artifact_id = av.artifact_id),
      'approved', exists (select 1 from public.artifact_reviews r
        where r.artifact_id = av.artifact_id and r.version = av.number and r.state = 'approved'),
      'md', av.markdown)`,
  },
  comment: {
    from: `public.comments c where c.deleted_at is null`,
    row: `json_build_object('k', 'comment', 'id', c.id,
      'on', case when c.artifact_id is null then 'issue' else 'document' end,
      'artifact', c.artifact_id, 'replies_to', c.replies_to_block, 'md', c.body)`,
  },
  message: {
    from: `public.messages m where m.deleted_at is null`,
    row: `json_build_object('k', 'message', 'id', m.id,
      'on', case when m.issue_key is null then 'direct' else 'issue' end,
      'replies_to', m.replies_to_block, 'md', m.body)`,
  },
  ask: {
    from: `public.asks q`,
    row: `json_build_object('k', 'ask', 'id', q.id, 'question', q.question, 'options', q.options,
      'answer', q.answer, 'resolution', q.resolution)`,
  },
  review: {
    from: `public.artifact_reviews r where r.reason is not null and r.reason <> ''`,
    row: `json_build_object('k', 'review', 'id', r.id, 'artifact', r.artifact_id, 'md', r.reason)`,
  },
  priority: {
    from: `public.priority_nodes p where p.attributes ? 'description'`,
    row: `json_build_object('k', 'priority', 'kind', p.kind, 'id', p.id,
      'md', p.attributes ->> 'description')`,
  },
  live: {
    // A room load folds the updates at or below the head: the prune checkpoint's ceiling where a
    // restore left one, else the newest update (docs' headVersion).
    from: `public.doc_updates u
      where u.version <= coalesce(
        (select k.ceiling from public.doc_checkpoints k where k.artifact_id = u.artifact_id),
        (select max(v.version) from public.doc_updates v where v.artifact_id = u.artifact_id))
      group by u.artifact_id`,
    row: `json_build_object('k', 'live', 'artifact', u.artifact_id,
      'updates', json_agg(translate(encode(u.update, 'base64'), chr(10), '') order by u.version))`,
  },
  issue: {
    from: `public.issues i`,
    row: `json_build_object('k', 'issue', 'key', i.key)`,
  },
  replied: {
    from: `(select b.node_id, 'comment/' || b.comment_id as owner, b.type, b.text_sha256
        from public.comment_blocks b where b.removed_at is null
      union all select b.node_id, 'message/' || b.message_id, b.type, b.text_sha256
        from public.message_blocks b where b.removed_at is null
      union all select b.node_id, 'ask/' || b.ask_id, b.type, b.text_sha256
        from public.ask_blocks b where b.removed_at is null) s
      where s.node_id in (select c.replies_to_block from public.comments c
        union select m.replies_to_block from public.messages m)`,
    row: `json_build_object('k', 'replied', 'node', s.node_id, 'owner', s.owner, 'type', s.type,
      'hash', s.text_sha256)`,
  },
} as const;

type Part = keyof typeof PARTS;

/** The one statement the census reads a database with. */
export function censusSql(): string {
  const counts = (Object.keys(PARTS) as Part[])
    .map((part) => {
      const { from } = PARTS[part];
      const counted = part === "live" ? `(select 1 from ${from}) n` : from;
      return `'${part}', (select count(*) from ${counted})`;
    })
    .join(",\n    ");
  const rows = (Object.keys(PARTS) as Part[]).map(
    (part) => `select (${PARTS[part].row})::text from ${PARTS[part].from}`
  );
  return [
    `select json_build_object('k', 'snapshot', 'database', current_database(),`,
    `  'transaction_started', transaction_timestamp(), 'snapshot', pg_current_snapshot()::text,`,
    `  'read_only', current_setting('transaction_read_only'),`,
    `  'counts', json_build_object(\n    ${counts}))::text`,
    ...rows.map((row) => `union all\n${row}`),
    ";",
  ].join("\n");
}

interface Row {
  readonly k: string;
  readonly [field: string]: unknown;
}

function stringOf(value: unknown): string | undefined {
  return typeof value === "string" && value !== "" ? value : undefined;
}

/** The texts one row of the statement holds. An ask is five sources; an empty text is none. */
export function rowTexts(row: Row): StoredText[] {
  const id = String(row.id ?? "");
  const md = stringOf(row.md);
  switch (row.k) {
    case "version":
      return md === undefined
        ? []
        : [
            {
              id: `version/${id}`,
              source: "document-version",
              md,
              artifact: String(row.artifact),
              latest: row.latest === true,
              approved: row.approved === true,
            },
          ];
    case "comment":
      return md === undefined
        ? []
        : [
            {
              id: `comment/${id}`,
              source: row.on === "document" ? "document-comment" : "issue-comment",
              md,
              ...(stringOf(row.replies_to) === undefined
                ? {}
                : { repliesTo: String(row.replies_to) }),
            },
          ];
    case "message":
      return md === undefined
        ? []
        : [
            {
              id: `message/${id}`,
              source: row.on === "direct" ? "direct-message" : "issue-message",
              md,
              ...(stringOf(row.replies_to) === undefined
                ? {}
                : { repliesTo: String(row.replies_to) }),
            },
          ];
    case "ask": {
      const texts: StoredText[] = [];
      const add = (part: string, source: Source, value: unknown) => {
        const text = stringOf(value);
        if (text !== undefined) texts.push({ id: `ask/${id}/${part}`, source, md: text });
      };
      add("question", "ask-question", row.question);
      const options = Array.isArray(row.options) ? row.options : [];
      options.forEach((option: { id?: string; label?: unknown; description?: unknown }, index) => {
        const name = option?.id ?? String(index);
        add(`option/${name}/label`, "ask-option-label", option?.label);
        add(`option/${name}/description`, "ask-option-description", option?.description);
      });
      add("answer", "ask-answer", (row.answer as { text?: unknown } | null)?.text);
      add("resolution", "ask-resolution", (row.resolution as { reason?: unknown } | null)?.reason);
      return texts;
    }
    case "review":
      return md === undefined ? [] : [{ id: `review/${id}`, source: "approval-reason", md }];
    case "priority":
      // priority_nodes is keyed by kind and id together.
      return md === undefined
        ? []
        : [{ id: `priority/${String(row.kind)}/${id}`, source: "priority-description", md }];
    case "live":
      return [
        {
          id: `live/${String(row.artifact)}`,
          source: "live-document",
          artifact: String(row.artifact),
          updates: Array.isArray(row.updates) ? (row.updates as string[]) : [],
        },
      ];
    default:
      return [];
  }
}

export interface Corpus {
  readonly snapshot: Snapshot;
  readonly texts: string;
  readonly issues: string;
  readonly replied: readonly RepliedBlock[];
}

/**
 * Writes psql's rows of censusSql into the work directory: the texts as JSONL, the issue keys,
 * and the replied blocks. Refuses rows without the snapshot row, rows read in a transaction that
 * was not read-only, and rows that fall short of the counts the statement read with them, so a
 * cut or cancelled read fails the census.
 */
export function readRows(rowsPath: string, work: string): Corpus {
  privateDirectory(work);
  const texts = join(work, TEXTS);
  const issues = join(work, ISSUES);
  privateFile(texts);
  const keys: string[] = [];
  const replied: RepliedBlock[] = [];
  const seen: Record<string, number> = {};
  let snapshot: Snapshot | undefined;
  for (const row of jsonLines<Row>(rowsPath)) {
    if (row.k === "snapshot") {
      if (snapshot !== undefined) throw new Error(`${rowsPath} holds two snapshot rows`);
      if (row.read_only !== "on") {
        throw new Error(
          `${rowsPath} was read in a transaction that was not read-only (transaction_read_only ` +
            `${String(row.read_only)}): read it with PGOPTIONS='-c default_transaction_read_only=on'`
        );
      }
      snapshot = {
        database: String(row.database),
        transactionStarted: String(row.transaction_started),
        snapshot: String(row.snapshot),
        counts: row.counts as Record<string, number>,
      };
      continue;
    }
    seen[row.k] = (seen[row.k] ?? 0) + 1;
    if (row.k === "issue") keys.push(String(row.key));
    else if (row.k === "replied") {
      replied.push({
        node: String(row.node),
        owner: String(row.owner),
        type: String(row.type),
        hash: String(row.hash),
      });
    } else {
      const lines = rowTexts(row).map((text) => `${JSON.stringify(text)}\n`);
      if (lines.length > 0) appendFileSync(texts, lines.join(""));
    }
  }
  if (snapshot === undefined) {
    throw new Error(
      `${rowsPath} holds no snapshot row: the statement did not complete, so nothing it read counts`
    );
  }
  const short = (Object.keys(PARTS) as Part[]).filter(
    (part) => (seen[part] ?? 0) !== (snapshot?.counts[part] ?? -1)
  );
  if (short.length > 0) {
    throw new Error(
      `${rowsPath} does not hold the rows its snapshot counted: ${short
        .map((part) => `${part} ${seen[part] ?? 0} of ${snapshot?.counts[part]}`)
        .join(", ")}`
    );
  }
  privateFile(issues);
  appendFileSync(issues, `${keys.join("\n")}\n`);
  return { snapshot, texts, issues, replied };
}

// --- the two trees --------------------------------------------------------------------------

interface TreeSpec {
  readonly name: "base" | "corrected";
  readonly rev: string;
  readonly patch?: string;
}

/**
 * The two trees a run compares: the base, and the base changed by a patch or by another commit,
 * since a census of the base against itself counts no change and calls itself complete; revisions
 * are compared by the commit each names in repository. Refuses a work directory outside $TMPDIR,
 * which holds stored text while the run lasts.
 */
export function treeSpecs(options: RunOptions, repository = REPO): [TreeSpec, TreeSpec] {
  if (options.base === undefined) throw new Error("--base is required");
  if (options.corrected === undefined && options.correctedPatch === undefined) {
    throw new Error(
      "--corrected or --corrected-patch is required: without either, both trees are the base"
    );
  }
  const temporary = resolve(tmpdir());
  const inside = relative(temporary, resolve(options.work));
  if (inside === "" || inside === ".." || inside.startsWith(`..${sep}`) || isAbsolute(inside)) {
    throw new Error(
      `--work ${options.work} is not under $TMPDIR (${temporary}), and the work directory holds stored text`
    );
  }
  if (
    options.correctedPatch === undefined &&
    options.corrected !== undefined &&
    commitOf(options.corrected, repository) === commitOf(options.base, repository)
  ) {
    throw new Error(
      `--corrected ${options.corrected} names the commit --base ${options.base} names, and no --corrected-patch changes it: both trees would be the base`
    );
  }
  return [
    { name: "base", rev: options.base },
    { name: "corrected", rev: options.corrected ?? options.base, patch: options.correctedPatch },
  ];
}

function commitOf(rev: string, repository: string): string {
  const parsed = Bun.spawnSync(["git", "rev-parse", "--verify", "--quiet", `${rev}^{commit}`], {
    cwd: repository,
  });
  if (parsed.exitCode !== 0) throw new Error(`${rev} names no commit of ${repository}`);
  return parsed.stdout.toString().trim();
}

/**
 * A tree of rev, from the repository this script stands in: its whole archive with patch applied,
 * the engine's limits raised (raiseEngineLimits) and this checkout's harnesses copied in, its
 * packages installed, and the engine bundle its Go readers embed built from its own sources.
 */
async function prepareTree(spec: TreeSpec, work: string): Promise<string> {
  const tree = join(work, "trees", spec.name);
  const log = (step: string) => join(work, `${spec.name}-${step}.log`);
  rmSync(tree, { recursive: true, force: true });
  mkdirSync(tree, { recursive: true });
  await run(
    ["sh", "-c", 'git archive "$0" | tar -x -C "$1"', spec.rev, tree],
    REPO,
    log("archive")
  );
  if (spec.patch !== undefined) {
    await run(["git", "apply", resolve(spec.patch)], tree, log("patch"));
  }
  raiseEngineLimits(tree);
  for (const harness of HARNESSES) {
    mkdirSync(dirname(join(tree, harness)), { recursive: true });
    cpSync(join(REPO, harness), join(tree, harness));
  }
  await run(["bun", "install", "--frozen-lockfile"], tree, log("install"));
  await run(["bun", "run", "build:engine"], join(tree, ENGINE_BUILD), log("engine"));
  return tree;
}

/** Each line of mdengine's engine.go that states production's limit of one engine call, and the
 *  line a census tree states it with: out of reach of any stored text (the file's header says
 *  why). */
const ENGINE_LIMITS = [
  ["\tDefaultCPULimit = 33 * time.Second\n", "\tDefaultCPULimit = 30 * time.Minute\n"],
  ["\tDefaultHeapLimit = 934 << 20\n", "\tDefaultHeapLimit = 6 << 30\n"],
] as const;

/** The limits ENGINE_LIMITS gives each tree, as the report states them. */
const ENGINE_LIMITS_STATED =
  "30 minutes of CPU time and 6 GiB of heap a call, where production's are 33 s and 934 MiB";

/** Raises the engine's limits in tree (ENGINE_LIMITS), and refuses a tree whose engine.go states
 *  either limit otherwise, which the census cannot raise. */
export function raiseEngineLimits(tree: string): void {
  const path = join(tree, "packages/envoy/internal/dispatch/mdengine/engine.go");
  let source = readFileSync(path, "utf8");
  for (const [production, census] of ENGINE_LIMITS) {
    if (source.split(production).length !== 2) {
      throw new Error(
        `${path} does not state ${production.trim()} once, so the census cannot raise the engine's limits in this tree`
      );
    }
    source = source.replace(production, census);
  }
  writeFileSync(path, source);
}

// --- reading -------------------------------------------------------------------------------

/** A block of itemblocks' Split. */
export interface SplitBlock {
  readonly type: string;
  readonly from: number;
  readonly to: number;
  readonly hash: string;
}

/**
 * What one tree's readers made of one text. A Go reader that answers a refusal records it as
 * `refused`, and a refused mention read as an entry of `shown`, so a refusal is compared too; a
 * reader that did not read the text is named in `unread` instead, with no reading.
 */
export interface Reading {
  readonly display?: PmNode | null;
  /** A document's newest version read as its head, in the latest mode. */
  readonly display_latest?: PmNode | null;
  readonly parse?: { tree?: PmNode; refused?: string };
  readonly write?: { tree?: PmNode; refused?: string };
  readonly asks?: { blocks?: readonly { id: string; copied_from?: string }[]; refused?: string };
  readonly split?: { blocks?: readonly SplitBlock[]; refused?: string };
  readonly check?: string;
  readonly shown?: readonly { ref?: string; code: boolean; refused?: string }[];
  /** What the display tree's mention reads asked to resolve and the census does not: one for each
   *  of its texts that holds a `#id`, and one for each short id. */
  readonly unresolved?: number;
  /** A live document's tree as a room load folds its stored updates; a load that fails is in
   *  `unread`. */
  readonly live?: { tree: PmNode };
  readonly unread?: Readonly<Record<string, string>>;
  readonly panic?: string;
  /** The engine's readings, editing and read-only, and AskGate's question blocks, each its id and
   *  the attributes its opening line writes. */
  readonly engine?: PmNode | { error: string };
  readonly engineReadOnly?: PmNode | { error: string };
  readonly gateBlocks?: readonly { id: string | null; attributes: Record<string, string> }[];
}

interface Shard {
  readonly dir: string;
  readonly texts: StoredText[];
}

/** Splits the corpus's texts into shards of at most SHARD_BYTES, each written as reader input. */
function writeShards(textsPath: string, work: string): Shard[] {
  const shards: Shard[] = [];
  let bytes = 0;
  privateDirectory(join(work, SHARDS));
  for (const text of jsonLines<StoredText>(textsPath)) {
    const line = `${JSON.stringify({
      id: text.id,
      kind: dumpKind(text.source),
      md: text.md,
      latest: text.latest === true,
      updates: text.updates,
    })}\n`;
    if (shards.length === 0 || bytes >= SHARD_BYTES) {
      const dir = join(work, SHARDS, String(shards.length).padStart(4, "0"));
      rmSync(dir, { recursive: true, force: true });
      privateDirectory(dir);
      privateFile(join(dir, "go-in.jsonl"));
      privateFile(join(dir, "md-in.jsonl"));
      shards.push({ dir, texts: [] });
      bytes = 0;
    }
    const shard = shards[shards.length - 1];
    appendFileSync(join(shard.dir, "go-in.jsonl"), line);
    appendFileSync(
      join(shard.dir, "md-in.jsonl"),
      `${JSON.stringify({ id: text.id, md: text.md ?? null })}\n`
    );
    bytes += Buffer.byteLength(line);
    shard.texts.push({ ...text, md: undefined, updates: undefined });
  }
  return shards;
}

async function readShard(
  shard: Shard,
  tree: string,
  name: string,
  issues: string,
  go: Readonly<Record<string, string>>
): Promise<Map<string, Reading>> {
  const goOut = join(shard.dir, `${name}-go.jsonl`);
  const editing = join(shard.dir, `${name}-engine.jsonl`);
  const readOnly = join(shard.dir, `${name}-engine-readonly.jsonl`);
  const asks = join(shard.dir, `${name}-asks.jsonl`);
  for (const output of [goOut, editing, readOnly, asks]) privateFile(output);
  await run(
    [
      "go",
      "test",
      "./internal/dispatch/readingcensus",
      "-run",
      "^TestReadingCensusDump$",
      "-count=1",
      "-timeout",
      "0",
    ],
    join(tree, ENVOY),
    join(shard.dir, `${name}-go.log`),
    {
      ...go,
      READING_CENSUS_IN: join(shard.dir, "go-in.jsonl"),
      READING_CENSUS_OUT: goOut,
      READING_CENSUS_ISSUES: issues,
    },
    false
  );
  const readings = new Map<string, Reading>();
  for (const line of jsonLines<Reading & { id: string }>(goOut)) {
    const { id, ...reading } = line;
    readings.set(id, reading);
  }
  const input = join(shard.dir, "md-in.jsonl");
  await run(
    ["bun", ENGINE_READER, input, editing],
    tree,
    join(shard.dir, `${name}-engine.log`),
    {},
    false
  );
  await run(
    ["bun", ENGINE_READER, "--read-only", input, readOnly],
    tree,
    join(shard.dir, `${name}-engine-readonly.log`),
    {},
    false
  );
  await run(["bun", ASK_READER, input, asks], tree, join(shard.dir, `${name}-asks.log`), {}, false);
  type EngineLine = { id: string; md?: EngineAnswer; md_readonly?: EngineAnswer };
  for (const line of jsonLines<EngineLine>(editing)) {
    const reading = readings.get(line.id);
    if (reading !== undefined) readings.set(line.id, withEngineReading(reading, "engine", line.md));
  }
  for (const line of jsonLines<EngineLine>(readOnly)) {
    const reading = readings.get(line.id);
    if (reading !== undefined) {
      readings.set(line.id, withEngineReading(reading, "engine read-only", line.md_readonly));
    }
  }
  for (const line of jsonLines<{ id: string; blocks: Reading["gateBlocks"] }>(asks)) {
    const reading = readings.get(line.id);
    if (reading !== undefined) readings.set(line.id, { ...reading, gateBlocks: line.blocks });
  }
  return readings;
}

/** One engine's answer for one text, as reading-change-census-engine.ts writes it: its tree, its
 *  refusal (`err`), or a throw that is no refusal (`unread`), or null where the text has no
 *  Markdown. */
type EngineAnswer = { pm?: PmNode; err?: string; unread?: string } | null;

/** The typed-block step's refusal words, as the engine host matches them (TYPED_REFUSAL,
 *  packages/proof-editor/src/engine-host.ts). */
const TYPED_REFUSAL =
  /^(?:(?:unknown )?typed block |a footnote definition inside a typed block |line \d+: )/;

/**
 * Whether a throw of the engine's parseMarkdown is its refusal of the text, by the rule the engine
 * host answers Go's readers by (refusalOrError, packages/proof-editor/src/engine-host.ts): an error
 * carrying a `kind`, Milkdown's `parserMatchError`, or a plain Error in the typed-block step's
 * refusal words. The host takes the last only from the step that runs before the document is
 * built, which a caller of parseMarkdown cannot tell apart. Any other throw, a TypeError or Bun's
 * RangeError among them, is a defect or a limit of the runtime, and no reading of the text.
 */
export function refused(error: unknown): boolean {
  if (!(error instanceof Error)) return false;
  if ("kind" in error && typeof error.kind === "string") return true;
  if ("code" in error && error.code === "parserMatchError") return true;
  return Object.getPrototypeOf(error) === Error.prototype && TYPED_REFUSAL.test(error.message);
}

/** reading with one engine's answer for its text: the tree, or the engine's refusal as `{error}`,
 *  or, for a throw that is no refusal, the reader named in `unread`. */
export function withEngineReading(
  reading: Reading,
  reader: "engine" | "engine read-only",
  answer: EngineAnswer | undefined
): Reading {
  if (answer === null || answer === undefined) return reading;
  if (answer.unread !== undefined) {
    return { ...reading, unread: { ...reading.unread, [reader]: answer.unread } };
  }
  const value = answer.err !== undefined ? { error: answer.err } : answer.pm;
  return reader === "engine"
    ? { ...reading, engine: value }
    : { ...reading, engineReadOnly: value };
}

// --- the classes ---------------------------------------------------------------------------

const BLOCK_ID = "blockId";

function canonicalAttrs(
  attrs: Record<string, unknown> | undefined
): Record<string, unknown> | undefined {
  if (attrs === undefined) return undefined;
  const keys = Object.keys(attrs)
    .filter((key) => key !== BLOCK_ID && attrs[key] !== null && attrs[key] !== undefined)
    .sort();
  if (keys.length === 0) return undefined;
  const out: Record<string, unknown> = {};
  for (const key of keys) out[key] = attrs[key];
  return out;
}

function canonicalMarks(marks: readonly PmMark[] | undefined): PmMark[] | undefined {
  if (marks === undefined || marks.length === 0) return undefined;
  const canonical = marks.map((mark) => ({
    type: mark.type,
    ...(canonicalAttrs(mark.attrs) === undefined ? {} : { attrs: canonicalAttrs(mark.attrs) }),
  }));
  // pmdoc.FromJSON sorts a node's marks before it compares them, so both sides are sorted here.
  canonical.sort((left, right) => JSON.stringify(left).localeCompare(JSON.stringify(right)));
  return canonical;
}

/** Gives every short body row of every table the cells Parse pads it with, each taking its header
 * cell's alignment, so a reader that pads a short row and one that does not read the table alike.
 * A row holding no cell stays empty. */
function padShortRows(node: PmNode): PmNode {
  const content = node.content?.map(padShortRows);
  if (node.type !== "table" || content === undefined || content.length === 0) {
    return content === undefined ? node : { ...node, content };
  }
  const header = content[0];
  const width = header.content?.length ?? 0;
  const rows = content.map((row, index) => {
    const cells = row.content ?? [];
    if (index === 0 || cells.length === 0 || cells.length >= width) return row;
    const padded = [...cells];
    while (padded.length < width) {
      padded.push({
        type: "table_cell",
        attrs: {
          alignment: header.content?.[padded.length]?.attrs?.alignment ?? null,
          colspan: 1,
          colwidth: null,
          rowspan: 1,
        },
        content: [{ type: "paragraph" }],
      });
    }
    return { ...row, content: padded };
  });
  return { ...node, content: rows };
}

function canonicalNode(node: PmNode): unknown {
  const attrs = canonicalAttrs(node.attrs);
  const marks = canonicalMarks(node.marks);
  return {
    type: node.type,
    ...(node.text === undefined || node.text === "" ? {} : { text: node.text }),
    ...(attrs === undefined ? {} : { attrs }),
    ...(marks === undefined ? {} : { marks }),
    ...(node.content === undefined || node.content.length === 0
      ? {}
      : { content: node.content.map(canonicalNode) }),
  };
}

/** The tree as the comparison sees it: block ids dropped, null attributes dropped, marks sorted,
 * short table rows padded. */
function canonicalTree(node: PmNode): string {
  return JSON.stringify(canonicalNode(padShortRows(node)));
}

/** A tree's blocks without their text and attributes: what its types and nesting are. */
export function shape(node: PmNode | null | undefined): string {
  if (node === null || node === undefined) return "null";
  if (node.type === "text") return "";
  const children = (node.content ?? []).map(shape).filter((child) => child !== "");
  return children.length === 0 ? node.type : `${node.type}(${children.join(",")})`;
}

/** Each ordered list's start, in document order. */
export function listStarts(node: PmNode | null | undefined): number[] {
  const starts: number[] = [];
  const walk = (current: PmNode): void => {
    if (current.type === "ordered_list") starts.push(Number(current.attrs?.order ?? 1));
    for (const child of current.content ?? []) walk(child);
  };
  if (node !== null && node !== undefined) walk(node);
  return starts;
}

function treeOf(value: PmNode | { error: string } | undefined | null): PmNode | null {
  if (value === undefined || value === null || "error" in value) return null;
  return value;
}

/** The trees each tree's readers made of one text, paired by reader. */
function treePairs(base: Reading, corrected: Reading): [PmNode | null, PmNode | null][] {
  return [
    [base.display ?? null, corrected.display ?? null],
    [base.display_latest ?? null, corrected.display_latest ?? null],
    [base.parse?.tree ?? null, corrected.parse?.tree ?? null],
    [base.write?.tree ?? null, corrected.write?.tree ?? null],
    [treeOf(base.engine), treeOf(corrected.engine)],
    [treeOf(base.engineReadOnly), treeOf(corrected.engineReadOnly)],
  ];
}

/** The readers whose readings the census compares, in treePairs' order, then AskGate's. */
export const READERS = [
  "go display",
  "go display latest",
  "go parse",
  "go write",
  "engine",
  "engine read-only",
  "askgate question blocks",
] as const;

export type ReaderName = (typeof READERS)[number];

/**
 * Each tree reader's reading of one text as changedReaders compares it, in treePairs' order: its
 * tree, or, where it drew none, its refusal or its throw, so that two different refusals of one
 * text are a change of that reader too.
 */
function readingKeys(reading: Reading): string[] {
  const tree = (node: PmNode | null | undefined) =>
    node === null || node === undefined ? "null" : canonicalTree(node);
  const parsed = (outcome: Reading["parse"]) =>
    outcome?.refused === undefined ? tree(outcome?.tree) : `refused ${outcome.refused}`;
  const engine = (value: Reading["engine"]) =>
    value !== undefined && "error" in value ? `threw ${value.error}` : tree(value);
  return [
    tree(reading.display),
    tree(reading.display_latest),
    parsed(reading.parse),
    parsed(reading.write),
    engine(reading.engine),
    engine(reading.engineReadOnly),
  ];
}

/** The readers whose reading of one text differs between the two trees, in any way. */
export function changedReaders(base: Reading, corrected: Reading): ReaderName[] {
  const right = readingKeys(corrected);
  const changed: ReaderName[] = readingKeys(base).flatMap((key, index) =>
    key === right[index] ? [] : [READERS[index]]
  );
  if (!same(base.gateBlocks, corrected.gateBlocks)) changed.push("askgate question blocks");
  return changed;
}

/** Whether a TypeScript reader left a reading of the text out in either tree: a reader that gave
 *  no line for it, which an engine's throw is not (it is a reading, `{error}`). */
function typescriptMissing(base: Reading, corrected: Reading): boolean {
  return [base, corrected].some(
    (reading) =>
      reading.engine === undefined ||
      reading.engineReadOnly === undefined ||
      reading.gateBlocks === undefined
  );
}

function same(left: unknown, right: unknown): boolean {
  return JSON.stringify(left ?? null) === JSON.stringify(right ?? null);
}

function topBlocks(tree: PmNode | null | undefined): string[] {
  return (tree?.content ?? []).map((child) => canonicalTree(child));
}

function shownCounts(shown: Reading["shown"]): string {
  const counts = new Map<string, number>();
  for (const one of shown ?? []) {
    const what = one.refused === undefined ? one.ref : `refused ${one.refused}`;
    const key = `${one.code ? "code" : "text"} ${what}`;
    counts.set(key, (counts.get(key) ?? 0) + 1);
  }
  return JSON.stringify([...counts].sort());
}

/**
 * The classes one stored text falls in, from the two trees' readings of it. A reply's class is
 * given by repliedChanged, which reads the text it answers (repliedBlockStanding); a live
 * document's by liveClass.
 */
export function textClasses(
  text: StoredText,
  base: Reading,
  corrected: Reading,
  repliedChanged: boolean
): ReadingClass[] {
  const classes = new Set<ReadingClass>();
  const pairs = treePairs(base, corrected);
  if (pairs.some(([left, right]) => shape(left) !== shape(right)))
    classes.add("block type or nesting");
  if (pairs.some(([left, right]) => !same(listStarts(left), listStarts(right)))) {
    classes.add("list start number");
  }
  if (!same(base.split, corrected.split)) classes.add("block starts or rows");
  if (
    text.source === "document-version" &&
    !same(topBlocks(base.write?.tree), topBlocks(corrected.write?.tree))
  ) {
    classes.add("block starts or rows");
  }
  if (repliedChanged) classes.add("reply whose block is removed or reworded");
  if (shownCounts(base.shown) !== shownCounts(corrected.shown))
    classes.add("reference or mention moved into or out of code");
  // An item's body holds no question block of its own: the ask its reader draws is the decision
  // card itemblocks.Check refuses a write for.
  const card = (reading: Reading) =>
    reading.check?.startsWith("*itemblocks.DecisionBlock") === true;
  if (
    !same(base.asks, corrected.asks) ||
    !same(base.gateBlocks, corrected.gateBlocks) ||
    card(base) !== card(corrected)
  ) {
    classes.add("ask recognized or no longer");
  }
  const refusedBase =
    base.check !== undefined ? base.check !== "ok" : base.write?.refused !== undefined;
  const refusedCorrected =
    corrected.check !== undefined
      ? corrected.check !== "ok"
      : corrected.write?.refused !== undefined;
  if (refusedBase !== refusedCorrected) classes.add("write refused or accepted");
  if (classes.size > 0 && text.source === "document-version") {
    if (text.approved === true) classes.add("approved version");
    if (text.latest !== true) classes.add("earlier version");
  }
  return CLASSES.filter((name) => classes.has(name));
}

/** Where the block a reply answers stands after the change (repliedBlockStanding). */
export type ReplyStanding =
  | "kept"
  | "removed or reworded"
  | "not in the base"
  | "same text removed";

/**
 * Where the block a reply answers stands after the change. A re-index gives each block of the new
 * split the id of the first untaken stored block of its text (itemblocks.Align, rules 1 and 2, by
 * hash), so a block that only changes type keeps its id and its text. The block a reply names is
 * removed or reworded where no block of the change's split has its text hash, and kept where the
 * change's split holds as many blocks of that text as the base's, or more. Where it holds fewer,
 * one at least, a block of the same text was removed, and which of them keeps its id is unknown.
 * Not in the base where no block of the base's split holds the index's hash: the index does not
 * hold that text's current reading, so the change is not what moves it.
 */
export function repliedBlockStanding(
  block: RepliedBlock,
  base: readonly (readonly SplitBlock[])[],
  corrected: readonly (readonly SplitBlock[])[]
): ReplyStanding {
  const count = (splits: readonly (readonly SplitBlock[])[]) =>
    splits.reduce(
      (total, split) => total + split.filter((one) => one.hash === block.hash).length,
      0
    );
  const before = count(base);
  const after = count(corrected);
  if (before === 0) return "not in the base";
  if (after === 0) return "removed or reworded";
  return after < before ? "same text removed" : "kept";
}

/**
 * A paragraph whose text starts with a list marker that cannot interrupt a paragraph (an empty
 * item, or a number other than 1) right after a code block: the block the base reading makes from
 * a list item after indented code. A tree holding one may have read it from such a text, or from
 * the escaped `2\. b`, which reads the same.
 */
export function holdsClassShape(tree: PmNode | null | undefined): boolean {
  // An empty bullet, a number other than 1, or a bullet whose content opens either of them.
  const marker =
    /^(?:[-+*](?:[ \t]*$|[ \t]+(?:[-+*](?:[ \t]|$)|(?!0*1[.)])\d{1,9}[.)](?:[ \t]|$)))|(?!0*1[.)])\d{1,9}[.)](?:[ \t]|$))/u;
  const walk = (node: PmNode): boolean => {
    const children = node.content ?? [];
    for (let index = 1; index < children.length; index++) {
      const before = children[index - 1];
      const block = children[index];
      if (before.type === "code_block" && block.type === "paragraph") {
        const first = block.content?.[0];
        if (first?.type === "text" && marker.test(first.text ?? "")) return true;
      }
    }
    return children.some(walk);
  };
  return tree !== null && tree !== undefined && walk(tree);
}

/**
 * A list item holding, before its last block, a list whose last item holds only an empty
 * paragraph, where the item or that list is spread: the tree the change's writer writes otherwise.
 * Both writers write that empty item as its bare marker; the base's writer puts the item's next
 * block on the line right after it, which reads back with neither spread, and the change's writer
 * writes the blank line that keeps the spread: the item's, or in a typed block in a quote, where
 * the quote's rule gives that blank line to the inner list, the list's. With neither spread both
 * writers write it alike.
 */
export function holdsWriterShape(tree: PmNode | null | undefined): boolean {
  const emptyItem = (item: PmNode | undefined) =>
    item?.type === "list_item" &&
    item.content?.length === 1 &&
    item.content[0].type === "paragraph" &&
    (item.content[0].content?.length ?? 0) === 0;
  const walk = (node: PmNode): boolean => {
    const children = node.content ?? [];
    if (node.type === "list_item") {
      for (const child of children.slice(0, -1)) {
        if (
          (child.type === "bullet_list" || child.type === "ordered_list") &&
          emptyItem(child.content?.at(-1)) &&
          (node.attrs?.spread === true || child.attrs?.spread === true)
        ) {
          return true;
        }
      }
    }
    return children.some(walk);
  };
  return tree !== null && tree !== undefined && walk(tree);
}

/**
 * A live document's standing: in the class where its tree holds a top-level block that the base
 * reading of one of its stored versions makes and the change's reading of that version does not;
 * else bounded where its tree holds the class's shape; else outside it.
 */
export function liveClass(
  tree: PmNode | null | undefined,
  versions: readonly { base: Reading; corrected: Reading }[]
): "actual" | "bound" | "none" {
  if (tree === null || tree === undefined) return "none";
  const blocks = new Set(topBlocks(tree));
  for (const version of versions) {
    const changed = new Set(topBlocks(version.corrected.write?.tree));
    for (const block of topBlocks(version.base.write?.tree)) {
      if (!changed.has(block) && blocks.has(block)) return "actual";
    }
  }
  return holdsClassShape(tree) ? "bound" : "none";
}

// --- the report ----------------------------------------------------------------------------

export interface ClassCount {
  readonly class: ReadingClass;
  /** Distinct texts, by the SHA-256 of their Markdown (a live document by its id). */
  readonly texts: number;
  /** Stored items: versions, comments, messages, ask parts, reasons, descriptions, documents. */
  readonly items: number;
  readonly sources: Readonly<Partial<Record<Source, number>>>;
}

export interface Bound {
  readonly class: ReadingClass;
  readonly bound: number;
  readonly proof: string;
}

export interface Unknown {
  readonly what: string;
  readonly why: string;
  readonly items?: number;
}

export interface CensusReport {
  readonly route: string;
  /** The engine's limits a call in each tree ran under (raiseEngineLimits). */
  readonly engineLimits: string;
  readonly snapshot: Snapshot;
  readonly read: Readonly<Partial<Record<Source, number>>>;
  /** How many texts each reader reads otherwise in the change's tree. */
  readonly readerChanges: Readonly<Partial<Record<ReaderName, number>>>;
  readonly classes: readonly ClassCount[];
  readonly bounds: readonly Bound[];
  /** Live documents whose room tree holds the tree the change's writer writes otherwise
   *  (holdsWriterShape): the next save of each writes it otherwise, whatever its stored text. */
  readonly liveWriterShape: number;
  readonly unknown: readonly Unknown[];
  /** Whether every text of the one snapshot was read by every reader. Rooms' unstored updates and
   *  tabs' unsent edits stay unknown exposure whatever the run, and a bound stays a bound. */
  readonly complete: boolean;
}

export class Tally {
  private readonly texts = new Map<ReadingClass, Set<string>>();
  private readonly items = new Map<ReadingClass, Map<Source, number>>();
  readonly read: Partial<Record<Source, number>> = {};
  liveBound = 0;
  liveWriterShape = 0;
  readonly panics: Partial<Record<Source, number>> = {};
  readonly typescriptMissing: Partial<Record<Source, number>> = {};
  /** The texts a reader did not read in either tree, by source, each counted once, with every
   *  reader that did not read one. */
  readonly unread: Partial<Record<Source, { texts: number; readers: Set<string> }>> = {};
  /** Texts whose display tree holds a `#id` or a short id, which the census does not resolve. */
  readonly unresolved: Partial<Record<Source, number>> = {};
  /** Replies whose block's change is unknown: no block row was read for it, its text was not split
   *  in both trees, no block of the base's split holds its indexed hash, or the change's split
   *  holds fewer blocks of its text than the base's, one at least. */
  readonly replies = { unindexed: 0, unsplit: 0, stale: 0, sameText: 0 };
  readonly readers: Partial<Record<ReaderName, number>> = {};

  /** Counts text where a reader did not read it in either tree, and reports whether one did not:
   *  such a text has no reading to compare, so it is in no class and no reader's count. */
  unreadBy(text: StoredText, base: Reading, corrected: Reading): boolean {
    const readers = [...Object.keys(base.unread ?? {}), ...Object.keys(corrected.unread ?? {})];
    if (readers.length === 0) return false;
    const held = this.unread[text.source] ?? { texts: 0, readers: new Set<string>() };
    held.texts += 1;
    for (const reader of readers) held.readers.add(reader);
    this.unread[text.source] = held;
    return true;
  }

  add(text: StoredText, key: string, classes: readonly ReadingClass[]): void {
    for (const name of classes) {
      if (!this.texts.has(name)) this.texts.set(name, new Set());
      this.texts.get(name)?.add(key);
      const bySource = this.items.get(name) ?? new Map<Source, number>();
      bySource.set(text.source, (bySource.get(text.source) ?? 0) + 1);
      this.items.set(name, bySource);
    }
  }

  counts(): ClassCount[] {
    return CLASSES.map((name) => {
      const sources = Object.fromEntries(this.items.get(name) ?? []) as Partial<
        Record<Source, number>
      >;
      return {
        class: name,
        texts: this.texts.get(name)?.size ?? 0,
        items: Object.values(sources).reduce((total, count) => total + (count ?? 0), 0),
        sources,
      };
    });
  }
}

/** What a document version in no class leaves unknown beside itself. */
const LIVE_UNKNOWN =
  "; a live document is classed against its document's versions, so the class of a live document whose document holds such a version is unknown too";

export function censusReport(snapshot: Snapshot, tally: Tally): CensusReport {
  const unknown: Unknown[] = [
    {
      what: "live documents' unstored updates",
      why: "a room can hold Yjs updates in memory that it has not stored, and no database snapshot holds them",
    },
    {
      what: "tabs' unsent edits",
      why: "a tab can hold edits it made against the base tree and has not sent, and no stored source holds them",
    },
  ];
  for (const [source, count] of Object.entries(tally.panics)) {
    unknown.push({
      what: `${source} texts a reader panicked on`,
      why: `the reader gave no reading, and every other reader's reading of such a text is left out too, so it is in no class and no reader's count${source === "document-version" ? LIVE_UNKNOWN : ""}`,
      items: count,
    });
  }
  for (const [source, count] of Object.entries(tally.typescriptMissing)) {
    unknown.push({
      what: `${source} texts a TypeScript reader gave no reading of`,
      why: `the engine or AskGate's question block reader wrote no line for them in one of the trees, so they are in no class and no reader's count${source === "document-version" ? LIVE_UNKNOWN : ""}`,
      items: count,
    });
  }
  for (const [source, held] of Object.entries(tally.unread)) {
    if (held === undefined) continue;
    unknown.push({
      what: `${source} texts a reader did not read (${[...held.readers].sort().join(", ")})`,
      why: `the reader drew no tree the census can compare: the engine stopped even at its raised limits, threw or is not in the build, Bun's runtime ran out of stack or heap, two calls of one reader answered otherwise, a live document's stored state does not load, or a tree does not encode, none of which is a verdict on the text; every other reader's reading of such a text is left out too, so it is in no class and no reader's count${source === "document-version" ? LIVE_UNKNOWN : ""}`,
      items: held.texts,
    });
  }
  for (const [source, count] of Object.entries(tally.unresolved)) {
    unknown.push({
      what: `${source} texts with a #id or a short id`,
      why: "what one names depends on its document's question map and every item's id, which the census does not read, so a move of such a mention into or out of code is not counted",
      items: count,
    });
  }
  const replies: [number, string, string][] = [
    [
      tally.replies.unindexed,
      "replies whose block has no block row the read found",
      "the block index holds no current row of the block the reply names, so whether the change removes or rewords it is unknown",
    ],
    [
      tally.replies.unsplit,
      "replies whose block's text was not split in both trees",
      "with no split of the text that holds the block, whether the change removes or rewords it is unknown",
    ],
    [
      tally.replies.stale,
      "replies whose block's indexed hash matches no block of the base's split",
      "the block index does not hold the base's reading of that text, so whether the change removes or rewords the block is unknown",
    ],
    [
      tally.replies.sameText,
      "replies whose block's text the change's split holds in fewer blocks than the base's, one at least",
      "a block of the same text was removed, and the re-index gives each block of a text the id of the first untaken stored block of that text (itemblocks.Align), so which block keeps its id is unknown",
    ],
  ];
  for (const [count, what, why] of replies) {
    if (count > 0) unknown.push({ what, why, items: count });
  }
  const bounds: Bound[] =
    tally.liveBound === 0
      ? []
      : [
          {
            class: "live document",
            bound: tally.liveBound,
            proof:
              "each holds the shape the base reading makes from a list item after indented code (holdsClassShape), " +
              "with no stored version whose base reading makes that block; the escaped text reads the same, " +
              "and Dispatch stores no edit's source text, so which of them a base reading made is unknown",
          },
        ];
  return {
    route: "one SELECT in one read-only transaction (censusSql)",
    engineLimits: ENGINE_LIMITS_STATED,
    snapshot,
    read: tally.read,
    readerChanges: tally.readers,
    classes: tally.counts(),
    bounds,
    liveWriterShape: tally.liveWriterShape,
    unknown,
    complete:
      Object.keys(tally.panics).length === 0 &&
      Object.keys(tally.typescriptMissing).length === 0 &&
      Object.keys(tally.unread).length === 0,
  };
}

function printReport(report: CensusReport): void {
  console.log(`route: ${report.route}`);
  console.log(`engine limits: ${report.engineLimits}`);
  console.log(
    `database ${report.snapshot.database}, transaction started ${report.snapshot.transactionStarted}, snapshot ${report.snapshot.snapshot}`
  );
  console.log("Read");
  console.table(report.read);
  console.log("Texts each reader reads otherwise");
  console.table(report.readerChanges);
  console.log("Classes: actual counts");
  console.table(
    report.classes.map((row) => ({
      class: row.class,
      texts: row.texts,
      items: row.items,
      ...row.sources,
    }))
  );
  console.log("Upper bounds");
  console.table(report.bounds);
  console.log(
    `live documents whose tree the change's writer writes otherwise: ${report.liveWriterShape}`
  );
  console.log("Unknown exposure");
  console.table(report.unknown);
  console.log(`complete: ${report.complete}`);
}

// --- the run -------------------------------------------------------------------------------

interface RunOptions {
  readonly printSql: boolean;
  /** A seed file: seed a database of `server`, read it, and hold the report to its expectations. */
  readonly seeded?: string;
  readonly server?: string;
  readonly rows?: string;
  readonly base?: string;
  readonly corrected?: string;
  readonly correctedPatch?: string;
  readonly work: string;
  readonly json: boolean;
}

function parseArguments(argv: readonly string[]): RunOptions {
  const { values } = parseArgs({
    args: [...argv],
    options: {
      "print-sql": { type: "boolean" },
      seeded: { type: "string" },
      server: { type: "string" },
      rows: { type: "string" },
      base: { type: "string" },
      corrected: { type: "string" },
      "corrected-patch": { type: "string" },
      work: { type: "string" },
      json: { type: "boolean" },
    },
    strict: true,
  });
  return {
    printSql: values["print-sql"] === true,
    seeded: values.seeded,
    server: values.server,
    rows: values.rows,
    base: values.base,
    corrected: values.corrected,
    correctedPatch: values["corrected-patch"],
    work: values.work ?? join(tmpdir(), "reading-change-census"),
    json: values.json === true,
  };
}

/**
 * Reads options.rows in both trees and classes every text. Every file that holds stored text, the
 * rows and the work directory's, is removed as the run ends, whether it passed or failed
 * (storedText).
 */
export async function census(options: RunOptions): Promise<CensusReport> {
  if (options.rows === undefined) throw new Error("--rows is required");
  const held = [options.rows];
  for (const path of held) storedText.add(path);
  try {
    const specs = treeSpecs(options);
    for (const name of [TEXTS, ISSUES, SHARDS]) {
      held.push(join(options.work, name));
      storedText.add(join(options.work, name));
    }
    const corpus = readRows(options.rows, options.work);
    const go = goEnvironment();
    const trees: [string, string] = [
      await prepareTree(specs[0], options.work),
      await prepareTree(specs[1], options.work),
    ];
    return await readAndClass(corpus, options.work, trees, go);
  } finally {
    removeStoredText(held);
  }
}

/** Removes each of paths, and forgets it as stored text on disk. */
function removeStoredText(paths: Iterable<string>): void {
  for (const path of [...paths]) {
    rmSync(path, { recursive: true, force: true });
    storedText.delete(path);
  }
}

async function readAndClass(
  corpus: Corpus,
  work: string,
  trees: readonly [string, string],
  go: Readonly<Record<string, string>>
): Promise<CensusReport> {
  const tally = new Tally();
  const splits = new Map<
    string,
    { base: (readonly SplitBlock[])[]; corrected: (readonly SplitBlock[])[] }
  >();
  const versions = new Map<string, { base: Reading; corrected: Reading }[]>();
  const replies: { text: StoredText; key: string; node: string; classes: ReadingClass[] }[] = [];
  const lives: { text: StoredText; tree: PmNode | null }[] = [];
  const keys = new Map<string, string>();
  for (const text of jsonLines<StoredText>(corpus.texts)) {
    keys.set(
      text.id,
      text.md === undefined ? text.id : createHash("sha256").update(text.md).digest("hex")
    );
  }
  for (const shard of writeShards(corpus.texts, work)) {
    const base = await readShard(shard, trees[0], "base", corpus.issues, go);
    const corrected = await readShard(shard, trees[1], "corrected", corpus.issues, go);
    for (const text of shard.texts) {
      tally.read[text.source] = (tally.read[text.source] ?? 0) + 1;
      const left = base.get(text.id);
      const right = corrected.get(text.id);
      if (left === undefined || right === undefined) throw new Error(`no reading of ${text.id}`);
      if (left.panic !== undefined || right.panic !== undefined) {
        tally.panics[text.source] = (tally.panics[text.source] ?? 0) + 1;
        continue;
      }
      if (tally.unreadBy(text, left, right)) continue;
      if (text.source === "live-document") {
        const tree = left.live?.tree;
        if (tree === undefined || right.live?.tree === undefined) {
          tally.unreadBy(text, { unread: { live: "no live tree" } }, right);
          continue;
        }
        lives.push({ text, tree });
        continue;
      }
      if (typescriptMissing(left, right)) {
        tally.typescriptMissing[text.source] = (tally.typescriptMissing[text.source] ?? 0) + 1;
        continue;
      }
      if ((left.unresolved ?? 0) > 0 || (right.unresolved ?? 0) > 0) {
        tally.unresolved[text.source] = (tally.unresolved[text.source] ?? 0) + 1;
      }
      const owner = text.id.startsWith("ask/") ? text.id.split("/").slice(0, 2).join("/") : text.id;
      if (left.split !== undefined && right.split !== undefined) {
        const entry = splits.get(owner) ?? { base: [], corrected: [] };
        entry.base.push(left.split.blocks ?? []);
        entry.corrected.push(right.split.blocks ?? []);
        splits.set(owner, entry);
      }
      if (text.source === "document-version" && text.artifact !== undefined) {
        const list = versions.get(text.artifact) ?? [];
        list.push({ base: left, corrected: right });
        versions.set(text.artifact, list);
      }
      for (const reader of changedReaders(left, right)) {
        tally.readers[reader] = (tally.readers[reader] ?? 0) + 1;
      }
      const classes = textClasses(text, left, right, false);
      if (text.repliesTo !== undefined) {
        replies.push({ text, key: keys.get(text.id) ?? text.id, node: text.repliesTo, classes });
      } else {
        tally.add(text, keys.get(text.id) ?? text.id, classes);
      }
    }
    rmSync(shard.dir, { recursive: true, force: true });
  }
  const replied = new Map(corpus.replied.map((block) => [block.node, block]));
  for (const reply of replies) {
    const block = replied.get(reply.node);
    const owner = block === undefined ? undefined : splits.get(block.owner);
    const standing =
      block === undefined || owner === undefined
        ? undefined
        : repliedBlockStanding(block, owner.base, owner.corrected);
    if (block === undefined) tally.replies.unindexed += 1;
    else if (owner === undefined) tally.replies.unsplit += 1;
    else if (standing === "not in the base") tally.replies.stale += 1;
    else if (standing === "same text removed") tally.replies.sameText += 1;
    tally.add(
      reply.text,
      reply.key,
      standing === "removed or reworded"
        ? [...reply.classes, "reply whose block is removed or reworded"]
        : reply.classes
    );
  }
  for (const live of lives) {
    const standing = liveClass(live.tree, versions.get(live.text.artifact ?? "") ?? []);
    if (standing === "actual") tally.add(live.text, live.text.id, ["live document"]);
    if (standing === "bound") tally.liveBound += 1;
    if (holdsWriterShape(live.tree)) tally.liveWriterShape += 1;
  }
  return censusReport(corpus.snapshot, tally);
}

/** The seed file's expectations: each class's items by source, and each bound. */
interface SeedExpectations {
  readonly expected: Readonly<Partial<Record<ReadingClass, Partial<Record<Source, number>>>>>;
  readonly expected_bounds: Readonly<Partial<Record<ReadingClass, number>>>;
  /** Texts each reader reads otherwise. */
  readonly expected_readers: Readonly<Partial<Record<ReaderName, number>>>;
  /** Live documents whose tree the change's writer writes otherwise (holdsWriterShape). */
  readonly expected_live_writer_shape: number;
}

/** Every way report differs from the seed's expectations, one line each. */
export function seedMismatches(report: CensusReport, seed: SeedExpectations): string[] {
  const mismatches: string[] = [];
  for (const count of report.classes) {
    const want = seed.expected[count.class] ?? {};
    for (const source of SOURCES) {
      const got = count.sources[source] ?? 0;
      if (got !== (want[source] ?? 0)) {
        mismatches.push(`${count.class}, ${source}: counted ${got}, seeded ${want[source] ?? 0}`);
      }
    }
  }
  for (const name of CLASSES) {
    const got = report.bounds.find((bound) => bound.class === name)?.bound ?? 0;
    const want = seed.expected_bounds[name] ?? 0;
    if (got !== want) mismatches.push(`${name}: bounded ${got}, seeded ${want}`);
  }
  for (const reader of READERS) {
    const got = report.readerChanges[reader] ?? 0;
    const want = seed.expected_readers[reader] ?? 0;
    if (got !== want) mismatches.push(`${reader}: reads ${got} texts otherwise, seeded ${want}`);
  }
  if (report.liveWriterShape !== seed.expected_live_writer_shape) {
    mismatches.push(
      `live documents the change's writer writes otherwise: counted ${report.liveWriterShape}, seeded ${seed.expected_live_writer_shape}`
    );
  }
  return mismatches;
}

/**
 * The block index and Yjs state must predate the change, even when this checkout already has it.
 * Seed with the base tree's readers, then reuse that tree for comparison.
 */
async function seededRun(options: RunOptions & { seeded: string }): Promise<number> {
  if (options.server === undefined) throw new Error("--seeded needs --server, a PostgreSQL URL");
  const specs = treeSpecs(options);
  const go = goEnvironment();
  privateDirectory(options.work);
  const database = `reading_census_seed_${process.pid}`;
  const target = new URL(options.server);
  target.pathname = `/${database}`;
  const log = (name: string) => join(options.work, `seeded-${name}.log`);
  const rows = join(options.work, "rows.txt");
  const held = [rows, ...[TEXTS, ISSUES, SHARDS].map((name) => join(options.work, name))];
  for (const path of held) storedText.add(path);
  const baseTree = await prepareTree(specs[0], options.work);
  cpSync(join(REPO, SEEDER), join(baseTree, SEEDER));
  await run(
    ["psql", options.server, "-X", "-q", "-c", `create database ${database}`],
    REPO,
    log("create")
  );
  try {
    await run(
      [
        "go",
        "test",
        "./internal/dispatch/readingcensus",
        "-run",
        "^TestReadingCensusSeed$",
        "-count=1",
      ],
      join(baseTree, ENVOY),
      log("seed"),
      {
        ...go,
        READING_CENSUS_SEED_DSN: target.href,
        READING_CENSUS_SEED_FILE: resolve(options.seeded),
      }
    );
    const sql = join(options.work, "census.sql");
    writeFileSync(sql, censusSql());
    privateFile(rows);
    await run(
      ["psql", target.href, "-X", "-At", "-v", "ON_ERROR_STOP=1", "-f", sql, "-o", rows],
      REPO,
      log("read"),
      { PGOPTIONS: "-c default_transaction_read_only=on" }
    );
    const corpus = readRows(rows, options.work);
    const correctedTree = await prepareTree(specs[1], options.work);
    const report = await readAndClass(corpus, options.work, [baseTree, correctedTree], go);
    if (options.json) console.log(JSON.stringify(report));
    else printReport(report);
    const seed = JSON.parse(readFileSync(options.seeded, "utf8")) as SeedExpectations;
    const mismatches = seedMismatches(report, seed);
    for (const mismatch of mismatches) console.error(`seeded run: ${mismatch}`);
    if (!report.complete)
      console.error("seeded run: the report is incomplete, so the run does not pass");
    return mismatches.length === 0 && report.complete ? 0 : 1;
  } finally {
    removeStoredText(held);
    await run(
      ["psql", options.server, "-X", "-q", "-c", `drop database if exists ${database}`],
      REPO,
      log("drop")
    );
  }
}

async function main(options: RunOptions): Promise<number> {
  if (options.printSql) {
    console.log(censusSql());
    return 0;
  }
  // Every file the run and its children write is their owner's alone, the stored text among them.
  process.umask(0o077);
  for (const [signal, code] of [
    ["SIGINT", 130],
    ["SIGTERM", 143],
  ] as const) {
    process.on(signal, () => {
      // Each child is killed outright, so none writes stored text after it is removed.
      for (const child of children) {
        try {
          process.kill(-child, "SIGKILL");
        } catch {
          // A child that has just exited leaves no group to kill.
        }
      }
      removeStoredText(storedText);
      process.exit(code);
    });
  }
  if (options.seeded !== undefined) return seededRun({ ...options, seeded: options.seeded });
  const report = await census(options);
  if (options.json) console.log(JSON.stringify(report));
  else printReport(report);
  return 0;
}

if (import.meta.main) process.exit(await main(parseArguments(Bun.argv.slice(2))));
