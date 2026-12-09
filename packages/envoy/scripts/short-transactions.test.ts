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
/** A site of the lock-wait plan, as inputs.json names it. */
interface PlannedSite {
  id: string;
  lock: string;
}
/** The inputs `short-transactions.ts inputs` writes, the lock-wait plan among them. */
let inputs: Record<string, unknown> & { lock_waits: { sites: PlannedSite[] } };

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
  /** The run's inputs; by default the ones `inputs` wrote. */
  inputs?: typeof inputs;
}

const R1_STATEMENTS = [
  "insert into search_coverage_window_parts (kind, part) values ($1, $2)",
  "select embeddings_enqueue_window($1, $2, $3, $4)",
  "update embeddings e set embedding = v.embedding::vector from unnest($1) as v(embedding)",
  "insert into artifact_versions (artifact_id) values ($1)",
  "select 1 from artifacts a where a.ref_key > $1 limit $2",
];

/** A wait as the phase records it: reached, held 8 s, answered 200 and completed. */
function wait(site: PlannedSite, waiters: Tx[], reached = "blocked waiter") {
  return {
    id: site.id,
    site: site.id,
    holder: { lock: site.lock, statement: "select pg_advisory_lock($1)", args: ["1"], vxid: "" },
    setup: [],
    request: { method: "POST", path: "/api/v1/artifacts/a/edits", as: "agent" },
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
    completion: { ok: true, detail: "found an event written after the hold", t_us: 0 },
    failures: [],
  };
}

/** Each lock's statement at the head (store.HoldKeys), the try a waiter's session sends. */
const HEAD_STATEMENTS: Record<string, string> = {
  owner: "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold",
  room: "select pg_advisory_lock(hashtext($1))",
  "project-dependencies":
    "select pg_advisory_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))",
  "deployment-dependencies":
    "select pg_advisory_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)",
  rank: "select pg_advisory_lock(hashtext('issue-rank:' || $1))",
  marks: "select pg_advisory_lock($1, hashtext($2::text))",
  "project-documents": "select pg_advisory_lock(hashtext('project-artifacts:' || $1))",
  "agent-documents": "select pg_advisory_lock(hashtext('agent-artifacts:' || $1))",
};

/** sites is the plan's sites; the plan is read once the inputs are written. */
function sites(): PlannedSite[] {
  return inputs.lock_waits.sites;
}

/** site is the plan's site of id. */
function site(id: string): PlannedSite {
  const found = sites().find((candidate) => candidate.id === id);
  if (found === undefined) throw new Error(`the plan holds no site ${id}`);
  return found;
}

/**
 * headTry is the head's waiter of the plan's nth site: one try of its session lock, its own
 * transaction of under 2 s, or none for the cursor, whose pass skips the held row.
 */
function headTry(n: number): Tx | null {
  const planned = sites()[n];
  if (planned === undefined || planned.lock === "cursor") return null;
  return {
    pid: 1000 + n,
    vxid: `5/${10 + n}`,
    from: LOAD_END + (2 + (n % 13) * 2) * S,
    to: LOAD_END + (3.9 + (n % 13) * 2) * S,
    query: HEAD_STATEMENTS[planned.lock] ?? "select 1",
    waitType: "Lock",
  };
}

/** HEAD_TRIES is every site's head waiter, which the default run's samples see. */
function headTries(): Tx[] {
  return sites().flatMap((_, n) => headTry(n) ?? []);
}

/** headWaits is the phase's record of every site at the head's form. */
function headWaits(): Record<string, unknown>[] {
  return sites().map((planned, n) => {
    const waiter = headTry(n);
    return waiter === null ? wait(planned, [], "skipped attempt") : wait(planned, [waiter]);
  });
}

/** writeRun writes a run directory for c and answers its path. */
function writeRun(c: Case): string {
  const dir = join(work, `run-${runs++}`);
  mkdirSync(join(dir, "load"), { recursive: true });
  const transactions = c.transactions ?? headTries();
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
      inputs: c.inputs ?? inputs,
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
      version: 2,
      plan: (c.inputs ?? inputs).lock_waits,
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
      waits: c.waits ?? headWaits(),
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
      transactions: [...headTries(), MEANING],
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
      transactions: [...headTries(), insert],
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
  const others = headTries().filter((tx) => tx.pid !== 1000);
  const result = analyze(
    writeRun({
      transactions: [waiter, ...others],
      waits: headWaits().map((record, n) =>
        n === 0 ? wait(site("edit-owner"), [waiter]) : record
      ),
    }),
    "head"
  );
  expect(result.exit).toBe(1);
  expect(result.failures).toEqual([
    expect.stringMatching(/^an? owner-lock transaction \(pid 501, vxid 5\/10,.*was open at least/),
  ]);
});

test("a transaction waiting past 5 s on a moved lock fails the head though the phase never saw it", () => {
  const waiter: Tx = {
    pid: 801,
    vxid: "11/1",
    from: LOAD_END + 2 * S,
    to: LOAD_END + 8 * S,
    query:
      "select locked_key, legacy_fleet from public.owner_lock('exclusive', $1::text[], $2, $3)",
    waitType: "Lock",
  };
  const result = analyze(writeRun({ transactions: [...headTries(), waiter] }), "head");
  expect(result.exit).toBe(1);
  expect(result.failures).toEqual([
    expect.stringMatching(/^an? owner-lock transaction \(pid 801, vxid 11\/1,.*was open at least/),
  ]);
  expect(result.census.transactions).toEqual([]);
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
    writeRun({ waits: headWaits().filter((record) => record.id !== "suggestion-cursor") }),
    "head"
  );
  expect(noCursor.exit).toBe(1);
  expect(noCursor.failures).toEqual([
    "moved wait suggestion-cursor was not driven: the lock-wait phase holds no record of it",
  ]);
  // A run whose plan leaves a site out is no run of the recipe, whatever it drove.
  const planned = sites().filter((candidate) => candidate.id !== "inbox-read");
  const noInboxRead = analyze(
    writeRun({
      inputs: { ...inputs, lock_waits: { ...inputs.lock_waits, sites: planned } },
      waits: headWaits().filter((record) => record.id !== "inbox-read"),
    }),
    "head"
  );
  expect(noInboxRead.exit).toBe(1);
  expect(noInboxRead.failures).toEqual([
    "the run's inputs name another lock-wait plan than this recipe drives: it leaves out inbox-read",
  ]);
  // A site whose request the server refused reached its lock but drove nothing whole.
  const refused = analyze(
    writeRun({
      waits: headWaits().map((record) =>
        record.id === "ask-create"
          ? {
              ...record,
              answer: { status: 403, code: "FORBIDDEN", sent_us: 0, end_us: 0 },
              completion: { ok: false, detail: "the request was not answered 2xx", t_us: 0 },
            }
          : record
      ),
    }),
    "head"
  );
  expect(refused.exit).toBe(1);
  expect(refused.failures).toEqual([
    "moved wait ask-create was not driven: its request answered 403 FORBIDDEN, not 2xx; its work did not complete: the request was not answered 2xx",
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

/** Each lock's statement at 605c67fb, inside the transaction that waits on it. */
const BASE_STATEMENTS: Record<string, string> = {
  owner: "select locked_key, legacy_fleet from public.owner_lock('exclusive', $1::text[], $2, $3)",
  room: "select pg_advisory_xact_lock(hashtext($1))",
  "project-dependencies":
    "select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))",
  "deployment-dependencies":
    "select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)",
  rank: "select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))",
  marks: "select pg_advisory_xact_lock_shared($1, hashtext($2::text))",
  "project-documents": "select pg_advisory_xact_lock(hashtext('project-artifacts:' || $1))",
  "agent-documents": "select pg_advisory_xact_lock(hashtext('agent-artifacts:' || $1))",
  cursor: "select event_id from suggestion_outcome_cursor for update",
};

/** The baseline's long transactions: each R1 group and each site's waiter past 5 s. */
function baselineTransactions(): Tx[] {
  const groups = R1_STATEMENTS.map((query, n) => ({
    pid: 700 + n,
    vxid: `8/${n}`,
    from: LOAD_START,
    to: LOAD_START + 7 * S,
    query,
  }));
  const waiters = sites().map((planned, n) => ({
    pid: 710 + n,
    vxid: `9/${n}`,
    from: LOAD_END + (1 + (n % 3) * 7) * S,
    to: LOAD_END + (7.5 + (n % 3) * 7) * S,
    query: BASE_STATEMENTS[planned.lock] ?? "select 1",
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
    waits: sites().map((planned, n) => wait(planned, waiters.slice(n, n + 1))),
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
    "moved wait edit-room: no transaction that waited on the holder was both seen open past 5 s in the samples and confirmed long by R3 (1 seen past 5 s, 0 confirmed by R3)",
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
