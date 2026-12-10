// packages/envoy/scripts/short-transactions.test.ts
//
// The analysis of the transaction recipe (short-transactions.ts analyze) judges a run directory
// against the head's expectation or the baseline's. Each case writes a run directory as a drive
// writes it - the samples, the load's summary, pg_stat_statements, R3's verdict and the lock-wait
// phase's record - with one fact changed, and runs the analysis as the drive runs it, as a
// process. A long transaction of an R1 group or of a moved lock wait fails the head, and one of
// any other path goes into the census and fails nothing; incomplete observation, a run R3's span
// does not hold, and a target the run did not drive fail whatever else the run shows.
// R1, R2 and R3 are the requirements of dispatch://LINUX-2878/spec, as short-transactions.ts
// names them: R1's groups, R2's 5 s bound and R3's long-transaction log.
import { afterAll, beforeAll, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { gunzipSync, gzipSync } from "node:zlib";
import {
  browserParagraphUpdate,
  changedWindowMarkdown,
  fillsSettled,
  SampleOutput,
} from "./short-transactions";

const SCRIPT = join(import.meta.dir, "short-transactions.ts");

let work: string;
let runs = 0;
/** The file --production-io names and the base run --compared-run names, under work. */
let PRODUCTION_IO: string;
let BASE_RUN: string;
/** A site of the lock-wait plan, as inputs.json names it. */
interface PlannedSite {
  id: string;
  lock: string;
  expected_answer?: { status: number; wait_ms: number; reason: string };
  contention?: { release_after_ms: number; deadline_ms: number; reason: string };
  base_bound?: { bound_ms: number; bound: string };
}
/** The inputs `short-transactions.ts inputs` writes, the lock-wait plan among them. */
let inputs: Record<string, unknown> & {
  lock_waits: { sites: PlannedSite[]; not_driven: { id: string; reason: string }[] };
};

beforeAll(() => {
  work = mkdtempSync(join(tmpdir(), "short-transactions-"));
  PRODUCTION_IO = join(work, "production-io.json");
  BASE_RUN = join(work, "base-run");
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
  // The cases' loads run ten seconds cold and one measured, which the analysis holds them to; the
  // inputs refuse under 60 and 600.
  inputs = { ...JSON.parse(made.stdout.toString()), cold_s: 10, duration_s: 1 };
  // Production's pair of reads of the embedding commit, as the parent recorded them from INFRA's
  // reads 2 and 3 (dispatch://LINUX-2878/comment/80a49377-ff14-4b03-b970-108b1cc8fd38), and the
  // base run a head run is compared with.
  writeFileSync(PRODUCTION_IO, JSON.stringify(PRODUCTION_READS));
  writeBaseRun(BASE_RUN, inputs, RESOURCES);
});

afterAll(() => {
  rmSync(work, { recursive: true, force: true });
});

/** Microseconds since the epoch of the case's first sample; every time is an offset from it. */
const T0 = 1_800_000_000_000_000;
const S = 1_000_000;
/** The measured boot, the cold phase's load, then the measured window's load. */
const WINDOW_START = T0 + 0.2 * S;
const COLD_LOAD_START = T0 + 0.3 * S;
const COLD_LOAD_END = COLD_LOAD_START + 10 * S;
const LOAD_START = COLD_LOAD_END + 0.1 * S;
const LOAD_END = LOAD_START + 1 * S;
const LOCK_END = LOAD_END + 28.7 * S;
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

const LOCK_HOLD = { holder: 900, watch: 901, stage: 902 };
/** The first of the three sessions the drive reads shared_buffers' state with (st_cache_state). */
const CACHE_STATE_PID = 903;

/** One row of a pg_stat_statements snapshot, as the drive writes it. */
interface StatementRow {
  queryid?: string;
  userid?: string;
  dbid?: string;
  toplevel?: boolean;
  stats_since?: string;
  calls: number;
  rows?: number;
  total_exec_time?: number;
  max_exec_time: number;
  shared_blks_hit?: number;
  shared_blks_read?: number;
  shared_blk_read_time?: number;
  query: string;
}

/** The embedding commit's statement, whose reads give a window's time per block read. */
const COMMIT =
  "update embeddings e set embedding = v.embedding::vector from unnest($1) as v(embedding)";

/** commitRow is the embedding commit's entry with these counters. */
function commitRow(calls: number, rows: number, read: number, readMs: number): StatementRow {
  return {
    queryid: "2",
    calls,
    rows,
    total_exec_time: readMs * 2,
    max_exec_time: 40,
    shared_blks_hit: read * 3,
    shared_blks_read: read,
    shared_blk_read_time: readMs,
    query: COMMIT,
  };
}

/**
 * The embedding commit's entry at the measured window's start and at its end by default: 30
 * blocks read in 25 ms between them, 0.833 ms a block, slower than production's 0.687.
 */
const COMMIT_START = commitRow(1, 2, 10, 5);
const COMMIT_END = commitRow(3, 6, 40, 30);

/** Production's reads 2 and 3 of the embedding commit, as the parent's file holds them. */
const PRODUCTION_READS = {
  read2: {
    at: "2026-12-09T22:11:22.286632Z",
    queryid: "1076902919272012289",
    userid: 16566,
    dbid: 16565,
    toplevel: true,
    stats_since: "2026-10-28T11:18:30.024579Z",
    calls: 423579,
    rows: 12942320,
    total_exec_time_ms: "730704461.2684022",
    shared_blks_hit: 21824729977,
    shared_blks_read: 1241834962,
    shared_blk_read_time_ms: "619005162.1640648",
  },
  read3: {
    at: "2026-12-09T22:21:24.963513Z",
    queryid: "1076902919272012289",
    userid: 16566,
    dbid: 16565,
    toplevel: true,
    stats_since: "2026-10-28T11:18:30.024579Z",
    calls: 423617,
    rows: 12945431,
    total_exec_time_ms: "731653775.2959871",
    shared_blks_hit: 21830392265,
    shared_blks_read: 1243038089,
    shared_blk_read_time_ms: "619831680.0116868",
  },
  sources: ["dispatch://LINUX-2878/comment/80a49377-ff14-4b03-b970-108b1cc8fd38"],
};
/** Production's time per block read over that pair: 826,517.85 ms over 1,203,127 blocks. */
const PRODUCTION_MS_PER_READ = (619831680.0116868 - 619005162.1640648) / (1243038089 - 1241834962);

/** What the drive ran on, which a compared base run must share. */
const RESOURCES = {
  processors_online: "16",
  cgroup: { cpu_max: "400000 100000", memory_max: "25769803776" },
  downward_api: { limits_cpu: "", limits_memory: "" },
  gomaxprocs_environment: "",
};
const SETTINGS = {
  shared_buffers: "8000kB",
  shared_buffers_bytes: 8192 * 1000,
  track_io_timing: "on",
};

/** writeShared writes the files a compared run must share with the run it is compared with. */
function writeShared(dir: string, runInputs: unknown, resources: unknown): void {
  writeFileSync(join(dir, "inputs.json"), JSON.stringify(runInputs));
  writeFileSync(join(dir, "resources.json"), JSON.stringify(resources));
  writeFileSync(join(dir, "postgres-settings.json"), JSON.stringify(SETTINGS));
}

/**
 * writeBaseRun writes a base run's shared files and its analysis' cache pressure into dir: by
 * default a share of 0.6 and a valid pair of reads of the embedding commit.
 */
function writeBaseRun(
  dir: string,
  runInputs: unknown,
  resources: unknown,
  pressure: { share?: number | null; validPair?: boolean } = {}
): void {
  mkdirSync(dir, { recursive: true });
  writeShared(dir, runInputs, resources);
  writeFileSync(
    join(dir, "analysis.json"),
    JSON.stringify({
      pressure: {
        measured_window: {
          read_share: {
            read_share: pressure.share === undefined ? 0.6 : pressure.share,
            accesses: 1000,
          },
        },
        time_per_block_read: { measured_window: { valid: pressure.validPair ?? true } },
      },
    })
  );
}

/** R3's verdict over one span, as the reader writes it; a case gives what it changes. */
type R3Case = Partial<{
  From: string;
  To: string;
  Transactions: R3Record[];
  Coverage: Record<string, unknown>[];
  Gaps: Record<string, unknown>[];
}>;

/** What a case changes of the run that passes the head's expectation. */
interface Case {
  transactions?: Tx[];
  /** The measured load's end in run.json, LOCK_END by default: it runs on through the lock-wait phase. */
  loadEndUs?: number;
  /** The lock-wait phase's start in run.json, LOAD_END by default (inside the measured load). */
  lockStartUs?: number;
  /** R3's reading of the measured window (r3.json). */
  r3?: R3Case;
  /** R3's reading of the cold phase (r3-cold.json). */
  r3Cold?: R3Case;
  /**
   * pg_stat_statements' rows over the whole window (statements.json); by default a call of each
   * R1 group's statement, all in the measured window, and the embedding commit's COMMIT_END. The
   * read at the measured window's start defaults to COMMIT_START, and the one at the measured
   * load's end to the whole window's rows.
   */
  statements?: StatementRow[];
  measuredStartStatements?: StatementRow[];
  measuredEndStatements?: StatementRow[];
  /**
   * embeddings_cosine's blocks read and found in the buffer cache over the measured window (600
   * and 400 by default, a share of 0.6), and its size (three times shared_buffers by default).
   */
  indexAccesses?: { read: number; hit: number };
  indexBytes?: number;
  /** PostgreSQL's settings as the drive read them; by default SETTINGS. */
  settings?: Record<string, unknown>;
  /** The lock-wait phase's waits by id; by default each driven, at the head's form. */
  waits?: Record<string, unknown>[];
  /** The run's inputs; by default the ones `inputs` wrote. */
  inputs?: typeof inputs;
  /** A cold case's run (short-transactions.sh cold-case) in place of a drive's. */
  coldCase?: ColdCase;
}

/**
 * ColdCase shapes a cold case's run: PostgreSQL stops inside the measured load (COLD_STOP), its
 * postmaster has exited 0.1 s later and starts again at COLD_START, and Dispatch reconnects at
 * COLD_RECONNECT. No sample is taken while it is down; the sampler records errors there. A record
 * given null is left out of the run directory.
 */
interface ColdCase {
  case: "restart" | "failover";
  residency?: Record<string, unknown> | null;
  recovery?: readonly string[] | null;
  reconnectedUs?: number | null;
  requests?: Record<string, unknown>[];
  /** pg_stat_statements before the stop; by default the window's first read's rows. */
  beforeStopStatements?: readonly StatementRow[];
  primedCalls?: number;
  embedderResumedUs?: number;
}

const COLD_STOP = LOAD_START + 0.3 * S;
const COLD_STOPPED = COLD_STOP + 0.1 * S;
const COLD_START = COLD_STOP + 0.4 * S;
const COLD_STATEMENTS = COLD_START + 0.05 * S;
const COLD_RECONNECT = COLD_START + 0.2 * S;

/** The page-cache hint's record as page-cache writes it: every file hinted and measured. */
const RESIDENCY = {
  applied: true,
  database: {
    files: 12,
    pages: 4000,
    resident_before: 3900,
    resident_after: 3,
    unmeasured_files: 0,
  },
  cluster: {
    files: 40,
    pages: 9000,
    resident_before: 8000,
    resident_after: 9,
    unmeasured_files: 0,
  },
};

/** The new start's log lines after each stop. */
const RECOVERY = {
  failover: [
    "2027-01-15 08:00:11.000 UTC [10] LOG:  database system was interrupted; last known up at 2027-01-15 08:00:01 UTC",
    "2027-01-15 08:00:11.000 UTC [10] LOG:  database system was not properly shut down; automatic recovery in progress",
    "2027-01-15 08:00:11.000 UTC [10] LOG:  redo starts at 0/1A000028",
    "2027-01-15 08:00:11.050 UTC [10] LOG:  redo done at 0/1A2000F0",
  ],
  restart: [
    "2027-01-15 08:00:11.000 UTC [10] LOG:  database system was shut down at 2027-01-15 08:00:10 UTC",
  ],
};

const R1_STATEMENTS = [
  "insert into search_coverage_window_parts (kind, part) values ($1, $2)",
  "select embeddings_enqueue_window($1, $2, $3, $4)",
  "update embeddings e set embedding = v.embedding::vector from unnest($1) as v(embedding)",
  "insert into artifact_versions (artifact_id) values ($1)",
  "select 1 from artifacts a where a.ref_key > $1 limit $2",
];

/**
 * The contention sampler's record of a drive: each waiter's request of the held advisory key (or,
 * on the cursor and a claim, of the holder's transaction), and its first write after it under that
 * key, in another virtualtransaction ("separate", the head's form) or the same one ("shared", the
 * base's form). A claim's write is its committed claim row (claimOf).
 */
function contentionOf(site: PlannedSite, waiters: Tx[], pairing: "separate" | "shared") {
  const cursor = site.lock === "cursor" || site.lock === "claim";
  return {
    samples: 600,
    first_us: LOAD_END + 0.5 * S,
    last_us: LOAD_END + 28.5 * S,
    max_gap_ms: 50,
    requests: waiters.map((tx) => ({
      pid: tx.pid,
      backend_start_us: BACKEND_START,
      vxid: tx.vxid,
      locktype: cursor ? "transactionid" : "advisory",
      mode: cursor ? "ShareLock" : "ExclusiveLock",
      classid: cursor ? null : 1,
      objid: cursor ? null : 2,
      objsubid: cursor ? null : 1,
      application_name: "",
      first_us: tx.from,
      last_us: tx.to,
      sightings: 10,
    })),
    writes: waiters.map((tx) => ({
      at_us: tx.to + 0.05 * S,
      pid: tx.pid,
      backend_start_us: BACKEND_START,
      vxid: pairing === "shared" ? tx.vxid : `${tx.vxid}1`,
      relation: cursor ? "suggestion_outcome_cursor" : "events",
      operation: cursor ? "UPDATE" : "INSERT",
      advisory: cursor ? [] : [[1, 2, 1]],
    })),
    problems: [] as string[],
  };
}

/**
 * A claim site's captured claim: the server's committed claim of the delivery's effect, in the
 * first waiter's virtualtransaction ("shared", the base's claim inside its effect's transaction)
 * or another ("separate", the head's retried attempt after its probes).
 */
function claimOf(site: PlannedSite, waiters: Tx[], pairing: "separate" | "shared") {
  if (site.lock !== "claim") return null;
  const first = waiters[0];
  return {
    delivery: "delivery-1",
    effect: "pull_request_head",
    rows:
      first === undefined
        ? []
        : [
            {
              at_us: first.to + 0.05 * S,
              pid: first.pid,
              backend_start_us: BACKEND_START,
              vxid: pairing === "shared" ? first.vxid : `${first.vxid}1`,
              relation: "applied_deliveries",
              operation: "INSERT",
              row: { delivery_id: "delivery-1", effect: "pull_request_head" },
            },
          ],
  };
}

/**
 * A wait as the phase records it: reached, held 8 s, answered 200 and completed, with its
 * contention evidence; a site the plan drives a second time (contention) carries that drive too,
 * its holder letting go 1 s after the reach and its call answered 200.
 */
function wait(
  site: PlannedSite,
  waiters: Tx[],
  reached = "blocked waiter",
  pairing: "separate" | "shared" = "separate",
  mode: "hold" | "contention" = "hold"
) {
  const sent =
    site.expected_answer === undefined || mode === "contention"
      ? LOAD_END + S
      : (waiters[0]?.from ?? LOAD_END + S);
  // A contention drive lets go as the plan says, before the site's own deadline.
  const releasedAfterMs =
    mode === "contention" ? (site.contention?.release_after_ms ?? 1000) : 8000;
  const record = {
    id: site.id,
    site: site.id,
    mode,
    holder: { lock: site.lock, statement: "select pg_advisory_lock($1)", args: ["1"], vxid: "" },
    setup: [],
    request: { method: "POST", path: "/api/v1/artifacts/a/edits", as: "agent" },
    marks: [
      { what: "set up", t_us: LOAD_END + 0.4 * S, mono_ms: 400 },
      { what: "held", t_us: LOAD_END + 0.9 * S, mono_ms: 900 },
      { what: "reached", t_us: LOAD_END + 2 * S, mono_ms: 2000 },
      {
        what: "released",
        t_us: LOAD_END + 2 * S + releasedAfterMs * 1000,
        mono_ms: 2000 + releasedAfterMs,
      },
    ],
    reached: { how: reached, t_us: LOAD_END + 2 * S, mono_ms: 2000 },
    held_ms: mode === "contention" ? 1100 + releasedAfterMs : 8000,
    cursor_calls: null,
    waiters: waiters.map((tx) => ({
      pid: tx.pid,
      backend_start_us: BACKEND_START,
      vxid: tx.vxid,
      application_name: "",
      wait_event: "Lock:advisory",
      query: tx.query,
      query_start_us: tx.from,
      first_us: tx.from,
      last_us: tx.to,
      sightings: 10,
    })),
    polls: 100,
    answer: {
      status: mode === "contention" ? 200 : (site.expected_answer?.status ?? 200),
      sent_us: sent,
      end_us:
        site.expected_answer === undefined || mode === "contention"
          ? LOAD_END + 12 * S
          : sent + 6 * S,
    },
    completion: {
      ok: true,
      detail: "found an event written after the hold",
      t_us: LOAD_END + 28 * S,
    },
    failures: [],
    contention: contentionOf(site, waiters, pairing),
    claim: claimOf(site, waiters, pairing),
    contention_drive: null as unknown,
  };
  if (mode === "hold" && site.contention !== undefined) {
    record.contention_drive = wait(site, waiters, reached, pairing, "contention");
  }
  return record;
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
  counts: "select pg_advisory_lock(hashtext('search-coverage-counts'))",
  registry: "select pg_advisory_lock($1) as registry_hold",
  "search-items": "select pg_advisory_lock(hashtext('dispatch-search-items'), 0)",
  "repo-rename": "select pg_advisory_lock($1, 0)",
  "deploy-program": "select pg_advisory_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))",
  "session-groups": "select pg_advisory_lock(hashtext('delivery-session-groups'))",
  "lens-kind": "select pg_advisory_lock(hashtext('lens-kind:' || $1))",
  "priority-rank": "select pg_advisory_lock(hashtext('priority-rank'))",
  "session-owners":
    "select pg_advisory_lock(hashtext('dispatch-session-owner'), hashtext($1::text))",
  claim:
    "insert into applied_deliveries (delivery_id, effect) values ($1, $2) on conflict (delivery_id, effect) do nothing",
  "change-log": "select pg_advisory_lock(6900, 0)",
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
 * headTry is the head's waiter of the plan's nth site: one try of its lock, its own transaction
 * of under 2 s. For the cursor it is a pass that waits for the row outside the transaction that
 * writes it, the form whose contention evidence pairs; the head's own pass skips the held row,
 * which pairs nothing (the skipped-attempt test).
 */
function headTry(n: number): Tx | null {
  const planned = sites()[n];
  if (planned === undefined) return null;
  return {
    pid: 1000 + n,
    vxid: `5/${10 + n}`,
    from: LOAD_END + (2 + (n % 13) * 2) * S,
    to: LOAD_END + (3.9 + (n % 13) * 2) * S,
    query:
      planned.lock === "cursor"
        ? "select event_id from suggestion_outcome_cursor for update"
        : (HEAD_STATEMENTS[planned.lock] ?? "select 1"),
    waitType: "Lock",
  };
}

/** HEAD_TRIES is every site's head waiter, which the default run's samples see. */
function headTries(): Tx[] {
  return sites().flatMap((_, n) => headTry(n) ?? []);
}

/** NoWaitFixture is the no_wait part of the cursor's record (short-transactions.ts NoWaitRecord). */
interface NoWaitFixture {
  suggestion: string;
  held_pass: { held_calls_at_hold: number; held_calls_at_release: number };
  later_pass: {
    at_us: number;
    pid: number;
    vxid: string;
    outcome: string;
    outcome_at: string;
    cursor_vxid: string | null;
  } | null;
  further_pass: {
    seen_us: number;
    lock_calls_before: number;
    lock_calls_after: number;
    outcome: string;
    outcome_at: string;
  } | null;
  row_writes: Record<string, unknown>[];
}

/**
 * noWaitWait is the head's record of the cursor, the no-wait site: no pass waited on the held row,
 * a pass found it held, a later pass judged the suggestion after the release and advanced the
 * cursor in the same transaction, and a further pass left the judgement as it was. change edits
 * the record's no_wait part.
 */
function noWaitWait(change: (noWait: NoWaitFixture) => void = () => {}) {
  const record: Record<string, unknown> = wait(site("suggestion-cursor"), [], "skipped attempt");
  const outcomeAt = "2026-12-10T10:00:12.000000+00:00";
  const noWait: NoWaitFixture = {
    suggestion: "5eed0000-0000-4000-8000-000000000001",
    held_pass: { held_calls_at_hold: 3, held_calls_at_release: 4 },
    later_pass: {
      at_us: LOAD_END + 12 * S,
      pid: 1900,
      vxid: "6/1",
      outcome: "overridden",
      outcome_at: outcomeAt,
      cursor_vxid: "6/1",
    },
    further_pass: {
      seen_us: LOAD_END + 20 * S,
      lock_calls_before: 10,
      lock_calls_after: 11,
      outcome: "overridden",
      outcome_at: outcomeAt,
    },
    row_writes: [
      {
        at_us: LOAD_END + 12 * S,
        pid: 1900,
        backend_start_us: BACKEND_START,
        vxid: "6/1",
        relation: "write_suggestions",
        operation: "UPDATE",
        row: { outcome: "overridden", outcome_at: outcomeAt },
      },
      {
        at_us: LOAD_END + 12.01 * S,
        pid: 1900,
        backend_start_us: BACKEND_START,
        vxid: "6/1",
        relation: "suggestion_outcome_cursor",
        operation: "UPDATE",
        row: { event_id: 10 },
      },
      {
        at_us: LOAD_END + 20 * S,
        pid: 1901,
        backend_start_us: BACKEND_START,
        vxid: "6/2",
        relation: "suggestion_outcome_cursor",
        operation: "UPDATE",
        row: { event_id: 11 },
      },
    ],
  };
  change(noWait);
  record.no_wait = noWait;
  return record;
}

/** headWaits is the phase's record of every site at the head's form. */
function headWaits(): Record<string, unknown>[] {
  return sites().map((planned, n) => {
    const waiter = headTry(n);
    return planned.lock === "cursor"
      ? noWaitWait()
      : waiter === null
        ? wait(planned, [], "skipped attempt")
        : wait(planned, [waiter]);
  });
}

/** writeRun writes a run directory for c and answers its path. */
function writeRun(c: Case): string {
  const dir = join(work, `run-${runs++}`);
  mkdirSync(join(dir, "load"), { recursive: true });
  const transactions = c.transactions ?? (c.coldCase === undefined ? headTries() : []);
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
    // A cold case's PostgreSQL is down from just after the stop to just after the start: the
    // sampler records an error for each sample it could not take.
    if (c.coldCase !== undefined && t > COLD_STOP && t < COLD_START + 0.03 * S) {
      lines.push({ type: "error", t_us: t, message: "connection refused" });
      continue;
    }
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
      database: "st_run",
      boot1_start_us: T0,
      window_start_us: WINDOW_START,
      cold_load_start_us: COLD_LOAD_START,
      cold_load_end_us: COLD_LOAD_END,
      load_start_us: LOAD_START,
      // A drive's measured load runs on until its lock-wait phase has ended inside it.
      load_end_us: c.coldCase === undefined ? (c.loadEndUs ?? LOCK_END) : LOAD_END,
      ...(c.coldCase === undefined
        ? { lock_waits_start_us: c.lockStartUs ?? LOAD_END, lock_waits_end_us: LOCK_END }
        : {
            cold_case: {
              case: c.coldCase.case,
              stop_mode: c.coldCase.case === "restart" ? "fast" : "immediate",
              stop_us: COLD_STOP,
              stopped_us: COLD_STOPPED,
              postmaster_start_us: COLD_START,
              ready_us: COLD_START + 0.01 * S,
              statements_start_us: COLD_STATEMENTS,
              reconnected_us:
                c.coldCase.reconnectedUs === undefined ? COLD_RECONNECT : c.coldCase.reconnectedUs,
              embedder_paused_us: COLD_STOP - 5 * S,
              embedder_resumed_us: c.coldCase.embedderResumedUs ?? COLD_STATEMENTS + 0.02 * S,
              primed_calls: c.coldCase.primedCalls ?? 0,
              residency: "residency.json",
              recovery: "recovery.txt",
            },
          }),
      tail_s: 1,
      logs: { boot1: "logs/boot1.log", measured: "logs/measured.log", stub: "logs/stub.log" },
      inputs: c.inputs ?? inputs,
    })
  );
  for (const [phase, from, to] of [
    ["cold", COLD_LOAD_START, COLD_LOAD_END],
    ["measured", LOAD_START, LOAD_END],
  ] as const) {
    mkdirSync(join(dir, "load", phase), { recursive: true });
    writeFileSync(
      join(dir, "load", phase, "summary.json"),
      JSON.stringify({
        load_start_us: from,
        load_end_us: to,
        kinds: { edit: { sent: 1, ok: 1, transport_errors: 0, statuses: { "200": 1 } } },
      })
    );
  }
  if (c.coldCase !== undefined) {
    const residency = c.coldCase.residency === undefined ? RESIDENCY : c.coldCase.residency;
    if (residency !== null) writeFileSync(join(dir, "residency.json"), JSON.stringify(residency));
    const recovery =
      c.coldCase.recovery === undefined ? RECOVERY[c.coldCase.case] : c.coldCase.recovery;
    if (recovery !== null) writeFileSync(join(dir, "recovery.txt"), `${recovery.join("\n")}\n`);
    const requests = c.coldCase.requests ?? [
      { kind: "edit", sent_us: COLD_STOP + 0.1 * S, end_us: COLD_STOP + 0.2 * S, status: 503 },
    ];
    writeFileSync(
      join(dir, "load", "measured", "requests.ndjson.gz"),
      gzipSync(requests.map((request) => `${JSON.stringify(request)}\n`).join(""))
    );
  }
  const indexBytes = c.indexBytes ?? 8192 * 3000;
  const accesses = c.indexAccesses ?? { read: 600, hit: 400 };
  for (const [n, [label, at, read, hit]] of (
    [
      ["cold-start", WINDOW_START - 0.1 * S, 500, 700],
      ["measured-start", LOAD_START - 0.05 * S, 1000, 1000],
      ["measured-end", LOAD_END + 0.05 * S, 1000 + accesses.read, 1000 + accesses.hit],
    ] as const
  ).entries()) {
    writeFileSync(
      join(dir, `cache-state-${label}.json`),
      JSON.stringify({
        label,
        pid: CACHE_STATE_PID + n,
        backend_start_us: BACKEND_START,
        application_name: "short-transactions-cache-state",
        taken_us: at,
        postmaster_start_us: T0 - 3600 * S,
        shared_buffers_bytes: 8192 * 1000,
        block_size: 8192,
        buffers: { buffers_used: 900, buffers_unused: 100 },
        database_buffers: 800,
        relations: [{ relation: "embeddings", buffers: 500 }],
        hnsw_indexes: [
          {
            index: "embeddings_cosine",
            bytes: indexBytes,
            buffers: label === "cold-start" ? 3 : 100,
          },
        ],
        database_stats_reset: null,
        index_statio: [
          {
            indexrelid: "16400",
            index: "embeddings_cosine",
            bytes: indexBytes,
            idx_blks_read: read,
            idx_blks_hit: hit,
          },
        ],
      })
    );
  }
  writeShared(dir, c.inputs ?? inputs, RESOURCES);
  if (c.settings !== undefined) {
    writeFileSync(join(dir, "postgres-settings.json"), JSON.stringify(c.settings));
  }
  const whole =
    c.statements ??
    R1_STATEMENTS.map((query) =>
      query === COMMIT ? COMMIT_END : { calls: 3, max_exec_time: 40, query }
    );
  // Each entry as pg_stat_statements gives it: its identity, when its counters started, and every
  // counter, 0 where the case names none.
  const snapshot = (rows: readonly StatementRow[]) =>
    rows.map((row, n) => ({
      queryid: String(n),
      userid: "10",
      dbid: "5",
      toplevel: true,
      stats_since: "2026-12-09 20:00:00.000001+00",
      rows: 0,
      total_exec_time: 0,
      shared_blks_hit: 0,
      shared_blks_read: 0,
      shared_blk_read_time: 0,
      ...row,
    }));
  for (const [name, rows] of [
    ["statements.json", whole],
    ["statements-measured-start.json", c.measuredStartStatements ?? [COMMIT_START]],
    ...(c.coldCase === undefined
      ? []
      : ([
          [
            "statements-before-stop.json",
            c.coldCase.beforeStopStatements ?? c.measuredStartStatements ?? [COMMIT_START],
          ],
        ] as const)),
    ["statements-measured-end.json", c.measuredEndStatements ?? whole],
  ] as const) {
    writeFileSync(join(dir, name), JSON.stringify(snapshot(rows)));
  }
  for (const [name, from, to, given] of [
    ["r3-cold", WINDOW_START + 0.05 * S, LOAD_START + S, c.r3Cold],
    ["r3", LOAD_START - 0.5 * S, WINDOW_END + S, c.r3],
  ] as const) {
    const verdict = {
      From: new Date(from / 1000).toISOString(),
      To: new Date(to / 1000).toISOString(),
      Records: [],
      Transactions: [],
      Coverage: [],
      Gaps: [],
      Processes: [],
      Acknowledgements: 8,
      ...given,
    };
    const pass =
      verdict.Transactions.length === 0 &&
      verdict.Coverage.length === 0 &&
      verdict.Gaps.length === 0;
    writeFileSync(join(dir, `${name}.json`), JSON.stringify({ ...verdict, Pass: pass }));
    writeFileSync(join(dir, `${name}.status`), pass ? "0\n" : "1\n");
  }
  writeFileSync(
    join(dir, "lock-waits.json"),
    JSON.stringify({
      version: 3,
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
        {
          role: "stage",
          pid: LOCK_HOLD.stage,
          backend_start_us: BACKEND_START,
          application_name: "short-transactions-staging",
        },
      ],
      waits: c.waits ?? headWaits(),
      failures: [],
      capture: {
        tables: 200,
        missing: [],
        installed_us: LOAD_END,
        removed_us: LOCK_END,
        overhead: { statements: 2000, plain_us: 10, unwatched_us: 30, watched_us: 1100 },
        failures: [],
      },
    })
  );
  return dir;
}

/** A pair of reads of the embedding commit as analysis.json reports it (statementPair). */
type Pair = Record<string, unknown> & {
  valid: boolean;
  problems: string[];
  ms_per_block_read: number | null;
};

/** What the cases read of analysis.json. */
interface Analysis {
  exit: number | null;
  verdict: string;
  protected_path_verdict: string;
  cold_case: Record<string, unknown> | null;
  lock_waits_not_driven: { id: string; reason: string }[];
  lock_waits: { id: string; contention: { verdict: string | null } | null }[];
  failures: string[];
  census: { transactions: Record<string, unknown>[] };
  notes: string[];
  cold_phase: {
    transactions: Record<string, unknown>[];
    unknown: Record<string, unknown> & { r3_coverage: unknown[]; r3_gaps: unknown[] };
  };
  phases: { cold: Record<string, unknown> & { definition: Record<string, unknown> } };
  resources: Record<string, unknown>;
  transactions: Record<string, unknown>;
  pressure: {
    index_to_shared_buffers: number | null;
    measured_window: {
      read_share: {
        valid: boolean;
        read_share: number | null;
        accesses: number | null;
        problems: string[];
      };
    };
    time_per_block_read: {
      measured_window: Pair;
      production: { pair: Pair; sha256: string; reads_at: string[] } | null;
      storage: string;
    };
    hnsw_insert_cost: Record<string, unknown>;
    compared_run: { dir: string; same: Record<string, boolean>; pressure: unknown } | null;
  };
  io_wait_alone_on_slower_storage: string[];
}

/**
 * analyzeRaw runs the analysis of dir with exactly these flags, as a process, and answers its exit
 * and its record.
 */
function analyzeRaw(
  dir: string,
  expectation: "head" | "baseline" | "reverted" | "control",
  flags: string[]
): Analysis {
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

/**
 * analyze runs the analysis of dir as the drive runs it: beside production's pair of reads and,
 * for the head, beside the base run it is compared with.
 */
function analyze(dir: string, expectation: "head" | "baseline", ...flags: string[]): Analysis {
  return analyzeRaw(dir, expectation, [
    "--production-io",
    PRODUCTION_IO,
    ...(expectation === "head" ? ["--compared-run", BASE_RUN] : []),
    ...flags,
  ]);
}

/**
 * A pass of the driven paths is still incomplete while moved waits have no real-process drive:
 * every site the plan lists as not driven stays in the record, and the run does not pass.
 */
function expectProtectedPathsPass(result: Analysis): void {
  expect(result.protected_path_verdict).toBe("pass");
  expect(inputs.lock_waits.not_driven.length).toBeGreaterThan(0);
  expect(result.lock_waits_not_driven).toEqual(inputs.lock_waits.not_driven);
  expect(result.verdict).toBe("incomplete: undriven moved waits");
  expect(result.exit).toBe(1);
}

const MEANING: Tx = {
  pid: 601,
  vxid: "7/1",
  from: LOAD_END + 3 * S,
  to: LOAD_END + 10 * S,
  query: "with q as (select 1) select id from embeddings order by embedding <=> $1 limit 20",
};

test("driven head paths within 5 s pass their checks, but undriven waits keep the run nonpassing", () => {
  const result = analyze(writeRun({}), "head");
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
});

test("the moved-wait inventory includes the new loop and document-owner entry points", () => {
  const driven = new Set(sites().map((site) => site.id));
  for (const id of [
    "pointer",
    "existing-external-issue",
    "settlement",
    "settlement-owner",
    "closed-issue-asks",
    "closed-issue-asks-room",
    "issue-ask-repair",
    "issue-ask-repair-room",
    "block-index",
    "undeliverable-mention",
    "deployed-event",
    "pr-close-record",
    "outbox-settle-abandoned",
    "room-forget-compaction",
    "source-reindex",
    "scope-reindex",
    "item-block-index",
    "edit-notice",
    "reference-excerpt",
    "decision-step-catch-up",
    "document-window",
    "excerpt-stale-sweep",
    "project-patch-v2",
    "backfill-asks",
    "block-index-comment-nodes",
  ])
    expect(driven.has(id)).toBe(true);
  // The owner-lock audit's sites at 5e03e96a that no drive executes yet, each nonpassing.
  expect(inputs.lock_waits.not_driven.map((site) => site.id)).toEqual([
    "deploy-fan-out",
    "pull-request-head-attribution",
    "decisions-restore-issue",
    "orphaned-gone",
    "stale-lenses-gone",
  ]);
  expect(inputs.lock_waits.not_driven.every((site) => !driven.has(site.id))).toBe(true);
});

test("the administrative staging connection is the recipe's, not a server transaction", () => {
  const staging: Tx = {
    pid: LOCK_HOLD.stage,
    vxid: "9/90",
    from: LOAD_END + S,
    to: LOAD_END + 9 * S,
    application: "short-transactions-staging",
    query: "delete from comment_mentions where comment_id = $1",
  };
  const result = analyze(writeRun({ transactions: [...headTries(), staging] }), "head");
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  expect(result.transactions.excluded).toMatchObject({ recipe_sessions: 1 });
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
  expectProtectedPathsPass(result);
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

test("the atomic owed-issue text and vector commit remains a protected embedding commit", () => {
  const atomic: Tx = {
    ...MEANING,
    query:
      "update embeddings e set text_snapshot = v.text, content_hash = v.hash, embedding = v.embedding::vector from unnest($1) as v(text, hash, embedding)",
  };
  const result = analyze(
    writeRun({
      transactions: [...headTries(), atomic],
      r3: { Transactions: [r3Of(atomic, 7000)] },
    }),
    "head"
  );
  expect(result.exit).toBe(1);
  expect(result.failures).toEqual([
    expect.stringMatching(/^an? embedding-commit transaction .*was open at least/),
    `R3 confirmed a embedding-commit transaction long: 601@${BACKEND_START}#7/1, 7000 ms`,
  ]);
  expect(result.census.transactions).toEqual([]);
  // The production-pair comparison still uses the regular commit's snapshots.
  expect(result.pressure.time_per_block_read.measured_window.valid).toBe(true);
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

test("a lock-wait phase that outlasts the measured load or starts before it is no drive under the load", () => {
  for (const c of [{ loadEndUs: LOAD_END }, { lockStartUs: LOAD_START - 0.05 * S }]) {
    const result = analyze(writeRun(c), "head");
    expect(result.exit).toBe(1);
    expect(result.failures).toContainEqual(
      expect.stringMatching(
        /^the lock-wait phase \(.*\) did not run inside the measured load \(.*\), so its waits were not driven under the load$/
      )
    );
  }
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
  // A run whose plan leaves a site out is no run of the recipe, whatever it drove; its base run
  // was driven on the same inputs, so the plan is all that fails it.
  const planned = sites().filter((candidate) => candidate.id !== "inbox-read");
  const shortPlan = { ...inputs, lock_waits: { ...inputs.lock_waits, sites: planned } };
  const shortBase = join(work, `base-short-plan-${runs++}`);
  writeBaseRun(shortBase, shortPlan, RESOURCES);
  const noInboxRead = analyzeRaw(
    writeRun({
      inputs: shortPlan,
      waits: headWaits().filter((record) => record.id !== "inbox-read"),
    }),
    "head",
    ["--production-io", PRODUCTION_IO, "--compared-run", shortBase]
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
  // The recount's statement never ran in the measured window: the edit's 2xx alone is no evidence
  // of its work, and a call of it in the cold phase drives nothing the head is decided on.
  const recount = R1_STATEMENTS[0] ?? "";
  const noRecount = analyze(
    writeRun({
      measuredStartStatements: [
        { queryid: "0", calls: 3, max_exec_time: 40, query: recount },
        COMMIT_START,
      ],
    }),
    "head"
  );
  expect(noRecount.exit).toBe(1);
  expect(noRecount.failures).toEqual([
    "R1 group recount shows no evidence that the measured window drove its work: no sampled transaction, no call of its statements and no log line of it there",
  ]);
});

/** Each lock's statement in the baseline build, 605c67fb, inside the transaction that waits on it. */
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
  counts: "select pg_advisory_xact_lock(hashtext('search-coverage-counts'))",
  registry: "select pg_advisory_xact_lock($1)",
  "search-items": "select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)",
  "repo-rename": "select pg_advisory_xact_lock($1, 0)",
  "deploy-program":
    "select pg_advisory_xact_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))",
  "session-groups": "select pg_advisory_xact_lock(hashtext('delivery-session-groups'))",
  "lens-kind": "select pg_advisory_xact_lock(hashtext('lens-kind:' || $1))",
  "priority-rank": "select pg_advisory_xact_lock(hashtext('priority-rank'))",
  "session-owners":
    "select count(pg_advisory_xact_lock(hashtext('dispatch-session-owner'), hashtext(lost.login))) from (select distinct tied.login from unnest($1::text[]) as tied (login) order by tied.login offset 0) as lost",
  claim:
    "insert into applied_deliveries (delivery_id, effect) values ($1, $2) on conflict (delivery_id, effect) do nothing",
  "change-log": "select pg_advisory_xact_lock(6900, 0)",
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

function baselineRun(confirmed: (tx: Tx) => boolean, extra: Case = {}): string {
  const transactions = baselineTransactions();
  const waiters = transactions.slice(R1_STATEMENTS.length);
  return writeRun({
    transactions,
    r3: { Transactions: transactions.filter(confirmed).map((tx) => r3Of(tx, 7000)) },
    waits: sites().map((planned, n) =>
      wait(planned, waiters.slice(n, n + 1), "blocked waiter", "shared")
    ),
    ...extra,
  });
}

test("the base reproduces each R1 group and moved wait, seen past 5 s and confirmed by R3", () => {
  const result = analyze(
    baselineRun(() => true),
    "baseline"
  );
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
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

test("the reverted-fix control reproduces each group --historical-fixes names, or the group does not pass", () => {
  const recount = "a".repeat(40);
  const objectPass = "b".repeat(40);
  const fixes = [
    "--production-io",
    PRODUCTION_IO,
    "--historical-fixes",
    `recount=${recount},object-pass-read=${objectPass}`,
  ];
  const reproduced = analyzeRaw(
    baselineRun(() => true),
    "reverted",
    fixes
  );
  expect(reproduced.failures).toEqual([]);
  expect(reproduced.exit).toBe(0);
  expect(reproduced.verdict).toBe("reproduced");
  expect(reproduced.notes).toContainEqual(
    expect.stringMatching(
      new RegExp(`^R1 group recount reproduces with ${recount} reverted: 1 confirmed by R3`)
    )
  );
  // R3 confirms none of the recount's long transactions: the control shows nothing of its cause.
  const unconfirmed = analyzeRaw(
    baselineRun((tx) => tx.pid !== 700),
    "reverted",
    fixes
  );
  expect(unconfirmed.exit).toBe(1);
  expect(unconfirmed.verdict).toBe("not reproduced");
  expect(unconfirmed.failures).toEqual([
    expect.stringMatching(
      new RegExp(
        `^R1 group recount does not reproduce with ${recount} reverted: no transaction of it was both seen open past 5 s and confirmed long by R3`
      )
    ),
  ]);
  // A control names the groups it is the control of.
  const none = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "analyze",
    "--run",
    baselineRun(() => true),
    "--expect",
    "reverted",
  ]);
  expect(none.exitCode).toBe(2);
});

/** A search's answer the preflight's stub server gives, one per try. */
interface StubSearch {
  status: number;
  code?: string;
}

/**
 * preflight runs `short-transactions.ts preflight` against a stub of the server whose searches
 * answer `searches` in turn (the last again once they run out), and answers its exit status, the
 * search check of preflight.json, and preflight.json's path. The run is a process of its own, as
 * the drive runs it, so the stub serves it from this one.
 */
async function preflight(searches: StubSearch[]): Promise<{
  exit: number;
  search: Record<string, unknown>;
  path: string;
}> {
  const commit = "c".repeat(40);
  let tried = 0;
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch(request) {
      const path = new URL(request.url).pathname;
      if (path === "/healthz") return Response.json({ commit });
      if (path === "/auth/_dev/signin") {
        return new Response(null, {
          status: 302,
          headers: { "Set-Cookie": "dsession=stub; Path=/", Location: "/" },
        });
      }
      if (path === "/api/v1/search") {
        const answer = searches[Math.min(tried++, searches.length - 1)] ?? { status: 200 };
        return answer.status === 200
          ? Response.json({ results: [], total: 0 })
          : Response.json({ code: answer.code, error: "stub refusal" }, { status: answer.status });
      }
      if (path === "/api/v1/search/coverage") return Response.json({ total: 0 });
      if (path === "/api/v1/inbox") return Response.json([]);
      if (path === "/api/v1/artifacts/a1/text") {
        return Response.json({ markdown: "# Stub\n\nRevision token r0.\n" });
      }
      return new Response("not found", { status: 404 });
    },
  });
  try {
    const dir = join(work, `preflight-${runs++}`);
    mkdirSync(dir, { recursive: true });
    const fixture = join(dir, "fixture.json");
    writeFileSync(
      fixture,
      JSON.stringify({
        person: "person@example.com",
        search_queries: ["dispatch"],
        docs: [{ key: "P-1", artifact_id: "a1", revision: 0 }],
      })
    );
    const log = join(dir, "server.log");
    writeFileSync(
      log,
      [
        'time=2026-12-09T17:06:05.643Z level=WARN msg="dispatch search: meaning statement ended" error="ERROR: canceling statement due to statement timeout (SQLSTATE 57014)"',
        'time=2026-12-09T17:06:06.644Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search path=/api/v1/search status=503 elapsed_ms=16072',
        'time=2026-12-09T17:06:06.781Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search/coverage status=200',
      ].join("\n")
    );
    const out = join(dir, "preflight.json");
    const run = Bun.spawn(
      [
        process.execPath,
        SCRIPT,
        "preflight",
        "--url",
        `http://127.0.0.1:${server.port}`,
        "--token-env",
        "ST_TEST_BEARER",
        "--fixture",
        fixture,
        "--commit",
        commit,
        "--out",
        out,
        "--server-log",
        log,
      ],
      { env: { ...process.env, ST_TEST_BEARER: "stub" }, stdout: "pipe", stderr: "pipe" }
    );
    const exit = await run.exited;
    const written = JSON.parse(readFileSync(out, "utf8"));
    const search = written.checks.find((check: { name: string }) => check.name === "search");
    return { exit, search, path: out };
  } finally {
    server.stop(true);
  }
}

test("the preflight notes a search that runs out its bound at every try, and fails any other refusal", async () => {
  const timeout = { status: 503, code: "SEARCH_TIMEOUT" };
  // Out of its bound at each of its three tries: the cold cache of a freshly booted fixture, noted
  // with the server's log lines of it, and no failure.
  const slow = await preflight([timeout]);
  expect(slow.exit).toBe(0);
  expect(slow.search.ok).toBe(true);
  expect((slow.search.tries as unknown[]).length).toBe(3);
  expect(String(slow.search.note)).toContain("503 SEARCH_TIMEOUT at each of its 3 tries");
  expect(slow.search.log_lines).toEqual([
    'time=2026-12-09T17:06:05.643Z level=WARN msg="dispatch search: meaning statement ended" error="ERROR: canceling statement due to statement timeout (SQLSTATE 57014)"',
    'time=2026-12-09T17:06:06.644Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search path=/api/v1/search status=503 elapsed_ms=16072',
  ]);
  // A try after the first answered: the first warmed the cache, and nothing is noted.
  const warmed = await preflight([timeout, { status: 200 }]);
  expect(warmed.exit).toBe(0);
  expect(warmed.search.ok).toBe(true);
  expect((warmed.search.tries as unknown[]).length).toBe(2);
  expect(warmed.search.note).toBeUndefined();
  // Any other refusal is a server that does not serve the search, at once and on any try.
  for (const refused of [
    [{ status: 500, code: "INTERNAL" }],
    [{ status: 503, code: "DATABASE_UNAVAILABLE" }],
    [timeout, { status: 400, code: "INVALID_QUERY" }],
  ]) {
    const failed = await preflight(refused);
    expect(failed.exit).toBe(1);
    expect(failed.search.ok).toBe(false);
    expect((failed.search.tries as unknown[]).length).toBe(refused.length);
    expect(failed.search.note).toBeUndefined();
  }
  // The analysis carries the note, with the log lines, and fails nothing on it.
  const dir = writeRun({});
  writeFileSync(join(dir, "preflight.json"), readFileSync(slow.path));
  const analysis = analyze(dir, "head");
  expect(analysis.failures).toEqual([]);
  expectProtectedPathsPass(analysis);
  const note = analysis.notes.find((line) => line.startsWith("preflight search: "));
  expect(note).toContain("503 SEARCH_TIMEOUT at each of its 3 tries");
  expect(note).toContain("meaning statement ended");
});

test("get --keys prints each member on a line of its own, and refuses one it does not hold", () => {
  const file = join(work, "keys.json");
  writeFileSync(file, JSON.stringify({ database: "st_fixture", stub_port: 18443, docs: [] }));
  const read = (...flags: string[]) => {
    const run = Bun.spawnSync([process.execPath, SCRIPT, "get", "--file", file, ...flags]);
    return { exit: run.exitCode, out: run.stdout.toString() };
  };
  expect(read("--keys", "database,stub_port")).toEqual({ exit: 0, out: "st_fixture\n18443\n" });
  // A list is no value one line holds, and a member the file lacks is refused.
  expect(read("--keys", "database,docs").exit).toBe(1);
  expect(read("--keys", "database,fingerprint").exit).toBe(1);
  // --keys reads alone.
  expect(read("--keys", "database", "--key", "database").exit).toBe(2);
});

test("the browser's block-id-less paragraph matches an update encoded by ygo", () => {
  // crdt.New; fragment.InsertElement(NewXmlElement("paragraph")); XmlText.Insert; then
  // EncodeStateAsUpdateV1. This fixture's client id is 556406918.
  const encoded = browserParagraphUpdate("A browser update without a block id.", 556406918);
  expect(Buffer.from(encoded).toString("base64")).toBe(
    "AQOGsaiJAgAHAQtwcm9zZW1pcnJvcgMJcGFyYWdyYXBoBwCGsaiJAgAGBACGsaiJAgEkQSBicm93c2VyIHVwZGF0ZSB3aXRob3V0IGEgYmxvY2sgaWQuAA=="
  );
});

test("uploads change every heading context without moving paragraph windows", () => {
  const original =
    "# Stable heading\n\nRevision token r12.\n\n" +
    "document paragraph one.\n\n" +
    "| Item | State |\n| --- | --- |\n| original | stable |\n\n" +
    "window paragraph two.\n\n## Another stable heading\n\n" +
    "embedding paragraph three.\n";
  const once = changedWindowMarkdown(original);
  const twice = changedWindowMarkdown(once);
  expect(once).toContain("# Stabl0 heading");
  expect(once).toContain("## Anothe0 stable heading");
  expect(twice).toContain("# Stabl1 heading");
  expect(twice).toContain("## Anothe1 stable heading");
  const body = (text: string) => text.split("\n").filter((line) => !line.startsWith("#"));
  for (const text of [once, twice]) {
    expect(Buffer.byteLength(text)).toBe(Buffer.byteLength(original));
    expect(body(text)).toEqual(body(original));
    expect(text).toContain("Revision token r12.");
  }
});

test("the sampler's off-thread gzip writer preserves every record in order", async () => {
  const path = join(work, "sample-writer.ndjson.gz");
  const output = new SampleOutput(path);
  const records = [
    { type: "header", version: 3, columns: ["pid"] },
    { type: "text", key: "1:2:3", query: "select pg_advisory_lock(1)" },
    { type: "sample", t_us: 123, rows: [[1]] },
    { type: "end", t_us: 124, samples: 1, errors: 0 },
  ];
  for (const record of records) await output.write(record);
  await output.close();
  const read = gunzipSync(readFileSync(path))
    .toString()
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line));
  expect(read).toEqual(records);
  expect(output.peakPendingBytes).toBeGreaterThan(0);
});

test("the sampler refuses output backlog instead of dropping a record", async () => {
  const path = join(work, "sample-writer-bounded.ndjson.gz");
  const output = new SampleOutput(path, 1024);
  await expect(output.write({ type: "sample", t_us: 123, rows: [[1]] })).rejects.toThrow("queue");
  await output.close();
  expect(gunzipSync(readFileSync(path)).length).toBe(0);
});

test("the sampler reports an off-thread output error", async () => {
  const output = new SampleOutput(join(work, "missing-directory", "samples.gz"));
  await output.write({ type: "sample", t_us: 123, rows: [] });
  await expect(output.close()).rejects.toThrow();
});

test("document removal is driven by its own 5 s refusal, not an early success", () => {
  const removal = site("document-removal");
  expect(removal.expected_answer).toEqual({
    status: 500,
    wait_ms: 5000,
    reason: expect.stringContaining("artifact_removal.go:304-337"),
  });
  const positive = analyze(writeRun({}), "head");
  expectProtectedPathsPass(positive);
  const n = sites().findIndex((planned) => planned.id === removal.id);
  const short = headTry(n);
  if (short === null) throw new Error("the removal has no room waiter");
  for (const status of [200, 500]) {
    const early = wait(removal, [short]);
    early.answer.status = status;
    early.answer.end_us = short.from + 4 * S;
    const result = analyze(
      writeRun({
        waits: headWaits().map((record) => (record.id === removal.id ? early : record)),
      }),
      "head"
    );
    expect(result.exit).toBe(1);
    expect(result.failures.join("\n")).toContain("before the 5000 ms wait bound");
    if (status === 200) expect(result.failures.join("\n")).toContain("not the expected 500");
  }
});

test("a bounded removal still fails when its head transaction stays open past 5 s", () => {
  const removal = site("document-removal");
  const n = sites().findIndex((planned) => planned.id === removal.id);
  const short = headTry(n);
  if (short === null) throw new Error("the removal has no room waiter");
  const long = { ...short, to: short.from + 6.5 * S };
  const refused = wait(removal, [long]);
  refused.answer.end_us = long.to;
  const result = analyze(
    writeRun({
      transactions: headTries().map((tx) => (tx.pid === long.pid ? long : tx)),
      waits: headWaits().map((record) => (record.id === removal.id ? refused : record)),
    }),
    "head"
  );
  expect(result.exit).toBe(1);
  expect(result.failures.join("\n")).toContain("room-lock transaction");
  expect(result.failures.join("\n")).toContain(`pid ${long.pid}`);
});

/** The fields of a test's wait record (wait) that the contention cases change. */
interface ChangedWait {
  marks: { what: string; t_us: number; mono_ms: number }[];
  answer: { status: number; sent_us: number; end_us: number };
  contention: {
    first_us: number;
    last_us: number;
    max_gap_ms: number;
    requests: unknown[];
    writes: {
      pid: number;
      vxid: string;
      backend_start_us: number;
      at_us: number;
      advisory: number[][];
    }[];
  };
  contention_drive: unknown;
}

/** withRecord is headWaits with the record of site id replaced by change of a fresh copy of it. */
function withRecord(id: string, change: (record: ChangedWait, waiter: Tx) => void) {
  const n = sites().findIndex((planned) => planned.id === id);
  const waiter = headTry(n);
  if (waiter === null) throw new Error(`the plan's site ${id} has no waiter`);
  const record = wait(site(id), [waiter]);
  change(record, waiter);
  return headWaits().map((other, index) => (index === n ? record : other));
}

test("a head whose waiting request and protected writes share a virtualtransaction fails", () => {
  const separate = analyze(writeRun({}), "head");
  expectProtectedPathsPass(separate);
  const shared = analyze(
    writeRun({
      waits: withRecord("edit-owner", (record, waiter) => {
        for (const write of record.contention.writes) write.vxid = waiter.vxid;
      }),
    }),
    "head"
  );
  expect(shared.exit).toBe(1);
  const n = sites().findIndex((planned) => planned.id === "edit-owner");
  const vxid = headTry(n)?.vxid;
  expect(shared.failures).toEqual([
    `moved wait edit-owner: its waiting request and the same call's protected writes share a virtualtransaction, so the wait stood inside the protected transaction (pid ${1000 + n}: request ${vxid}, events write ${vxid})`,
  ]);
});

test.each([
  [
    "no write was captured",
    (record: ChangedWait) => {
      record.contention.writes = [];
    },
    "no captured write of a waiting backend holds the lock it waited for",
  ],
  [
    "the write is another backend's",
    (record: ChangedWait) => {
      for (const write of record.contention.writes) write.backend_start_us = BACKEND_START + 1;
    },
    "no captured write of a waiting backend holds the lock it waited for",
  ],
  [
    "the write holds another key",
    (record: ChangedWait) => {
      for (const write of record.contention.writes) write.advisory = [[1, 3, 1]];
    },
    "no captured write of a waiting backend holds the lock it waited for",
  ],
  [
    "the write came before the request",
    (record: ChangedWait, waiter: Tx) => {
      for (const write of record.contention.writes) write.at_us = waiter.from - S;
    },
    "no captured write of a waiting backend holds the lock it waited for",
  ],
  [
    "two reads stand 120 ms apart",
    (record: ChangedWait) => {
      record.contention.max_gap_ms = 120;
    },
    "two of its contention sampler's reads stand 120 ms apart, more than 100 ms",
  ],
  [
    "the sampler began after the hold",
    (record: ChangedWait) => {
      record.contention.first_us = LOAD_END + 1.5 * S;
    },
    "its contention sampler did not read pg_locks before the holder took the lock",
  ],
  [
    "the sampler stopped before the proof",
    (record: ChangedWait) => {
      record.contention.last_us = LOAD_END + 27 * S;
    },
    "its contention sampler did not read on until the proof found the call's writes committed",
  ],
  [
    "no request was seen",
    (record: ChangedWait) => {
      record.contention.requests = [];
    },
    "no read of pg_locks saw a lock request the holder blocked",
  ],
] as const)(
  "contention evidence is incomplete where %s, at the head and at the base",
  (_, change, problem) => {
    const head = analyze(writeRun({ waits: withRecord("edit-owner", change) }), "head");
    expect(head.exit).toBe(1);
    expect(head.failures).toContainEqual(
      expect.stringMatching(/^moved wait edit-owner was not driven: /)
    );
    expect(head.failures.join("\n")).toContain(problem);
    const transactions = baselineTransactions();
    const waiters = transactions.slice(R1_STATEMENTS.length);
    const n = sites().findIndex((planned) => planned.id === "edit-owner");
    const base = analyze(
      writeRun({
        transactions,
        r3: { Transactions: transactions.map((tx) => r3Of(tx, 7000)) },
        waits: sites().map((planned, index) => {
          const record = wait(planned, waiters.slice(index, index + 1), "blocked waiter", "shared");
          const waiter = waiters[index];
          if (index === n && waiter !== undefined) change(record, waiter);
          return record;
        }),
      }),
      "baseline"
    );
    expect(base.exit).toBe(1);
    expect(base.failures.join("\n")).toContain(problem);
  }
);

test("a write of another connection under the waited key pairs the call, after the waiter's own", () => {
  // The call's retry wrote on another pid, under the key it waited for: another transaction.
  const moved = analyze(
    writeRun({
      waits: withRecord("edit-owner", (record) => {
        for (const write of record.contention.writes) write.pid += 7;
      }),
    }),
    "head"
  );
  expect(moved.failures).toEqual([]);
  expect(moved.lock_waits.find((wait) => wait.id === "edit-owner")?.contention?.verdict).toBe(
    "separate"
  );
  // The waiting backend's own write under the key is the call's, whatever another wrote.
  const own = analyze(
    writeRun({
      waits: withRecord("edit-owner", (record, waiter) => {
        const [write] = record.contention.writes;
        if (write === undefined) throw new Error("the fixture's wait has no write");
        record.contention.writes = [
          { ...write, pid: write.pid + 7, at_us: write.at_us - 1 },
          { ...write, vxid: waiter.vxid },
        ];
      }),
    }),
    "head"
  );
  expect(own.exit).toBe(1);
  expect(own.lock_waits.find((wait) => wait.id === "edit-owner")?.contention?.verdict).toBe(
    "shared"
  );
});

test("the head's cursor passes the no-wait drive only with its three invocations whole", () => {
  const n = sites().findIndex((planned) => planned.id === "suggestion-cursor");
  const run = (record: Record<string, unknown>) =>
    analyze(
      writeRun({ waits: headWaits().map((other, index) => (index === n ? record : other)) }),
      "head"
    );
  const whole = run(noWaitWait());
  expect(whole.failures).toEqual([]);
  expect(
    whole.lock_waits.find((wait) => wait.id === "suggestion-cursor")?.contention?.verdict
  ).toBe("no-wait");
  const cases: [(noWait: NoWaitFixture) => void, string][] = [
    [
      (noWait) => {
        noWait.held_pass.held_calls_at_release = 3;
      },
      "no pass found the cursor row held while the holder held it",
    ],
    [
      (noWait) => {
        noWait.row_writes.unshift({
          ...noWait.row_writes[1],
          at_us: LOAD_END + 5 * S,
          vxid: "6/0",
        });
      },
      "a pass wrote while the holder held the cursor row: suggestion_outcome_cursor UPDATE in 6/0",
    ],
    [
      (noWait) => {
        noWait.later_pass = null;
      },
      "no pass after the release judged the suggestion",
    ],
    [
      (noWait) => {
        if (noWait.later_pass !== null) noWait.later_pass.cursor_vxid = null;
      },
      "did not advance the cursor in the same transaction",
    ],
    [
      (noWait) => {
        noWait.further_pass = null;
      },
      "no further pass ran after the later pass",
    ],
    [
      (noWait) => {
        noWait.row_writes.push({ ...noWait.row_writes[0], at_us: LOAD_END + 20 * S, vxid: "6/2" });
      },
      "the suggestion was written again after the later pass: UPDATE in 6/2",
    ],
    [
      (noWait) => {
        if (noWait.further_pass !== null)
          noWait.further_pass.outcome_at = "2026-12-10T10:01:12.000000+00:00";
      },
      "after the further pass the suggestion stood overridden at 2026-12-10T10:01:12",
    ],
  ];
  for (const [change, problem] of cases) {
    const broken = run(noWaitWait(change));
    expect(broken.exit).toBe(1);
    expect(broken.failures.join("\n")).toContain(problem);
  }
  // A pass that asked for the held row and waited is the base's form, which fails the head.
  const waited = run(wait(site("suggestion-cursor"), [headTry(n) as Tx]));
  expect(waited.exit).toBe(1);
  expect(waited.failures.join("\n")).toContain("a pass asked for the held cursor row and waited");
}, 60_000);

test("a wait the base bounds needs the same virtualtransaction at the base in place of a transaction past 5 s", () => {
  const bounded = {
    ...inputs,
    lock_waits: {
      ...inputs.lock_waits,
      sites: sites().map((planned) =>
        planned.id === "edit-owner"
          ? { ...planned, base_bound: { bound_ms: 1000, bound: "a lock_timeout of 1 s" } }
          : planned
      ),
    },
  };
  const line = "moved wait edit-owner, which the base bounds at 1000 ms (a lock_timeout of 1 s)";
  const run = (pairing: "separate" | "shared") => {
    const transactions = baselineTransactions();
    const waiters = transactions.slice(R1_STATEMENTS.length);
    return analyze(
      writeRun({
        inputs: bounded,
        transactions,
        r3: { Transactions: transactions.map((tx) => r3Of(tx, 7000)) },
        waits: bounded.lock_waits.sites.map((planned, index) =>
          wait(
            planned,
            waiters.slice(index, index + 1),
            "blocked waiter",
            planned.id === "edit-owner" ? pairing : "shared"
          )
        ),
      }),
      "baseline"
    );
  };
  expect(run("shared").failures.join("\n")).not.toContain(line);
  const separate = run("separate");
  expect(separate.exit).toBe(1);
  expect(separate.failures).toContainEqual(
    expect.stringContaining(
      `${line}: its contention drive shows no waiting request in the same virtualtransaction as the same call's protected writes`
    )
  );
});

test("document removal's contention drive lets go inside the bound and its removal succeeds, or the run does not pass", () => {
  const removal = site("document-removal");
  expect(removal.contention).toEqual({
    release_after_ms: 1000,
    deadline_ms: 5000,
    reason: expect.stringContaining("5 s room-wait bound"),
  });
  const cases: [(drive: ChangedWait) => void, string][] = [
    [
      (drive) => {
        const released = drive.marks.find((mark) => mark.what === "released");
        if (released !== undefined) released.mono_ms = 2000 + 6000;
      },
      "its contention drive: the holder did not let go within 5000 ms of the waiting request, the site's own deadline (6000 ms)",
    ],
    [
      (drive) => {
        drive.answer.status = 500;
      },
      "its contention drive: its request answered 500, not 2xx",
    ],
  ];
  for (const [change, problem] of cases) {
    const result = analyze(
      writeRun({
        waits: withRecord("document-removal", (record) =>
          change(record.contention_drive as ChangedWait)
        ),
      }),
      "head"
    );
    expect(result.exit).toBe(1);
    expect(result.failures.join("\n")).toContain(problem);
  }
  const missing = analyze(
    writeRun({
      waits: withRecord("document-removal", (record) => {
        record.contention_drive = null;
      }),
    }),
    "head"
  );
  expect(missing.exit).toBe(1);
  expect(missing.failures.join("\n")).toContain("the plan's contention drive did not run");
});

/** postgresLine is a line of PostgreSQL's own log, as postgres-start's line prefix writes it. */
function postgresLine(atUs: number, pid: number, text: string): string {
  const iso = new Date(atUs / 1000).toISOString();
  return `${iso.slice(0, 10)} ${iso.slice(11, 23)} UTC [${pid}] dispatch@st_run [unknown] xid=0 ${text}`;
}

test("a long transaction of the head's cold phase fails nothing and is listed; the same in the measured window fails", () => {
  const insert = "insert into artifact_versions (artifact_id) values ($1)";
  const cold: Tx = {
    pid: 610,
    vxid: "7/2",
    from: COLD_LOAD_START + 1 * S,
    to: COLD_LOAD_START + 8 * S,
    query: insert,
    waitType: "IO",
  };
  const coldSearch: Tx = { ...MEANING, pid: 611, vxid: "7/3", from: cold.from, to: cold.to };
  const run = writeRun({
    transactions: [...headTries(), cold, coldSearch],
    r3Cold: {
      Transactions: [{ ...r3Of(cold, 6800), Path: "dispatch/docs.(*Service).writeVersion" }],
    },
  });
  // auto_explain's plan of the insert, the one statement of it past 5 s.
  mkdirSync(join(run, "logs"), { recursive: true });
  writeFileSync(
    join(run, "logs", "postgresql.log"),
    [
      postgresLine(cold.to - 0.5 * S, cold.pid, "LOG:  duration: 6000.000 ms  plan:"),
      `\tQuery Text: ${insert}`,
      "\tInsert on artifact_versions  (cost=0.00..0.01 rows=1 width=0) (actual rows=0.00 loops=1)",
      "\t  Buffers: shared hit=10 read=250",
      "\t  I/O Timings: shared read=3000.500",
      postgresLine(cold.to, 999, "LOG:  duration: 7000.000 ms  plan:"),
      "\tQuery Text: select 1",
      "\tResult  (cost=0.00..0.01 rows=1 width=4) (actual rows=1.00 loops=1)",
      "\t  Buffers: shared hit=1 read=9",
    ].join("\n")
  );
  const result = analyze(run, "head");
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  expect(result.census.transactions).toEqual([]);
  const listed = result.cold_phase.transactions;
  expect(listed).toEqual([
    expect.objectContaining({
      path: "version-insert",
      role: "r1",
      pid: 610,
      vxid: "7/2",
      sampled: "over 5 s",
      code_path: "dispatch/docs.(*Service).writeVersion",
      wait_events: ["IO:advisory"],
      r3: expect.objectContaining({ age_ms: 6800 }),
      pages_read: expect.objectContaining({
        plans: [
          expect.objectContaining({
            pid: 610,
            shared_hit: 10,
            shared_read: 250,
            shared_read_ms: 3000.5,
          }),
        ],
      }),
    }),
    // A census path's long transaction of the cold phase is listed as well: nothing is left out.
    expect.objectContaining({ path: "meaning-search", pid: 611, sampled: "over 5 s", r3: null }),
  ]);
  expect(result.notes.join("\n")).toContain("the cold phase holds 2 transactions open past 5 s");
  // The same transaction in the measured window fails the head. It waits on a lock, not on I/O
  // alone, so the slower storage of this run does not hold its failure back for a rerun.
  const measured: Tx = { ...cold, from: LOAD_END + 3 * S, to: LOAD_END + 10 * S, waitType: "Lock" };
  const failed = analyze(
    writeRun({
      transactions: [...headTries(), measured],
      r3: { Transactions: [r3Of(measured, 6800)] },
    }),
    "head"
  );
  expect(failed.exit).toBe(1);
  expect(failed.failures).toEqual([
    expect.stringMatching(
      /^a version-insert transaction \(pid 610, vxid 7\/2, .*was open at least/
    ),
    `R3 confirmed a version-insert transaction long: 610@${BACKEND_START}#7/2, 6800 ms`,
  ]);
  expect(failed.cold_phase.transactions).toEqual([]);
});

test("an R3 coverage record of the cold phase fails nothing at the head, stays in the cold inventory, and fails the base", () => {
  const record = { Kind: "coverage", Reason: "unresolved", Tx: "601@1#7/1" };
  const gap = { Process: "p1", From: "a", To: "b", Reason: "incomplete observation" };
  const coverage = { r3Cold: { Coverage: [record], Gaps: [gap] } };
  const head = analyze(writeRun(coverage), "head");
  expect(head.failures).toEqual([]);
  expectProtectedPathsPass(head);
  // The measured window's verdict does not read them, and the cold phase keeps every one.
  expect(head.cold_phase.unknown.r3_coverage).toEqual([record]);
  expect(head.cold_phase.unknown.r3_gaps).toEqual([gap]);
  expect(head.notes.join("\n")).toContain(
    "the cold phase's observation is incomplete: 1 R3 coverage records, 1 R3 gaps"
  );
  const base = analyze(writeRun(coverage), "baseline");
  expect(base.failures).toContain(
    "in the cold phase, R3 reports 1 coverage records, observation it left incomplete: unresolved (601@1#7/1)"
  );
});

test("the run records what its cold phase started from and what it ran on, unknowns as unknown", () => {
  // A transaction of the drive's own read of shared_buffers is the recipe's, never the server's.
  const reading: Tx = {
    pid: CACHE_STATE_PID + 2,
    vxid: "9/8",
    from: LOAD_END + 1 * S,
    to: LOAD_END + 9 * S,
    query: "select json_build_object('label', $1) from pg_buffercache",
  };
  const result = analyze(writeRun({ transactions: [...headTries(), reading] }), "head");
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  expect(result.phases.cold.definition).toMatchObject({
    cache_preparation: expect.objectContaining({
      prewarms: [],
      page_cache: expect.stringContaining("not controlled"),
    }),
    postgres_restarted_since_the_first_boot: false,
    page_cache: expect.stringContaining("not controlled"),
    shared_buffers: expect.objectContaining({
      "cold-start": expect.objectContaining({
        hnsw_indexes: [expect.objectContaining({ buffers: 3 })],
      }),
      "measured-start": expect.objectContaining({
        hnsw_indexes: [expect.objectContaining({ buffers: 100 })],
      }),
    }),
  });
  expect(result.resources).toMatchObject({
    processors_online: "16",
    cgroup: { cpu_max: "400000 100000" },
    downward_api: { limits_cpu: null, limits_memory: null },
    gomaxprocs_environment: null,
    server_gomaxprocs: null,
    shared_buffers_bytes: 8192 * 1000,
  });
  // A run that read no state of shared_buffers cannot say what its cold phase started from.
  const dir = writeRun({});
  rmSync(join(dir, "cache-state-cold-start.json"));
  const missing = analyze(dir, "head");
  expect(missing.exit).toBe(1);
  expect(missing.failures).toContain(
    "cache-state-cold-start.json is missing: the run records no state of shared_buffers there"
  );
});

test("the base reproduces an R1 group in the cold phase alone, and the analysis names the phase", () => {
  const cold = (tx: Tx): Tx => ({
    ...tx,
    from: COLD_LOAD_START + 1 * S,
    to: COLD_LOAD_START + 8 * S,
  });
  const transactions = baselineTransactions();
  const groups = transactions.slice(0, R1_STATEMENTS.length).map(cold);
  const waiters = transactions.slice(R1_STATEMENTS.length);
  const run = (confirmCold: boolean) =>
    writeRun({
      transactions: [...groups, ...waiters],
      r3Cold: { Transactions: confirmCold ? groups.map((tx) => r3Of(tx, 7000)) : [] },
      r3: { Transactions: waiters.map((tx) => r3Of(tx, 7000)) },
      waits: sites().map((planned, n) =>
        wait(planned, waiters.slice(n, n + 1), "blocked waiter", "shared")
      ),
    });
  const reproduced = analyze(run(true), "baseline");
  expect(reproduced.failures).toEqual([]);
  expectProtectedPathsPass(reproduced);
  expect(reproduced.notes).toContainEqual(
    expect.stringMatching(
      /^R1 group version-insert reproduces in the cold phase \(1 confirmed by R3; longest open at least/
    )
  );
  // The base's cold data stays the cold phase's: its long transactions are the cold inventory.
  expect(reproduced.cold_phase.transactions.length).toBe(R1_STATEMENTS.length);
  // Seen past 5 s in the cold phase but confirmed by no reading of R3: no reproduction.
  const unconfirmed = analyze(run(false), "baseline");
  expect(unconfirmed.exit).toBe(1);
  expect(unconfirmed.failures).toContain(
    "R1 group version-insert: 1 transactions held one vxid across more than 5 s of samples, and R3 confirmed none of them long"
  );
});

/** wholeWith is the default whole window's statements with the embedding commit's entry row. */
function wholeWith(row: StatementRow): StatementRow[] {
  return R1_STATEMENTS.map((query, n) =>
    query === COMMIT ? row : { queryid: `o${n}`, calls: 3, max_exec_time: 40, query }
  );
}

test("the window's time per block read is a valid pair's, beside production's own pair, with the HNSW cost per row apart", () => {
  const result = analyze(
    writeRun({
      measuredStartStatements: [commitRow(2, 20, 1000, 2000)],
      measuredEndStatements: wholeWith(commitRow(6, 60, 1800, 2800)),
      statements: wholeWith(commitRow(7, 70, 1900, 2900)),
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  const time = result.pressure.time_per_block_read;
  // 800 blocks read in 800 ms over the measured load: 1 ms a block, slower than production's.
  expect(time.measured_window).toMatchObject({
    valid: true,
    problems: [],
    calls: 4,
    rows: 40,
    shared_blks_read: 800,
    shared_blk_read_ms: 800,
    ms_per_block_read: 1,
    elapsed_ms_per_row: 40,
    shared_blk_read_ms_per_row: 20,
    shared_blks_read_per_row: 20,
    shared_blks_hit_per_row: 60,
    rows_per_call: 10,
  });
  // Production's pair, by the same rule and calculation: 826,517.85 ms over 1,203,127 blocks.
  expect(time.production?.pair.valid).toBe(true);
  expect(time.production?.pair.ms_per_block_read).toBeCloseTo(PRODUCTION_MS_PER_READ, 12);
  expect(time.production?.pair.ms_per_block_read).toBeCloseTo(0.68697, 5);
  expect(time.production?.reads_at).toEqual([PRODUCTION_READS.read2.at, PRODUCTION_READS.read3.at]);
  expect(time.storage).toBe("slower");
  expect(result.pressure.hnsw_insert_cost).toMatchObject({
    production_reported: {
      shared_blk_read_ms: 88_100,
      rows: 194,
      shared_blk_read_ms_per_row: 88_100 / 194,
    },
    measured_window: {
      shared_blk_read_ms_per_row: 20,
      elapsed_ms_per_row: 40,
      shared_blks_read_per_row: 20,
    },
    cold_phase_since_the_reset: [expect.objectContaining({ calls: 2, rows: 20 })],
    tail: expect.objectContaining({ valid: true, calls: 1, rows: 10 }),
  });
});

test.each<[string, Case]>([
  [
    "stats_since changed",
    { measuredEndStatements: wholeWith({ ...COMMIT_END, stats_since: "2026-12-09 21:00:00+00" }) },
  ],
  ["is not in the read at the measured window's start", { measuredStartStatements: [] }],
  [
    "is not in the read at the measured window's start",
    { measuredEndStatements: wholeWith({ ...COMMIT_END, toplevel: false }) },
  ],
  ["'s rows fell from 8 to 6", { measuredStartStatements: [commitRow(1, 8, 10, 5)] }],
  ["shared_blks_read did not rise", { measuredStartStatements: [commitRow(1, 2, 40, 5)] }],
  ["lacks stats_since", { measuredStartStatements: [{ ...COMMIT_START, stats_since: undefined }] }],
  ["lacks userid", { measuredStartStatements: [{ ...COMMIT_START, userid: "" }] }],
  ["appears twice", { measuredStartStatements: [COMMIT_START, COMMIT_START] }],
  [
    "lacks shared_blks_read",
    { measuredStartStatements: [{ ...COMMIT_START, shared_blks_read: -1 }] },
  ],
  [
    "is not in the read at the measured window's start",
    { measuredEndStatements: wholeWith({ ...COMMIT_END, userid: "11" }) },
  ],
  [
    "is not in the read at the measured window's start",
    { measuredEndStatements: wholeWith({ ...COMMIT_END, dbid: "6" }) },
  ],
  [
    "is not in the read at the measured window's start",
    { measuredEndStatements: wholeWith({ ...COMMIT_END, queryid: "other" }) },
  ],
])("a pair of reads rejects %s", (problem, given) => {
  const noPair =
    "the measured window has no valid pair of reads of the embedding commit's statement";
  for (const expectation of ["head", "baseline"] as const) {
    const result = analyze(writeRun(given), expectation);
    expect(result.exit).toBe(1);
    expect(result.failures).toContainEqual(expect.stringContaining(noPair));
    expect(result.failures).toContainEqual(expect.stringContaining(problem));
    expect(result.pressure.time_per_block_read.measured_window.ms_per_block_read).toBeNull();
  }
});

test("production's pair counts by the same rule, and a head without it or without its base run does not pass", () => {
  const productionFile = (read3: Record<string, unknown>) => {
    const path = join(work, `production-${runs++}.json`);
    writeFileSync(path, JSON.stringify({ ...PRODUCTION_READS, read3 }));
    return path;
  };
  const { toplevel: _, ...withoutToplevel } = PRODUCTION_READS.read3;
  for (const [read3, problem] of [
    [{ ...PRODUCTION_READS.read3, stats_since: "2026-12-01T00:00:00Z" }, "stats_since changed"],
    [withoutToplevel, "lacks toplevel"],
    [{ ...PRODUCTION_READS.read3, calls: 1 }, "'s calls fell"],
  ] as const) {
    const result = analyzeRaw(writeRun({}), "head", [
      "--production-io",
      productionFile(read3),
      "--compared-run",
      BASE_RUN,
    ]);
    expect(result.exit).toBe(1);
    expect(result.failures).toEqual([
      expect.stringMatching(new RegExp(`^production's two reads are no valid pair: .*${problem}`)),
    ]);
  }
  const noProduction = analyzeRaw(writeRun({}), "head", ["--compared-run", BASE_RUN]);
  expect(noProduction.exit).toBe(1);
  expect(noProduction.failures).toEqual([expect.stringMatching(/^no --production-io: /)]);
  const noBase = analyzeRaw(writeRun({}), "head", ["--production-io", PRODUCTION_IO]);
  expect(noBase.exit).toBe(1);
  expect(noBase.failures).toEqual([expect.stringMatching(/^no --compared-run: /)]);
  // A base run on other processors is no base run of this head.
  const otherBase = join(work, `base-other-${runs++}`);
  writeBaseRun(otherBase, inputs, { ...RESOURCES, processors_online: "4" });
  const other = analyzeRaw(writeRun({}), "head", [
    "--production-io",
    PRODUCTION_IO,
    "--compared-run",
    otherBase,
  ]);
  expect(other.exit).toBe(1);
  expect(other.failures).toEqual([`resources.json is not the compared base run's (${otherBase})`]);
  // The head's record stands beside the base's share.
  const beside = analyze(writeRun({}), "head");
  expectProtectedPathsPass(beside);
  expect(beside.pressure.compared_run).toMatchObject({
    same: { "inputs.json": true, "resources.json": true, "postgres-settings.json": true },
    pressure: { measured_window: { read_share: { read_share: 0.6 } } },
  });
  // A base run that is no run under production's cache pressure, or whose time per block read
  // has no valid pair, is no base run of this head.
  for (const [given, failure] of [
    [
      { share: 0.4 },
      /^the compared base run \(.*\) read 0\.400 of embeddings_cosine's block accesses from outside the buffer cache, not at least 0\.521/,
    ],
    [
      { share: null },
      /^the compared base run \(.*\) read no share of embeddings_cosine's block accesses/,
    ],
    [
      { validPair: false },
      /^the compared base run \(.*\) has no valid pair of reads of the embedding commit/,
    ],
  ] as const) {
    const weakBase = join(work, `base-weak-${runs++}`);
    writeBaseRun(weakBase, inputs, RESOURCES, given);
    const weak = analyzeRaw(writeRun({}), "head", [
      "--production-io",
      PRODUCTION_IO,
      "--compared-run",
      weakBase,
    ]);
    expect(weak.exit).toBe(1);
    expect(weak.failures).toEqual([expect.stringMatching(failure)]);
  }
});

test("a transaction open across the measured window's start is in the cold inventory and judged in the measured window", () => {
  const spanning: Tx = {
    pid: 640,
    vxid: "7/40",
    from: LOAD_START - 30 * S,
    to: LOAD_START + 0.04 * S,
    query: "select 1",
  };
  const result = analyze(writeRun({ transactions: [...headTries(), spanning] }), "head");
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  expect(result.cold_phase.transactions).toContainEqual(
    expect.objectContaining({ path: "other", pid: 640, vxid: "7/40", sampled: "over 5 s" })
  );
  expect(result.census.transactions).toContainEqual(
    expect.objectContaining({ path: "other", pid: 640, vxid: "7/40" })
  );
});

test("the head's note of an incomplete cold observation names the problems of R3's cold reading", () => {
  const late = new Date((COLD_LOAD_START + 5 * S) / 1000).toISOString();
  const result = analyze(writeRun({ r3Cold: { From: late } }), "head");
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  expect(result.notes).toContainEqual(
    expect.stringMatching(
      /^the cold phase's observation is incomplete: 0 R3 coverage records, 0 R3 gaps, [1-9][0-9]* problems of R3's cold reading \(in the cold phase, /
    )
  );
});

test("a pass counts only on storage no faster than production's, and an I/O-wait failure on slower storage waits for a rerun", () => {
  // 30 blocks read in 10 ms: 0.333 ms a block, faster than production's 0.687.
  const faster: Case = { measuredEndStatements: wholeWith(commitRow(3, 6, 40, 15)) };
  const fast = analyze(writeRun(faster), "head");
  expect(fast.exit).toBe(1);
  expect(fast.pressure.time_per_block_read.storage).toBe("faster");
  expect(fast.failures).toEqual([
    expect.stringMatching(
      /^the drive's storage is faster per block read than production's \(0\.333.* ms against 0\.6869.* ms\), so its pass does not count/
    ),
  ]);
  const insert: Tx = {
    pid: 620,
    vxid: "7/9",
    from: LOAD_END + 3 * S,
    to: LOAD_END + 10 * S,
    query: "insert into artifact_versions (artifact_id) values ($1)",
    waitType: "IO",
  };
  const withInsert = (tx: Tx, given: Case = {}) =>
    writeRun({
      transactions: [...headTries(), tx],
      r3: { Transactions: [r3Of(tx, 7000)] },
      ...given,
    });
  // On the default run's slower storage, waiting on I/O at every sample: neither a pass nor a
  // failure until a run on storage no slower than production's.
  const slow = analyze(withInsert(insert), "head");
  expect(slow.exit).toBe(1);
  expect(slow.verdict).toBe("rerun on storage no slower than production's");
  expect(slow.failures).toEqual([
    expect.stringMatching(
      /^on storage slower per block read than production's \(0\.8333.* ms against 0\.6869.* ms\), the long transactions of an R1 group or a moved wait below waited on I\/O at every sample/
    ),
    expect.stringMatching(
      /^a version-insert transaction \(pid 620, vxid 7\/9, .*was open at least .* ms, waiting on I\/O at each of its \d+ samples$/
    ),
    `R3 confirmed a version-insert transaction long: 620@${BACKEND_START}#7/9, 7000 ms`,
  ]);
  // The same transaction with another wait among its samples fails.
  const locked = analyze(withInsert({ ...insert, waitType: "Lock" }), "head");
  expect(locked.verdict).toBe("fail");
  expect(locked.io_wait_alone_on_slower_storage).toEqual([]);
  // On faster storage the I/O-wait transaction fails: a rerun is only for slower storage.
  const fastIO = analyze(withInsert(insert, faster), "head");
  expect(fastIO.verdict).toBe("fail");
  expect(fastIO.failures).toContainEqual(
    expect.stringMatching(/^a version-insert transaction \(pid 620, .*was open at least/)
  );
  // Another failure beside it fails the run, and the I/O-wait lines stay in the notes.
  const missingWait = analyze(
    withInsert(insert, { waits: headWaits().filter((record) => record.id !== "ask-create") }),
    "head"
  );
  expect(missingWait.verdict).toBe("fail");
  expect(missingWait.notes).toContainEqual(
    expect.stringMatching(/^on storage slower per block read than production's/)
  );
});

test("the base needs 0.521 of embeddings_cosine's accesses read from outside the buffer cache; the head records its share", () => {
  const floor =
    "below the base's floor of 0.521, so it is no run under production's cache pressure";
  const base = analyze(
    baselineRun(() => true),
    "baseline"
  );
  expect(base.failures).toEqual([]);
  expect(base.pressure.measured_window.read_share).toMatchObject({
    valid: true,
    read_share: 0.6,
    accesses: 1000,
  });
  const atFloor = analyze(
    baselineRun(() => true, { indexAccesses: { read: 521, hit: 479 } }),
    "baseline"
  );
  expect(atFloor.failures).toEqual([]);
  const under = analyze(
    baselineRun(() => true, { indexAccesses: { read: 400, hit: 600 } }),
    "baseline"
  );
  expect(under.exit).toBe(1);
  expect(under.failures).toEqual([
    `the measured window read 0.400 of embeddings_cosine's 1000 block accesses from outside the buffer cache, ${floor}`,
  ]);
  // The head, whose own fix may remove index accesses, records its share and is not held to it.
  const head = analyze(writeRun({ indexAccesses: { read: 400, hit: 600 } }), "head");
  expect(head.failures).toEqual([]);
  expect(head.pressure.measured_window.read_share).toMatchObject({
    read_share: 0.4,
    accesses: 1000,
  });
  // A window with no access of the index, or with no read at its end, gives no share at all.
  const none = analyze(writeRun({ indexAccesses: { read: 0, hit: 0 } }), "head");
  expect(none.exit).toBe(1);
  expect(none.failures).toContainEqual(
    expect.stringContaining("no block of embeddings_cosine was accessed between the two reads")
  );
  const dir = writeRun({});
  rmSync(join(dir, "cache-state-measured-end.json"));
  const unread = analyze(dir, "baseline");
  expect(unread.exit).toBe(1);
  expect(unread.failures).toContainEqual(
    expect.stringContaining("cache-state-measured-end.json is missing")
  );
  // Reset, identity, decreasing or missing counters never manufacture a valid share.
  for (const [change, problem] of [
    [{ database_stats_reset: "2026-12-09T20:00:00Z" }, "statistics were reset"],
    [
      {
        index_statio: [
          {
            index: "embeddings_cosine",
            indexrelid: "other",
            idx_blks_read: 1600,
            idx_blks_hit: 1400,
          },
        ],
      },
      "another index at the end",
    ],
    [
      {
        index_statio: [
          { index: "embeddings_cosine", indexrelid: "16400", idx_blks_read: 1, idx_blks_hit: 1400 },
        ],
      },
      "block counts fell",
    ],
    [
      { index_statio: [{ index: "embeddings_cosine", indexrelid: "16400", idx_blks_hit: 1400 }] },
      "invalid block counts or identity",
    ],
  ] as const) {
    const run = writeRun({});
    const path = join(run, "cache-state-measured-end.json");
    const before = JSON.parse(readFileSync(path, "utf8"));
    writeFileSync(path, JSON.stringify({ ...before, ...change }));
    const invalid = analyze(run, "head");
    expect(invalid.exit).toBe(1);
    expect(invalid.pressure.measured_window.read_share.valid).toBe(false);
    expect(invalid.failures).toContainEqual(expect.stringContaining(problem));
  }
  // Each case is an analysis process of its own, a dozen in all, so the test outruns bun's 5 s
  // default on a busy machine; nothing in it waits on a clock.
}, 60_000);

test("a fixture's embeddings_cosine under 2.58 times shared_buffers, or a run without track_io_timing, is no run", () => {
  const exact = analyze(writeRun({ indexBytes: (8192 * 1000 * 258) / 100 }), "head");
  expect(exact.failures).toEqual([]);
  const small = analyze(writeRun({ indexBytes: 8192 * 2500 }), "head");
  expect(small.exit).toBe(1);
  expect(small.failures).toEqual([
    "embeddings_cosine is 20480000 bytes, 2.500 times shared_buffers (8192000 bytes), below the 2.58 production's index puts on its buffer cache",
  ]);
  const untimed = analyze(
    baselineRun(() => true, { settings: { ...SETTINGS, track_io_timing: "off" } }),
    "baseline"
  );
  expect(untimed.exit).toBe(1);
  expect(untimed.failures).toEqual([
    `track_io_timing was "off" for the run, not on, so no read's time is measured`,
  ]);
});

/** fillLine is duty's line of one leased pass, as the server's log writes it. */
function fillLine(outcome: string, lease: string, extra = ""): string {
  return `time=2026-12-09T20:10:23.611Z level=INFO msg="dispatch duty: leased pass ${outcome}" lease=${lease}${extra}`;
}

test("the first boot's fills settle on a pass that ran or a period served, never on a held lease", () => {
  const served = " due=2026-12-09T20:10:23.5Z period=2026-12-09T20:00:00Z";
  const log = [
    fillLine("ran", "search-items-fill"),
    fillLine("skipped", "embeddings-project-key-fill"),
    fillLine("skipped", "embeddings-project-key-fill", served),
    fillLine("ran", "block-index", served),
    fillLine("cut short by shutdown; its period is left unserved", "text-tree-fill"),
  ].join("\n");
  const { settled, cut } = fillsSettled(log);
  expect(settled.map((entry) => [entry.lease, entry.outcome])).toEqual([
    ["search-items-fill", "ran"],
    ["embeddings-project-key-fill", "period served"],
  ]);
  expect(cut).toEqual(["text-tree-fill"]);
});

test("fills waits for every fill pass, and fails on a pass cut short, a server gone or its bound", async () => {
  const fills = async (lines: string[], pid: number, limit: number) => {
    const dir = join(work, `fills-${runs++}`);
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, "boot1.log"), lines.join("\n"));
    const run = Bun.spawn(
      [
        process.execPath,
        SCRIPT,
        "fills",
        "--log",
        join(dir, "boot1.log"),
        "--pid",
        String(pid),
        "--limit-s",
        String(limit),
        "--out",
        join(dir, "fills.json"),
      ],
      { stdout: "pipe", stderr: "pipe" }
    );
    const exit = await run.exited;
    return { exit, record: JSON.parse(readFileSync(join(dir, "fills.json"), "utf8")) };
  };
  const ran = ["embeddings-project-key-fill", "search-items-fill", "text-tree-fill"].map((lease) =>
    fillLine("ran", lease)
  );
  const whole = await fills(ran, process.pid, 5);
  expect(whole.exit).toBe(0);
  expect(whole.record.verdict).toBe("every fill pass ran");
  const cutShort = await fills(
    [
      ...ran.slice(0, 2),
      fillLine("cut short by shutdown; its period is left unserved", "text-tree-fill"),
    ],
    process.pid,
    5
  );
  expect(cutShort.exit).toBe(1);
  expect(cutShort.record.verdict).toBe("the first boot cut short the pass of text-tree-fill");
  // A pid no process holds: the server that owed the pass is gone.
  const gone = await fills(ran.slice(0, 2), 2 ** 31 - 2, 5);
  expect(gone.exit).toBe(1);
  expect(gone.record.verdict).toBe("the server exited before the pass of text-tree-fill ran");
  const bound = await fills(ran.slice(0, 2), process.pid, 1);
  expect(bound.exit).toBe(1);
  expect(bound.record.verdict).toBe("the pass of text-tree-fill had not run within the 1 s bound");
});

/** An embedding commit open past 5 s from just after a cold case's start, which the control must show. */
const COLD_LONG_COMMIT: Tx = {
  pid: 701,
  vxid: "8/1",
  from: COLD_START + 0.1 * S,
  to: COLD_START + 6.2 * S,
  query: COMMIT,
};
/** An embedding commit the stop ended, open across it in the samples before. */
const KILLED_COMMIT: Tx = {
  pid: 702,
  vxid: "8/2",
  from: LOAD_START + 0.1 * S,
  to: COLD_STOP,
  query: COMMIT,
};

/** analyzeCold runs a cold case's analysis as cold-case runs it, beside production's pair. */
function analyzeCold(dir: string, expectation: "head" | "control"): Analysis {
  return analyzeRaw(dir, expectation, [
    "--production-io",
    PRODUCTION_IO,
    ...(expectation === "head" ? ["--compared-run", BASE_RUN] : []),
  ]);
}

test("a cold case's head passes past its outage: the stop's gap, the sampler's errors and the transaction it ended count against nothing", () => {
  for (const kind of ["restart", "failover"] as const) {
    const result = analyzeCold(
      writeRun({ coldCase: { case: kind }, transactions: [KILLED_COMMIT] }),
      "head"
    );
    expect(result.failures).toEqual([]);
    expect(result.verdict).toBe("pass");
    expect(result.exit).toBe(0);
    expect(result.cold_case).toMatchObject({
      case: kind,
      incomplete: [],
      storage: { valid: true, storage: "slower" },
    });
    expect(result.notes).toContainEqual(
      expect.stringMatching(/^the sampler failed \d+ times while PostgreSQL was stopped/)
    );
    expect(result.notes).toContainEqual(
      expect.stringMatching(/before Dispatch reconnected, the outage's: \{"edit":1\}/)
    );
  }
});

test("a cold case's head fails on an embedding commit open past 5 s after the start, and on a 5xx after the reconnection", () => {
  const long = analyzeCold(
    writeRun({ coldCase: { case: "failover" }, transactions: [COLD_LONG_COMMIT] }),
    "head"
  );
  expect(long.verdict).toBe("fail");
  expect(long.exit).toBe(1);
  expect(long.failures).toContainEqual(
    expect.stringMatching(/^an? embedding-commit transaction \(pid 701, .*was open at least/)
  );
  const answered = analyzeCold(
    writeRun({
      coldCase: {
        case: "restart",
        requests: [
          {
            kind: "edit",
            sent_us: COLD_RECONNECT + 0.1 * S,
            end_us: COLD_RECONNECT + 0.2 * S,
            status: 500,
          },
        ],
      },
    }),
    "head"
  );
  expect(answered.verdict).toBe("fail");
  expect(answered.failures).toEqual([
    "edit: 1 answers of 5xx or none to requests sent after Dispatch reconnected",
  ]);
});

test("a cold case on storage faster per block read than production's does not pass", () => {
  // 30 blocks read in 10 ms after the start: 0.333 ms a block, below production's 0.687.
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "failover" },
      measuredEndStatements: wholeWith(commitRow(3, 6, 40, 15)),
    }),
    "head"
  );
  expect(result.cold_case).toMatchObject({ storage: { valid: true, storage: "faster" } });
  expect(result.verdict).toBe("fail");
  expect(result.exit).toBe(1);
  expect(result.failures).toEqual([
    expect.stringMatching(/^the drive's storage is faster per block read than production's/),
  ]);
});

test("a control that does not reproduce the cold long transaction is reported, never passed", () => {
  const missed = analyzeCold(writeRun({ coldCase: { case: "restart" } }), "control");
  expect(missed.verdict).toBe("not reproduced");
  expect(missed.exit).toBe(1);
  expect(missed.cold_case).toMatchObject({ reproduced: false, cold_long_transactions: [] });
  expect(missed.failures).toContainEqual(
    expect.stringMatching(/^the control did not reproduce the cold long transaction/)
  );
  // The positive control: the same case with the long commit reproduces.
  const shown = analyzeCold(
    writeRun({ coldCase: { case: "restart" }, transactions: [COLD_LONG_COMMIT] }),
    "control"
  );
  expect(shown.verdict).toBe("reproduced");
  expect(shown.exit).toBe(0);
  expect(shown.cold_case).toMatchObject({ reproduced: true });
  // A drive's run takes no control expectation.
  const drive = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "analyze",
    "--run",
    writeRun({}),
    "--expect",
    "control",
  ]);
  expect(drive.exitCode).toBe(2);
});

test.each([
  [
    "an invalid statement pair",
    {
      measuredStartStatements: [],
      coldCase: { case: "restart" as const, beforeStopStatements: [] },
    },
    /^the measured window has no valid pair of reads of the embedding commit's statement/,
  ],
  [
    "incomplete R3 coverage",
    {
      r3: { Coverage: [{ Kind: "coverage", Reason: "late read", Tx: "701@1#8/1" }] },
      coldCase: { case: "restart" as const },
    },
    /^R3 reports 1 coverage records, observation it left incomplete/,
  ],
])(
  "a control whose embedding commit reproduces on %s is no passing control",
  (_, given, reason) => {
    const result = analyzeCold(writeRun({ ...given, transactions: [COLD_LONG_COMMIT] }), "control");
    // The reproduction is the observed fact; the evidence it stands on is not whole.
    expect(result.cold_case).toMatchObject({ reproduced: true });
    expect(result.verdict).toBe("fail");
    expect(result.exit).toBe(1);
    expect(result.failures).toContainEqual(expect.stringMatching(reason));
  }
);

test.each([
  ["no residency record", { case: "failover", residency: null }, /^residency\.json is missing/],
  [
    "a hint not applied",
    { case: "failover", residency: { ...RESIDENCY, applied: false } },
    /records no page-cache hint applied/,
  ],
  ["no recovery record", { case: "failover", recovery: null }, /^recovery\.txt is missing/],
  [
    "a failover whose start found a clean shutdown",
    { case: "failover", recovery: RECOVERY.restart },
    /holds no crash recovery line/,
  ],
  [
    "a restart whose start ran crash recovery",
    { case: "restart", recovery: RECOVERY.failover },
    /holds no clean shutdown line/,
  ],
  [
    "no reconnection",
    { case: "restart", reconnectedUs: null },
    /^Dispatch is not recorded answering \/healthz/,
  ],
  [
    "an embedder resumed before the window's first read",
    { case: "failover", embedderResumedUs: COLD_STATEMENTS - 0.01 * S },
    /^the stub embedder is not recorded paused before the stop and resumed after/,
  ],
  [
    "an embedding commit counted between the read before the stop and the window's first read",
    { case: "restart", beforeStopStatements: [commitRow(0, 0, 5, 2)], primedCalls: 0 },
    /^the window's first read counts 1 more embedding commit calls/,
  ],
  [
    "a page cache the hint left holding the database",
    {
      case: "failover",
      residency: { ...RESIDENCY, database: { ...RESIDENCY.database, resident_after: 100 } },
    },
    /^the page cache still held 100 of the database's 4000 pages/,
  ],
] as const)("a cold case with %s is incomplete", (_, coldCase, reason) => {
  for (const expectation of ["head", "control"] as const) {
    const result = analyzeCold(
      writeRun({ coldCase: { ...coldCase }, transactions: [COLD_LONG_COMMIT] }),
      expectation
    );
    expect(result.verdict).toBe("incomplete");
    expect(result.exit).toBe(1);
    expect(result.cold_case).toMatchObject({ incomplete: [expect.stringMatching(reason)] });
  }
});

test("a missing entry of the window's first read leaves no pair, whatever stats_since its later read shows", () => {
  // After a crash that lost the entry and no priming: the end read's stats_since is later than the
  // first read, which still does not make its counters the window's.
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "failover", beforeStopStatements: [] },
      measuredStartStatements: [],
      measuredEndStatements: wholeWith({
        ...commitRow(2, 4, 30, 25),
        stats_since: "2027-01-15 08:00:11.300000+00",
      }),
    }),
    "head"
  );
  expect(result.pressure.time_per_block_read.measured_window).toMatchObject({
    valid: false,
    ms_per_block_read: null,
  });
  expect(result.pressure.time_per_block_read.measured_window.problems).toContainEqual(
    expect.stringMatching(/is not in the read at the measured window's start/)
  );
  expect(result.cold_case).toMatchObject({ storage: { valid: false, ms_per_block_read: null } });
  expect(result.verdict).toBe("fail");
  expect(result.exit).toBe(1);
});

test("the priming execution is the only call the window's first read may add to the read before the stop", () => {
  // One call more than before the stop, which the no-row priming made: the barrier held. The nested
  // entries the priming's EXPLAIN leaves (`prepare st_try as update embeddings ...`, toplevel false)
  // are no commits of Dispatch's, in the barrier's count or in the window's pair.
  const nested = {
    ...commitRow(3, 0, 0, 0),
    queryid: "9",
    toplevel: false,
    query: `prepare st_try as ${COMMIT}`,
  };
  const primed = analyzeCold(
    writeRun({
      coldCase: { case: "restart", beforeStopStatements: [commitRow(0, 0, 5, 2)], primedCalls: 1 },
      measuredStartStatements: [COMMIT_START, nested],
      measuredEndStatements: [...wholeWith(COMMIT_END), nested],
    }),
    "head"
  );
  expect(primed.cold_case).toMatchObject({
    incomplete: [],
    outage: { primed_calls: 1, commit_calls_landed_before_first_read: 0 },
  });
  expect(primed.verdict).toBe("pass");
});

test("a cold case's head fails on a census path's transaction past 5 s after the start, which a drive lists in its census", () => {
  const search: Tx = {
    pid: 703,
    vxid: "8/3",
    from: COLD_START + 0.1 * S,
    to: COLD_START + 6.2 * S,
    query: MEANING.query,
  };
  const cold = analyzeCold(
    writeRun({
      coldCase: { case: "failover" },
      transactions: [search],
      r3: { Transactions: [r3Of(search, 6000)] },
    }),
    "head"
  );
  expect(cold.verdict).toBe("fail");
  expect(cold.exit).toBe(1);
  expect(cold.failures).toContainEqual(
    expect.stringMatching(/transaction \(pid 703, vxid 8\/3, .*was open at least/)
  );
  expect(cold.failures).toContainEqual(
    expect.stringMatching(/^R3 confirmed an? \S+ transaction long: 703@/)
  );
  // The drive keeps its census: the same path's long transaction in a drive's measured window
  // fails nothing there ("an unrelated path's confirmed long transaction goes into the census").
});
