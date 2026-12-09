// packages/envoy/scripts/short-transactions.test.ts
//
// The analysis of the transaction recipe (short-transactions.ts analyze) judges a run directory
// against the head's expectation or the baseline's. Each case writes a run directory as a drive
// writes it - the samples, the load's summary, pg_stat_statements, R3's verdict and the lock-wait
// phase's record - with one fact changed, and runs the analysis as the drive runs it, as a
// process. A long transaction of an R1 group or of a moved lock wait fails the head, and one of
// any other path goes into the census and fails nothing; incomplete observation, a run R3's span
// does not hold, and a target the run did not drive fail whatever else the run shows.
import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { gzipSync } from "node:zlib";

const SCRIPT = join(import.meta.dir, "short-transactions.ts");

let work: string;
let runs = 0;
/** The inputs `short-transactions.ts inputs` writes, the lock-wait plan among them. */
let inputs: Record<string, unknown> & { lock_waits: { waits: string[] } };

beforeAll(() => {
  work = mkdtempSync(join(tmpdir(), "short-transactions-"));
  const zero = "0".repeat(64);
  const made = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "inputs",
    "--rate",
    "edit=1,upload=0,search=0,coverage=0,inbox=0,inbox-read=0",
    "--fixture-fingerprint",
    zero,
    "--loadgen-sha256",
    zero,
    "--stub-port",
    "18443",
    "--query-vectors-sha256",
    zero,
    "--recipe-sha256",
    zero,
    "--r3-reader-sha256",
    zero,
  ]);
  expect(made.exitCode).toBe(0);
  // The cases' load runs a second, which the analysis holds it to; the inputs refuse under 600.
  inputs = { ...JSON.parse(made.stdout.toString()), duration_s: 1 };
});

afterAll(() => {
  rmSync(work, { recursive: true, force: true });
});

/** Microseconds since the epoch of the case's first sample; every time is an offset from it. */
const T0 = 1_800_000_000_000_000;
const S = 1_000_000;
const LOAD_START = T0 + 0.3 * S;
const LOAD_END = T0 + 1.3 * S;
const LOCK_END = T0 + 30 * S;
const WINDOW_END = LOCK_END + 1 * S;
const BACKEND_START = T0 - 60 * S;

/** A transaction the samples see: its backend, its vxid, the span it holds it and its statement. */
interface Tx {
  pid: number;
  vxid: string;
  from: number;
  to: number;
  query: string;
  waitType?: string;
  application?: string;
}

/** R3's long-transaction record, as longtx.Transaction marshals it. */
interface R3Record {
  Source: string;
  Process: string;
  Tx: string;
  Path: string;
  Application: string;
  PID: number;
  VXID: string;
  AgeMs: number;
  Ended: boolean;
  LengthMs: number;
  LengthMinMs: number;
  Closed: boolean;
}

/** r3Of is R3's record of tx confirmed long at ageMs. */
function r3Of(tx: Tx, ageMs = 5100): R3Record {
  return {
    Source: "measured.log",
    Process: "p1",
    Tx: `${tx.pid}@${BACKEND_START}#${tx.vxid}`,
    Path: "dispatch/somewhere",
    Application: "",
    PID: tx.pid,
    VXID: tx.vxid,
    AgeMs: ageMs,
    Ended: true,
    LengthMs: ageMs,
    LengthMinMs: ageMs,
    Closed: false,
  };
}

const LOCK_HOLD = { holder: 900, watch: 901 };

/** What a case changes of the run that passes the head's expectation. */
interface Case {
  transactions?: Tx[];
  r3?: Partial<{
    From: string;
    To: string;
    Transactions: R3Record[];
    Coverage: Record<string, unknown>[];
    Gaps: Record<string, unknown>[];
  }>;
  /** pg_stat_statements' rows; by default a call of each R1 group's statement. */
  statements?: { calls: number; max_exec_time: number; query: string }[];
  /** The lock-wait phase's waits by id; by default each driven, at the head's form. */
  waits?: Record<string, unknown>[];
}

const R1_STATEMENTS = [
  "insert into search_coverage_window_parts (kind, part) values ($1, $2)",
  "select embeddings_enqueue_window($1, $2, $3, $4)",
  "update embeddings e set embedding = v.embedding::vector from unnest($1) as v(embedding)",
  "insert into artifact_versions (artifact_id) values ($1)",
  "select 1 from artifacts a where a.ref_key > $1 limit $2",
];

/** A wait as the phase records it: reached, held 8 s, answered 200 and completed. */
function wait(id: string, waiters: Tx[], reached = "blocked waiter") {
  return {
    id,
    title: id,
    holder: { statement: "select pg_advisory_lock($1)", args: [1], vxid: "" },
    request: { method: "POST", path: "/api/v1/artifacts/a/edits", target: "K-1", from_revision: 3 },
    marks: [],
    reached: { how: reached, t_us: LOAD_END + 2 * S, mono_ms: 2000 },
    held_ms: 8000,
    cursor_calls: null,
    waiters: waiters.map((tx) => ({
      pid: tx.pid,
      backend_start_us: BACKEND_START,
      vxid: tx.vxid,
      application_name: "",
      wait_event: "Lock:advisory",
      query: tx.query,
      first_us: tx.from,
      last_us: tx.to,
      sightings: 10,
    })),
    polls: 100,
    answer: { status: 200, sent_us: LOAD_END + S, end_us: LOAD_END + 12 * S },
    completion: { ok: true, detail: "the document holds revision 4, the edit wrote 4", t_us: 0 },
    failures: [],
  };
}

/** The head's waiters: each try of a session lock, its own transaction of under 2 s. */
const OWNER_TRIES: Tx[] = [0, 1, 2].map((n) => ({
  pid: 501,
  vxid: `5/${10 + n}`,
  from: LOAD_END + (2 + 2 * n) * S,
  to: LOAD_END + (3.9 + 2 * n) * S,
  query: "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold",
  waitType: "Lock",
}));
const ROOM_TRIES: Tx[] = [0, 1, 2].map((n) => ({
  pid: 502,
  vxid: `6/${10 + n}`,
  from: LOAD_END + (12 + 2 * n) * S,
  to: LOAD_END + (13.9 + 2 * n) * S,
  query: "select pg_advisory_lock(hashtext($1))",
  waitType: "Lock",
}));

/** writeRun writes a run directory for c and answers its path. */
function writeRun(c: Case): string {
  const dir = join(work, `run-${runs++}`);
  mkdirSync(join(dir, "load"), { recursive: true });
  const transactions = c.transactions ?? [...OWNER_TRIES, ...ROOM_TRIES];
  const columns = [
    "pid",
    "backend_type",
    "application_name",
    "state",
    "xact_start_us",
    "query_start_us",
    "state_change_us",
    "backend_start_us",
    "vxid",
    "wait_event_type",
    "wait_event",
    "backend_xid",
    "migration_lock",
    "cpu_ticks",
  ];
  const lines: unknown[] = [{ type: "header", version: 3, columns, clock_ticks: null }];
  for (const tx of transactions) {
    lines.push({ type: "text", key: `${tx.pid}:${BACKEND_START}:${tx.from}`, query: tx.query });
  }
  for (let t = T0; t <= WINDOW_END + 2 * S; t += 50_000) {
    const rows = transactions
      .filter((tx) => tx.from <= t && t <= tx.to)
      .map((tx) => [
        tx.pid,
        "client backend",
        tx.application ?? "",
        "active",
        tx.from,
        tx.from,
        tx.from,
        BACKEND_START,
        tx.vxid,
        tx.waitType ?? "",
        tx.waitType === undefined ? "" : "advisory",
        "",
        false,
        null,
      ]);
    lines.push({ type: "sample", t_us: t, rows });
  }
  writeFileSync(
    join(dir, "samples.ndjson.gz"),
    gzipSync(lines.map((line) => `${JSON.stringify(line)}\n`).join(""))
  );
  writeFileSync(
    join(dir, "run.json"),
    JSON.stringify({
      server_commit: "f".repeat(40),
      boot1_start_us: T0,
      window_start_us: T0 + 0.2 * S,
      load_start_us: LOAD_START,
      load_end_us: LOAD_END,
      lock_waits_start_us: LOAD_END,
      lock_waits_end_us: LOCK_END,
      tail_s: 1,
      logs: { boot1: "logs/boot1.log", measured: "logs/measured.log", stub: "logs/stub.log" },
      inputs,
    })
  );
  writeFileSync(
    join(dir, "load", "summary.json"),
    JSON.stringify({
      load_start_us: LOAD_START,
      load_end_us: LOAD_END,
      kinds: { edit: { sent: 1, ok: 1, transport_errors: 0, statuses: { "200": 1 } } },
    })
  );
  writeFileSync(
    join(dir, "statements.json"),
    JSON.stringify(
      c.statements ?? R1_STATEMENTS.map((query) => ({ calls: 3, max_exec_time: 40, query }))
    )
  );
  const r3 = {
    From: new Date((T0 + 0.25 * S) / 1000).toISOString(),
    To: new Date((WINDOW_END + S) / 1000).toISOString(),
    Records: [],
    Transactions: [],
    Coverage: [],
    Gaps: [],
    Processes: [],
    Acknowledgements: 8,
    ...c.r3,
  };
  const pass = r3.Transactions.length === 0 && r3.Coverage.length === 0 && r3.Gaps.length === 0;
  writeFileSync(join(dir, "r3.json"), JSON.stringify({ ...r3, Pass: pass }));
  writeFileSync(join(dir, "r3.status"), pass ? "0\n" : "1\n");
  writeFileSync(
    join(dir, "lock-waits.json"),
    JSON.stringify({
      version: 1,
      plan: inputs.lock_waits,
      database: "st_run",
      started_us: LOAD_END,
      ended_us: LOCK_END,
      sessions: [
        {
          role: "holder",
          pid: LOCK_HOLD.holder,
          backend_start_us: BACKEND_START,
          application_name: "short-transactions-holder",
        },
        {
          role: "watch",
          pid: LOCK_HOLD.watch,
          backend_start_us: BACKEND_START,
          application_name: "short-transactions-watch",
        },
      ],
      document: { key: "K-1", artifact_id: "a" },
      waits: c.waits ?? [
        wait("owner-lock", OWNER_TRIES),
        wait("room-lock", ROOM_TRIES),
        wait("suggestion-cursor", [], "skipped attempt"),
      ],
      failures: [],
    })
  );
  return dir;
}

/** analyze runs the analysis of dir as the drive runs it, and answers its exit and its record. */
function analyze(
  dir: string,
  expectation: "head" | "baseline",
  ...flags: string[]
): {
  exit: number | null;
  failures: string[];
  census: { transactions: Record<string, unknown>[] };
  notes: string[];
} {
  const run = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "analyze",
    "--run",
    dir,
    "--expect",
    expectation,
    ...flags,
  ]);
  const analysis = JSON.parse(readFileSync(join(dir, "analysis.json"), "utf8"));
  return { exit: run.exitCode, ...analysis };
}

const MEANING: Tx = {
  pid: 601,
  vxid: "7/1",
  from: LOAD_END + 3 * S,
  to: LOAD_END + 10 * S,
  query: "with q as (select 1) select id from embeddings order by embedding <=> $1 limit 20",
};

test("a run of the head's expectation with every target within 5 s and full coverage passes", () => {
  const result = analyze(writeRun({}), "head");
  expect(result.failures).toEqual([]);
  expect(result.exit).toBe(0);
});

test("an unrelated path's confirmed long transaction goes into the census and fails nothing", () => {
  const result = analyze(
    writeRun({
      transactions: [...OWNER_TRIES, ...ROOM_TRIES, MEANING],
      r3: { Transactions: [r3Of(MEANING, 7000)] },
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
  expect(result.exit).toBe(0);
  expect(result.census.transactions).toEqual([
    expect.objectContaining({
      path: "meaning-search",
      pid: 601,
      vxid: "7/1",
      sampled: "over 5 s",
      r3: expect.objectContaining({ tx: `601@${BACKEND_START}#7/1`, age_ms: 7000 }),
    }),
  ]);
});

test("a long transaction of an R1 group fails the head, in the samples and in R3", () => {
  const insert: Tx = {
    ...MEANING,
    query: "insert into artifact_versions (artifact_id) values ($1)",
  };
  const result = analyze(
    writeRun({
      transactions: [...OWNER_TRIES, ...ROOM_TRIES, insert],
      r3: { Transactions: [r3Of(insert, 7000)] },
    }),
    "head"
  );
  expect(result.exit).toBe(1);
  expect(result.failures).toEqual([
    expect.stringMatching(
      /^a version-insert transaction \(pid 601, vxid 7\/1, .*was open at least/
    ),
    `R3 confirmed a version-insert transaction long: 601@${BACKEND_START}#7/1, 7000 ms`,
  ]);
  expect(result.census.transactions).toEqual([]);
});

test("a waiter the holder kept past 5 s inside its transaction fails the head's moved wait", () => {
  const waiter: Tx = {
    pid: 501,
    vxid: "5/10",
    from: LOAD_END + 2 * S,
    to: LOAD_END + 10 * S,
    query: "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold",
    waitType: "Lock",
  };
  const result = analyze(
    writeRun({
      transactions: [waiter, ...ROOM_TRIES],
      waits: [
        wait("owner-lock", [waiter]),
        wait("room-lock", ROOM_TRIES),
        wait("suggestion-cursor", [], "skipped attempt"),
      ],
    }),
    "head"
  );
  expect(result.exit).toBe(1);
  expect(result.failures).toEqual([
    expect.stringMatching(/^an? owner-lock transaction \(pid 501, vxid 5\/10,.*was open at least/),
  ]);
});

test("an R3 coverage record fails the head whatever path it names", () => {
  const result = analyze(
    writeRun({ r3: { Coverage: [{ Kind: "coverage", Reason: "late read", Tx: "601@1#7/1" }] } }),
    "head"
  );
  expect(result.exit).toBe(1);
  expect(result.failures).toEqual([
    "R3 reports 1 coverage records, observation it left incomplete: late read (601@1#7/1)",
  ]);
});

test("an export whose coverage does not hold the run fails the head", () => {
  const gap = writeRun({
    r3: { Gaps: [{ Process: "p1", From: "a", To: "b", Reason: "no coverage record" }] },
  });
  const gapResult = analyze(gap, "head");
  expect(gapResult.exit).toBe(1);
  expect(gapResult.failures).toEqual([
    "R3's coverage does not hold its span: p1 a to b: no coverage record",
  ]);
  const late = analyze(
    writeRun({ r3: { From: new Date((LOAD_START + S) / 1000).toISOString() } }),
    "head"
  );
  expect(late.exit).toBe(1);
  expect(late.failures).toEqual([expect.stringMatching(/^R3 judged .* which does not hold/)]);
});

test("a target the run did not drive fails the head", () => {
  const noCursor = analyze(
    writeRun({ waits: [wait("owner-lock", OWNER_TRIES), wait("room-lock", ROOM_TRIES)] }),
    "head"
  );
  expect(noCursor.exit).toBe(1);
  expect(noCursor.failures).toEqual([
    "moved wait suggestion-cursor was not driven: the lock-wait phase holds no record of it",
  ]);
  // The recount's statement never ran: the edit's 2xx alone is no evidence of its work.
  const noRecount = analyze(
    writeRun({
      statements: R1_STATEMENTS.slice(1).map((query) => ({ calls: 3, max_exec_time: 40, query })),
    }),
    "head"
  );
  expect(noRecount.exit).toBe(1);
  expect(noRecount.failures).toEqual([
    "R1 group recount shows no evidence that the run drove its work: no sampled transaction, no call of its statements and no log line of it",
  ]);
});

/** The baseline's long transactions: each R1 group and each moved wait's waiter past 5 s. */
function baselineTransactions(): Tx[] {
  const groups = R1_STATEMENTS.map((query, n) => ({
    pid: 700 + n,
    vxid: `8/${n}`,
    from: LOAD_START,
    to: LOAD_START + 7 * S,
    query,
  }));
  const waiters = ["owner_lock", "room", "cursor"].map((_, n) => ({
    pid: 710 + n,
    vxid: `9/${n}`,
    from: LOAD_END + (1 + 9 * n) * S,
    to: LOAD_END + (8 + 9 * n) * S,
    query: "select 1",
    waitType: "Lock",
  }));
  return [...groups, ...waiters];
}

function baselineRun(confirmed: (tx: Tx) => boolean): string {
  const transactions = baselineTransactions();
  const waiters = transactions.slice(R1_STATEMENTS.length);
  return writeRun({
    transactions,
    r3: { Transactions: transactions.filter(confirmed).map((tx) => r3Of(tx, 7000)) },
    waits: ["owner-lock", "room-lock", "suggestion-cursor"].map((id, n) =>
      wait(id, waiters.slice(n, n + 1))
    ),
  });
}

test("the base reproduces each R1 group and moved wait, seen past 5 s and confirmed by R3", () => {
  const result = analyze(
    baselineRun(() => true),
    "baseline"
  );
  expect(result.failures).toEqual([]);
  expect(result.exit).toBe(0);
  // A long transaction the samples see but R3 does not confirm is no reproduction.
  const unconfirmed = analyze(
    baselineRun((tx) => tx.pid !== 703 && tx.pid !== 711),
    "baseline"
  );
  expect(unconfirmed.exit).toBe(1);
  expect(unconfirmed.failures).toEqual([
    "R1 group version-insert: 1 transactions held one vxid across more than 5 s of samples, and R3 confirmed none of them long",
    "moved wait room-lock: no transaction that waited on the holder was both seen open past 5 s in the samples and confirmed long by R3 (1 seen past 5 s, 0 confirmed by R3)",
  ]);
});

test("a group the base accepts through the commit that removed its cause must not reproduce there", () => {
  const commit = "a".repeat(40);
  const reproduces = analyze(
    baselineRun(() => true),
    "baseline",
    "--historical-fixes",
    `recount=${commit}`
  );
  expect(reproduces.exit).toBe(1);
  expect(reproduces.failures).toEqual([
    `R1 group recount has 1 transactions open past 5 s here, so ${commit}, which --historical-fixes names, did not remove its cause before this build`,
  ]);
});
