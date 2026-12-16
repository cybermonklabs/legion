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
import { createHash } from "node:crypto";
import {
  chmodSync,
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  unlinkSync,
  utimesSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { gunzipSync, gzipSync } from "node:zlib";
import type { SQL } from "bun";
import productionPathTable from "../internal/dispatch/causepaths/paths.json";
import {
  ACTIVITY_INTERVAL_MS,
  ACTIVITY_LOCKS,
  ACTIVITY_OPEN,
  type ActivityRecord,
  type ActivitySighting,
  ATTACH_AWAITED_STATE,
  ATTACH_CANARY_SETTLED,
  ATTACH_EMBEDDING_WRITE,
  ATTACH_KEY_STATEMENT,
  ATTACH_ROLLED_BACK_LINE,
  ATTACH_STAGED_STATE,
  type AttachLivenessRun,
  type AttachOwnerState,
  type AttachSample,
  AUX_APPLICATION,
  activityGap,
  admitMeasuredServer,
  admitsLaterPass,
  admittedToB5,
  armLeftStanding,
  arrayParamHas,
  attachAttempts,
  attachComplete,
  attachCopyState,
  attachDebt,
  attachLivenessCase,
  awaitQuietComments,
  BACKLOG_COHORT_CHUNK,
  BACKLOG_COHORT_LIMIT,
  type BacklogCohort,
  type BootCohort,
  BUDGET_DEBT,
  beginAttempt,
  blockIndexPasses,
  bootServer,
  boundedCase,
  boundedRefusals,
  boundedShutdownEvidence,
  browserDeleteUpdate,
  browserParagraphUpdate,
  budgetRate,
  COLD_KEPT_FRACTION,
  COLD_RESET_LIMITS,
  COLD_TARGETS,
  CONCURRENT_INDEX_BUILD,
  COPY_RULE_APPLICATIONS,
  type ColdReset,
  type ColdTarget,
  type CommentListBuild,
  type CommentListIO,
  type CommentListRead,
  type ContentionRecord,
  call,
  caseReasons,
  caseSpelling,
  catalogIndex,
  changedWindowMarkdown,
  chooseKeptList,
  ciRecordPut,
  claimCommitCase,
  claimDriveSpec,
  cohortBackends,
  cohortBoot,
  cohortChunks,
  coldQualification,
  commentListFormPair,
  commentListKept,
  commentListReach,
  commentListRead,
  commentListRecord,
  commentListRequired,
  commentListSpeedSummary,
  commentListUnwarmed,
  commitWrote,
  completionProbe,
  confirmCohort,
  contentionVerdict,
  coverageDriveSpec,
  DECISIONS_STEP_HELD,
  DELIVERY_HEAD_REFUSAL,
  type DebtToken,
  type DrainPoll,
  debtTokenRead,
  debtWrittenRead,
  drainRetired,
  drainSettled,
  driveNeedsRetry,
  dsnTimerProblems,
  EVIDENCE_SETTING_PATHS,
  endSite,
  estimateMs,
  evidenceWaiver,
  type FillBatch,
  FOREIGN_IDENTITY,
  fillBatchCase,
  fillBatchOf,
  fillsSettled,
  firstAdmitted,
  furtherProblems,
  goDurationMs,
  HOLDS,
  historyReplacedClosed,
  holdOutboxPublisher,
  hookName,
  intendedWaiters,
  invocationWitness,
  KEY_FILL_STAGE,
  KEY_FILL_TARGET,
  type LivenessHistory,
  type LivenessOwner,
  LONGEST_WRITER_BOUND_S,
  type LoadSpanRead,
  type LoggedWindow,
  livenessCase,
  lockWaitBudget,
  lockWaitOwners,
  lockWaitSchedule,
  loggedReadTies,
  loggedTransactions,
  MAIN_WAITS_REFUSAL,
  MAIN_WAITS_TRY_SITES,
  MEANING_CASE_IDS,
  MEANING_ONLY_SITES,
  type MeaningCatalog,
  type MeaningFigures,
  type MeaningVectorsRead,
  markAfterTriggers,
  meaningBoundedCase,
  meaningFillBatch,
  meaningSummary,
  meaningVectorsVerdict,
  measureCommentList,
  NOWAIT_REWRITE_LINE,
  NOWAIT_REWRITE_WRITERS,
  type NodePauseInput,
  newLockWaitsFile,
  notApplicableAtBase,
  OWED_CLAIMED,
  OWED_STAGE,
  OWED_TEXT_DIGEST,
  OWED_TEXT_HASH,
  OWED_THROTTLE_STAGE,
  OWNER_REPAIR_LINE,
  type OwnerSource,
  observationHealth,
  owedDriveSpec,
  owedRetryDriveSpec,
  ownerlessRefusals,
  type ParkedRead,
  PLANNING_CATALOGS,
  PUBLISHER_HOLD_SHARE_STATEMENT,
  pageCacheArgv,
  parkedState,
  pgTextArray,
  pickProtectedRead,
  postgresScramVerifier,
  postWindowBounds,
  postWindowLoadStopped,
  postWindowStorage,
  prepareQuietOwners,
  probeSend,
  productionPathTableProblems,
  RECONCILE_HEAD_REFUSAL,
  RECONCILE_HEADS,
  RECORD_WATCH_REFUSAL,
  REFUSAL_LINES,
  type ReadError,
  type ReadWitness,
  type RecoverySnapshot,
  type RefusalBacklogRecord,
  type RefusedOwner,
  type RestartAdmission,
  ROLE_TIMER,
  ROW_CLAIMED,
  ROW_TEXT_DIGEST,
  type RoleTimerRecord,
  readGitSource,
  readRollbackRows,
  readWitnessMissing,
  reconcileEvidence,
  reconcileProblems,
  recordCohort,
  refusalBacklogSection,
  refusedAfterMs,
  renewDriveSpec,
  repairArrivals,
  requireCold,
  restageUntilStopped,
  restartAuxServer,
  retireCohort,
  retireIntake,
  retryDriveSpec,
  roleSettings,
  roleTimerStatements,
  rollbackLines,
  rollbackTable,
  rowHoldStatements,
  runSiteCleanups,
  SampleOutput,
  SERVER_WRITER_PREFIXES,
  type SearchExclusionRecord,
  type ServerTransaction,
  SITES,
  type SmallCase,
  SOURCE_COPIED,
  SPANS_AFTER_MS,
  type StagedProof,
  SWEEP_ELIGIBILITY_MARGIN_S,
  sampledStarts,
  samplerCoverage,
  searchExclusionCase,
  searchIndexBuildState,
  searchTransactions,
  serverTransactions,
  serverWriterPrefixProblems,
  setEvidenceWaiver,
  setupSite,
  shutdownProblems,
  siteBootId,
  siteBounds,
  siteCaller,
  siteEndpoint,
  sizeUtility,
  spansBoots,
  stagedOwners,
  stallProblems,
  standingReadError,
  startActivitySampler,
  startListenerGate,
  startOf,
  statementExecutions,
  statementLogWitness,
  storageGate,
  THROTTLE_ROW_STAGE,
  type ThrottleArm,
  type TimerInventory,
  type TimerWindow,
  type TryDrive,
  taskProgressProof,
  throttleCancel,
  throttleConsumed,
  throttleText,
  timerInventory,
  timerJudgement,
  timerLog,
  timerWindowsOf,
  tokenAsOf,
  transactionEvidence,
  tryDriveCase,
  tryDriveOrder,
  tryRefusals,
  txFigures,
  uncoveredMs,
  WATERMARK_MADE_HOLD,
  type WaitRecord,
  WITNESS_LOG_PREFIX,
  type WindowRow,
  type WindowState,
  WRITER_BOUNDS,
  type WriterDrive,
  waitProblems,
  watchProtectedRead,
  windowInvocations,
  windowOwnerId,
  windowRowAttempts,
  windowRowCase,
  withCommitTimes,
  withinBound,
  withPostWindowStorage,
  withSamplerCoverage,
  writeLockWaits,
  writerDriveProof,
  writerDriveReason,
  writerName,
  writerReach,
} from "./short-transactions";

test("the production path table covers every driven moved-wait site", () => {
  expect(productionPathTableProblems()).toEqual([]);
});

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
  contention?: { release_after_ms: number; deadline_ms: number; from?: "held"; reason: string };
  base_bound?: { bound_ms: number; bound: string };
  read_witness?: string;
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
  /** Repeated simple-protocol transactions may report the same start. */
  xactStart?: number;
  query: string;
  waitType?: string;
  application?: string;
  queryId?: string | null;
  idleStateChangeUs?: number;
  statementRuns?: {
    from: number;
    to: number;
    queryId: string;
    query: string;
    queryStartUs?: number;
  }[];
  /** One final activity report after the lock reader no longer sees this id. */
  tailXactStart?: number;
  /** Its backend's start, BACKEND_START by default. */
  backendStart?: number;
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
  /** The lower bound of its start (longtx.Transaction.Opened), where the record names one. */
  Opened?: string;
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

/**
 * A read's record of pg_stat_statements' own state, as short-transactions.sh st_statements writes
 * it beside the read. The postmaster's start is the one the cache states give; a cold case's reads
 * after its new start carry COLD_START instead.
 */
const STATEMENTS_STATE = {
  pg_stat_statements_max: 10000,
  pg_stat_statements_save: true,
  dealloc: 0,
  stats_reset_us: T0 - 7200 * S,
  postmaster_start_us: T0 - 3600 * S,
};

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
  debug_io_direct: "",
};

/** writeShared writes the files a compared run must share with the run it is compared with. */
function writeShared(dir: string, runInputs: unknown, resources: unknown): void {
  writeFileSync(join(dir, "inputs.json"), JSON.stringify(runInputs));
  writeFileSync(join(dir, "resources.json"), JSON.stringify(resources));
  writeFileSync(join(dir, "postgres-settings.json"), JSON.stringify(SETTINGS));
}

/**
 * writeBaseRun writes a base run's shared files and its analysis' cache pressure into dir: by
 * default a share of 0.6 and a valid pair of reads of the embedding commit, over its load span,
 * which a head is compared with, and over its whole measured window alike.
 */
function writeBaseRun(
  dir: string,
  runInputs: unknown,
  resources: unknown,
  pressure: { share?: number | null; validPair?: boolean } = {}
): void {
  mkdirSync(dir, { recursive: true });
  writeShared(dir, runInputs, resources);
  const span = {
    read_share: {
      read_share: pressure.share === undefined ? 0.6 : pressure.share,
      accesses: 1000,
    },
  };
  const pair = { valid: pressure.validPair ?? true, ms_per_block_read: 1 };
  writeFileSync(
    join(dir, "analysis.json"),
    JSON.stringify({
      postgres_container: { counted: true },
      pressure: {
        load_span: span,
        measured_window: span,
        time_per_block_read: { load_span: pair, measured_window: pair },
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
  /** The lock-wait phase's arm, the head's by default; the base's leaves main's meaning sites out. */
  arm?: "head" | "base";
  /**
   * The length proof's records (Verification v30): by default the role setting made before the
   * window and read at each window's start and end (role-timer.json), a clean inventory of the
   * code's timers, a boot that took the span setting, and no PostgreSQL log; null writes none.
   */
  timer?: {
    role?: RoleTimerRecord | null;
    inventory?: TimerInventory | null;
    serverLog?: string[];
    pgLog?: string[];
  };
  /**
   * The refusal backlog sampler's record (refusal-backlog.json); by default backlogs that stay
   * flat, read from the run's first boot to past its window, with no refusal; null writes none.
   */
  backlog?: RefusalBacklogRecord | null;
  /** The measured load's end in run.json, LOCK_END by default: it runs on through the lock-wait phase. */
  loadEndUs?: number;
  /** The lock-wait phase's start in run.json, LOAD_END by default: the load span's end. */
  lockStartUs?: number;
  /**
   * "none": a drive with no lock-wait phase (--lock-waits none), whose inputs say so, whose
   * measured window ends with the load span (its load ends at LOAD_END by default) and which
   * writes no lock-waits.json.
   */
  lockWaitPhase?: "none";
  /**
   * The reads at the load span's end: the moment they began in run.json (LOAD_END and 5 ms by
   * default), pg_stat_statements' rows there (by default the measured load's end's), and
   * embeddings_cosine's blocks read and found in the buffer cache from the measured window's start
   * to there (by default indexAccesses).
   */
  loadSpanReadUs?: number;
  loadSpanEndStatements?: StatementRow[];
  loadSpanAccesses?: { read: number; hit: number };
  /**
   * The measured load's records (load/measured/requests.ndjson.gz); by default every request the
   * inputs' rates schedule from LOAD_START until the load's end, each sent 2 ms after its slot.
   */
  requests?: Record<string, unknown>[];
  /** R3's reading of the measured window (r3.json). */
  r3?: R3Case;
  /** R3's reading of the cold phase (r3-cold.json). */
  r3Cold?: R3Case;
  /**
   * pg_stat_statements' rows over the whole window (statements.json); by default a call of each
   * R1 group's statement, all in the measured window, and the embedding commit's COMMIT_END. The
   * read before the measured boot defaults to no entry, the read at the measured window's start
   * to COMMIT_START, and the one at the measured load's end to the whole window's rows.
   */
  statements?: StatementRow[];
  coldStartStatements?: StatementRow[];
  measuredStartStatements?: StatementRow[];
  measuredEndStatements?: StatementRow[];
  /**
   * Each read's record of pg_stat_statements' own state, by the read's file: the fields that
   * replace STATEMENTS_STATE's, or null, which leaves that record out of the run directory.
   */
  statementStates?: Record<
    string,
    (Partial<typeof STATEMENTS_STATE> & { read_us?: number | null }) | null
  >;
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
  /**
   * run.json's meaning_catalog_generation; by default `{ ran: false }`, as a drive with no
   * --meaning-catalog-command records it, and null leaves it out, as a run of an older recipe.
   */
  catalogGeneration?: Record<string, unknown> | null;
  /** The sampler took no sample in this span, as when its loop was held off. */
  missedSamples?: { from: number; to: number };
  missedSpans?: { from: number; to: number }[];
  extraTimeUs?: number;
  activityEvidence?: false | Record<string, unknown>;
  /** Change a sample's due/woke/sent/answered record to exercise timing causes. */
  activityTiming?: (times: TestPaced) => TestPaced;
  sampleTime?: (time: number) => number;
  /** The second sampler's omitted spans; null leaves out its record. */
  clock?: {
    gaps: { from: number; to: number }[];
    timing?: (times: TestPaced) => TestPaced;
    pid?: number;
    evidence?: false | Record<string, unknown>;
    errors?: { t_us: number; paced: TestPaced; message: string }[];
    errorTotal?: number;
    truncated?: boolean;
  } | null;
  /** The independent lock process; by default it shares only gaps both other processes show. */
  locks?: {
    gaps?: { from: number; to: number }[];
    timing?: (times: TestPaced) => TestPaced;
    pid?: number;
    omitIds?: number[];
    truncated?: boolean;
  } | null;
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
  recoverySnapshot?: ((snapshot: RecoverySnapshot) => void) | null;
  /**
   * The last sample time around the stop, COLD_STOP by default: a fast shutdown ends its sessions
   * after the stop is asked for, so a sample before COLD_STOPPED can still see them, and a server
   * that received the stop before stop_us refuses the sampler from that receipt on.
   */
  sampledUntil?: number;
  /** PostgreSQL's log of the stopped server (logs/postgresql-before.log); none by default. */
  serverLog?: readonly string[];
  /** When the new start's log says it accepts connections; COLD_START + 10 ms by default. */
  readyUs?: number;
  /**
   * Every sampler's first answer after the start; by default the activity sampler's is the first
   * sample from COLD_START + 30 ms on, and the clock and lock samplers' from COLD_START + 50 ms on.
   */
  firstAnswerUs?: number;
  /**
   * A restart's admission record (restart-admission.json), made by restartAdmission and then
   * changed by this; run.json then names it and records RESTART_RELEASE as its client release. A
   * restart without it is a run of a recipe whose restart had no admission barrier.
   */
  restartAdmission?: (admission: RestartAdmission) => void;
}

const COLD_STOP = LOAD_START + 0.3 * S;
const COLD_STOPPED = COLD_STOP + 0.1 * S;
const COLD_START = COLD_STOP + 0.4 * S;
const COLD_STATEMENTS = COLD_START + 0.05 * S;
const COLD_RECONNECT = COLD_START + 0.2 * S;
const CLIENT_RELEASE = COLD_START + 0.03 * S;
const VALIDATION_START = COLD_RECONNECT + 0.05 * S;
const VALIDATION_END = VALIDATION_START + S;

/** The emulation's independent raw barrier, relation-roster and block-level evidence. */
function recoverySnapshot(): RecoverySnapshot {
  const endpoints = [
    { type: "local", address: null, netmask: null },
    { type: "host", address: "0.0.0.0", netmask: "0.0.0.0" },
    { type: "host", address: "::", netmask: "::" },
  ];
  return {
    schema: "short-transactions/recovery-snapshot/v1",
    data_directory: "/fixture/data",
    snapshot_role: "snapshot_fixture",
    snapshot_pid: 2901,
    snapshot_backend_start_us: COLD_START + 0.005 * S,
    postmaster_start_us: COLD_START,
    recovery_ready_us: COLD_START + 0.01 * S,
    statements_started_us: COLD_START + 0.015 * S,
    statements_completed_us: COLD_START + 0.018 * S,
    snapshot_started_us: COLD_START + 0.02 * S,
    snapshot_completed_us: COLD_START + 0.025 * S,
    client_release_us: CLIENT_RELEASE,
    release_verified_us: COLD_START + 0.04 * S,
    hba_before_sha256: "a".repeat(64),
    hba_restored_sha256: "a".repeat(64),
    auto_before_sha256: "b".repeat(64),
    auto_restored_sha256: "b".repeat(64),
    recovery_in_progress: false,
    autovacuum: "off",
    autoprewarm: null,
    rules: [...endpoints, ...endpoints].map((endpoint, n) => ({
      ...endpoint,
      database: ["all"],
      user_name: [n < 3 ? "snapshot_fixture" : "all"],
      auth_method: n < 3 ? "scram-sha-256" : "reject",
      error: null,
    })),
    // Both real-login probes may use the same role; exclusion does not depend on names differing.
    probes: [
      { role: "postgres", blocked: true, code: "28000" },
      { role: "postgres", blocked: true, code: "28000" },
    ],
    other_sessions_before: [],
    other_sessions_after: [],
    prewarms: [],
    relations: [
      ["embeddings", "embeddings", "heap"],
      ["embeddings_cosine", "embeddings", "hnsw"],
      ["embeddings_pkey", "embeddings", "btree"],
      ["document_search", "document_search", "heap"],
      ["document_search_vector", "document_search", "gin"],
      ["document_search_pkey", "document_search", "btree"],
    ].map(([relation, table, method], n) => ({
      relation: relation ?? "",
      table: table ?? "",
      method: method ?? "",
      oid: `${16400 + n}`,
      filenode: `${16400 + n}`,
      bytes: 819200,
      options: method === "gin" ? ["fastupdate=off"] : null,
      blocks: [],
    })),
  };
}

/** A restart's admission: ready 20 ms after the start, and the release 90 ms after that. */
const RESTART_READY = COLD_START + 0.02 * S;
const RESTART_RELEASE = COLD_START + 0.11 * S;

/**
 * restartAdmission is a restart's admission record whose every check holds: its session connected
 * 10 ms after ready, both real logins were refused, no other session was there, embeddings' block
 * counters read the same first and last, and the release came at RESTART_RELEASE.
 */
function restartAdmission(): RestartAdmission {
  const statio = () => ({
    table: {
      heap_blks_read: 900,
      heap_blks_hit: 4000,
      idx_blks_read: 600,
      idx_blks_hit: 3000,
      toast_blks_read: 0,
      toast_blks_hit: 0,
      tidx_blks_read: 0,
      tidx_blks_hit: 0,
    },
    indexes: [
      { index: "embeddings_cosine", idx_blks_read: 500, idx_blks_hit: 2500 },
      { index: "embeddings_pkey", idx_blks_read: 100, idx_blks_hit: 500 },
    ],
  });
  return {
    schema: "short-transactions/restart-admission/v1",
    data_directory: "/fixture/data",
    role: "snapshot_fixture",
    pid: 2911,
    backend_start_us: RESTART_READY + 0.01 * S,
    postmaster_start_us: COLD_START,
    clock_us: RESTART_READY + 0.012 * S,
    statio_first: statio(),
    statio_last: statio(),
    other_sessions: [],
    rules: recoverySnapshot().rules,
    probes: [
      { login: "administrative", role: "postgres", blocked: true, code: "28000" },
      { login: "application", role: "dispatch", blocked: true, code: "28000" },
    ],
    client_release_us: RESTART_RELEASE,
    release_verified_us: RESTART_RELEASE + 0.01 * S,
    hba_before_sha256: "a".repeat(64),
    hba_restored_sha256: "a".repeat(64),
    auto_before_sha256: "b".repeat(64),
    auto_restored_sha256: "b".repeat(64),
  };
}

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

type TestPaced = [number, number, number, number];

/** Zero is a reading; null or a missing field is not. */
const PRESSURE = {
  steal_ms: 0,
  throttled_ms: 0,
  self_cpu_ms: 0,
  major_faults: 0,
  cpu_stall_ms: 0,
  memory_stall_ms: 0,
  io_stall_ms: 0,
};

/** Four timestamps for every scheduled sample, including a late wake after an omitted span. */
function pacedSamples(
  from: number,
  to: number,
  gaps: { from: number; to: number }[] = []
): TestPaced[] {
  const samples: TestPaced[] = [];
  let due = from;
  for (let t = from; t <= to; t += 50_000) {
    if (gaps.some((gap) => gap.from < t && t < gap.to)) continue;
    samples.push([due, t, t, t]);
    due = t + 50_000;
  }
  return samples;
}

/**
 * The name a fixture drive takes as its site's writer's: the head's ("separate") name for a site
 * that names one, as the drive records it (writerName), in the auxiliary server of boot
 * FIXTURE_BOOT.
 */
function writerNameOf(site: PlannedSite, pairing: "separate" | "shared"): string | null {
  const declared = SITES.find((candidate) => candidate.id === site.id);
  return declared === undefined
    ? null
    : writerName(declared, pairing === "separate" ? "head" : "base");
}

/** The boot id of the fixture's auxiliary server (BootedServer.bootId). */
const FIXTURE_BOOT = "st-boot";

/**
 * The application name a fixture waiter shows, and its writes: its own (Tx.application), else at
 * the head of a named site its writer's test-hook name, `<name>:<boot>:<seq>`, one invocation for
 * each waiter (its pid as the seq).
 */
function applicationOf(site: PlannedSite, pairing: "separate" | "shared", tx: Tx): string {
  const name = writerNameOf(site, pairing);
  return tx.application ?? (name === null ? "" : `${name}:${FIXTURE_BOOT}:${tx.pid}`);
}

/**
 * The contention sampler's record of a drive: each waiter's request of the held advisory key (or,
 * on the cursor, a claim and a held row, of the holder's transaction), and its first write after
 * it under that key, in another virtualtransaction ("separate", the head's form) or the same one
 * ("shared", the base's form). A claim's write is its committed claim row (claimOf), a held row's
 * its committed write of that row (rowLockOf).
 */
function contentionOf(site: PlannedSite, waiters: Tx[], pairing: "separate" | "shared") {
  // A watermark row's holder holds the issue's owner too: the head's writer asks for that key
  // before its transaction (rowHoldStatements), the base's waits on the row at its commit.
  const cursor =
    site.lock === "cursor" ||
    site.lock === "claim" ||
    (site.lock in ROW_TABLES && !(site.lock === "watermark-row" && pairing === "separate"));
  return {
    samples: 600,
    first_us: LOAD_END + 0.5 * S,
    last_us: LOAD_END + 28.5 * S,
    max_gap_ms: 50,
    reads: pacedSamples(LOAD_END + 0.5 * S, LOAD_END + 28.5 * S),
    requests: [
      ...waiters.map((tx) => ({
        pid: tx.pid,
        backend_start_us: BACKEND_START,
        vxid: tx.vxid,
        locktype: cursor ? "transactionid" : "advisory",
        mode: cursor ? "ShareLock" : "ExclusiveLock",
        classid: cursor ? null : 1,
        objid: cursor ? null : 2,
        objsubid: cursor ? null : 1,
        application_name: applicationOf(site, pairing, tx),
        query: tx.query,
        first_us: tx.from,
        last_us: tx.to,
        sightings: 10,
      })),
    ],
    writes:
      site.read_witness !== undefined
        ? []
        : waiters.map((tx) => ({
            at_us: tx.to + 0.05 * S,
            pid: tx.pid,
            backend_start_us: BACKEND_START,
            vxid: pairing === "shared" ? tx.vxid : `${tx.vxid}1`,
            relation: cursor ? "suggestion_outcome_cursor" : "events",
            operation: cursor ? "UPDATE" : "INSERT",
            advisory: cursor ? [] : [[1, 2, 1]],
            application_name: applicationOf(site, pairing, tx),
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

/** The table each held row lock's rows are in (short-transactions.ts ROW_HOLDS). */
const ROW_TABLES: Record<string, string> = {
  "legion-position": "legion_event_cursors",
  "legion-setting": "legion_settings",
  "owner-row": "issues",
  "window-facts-row": "pull_request_window_facts",
  "window-checks-row": "pull_request_window_checks",
  "window-group-row": "merge_window_merge_groups",
  "merge-bot-judgement-row": "merge_bot_judgements",
  "watermark-row": "comment_watermarks",
  "comment-attempt-row": "comment_deliveries",
  "comment-watermark-unowned": "comment_watermarks",
  "publisher-hold-row": "duty_holds",
  "github-snippet-row": "github_repository_generations",
  "head-row": "pull_request_heads",
  "link-read-row": "pull_request_link_reads",
};

/**
 * A row lock site's captured writes of the held row: each waiter's committed write of it after
 * its request, in its own virtualtransaction ("shared", the base's write inside the transaction
 * that waited) or another ("separate", the head's attempt after its tries).
 */
function rowLockOf(site: PlannedSite, waiters: Tx[], pairing: "separate" | "shared") {
  const table = ROW_TABLES[site.lock];
  // The publisher hold's row is not captured: duty renews it every second (CAPTURE_ROW_TABLES).
  if (table === undefined || site.lock === "publisher-hold-row") return null;
  return {
    table,
    key: "LWHELD",
    rows: waiters.map((tx) => ({
      at_us: tx.to + 0.05 * S,
      pid: tx.pid,
      backend_start_us: BACKEND_START,
      vxid: pairing === "shared" ? tx.vxid : `${tx.vxid}1`,
      relation: table,
      operation: "UPDATE",
      row: { project: "LWHELD" },
      application_name: applicationOf(site, pairing, tx),
    })),
  };
}

/**
 * A comment-list row site's captured writes of its own delivery: each waiter's committed write of
 * its comment_deliveries row, in the transaction that waited ("shared", the base's) or the one its
 * backend began after its wait ("separate", the head's).
 */
function deliveryOf(site: PlannedSite, waiters: Tx[], pairing: "separate" | "shared") {
  if (!COMMENT_LIST_LOCKS.includes(site.lock)) return null;
  return {
    comment_id: "c-1",
    target: "session:s",
    rows: waiters.map((tx) => ({
      at_us: tx.to + 0.04 * S,
      pid: tx.pid,
      backend_start_us: BACKEND_START,
      vxid: pairing === "shared" ? tx.vxid : `${tx.vxid}1`,
      relation: "comment_deliveries",
      operation: "UPDATE",
      row: { comment_id: "c-1", target: "session:s" },
      application_name: applicationOf(site, pairing, tx),
    })),
  };
}

/** The locks whose sites pair by their own delivery (short-transactions.ts watermarkVerdict). */
const COMMENT_LIST_LOCKS = ["watermark-row", "comment-attempt-row", "comment-watermark-unowned"];

/**
 * The claim the fixture's expiry record holds, its row's next_attempt_at in µs: the pass claims it
 * a minute ahead (fallbackClaim), and its record settles the row under it.
 */
const EXPIRY_CLAIM_US = LOAD_END + 60 * S;

/**
 * An expiry site's captured writes of its expiry (Site.expiry): each waiter's settle of it under
 * the claim the waiting record held, in the transaction that waited ("shared", the base's; the
 * publisher hold row's before its wait, its read of the row being its last statement) or in the
 * one begun after the wait ("separate", the head's).
 */
function expiryOf(site: PlannedSite, waiters: Tx[], pairing: "separate" | "shared") {
  if (SITES.find((candidate) => candidate.id === site.id)?.expiry === undefined) return null;
  return {
    event_id: "41",
    role: "short-transactions-expiry",
    rows: waiters.map((tx) => ({
      at_us: pairing === "shared" ? tx.from - 0.05 * S : tx.to + 0.05 * S,
      pid: tx.pid,
      backend_start_us: BACKEND_START,
      vxid: pairing === "shared" ? tx.vxid : `${tx.vxid}1`,
      relation: "outbox_role_copy_expiries",
      operation: "UPDATE",
      row: { event_id: 41, role: "short-transactions-expiry", settled_at: "2026-12-15T00:00:00Z" },
      claim_us: EXPIRY_CLAIM_US,
    })),
  };
}

function readOf(
  site: PlannedSite,
  waiters: Tx[],
  pairing: "separate" | "shared",
  released: number
): ReadWitness | undefined {
  const first = waiters[0];
  if (site.read_witness === undefined || first === undefined) return undefined;
  const at = Math.max(released, first.to) + 10_000;
  const selected = {
    t_us: at,
    pid: first.pid,
    backend_start_us: BACKEND_START,
    vxid: pairing === "shared" ? first.vxid : `${first.vxid}1`,
    mode: "AccessShareLock",
    xact_start_us: at - 1000,
    query_start_us: at - 1000,
    query: `select * from ${site.read_witness} where id = $1`,
  };
  return {
    table: site.read_witness,
    pid: selected.pid,
    backend_start_us: selected.backend_start_us,
    vxid: selected.vxid,
    seen_us: at,
    xact_start_us: selected.xact_start_us,
    activity: [
      selected,
      { ...selected, t_us: at + 10_000, xact_start_us: null, vxid: "", mode: null },
    ],
    ended_us: at + 10_000,
    table_waits: [],
  };
}

/** A counts reconcile drive's statement-log evidence that its mode's checks pass. */
function reconcileOf(mode: "hold" | "contention") {
  const mark = (pid: number, at_ms: number, text: string) => ({ pid, at_ms, text });
  return {
    busy_try: mark(
      400,
      1000,
      "select pg_try_advisory_xact_lock(hashtext('search-coverage-counts'))"
    ),
    wait: mark(401, 1010, "select pg_advisory_lock(hashtext('search-coverage-counts'))"),
    waiter_bound: true,
    refusal: mode === "hold" ? mark(401, 2010, "canceling statement due to lock timeout") : null,
    write: mark(403, 9500, "from search_coverage_window_parts group by kind, model, matched, dead"),
    write_commit: mark(403, 9502, "statement: commit"),
    writes_before_refusal: 0,
    writes_after_release: 1,
    holds_between_wait_and_write: 0,
    parts_committed_before_write: 6208,
    parts_open_at_write: 0,
    later_waits: [],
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
  const declared = SITES.find((candidate) => candidate.id === site.id);
  const competitor = declared?.competitor;
  const parked = declared?.setup.some(
    (step) => step === "parked-mention" || step === "owed-keyed-mention"
  );
  const first = waiters[0];
  const sent =
    site.expected_answer === undefined || mode === "contention"
      ? LOAD_END + S
      : (waiters[0]?.from ?? LOAD_END + S);
  // A contention drive lets go as the plan says, before the site's own deadline.
  const releasedAfterMs =
    mode === "contention" ? (site.contention?.release_after_ms ?? 1000) : 8000;
  const read = readOf(site, waiters, pairing, LOAD_END + 2 * S + releasedAfterMs * 1000);
  const record = {
    id: site.id,
    site: site.id,
    mode,
    holder: { lock: site.lock, statement: "select pg_advisory_lock($1)", args: ["1"], vxid: "" },
    setup: [],
    request: { method: "POST", path: "/api/v1/artifacts/a/edits", as: "agent" },
    // A hold whose contention deadline counts from its take is taken just before its reach, as
    // the armed publisher hold's row is, so its whole stall stays inside that deadline.
    marks: [
      { what: "set up", t_us: LOAD_END + 0.4 * S, mono_ms: 400 },
      ...(site.contention?.from === "held"
        ? [
            { what: "taking the held row", t_us: LOAD_END + 1.7 * S, mono_ms: 1700 },
            { what: "held", t_us: LOAD_END + 1.71 * S, mono_ms: 1710 },
          ]
        : [{ what: "held", t_us: LOAD_END + 0.9 * S, mono_ms: 900 }]),
      { what: "reached", t_us: LOAD_END + 2 * S, mono_ms: 2000 },
      {
        what: "released",
        t_us: LOAD_END + 2 * S + releasedAfterMs * 1000,
        mono_ms: 2000 + releasedAfterMs,
      },
    ],
    // A competitor site's intended writer is its first waiter, seen while its request was in
    // flight, and its attempt was created at the load's end, a minute before the sweep may take it.
    reached: {
      how: reached,
      t_us: LOAD_END + 2 * S,
      mono_ms: 2000,
      ...(competitor !== undefined && first !== undefined
        ? {
            by: {
              pid: first.pid,
              backend_start_us: BACKEND_START,
              vxid: first.vxid,
              query: first.query,
              application_name: applicationOf(site, pairing, first),
            },
          }
        : {}),
    },
    held_ms: mode === "contention" ? 1100 + releasedAfterMs : 8000,
    cursor_calls: null,
    waiters: waiters.map((tx) => ({
      pid: tx.pid,
      backend_start_us: BACKEND_START,
      vxid: tx.vxid,
      application_name: applicationOf(site, pairing, tx),
      wait_event: "Lock:advisory",
      query: tx.query,
      query_start_us: tx.from,
      first_us: tx.from,
      last_us: tx.to,
      sightings: 10,
    })),
    writer_name: writerNameOf(site, pairing),
    writer_boot: writerNameOf(site, pairing) === null ? null : FIXTURE_BOOT,
    polls: 100,
    answer: {
      status: mode === "contention" ? 200 : (site.expected_answer?.status ?? 200),
      sent_us: sent,
      end_us: Math.max(
        site.expected_answer === undefined || mode === "contention"
          ? LOAD_END + 12 * S
          : sent + 6 * S,
        read?.ended_us ?? 0
      ),
    },
    completion: {
      ok: true,
      detail: "found an event written after the hold",
      t_us: LOAD_END + 28 * S,
    },
    failures: [] as string[],
    contention: contentionOf(site, waiters, pairing),
    claim: claimOf(site, waiters, pairing),
    row_lock: rowLockOf(site, waiters, pairing),
    delivery_rows: deliveryOf(site, waiters, pairing),
    expiry_rows: expiryOf(site, waiters, pairing),
    ...(SITES.find((candidate) => candidate.id === site.id)?.expiry !== undefined
      ? { expiry_claim: { claim_us: EXPIRY_CLAIM_US, read_us: LOAD_END + 2 * S } }
      : {}),
    ...(competitor === undefined
      ? {}
      : { owed_attempt: { created_us: LOAD_END, lapse_s: 60, lapse_from: "default" } }),
    // A parked lane's probe was seen parked before the drive was set up, with no other attempt,
    // once every copy-rule boot's stopped backends had ended and the issue's documents and
    // comments had finished their background work.
    ...(parked
      ? {
          retired: COPY_RULE_APPLICATIONS.map((application, index) => ({
            application,
            cohort: [801 + index],
            terminated: [],
            drained: true,
            drain_ms: 120,
          })),
          parked: {
            settled: [],
            settle_ms: 3,
            calls_before: 10,
            calls_at_witness: 13,
            witness_us: LOAD_END + 0.3 * S,
            windowed_us: LOAD_END + 0.2 * S,
            others_at_hold: 0,
          },
        }
      : {}),
    contention_drive: null as unknown,
    read_witness: read,
    ...(site.id === "counts-reconcile" ? { reconcile: reconcileOf(mode) } : {}),
  };
  if (mode === "hold" && site.contention !== undefined) {
    record.contention_drive = wait(site, waiters, reached, pairing, "contention");
  }
  return record;
}

/** Each lock's statement at the head (store.HoldKeys), the try a waiter's session sends. */
const HEAD_STATEMENTS: Record<string, string> = {
  owner: "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold",
  "owner-row":
    'select key from issues where key = any($1::text[]) order by key collate "C" for no key update',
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
  "counts-part": "select pg_advisory_lock(hashtext($1::text), $2::int)",
  registry: "select pg_advisory_lock($1) as registry_hold",
  "search-items": "select pg_advisory_lock(hashtext('dispatch-search-items'), 0)",
  "deploy-program": "select pg_advisory_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))",
  "session-groups": "select pg_advisory_lock(hashtext('delivery-session-groups'))",
  "lens-kind": "select pg_advisory_lock(hashtext('lens-kind:' || $1))",
  "priority-rank": "select pg_advisory_lock(hashtext('priority-rank'))",
  "session-owners":
    "select pg_advisory_lock(hashtext('dispatch-session-owner'), hashtext($1::text))",
  claim:
    "insert into applied_deliveries (delivery_id, effect) values ($1, $2) on conflict (delivery_id, effect) do nothing",
  "change-log": "select pg_advisory_lock(6900, 0)",
  queue: "select pg_advisory_lock($1, hashtext($2)) as conditional_edit_queue_hold",
  copy: "select pg_advisory_lock($1, hashtext($2)) as copy_lock_hold",
  "spec-terms": "select pg_advisory_lock(hashtext('spec-terms:' || $1))",
  observations: "select pg_advisory_lock($1, 0)",
  "legion-position": "select 1 from legion_event_cursors where project = $1 for update",
  "legion-setting": "select 1 from legion_settings where project = $1 for update",
  "head-link-read":
    "select pg_advisory_lock(hashtextextended('pull-request-link-read:' || lower($1) || '#' || $2::bigint::text, 0))",
  "merge-window": "select pg_advisory_lock($1,hashtext($2))",
  "window-facts-row":
    "select 1 from pull_request_window_facts where repo = $1 and number = $2 for update",
  "window-checks-row":
    "select 1 from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3 for update",
  "window-group-row":
    "insert into merge_window_merge_groups as kept (repo, head_sha, head_ref, base_sha) values ($1, $2, $3, $4) on conflict (repo, head_sha) do update set head_ref = excluded.head_ref",
  "merge-bot-judgement-row": "select 1 from merge_bot_judgements where repo = $1 for update",
  "merge-bot-outcome-claim": "select pg_advisory_lock(hashtext('merge_bot_outcome_claims:' || $1))",
  "watermark-row": "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold",
  "comment-attempt-row":
    "select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for no key update",
  "comment-watermark-unowned":
    "select 1 from comment_watermarks where issue_key = $1 or artifact_id = $2 for update",
  "publisher-hold-row": "select 1 from duty_holds where name = $1 for share",
  // The head's authority write, tried with a 1 ms lock_timeout until the row is free (TryWrite).
  "github-snippet-row":
    "update github_repository_generations set generation = generation + 1 where $3 or repository_id = any($1::bigint[]) or repository = any($2::text[])",
  // The head's check-states settle, waiting for a held head row in tries (RunHolding); a head row's
  // other writers at the head are tries that wait for nothing.
  "head-row":
    "update pull_request_heads set ci_record_expires_at = greatest(coalesce(ci_record_expires_at, '-infinity'::timestamptz), $3) where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $4 and state = 'open' returning coalesce(ci_gave_up_sha = head_sha, false)",
  // The head's issue link write, whose try of the owed read's row waits for nothing; its write
  // again waits for the row in tries outside any transaction (store.Pool.WaitForRefusedTry).
  "link-read-row":
    "insert into pull_request_link_reads (repo, number, generation, due_at) select repo, number, nextval('pull_request_link_read_generations'), clock_timestamp() from owed order by repo, number on conflict (repo, number) do update set generation = excluded.generation, due_at = excluded.due_at returning repo",
  "meaning-owner":
    "select pg_advisory_lock_shared(hashtextextended('meaning_vectors:' || $1::text || '/' || split_part($2::text, '#', 1), 0))",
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
 * which pairs nothing (the skipped-attempt test). The tries stand in 13 slots of 2 s; the
 * cursor's no-wait drive reads its request between its hold and its release, so its try takes
 * the first slot wherever the cursor stands in the plan.
 */
function headTry(n: number): Tx | null {
  const planned = sites()[n];
  if (planned === undefined) return null;
  const slot = planned.lock === "cursor" ? 0 : n % 13;
  return {
    pid: 1000 + n,
    vxid: `5/${10 + n}`,
    from: LOAD_END + (2 + slot * 2) * S,
    to: LOAD_END + (3.9 + slot * 2) * S,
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
      // The same pass marks the suggestion swept in the same transaction, as the head's does.
      {
        at_us: LOAD_END + 12.02 * S,
        pid: 1900,
        backend_start_us: BACKEND_START,
        vxid: "6/1",
        relation: "write_suggestions",
        operation: "UPDATE",
        row: { outcome: "overridden", outcome_at: outcomeAt, swept: true },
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
    if (planned.id === "shutdown-cursor") {
      const record = wait(planned, [], "skipped attempt");
      const before = { versions: 1, version_at: "before", pending: true };
      const settled = { versions: 2, version_at: "after", pending: false };
      return {
        ...record,
        contention_drive: null,
        shutdown: {
          document: "doc",
          before,
          held_pass: { name: "held", started_us: 1, ended_us: 2, state: before },
          later_pass: { name: "later", started_us: 3, ended_us: 4, state: settled },
          further_pass: { name: "further", started_us: 5, ended_us: 6, state: settled },
        },
      };
    }
    // A turned try reaches the hold by its own refusal line, and no request of it waits.
    const tried = SITES.find((candidate) => candidate.id === planned.id)?.tries;
    if (tried !== undefined) {
      const record = wait(planned, [], "refused try");
      return {
        ...record,
        reached: {
          ...record.reached,
          refusal: { at_us: LOAD_END + 2 * S, site: tried.site, owner: "owner", line: "refused" },
        },
      };
    }
    return planned.lock === "cursor"
      ? noWaitWait()
      : waiter === null
        ? wait(planned, [], "skipped attempt")
        : wait(planned, [waiter]);
  });
}

// Container records accompany each synthetic run; they do not stand in for real Job evidence.
/** The supervisor and cgroup records of this synthetic two-container run. */
function writePostgresRecords(dir: string) {
  writeFileSync(
    join(dir, "postgres-container.json"),
    JSON.stringify({
      mode: "two-container",
      data_directory: "/scratch/pg/data",
      shared_memory_bytes: 10 * 1024 * 1024,
      restore: {
        served_by: "postgres-serve",
        control: "/scratch/ctl",
        command: "restore",
        status: 0,
      },
    })
  );
  for (const label of ["start", "cold-start", "measured-start", "measured-end"]) {
    writeFileSync(
      join(dir, `postgres-${label}.json`),
      JSON.stringify({
        schema: "short-transactions/postgres-record/v1",
        label,
        taken_us: T0,
        served_by: "postgres-serve",
        control: "/scratch/ctl",
        data_directory: "/scratch/pg/data",
        postmaster: { pid: 999, in_this_container: true },
        memory_max: String(24 * 1024 * 1024),
        memory_current: 20 * 1024 * 1024,
        memory_peak: 22 * 1024 * 1024,
        cpu_max: "800000 100000",
        memory_stat: {
          file: 8 * 1024 * 1024,
          file_dirty: 8192,
          anon: 1024 * 1024,
          shmem: 10 * 1024 * 1024,
        },
        memory_events: { oom: 0, oom_kill: 0 },
        device:
          label !== "start"
            ? null
            : {
                findmnt: {
                  source: "/dev/nvme0n3",
                  target: "/scratch",
                  fstype: "ext4",
                  "maj:min": "259:18",
                },
                lsblk: [
                  {
                    name: "nvme0n3",
                    model: "nvme_card-pd",
                    rota: false,
                    type: "disk",
                    size: "400G",
                  },
                ],
                problems: [],
              },
      })
    );
  }
}

/**
 * flatBacklog is a refusal backlog sampler's record whose backlogs stay as they were from its
 * first read, at fromUs, to its last, at toUs, every row of each first cohort left by the last read
 * (others took their places), with no refusal and nothing to probe.
 */
function flatBacklog(fromUs: number, toUs: number): RefusalBacklogRecord {
  const figures = {
    pending_embeddings: 40,
    owed_issues: 2,
    owner_repairs: 0,
    unattached_projects: 0,
    task_progress_drift: 0,
  };
  const ages = (pending: number, owed: number) => ({
    pending_embeddings: pending,
    owed_issues: owed,
    owner_repairs: null,
    unattached_projects: null,
    task_progress_drift: null,
  });
  const cohort = (ids: string[]) => ({
    owed: ids.length,
    ids,
    left_sample: ids.map(() => 1),
    truncated: false,
  });
  const read = (atUs: number) => ({ from_us: atUs, to_us: atUs + 1000 });
  return {
    schema: "short-transactions/refusal-backlog/v6",
    every_s: 60,
    started_us: fromUs,
    ended_us: toUs,
    samples: [
      { at_us: fromUs, figures, ages_s: ages(30, 20), errors: {}, cohorts_read: read(fromUs) },
      { at_us: toUs, figures, ages_s: ages(5, 3), errors: {}, cohorts_read: read(toUs) },
    ],
    cohorts: {
      pending_embeddings: cohort(Array.from({ length: 40 }, (_, index) => `issue\tA-${index}\t1`)),
      owed_issues: cohort(["\tB-1\t1", "\tB-2\t1"]),
      owner_repairs: cohort([]),
      unattached_projects: cohort([]),
      task_progress_drift: cohort([]),
    },
    refusals: [],
    owners: [],
  };
}

/**
 * A clean inventory of the code's timers: each site sets its own transaction_timeout after 0, and
 * the attach, task progress and fill their own idle timeout too, as the head's code does.
 */
const CLEAN_INVENTORY: TimerInventory = {
  commit: "head",
  sets: [],
  positive_without_zero: [],
  keeps_zero: [],
  startup_options: [],
  exec_batch_configs: [],
  sites: {
    attach: { zero_first: true, idle: true },
    repair: { zero_first: true, idle: false },
    "task-progress": { zero_first: true, idle: true },
    "project-key-fill": { zero_first: true, idle: true },
  },
};

/** The boot lines of a server that took the span setting beside the evidence setting. */
const SPAN_BOOT = [
  `time=2026-12-14T05:00:00Z level=INFO msg="dispatch: transaction evidence threshold" threshold_ms=2500 spans_after_ms=${SPANS_AFTER_MS}`,
  'time=2026-12-14T05:00:01Z level=INFO msg="dispatch: listening" addr=127.0.0.1:9',
];

/**
 * roleTimerOf is role-timer.json for windows: the role setting made a second before the first,
 * read at each window's start, with an empty census, and at its end; the failover window's start
 * is the barrier's own making.
 */
function roleTimerOf(windows: TimerWindow[]): RoleTimerRecord {
  return {
    role: "dispatch",
    database: "st_run",
    made: [
      {
        window: "cold",
        at_us: (windows[0]?.from_us ?? 0) - S,
        transaction_timeout_ms: ROLE_TIMER.transaction_timeout_ms,
        settings: roleSettings(ROLE_TIMER.transaction_timeout_ms),
      },
    ],
    marks: windows.flatMap((window) => [
      ...(window.name === "failover"
        ? []
        : [
            {
              window: window.name,
              at: "start" as const,
              at_us: window.from_us,
              settings: roleSettings(window.limit_ms),
              census: [],
            },
          ]),
      {
        window: window.name,
        at: "end" as const,
        at_us: window.to_us,
        settings: roleSettings(window.limit_ms),
        census: null,
      },
    ]),
    dsn_problems: [],
  };
}

/** writeRun writes a run directory for c and answers its path. */
function writeRun(c: Case): string {
  const dir = join(work, `run-${runs++}`);
  mkdirSync(join(dir, "load"), { recursive: true });
  const transactions = c.transactions ?? (c.coldCase === undefined ? headTries() : []);
  const extra = c.extraTimeUs ?? 0;
  const failover = c.coldCase?.case === "failover";
  const loadStart = failover ? VALIDATION_START : LOAD_START;
  const loadEnd = failover
    ? VALIDATION_END + extra
    : LOAD_END + (c.coldCase === undefined ? 0 : extra);
  // A drive's inputs, which say whether it ran its lock-wait phase, and its measured load's end in
  // run.json: the load runs on through the phase, or ends with the load span where there is none.
  const noPhase = c.coldCase === undefined && c.lockWaitPhase === "none";
  const runInputs = noPhase
    ? { ...(c.inputs ?? inputs), lock_wait_phase: "none" }
    : (c.inputs ?? inputs);
  const runLoadEnd =
    c.coldCase === undefined ? (c.loadEndUs ?? (noPhase ? LOAD_END : LOCK_END + extra)) : loadEnd;
  const spanEnd = LOAD_START + Number(runInputs.duration_s) * S;
  const columns = [
    "pid",
    "backend_type",
    "application_name",
    "state",
    "xact_start_us",
    "query_start_us",
    "state_change_us",
    "backend_start_us",
    "wait_event_type",
    "wait_event",
    "backend_xid",
    "cpu_ticks",
    "query_id",
  ];
  const lines: unknown[] = [
    { type: "header", version: 4, process_pid: 9001, columns, clock_ticks: null },
  ];
  let due = T0;
  for (const tx of transactions) {
    const backendStart = tx.backendStart ?? BACKEND_START;
    lines.push({ type: "text", key: `${tx.pid}:${backendStart}:${tx.from}`, query: tx.query });
    for (const run of tx.statementRuns ?? [])
      lines.push({
        type: "text",
        key: `${tx.pid}:${backendStart}:${run.queryStartUs ?? run.from}`,
        query: run.query,
      });
  }
  const tailed = new Set<Tx>();
  for (let t = T0; t <= WINDOW_END + extra + 2 * S; t += 50_000) {
    // A cold case's PostgreSQL is down from just after the stop (or its last sample after it) to
    // just after the start: the sampler records an error for each sample it could not take.
    if (
      c.coldCase !== undefined &&
      t > (c.coldCase.sampledUntil ?? COLD_STOP) &&
      t < (c.coldCase.firstAnswerUs ?? COLD_START + 0.03 * S)
    ) {
      lines.push({ type: "error", t_us: t, message: "connection refused" });
      continue;
    }
    if (
      [...(c.missedSamples === undefined ? [] : [c.missedSamples]), ...(c.missedSpans ?? [])].some(
        (gap) => t > gap.from && t < gap.to
      )
    )
      continue;
    const tails = transactions.filter(
      (tx) => tx.tailXactStart !== undefined && tx.to < t && !tailed.has(tx)
    );
    for (const tx of tails) tailed.add(tx);
    const rows = [
      ...transactions
        .filter((tx) => tx.from <= t && t <= tx.to)
        .map((tx) => ({ tx, xactStart: tx.xactStart ?? tx.from })),
      ...tails.map((tx) => ({ tx, xactStart: tx.tailXactStart })),
    ].map(({ tx, xactStart }) => {
      const running = tx.statementRuns?.find((run) => run.from <= t && t <= run.to);
      const latest = running ?? tx.statementRuns?.filter((run) => run.from <= t).at(-1);
      const active = tx.statementRuns === undefined || running !== undefined;
      return [
        tx.pid,
        "client backend",
        tx.application ?? "",
        active ? "active" : "idle in transaction",
        xactStart,
        latest?.queryStartUs ?? latest?.from ?? tx.from,
        active ? (latest?.from ?? tx.from) : (tx.idleStateChangeUs ?? latest?.to ?? tx.from),
        tx.backendStart ?? BACKEND_START,
        tx.waitType ?? "",
        tx.waitType === undefined ? "" : "advisory",
        "",
        null,
        latest?.queryId ?? tx.queryId ?? "",
      ];
    });
    const paced: TestPaced = [due, t, t, t];
    lines.push({
      type: "sample",
      t_us: c.sampleTime?.(t) ?? t,
      rows,
      paced: c.activityTiming?.(paced) ?? paced,
    });
    if (t > T0 && c.activityEvidence !== false)
      lines.push({ type: "held_off", ended_us: t, ...PRESSURE, ...c.activityEvidence });
    due = t + 50_000;
  }
  writeFileSync(
    join(dir, "samples.ndjson.gz"),
    gzipSync(lines.map((line) => `${JSON.stringify(line)}\n`).join(""))
  );
  if (c.backlog !== null)
    writeFileSync(
      join(dir, "refusal-backlog.json"),
      JSON.stringify(c.backlog ?? flatBacklog(T0, WINDOW_END + extra + 2 * S))
    );
  writeFileSync(
    join(dir, "run.json"),
    JSON.stringify({
      server_commit: "f".repeat(40),
      server_binary_sha256: "c".repeat(64),
      database_identity: { name: "st_run", system_identifier: "1234567890123456789", oid: "16385" },
      database: "st_run",
      // Every boot of the run ran with the transaction evidence setting, which the server took.
      transaction_evidence: { setting_ms: 2500, accepted: true, boots: [] },
      ...(c.catalogGeneration === null
        ? {}
        : { meaning_catalog_generation: c.catalogGeneration ?? { ran: false } }),
      boot1_start_us: T0,
      window_start_us: WINDOW_START,
      cold_load_start_us: COLD_LOAD_START,
      cold_load_end_us: COLD_LOAD_END,
      load_start_us: loadStart,
      // A drive's measured load runs on until its lock-wait phase, after the load span, has ended
      // inside it; a drive with no lock-wait phase ends its load with the load span.
      load_end_us: runLoadEnd,
      ...(c.coldCase === undefined
        ? {
            load_span_end_us: spanEnd,
            load_span_read_us: c.loadSpanReadUs ?? spanEnd + 0.005 * S,
            ...(noPhase
              ? {}
              : {
                  lock_waits_start_us: c.lockStartUs ?? LOAD_END,
                  lock_waits_end_us: LOCK_END + extra,
                }),
          }
        : {
            cold_case: {
              case: c.coldCase.case,
              stop_mode: c.coldCase.case === "restart" ? "fast" : "immediate",
              stop_us: COLD_STOP,
              stopped_us: COLD_STOPPED,
              postmaster_start_us: COLD_START,
              ready_us: c.coldCase.readyUs ?? COLD_START + 0.01 * S,
              statements_start_us: failover ? COLD_START + 0.015 * S : COLD_STATEMENTS,
              reconnected_us:
                c.coldCase.reconnectedUs === undefined ? COLD_RECONNECT : c.coldCase.reconnectedUs,
              embedder_paused_us: COLD_STOP - 5 * S,
              embedder_resumed_us: c.coldCase.embedderResumedUs ?? COLD_STATEMENTS + 0.02 * S,
              primed_calls: c.coldCase.primedCalls ?? 0,
              residency: "residency.json",
              recovery: "recovery.txt",
              ...(failover
                ? {
                    recovery_snapshot: "recovery-snapshot.json",
                    client_release_us: CLIENT_RELEASE,
                    setup_load_start_us: LOAD_START,
                    setup_load_end_us: COLD_STOP - 0.01 * S,
                    validation_load_start_us: VALIDATION_START,
                    validation_load_end_us: loadEnd,
                  }
                : c.coldCase.restartAdmission === undefined
                  ? {}
                  : {
                      restart_admission: "restart-admission.json",
                      client_release_us: RESTART_RELEASE,
                    }),
            },
          }),
      tail_s: 1,
      logs: { boot1: "logs/boot1.log", measured: "logs/measured.log", stub: "logs/stub.log" },
      inputs: runInputs,
    })
  );
  for (const [phase, from, to] of [
    ["cold", COLD_LOAD_START, COLD_LOAD_END],
    ["measured", loadStart, loadEnd],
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
  // A drive's measured load's records: every request the rates schedule from LOAD_START until the
  // load's end, each sent 2 ms after its slot.
  if (c.coldCase === undefined) {
    const rates = runInputs.rates as Record<string, number>;
    const requests =
      c.requests ??
      Object.entries(rates)
        .filter(([, rate]) => rate > 0)
        .flatMap(([kind, rate]) => {
          const records: Record<string, unknown>[] = [];
          for (let index = 0; LOAD_START + (index * S) / rate < runLoadEnd; index++) {
            const scheduled = LOAD_START + Math.round((index * S) / rate);
            records.push({
              kind,
              index,
              scheduled_us: scheduled,
              sent_us: scheduled + 2000,
              end_us: scheduled + 50_000,
              status: 200,
              bytes: 2,
            });
          }
          return records;
        });
    writeFileSync(
      join(dir, "load", "measured", "requests.ndjson.gz"),
      gzipSync(requests.map((request) => `${JSON.stringify(request)}\n`).join(""))
    );
  }
  if (c.coldCase !== undefined) {
    const targets = recoverySnapshot().relations;
    const exact = failover
      ? {
          named_relations: targets.map((relation) => ({
            relation: relation.relation,
            filenode: relation.filenode,
          })),
          relations: Object.fromEntries(
            targets.map((relation) => [
              relation.relation,
              {
                files: 1,
                pages: 100,
                resident_before: 100,
                resident_after: 0,
                unmeasured_files: 0,
              },
            ])
          ),
          relation_files: targets.map((relation) => ({
            relation: relation.relation,
            file: `base/5/${relation.filenode}`,
            pages: 100,
            resident_before: 100,
            resident_after: 0,
          })),
        }
      : {};
    const residency =
      c.coldCase.residency === null ? null : { ...RESIDENCY, ...exact, ...c.coldCase.residency };
    if (residency !== null) writeFileSync(join(dir, "residency.json"), JSON.stringify(residency));
    const recovery =
      c.coldCase.recovery === undefined ? RECOVERY[c.coldCase.case] : c.coldCase.recovery;
    if (recovery !== null) writeFileSync(join(dir, "recovery.txt"), `${recovery.join("\n")}\n`);
    if (c.coldCase.serverLog !== undefined) {
      mkdirSync(join(dir, "logs"), { recursive: true });
      writeFileSync(
        join(dir, "logs", "postgresql-before.log"),
        `${c.coldCase.serverLog.join("\n")}\n`
      );
    }
    if (c.coldCase.restartAdmission !== undefined) {
      const admission = restartAdmission();
      c.coldCase.restartAdmission(admission);
      writeFileSync(join(dir, "restart-admission.json"), JSON.stringify(admission));
    }
    if (failover) {
      if (c.coldCase.recoverySnapshot !== null) {
        const snapshot = recoverySnapshot();
        // The failover window's role setting, made by the barrier before its release.
        snapshot.role_timer = {
          window: "failover",
          at_us: CLIENT_RELEASE - 1000,
          transaction_timeout_ms: ROLE_TIMER.failover_transaction_timeout_ms,
          settings: roleSettings(ROLE_TIMER.failover_transaction_timeout_ms),
        };
        c.coldCase.recoverySnapshot?.(snapshot);
        writeFileSync(join(dir, "recovery-snapshot.json"), JSON.stringify(snapshot));
      }
      writeFileSync(
        join(dir, "prime.json"),
        JSON.stringify({
          primed: (c.coldCase.primedCalls ?? 0) > 0,
          not_run: (c.coldCase.primedCalls ?? 0) === 0,
          reason: "no failover priming or planning warm-up",
        })
      );
      mkdirSync(join(dir, "load/setup"), { recursive: true });
      writeFileSync(
        join(dir, "load/setup/summary.json"),
        JSON.stringify({
          setup_only: true,
          load_start_us: LOAD_START,
          load_end_us: COLD_STOP - 0.01 * S,
        })
      );
      writeFileSync(join(dir, "load/setup/requests.ndjson.gz"), gzipSync(""));
    }
    const requests =
      c.coldCase.requests ??
      (failover
        ? []
        : [
            {
              kind: "edit",
              sent_us: COLD_STOP + 0.1 * S,
              end_us: COLD_STOP + 0.2 * S,
              status: 503,
            },
          ]);
    writeFileSync(
      join(dir, "load", "measured", "requests.ndjson.gz"),
      gzipSync(requests.map((request) => `${JSON.stringify(request)}\n`).join(""))
    );
  }
  const indexBytes = c.indexBytes ?? 8192 * 3000;
  const accesses = c.indexAccesses ?? { read: 600, hit: 400 };
  const spanAccesses = c.loadSpanAccesses ?? accesses;
  for (const [n, [label, at, read, hit]] of (
    [
      ["cold-start", WINDOW_START - 0.1 * S, 500, 700],
      ["measured-start", LOAD_START - 0.05 * S, 1000, 1000],
      ["measured-end", LOAD_END + 0.05 * S, 1000 + accesses.read, 1000 + accesses.hit],
      // A drive's read at its load span's end.
      ...(c.coldCase === undefined
        ? ([
            [
              "load-span-end",
              spanEnd + 0.01 * S,
              1000 + spanAccesses.read,
              1000 + spanAccesses.hit,
            ],
          ] as const)
        : []),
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
  writePostgresRecords(dir);
  writeShared(dir, runInputs, RESOURCES);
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
  // Each read beside its record of pg_stat_statements' own state; a cold case's reads from its new
  // start on carry that start as the postmaster's.
  const beforeTheStart = ["statements-cold-start.json", "statements-before-stop.json"];
  for (const [name, rows] of [
    ["statements-cold-start.json", c.coldStartStatements ?? []],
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
    ...(c.coldCase === undefined
      ? ([
          [
            "statements-load-span-end.json",
            c.loadSpanEndStatements ?? c.measuredEndStatements ?? whole,
          ],
        ] as const)
      : []),
  ] as const) {
    writeFileSync(join(dir, name), JSON.stringify(snapshot(rows)));
    const state = c.statementStates?.[name];
    if (state === null) continue;
    writeFileSync(
      join(dir, name.replace(/\.json$/, "-info.json")),
      JSON.stringify({
        ...STATEMENTS_STATE,
        ...(name === "statements-load-span-end.json" ? { read_us: spanEnd + 0.005 * S } : {}),
        ...(c.coldCase === undefined || beforeTheStart.includes(name)
          ? {}
          : { postmaster_start_us: COLD_START }),
        ...state,
      })
    );
  }
  if (c.coldCase === undefined) {
    const statementInfoPath = join(dir, "statements-load-span-end-info.json");
    const statementInfo = existsSync(statementInfoPath)
      ? JSON.parse(readFileSync(statementInfoPath, "utf8"))
      : null;
    const cacheInfo = JSON.parse(readFileSync(join(dir, "cache-state-load-span-end.json"), "utf8"));
    for (const [canonical, attempt] of [
      ["statements-load-span-end.json", "statements-load-span-end-try-1.json"],
      ["statements-load-span-end-info.json", "statements-load-span-end-try-1-info.json"],
      ["cache-state-load-span-end.json", "cache-state-load-span-end-try-1.json"],
    ] as const) {
      if (existsSync(join(dir, canonical)))
        writeFileSync(join(dir, attempt), readFileSync(join(dir, canonical)));
    }
    writeFileSync(
      join(dir, "load-span-reads.ndjson"),
      JSON.stringify({
        attempt: 1,
        end_us: spanEnd,
        read_us: c.loadSpanReadUs ?? spanEnd + 0.005 * S,
        statements_us: statementInfo?.read_us ?? spanEnd + 0.005 * S,
        cache_us: cacheInfo.taken_us,
        elapsed_ms: 10,
        status: "selected",
      })
    );
  }
  for (const [name, from, to, given] of [
    ["r3-cold", WINDOW_START + 0.05 * S, LOAD_START + S, c.r3Cold],
    ["r3", LOAD_START - 0.5 * S, WINDOW_END + extra + S, c.r3],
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
  // A drive's lock-wait phase's record, which a drive with no lock-wait phase does not write.
  if (!noPhase) {
    const schedule = lockWaitSchedule(runInputs.lock_waits.sites.map(({ id }) => id));
    const laneOf = new Map(
      schedule.waves.flatMap((wave) => wave.sites.map((site) => [site.id, site.lane]))
    );
    const sessions = schedule.lanes.flatMap(({ lane }) =>
      [
        ["holder", lane === 1 ? LOCK_HOLD.holder : 920 + lane, "short-transactions-holder"],
        ["watch", lane === 1 ? LOCK_HOLD.watch : 930 + lane, "short-transactions-watch"],
        ["stage", lane === 1 ? LOCK_HOLD.stage : 940 + lane, "short-transactions-staging"],
      ].map(([role, pid, application_name]) => ({
        lane,
        role,
        pid,
        backend_start_us: BACKEND_START,
        application_name,
      }))
    );
    // The record as the phase writes it: opened empty, each site's attempt named in flight and
    // then cleared as the site ends.
    const file = newLockWaitsFile({
      arm: c.arm ?? "head",
      plan: runInputs.lock_waits as unknown as Parameters<typeof newLockWaitsFile>[0]["plan"],
      database: "st_run",
      sessions: sessions as unknown as Parameters<typeof newLockWaitsFile>[0]["sessions"],
      capture: {
        tables: 200,
        missing: [],
        installed_us: LOAD_END,
        removed_us: LOCK_END,
        overhead: { statements: 2000, plain_us: 10, unwatched_us: 30, watched_us: 1100 },
        failures: [],
      } as unknown as Parameters<typeof newLockWaitsFile>[0]["capture"],
      schedule,
    });
    file.started_us = LOAD_END;
    // A base phase drives none of main's meaning vector sites: each is recorded not applicable
    // with its reason (Site.baseAbsent) and has no record, as lock-waits --arm base writes it.
    const absent = (id: unknown) =>
      c.arm === "base" &&
      SITES.find((site) => site.id === id && site.baseAbsent !== undefined)?.mainBaseline !==
        undefined;
    if (c.arm === "base")
      file.not_applicable = SITES.filter(
        (site) =>
          absent(site.id) &&
          runInputs.lock_waits.sites.some((planned: { id: string }) => planned.id === site.id)
      ).map((site) => ({ id: site.id, reason: site.baseAbsent ?? "" }));
    for (const [index, wait] of (c.waits ?? headWaits())
      .filter((record) => !absent(record.id))
      .entries()) {
      const lane = laneOf.get(String(wait.id)) ?? 1;
      beginAttempt(file, {
        lane,
        site: String(wait.id),
        site_number: index + 1,
        sites: runInputs.lock_waits.sites.length,
        attempt: 1,
        started_us: LOAD_END,
        finished_attempts: [],
        not_driven_whole: [],
        stopped: null,
      });
      endSite(file, lane, {
        ...wait,
        arm: c.arm ?? "head",
        lane: laneOf.get(String(wait.id)),
      } as never);
    }
    file.ended_us = LOCK_END;
    writeLockWaits(join(dir, "lock-waits.json"), file);
  }
  // The clock and lock samplers answer nothing from the stop to their first answer after the start.
  const samplerOutage =
    c.coldCase === undefined
      ? []
      : [{ from: COLD_STOP, to: c.coldCase.firstAnswerUs ?? COLD_START + 0.05 * S }];
  if (c.clock !== null) {
    const samples = pacedSamples(T0, WINDOW_END + extra + 2 * S, [
      ...(c.clock?.gaps ?? []),
      ...samplerOutage,
    ]).map((sample) => c.clock?.timing?.(sample) ?? sample);
    const errors = c.clock?.errors ?? [];
    writeFileSync(
      join(dir, "clock-samples.ndjson.gz"),
      gzipSync(
        [
          { type: "header", process_pid: c.clock?.pid ?? 9002 },
          ...samples,
          ...(c.clock?.evidence === false
            ? []
            : samples.slice(1).map((sample) => ({
                type: "held_off",
                answered_us: sample[3],
                ...PRESSURE,
                ...c.clock?.evidence,
              }))),
          ...errors.map((error) => ({ type: "error", ...error })),
          ...(c.clock?.truncated
            ? []
            : [
                {
                  type: "end",
                  samples: samples.length,
                  errors: c.clock?.errorTotal ?? errors.length,
                },
              ]),
        ]
          .map((line) => `${JSON.stringify(line)}\n`)
          .join("")
      )
    );
  }
  if (c.locks !== null) {
    const shared = [
      ...(c.missedSamples === undefined ? [] : [c.missedSamples]),
      ...(c.missedSpans ?? []),
    ].filter((gap) =>
      c.clock?.gaps.some((other) => other.from === gap.from && other.to === gap.to)
    );
    const samples = pacedSamples(T0, WINDOW_END + extra + 2 * S, [
      ...(c.locks?.gaps ?? shared),
      ...samplerOutage,
    ]).map(
      (sample) =>
        c.locks?.timing?.(sample) ??
        (c.locks === undefined ? (c.activityTiming?.(sample) ?? sample) : sample)
    );
    writeFileSync(
      join(dir, "lock-samples.ndjson.gz"),
      gzipSync(
        [
          { type: "header", process_pid: c.locks?.pid ?? 9003 },
          ...samples.flatMap((paced) => [
            {
              type: "sample",
              paced,
              rows: transactions
                .filter(
                  (tx) =>
                    tx.from < paced[2] && tx.to >= paced[2] && !c.locks?.omitIds?.includes(tx.pid)
                )
                .map((tx) => ({ pid: tx.pid, vxid: tx.vxid, migration_lock: false })),
            },
            { type: "held_off", answered_us: paced[3], ...PRESSURE },
          ]),
          ...(c.locks?.truncated ? [] : [{ type: "end", samples: samples.length, errors: 0 }]),
        ]
          .map((line) => `${JSON.stringify(line)}\n`)
          .join("")
      )
    );
  }
  const timer = c.timer ?? {};
  const windows = timerWindowsOf(JSON.parse(readFileSync(join(dir, "run.json"), "utf8")));
  if (timer.role !== null)
    writeFileSync(join(dir, "role-timer.json"), JSON.stringify(timer.role ?? roleTimerOf(windows)));
  if (timer.inventory !== null)
    writeFileSync(
      join(dir, "timer-inventory.json"),
      JSON.stringify(timer.inventory ?? CLEAN_INVENTORY)
    );
  mkdirSync(join(dir, "logs"), { recursive: true });
  writeFileSync(
    join(dir, "logs", "measured.log"),
    `${[...SPAN_BOOT, ...(timer.serverLog ?? [])].join("\n")}\n`,
    {
      flag: "a",
    }
  );
  if (timer.pgLog !== undefined)
    writeFileSync(join(dir, "logs", "postgresql.log"), `${timer.pgLog.join("\n")}\n`);
  return dir;
}

/** A pair of reads of the embedding commit as analysis.json reports it (statementPair). */
type Pair = Record<string, unknown> & {
  valid: boolean;
  problems: string[];
  ms_per_block_read: number | null;
};

/** A share of embeddings_cosine's block accesses as analysis.json reports it (indexShare). */
type Share = Record<string, unknown> & {
  valid: boolean;
  read_share: number | null;
  accesses: number | null;
  problems: string[];
};

/** The measured load's request schedule over one span, as analysis.json reports it (requestSpan). */
interface RequestSpan {
  from: string;
  to: string;
  length_s: number;
  kinds: Record<
    string,
    { recipe_rate: number; planned: number; scheduled: number; sent: number; rate_per_s: number }
  >;
}

/** What the cases read of analysis.json. */
interface Analysis {
  exit: number | null;
  verdict: string;
  samples: { max_gap_ms: number; sampler_errors: number };
  protected_path_verdict: string;
  postgres_container: {
    counted: boolean;
    mode: string;
    problems: string[];
    windows: Record<string, unknown>;
    memory_max_bytes: number | null;
  };
  cold_case: Record<string, unknown> | null;
  meaning_search: {
    verification: string;
    deciding_verdict: string;
    catalog: { usable: boolean; reason: string | null };
    phases: Record<
      "cold" | "measured",
      {
        meaning_search: { count: number; transactions: Record<string, unknown>[] };
        all_other_transactions: { count: number; transactions: Record<string, unknown>[] };
      }
    > & { failover_window: unknown };
  };
  inputs: Record<string, unknown>;
  lock_waits_not_driven: { id: string; reason: string }[];
  lock_waits: { id: string; contention: { verdict: string | null } | null }[];
  failures: string[];
  v12: {
    verdict: string;
    lock_sampler: {
      max_gap_ms: number;
      drives: { site: string; max_gap_ms: number | null }[];
    } | null;
    failures: string[];
    node_pauses: { activity_gap_ms: number; clock_gap_ms: number; hidden: unknown[] }[];
    drives_again: { site: string; pause: string; final: boolean }[];
  } | null;
  census: { transactions: Record<string, unknown>[] };
  concurrent_index_builds: Record<string, unknown>[];
  paths: { id: string; phases: { measured: { over_5s: number } } }[];
  notes: string[];
  cold_phase: {
    transactions: Record<string, unknown>[];
    unknown: Record<string, unknown> & { r3_coverage: unknown[]; r3_gaps: unknown[] };
  };
  /** The base's R3 coverage records of each phase, listed apart from its failures. */
  base_r3_coverage: Record<
    "cold" | "measured",
    { reason: string; tx: string | null; code_path: string | null }[]
  > | null;
  phases: {
    cold: Record<string, unknown> & { definition: Record<string, unknown> };
    measured: Record<string, unknown> & {
      load_span: {
        from: string;
        to: string;
        length_s: number;
        reads_at: string | null;
        read_attempts: LoadSpanRead[];
      } | null;
      lock_wait_phase: "drives" | "none" | null;
      request_schedule: {
        load_span?: RequestSpan;
        drives?: RequestSpan | null;
        through_last_drive?: RequestSpan;
        problems: string[];
      } | null;
    };
  };
  resources: Record<string, unknown>;
  transactions: Record<string, unknown>;
  pressure: {
    embedding_commit_concurrency: {
      maximum_active_backends: number;
      samples_by_active_backends: Record<string, number>;
    };
    index_to_shared_buffers: number | null;
    cache_preparation: Record<string, unknown> | null;
    meaning_catalog_floor: Record<string, unknown>;
    load_span: { read_share: Share } | null;
    measured_window: { read_share: Share };
    time_per_block_read: {
      load_span: Pair | null;
      measured_window: Pair;
      production: { pair: Pair; sha256: string; reads_at: string[] } | null;
      storage: string;
      measured_window_storage: string;
    };
    hnsw_insert_cost: Record<string, unknown>;
    compared_run: {
      dir: string;
      same: Record<string, boolean>;
      inputs_differ: string[] | null;
      resources_differ: string[] | null;
      pressure: unknown;
    } | null;
  };
  io_wait_alone_on_slower_storage: string[];
}

/**
 * analyzeRaw runs the analysis of dir with exactly these flags, as a process, and answers its exit
 * and its record.
 */
function analyzeRaw(
  dir: string,
  expectation: "head" | "baseline" | "reverted" | "control" | "none",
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
 * A pass of the driven paths is the run's pass: every moved wait has a real-process drive, so the
 * plan lists none as not driven and none holds the run back.
 */
function expectProtectedPathsPass(result: Analysis): void {
  expect(result.protected_path_verdict).toBe("pass");
  expect(inputs.lock_waits.not_driven).toEqual([]);
  expect(result.lock_waits_not_driven).toEqual([]);
  expect(result.verdict).toBe("pass");
  expect(result.exit).toBe(0);
}

const MEANING: Tx = {
  pid: 601,
  vxid: "7/1",
  from: LOAD_END + 3 * S,
  to: LOAD_END + 10 * S,
  query: "with q as (select 1) select id from embeddings order by embedding <=> $1 limit 20",
};

test("driven head paths within 5 s pass their checks, and with every moved wait driven the run passes", () => {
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
    "document-window",
    "excerpt-stale-sweep",
    "project-patch-v2",
    "backfill-asks",
    "block-index-comment-nodes",
    "deploy-fan-out",
    "pull-request-head-attribution",
    "orphaned-gone",
    "stale-lenses-gone",
    "census-object-batch",
    "census-comment-batch",
    "window-item",
    "backfill-anchor-blocks",
    "edit-queue",
    "copy-carry",
    "block-close-room",
    "spec-terms-approval",
    "spec-terms-form-carries",
    "settlement-carry",
    "settlement-moved-root",
    "reopen-carry",
    "decisions-restore-carry",
    "legion-crowded",
    "legion-observations",
    "legion-position",
    "legion-settings",
    "park-link-reads",
    "merge-window-post-budget",
    "decisions-restore-issue",
    "registry-register",
    "search-items-fill",
    "production-deploy-program",
    "legion-settings-delete",
    "session-group-rename",
    "session-group-create-v2",
    "session-group-rename-v2",
    "session-group-delete-v2",
    "legacy-issue-patch",
    "project-copy-reconciliation",
    "project-copy-stamp",
    "shutdown-cursor",
    "spec-terms-approval-answer",
    "spec-terms-named-version",
    "spec-terms-edit-version",
    "spec-terms-rebuild",
    "spec-terms-comment-accept",
    "comment-anchored-carry",
    "counts-part-repair",
    "counts-reconcile",
  ])
    expect(driven.has(id)).toBe(true);
  // Every moved wait has a drive: none is listed as not driven.
  expect(inputs.lock_waits.not_driven).toEqual([]);
});

test("window and merge-bot row waits have real shared-helper drives", () => {
  const drives: [string, (typeof SITES)[number]["lock"]][] = [
    ["window-facts-review", "window-facts-row"],
    ["window-checks-settlement", "window-checks-row"],
    ["window-repo-queue", "window-facts-row"],
    ["window-group-event", "window-group-row"],
    ["merge-bot-judgement-row", "merge-bot-judgement-row"],
  ];
  for (const [id, lock] of drives) {
    expect(SITES.find((site) => site.id === id)?.lock).toBe(lock);
  }
});

test("counts reconcile: the contention drive releases inside the reconcile's own deadline", () => {
  const site = SITES.find((candidate) => candidate.id === "counts-reconcile");
  if (site === undefined) throw new Error("no counts-reconcile site");
  expect(site.contention).toMatchObject({ release_after_ms: 0, deadline_ms: 1000 });
  const request = site.request({} as Parameters<typeof site.request>[0]);
  expect(request.env?.PGOPTIONS).toBe("-c log_statement=all -c log_duration=on");
});

const RECONCILE_APP = "short-transactions-counts-reconcile";
const RECONCILE_T = 1_800_000_000_000;

function reconcileLine(ms: number, pid: number, level: string, text: string): string {
  const at = new Date(RECONCILE_T + ms).toISOString().replace("T", " ").slice(0, 23);
  return `${at} UTC [${pid}] postgres@st_drives ${RECONCILE_APP} xid=0 ${level}:  ${text}`;
}

function reconcileParts(ms: number, open = false): string[] {
  const lines: string[] = [];
  for (let part = 0; part < 6208; part++) {
    const pid = 300 + (part % 4);
    lines.push(
      reconcileLine(ms, pid, "LOG", "statement: begin"),
      reconcileLine(
        ms,
        pid,
        "LOG",
        part < 5440
          ? "execute stmtcache_part: with counted as (select 1), moved as ("
          : "execute stmtcache_row: with counted (items) as materialized (select 1), moved as (delete from search_coverage_row_parts where kind = $1::text and part = $2::smallint) select 1"
      )
    );
    if (part < 5440)
      lines.push(
        "\t\tdelete from search_coverage_window_parts where kind = $1::text and part = $2::smallint",
        "\t\treturning model)"
      );
    if (!(open && part === 6207))
      lines.push(
        reconcileLine(ms, pid, "LOG", "statement: commit"),
        reconcileLine(ms, pid, "LOG", "duration: 0.001 ms")
      );
  }
  return lines;
}

function reconcileAttempt(ms: number, pid: number, took: boolean): string[] {
  return [
    reconcileLine(ms, pid, "LOG", "statement: begin"),
    reconcileLine(
      ms,
      pid,
      "LOG",
      "statement: set local statement_timeout = 3499; set local lock_timeout = '1s'; lock table artifact_versions, embeddings, check_results, handoffs in access share mode nowait"
    ),
    reconcileLine(
      ms,
      pid,
      "LOG",
      "execute stmtcache_try: select pg_try_advisory_xact_lock(hashtext('search-coverage-counts'))"
    ),
    ...(took
      ? [
          reconcileLine(
            ms + 1,
            pid,
            "LOG",
            "execute stmtcache_reconcile: with counted (kind, model, matched, dead, items) as ("
          ),
          "\tselect kind, model, matched, dead, sum(items)::bigint",
          "\tfrom search_coverage_window_parts group by kind, model, matched, dead),",
          "\t     moved as (delete from search_coverage_deltas where kind = any($1::text[]))",
          reconcileLine(ms + 2, pid, "LOG", "statement: commit"),
          reconcileLine(ms + 2, pid, "LOG", "duration: 0.001 ms"),
        ]
      : [reconcileLine(ms, pid, "LOG", "statement: rollback")]),
  ];
}

function reconcileWait(ms: number, pid: number): string[] {
  return [
    reconcileLine(ms, pid, "LOG", "execute <unnamed>: select set_config('lock_timeout', $1, true)"),
    reconcileLine(
      ms,
      pid,
      "LOG",
      "execute <unnamed>: select pg_advisory_lock(hashtext('search-coverage-counts'))"
    ),
  ];
}

function reconcileRefusal(ms: number, pid: number): string[] {
  return [
    reconcileLine(ms, pid, "ERROR", "canceling statement due to lock timeout"),
    reconcileLine(
      ms,
      pid,
      "STATEMENT",
      "select pg_advisory_lock(hashtext('search-coverage-counts'))"
    ),
  ];
}

const reconcileHeldLog = (openPart = false, refused = true) =>
  [
    ...reconcileParts(10),
    ...reconcileAttempt(1000, 400, false),
    ...reconcileWait(1010, 401),
    ...(refused ? reconcileRefusal(2010, 401) : []),
    ...reconcileWait(4000, 402),
    ...reconcileRefusal(5000, 402),
    ...reconcileParts(9100, openPart),
    ...reconcileAttempt(9500, 403, true),
  ].join("\n");

const reconcileContentionLog = (between = false) =>
  [
    ...reconcileParts(10),
    ...reconcileAttempt(1000, 400, false),
    ...reconcileWait(1010, 401),
    reconcileLine(1100, 401, "LOG", "statement: begin"),
    reconcileLine(1100, 401, "LOG", "statement: rollback"),
    ...(between ? reconcileWait(1105, 402) : []),
    ...reconcileAttempt(1110, 400, true),
  ].join("\n");

test("counts reconcile: the held drive binds the first waiter, its refusal and the later recount's one write", () => {
  const marks = { held_ms: RECONCILE_T + 100, released_ms: RECONCILE_T + 9000 };
  const waiter = { pid: 401, query_start_us: (RECONCILE_T + 1010) * 1000 };
  const evidence = reconcileEvidence(reconcileHeldLog(), RECONCILE_APP, marks, waiter);
  expect(reconcileProblems(evidence, "hold")).toEqual([]);
  expect(evidence.later_waits.map(({ pid }) => pid)).toEqual([402]);
  expect(evidence.parts_committed_before_write).toBe(6208);
  expect(evidence.refusal?.at_ms).toBe(RECONCILE_T + 2010);
  // A group's wait seen first is not the reconcile's.
  expect(
    reconcileProblems(
      reconcileEvidence(reconcileHeldLog(), RECONCILE_APP, marks, {
        pid: 402,
        query_start_us: (RECONCILE_T + 4000) * 1000,
      }),
      "hold"
    )
  ).toContain(
    "the first waiter the samples saw is not the reconcile's counts-key wait after its held try"
  );
  expect(
    reconcileProblems(
      reconcileEvidence(reconcileHeldLog(true), RECONCILE_APP, marks, waiter),
      "hold"
    )
  ).toEqual([
    "1 part repairs were open at the reconcile's write",
    "6207 part repairs committed before the reconcile's write, not the recount's 6208",
  ]);
  expect(
    reconcileProblems(
      reconcileEvidence(reconcileHeldLog(false, false), RECONCILE_APP, marks, waiter),
      "hold"
    )
  ).toContain("the held reconcile's wait logged no lock timeout (55P03)");
  expect(reconcileProblems(null, "hold")).toEqual([
    "the reconcile drive recorded no statement-log evidence",
  ]);
});

test("counts reconcile: the contention drive's same invocation writes after its wait is granted", () => {
  const marks = { held_ms: RECONCILE_T + 100, released_ms: RECONCILE_T + 1090 };
  const waiter = { pid: 401, query_start_us: (RECONCILE_T + 1010) * 1000 };
  expect(
    reconcileProblems(
      reconcileEvidence(reconcileContentionLog(), RECONCILE_APP, marks, waiter),
      "contention"
    )
  ).toEqual([]);
  expect(
    reconcileProblems(
      reconcileEvidence(reconcileContentionLog(true), RECONCILE_APP, marks, waiter),
      "contention"
    )
  ).toEqual([
    "another counts-key wait came between the reconcile's wait and its write, so the write is another invocation's",
  ]);
  // The held drive's log is no contention drive: its wait was refused.
  expect(
    reconcileProblems(
      reconcileEvidence(reconcileHeldLog(), RECONCILE_APP, marks, waiter),
      "contention"
    )
  ).toContain("the reconcile's wait was refused though the holder let go inside its bound");
});

test("the shutdown cursor needs held, later and unchanged further invocations", () => {
  const before = { versions: 1, version_at: "before", pending: true };
  const settled = { versions: 2, version_at: "after", pending: false };
  const record = {
    document: "doc",
    before,
    held_pass: { name: "held", started_us: 1, ended_us: 2, state: before },
    later_pass: { name: "later", started_us: 3, ended_us: 4, state: settled },
    further_pass: { name: "further", started_us: 5, ended_us: 6, state: settled },
  };
  expect(shutdownProblems(record)).toEqual([]);
  expect(
    shutdownProblems({
      ...record,
      further_pass: { ...record.further_pass, state: { ...settled, version_at: "again" } },
    })
  ).toContain("after the further pass the settlement's recorded state changed");
  expect(shutdownProblems({ ...record, held_pass: null })).toContain(
    "the held shutdown left no settlement owed"
  );
});

test("the base shutdown control accepts a bounded wait whose transaction rolls back whole", () => {
  const log = [
    "2026-12-13 00:31:17.118 UTC [4102] postgres@st_drives short-transactions-shutdown xid=0 LOG:  statement: begin",
    "2026-12-13 00:31:17.120 UTC [4102] postgres@st_drives dispatch-settlement xid=0 LOG:  execute s: savepoint shutdown_settlement_lock",
    "2026-12-13 00:31:17.220 UTC [4102] postgres@st_drives dispatch-settlement xid=0 ERROR:  canceling statement due to lock timeout",
    "2026-12-13 00:31:17.220 UTC [4102] postgres@st_drives dispatch-settlement xid=0 ERROR:  current transaction is aborted, commands ignored until end of transaction block",
    "2026-12-13 00:31:17.220 UTC [4102] postgres@st_drives dispatch-settlement xid=0 LOG:  statement: rollback",
  ].join("\n");
  const bounded = boundedShutdownEvidence(log, 4102);
  expect(bounded.transaction_ms).toBe(102);
  expect(bounded.aborted_lines).toHaveLength(1);
  const before = { versions: 2, version_at: "before", pending: true };
  const settled = { versions: 3, version_at: "after", pending: false };
  const record = {
    document: "doc",
    before,
    held_pass: { name: "held", started_us: 1, ended_us: 2, state: before },
    later_pass: { name: "later", started_us: 3, ended_us: 4, state: settled },
    further_pass: { name: "further", started_us: 5, ended_us: 6, state: settled },
    bounded,
  };
  expect(shutdownProblems(record)).toEqual([]);
  expect(shutdownProblems({ ...record, bounded: { ...bounded, transaction_ms: 5001 } })).toContain(
    "a transaction of the shutdown settlement stayed open past 5 s or logged no end"
  );
  expect(
    shutdownProblems({
      ...record,
      held_pass: { ...record.held_pass, state: { ...before, pending: false } },
    })
  ).toContain("the held shutdown left no settlement owed");
});

for (const [problem, change, failure] of [
  [
    "its restore did not happen",
    (record: ChangedWait) => {
      Object.assign(record, {
        completion: {
          ok: false,
          detail:
            "found no the staged decisions document's ask block moved into the spec: the ask's row names the spec, and the spec has an artifact.version event after the hold",
          t_us: LOAD_END + 28 * S,
        },
      });
    },
    "its work did not complete: found no the staged decisions document's ask block moved into the spec",
  ],
  [
    "no witness reached the held owner",
    (record: ChangedWait) => {
      Object.assign(record, { reached: null, waiters: [] });
    },
    "no work reached the lock within",
  ],
  [
    "the third-phase lock never passed to the command",
    (record: ChangedWait) => {
      Object.assign(record, {
        failures: [
          "the command did not wait for the decisions step's third-phase lock within 300 s",
        ],
      });
    },
    "the command did not wait for the decisions step's third-phase lock",
  ],
] as const) {
  test(`review finding 1 (v18 review): the staged restore drive fails its site where ${problem}`, () => {
    const result = analyze(
      writeRun({ waits: withRecord("decisions-restore-issue", change) }),
      "head"
    );
    expect(result.failures).toContainEqual(
      expect.stringMatching(/^moved wait decisions-restore-issue was not driven: /)
    );
    expect(result.failures.join("\n")).toContain(failure);
    expect(result.verdict).toBe("fail");
    expect(result.exit).toBe(1);
  });
}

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

test("an activity report after the last placed id remains open with the longest activity lifetime", () => {
  // No lock read places the final activity report. It can still be the earlier transaction,
  // so its unknown-id lifetime must include that whole activity span.
  const result = analyze(
    writeRun({
      transactions: [...headTries(), { ...MEANING, tailXactStart: MEANING.from }],
      r3: { Transactions: [r3Of(MEANING, 7000)] },
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  expect(result.transactions).toMatchObject({ rows_naming_none: 0, rows_naming_none_unsettled: 0 });
  expect(result.census.transactions).toContainEqual(
    expect.objectContaining({ path: "meaning-search", pid: 601, vxid: "7/1", sampled: "over 5 s" })
  );
  expect(result.census.transactions).toContainEqual(
    expect.objectContaining({ pid: 601, vxid: "", open_at_most_ms: 7200 })
  );
});

test("an unknown-id activity report after a sampling gap retains its lifetime and the coverage failure", () => {
  // Lock silence does not close the activity span or make its bounds disappear.
  const result = analyze(
    writeRun({
      transactions: [...headTries(), { ...MEANING, tailXactStart: MEANING.from }],
      r3: { Transactions: [r3Of(MEANING, 7000)] },
      missedSamples: { from: MEANING.to, to: MEANING.to + 0.3 * S },
    }),
    "head"
  );
  expect(result.exit).toBe(1);
  expect(result.failures).toEqual([
    expect.stringMatching(/^activity sampler: coverage gap 3\d\d(\.\d+)? ms .*not a node pause/),
  ]);
  expect(result.census.transactions).toContainEqual(
    expect.objectContaining({ pid: 601, vxid: "", open_at_most_ms: 7450 })
  );
  expect(result.transactions).toMatchObject({ rows_naming_none_unsettled: 0 });
});

test("a separate unknown-id activity report with a stale start is bounded by activity, not that start", () => {
  // A changed start is a separate activity span, with a 150 ms upper bound, not a 5-minute age.
  const result = analyze(
    writeRun({
      transactions: [...headTries(), { ...MEANING, tailXactStart: MEANING.from - 300 * S }],
      r3: { Transactions: [r3Of(MEANING, 7000)] },
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  expect(result.transactions).toMatchObject({ rows_naming_none: 0, rows_naming_none_unsettled: 0 });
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

test("an R3 coverage record fails the head no longer, whatever path it names: the database's timer proves coverage, and R3's reading still lists the record", () => {
  const result = analyze(
    writeRun({ r3: { Coverage: [{ Kind: "coverage", Reason: "late read", Tx: "601@1#7/1" }] } }),
    "head"
  );
  expect(result.exit).toBe(0);
  expect(result.failures).toEqual([]);
  expect((result as unknown as { r3: { coverage_records: number } }).r3.coverage_records).toBe(1);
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

test("a target the run did not drive fails the head: a site with no record", () => {
  const noCursor = analyze(
    writeRun({ waits: headWaits().filter((record) => record.id !== "suggestion-cursor") }),
    "head"
  );
  expect(noCursor.exit).toBe(1);
  expect(noCursor.failures).toEqual([
    "moved wait suggestion-cursor was not driven: the lock-wait phase holds no record of it",
  ]);
});

test("a target the run did not drive fails the head: a plan that leaves a site out", () => {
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
});

test("a target the run did not drive fails the head: a request the server refused", () => {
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
});

test("a target the run did not drive fails the head: an R1 group with no work in the window", () => {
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

/**
 * The statement a site that names its writer (Site.writer, Site.writerCommits) waits in at the
 * base, where its lock's statement is another writer's (31c9b42d): each parked lane's writer of
 * the claim (api/comment_mention_claims.go), the Retry's resolution in its update of the held
 * attempt row, and the COMMIT of each other Retry's transaction, whose deferred watermark upsert
 * waits (api/comment_delivery.go), as the drive's reach and its control counts select it.
 */
const BASE_SITE_STATEMENTS: Record<string, string> = {
  // Main's writers of a head row (31c43bc4), each waiting for the held row in its statement.
  "mark-head-checked":
    "update pull_request_heads set checked_at = $3, attribution_rule = $4 where repo = $1 and number = $2",
  "leave-closed-heads-unread":
    "update pull_request_heads set checked_at = null where lower(repo) = lower($1) and state = 'open' and checked_at is not null and ((number = $2 and base_ref = $3) or ($4 and head_ref = $3))",
  "stamp-refused-window-head":
    "with stamped as ( update pull_request_heads set checked_at = $3, attribution_rule = $4 where repo = $1 and number = $2 returning number, state, issue_key ), owed as ( insert into pull_request_link_reads (repo, number, generation, due_at) select lower($1), number, nextval('pull_request_link_read_generations'), clock_timestamp() + $5::interval from stamped where state = 'open' and issue_key is null on conflict (repo, number) do update set generation = excluded.generation returning repo ) select pg_notify($6, '') from owed",
  "leave-linked-heads-unread":
    "update pull_request_heads h set checked_at = null from unnest($1::text[], $2::bigint[]) as linked(repo, number) where lower(h.repo) = lower(linked.repo) and h.number = linked.number and h.state in ('open', 'merged') and h.checked_at is not null",
  "leave-overtaken-head-unread":
    "update pull_request_heads h set checked_at = null from unnest($1::text[], $2::bigint[]) as linked(repo, number) where lower(h.repo) = lower(linked.repo) and h.number = linked.number and h.state in ('open', 'merged') and h.checked_at is not null",
  "owe-overtaken-window-read":
    "with owed as ( select distinct lower(linked.repo) as repo, linked.number from unnest($1::text[], $2::bigint[]) as linked(repo, number) left join lateral ( select h.state from pull_request_heads h where lower(h.repo) = lower(linked.repo) and h.number = linked.number and h.state in ('open', 'merged') order by (h.state = 'open') desc limit 1 ) h on true where lower(linked.repo) in (select lower(w) from unnest($3::text[]) w) and (h.state is null or h.state = 'open') ), written as ( insert into pull_request_link_reads (repo, number, generation, due_at) select repo, number, nextval('pull_request_link_read_generations'), clock_timestamp() from owed order by repo, number on conflict (repo, number) do update set generation = excluded.generation, due_at = excluded.due_at returning repo ) select pg_notify($4, notified.repo), pg_notify($5, '') from (select distinct repo from written) notified",
  "record-watch-write":
    "with expiry as ( update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz) where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $3 and state = 'open' returning issue_key ) select check_states_owe_pull_request($1, $2) where $5::boolean",
  "check-states-expiry":
    "update pull_request_heads set ci_record_expires_at = greatest(coalesce(ci_record_expires_at, '-infinity'::timestamptz), $3) where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $4 and state = 'open' returning coalesce(ci_gave_up_sha = head_sha, false)",
  "reconcile-advance-expiry":
    "update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz, now() + make_interval(secs => $5::float8)) where repo = $1 and number = $2 and head_sha = $3",
  "reconcile-leave-expired":
    "update pull_request_heads set ci_read_sha = null, ci_record_expires_at = coalesce(ci_record_expires_at, now()) where repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is not distinct from $4::timestamptz returning ci_record_expires_at",
  "reconcile-give-up":
    "update pull_request_heads set ci_read_sha = $3, ci_gave_up_sha = $3 where repo = $1 and number = $2 and head_sha = $3",
  "reconcile-clear-expiry":
    "update pull_request_heads set ci_record_expires_at = null, ci_read_sha = case when $5::boolean then null else ci_read_sha end where repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is not distinct from $4::timestamptz",
  "reconcile-keep-expiry":
    "update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz) where repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is distinct from greatest(ci_record_expires_at, $4::timestamptz)",
  "reconcile-leave-unread":
    "update pull_request_heads set ci_read_sha = null where repo = $1 and number = $2 and head_sha = $3 and ci_read_sha = $3",
  "reconcile-stamp-read":
    "update pull_request_heads set ci_read_sha = $3, ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz) where repo = $1 and number = $2 and head_sha = $3 and (ci_read_sha is distinct from $3 or ci_record_expires_at is distinct from greatest(ci_record_expires_at, $4::timestamptz))",
  "mention-claim-refresh":
    "update comment_deliveries d set claimed_at = now() from unnest($1::uuid[], $2::text[], $3::int[], $4::timestamptz[]) as queued(comment_id, target, attempt, claimed_at)",
  "mention-claim-release":
    "update comment_deliveries d set claimed_at = null from unnest($1::uuid[], $2::text[], $3::int[], $4::timestamptz[]) as held(comment_id, target, attempt, claimed_at)",
  "mention-queued-claim":
    "update comment_deliveries set claimed_at = now() where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and (claimed_at is null or claimed_at < now() - interval '1 minute') returning claimed_at",
  "delivery-attempt-row":
    "update comment_deliveries set claimed_at = now(), delivery = $5, session_id = coalesce(session_id, $6), resolve_error = $7 where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and claimed_at = $4",
  "delivery-resolution": "commit",
  "mention-role-wait": "commit",
  "delivery-watermark-unowned": "commit",
  "delivery-watermark-made": "commit",
  // 605c67fb's reconciliation batch writes the issue row W9 holds (docs/task_progress.go:288-295).
  "meaning-task-progress-try":
    "update issues set tasks_done = $2, tasks_total = $3, tasks_version = $4 where key = $1",
};

/** Each lock's statement in the baseline build, 605c67fb, inside the transaction that waits on it. */
const BASE_STATEMENTS: Record<string, string> = {
  owner: "select locked_key, legacy_fleet from public.owner_lock('exclusive', $1::text[], $2, $3)",
  "owner-row":
    'select key from issues where key = any($1::text[]) order by key collate "C" for no key update',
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
  "counts-part": "select pg_advisory_xact_lock(hashtext($1::text), $2::int)",
  registry: "select pg_advisory_xact_lock($1)",
  "search-items": "select pg_advisory_xact_lock(hashtext('dispatch-search-items'), 0)",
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
  queue: "select pg_advisory_xact_lock($1, hashtext($2))",
  copy: "select pg_advisory_xact_lock($1, hashtext($2))",
  "spec-terms": "select pg_advisory_xact_lock(hashtext('spec-terms:' || $1))",
  observations: "select pg_advisory_xact_lock($1, 0)",
  "legion-position": "select state_url from legion_event_cursors where project = $1 for update",
  "legion-setting": "select state_url from legion_settings where project = $1 for update",
  "head-link-read":
    "select pg_advisory_xact_lock(key) from (select distinct hashtextextended('pull-request-link-read:' || lower($1) || '#' || number::text, 0) as key from unnest($2::bigint[]) as pr(number) order by key offset 0) keys",
  "merge-window": "select pg_advisory_xact_lock($1,hashtext($2))",
  "window-facts-row":
    "insert into pull_request_window_facts (repo, number, head_sha, unread, updated_at) values ($1, $2, $3, $4, clock_timestamp()) on conflict (repo, number) do update set updated_at = pull_request_window_facts.updated_at where false",
  "window-checks-row":
    "select settlement, unread from pull_request_window_checks where repo = $1 and number = $2 and head_sha = $3 for update",
  "window-group-row":
    "insert into merge_window_merge_groups as kept (repo, head_sha, head_ref, base_sha) values ($1, $2, $3, $4) on conflict (repo, head_sha) do update set head_ref = excluded.head_ref",
  "merge-bot-judgement-row":
    "select judgement from merge_bot_judgements where repo = $1 for update",
  "merge-bot-outcome-claim":
    "select pg_advisory_xact_lock(hashtext('merge_bot_outcome_claims:' || $1))",
  "watermark-row":
    "update comment_deliveries d set claimed_at = now() from unnest($1::uuid[], $2::text[], $3::int[], $4::timestamptz[]) as queued(comment_id, target, attempt, claimed_at) where d.comment_id = queued.comment_id",
  "comment-attempt-row":
    "update comment_deliveries set claimed_at = now(), delivery = $5, session_id = coalesce(session_id, $6), resolve_error = $7 where comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and claimed_at = $4 returning comment_id",
  "comment-watermark-unowned": "commit",
  "publisher-hold-row":
    "select holder = $2 and expires_at > now() from duty_holds where name = $1 for share",
  cursor: "select event_id from suggestion_outcome_cursor for update",
  "github-snippet-row":
    "update github_repository_generations set generation = generation + 1 where $3 or repository_id = any($1::bigint[]) or repository = any($2::text[])",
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
  const waiters = sites().map((planned, n) => {
    // The waiters stand in three slots of 7 s; the cursor's no-wait drive and each turned try's
    // base drive read their request between the hold and the release (contentionVerdict), so
    // their waiters take the first slot wherever they stand.
    const noWait =
      planned.lock === "cursor" ||
      SITES.find((candidate) => candidate.id === planned.id)?.tries !== undefined;
    const slot = noWait ? 0 : n % 3;
    // From 5000, clear of the drive's own sessions (LOCK_HOLD from 900, CACHE_STATE_PID 903)
    // however many sites the plan holds.
    return {
      pid: 5000 + n,
      vxid: `9/${n}`,
      from: LOAD_END + (1 + slot * 7) * S,
      to: LOAD_END + (7.5 + slot * 7) * S,
      query: BASE_SITE_STATEMENTS[planned.id] ?? BASE_STATEMENTS[planned.lock] ?? "select 1",
      waitType: "Lock",
    };
  });
  return [...groups, ...waiters];
}

function baselineRun(confirmed: (tx: Tx) => boolean, extra: Case = {}): string {
  const transactions = baselineTransactions();
  const waiters = transactions.slice(R1_STATEMENTS.length);
  return writeRun({
    arm: "base",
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
    baselineRun((tx) => tx.pid !== 703 && tx.pid !== 5001),
    "baseline"
  );
  expect(unconfirmed.exit).toBe(1);
  expect(unconfirmed.failures).toEqual([
    "R1 group version-insert: 1 transactions held one vxid across more than 5 s of samples, and R3 confirmed none of them long",
    "moved wait edit-room: no transaction that waited on the holder was both seen open past 5 s in the samples and confirmed long by R3 (1 seen past 5 s, 0 confirmed by R3), and none was cut at the role's 5 s",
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
    `R1 group recount has 1 transactions open past 5 s and 0 cut at the role's 5 s here, so ${commit}, which --historical-fixes names, did not remove its cause before this build`,
  ]);
});

/**
 * historicalFixes is the reverted-fix control's recount commit and flags: production's pair and
 * the two groups whose fixes it reverts.
 */
function historicalFixes() {
  const recount = "a".repeat(40);
  const objectPass = "b".repeat(40);
  const fixes = [
    "--production-io",
    PRODUCTION_IO,
    "--historical-fixes",
    `recount=${recount},object-pass-read=${objectPass}`,
  ];
  return { recount, fixes };
}

test("the reverted-fix control reproduces each group --historical-fixes names, or the group does not pass: a reproduced group", () => {
  const { recount, fixes } = historicalFixes();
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
});

test("the reverted-fix control reproduces each group --historical-fixes names, or the group does not pass: a group R3 confirms none of", () => {
  const { recount, fixes } = historicalFixes();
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
});

test("the reverted-fix control reproduces each group --historical-fixes names, or the group does not pass: a control that names no group", () => {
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

/** A search's or a coverage read's answer the preflight's stub server gives, one per try. */
interface StubSearch {
  status: number;
  code?: string;
}

/**
 * stubAnswer is the stub's answer to the try numbered `tried` of a read whose tries answer
 * `answers` in turn, the last again once they run out: `ok` as JSON for a 200, else a refusal with
 * the answer's status and code.
 */
function stubAnswer(answers: StubSearch[], tried: number, ok: unknown): Response {
  const answer = answers[Math.min(tried, answers.length - 1)] ?? { status: 200 };
  return answer.status === 200
    ? Response.json(ok)
    : Response.json({ code: answer.code, error: "stub refusal" }, { status: answer.status });
}

/**
 * preflight runs `short-transactions.ts preflight` against a stub of the server whose searches
 * answer `searches` in turn and whose coverage reads answer `coverages` in turn (the last again once
 * they run out), and answers its exit status, the search and coverage checks of preflight.json, and
 * preflight.json's path. The run is a process of its own, as the drive runs it, so the stub serves
 * it from this one.
 */
async function preflight(
  searches: StubSearch[],
  coverages: StubSearch[] = [{ status: 200 }]
): Promise<{
  exit: number;
  search: Record<string, unknown>;
  coverage: Record<string, unknown>;
  path: string;
}> {
  const commit = "c".repeat(40);
  let tried = 0;
  let covered = 0;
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
      if (path === "/api/v1/search")
        return stubAnswer(searches, tried++, { results: [], total: 0 });
      if (path === "/api/v1/search/coverage") return stubAnswer(coverages, covered++, { total: 0 });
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
        'time=2026-12-09T17:06:06.781Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search/coverage path=/api/v1/search/coverage status=503 elapsed_ms=10036',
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
    const coverage = written.checks.find((check: { name: string }) => check.name === "coverage");
    return { exit, search, coverage, path: out };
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
  // Any other refusal is a server that does not serve the search, at once and on any try:
  // SEARCH_ITEMS_NOT_FILLED, which a first boot answers while its search indexes build, among them.
  for (const refused of [
    [{ status: 500, code: "INTERNAL" }],
    [{ status: 503, code: "DATABASE_UNAVAILABLE" }],
    [{ status: 503, code: "SEARCH_ITEMS_NOT_FILLED" }],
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

test("the preflight notes a coverage read that runs out its bound at every try, and fails any other refusal", async () => {
  const timeout = { status: 503, code: "SEARCH_COVERAGE_TIMEOUT" };
  const searched = [{ status: 200 }];
  const slow = await preflight(searched, [timeout]);
  expect(slow.exit).toBe(0);
  expect(slow.coverage.ok).toBe(true);
  expect((slow.coverage.tries as unknown[]).length).toBe(3);
  expect(String(slow.coverage.note)).toContain(
    "503 SEARCH_COVERAGE_TIMEOUT at each of its 3 tries"
  );
  expect(slow.coverage.log_lines).toEqual([
    'time=2026-12-09T17:06:06.781Z level=INFO msg="dispatch: request" method=GET route=/api/v1/search/coverage path=/api/v1/search/coverage status=503 elapsed_ms=10036',
  ]);
  // The search's own timeout is no coverage timeout, and counts were not filled is no slow cache.
  for (const refused of [
    [{ status: 503, code: "SEARCH_TIMEOUT" }],
    [{ status: 503, code: "SEARCH_COVERAGE_NOT_FILLED" }],
  ]) {
    const failed = await preflight(searched, refused);
    expect(failed.exit).toBe(1);
    expect(failed.coverage.ok).toBe(false);
    expect((failed.coverage.tries as unknown[]).length).toBe(1);
    expect(failed.coverage.note).toBeUndefined();
  }
  const warmed = await preflight(searched, [timeout, { status: 200 }]);
  expect(warmed.exit).toBe(0);
  expect((warmed.coverage.tries as unknown[]).length).toBe(2);
  expect(warmed.coverage.note).toBeUndefined();
});

/**
 * FIRST_BOOT_SHELL runs the command its arguments name (st_drive or st_cold_case) up to the first
 * boot's stop. Every step before the boot answers as a drive's does, the boot listens at once, and
 * fills and the preflight stand in for short-transactions.ts's, each writing its name to the record
 * ($1) when it runs: the preflight refuses, as the server refuses a search while its search indexes
 * build in the background, until fills has succeeded, and fills fails where ST_TEST_FILLS_FAIL is
 * set. The first boot's stop writes its name and ends the run.
 */
const FIRST_BOOT_SHELL = `
set -euo pipefail
record=$1 root=$2
shift 2
st_ts=short-transactions.ts
st_case="" st_case_pgbin="" st_case_dir="" st_event_at=60 st_reconnect_limit=300
declare -A st_log_names=()
st_log() { :; }
st_refuse() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 2; }
st_die() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 1; }
for stub in require_commands st_database_name st_commit st_executable st_positive \\
  baseline_read_listen_limit st_fixture_files st_check_postgres st_postgres_setup_record \\
  st_resources st_arm_cleanup st_create_database st_index_ratio st_start_stub st_server_inputs \\
  st_check_commit st_evidence_boot st_timer_setup st_timer_mark st_spans_wait; do
  eval "$stub() { :; }"
done
st_guard_dsns() { st_admin_env=$1 st_app_env=$2; }
st_sha256() { printf 'sha\\n'; }
st_recipe_sha256() { printf 'sha\\n'; }
st_now_us() { date +%s%6N; }
st_admin_psql() { printf 'short-transactions fixture fp\\n'; }
st_psql() { case "$*" in *parent_status_fix*) printf '1\\n' ;; *) printf '0\\n' ;; esac; }
run_database_url_env() { printf -v "$1" 'dbname=%s' "$3"; }
baseline_start() {
  baseline_url=http://127.0.0.1:9 baseline_log="$root/boot1.log" baseline_pid=$$ baseline_token=token
}
baseline_stop_server() { printf 'stop\\n' >>"$record"; exit 0; }
bun() {
  local key
  case "$2" in
    get)
      for key in \${6//,/ }; do
        case "$key" in
          database) printf 'st_fixture\\n' ;;
          fingerprint) printf 'fp\\n' ;;
          stub_port) printf '18443\\n' ;;
          loadgen_sha256 | query_vectors_sha256) printf 'sha\\n' ;;
          embedder_identity) printf 'stub\\n' ;;
          sample_interval_ms) printf '50\\n' ;;
          duration_s) printf '720\\n' ;;
          cold_s) printf '300\\n' ;;
          verdict) printf 'the pass of text-tree-fill had not run within the 3600 s bound\\n' ;;
          *) return 1 ;;
        esac
      done
      ;;
    inputs) printf '{}\\n' ;;
    fills)
      printf 'fills\\n' >>"$record"
      [[ -z "\${ST_TEST_FILLS_FAIL:-}" ]] || return 1
      : >"$root/filled"
      ;;
    preflight)
      printf 'preflight\\n' >>"$record"
      [[ -e "$root/filled" ]]
      ;;
    *) return 1 ;;
  esac
}
"$@"
`;

test("drive and cold-case run the first boot's preflight only once its fills and background search index build have succeeded", () => {
  const root = join(work, `first-boot-order-${runs++}`);
  const fixture = join(root, "fixture");
  const caseDir = join(root, "case");
  mkdirSync(fixture, { recursive: true });
  mkdirSync(join(caseDir, "data"), { recursive: true });
  writeFileSync(join(fixture, "fixture.json"), "{}\n");
  writeFileSync(join(fixture, "query-vectors.json"), "[]\n");
  writeFileSync(join(caseDir, "data", "postmaster.pid"), "1\n");
  const drive = [
    "--admin-dsn-env",
    "ST_ADMIN",
    "--app-dsn-env",
    "ST_APP",
    "--fixture-dir",
    fixture,
    "--database",
    "st_run",
    "--server-commit",
    "0".repeat(40),
    "--loadgen-binary",
    process.execPath,
  ];
  const firstBoot = (fills: "succeeds" | "fails", command: string[]) => {
    const record = join(root, `record-${runs++}`);
    writeFileSync(record, "");
    rmSync(join(root, "filled"), { force: true });
    const ran = recipeShell(
      ["st_drive", "st_cold_case", "st_value"],
      FIRST_BOOT_SHELL,
      [record, root, ...command, "--out", join(root, `out-${runs++}`)],
      { TMPDIR: root, ST_TEST_FILLS_FAIL: fills === "fails" ? "1" : "" }
    );
    return {
      ran,
      steps: readFileSync(record, "utf8")
        .split("\n")
        .filter((step) => step !== ""),
    };
  };
  for (const command of [
    ["st_drive", ...drive, "--lock-waits", "none"],
    ...(["restart", "failover"] as const).map((kind) => [
      "st_cold_case",
      "--case",
      kind,
      "--pgbin",
      root,
      "--dir",
      caseDir,
      ...drive,
      "--r3-reader",
      process.execPath,
    ]),
  ]) {
    const passed = firstBoot("succeeds", command);
    expect(passed.ran.stderr.toString()).toBe("");
    expect(passed.ran.exitCode).toBe(0);
    expect(passed.steps).toEqual(["fills", "preflight", "stop"]);
    // Fills that do not all run stop the drive with fills' verdict, before the preflight.
    const failed = firstBoot("fails", command);
    expect(failed.ran.stderr.toString()).toBe(
      "short-transactions.sh: the first boot's fills did not all run (fills.json): the pass of text-tree-fill had not run within the 3600 s bound\n"
    );
    expect(failed.ran.exitCode).toBe(1);
    expect(failed.steps).toEqual(["fills"]);
  }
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

test("document removal is driven by its own 5 s refusal, not an early success: the default run", () => {
  const removal = site("document-removal");
  expect(removal.expected_answer).toEqual({
    status: 500,
    wait_ms: 5000,
    reason: expect.any(String),
  });
  const positive = analyze(writeRun({}), "head");
  expectProtectedPathsPass(positive);
});

test.each([200, 500])(
  "document removal is driven by its own 5 s refusal, not an early success: an early %d",
  (status) => {
    const removal = site("document-removal");
    const n = sites().findIndex((planned) => planned.id === removal.id);
    const short = headTry(n);
    if (short === null) throw new Error("the removal has no room waiter");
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
);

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
  read_witness?: ReadWitness | null;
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

test("a write in the protected SELECT transaction fails even after its advisory hold is released", () => {
  const result = analyze(
    writeRun({
      waits: withRecord("parent-status-fix", (record, waiter) => {
        // The plan's read transaction rolls back; steps must write in their own transactions.
        record.contention.writes.push({
          pid: waiter.pid,
          vxid: `${waiter.vxid}1`,
          backend_start_us: BACKEND_START,
          at_us: waiter.to + 0.2 * S,
          advisory: [[1, 2, 1]],
        });
      }),
    }),
    "head"
  );
  expect(result.exit).toBe(1);
  expect(result.failures.join("\n")).toContain("the held protected SELECT on issues wrote");
});

/** A granted relation lock predates release; activity ties the later SELECT to that transaction. */
function ownedRead(record: ChangedWait, waiter: Tx, table = "issues") {
  const released = record.marks.find((mark) => mark.what === "released")?.t_us ?? 0;
  const at = Math.max(released, waiter.to) + 10_000;
  const selected = {
    t_us: at,
    pid: waiter.pid,
    backend_start_us: BACKEND_START,
    vxid: waiter.vxid,
    mode: "AccessShareLock",
    xact_start_us: waiter.from,
    query_start_us: at - 1000,
    query: `select * from ${table} where id = $1`,
  };
  const witness = {
    table,
    pid: waiter.pid,
    backend_start_us: BACKEND_START,
    vxid: waiter.vxid,
    seen_us: waiter.from + 100_000,
    held_mode: "RowExclusiveLock",
    xact_start_us: waiter.from,
    activity: [
      selected,
      { ...selected, t_us: at + 10_000, xact_start_us: null, vxid: "", mode: null },
    ],
    ended_us: (at + 10_000) as number | null,
  };
  record.read_witness = witness;
  return witness;
}

test("a read-only site whose waiting transaction held the table before its wait shares it", () => {
  const result = analyze(
    writeRun({
      waits: withRecord("existing-external-issue", (record, waiter) => {
        ownedRead(record, waiter);
      }),
    }),
    "head"
  );
  expect(result.exit).toBe(1);
  const site = result.lock_waits.find((wait) => wait.id === "existing-external-issue");
  expect(site?.contention?.verdict).toBe("shared");
  expect(result.failures.join("\n")).toContain("issues (RowExclusiveLock held before the wait)");
});

for (const id of ["existing-external-issue", "parent-status-fix", "room-history-replaced"]) {
  test(`v20 preheld read: the base controls ${id} with its SELECT after release in the waiting transaction`, () => {
    const waiters = baselineTransactions().slice(R1_STATEMENTS.length);
    const waits = sites().map((planned, n) => {
      const waiter = waiters[n] as Tx;
      const record = wait(planned, [waiter], "blocked waiter", "shared");
      if (planned.id === id) ownedRead(record, waiter, planned.read_witness);
      return record;
    });
    const result = analyze(
      baselineRun(() => true, { waits }),
      "baseline"
    );
    expect(result.failures).toEqual([]);
    expect(result.lock_waits.find((site) => site.id === id)?.contention?.verdict).toBe("shared");
    const head = analyze(
      baselineRun(() => true, { waits }),
      "head"
    );
    expect(head.failures).toContainEqual(
      expect.stringMatching(new RegExp(`^moved wait ${id}: .*share a virtualtransaction`))
    );
  });
}

for (const fault of [
  "no SELECT",
  "different xact_start",
  "different relation vxid",
  "reused PID",
  "before release",
  "no transaction end",
  "no relation lock",
] as const) {
  test(`v20 preheld read: no base control with ${fault}`, () => {
    const id = "existing-external-issue";
    const waiters = baselineTransactions().slice(R1_STATEMENTS.length);
    const waits = sites().map((planned, n) => {
      const waiter = waiters[n] as Tx;
      const record = wait(planned, [waiter], "blocked waiter", "shared");
      if (planned.id === id) {
        const witness = ownedRead(record, waiter);
        const row = witness.activity[0];
        if (row === undefined) throw new Error("no SELECT in the owned-read fixture");
        if (fault === "no SELECT") row.query = "select 1";
        if (fault === "different xact_start") row.xact_start_us = waiter.from + 1;
        if (fault === "different relation vxid") row.vxid = `${waiter.vxid}1`;
        if (fault === "reused PID") row.backend_start_us++;
        if (fault === "before release") row.t_us = waiter.from;
        if (fault === "no transaction end") witness.ended_us = null;
        if (fault === "no relation lock") row.mode = null;
      }
      return record;
    });
    const result = analyze(
      baselineRun(() => true, { waits }),
      "baseline"
    );
    expect(result.lock_waits.find((site) => site.id === id)?.contention?.verdict).toBeNull();
    expect(result.failures.join("\n")).toContain("protected SELECT");
  });
}

test("v20 room-history-replaced proof requires the follower's close after release, not settlement's independent verdict", () => {
  const root = join(work, `room-proof-${runs++}`);
  mkdirSync(join(root, "logs"), { recursive: true });
  const previous = process.env.ST_BOOT_WORK;
  process.env.ST_BOOT_WORK = root;
  const c = {
    session: "",
    login: "",
    project: "",
    otherProject: "",
    o: { doc: "room-under-test", releasedUs: String(T0) },
  };
  const path = join(root, "logs/boot-room-history-replaced.log");
  const close = "dispatch: closed a document room whose stored history was replaced";
  const settled =
    "dispatch: closed a document room its settlement found on a replaced stored history; settling it again from the store";
  try {
    for (const [message, room, time, expected] of [
      [close, c.o.doc, T0 + S, true],
      [settled, c.o.doc, T0 + S, false],
      [close, `${c.o.doc}-another`, T0 + S, false],
      [close, c.o.doc, T0 - S, false],
      ["dispatch: confirm a document room's stored history was replaced", c.o.doc, T0 + S, false],
    ] as const) {
      writeFileSync(
        path,
        `time=${new Date(time / 1000).toISOString()} level=INFO msg="${message}" room=${room}\n`
      );
      const proof = historyReplacedClosed(c);
      expect("answered" in proof && proof.answered).toBe(expected);
    }
    writeFileSync(path, "");
    const missing = historyReplacedClosed(c);
    expect("answered" in missing && missing.answered).toBe(false);
  } finally {
    if (previous === undefined) delete process.env.ST_BOOT_WORK;
    else process.env.ST_BOOT_WORK = previous;
  }
});

for (const id of ["closed-issue-asks", "closed-issue-asks-room"]) {
  test(`v20 ${id} setup reopens the row under the hold after the close's document commit`, async () => {
    const planned = SITES.find((site) => site.id === id);
    if (planned === undefined) throw new Error(`no site ${id}`);
    expect(planned.afterHold).toEqual(["ask-open-after-close"]);
    expect(planned.gate).toMatchObject({ door: "document", point: "after-commit" });
    const statements: { query: string; args: unknown[] }[] = [];
    const stage = async (strings: TemplateStringsArray, ...args: unknown[]) => {
      statements.push({ query: strings.join("?"), args });
      return [{ id: "reopened-ask" }];
    };
    const c = {
      session: "",
      login: "",
      project: "",
      otherProject: "",
      o: { key: "LW-1", heldUs: String(T0), ask: "" },
    };
    const record = { setup: [] } as unknown as Parameters<typeof setupSite>[3];
    await setupSite(
      { stage } as unknown as Parameters<typeof setupSite>[0],
      { ...planned, setup: planned.afterHold ?? [] },
      c,
      record,
      {} as Parameters<typeof setupSite>[4]
    );
    expect(statements).toHaveLength(1);
    expect(statements[0]?.query).toContain("update asks set state = 'open', resolution = null");
    expect(statements[0]?.query).toContain("state = 'resolved'");
    expect(statements[0]?.args).toEqual(["LW-1"]);
    expect(c.o.ask).toBe("reopened-ask");
    expect(record.setup).toEqual([
      expect.objectContaining({ name: "ask-open-after-close", status: 200 }),
    ]);
    const proof = planned.proof(c, null);
    expect("sql" in proof && proof.sql).toContain("doc_updates");
  });
}

for (const moves of [1, 0]) {
  test(`the moved-root staging moves the spec's issue only once the settlement waits for the owner staging holds (${moves} row moved)`, async () => {
    const site = SITES.find((candidate) => candidate.id === "settlement-moved-root");
    if (site === undefined) throw new Error("no settlement-moved-root site");
    expect(site.beforeHold).toEqual(["moved-root"]);
    expect(site.afterHold).toEqual(["release-owner"]);
    const order: string[] = [];
    const staged: { query: string; args: unknown[] }[] = [];
    const stage = async (strings: TemplateStringsArray, ...args: unknown[]) => {
      const query = strings.join("?");
      staged.push({ query, args });
      if (query.includes("update issues")) {
        order.push("move");
        return Array.from({ length: moves }, () => ({ key: "LW-2" }));
      }
      order.push(query.includes("pg_advisory_unlock") ? "unlock" : "lock");
      return [{ freed: true }];
    };
    let polls = 0;
    const watch = async (strings: TemplateStringsArray, ...args: unknown[]) => {
      order.push("watch");
      expect(strings.join("?")).toContain("pg_blocking_pids");
      // The settlement by its prefix alone, or in a test-hook name (<prefix>:<boot>:<seq>).
      expect(args).toEqual(["dispatch-settlement", 20, "dispatch-settlement:", 77]);
      return [{ queued: ++polls >= 2 }];
    };
    const phase = {
      stage,
      watch,
      sessions: [{ role: "stage", pid: 77 }],
      plan: { reach_limit_s: 5, poll_ms: 1 },
    } as unknown as Parameters<typeof setupSite>[0];
    const c = {
      session: "",
      login: "",
      project: "",
      otherProject: "",
      o: { key: "LW-2", root: "LW-1", movedRoot: "LW-3" } as Record<string, string>,
    };
    const record = { setup: [] } as unknown as WaitRecord;
    const cleanups: (() => Promise<void>)[] = [];
    const resources = { cleanups } as unknown as Parameters<typeof setupSite>[4];
    const owner = [0x4f574e52, "issue:LW-2"];
    const staging = setupSite(
      phase,
      { ...site, setup: site.beforeHold ?? [] },
      c,
      record,
      resources
    );
    if (moves === 0) {
      await expect(staging).rejects.toThrow("was not under the first root");
      for (const cleanup of cleanups) await cleanup();
      expect(order).toEqual(["lock", "watch", "watch", "move", "unlock"]);
      expect(staged.at(-1)?.args).toEqual(owner);
      return;
    }
    await staging;
    expect(order).toEqual(["lock", "watch", "watch", "move"]);
    expect(staged[0]?.args).toEqual(owner);
    expect(staged[1]?.args).toEqual(["LW-3", "LW-2", "LW-1"]);
    await setupSite(phase, { ...site, setup: site.afterHold ?? [] }, c, record, resources);
    for (const cleanup of cleanups) await cleanup();
    expect(order).toEqual(["lock", "watch", "watch", "move", "unlock"]);
    expect(staged.at(-1)?.args).toEqual(owner);
    expect(record.setup).toEqual([
      expect.objectContaining({ name: "moved-root", status: 200 }),
      expect.objectContaining({ name: "release-owner", status: 200 }),
    ]);
  });
}

test("the restore carry's command reads the root of The Spec, and the crowded drive publishes its burst as one request", () => {
  const restore = SITES.find((candidate) => candidate.id === "decisions-restore-carry");
  const crowded = SITES.find((candidate) => candidate.id === "legion-crowded");
  if (restore === undefined || crowded === undefined) throw new Error("no carry or crowded site");
  const c = {
    session: "",
    login: "",
    project: "",
    otherProject: "",
    o: { project: "LWP", root: "LWP-1", publishSubject: "s", publishBodies: '["a","b"]' },
  };
  expect(restore.request(c)).toMatchObject({
    method: "COMMAND",
    args: ["--project", "LWP"],
    env: { DISPATCH_SPEC_ROOTS: "LWP-1" },
  });
  expect(crowded.request(c)).toMatchObject({ method: "PUBLISH", path: "s", body: ["a", "b"] });
});

test("a proven-sessions retry changes a fresh project's false setting, not the previous attempt's true setting", async () => {
  const projects = new Map<string, boolean>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const body = (await request.json()) as { key: string };
      projects.set(body.key, false);
      return Response.json(body, { status: 201 });
    },
  });
  try {
    const site = SITES.find((candidate) => candidate.id === "project-proven-sessions");
    if (site === undefined) throw new Error("no proven-sessions site");
    const targets: string[] = [];
    for (let attempt = 0; attempt < 2; attempt++) {
      const c = { session: "writer", login: "person", project: "SMK", otherProject: "SMKB", o: {} };
      await setupSite(
        { url: server.url.origin, person: {}, bearer: {} } as Parameters<typeof setupSite>[0],
        site,
        c,
        { setup: [] } as unknown as WaitRecord,
        {} as Parameters<typeof setupSite>[4]
      );
      const key = site.key(c).replace(/^project:/, "");
      expect(projects.get(key)).toBe(false);
      expect(site.request(c).path).toBe(`/api/v1/projects/${key}/proven-sessions`);
      projects.set(key, true);
      targets.push(key);
    }
    expect(targets[0]).not.toBe(targets[1]);
  } finally {
    server.stop(true);
  }
});

test("A0: quiet-owner sites' issues are made and settled before the phase loop, and their first drive takes them", async () => {
  const created: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const body = (await request.json()) as { title: string };
      created.push(body.title);
      const key = `LW-${created.length}`;
      return Response.json({ key, primary_artifact_id: `doc-${key}` }, { status: 201 });
    },
  });
  try {
    const watch = async () => [{ indexing: false, windowing: false, settling: false }];
    const phase = {
      url: server.url.origin,
      bearer: {},
      person: {},
      watch,
      plan: { poll_ms: 1 },
      context: { session: "writer", login: "person", project: "SMK", otherProject: "SMKB" },
    } as unknown as Parameters<typeof setupSite>[0];
    const file: Parameters<typeof prepareQuietOwners>[2] = {};
    // edit-owner waits for no quiet owner; source-reindex stages after its hold, so waits for one.
    phase.prepared = await prepareQuietOwners(phase, ["edit-owner", "source-reindex"], file);
    expect(created).toEqual(["Lock wait source-reindex"]);
    expect(file.prepared).toEqual([
      expect.objectContaining({
        id: "source-reindex",
        key: "LW-1",
        settled_ms: expect.any(Number),
      }),
    ]);
    const site = SITES.find((candidate) => candidate.id === "source-reindex");
    if (site === undefined) throw new Error("no source-reindex site");
    const c = {
      session: "writer",
      login: "person",
      project: "SMK",
      otherProject: "SMKB",
      o: {} as Record<string, string>,
    };
    const record = { setup: [] } as unknown as WaitRecord;
    await setupSite(
      phase,
      { ...site, setup: ["issue"] },
      c,
      record,
      {} as Parameters<typeof setupSite>[4]
    );
    expect(created).toHaveLength(1);
    expect(c.o).toMatchObject({ key: "LW-1", doc: "doc-LW-1" });
    // A drive again makes its own issue, as before.
    const again = { ...c, o: {} as Record<string, string> };
    await setupSite(
      phase,
      { ...site, setup: ["issue"] },
      again,
      record,
      {} as Parameters<typeof setupSite>[4]
    );
    expect(created).toHaveLength(2);
    expect(again.o.key).toBe("LW-2");
  } finally {
    server.stop(true);
  }
});

/**
 * A second boot's script for bootServer: it records its arguments, writes the server log a boot of
 * name writes under dir, the ST_BOOT_WORK withBootWork names (with the evidence threshold line
 * unless name ends in -untaken), says it listens and waits for its stop.
 */
function fakeBootScript(dir: string): string {
  const script = join(dir, "boot.sh");
  mkdirSync(join(dir, "logs"), { recursive: true });
  writeFileSync(
    script,
    [
      `printf '%s\\n' "$@" >"${dir}/$1.args"`,
      `printf '%s\\n' "\${ST_BOOT_BINARY:-}" >"${dir}/$1.binary"`,
      `log="${dir}/logs/$1.log"`,
      `[[ "$1" == *-untaken ]] || echo 'time=2026-12-14T05:00:00Z level=INFO msg="dispatch: transaction evidence threshold" threshold_ms=2500' >"$log"`,
      `echo 'time=2026-12-14T05:00:01Z level=INFO msg="dispatch: listening" addr=127.0.0.1:9' >>"$log"`,
      `echo "listening 127.0.0.1:9 $$"`,
      "exec sleep 30",
      "",
    ].join("\n")
  );
  return script;
}

/** withBootWork runs body with ST_BOOT_WORK naming dir, as the drive sets it for the phase. */
async function withBootWork<T>(dir: string, body: () => Promise<T>): Promise<T> {
  const kept = process.env.ST_BOOT_WORK;
  process.env.ST_BOOT_WORK = dir;
  try {
    return await body();
  } finally {
    if (kept === undefined) delete process.env.ST_BOOT_WORK;
    else process.env.ST_BOOT_WORK = kept;
  }
}

test("S1: a second boot under the test hooks holds the decisions step, takes a boot id of its own and is named in the record; a boot without the hooks keeps the step and takes none", async () => {
  const dir = join(work, `second-boots-${runs++}`);
  const script = fakeBootScript(dir);
  const booted = await withBootWork(dir, async () => {
    const held = bootServer(
      script,
      "boot-hooked",
      { DISPATCH_TEST_HOOKS: "1", PGAPPNAME: "a" },
      10
    );
    const again = bootServer(
      script,
      "boot-hooked-again",
      { DISPATCH_TEST_HOOKS: "1", PGAPPNAME: "c" },
      10
    );
    const kept = bootServer(script, "boot-plain", { PGAPPNAME: "b" }, 10);
    try {
      expect((await held.answer).status).toBe(200);
      expect((await again.answer).status).toBe(200);
      expect((await kept.answer).status).toBe(200);
    } finally {
      await held.stop();
      await again.stop();
      await kept.stop();
    }
    return { held, again, kept };
  });
  const hooked = readFileSync(join(dir, "boot-hooked.args"), "utf8").split("\n");
  expect(hooked).toContain("DISPATCH_TEST_HOLD_DECISIONS_STEP=1");
  // The boot id is the one the record keeps, in the form the server takes, and no other boot's.
  expect(booted.held.bootId).toMatch(/^[a-z0-9-]{1,12}$/);
  expect(hooked).toContain(`DISPATCH_TEST_BOOT_ID=${booted.held.bootId}`);
  expect(booted.again.bootId).toMatch(/^[a-z0-9-]{1,12}$/);
  expect(booted.again.bootId).not.toBe(booted.held.bootId);
  expect(booted.kept.bootId).toBeUndefined();
  const plain = readFileSync(join(dir, "boot-plain.args"), "utf8");
  expect(plain).not.toContain("DISPATCH_TEST_HOLD_DECISIONS_STEP");
  expect(plain).not.toContain("DISPATCH_TEST_BOOT_ID");
  expect(DECISIONS_STEP_HELD).toContain("boot-hooked");
  expect(DECISIONS_STEP_HELD).not.toContain("boot-plain");
  // backfill-asks' drive is the decisions step itself: its boot runs without the hooks.
  const backfill = SITES.find((candidate) => candidate.id === "backfill-asks");
  if (backfill === undefined) throw new Error("no backfill-asks site");
  const request = backfill.request({
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: {},
  });
  expect(request.method).toBe("BOOT");
  expect(request.env?.DISPATCH_TEST_HOOKS).toBeUndefined();
});

test("R6: a second boot that listens without taking the evidence setting is refused before its site's work; a boot of another build, which logs no such line, is not", async () => {
  const dir = join(work, `evidence-boots-${runs++}`);
  const script = fakeBootScript(dir);
  await withBootWork(dir, async () => {
    const taken = bootServer(script, "boot-taken", {}, 10);
    const untaken = bootServer(script, "boot-untaken", {}, 10);
    const other = bootServer(script, "main-untaken", {}, 10, { binary: "/x/dispatch-main" });
    try {
      expect((await taken.answer).status).toBe(200);
      const refused = await untaken.answer;
      expect(refused.status).toBe(0);
      expect(refused.error).toContain("without taking DISPATCH_TRANSACTION_EVIDENCE_AFTER=2500ms");
      expect((await other.answer).status).toBe(200);
    } finally {
      await taken.stop();
      await untaken.stop();
      await other.stop();
    }
  });
  // The other build's boot runs its own binary in place of the drive's.
  expect(readFileSync(join(dir, "main-untaken.binary"), "utf8")).toBe("/x/dispatch-main\n");
  expect(readFileSync(join(dir, "boot-taken.binary"), "utf8")).toBe(
    `${process.env.ST_BOOT_BINARY ?? ""}\n`
  );
  expect(
    Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "transaction-evidence",
      "--log",
      join(dir, "logs", "boot-taken.log"),
    ]).exitCode
  ).toBe(0);
  expect(
    Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "transaction-evidence",
      "--log",
      join(dir, "logs", "boot-untaken.log"),
    ]).exitCode
  ).toBe(2);
});

test("S2: the parent-status-fix drive still empties the fix's record and proves the pair it staged", () => {
  const site = SITES.find((candidate) => candidate.id === "parent-status-fix");
  if (site === undefined) throw new Error("no parent-status-fix site");
  expect(site.setup.slice(0, 3)).toEqual(["parent-fix-unrecorded", "issue", "not-started-parent"]);
  const c = { session: "s", login: "l", project: "P", otherProject: "Q", o: { key: "P-7" } };
  expect(site.request(c)).toMatchObject({
    method: "BOOT",
    env: { DISPATCH_PARENT_STATUS_RULE: "on" },
  });
  const proof = site.proof(c, null);
  expect("sql" in proof && proof.sql).toContain(
    "status = 'in_progress' and exists (select 1 from parent_status_fix)"
  );
  expect("params" in proof && proof.params).toEqual(["P-7"]);
  expect(site.readWitness).toBe("issues");
});

test("S3: the abandoned mention stops the intake and the auxiliary server before it writes the comment", async () => {
  const order: string[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      order.push(`${request.method} ${new URL(request.url).pathname}`);
      return new Response("no", { status: 500 });
    },
  });
  try {
    const phase = {
      url: server.url.origin,
      bearer: {},
      person: {},
      natsUrl: "nats://127.0.0.1:4222",
      listenerUrl: "http://127.0.0.1:2",
      listenerIdentity: "/identity",
      aux: { booted: { stop: async () => void order.push("aux stopped") } },
      intake: {
        booted: { stop: async () => void order.push("intake stopped") },
        stopGitHub: () => void order.push("intake's GitHub stopped"),
        restoreSettings: async () => void order.push("intake's settings back"),
      },
    } as unknown as Parameters<typeof setupSite>[0];
    const site = SITES.find((candidate) => candidate.id === "outbox-settle-abandoned");
    if (site === undefined) throw new Error("no outbox-settle-abandoned site");
    const c = { session: "s", login: "l", project: "P", otherProject: "Q", o: { key: "P-1" } };
    await expect(
      setupSite(
        phase,
        { ...site, setup: ["abandoned-mention"] },
        c,
        { setup: [] } as unknown as WaitRecord,
        {} as Parameters<typeof setupSite>[4]
      )
    ).rejects.toThrow();
    expect(order).toEqual([
      "aux stopped",
      "intake stopped",
      "intake's GitHub stopped",
      "intake's settings back",
      "POST /api/v1/issues/P-1/comments",
    ]);
    expect(phase.intake).toBeNull();
  } finally {
    server.stop(true);
  }
});

test("S4: scope-reindex's comment has its forms drained before the hold, and its scope row is staged at the queue's head", async () => {
  const site = SITES.find((candidate) => candidate.id === "scope-reindex");
  if (site === undefined) throw new Error("no scope-reindex site");
  expect(site.setup.at(-1)).toBe("forms-settled");
  const statements: string[] = [];
  const stage = async (strings: TemplateStringsArray) => {
    statements.push(strings.join("$"));
    return strings.join("").includes("insert into refs_grammar_owed") ? [{ ahead: true }] : [];
  };
  let reads = 0;
  const watch = async () => [{ owed: reads++ === 0 }];
  const phase = {
    stage,
    watch,
    plan: { complete_limit_s: 5, poll_ms: 1 },
  } as unknown as Parameters<typeof setupSite>[0];
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: { comment: "c1", doc: "d1" },
  };
  const record = { setup: [] } as unknown as WaitRecord;
  await setupSite(
    phase,
    { ...site, setup: ["forms-settled", "owed-scope"] },
    c,
    record,
    {} as Parameters<typeof setupSite>[4]
  );
  expect(reads).toBe(2);
  expect(record.setup.map((step) => step.name)).toEqual(["forms-settled", "owed-scope"]);
  const insert = statements.find((text) => text.includes("insert into refs_grammar_owed")) ?? "";
  expect(insert).toContain("least(clock_timestamp(),");
  expect(insert).toContain(
    "(select min(enqueued_at) from refs_grammar_owed) - interval '1 microsecond'"
  );
  // A stamp that is not at the head, and a forms drain that never takes the comment, both refuse.
  const behind = {
    ...phase,
    stage: async (strings: TemplateStringsArray) =>
      strings.join("").includes("insert into refs_grammar_owed") ? [{ ahead: false }] : [],
  } as unknown as Parameters<typeof setupSite>[0];
  await expect(
    setupSite(
      behind,
      { ...site, setup: ["owed-scope"] },
      c,
      record,
      {} as Parameters<typeof setupSite>[4]
    )
  ).rejects.toThrow("not at the head of refs_grammar_owed");
  const stuck = {
    ...phase,
    watch: async () => [{ owed: true }],
    plan: { complete_limit_s: 0, poll_ms: 1 },
  } as unknown as Parameters<typeof setupSite>[0];
  await expect(
    setupSite(
      stuck,
      { ...site, setup: ["forms-settled"] },
      c,
      record,
      {} as Parameters<typeof setupSite>[4]
    )
  ).rejects.toThrow("the forms drain did not take the comment");
});

test("S5: window-item waits a census reach, not a boot's, for the running tick to window its comment", async () => {
  const site = SITES.find((candidate) => candidate.id === "window-item");
  if (site === undefined) throw new Error("no window-item site");
  let reads = 0;
  const phase = {
    watch: async () => [{ ready: reads++ > 0 }],
    plan: { boot_reach_limit_s: 0, census_reach_limit_s: 5, poll_ms: 1 },
  } as unknown as Parameters<typeof setupSite>[0];
  const c = { session: "s", login: "l", project: "P", otherProject: "Q", o: { comment: "c1" } };
  const record = { setup: [] } as unknown as WaitRecord;
  await setupSite(
    phase,
    { ...site, setup: ["windowed-comment"] },
    c,
    record,
    {} as Parameters<typeof setupSite>[4]
  );
  expect(reads).toBe(2);
  expect(record.setup.map((step) => step.name)).toEqual(["windowed-comment"]);
});

test("a baseline accepts only explicit base-absent records", () => {
  const site = SITES.find((candidate) => candidate.baseAbsent !== undefined);
  const other = SITES.find((candidate) => candidate.baseAbsent === undefined);
  if (site === undefined || other === undefined) throw new Error("no base-absent split");
  const plan = {
    sites: [
      { id: site.id, lock: site.lock, base_absent: site.baseAbsent },
      { id: other.id, lock: other.lock },
    ],
  };
  const file = {
    arm: "base" as const,
    waits: [],
    not_applicable: [{ id: site.id, reason: site.baseAbsent ?? "" }],
  };
  expect(notApplicableAtBase("baseline", site.id, plan, file)).toBe(true);
  expect(notApplicableAtBase("baseline", other.id, plan, file)).toBe(false);
  expect(notApplicableAtBase("baseline", site.id, plan, { ...file, not_applicable: [] })).toBe(
    false
  );
});

test("a browser deletion of its own settled paragraph is one delete range and no struct", () => {
  expect([...browserDeleteUpdate(5, 3)]).toEqual([0, 1, 5, 1, 0, 5]);
  expect([...browserDeleteUpdate(300, 200)]).toEqual([0, 1, 172, 2, 1, 0, 202, 1]);
});

for (const editedAt of [null, "2026-12-13T00:00:00Z"] as const) {
  test(`the approval answer preserves the ask's edited_at ${editedAt}`, async () => {
    const server = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        return request.method === "POST"
          ? Response.json({ ask: { id: "ask" } }, { status: 201 })
          : Response.json({ edited_at: editedAt });
      },
    });
    try {
      const site = SITES.find((candidate) => candidate.id === "spec-terms-approval-answer");
      if (site === undefined) throw new Error("no approval answer site");
      const c = {
        session: "writer",
        login: "person",
        project: "SMK",
        otherProject: "SMKB",
        o: { root: "SMK-1", doc: "doc" },
      };
      await setupSite(
        {
          url: server.url.origin,
          bearer: {},
          person: {},
          aux: { url: server.url.origin, nats: false, specRoots: "SMK-1" },
        } as Parameters<typeof setupSite>[0],
        { ...site, setup: ["approval-request"] },
        c,
        { setup: [] } as unknown as WaitRecord,
        {} as Parameters<typeof setupSite>[4]
      );
      expect(site.request(c).body).toEqual({
        selected: ["Approve"],
        expected_edited_at: editedAt,
      });
    } finally {
      server.stop(true);
    }
  });
}

test("the rebuild setup observes its writer's room leave residency before corrupting stored history", async () => {
  let roomReads = 0;
  let staged = false;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      if (new URL(request.url).pathname === "/api/v1/artifacts/_test/rooms") {
        roomReads++;
        return Response.json({ rooms: roomReads === 1 ? ["doc"] : [] });
      }
      return Response.json({ key: "SMK-1", primary_artifact_id: "doc" }, { status: 201 });
    },
  });
  try {
    const site = SITES.find((candidate) => candidate.id === "rebuild");
    if (site === undefined) throw new Error("no rebuild site");
    const phase = {
      url: server.url.origin,
      person: {},
      bearer: {},
      aux: { url: server.url.origin, nats: false, specRoots: "" },
      plan: { complete_limit_s: 1, poll_ms: 1 },
      stage: async () => {
        expect(roomReads).toBeGreaterThanOrEqual(2);
        staged = true;
        return [{ version: "2" }];
      },
    } as unknown as Parameters<typeof setupSite>[0];
    await setupSite(
      phase,
      site,
      { session: "writer", login: "person", project: "SMK", otherProject: "SMKB", o: {} },
      { setup: [] } as unknown as WaitRecord,
      {} as Parameters<typeof setupSite>[4]
    );
    expect(staged).toBe(true);
    expect(site.on).toBe("aux");
  } finally {
    server.stop(true);
  }
});

test("read witness: AccessShareLock must belong to the waiting backend and show its own SELECT", () => {
  const waiter = { pid: 10, backend_start_us: 5, vxid: "3/4", last_us: T0 };
  const selected = {
    t_us: T0 + 1000,
    pid: 10,
    backend_start_us: 5,
    vxid: "3/5",
    mode: "AccessShareLock",
    xact_start_us: T0 + 1,
    query_start_us: T0 + 1,
    query: "select id from issues where id = $1",
  };
  expect(pickProtectedRead([selected], [waiter], "issues")).toBe(selected);
  for (const row of [
    { ...selected, pid: 20 },
    { ...selected, backend_start_us: 6 },
    { ...selected, vxid: "4/5" },
    { ...selected, mode: "RowExclusiveLock" },
    { ...selected, query: "select id from doc_updates" },
    { ...selected, query_start_us: T0 - 1 },
  ])
    expect(pickProtectedRead([row], [waiter], "issues")).toBeUndefined();
});

/** missingReadWitness is the waits with site id's protected read witness taken away, and that record. */
function missingReadWitness(id: string) {
  let missing: WaitRecord | undefined;
  const waits = withRecord(id, (record) => {
    record.read_witness = null;
    missing = record as unknown as WaitRecord;
  });
  if (missing === undefined) throw new Error("no missing read witness fixture");
  return { waits, missing };
}

test("read witness: a missing witness fails and selects a retry; the holder's queued table lock fails: a missing witness", () => {
  const { waits, missing } = missingReadWitness("existing-external-issue");
  expect(readWitnessMissing(missing, "issues")).toBe(true);
  const failed = analyze(writeRun({ waits }), "head");
  expect(failed.failures.join("\n")).toContain(
    "no read of pg_locks saw a waiting backend's protected SELECT"
  );
});

test("read witness: a missing witness fails and selects a retry; the holder's queued table lock fails: its retry", () => {
  const id = "existing-external-issue";
  const { missing } = missingReadWitness(id);
  const n = sites().findIndex((candidate) => candidate.id === id);
  const final = wait(site(id), [headTry(n) as Tx]);
  expect(readWitnessMissing(final as unknown as WaitRecord, "issues")).toBe(false);
  const retried = headWaits();
  retried[n] = { ...final, paused_attempts: [missing] };
  expect(analyze(writeRun({ waits: retried }), "head").failures).toEqual([]);
});

test("read witness: a missing witness fails and selects a retry; the holder's queued table lock fails: the holder's queued table lock", () => {
  const trapped = withRecord("existing-external-issue", (record) => {
    if (!record.read_witness) throw new Error("no protected read fixture");
    record.read_witness.table_waits = [
      {
        t_us: T0,
        pid: 2,
        backend_start_us: T0,
        application_name: "short-transactions-holder",
        query: "lock table issues in access exclusive mode",
        mode: "AccessExclusiveLock",
        holder: true,
      },
    ];
  });
  expect(analyze(writeRun({ waits: trapped }), "head").failures.join("\n")).toContain(
    "the drive's holder queued a AccessExclusiveLock request on issues"
  );
});

test("read witness: an unobserved read supplies no backend or transaction witness", async () => {
  const sql = (async () => [{ t_us: T0, readers: [], waits: [] }]) as unknown as Parameters<
    typeof watchProtectedRead
  >[0];
  const witness = await watchProtectedRead(sql, "issues", 2, [], 100, 10);
  expect(witness).toMatchObject({
    pid: null,
    backend_start_us: null,
    vxid: null,
    seen_us: null,
    activity: [],
  });
});

test("read witness: the statement log ties a waiter's SELECT after the release to its own session", () => {
  const released = Date.parse("2026-12-13T03:45:50.000Z") * 1000;
  const started = released - 600 * S + 250_000;
  const waiter = { pid: 4287, backend_start_us: started, vxid: "123/53", last_us: released - 1000 };
  const session = `${Math.floor(started / S).toString(16)}.${(4287).toString(16)}`;
  const line = (time: string, fields: string, text: string) =>
    `2026-12-13 03:45:${time} UTC [4287] dispatch@st_head short-transactions-intake xid=0 ${fields} LOG:  ${text}`;
  const read = "execute <unnamed>: select key, title from issues where key = $1";
  const log = [
    line("49.950", `vxid=123/53 session=${session}`, read),
    line("50.010", `vxid=123/62 session=${session}`, read),
    line("50.011", `vxid=123/62 session=${session}`, "statement: select 1 from doc_updates"),
  ].join("\n");
  const found = statementLogWitness(log, [waiter], "issues", released);
  expect(found.prefixed_lines).toBe(3);
  expect(found.witness).toMatchObject({ pid: 4287, vxid: "123/62", at_ms: released / 1000 + 10 });
  const witness = found.witness;
  if (witness === null) throw new Error("no logged read");
  // The invocation's end bounds the read: a line after it is another invocation's.
  expect(loggedReadTies(witness, waiter, released, released + 20_000)).toBe(true);
  expect(loggedReadTies(witness, waiter, released, released + 5_000)).toBe(false);
  for (const fields of [
    `vxid=123/62 session=${(Math.floor(started / S) + 1).toString(16)}.10bf`,
    `vxid=124/62 session=${session}`,
    `vxid=123/50 session=${session}`,
    "vxid=123/62",
  ]) {
    const untied = statementLogWitness(line("50.010", fields, read), [waiter], "issues", released);
    expect(untied.witness).toBeNull();
  }
});

test("read witness: a read pg_locks missed counts by its statement log line; an untied one fails", () => {
  const logged = (change: (witness: { session_start_s: number }) => void) =>
    withRecord("existing-external-issue", (record, waiter) => {
      const released = record.marks.find((mark) => mark.what === "released")?.t_us ?? 0;
      const witness = {
        pid: waiter.pid,
        session_start_s: Math.floor(BACKEND_START / S),
        vxid: `${waiter.vxid}1`,
        at_ms: Math.floor((Math.max(released, waiter.to) + 10_000) / 1000),
        statement: "select * from issues where key = $1",
      };
      change(witness);
      record.read_witness = {
        table: "issues",
        pid: null,
        backend_start_us: null,
        vxid: null,
        seen_us: null,
        statement_log: { prefixed_lines: 1, witness },
      };
    });
  expect(analyze(writeRun({ waits: logged(() => undefined) }), "head").failures).toEqual([]);
  const untied = logged((witness) => {
    witness.session_start_s += 1;
  });
  expect(analyze(writeRun({ waits: untied }), "head").failures.join("\n")).toContain(
    "no read of pg_locks saw a waiting backend's protected SELECT"
  );
});

test("rollback table: lines, rows and rows committed later by phase and path; one line fewer counts one fewer", () => {
  const message = "a statement passed its server bound and rolled back";
  const at = (s: number) => new Date((T0 + s * S) / 1000).toISOString();
  const text = (s: number, path: string, kind = '""', id = '""') =>
    `time=${at(s)} level=WARN msg="dispatch embedqueue: ${message}" path=${path} kind=${kind} id=${id}`;
  const log = [
    text(1, "claim"),
    text(2, "commit", "issue", "ISS-1"),
    text(3, "commit", "issue", "ISS-1"),
    text(4, "commit", "document", "DOC-1"),
    `time=${at(5)} level=INFO msg="dispatch embedqueue: ${message}" path=commit kind=issue id=ISS-2`,
    `time=${at(6)} level=WARN msg="a statement passed its server bound" path=commit kind=issue id=ISS-3`,
    text(12, "window-final", "document_block", "doc-a"),
    text(13, "retry", "comment", '"comment/c 1"'),
    JSON.stringify({
      time: at(14),
      level: "WARN",
      msg: `dispatch embedqueue: ${message}`,
      path: "retry",
      kind: "comment",
      id: "comment/c-2",
    }),
  ];
  const lines = rollbackLines(log.join("\n"), "logs/measured.log");
  expect(lines.map((line) => line.path)).toEqual([
    "claim",
    "commit",
    "commit",
    "commit",
    "window-final",
    "retry",
    "retry",
  ]);
  expect(lines[5]?.id).toBe("comment/c 1");
  const rows = {
    read_us: T0 + 30 * S,
    embeddings: [
      { kind: "issue", id: "ISS-1", matched: true, embedded_at_us: T0 + 5 * S },
      { kind: "document", id: "DOC-1", matched: false, embedded_at_us: T0 + 6 * S },
      { kind: "comment", id: "comment/c 1", matched: true, embedded_at_us: T0 + 12 * S },
      { kind: "comment", id: "comment/c-2", matched: true, embedded_at_us: T0 + 15 * S },
    ],
    window_states: [{ kind: "document_block", owner_key: "doc-a", written_at_us: T0 + 16 * S }],
  };
  const phases = [
    { name: "cold", from_us: T0, to_us: T0 + 10 * S },
    { name: "measured", from_us: T0 + 10 * S, to_us: T0 + 20 * S },
  ];
  const table = rollbackTable(lines, rows, phases);
  const count = (phase: string, path: string) => table[phase]?.find((entry) => entry.path === path);
  expect(table.cold?.map((entry) => entry.path)).toEqual([
    "claim",
    "renewal",
    "commit",
    "owed",
    "retry",
    "coverage",
    "window-prewrite",
    "window-final",
  ]);
  expect(count("cold", "claim")).toEqual({
    path: "claim",
    lines: 1,
    held: 0,
    rows: null,
    committed: null,
  });
  expect(count("cold", "commit")).toEqual({
    path: "commit",
    lines: 3,
    held: 0,
    rows: 2,
    committed: 1,
  });
  expect(count("measured", "commit")).toEqual({
    path: "commit",
    lines: 0,
    held: 0,
    rows: 0,
    committed: 0,
  });
  expect(count("measured", "window-final")).toEqual({
    path: "window-final",
    lines: 1,
    held: 0,
    rows: 1,
    committed: 1,
  });
  expect(count("measured", "retry")).toEqual({
    path: "retry",
    lines: 2,
    held: 0,
    rows: 2,
    committed: 1,
  });
  const unread = rollbackTable(lines, null, phases).cold?.find((entry) => entry.path === "commit");
  expect(unread?.committed).toBeNull();
  // The red control: the table counts each line, so one line fewer is one fewer in its path.
  const fewer = rollbackLines(log.filter((_, n) => n !== 1).join("\n"), "logs/measured.log");
  const dropped = rollbackTable(fewer, rows, phases).cold?.find((entry) => entry.path === "commit");
  expect(dropped?.lines).toBe(2);
});

test("rollback table: the commit's held-row lines count in their own column, never as rollbacks, and the due-time read's bound line is neither", () => {
  const at = (s: number) => new Date((T0 + s * S) / 1000).toISOString();
  const log = [
    `time=${at(1)} level=WARN msg="dispatch embedqueue: a statement passed its server bound and rolled back" path=commit kind=issue id=ISS-1`,
    `time=${at(2)} level=WARN msg="dispatch embedqueue: a commit found its row held and left it under its claim" path=commit kind=issue id=ISS-2`,
    `time=${at(3)} level=WARN msg="dispatch embedqueue: a commit found its row held and left it under its claim" path=commit kind=issue id=ISS-3`,
    `time=${at(4)} level=WARN msg="dispatch embedqueue: the read of when the next pending embedding is due passed its bound; the scan loop scans again after retryInterval" bound=2s error="context deadline exceeded"`,
  ].join("\n");
  const phases = [{ name: "measured", from_us: T0, to_us: T0 + 10 * S }];
  const table = rollbackTable(rollbackLines(log, "logs/measured.log"), null, phases).measured;
  expect(table?.find((entry) => entry.path === "commit")).toEqual({
    path: "commit",
    lines: 1,
    held: 2,
    rows: 1,
    committed: null,
  });
  expect(
    table?.filter((entry) => entry.lines > 0 || entry.held > 0).map((entry) => entry.path)
  ).toEqual(["commit"]);
  // The control: another message for a held row is neither counted nor taken for a rollback.
  const other = rollbackTable(
    rollbackLines(
      log.replaceAll("a commit found its row held", "a commit saw its row held"),
      "logs/measured.log"
    ),
    null,
    phases
  ).measured?.find((entry) => entry.path === "commit");
  expect(other).toEqual({ path: "commit", lines: 1, held: 0, rows: 1, committed: null });
});

test("rollback rows: each key list is bound as text cast to json and read by key; one line fewer reads one key fewer", async () => {
  const at = (s: number) => new Date(1_800_000_000_000 + s * 1000).toISOString();
  const queue = "dispatch embedqueue: a statement passed its server bound and rolled back";
  const windows = "dispatch: block index: a statement passed its server bound and rolled back";
  const log = [
    `time=${at(1)} level=WARN msg="${queue}" path=commit kind=document_block id=doc-a#b1`,
    `time=${at(1)} level=WARN msg="${queue}" path=commit kind=document_block id=doc-b#b1`,
    `time=${at(1)} level=WARN msg="${windows}" path=window-prewrite kind=document_block id=doc-c#w1`,
    `time=${at(1)} level=WARN msg="${windows}" path=window-final kind=document_block id=doc-d`,
    `time=${at(1)} level=WARN msg="${queue}" path=claim kind="" id=""`,
  ];
  const line = (s: number) => 1_800_000_000_000_000 + s * 1_000_000;
  const table: Record<string, Record<string, unknown>> = {
    "document_block doc-a#b1": { matched: true, embedded_at_us: line(60) },
    "document_block doc-b#b1": { matched: false, embedded_at_us: null },
    "document_block doc-c#w1": { matched: true, embedded_at_us: line(-60) },
    "document_block doc-d": { written_at_us: line(60) },
  };
  const bound: unknown[][] = [];
  const sql = async (strings: TemplateStringsArray, ...args: unknown[]) => {
    expect(strings[0]).toEndWith("json_to_recordset(");
    expect(strings[1]).toStartWith("::text::json)");
    const keys = JSON.parse(String(args[0])) as Record<string, string>[];
    bound.push(keys);
    return keys.flatMap((key) => {
      const id = key.id ?? key.owner_key ?? "";
      const row = table[`${key.kind} ${id}`];
      if (row === undefined) return [];
      if (key.id === undefined) return [{ ...row, kind: key.kind, owner_key: id }];
      return [{ ...row, ...key }];
    });
  };
  const read = (text: string[]) =>
    readRollbackRows(
      sql as unknown as Parameters<typeof readRollbackRows>[0],
      rollbackLines(text.join("\n"), "logs/measured.log")
    );
  const whole = await read(log);
  expect(bound).toEqual([
    [
      { kind: "document_block", id: "doc-a#b1" },
      { kind: "document_block", id: "doc-b#b1" },
      { kind: "document_block", id: "doc-c#w1" },
    ],
    [{ kind: "document_block", owner_key: "doc-d" }],
  ]);
  expect(whole).toMatchObject({ embeddingKeys: 3, ownerKeys: 1 });
  const phases = [{ name: "measured", from_us: line(0), to_us: line(120) }];
  const counts = rollbackTable(
    rollbackLines(log.join("\n"), "logs/measured.log"),
    whole.rows,
    phases
  ).measured;
  expect(counts?.filter((entry) => entry.lines > 0)).toEqual([
    { path: "claim", lines: 1, held: 0, rows: null, committed: null },
    { path: "commit", lines: 2, held: 0, rows: 2, committed: 1 },
    { path: "window-prewrite", lines: 1, held: 0, rows: 1, committed: 0 },
    { path: "window-final", lines: 1, held: 0, rows: 1, committed: 1 },
  ]);
  bound.length = 0;
  const fewer = await read(log.filter((_, n) => n !== 2));
  expect(fewer.embeddingKeys).toBe(2);
  expect(bound[0]).toHaveLength(2);
});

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

/** cursorRun is the head's analysis of a run whose suggestion-cursor drive is record. */
function cursorRun(record: Record<string, unknown>) {
  const n = sites().findIndex((planned) => planned.id === "suggestion-cursor");
  return analyze(
    writeRun({ waits: headWaits().map((other, index) => (index === n ? record : other)) }),
    "head"
  );
}

test("the head's cursor passes the no-wait drive only with its three invocations whole: three whole invocations", () => {
  const whole = cursorRun(noWaitWait());
  expect(whole.failures).toEqual([]);
  expect(
    whole.lock_waits.find((wait) => wait.id === "suggestion-cursor")?.contention?.verdict
  ).toBe("no-wait");
});

test.each([
  [
    "no held pass",
    (noWait: NoWaitFixture) => {
      noWait.held_pass.held_calls_at_release = 3;
    },
    "no pass found the cursor row held while the holder held it",
  ],
  [
    "a write under the hold",
    (noWait: NoWaitFixture) => {
      noWait.row_writes.unshift({
        ...noWait.row_writes[1],
        at_us: LOAD_END + 5 * S,
        vxid: "6/0",
      });
    },
    "a pass wrote while the holder held the cursor row: suggestion_outcome_cursor UPDATE in 6/0",
  ],
  [
    "no later pass",
    (noWait: NoWaitFixture) => {
      noWait.later_pass = null;
    },
    "no pass after the release judged the suggestion",
  ],
  [
    "a later pass that left the cursor",
    (noWait: NoWaitFixture) => {
      if (noWait.later_pass !== null) noWait.later_pass.cursor_vxid = null;
    },
    "did not advance the cursor in the same transaction",
  ],
  [
    "no further pass",
    (noWait: NoWaitFixture) => {
      noWait.further_pass = null;
    },
    "no further pass ran after the later pass",
  ],
  [
    "a write after the later pass",
    (noWait: NoWaitFixture) => {
      noWait.row_writes.push({ ...noWait.row_writes[0], at_us: LOAD_END + 20 * S, vxid: "6/2" });
    },
    "the suggestion was written again after the later pass: UPDATE in 6/2",
  ],
  [
    "an overridden suggestion",
    (noWait: NoWaitFixture) => {
      if (noWait.further_pass !== null)
        noWait.further_pass.outcome_at = "2026-12-10T10:01:12.000000+00:00";
    },
    "after the further pass the suggestion stood overridden at 2026-12-10T10:01:12",
  ],
] as const)(
  "the head's cursor passes the no-wait drive only with its three invocations whole: %s",
  (_, change, problem) => {
    const broken = cursorRun(noWaitWait(change));
    expect(broken.exit).toBe(1);
    expect(broken.failures.join("\n")).toContain(problem);
  }
);

test("the head's cursor passes the no-wait drive only with its three invocations whole: a pass that waited", () => {
  const n = sites().findIndex((planned) => planned.id === "suggestion-cursor");
  // A pass that asked for the held row and waited is the base's form, which fails the head.
  const waited = cursorRun(wait(site("suggestion-cursor"), [headTry(n) as Tx]));
  expect(waited.exit).toBe(1);
  expect(waited.failures.join("\n")).toContain("a pass asked for the held cursor row and waited");
});

/**
 * boundedBaseline is a base run in which edit-owner carries a base bound of 1 s, its waiter's
 * transaction open for waiterS seconds, R3 recording it at r3AgeMs where given and not at all where
 * null, and its contention drive in pairing; every other site as the default base run has it.
 */
function boundedBaseline(waiterS: number, r3AgeMs: number | null, pairing: "separate" | "shared") {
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
  const n =
    R1_STATEMENTS.length +
    bounded.lock_waits.sites.findIndex((planned) => planned.id === "edit-owner");
  const transactions = baselineTransactions().map((tx, index) =>
    index === n ? { ...tx, to: tx.from + waiterS * S } : tx
  );
  const waiters = transactions.slice(R1_STATEMENTS.length);
  return analyze(
    writeRun({
      arm: "base",
      inputs: bounded,
      transactions,
      r3: {
        Transactions: transactions.flatMap((tx, index) =>
          index !== n ? [r3Of(tx, 7000)] : r3AgeMs === null ? [] : [r3Of(tx, r3AgeMs)]
        ),
      },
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
}

test("a wait the base bounds needs the same virtualtransaction at the base in place of a transaction past 5 s", () => {
  // The base drive, its holder past 5 s, shows the bounded wait's transaction under 5 s.
  const line = "moved wait edit-owner, which the base bounds at 1000 ms (a lock_timeout of 1 s)";
  expect(boundedBaseline(2, null, "shared").failures.join("\n")).not.toContain("edit-owner");
  const separate = boundedBaseline(2, null, "separate");
  expect(separate.exit).toBe(1);
  expect(separate.failures).toContainEqual(
    expect.stringContaining(
      `${line}: its contention drive shows no waiting request in the same virtualtransaction as the same call's protected writes`
    )
  );
});

const BOUNDED_ORDINARY = (sampled: number, confirmed: number) =>
  `moved wait edit-owner: no transaction that waited on the holder was both seen open past 5 s in the samples and confirmed long by R3 (${sampled} seen past 5 s, ${confirmed} confirmed by R3), and none was cut at the role's 5 s`;

test.each([
  // Seen past 5 s and confirmed: the ordinary control holds, whatever the contention drive shows.
  [
    "seen past 5 s and confirmed by R3, with a separate contention drive",
    6.5,
    7000,
    "separate",
    null,
  ],
  // Seen past 5 s, R3 recording nothing: a shared contention drive does not stand in.
  ["seen past 5 s with nothing in R3, with a shared contention drive", 6.5, null, "shared", [1, 0]],
  // Under 5 s in the samples, R3 recording it past 5 s: no exception either.
  ["under 5 s in the samples and past 5 s in R3, with a shared drive", 2, 6000, "shared", [0, 1]],
] as const)(
  "R11g-1: a bounded wait whose base drive shows its transaction past 5 s, in the samples or in R3, takes the ordinary control, a transaction seen past 5 s and confirmed long by R3: %s",
  (_, waiterS, r3AgeMs, pairing, counts) => {
    const failures = boundedBaseline(waiterS, r3AgeMs, pairing).failures;
    if (counts === null) expect(failures.join("\n")).not.toContain("edit-owner");
    else expect(failures).toContainEqual(BOUNDED_ORDINARY(counts[0], counts[1]));
  }
);

test.each([
  [
    "a late release",
    (drive: ChangedWait) => {
      const released = drive.marks.find((mark) => mark.what === "released");
      if (released !== undefined) released.mono_ms = 2000 + 6000;
    },
    "its contention drive: the holder did not let go within 5000 ms of the waiting request, the site's own deadline (6000 ms)",
  ],
  [
    "a refused removal",
    (drive: ChangedWait) => {
      drive.answer.status = 500;
    },
    "its contention drive: its request answered 500, not 2xx",
  ],
] as const)(
  "document removal's contention drive lets go inside the bound and its removal succeeds, or the run does not pass: %s",
  (_, change, problem) => {
    const removal = site("document-removal");
    expect(removal.contention).toEqual({
      release_after_ms: 1000,
      deadline_ms: 5000,
      reason: expect.stringContaining("5 s room-wait bound"),
    });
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
);

test("document removal's contention drive lets go inside the bound and its removal succeeds, or the run does not pass: no contention drive", () => {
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

test("an R3 coverage record of the cold phase fails nothing at the head, stays in the cold inventory, and at the base is listed apart while the gap beside it fails", () => {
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
  expect(head.base_r3_coverage).toBeNull();
  // The base lists the coverage record apart and fails nothing on it; the gap still fails it.
  const base = analyze(writeRun(coverage), "baseline");
  expect(base.failures.join("\n")).not.toContain("coverage records");
  expect(base.failures).toContain(
    "in the cold phase, R3's coverage does not hold its span: p1 a to b: incomplete observation"
  );
  expect(base.base_r3_coverage).toEqual({
    cold: [{ reason: "unresolved", tx: "601@1#7/1", code_path: null }],
    measured: [],
  });
});

test("an R3 incomplete-observation gap names its candidates where the acknowledgement does, and an older gap reads as before", () => {
  const names =
    "pid=23994 backend_start=2026-12-12T22:27:33.195272Z looks=144/3123,- earliest_start=2026-12-12T22:35:59.6165Z reason=unsettled";
  const named = {
    Process: "p1",
    From: "a",
    To: "b",
    Reason: "incomplete observation",
    Candidates: names,
  };
  const older = { Process: "p1", From: "c", To: "d", Reason: "incomplete observation" };
  const result = analyze(writeRun({ r3: { Gaps: [named, older] } }), "head");
  expect(result.failures).toContain(
    `R3's coverage does not hold its span: p1 a to b: incomplete observation (${names}); p1 c to d: incomplete observation`
  );
});

/** An R3 coverage record of each phase, each naming its transaction and the stack that opened it. */
const COLD_COVERAGE = {
  Kind: "coverage",
  Reason: "unresolved",
  Tx: "9704@1797067981775317#94/22",
  Path: "dispatch/graphcensus.readObjectNodes projects_backfill.go:452 < dispatch/graphcensus.writableRowLeft",
};
const MEASURED_COVERAGE = {
  Kind: "coverage",
  Reason: "unresolved",
  Tx: "10739@1797068066030110#117/2352",
  Path: "dispatch/api.(*server).begin server.go:2736 < dispatch/api.(*server).applyEdits",
};

test("a base run's R3 coverage records of both phases are listed apart and fail nothing where step 2's other rules hold", () => {
  const groups = baselineTransactions().slice(0, R1_STATEMENTS.length);
  const dir = noPhaseBaseRun({
    r3: { Transactions: groups.map((tx) => r3Of(tx, 7000)), Coverage: [MEASURED_COVERAGE] },
    r3Cold: { Coverage: [COLD_COVERAGE] },
  });
  const base = analyze(dir, "baseline");
  expect(base.failures).toEqual([]);
  expectProtectedPathsPass(base);
  expect(base.base_r3_coverage).toEqual({
    cold: [{ reason: "unresolved", tx: COLD_COVERAGE.Tx, code_path: COLD_COVERAGE.Path }],
    measured: [
      { reason: "unresolved", tx: MEASURED_COVERAGE.Tx, code_path: MEASURED_COVERAGE.Path },
    ],
  });
  // analysis.md gives them a section of their own, above and apart from any failure.
  const markdown = readFileSync(join(dir, "analysis.md"), "utf8");
  expect(markdown).toContain(
    [
      "R3 coverage records at the base (listed apart; they fail nothing):",
      "",
      "| phase | reason | transaction | code path |",
      "| --- | --- | --- | --- |",
      `| cold phase | unresolved | ${COLD_COVERAGE.Tx} | ${COLD_COVERAGE.Path} |`,
      `| measured window | unresolved | ${MEASURED_COVERAGE.Tx} | ${MEASURED_COVERAGE.Path} |`,
    ].join("\n")
  );
  expect(markdown).not.toContain("Failures:");
});

test("a head run, or a reverted control, with R3 coverage records fails on them no longer: the database's timer proves coverage", () => {
  const records = { r3: { Coverage: [MEASURED_COVERAGE] }, r3Cold: { Coverage: [COLD_COVERAGE] } };
  const headDir = writeRun(records);
  const head = analyze(headDir, "head");
  expect(head.exit).toBe(0);
  expect(head.failures).toEqual([]);
  expect(head.base_r3_coverage).toBeNull();
  expect(readFileSync(join(headDir, "analysis.md"), "utf8")).not.toContain(
    "R3 coverage records at the base"
  );
  // The reverted control reproduces its group whatever R3's coverage records say.
  const transactions = baselineTransactions();
  const reverted = analyzeRaw(
    baselineRun(() => true, {
      r3: {
        Transactions: transactions.map((tx) => r3Of(tx, 7000)),
        Coverage: [MEASURED_COVERAGE],
      },
      r3Cold: { Coverage: [COLD_COVERAGE] },
    }),
    "reverted",
    ["--production-io", PRODUCTION_IO, "--historical-fixes", `recount=${"a".repeat(40)}`]
  );
  expect(reverted.failures).toEqual([]);
  expect(reverted.verdict).toBe("reproduced");
  expect(reverted.base_r3_coverage).toBeNull();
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
      arm: "base",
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
    cold_phase: [expect.objectContaining({ calls: 2, rows: 20 })],
    tail: expect.objectContaining({ valid: true, calls: 1, rows: 10 }),
  });
});

/** Each way a pair of reads of the embedding commit's statement is no pair, as the analysis names it. */
const PAIR_REJECTIONS: [string, Case][] = [
  [
    "stats_since changed",
    { measuredEndStatements: wholeWith({ ...COMMIT_END, stats_since: "2026-12-09 21:00:00+00" }) },
  ],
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
];

// The load span's end read follows the measured load's end read by default, so both of the head's
// pairs fail; the base's pair rule holds over its load span.
test.each(
  PAIR_REJECTIONS.flatMap(([problem, given]) =>
    (
      [
        [
          "the head's measured window",
          "head",
          "the measured window has no valid pair of reads of the embedding commit's statement",
        ],
        [
          "the head's load span",
          "head",
          "the load span has no valid pair of reads of the embedding commit's statement",
        ],
        [
          "the base's load span",
          "baseline",
          "the load span has no valid pair of reads of the embedding commit's statement",
        ],
      ] as const
    ).map(([run, expectation, noPair]) => [problem, run, given, expectation, noPair] as const)
  )
)("a pair of reads rejects %s: %s", (problem, _run, given, expectation, noPair) => {
  const result = analyze(writeRun(given), expectation);
  expect(result.exit).toBe(1);
  expect(result.failures).toContainEqual(expect.stringContaining(noPair));
  expect(result.failures).toContainEqual(expect.stringContaining(problem));
  expect(result.pressure.time_per_block_read.measured_window.ms_per_block_read).toBeNull();
  expect(result.pressure.time_per_block_read.load_span?.ms_per_block_read).toBeNull();
});

/** The first boot's start of the embedding commit's entry, before the window. */
const FIRST_BOOT_SINCE = { stats_since: "2027-01-15 07:59:30.000000+00" };

test("a window whose first read holds the entry from before the window pairs it with its end read", () => {
  // Nothing resets pg_stat_statements in a run: the entry the first boot made (stats_since 30 s
  // before T0, before the window's start) is in the read before the measured boot, at the measured
  // window's start and at its end, with rising counters.
  const dir = writeRun({
    coldStartStatements: [{ ...commitRow(1, 2, 10, 5), ...FIRST_BOOT_SINCE }],
    measuredStartStatements: [{ ...commitRow(3, 6, 50, 30), ...FIRST_BOOT_SINCE }],
    measuredEndStatements: wholeWith({ ...commitRow(5, 10, 90, 70), ...FIRST_BOOT_SINCE }),
    statements: wholeWith({ ...commitRow(6, 12, 100, 80), ...FIRST_BOOT_SINCE }),
  });
  const result = analyze(dir, "head");
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  // 40 blocks read in 40 ms between the measured window's start and end: 1 ms a block.
  const unchanged = { pg_stat_statements_max: 10000, dealloc: 0 };
  expect(result.pressure.time_per_block_read.measured_window).toMatchObject({
    valid: true,
    problems: [],
    calls: 2,
    rows: 4,
    shared_blks_read: 40,
    shared_blk_read_ms: 40,
    ms_per_block_read: 1,
    extension_state: { before: unchanged, after: unchanged },
    hidden_start_entry: null,
  });
  expect(readFileSync(join(dir, "analysis.md"), "utf8")).toContain(
    "this window 1 ms (pg_stat_statements.max 10000, dealloc 0 at its first read; pg_stat_statements.max 10000, dealloc 0 at its last)"
  );
});

/** Read the early summary through its public command, with no database or full analysis. */
function summarizePair(dir: string, after?: "tail"): { exit: number | null; pair: Pair } {
  const out = join(dir, "hidden-entry-summary.json");
  const ran = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "window-summary",
    "--run",
    dir,
    "--out",
    out,
    ...(after === undefined ? [] : ["--after", after]),
  ]);
  return { exit: ran.exitCode, pair: JSON.parse(readFileSync(out, "utf8")).embedding_commit };
}

test("v21 pair: an absent start entry is zero only with an older end stats_since and unchanged extension state", () => {
  const readUs = COLD_LOAD_END + 50_000;
  const dir = writeRun({
    measuredStartStatements: [],
    statementStates: { "statements-measured-start.json": { read_us: readUs } },
    measuredEndStatements: wholeWith({ ...COMMIT_END, ...FIRST_BOOT_SINCE }),
    statements: wholeWith({ ...commitRow(4, 8, 50, 40), ...FIRST_BOOT_SINCE }),
  });
  const result = analyze(dir, "head");
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  const hidden = {
    rule: "Verification v21",
    start_read_us: readUs,
    start_read_source: "info.read_us",
    dealloc: 0,
    stats_reset_us: STATEMENTS_STATE.stats_reset_us,
    postmaster_start_us: STATEMENTS_STATE.postmaster_start_us,
    entries: [
      {
        queryid: "2",
        userid: "10",
        dbid: "5",
        toplevel: true,
        stats_since: FIRST_BOOT_SINCE.stats_since,
        calls: 0,
        rows: 0,
        total_exec_time: 0,
        shared_blks_hit: 0,
        shared_blks_read: 0,
        shared_blk_read_time: 0,
      },
    ],
  };
  const summary = summarizePair(dir);
  for (const pair of [
    result.pressure.time_per_block_read.load_span,
    result.pressure.time_per_block_read.measured_window,
    summary.pair,
  ]) {
    expect(pair).toMatchObject({
      valid: true,
      problems: [],
      hidden_start_entry: hidden,
      calls: 3,
      rows: 6,
      elapsed_ms: 60,
      shared_blks_hit: 120,
      shared_blks_read: 40,
      shared_blk_read_ms: 30,
      ms_per_block_read: 30 / 40,
    });
  }
  expect(summary.exit).toBe(0);
  const tailSummary = summarizePair(dir, "tail");
  expect(tailSummary.exit).toBe(0);
  expect(tailSummary.pair).toMatchObject({
    hidden_start_entry: hidden,
    shared_blks_read: 50,
    shared_blk_read_ms: 40,
    ms_per_block_read: 40 / 50,
  });
  expect(result.pressure.time_per_block_read.production?.pair.hidden_start_entry).toBeNull();
  expect(readFileSync(join(dir, "analysis.md"), "utf8")).toContain(
    `the start read showed no entry; Verification v21 admitted zero counters using info.read_us (${readUs} us)`
  );
});

test("v21 pair: old runs use cold_load_end_us as the measured-start read's earlier bound, also in the summary", () => {
  const dir = noPhaseBaseRun({ measuredStartStatements: [] });
  const base = analyze(dir, "baseline");
  expect(base.failures).toEqual([]);
  expectProtectedPathsPass(base);
  const hidden = {
    rule: "Verification v21",
    start_read_us: COLD_LOAD_END,
    start_read_source: "run.json cold_load_end_us",
  };
  expect(base.pressure.time_per_block_read.load_span).toMatchObject({
    valid: true,
    hidden_start_entry: hidden,
    ms_per_block_read: 30 / 40,
  });
  const summary = summarizePair(dir);
  expect(summary.exit).toBe(0);
  expect(summary.pair).toMatchObject({ valid: true, hidden_start_entry: hidden });
  expect(readFileSync(join(dir, "analysis.md"), "utf8")).toContain(
    `Verification v21 admitted zero counters using run.json cold_load_end_us (${COLD_LOAD_END} us)`
  );
  // A timestamp after that bound cannot prove the entry preceded the read.
  const end = JSON.parse(readFileSync(join(dir, "statements-measured-end.json"), "utf8"));
  end.find((row: StatementRow) => row.query === COMMIT).stats_since = isoOf(COLD_LOAD_END + 1_000);
  writeFileSync(join(dir, "statements-measured-end.json"), JSON.stringify(end));
  expect(summarizePair(dir).pair).toMatchObject({
    valid: false,
    problems: [
      `entry 2/10/5/true's stats_since ${isoOf(COLD_LOAD_END + 1_000)} is not earlier than the read at statements-measured-start.json (${COLD_LOAD_END} us), so its absent entry cannot stand for zero counters`,
    ],
  });
  // The read's own timestamp takes precedence over that conservative bound.
  writeFileSync(
    join(dir, "statements-measured-start-info.json"),
    JSON.stringify({ ...STATEMENTS_STATE, read_us: COLD_LOAD_END + 2_000 })
  );
  expect(summarizePair(dir).pair).toMatchObject({
    valid: true,
    hidden_start_entry: {
      start_read_us: COLD_LOAD_END + 2_000,
      start_read_source: "info.read_us",
    },
  });
});

test("v21 pair: the tail pair uses its start read's own time and never borrows the cold-load bound", () => {
  const dir = writeRun({
    measuredEndStatements: [],
    statementStates: { "statements-measured-end.json": { read_us: LOCK_END } },
  });
  const result = analyze(dir, "head");
  expect(result.pressure.hnsw_insert_cost.tail).toMatchObject({
    valid: true,
    hidden_start_entry: { start_read_us: LOCK_END, start_read_source: "info.read_us" },
    shared_blks_read: 40,
    shared_blk_read_ms: 30,
    ms_per_block_read: 30 / 40,
  });
  writeFileSync(join(dir, "statements-measured-end-info.json"), JSON.stringify(STATEMENTS_STATE));
  const withoutTime = analyze(dir, "head");
  expect(withoutTime.pressure.hnsw_insert_cost.tail).toMatchObject({
    valid: false,
    hidden_start_entry: null,
    problems: [
      "the read at the measured load's end (statements-measured-end.json) has no recorded read_us or earlier bound, so its absent entry cannot stand for zero counters",
    ],
  });
});

const HIDDEN_START = "statements-measured-start.json";
const HIDDEN_END = "statements-measured-end.json";
const HIDDEN_BETWEEN = `between ${HIDDEN_START} and ${HIDDEN_END}`;
const HIDDEN_READ_US = COLD_LOAD_END + 50_000;
const HIDDEN_READ_TIME = "2027-01-15 08:00:10.350000+00";

test.each<[string, Case, string[]]>([
  [
    "an absent end entry",
    { measuredEndStatements: [] },
    [`the read at ${HIDDEN_END} holds no entry of the statement`],
  ],
  ...[HIDDEN_READ_TIME, "2027-01-15 08:00:10.350001+00", "not a timestamp"].map(
    (since): [string, Case, string[]] => [
      `stats_since ${since}`,
      { measuredEndStatements: wholeWith({ ...COMMIT_END, stats_since: since }) },
      [
        `entry 2/10/5/true's stats_since ${since} is not earlier than the read at ${HIDDEN_START} (${HIDDEN_READ_US} us), so its absent entry cannot stand for zero counters`,
      ],
    ]
  ),
  [
    "an eviction",
    { statementStates: { [HIDDEN_END]: { dealloc: 1 } } },
    [`pg_stat_statements evicted entries ${HIDDEN_BETWEEN}: its dealloc count went from 0 to 1`],
  ],
  [
    "a reset",
    { statementStates: { [HIDDEN_END]: { stats_reset_us: T0 } } },
    [
      `pg_stat_statements was reset ${HIDDEN_BETWEEN}: its stats_reset went from 2027-01-15T06:00:00.000Z (${STATEMENTS_STATE.stats_reset_us} us) to 2027-01-15T08:00:00.000Z (${T0} us)`,
    ],
  ],
  [
    "a restart",
    { statementStates: { [HIDDEN_END]: { postmaster_start_us: T0 } } },
    [
      `PostgreSQL restarted ${HIDDEN_BETWEEN}: its postmaster start went from 2027-01-15T07:00:00.000Z (${STATEMENTS_STATE.postmaster_start_us} us) to 2027-01-15T08:00:00.000Z (${T0} us)`,
    ],
  ],
  ...["queryid", "userid", "dbid", "toplevel", "stats_since", "shared_blks_read"].map(
    (field): [string, Case, string[]] => [
      `the end entry missing ${field}`,
      { measuredEndStatements: wholeWith({ ...COMMIT_END, [field]: undefined }) },
      [`an entry of the read at ${HIDDEN_END} lacks ${field}`],
    ]
  ),
  ...[HIDDEN_START, HIDDEN_END].flatMap((file) => [
    ...["dealloc", "stats_reset_us", "postmaster_start_us"].map(
      (field): [string, Case, string[]] => [
        `${file} missing ${field}`,
        { statementStates: { [file]: { [field]: undefined } } },
        [`the record of pg_stat_statements' own state at ${file} lacks ${field}`],
      ]
    ),
    [
      `${file} missing its info record`,
      { statementStates: { [file]: null } },
      [`the read at ${file} carries no record of pg_stat_statements' own state`],
    ] as [string, Case, string[]],
  ]),
])("v21 pair refuses a hidden entry with %s", (_, given, problems) => {
  const dir = writeRun({
    ...given,
    measuredStartStatements: [],
    statementStates: {
      ...given.statementStates,
      [HIDDEN_START]:
        given.statementStates?.[HIDDEN_START] === null
          ? null
          : { read_us: HIDDEN_READ_US, ...given.statementStates?.[HIDDEN_START] },
    },
  });
  const result = summarizePair(dir);
  expect(result.exit).toBe(1);
  expect(result.pair).toMatchObject({
    valid: false,
    hidden_start_entry: null,
    ms_per_block_read: null,
    problems,
  });
});

test("v21 pair refuses an absent start entry with neither a read time nor an earlier bound", () => {
  const dir = writeRun({ measuredStartStatements: [] });
  const run = JSON.parse(readFileSync(join(dir, "run.json"), "utf8"));
  delete run.cold_load_end_us;
  writeFileSync(join(dir, "run.json"), JSON.stringify(run));
  const result = summarizePair(dir);
  expect(result.exit).toBe(1);
  expect(result.pair).toMatchObject({
    valid: false,
    hidden_start_entry: null,
    problems: [
      `the read at ${HIDDEN_START} has no recorded read_us or earlier bound, so its absent entry cannot stand for zero counters`,
    ],
  });
});

test("v21 pair preserves microseconds and never replaces an invalid read_us with the cold-load bound", () => {
  const dir = writeRun({
    measuredStartStatements: [],
    measuredEndStatements: wholeWith({ ...COMMIT_END, stats_since: HIDDEN_READ_TIME }),
    statementStates: { [HIDDEN_START]: { read_us: HIDDEN_READ_US + 1 } },
  });
  expect(summarizePair(dir).pair).toMatchObject({
    valid: true,
    hidden_start_entry: { start_read_us: HIDDEN_READ_US + 1, start_read_source: "info.read_us" },
  });
  for (const invalid of [null, 0, -1, HIDDEN_READ_US + 0.5]) {
    writeFileSync(
      join(dir, "statements-measured-start-info.json"),
      JSON.stringify({ ...STATEMENTS_STATE, read_us: invalid })
    );
    const summary = summarizePair(dir);
    expect(summary.exit).toBe(1);
    expect(summary.pair).toMatchObject({
      valid: false,
      hidden_start_entry: null,
      problems: [
        `the read at ${HIDDEN_START} has no recorded read_us or earlier bound, so its absent entry cannot stand for zero counters`,
      ],
    });
  }
});

const WINDOW_READS =
  "the measured window's start (statements-measured-start.json) and the measured load's end (statements-measured-end.json)";
const SPAN_READS =
  "the measured window's start (statements-measured-start.json) and the load span's end (statements-load-span-end.json)";

/** Each end read's record of pg_stat_statements' own state that differs from the start read's. */
const STATE_CHANGES: [string, Partial<typeof STATEMENTS_STATE>, (reads: string) => string][] = [
  [
    "a dealloc count that rose",
    { dealloc: 3 },
    (reads) =>
      `pg_stat_statements evicted entries between ${reads}: its dealloc count went from 0 to 3`,
  ],
  [
    "a postmaster start that differs",
    { postmaster_start_us: T0 + 30 * S },
    (reads) =>
      `PostgreSQL restarted between ${reads}: its postmaster start went from 2027-01-15T07:00:00.000Z (${T0 - 3600 * S} us) to 2027-01-15T08:00:30.000Z (${T0 + 30 * S} us)`,
  ],
  [
    "a stats_reset that differs",
    { stats_reset_us: T0 + 30 * S },
    (reads) =>
      `pg_stat_statements was reset between ${reads}: its stats_reset went from 2027-01-15T06:00:00.000Z (${T0 - 7200 * S} us) to 2027-01-15T08:00:30.000Z (${T0 + 30 * S} us)`,
  ],
];

// The entry and its counters pair as the default run's do; only the end read's record of
// pg_stat_statements' own state differs from the start read's. The load span's pair is the base's
// and the head's; the whole measured window's is the head's too.
test.each(
  STATE_CHANGES.flatMap(([what, end, problem]) =>
    (
      [
        [
          "the head's measured window",
          "head",
          "statements-measured-end.json",
          "measured_window",
          WINDOW_READS,
        ],
        ["the head's load span", "head", "statements-load-span-end.json", "load_span", SPAN_READS],
        [
          "the base's load span",
          "baseline",
          "statements-load-span-end.json",
          "load_span",
          SPAN_READS,
        ],
      ] as const
    ).map(
      ([run, expectation, file, span, reads]) =>
        [what, run, end, problem, expectation, file, span, reads] as const
    )
  )
)(
  "a pair of reads with %s between them is no pair: %s",
  (_, _run, end, problem, expectation, file, span, reads) => {
    const result = analyze(writeRun({ statementStates: { [file]: end } }), expectation);
    expect(result.exit).toBe(1);
    expect(result.failures).toContain(
      `${span === "load_span" ? "the load span" : "the measured window"} has no valid pair of reads of the embedding commit's statement, so it gives no time per block read: ${problem(reads)}`
    );
    expect(result.pressure.time_per_block_read[span]).toMatchObject({
      valid: false,
      problems: [problem(reads)],
      ms_per_block_read: null,
    });
  }
);

test.each(STATE_CHANGES)(
  "a pair of reads with %s between them is no pair: the base's whole window is reported, not failed",
  (_, end) => {
    // A base's pair rule holds over its load span: its whole window's pair is reported, not failed.
    const base = analyze(
      writeRun({ statementStates: { "statements-measured-end.json": end } }),
      "baseline"
    );
    expect(base.pressure.time_per_block_read.measured_window.valid).toBe(false);
    expect(base.pressure.time_per_block_read.load_span?.valid).toBe(true);
    expect(base.failures).not.toContainEqual(
      expect.stringContaining("the measured window has no valid pair")
    );
  }
);

test("a read with no record of pg_stat_statements' own state is no part of a pair, in the analysis and the early summary", () => {
  const problem =
    "the read at the measured window's start (statements-measured-start.json) carries no record of pg_stat_statements' own state";
  const dir = writeRun({ statementStates: { "statements-measured-start.json": null } });
  expect(existsSync(join(dir, "statements-measured-start.json"))).toBe(true);
  const result = analyze(dir, "head");
  expect(result.exit).toBe(1);
  expect(result.failures).toContain(
    `the measured window has no valid pair of reads of the embedding commit's statement, so it gives no time per block read: ${problem}`
  );
  expect(result.pressure.time_per_block_read.measured_window).toMatchObject({
    valid: false,
    ms_per_block_read: null,
    extension_state: { before: null, after: { dealloc: 0 } },
  });
  const out = join(dir, "window-summary.json");
  const summary = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "window-summary",
    "--run",
    dir,
    "--out",
    out,
  ]);
  expect(summary.exitCode).toBe(1);
  expect(JSON.parse(readFileSync(out, "utf8")).embedding_commit).toMatchObject({
    valid: false,
    problems: [
      "the read at statements-measured-start.json carries no record of pg_stat_statements' own state",
    ],
  });
});

test("the cold phase's statements are the read at the measured window's start less the read before the measured boot", () => {
  // The first boot's call is in every read; the cold phase made 3 more, of 10 rows that read 30
  // blocks in 15 ms, and the measured window 3 more again.
  const dir = writeRun({
    coldStartStatements: [commitRow(1, 2, 10, 5)],
    measuredStartStatements: [commitRow(4, 12, 40, 20)],
    measuredEndStatements: wholeWith(commitRow(6, 20, 80, 60)),
    statements: wholeWith(commitRow(7, 24, 90, 70)),
  });
  const result = analyze(dir, "head");
  expect(result.failures).toEqual([]);
  expect(result.pressure.hnsw_insert_cost).toMatchObject({
    cold_phase: [
      expect.objectContaining({ calls: 3, rows: 10, shared_blks_read: 30, shared_blk_read_ms: 15 }),
    ],
  });
  // The embedding commit's path counts the same calls per phase, and the whole window's from the
  // read before the measured boot to the tail's end: 7 less the first boot's 1.
  const { paths } = result as unknown as {
    paths: {
      id: string;
      driven: { statement_calls: number };
      phases: Record<"cold" | "measured", { driven: { statement_calls: number } }>;
    }[];
  };
  const commit = paths.find((path) => path.id === "embedding-commit");
  expect(commit?.phases.cold.driven.statement_calls).toBe(3);
  expect(commit?.phases.measured.driven.statement_calls).toBe(3);
  expect(commit?.driven.statement_calls).toBe(6);
  // A run with no read before the measured boot cannot tell the phases' statements apart.
  rmSync(join(dir, "statements-cold-start.json"));
  const missing = analyze(dir, "head");
  expect(missing.exit).toBe(1);
  expect(missing.failures).toContain(
    "statements-cold-start.json is missing: the phases' statement statistics cannot be told apart"
  );
});

test("a span's statements are each pg_stat_statements entry's own difference: a nested entry of the same queryid and an entry made again are kept apart", () => {
  const commitCalls = (dir: string) => {
    const { paths } = analyze(dir, "head") as unknown as {
      paths: {
        id: string;
        driven: { statement_calls: number };
        phases: Record<"cold" | "measured", { driven: { statement_calls: number } }>;
      }[];
    };
    const commit = paths.find((path) => path.id === "embedding-commit");
    return [
      commit?.phases.cold.driven.statement_calls,
      commit?.phases.measured.driven.statement_calls,
      commit?.driven.statement_calls,
    ];
  };
  const since = (row: StatementRow, at: string, toplevel = true): StatementRow => ({
    ...row,
    toplevel,
    stats_since: at,
  });
  // The first boot ran the commit's statement nested 50 times, and those calls never change; the
  // top-level entry goes from 1 to 4 to 7. Subtracting by queryid alone would take the nested
  // entry's 50 from the top-level entry's 7.
  const nested = since(commitRow(50, 50, 5, 5), "2026-12-12T00:00:00Z", false);
  const top = (calls: number) => since(commitRow(calls, calls, 10, 5), "2026-12-12T00:00:00Z");
  expect(
    commitCalls(
      writeRun({
        coldStartStatements: [top(1), nested],
        measuredStartStatements: [top(4), nested],
        measuredEndStatements: [...wholeWith(top(6)), nested],
        statements: [...wholeWith(top(7)), nested],
      })
    )
  ).toEqual([3, 3, 6]);
  // The entry was deallocated after the read before the measured boot and made again: its 2 calls
  // are all the span's, not 2 less the old entry's 1.
  const again = (calls: number) => since(commitRow(calls, calls, 10, 5), "2026-12-12T01:00:00Z");
  expect(
    commitCalls(
      writeRun({
        coldStartStatements: [top(1)],
        measuredStartStatements: [again(1)],
        measuredEndStatements: wholeWith(again(2)),
        statements: wholeWith(again(2)),
      })
    )
  ).toEqual([1, 1, 2]);
});

test("st_statements records the server's clock read just before each read beside that read's state", () => {
  const stOut = join(work, `statements-reads-${runs++}`);
  mkdirSync(stOut, { recursive: true });
  // A psql that logs each call: it answers the clock read with a time that grows with each call,
  // the read of pg_stat_statements with no rows, and the read of pg_stat_statements_info with a
  // record that carries the read_us it is given.
  const ran = recipeShell(
    ["st_statements"],
    `
set -euo pipefail
log="$1/calls.log"
: >"$log"
st_die() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 1; }
st_psql() {
  local query="" read_us="" i n
  local -a args=("$@")
  for ((i = 0; i < \${#args[@]}; i++)); do
    [[ "\${args[i]}" == -c ]] && query="\${args[i + 1]}"
    [[ "\${args[i]}" == read_us=* ]] && read_us="\${args[i]#read_us=}"
  done
  [[ -n "$query" ]] || query="$(cat)"
  if [[ "$query" == *'from pg_stat_statements_info'* ]]; then
    [[ "$query" == *":'read_us'"* ]] || return 1
    printf 'info %s\\n' "$read_us" >>"$log"
    printf '{"dealloc": 0, "read_us": %s}\\n' "$read_us"
  elif [[ "$query" == *'from pg_stat_statements'* ]]; then
    printf 'statements\\n' >>"$log"
    printf '%s\\n' '[]'
  elif [[ "$query" == *'clock_timestamp()'* ]]; then
    n=$(wc -l <"$log")
    printf 'clock\\n' >>"$log"
    printf '%s\\n' "$((1799999999123456 + n))"
  else
    return 1
  fi
}
for read in statements-cold-start statements; do
  st_statements stats st_run "$1/$read.json"
done`,
    [stOut],
    {}
  );
  expect(ran.exitCode).toBe(0);
  expect(readFileSync(join(stOut, "calls.log"), "utf8").trim().split("\n")).toEqual([
    "clock",
    "statements",
    "info 1799999999123456",
    "clock",
    "statements",
    "info 1799999999123459",
  ]);
  for (const [read, readUs] of [
    ["statements-cold-start", 1799999999123456],
    ["statements", 1799999999123459],
  ] as const) {
    expect(JSON.parse(readFileSync(join(stOut, `${read}.json`), "utf8"))).toEqual([]);
    expect(JSON.parse(readFileSync(join(stOut, `${read}-info.json`), "utf8"))).toEqual({
      dealloc: 0,
      read_us: readUs,
    });
  }
});

const { toplevel: _productionToplevel, ...withoutProductionToplevel } = PRODUCTION_READS.read3;
for (const [read3, problem] of [
  [{ ...PRODUCTION_READS.read3, stats_since: "2026-12-01T00:00:00Z" }, "stats_since changed"],
  [withoutProductionToplevel, "lacks toplevel"],
  [{ ...PRODUCTION_READS.read3, calls: 1 }, "'s calls fell"],
] as const) {
  test(`production's pair is invalid when ${problem}`, () => {
    const path = join(work, `production-${runs++}.json`);
    writeFileSync(path, JSON.stringify({ ...PRODUCTION_READS, read3 }));
    const result = analyzeRaw(writeRun({}), "head", [
      "--production-io",
      path,
      "--compared-run",
      BASE_RUN,
    ]);
    expect(result.exit).toBe(1);
    expect(result.failures).toEqual([
      expect.stringMatching(new RegExp(`^production's two reads are no valid pair: .*${problem}`)),
    ]);
  });
}

test("a head without production's pair or without its base run does not pass", () => {
  const noProduction = analyzeRaw(writeRun({}), "head", ["--compared-run", BASE_RUN]);
  expect(noProduction.exit).toBe(1);
  expect(noProduction.failures).toEqual([expect.stringMatching(/^no --production-io: /)]);
  const noBase = analyzeRaw(writeRun({}), "head", ["--production-io", PRODUCTION_IO]);
  expect(noBase.exit).toBe(1);
  expect(noBase.failures).toEqual([expect.stringMatching(/^no --compared-run: /)]);
});

test("a head requires a base run on the same processors and records the base's share", () => {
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
});

/** A CPU model as /proc/cpuinfo's first model name gives it. */
const CPU_MODEL = "AMD EPYC 9B14 96-Core Processor";

test("a compared run may run on a node of another size with the same CPU model, and on no other model, quota, or other count beside an unrecorded model", () => {
  // The head's container on a 90-processor node, with the quota RESOURCES names.
  const ours = { ...RESOURCES, processors_online: "90", cpu_model: CPU_MODEL };
  const oursPath = join(work, `resources-${runs++}.json`);
  writeFileSync(oursPath, JSON.stringify(ours));
  // --match-run's own comparison, as the drive runs it before its setup.
  const match = (theirs: Record<string, unknown>) => {
    const theirsPath = join(work, `resources-${runs++}.json`);
    writeFileSync(theirsPath, JSON.stringify(theirs));
    return Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "match-resources",
      "--resources",
      oursPath,
      "--compared",
      theirsPath,
    ]);
  };
  const larger = match({ ...ours, processors_online: "180" });
  expect(larger.stdout.toString()).toBe("");
  expect(larger.exitCode).toBe(0);
  const otherModel = "Intel(R) Xeon(R) Platinum 8581C CPU @ 2.10GHz";
  for (const [theirs, line] of [
    [
      { ...ours, processors_online: "180", cpu_model: otherModel },
      `cpu_model: "${CPU_MODEL}" here, "${otherModel}" in the compared run`,
    ],
    // A record of an earlier recipe names no model, so the online processors must be the same.
    [
      { ...RESOURCES, processors_online: "180" },
      'processors_online: "90" here, "180" in the compared run',
    ],
    [
      { ...ours, cgroup: { ...RESOURCES.cgroup, cpu_max: "800000 100000" } },
      'cgroup.cpu_max: "400000 100000" here, "800000 100000" in the compared run',
    ],
  ] as const) {
    const refused = match(theirs);
    expect(refused.stdout.toString()).toBe(`${line}\n`);
    expect(refused.exitCode).toBe(1);
  }
  // The analysis's comparison with its base run holds the same rule.
  const compared = (theirs: Record<string, unknown>) => {
    const base = join(work, `base-node-${runs++}`);
    writeBaseRun(base, inputs, theirs);
    const head = writeRun({});
    writeFileSync(join(head, "resources.json"), JSON.stringify(ours));
    return {
      base,
      result: analyzeRaw(head, "head", ["--production-io", PRODUCTION_IO, "--compared-run", base]),
    };
  };
  const sameModel = compared({ ...ours, processors_online: "180" });
  expect(sameModel.result.failures).toEqual([]);
  expect(sameModel.result.pressure.compared_run).toMatchObject({
    same: { "resources.json": true },
    resources_differ: [],
  });
  const otherNode = compared({ ...ours, processors_online: "180", cpu_model: otherModel });
  expect(otherNode.result.failures).toEqual([
    `resources.json is not the compared base run's (${otherNode.base})`,
  ]);
  expect(otherNode.result.pressure.compared_run).toMatchObject({
    same: { "resources.json": false },
    resources_differ: ["cpu_model"],
  });
});

// A base run that is no run under production's cache pressure, or whose time per block read has
// no valid pair, is no base run of this head.
test.each([
  [
    "a base share of 0.400",
    { share: 0.4 },
    /^the compared base run \(.*\) read 0\.400 of embeddings_cosine's block accesses from outside the buffer cache, not at least 0\.521/,
  ],
  [
    "a base with no share",
    { share: null },
    /^the compared base run \(.*\) read no share of embeddings_cosine's block accesses/,
  ],
  [
    "a base with no valid pair",
    { validPair: false },
    /^the compared base run \(.*\) has no valid pair of reads of the embedding commit/,
  ],
] as const)(
  "a head requires its base run to meet cache pressure and statement-pair rules: %s",
  (_, given, failure) => {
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
);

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
});

test.each(["slow", "locked", "fastIO", "missingWait"] as const)(
  "a long I/O transaction is judged under the %s storage case",
  (caseName) => {
    const faster: Case = { measuredEndStatements: wholeWith(commitRow(3, 6, 40, 15)) };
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
    if (caseName === "slow") {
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
    } else if (caseName === "locked") {
      // The same transaction with another wait among its samples fails.
      const locked = analyze(withInsert({ ...insert, waitType: "Lock" }), "head");
      expect(locked.verdict).toBe("fail");
      expect(locked.io_wait_alone_on_slower_storage).toEqual([]);
    } else if (caseName === "fastIO") {
      // On faster storage the I/O-wait transaction fails: a rerun is only for slower storage.
      const fastIO = analyze(withInsert(insert, faster), "head");
      expect(fastIO.verdict).toBe("fail");
      expect(fastIO.failures).toContainEqual(
        expect.stringMatching(/^a version-insert transaction \(pid 620, .*was open at least/)
      );
    } else {
      // Another failure beside it fails the run, and the I/O-wait lines stay in the notes.
      const missingWait = analyze(
        withInsert(insert, { waits: headWaits().filter((record) => record.id !== "ask-create") }),
        "head"
      );
      expect(missingWait.verdict).toBe("fail");
      expect(missingWait.notes).toContainEqual(
        expect.stringMatching(/^on storage slower per block read than production's/)
      );
    }
  }
);

test("the base needs 0.521 of embeddings_cosine's accesses read from outside the buffer cache; the head records its share: the base", () => {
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
});

test("the base needs 0.521 of embeddings_cosine's accesses read from outside the buffer cache; the head records its share: a base at the floor", () => {
  const atFloor = analyze(
    baselineRun(() => true, { indexAccesses: { read: 521, hit: 479 } }),
    "baseline"
  );
  expect(atFloor.failures).toEqual([]);
});

test("the base needs 0.521 of embeddings_cosine's accesses read from outside the buffer cache; the head records its share: a base under the floor", () => {
  const floor =
    "below the base's floor of 0.521, so it is no run under production's cache pressure";
  const under = analyze(
    baselineRun(() => true, { indexAccesses: { read: 400, hit: 600 } }),
    "baseline"
  );
  expect(under.exit).toBe(1);
  // The floor holds over the load span, whose end read follows the window's accesses by default.
  expect(under.failures).toEqual([
    `the load span read 0.400 of embeddings_cosine's 1000 block accesses from outside the buffer cache, ${floor}`,
  ]);
});

test("the base needs 0.521 of embeddings_cosine's accesses read from outside the buffer cache; the head records its share: the head under it", () => {
  // The head, whose own fix may remove index accesses, records its share and is not held to it.
  const head = analyze(writeRun({ indexAccesses: { read: 400, hit: 600 } }), "head");
  expect(head.failures).toEqual([]);
  expect(head.pressure.measured_window.read_share).toMatchObject({
    read_share: 0.4,
    accesses: 1000,
  });
});

test("the base needs 0.521 of embeddings_cosine's accesses read from outside the buffer cache; the head records its share: no access of the index", () => {
  // A window with no access of the index, or with no read at its end, gives no share at all.
  const none = analyze(writeRun({ indexAccesses: { read: 0, hit: 0 } }), "head");
  expect(none.exit).toBe(1);
  expect(none.failures).toContainEqual(
    expect.stringContaining("no block of embeddings_cosine was accessed between the two reads")
  );
});

test("the base needs 0.521 of embeddings_cosine's accesses read from outside the buffer cache; the head records its share: no read at the window's end", () => {
  const dir = writeRun({});
  rmSync(join(dir, "cache-state-measured-end.json"));
  const unread = analyze(dir, "baseline");
  expect(unread.exit).toBe(1);
  expect(unread.failures).toContainEqual(
    expect.stringContaining("cache-state-measured-end.json is missing")
  );
});

// Reset, identity, decreasing or missing counters never manufacture a valid share.
test.each([
  ["statistics were reset", { database_stats_reset: "2026-12-09T20:00:00Z" }],
  [
    "another index at the end",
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
  ],
  [
    "block counts fell",
    {
      index_statio: [
        { index: "embeddings_cosine", indexrelid: "16400", idx_blks_read: 1, idx_blks_hit: 1400 },
      ],
    },
  ],
  [
    "invalid block counts or identity",
    { index_statio: [{ index: "embeddings_cosine", indexrelid: "16400", idx_blks_hit: 1400 }] },
  ],
] as const)(
  "the base needs 0.521 of embeddings_cosine's accesses read from outside the buffer cache; the head records its share: %s",
  (problem, change) => {
    const run = writeRun({});
    const path = join(run, "cache-state-measured-end.json");
    const before = JSON.parse(readFileSync(path, "utf8"));
    writeFileSync(path, JSON.stringify({ ...before, ...change }));
    const invalid = analyze(run, "head");
    expect(invalid.exit).toBe(1);
    expect(invalid.pressure.measured_window.read_share.valid).toBe(false);
    expect(invalid.failures).toContainEqual(expect.stringContaining(problem));
  }
);

/** A head's record of a meaning catalog generator that ran, as a drive writes it into run.json. */
const RAN_GENERATION = {
  ran: true,
  command: "/generator/meaning-catalog",
  command_sha256: "a".repeat(64),
  status: 0,
  started_us: T0 + 50_000,
  ended_us: T0 + 100_000,
  catalog_sha256: "b".repeat(64),
  blocks_before: { blks_hit: 10, blks_read: 5, other_client_backends: 0, taken_us: T0 + 40_000 },
  blocks_after: { blks_hit: 910, blks_read: 405, other_client_backends: 0, taken_us: T0 + 110_000 },
};

/** isoOf is a time of the cases as the analysis prints it. */
function isoOf(micros: number): string {
  return new Date(micros / 1000).toISOString();
}

/**
 * noPhaseBaseRun is a base run with no lock-wait phase (--lock-waits none): its measured window
 * ends with the load span, each R1 group has a transaction past 5 s that R3 confirms long, and no
 * moved wait is driven, each wait's control being a drive of its own.
 */
function noPhaseBaseRun(extra: Case = {}): string {
  const groups = baselineTransactions().slice(0, R1_STATEMENTS.length);
  return writeRun({
    lockWaitPhase: "none",
    transactions: groups,
    r3: { Transactions: groups.map((tx) => r3Of(tx, 7000)) },
    ...extra,
  });
}

/** editRequests are the measured load's records of edits begun at these times, in order. */
function editRequests(times: number[]): Record<string, unknown>[] {
  return times.map((t, index) => ({
    kind: "edit",
    index,
    scheduled_us: t,
    sent_us: t + 2000,
    end_us: t + 50_000,
    status: 200,
    bytes: 2,
  }));
}

test("load span: the share and time per block read over the load span differ from the whole window's, and the analysis reports both: the head reports both", () => {
  // From the measured window's start to the load span's end: 300 blocks of embeddings_cosine read
  // and 100 found, a share of 0.75, and the embedding commit's 15 blocks read in 15 ms, 1 ms a
  // block. Over the whole window: 600 read and 400 found, 0.6, and 30 blocks in 25 ms, 0.833 ms.
  const span: Case = {
    loadSpanAccesses: { read: 300, hit: 100 },
    loadSpanEndStatements: wholeWith(commitRow(2, 4, 25, 20)),
  };
  const head = analyze(writeRun(span), "head");
  expect(head.failures).toEqual([]);
  expectProtectedPathsPass(head);
  expect(head.pressure.load_span?.read_share).toMatchObject({
    valid: true,
    read_share: 0.75,
    accesses: 400,
  });
  expect(head.pressure.measured_window.read_share).toMatchObject({
    valid: true,
    read_share: 0.6,
    accesses: 1000,
  });
  expect(head.pressure.time_per_block_read.load_span).toMatchObject({
    valid: true,
    shared_blks_read: 15,
    ms_per_block_read: 1,
  });
  expect(head.pressure.time_per_block_read.measured_window).toMatchObject({
    valid: true,
    ms_per_block_read: 25 / 30,
  });
  expect(head.phases.measured.load_span).toEqual({
    from: isoOf(LOAD_START),
    to: isoOf(LOAD_END),
    length_s: 1,
    reads_at: isoOf(LOAD_END + 0.005 * S),
    read_attempts: [
      {
        attempt: 1,
        end_us: LOAD_END,
        read_us: LOAD_END + 0.005 * S,
        statements_us: LOAD_END + 0.005 * S,
        cache_us: LOAD_END + 0.01 * S,
        elapsed_ms: 10,
        status: "selected",
      },
    ],
  });
});

test("load span: the share and time per block read over the load span differ from the whole window's, and the analysis reports both: a base under the floor over its load span", () => {
  // The base decides on its load span: the floor holds there, and not over its whole window.
  const spanUnder = analyze(
    noPhaseBaseRun({ loadSpanAccesses: { read: 400, hit: 600 } }),
    "baseline"
  );
  expect(spanUnder.failures).toEqual([
    "the load span read 0.400 of embeddings_cosine's 1000 block accesses from outside the buffer cache, below the base's floor of 0.521, so it is no run under production's cache pressure",
  ]);
});

test("load span: the share and time per block read over the load span differ from the whole window's, and the analysis reports both: a base under the floor over its whole window", () => {
  const windowUnder = analyze(
    noPhaseBaseRun({
      indexAccesses: { read: 400, hit: 600 },
      loadSpanAccesses: { read: 600, hit: 400 },
    }),
    "baseline"
  );
  expect(windowUnder.failures).toEqual([]);
  expect(windowUnder.pressure.measured_window.read_share.read_share).toBe(0.4);
});

/** 30 blocks read in 10 ms over the whole window, 0.333 ms a block: faster than production's. */
const WINDOW_FASTER: Case = {
  measuredEndStatements: wholeWith(commitRow(3, 6, 40, 15)),
  loadSpanEndStatements: wholeWith(COMMIT_END),
};

test("load span: the share and time per block read over the load span differ from the whole window's, and the analysis reports both: a base faster over its whole window", () => {
  // A base's whole window is reported, its load span decides; at the head every rule holds over
  // the whole window as well, storage no faster than production's among them.
  expect(analyze(noPhaseBaseRun(WINDOW_FASTER), "baseline").failures).toEqual([]);
});

test("load span: the share and time per block read over the load span differ from the whole window's, and the analysis reports both: a head faster over its whole window", () => {
  const fast = analyze(writeRun(WINDOW_FASTER), "head");
  expect(fast.exit).toBe(1);
  expect(fast.pressure.time_per_block_read.storage).toBe("slower");
  expect(fast.pressure.time_per_block_read.measured_window_storage).toBe("faster");
  expect(fast.failures).toEqual([
    expect.stringMatching(
      /^the drive's storage is faster per block read than production's \(0\.333.* ms against 0\.6869.* ms\), so its pass does not count: run it again on storage no faster than production's; it is faster over the whole measured window \(0\.333.* ms\)$/
    ),
  ]);
});

test("load span: the share and time per block read over the load span differ from the whole window's, and the analysis reports both: a head that may have warmed the cache", () => {
  // Where the head may warm the cache, the floor holds over both spans.
  const warmed = analyze(
    writeRun({
      catalogGeneration: RAN_GENERATION,
      indexAccesses: { read: 400, hit: 600 },
      loadSpanAccesses: { read: 600, hit: 400 },
    }),
    "head"
  );
  expect(warmed.failures).toEqual([
    "the head ran a meaning catalog generator against its database before the measured boot that the compared base is not shown to have run, which can warm the cache its window reads, so the load span and the whole measured window each need the base's floor of 0.521; it read 0.600 of embeddings_cosine's block accesses from outside the buffer cache over the load span and 0.400 over the whole measured window",
  ]);
});

test("load span: a head run with no lock-wait phase is refused, and a base run with none is accepted as the base: the head", () => {
  const head = analyze(writeRun({ lockWaitPhase: "none" }), "head");
  expect(head.exit).toBe(1);
  expect(head.phases.measured.lock_wait_phase).toBe("none");
  expect(head.failures).toContainEqual(
    "the head ran no lock-wait phase (--lock-waits none): its measured window ended with the load span, and a head window that ends before its last lock-wait drive ends does not count"
  );
});

test("load span: a head run with no lock-wait phase is refused, and a base run with none is accepted as the base: the base", () => {
  const base = analyze(noPhaseBaseRun(), "baseline");
  expect(base.failures).toEqual([]);
  expectProtectedPathsPass(base);
  expect(base.inputs.lock_wait_phase).toBe("none");
  expect(base.phases.measured.lock_wait_phase).toBe("none");
  expect(base.lock_waits).toEqual([]);
  expect(base.notes).toContainEqual(
    expect.stringMatching(
      /^the base ran no lock-wait phase \(--lock-waits none\): its measured window ended with the load span, and each moved wait's base control is its own drive of the base on a fresh database/
    )
  );
});

test("load span: a head run with no lock-wait phase is refused, and a base run with none is accepted as the base: a base whose inputs name the phase", () => {
  // The same base with the phase in its inputs is a drive that ran none: the phase's record is
  // missing and no wait was driven.
  const unrecorded = writeRun({ lockWaitPhase: "none" });
  writeFileSync(join(unrecorded, "inputs.json"), JSON.stringify(inputs));
  const runJson = JSON.parse(readFileSync(join(unrecorded, "run.json"), "utf8"));
  writeFileSync(join(unrecorded, "run.json"), JSON.stringify({ ...runJson, inputs }));
  expect(analyze(unrecorded, "baseline").failures).toContainEqual(
    "lock-waits.json is missing: the run holds no lock-wait phase"
  );
});

test("load span: the result shows the load's rate through the last drive, and a head whose load stopped before it ended fails: the recipe's rate", () => {
  // The default load sends one edit a second, the recipe's rate, through the end of the last
  // drive: one in the 1 s load span and 29 in the drives' 28.7 s after it.
  const head = analyze(writeRun({}), "head");
  expect(head.failures).toEqual([]);
  expect(head.phases.measured.request_schedule).toMatchObject({
    load_span: {
      from: isoOf(LOAD_START),
      to: isoOf(LOAD_END),
      length_s: 1,
      kinds: { edit: { recipe_rate: 1, planned: 1, scheduled: 1, sent: 1, rate_per_s: 1 } },
    },
    drives: {
      from: isoOf(LOAD_END),
      to: isoOf(LOCK_END),
      kinds: { edit: { recipe_rate: 1, planned: 29, scheduled: 29, sent: 29 } },
    },
    through_last_drive: { kinds: { edit: { planned: 30, sent: 30 } } },
    problems: [],
  });
});

test("load span: the result shows the load's rate through the last drive, and a head whose load stopped before it ended fails: a load that stopped", () => {
  // A load that stopped 10 s in, while its process ran on to the last drive's end.
  const stoppedAt = Array.from({ length: 10 }, (_, n) => LOAD_START + n * S);
  const stopped = analyze(writeRun({ requests: editRequests(stoppedAt) }), "head");
  expect(stopped.exit).toBe(1);
  expect(stopped.phases.measured.request_schedule?.drives?.kinds.edit).toMatchObject({
    planned: 29,
    sent: 9,
  });
  expect(stopped.failures).toEqual([
    `the measured load began to send 10 edit requests from the load span's start (${isoOf(LOAD_START)}) through the end of the last lock-wait drive (${isoOf(LOCK_END)}), where the recipe's 1/s puts 30, and its last edit request at ${isoOf(LOAD_START + 9 * S + 2000)}: it stopped or fell below the recipe's rate before then`,
  ]);
});

test("load span: the result shows the load's rate through the last drive, and a head whose load stopped before it ended fails: a load that fell below the rate", () => {
  // A load that fell to one edit every 2 s once the load span ended.
  const slowAt = [LOAD_START, ...Array.from({ length: 15 }, (_, n) => LOAD_END + 2 * n * S)];
  const slow = analyze(writeRun({ requests: editRequests(slowAt) }), "head");
  expect(slow.exit).toBe(1);
  expect(slow.failures).toEqual([
    expect.stringMatching(/^the measured load began to send 16 edit requests .* puts 30, /),
  ]);
});

test("load span: the result shows the load's rate through the last drive, and a head whose load stopped before it ended fails: no records of the requests", () => {
  // With no records of its requests, the head's rate is not shown.
  const unread = writeRun({});
  rmSync(join(unread, "load", "measured", "requests.ndjson.gz"));
  expect(analyze(unread, "head").failures).toEqual([
    "load/measured/requests.ndjson.gz is missing, so the load's rate from the load span's start through the last lock-wait drive is not shown",
  ]);
});

/**
 * matchRunCase is the --match-run cases' base, with no lock-wait phase, the head's inputs, and
 * the flags that compare a head with that base. The base's window ends with its load span, 28.7 s
 * before the head's, whose drives run on; the head names the lock-wait phase's binaries, which the
 * base starts none of. A head is compared with its base's own analysis, so analyzed runs it first.
 */
function matchRunCase(analyzed = false) {
  const headInputs = {
    ...inputs,
    natsd_sha256: "a".repeat(64),
    listener_sha256: "b".repeat(64),
    oidc_issuer_sha256: "c".repeat(64),
  };
  const base = noPhaseBaseRun();
  if (analyzed) expect(analyze(base, "baseline").failures).toEqual([]);
  const flags = ["--production-io", PRODUCTION_IO, "--compared-run", base];
  return { headInputs, base, flags };
}

test("load span: --match-run accepts a head and base whose whole windows differ in length but whose cold phase, load span, rate and concurrency match: the base", () => {
  const { base } = matchRunCase();
  expect(analyze(base, "baseline").failures).toEqual([]);
});

test("load span: --match-run accepts a head and base whose whole windows differ in length but whose cold phase, load span, rate and concurrency match: the head", () => {
  const { headInputs, flags } = matchRunCase(true);
  const headDir = writeRun({ inputs: headInputs });
  const head = analyzeRaw(headDir, "head", flags);
  expect(head.failures).toEqual([]);
  expect(head.pressure.compared_run).toMatchObject({
    same: { "inputs.json": true, "resources.json": true, "postgres-settings.json": true },
    inputs_differ: [],
  });
});

test("load span: --match-run accepts a head and base whose whole windows differ in length but whose cold phase, load span, rate and concurrency match: --match-run's own comparison", () => {
  const { headInputs, base } = matchRunCase();
  const headDir = writeRun({ inputs: headInputs });
  // --match-run's own comparison, as the drive runs it before its setup.
  const match = (ours: string) =>
    Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "match-inputs",
      "--inputs",
      ours,
      "--compared",
      join(base, "inputs.json"),
    ]);
  const same = match(join(headDir, "inputs.json"));
  expect(same.exitCode).toBe(0);
  expect(same.stdout.toString()).toBe("");
  // A head whose cold phase, load span, rate or concurrency is not the base's does not match.
  for (const [change, key] of [
    [{ cold_s: 11 }, "cold_s"],
    [{ duration_s: 2 }, "duration_s"],
    [{ rates: { ...(inputs.rates as Record<string, number>), edit: 2 } }, "rates"],
    [{ concurrency: 8 }, "concurrency"],
  ] as const) {
    const path = join(work, `match-${runs++}.json`);
    writeFileSync(path, JSON.stringify({ ...headInputs, ...change }));
    const refused = match(path);
    expect(refused.exitCode).toBe(1);
    expect(refused.stdout.toString()).toStartWith(`${key}: `);
  }
});

test("load span: --match-run accepts a head and base whose whole windows differ in length but whose cold phase, load span, rate and concurrency match: a head of another cold phase", () => {
  const { headInputs, base, flags } = matchRunCase(true);
  const otherCold = analyzeRaw(writeRun({ inputs: { ...headInputs, cold_s: 11 } }), "head", flags);
  expect(otherCold.failures).toEqual([
    `inputs.json is not the compared base run's (${base}): cold_s differ`,
  ]);
});

test.each([
  ["reads 11 s after the load span's end", LOAD_END + 11 * S],
  ["reads before the load span's end", LOAD_END - 0.1 * S],
])(
  "load span: reads off the load span's end, a phase that starts inside the load span, or a missing read leave no load span: %s",
  (_, readUs) => {
    const off = analyze(writeRun({ loadSpanReadUs: readUs }), "head");
    expect(off.exit).toBe(1);
    expect(off.failures).toEqual([
      `the reads at the load span's end began at ${isoOf(readUs)}, not within 10 s after the load span's end (${isoOf(LOAD_END)})`,
      ...(readUs < LOAD_END
        ? ["no unique selected load-span read is at or after the end within its 5 s bound"]
        : []),
    ]);
  }
);

test("load span: reads off the load span's end, a phase that starts inside the load span, or a missing read leave no load span: a phase that starts inside it", () => {
  const inside = analyze(writeRun({ lockStartUs: LOAD_END - 0.5 * S }), "head");
  expect(inside.failures).toContainEqual(
    `the lock-wait phase started at ${isoOf(LOAD_END - 0.5 * S)}, before the load span ended at ${isoOf(LOAD_END)}, so the load span held drives that a base run without them does not`
  );
});

test.each(["statements-load-span-end.json", "cache-state-load-span-end.json"])(
  "load span: reads off the load span's end, a phase that starts inside the load span, or a missing read leave no load span: a missing %s",
  (file) => {
    const dir = writeRun({});
    rmSync(join(dir, file));
    const missing = analyze(dir, "baseline");
    expect(missing.exit).toBe(1);
    expect(missing.failures).toContainEqual(expect.stringContaining(`${file} is missing`));
  }
);

test("load span: analysis uses the selected later try and keeps the refused early snapshot", () => {
  const dir = writeRun({});
  const path = join(dir, "load-span-reads.ndjson");
  const initial = JSON.parse(readFileSync(path, "utf8"));
  for (const suffix of [".json", "-info.json"]) {
    writeFileSync(
      join(dir, `statements-load-span-end-try-2${suffix}`),
      readFileSync(join(dir, `statements-load-span-end${suffix}`))
    );
  }
  writeFileSync(
    join(dir, "cache-state-load-span-end-try-2.json"),
    readFileSync(join(dir, "cache-state-load-span-end.json"))
  );
  const refused = {
    ...initial,
    statements_us: initial.end_us - 236_000,
    status: "refused-before-end",
  };
  const firstInfo = JSON.parse(
    readFileSync(join(dir, "statements-load-span-end-try-1-info.json"), "utf8")
  );
  writeFileSync(
    join(dir, "statements-load-span-end-try-1-info.json"),
    JSON.stringify({ ...firstInfo, read_us: refused.statements_us })
  );
  const selected = { ...initial, attempt: 2, elapsed_ms: 20 };
  writeFileSync(path, `${JSON.stringify(refused)}\n${JSON.stringify(selected)}\n`);
  const result = analyze(dir, "head");
  expect(result.failures).toEqual([]);
  expect(result.phases.measured.load_span?.read_attempts).toEqual([refused, selected]);
});

for (const fault of ["missing", "before-end", "past-bound", "four-tries"] as const) {
  test(`load span: analysis refuses a ${fault} selection record`, () => {
    const dir = writeRun({});
    const path = join(dir, "load-span-reads.ndjson");
    const selected = JSON.parse(readFileSync(path, "utf8"));
    if (fault === "missing") unlinkSync(path);
    else {
      if (fault === "before-end") selected.statements_us = selected.end_us - 1;
      if (fault === "past-bound") selected.elapsed_ms = 5001;
      const records =
        fault === "four-tries"
          ? Array.from({ length: 4 }, (_, index) => ({
              ...selected,
              attempt: index + 1,
              status: index === 3 ? "selected" : "refused-before-end",
            }))
          : [selected];
      writeFileSync(path, records.map((record) => JSON.stringify(record)).join("\n"));
    }
    const result = analyze(dir, "head");
    expect(result.exit).toBe(1);
    expect(result.failures.some((line) => /load-span|load span/.test(line))).toBe(true);
  });
}

test("load span: inputs records whether the drive runs its lock-wait phase", () => {
  const zero = "0".repeat(64);
  const made = (...flags: string[]) =>
    Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "inputs",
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
      ...flags,
    ]);
  expect(JSON.parse(made().stdout.toString()).lock_wait_phase).toBe("drives");
  expect(JSON.parse(made("--lock-waits", "none").stdout.toString()).lock_wait_phase).toBe("none");
  const refused = made("--lock-waits", "some");
  expect(refused.exitCode).toBe(2);
  expect(refused.stderr.toString()).toContain("--lock-waits must be drives or none");
});

test("load span: st_load_span_reads reads pg_stat_statements and shared_buffers at the load span's end while the load runs on", () => {
  const stOut = join(work, `load-span-reads-${runs++}`);
  mkdirSync(join(stOut, "logs"), { recursive: true });
  // Each read records its arguments and its time; the load is a process that must outlast the span.
  const reads = (load: string, after: number) =>
    recipeShell(
      ["st_load_span_reads", "st_monotonic_ms"],
      `
set -euo pipefail
st_out=$1
printf '0' >"$st_out/clock.n"
st_now_us() {
  local now
  now=$(<"$st_out/clock.n")
  now=$((now + 1000000))
  printf '%s' "$now" >"$st_out/clock.n"
  printf '%s\\n' "$now"
}
st_die() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 1; }
st_statements() {
  st_statements_read_us=$(st_now_us)
  printf 'statements %s %s %s %s\\n' "$1" "$2" "$3" "$st_statements_read_us" >>"$st_out/reads.log"
  printf '[]\\n' >"$3"
  printf '{"read_us":%s}\\n' "$st_statements_read_us" >"\${3%.json}-info.json"
}
st_cache_state() {
  local now
  now=$(st_now_us)
  printf 'cache-state %s %s %s\\n' "$1" "$2" "$now" >>"$st_out/reads.log"
  printf '{"taken_us":%s}\\n' "$now" >"$st_out/cache-state-$2.json"
}
sleep ${load} &
load=$!
trap 'kill "$load" 2>/dev/null || true' EXIT
end_us=$(($(st_now_us) + ${after}))
load_span_read_us=""
st_load_span_reads "$end_us" stats admin st_run "$load"
kill -0 "$load"
printf 'end=%s read=%s\\n' "$end_us" "$load_span_read_us"`,
      [stOut],
      {}
    );
  const ran = reads("30", 1_500_000);
  expect(ran.exitCode).toBe(0);
  const [, end, read] = /end=(\d+) read=(\d+)/.exec(ran.stdout.toString()) ?? [];
  expect(Number(read)).toBeGreaterThanOrEqual(Number(end));
  const lines = readFileSync(join(stOut, "reads.log"), "utf8").trim().split("\n");
  expect(lines).toHaveLength(2);
  expect(lines[0]).toStartWith(
    `statements stats st_run ${stOut}/statements-load-span-end-try-1.json `
  );
  expect(lines[1]).toStartWith("cache-state admin load-span-end ");
  for (const line of lines)
    expect(Number(line.split(" ").at(-1))).toBeGreaterThanOrEqual(Number(end));
  // A load that exits before the span's end fails the drive, and nothing is read.
  rmSync(join(stOut, "reads.log"));
  const gone = reads("0.2", 3_000_000);
  expect(gone.exitCode).toBe(1);
  expect(gone.stderr.toString()).toContain(
    "short-transactions.sh: the measured load exited before the load span ended"
  );
  expect(existsSync(join(stOut, "reads.log"))).toBe(false);
}, 20_000);

for (const stepped of ["statements", "cache-state"] as const) {
  for (const outcome of ["recovers", "stays-behind", "three-tries"] as const) {
    test(`load span: a backwards clock during ${stepped} ${outcome}`, () => {
      const stOut = join(work, `load-span-step-${runs++}`);
      mkdirSync(join(stOut, "logs"), { recursive: true });
      const statementOffset = stepped === "statements" ? "500000" : "2100000";
      const tail =
        outcome === "recovers"
          ? "1100000 1100000 1100000"
          : outcome === "three-tries"
            ? `2000000 ${statementOffset} 500000 2000000 ${statementOffset} 500000`
            : "";
      const ran = recipeShell(
        ["st_load_span_reads", "st_monotonic_ms"],
        `
set -euo pipefail
st_out=$1
base=1797123352000000
clock=(0 2000000 ${statementOffset} 500000 ${tail})
printf '0' >"$st_out/clock.n"
st_now_us() {
  local i
  i=$(<"$st_out/clock.n")
  printf '%s' "$((i + 1))" >"$st_out/clock.n"
  printf '%s\\n' "$((base + \${clock[i]:-\${clock[-1]}}))"
}
st_die() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 1; }
st_statements() {
  st_statements_read_us=$(st_now_us)
  printf 'statements %s\\n' "$st_statements_read_us" >>"$st_out/reads.log"
  printf '[]\\n' >"$3"
  printf '{"read_us":%s}\\n' "$st_statements_read_us" >"\${3%.json}-info.json"
}
st_cache_state() {
  local now
  now=$(st_now_us)
  printf 'cache-state %s\\n' "$now" >>"$st_out/reads.log"
  printf '{"taken_us":%s}\\n' "$now" >"$st_out/cache-state-$2.json"
}
end_us=$(($(st_now_us) + 1000000))
load_span_read_us=""
st_load_span_reads "$end_us" stats admin st_run`,
        [stOut],
        {}
      );
      expect(ran.exitCode).toBe(outcome === "recovers" ? 0 : 1);
      const attemptsPath = join(stOut, "load-span-reads.ndjson");
      expect(existsSync(attemptsPath)).toBe(true);
      const attempts = readFileSync(attemptsPath, "utf8")
        .trim()
        .split("\n")
        .map((line) => JSON.parse(line));
      expect(attempts[0].status).toBe("refused-before-end");
      expect(attempts[0][stepped === "statements" ? "statements_us" : "cache_us"]).toBeLessThan(
        attempts[0].end_us
      );
      if (outcome === "recovers") {
        expect(attempts).toHaveLength(2);
        expect(attempts[1].status).toBe("selected");
        expect(attempts[1].elapsed_ms).toBeLessThanOrEqual(5000);
        expect(attempts[1].statements_us).toBeGreaterThanOrEqual(attempts[1].end_us);
        expect(attempts[1].cache_us).toBeGreaterThanOrEqual(attempts[1].end_us);
      } else {
        expect(attempts.some((attempt) => attempt.status === "selected")).toBe(false);
        expect(ran.stderr.toString()).toContain("no load-span boundary read reached its end");
        expect(attempts).toHaveLength(outcome === "three-tries" ? 3 : 1);
      }
    }, 20_000);
  }
}

test("load span: drive --lock-waits none takes none of the lock-wait phase's binaries or its bound, and goes on without them", () => {
  const root = join(work, `lock-waits-none-${runs++}`);
  const stubs = join(root, "stubs");
  mkdirSync(stubs, { recursive: true });
  // The commands the drive requires, last on PATH, so a host's own run first; none runs before
  // the refusals this reads.
  for (const name of [
    "bun",
    "cmp",
    "curl",
    "diff",
    "grep",
    "openssl",
    "psql",
    "python3",
    "sha256sum",
    "timeout",
  ]) {
    writeFileSync(join(stubs, name), "#!/bin/sh\nexit 1\n");
    chmodSync(join(stubs, name), 0o755);
  }
  const drive = (...flags: string[]) =>
    Bun.spawnSync(
      [
        "bash",
        join(import.meta.dir, "short-transactions.sh"),
        "drive",
        "--admin-dsn-env",
        "ST_LIMIT_ADMIN",
        "--app-dsn-env",
        "ST_LIMIT_APP",
        "--fixture-dir",
        root,
        "--database",
        "lock_waits_none_run",
        "--server-commit",
        "0".repeat(40),
        "--loadgen-binary",
        process.execPath,
        "--out",
        join(root, `out-${runs++}`),
        ...flags,
      ],
      { env: { ...process.env, PATH: `${process.env.PATH}:${stubs}` } }
    );
  for (const flags of [
    ["--lock-waits", "none", "--natsd-binary", process.execPath],
    ["--lock-waits", "none", "--lock-wait-limit", "600"],
  ]) {
    const refused = drive(...flags);
    expect(refused.stderr.toString()).toContain(
      "short-transactions.sh: --lock-waits none runs no lock-wait phase and takes no --natsd-binary, --listener-binary, --oidc-issuer-binary, --fixture-buckets-binary or --lock-wait-limit"
    );
    expect(refused.exitCode).toBe(2);
  }
  const other = drive("--lock-waits", "some");
  expect(other.stderr.toString()).toContain(
    "short-transactions.sh: --lock-waits must be drives or none"
  );
  expect(other.exitCode).toBe(2);
  // A drive with its phase, the default, needs the phase's binaries.
  expect(drive().stderr.toString()).toContain(
    "short-transactions.sh: drive needs --natsd-binary, --listener-binary, --oidc-issuer-binary and --fixture-buckets-binary"
  );
  // With none, the drive goes on to its next refusal: this directory holds no fixture.
  const none = drive("--lock-waits", "none");
  expect(none.stderr.toString()).toContain(
    "short-transactions.sh: --fixture-dir holds no fixture.json"
  );
  expect(none.exitCode).toBe(2);
});

test("review finding 2 (v18 review): a head that ran a meaning catalog generator its base did not is held to the base's 0.521 floor", () => {
  const warmed = analyze(
    writeRun({ indexAccesses: { read: 400, hit: 600 }, catalogGeneration: RAN_GENERATION }),
    "head"
  );
  expect(warmed.exit).toBe(1);
  expect(warmed.failures).toEqual([
    // The default compared base leaves no run.json, so its generation is unknown, not "did not run".
    "the head ran a meaning catalog generator against its database before the measured boot that the compared base is not shown to have run, which can warm the cache its window reads, so the load span and the whole measured window each need the base's floor of 0.521; it read 0.400 of embeddings_cosine's block accesses from outside the buffer cache over the load span and 0.400 over the whole measured window",
  ]);
  expect(warmed.pressure.meaning_catalog_floor).toMatchObject({
    binds: true,
    head: {
      recorded: true,
      ran: true,
      command_sha256: "a".repeat(64),
      blks_hit: 900,
      blks_read: 400,
    },
    compared_base: { recorded: false, ran: null, complete: false },
  });
  expect(warmed.pressure.cache_preparation).toMatchObject({
    prewarms: [],
    meaning_catalog_generation: { ran: true, catalog_sha256: "b".repeat(64) },
  });
  // At the floor the same head's window counts.
  const atFloor = analyze(
    writeRun({ indexAccesses: { read: 521, hit: 479 }, catalogGeneration: RAN_GENERATION }),
    "head"
  );
  expect(atFloor.failures).toEqual([]);
});

test("a head whose run records no generation is held to the floor; one that records none ran is not", () => {
  const unrecorded = analyze(
    writeRun({ indexAccesses: { read: 400, hit: 600 }, catalogGeneration: null }),
    "head"
  );
  expect(unrecorded.failures).toContainEqual(
    expect.stringMatching(
      /^the head's run records no meaning catalog generation, so it may have run one/
    )
  );
  expect(unrecorded.exit).toBe(1);
  const none = analyze(writeRun({ indexAccesses: { read: 400, hit: 600 } }), "head");
  expect(none.failures).toEqual([]);
  expect(none.pressure.meaning_catalog_floor).toMatchObject({ binds: false, head: { ran: false } });
});

test("review finding 1 (second v18 review): a generation record whose ran is missing is unknown and keeps the floor", () => {
  // The previous recipe's shape: a command, its status and times, and no ran field at all.
  const { ran: _ran, ...oldShape } = RAN_GENERATION;
  for (const record of [oldShape, { ...RAN_GENERATION, ran: "false" }]) {
    const result = analyze(
      writeRun({ indexAccesses: { read: 400, hit: 600 }, catalogGeneration: record }),
      "head"
    );
    expect(result.failures).toContainEqual(
      expect.stringMatching(
        /^the head's run records a meaning catalog generation whose ran is neither true nor false/
      )
    );
    expect(result.pressure.meaning_catalog_floor).toMatchObject({
      binds: true,
      head: { recorded: true, ran: null, complete: false },
    });
    expect(result.exit).toBe(1);
  }
});

test("a head and a base that ran the same generator command compare without the floor; another command is held to it", () => {
  const base = join(work, `generated-base-${runs++}`);
  writeBaseRun(base, inputs, RESOURCES);
  writeFileSync(
    join(base, "run.json"),
    JSON.stringify({ meaning_catalog_generation: RAN_GENERATION })
  );
  const flags = ["--production-io", PRODUCTION_IO, "--compared-run", base];
  const same = analyzeRaw(
    writeRun({ indexAccesses: { read: 400, hit: 600 }, catalogGeneration: RAN_GENERATION }),
    "head",
    flags
  );
  expect(same.failures).toEqual([]);
  const other = analyzeRaw(
    writeRun({
      indexAccesses: { read: 400, hit: 600 },
      catalogGeneration: { ...RAN_GENERATION, command_sha256: "d".repeat(64) },
    }),
    "head",
    flags
  );
  expect(other.failures).toContainEqual(
    expect.stringMatching(
      /^the head ran a meaning catalog generator .* floor of 0\.521; it read 0\.400/
    )
  );
});

test("review finding 2 (second v18 review): a failed base generator with the same command is no equal preparation", () => {
  const base = join(work, `failed-generator-base-${runs++}`);
  writeBaseRun(base, inputs, RESOURCES);
  const counts = { blks_hit: 10, blks_read: 5, other_client_backends: 0, taken_us: T0 + 40_000 };
  writeFileSync(
    join(base, "run.json"),
    JSON.stringify({
      meaning_catalog_generation: {
        ...RAN_GENERATION,
        status: 1,
        blocks_before: counts,
        blocks_after: { ...counts, taken_us: T0 + 110_000 },
      },
    })
  );
  const flags = ["--production-io", PRODUCTION_IO, "--compared-run", base];
  const failedBase = analyzeRaw(
    writeRun({ indexAccesses: { read: 400, hit: 600 }, catalogGeneration: RAN_GENERATION }),
    "head",
    flags
  );
  expect(failedBase.failures).toContainEqual(
    expect.stringMatching(
      /^the head ran a meaning catalog generator .* do not both hold a complete, successful run of the same command/
    )
  );
  expect(failedBase.pressure.meaning_catalog_floor).toMatchObject({
    binds: true,
    equal_preparation: false,
    head: { complete: true, blks_read: 400 },
    compared_base: { ran: true, complete: false, status: 1, blks_read: 0 },
  });
  expect(failedBase.exit).toBe(1);
  // A base that records explicitly that no generator ran is named as such.
  const notRun = join(work, `not-run-generator-base-${runs++}`);
  writeBaseRun(notRun, inputs, RESOURCES);
  writeFileSync(
    join(notRun, "run.json"),
    JSON.stringify({ meaning_catalog_generation: { ran: false } })
  );
  const notRunBase = analyzeRaw(
    writeRun({ indexAccesses: { read: 400, hit: 600 }, catalogGeneration: RAN_GENERATION }),
    "head",
    ["--production-io", PRODUCTION_IO, "--compared-run", notRun]
  );
  expect(notRunBase.failures).toContainEqual(
    expect.stringMatching(
      /^the head ran a meaning catalog generator against its database before the measured boot that the compared base did not run, which/
    )
  );
  expect(notRunBase.exit).toBe(1);
});

/**
 * comparedOnTestBinary analyzes a head at a 0.400 read share beside a base, both recording
 * RAN_GENERATION, the same wrapper by command_sha256, with the given test binary digests (none
 * where undefined), as a drive with --meaning-catalog-test records them.
 */
function comparedOnTestBinary(head: string | undefined, base: string | undefined) {
  const generation = (digest: string | undefined) =>
    digest === undefined ? RAN_GENERATION : { ...RAN_GENERATION, test_binary_sha256: digest };
  const dir = join(work, `test-binary-base-${runs++}`);
  writeBaseRun(dir, inputs, RESOURCES);
  writeFileSync(
    join(dir, "run.json"),
    JSON.stringify({ meaning_catalog_generation: generation(base) })
  );
  return analyzeRaw(
    writeRun({ indexAccesses: { read: 400, hit: 600 }, catalogGeneration: generation(head) }),
    "head",
    ["--production-io", PRODUCTION_IO, "--compared-run", dir]
  );
}

test("P3 (d9eed33b review): a head and a base whose wrapper ran the same test binary compare without the floor", () => {
  const same = comparedOnTestBinary("e".repeat(64), "e".repeat(64));
  expect(same.pressure.meaning_catalog_floor).toMatchObject({
    binds: false,
    equal_preparation: true,
  });
  expect(same.failures).toEqual([]);
});

test("P3 (d9eed33b review): the same wrapper running another test binary, or one arm's binary unrecorded, keeps the floor", () => {
  for (const [head, base] of [
    ["e".repeat(64), "f".repeat(64)],
    ["e".repeat(64), undefined],
    [undefined, "e".repeat(64)],
  ]) {
    const result = comparedOnTestBinary(head, base);
    expect(result.pressure.meaning_catalog_floor).toMatchObject({
      binds: true,
      equal_preparation: false,
    });
    expect(result.failures).toContainEqual(
      expect.stringMatching(
        /do not both hold a complete, successful run of the same command .* floor of 0\.521; it read 0\.400/
      )
    );
    expect(result.exit).toBe(1);
  }
});

test("the cluster's summed counts and WAL position around a generation are reported and decide nothing", () => {
  const observed = (hit: number, read: number, before: string, after: string) => ({
    ...RAN_GENERATION,
    blocks_before: {
      ...RAN_GENERATION.blocks_before,
      cluster_blks_hit: 1000,
      cluster_blks_read: 100,
      wal_lsn: before,
    },
    blocks_after: {
      ...RAN_GENERATION.blocks_after,
      cluster_blks_hit: 1000 + hit,
      cluster_blks_read: 100 + read,
      wal_lsn: after,
    },
  });
  const base = join(work, `cluster-base-${runs++}`);
  writeBaseRun(base, inputs, RESOURCES);
  writeFileSync(
    join(base, "run.json"),
    JSON.stringify({ meaning_catalog_generation: observed(5, 1, "0/1000000", "0/1000100") })
  );
  // The head's sums fall, as when storetest drops its clone before the after read, and its WAL
  // crosses a 4 GiB boundary; the floor is waived on equal preparation all the same.
  const result = analyzeRaw(
    writeRun({
      indexAccesses: { read: 400, hit: 600 },
      catalogGeneration: observed(-700, -50, "0/FFFFFF00", "1/00000100"),
    }),
    "head",
    ["--production-io", PRODUCTION_IO, "--compared-run", base]
  );
  expect(result.failures).toEqual([]);
  expect(result.pressure.meaning_catalog_floor).toMatchObject({
    binds: false,
    head: {
      complete: true,
      cluster_observation: { blks_hit_difference: -700, blks_read_difference: -50, wal_bytes: 512 },
    },
    compared_base: {
      cluster_observation: { blks_hit_difference: 5, blks_read_difference: 1, wal_bytes: 256 },
    },
  });
});

test("a fixture's embeddings_cosine under 2.58 times shared_buffers, or a run without track_io_timing, is no run: an index of exactly 2.58 times", () => {
  const exact = analyze(writeRun({ indexBytes: (8192 * 1000 * 258) / 100 }), "head");
  expect(exact.failures).toEqual([]);
});

test("a fixture's embeddings_cosine under 2.58 times shared_buffers, or a run without track_io_timing, is no run: a smaller index", () => {
  const small = analyze(writeRun({ indexBytes: 8192 * 2500 }), "head");
  expect(small.exit).toBe(1);
  expect(small.failures).toEqual([
    "embeddings_cosine is 20480000 bytes, 2.500 times shared_buffers (8192000 bytes), below the 2.58 production's index puts on its buffer cache",
  ]);
});

test("a fixture's embeddings_cosine under 2.58 times shared_buffers, or a run without track_io_timing, is no run: track_io_timing off", () => {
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

test("commit-drain settles only once the commit's calls stand still and nothing runs it for the whole quiet span", () => {
  const poll = (at_ms: number, calls: number, running = false): DrainPoll => ({
    at_ms,
    calls,
    running,
  });
  // A pass still commits its rows, one a statement.
  expect(drainSettled([poll(0, 10), poll(250, 11), poll(500, 12)], 1_000)).toBe(false);
  // The calls stood still for the span, but the last poll found a commit or a renewal running.
  expect(drainSettled([poll(0, 12), poll(600, 12), poll(1_200, 12, true)], 1_000)).toBe(false);
  // A claim renewal between two commits ran inside the span.
  expect(drainSettled([poll(0, 12), poll(500, 12, true), poll(1_200, 12)], 1_000)).toBe(false);
  // A commit landed after a gap shorter than the span.
  expect(drainSettled([poll(0, 12), poll(900, 12), poll(1_000, 13), poll(1_900, 13)], 1_000)).toBe(
    false
  );
  expect(drainSettled([poll(0, 12), poll(500, 12), poll(1_000, 12)], 1_000)).toBe(true);
  expect(drainSettled([poll(0, 12), poll(1_000, 13), poll(2_000, 13)], 1_000)).toBe(true);
  expect(drainSettled([], 1_000)).toBe(false);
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
        "--arm",
        "base",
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
  expect(whole.record.verdict).toBe(`every fill pass ran; ${BASE_MEANING}`);
  expect(whole.record.meaning_vectors).toEqual({ arm: "base", read: null, verdict: BASE_MEANING });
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
  // A boot that handed the search index build to the background owes its end too, and only then.
  const background = searchIndexLine(
    "search_items is too large to build the search indexes before serving; building them in the background while this process serves"
  );
  const builtThere = searchIndexLine(
    "built the search indexes in the background; a search of the present now reads them"
  );
  const built = await fills([...ran, background, builtThere], process.pid, 5);
  expect(built.exit).toBe(0);
  expect(built.record.verdict).toBe(
    `every fill pass ran and the background search index build ended; ${BASE_MEANING}`
  );
  expect(built.record.search_index_build).toEqual({ started: background, built: builtThere });
  const building = await fills([...ran, background], process.pid, 1);
  expect(building.exit).toBe(1);
  expect(building.record.verdict).toBe(
    "the background search index build had not ended within the 1 s bound"
  );
  const both = await fills([...ran.slice(0, 2), background], 2 ** 31 - 2, 5);
  expect(both.exit).toBe(1);
  expect(both.record.verdict).toBe(
    "the server exited before the pass of text-tree-fill ran and the background search index build ended"
  );
});

/** The base's verdict on main's meaning vectors, which it has none of. */
const BASE_MEANING = "the base has no meaning_vectors, so its partition pass settles at once";

test("A1: at the head the first boot waits for every project's meaning vector partition, records that no graph exists, and fails at once on a state production's after the roll is not; the base reads nothing", async () => {
  const read = (over: Partial<MeaningVectorsRead> = {}): MeaningVectorsRead => ({
    present: true,
    projects: 3,
    missing_count: 0,
    missing: [],
    partitions: 3,
    graphs: 0,
    fill: { done: false, paused: true, backup_ref: false },
    ...over,
  });
  expect(meaningVectorsVerdict("base", null)).toEqual({
    pending: null,
    problems: [],
    settled: BASE_MEANING,
  });
  expect(meaningVectorsVerdict("head", read())).toEqual({
    pending: null,
    problems: [],
    settled:
      "every one of 3 projects has its meaning vector partition attached, and no partition graph exists while the fill is paused",
  });
  // A project whose partition the boot's pass has not attached yet is waited for.
  expect(
    meaningVectorsVerdict("head", read({ missing_count: 2, missing: ["ALPHA", "BETA"] }))
  ).toMatchObject({
    pending: "2 of 3 projects' meaning vector partitions (ALPHA, BETA)",
    problems: [],
  });
  // A head with no meaning vectors, a fill not paused or resumed with a backup, or a graph built
  // fails at once: none of them is production's state after the roll.
  expect(meaningVectorsVerdict("head", read({ present: false })).problems).toEqual([
    "the head has no meaning_vectors table, so it is no build with main's meaning vectors (#9277)",
  ]);
  expect(
    meaningVectorsVerdict("head", read({ fill: { done: false, paused: false, backup_ref: true } }))
      .problems
  ).toEqual([
    "the meaning vector fill stands running with a backup_ref, where a counted run keeps production's state after the roll: the fill paused, not done, with no backup_ref",
  ]);
  expect(meaningVectorsVerdict("head", read({ fill: null })).problems).toEqual([
    "the head has no meaning_vectors_fill row",
  ]);
  expect(meaningVectorsVerdict("head", read({ graphs: 1 })).problems).toEqual([
    "1 meaning vector partitions hold a graph (<partition>_hnsw) while the fill is paused, which production's state after the roll holds none of",
  ]);
  // The head reads its meaning vectors from the run's copy, so it cannot run without it.
  const refused = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "fills",
    "--log",
    join(work, "no-boot1.log"),
    "--pid",
    String(process.pid),
    "--limit-s",
    "1",
    "--arm",
    "head",
    "--out",
    join(work, "no-fills.json"),
  ]);
  expect(refused.exitCode).not.toBe(0);
  expect(refused.stderr.toString()).toContain(
    "--arm head needs --database-env: the head reads its meaning vectors"
  );
});

/** searchIndexLine is one of the server's lines about its search index build, as its log writes it. */
function searchIndexLine(message: string): string {
  return `time=2026-12-11T22:30:01.204Z level=INFO msg="dispatch: ${message}" search_items_bytes=3840000000`;
}

test("a background search index build is owed from the line that starts it to the line that ends it", () => {
  const failedRead = searchIndexLine(
    "reading whether the search indexes are built failed; building them in the background"
  );
  const elsewhere = searchIndexLine(
    "another process built the search indexes; this one builds none"
  );
  // A boot that built them before serving, and the end of a build no line started, owe nothing.
  expect(
    searchIndexBuildState(
      [searchIndexLine("built the search indexes before serving"), elsewhere].join("\n")
    )
  ).toEqual({ started: null, built: null });
  // A failed try is not the end: the build tries again, and another process's build ends it.
  const failed = searchIndexLine(
    "the background build of the search indexes failed; trying again later"
  );
  expect(searchIndexBuildState([failedRead, failed].join("\n"))).toEqual({
    started: failedRead,
    built: null,
  });
  expect(searchIndexBuildState([failedRead, failed, elsewhere].join("\n"))).toEqual({
    started: failedRead,
    built: elsewhere,
  });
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
/**
 * An embedding commit of the old server, open from 4.7 s before the stop and still seen by a sample
 * between the stop request (COLD_STOP) and the old postmaster's exit (COLD_STOPPED): the shutdown
 * ended it by that exit. Placed at the first sample after the start instead, it would span the new
 * postmaster's start and take more than 5 s.
 */
const SHUTDOWN_ENDED_COMMIT: Tx = {
  pid: 704,
  vxid: "8/4",
  from: COLD_STOP - 4.7 * S,
  to: COLD_STOP + 0.05 * S,
  query: COMMIT,
};

/** analyzeCold runs a cold case's analysis as cold-case runs it, beside production's pair. */
function analyzeCold(dir: string, expectation: "head" | "control", ...flags: string[]): Analysis {
  return analyzeRaw(dir, expectation, [
    "--production-io",
    PRODUCTION_IO,
    ...(expectation === "head" ? ["--compared-run", BASE_RUN] : []),
    ...flags,
  ]);
}

test("a cold case's head passes past its outage: the stop's gap, the sampler's errors and the transaction it ended count against nothing", () => {
  for (const kind of ["restart", "failover"] as const) {
    const result = analyzeCold(
      writeRun({
        coldCase: {
          case: kind,
          requests: [
            {
              kind: "edit",
              sent_us: COLD_STOP + 0.1 * S,
              end_us: COLD_STOP + 0.2 * S,
              status: 503,
            },
          ],
          sampledUntil: COLD_STOP + 0.05 * S,
        },
        transactions: [KILLED_COMMIT, SHUTDOWN_ENDED_COMMIT],
      }),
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

/** The new postmaster's start after a cold case's event: 2026-12-12T09:56:16.735851Z. */
const POSTMASTER_START_US = 1_797_069_376_735_851;

/**
 * COLD_WINDOW_SHELL runs st_cold_window for the case $6 as st_drive calls it, with stand-ins for
 * PostgreSQL, the server, the stub embedder and short-transactions.ts's load, commit drain and
 * priming; get and manifest are short-transactions.ts's own ($3, run by $7). PostgreSQL's new
 * start is $5, read from pg_postmaster_start_time() for restart and from the recovery snapshot for
 * failover; the restart's admission writes its client release to restart-admission.json. R3's
 * reader is $4. The
 * stub embedder is no process, so its pause and resumption (kill -STOP and -CONT)
 * do nothing: in a gVisor pod, stopping a process of the test's own process group hangs the whole
 * group up (SIGHUP), the test runner with it.
 * The load opens its request stream in the directory --out names, as runLoad does, making none,
 * and writes each directory it opened to opened; it runs until its setup stop (a failover's
 * pre-crash load) or PostgreSQL's stop (a restart's measured load), and a pre-crash load refuses at
 * once where ST_TEST_SETUP_FAILS is set. ST_TEST_EVENT_AT is --event-at-s, 0 by default.
 */
const COLD_WINDOW_SHELL = `
set -euo pipefail
root=$1 st_out=$2 st_ts=$3 r3=$4 postmaster_us=$5 st_case=$6 st_bun=$7
st_work="$root/work" st_case_dir="$root/case" st_case_pgbin="$root/pgbin"
st_postgres_data="$root/case/data"
st_event_at=\${ST_TEST_EVENT_AT:-0} st_drain_quiet_ms=1 st_drain_limit_s=1 st_tail_s=0 st_settle_s=0 st_reconnect_limit=1
st_load_pid="" st_stub_pid="" st_stub_paused="" st_barrier_state=""
admin_conninfo=admin stats_conninfo=stats st_conninfo=app database=st_run cold_s=1
baseline_url=http://127.0.0.1:9 baseline_pid=$$ baseline_token=token fixture_json="$root/fixture.json"
declare -A st_log_names=()
trap 'kill -KILL $st_load_pid 2>/dev/null || true' EXIT
kill() {
  case "$1" in
    -STOP | -CONT) ;;
    *) builtin kill "$@" ;;
  esac
}
st_log() { :; }
st_refuse() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 2; }
st_die() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 1; }
for stub in st_cache_state st_reboot st_psql st_stop_samplers baseline_stop_server \\
  st_copy_server_logs st_rollback_rows st_evidence_boot st_timer_mark st_spans_wait; do
  eval "$stub() { :; }"
done
st_statements() { st_statements_read_us="$(date +%s%6N)"; }
st_now_us() { date +%s%6N; }
curl() { printf '%s\\n' '{"db":true}'; }
st_admin_psql() {
  case "$*" in
    *pg_postmaster_start_time*) printf '%s\\n' "$postmaster_us" ;;
    *pg_current_logfile*) printf '\\n' ;;
    *) printf '1\\n' ;;
  esac
}
st_pg() {
  case "$1" in
    ctl) [[ " $* " != *" stop "* ]] || : >"$root/stopped" ;;
    barrier)
      if [[ " $* " == *" --kind restart "* ]]; then
        [[ " $* " != *" --action admit "* ]] ||
          printf '{"client_release_us":%s}\\n' "$((postmaster_us + 3000))" >"$st_out/restart-admission.json"
      else
        printf '{"postmaster_start_us":%s,"recovery_ready_us":%s,"statements_started_us":%s,"client_release_us":%s}\\n' \\
          "$postmaster_us" "$((postmaster_us + 1000))" "$((postmaster_us + 2000))" "$((postmaster_us + 3000))" \\
          >"$st_out/recovery-snapshot.json"
      fi
      ;;
  esac
}
stand_in_load() {
  local out="" until="$root/stopped" waited=0 start_us
  while [[ $# -gt 0 ]]; do
    case "$1" in
      --out) out=$2; shift 2 ;;
      --setup-stop) until=$2; shift 2 ;;
      *) shift ;;
    esac
  done
  start_us="$(date +%s%6N)"
  : >"$out/requests.ndjson.gz" || return 1
  printf '%s\\n' "$out" >>"$root/opened"
  if [[ "$out" == */load/setup && -n "\${ST_TEST_SETUP_FAILS:-}" ]]; then
    printf 'stub load: %s refused\\n' "$out" >&2
    return 1
  fi
  [[ "$out" != */load/cold ]] || until=""
  while [[ -n "$until" && ! -e "$until" ]]; do
    ((waited++ < 200)) || return 1
    sleep 0.05
  done
  printf '{"load_start_us":%s,"load_end_us":%s}\\n' "$start_us" "$(date +%s%6N)" >"$out/summary.json"
}
bun() {
  case "$2" in
    get | manifest) "$st_bun" "$@" ;;
    load) shift 2; stand_in_load "$@" ;;
    prime | commit-drain) ;;
    *) return 1 ;;
  esac
}
st_cold_window
`;

/**
 * coldWindow runs COLD_WINDOW_SHELL for a case in a directory of its own, with the directories
 * st_drive makes (logs, load/cold and load/measured) and no load/setup, and answers its process,
 * its output directory, each load directory the load opened and each call of R3's reader, its
 * arguments on one line.
 */
function coldWindow(kind: "restart" | "failover", env: Record<string, string> = {}) {
  const root = join(work, `cold-window-${runs++}`);
  const out = join(root, "out");
  for (const dir of ["logs", "load/cold", "load/measured"]) {
    mkdirSync(join(out, dir), { recursive: true });
  }
  mkdirSync(join(root, "work"), { recursive: true });
  mkdirSync(join(root, "case", "data"), { recursive: true });
  writeFileSync(join(root, "work", "stub-embed.log"), "");
  writeFileSync(
    join(out, "logs", "measured.log"),
    'time=2026-12-12T09:55:00.000000Z level=INFO msg="dispatch: transaction observer started"\n'
  );
  const reader = join(root, "reader.sh");
  writeFileSync(
    reader,
    `#!/bin/sh\nprintf '%s\\n' "$*" >>"${join(root, "r3-calls.txt")}"\nprintf '%s\\n' '{}'\n`
  );
  chmodSync(reader, 0o755);
  const ran = recipeShell(
    [
      "st_cold_window",
      "st_restart_settings",
      "st_rfc3339_us",
      "st_r3_drive_readings",
      "st_r3_reading",
      "st_stop_pid",
    ],
    COLD_WINDOW_SHELL,
    [root, out, SCRIPT, reader, String(POSTMASTER_START_US), kind, process.execPath],
    env
  );
  const [opened = [], r3Calls = []] = ["opened", "r3-calls.txt"].map((name) =>
    existsSync(join(root, name))
      ? readFileSync(join(root, name), "utf8")
          .split("\n")
          .filter((line) => line !== "")
      : []
  );
  return { ran, out, opened, r3Calls };
}

test("cold-case failover makes load/setup before its pre-crash load opens its request stream there, and names that load's own log when it ends early", () => {
  const failover = coldWindow("failover");
  expect(failover.ran.stderr.toString()).toBe("");
  expect(failover.ran.exitCode).toBe(0);
  expect(failover.opened).toEqual(
    ["cold", "setup", "measured"].map((phase) => join(failover.out, "load", phase))
  );
  for (const file of ["requests.ndjson.gz", "summary.json"])
    expect(existsSync(join(failover.out, "load", "setup", file))).toBe(true);
  // A restart's pre-event load is its measured load, and it makes no load/setup.
  const restart = coldWindow("restart");
  expect(restart.ran.stderr.toString()).toBe("");
  expect(restart.ran.exitCode).toBe(0);
  expect(restart.opened).toEqual(
    ["cold", "measured"].map((phase) => join(restart.out, "load", phase))
  );
  expect(existsSync(join(restart.out, "load", "setup"))).toBe(false);
  // A pre-crash load that ends before the stop is reported with the lines of its own log.
  const refused = coldWindow("failover", { ST_TEST_SETUP_FAILS: "1", ST_TEST_EVENT_AT: "1" });
  expect(refused.ran.stderr.toString()).toBe(
    `short-transactions.sh: the pre-event load ended before the stop (logs/load-setup.log): stub load: ${join(refused.out, "load", "setup")} refused\n`
  );
  expect(refused.ran.exitCode).toBe(1);
});

test("R3's reading after a cold case's event starts at the new postmaster's start to the microsecond, not at its whole second", () => {
  for (const kind of ["restart", "failover"] as const) {
    const { ran, r3Calls } = coldWindow(kind);
    expect(ran.stderr.toString()).toBe("");
    expect(ran.exitCode).toBe(0);
    // r3-cold.json's and r3-cold.txt's runs, then r3.json's and r3.txt's.
    expect(r3Calls).toHaveLength(4);
    for (const call of r3Calls.slice(2)) {
      expect(/ --from (\S+) /.exec(call)?.[1]).toBe("2026-12-12T09:56:16.735851Z");
      // It ends at the window's close (the load's end then the tail) to the microsecond too.
      expect(/ --to (\S+) /.exec(call)?.[1]).toMatch(/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6}Z$/);
    }
    // The cold reading still runs through the stop to the second after that start.
    for (const call of r3Calls.slice(0, 2))
      expect(/ --to (\S+) /.exec(call)?.[1]).toBe("2026-12-12T09:56:17Z");
  }
});

test("R3 judges a drive's measured window to its exact close, the later of the load's and the lock-wait phase's end then the tail, to the microsecond, and reads a diagnostic's cases from that same close", () => {
  const root = join(work, `drive-r3-${runs++}`);
  mkdirSync(join(root, "logs"), { recursive: true });
  writeFileSync(
    join(root, "logs", "measured.log"),
    'time=2026-12-14T05:00:00.000000Z level=INFO msg="dispatch: transaction observer started"\n'
  );
  const record = join(root, "record");
  const loadStartUs = Date.parse("2026-12-14T05:05:00Z") * 1000;
  const loadEndUs = loadStartUs + 720_250_000;
  const lockEndUs = loadEndUs + 3_123_456;
  const postWindowEndUs = lockEndUs + 900_654_321;
  const iso = (us: number) =>
    `${new Date(Math.floor(us / 1e6) * 1000).toISOString().slice(0, 19)}.${String(us % 1e6).padStart(6, "0")}Z`;
  const drive = (postEnd: string) => {
    writeFileSync(record, "");
    const ran = recipeShell(
      ["st_drive_r3_readings", "st_rfc3339_us"],
      String.raw`
r3=reader st_out=$ST_ROOT window_start=$((LOAD_START - 60000000)) load_start_us=$LOAD_START
load_end_us=$LOAD_END lock_end_us=$LOCK_END st_tail_s=5 post_window_end_us=$POST_END
st_die() { printf 'died: %s\n' "$*" >&2; exit 1; }
st_r3_drive_readings() { printf '%s\n' "$@" >"$ST_RECORD"; }
st_drive_r3_readings
`,
      [],
      {
        ST_ROOT: root,
        ST_RECORD: record,
        LOAD_START: String(loadStartUs),
        LOAD_END: String(loadEndUs),
        LOCK_END: String(lockEndUs),
        POST_END: postEnd,
      }
    );
    expect(ran.stderr.toString()).toBe("");
    expect(ran.exitCode).toBe(0);
    return readFileSync(record, "utf8").split("\n").slice(0, -1);
  };
  const close = iso(lockEndUs + 5_000_000);
  expect(close).toBe("2026-12-14T05:17:08.373456Z");
  expect(drive(String(postWindowEndUs))).toEqual([
    "reader",
    "2026-12-14T05:00:00.000000Z",
    "2026-12-14T05:05:01Z",
    "2026-12-14T05:05:00Z",
    close,
    close,
    iso(postWindowEndUs),
  ]);
  // A drive with no cases after its window reads none.
  expect(drive("").at(-1)).toBe("");
});

test("a cold case on storage faster per block read than production's does not pass", () => {
  // 30 blocks read in 10 ms after the start: 0.333 ms a block, below production's 0.687. The
  // failover case's pair ends after the tail (statements.json), and here the load's end reads alike.
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "failover" },
      statements: wholeWith(commitRow(3, 6, 40, 15)),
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

test("review finding 3 (v18 review): the failover pair ends at the judged window's end, so tail commits count; restart keeps the load's end", () => {
  // At the load's end 10 blocks were read in 15 ms (1.5 ms a block, slower than production's
  // 0.687); the commits that drain in the tail read 90 blocks more in 20 ms, so the whole window
  // from the new postmaster's start reads 100 blocks in 35 ms, 0.35 ms a block: faster.
  const tail: Case = {
    measuredEndStatements: wholeWith(commitRow(2, 4, 20, 20)),
    statements: wholeWith(commitRow(4, 8, 110, 40)),
  };
  const failover = analyzeCold(writeRun({ ...tail, coldCase: { case: "failover" } }), "head");
  expect(failover.pressure.time_per_block_read.measured_window).toMatchObject({
    valid: true,
    ms_per_block_read: 0.35,
  });
  expect(failover.cold_case).toMatchObject({ storage: { valid: true, storage: "faster" } });
  expect(failover.failures).toContainEqual(
    expect.stringMatching(/^the drive's storage is faster per block read than production's/)
  );
  expect(failover.exit).toBe(1);
  const restart = analyzeCold(writeRun({ ...tail, coldCase: { case: "restart" } }), "head");
  expect(restart.pressure.time_per_block_read.measured_window).toMatchObject({
    valid: true,
    ms_per_block_read: 1.5,
  });
  expect(restart.cold_case).toMatchObject({ storage: { valid: true, storage: "slower" } });
});

test("a control that does not reproduce the cold long transaction is reported, never passed: a control with no long transaction", () => {
  const missed = analyzeCold(writeRun({ coldCase: { case: "restart" } }), "control");
  expect(missed.verdict).toBe("not reproduced");
  expect(missed.exit).toBe(1);
  expect(missed.cold_case).toMatchObject({ reproduced: false, cold_long_transactions: [] });
  expect(missed.failures).toContainEqual(
    expect.stringMatching(/^the control did not reproduce the cold long transaction/)
  );
});

test("a control that does not reproduce the cold long transaction is reported, never passed: the positive control", () => {
  // The positive control: the same case with the long commit reproduces.
  const shown = analyzeCold(
    writeRun({ coldCase: { case: "restart" }, transactions: [COLD_LONG_COMMIT] }),
    "control"
  );
  expect(shown.verdict).toBe("reproduced");
  expect(shown.exit).toBe(0);
  expect(shown.cold_case).toMatchObject({ reproduced: true });
});

test("a control that does not reproduce the cold long transaction is reported, never passed: a drive's run", () => {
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

test("v21 pair: a cold control with a proven hidden start entry still reproduces", () => {
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "restart", beforeStopStatements: [] },
      measuredStartStatements: [],
      transactions: [COLD_LONG_COMMIT],
    }),
    "control"
  );
  expect(result.failures).toEqual([]);
  expect(result.verdict).toBe("reproduced");
  expect(result.exit).toBe(0);
  expect(result.pressure.time_per_block_read.measured_window).toMatchObject({
    valid: true,
    hidden_start_entry: {
      rule: "Verification v21",
      start_read_us: COLD_LOAD_END,
      start_read_source: "run.json cold_load_end_us",
    },
  });
});

test.each([
  [
    "an invalid statement pair",
    {
      measuredStartStatements: [],
      // A hidden start entry can pair under v21, but an absent end entry never can.
      measuredEndStatements: [],
      coldCase: { case: "restart" as const, beforeStopStatements: [] },
    },
    /^the measured window has no valid pair of reads of the embedding commit's statement/,
  ],
  [
    // R3's coverage records no longer void a control: the database's timer proves coverage, and
    // a control with no record of the role setting stands on nothing.
    "no record of the role setting",
    { timer: { role: null }, coldCase: { case: "restart" as const } },
    /^the database's timer: role-timer\.json is missing/,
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
    "a write-back and hint not applied",
    { case: "failover", residency: { ...RESIDENCY, applied: false } },
    /records no page-cache write-back and hint applied/,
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
    { case: "failover", embedderResumedUs: COLD_START + 0.005 * S },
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

test("a missing entry of the window's first read leaves no pair when its later stats_since does not precede the start bound", () => {
  // After a crash that lost the entry and no priming: the end read's stats_since is later than
  // the recorded start bound, so v21 cannot prove it was hidden there with zero counters.
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "failover", beforeStopStatements: [] },
      measuredStartStatements: [],
      statements: wholeWith({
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
  expect(result.pressure.time_per_block_read.measured_window.problems).toEqual([
    `entry 2/10/5/true's stats_since 2027-01-15 08:00:11.300000+00 is not earlier than the read at the measured window's start (statements-measured-start.json) (${COLD_LOAD_END} us), so its absent entry cannot stand for zero counters`,
  ]);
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

/** logTime is a time as PostgreSQL's log line prefix writes it (%m): to the millisecond, in UTC. */
function logTime(us: number): string {
  return isoOf(us).replace("T", " ").replace("Z", " UTC");
}

/** The postmaster's log line of its receipt of a stop, with postgres-start's prefix. */
function stopReceivedLine(us: number, mode: "fast" | "immediate"): string {
  return `${logTime(us)} [5532] @  xid=0 LOG:  received ${mode} shutdown request`;
}

/** A backend's log line of its end by a fast stop, with postgres-start's prefix. */
function backendEndedLine(us: number, pid: number): string {
  return `${logTime(us)} [${pid}] dispatch@st_run dispatch-rooms xid=0 FATAL:  terminating connection due to administrator command`;
}

/** PostgreSQL's receipt of a restart's stop, 757 ms before the recipe read stop_us. */
const STOP_RECEIVED = COLD_STOP - 757_000;

/**
 * stopReceiptCase is the outage-receipt cases' analysis of a restart control by its server log,
 * and the log's lines that start no outage. From the receipt on, the server refused the samplers:
 * the activity sampler took no sample and each of the clock sampler's queries failed, until the new
 * start. A receipt of an earlier stop, before the window, and the stop's other lines start no
 * outage.
 */
function stopReceiptCase() {
  const shuttingDown = "FATAL: the database system is shutting down (SQLSTATE 57P03)";
  const clockErrors = Array.from({ length: 14 }, (_, n) => {
    const at = STOP_RECEIVED + (n + 1) * 50_000;
    const paced: TestPaced = [at, at, at + 1, at + 20_000];
    return { t_us: at + 20_000, paced, message: shuttingDown };
  });
  const run = (serverLog: readonly string[]) =>
    analyzeCold(
      writeRun({
        coldCase: { case: "restart", sampledUntil: STOP_RECEIVED, serverLog },
        clock: { gaps: [{ from: STOP_RECEIVED, to: COLD_STOP + 10_000 }], errors: clockErrors },
        transactions: [COLD_LONG_COMMIT],
      }),
      "control"
    );
  const earlier = stopReceivedLine(WINDOW_START - 60 * S, "fast");
  const ended = [
    `${logTime(STOP_RECEIVED + 9_000)} [5532] @  xid=0 LOG:  aborting any active transactions`,
    backendEndedLine(STOP_RECEIVED + 9_000, 24403),
  ];
  return { run, earlier, ended };
}

test("a cold case's outage starts at PostgreSQL's own receipt of the stop where its log records one before stop_us: a receipt before stop_us", () => {
  const { run, earlier, ended } = stopReceiptCase();
  const received = run([earlier, stopReceivedLine(STOP_RECEIVED, "fast"), ...ended]);
  expect(received.failures).toEqual([]);
  expect(received.verdict).toBe("reproduced");
  expect(received.samples.max_gap_ms).toBeLessThanOrEqual(100);
  expect(received.cold_case).toMatchObject({
    outage: {
      stop: isoOf(COLD_STOP),
      stop_received: isoOf(STOP_RECEIVED),
      outage_start: isoOf(STOP_RECEIVED),
    },
  });
  expect(received.notes).toContainEqual(
    `PostgreSQL's log records its receipt of the stop at ${isoOf(STOP_RECEIVED)}, 757 ms before stop_us (${isoOf(COLD_STOP)}): the outage starts at the receipt`
  );
});

test("a cold case's outage starts at PostgreSQL's own receipt of the stop where its log records one before stop_us: no receipt", () => {
  const { run, earlier, ended } = stopReceiptCase();
  // Without the receipt, stop_us starts the outage: the clock sampler's failures, the activity
  // sampler's errors and both samplers' gaps from the receipt to stop_us count against the run.
  const unreceived = run([earlier, ...ended]);
  expect(unreceived.failures).toEqual([
    expect.stringMatching(
      /^the clock sampler failed 14 times outside the deliberate PostgreSQL outage: /
    ),
    "activity sampler: coverage gap exceeds 100 ms beside the deliberate PostgreSQL outage",
    "clock sampler: coverage gap exceeds 100 ms beside the deliberate PostgreSQL outage",
  ]);
  // The activity sampler's errors are noted: the samples prove no length (the database's timer does).
  expect(unreceived.notes).toContain("the sampler failed 15 times inside the window");
  expect(unreceived.samples.max_gap_ms).toBeGreaterThan(700);
  expect(unreceived.cold_case).toMatchObject({
    outage: { stop_received: null, outage_start: isoOf(COLD_STOP) },
  });
});

test("a cold case's outage starts at PostgreSQL's own receipt of the stop where its log records one before stop_us: a receipt after stop_us", () => {
  const { run, earlier, ended } = stopReceiptCase();
  // A receipt after stop_us leaves stop_us the start: the failures before it stand, and the
  // activity sampler's error between stop_us and the receipt is still the outage's.
  const unreceived = run([earlier, ...ended]);
  const late = run([earlier, stopReceivedLine(COLD_STOP + 90_000, "fast")]);
  expect(late.failures).toEqual(unreceived.failures);
  expect(late.cold_case).toMatchObject({
    outage: { stop_received: isoOf(COLD_STOP + 90_000), outage_start: isoOf(COLD_STOP) },
  });
  expect(late.notes).not.toContainEqual(expect.stringMatching(/receipt of the stop/));
});

/** Each sampler's first answer after a restart: 130 ms after ready, 40 ms after the release. */
const RESTART_FIRST_ANSWER = RESTART_RELEASE + 0.04 * S;

/** An application transaction after a restart's release, on a backend that started after it. */
const RESTART_CLIENT: Tx = {
  pid: 2912,
  vxid: "29/12",
  from: COLD_START + 0.25 * S,
  to: COLD_START + 0.5 * S,
  query: "select 1 from issues where key = $1",
  backendStart: RESTART_RELEASE + 0.005 * S,
};

/**
 * restartAdmitted analyses a restart's head whose samplers first answer at RESTART_FIRST_ANSWER,
 * with its admission record changed by admission, or none where admission is undefined.
 */
function restartAdmitted(
  admission: ((admission: RestartAdmission) => void) | undefined,
  client: Tx = RESTART_CLIENT
): Analysis {
  return analyzeCold(
    writeRun({
      coldCase: {
        case: "restart",
        readyUs: RESTART_READY,
        firstAnswerUs: RESTART_FIRST_ANSWER,
        restartAdmission: admission,
      },
      transactions: [client],
    }),
    "head"
  );
}

test("a restart whose admission barrier holds judges its start side from the release, and one without the record from ready_us", () => {
  // The barrier refused the samplers as it refused every client, so each first answered 130 ms
  // after ready_us and 40 ms after the release, and the client's backend started after it.
  const admitted = restartAdmitted(() => {});
  expect(admitted.failures).toEqual([]);
  expect(admitted.verdict).toBe("pass");
  expect(admitted.exit).toBe(0);
  expect(admitted.cold_case).toMatchObject({
    incomplete: [],
    admission: {
      record: "restart-admission.json",
      start_side_from: "client_release_us",
      session_connected: isoOf(RESTART_READY + 0.01 * S),
      ready_to_session_ms: 10,
      release: isoOf(RESTART_RELEASE),
      ready_to_release_ms: 90,
      first_answers: ["activity sampler", "clock sampler", "lock sampler"].map((sampler) => ({
        sampler,
        answered: isoOf(RESTART_FIRST_ANSWER),
        after_ready_ms: 130,
        after_release_ms: 40,
      })),
      problems: [],
    },
  });
  // The same run as a restart without an admission barrier records it: no record, so the start
  // side is judged from ready_us, and the samplers' first answers are 130 ms after it.
  const unadmitted = restartAdmitted(undefined);
  expect(unadmitted.exit).toBe(1);
  for (const sampler of ["activity sampler", "clock sampler"])
    expect(unadmitted.failures).toContainEqual(
      `${sampler}: coverage gap exceeds 100 ms beside the deliberate PostgreSQL outage`
    );
  expect(unadmitted.cold_case).toMatchObject({
    incomplete: [],
    admission: { record: null, start_side_from: "ready_us", ready_to_release_ms: null },
  });
});

for (const [name, change, problem, client] of [
  [
    "records a connected application-login probe",
    (admission: RestartAdmission) => {
      admission.probes[1] = {
        login: "application",
        role: "dispatch",
        blocked: false,
        code: "connected",
      };
    },
    "the application login (dispatch) was not refused with 28000 or 28P01 while the restart's barrier held: connected",
    RESTART_CLIENT,
  ],
  [
    "records a client release other than run.json's",
    (admission: RestartAdmission) => {
      admission.client_release_us = RESTART_RELEASE + 0.005 * S;
    },
    `restart-admission.json records the client release at ${isoOf(RESTART_RELEASE + 0.005 * S)}, not run.json's client_release_us ${isoOf(RESTART_RELEASE)}`,
    RESTART_CLIENT,
  ],
  [
    "lets an application backend in before its release",
    () => {},
    `backend pid ${RESTART_CLIENT.pid}, which the samples show after the start, started at ${isoOf(COLD_START + 0.05 * S)}, before the client release at ${isoOf(RESTART_RELEASE)}: the restart's barrier let it in early`,
    { ...RESTART_CLIENT, backendStart: COLD_START + 0.05 * S },
  ],
  [
    "reads a block counter of embeddings_cosine that grew between its two readings",
    (admission: RestartAdmission) => {
      const cosine = admission.statio_last.indexes[0];
      if (cosine !== undefined) cosine.idx_blks_read += 1;
    },
    "embeddings' block counters changed between the admission session's first and last readings, so its blocks were read before the release: embeddings_cosine idx_blks_read from 500 to 501",
    RESTART_CLIENT,
  ],
] as const) {
  test(`a restart's admission that ${name} leaves the case incomplete, judged from ready_us`, () => {
    const result = restartAdmitted(change, client);
    expect(result.verdict).toBe("incomplete");
    expect(result.exit).toBe(1);
    expect(result.cold_case).toMatchObject({
      incomplete: [problem],
      admission: { start_side_from: "ready_us", problems: [problem] },
    });
    expect(result.failures).toContainEqual(
      "activity sampler: coverage gap exceeds 100 ms beside the deliberate PostgreSQL outage"
    );
  });
}

test("a cold case lists apart an R3 coverage record of the old postmaster that the stop ended within 5 s", () => {
  // The record's candidate began 4.95 s before PostgreSQL's log ended its backend, and 5.041 s
  // before the old postmaster's exit (stopped_us). R3 writes From to the nanosecond.
  const endedUs = COLD_STOP + 9_000;
  const coverage = (pid: number, fromUs: number) => ({
    Kind: "coverage",
    Reason: "unresolved",
    PID: pid,
    From: isoOf(fromUs).replace("Z", "000412Z"),
    Tx: "",
    Path: "dispatch/api.(*server).begin server.go:2736 < dispatch/api.(*server).applyEdits",
  });
  const old = coverage(811, endedUs - 4_950_000);
  // A candidate that began once the new start admitted clients (ready_us) is none of the old
  // postmaster's.
  const after = coverage(812, COLD_START + 100_000);
  const run = (serverLog: readonly string[]) =>
    analyzeCold(
      writeRun({
        coldCase: { case: "restart", serverLog },
        transactions: [COLD_LONG_COMMIT],
        r3: { Coverage: [old, after] },
        r3Cold: { Coverage: [old] },
      }),
      "control"
    );
  const received = stopReceivedLine(COLD_STOP + 5_000, "fast");
  const ended = run([received, backendEndedLine(endedUs, 811)]);
  // R3's coverage records fail nothing now (the database's timer proves coverage); the reading
  // still lists apart what only the stop explains.
  expect(ended.failures).toEqual([]);
  const apart = {
    reason: "unresolved",
    pid: 811,
    from: old.From,
    ended_by: isoOf(endedUs),
    bound: "the FATAL line that ended pid 811 (logs/postgresql-before.log)",
    length_bound_ms: 4950,
    why: "the stop ended it within 5 s",
    code_path: old.Path,
  };
  expect(ended.cold_case).toMatchObject({
    r3_outage: {
      cold: { coverage: [apart], gaps: [] },
      measured: { coverage: [apart], gaps: [] },
    },
  });
  expect(ended.cold_phase.unknown.r3_coverage).toEqual([]);
  // With no line ending its backend, stopped_us bounds it at 5.041 s, which proves no transaction
  // within 5 s: it stays among both readings' coverage records, listed and failing nothing.
  const unbounded = run([received]);
  expect(unbounded.failures).toEqual([]);
  expect(unbounded.cold_case).toMatchObject({
    r3_outage: { cold: { coverage: [] }, measured: { coverage: [] } },
  });
  expect(unbounded.cold_phase.unknown.r3_coverage).toHaveLength(1);
  expect(unbounded.notes).toContainEqual(
    expect.stringMatching(/^the cold phase's observation is incomplete: 1 R3 coverage records, /)
  );
});

test("a failover lists apart an R3 gap wholly inside its outage and a record begun in it, and keeps those that reach outside it", () => {
  // From the old postmaster's exit to the client release, no backend of the old server is left
  // and the new one admits no client.
  const gap = (fromUs: number, toUs: number) => ({
    Process: "p1",
    From: isoOf(fromUs),
    To: isoOf(toUs),
    Reason: "incomplete observation",
  });
  const inside = gap(COLD_STOPPED + 50_000, COLD_STOPPED + 250_000);
  const startsBefore = gap(COLD_STOPPED - 50_000, COLD_STOPPED + 150_000);
  const endsAfter = gap(COLD_STOPPED + 250_000, CLIENT_RELEASE + 50_000);
  const coverage = (reason: string, pid: number, fromUs: number) => ({
    Kind: "coverage",
    Reason: reason,
    PID: pid,
    From: isoOf(fromUs),
    Tx: "",
  });
  // The observer's own read was open at the immediate stop, which logs no line per backend: the
  // old postmaster's exit bounds it.
  const ownRead = coverage("own read", 815, COLD_STOPPED - 233_000);
  // A call that began after that exit but before the client release ran on a connection of the
  // old postmaster, whose backend had already ended: the server held no transaction for it.
  const begunInOutage = coverage("unresolved", 816, COLD_STOPPED + 100_000);
  // One that began after the client release can be on a connection of the new postmaster.
  const begunAfter = coverage("unresolved", 817, CLIENT_RELEASE + 50_000);
  const run = (gaps: Record<string, unknown>[]) =>
    analyzeCold(
      writeRun({
        coldCase: {
          case: "failover",
          serverLog: [stopReceivedLine(COLD_STOP + 50_000, "immediate")],
        },
        r3: { Coverage: [ownRead, begunInOutage, begunAfter], Gaps: gaps },
      }),
      "head"
    );
  const within = run([inside]);
  expect(within.failures).toEqual([]);
  expect(within.cold_case).toMatchObject({
    r3_outage: {
      measured: {
        coverage: [
          {
            reason: "own read",
            pid: 815,
            ended_by: isoOf(COLD_STOPPED),
            bound: "stopped_us",
            length_bound_ms: 233,
            why: "the stop ended it within 5 s",
          },
          {
            reason: "unresolved",
            pid: 816,
            from: begunInOutage.From,
            ended_by: isoOf(COLD_STOPPED),
            bound: "stopped_us",
            length_bound_ms: -100,
            why: "its backend had ended before it began: the server held no transaction for it",
          },
        ],
        gaps: [{ process: "p1", from: inside.From, to: inside.To, reason: inside.Reason }],
      },
    },
  });
  // A gap that starts before the old postmaster's exit, or ends after the client release, can
  // hide a client transaction: each stays a problem of the reading.
  const reaching = run([startsBefore, inside, endsAfter]);
  expect(reaching.failures).toEqual([
    `R3's coverage does not hold its span: p1 ${startsBefore.From} to ${startsBefore.To}: incomplete observation; p1 ${endsAfter.From} to ${endsAfter.To}: incomplete observation`,
  ]);
  expect(reaching.cold_case).toMatchObject({
    r3_outage: { measured: { gaps: [{ from: inside.From, to: inside.To }] } },
  });
});

// Verification v12: samples prove a node pause only through their four recorded timestamps.
const PAUSE_FROM = LOAD_START + 0.2 * S;
const PAUSE_TO = PAUSE_FROM + 0.3 * S;
const PAUSE = { from: PAUSE_FROM, to: PAUSE_TO };

test("v12: clean samples and a shared late wake pass under the approved rule", () => {
  const clean = analyze(writeRun({}), "head");
  expectProtectedPathsPass(clean);
  expect(clean.v12?.node_pauses).toEqual([]);
  const result = analyze(writeRun({ missedSamples: PAUSE, clock: { gaps: [PAUSE] } }), "head");
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
  expect(result.v12?.node_pauses).toMatchObject([
    { activity_gap_ms: 300, clock_gap_ms: 300, common_late_wake_ms: 250 },
  ]);
});

test("v12: a gap in either sampler alone is a coverage failure", () => {
  for (const c of [{ missedSamples: PAUSE }, { clock: { gaps: [PAUSE] } }]) {
    const result = analyze(writeRun(c), "head");
    expect(result.verdict).toBe("fail");
    expect(result.v12?.node_pauses).toEqual([]);
    expect(result.failures).toEqual([
      expect.stringMatching(/^(activity|clock) sampler: coverage gap 300 ms .*not a node pause/),
    ]);
  }
});

test("v12: two sampler files must identify separate processes and span the whole run: one sampler", () => {
  const one = analyze(writeRun({ clock: null }), "head");
  expect(one.failures).toContainEqual(expect.stringMatching(/^one sampler:/));
});

test("v12: two sampler files must identify separate processes and span the whole run: one process", () => {
  const same = analyze(writeRun({ clock: { gaps: [], pid: 9001 } }), "head");
  expect(same.failures).toContain(
    "the activity and clock samplers do not identify two separate processes"
  );
});

test("v12: two sampler files must identify separate processes and span the whole run: a short clock sampler", () => {
  const short = analyze(
    writeRun({
      clock: { gaps: [{ from: T0 - S, to: LOAD_START }] },
    }),
    "head"
  );
  expect(short.failures).toContain("the clock sampler did not sample the whole window");
});

test("v12: 500 ms is the largest node-pause gap, not 600 ms", () => {
  for (const ms of [500, 600]) {
    const gap = { from: PAUSE_FROM, to: PAUSE_FROM + ms * 1000 };
    const result = analyze(writeRun({ missedSamples: gap, clock: { gaps: [gap] } }), "head");
    expect(result.v12?.node_pauses.length).toBe(ms === 500 ? 1 : 0);
    expect(result.verdict).toBe(ms === 500 ? "pass" : "fail");
  }
});

test("v12: coincident slow queries are not late wakes", () => {
  const slow = (sample: TestPaced): TestPaced =>
    sample[3] === PAUSE_TO ? [sample[0], sample[0], sample[0], sample[3]] : sample;
  const result = analyze(
    writeRun({
      missedSamples: PAUSE,
      activityTiming: slow,
      clock: { gaps: [PAUSE], timing: slow },
    }),
    "head"
  );
  expect(result.v12?.node_pauses).toEqual([]);
  expect(result.failures.filter((failure) => failure.includes("coverage gap 300 ms"))).toHaveLength(
    2
  );
});

test("v12: late wakes must have one common interval", () => {
  const earlyWake = (sample: TestPaced): TestPaced =>
    sample[3] === PAUSE_TO
      ? [PAUSE_FROM, PAUSE_FROM + 40_000, PAUSE_FROM + 40_000, PAUSE_TO]
      : sample;
  const result = analyze(
    writeRun({
      missedSamples: PAUSE,
      clock: { gaps: [PAUSE], timing: earlyWake },
    }),
    "head"
  );
  expect(result.v12?.node_pauses).toEqual([]);
  expect(result.verdict).toBe("fail");
});

test("v12: a shared late wake cannot explain more than 100 ms of extra gap", () => {
  const littleLate = (sample: TestPaced): TestPaced =>
    sample[3] === PAUSE_TO ? [PAUSE_TO - 60_000, PAUSE_TO, PAUSE_TO, PAUSE_TO] : sample;
  const result = analyze(
    writeRun({
      missedSamples: PAUSE,
      clock: { gaps: [PAUSE], timing: littleLate },
    }),
    "head"
  );
  expect(result.v12?.node_pauses).toEqual([]);
  expect(result.verdict).toBe("fail");
});

test("v12: lateness caused by a sampler's previous query is not a node pause", () => {
  // The previous query answers just before the next sample wakes. Due is old, but the late
  // interval begins at that previous answer, not at due.
  const backlog = (sample: TestPaced): TestPaced => {
    if (sample[3] === PAUSE_FROM) return [sample[0], sample[1], sample[2], PAUSE_TO - 10_000];
    if (sample[3] === PAUSE_TO) return [PAUSE_FROM, PAUSE_TO, PAUSE_TO, PAUSE_TO];
    return sample;
  };
  const result = analyze(
    writeRun({
      missedSamples: PAUSE,
      activityTiming: backlog,
      clock: { gaps: [PAUSE], timing: backlog },
    }),
    "head"
  );
  expect(result.v12?.node_pauses).toEqual([]);
  expect(result.verdict).toBe("fail");
});

test("v12: a hidden target transaction's lifetime upper bound over 5 s fails the head", () => {
  const hidden: Tx = {
    pid: 640,
    vxid: "7/40",
    from: PAUSE_FROM - 4.8 * S,
    to: PAUSE_FROM,
    query: HEAD_STATEMENTS.owner ?? "",
    waitType: "Lock",
  };
  // Sending the last query 20 ms before its answer must add that 20 ms to the bound.
  // The last lock answer is too late to precede that activity query's send. Its final
  // activity sighting has an unknown id, but must retain the same 5170 ms lifetime bound.
  const timing = (sample: TestPaced): TestPaced =>
    sample[3] === PAUSE_FROM
      ? [sample[0] - 20_000, sample[1] - 20_000, sample[2] - 20_000, sample[3]]
      : sample;
  const result = analyze(
    writeRun({
      transactions: [...headTries(), hidden],
      missedSamples: PAUSE,
      activityTiming: timing,
      clock: { gaps: [PAUSE] },
    }),
    "head"
  );
  expect(result.v12?.node_pauses).toMatchObject([
    {
      hidden: [
        {
          pid: 640,
          vxid: "",
          observed_age_last_seen_ms: null,
          age_upper_bound_last_seen_ms: 4850,
          lifetime_upper_bound_ms: 5170,
        },
      ],
    },
  ]);
  expect(result.failures).toContainEqual(
    expect.stringMatching(/lifetime upper bound 5170 ms .*not as an observed age/)
  );
  expect(result.verdict).toBe("fail");
});

test("v12: a hidden census transaction is listed, not failed as a target", () => {
  const hidden: Tx = {
    pid: 640,
    vxid: "7/40",
    from: PAUSE_FROM - 4.8 * S,
    to: PAUSE_FROM,
    query: "select 1 from issues where key = $1",
  };
  const result = analyze(
    writeRun({
      transactions: [...headTries(), hidden],
      missedSamples: PAUSE,
      clock: { gaps: [PAUSE] },
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
  expect(result.census.transactions).toContainEqual(
    expect.objectContaining({
      pid: 640,
      sampled: "indeterminate",
      node_pause_lifetime_upper_bound: expect.objectContaining({ lifetime_upper_bound_ms: 5150 }),
    })
  );
});

test("v12: a hidden cold-phase transaction's bound is listed with the cold transactions", () => {
  const gap = { from: T0 + 5.8 * S, to: T0 + 6.1 * S };
  const hidden: Tx = {
    pid: 640,
    vxid: "7/40",
    from: T0 + S,
    to: gap.from,
    query: HEAD_STATEMENTS.owner ?? "",
    waitType: "Lock",
  };
  const result = analyze(
    writeRun({
      transactions: [...headTries(), hidden],
      missedSamples: gap,
      clock: { gaps: [gap] },
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
  expect(result.cold_phase.transactions).toContainEqual(
    expect.objectContaining({
      pid: 640,
      sampled: "indeterminate",
      node_pause_lifetime_upper_bound: expect.objectContaining({ lifetime_upper_bound_ms: 5150 }),
    })
  );
});

function pausedWait(
  record: Record<string, unknown>,
  gap: { from: number; to: number }
): Record<string, unknown> {
  return {
    ...record,
    contention:
      typeof record.contention === "object" && record.contention !== null
        ? {
            ...record.contention,
            reads: pacedSamples(LOAD_END + 0.5 * S, LOAD_END + 28.5 * S, [gap]),
          }
        : null,
    contention_drive:
      typeof record.contention_drive === "object" && record.contention_drive !== null
        ? pausedWait({ ...record.contention_drive }, gap)
        : null,
  };
}

test("v12: a final drive whose window holds a node pause never passes", () => {
  const gap = { from: LOAD_END + S, to: LOAD_END + 1.3 * S };
  const result = analyze(
    writeRun({
      waits: headWaits().map((record) => pausedWait(record, gap)),
      missedSamples: gap,
      clock: { gaps: [gap] },
    }),
    "head"
  );
  const first = sites()[0]?.id ?? "";
  expect(result.v12?.node_pauses).toHaveLength(1);
  expect(result.v12?.drives_again).toContainEqual({
    site: first,
    pause: expect.any(String),
    final: true,
  });
  expect(result.verdict).toBe("fail");
});

test("v12: a contention sampler that reads through the other samplers' stall prevents a node pause", () => {
  const gap = { from: LOAD_END + S, to: LOAD_END + 1.3 * S };
  const result = analyze(writeRun({ missedSamples: gap, clock: { gaps: [gap] } }), "head");
  expect(result.v12?.node_pauses).toEqual([]);
  expect(result.verdict).toBe("fail");
});

/** Shift a complete attempt and its sampled transactions without changing any intervals. */
function shifted<T>(value: T, us: number): T {
  if (typeof value === "number") return (value >= T0 ? value + us : value) as T;
  if (typeof value === "string" && /^\d+\/\d+$/.test(value)) {
    const [backend, transaction] = value.split("/");
    return `${backend}/${Number(transaction) + 1_000_000}` as T;
  }
  if (Array.isArray(value)) return value.map((item) => shifted(item, us)) as T;
  if (value !== null && typeof value === "object")
    return Object.fromEntries(
      Object.entries(value).map(([key, item]) => [key, shifted(item, us)])
    ) as T;
  return value;
}

/** A paused earlier attempt followed by the same site's complete clean attempt. */
function retriedRun(id: string, change: (record: Record<string, unknown>) => void): Case {
  const gap = { from: LOAD_END + S, to: LOAD_END + 1.3 * S };
  const records = headWaits();
  const found = records.find((record) => record.id === id);
  if (found === undefined) throw new Error(`missing site ${id}`);
  const prior = structuredClone(found);
  change(prior);
  const paused = pausedWait(prior, gap);
  return {
    extraTimeUs: 30 * S,
    missedSamples: gap,
    clock: { gaps: [gap] },
    transactions: [...headTries(), ...shifted(headTries(), 30 * S)],
    waits: shifted(records, 30 * S).map((record) =>
      record.id === id ? { ...record, paused_attempts: [paused] } : record
    ),
  };
}

test("review retry control: a paused earlier separate attempt and clean later attempt pass", () => {
  const result = analyze(writeRun(retriedRun("edit-owner", () => {})), "head");
  expect(result.failures).toEqual([]);
  expect(result.v12?.drives_again).toContainEqual({
    site: "edit-owner",
    pause: expect.any(String),
    final: false,
  });
});

test("review finding 3: a paused earlier shared transaction fails despite a clean separate retry", () => {
  const c = retriedRun("edit-owner", (record) => {
    const evidence = record.contention as ContentionRecord;
    for (const write of evidence.writes) write.vxid = evidence.requests[0]?.vxid ?? "";
  });
  const result = analyze(writeRun(c), "head");
  expect(result.failures.join("\n")).toContain(
    "moved wait edit-owner earlier attempt 1: the waiting request and protected operation share a virtualtransaction"
  );
});

test("review finding 3: a paused earlier cursor waiter fails despite a clean no-wait retry", () => {
  const c = retriedRun("suggestion-cursor", (record) => {
    const waiter = headTry(sites().findIndex((site) => site.id === "suggestion-cursor")) as Tx;
    Object.assign(record, wait(site("suggestion-cursor"), [waiter], "blocked waiter", "shared"));
  });
  const result = analyze(writeRun(c), "head");
  expect(result.failures.join("\n")).toContain(
    "moved wait suggestion-cursor earlier attempt 1: a pass asked for the held cursor row and waited"
  );
});

test("review finding 3: earlier waiters keep their moved-wait path even when their SQL is a census SELECT", () => {
  const prior: Tx = {
    pid: 2900,
    vxid: "29/1",
    from: LOAD_END + 2 * S,
    to: LOAD_END + 9 * S,
    query: "select 1 from issues where key = $1",
  };
  const c = retriedRun("edit-owner", (record) => {
    Object.assign(record, wait(site("edit-owner"), [prior]));
  });
  c.transactions = [...(c.transactions ?? []), prior];
  const result = analyze(writeRun(c), "head");
  expect(result.failures).toContainEqual(
    expect.stringMatching(/an? owner-lock transaction \(pid 2900, .*was open at least/)
  );
});

for (const id of ["existing-external-issue", "parent-status-fix", "room-history-replaced"]) {
  test(`review finding 2: baseline rejects a separate protected SELECT for ${id} despite its confirmed long waiter`, () => {
    const transactions = baselineTransactions();
    const waiters = transactions.slice(R1_STATEMENTS.length);
    const result = analyze(
      baselineRun(() => true, {
        waits: sites().map((planned, n) =>
          wait(
            planned,
            waiters.slice(n, n + 1),
            "blocked waiter",
            planned.id === id ? "separate" : "shared"
          )
        ),
      }),
      "baseline"
    );
    expect(result.exit).toBe(1);
    expect(result.failures).toEqual([
      expect.stringMatching(
        new RegExp(`^moved wait ${id}: the baseline waiting request.*protected SELECT must share`)
      ),
    ]);
  });
}

test("review finding 2: a later write in a different transaction does not replace or invalidate the protected SELECT", () => {
  const result = analyze(
    writeRun({
      waits: withRecord("parent-status-fix", (record, waiter) => {
        record.contention.writes.push({
          pid: waiter.pid,
          backend_start_us: BACKEND_START,
          vxid: `${waiter.vxid}2`,
          at_us: waiter.to + 0.2 * S,
          advisory: [[1, 2, 1]],
        });
      }),
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
});

for (const [name, change] of [
  [
    "not an actual SELECT",
    (request: Record<string, unknown>) => {
      request.query = "update issues set status = $1";
    },
  ],
  [
    "another invocation",
    (request: Record<string, unknown>) => {
      request.query_start_us = LOAD_END;
    },
  ],
  [
    "a reused PID",
    (request: Record<string, unknown>) => {
      request.backend_start_us = BACKEND_START + 1;
    },
  ],
] as const) {
  test(`review finding 2: a protected-read witness from ${name} fails`, () => {
    const result = analyze(
      writeRun({
        waits: withRecord("existing-external-issue", (record) => {
          for (const row of record.read_witness?.activity ?? [])
            change(row as unknown as Record<string, unknown>);
        }),
      }),
      "head"
    );
    expect(result.failures.join("\n")).toContain(
      "no read of pg_locks saw a waiting backend's protected SELECT"
    );
  });
}

test("review finding 2: an owned read from a reused PID is not the waiting backend-session", () => {
  const result = analyze(
    writeRun({
      waits: withRecord("existing-external-issue", (record, waiter) => {
        record.contention.requests = (
          record.contention.requests as Record<string, unknown>[]
        ).filter((request) => request.locktype !== "relation");
        record.read_witness = {
          table: "issues",
          pid: waiter.pid,
          backend_start_us: BACKEND_START + 1,
          vxid: waiter.vxid,
          seen_us: waiter.from,
          held_mode: "AccessShareLock",
        };
      }),
    }),
    "head"
  );
  expect(result.failures.join("\n")).toContain(
    "no read of pg_locks saw a waiting backend's protected SELECT"
  );
});

/** Read the same raw fixture records that final analysis reads, for runtime retry selection. */
function pauseInput(dir: string): NodePauseInput {
  const read = (name: string): Record<string, unknown>[] =>
    gunzipSync(readFileSync(join(dir, name)))
      .toString()
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line));
  const activity = read("samples.ndjson.gz");
  const clock = read("clock-samples.ndjson.gz");
  const locks = read("lock-samples.ndjson.gz");
  return {
    windowStart: WINDOW_START,
    windowEnd: WINDOW_END,
    activityPid: 9001,
    activity: activity
      .filter((line) => line.type === "sample")
      .map((line) => line.paced as TestPaced),
    activityTimes: activity
      .filter((line) => line.type === "sample")
      .map((line) => line.t_us as number),
    activityHeldOff: activity.filter(
      (line) => line.type === "held_off"
    ) as NodePauseInput["activityHeldOff"],
    unpaced: 0,
    hidden: new Map(),
    waits: [],
    outage: null,
    clock: {
      pid: 9002,
      samples: clock.filter(Array.isArray) as unknown as TestPaced[],
      heldOff: clock.filter((line) => line.type === "held_off") as NonNullable<
        NodePauseInput["clock"]
      >["heldOff"],
      errors: 0,
      failures: [],
      ended: true,
    },
    locks: {
      pid: 9003,
      samples: locks
        .filter((line) => line.type === "sample")
        .map((line) => line.paced as TestPaced),
      heldOff: locks.filter((line) => line.type === "held_off") as NonNullable<
        NodePauseInput["locks"]
      >["heldOff"],
      errors: 0,
      failures: [],
      ended: true,
    },
  };
}

/** 95 ms members share a 45 ms late interval with one 105 ms seed gap. */
function shortMembers(seed: "contention" | "activity"): Case {
  const from = LOAD_END + S;
  const short = (sample: TestPaced): TestPaced =>
    sample[3] === from + 50_000
      ? [from + 50_000, from + 95_000, from + 95_000, from + 95_000]
      : sample;
  const long = (sample: TestPaced): TestPaced =>
    sample[3] === from
      ? [sample[0] - 10_000, from - 10_000, from - 10_000, from - 10_000]
      : short(sample);
  const transform = (record: Record<string, unknown>): Record<string, unknown> => ({
    ...record,
    contention: {
      ...(record.contention as object),
      reads: pacedSamples(LOAD_END + 0.5 * S, LOAD_END + 28.5 * S).map(
        seed === "contention" ? long : short
      ),
      max_gap_ms: seed === "contention" ? 105 : 95,
    },
    contention_drive:
      record.contention_drive === null
        ? null
        : transform(record.contention_drive as Record<string, unknown>),
  });
  return {
    activityTiming: seed === "activity" ? long : short,
    clock: { gaps: [], timing: short },
    waits: headWaits().map(transform),
  };
}

test("review finding 4: 105 ms contention and 95 ms activity/clock members retain pressure evidence", () => {
  const result = analyze(writeRun(shortMembers("contention")), "head");
  expect(result.v12?.node_pauses).toMatchObject([
    {
      activity_gap_ms: 95,
      clock_gap_ms: 95,
      common_late_wake_ms: 45,
      held_off: { activity: PRESSURE, clock: PRESSURE },
    },
  ]);
  expect(result.failures.join("\n")).not.toContain("lacks CPU steal");
  expect(result.verdict).toBe("fail"); // A final drive must still rerun, not pass this pause.
});

for (const missing of ["activity", "clock", "null steal"] as const) {
  test(`review finding 4: an excused pause cannot omit ${missing} pressure evidence`, () => {
    const c = shortMembers("contention");
    if (missing === "activity") c.activityEvidence = false;
    else if (missing === "clock" && c.clock) c.clock.evidence = false;
    else c.activityEvidence = { steal_ms: null };
    const result = analyze(writeRun(c), "head");
    expect(result.v12?.node_pauses).toEqual([]);
    expect(result.failures.join("\n")).toContain(
      "lacks CPU steal, throttling or pressure readings"
    );
  });
}

test("review finding 5: runtime retries a 95 ms contention member of another sampler's 105 ms pause", () => {
  const c = shortMembers("activity");
  const dir = writeRun(c);
  const record = c.waits?.[0] as unknown as WaitRecord;
  expect(record.contention?.max_gap_ms).toBe(95);
  expect(driveNeedsRetry(record, pauseInput(dir))).toBe(true);
  expect(analyze(dir, "head").v12?.drives_again).toContainEqual({
    site: record.id,
    pause: expect.any(String),
    final: true,
  });
});

test("review finding 5: runtime leaves clean reads alone and retries two late wakes with queries in flight", () => {
  const record = headWaits()[0] as unknown as WaitRecord;
  expect(driveNeedsRetry(record, pauseInput(writeRun({})))).toBe(false);
  const c = shortMembers("activity");
  const slow = (sample: TestPaced): TestPaced => {
    const changed = c.activityTiming?.(sample) ?? sample;
    return [changed[0], changed[0], changed[0], changed[3]];
  };
  const dir = writeRun({ ...c, activityTiming: slow });
  // Clock and contention woke late; the activity and lock queries were in flight. v20 accepts it.
  expect(driveNeedsRetry(c.waits?.[0] as unknown as WaitRecord, pauseInput(dir))).toBe(true);
});

test("review finding 4: raw pressure evidence after the summary's 200-gap bound is not dropped", () => {
  const gaps = Array.from({ length: 205 }, (_, n) => ({
    from: T0 + (1 + n * 0.2) * S,
    to: T0 + (1.15 + n * 0.2) * S,
  }));
  const dir = writeRun({
    missedSpans: gaps,
    clock: { gaps },
    extraTimeUs: 90 * S,
    waits: shifted(headWaits(), 60 * S),
    transactions: shifted(headTries(), 60 * S),
  });
  writeFileSync(
    join(dir, "samples.ndjson.gz.summary.json"),
    JSON.stringify({
      wide_gap_count: 205,
      wide_gaps: gaps.slice(0, 200).map((gap) => ({
        ended_us: gap.to,
        gap_ms: 150,
        ...PRESSURE,
      })),
    })
  );
  const result = analyze(dir, "head");
  expect(result.v12?.node_pauses).toHaveLength(205);
  expect(result.failures).toEqual([]);
});

/** clockFailuresJudged is a restart cold case's failures with the clock sampler's errors given. */
function clockFailuresJudged(errors: { t_us: number; paced: TestPaced; message: string }[]) {
  return analyzeCold(
    writeRun({ coldCase: { case: "restart" }, clock: { gaps: [], errors } }),
    "head"
  ).failures;
}

test("review finding 6: clock failures wholly inside the deliberate outage remain explicit and allowed: a refused connection", () => {
  const at = COLD_STOP + 0.2 * S;
  expect(
    clockFailuresJudged([{ t_us: at, paced: [at, at, at, at], message: "connection refused" }])
  ).toEqual([]);
});

test("review finding 6: clock failures wholly inside the deliberate outage remain explicit and allowed: an early wake", () => {
  const at = COLD_STOP + 0.2 * S;
  // The sampler's sleep can wake before its due time, as a successful sample's can: this failure
  // woke 84 µs early, was sent 1 µs after it woke and answered about 20 ms later, every time inside
  // the outage.
  const shuttingDown = "FATAL: the database system is shutting down (SQLSTATE 57P03)";
  const early: TestPaced = [at + 84, at, at + 1, at + 20_058];
  expect(clockFailuresJudged([{ t_us: at + 20_055, paced: early, message: shuttingDown }])).toEqual(
    []
  );
});

// Its own times still decide: one sent before it woke, answered before it was sent, or with a
// time that is no number is not excused, though every other time lies inside the outage.
test.each([
  ["sent before it woke", (at: number): TestPaced => [at + 84, at + 2, at + 1, at + 20_058]],
  ["answered before it was sent", (at: number): TestPaced => [at + 84, at, at + 20_058, at + 1]],
  [
    "a time that is no number",
    (at: number): TestPaced => [at + 84, Number.NaN, at + 1, at + 20_058],
  ],
] as const)(
  "review finding 6: clock failures wholly inside the deliberate outage remain explicit and allowed: a failure %s",
  (_, timed) => {
    const at = COLD_STOP + 0.2 * S;
    const shuttingDown = "FATAL: the database system is shutting down (SQLSTATE 57P03)";
    const paced = timed(at);
    expect(
      clockFailuresJudged([{ t_us: at + 20_055, paced, message: shuttingDown }]).join("\n")
    ).toContain("clock sampler failed 1 times outside");
  }
);

for (const side of ["before", "after", "straddling"] as const) {
  test(`review finding 6: a clock failure ${side} the outage is not suppressed by that outage`, () => {
    const at = side === "before" ? COLD_STOP - 50_000 : COLD_START + 100_000;
    const result = analyzeCold(
      writeRun({
        coldCase: { case: "restart" },
        clock: {
          gaps: [],
          errors: [
            {
              t_us: at,
              paced:
                side === "straddling"
                  ? [COLD_STOP + 0.1 * S, COLD_STOP + 0.1 * S, COLD_STOP + 0.1 * S, at]
                  : [at, at, at, at],
              message: "connection failed",
            },
          ],
        },
      }),
      "head"
    );
    expect(result.failures.join("\n")).toContain("clock sampler failed 1 times outside");
  });
}

test("review finding 6: a clock error total without individual failures cannot be excused", () => {
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "restart" },
      clock: { gaps: [], errorTotal: 1 },
    }),
    "head"
  );
  expect(result.failures.join("\n")).toContain(
    "error total does not match its individual failed queries"
  );
});

/** Execute the actual shell functions against log fixtures, without starting a server or database. */
function recipeShell(names: string[], body: string, args: string[], env: Record<string, string>) {
  const source = readFileSync(join(import.meta.dir, "short-transactions.sh"), "utf8");
  const functions = names
    .map((name) => {
      const start = source.indexOf(`\n${name}() {`);
      const closer = name === "st_write_boot_script" ? "\nBOOT\n}" : "\n}";
      const end = source.indexOf(closer, start);
      if (start < 0 || end < 0) throw new Error(`missing shell function ${name}`);
      return source.slice(start, end + closer.length);
    })
    .join("\n");
  return Bun.spawnSync(["bash", "-c", `${functions}\n${body}`, "fixture", ...args], {
    env: { ...process.env, ...env },
  });
}

test("plan v27: a counted two-container run records the device, limit and every window's memory", () => {
  const dir = writeRun({});
  const result = analyze(dir, "head");
  expect(result.failures).toEqual([]);
  expect(result.postgres_container).toMatchObject({
    counted: true,
    mode: "two-container",
    memory_max_bytes: 24 * 1024 * 1024,
  });
  expect(Object.keys(result.postgres_container.windows).sort()).toEqual([
    "cold-start",
    "measured-end",
    "measured-start",
    "start",
  ]);
  const markdown = readFileSync(join(dir, "analysis.md"), "utf8");
  expect(markdown).toContain("nvme_card-pd");
  expect(markdown).toContain("file_dirty");
});

for (const missing of [
  "postgres-container.json",
  "postgres-start.json",
  "postgres-cold-start.json",
  "postgres-measured-start.json",
  "postgres-measured-end.json",
]) {
  test(`plan v27: missing ${missing} refuses a counted head verdict`, () => {
    const dir = writeRun({});
    unlinkSync(join(dir, missing));
    const result = analyze(dir, "head");
    expect(result.exit).toBe(1);
    expect(result.failures.join("\n")).toContain("PostgreSQL storage evidence:");
    expect(result.postgres_container.counted).toBe(false);
  });
}

type MutablePostgresStart = {
  memory_max: string;
  device: unknown;
  postmaster: { in_this_container: boolean };
};

for (const [name, change] of [
  [
    "local PostgreSQL",
    (setup: Record<string, unknown>, _start: MutablePostgresStart) => {
      setup.mode = "local";
    },
  ],
  [
    "restore outside PostgreSQL's container",
    (setup: Record<string, unknown>, _start: MutablePostgresStart) => {
      setup.restore = null;
    },
  ],
  [
    "unlimited memory",
    (_setup: Record<string, unknown>, start: MutablePostgresStart) => {
      start.memory_max = "max";
    },
  ],
  [
    "missing device",
    (_setup: Record<string, unknown>, start: MutablePostgresStart) => {
      start.device = null;
    },
  ],
  [
    "PostgreSQL in another container than the reading",
    (_setup: Record<string, unknown>, start: MutablePostgresStart) => {
      start.postmaster.in_this_container = false;
    },
  ],
] as const) {
  test(`plan v27: ${name} cannot count even with a slow block-read pair`, () => {
    const dir = writeRun({});
    const setup = JSON.parse(readFileSync(join(dir, "postgres-container.json"), "utf8"));
    const start = JSON.parse(readFileSync(join(dir, "postgres-start.json"), "utf8"));
    change(setup, start);
    writeFileSync(join(dir, "postgres-container.json"), JSON.stringify(setup));
    writeFileSync(join(dir, "postgres-start.json"), JSON.stringify(start));
    const result = analyze(dir, "head");
    expect(result.exit).toBe(1);
    expect(result.failures.join("\n")).toContain("PostgreSQL storage evidence:");
  });
}

/** The boundary records of a run, by label, as tests change them. */
type MutablePostgresRecord = { memory_max: string; memory_events?: Record<string, number> };

/** changePostgresRecords rewrites dir's four boundary records as change leaves them. */
function changePostgresRecords(
  dir: string,
  change: (records: Record<string, MutablePostgresRecord>) => void
): void {
  const labels = ["start", "cold-start", "measured-start", "measured-end"];
  const records: Record<string, MutablePostgresRecord> = Object.fromEntries(
    labels.map((label) => [
      label,
      JSON.parse(readFileSync(join(dir, `postgres-${label}.json`), "utf8")),
    ])
  );
  change(records);
  for (const label of labels) {
    writeFileSync(join(dir, `postgres-${label}.json`), JSON.stringify(records[label]));
  }
}

test("plan v27: a memory limit whose page-cache bound could hold the whole index cannot count", () => {
  const dir = writeRun({});
  // Every boundary keeps the same fixed limit, so the page-cache bound is the one check that can
  // refuse it.
  changePostgresRecords(dir, (records) => {
    for (const record of Object.values(records)) record.memory_max = String(1024 ** 3);
  });
  const result = analyze(dir, "head");
  const problem =
    "PostgreSQL's memory limit minus its shared memory leaves no page-cache bound below embeddings_cosine's size";
  expect(result.exit).toBe(1);
  expect(result.postgres_container.problems).toEqual([problem]);
  expect(result.failures).toContain(`PostgreSQL storage evidence: ${problem}`);
});

for (const [name, change, problem] of [
  [
    "a boundary record without memory.events' oom_kill",
    (records: Record<string, MutablePostgresRecord>) => {
      delete records["measured-end"]?.memory_events?.oom_kill;
    },
    "postgres-measured-end.json records no memory.events oom_kill count, so an OOM kill by then is not ruled out",
  ],
  [
    "a start record without memory.events",
    (records: Record<string, MutablePostgresRecord>) => {
      delete records.start?.memory_events;
    },
    "postgres-start.json records no memory.events oom_kill count, so an OOM kill by then is not ruled out",
  ],
  [
    "an OOM kill after the start",
    (records: Record<string, MutablePostgresRecord>) => {
      const events = records["measured-start"]?.memory_events;
      if (events !== undefined) events.oom_kill = 1;
    },
    "PostgreSQL's container had an OOM kill by measured-start",
  ],
] as const) {
  test(`plan v27: ${name} cannot count`, () => {
    const dir = writeRun({});
    changePostgresRecords(dir, change);
    const result = analyze(dir, "head");
    expect(result.exit).toBe(1);
    expect(result.postgres_container.counted).toBe(false);
    expect(result.postgres_container.problems).toEqual([problem]);
  });
}

test("plan v27: debug_io_direct is diagnosis only even on slow storage", () => {
  const result = analyze(writeRun({ settings: { ...SETTINGS, debug_io_direct: "data" } }), "head");
  expect(result.exit).toBe(1);
  expect(result.failures.join("\n")).toContain("direct I/O diagnoses count for no check");
});

test("plan v27: the embedding commit's concurrency counts the statement its block-read pair reads, not the atomic owed-issue commit", () => {
  const during = { from: LOAD_START + 0.1 * S, to: LOAD_START + 0.6 * S };
  const regular: Tx = { pid: 611, vxid: "7/11", ...during, query: COMMIT };
  const atomic: Tx = {
    pid: 612,
    vxid: "7/12",
    ...during,
    query:
      "update embeddings e set text_snapshot = v.text, content_hash = v.hash, embedding = v.embedding::vector from unnest($1) as v(text, hash, embedding)",
  };
  // Both run, active, in the same samples of the measured window; only the regular one is the
  // statement the window's pair of pg_stat_statements reads takes.
  const { embedding_commit_concurrency: concurrency } = analyze(
    writeRun({ transactions: [regular, atomic] }),
    "head"
  ).pressure;
  expect(concurrency.maximum_active_backends).toBe(1);
  expect(Object.keys(concurrency.samples_by_active_backends).sort()).toEqual(["0", "1"]);
});

test("a run with no production pair gets one failure for it, whatever its expectation", () => {
  // A reproduced control: the control's own check names the missing pair, once.
  const control = analyzeRaw(
    writeRun({ coldCase: { case: "restart" }, transactions: [COLD_LONG_COMMIT] }),
    "control",
    []
  );
  expect(control.exit).toBe(1);
  expect(control.failures).toEqual([
    "no --production-io: the window's time per block read stands beside no production pair",
  ]);
  // A base that reproduces every group and wait: the counted-window check names it, once.
  const base = analyzeRaw(
    baselineRun(() => true),
    "baseline",
    []
  );
  expect(base.exit).toBe(1);
  expect(base.failures).toEqual([
    "no valid production I/O pair: a counted window must use storage no faster than production's",
  ]);
});

test("plan v27: a local diagnosis still records evidence with expect none", () => {
  const dir = writeRun({});
  unlinkSync(join(dir, "postgres-container.json"));
  const result = analyzeRaw(dir, "none", []);
  expect(result.exit).toBe(0);
  expect(result.verdict).toBe("recorded");
  expect(result.postgres_container).toMatchObject({ mode: "unrecorded", counted: false });
});

test("plan v27: the recorder reads cgroup counters and findmnt/lsblk without reading a relation file", () => {
  const root = join(work, `pg-record-${runs++}`);
  const cg = join(root, "cgroup");
  const bin = join(root, "bin");
  mkdirSync(cg, { recursive: true });
  mkdirSync(bin);
  for (const [name, value] of Object.entries({
    "memory.max": "5767168000",
    "memory.current": "4096000",
    "memory.peak": "8192000",
    "memory.stat": "anon 1000\nfile 2000\nfile_dirty 300\nshmem 4000",
    "memory.events": "oom 0\noom_kill 0",
    "cpu.max": "800000 100000",
  }))
    writeFileSync(join(cg, name), value);
  for (const [name, value] of Object.entries({
    findmnt: {
      filesystems: [
        { target: "/scratch", source: "/dev/nvme0n3", fstype: "ext4", "maj:min": "259:18" },
      ],
    },
    lsblk: {
      blockdevices: [
        {
          name: "nvme0n3",
          model: "nvme_card-pd",
          rota: false,
          type: "disk",
          size: "400G",
          "maj:min": "259:18",
        },
      ],
    },
  })) {
    writeFileSync(join(bin, name), `#!/bin/sh\nprintf '%s\\n' '${JSON.stringify(value)}'\n`);
    chmodSync(join(bin, name), 0o755);
  }
  const out = join(root, "record.json");
  const child = Bun.spawnSync(
    [
      process.execPath,
      SCRIPT,
      "postgres-record",
      "--data",
      root,
      "--label",
      "start",
      "--cgroup",
      cg,
      "--device",
      "yes",
      "--out",
      out,
    ],
    {
      env: {
        ...process.env,
        PATH: `${bin}:${process.env.PATH}`,
        ST_POSTGRES_SERVE: "/scratch/ctl",
      },
    }
  );
  expect(child.exitCode).toBe(0);
  expect(JSON.parse(readFileSync(out, "utf8"))).toMatchObject({
    served_by: "postgres-serve",
    control: "/scratch/ctl",
    memory_max: "5767168000",
    memory_current: 4096000,
    memory_stat: { file: 2000, file_dirty: 300 },
    device: { problems: [], lsblk: [expect.objectContaining({ model: "nvme_card-pd" })] },
  });
});
test("plan v27: a head cannot count an old base without two-container storage evidence", () => {
  const base = join(work, `old-local-base-${runs++}`);
  writeBaseRun(base, inputs, RESOURCES);
  const stored = JSON.parse(readFileSync(join(base, "analysis.json"), "utf8"));
  delete stored.postgres_container;
  writeFileSync(join(base, "analysis.json"), JSON.stringify(stored));
  const result = analyzeRaw(writeRun({}), "head", [
    "--production-io",
    PRODUCTION_IO,
    "--compared-run",
    base,
  ]);
  expect(result.exit).toBe(1);
  expect(result.failures.join("\n")).toContain("no counted two-container PostgreSQL evidence");
});

test("plan v27: the supervisor serves argv requests, keeps exit status and refuses non-recipe commands", () => {
  const root = join(work, `pg-protocol-${runs++}`);
  mkdirSync(root);
  const fake = join(root, "recipe");
  writeFileSync(fake, '#!/bin/sh\nprintf "%s\\n" "$ST_POSTGRES_SERVE" "$@"\nexit 7\n');
  const result = recipeShell(
    ["st_postgres_request", "st_postgres_serve", "st_now_us"],
    `
st_ts=$1 st_self=$2
bun() { "$ST_BUN" "$@"; }
st_die() { printf '%s\\n' "$*" >&2; exit 1; }
st_refuse() { exit 2; }
st_postgres_serve "$3" &
supervisor=$!
st_postgres_request "$3" postgres-act ctl '/path with spaces' -m immediate stop
first=$?
st_postgres_request "$3" arbitrary-program ignored
second=$?
touch "$3/done"
wait "$supervisor"
printf 'statuses=%s,%s\\n' "$first" "$second"`,
    [SCRIPT, fake, join(root, "control")],
    { ST_BUN: process.execPath }
  );
  expect(result.exitCode).toBe(0);
  expect(result.stdout.toString()).toContain("/path with spaces");
  expect(result.stdout.toString()).toContain("unsupported PostgreSQL command: arbitrary-program");
  expect(result.stdout.toString()).toContain("statuses=7,2");
});

test("plan v27: a findmnt that cannot run is a problem of the device record, which cannot count", () => {
  const root = join(work, `pg-record-no-findmnt-${runs++}`);
  const bin = join(root, "bin");
  mkdirSync(bin, { recursive: true });
  // lsblk alone on PATH: findmnt is not installed, so Bun cannot start it.
  writeFileSync(join(bin, "lsblk"), `#!/bin/sh\nprintf '%s\\n' '{"blockdevices":[]}'\n`);
  chmodSync(join(bin, "lsblk"), 0o755);
  const out = join(root, "record.json");
  const child = Bun.spawnSync(
    [
      process.execPath,
      SCRIPT,
      "postgres-record",
      "--data",
      root,
      "--label",
      "start",
      "--cgroup",
      join(root, "cgroup"),
      "--device",
      "yes",
      "--out",
      out,
    ],
    { env: { ...process.env, PATH: bin } }
  );
  expect(child.exitCode).toBe(0);
  const record = JSON.parse(readFileSync(out, "utf8"));
  expect(record.device).toMatchObject({ findmnt: null, lsblk: [] });
  expect(record.device.problems).toEqual([expect.stringMatching(/^findmnt could not run: /)]);
  // The same device record in a run that is otherwise whole refuses its counted verdict.
  const dir = writeRun({});
  const start = JSON.parse(readFileSync(join(dir, "postgres-start.json"), "utf8"));
  start.device = record.device;
  writeFileSync(join(dir, "postgres-start.json"), JSON.stringify(start));
  const result = analyze(dir, "head");
  expect(result.exit).toBe(1);
  expect(result.postgres_container.problems).toEqual([
    "no complete findmnt and lsblk record of the device under PostgreSQL's data directory",
  ]);
});

test("plan v27: a drive whose PostgreSQL limits no cgroup file holds records them null and goes on", () => {
  const out = join(work, `pg-resources-${runs++}`);
  mkdirSync(out);
  const resources = (limits: { memory_max: string | null; cpu_max: string | null }) => {
    writeFileSync(
      join(out, "postgres-start.json"),
      JSON.stringify({ schema: "short-transactions/postgres-record/v1", label: "start", ...limits })
    );
    const ran = recipeShell(
      ["st_resources"],
      `
set -euo pipefail
st_ts=$1 st_out=$2
bun() { "$ST_BUN" "$@"; }
st_die() { printf '%s\\n' "$*" >&2; exit 1; }
st_resources "$st_out/resources.json"`,
      [SCRIPT, out],
      { ST_BUN: process.execPath }
    );
    expect(ran.exitCode).toBe(0);
    return JSON.parse(readFileSync(join(out, "resources.json"), "utf8")).postgres;
  };
  // cgroup v1, or a root cgroup: neither file, so postgres-record wrote null for both.
  expect(resources({ memory_max: null, cpu_max: null })).toEqual({
    memory_max: null,
    cpu_max: null,
  });
  // Recorded limits are copied as the strings the record holds.
  expect(resources({ memory_max: "5767168000", cpu_max: "800000 100000" })).toEqual({
    memory_max: "5767168000",
    cpu_max: "800000 100000",
  });
});

test("a drive's cleanup goes on to drop its databases and remove its work when the supervisor stopped answering", () => {
  const root = join(work, `cleanup-dead-supervisor-${runs++}`);
  const control = join(root, "control");
  const stWork = join(root, "work");
  mkdirSync(control, { recursive: true });
  mkdirSync(stWork, { recursive: true });
  writeFileSync(join(stWork, "recovery-credentials"), "admin\0app\0");
  writeFileSync(join(stWork, "recovery-barrier.json"), "{}");
  // The supervisor's last heartbeat is two minutes old: it stopped answering.
  writeFileSync(join(control, "alive"), "");
  const stale = Date.now() / 1000 - 120;
  utimesSync(join(control, "alive"), stale, stale);
  const ran = recipeShell(
    ["st_cleanup", "st_pg", "st_postgres_request", "st_stop_pid"],
    `
st_postgres_control=$1 st_work=$2 st_out=$3
st_barrier_state="$st_work/recovery-barrier.json"
st_stats_database=run_db_stats st_created_databases=(run_db) st_keep_databases="" st_partial=""
st_sampler_pid="" st_clock_pid="" st_lock_sampler_pid="" st_load_pid="" st_listener_pid="" st_oidc_pid=""
st_natsd_pid="" st_stub_pid="" st_stub_paused=""
baseline_stop_server() { :; }
baseline_stop() { :; }
st_copy_server_logs() { :; }
st_drop_database() { printf 'dropped %s\\n' "$1"; }
st_die() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 1; }
st_cleanup 0`,
    [control, stWork, root],
    {}
  );
  expect(ran.stderr.toString()).toContain(
    "short-transactions.sh: PostgreSQL container stopped answering (request "
  );
  expect(ran.stdout.toString()).toBe("dropped run_db_stats\ndropped run_db\n");
  expect(existsSync(stWork)).toBe(false);
  expect(ran.exitCode).toBe(1);
});

test("plan v27: the supervisor stops its log streams and their tails by PID when it ends, after streaming the log", () => {
  const root = join(work, `pg-streams-${runs++}`);
  mkdirSync(root);
  // postgres-start stands in as the cluster's collector writing its first log file.
  const fake = join(root, "recipe");
  writeFileSync(
    fake,
    `#!/bin/sh\nif [ "$1" = postgres-start ]; then mkdir -p "$3/log"; printf 'first collector line\\n' >"$3/log/postgresql.log"; fi\n`
  );
  const served = join(root, "served.log");
  const ran = recipeShell(
    ["st_postgres_request", "st_postgres_serve", "st_postgres_log_stream", "st_now_us"],
    `
st_ts=$1 st_self=$2
bun() { "$ST_BUN" "$@"; }
st_die() { printf '%s\\n' "$*" >&2; exit 1; }
st_refuse() { exit 2; }
children() { local task; for task in /proc/"$1"/task/*/children; do [[ ! -r "$task" ]] || cat "$task"; done; }
st_postgres_serve "$3" >"$5" 2>&1 &
supervisor=$!
st_postgres_request "$3" postgres-start --dir "$4" >/dev/null
# The stream starts a tail at its first look at the new log directory.
tails=()
for ((try = 0; try < 100 && \${#tails[@]} == 0; try++)); do
  for stream in $(children "$supervisor"); do
    for pid in $(children "$stream"); do
      [[ "$(cat "/proc/$pid/comm" 2>/dev/null)" != tail ]] || tails+=("$pid")
    done
  done
  sleep 0.1
done
touch "$3/done"
wait "$supervisor"
left=()
for pid in "\${tails[@]}"; do ! kill -0 "$pid" 2>/dev/null || left+=("$pid"); done
# A tail left running is ended here, so this run ends whatever it finds.
((\${#left[@]} == 0)) || kill "\${left[@]}"
printf 'tails=%s\\nleft=%s\\n' "\${tails[*]}" "\${left[*]}"`,
    [SCRIPT, fake, join(root, "control"), join(root, "pg"), served],
    { ST_BUN: process.execPath }
  );
  expect(ran.exitCode).toBe(0);
  const said = ran.stdout.toString();
  expect(said).toMatch(/^tails=\d+$/m);
  expect(said).toContain("\nleft=\n");
  const streamed = readFileSync(served, "utf8");
  expect(streamed).toContain(` postgres-log ${join(root, "pg", "log", "postgresql.log")}\n`);
  expect(streamed).toContain("first collector line\n");
}, 20_000);

test("the lock-wait phase bound ends a site that never finishes, and a late rejection after it is not unhandled", async () => {
  // A bound already spent ends at the next timer turn, whatever the site does.
  const stuck = Promise.withResolvers<string>();
  expect(await withinBound(stuck.promise, 0)).toBe("phase bound");
  // A drive abandoned at the bound rejects later, as its sessions close: the race already ended,
  // and one turn of the event loop with no handler of the test's own shows it is handled.
  const late = Promise.withResolvers<string>();
  expect(await withinBound(late.promise, 0)).toBe("phase bound");
  late.reject(new Error("connection closed"));
  const turn = Promise.withResolvers<void>();
  setImmediate(() => turn.resolve());
  await turn.promise;
  // Within the bound the site's own record is the answer, and an infinite bound changes nothing.
  expect(await withinBound(Promise.resolve("record"), 1000)).toBe("record");
  expect(await withinBound(Promise.resolve("record"), Number.POSITIVE_INFINITY)).toBe("record");
  await expect(withinBound(Promise.reject(new Error("site failed")), 1000)).rejects.toThrow(
    "site failed"
  );
});

test("each site's attempt bound is ten times smoke 6's slowest site, never below its own hold and wait bounds", () => {
  // `inputs` wrote the whole lock-wait plan; the test's type names only the fields it reads.
  const plan = inputs.lock_waits as unknown as Parameters<typeof siteBounds>[0];
  const bounds = siteBounds(plan);
  expect(Object.keys(bounds).length).toBe(plan.sites.length);
  // A BOOT site's documented bounds (8 s hold, 300 s boot reach, 300 s boot and 240 s completion)
  // sit under the measured 336 s times 10; a COMMAND site's 3600 s command bound does not.
  expect(bounds["park-link-reads"]).toBe(3360);
  expect(bounds["room-backfill-block-ids"]).toBe(8 + 300 + 3600);
  expect(Math.min(...Object.values(bounds))).toBe(3360);
});

test("lock-waits takes --capture beside --phase-limit-s, as the drive passes both, and reaches its fixture check", () => {
  const dir = join(work, `lock-waits-flags-${runs++}`);
  mkdirSync(dir, { recursive: true });
  const inputsPath = join(dir, "inputs.json");
  writeFileSync(inputsPath, JSON.stringify(inputs));
  // A fixture other than the one the inputs name: the phase refuses it before it connects to
  // anything, after it has read every flag, the capture record among them.
  const fixturePath = join(dir, "fixture.json");
  writeFileSync(fixturePath, JSON.stringify({ fingerprint: "1".repeat(64) }));
  const capturePath = join(dir, "capture.json");
  writeFileSync(
    capturePath,
    JSON.stringify({ installed_us: 1, removed_us: null, tables: 0, row_tables: [] })
  );
  const out = join(dir, "lock-waits.json");
  const refused = Bun.spawnSync(
    [
      process.execPath,
      SCRIPT,
      "lock-waits",
      "--url",
      "http://127.0.0.1:9",
      "--token-env",
      "ST_FLAGS_TOKEN",
      "--database-env",
      "ST_FLAGS_DATABASE",
      "--stats-env",
      "ST_FLAGS_DATABASE",
      "--inputs",
      inputsPath,
      "--fixture",
      fixturePath,
      "--capture",
      capturePath,
      "--out",
      out,
      "--phase-limit-s",
      "60",
    ],
    {
      env: {
        ...process.env,
        ST_FLAGS_TOKEN: "token",
        ST_FLAGS_DATABASE: "host=127.0.0.1 port=9 user=nobody dbname=nothing",
      },
    }
  );
  const stderr = refused.stderr.toString();
  expect(stderr).toContain(
    "short-transactions lock-waits: the inputs name another fixture than --fixture holds"
  );
  expect(stderr).not.toContain("unknown flag");
  expect(refused.exitCode).toBe(2);
  expect(existsSync(out)).toBe(false);
});

test("a whole-phase timeout marker fails the run even when every saved site record looks complete", () => {
  const dir = writeRun({});
  writeFileSync(
    join(dir, "lock-waits-bound.json"),
    JSON.stringify({
      limit_s: 14400,
      status: 124,
      failure: "the lock-wait phase exceeded its 14400 s bound",
    })
  );
  const result = analyze(dir, "head");
  expect(result.exit).toBe(1);
  expect(result.failures).toContain(
    "lock-wait phase bound: the lock-wait phase exceeded its 14400 s bound"
  );
});

/**
 * lockWaitPhase runs the drive's st_lock_wait_phase with LIMIT over COMMAND in st_out, and
 * answers the shell's result, its lock_status line and the marker it wrote, if any.
 */
function lockWaitPhase(stOut: string, limit: number, command: string[], env = {}) {
  mkdirSync(join(stOut, "logs"), { recursive: true });
  const ran = recipeShell(
    ["st_lock_wait_phase", "st_log", "st_now_us"],
    `
set -euo pipefail
st_ts=$1 st_out=$2 limit=$3
shift 3
bun() { "$ST_BUN" "$@"; }
lock_status=0
st_lock_wait_phase "$limit" "$@"
printf 'lock_status=%s\\n' "$lock_status"`,
    [SCRIPT, stOut, String(limit), ...command],
    { ST_BUN: process.execPath, ...env }
  );
  const marker = join(stOut, "lock-waits-bound.json");
  return {
    ran,
    status: /lock_status=(\d+)/.exec(ran.stdout.toString())?.[1],
    bound: existsSync(marker) ? JSON.parse(readFileSync(marker, "utf8")) : null,
  };
}

/** The analysis of a passing head run beside the marker a phase wrote, as the drive runs it. */
function analyzedWithBound(bound: unknown): Analysis {
  const dir = writeRun({});
  writeFileSync(join(dir, "lock-waits-bound.json"), JSON.stringify(bound));
  return analyze(dir, "head");
}

test("the phase's timeout keeps each lane's attempt in flight, and the analysis names every one", () => {
  const stOut = join(work, `phase-in-flight-${runs++}`);
  // Two lanes in one wave: lane 1's second attempt at a site, its first attempt ended and needing a
  // drive again, and lane 2's first attempt at another site. Neither lane's write removes the other's.
  const inFlight = {
    "1": {
      lane: 1,
      site: "issue-create",
      site_number: 2,
      sites: 3,
      attempt: 2,
      started_us: T0,
      finished_attempts: [{ id: "issue-create", failures: [] }],
      not_driven_whole: ["issue-create", "agent-state"],
      stopped: null,
    },
    "2": {
      lane: 2,
      site: "agent-state",
      site_number: 3,
      sites: 3,
      attempt: 1,
      started_us: T0,
      finished_attempts: [],
      not_driven_whole: ["issue-create", "agent-state"],
      stopped: null,
    },
  };
  const phase = join(work, `phase-in-flight-${runs++}.sh`);
  writeFileSync(
    phase,
    `printf '%s' '${JSON.stringify({ version: 4, waits: [{ id: "edit-owner" }], in_flight: inFlight })}' >"$1/lock-waits.json"\necho "start issue-create (site 2 of 3)"\nexec sleep 30\n`
  );
  const { ran, status, bound } = lockWaitPhase(stOut, 1, ["bash", phase, stOut]);
  expect(ran.exitCode).toBe(0);
  expect(status).toBe("124");
  expect(readFileSync(join(stOut, "logs/lock-waits.log"), "utf8")).toContain(
    "start issue-create (site 2 of 3)"
  );
  expect(bound).toMatchObject({
    limit_s: 1,
    status: 124,
    deadline_reached: true,
    in_flight: inFlight,
  });
  expect(bound.failure).toMatch(
    /^the lock-wait phase reached its 1 s bound and ended with exit 124 after \d+ s; unfinished sites cannot count$/
  );
  expect(analyzedWithBound(bound).failures).toContain(
    `lock-wait phase bound: ${bound.failure}; lane 1 site issue-create (2 of 3) was in flight at attempt 2, after 1 attempts of it that ended (kept in lock-waits.json), and 2 sites were not driven whole; lane 2 site agent-state (3 of 3) was in flight at attempt 1, after 0 attempts of it that ended (kept in lock-waits.json), and 2 sites were not driven whole`
  );
}, 20_000);

test("a KILL before the phase's bound is recorded as a kill, not as its bound, with the attempt in flight", () => {
  const stOut = join(work, `phase-killed-${runs++}`);
  const inFlight = {
    "1": {
      lane: 1,
      site: "edit-owner",
      site_number: 1,
      sites: 3,
      attempt: 1,
      started_us: T0,
      finished_attempts: [],
      not_driven_whole: ["edit-owner", "issue-create", "agent-state"],
      stopped: null,
    },
  };
  // As the OOM killer ends a process: SIGKILL, long before the phase's 30 s bound.
  const phase = join(work, `phase-killed-${runs++}.sh`);
  writeFileSync(
    phase,
    `printf '%s' '${JSON.stringify({ version: 4, waits: [], in_flight: inFlight })}' >"$1/lock-waits.json"\nkill -KILL $$\n`
  );
  const { ran, status, bound } = lockWaitPhase(stOut, 30, ["bash", phase, stOut]);
  expect(ran.exitCode).toBe(0);
  expect(status).toBe("137");
  expect(bound).toMatchObject({
    limit_s: 30,
    status: 137,
    deadline_reached: false,
    in_flight: inFlight,
  });
  expect(bound.failure).toMatch(
    /^the lock-wait phase was killed \(exit 137\) after \d+ s, before its 30 s bound, so not by its timeout; unfinished sites cannot count$/
  );
  const result = analyzedWithBound(bound);
  expect(result.exit).toBe(1);
  expect(result.failures).toContain(
    `lock-wait phase bound: ${bound.failure}; lane 1 site edit-owner (1 of 3) was in flight at attempt 1, after 0 attempts of it that ended (kept in lock-waits.json), and 3 sites were not driven whole`
  );
}, 20_000);

test("lock-waits that its timeout ends before its first site leaves the marker saying it was in its setup", () => {
  const stOut = join(work, `phase-setup-${runs++}`);
  mkdirSync(stOut, { recursive: true });
  // The server under test takes the sign-in's connection and never answers, so lock-waits waits
  // in its setup, before any site, when its bound comes.
  const silent = Bun.listen({ hostname: "127.0.0.1", port: 0, socket: { data() {} } });
  try {
    const plan = inputs.lock_waits as unknown as { sites: { id: string }[] };
    const inputsPath = join(stOut, "inputs.json");
    writeFileSync(
      inputsPath,
      JSON.stringify({
        ...inputs,
        lock_waits: { ...plan, sites: plan.sites.filter(({ id }) => id === "issue-create") },
        // A whole-site time of this recipe's own, so its schedule fits and the phase reaches its
        // setup, where the drive's timeout (2 s, below) ends it.
        lock_wait_times: {
          recipe_sha256: inputs.recipe_sha256,
          rows: [{ id: "issue-create", status: "ok", elapsed_s: 5 }],
          overhead: { setup_s: 5, prepare_s: 1, teardown_s: 5 },
        },
      })
    );
    const fixturePath = join(stOut, "fixture.json");
    writeFileSync(
      fixturePath,
      JSON.stringify({
        fingerprint: inputs.fixture_fingerprint,
        person: "lock-wait-person",
        project: "LWSETUP",
        projects: ["LWSETUP"],
      })
    );
    const capturePath = join(stOut, "capture.json");
    writeFileSync(
      capturePath,
      JSON.stringify({ installed_us: 1, removed_us: null, tables: 0, row_tables: [], failures: [] })
    );
    const { ran, status, bound } = lockWaitPhase(
      stOut,
      2,
      [
        process.execPath,
        SCRIPT,
        "lock-waits",
        "--url",
        `http://127.0.0.1:${silent.port}`,
        "--token-env",
        "ST_SETUP_TOKEN",
        "--database-env",
        "ST_SETUP_DATABASE",
        "--stats-env",
        "ST_SETUP_DATABASE",
        "--inputs",
        inputsPath,
        "--fixture",
        fixturePath,
        "--capture",
        capturePath,
        "--out",
        join(stOut, "lock-waits.json"),
        "--phase-limit-s",
        "60",
      ],
      {
        ST_SETUP_TOKEN: "token",
        ST_SETUP_DATABASE: "host=127.0.0.1 port=9 user=nobody dbname=nothing",
      }
    );
    expect(ran.exitCode).toBe(0);
    expect(status).toBe("124");
    expect(existsSync(join(stOut, "lock-waits.json"))).toBe(false);
    expect(bound).toMatchObject({ limit_s: 2, status: 124, deadline_reached: true });
    expect(bound).not.toHaveProperty("in_flight");
    expect(bound.failure).toMatch(
      /^the lock-wait phase reached its 2 s bound and ended with exit 124 after \d+ s; it wrote no lock-waits\.json, so it ended in its setup, before its first site; unfinished sites cannot count$/
    );
    expect(analyzedWithBound(bound).failures).toContain(`lock-wait phase bound: ${bound.failure}`);
  } finally {
    silent.stop(true);
  }
}, 20_000);

test("drive refuses a --lock-wait-limit past lock-waits' 86400 s before its setup, and takes 86400", () => {
  const root = join(work, `lock-wait-limit-${runs++}`);
  const stubs = join(root, "stubs");
  mkdirSync(stubs, { recursive: true });
  // The commands the drive requires, last on PATH, so a host's own run first; none runs before
  // the refusals this reads.
  for (const name of [
    "bun",
    "cmp",
    "curl",
    "diff",
    "grep",
    "openssl",
    "psql",
    "python3",
    "sha256sum",
    "timeout",
  ]) {
    writeFileSync(join(stubs, name), "#!/bin/sh\nexit 1\n");
    chmodSync(join(stubs, name), 0o755);
  }
  const drive = (limit: string) =>
    Bun.spawnSync(
      [
        "bash",
        join(import.meta.dir, "short-transactions.sh"),
        "drive",
        "--admin-dsn-env",
        "ST_LIMIT_ADMIN",
        "--app-dsn-env",
        "ST_LIMIT_APP",
        "--fixture-dir",
        root,
        "--database",
        "lock_wait_limit_run",
        "--server-commit",
        "0".repeat(40),
        "--loadgen-binary",
        process.execPath,
        "--natsd-binary",
        process.execPath,
        "--listener-binary",
        process.execPath,
        "--oidc-issuer-binary",
        process.execPath,
        "--fixture-buckets-binary",
        process.execPath,
        "--out",
        join(root, `out-${limit}`),
        "--lock-wait-limit",
        limit,
      ],
      { env: { ...process.env, PATH: `${process.env.PATH}:${stubs}` } }
    );
  const past = drive("86401");
  expect(past.stderr.toString()).toContain(
    "short-transactions.sh: --lock-wait-limit must be 1 to 86400"
  );
  expect(past.exitCode).toBe(2);
  expect(existsSync(join(root, "out-86401"))).toBe(false);
  // 86400 passes, and the drive goes on to its next refusal: this directory holds no fixture.
  const at = drive("86400");
  expect(at.stderr.toString()).toContain(
    "short-transactions.sh: --fixture-dir holds no fixture.json"
  );
  expect(at.stderr.toString()).not.toContain("--lock-wait-limit must");
  expect(at.exitCode).toBe(2);
});

test("the early window summary uses the analysis' exact embedding-commit pair without a full analysis", () => {
  const dir = writeRun({});
  const out = join(dir, "window-summary.json");
  const result = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "window-summary",
    "--run",
    dir,
    "--out",
    out,
  ]);
  expect(result.exitCode).toBe(0);
  expect(JSON.parse(readFileSync(out, "utf8"))).toMatchObject({
    observation_only: true,
    embedding_commit: { valid: true, ms_per_block_read: 25 / 30 },
  });
  expect(existsSync(join(dir, "analysis.json"))).toBe(false);
  const before = JSON.parse(readFileSync(join(dir, "statements-measured-start.json"), "utf8"));
  before[0].stats_since = "2020-01-01 00:00:00+00";
  writeFileSync(join(dir, "statements-measured-start.json"), JSON.stringify(before));
  const invalid = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "window-summary",
    "--run",
    dir,
    "--out",
    out,
  ]);
  expect(invalid.exitCode).toBe(1);
  expect(JSON.parse(readFileSync(out, "utf8")).embedding_commit.valid).toBe(false);
});

test("review finding 1: a retried BOOT retains both observer starts and the first attempt's bad records for collection", () => {
  const root = join(work, `retry-logs-${runs++}`);
  const logs = join(root, "harness", "logs");
  const output = join(root, "out");
  mkdirSync(logs, { recursive: true });
  mkdirSync(join(output, "logs"), { recursive: true });
  const fixture = JSON.parse(
    readFileSync(
      join(import.meta.dir, "../internal/dispatch/longtx/testdata/cloud-logging-export.json"),
      "utf8"
    )
  ) as {
    resource: { labels: { pod_name: string } };
    textPayload: string;
  }[];
  const first = fixture
    .filter((line) => line.resource.labels.pod_name === "dispatch-hardening-pod")
    .map((line) => line.textPayload)
    .join("\n");
  const second = fixture
    .filter((line) => line.resource.labels.pod_name === "dispatch-quiet-pod")
    .map((line) => line.textPayload)
    .join("\n");
  const log = join(root, "fixture.log");
  const library = join(root, "lib.sh");
  const script = join(root, "boot.sh");
  writeFileSync(
    library,
    `
baseline_read_listen_limit() { :; }
baseline_read_extra_env() { :; }
baseline_boot() {
  cat "$ST_FIXTURE_LOG" >"$baseline_work/logs/$1.log"
  baseline_boot_pid=""
  baseline_boot_url="http://127.0.0.1:1"
}
`
  );
  const env = {
    ST_BOOT_LIB: library,
    ST_BOOT_WORKSPACE: root,
    ST_BOOT_WORK: join(root, "harness"),
    ST_BOOT_TOKEN: "",
    ST_BOOT_SIGNIN_KEY: "",
    ST_BOOT_LISTEN_LIMIT: "1",
    ST_BOOT_EXTRA_ENV: "",
    ST_BOOT_BINARY: "/bin/echo",
    ST_BOOT_DATABASE_URL: "",
    ST_FIXTURE_LOG: log,
  };
  const made = recipeShell(["st_write_boot_script"], 'st_write_boot_script "$1"', [script], env);
  expect(made.exitCode).toBe(0);
  writeFileSync(log, first);
  expect(Bun.spawnSync(["bash", script, "boot-parent-status-fix"], { env }).exitCode).toBe(0);
  writeFileSync(log, second);
  expect(Bun.spawnSync(["bash", script, "boot-parent-status-fix"], { env }).exitCode).toBe(0);
  const collected = recipeShell(
    ["st_copy_server_logs"],
    `
declare -A st_log_names=()
baseline_work="$1"
st_out="$2"
st_copy_server_logs
`,
    [join(root, "harness"), output],
    env
  );
  expect(collected.exitCode).toBe(0);
  expect(
    readFileSync(join(output, "logs/boot-parent-status-fix-paused-attempt-1.log"), "utf8")
  ).toBe(first);
  expect(readFileSync(join(output, "logs/boot-parent-status-fix.log"), "utf8")).toBe(second);
  expect(first).toContain('msg="dispatch: transaction observer started"');
  expect(second).toContain('msg="dispatch: transaction observer started"');
  expect(first).toContain('msg="dispatch: transaction open longer than 5s"');
  expect(first).toContain('msg="dispatch: transaction observation incomplete"');
  // Commands reuse the same preservation path; observer-bearing command logs are R3 sources too.
  writeFileSync(join(logs, "command-project-owner.log"), "first command\n");
  expect(
    Bun.spawnSync(
      ["bash", script, "command-project-owner", "--command", "project-owner", "LW", "fixture"],
      { env }
    ).exitCode
  ).toBe(0);
  expect(readFileSync(join(logs, "command-project-owner-paused-attempt-1.log"), "utf8")).toBe(
    "first command\n"
  );
});

test("the boot script runs restore-answered-asks for one project under its own application name, and refuses any other shape", () => {
  const root = join(work, `restore-command-${runs++}`);
  const harness = join(root, "harness");
  mkdirSync(join(harness, "logs"), { recursive: true });
  // The binary stands in for envoy-dispatch: it prints the name and the database it was given.
  const binary = join(root, "envoy-dispatch");
  writeFileSync(binary, `#!/bin/sh\nprintf '%s|%s|%s\\n' "$PGAPPNAME" "$DATABASE_URL" "$*"\n`);
  chmodSync(binary, 0o755);
  const library = join(root, "lib.sh");
  writeFileSync(library, "baseline_read_listen_limit() { :; }\nbaseline_read_extra_env() { :; }\n");
  const script = join(root, "boot.sh");
  const env = {
    ST_BOOT_LIB: library,
    ST_BOOT_WORKSPACE: root,
    ST_BOOT_WORK: harness,
    ST_BOOT_TOKEN: "",
    ST_BOOT_SIGNIN_KEY: "",
    ST_BOOT_LISTEN_LIMIT: "1",
    ST_BOOT_EXTRA_ENV: "",
    ST_BOOT_BINARY: binary,
    ST_BOOT_DATABASE_URL: "postgres://fixture",
  };
  expect(
    recipeShell(["st_write_boot_script"], 'st_write_boot_script "$1"', [script], env).exitCode
  ).toBe(0);
  const name = "command-decisions-restore-issue";
  const ran = Bun.spawnSync(
    ["bash", script, name, "--command", "restore-answered-asks", "--project", "LWABCDEF"],
    { env }
  );
  expect(ran.exitCode).toBe(0);
  expect(readFileSync(join(harness, "logs", `${name}.log`), "utf8")).toBe(
    "short-transactions-restore-answered-asks|postgres://fixture|restore-answered-asks --project LWABCDEF\n"
  );
  for (const args of [
    ["restore-answered-asks", "LWABCDEF"],
    ["restore-answered-asks", "--project", "LWABCDEF", "--dry-run"],
    ["convert-decisions", "--project", "LWABCDEF"],
  ]) {
    expect(
      Bun.spawnSync(["bash", script, "command-refused", "--command", ...args], { env }).exitCode
    ).toBe(2);
  }
});

test("an R3 confirmed-long record fails the head whichever source log, a preserved paused attempt's included, holds it", () => {
  const c = retriedRun("edit-owner", () => {});
  c.r3 = {
    Transactions: [
      {
        ...r3Of(headTry(sites().findIndex((site) => site.id === "edit-owner")) as Tx),
        Source: "boot-edit-owner-paused-attempt-1.log",
      },
    ],
  };
  const result = analyze(writeRun(c), "head");
  expect(result.failures).toContainEqual(
    expect.stringMatching(/^R3 confirmed an? owner-lock transaction long/)
  );
});

test("an R3 coverage record fails the head no longer, whichever source log, a preserved paused attempt's included, holds it", () => {
  const c = retriedRun("edit-owner", () => {});
  c.r3 = {
    Coverage: [
      {
        Source: "boot-edit-owner-paused-attempt-1.log",
        Kind: "coverage",
        Reason: "unresolved",
      },
    ],
  };
  const result = analyze(writeRun(c), "head");
  expect(result.failures.join("\n")).not.toContain("R3 reports 1 coverage records");
});

test("review finding 4 (v18 review): R3 receives preserved serving logs and observed command logs, but lists unobserved commands separately", () => {
  const root = join(work, `r3-sources-${runs++}`);
  const out = join(root, "out");
  mkdirSync(join(out, "logs"), { recursive: true });
  for (const name of [
    "boot1.log",
    "measured.log",
    "boot-parent-status-fix.log",
    "boot-parent-status-fix-paused-attempt-1.log",
    "boot-edit-owner-contention-paused-attempt-2.log",
    "command-project-owner.log",
    "command-project-owner-paused-attempt-1.log",
  ])
    writeFileSync(join(out, "logs", name), `${name}\n`);
  for (const name of ["command-observed.log", "command-observed-paused-attempt-1.log"])
    writeFileSync(
      join(out, "logs", name),
      name.includes("paused")
        ? '{"msg": "dispatch: transaction observer started", "process": "command"}\n'
        : 'time=2026-12-10T00:00:00Z level=INFO msg="dispatch: transaction observer started" process=command\n'
    );
  // The reader stands in for R3's: it records the arguments of each call, one per line.
  const reader = join(root, "reader.sh");
  writeFileSync(
    reader,
    `#!/bin/sh\nprintf '%s\\n' "$@" >>"${join(root, "calls.txt")}"\nprintf '%s\\n' '{}'\n`
  );
  chmodSync(reader, 0o755);
  const ran = recipeShell(
    ["st_r3_drive_readings", "st_r3_reading"],
    'st_log() { :; }\nst_die() { printf "%s\\n" "$*" >&2; exit 1; }\nst_out="$1"\nst_work="$1"\nst_ts="$3"\nst_r3_drive_readings "$2" 2026-12-10T00:00:00Z 2026-12-10T00:01:00Z 2026-12-10T00:01:00Z 2026-12-10T00:02:00Z',
    [out, reader, SCRIPT],
    {}
  );
  expect(ran.exitCode).toBe(0);
  const calls = readFileSync(join(root, "calls.txt"), "utf8").split("\n");
  // Each of the two readings runs the reader twice (JSON, then text), each over every source.
  for (const name of [
    "boot1.log",
    "measured.log",
    "boot-parent-status-fix.log",
    "boot-parent-status-fix-paused-attempt-1.log",
    "boot-edit-owner-contention-paused-attempt-2.log",
    "command-observed.log",
    "command-observed-paused-attempt-1.log",
  ])
    expect(calls.filter((arg) => arg === join(out, "logs", name)).length).toBeGreaterThanOrEqual(4);
  expect(calls.some((arg) => arg.includes("command-project-owner"))).toBe(false);
  expect(JSON.parse(readFileSync(join(out, "r3-sources.json"), "utf8"))).toMatchObject({
    sources: {
      command: ["logs/command-observed-paused-attempt-1.log", "logs/command-observed.log"],
    },
    not_sources: {
      command: [
        "logs/command-project-owner-paused-attempt-1.log",
        "logs/command-project-owner.log",
      ],
      reason: "no R3 observer",
    },
  });
  for (const name of ["r3-cold", "r3"])
    expect(readFileSync(join(out, `${name}.status`), "utf8")).toBe("0\n");
});

/**
 * Replay native R3 verdict fixtures at the reader boundary only if the shell supplied their source
 * log. The selector and the final analysis are the actual recipe code; R3 parsing itself belongs
 * to longtx's real-log tests. This lets a missing source cause a false pass in the negative control.
 */
function analyzeSelectedR3Source(kind: "observed-command" | "unobserved-command" | "serving") {
  const name = kind === "serving" ? "boot-unobserved.log" : `command-${kind}-paused-attempt-1.log`;
  const source = `logs/${name}`;
  const waiter = headTry(sites().findIndex((planned) => planned.id === "decisions-restore-issue"));
  if (waiter === null) throw new Error("the restore drive has no waiter fixture");
  const dir = writeRun({
    r3:
      kind === "observed-command"
        ? { Transactions: [{ ...r3Of(waiter), Source: source }] }
        : { Coverage: [{ Source: source, Kind: "coverage", Reason: "no observer start" }] },
  });
  const root = join(work, `r3-selected-${runs++}`);
  mkdirSync(root);
  mkdirSync(join(dir, "logs"), { recursive: true });
  // The measured boot also took the span setting, as every boot of a run does.
  for (const serving of ["boot1.log", "measured.log"])
    writeFileSync(
      join(dir, "logs", serving),
      `${serving === "measured.log" ? `${SPAN_BOOT.join("\n")}\n` : ""}time=2026-12-10T00:00:00Z level=INFO msg="dispatch: transaction observer started" process=serving\n`
    );
  writeFileSync(
    join(dir, source),
    kind === "observed-command"
      ? 'time=2026-12-10T00:00:00Z level=INFO msg="dispatch: transaction observer started" process=command\n'
      : "operator output with no observer\n"
  );
  const bad = readFileSync(join(dir, "r3.json"), "utf8");
  writeFileSync(join(root, "selected.json"), bad);
  writeFileSync(
    join(root, "clean.json"),
    JSON.stringify({ ...JSON.parse(bad), Pass: true, Transactions: [], Coverage: [] })
  );
  writeFileSync(join(root, "cold.json"), readFileSync(join(dir, "r3-cold.json")));
  const reader = join(root, "reader.sh");
  writeFileSync(
    reader,
    `#!/bin/sh
if [ "$3" = cold-fixture ]; then cat "${join(root, "cold.json")}"; exit 0; fi
for arg do
  if [ "$arg" = "${join(dir, source)}" ]; then cat "${join(root, "selected.json")}"; exit 1; fi
done
cat "${join(root, "clean.json")}"
`
  );
  chmodSync(reader, 0o755);
  const collected = recipeShell(
    ["st_r3_drive_readings", "st_r3_reading"],
    'st_log() { :; }\nst_die() { printf "%s\\n" "$*" >&2; exit 1; }\nst_out="$1"\nst_work="$2"\nst_ts="$3"\nst_r3_drive_readings "$4" cold-fixture cold-end measured-fixture measured-end',
    [dir, root, SCRIPT, reader],
    {}
  );
  expect(collected.exitCode).toBe(0);
  const inventory = JSON.parse(readFileSync(join(dir, "r3-sources.json"), "utf8"));
  const run = JSON.parse(readFileSync(join(dir, "run.json"), "utf8"));
  run.r3_sources = inventory;
  writeFileSync(join(dir, "run.json"), JSON.stringify(run));
  return { inventory, source, result: analyze(dir, "head") };
}

test("an observed command's confirmed-long R3 record is forwarded and fails the run", () => {
  const { source, inventory, result } = analyzeSelectedR3Source("observed-command");
  expect(inventory.sources.command).toContain(source);
  expect(result.failures).toContainEqual(
    expect.stringMatching(/^R3 confirmed an? owner-lock transaction long/)
  );
  expect(result.verdict).toBe("fail");
  expect(result.exit).toBe(1);
});

test("an unobserved operator command is listed as no R3 observer and creates no coverage failure", () => {
  const { source, inventory, result } = analyzeSelectedR3Source("unobserved-command");
  expect(inventory.sources.command).toEqual([]);
  expect(inventory.not_sources).toEqual({ command: [source], reason: "no R3 observer" });
  expect(result.failures).toEqual([]);
  expectProtectedPathsPass(result);
});

test("a serving process with no observer start remains an R3 source, and its coverage record fails nothing now that the database's timer proves coverage", () => {
  const { source, inventory, result } = analyzeSelectedR3Source("serving");
  expect(inventory.sources.serving).toContain(source);
  expect(inventory.not_sources.command).toEqual([]);
  expect(result.failures).toEqual([]);
  expect(result.exit).toBe(0);
});

test("review finding 6: a clock record without its final counts is not complete evidence", () => {
  const result = analyze(writeRun({ clock: { gaps: [], truncated: true } }), "head");
  expect(result.failures.join("\n")).toContain("clock sampler has no final counts");
});

test("recovery authentication uses a PostgreSQL SCRAM verifier, never plaintext credential DDL", () => {
  // Independent hashlib/hmac SHA-256 reference for this fixed, non-secret test password and salt.
  expect(postgresScramVerifier("test-password", Buffer.from("fixed-test-salt"))).toBe(
    "SCRAM-SHA-256$4096:Zml4ZWQtdGVzdC1zYWx0$t9UsBPKG4u0bu1u1dvI4Xpnk1SvZuSVZ0Zkre/3/Ywo=:RMi/amGohXc+hUOyC4l682mTlXB7jrzPf3Gb+WfxnpI="
  );
});

test("v18: emulation records distinct HNSW and document_search GIN evidence without claiming a Cloud SQL failover", () => {
  const result = analyzeCold(writeRun({ coldCase: { case: "failover" } }), "head");
  expect(result.failures).toEqual([]);
  expect(result.cold_case).toMatchObject({
    interpretation: "owner's accepted emulation stand-in; not an observed Cloud SQL failover",
    failover_margin_ms: 2500,
    judged_window: { from: new Date(COLD_START / 1000).toISOString() },
    relation_cases: {
      hnsw_insert_limits: expect.arrayContaining([expect.objectContaining({ method: "hnsw" })]),
      version_insert_gin_setting: expect.arrayContaining([
        expect.objectContaining({ method: "gin", options: ["fastupdate=off"] }),
      ]),
    },
  });
});

/** This transaction's ordinary sampling lifetime upper bound is 2450 ms before the one change. */
const MARGIN_TX: Tx = {
  pid: 2902,
  vxid: "29/2",
  from: COLD_START + 0.25 * S,
  to: COLD_START + 2.55 * S,
  query: "select 1 from issues where key = $1",
};

test("v18: a lifetime upper bound the samples infer past 2.5 s fails the failover margin no longer: the database's timer proves lengths there (Timer 3 holds its 2.5 s)", () => {
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "failover" },
      transactions: [MARGIN_TX],
      sampleTime: (time) => {
        if (time === MARGIN_TX.from - 0.05 * S) return time - 50_000;
        if (time === MARGIN_TX.to + 0.1 * S) return time + 1000;
        return time;
      },
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
  expect(result.exit).toBe(0);
});

test("v18: an untied observed 2.7 s server transaction fails without a fabricated R3 long record", () => {
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "failover" },
      transactions: [{ ...MARGIN_TX, to: MARGIN_TX.from + 2.7 * S }],
    }),
    "head"
  );
  expect(result.failures.join("\n")).toContain("emulated failover margin:");
  expect(result.failures.join("\n")).toContain("observed age 2700 ms");
  expect(result.failures.join("\n")).not.toContain("R3 confirmed");
});

test("v18: restart still permits the same 2.7 s transaction below its unchanged 5 s bound", () => {
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "restart" },
      transactions: [{ ...MARGIN_TX, to: MARGIN_TX.from + 2.7 * S }],
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
});

test("v18: a hidden upper bound of 2.5 s fails without an observed 2.5 s age", () => {
  const from = COLD_START + 2.4 * S;
  const gap = { from, to: from + 0.3 * S };
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "failover" },
      missedSamples: gap,
      clock: { gaps: [gap] },
      extraTimeUs: 3 * S,
      transactions: [{ ...MARGIN_TX, from: from - 2.15 * S, to: from }],
    }),
    "head"
  );
  expect(result.failures.join("\n")).toContain("emulated failover margin:");
  expect(result.failures.join("\n")).toContain("observed age 2150 ms");
  expect(result.v12?.node_pauses).toContainEqual(
    expect.objectContaining({
      hidden: expect.arrayContaining([
        expect.objectContaining({
          observed_age_last_seen_ms: 2150,
          lifetime_upper_bound_ms: 2500,
        }),
      ]),
    })
  );
  expect(result.failures.join("\n")).not.toContain("counts as open more than 5 s");
});

test("v18: a transaction before client release is not hidden by moving the margin to release", () => {
  const result = analyzeCold(
    writeRun({
      coldCase: {
        case: "failover",
        recoverySnapshot: (snapshot) => {
          snapshot.snapshot_started_us = COLD_START + 0.2 * S;
          snapshot.snapshot_completed_us = COLD_START + 3 * S;
          snapshot.client_release_us = COLD_START + 3.1 * S;
          snapshot.release_verified_us = COLD_START + 3.2 * S;
          snapshot.other_sessions_before = [{ pid: MARGIN_TX.pid }];
        },
      },
      transactions: [{ ...MARGIN_TX, from: COLD_START + 0.05 * S, to: COLD_START + 2.75 * S }],
    }),
    "head"
  );
  expect(result.failures.join("\n")).toContain("emulated failover margin:");
  expect(result.exit).toBe(1);
});

for (const [name, change] of [
  [
    "an admitted real-login probe",
    (snapshot: RecoverySnapshot) => {
      if (snapshot.probes[0]) snapshot.probes[0].blocked = false;
    },
  ],
  [
    "a concurrent session",
    (snapshot: RecoverySnapshot) => {
      snapshot.other_sessions_after = [{ pid: 99 }];
    },
  ],
  [
    "a general trust rule",
    (snapshot: RecoverySnapshot) => {
      if (snapshot.rules[3]) snapshot.rules[3].auth_method = "trust";
    },
  ],
  [
    "release before snapshot completion",
    (snapshot: RecoverySnapshot) => {
      snapshot.snapshot_completed_us = CLIENT_RELEASE + 1;
    },
  ],
  [
    "a first counter read after release",
    (snapshot: RecoverySnapshot) => {
      snapshot.statements_completed_us = CLIENT_RELEASE + 1;
    },
  ],
  [
    "an un-restored configuration",
    (snapshot: RecoverySnapshot) => {
      snapshot.hba_restored_sha256 = "c".repeat(64);
    },
  ],
  [
    "an extra prewarm",
    (snapshot: RecoverySnapshot) => {
      snapshot.prewarms = ["embeddings_cosine"];
    },
  ],
] as const) {
  test(`v18: ${name} makes the emulation incomplete`, () => {
    const result = analyzeCold(
      writeRun({
        coldCase: { case: "failover", recoverySnapshot: change },
      }),
      "head"
    );
    expect(result.verdict).toBe("incomplete");
    expect(result.exit).toBe(1);
  });
}

test("v18: a missing isolated snapshot is no emulated failover evidence", () => {
  const result = analyzeCold(
    writeRun({ coldCase: { case: "failover", recoverySnapshot: null } }),
    "head"
  );
  expect(result.cold_case).toMatchObject({
    incomplete: [expect.stringMatching(/isolated post-recovery buffer snapshot is missing/)],
  });
  expect(result.exit).toBe(1);
});

test("v18: whole-database mincore tolerance cannot hide a resident target file", () => {
  const result = analyzeCold(
    writeRun({
      coldCase: {
        case: "failover",
        residency: {
          relation_files: recoverySnapshot().relations.map((relation) => ({
            relation: relation.relation,
            pages: 100,
            resident_after: relation.relation === "document_search_vector" ? 1 : 0,
          })),
        },
      },
    }),
    "head"
  );
  expect(result.cold_case?.incomplete).toContainEqual(
    expect.stringMatching(/mincore does not show every named/)
  );
});

test("v18: accidental failover priming is rejected rather than hidden outside the counter pair", () => {
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "failover", primedCalls: 1 },
    }),
    "head"
  );
  expect(result.cold_case?.incomplete).toContainEqual(
    expect.stringMatching(/the emulated failover ran a priming\/planning warm-up/)
  );
});

test("v21: an absent failover start entry pairs when its end entry proves it was hidden", () => {
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "failover" },
      measuredStartStatements: [],
    }),
    "head"
  );
  expect(result.pressure.time_per_block_read.measured_window).toMatchObject({
    valid: true,
    hidden_start_entry: {
      rule: "Verification v21",
      start_read_us: COLD_LOAD_END,
      start_read_source: "run.json cold_load_end_us",
    },
  });
  expect(result.failures).toEqual([]);
  expect(result.exit).toBe(0);
});

test("a site's cleanup exception is recorded without discarding later cleanups or later site records", async () => {
  const n = sites().findIndex((planned) => planned.id === "edit-owner");
  const record = wait(site("edit-owner"), [headTry(n) as Tx]);
  let laterCleanup = false;
  await runSiteCleanups(record, [
    () => {
      throw new Error("cannot call populate_composite on a scalar");
    },
    () => {
      laterCleanup = true;
    },
  ]);
  expect(laterCleanup).toBe(true);
  expect(record.failures).toContain(
    "site cleanup failed: cannot call populate_composite on a scalar"
  );
  const result = analyze(
    writeRun({
      waits: headWaits().map((other) => (other.id === record.id ? record : other)),
    }),
    "head"
  );
  expect(result.exit).toBe(1);
  expect(result.lock_waits).toHaveLength(sites().length);
  expect(result.failures).toEqual([
    expect.stringMatching(/^moved wait edit-owner was not driven: site cleanup failed:/),
  ]);
});

test("an unexplained contention gap is retried but a clean retry cannot erase that coverage failure", () => {
  const c = retriedRun("edit-owner", () => {});
  delete c.missedSamples;
  c.clock = { gaps: [] };
  const dir = writeRun(c);
  const final = c.waits?.find((record) => record.id === "edit-owner");
  const prior = (final?.paused_attempts as WaitRecord[] | undefined)?.[0];
  if (prior === undefined) throw new Error("the retry fixture has no prior attempt");
  expect(driveNeedsRetry(prior, pauseInput(dir))).toBe(true);
  const result = analyze(dir, "head");
  expect(result.failures.join("\n")).toContain("coverage gap 300 ms");
  expect(result.failures.join("\n")).toContain("not a node pause proved by every sampler");
  expect(result.exit).toBe(1);
});

test("a clock query in flight at the planned stop is classified by its bounded failure time", () => {
  const at = COLD_STOP + 0.01 * S;
  const result = analyzeCold(
    writeRun({
      coldCase: { case: "restart" },
      clock: {
        gaps: [],
        errors: [
          {
            t_us: at,
            paced: [COLD_STOP - 20_000, COLD_STOP - 20_000, COLD_STOP - 20_000, at],
            message: "connection ended at the deliberate stop",
          },
        ],
      },
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
});

/**
 * The R3 path of a meaning transaction's opening from caller, as each build logs it
 * (meaningOpening): the head's beginMeaningScan calls beginSearchScan through beginSearchRead.
 */
const MEANING_STACKS = {
  base: (caller: string) =>
    `dispatch/api.(*server).beginSearchScan search.go:1223 < dispatch/api.(*server).beginMeaningScan < dispatch/api.(*server).${caller}`,
  head: (caller: string) =>
    `dispatch/api.(*server).beginSearchScan search.go:1312 < dispatch/api.(*server).beginSearchRead < dispatch/api.(*server).beginMeaningScan < dispatch/api.(*server).${caller}`,
};

/** The R3 path of a keyword scan's opening, as each build logs it. */
const KEYWORD_STACKS = {
  base: "dispatch/api.(*server).beginSearchScan search.go:1223 < dispatch/api.(*server).beginKeywordScan < dispatch/api.(*server).runKeywordSearch < dispatch/api.(*server).runKeywordsOnly",
  head: "dispatch/api.(*server).beginSearchScan search.go:1312 < dispatch/api.(*server).beginSearchRead < dispatch/api.(*server).runKeywordSearch < dispatch/api.(*server).runKeywordsOnly",
};

/**
 * This catalog is synthetic test evidence, not a catalog for a real server build or run. It is
 * written where a drive's generation leaves it, with the generation recorded as having run and the
 * catalog's sha256 as the drive records it once the generator ends, unless change sets one. Its
 * one entry is a meaning statement no path outside the exclusion sends, so a valid catalog ties its
 * query_id (Verification v25) and a case's one change is all that can keep it from tying.
 */
function syntheticMeaningCatalog(
  dir: string,
  tx: Tx,
  change: (catalog: MeaningCatalog, run: Record<string, unknown>) => void = () => {}
): string {
  const run = JSON.parse(readFileSync(join(dir, "run.json"), "utf8"));
  const text = tx.statementRuns?.[0]?.query ?? tx.query;
  const catalog: MeaningCatalog = {
    commit: run.server_commit,
    binary_sha256: run.server_binary_sha256,
    database: { ...run.database_identity },
    generator: `synthetic-fixture@${"f".repeat(40)}`,
    entries: [
      {
        function: "runMeaningSearch",
        opened_by: "beginMeaningScan",
        query_id: tx.statementRuns?.[0]?.queryId ?? tx.queryId ?? "42",
        statement: "meaning",
        keyword_only_shared: false,
        outside_exclusion_shared: false,
        sharing_evidence: "synthetic: the tested commit sends it only from runMeaningSearch",
        text,
        text_sha256: createHash("sha256").update(text).digest("hex"),
      },
    ],
  };
  run.meaning_catalog = "meaning-catalog.json";
  const generation: Record<string, unknown> = {
    ran: true,
    command: "synthetic test fixture",
    command_sha256: "e".repeat(64),
    status: 0,
    started_us: T0 + 50_000,
    ended_us: T0 + 100_000,
  };
  run.meaning_catalog_generation = generation;
  change(catalog, run);
  const path = join(dir, "meaning-catalog.json");
  const written = JSON.stringify(catalog);
  if (!("catalog_sha256" in generation))
    generation.catalog_sha256 = createHash("sha256").update(written).digest("hex");
  writeFileSync(path, written);
  writeFileSync(join(dir, "run.json"), JSON.stringify(run));
  return path;
}

function meaningR3(
  tx: Tx,
  caller = "runMeaningSearch",
  build: keyof typeof MEANING_STACKS = "base"
) {
  return {
    ...r3Of(tx, 5100),
    Path: MEANING_STACKS[build](caller),
    End: "rollback",
    LengthMs: Math.round((tx.to - tx.from) / 1000),
    LengthMinMs: Math.round((tx.to - tx.from) / 1000),
  };
}

function meaningCase(tx: Tx, kind: "restart" | "failover" = "failover"): Case {
  return { coldCase: { case: kind }, extraTimeUs: 10 * S, transactions: [tx] };
}

for (const build of ["base", "head"] as const) {
  for (const caller of ["runMeaningSearch", "relatedMeaningSearch", "relatedOtherProjects"]) {
    test(`v25: the ${build}'s R3 beginMeaningScan path from ${caller} ties by its initiating search alone`, () => {
      const tx: Tx = {
        ...MARGIN_TX,
        query: MEANING.query,
        queryId: "42",
        to: MARGIN_TX.from + 7 * S,
      };
      const c = meaningCase(tx);
      c.r3 = { Transactions: [meaningR3(tx, caller, build)] };
      const result = analyzeCold(writeRun(c), "head");
      expect(result.exit).toBe(0);
      expect(result.meaning_search.phases.measured.meaning_search.transactions).toContainEqual(
        expect.objectContaining({
          tie: "R3 opening path",
          caller,
          ended: "rollback",
          excluded: true,
        })
      );
    });
  }
}

/** A v25 catalog entry: the statement's form and whether any path outside the exclusion sends it. */
function v25Entries(
  queryId: string | null,
  statement: string,
  outside: boolean | undefined,
  text = MEANING.query
) {
  return {
    function: statement === "fallback" ? "runKeywordSearch" : "runMeaningSearch",
    opened_by: statement === "fallback" ? "runKeywordSearch" : "beginMeaningScan",
    query_id: queryId,
    statement,
    keyword_only_shared: outside === true,
    ...(outside === undefined
      ? {}
      : {
          outside_exclusion_shared: outside,
          sharing_evidence: "tested-commit source and keyword-only run",
        }),
    text,
    text_sha256: createHash("sha256").update(text).digest("hex"),
  };
}

/** A v25 run: the evidence setting recorded as on and accepted unless evidence says otherwise. */
function v25Run(tx: Tx, c: Partial<Case>, entries: object[], evidence = true) {
  const dir = writeRun({ ...meaningCase(tx), ...c });
  syntheticMeaningCatalog(dir, tx, (catalog, run) => {
    catalog.entries = entries as unknown as MeaningCatalog["entries"];
    run.transaction_evidence = { setting_ms: 2500, accepted: evidence, boots: [] };
  });
  return dir;
}

const V24_FALLBACK_PATH =
  "dispatch/api.(*server).beginSearchRead search.go:1312 < dispatch/api.(*server).runKeywordSearch < dispatch/api.(*server).runMeaningSearchWithFallback.func1 < dispatch/api.(*server).searchHandler";

test.each([
  ["a meaning search's path", (): string => MEANING_STACKS.head("relatedOtherProjects"), true],
  ["the fallback's path", (): string => V24_FALLBACK_PATH, true],
  ["a keyword search's path", (): string => KEYWORD_STACKS.head, false],
  [
    "a bare opener's path",
    (): string =>
      "dispatch/api.(*server).beginSearchScan search.go:1312 < dispatch/api.(*server).beginSearchRead < dispatch/store.(*Pool).BeginTx",
    false,
  ],
] as const)(
  "v25: an R3 path that names the initiating search ties a meaning transaction and a fallback, and keyword-only or a bare opener stays in: %s",
  (_, path, excluded) => {
    const tx: Tx = {
      ...MARGIN_TX,
      query: MEANING.query,
      queryId: "42",
      to: MARGIN_TX.from + 7 * S,
    };
    const dir = v25Run(tx, { r3: { Transactions: [{ ...meaningR3(tx), Path: path() }] } }, [
      v25Entries(null, "other", true, "savepoint s"),
    ]);
    const result = analyzeCold(dir, "head");
    expect(result.meaning_search.verification).toBe("Verification v25");
    const all = Object.values(result.meaning_search.phases.measured).flatMap(
      (part) => part.transactions
    );
    expect(all).toContainEqual(
      expect.objectContaining({ excluded, ...(excluded ? { tie: "R3 opening path" } : {}) })
    );
  }
);

test("v25: an evidence line's initiating path ties by pid, backend start and vxid; with the setting off it ties nothing, and only that transaction fails", () => {
  const tx: Tx = {
    ...MARGIN_TX,
    query: MEANING.query,
    queryId: "42",
    to: MARGIN_TX.from + 2.7 * S,
  };
  const line = `time=${new Date((MARGIN_TX.from + 2.5 * S) / 1000).toISOString()} level=INFO msg="dispatch: transaction open past the evidence threshold" process=p1 tx=${tx.pid}@${BACKEND_START}#${tx.vxid} path="dispatch/api.(*server).beginSearchRead search.go:1312" initiating_path="${V24_FALLBACK_PATH}" pid=${tx.pid} vxid=${tx.vxid} age_ms=2500 threshold_ms=2500`;
  for (const accepted of [true, false]) {
    const dir = v25Run(tx, {}, [v25Entries(null, "other", true, "savepoint s")], accepted);
    mkdirSync(join(dir, "logs"), { recursive: true });
    writeFileSync(join(dir, "logs", "measured.log"), `${line}\n`, { flag: "a" });
    const result = analyzeCold(dir, "head");
    expect(result.meaning_search.phases.measured.meaning_search.count).toBe(accepted ? 1 : 0);
    expect(result.failures).not.toContainEqual(expect.stringContaining("setting was not on"));
    if (!accepted) {
      expect(
        result.meaning_search.phases.measured.all_other_transactions.transactions
      ).toContainEqual(
        expect.objectContaining({
          excluded: false,
          reason:
            "the transaction evidence setting was not on and accepted, so no evidence line can tie it",
        })
      );
      expect(result.exit).toBe(1);
    }
  }
});

test("R6: with the evidence setting off, a cold case whose R3 path names the initiating search still excludes it and fails nothing for the setting", () => {
  const tx: Tx = {
    ...MARGIN_TX,
    query: MEANING.query,
    queryId: "42",
    to: MARGIN_TX.from + 2.7 * S,
  };
  const dir = v25Run(
    tx,
    { r3: { Transactions: [{ ...meaningR3(tx), Path: V24_FALLBACK_PATH }] } },
    [v25Entries(null, "other", true, "savepoint s")],
    false
  );
  const result = analyzeCold(dir, "head");
  expect(result.meaning_search.phases.measured.meaning_search.count).toBe(1);
  expect(result.failures).toEqual([]);
});

test.each([
  ["a meaning entry alone", () => [v25Entries("42", "meaning", false)], true],
  [
    "a meaning entry beside a keyword read's",
    () => [v25Entries("42", "meaning", false), v25Entries("42", "bm25-read", true)],
    false,
  ],
  ["a meaning entry with no proof", () => [v25Entries("42", "meaning", undefined)], false],
  [
    "another path's entry",
    () => [v25Entries("42", "other", false, "select done from embeddings_project_key_backfill")],
    false,
  ],
] as const)(
  "v25: a catalog query_id ties only where the tested commit proves no path outside the exclusion sends it: %s",
  (_, entries, excluded) => {
    const tx: Tx = {
      ...MARGIN_TX,
      query: MEANING.query,
      queryId: "42",
      to: MARGIN_TX.from + 2.7 * S,
    };
    const result = analyzeCold(v25Run(tx, {}, [...entries()]), "head");
    expect(result.meaning_search.phases.measured.meaning_search.count).toBe(excluded ? 1 : 0);
  }
);

test("v25: an untied transaction overlapping an excluded meaning transaction still fails the failover margin", () => {
  const tx: Tx = {
    ...MARGIN_TX,
    query: MEANING.query,
    queryId: "42",
    to: MARGIN_TX.from + 2.7 * S,
  };
  const c = meaningCase(tx);
  c.transactions?.push({
    ...tx,
    pid: tx.pid + 1,
    vxid: "29/3",
    query: "select 1 from issues",
    queryId: null,
  });
  c.r3 = { Transactions: [meaningR3(tx)] };
  const dir = writeRun(c);
  const result = analyzeCold(dir, "head");
  expect(result.exit).toBe(1);
  expect(result.meaning_search.phases.measured.meaning_search.count).toBe(1);
  expect(result.meaning_search.phases.measured.all_other_transactions.count).toBe(1);
  expect(result.failures.join("\n")).toContain(`pid ${tx.pid + 1}`);
});

for (const [problem, change] of [
  [
    "another commit",
    (catalog: MeaningCatalog) => {
      catalog.commit = "a".repeat(40);
    },
  ],
  [
    "another binary",
    (catalog: MeaningCatalog) => {
      catalog.binary_sha256 = "b".repeat(64);
    },
  ],
  [
    "another database name",
    (catalog: MeaningCatalog) => {
      catalog.database.name = "other_db";
    },
  ],
  [
    "another cluster",
    (catalog: MeaningCatalog) => {
      catalog.database.system_identifier = "999";
    },
  ],
  [
    "another database oid",
    (catalog: MeaningCatalog) => {
      catalog.database.oid = "999";
    },
  ],
  [
    "a missing statement",
    (catalog: MeaningCatalog) => {
      catalog.entries = [];
    },
  ],
  [
    "an invalid text digest",
    (catalog: MeaningCatalog) => {
      if (catalog.entries[0]) catalog.entries[0].text_sha256 = "0".repeat(64);
    },
  ],
  [
    "a statement another path also sends",
    (catalog: MeaningCatalog) => {
      if (catalog.entries[0]) catalog.entries[0].outside_exclusion_shared = true;
    },
  ],
  [
    "a statement whose sharing nothing proves",
    (catalog: MeaningCatalog) => {
      if (catalog.entries[0]) delete catalog.entries[0].sharing_evidence;
    },
  ],
  [
    "an other statement",
    (catalog: MeaningCatalog) => {
      if (catalog.entries[0]) catalog.entries[0].statement = "other";
    },
  ],
] as const) {
  test(`v25: ${problem} cannot authorize a meaning exclusion`, () => {
    const tx: Tx = {
      ...MARGIN_TX,
      query: MEANING.query,
      queryId: "42",
      to: MARGIN_TX.from + 2.7 * S,
    };
    const dir = writeRun(meaningCase(tx));
    syntheticMeaningCatalog(dir, tx, change);
    const result = analyzeCold(dir, "head");
    expect(result.exit).toBe(1);
    expect(result.meaning_search.phases.measured.meaning_search.count).toBe(0);
    expect(
      result.meaning_search.phases.measured.all_other_transactions.transactions
    ).toContainEqual(expect.objectContaining({ excluded: false, reason: expect.any(String) }));
  });
}

for (const queryId of [undefined, null, "0", "123"]) {
  test(`v25: a missing or uncatalogued sampled query_id (${String(queryId)}) stays in`, () => {
    const tx: Tx = { ...MARGIN_TX, query: MEANING.query, queryId, to: MARGIN_TX.from + 2.7 * S };
    const dir = writeRun(meaningCase(tx));
    syntheticMeaningCatalog(dir, { ...tx, queryId: "42" });
    const result = analyzeCold(dir, "head");
    expect(result.exit).toBe(1);
    expect(result.meaning_search.phases.measured.meaning_search.count).toBe(0);
  });
}

for (const build of ["base", "head"] as const) {
  test(`v25: the ${build}'s keyword-only R3 stack is not rescued by a statement it shares with the meaning search`, () => {
    const tx: Tx = {
      ...MARGIN_TX,
      query: MEANING.query,
      queryId: "42",
      to: MARGIN_TX.from + 7 * S,
    };
    const c = meaningCase(tx);
    const log = meaningR3(tx);
    log.Path = KEYWORD_STACKS[build];
    c.r3 = { Transactions: [log] };
    const dir = writeRun(c);
    // The keyword-only search sends the same statement, so the catalog marks it shared.
    syntheticMeaningCatalog(dir, tx, (catalog) => {
      if (catalog.entries[0]) catalog.entries[0].outside_exclusion_shared = true;
    });
    const result = analyzeCold(dir, "head");
    expect(result.exit).toBe(1);
    expect(
      result.meaning_search.phases.measured.all_other_transactions.transactions
    ).toContainEqual(expect.objectContaining({ excluded: false, opening_proved: false }));
  });
}

for (const [problem, change] of [
  [
    "missing database identity",
    (_catalog: MeaningCatalog, run: Record<string, unknown>) => {
      delete run.database_identity;
    },
  ],
  [
    "missing tested binary digest",
    (_catalog: MeaningCatalog, run: Record<string, unknown>) => {
      delete run.server_binary_sha256;
    },
  ],
  [
    "missing generator provenance",
    (catalog: MeaningCatalog) => {
      catalog.generator = "";
    },
  ],
  [
    "generation after the measured boot",
    (_catalog: MeaningCatalog, run: Record<string, unknown>) => {
      (run.meaning_catalog_generation as Record<string, unknown>).ended_us = WINDOW_START + 1;
    },
  ],
  [
    "a generation not recorded as having run",
    (_catalog: MeaningCatalog, run: Record<string, unknown>) => {
      (run.meaning_catalog_generation as Record<string, unknown>).ran = false;
    },
  ],
  [
    "no catalog sha256 recorded at generation",
    (_catalog: MeaningCatalog, run: Record<string, unknown>) => {
      (run.meaning_catalog_generation as Record<string, unknown>).catalog_sha256 = "";
    },
  ],
] as const) {
  test(`v25: ${problem} keeps catalogued transactions in the check`, () => {
    const tx: Tx = {
      ...MARGIN_TX,
      query: MEANING.query,
      queryId: "42",
      to: MARGIN_TX.from + 2.7 * S,
    };
    const dir = writeRun(meaningCase(tx));
    syntheticMeaningCatalog(dir, tx, change);
    const result = analyzeCold(dir, "head");
    expect(result.meaning_search.catalog.usable).toBe(false);
    expect(result.meaning_search.catalog.reason).toEqual(expect.any(String));
    expect(result.meaning_search.phases.measured.meaning_search.count).toBe(0);
    expect(result.exit).toBe(1);
  });
}

test("review finding 5 (v18 review): a catalog file put in place of the generated one authorizes no exclusion", () => {
  const tx: Tx = {
    ...MARGIN_TX,
    query: MEANING.query,
    queryId: "42",
    to: MARGIN_TX.from + 2.7 * S,
  };
  const dir = writeRun(meaningCase(tx));
  const path = syntheticMeaningCatalog(dir, tx);
  // Another run's catalog of the same restored archive: the same commit, binary, database identity
  // and entries, from another generator build, so a valid catalog in every field but its digest.
  const replaced = JSON.parse(readFileSync(path, "utf8")) as MeaningCatalog;
  replaced.generator = `another-run@${"0".repeat(40)}`;
  writeFileSync(path, JSON.stringify(replaced));
  const result = analyzeCold(dir, "head");
  expect(result.meaning_search.catalog.usable).toBe(false);
  expect(result.meaning_search.catalog.reason).toContain(
    "is not the one this run's generation recorded"
  );
  expect(result.meaning_search.phases.measured.meaning_search.count).toBe(0);
  expect(result.exit).toBe(1);
});

test("review finding 5 (v18 review): analyze refuses a --meaning-catalog override", () => {
  const tx: Tx = {
    ...MARGIN_TX,
    query: MEANING.query,
    queryId: "42",
    to: MARGIN_TX.from + 2.7 * S,
  };
  const dir = writeRun(meaningCase(tx));
  const path = syntheticMeaningCatalog(dir, tx);
  const refused = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "analyze",
    "--run",
    dir,
    "--expect",
    "head",
    "--meaning-catalog",
    path,
  ]);
  expect(refused.exitCode).toBe(2);
  expect(refused.stderr.toString()).toContain("--meaning-catalog is refused");
  expect(existsSync(join(dir, "analysis.json"))).toBe(false);
});

/** The api package's test that is also the meaning catalog's generator. */
const GENERATOR_TEST = "TestTheMeaningCatalogTiesEveryMeaningStatementToItsLiveQueryID";
const RUN_SERVER_ADMIN = "postgres://postgres@127.0.0.1:55432/postgres?sslmode=disable";
const RUN_ADMIN = "postgres://postgres@127.0.0.1:55432/st_head?sslmode=disable";
const RUN_APP = "postgres://dispatch@127.0.0.1:55432/st_head?sslmode=disable";
const TESTED_COMMIT = "0123456789abcdef0123456789abcdef01234567";
const SERVER_SHA256 = "d".repeat(64);

function fileSha256(path: string): string {
  return createHash("sha256").update(readFileSync(path)).digest("hex");
}

/**
 * catalogGeneration runs the recipe's own generator as st_drive does, through short-transactions.sh's
 * functions: st_meaning_catalog_wrapper before the first boot, then st_meaning_catalog_generation
 * at the hook, with a fake api test binary whose bash body is fake. Its environment names another
 * storetest server through DISPATCH_TEST_DATABASE_URL_FROM, which the wrapper must drop. It returns
 * the shell's result and the generation the run records, null where it recorded none.
 */
function catalogGeneration(fake: string) {
  const root = join(work, `catalog-generation-${runs++}`);
  const out = join(root, "out");
  const scratch = join(root, "work");
  mkdirSync(join(out, "logs"), { recursive: true });
  mkdirSync(scratch);
  const binary = join(root, "api.test");
  writeFileSync(binary, `#!/usr/bin/env bash\nset -eu\n${fake}\n`);
  chmodSync(binary, 0o755);
  const shell = recipeShell(
    ["st_sha256", "st_now_us", "st_meaning_catalog_wrapper", "st_meaning_catalog_generation"],
    `set -euo pipefail
st_meaning_catalog_test_name=${GENERATOR_TEST}
st_out=$1 st_work=$2 st_ts=$3
bun() { "$ST_BUN" "$@"; }
st_log() { printf 'log: %s\\n' "$*" >&2; }
st_die() { printf 'die: %s\\n' "$*" >&2; exit 1; }
st_database_blocks() {
  printf '{"blks_hit":10,"blks_read":5,"other_client_backends":0,"taken_us":%s}\\n' "$(st_now_us)" >"$2"
}
# st_drive's own steps: the generator decided before the first boot, then run at the hook.
command=""
if st_meaning_catalog_wrapper "$4" "$st_out/meaning-catalog-generator" "$st_out/logs/meaning-catalog-list.log"; then
  command="$st_out/meaning-catalog-generator"
fi
st_meaning_catalog_generation "$command" "$4" "$(st_sha256 "$4")" "$5" "$6" "$7" "$8" "$9"`,
    [
      out,
      scratch,
      SCRIPT,
      binary,
      RUN_SERVER_ADMIN,
      RUN_ADMIN,
      RUN_APP,
      TESTED_COMMIT,
      SERVER_SHA256,
    ],
    {
      ST_BUN: process.execPath,
      FAKE_RECORD: join(root, "fake"),
      DISPATCH_TEST_DATABASE_URL_FROM: "ANOTHER_STORETEST_SERVER",
      ANOTHER_STORETEST_SERVER: "postgres://postgres@127.0.0.1:1/other?sslmode=disable",
    }
  );
  const recorded = join(out, "meaning-catalog-generation.json");
  const generation = existsSync(recorded)
    ? (JSON.parse(readFileSync(recorded, "utf8")) as Record<string, unknown>)
    : null;
  return { root, out, binary, shell, generation };
}

/** A fake api test binary that lists the generator test and answers each run with body. */
const listingFake = (body: string) =>
  `if [[ "$1" == -test.list ]]; then printf '%s\\n' ${GENERATOR_TEST}; exit 0; fi\n${body}`;

test("the recipe's meaning catalog generator maps the recipe's variables to the generator test's and records the test binary's digest apart", () => {
  const { root, out, binary, shell, generation } = catalogGeneration(
    // Only the variables the generator test reads; the pod's own DISPATCH_* stay out of the record.
    listingFake(`env | grep -E '^DISPATCH_(TEST_DATABASE_URL|MEANING_CATALOG_)' >"$FAKE_RECORD.env"
printf '%s\\n' "$@" >"$FAKE_RECORD.args"
printf '{"fake":true}\\n' >"$DISPATCH_MEANING_CATALOG_OUT"
echo "--- PASS: ${GENERATOR_TEST} (fake)"`)
  );
  expect(shell.stderr.toString()).not.toContain("die:");
  expect(shell.exitCode).toBe(0);
  const environment = Object.fromEntries(
    readFileSync(join(root, "fake.env"), "utf8")
      .trim()
      .split("\n")
      .map((line) => [line.slice(0, line.indexOf("=")), line.slice(line.indexOf("=") + 1)])
  );
  // The catalog's binary_sha256 is the tested server's, never the test binary's; storetest's
  // server is the run's, with DISPATCH_TEST_DATABASE_URL_FROM gone.
  expect(environment).toEqual({
    DISPATCH_TEST_DATABASE_URL: RUN_SERVER_ADMIN,
    DISPATCH_MEANING_CATALOG_DATABASE_URL: RUN_ADMIN,
    DISPATCH_MEANING_CATALOG_OUT: join(out, "meaning-catalog.json"),
    DISPATCH_MEANING_CATALOG_COMMIT: TESTED_COMMIT,
    DISPATCH_MEANING_CATALOG_BINARY_SHA256: SERVER_SHA256,
    DISPATCH_MEANING_CATALOG_GENERATOR: `packages/envoy/internal/dispatch/api ^${GENERATOR_TEST}$ at ${TESTED_COMMIT}`,
  });
  expect(readFileSync(join(root, "fake.args"), "utf8").trim().split("\n")).toEqual([
    "-test.run",
    `^${GENERATOR_TEST}$`,
    "-test.v",
    "-test.timeout=20m",
  ]);
  const wrapper = join(out, "meaning-catalog-generator");
  expect(generation).toMatchObject({
    ran: true,
    status: 0,
    command: wrapper,
    command_sha256: fileSha256(wrapper),
    test_binary: binary,
    test_binary_sha256: fileSha256(binary),
    catalog_sha256: fileSha256(join(out, "meaning-catalog.json")),
    blocks_before: expect.objectContaining({ blks_hit: 10, blks_read: 5 }),
    blocks_after: expect.objectContaining({ blks_hit: 10, blks_read: 5 }),
  });
  expect(generation?.test_binary_sha256).not.toBe(SERVER_SHA256);
  // The kept wrapper holds no credential: the DSNs reach it only through its environment.
  expect(readFileSync(wrapper, "utf8")).not.toContain("postgres://");
  expect(readFileSync(join(out, "logs", "meaning-catalog.log"), "utf8")).toContain("--- PASS");
  expect(readFileSync(join(out, "logs", "meaning-catalog-list.log"), "utf8")).toContain(
    GENERATOR_TEST
  );
});

test("v25: a failing generator leaves no catalog and its status, and ties nothing by query_id", () => {
  const { out, shell, generation } = catalogGeneration(
    listingFake(`echo "--- FAIL: ${GENERATOR_TEST} (fake)"\nexit 3`)
  );
  expect(shell.exitCode).toBe(0);
  expect(generation).toMatchObject({ ran: true, status: 3, catalog_sha256: "" });
  expect(existsSync(join(out, "meaning-catalog.json"))).toBe(false);
  expect(readFileSync(join(out, "logs", "meaning-catalog.log"), "utf8")).toContain("--- FAIL");
  // That generation, in a run whose 2.7 s failover transaction only the catalog could tie (R3 wrote
  // no line of it) and whose run.json names the catalog a drive with a generator names: nothing is
  // excluded.
  const tx: Tx = {
    ...MARGIN_TX,
    query: MEANING.query,
    queryId: "42",
    to: MARGIN_TX.from + 2.7 * S,
  };
  const c = meaningCase(tx);
  const dir = writeRun(c);
  const run = JSON.parse(readFileSync(join(dir, "run.json"), "utf8"));
  run.meaning_catalog = "meaning-catalog.json";
  run.meaning_catalog_generation = generation;
  writeFileSync(join(dir, "run.json"), JSON.stringify(run));
  const result = analyzeCold(dir, "head");
  expect(result.meaning_search.catalog.usable).toBe(false);
  expect(result.meaning_search.phases.measured.meaning_search.count).toBe(0);
  expect(result.meaning_search.phases.measured.all_other_transactions.transactions).toContainEqual(
    expect.objectContaining({ excluded: false })
  );
  expect(result.exit).toBe(1);
});

test("a test binary of a tree without the generator test runs nothing and records ran false", () => {
  const { root, out, binary, shell, generation } = catalogGeneration(
    `if [[ "$1" == -test.list ]]; then exit 0; fi\ntouch "$FAKE_RECORD.ran"`
  );
  expect(shell.exitCode).toBe(0);
  expect(generation).toEqual({
    ran: false,
    reason: `the test binary lists no ${GENERATOR_TEST}: the tested tree holds no meaning catalog generator`,
    test_binary: binary,
    test_binary_sha256: fileSha256(binary),
  });
  expect(existsSync(join(out, "meaning-catalog-generator"))).toBe(false);
  expect(existsSync(join(root, "fake.ran"))).toBe(false);
  expect(existsSync(join(out, "logs", "meaning-catalog.log"))).toBe(false);
  // A binary that cannot list its tests stops the drive, recording nothing.
  const broken = catalogGeneration("exit 2");
  expect(broken.shell.exitCode).toBe(1);
  expect(broken.shell.stderr.toString()).toContain("could not list its tests");
  expect(broken.generation).toBeNull();
});

/**
 * The meaning catalog generator's real output, byte for byte: the api package's
 * TestTheMeaningCatalogTiesEveryMeaningStatementToItsLiveQueryID (meaning_scan_catalog_test.go,
 * the same file at the jj snapshot dc4d0dac it ran at and at 01d80b75) wrote it in Job
 * linux2878-meaning-catalog-bound-b5s8z for the seeded database meaning_run. That file's comment
 * gives the command that writes it again.
 */
const GENERATED_CATALOG = join(import.meta.dir, "fixtures", "meaning-catalog-generated.json");
const GENERATED_CATALOG_SHA256 = "735fa447278d955d513427665ae7eeb835f4cbaf0c0a17af3a959d29e2354813";

/**
 * generatedCatalogRun is a failover run whose 2.7 s transaction ran the real catalog's
 * runMeaningSearch statement, with R3's line naming its initiating search (initiating) or none,
 * and the real catalog where the run's generation leaves it: as generated, or with only what
 * must be the run's changed (the tested commit, the server binary's digest and the database).
 */
function generatedCatalogRun(runIdentity: boolean, initiating = true) {
  const text = readFileSync(GENERATED_CATALOG, "utf8");
  expect(createHash("sha256").update(text).digest("hex")).toBe(GENERATED_CATALOG_SHA256);
  const real = JSON.parse(text) as MeaningCatalog;
  const search = real.entries.find((entry) => entry.function === "runMeaningSearch");
  if (search === undefined) throw new Error("the generated catalog has no runMeaningSearch entry");
  const tx: Tx = {
    ...MARGIN_TX,
    query: search.text,
    queryId: search.query_id,
    to: MARGIN_TX.from + 2.7 * S,
  };
  const c = meaningCase(tx);
  if (initiating) c.r3 = { Transactions: [meaningR3(tx)] };
  const dir = writeRun(c);
  const path = syntheticMeaningCatalog(dir, tx, (catalog) => {
    const { commit, binary_sha256, database } = catalog;
    Object.assign(catalog, real, runIdentity ? { commit, binary_sha256, database } : {});
  });
  return { real, search, written: JSON.parse(readFileSync(path, "utf8")), dir };
}

test("v25: the generator's real catalog is usable where only its commit, server digest and database identity are the run's", () => {
  const { real, written, dir } = generatedCatalogRun(true);
  expect(Object.keys(real)).toEqual([
    "commit",
    "binary_sha256",
    "generator",
    "database",
    "meaning_statement_bound_ms",
    "entries",
  ]);
  // The generator's real output still carries its older header field; no rule reads it.
  expect({
    ...written,
    commit: real.commit,
    binary_sha256: real.binary_sha256,
    database: real.database,
  }).toEqual(real);
  const result = analyzeCold(dir, "head");
  expect(result.meaning_search.catalog).toMatchObject({ usable: true, reason: null });
  expect(result.meaning_search.phases.measured.meaning_search.transactions).toContainEqual(
    expect.objectContaining({ excluded: true, tie: "R3 opening path", caller: "runMeaningSearch" })
  );
  expect(result.failures).toEqual([]);
  expect(result.exit).toBe(0);
  // Its entries prove no sharing, so the same query_id with no initiating path ties nothing.
  const unproved = analyzeCold(generatedCatalogRun(true, false).dir, "head");
  expect(unproved.meaning_search.phases.measured.meaning_search.count).toBe(0);
});

test("v25: the generator's real catalog as generated, for another run's commit and database, ties nothing by query_id", () => {
  const { dir } = generatedCatalogRun(false, false);
  const result = analyzeCold(dir, "head");
  expect(result.meaning_search.catalog).toMatchObject({
    usable: false,
    reason: "meaning catalog commit differs from the tested server",
  });
  expect(result.meaning_search.phases.measured.meaning_search.count).toBe(0);
  expect(result.exit).toBe(1);
});

for (const ratio of [3, 5.2]) {
  test(`the result text reports the actual fixture ratio ${ratio} beside production's 2.58`, () => {
    const dir = writeRun({ indexBytes: 8192 * 1000 * ratio });
    const result = analyze(dir, "head");
    expect(result.pressure.index_to_shared_buffers).toBeCloseTo(ratio);
    const ratioLine =
      /fixture embeddings_cosine\/shared_buffers ratio ([0-9.]+), production ([0-9.]+)/.exec(
        readFileSync(join(dir, "analysis.md"), "utf8")
      );
    expect(Number(ratioLine?.[1])).toBeCloseTo(ratio);
    expect(Number(ratioLine?.[2])).toBeCloseTo(2.58);
  });
}

test("server-log collection fails rather than silently accepting an incomplete copy", () => {
  const root = join(work, `failed-log-copy-${runs++}`);
  const harness = join(root, "harness");
  const output = join(root, "output");
  mkdirSync(join(harness, "logs"), { recursive: true });
  mkdirSync(output, { recursive: true });
  writeFileSync(join(harness, "logs/boot-prior.log"), "preserved observer evidence\n");
  writeFileSync(join(output, "logs"), "not a directory");
  const result = recipeShell(
    ["st_copy_server_logs"],
    `
declare -A st_log_names=()
baseline_work="$1"
st_out="$2"
st_copy_server_logs
`,
    [harness, output],
    {}
  );
  expect(result.exitCode).toBe(1);
  expect(readFileSync(join(harness, "logs/boot-prior.log"), "utf8")).toBe(
    "preserved observer evidence\n"
  );
});

test("lock split: a 900 ms lock query leaves activity covered and unknown ids at their longest lifetime", () => {
  const gap = { from: PAUSE_FROM, to: PAUSE_FROM + 950_000 };
  const tx: Tx = {
    pid: 2991,
    vxid: "29/91",
    from: gap.from + 100_000,
    to: gap.from + 600_000,
    query: "select 1 from issues",
  };
  const dir = writeRun({
    transactions: [...headTries(), tx],
    locks: {
      gaps: [gap],
      timing: (times) => (times[3] === gap.to ? [times[0], times[0], times[0], times[3]] : times),
    },
  });
  expect(pauseInput(dir).locks?.samples.some((read) => read[3] - read[2] === 900_000)).toBe(true);
  const result = analyze(dir, "head");
  expect(result.samples).toMatchObject({ max_gap_ms: 50, sampler_errors: 0 });
  expect(result.failures).toEqual([]);
  expect(result.v12?.node_pauses).toEqual([]);
  expect(result.v12?.lock_sampler?.max_gap_ms).toBe(950);
  expect(result.meaning_search.phases.measured.all_other_transactions.transactions).toContainEqual(
    expect.objectContaining({
      pid: tx.pid,
      vxid: "",
      sampled_length_at_least_ms: 0,
      lifetime_upper_bound_ms: 650,
      r3_confirmed: false,
    })
  );
});

test("lock split: a lock coverage gap inside a drive is retried and retained in analysis", () => {
  const gap = { from: LOAD_END + S, to: LOAD_END + 1.9 * S };
  const dir = writeRun({ locks: { gaps: [gap] } });
  const record = headWaits()[0] as unknown as WaitRecord;
  expect(driveNeedsRetry(record, pauseInput(dir))).toBe(true);
  const result = analyze(dir, "head");
  expect(result.samples.max_gap_ms).toBe(50);
  expect(result.v12?.lock_sampler?.drives).toContainEqual(
    expect.objectContaining({ site: record.id, max_gap_ms: 900 })
  );
  expect(result.failures).toContainEqual(
    expect.stringMatching(/^lock sampler: coverage gap 900 ms/)
  );
  expect(result.v12?.drives_again).toContainEqual(
    expect.objectContaining({ site: record.id, final: true })
  );
});

test("lock split: unknown simple-protocol ids combine by activity and never witness identity", () => {
  const first: Tx = {
    pid: 2992,
    vxid: "29/92",
    from: PAUSE_FROM,
    to: PAUSE_FROM + 150_000,
    query: "select 1 from issues",
  };
  const second: Tx = {
    ...first,
    vxid: "29/93",
    from: first.to + 50_000,
    to: first.to + 300_000,
    xactStart: first.from,
  };
  const dir = writeRun({
    transactions: [...headTries(), first, second],
    locks: { omitIds: [first.pid] },
  });
  const result = analyze(dir, "head");
  const observed = result.meaning_search.phases.measured.all_other_transactions.transactions.filter(
    (entry) => entry.pid === first.pid
  );
  expect(observed).toHaveLength(1);
  expect(observed[0]).toMatchObject({
    vxid: "",
    sampled_length_at_least_ms: 0,
    lifetime_upper_bound_ms: 600,
    r3_confirmed: false,
  });
  const witness = headTry(sites().findIndex((site) => site.id === "existing-external-issue")) as Tx;
  const unknownRead = analyze(
    writeRun({
      locks: { omitIds: [witness.pid] },
      transactions: headTries().map((tx) =>
        tx.pid === witness.pid
          ? { ...tx, query: "select id from issues where project_id = $1 and number = $2" }
          : tx
      ),
      waits: withRecord("existing-external-issue", (record) => {
        record.contention.requests = (
          record.contention.requests as Record<string, unknown>[]
        ).filter((request) => request.locktype !== "relation");
        record.read_witness = {
          table: "issues",
          pid: witness.pid,
          backend_start_us: BACKEND_START,
          vxid: witness.vxid,
          seen_us: witness.from + 100_000,
          held_mode: "AccessShareLock",
        };
      }),
    }),
    "head"
  );
  expect(unknownRead.failures.join("\n")).toContain("protected SELECT");
  expect(
    unknownRead.lock_waits.find((wait) => wait.id === "existing-external-issue")?.contention
      ?.verdict
  ).toBeNull();
});

test("lock split: placed ids separate transactions sharing one activity start", () => {
  const first: Tx = {
    pid: 2993,
    vxid: "29/94",
    from: PAUSE_FROM,
    to: PAUSE_FROM + 200_000,
    query: "select 1 from issues",
  };
  const second: Tx = {
    ...first,
    vxid: "29/95",
    from: first.to + 50_000,
    to: first.to + 350_000,
    xactStart: first.from,
  };
  const result = analyze(writeRun({ transactions: [...headTries(), first, second] }), "head");
  const ids = result.meaning_search.phases.measured.all_other_transactions.transactions
    .filter((entry) => entry.pid === first.pid)
    .map((entry) => entry.vxid);
  expect(ids).toContain(first.vxid);
  expect(ids).toContain(second.vxid);
});

/** A sampler offset by 25 ms sends before the shared late interval, without waking before due. */
function inFlightPause(times: TestPaced, answered: number): TestPaced {
  if (times[3] === PAUSE_TO)
    return [PAUSE_FROM + 25_000, PAUSE_FROM + 25_000, PAUSE_FROM + 25_000, answered];
  return times.map((time) => time - 25_000) as TestPaced;
}

test("v20 lock pause: two late wakes and a third query in flight prove the common interval", () => {
  // The query is already in flight before either late interval starts and answers after both end.
  const flight = (times: TestPaced) => inFlightPause(times, PAUSE_TO + 10_000);
  const result = analyze(
    writeRun({
      missedSamples: PAUSE,
      clock: { gaps: [PAUSE] },
      locks: { gaps: [PAUSE], timing: flight },
    }),
    "head"
  );
  expect(result.failures).toEqual([]);
  expect(result.v12?.node_pauses).toMatchObject([
    {
      common_late_wake_ms: 250,
      samplers: [
        { name: "activity sampler", proof: "late wake" },
        { name: "clock sampler", proof: "late wake" },
        { name: "lock sampler", proof: "query in flight" },
      ],
    },
  ]);
});

test("v20 lock pause: one late wake and two in-flight queries do not prove a pause", () => {
  const flight = (times: TestPaced) => inFlightPause(times, PAUSE_TO + 10_000);
  const result = analyze(
    writeRun({
      missedSamples: PAUSE,
      clock: { gaps: [PAUSE], timing: flight },
      locks: { gaps: [PAUSE], timing: flight },
    }),
    "head"
  );
  expect(result.v12?.node_pauses).toEqual([]);
  expect(result.verdict).toBe("fail");
});

test("v20 lock pause: a query answered before the common interval ends is no sign", () => {
  const flight = (times: TestPaced) => inFlightPause(times, PAUSE_TO - 10_000);
  const result = analyze(
    writeRun({
      missedSamples: PAUSE,
      clock: { gaps: [PAUSE] },
      locks: { gaps: [PAUSE], timing: flight },
    }),
    "head"
  );
  expect(result.v12?.node_pauses).toEqual([]);
  expect(result.verdict).toBe("fail");
});

test.each([
  ["no lock reader record", null],
  ["a lock reader of pid 9001", { pid: 9001 }],
  ["a lock reader of pid 9002", { pid: 9002 }],
  ["a truncated lock reader record", { truncated: true }],
] as const)(
  "lock split: the lock reader must identify its own complete process: %s",
  (_, locks) => {
    const result = analyze(writeRun({ locks }), "head");
    expect(result.failures.join("\n")).toMatch(/lock sampler.*(record|process|counts)/);
    expect(result.verdict).toBe("fail");
  }
);

test("R3 distinguishes the search coverage route from the recount group", () => {
  const route: Tx = {
    pid: 760,
    vxid: "17/1",
    from: LOAD_START,
    to: LOAD_START + 7.55 * S,
    query: "select kind, model, matched, dead, items from search_coverage_counts",
  };
  const recount: Tx = { ...route, pid: 761, vxid: "17/2" };
  const result = analyze(
    writeRun({
      transactions: [route, recount],
      r3: {
        Transactions: [
          {
            ...r3Of(route, 7550),
            Path: "dispatch/embedqueue.Coverage coverage.go:1251 < dispatch/api.(*server).searchCoverage",
          },
          {
            ...r3Of(recount, 7550),
            Path: "dispatch/embedqueue.CountsDeps.recountGroups counts.go:790 < dispatch/embedqueue.CountsDeps.recount",
          },
        ],
      },
    }),
    "head"
  );
  expect(result.paths.find((path) => path.id === "recount")?.phases.measured.over_5s).toBe(1);
  expect(result.census.transactions.filter((tx) => tx.path === "search-coverage")).toHaveLength(1);
  expect(result.failures).toContainEqual(expect.stringContaining("a recount transaction (pid 761"));
  expect(result.failures).not.toContainEqual(expect.stringContaining("(pid 760"));
});

// The retention's batch delete as its stack names it (texttreefill.retain's retainBatchQuery).
const RETAIN_STACK =
  "dispatch/texttreefill.retain texttreefill.go:921 < dispatch/texttreefill.pass < dispatch/texttreefill.Run.func1 < dispatch/duty.exclusiveOn.func2";
const REPARENT_STACK =
  "dispatch/api.(*server).writeIssue issue_patch.go:551 < dispatch/api.(*server).writeIssuePrepared.func1 < dispatch/docs.(*Service).withPreparedOnce";

test("A7: a re-parent and a display-tree retention open past 5 s in the measured window are the census's; the re-parent waiting on the owner lock fails", () => {
  const reparent: Tx = {
    pid: 811,
    vxid: "12/1",
    from: LOAD_END + 2 * S,
    to: LOAD_END + 12 * S,
    query:
      "update issues set parent_key = $2, updated_at = greatest(updated_at, clock_timestamp()) where key = $1",
  };
  const retain: Tx = {
    ...reparent,
    pid: 812,
    vxid: "12/2",
    query:
      "with head as (select ctid, version, pg_column_size(tree) as stored from text_trees where version < $1 order by version limit $2) delete from text_trees where ctid = any(array(select ctid from head)) returning (select count(*) from head)",
  };
  const census = analyze(
    writeRun({
      transactions: [...headTries(), reparent, retain],
      r3: {
        Transactions: [
          { ...r3Of(reparent, 10000), Path: REPARENT_STACK },
          { ...r3Of(retain, 9000), Path: RETAIN_STACK },
        ],
      },
    }),
    "head"
  );
  expect(census.failures).toEqual([]);
  expect(census.exit).toBe(0);
  expect(
    census.census.transactions
      .filter((tx) => tx.pid === 811 || tx.pid === 812)
      .map((tx) => [tx.pid, tx.path])
      .sort()
  ).toEqual([
    [811, "other"],
    [812, "text-tree-retention"],
  ]);
  const waiting = analyze(
    writeRun({
      transactions: [
        ...headTries(),
        {
          ...reparent,
          query:
            "select locked_key, legacy_fleet from public.owner_lock('exclusive', $1::text[], $2, $3)",
          waitType: "Lock",
        },
      ],
    }),
    "head"
  );
  expect(waiting.exit).toBe(1);
  expect(waiting.failures).toEqual([
    expect.stringMatching(/^an? owner-lock transaction \(pid 811, vxid 12\/1,.*was open at least/),
  ]);
});

/** unseenR3 is R3's record of a 9 s transaction of pid that no sample saw, with its stack. */
function unseenR3(pid: number, Path: string): R3Record {
  return {
    ...r3Of({ pid, vxid: `13/${pid}`, from: LOAD_END, to: LOAD_END, query: "" }, 9000),
    Path,
  };
}

test("A7: a long transaction no sample saw is the census's where R3's stack names no R1 or moved-wait function, and fails the head where it names one: a stack that names neither", () => {
  const census = analyze(
    writeRun({ transactions: headTries(), r3: { Transactions: [unseenR3(901, RETAIN_STACK)] } }),
    "head"
  );
  expect(census.failures).toEqual([]);
  expect(census.census.transactions).toContainEqual(
    expect.objectContaining({
      pid: 901,
      path: "text-tree-retention",
      indeterminate_because: "no sample saw it",
    })
  );
});

test.each([
  [
    "an R1 function's stack",
    902,
    "dispatch/embedqueue.commitEmbeddings commit.go:212 < dispatch/embedqueue.scanPending",
  ],
  ["a moved-wait function's stack", 903, REPARENT_STACK],
  ["an empty stack", 904, ""],
] as const)(
  "A7: a long transaction no sample saw is the census's where R3's stack names no R1 or moved-wait function, and fails the head where it names one: %s",
  (_, pid, stack) => {
    const result = analyze(
      writeRun({ transactions: headTries(), r3: { Transactions: [unseenR3(pid, stack)] } }),
      "head"
    );
    expect(result.exit).toBe(1);
    expect(result.failures).toContainEqual(
      expect.stringContaining(
        `R3 confirmed ${pid}@${BACKEND_START}#13/${pid} long (9000 ms), a transaction no sample saw`
      )
    );
    expect(result.census.transactions.filter((tx) => tx.pid === pid)).toEqual([]);
  }
);

test("lock wait lanes serialize shared resources and cover each object-local site once", () => {
  const ids = [
    "edit-owner",
    "edit-room",
    "counts-fold",
    "counts-reconcile",
    "registry-heartbeat",
    "session-group-create",
    "session-group-delete",
  ];
  const schedule = lockWaitSchedule(ids, {
    rows: ids.map((id) => ({ id, status: "ok", elapsed_s: 30 })),
  });
  expect(schedule.lanes).toHaveLength(4);
  expect(schedule.waves.flatMap((wave) => wave.sites.map((site) => site.id)).sort()).toEqual(
    [...ids].sort()
  );
  expect(
    schedule.waves.some((wave) =>
      ["edit-owner", "edit-room"].every((id) => wave.sites.some((site) => site.id === id))
    )
  ).toBe(true);
  for (const wave of schedule.waves) {
    const resources = wave.sites.flatMap((site) => site.resources);
    expect(new Set(resources).size).toBe(resources.length);
    if (resources.includes("*")) expect(wave.sites).toHaveLength(1);
  }
});

test("lock wait budget refuses missing whole-site measurements and applies its margin", () => {
  const table = {
    recipe_sha256: "r".repeat(64),
    rows: [{ id: "edit-owner", status: "ok", elapsed_s: 90 }],
    overhead: { setup_s: 8, prepare_s: 3, teardown_s: 2 },
  };
  const schedule = lockWaitSchedule(["edit-owner"], table, table.recipe_sha256);
  // R5: the phase's setup and teardown count beside the site, and the margin covers all of it.
  expect(schedule.overhead_s).toBe(10);
  expect(lockWaitBudget(schedule, 125).pass).toBe(true);
  expect(lockWaitBudget(schedule, 124).pass).toBe(false);
  const unmeasured = lockWaitSchedule(
    ["edit-owner"],
    { ...table, overhead: undefined },
    table.recipe_sha256
  );
  expect(unmeasured.overhead_measured).toBe(false);
  expect(lockWaitBudget(unmeasured, 14400).pass).toBe(false);
  expect(lockWaitBudget(unmeasured, 14400, true).pass).toBe(true);
  expect(schedule.margin).toBe(1.25);
  for (const row of [
    { status: "ok", elapsed_s: 0 },
    { status: "FAIL", elapsed_s: 300 },
  ]) {
    const invalid = lockWaitSchedule(
      ["edit-owner"],
      { ...table, rows: [{ id: "edit-owner", ...row }] },
      table.recipe_sha256
    );
    expect(invalid.missing).toEqual(["edit-owner"]);
    expect(invalid.waves[0]?.sites[0]?.raw_span_s).toBe(row.elapsed_s);
    expect(lockWaitBudget(invalid, 14400).pass).toBe(false);
    expect(lockWaitBudget(invalid, 14400, true).pass).toBe(true);
  }
  // A measurement of another recipe proves nothing about this schedule's fit.
  expect(lockWaitSchedule(["edit-owner"], table, "s".repeat(64)).missing).toEqual(["edit-owner"]);
});

test("storage gate refuses storage faster than production's, passes slower, and leaves too few blocks or a broken pair unproven", () => {
  const commit = (calls: number, rows: number, read: number, readMs: number) => ({
    queryid: "42",
    userid: "10",
    dbid: "5",
    toplevel: true,
    stats_since: "2026-12-14 05:00:00+00",
    calls,
    rows,
    total_exec_time: readMs * 2,
    max_exec_time: readMs,
    shared_blks_hit: 10,
    shared_blks_read: read,
    shared_blk_read_time: readMs,
    query:
      "update embeddings e set embedding = v.embedding::vector from unnest($1) v where e.id = v.id",
  });
  const state = {
    pg_stat_statements_max: 10000,
    pg_stat_statements_save: true,
    dealloc: 0,
    stats_reset_us: 1,
    postmaster_start_us: 2,
    read_us: 3,
  };
  const before = { rows: [commit(1, 2, 100, 50)], state, startBound: undefined };
  // 2,000 blocks in 400 ms: 0.2 ms a block, faster than production's 0.687.
  const fast = storageGate(
    before,
    { rows: [commit(9, 20, 2100, 450)], state, startBound: undefined },
    0.687,
    1000
  );
  expect(fast).toMatchObject({ verdict: "refuse", shared_blks_read: 2000, ms_per_block_read: 0.2 });
  // 2,000 blocks in 2 s: 1 ms a block, no faster than production's.
  const slow = storageGate(
    before,
    { rows: [commit(9, 20, 2100, 2050)], state, startBound: undefined },
    0.687,
    1000
  );
  expect(slow).toMatchObject({ verdict: "pass", ms_per_block_read: 1 });
  // Too few blocks prove nothing either way.
  const few = storageGate(
    before,
    { rows: [commit(2, 3, 200, 60)], state, startBound: undefined },
    0.687,
    1000
  );
  expect(few).toMatchObject({ verdict: "unproven", shared_blks_read: 100 });
  // A pair whose entry was evicted between the reads is no pair, so it proves nothing either.
  const reset = storageGate(
    before,
    { rows: [commit(9, 20, 2100, 450)], state: { ...state, dealloc: 1 }, startBound: undefined },
    0.687,
    1000
  );
  expect(reset.verdict).toBe("unproven");
});

test("R1: the storage gate admits only a proven pair: it passes slower storage, refuses faster and stops on an unproven pair", () => {
  const dir = join(work, `storage-gate-${runs++}`);
  mkdirSync(dir, { recursive: true });
  const commit = (calls: number, read: number, readMs: number) => ({
    queryid: "42",
    userid: "10",
    dbid: "5",
    toplevel: true,
    stats_since: "2026-12-14 05:00:00+00",
    calls,
    rows: calls * 2,
    total_exec_time: readMs * 2,
    max_exec_time: readMs,
    shared_blks_hit: 10,
    shared_blks_read: read,
    shared_blk_read_time: readMs,
    query:
      "update embeddings e set embedding = v.embedding::vector from unnest($1) v where e.id = v.id",
  });
  const state = {
    pg_stat_statements_max: 10000,
    pg_stat_statements_save: true,
    dealloc: 0,
    stats_reset_us: 1,
    postmaster_start_us: 2,
    read_us: 3,
  };
  const write = (name: string, row: ReturnType<typeof commit>, dealloc = 0) => {
    writeFileSync(join(dir, `${name}.json`), JSON.stringify([row]));
    writeFileSync(join(dir, `${name}-info.json`), JSON.stringify({ ...state, dealloc }));
  };
  write("before", commit(1, 100, 50));
  write("slow", commit(9, 2100, 2050));
  write("fast", commit(9, 2100, 450));
  write("few", commit(2, 200, 60));
  write("evicted", commit(9, 2100, 2050), 1);
  const gate = (after: string) =>
    Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "storage-gate",
      "--run",
      dir,
      "--before",
      "before.json",
      "--after",
      `${after}.json`,
      "--out",
      join(dir, `${after}-gate.json`),
    ]).exitCode;
  expect(gate("slow")).toBe(0);
  expect(gate("fast")).toBe(2);
  expect(gate("few")).toBe(3);
  expect(gate("evicted")).toBe(3);
  expect(JSON.parse(readFileSync(join(dir, "evicted-gate.json"), "utf8")).verdict).toBe("unproven");
});

test("transaction evidence is accepted only where every boot logged the 2500 ms threshold", () => {
  const listening =
    'time=2026-12-14T05:00:00Z level=INFO msg="dispatch: listening" addr=127.0.0.1:1';
  const threshold = (ms: number) =>
    `time=2026-12-14T05:00:00Z level=INFO msg="dispatch: transaction evidence threshold" threshold_ms=${ms}`;
  const on = transactionEvidence([
    { name: "logs/measured.log", text: `${threshold(2500)}\n${listening}` },
    { name: "logs/boot-aux-plain-0.log", text: `${threshold(2500)}\n${listening}` },
    { name: "logs/command-x.log", text: "no boot here" },
  ]);
  expect(on).toEqual({
    setting_ms: 2500,
    accepted: true,
    boots: [
      { log: "logs/measured.log", threshold_ms: 2500 },
      { log: "logs/boot-aux-plain-0.log", threshold_ms: 2500 },
    ],
  });
  // A base binary without the setting logs no line; another threshold is not the setting either.
  for (const text of [listening, `${threshold(1000)}\n${listening}`])
    expect(transactionEvidence([{ name: "logs/measured.log", text }]).accepted).toBe(false);
  expect(transactionEvidence([]).accepted).toBe(false);
});

/** A statement log line under WITNESS_LOG_PREFIX: its time, backend, transaction, message and xid. */
function witnessLine(
  at: string,
  pid: number,
  vxid: string,
  level: string,
  text: string,
  xid = 0
): string {
  return `2026-12-14 05:00:${at} UTC [${pid}] dispatch@st_run [unknown] xid=${xid} vxid=${vxid} session=6b1f90b1.${pid.toString(16)} ${level}:  ${text}`;
}

const CLAIM_TEXT =
  "with head as ( select kind, id from embeddings where embedded_hash is distinct from content_hash limit $1 for update skip locked ) select 1";
const COMMIT_TEXT =
  "update embeddings e set embedding = v.embedding::vector from unnest($1) v where e.id = v.id";

/** An auto_explain plan record: its duration, the rows its top node returned and the rows its update wrote. */
function planText(
  text: string,
  ms: number,
  returned: number,
  modified: number,
  read: number,
  readMs: number
): string {
  return `duration: ${ms} ms  plan:\n\tQuery Text: ${text}\n\tUpdate on embeddings  (actual rows=${returned}.00 loops=1)\n\t  Buffers: shared hit=10 read=${read}\n\t  I/O Timings: shared read=${readMs}\n\t  ->  Seq Scan on embeddings  (actual rows=${modified}.00 loops=1)`;
}

/** Claim and commit executions, each in a transaction of its own whose end is proven, bounded or unknown. */
const EXECUTION_LOG = [
  witnessLine("01.000", 11, "3/7", "LOG", "statement: begin"),
  witnessLine("01.020", 11, "3/7", "LOG", planText(CLAIM_TEXT, 12.5, 4, 3, 3, 1.5)),
  witnessLine("01.050", 11, "3/7", "LOG", "statement: commit"),
  witnessLine("01.051", 11, "3/7", "LOG", "duration: 0.300 ms"),
  witnessLine("10.000", 12, "4/9", "LOG", `execute s1: ${COMMIT_TEXT}`),
  witnessLine("16.100", 12, "4/9", "LOG", planText(COMMIT_TEXT, 6100, 0, 5, 900, 5900)),
  witnessLine("16.200", 12, "4/10", "LOG", "statement: select 1"),
  witnessLine("20.000", 13, "5/2", "LOG", `execute s1: ${COMMIT_TEXT}`),
  witnessLine(
    "21.000",
    13,
    "5/2",
    "LOG",
    "process 13 still waiting for ShareLock on transaction 991 after 1000.05 ms"
  ),
  witnessLine("21.500", 13, "5/2", "LOG", planText(COMMIT_TEXT, 1500, 0, 2, 0, 0)),
  witnessLine("21.600", 13, "5/2", "LOG", "statement: rollback"),
  witnessLine("21.601", 13, "5/2", "LOG", "duration: 0.100 ms"),
  witnessLine("30.000", 14, "6/1", "LOG", `execute s1: ${COMMIT_TEXT}`),
  witnessLine("32.000", 14, "6/1", "ERROR", "canceling statement due to statement timeout"),
  witnessLine("32.000", 14, "6/1", "STATEMENT", COMMIT_TEXT),
  witnessLine("32.100", 14, "6/2", "LOG", "statement: select 1"),
  witnessLine("40.000", 16, "7/3", "LOG", "statement: begin"),
  witnessLine("40.100", 16, "7/3", "LOG", planText(COMMIT_TEXT, 100, 0, 2, 0, 0)),
  witnessLine("40.200", 16, "7/3", "LOG", "statement: commit"),
  witnessLine("40.201", 16, "7/3", "ERROR", "could not serialize access due to concurrent update"),
  witnessLine("40.300", 16, "7/4", "LOG", "statement: select 1"),
  witnessLine("50.000", 17, "8/1", "LOG", "statement: begin"),
  witnessLine("50.100", 17, "8/1", "LOG", planText(COMMIT_TEXT, 90, 0, 3, 1, 0.5)),
  witnessLine("50.150", 17, "8/1", "LOG", "statement: commit"),
  witnessLine("50.151", 17, "8/1", "LOG", "duration: 0.200 ms"),
  witnessLine("55.000", 15, "9/1", "LOG", planText("select 1 from issues", 1, 1, 0, 0, 0)),
].join("\n");

const SMALL_BASE = (id: string) => ({
  id,
  fixture_state: "f",
  invocation: { what: "w", started_us: 0, ended_us: 0, status: null, detail: "" },
});

test("R8-R10, F4, F5: each claim and commit is judged by its own plan record and its transaction's proven or bounded end; a cancelled one or an unknown end cannot pass", () => {
  const executions = statementExecutions(EXECUTION_LOG);
  expect(
    executions.map(
      ({ statement, pid, returned_rows, modified_rows, blocks_read, cancelled, lock_waits }) => ({
        statement,
        pid,
        returned_rows,
        modified_rows,
        blocks_read,
        cancelled,
        waits: lock_waits.length,
      })
    )
  ).toEqual([
    {
      statement: "claim",
      pid: 11,
      returned_rows: 4,
      modified_rows: 3,
      blocks_read: 3,
      cancelled: false,
      waits: 0,
    },
    {
      statement: "commit",
      pid: 12,
      returned_rows: 0,
      modified_rows: 5,
      blocks_read: 900,
      cancelled: false,
      waits: 0,
    },
    {
      statement: "commit",
      pid: 13,
      returned_rows: 0,
      modified_rows: 2,
      blocks_read: 0,
      cancelled: false,
      waits: 1,
    },
    {
      statement: "commit",
      pid: 14,
      returned_rows: null,
      modified_rows: null,
      blocks_read: null,
      cancelled: true,
      waits: 0,
    },
    {
      statement: "commit",
      pid: 16,
      returned_rows: 0,
      modified_rows: 2,
      blocks_read: 0,
      cancelled: false,
      waits: 0,
    },
    {
      statement: "commit",
      pid: 17,
      returned_rows: 0,
      modified_rows: 3,
      blocks_read: 1,
      cancelled: false,
      waits: 0,
    },
  ]);
  const transactions = loggedTransactions(EXECUTION_LOG);
  const tx = (pid: number) =>
    transactions.find(
      (one) => one.pid === pid && !one.statements.every((text) => text === "select 1")
    );
  expect(tx(11)).toMatchObject({ outcome: "committed", end_proven: true });
  expect(tx(13)).toMatchObject({ outcome: "rolled back", end_proven: true });
  // F5: a logged COMMIT its transaction then errored on is no commit; without the error it is one.
  expect(tx(16)).toMatchObject({ outcome: "rolled back", end_proven: false });
  const clean = loggedTransactions(
    EXECUTION_LOG.replace(
      /^.*could not serialize.*$/m,
      witnessLine("40.201", 16, "7/3", "LOG", "duration: 0.150 ms")
    )
  );
  expect(clean.find((one) => one.key.startsWith("16@") && one.key.endsWith("#7/3"))).toMatchObject({
    outcome: "committed",
    end_proven: true,
  });
  // An implicit transaction's end is bounded by its backend's next line, never taken for a commit.
  expect(tx(12)).toMatchObject({
    outcome: "unknown",
    end_proven: false,
    end_ms: Date.parse("2026-12-14T05:00:16.200Z"),
  });
  const pick = (...pids: number[]) => executions.filter((one) => pids.includes(one.pid));
  const all = claimCommitCase(SMALL_BASE("claim-commit"), executions, transactions, [], []);
  expect(all.verdict).toBe("fail");
  expect(all.reasons).toEqual([
    "1 claim or commit waits on another transaction's lock",
    "1 claim or commit transactions ran past 5 s",
    "1 executions were cancelled, their cost unknown",
  ]);
  expect(
    claimCommitCase(SMALL_BASE("claim-commit"), pick(11, 17), transactions, [], []).verdict
  ).toBe("pass");
  expect(
    claimCommitCase(SMALL_BASE("claim-commit"), pick(11, 17), transactions, ["pid 9 waiting"], [])
      .verdict
  ).toBe("fail");
  // F4's control: a claim beside a cancelled commit of unknown cost no longer passes.
  expect(
    claimCommitCase(SMALL_BASE("claim-commit"), pick(11, 14), transactions, [], [])
  ).toMatchObject({ verdict: "unproven" });
  // An errored commit's end is bounded by its backend's next line, here within 5 s.
  expect(
    claimCommitCase(SMALL_BASE("claim-commit"), pick(11, 16), transactions, [], []).verdict
  ).toBe("pass");
  expect(
    claimCommitCase(SMALL_BASE("claim-commit"), pick(17), transactions, [], []).reasons
  ).toContain("no claim execution ran in the case's window (no reach witness)");
  // F6: the long commit is I/O-only only with complete samples of its backend from its
  // transaction's start, each an I/O wait.
  const at = (s: number) => Date.parse(`2026-12-14T05:00:${s.toFixed(3).padStart(6, "0")}Z`) * 1000;
  const io = Array.from({ length: 122 }, (_, n) => ({
    at_us: at(10.05) + n * 50_000,
    pid: 12,
    session_start_s: 0x6b1f90b1,
    wait_event_type: "IO",
  }));
  expect(
    claimCommitCase(SMALL_BASE("claim-commit"), pick(11, 12), transactions, [], io)
  ).toMatchObject({ verdict: "fail", io_only: true });
  const lockSample = io.map((sample, n) =>
    n === 40 ? { ...sample, wait_event_type: "Lock" } : sample
  );
  expect(
    claimCommitCase(SMALL_BASE("claim-commit"), pick(11, 12), transactions, [], lockSample).io_only
  ).toBeUndefined();
  expect(
    claimCommitCase(
      SMALL_BASE("claim-commit"),
      pick(11, 12),
      transactions,
      [],
      io.filter((_, n) => n !== 40 && n !== 41)
    ).io_only
  ).toBeUndefined();
  // No sample in its first 400 ms: an early client or lock wait cannot be told apart.
  expect(
    claimCommitCase(
      SMALL_BASE("claim-commit"),
      pick(11, 12),
      transactions,
      [],
      io.filter((sample) => sample.at_us >= at(10.4))
    ).io_only
  ).toBeUndefined();
  // A second failure beside the timing (a lock wait) is never demoted.
  expect(
    claimCommitCase(SMALL_BASE("claim-commit"), pick(11, 12, 13), transactions, [], io).io_only
  ).toBeUndefined();
});

test("F2: a small case's witness is its own invocation's transaction, correlated by its document, revision and marker together, and it passes only on a proven end or bound within its bound", () => {
  const insert =
    "insert into artifact_versions (artifact_id, number, markdown, authors, named, summary, doc_update_version, created_at) values ($1, $2, $3, $4, $5, $6, $7, $8)";
  // Every document's edits move the same revision-token sequence, so a token alone names no edit.
  const edit = (
    at: string,
    pid: number,
    vxid: string,
    doc: string,
    revision: number,
    summary: string
  ) => [
    witnessLine(at, pid, vxid, "LOG", `execute s2: ${insert}`),
    witnessLine(
      at,
      pid,
      vxid,
      "DETAIL",
      `Parameters: $1 = '${doc}', $2 = ${revision}, $3 = '# Lock wait\n\nRevision token r${revision}.', $4 = '[]', $5 = 'f', $6 = '${summary}', $7 = '3', $8 = '2026-12-14 05:00:10+00'`
    ),
  ];
  const mine = "small case version-insert 5e0c";
  const log = [
    witnessLine("10.000", 21, "8/1", "LOG", "statement: begin"),
    ...edit("10.200", 21, "8/1", "doc-a", 9, mine),
    witnessLine("13.000", 21, "8/1", "LOG", "statement: commit"),
    witnessLine("13.001", 21, "8/1", "LOG", "duration: 0.400 ms"),
    witnessLine("10.500", 22, "9/1", "LOG", "statement: begin"),
    ...edit("10.600", 22, "9/1", "doc-b", 9, "load edit"),
    witnessLine("20.000", 23, "10/1", "LOG", "statement: begin"),
    ...edit("20.100", 23, "10/1", "doc-a", 10, mine),
    witnessLine("26.000", 23, "10/1", "LOG", "statement: commit"),
    witnessLine("26.001", 23, "10/1", "LOG", "duration: 0.400 ms"),
    witnessLine("30.000", 24, "11/1", "LOG", "statement: begin"),
    ...edit("30.100", 24, "11/1", "doc-a", 11, mine),
  ].join("\n");
  const at = (s: number) => Date.parse(`2026-12-14T05:00:${String(s).padStart(2, "0")}Z`) * 1000;
  const transactions = loggedTransactions(log);
  const base = (from: number, to: number, status = 200) => ({
    id: "version-insert",
    fixture_state: "f",
    invocation: { what: "edit", started_us: at(from), ended_us: at(to), status, detail: "" },
  });
  const witness = (from: number, to: number, revision: number, ...needles: string[]) =>
    invocationWitness(transactions, "version-insert", at(from), at(to), [
      "'doc-a'",
      `Revision token r${revision}.`,
      ...needles,
    ]);
  const own = witness(10, 13, 9, mine);
  expect(own.witness?.key).toBe(`21@${0x6b1f90b1}#8/1`);
  expect(boundedCase(base(10, 13), own, 5000, []).verdict).toBe("pass");
  // The other document's edit to the same revision in the same span is no witness; without the
  // document and marker either could be.
  const token = invocationWitness(transactions, "version-insert", at(10), at(13), [
    "Revision token r9.",
  ]);
  expect(token.candidates).toBe(2);
  expect(boundedCase(base(10, 13), token, 5000, []).verdict).toBe("unproven");
  // No transaction holding the case's own marker: unproven, never a pass or a reach failure.
  const missing = witness(10, 13, 9, "small case version-insert ffff");
  expect(boundedCase(base(10, 13), missing, 5000, [])).toMatchObject({
    verdict: "unproven",
    reasons: [expect.stringContaining("no transaction of its path holds its own values together")],
  });
  const slow = witness(20, 26, 10, mine);
  expect(boundedCase(base(20, 26), slow, 5000, []).verdict).toBe("fail");
  // An end the log never shows is unproven, never a pass.
  const open = witness(30, 31, 11, mine);
  expect(boundedCase(base(30, 31), open, 5000, [])).toMatchObject({
    verdict: "unproven",
    reasons: ["its transaction's end is unknown"],
  });
  // F6: a refused invocation beside the timing failure is never demoted to I/O-only.
  const io = Array.from({ length: 121 }, (_, n) => ({
    at_us: at(20) + 50_000 + n * 50_000,
    pid: 23,
    session_start_s: 0x6b1f90b1,
    wait_event_type: "IO",
  }));
  expect(boundedCase(base(20, 26), slow, 5000, io)).toMatchObject({
    verdict: "fail",
    io_only: true,
  });
  expect(boundedCase(base(20, 26, 409), slow, 5000, io).io_only).toBeUndefined();
  // A sampler blind to the first 500 ms proves nothing of them.
  expect(
    boundedCase(
      base(20, 26),
      slow,
      5000,
      io.filter((sample) => sample.at_us >= at(20) + 500_000)
    ).io_only
  ).toBeUndefined();
});

/** The window-row case's owner and the times of its statement log (witnessLine's), in microseconds. */
const WINDOW_OWNER = "doc-a";
const WINDOW_AT = (s: string) => Date.parse(`2026-12-14T05:00:${s}Z`) * 1000;
/** The owner's source as the window-row case reads it at its staging and at its last read. */
const WINDOW_SOURCE: OwnerSource = { version: 5, block_version: 5, blocks: "d".repeat(32) };

/**
 * The statements of the window arm (refs at 7f847e19) and the embedding queue (its claim and
 * commit with skip locked, at 041d3029), as the server sends them.
 */
const WINDOW_SQL = {
  try: "with taken as materialized ( select 1 from embeddings where kind = $1 and kind in ('document_block') and split_part(id, '#', 1) = $2 for update skip locked ) select (select count(*) from taken) = 1",
  prewrite:
    "select embeddings_enqueue_window($1, $2 || '#' || w.suffix, w.text, w.covers) from jsonb_to_recordset($3::jsonb) as w (suffix text, text text, covers text[])",
  final:
    "with retained as materialized ( select e.embedding is not null as held from jsonb_to_recordset($3::jsonb) as w (suffix text, text text) join embeddings e on e.kind = $1 and e.id = $2 || '#' || w.suffix ) select true as written, 0",
  bound: "select set_config('statement_timeout', $1, true)",
  claim:
    "with head as ( select kind, id, nothing, inserts from embeddings ), taken as ( select kind, id, inserts from head ), locked as ( select kind, id, nothing from taken for update of e skip locked ), claimed as ( update embeddings e set next_attempt_at = now() + $2 from locked where not locked.nothing and e.kind = locked.kind and e.id = locked.id returning e.kind, e.id ) select 'claimed', kind, id from claimed",
  renewal:
    "update embeddings e set next_attempt_at = now() + $4 from unnest($1::text[], $2::text[], $3::text[]) as v(kind, id, content_hash) where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash",
  commit:
    "with v as ( select * from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as v(kind, id, content_hash, embedding) ), locked as ( select e.kind, e.id from v join embeddings e on e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash for update of e skip locked ), written as ( update embeddings e set embedding = v.embedding::vector, embedded_hash = e.content_hash, model = $5, embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now() from v join locked l on l.kind = v.kind and l.id = v.id where e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash returning e.kind, e.id ) select true, kind, id from written",
  // The coverage pass's changes (coverage.go); the first three bind the window's keys as $3.
  dropForeignVectors:
    "with picked as ( select kind, id from embeddings where kind = $1 and id = any($3::text[]) and embedding is not null and model is distinct from $2 for update skip locked ) update embeddings e set embedding = null, model = null, embedded_hash = null, embedded_at = null, attempt_count = case when e.embedded_hash = e.content_hash then 0 else e.attempt_count end, confirmed_failures = case when e.embedded_hash = e.content_hash then 0 else e.confirmed_failures end, next_attempt_at = case when e.embedded_hash = e.content_hash then now() else e.next_attempt_at end, pending_since = case when e.embedded_hash = e.content_hash then now() else e.pending_since end from picked where e.kind = picked.kind and e.id = picked.id",
  readmitForeignDead:
    "with candidates as materialized ( select kind, id, embedding is not null as vector from embeddings where kind = $1 and id = any($3::text[]) and dead and dead_model is distinct from $2 order by id for update skip locked ), weighed as materialized ( select candidates.*, sum(case when vector then $5 else 0 end) over (order by id) as inserts from candidates ), changed as ( update embeddings e set dead = false, confirmed_failures = 0, attempt_count = 0, next_attempt_at = now(), pending_since = now(), dead_model = null from weighed w where e.kind = w.kind and e.id = w.id and w.inserts <= $4 and (w.vector or e.embedding is null) returning 1 ) select (select count(*) from changed), (select id from weighed where inserts > $4 order by id limit 1)",
  settleDeadNothingToEmbed:
    "with picked as ( select kind, id from embeddings where kind = $1 and id = any($3::text[]) and dead and (text_snapshot !~ '[^[:space:]]') for update skip locked ) update embeddings e set embedding = null, embedded_hash = e.content_hash, model = $2::text, embedded_at = now(), attempt_count = 0, confirmed_failures = 0, dead = false, dead_model = null, next_attempt_at = now() from picked where e.kind = picked.kind and e.id = picked.id",
  // It writes text_snapshot and content_hash, so it is none of the embedder's own writes.
  repairStaleIssues:
    "with candidates as materialized ( select e.kind, e.id, found.seen, item.text, item.hash, e.embedding is not null as vector from unnest($2::text[], $3::text[]) as found (id, seen) join embeddings e on e.kind = $1::text and e.id = found.id order by e.id ), weighed as materialized ( select candidates.*, sum(case when vector then $5 else 0 end) over (order by id) as inserts from candidates ), changed as ( update embeddings e set text_snapshot = w.text, content_hash = w.hash, attempt_count = 0, confirmed_failures = 0, dead = false, dead_model = null, next_attempt_at = now(), pending_since = now() from weighed w where e.kind = w.kind and e.id = w.id and w.inserts <= $6 and (w.vector or e.embedding is null) and e.content_hash = w.seen returning 1 ) select (select count(*) from changed), (select id from weighed where inserts > $6 order by id limit 1)",
};

/**
 * A window-arm transaction's lines: its try of the owner's window rows, then its write with the
 * windows it binds (as PostgreSQL logs a bound value: quoted, its quotes doubled), and its commit
 * at its four times.
 */
function windowArmLines(
  at: [string, string, string, string],
  pid: number,
  vxid: string,
  xid: number,
  write: { sql: string; windows: LoggedWindow[]; payload?: string } | null
): string[] {
  const payload =
    write?.payload ??
    JSON.stringify(
      write?.windows.map((window, position) => ({
        text: window.text,
        covers: window.covers,
        suffix: window.suffix,
        position,
      }))
    );
  return [
    witnessLine(at[0], pid, vxid, "LOG", "statement: begin"),
    witnessLine(at[0], pid, vxid, "LOG", `execute s1: ${WINDOW_SQL.try}`),
    witnessLine(
      at[0],
      pid,
      vxid,
      "DETAIL",
      `Parameters: $1 = 'document_block', $2 = '${WINDOW_OWNER}'`,
      xid
    ),
    ...(write === null
      ? []
      : [
          witnessLine(at[1], pid, vxid, "LOG", `execute s2: ${write.sql}`, xid),
          witnessLine(
            at[1],
            pid,
            vxid,
            "DETAIL",
            `Parameters: $1 = 'document_block', $2 = '${WINDOW_OWNER}', $3 = '${payload.replaceAll("'", "''")}'`,
            xid
          ),
        ]),
    witnessLine(at[2], pid, vxid, "LOG", "statement: commit", xid),
    witnessLine(at[3], pid, vxid, "LOG", "duration: 0.100 ms", xid),
  ];
}

/** An embedding queue transaction's lines: its bound, its statement with the ids it binds, if any. */
function embedderLines(
  at: string,
  pid: number,
  vxid: string,
  xid: number,
  sql: string,
  ids?: string[]
): string[] {
  return [
    witnessLine(at, pid, vxid, "LOG", `execute s5: ${WINDOW_SQL.bound}`),
    witnessLine(at, pid, vxid, "DETAIL", "Parameters: $1 = '4500'"),
    witnessLine(at, pid, vxid, "LOG", `execute s6: ${sql}`),
    ...(ids === undefined
      ? []
      : [
          witnessLine(
            at,
            pid,
            vxid,
            "DETAIL",
            `Parameters: $1 = '{document_block}', $2 = '{${ids.join(",")}}', $3 = '{h}'`
          ),
        ]),
    witnessLine(at, pid, vxid, "LOG", "duration: 1.000 ms", xid),
  ];
}

/**
 * A coverage pass change's lines (coverage.go apply): its statement, its own implicit transaction,
 * binding the kind, the embedder's identity and the window's keys ($3).
 */
function coverageLines(
  at: string,
  pid: number,
  vxid: string,
  xid: number,
  sql: string,
  ids: string[]
): string[] {
  return [
    witnessLine(at, pid, vxid, "LOG", `execute s8: ${sql}`),
    witnessLine(
      at,
      pid,
      vxid,
      "DETAIL",
      `Parameters: $1 = 'document_block', $2 = 'stub-identity', $3 = '{${ids.join(",")}}'`
    ),
    witnessLine(at, pid, vxid, "LOG", "duration: 1.000 ms", xid),
  ];
}

/** One of the owner's window rows with its text, covers and project key. */
function windowRow(
  suffix: string,
  xmin: string,
  text: string,
  change: Partial<WindowRow> = {}
): WindowRow {
  return {
    id: `${WINDOW_OWNER}#${suffix}`,
    xmin,
    text,
    content_hash: createHash("sha256").update(text).digest("hex"),
    covers: [`b${suffix}`],
    project_key: "P",
    owner_project_key: "P",
    ...change,
  };
}

test("F3: the window row's no-wait drive judges from the state after its own staging write, a hold past 5 s and the protected pass's own backend, and ties the rows to the pass's own logged window writes, the embedding queue's writes aside", async () => {
  // The real shape: the pass prewrites its changed windows in chunks, each its own transaction
  // (120, 121), then its whole-set statement (122) clears the debt; the embedding queue renews a
  // row in the hold (119), claims and commits rows before the read after the release (123, 124),
  // and commits again before the last read (125).
  const newOne = "alpha  it's new";
  const windows: LoggedWindow[] = [
    { suffix: "1", text: newOne, covers: ["b1"] },
    { suffix: "2", text: "beta new", covers: ["b2"] },
    { suffix: "3", text: "gamma", covers: ["b3"] },
  ];
  const final = (payload?: string) =>
    windowArmLines(["09.400", "09.450", "09.500", "09.501"], 32, "6/3", 122, {
      sql: WINDOW_SQL.final,
      windows,
      ...(payload === undefined ? {} : { payload }),
    });
  const logOf = (change: { final?: string[]; extra?: string[] } = {}) =>
    [
      ...windowArmLines(["02.000", "02.000", "02.100", "02.101"], 31, "5/1", 110, null),
      ...embedderLines("03.000", 40, "9/0", 119, WINDOW_SQL.renewal, [`${WINDOW_OWNER}#3`]),
      ...windowArmLines(["09.000", "09.050", "09.100", "09.101"], 32, "6/1", 120, {
        sql: WINDOW_SQL.prewrite,
        windows: windows.slice(0, 1),
      }),
      ...windowArmLines(["09.200", "09.250", "09.300", "09.301"], 32, "6/2", 121, {
        sql: WINDOW_SQL.prewrite,
        windows: windows.slice(1, 2),
      }),
      ...(change.final ?? final()),
      ...embedderLines("09.600", 40, "9/1", 123, WINDOW_SQL.claim),
      ...embedderLines("09.700", 40, "9/2", 124, WINDOW_SQL.commit, [`${WINDOW_OWNER}#2`]),
      ...embedderLines("12.000", 40, "9/3", 125, WINDOW_SQL.commit, [`${WINDOW_OWNER}#1`]),
      ...(change.extra ?? []),
    ].join("\n");
  const log = logOf();
  const invocations = windowInvocations(log, WINDOW_OWNER);
  expect(invocations.map((one) => [one.xid, one.ended, one.write])).toEqual([
    ["110", "commit", null],
    ["120", "commit", "prewrite"],
    ["121", "commit", "prewrite"],
    ["122", "commit", "final"],
  ]);
  // The payload is read back exactly as bound: its doubled quote undone, its two spaces kept.
  expect(invocations[1]?.windows).toEqual(windows.slice(0, 1));
  const staged: WindowState = {
    rows: [
      windowRow("1", "100", "alpha old"),
      windowRow("2", "100", "beta old"),
      windowRow("3", "100", "gamma"),
    ],
    owed: true,
    state_xmin: "51",
  };
  const during: WindowState = {
    ...staged,
    rows: [...staged.rows.slice(0, 2), windowRow("3", "119", "gamma")],
  };
  const released = (rows: WindowRow[]): WindowState => ({ rows, owed: false, state_xmin: "122" });
  const afterRelease = released([
    windowRow("1", "123", newOne),
    windowRow("2", "124", "beta new"),
    windowRow("3", "119", "gamma"),
  ]);
  const afterFurther = released([
    windowRow("1", "125", newOne),
    windowRow("2", "124", "beta new"),
    windowRow("3", "119", "gamma"),
  ]);
  type Invocation = (typeof invocations)[number];
  const protectedPass = invocations[0] ?? null;
  const laterPass = invocations[3] ?? null;
  const evidence = {
    owner: WINDOW_OWNER,
    held_row: `${WINDOW_OWNER}#1` as string | null,
    before_staging: { ...staged, owed: false, state_xmin: "50" },
    staged,
    during,
    after_release: afterRelease,
    after_further: afterFurther,
    held_us: WINDOW_AT("01.000"),
    released_us: WINDOW_AT("08.000"),
    after_further_us: WINDOW_AT("20.000"),
    protected_pass: protectedPass as Invocation | null,
    later_pass: laterPass as Invocation | null,
    further_pass: { at_us: WINDOW_AT("15.000"), due_us: WINDOW_AT("10.000"), line: "pass" },
    // Another backend's ungranted request is not the protected pass's.
    ungranted: [
      { at_us: WINDOW_AT("02.050"), pid: 99, locktype: "transactionid", mode: "ShareLock" },
    ],
    sample_gaps_us: [50_000, 51_000],
    samples: 2,
    sampled_until_us: WINDOW_AT("10.000"),
    // The owner's source held from its staging to the last read: no load or other write gave it
    // new input.
    source_staged: WINDOW_SOURCE as OwnerSource | null,
    source_last: WINDOW_SOURCE as OwnerSource | null,
    statement_log: log,
    server_log: "",
  };
  const passed = windowRowCase(SMALL_BASE("window-row"), evidence);
  expect(passed).toMatchObject({ verdict: "pass", reasons: [] });
  expect(passed.witness).not.toHaveProperty("statement_log");
  expect(passed.witness).toMatchObject({
    embedder_writes: {
      "119": { kinds: ["renewal"] },
      "123": { kinds: ["claim"], ids: null },
      "124": { kinds: ["commit"] },
      "125": { kinds: ["commit"] },
    },
  });
  const rollback = (at: string, path: string, id: string) =>
    `time=2026-12-14T05:00:${at}Z level=WARN msg="dispatch: block index: a statement passed its server bound and rolled back" path=${path} kind=document_block id=${id}`;
  // A row the second chunk wrote, which the embedding queue has not written since.
  const prewritten = (rows: WindowRow[]) =>
    rows.map((row) => (row.id === `${WINDOW_OWNER}#2` ? { ...row, xmin: "121" } : row));
  const chunkKept = {
    after_release: released(prewritten(afterRelease.rows)),
    after_further: released(prewritten(afterFurther.rows)),
  };
  expect(windowRowCase(SMALL_BASE("window-row"), { ...evidence, ...chunkKept }).verdict).toBe(
    "pass"
  );
  const withRow = (state: WindowState, suffix: string, change: Partial<WindowRow>) => ({
    ...state,
    rows: state.rows.map((row) =>
      row.id === `${WINDOW_OWNER}#${suffix}` ? { ...row, ...change } : row
    ),
  });
  const failing: [string, Partial<typeof evidence>][] = [
    ["protected rows were written", { during: { ...during, state_xmin: "52" } }],
    ["did not last more than 5 s", { released_us: WINDOW_AT("05.500") }],
    [
      "no protected pass of this document began and ended during the hold",
      { protected_pass: protectedPass === null ? null : { ...protectedPass, ended: null } },
    ],
    [
      "the protected pass made 1 ungranted lock requests",
      {
        ungranted: [
          { at_us: WINDOW_AT("02.050"), pid: 31, locktype: "transactionid", mode: "ShareLock" },
        ],
      },
    ],
    [
      "no pass of this document after the release committed a write",
      { later_pass: laterPass === null ? null : { ...laterPass, ended: "rollback" } },
    ],
    [
      "no pass of this document after the release committed a write",
      { later_pass: laterPass === null ? null : { ...laterPass, xid: null } },
    ],
    [
      "the debt's clearance is not the later pass's own write",
      {
        after_release: { ...afterRelease, state_xmin: "130" },
        after_further: { ...afterFurther, state_xmin: "130" },
      },
    ],
    ["the further pass wrote again", { after_further: { ...afterFurther, state_xmin: "131" } }],
    ["sampling did not run whole", { sampled_until_us: WINDOW_AT("09.000") }],
    ["sampling did not run whole", { sample_gaps_us: [50_000, 150_000] }],
    // An embedding queue write that changes a window-arm column.
    [
      `window row ${WINDOW_OWNER}#2's content_hash is not what the pass wrote (xid 124)`,
      {
        after_release: withRow(afterRelease, "2", { content_hash: "0".repeat(64) }),
        after_further: withRow(afterFurther, "2", { content_hash: "0".repeat(64) }),
      },
    ],
    // A row version no logged transaction explains, and the queue's commit of another row.
    [
      `window row ${WINDOW_OWNER}#1's version (xid 999) is neither`,
      { after_release: withRow(afterRelease, "1", { xmin: "999" }) },
    ],
    [
      `window row ${WINDOW_OWNER}#1's version (xid 124) is neither`,
      { after_release: withRow(afterRelease, "1", { xmin: "124" }) },
    ],
    // A transaction that runs the queue's commit beside another write is not the queue's.
    [
      `window row ${WINDOW_OWNER}#2's version (xid 126) is neither`,
      {
        statement_log: logOf({
          extra: [
            ...embedderLines("09.800", 41, "9/4", 126, WINDOW_SQL.commit, [`${WINDOW_OWNER}#2`]),
            witnessLine(
              "09.800",
              41,
              "9/4",
              "LOG",
              "execute s7: update embeddings set text_snapshot = $1 where id = $2",
              126
            ),
          ],
        }),
        after_release: withRow(afterRelease, "2", { xmin: "126" }),
        after_further: withRow(afterFurther, "2", { xmin: "126" }),
      },
    ],
    // A window write of the owner between the read after the release and the last read.
    [
      "a window transaction of the owner (pid 33, xid 130) began after the later pass",
      {
        statement_log: logOf({
          extra: windowArmLines(["12.500", "12.550", "12.600", "12.601"], 33, "7/1", 130, {
            sql: WINDOW_SQL.prewrite,
            windows: windows.slice(0, 1),
          }),
        }),
      },
    ],
    // A chunk the server logged as rolled back is not the pass's write, whatever the log says.
    [
      `window row ${WINDOW_OWNER}#2's version (xid 121) is neither`,
      { ...chunkKept, server_log: rollback("09.350", "window-prewrite", `${WINDOW_OWNER}#2`) },
    ],
    [
      "the server logged a rollback of the later pass's whole-set write (xid 122)",
      { server_log: rollback("09.550", "window-final", WINDOW_OWNER) },
    ],
    [
      "the later pass (xid 122) ran no whole-set write that the statement log holds whole",
      { statement_log: logOf({ final: final('[{"text": "gam') }) },
    ],
    // Content the pass's writes did not leave: an old text, a row its windows do not name, covers
    // or a project key not the window write's.
    [
      `window row ${WINDOW_OWNER}#1's text, content_hash is not what the pass wrote (xid 123)`,
      { after_release: withRow(afterRelease, "1", windowRow("1", "123", "alpha old")) },
    ],
    [
      `window row ${WINDOW_OWNER}#4 (xid 122) is no window of the pass's writes`,
      { after_release: released([...afterRelease.rows, windowRow("4", "122", "delta")]) },
    ],
    [
      `window row ${WINDOW_OWNER}#1's covers is not what the pass wrote`,
      { after_release: withRow(afterRelease, "1", { covers: ["bX"] }) },
    ],
    [
      `window row ${WINDOW_OWNER}#1's project_key is not what the pass wrote`,
      { after_release: withRow(afterRelease, "1", { project_key: "Q" }) },
    ],
  ];
  for (const [reason, change] of failing) {
    const judged = windowRowCase(SMALL_BASE("window-row"), { ...evidence, ...change });
    expect(judged.verdict).toBe("fail");
    expect(judged.reasons.join("; ")).toContain(reason);
  }
  // New input to the owner between its staging and the last read (a new version, a block index of
  // it, a block write) makes the attempt unproven, never a failure, though it brings a window write
  // after the later pass; with the source held, that write fails (above).
  const laterWrite = {
    statement_log: logOf({
      extra: windowArmLines(["12.500", "12.550", "12.600", "12.601"], 33, "7/1", 130, {
        sql: WINDOW_SQL.prewrite,
        windows: windows.slice(0, 1),
      }),
    }),
  };
  for (const sourceLast of [
    { ...WINDOW_SOURCE, version: 6 },
    { ...WINDOW_SOURCE, block_version: 6 },
    { ...WINDOW_SOURCE, blocks: "e".repeat(32) },
    null,
  ]) {
    const judged = windowRowCase(SMALL_BASE("window-row"), {
      ...evidence,
      ...laterWrite,
      source_last: sourceLast,
    });
    expect(judged.verdict).toBe("unproven");
    expect(judged.reasons[0]).toContain(
      "the owner's source changed between its staging and the last read"
    );
    expect(judged.reasons.join("; ")).toContain("began after the later pass");
  }
  // An attempt that saw its source change is made again; the first whose source held decides the
  // case, and where none did the case is unproven, each attempt recorded.
  const changedAttempt = windowRowCase(SMALL_BASE("window-row"), {
    ...evidence,
    ...laterWrite,
    source_last: { ...WINDOW_SOURCE, version: 6 },
  });
  expect(windowRowAttempts([changedAttempt, passed])).toMatchObject({
    verdict: "pass",
    reasons: [],
    witness: { attempts: [{ verdict: "unproven" }, { verdict: "pass" }] },
  });
  const failedAttempt = windowRowCase(SMALL_BASE("window-row"), { ...evidence, ...laterWrite });
  expect(windowRowAttempts([changedAttempt, failedAttempt]).verdict).toBe("fail");
  const neverHeld = windowRowAttempts([changedAttempt, changedAttempt, changedAttempt]);
  expect(neverHeld.verdict).toBe("unproven");
  expect(neverHeld.reasons[0]).toBe(
    "each of its 3 attempts saw the owner's source change after its staging"
  );
  // The coverage pass's changes that write only the embedder's columns are the queue's own writes
  // of the rows they name; its repair of stale text writes text_snapshot and content_hash, so a
  // row version it made is no write the case can explain.
  for (const [sql, xid] of [
    [WINDOW_SQL.dropForeignVectors, 131],
    [WINDOW_SQL.readmitForeignDead, 132],
    [WINDOW_SQL.settleDeadNothingToEmbed, 133],
  ] as const) {
    expect(
      windowRowCase(SMALL_BASE("window-row"), {
        ...evidence,
        statement_log: logOf({
          extra: coverageLines("09.800", 42, "9/5", xid, sql, [`${WINDOW_OWNER}#2`]),
        }),
        after_release: withRow(afterRelease, "2", { xmin: String(xid) }),
        after_further: withRow(afterFurther, "2", { xmin: String(xid) }),
      })
    ).toMatchObject({ verdict: "pass", reasons: [] });
  }
  const repaired = windowRowCase(SMALL_BASE("window-row"), {
    ...evidence,
    statement_log: logOf({
      extra: coverageLines("09.800", 42, "9/5", 134, WINDOW_SQL.repairStaleIssues, [
        `${WINDOW_OWNER}#2`,
      ]),
    }),
    after_release: withRow(afterRelease, "2", { xmin: "134" }),
    after_further: withRow(afterFurther, "2", { xmin: "134" }),
  });
  expect(repaired.verdict).toBe("fail");
  expect(repaired.reasons.join("; ")).toContain(
    `window row ${WINDOW_OWNER}#2's version (xid 134) is neither`
  );
  // The queue's coverage write of another row explains no version of this one.
  expect(
    windowRowCase(SMALL_BASE("window-row"), {
      ...evidence,
      statement_log: logOf({
        extra: coverageLines("09.800", 42, "9/5", 131, WINDOW_SQL.dropForeignVectors, [
          `${WINDOW_OWNER}#3`,
        ]),
      }),
      after_release: withRow(afterRelease, "2", { xmin: "131" }),
      after_further: withRow(afterFurther, "2", { xmin: "131" }),
    }).verdict
  ).toBe("fail");
  // The reader walks every pass after the release: a rollback, then a commit that wrote nothing,
  // then one whose transaction id the cleared debt carries; and a commit is never credited with a
  // later pass's write.
  const cleared = { rows: afterRelease.rows, owed: false, state_xmin: "122" };
  const passBase = laterPass ?? protectedPass;
  if (passBase === null) throw new Error("the window log has no pass");
  const pass = (ended: "commit" | "rollback", xid: string | null) => ({ ...passBase, ended, xid });
  const later = (candidates: NonNullable<typeof laterPass>[]) =>
    firstAdmitted(candidates, async (one) => (admitsLaterPass(one, cleared) ? one.xid : null));
  expect(
    (await later([pass("rollback", null), pass("commit", null), pass("commit", "122")]))?.value
  ).toBe("122");
  expect((await later([pass("commit", "121"), pass("commit", "122")]))?.value).toBe("122");
  expect(await later([pass("rollback", "122"), pass("commit", "121")])).toBeNull();
  // Only a try that names this document is its transaction.
  expect(
    windowInvocations(
      [
        witnessLine("02.000", 32, "6/1", "LOG", `execute s3: ${WINDOW_SQL.try}`),
        witnessLine(
          "02.000",
          32,
          "6/1",
          "DETAIL",
          "Parameters: $1 = 'document_block', $2 = 'doc-b'"
        ),
      ].join("\n"),
      WINDOW_OWNER
    )
  ).toEqual([]);
  const passLog = [
    'time=2026-12-14T08:44:27.343Z level=INFO msg="dispatch duty: leased pass ran" lease=block-index due=2026-12-14T08:42:37.621826279Z period=2026-12-14T08:42:36Z',
    'time=2026-12-14T08:44:28.000Z level=INFO msg="dispatch duty: leased pass ran" lease=refs-forms-result due=2026-12-14T08:44:00Z period=2026-12-14T08:44:00Z',
  ].join("\n");
  expect(blockIndexPasses(passLog)).toEqual([
    expect.objectContaining({
      at_us: Date.parse("2026-12-14T08:44:27.343Z") * 1000,
      due_us: Date.parse("2026-12-14T08:42:37.621Z") * 1000 + 826,
    }),
  ]);
});

/** A statement log line under the search-exclusion case's prefix, with its query id (%Q). */
function searchLine(
  at: string,
  pid: number,
  vxid: string,
  level: string,
  text: string,
  qid = 0
): string {
  return `2026-12-14 05:01:${at} UTC [${pid}] dispatch@st_run [unknown] xid=0 vxid=${vxid} session=6b1f90b1.${pid.toString(16)} qid=${qid} ${level}:  ${text}`;
}

const SEARCH_AT = (s: string) => Date.parse(`2026-12-14T05:01:${s}Z`) * 1000;
const MEANING_SQL =
  "with meaning as (select id from embeddings order by embedding <=> $9 limit $3) select id from meaning";
const KEYWORD_SQL =
  "select s.kind, s.id from search_items s where s.id = any($13) order by ts_rank(s.search, websearch_to_tsquery('english', $1)) desc limit $3";
/** The bm25 read as pgx's simple protocol logs it, its ranked text written in. */
const bm25Sql = (text: string) =>
  `(select s.kind, s.id, s.written_at, s.ctid as item, s.name, true as body from search_items s where s.kind = 'issue' and numnode(plainto_tsquery('english', '${text}')) > 0 order by s.text <@> to_bm25query('${text}', 'search_items_issue_bm25') limit 50)`;
/** readSearchEngine's reading of the query (searchEngineReadingSQL), binding the text as $1. */
const PRELUDE_SQL =
  "select case when not q.operators then $1 when querytree(q.full)::text = 'T' then '' else coalesce((select string_agg(w.token, ' ' order by w.at) from (select distinct on (lower(d.token)) d.token, d.at from ts_debug('english', $1) with ordinality as d(alias, description, token, dictionaries, dictionary, lexemes, at) where cardinality(d.lexemes) > 0) w), '') end from (select websearch_to_tsquery('english', $1) as full) w";
/** The initiating path of a search by meaning of the present, through the fallback (no hedge). */
const MEANING_OPENING = [
  "dispatch/api.(*server).beginSearchScan search.go:1375",
  "dispatch/api.(*server).beginSearchRead search.go:1322",
  "dispatch/api.(*server).beginMeaningScan search.go:1306",
  "dispatch/api.(*server).runMeaningSearch search.go:3190",
  "dispatch/api.(*server).runMeaningSearchWithFallback search.go:2845",
  "dispatch/api.(*server).runSearch.func3 search.go:2790",
].join(" < ");
/** The fallback keyword transaction's initiating path (runKeywordSearch under the fallback). */
const FALLBACK_OPENING = [
  "dispatch/api.(*server).beginSearchScan search.go:1375",
  "dispatch/api.(*server).beginSearchRead search.go:1322",
  "dispatch/api.(*server).runKeywordSearch search.go:3128",
  "dispatch/api.(*server).runMeaningSearchWithFallback search.go:2864",
].join(" < ");

/** A request's prelude: its reading of the query, an implicit transaction binding the text as $1. */
function preludeLines(pid: number, vxid: string, at: string, text: string): string[] {
  return [
    searchLine(at, pid, vxid, "LOG", `execute <unnamed>: ${PRELUDE_SQL}`),
    searchLine(at, pid, vxid, "DETAIL", `Parameters: $1 = '${text.replaceAll("'", "''")}'`),
    searchLine(at, pid, vxid, "LOG", "duration: 0.400 ms", 444),
  ];
}

/**
 * One search transaction's lines: its begin, its opener's settings (beginMeaningScan's index
 * settings or the keyword scan's), its bm25 read, then its statement binding the text; or a
 * statement timeout at its bm25 read (cancel "bm25") or at its statement (cancel "statement").
 */
function searchTransactionLines(
  pid: number,
  vxid: string,
  times: [string, string, string],
  text: string,
  kind: "meaning" | "keyword",
  opts: { timeout?: number; bm25Timeout?: number; cancel?: "bm25" | "statement" } = {}
): string[] {
  const [begin, execute, end] = times;
  const sql = kind === "meaning" ? MEANING_SQL : KEYWORD_SQL;
  const settings =
    kind === "meaning"
      ? `set local statement_timeout = ${opts.timeout ?? 15000}; set local client_connection_check_interval = '1s'; set local hnsw.ef_search = 400; set local hnsw.iterative_scan = relaxed_order; set local plan_cache_mode = force_custom_plan; set local enable_seqscan = off; set local statement_timeout = ${opts.bm25Timeout ?? 4500}`
      : `set local statement_timeout = ${opts.timeout ?? 4500}; set local client_connection_check_interval = '1s'; set local enable_seqscan = off`;
  const cancel = (statement: string, qid: number) => [
    searchLine(end, pid, vxid, "ERROR", "canceling statement due to statement timeout", qid),
    searchLine(end, pid, vxid, "STATEMENT", statement),
  ];
  return [
    searchLine(begin, pid, vxid, "LOG", "statement: begin isolation level repeatable read"),
    searchLine(begin, pid, vxid, "LOG", `statement: ${settings}`),
    searchLine(begin, pid, vxid, "LOG", `statement: ${bm25Sql(text)}`),
    ...(opts.cancel === "bm25"
      ? cancel(bm25Sql(text), 111)
      : [
          searchLine(begin, pid, vxid, "LOG", "duration: 9.000 ms", 111),
          searchLine(execute, pid, vxid, "LOG", `execute <unnamed>: ${sql}`),
          searchLine(
            execute,
            pid,
            vxid,
            "DETAIL",
            `Parameters: $1 = '${text.replaceAll("'", "''")}', $2 = NULL`
          ),
          ...(opts.cancel === "statement"
            ? cancel(sql, kind === "meaning" ? 222 : 333)
            : [
                searchLine(
                  end,
                  pid,
                  vxid,
                  "LOG",
                  "duration: 3.000 ms",
                  kind === "meaning" ? 222 : 333
                ),
              ]),
        ]),
    searchLine(end, pid, vxid, "LOG", "statement: rollback"),
    searchLine(end, pid, vxid, "LOG", "duration: 0.050 ms"),
  ];
}

const SEARCH_TEXTS = [
  "common",
  "medium",
  "rare",
  "common medium",
  "medium rare",
  '"common medium"',
];

/** A search-exclusion record of a case that passes, and the catalog it is judged against. */
function searchCaseFixture(
  change: {
    lines?: (lines: string[]) => string[];
    evidence?: Record<string, string | null>;
    requests?: (requests: SearchExclusionRecord["requests"]) => SearchExclusionRecord["requests"];
  } = {}
): { record: SearchExclusionRecord; catalog: MeaningCatalog } {
  const lines = [
    ...preludeLines(51, "30/1", "00.260", "medium"),
    ...searchTransactionLines(41, "20/1", ["00.300", "00.340", "15.320"], "medium", "meaning", {
      cancel: "statement",
    }),
    ...searchTransactionLines(42, "21/1", ["15.340", "15.360", "15.380"], "medium", "keyword", {
      timeout: 1000,
    }),
    ...preludeLines(53, "32/1", "05.060", "common"),
    ...searchTransactionLines(43, "22/1", ["05.100", "05.150", "16.100"], "common", "meaning"),
    ...preludeLines(54, "33/1", "07.060", "common medium"),
    ...searchTransactionLines(
      44,
      "23/1",
      ["09.200", "09.220", "09.230"],
      "common medium",
      "keyword"
    ),
    ...preludeLines(55, "34/1", "19.960", "rare"),
    ...searchTransactionLines(45, "24/1", ["20.000", "20.020", "20.030"], "rare", "keyword"),
    // The before-meaning search: its bm25 read cancelled at the keyword half's bound before any
    // meaning statement, then its fallback's bm25 read cancelled at the fallback's bound.
    ...preludeLines(58, "37/1", "26.060", "common"),
    ...searchTransactionLines(48, "27/1", ["26.100", "26.100", "30.600"], "common", "meaning", {
      cancel: "bm25",
    }),
    ...searchTransactionLines(49, "28/1", ["30.610", "30.610", "31.610"], "common", "keyword", {
      timeout: 1000,
      cancel: "bm25",
    }),
  ];
  const evidence = {
    "41@20/1": MEANING_OPENING,
    "43@22/1": MEANING_OPENING,
    "48@27/1": MEANING_OPENING,
    ...change.evidence,
  };
  const evidenceMap = new Map(
    Object.entries(evidence).flatMap(([key, path]) => {
      const [pid, vxid] = key.split("@");
      return path === null
        ? []
        : [[`${pid}@${0x6b1f90b1 * 1_000_000}#${vxid}`, path] as [string, string]];
    })
  );
  const request = (
    id: SearchExclusionRecord["requests"][number]["id"],
    text: string,
    from: string,
    to: string,
    degraded: string | null = null,
    status = 200
  ) => ({
    id,
    text,
    invocation: {
      what: `GET /api/v1/search?q=${text}`,
      started_us: SEARCH_AT(from),
      ended_us: SEARCH_AT(to),
      status,
      detail: "",
    },
    degraded,
  });
  const requests = [
    request("fallback", "medium", "00.250", "15.400", "meaning_timeout"),
    request("slot-1", "medium rare", "00.250", "15.500"),
    request("slot-2", '"common medium"', "00.250", "15.500"),
    request("meaning", "common", "05.050", "16.200"),
    request("shared-caller", "common medium", "07.050", "09.300", "embedder_unavailable"),
    request("keyword-only", "rare", "19.950", "20.100"),
    request("before-meaning", "common", "26.050", "31.650", null, 503),
  ];
  const entry = (
    queryId: string,
    statement: "bm25-read" | "meaning" | "fallback",
    shared: boolean
  ) => ({
    function: "runMeaningSearch",
    opened_by: "beginMeaningScan",
    query_id: queryId,
    text_sha256: createHash("sha256").update(statement).digest("hex"),
    text: statement,
    statement,
    keyword_only_shared: shared,
    outside_exclusion_shared: shared,
    sharing_evidence: shared ? "runKeywordsOnly sends it" : "no other path sends it",
  });
  const hold = (table: string, from: string, to: string) => ({
    table,
    holder: { pid: 40, session_start_s: 0x6b1f90b1 },
    requested_us: SEARCH_AT(from) - 100_000,
    started_us: SEARCH_AT(from),
    ended_us: SEARCH_AT(to),
    error: null as string | null,
  });
  return {
    record: {
      holds: {
        meaning: hold("embeddings", "00.100", "16.000"),
        keyword: hold("search_items", "26.000", "31.700"),
      },
      requests: change.requests?.(requests) ?? requests,
      transactions: searchTransactions(
        (change.lines?.(lines) ?? lines).join("\n"),
        SEARCH_TEXTS,
        evidenceMap
      ),
      sessions: [],
      span: { started_us: SEARCH_AT("00.000"), ended_us: SEARCH_AT("40.000") },
    },
    catalog: {
      commit: "c".repeat(40),
      binary_sha256: "b".repeat(64),
      generator: `g ${"f".repeat(40)}`,
      database: { name: "st_run", system_identifier: "1", oid: "2" },
      entries: [
        entry("111", "bm25-read", true),
        entry("222", "meaning", false),
        entry("333", "fallback", true),
      ],
    },
  };
}

test("F7: the search-exclusion case passes only with each search's own transaction of its positively told kind, each hold past its bound, evidence naming the search by meaning, and no tie of the keyword controls", () => {
  const judge = (fixture: ReturnType<typeof searchCaseFixture>, reason: string | null = null) =>
    searchExclusionCase(fixture.record, catalogIndex(fixture.catalog), reason);
  const whole = searchCaseFixture();
  const passed = judge(whole);
  expect(passed).toMatchObject({ verdict: "pass", reasons: [] });
  expect(passed.witness).toMatchObject({
    meaning_statement_bound_ms: 15000,
    keyword_half_bound_ms: 4500,
    fallback_ties: { fallback: null, "before-meaning": null },
    transactions: {
      meaning: `43@${0x6b1f90b1}#22/1`,
      fallback_meaning: `41@${0x6b1f90b1}#20/1`,
      fallback_keyword: `42@${0x6b1f90b1}#21/1`,
      keyword_only: `45@${0x6b1f90b1}#24/1`,
      shared_caller: `44@${0x6b1f90b1}#23/1`,
      before_meaning: `48@${0x6b1f90b1}#27/1`,
      before_meaning_keyword: `49@${0x6b1f90b1}#28/1`,
    },
  });
  const kinds = Object.fromEntries(whole.record.transactions.map((tx) => [tx.pid, tx.kind]));
  // Each request's prelude binds its text as $1 and is a prelude, never a keyword transaction.
  expect(kinds).toMatchObject({
    51: "prelude",
    55: "prelude",
    58: "prelude",
    41: "meaning",
    45: "keyword",
    48: "meaning",
    49: "keyword",
  });
  // Each line's query id is kept; the keyword-only search's are the shared bm25 read's and keyword statement's.
  expect(whole.record.transactions.find((tx) => tx.pid === 45)?.query_ids).toEqual(["111", "333"]);
  const pid = (n: number) => (line: string) => line.includes(`[${n}]`);
  const holdChange = (which: "meaning" | "keyword") => {
    const f = searchCaseFixture();
    f.record.holds[which].ended_us = null;
    f.record.holds[which].error = "the release failed: gone";
    return f;
  };
  const fails: [string, ReturnType<typeof searchCaseFixture>][] = [
    ["the embeddings hold was not taken and let go whole", holdChange("meaning")],
    ["the search_items hold was not taken and let go whole", holdChange("keyword")],
    [
      "not past the meaning statement's 20000 ms bound",
      searchCaseFixture({
        lines: (l) =>
          l.map((line) =>
            pid(41)(line)
              ? line.replace("statement_timeout = 15000", "statement_timeout = 20000")
              : line
          ),
      }),
    ],
    [
      "the fallback search's meaning statement was not ended by its statement timeout",
      searchCaseFixture({
        lines: (l) => l.filter((line) => !(pid(41)(line) && / (ERROR|STATEMENT):/.test(line))),
      }),
    ],
    [
      "does not name its initiating search through the fallback path",
      searchCaseFixture({ evidence: { "41@20/1": null } }),
    ],
    [
      "does not name its initiating search through the fallback path",
      searchCaseFixture({
        evidence: {
          "41@20/1": MEANING_OPENING.replace(
            " < dispatch/api.(*server).runMeaningSearchWithFallback search.go:2845",
            ""
          ),
        },
      }),
    ],
    [
      "the fallback search has 0 keyword transactions",
      searchCaseFixture({ lines: (l) => l.filter((line) => !pid(42)(line)) }),
    ],
    [
      "under 2.5 s",
      searchCaseFixture({
        lines: (l) =>
          l.map((line) => (pid(43)(line) ? line.replace("05:01:16.100", "05:01:05.900") : line)),
      }),
    ],
    [
      "ended by its timeout, so it never answered by meaning",
      searchCaseFixture({
        lines: (l) =>
          l.flatMap((line) =>
            pid(43)(line) && line.includes("duration: 3.000 ms")
              ? [
                  searchLine(
                    "16.100",
                    43,
                    "22/1",
                    "ERROR",
                    "canceling statement due to statement timeout"
                  ),
                  searchLine("16.100", 43, "22/1", "STATEMENT", MEANING_SQL),
                ]
              : [line]
          ),
      }),
    ],
    [
      "does not name runMeaningSearch as its initiating search",
      searchCaseFixture({ evidence: { "43@22/1": null } }),
    ],
    [
      "the search by meaning answered 503, not 2xx",
      searchCaseFixture({
        requests: (r) =>
          r.map((one) =>
            one.id === "meaning" ? { ...one, invocation: { ...one.invocation, status: 503 } } : one
          ),
      }),
    ],
    [
      "the shared-caller search ran a meaning transaction",
      searchCaseFixture({
        lines: (l) => [
          ...l,
          ...searchTransactionLines(
            46,
            "25/1",
            ["07.100", "07.120", "09.000"],
            "common medium",
            "meaning"
          ),
        ],
      }),
    ],
    [
      "was not answered by keywords after every meaning slot stayed held",
      searchCaseFixture({
        requests: (r) =>
          r.map((one) => (one.id === "shared-caller" ? { ...one, degraded: null } : one)),
      }),
    ],
    [
      "the shared-caller search's opening path ties it",
      searchCaseFixture({ evidence: { "44@23/1": FALLBACK_OPENING } }),
    ],
    // Fault 4: the prelude alone is no keyword transaction, and a transaction that is merely not
    // a meaning one (no bm25 read, no initiating path) is none either.
    [
      "the keyword-only search has 0 keyword transactions",
      searchCaseFixture({ lines: (l) => l.filter((line) => !pid(45)(line)) }),
    ],
    [
      "the keyword-only search has 0 keyword transactions",
      searchCaseFixture({
        lines: (l) =>
          l.map((line) =>
            pid(45)(line) && line.includes("to_bm25query")
              ? line.replace(bm25Sql("rare"), "select 1")
              : line
          ),
      }),
    ],
    // Fault 5: the before-meaning search's cancellation must come at its bm25 read, inside the
    // search_items hold, past the keyword half's bound, with evidence naming its search.
    [
      "the before-meaning search ran a meaning statement",
      searchCaseFixture({
        lines: (l) => [
          ...l.filter((line) => !pid(48)(line)),
          ...searchTransactionLines(
            48,
            "27/1",
            ["26.100", "26.150", "30.600"],
            "common",
            "meaning",
            {
              cancel: "statement",
            }
          ),
        ],
      }),
    ],
    [
      "the before-meaning search's bm25 read was not ended by its statement timeout",
      searchCaseFixture({
        lines: (l) => l.filter((line) => !(pid(48)(line) && / (ERROR|STATEMENT):/.test(line))),
      }),
    ],
    // A timeout that ended another statement before the bm25 read (the fill-progress read) is no
    // cancellation of the bm25 read.
    [
      "the before-meaning search's bm25 read was not ended by its statement timeout",
      searchCaseFixture({
        lines: (l) =>
          l.map((line) =>
            pid(48)(line) && line.includes(" STATEMENT:")
              ? line.replace(bm25Sql("common"), "select done from embeddings_project_key_backfill")
              : line
          ),
      }),
    ],
    [
      "not past the keyword half's 6000 ms bound",
      searchCaseFixture({
        lines: (l) =>
          l.map((line) =>
            pid(48)(line)
              ? line.replace("statement_timeout = 4500", "statement_timeout = 6000")
              : line
          ),
      }),
    ],
    [
      "the before-meaning search's evidence line does not name its initiating search",
      searchCaseFixture({ evidence: { "48@27/1": null } }),
    ],
    [
      "the before-meaning search's fallback transaction was open 3100 ms, past the evidence threshold, and nothing ties it",
      searchCaseFixture({
        lines: (l) =>
          l.map((line) => (pid(49)(line) ? line.replace("05:01:31.610", "05:01:33.710") : line)),
      }),
    ],
  ];
  for (const [reason, fixture] of fails) {
    const judged = judge(fixture);
    expect(judged.verdict).toBe("fail");
    expect(judged.reasons.join("; ")).toContain(reason);
  }
  // The same long fallback, its evidence line naming runKeywordSearch under the fallback, is tied
  // by the analysis's own rule.
  const tiedFallback = judge(
    searchCaseFixture({
      lines: (l) =>
        l.map((line) => (pid(49)(line) ? line.replace("05:01:31.610", "05:01:33.710") : line)),
      evidence: { "49@28/1": FALLBACK_OPENING },
    })
  );
  expect(tiedFallback).toMatchObject({
    verdict: "pass",
    witness: { fallback_ties: { "before-meaning": "evidence opening path" } },
  });
  // A catalog that marks the keyword statement as sent by no other path ties both keyword controls.
  const tying = searchCaseFixture();
  tying.catalog.entries = tying.catalog.entries.map((one) =>
    one.query_id === "333" ? { ...one, outside_exclusion_shared: false } : one
  );
  expect(judge(tying).reasons).toEqual(
    expect.arrayContaining([
      "query_id 333 ties the keyword-only search to a search by meaning",
      "query_id 333 ties the shared-caller search to a search by meaning",
    ])
  );
  // Without the shared ids in the catalog, or without a usable catalog, the controls prove nothing.
  const absent = searchCaseFixture();
  absent.catalog.entries = absent.catalog.entries.filter((one) => one.query_id === "222");
  expect(judge(absent)).toMatchObject({ verdict: "unproven" });
  expect(judge(absent).reasons).toContain(
    "none of the keyword-only search's query_ids is in the catalog, so no shared one was tried"
  );
  expect(judge(searchCaseFixture(), "meaning catalog not supplied")).toMatchObject({
    verdict: "unproven",
  });
  // Two keyword transactions of the same text in its span: neither is its witness.
  expect(
    judge(
      searchCaseFixture({
        lines: (l) => [
          ...l,
          ...searchTransactionLines(47, "26/1", ["20.040", "20.050", "20.060"], "rare", "keyword"),
        ],
      })
    )
  ).toMatchObject({ verdict: "unproven" });
  expect(searchExclusionCase(null, catalogIndex(whole.catalog), null)).toMatchObject({
    verdict: "fail",
    reasons: ["the run holds no search-exclusion.json"],
  });
});

/**
 * FIRST_BOOT_SHELL with the drive's own records of its machine and settings (resources.json,
 * postgres-settings.json) and inputs given by the test, and its comparisons (match-*) run by the
 * real script.
 */
const MATCH_SHELL = FIRST_BOOT_SHELL.replace(" st_postgres_setup_record", "")
  .replace(" st_resources", "")
  .replace(
    "st_guard_dsns() {",
    'st_resources() { cp "$ST_TEST_RESOURCES" "$1"; }\nst_postgres_setup_record() { cp "$ST_TEST_SETTINGS" "$st_out/postgres-settings.json"; }\nst_guard_dsns() {'
  )
  .replace(
    "inputs) printf '{}\\n' ;;",
    'inputs) printf \'%s\\n\' "$ST_TEST_INPUTS" ;;\n    match-*) shift; "$ST_TEST_BUN" "$ST_TEST_TS" "$@" ;;'
  );

test("F8: a drive is held before its setup to the compared run or the expected environment it names, and refuses either on any difference", () => {
  const root = join(work, `match-forms-${runs++}`);
  const fixture = join(root, "fixture");
  mkdirSync(fixture, { recursive: true });
  writeFileSync(join(fixture, "fixture.json"), "{}\n");
  writeFileSync(join(fixture, "query-vectors.json"), "[]\n");
  const resources = { ...RESOURCES, cpu_model: CPU_MODEL };
  const settings = { server_version: "18.6", shared_buffers: "384MB", track_io_timing: "on" };
  const inputs = {
    fixture_fingerprint: "1".repeat(64),
    query_vectors_sha256: "2".repeat(64),
    loadgen_sha256: "3".repeat(64),
    recipe_sha256: "4".repeat(64),
  };
  const write = (name: string, value: unknown) => {
    const path = join(root, `${runs++}-${name}`);
    writeFileSync(path, JSON.stringify(value));
    return path;
  };
  const env = {
    TMPDIR: root,
    ST_TEST_FILLS_FAIL: "",
    ST_TEST_BUN: process.execPath,
    ST_TEST_TS: SCRIPT,
    ST_TEST_INPUTS: JSON.stringify(inputs),
    ST_TEST_RESOURCES: write("resources.json", resources),
    ST_TEST_SETTINGS: write("settings.json", settings),
  };
  const drive = (...match: string[]) => {
    const record = write("record", "");
    const out = join(root, `out-${runs++}`);
    writeFileSync(record, "");
    rmSync(join(root, "filled"), { force: true });
    const ran = recipeShell(
      ["st_drive", "st_value"],
      MATCH_SHELL,
      [
        record,
        root,
        "st_drive",
        "--admin-dsn-env",
        "ST_ADMIN",
        "--app-dsn-env",
        "ST_APP",
        "--fixture-dir",
        fixture,
        "--database",
        "st_run",
        "--server-commit",
        "0".repeat(40),
        "--loadgen-binary",
        process.execPath,
        "--lock-waits",
        "none",
        ...match,
        "--out",
        out,
      ],
      env
    );
    return {
      out,
      exit: ran.exitCode,
      stderr: ran.stderr.toString(),
      steps: readFileSync(record, "utf8")
        .split("\n")
        .filter((step) => step !== ""),
    };
  };
  const runDir = (theirs: { resources?: unknown; settings?: unknown; inputs?: unknown } = {}) => {
    const dir = join(root, `compared-${runs++}`);
    mkdirSync(dir);
    writeFileSync(join(dir, "inputs.json"), JSON.stringify(theirs.inputs ?? inputs));
    writeFileSync(join(dir, "resources.json"), JSON.stringify(theirs.resources ?? resources));
    writeFileSync(join(dir, "postgres-settings.json"), JSON.stringify(theirs.settings ?? settings));
    return dir;
  };
  // The run form: a compared run on the same machine and settings, with the same inputs.
  expect(drive("--match-run", runDir())).toMatchObject({
    exit: 0,
    stderr: "",
    steps: ["fills", "preflight", "stop"],
  });
  const otherModel = "Intel(R) Xeon(R) Platinum 8581C CPU @ 2.10GHz";
  expect(
    drive("--match-run", runDir({ resources: { ...resources, cpu_model: otherModel } }))
  ).toMatchObject({
    exit: 2,
    stderr: `short-transactions.sh: resources.json differs from --match-run's: cpu_model: "${CPU_MODEL}" here, "${otherModel}" in the compared run\n`,
    steps: [],
  });
  // The manifest form: the expected environment, with no compared run.
  const fixturePin = {
    object: "out/linux/linux-2878/transaction-recipe/fixture/sealed-fixture.tar.zst",
    generation: "1797",
    sha256: "5".repeat(64),
    tar_sha256: "6".repeat(64),
    fingerprint: inputs.fixture_fingerprint,
    query_vectors_sha256: inputs.query_vectors_sha256,
    loadgen_sha256: inputs.loadgen_sha256,
  };
  const manifest = (change: Record<string, unknown> = {}) =>
    write("manifest.json", {
      kind: "expected-environment",
      resources,
      postgres_settings: settings,
      fixture: fixturePin,
      recipe_sha256: inputs.recipe_sha256,
      sources: { resources: "test" },
      ...change,
    });
  const held = drive("--match-manifest", manifest());
  expect(held).toMatchObject({
    exit: 0,
    stderr: "",
    steps: ["fills", "preflight", "stop"],
  });
  // The run keeps the manifest it was held to, for its summary's own check (manifestCheck).
  expect(JSON.parse(readFileSync(join(held.out, "match-manifest.json"), "utf8"))).toMatchObject({
    kind: "expected-environment",
    recipe_sha256: inputs.recipe_sha256,
  });
  const refused = drive("--match-manifest", manifest({ recipe_sha256: "7".repeat(64) }));
  expect(existsSync(join(refused.out, "match-manifest.json"))).toBe(false);
  expect({ exit: refused.exit, stderr: refused.stderr, steps: refused.steps }).toEqual({
    exit: 2,
    stderr: `short-transactions.sh: the run differs from --match-manifest's expected environment: inputs.json recipe_sha256: "${"4".repeat(64)}" here, "${"7".repeat(64)}" expected\n`,
    steps: [],
  });
  const mismatched = drive(
    "--match-manifest",
    manifest({
      postgres_settings: { ...settings, server_version: "17.4" },
      resources: { ...resources, cgroup: { ...RESOURCES.cgroup, memory_max: "1" } },
    })
  );
  expect(mismatched).toMatchObject({ exit: 2, steps: [] });
  expect(mismatched.stderr).toContain(
    'postgres-settings.json server_version: "18.6" here, "17.4" expected'
  );
  expect(mismatched.stderr).toContain("resources.json cgroup.memory_max:");
  expect(drive("--match-manifest", manifest({ kind: "run" }))).toMatchObject({
    exit: 2,
    steps: [],
  });
  expect(drive("--match-run", runDir(), "--match-manifest", manifest()).stderr).toBe(
    "short-transactions.sh: --match-run and --match-manifest each name what the run must match: give one\n"
  );
});

test("F8: expected-environment writes a valid run's machine and settings, the fixture's pin and digests, and the checkout's recipe digest", () => {
  const dir = join(work, `expected-${runs++}`);
  mkdirSync(dir);
  const file = (name: string, value: unknown) => {
    writeFileSync(join(dir, name), JSON.stringify(value));
    return join(dir, name);
  };
  const fixturePin = {
    object: "out/linux/x/sealed-fixture.tar.zst",
    generation: "17",
    sha256: "5".repeat(64),
    tar_sha256: "6".repeat(64),
    fingerprint: "1".repeat(64),
    query_vectors_sha256: "2".repeat(64),
    loadgen_sha256: "3".repeat(64),
  };
  const repo = join(import.meta.dir, "..", "..", "..");
  const build = (fixture: unknown) =>
    Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "expected-environment",
      "--resources",
      file("resources.json", RESOURCES),
      "--postgres-settings",
      file("settings.json", { server_version: "18.6" }),
      "--fixture",
      file("fixture.json", fixture),
      "--recipe-root",
      repo,
      "--source",
      "linux2878-base-v31-z24jq-qcpns",
      "--out",
      join(dir, "manifest.json"),
    ]);
  expect(build(fixturePin).exitCode).toBe(0);
  const digest = (name: string) =>
    createHash("sha256")
      .update(readFileSync(join(import.meta.dir, name)))
      .digest("hex");
  const recipe = createHash("sha256")
    .update(
      ["short-transactions.sh", "short-transactions.ts", "lib-baseline.sh"]
        .map((name) => `${digest(name)}\n`)
        .join("")
    )
    .digest("hex");
  expect(JSON.parse(readFileSync(join(dir, "manifest.json"), "utf8"))).toMatchObject({
    kind: "expected-environment",
    resources: RESOURCES,
    postgres_settings: { server_version: "18.6" },
    fixture: fixturePin,
    recipe_sha256: recipe,
    sources: { resources: "linux2878-base-v31-z24jq-qcpns" },
  });
  // A fixture pin without its sealed tar digest makes no manifest.
  const incomplete = build({ ...fixturePin, tar_sha256: undefined });
  expect(incomplete.exitCode).toBe(2);
  expect(incomplete.stderr.toString()).toContain("fixture.tar_sha256 is no sha256");
});

test("F9: the diagnostic's cases after the window are judged by no window analysis; their long server transactions are listed apart, counted for nothing, and one open across the window's close stays the window's", () => {
  // writeRun's window ends at the later of its load's and its phase's end, then its 1 s tail.
  const windowEnd = LOCK_END + S;
  const commitStack =
    "dispatch/embedqueue.commitEmbeddings commit.go:212 < dispatch/embedqueue.scanPending";
  const at = (us: number) => new Date(us / 1000).toISOString();
  const long = (pid: number, opened: number | null, ended: boolean): R3Record => ({
    ...r3Of({ pid, vxid: `13/${pid}`, from: LOAD_END, to: LOAD_END, query: "" }, 7300),
    Path: commitStack,
    Ended: ended,
    ...(opened === null ? {} : { Opened: at(opened) }),
  });
  // The straddler opened before the window's end: the window's own reading holds it and fails on
  // it. The same path opened after the end is in the post-window reading alone.
  const straddler = long(902, windowEnd - 3 * S, true);
  const dir = writeRun({ transactions: headTries(), r3: { Transactions: [straddler] } });
  const run = JSON.parse(readFileSync(join(dir, "run.json"), "utf8"));
  writeFileSync(
    join(dir, "run.json"),
    JSON.stringify({
      ...run,
      post_window_start_us: windowEnd + 5 * S,
      post_window_end_us: windowEnd + 600 * S,
    })
  );
  const spans = {
    "small-cases.json": [windowEnd + 10 * S, windowEnd + 60 * S],
    "window-row.json": [windowEnd + 300 * S, windowEnd + 400 * S],
    "search-exclusion.json": [windowEnd + 400 * S, windowEnd + 500 * S],
  };
  // Each case file as its command writes it, with the span its statement log ran.
  const search = searchCaseFixture().record;
  for (const [name, [started = 0, ended = 0]] of Object.entries(spans))
    writeFileSync(
      join(dir, name),
      JSON.stringify({
        ...(name === "search-exclusion.json" ? search : { cases: [], sessions: [] }),
        span: { started_us: started, ended_us: ended },
      })
    );
  writeFileSync(
    join(dir, "r3-post-window.json"),
    JSON.stringify({
      From: at(windowEnd - S),
      To: at(windowEnd + 601 * S),
      Pass: false,
      Records: [],
      // 703 opened at the window's close itself, which the window's reading holds (R3 keeps a
      // transaction opened at or before its --to), so it is not listed after the window.
      Transactions: [
        straddler,
        long(703, windowEnd, true),
        long(700, windowEnd + 20 * S, true),
        long(701, windowEnd + 200 * S, false),
        long(702, null, true),
      ],
      Coverage: [],
      Gaps: [],
    })
  );
  writeFileSync(join(dir, "r3-post-window.status"), "1\n");
  const analysis = analyze(dir, "head");
  expect(analysis.failures).toContainEqual(
    expect.stringContaining(`R3 confirmed 902@${BACKEND_START}#13/902 long (7300 ms)`)
  );
  for (const pid of [700, 701, 702, 703]) {
    expect(analysis.failures.join("\n")).not.toContain(`#13/${pid}`);
    expect(analysis.census.transactions.filter((tx) => tx.pid === pid)).toEqual([]);
  }
  const summarized = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "diagnostic-summary",
    "--run",
    dir,
    "--out",
    join(dir, "diagnostic-summary.json"),
  ]);
  expect(summarized.stderr.toString()).toBe("");
  expect(summarized.exitCode).toBe(1);
  const summary = JSON.parse(readFileSync(join(dir, "diagnostic-summary.json"), "utf8"));
  expect(summary.post_window).toMatchObject({
    window_end_us: windowEnd,
    end_us: windowEnd + 600 * S,
    reading: { status: "1", problems: [] },
    transactions: [
      {
        tx: `700@${BACKEND_START}#13/700`,
        path: commitStack,
        length_ms: 7300,
        case_span: "small-cases.json",
        logging: "under statement logging",
      },
      {
        tx: `701@${BACKEND_START}#13/701`,
        length_ms: null,
        at_least_ms: 7300,
        case_span: null,
        logging: "between the cases' statement logs",
      },
      { tx: `702@${BACKEND_START}#13/702`, opened: null, logging: "its start unknown" },
    ],
  });
  // Listed, never counted: no reason of the verdict names the cases' span, and the window's own
  // failure of the straddler is the only one of these the analysis counts.
  expect(summary.reasons.join("\n")).not.toContain("#13/70");
  expect(summary.analysis_failures.join("\n")).not.toContain("#13/70");
  expect(summary.analysis_failures).toContainEqual(expect.stringContaining("#13/902"));
  // The comment-list read's speed counts for nothing either: missing, it is named; flagged, the
  // verdict's reasons stay as they were.
  expect(summary.comment_list_speed.problems).toEqual([
    "the run holds no comment-list-speed.json: the comment-list read was not timed against main",
  ]);
  // Each read took its form's path: the basis, and after a write the update of the kept list too.
  const slower = (ms: number, update = false): CommentListRead[] =>
    [ms, ms, ms].map((one) => ({
      status: 200,
      ms: one,
      bytes: 1,
      statements: (update ? { "10": 1, "12": 1 } : { "10": 1 }) as Record<string, number>,
    }));
  const timed = commentListRecord(
    { which: "large", key: "LWP-1", comments: 4000 },
    {
      forms: {
        "after-write": { head: slower(30, true), main: slower(20, true) },
        revalidate: {
          head: slower(1).map((read) => ({ ...read, status: 304 })),
          main: slower(1).map((read) => ({ ...read, status: 304 })),
        },
        kept: { head: slower(4), main: slower(4) },
      },
      queries: commentListQueries(),
      writes: 3,
      stopped: null,
    },
    { "after-write": 3, revalidate: 3, kept: 3 }
  );
  writeFileSync(
    join(dir, "comment-list-speed.json"),
    JSON.stringify({ lists: [timed], problems: [] })
  );
  Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "diagnostic-summary",
    "--run",
    dir,
    "--out",
    join(dir, "diagnostic-summary.json"),
  ]);
  const flagged = JSON.parse(readFileSync(join(dir, "diagnostic-summary.json"), "utf8"));
  expect(flagged.comment_list_speed.flags).toEqual([
    "the large list's after-write read (LWP-1, 4000 comments): the head's median 30 ms is 1.5 times main's 20 ms, over 1.2",
  ]);
  expect(flagged.reasons).toEqual(summary.reasons);
  rmSync(join(dir, "comment-list-speed.json"));
  // A reading that was not run is named, not passed over.
  rmSync(join(dir, "r3-post-window.status"));
  Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "diagnostic-summary",
    "--run",
    dir,
    "--out",
    join(dir, "diagnostic-summary.json"),
  ]);
  expect(
    JSON.parse(readFileSync(join(dir, "diagnostic-summary.json"), "utf8")).post_window.reading
      .problems
  ).toEqual([expect.stringContaining("after the window, R3's reading program was not run")]);
}, 20_000);

test("F10: after the window, the load cases run under the post-window load, with the embedding commit's pair read around them while it runs, and the load stops whole before window-row and search-exclusion run", () => {
  const root = join(work, `post-window-${runs++}`);
  mkdirSync(root, { recursive: true });
  const record = join(root, "record");
  writeFileSync(record, "");
  // Stand-ins for bun: the load marks itself alive until its until file exists, then writes its
  // summary once its last answer is in; each case records whether the load was alive and whether
  // the load's summary existed when it ran.
  const body = String.raw`
st_ts=ts st_out=$ST_ROOT/out st_work=$ST_ROOT/work baseline_token=t baseline_url=u duration_s=1
admin_conninfo=a stats_conninfo=s database=d min_ms_per_block=0.687 min_blocks=1000 fixture_json=f
baseline_log=l st_load_pid="" post_window_start_us="" post_window_end_us=""
mkdir -p "$st_out/logs" "$st_work"
st_log() { :; }
st_die() { printf 'died: %s\n' "$*" >>"$ST_RECORD"; exit 1; }
st_now_us() { date +%s%6N; }
timeout() { shift 3; "$@"; }
st_statements() {
  printf 'statements %s %s\n' "$(basename "$3")" "$([[ -e "$st_work/load.alive" ]] && echo load || echo no-load)" >>"$ST_RECORD"
}
bun() {
  local sub=$2 all="$*" until="" ready="" out="" summary=""
  shift 2
  while (($#)); do
    case "$1" in
      --until) until=$2 ;;
      --ready) ready=$2 ;;
      --out) out=$2 ;;
      --load-summary) summary=$2 ;;
    esac
    shift
  done
  case "$sub" in
    post-window-bounds) printf '{}\n' ;;
    get) [[ " $all " == *" verdict "* ]] && printf 'pass\n' || printf '5\n5\n5\n5\n5\n' ;;
    post-window-storage)
      printf 'post-window-storage %s\n' "$([[ -e "$st_work/load.alive" ]] && echo load || echo no-load)" >>"$ST_RECORD"
      ;;
    load)
      : >"$st_work/load.alive"
      date +%s%6N >"$ready"
      until [[ -e "$until" ]]; do sleep 0.05; done
      sleep 0.3
      rm -f "$st_work/load.alive"
      printf '{"phase":"post-window"}\n' >"$out/summary.json"
      ;;
    *)
      printf '%s %s %s\n' "$sub" "$([[ -e "$st_work/load.alive" ]] && echo load || echo no-load)" \
        "$([[ -n "$summary" && -e "$summary" ]] && echo stopped || echo -)" >>"$ST_RECORD"
      ;;
  esac
}
st_post_window_cases
printf 'span %s %s\n' "$([[ -n "$post_window_start_us" ]] && echo start)" "$([[ -n "$post_window_end_us" ]] && echo end)" >>"$ST_RECORD"
`;
  const ran = recipeShell(["st_post_window_cases", "st_meaning_cases"], body, [], {
    ST_ROOT: root,
    ST_RECORD: record,
  });
  expect(ran.stderr.toString()).toBe("");
  expect(ran.exitCode).toBe(0);
  expect(readFileSync(record, "utf8").split("\n").filter(Boolean)).toEqual([
    "statements statements-post-window-start.json load",
    "small-cases load -",
    "meaning-cases load -",
    "statements statements-post-window-end.json load",
    "post-window-storage load",
    "window-row no-load stopped",
    "search-exclusion no-load -",
    "span start end",
  ]);
});

/** The part of the post-window load's summary.json its stop check reads. */
interface PostWindowLoadSummary {
  load_end_us: number;
  last_scheduled_us: number;
  scheduled: Record<string, number>;
  kinds: Record<
    string,
    { sent: number; transport_errors: number; statuses: Record<string, number> }
  >;
}

/**
 * runPostWindowLoad runs the real post-window load against url, sending edits, uploads and searches,
 * until stop settles; then it makes the load's until file and answers the summary.json the load
 * wrote once it had exited.
 */
async function runPostWindowLoad(url: string, stop: Promise<void>): Promise<PostWindowLoadSummary> {
  const dir = join(work, `post-window-load-${runs++}`);
  mkdirSync(join(dir, "out"), { recursive: true });
  const file = (name: string, value: unknown) => {
    writeFileSync(join(dir, name), JSON.stringify(value));
    return join(dir, name);
  };
  const rates = { coverage: 0, inbox: 0, "inbox-read": 0, "inbox-dismiss": 0 };
  const load = Bun.spawn(
    [
      process.execPath,
      SCRIPT,
      "load",
      "--url",
      url,
      "--token-env",
      "ST_LOAD_TOKEN",
      "--inputs",
      file("inputs.json", {
        ...inputs,
        concurrency: 8,
        rates: { ...rates, edit: 8, upload: 4, search: 8 },
      }),
      "--fixture",
      file("fixture.json", {
        fingerprint: inputs.fixture_fingerprint,
        docs: [
          { artifact_id: "doc-1", key: "LWP-1", revision: 1, band: "ordinary", bytes: 40 },
          { artifact_id: "doc-2", key: "LWP-2", revision: 1, band: "ordinary", bytes: 40 },
        ],
        search_queries: ["alpha"],
        person: "person",
        project: "LWP",
        projects: ["LWP"],
      }),
      "--phase",
      "post-window",
      "--revisions",
      file("measured-summary.json", { revisions: { "doc-1": 1, "doc-2": 1 } }),
      "--until",
      join(dir, "done"),
      "--out",
      join(dir, "out"),
    ],
    { env: { ...process.env, ST_LOAD_TOKEN: "token" }, stdout: "ignore", stderr: "pipe" }
  );
  await stop;
  writeFileSync(join(dir, "done"), "");
  const exit = await load.exited;
  if (exit !== 0)
    throw new Error(`the load exited ${exit}: ${await new Response(load.stderr).text()}`);
  return JSON.parse(readFileSync(join(dir, "out", "summary.json"), "utf8"));
}

/**
 * loadServer is a stand-in Dispatch for the post-window load: it answers each request (a document
 * read with textStatus) or, with hold, keeps every request open. seen settles once at least two of
 * each of the load's document reads, searches and writes have reached it; with hold, one read, one
 * write and two searches, since the first held request of each document keeps the rest of that
 * document's requests queued behind it.
 */
function loadServer(textStatus: number, hold = false) {
  const counts = { text: 0, search: 0, write: 0 };
  const least = hold ? 1 : 2;
  const { promise: seen, resolve } = Promise.withResolvers<void>();
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      const path = new URL(request.url).pathname;
      const kind = path.endsWith("/text") ? "text" : path === "/api/v1/search" ? "search" : "write";
      counts[kind]++;
      if (counts.text >= least && counts.write >= least && counts.search >= 2) resolve();
      if (hold) return new Promise<Response>(() => undefined);
      if (kind === "text")
        return Response.json(
          { markdown: "# Doc\n\nRevision token r1.\n", token: "document" },
          { status: textStatus }
        );
      return Response.json(kind === "search" ? { results: [] } : {});
    },
  });
  return { server, seen };
}

test("F10: window-row stages only once the post-window load has stopped whole, every request it scheduled sent and answered, and records when it confirmed that", async () => {
  const answering = loadServer(200);
  let answered: PostWindowLoadSummary;
  try {
    answered = await runPostWindowLoad(answering.server.url.origin, answering.seen);
  } finally {
    answering.server.stop(true);
  }
  const { kinds, scheduled } = answered;
  expect(Object.keys(kinds).sort()).toEqual(["edit", "search", "upload", "upload-read"]);
  expect(kinds.edit?.sent).toBe(scheduled.edit);
  expect(kinds.search?.sent).toBe(scheduled.search);
  expect(kinds["upload-read"]?.sent).toBe(scheduled.upload);
  expect(kinds.upload?.sent).toBe(scheduled.upload);
  const confirmed = Date.now() * 1000 + 1_000_000;
  expect(postWindowLoadStopped(answered, confirmed)).toEqual({
    load_end_us: answered.load_end_us,
    confirmed_us: confirmed,
  });
  const fewer = (kinds.edit?.sent ?? 0) - 1;
  for (const [changed, refused] of [
    [null, "the post-window load wrote no summary"],
    [{ ...answered, phase: "measured" }, "the summary is not the post-window load's"],
    [{ ...answered, load_end_us: undefined }, "the summary records no answer to every request"],
    [
      { ...answered, last_scheduled_us: answered.load_end_us + 1 },
      "the summary records no answer to every request",
    ],
    [
      { ...answered, kinds: { ...kinds, edit: { ...kinds.edit, sent: fewer } } },
      `the load's requests are not all answered: edit: ${scheduled.edit} scheduled, ${fewer} edit requests sent`,
    ],
    [
      { ...answered, scheduled: { ...scheduled, upload: undefined } },
      "the load's requests are not all answered: upload: the summary records no scheduled count",
    ],
  ] as const)
    expect(postWindowLoadStopped(changed, confirmed)).toEqual({
      refused: expect.stringContaining(refused),
    });
  expect(postWindowLoadStopped(answered, answered.load_end_us - 1)).toEqual({
    refused: "the load's end is after this check",
  });
  // Every upload's read answered 404 sends no upload, so no upload tally exists; the load still
  // answered every request it scheduled, from the scheduled counts the summary keeps apart.
  const refusing = loadServer(404);
  let unread: PostWindowLoadSummary;
  try {
    unread = await runPostWindowLoad(refusing.server.url.origin, refusing.seen);
  } finally {
    refusing.server.stop(true);
  }
  expect(unread.kinds.upload).toBeUndefined();
  expect(unread.kinds["upload-read"]?.sent).toBe(unread.scheduled.upload);
  expect(postWindowLoadStopped(unread, Date.now() * 1000 + 1_000_000)).toMatchObject({
    load_end_us: unread.load_end_us,
  });
  // Requests left open, then cut with the server's connections, and those sent after, refused, end
  // with no HTTP answer (status 0): that load has not stopped whole.
  const holding = loadServer(200, true);
  const unanswered = await runPostWindowLoad(
    holding.server.url.origin,
    holding.seen.then(() => holding.server.stop(true))
  );
  const refusal = postWindowLoadStopped(unanswered, Date.now() * 1000 + 1_000_000);
  const refused = "refused" in refusal ? refusal.refused : "";
  expect(refused).toStartWith("the load's requests are not all answered: ");
  for (const kind of ["edit", "search", "upload-read"])
    expect(refused).toMatch(new RegExp(`${kind}: \\d+ of \\d+ requests had no HTTP answer`));
  expect(refused).not.toContain("scheduled");
  // The command refuses before it connects or stages anything, naming why.
  const dir = join(work, `window-row-${runs++}`);
  mkdirSync(dir);
  const windowRow = (summaryFile: string) =>
    Bun.spawnSync(
      [
        process.execPath,
        SCRIPT,
        "window-row",
        "--admin-env",
        "ST_NONE",
        "--fixture",
        join(dir, "fixture.json"),
        "--server-log",
        join(dir, "measured.log"),
        "--load-summary",
        summaryFile,
        "--out",
        join(dir, "window-row.json"),
      ],
      { env: { ...process.env, ST_NONE: "" } }
    );
  const missing = windowRow(join(dir, "summary.json"));
  expect(missing.exitCode).toBe(2);
  expect(missing.stderr.toString()).toContain(
    "window-row stages only once the post-window load has stopped whole: the post-window load wrote no summary"
  );
  writeFileSync(join(dir, "unanswered.json"), JSON.stringify(unanswered));
  const transport = windowRow(join(dir, "unanswered.json"));
  expect(transport.exitCode).toBe(2);
  expect(transport.stderr.toString()).toMatch(/edit: \d+ of \d+ requests had no HTTP answer/);
  expect(existsSync(join(dir, "window-row.json"))).toBe(false);
}, 30_000);

test("F11: the post-window load cases are judged on that load's own storage, from the embedding commit's pair around it, recorded in small-cases.json", () => {
  const dir = join(work, `post-window-storage-${runs++}`);
  mkdirSync(dir, { recursive: true });
  const commit = (calls: number, read: number, readMs: number) => ({
    queryid: "42",
    userid: "10",
    dbid: "5",
    toplevel: true,
    stats_since: "2026-12-14 05:00:00+00",
    calls,
    rows: calls * 2,
    total_exec_time: readMs * 2,
    max_exec_time: readMs,
    shared_blks_hit: 10,
    shared_blks_read: read,
    shared_blk_read_time: readMs,
    query:
      "update embeddings e set embedding = v.embedding::vector from unnest($1) v where e.id = v.id",
  });
  const state = {
    pg_stat_statements_max: 10000,
    pg_stat_statements_save: true,
    dealloc: 0,
    stats_reset_us: 1,
    postmaster_start_us: 2,
    read_us: 3,
  };
  const reads = (name: string, row: ReturnType<typeof commit>) => {
    writeFileSync(join(dir, `${name}.json`), JSON.stringify([row]));
    writeFileSync(join(dir, `${name}-info.json`), JSON.stringify(state));
  };
  reads("statements-post-window-start", commit(1, 100, 50));
  writeFileSync(join(dir, "small-cases.json"), JSON.stringify({ cases: [], sessions: [] }));
  const judge = (after: ReturnType<typeof commit>) => {
    reads("statements-post-window-end", after);
    const ran = Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "post-window-storage",
      "--run",
      dir,
      "--before",
      "statements-post-window-start.json",
      "--after",
      "statements-post-window-end.json",
    ]);
    expect(ran.exitCode).toBe(0);
    const recorded = JSON.parse(readFileSync(join(dir, "small-cases.json"), "utf8")).storage;
    expect(recorded).toEqual(
      JSON.parse(readFileSync(join(dir, "storage-gate-post-window.json"), "utf8"))
    );
    return postWindowStorage(recorded);
  };
  // 2,000 blocks in 2 s: 1 ms a block, slower than production's 0.687; in 0.4 s, faster.
  expect(judge(commit(9, 2100, 2050))).toMatchObject({ speed: "slower", ms_per_block_read: 1 });
  expect(judge(commit(9, 2100, 450))).toMatchObject({ speed: "faster", ms_per_block_read: 0.2 });
  // Too few blocks, or an evicted entry, prove no speed: unknown, with the cause named.
  const few = judge(commit(2, 200, 60));
  expect(few).toMatchObject({ speed: "unknown", shared_blks_read: 100 });
  expect(few.cause).toContain("proves no speed");
  expect(postWindowStorage(undefined)).toMatchObject({
    speed: "unknown",
    cause: "small-cases.json records no pair of the embedding commit around the post-window load",
  });
  const base = (verdict: SmallCase["verdict"], ioOnly = false): SmallCase => ({
    ...SMALL_BASE("version-insert"),
    witness: null,
    verdict,
    ...(ioOnly ? { io_only: true } : {}),
    reasons: verdict === "pass" ? [] : ["its transaction ran at least 7300 ms, over 5000 ms"],
  });
  const slower = judge(commit(9, 2100, 2050));
  const faster = judge(commit(9, 2100, 450));
  // A pass is admitted only on storage proven no faster than production's.
  expect(withPostWindowStorage(base("pass"), slower).verdict).toBe("pass");
  expect(withPostWindowStorage(base("pass"), faster)).toMatchObject({
    verdict: "unproven",
    reasons: [expect.stringContaining("its pass on storage faster per block read")],
  });
  expect(withPostWindowStorage(base("pass"), few).verdict).toBe("unproven");
  // An I/O-only timing failure is unproven on slower storage, a failure on faster storage, and a
  // failure, named, on storage of unknown speed.
  expect(withPostWindowStorage(base("fail", true), slower).verdict).toBe("unproven");
  expect(withPostWindowStorage(base("fail", true), faster).verdict).toBe("fail");
  expect(withPostWindowStorage(base("fail", true), few)).toMatchObject({
    verdict: "fail",
    reasons: [
      "its transaction ran at least 7300 ms, over 5000 ms",
      expect.stringContaining(
        "it stays a failure: an I/O-only timing is not judged on storage of unknown speed"
      ),
    ],
  });
  expect(withPostWindowStorage(base("fail"), slower).verdict).toBe("fail");
});

test("F12: a load case passes only where its own sampler covered its span whole, a round at or before its start and one at or after its end with no gap past 100 ms", () => {
  const rounds = Array.from({ length: 41 }, (_, index) => 1_000_000 + index * 50_000);
  // Rounds every 50 ms from 1.0 s to 3.0 s cover a case from 1.2 s to 2.8 s.
  expect(samplerCoverage(rounds, 1_200_000, 2_800_000)).toBeNull();
  expect(samplerCoverage([], 1_200_000, 2_800_000)).toBe("its sampler took no sample");
  expect(samplerCoverage(rounds, 900_000, 2_800_000)).toContain(
    "its sampler's first sample (1970-01-01T00:00:01.000Z) is after the case's start"
  );
  expect(samplerCoverage(rounds, 1_200_000, 3_100_000)).toContain(
    "its sampler's last sample (1970-01-01T00:00:03.000Z) is before the case's end"
  );
  // Rounds at 2.00, 2.05 and 2.10 s missing leave 1.95 s to 2.15 s with none.
  const gapped = rounds.filter((at) => at < 2_000_000 || at > 2_100_000);
  expect(samplerCoverage(gapped, 1_200_000, 2_800_000)).toBe(
    "its sampler left a gap of 200 ms ending at 1970-01-01T00:00:02.150Z, past 100 ms"
  );
  // A gap outside the case's span is none of its own.
  expect(samplerCoverage(gapped, 2_200_000, 2_800_000)).toBeNull();
  const one = (verdict: SmallCase["verdict"]): SmallCase => ({
    ...SMALL_BASE("claim-commit"),
    witness: null,
    verdict,
    reasons: verdict === "fail" ? ["1 claim or commit transactions ran past 5 s"] : [],
  });
  expect(withSamplerCoverage(one("pass"), null).verdict).toBe("pass");
  expect(withSamplerCoverage(one("pass"), "its sampler took no sample")).toMatchObject({
    verdict: "unproven",
    reasons: ["its sampler did not cover its span whole: its sampler took no sample"],
  });
  expect(withSamplerCoverage(one("fail"), "its sampler took no sample")).toMatchObject({
    verdict: "fail",
    reasons: [
      "1 claim or commit transactions ran past 5 s",
      "its sampler did not cover its span whole: its sampler took no sample",
    ],
  });
});

const OBSERVATION_LINES = {
  sampler_gaps:
    "activity sampler: coverage gap 341.6 ms ending at 2026-12-14T05:20:00Z is not a node pause proved by every sampler under Verification v21",
  contention_records_missing:
    "window-item 1 hold contention sampler: missing or invalid due/woke/sent/answered records",
  r3_unresolved:
    "R3 reports 18 coverage records, observation it left incomplete: unresolved (1@2#3/4)",
};

for (const [kind, line] of Object.entries(OBSERVATION_LINES)) {
  test(`R2: the diagnostic verdict keeps the analysis's ${kind} and fails on it`, () => {
    const control =
      "a embedding-commit transaction (pid 1, vxid 2/3, first seen 2026-12-14T05:00:00Z) was open at least 6000 ms";
    const health = observationHealth([control, line]);
    expect(health[kind as keyof typeof OBSERVATION_LINES]).toEqual([line]);
    expect(health.whole).toBe(false);
    // The control: a failure of a transaction, not of observation, leaves the observation whole.
    expect(observationHealth([control]).whole).toBe(true);
  });
}

/** The cold phase's unknowns as the analysis writes them (analysis.json cold_phase.unknown). */
interface ColdUnknowns {
  r3_gaps: unknown[];
  not_judged_against_5s: number;
}

/** The parts of analysis.json the diagnostic summary's controls change. */
interface SummaryAnalysis {
  failures: string[];
  cold_phase: { unknown: ColdUnknowns | unknown[] };
  meaning_search: { catalog: { sha256: string } };
  lock_waits: { id: string; driven: boolean }[];
  pressure: { time_per_block_read: { storage: string } };
}

test("F1: the diagnostic verdict reads the producers' own records, keeps every analysis failure but a named exemption, every small case and every scheduled site, and makes only an I/O-only timing failure on slower storage unproven", () => {
  // The run's analysis and its lock-wait phase's record, as their producers write them.
  const search = searchCaseFixture();
  const dir = writeRun({});
  syntheticMeaningCatalog(dir, MEANING, (catalog) => {
    catalog.entries = search.catalog.entries;
  });
  const produced = analyze(dir, "head");
  expect(produced.failures).toEqual([]);
  const analysisText = readFileSync(join(dir, "analysis.json"), "utf8");
  const lockWaitsText = readFileSync(join(dir, "lock-waits.json"), "utf8");
  // The shapes the summary reads: a finished phase's empty in-flight map, and the cold phase's
  // unknowns as the analysis's object of lists and its count not judged against 5 s.
  expect(JSON.parse(lockWaitsText).in_flight).toEqual({});
  expect(produced.cold_phase.unknown).toMatchObject({
    r3_coverage: [],
    r3_gaps: [],
    not_judged_against_5s: 0,
  });
  writeFileSync(
    join(dir, "storage-gate-load-span.json"),
    JSON.stringify({ verdict: "pass", ms_per_block_read: 0.9 })
  );
  writeFileSync(
    join(dir, "lock-wait-budget.json"),
    JSON.stringify({ pass: false, missing: ["edit-owner"] })
  );
  writeFileSync(
    join(dir, "site-times.json"),
    JSON.stringify({
      recipe_sha256: "r",
      rows: [{ id: "edit-owner", status: "ok", elapsed_s: 11 }],
    })
  );
  const smallCase = (
    id: string,
    verdict: SmallCase["verdict"] = "pass",
    ioOnly = false
  ): SmallCase => ({
    id,
    fixture_state: "f",
    invocation: { what: "w", started_us: 0, ended_us: 0, status: 200, detail: "" },
    witness: null,
    verdict,
    ...(ioOnly ? { io_only: true } : {}),
    reasons: verdict === "pass" ? [] : ["its transaction ran at least 7300 ms, over 5000 ms"],
  });
  const every = [
    "version-insert",
    "claim-commit",
    "search-coverage",
    "window-row",
    ...MEANING_CASE_IDS,
  ].map((id) => smallCase(id));
  // The post-window load's storage gate, from the embedding commit's pair around it: 2,000 blocks
  // read past the first read, 1 ms a block (slower than production's 0.687) or 0.2 ms (faster).
  const commitRead = (calls: number, read: number, readMs: number) => ({
    queryid: "42",
    userid: "10",
    dbid: "5",
    toplevel: true,
    stats_since: "2026-12-14 05:00:00+00",
    calls,
    rows: calls * 2,
    total_exec_time: readMs * 2,
    max_exec_time: readMs,
    shared_blks_hit: 10,
    shared_blks_read: read,
    shared_blk_read_time: readMs,
    query:
      "update embeddings e set embedding = v.embedding::vector from unnest($1) v where e.id = v.id",
  });
  const readState = {
    pg_stat_statements_max: 10000,
    pg_stat_statements_save: true,
    dealloc: 0,
    stats_reset_us: 1,
    postmaster_start_us: 2,
    read_us: 3,
  };
  const postGate = (readMs: number) =>
    storageGate(
      { rows: [commitRead(1, 100, 50)], state: readState, startBound: undefined },
      { rows: [commitRead(9, 2100, readMs)], state: readState, startBound: undefined },
      0.687,
      1000
    );
  const write = (
    change: {
      analysis?: (analysis: SummaryAnalysis) => void;
      lockWaits?: (file: Parameters<typeof beginAttempt>[0]) => void;
      cases?: SmallCase[];
      record?: unknown;
      storage?: unknown;
    } = {}
  ) => {
    const analysis: SummaryAnalysis = JSON.parse(analysisText);
    change.analysis?.(analysis);
    writeFileSync(join(dir, "analysis.json"), JSON.stringify(analysis));
    const lockWaits = JSON.parse(lockWaitsText);
    change.lockWaits?.(lockWaits);
    writeLockWaits(join(dir, "lock-waits.json"), lockWaits);
    writeFileSync(
      join(dir, "search-exclusion.json"),
      JSON.stringify(change.record ?? search.record)
    );
    // The load cases' file, window-row's and the meaning cases', as their commands write them
    // after the window.
    const cases = change.cases ?? every;
    writeFileSync(
      join(dir, "small-cases.json"),
      JSON.stringify({
        cases: cases.filter((one) => !MEANING_CASE_IDS.includes(one.id) && one.id !== "window-row"),
        sessions: [],
        storage: "storage" in change ? change.storage : postGate(2050),
      })
    );
    writeFileSync(
      join(dir, "window-row.json"),
      JSON.stringify({ cases: cases.filter((one) => one.id === "window-row"), sessions: [] })
    );
    writeFileSync(
      join(dir, "meaning-cases.json"),
      JSON.stringify({
        cases: cases.filter((one) => MEANING_CASE_IDS.includes(one.id)),
        sessions: [],
      })
    );
    const out = join(dir, "diagnostic-summary.json");
    const ran = Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "diagnostic-summary",
      "--run",
      dir,
      "--out",
      out,
    ]);
    return { exit: ran.exitCode, summary: JSON.parse(readFileSync(out, "utf8")) };
  };
  const whole = write();
  expect(whole).toMatchObject({
    exit: 0,
    summary: {
      verdict: "pass",
      reasons: [],
      preflight: { storage_gates: { load_span: { verdict: "pass" } } },
    },
  });
  expect(whole.summary.site_times.rows).toEqual([
    { id: "edit-owner", status: "ok", elapsed_s: 11 },
  ]);
  // A lane still in flight, as the phase names it before each attempt, is a phase not finished.
  expect(
    write({
      lockWaits: (file) =>
        beginAttempt(file, {
          lane: 2,
          site: "edit-room",
          site_number: 2,
          sites: 2,
          attempt: 1,
          started_us: 1,
          finished_attempts: [],
          not_driven_whole: [],
          stopped: null,
        }),
    }).summary.reasons
  ).toEqual(["the lock-wait phase did not finish"]);
  // Each list of the cold phase's unknowns, and its count not judged against 5 s, counts; a
  // cold_phase.unknown of another shape is not the analysis's record.
  expect(
    write({
      analysis: (a) => (a.cold_phase.unknown as ColdUnknowns).r3_gaps.push({ from: "x", to: "y" }),
    }).summary.reasons
  ).toEqual(["the cold phase holds 1 unknown observations (cold_phase.unknown)"]);
  expect(
    write({ analysis: (a) => ((a.cold_phase.unknown as ColdUnknowns).not_judged_against_5s = 2) })
      .summary.reasons
  ).toEqual(["the cold phase holds 2 unknown observations (cold_phase.unknown)"]);
  expect(write({ analysis: (a) => (a.cold_phase.unknown = []) }).summary.reasons).toEqual([
    "analysis.json's cold_phase.unknown is not the analysis's record of it",
  ]);
  // Every failure line counts, not only the three observation kinds: an R1 recurrence, a sampler
  // that failed, an R3 reading missing.
  const r1 =
    "a embedding-commit transaction (pid 1, vxid 2/3, first seen 2026-12-14T05:00:00Z) was open at least 6000 ms";
  for (const line of [
    r1,
    "the activity sampler failed inside the window",
    "R3's reading of the measured window is missing",
    OBSERVATION_LINES.sampler_gaps,
  ]) {
    expect(write({ analysis: (a) => (a.failures = [line]) })).toMatchObject({
      exit: 1,
      summary: { verdict: "fail", reasons: ["1 analysis failures count (analysis_failures)"] },
    });
  }
  // The one named exemption is a moved wait outside the scheduled sites; a scheduled one counts.
  expect(
    write({
      analysis: (a) =>
        (a.failures = ["moved wait not-scheduled was not driven: outside --witness-sites"]),
    }).summary
  ).toMatchObject({ verdict: "pass", exempted: [{ rule: "witness-subset" }] });
  expect(
    write({
      analysis: (a) =>
        (a.failures = ["moved wait edit-owner was not driven: no work reached the lock"]),
    }).summary.verdict
  ).toBe("fail");
  // A run held to an expected environment (--match-manifest) stands beside no base run: the
  // analysis keeps its failure, which a counted head fails on, and the diagnostic's summary exempts
  // it only where the run's own records hold the manifest the drive kept (manifestCheck).
  const unpaired = analyzeRaw(dir, "head", ["--production-io", PRODUCTION_IO]);
  const noBase = unpaired.failures.filter((line) => line.startsWith("no --compared-run:"));
  expect(noBase).toHaveLength(1);
  expect(unpaired.exit).not.toBe(0);
  const runText = readFileSync(join(dir, "run.json"), "utf8");
  const own = (name: string) => JSON.parse(readFileSync(join(dir, name), "utf8"));
  const keep = (change: Record<string, unknown> = {}, named = true) => {
    const runInputs = own("inputs.json");
    writeFileSync(
      join(dir, "match-manifest.json"),
      JSON.stringify({
        kind: "expected-environment",
        resources: own("resources.json"),
        postgres_settings: own("postgres-settings.json"),
        fixture: {
          object: "out/linux/x/sealed-fixture.tar.zst",
          generation: "17",
          sha256: "5".repeat(64),
          tar_sha256: "6".repeat(64),
          fingerprint: runInputs.fixture_fingerprint,
          query_vectors_sha256: runInputs.query_vectors_sha256,
          loadgen_sha256: runInputs.loadgen_sha256,
        },
        recipe_sha256: runInputs.recipe_sha256,
        sources: { resources: "test" },
        ...change,
      })
    );
    writeFileSync(
      join(dir, "run.json"),
      JSON.stringify({
        ...JSON.parse(runText),
        ...(named ? { match_manifest: "match-manifest.json" } : {}),
      })
    );
    return write({ analysis: (a) => (a.failures = noBase) }).summary;
  };
  expect(keep()).toMatchObject({
    verdict: "pass",
    exempted: [{ rule: "expected-environment", line: noBase[0] }],
    preflight: { expected_environment: { file: "match-manifest.json", problems: [] } },
  });
  expect(keep({}, false)).toMatchObject({
    verdict: "fail",
    reasons: ["1 analysis failures count (analysis_failures)"],
    preflight: { expected_environment: null },
  });
  const otherMachine = keep({
    resources: { ...RESOURCES, cgroup: { ...RESOURCES.cgroup, memory_max: "1" } },
  });
  expect(otherMachine.verdict).toBe("fail");
  expect(otherMachine.preflight.expected_environment.problems).toEqual([
    expect.stringContaining("resources.json cgroup.memory_max:"),
  ]);
  expect(keep({ recipe_sha256: "7".repeat(64) }).verdict).toBe("fail");
  expect(keep({ kind: "run" }).preflight.expected_environment.problems).toEqual([
    'match-manifest.json: kind is not "expected-environment"',
  ]);
  rmSync(join(dir, "match-manifest.json"));
  expect(write({ analysis: (a) => (a.failures = noBase) }).summary).toMatchObject({
    verdict: "fail",
    preflight: { expected_environment: { problems: ["the run holds no match-manifest.json"] } },
  });
  writeFileSync(join(dir, "run.json"), runText);
  expect(write({ cases: every.filter((one) => one.id !== "window-row") }).summary.reasons).toEqual([
    "small case window-row did not run",
  ]);
  // The meaning cases (meaning-cases.json) each count as a small case: one not run, or not
  // passed, fails the summary, and a run with no meaning-cases.json names every case.
  expect(
    write({ cases: every.filter((one) => one.id !== "meaning-liveness") }).summary.reasons
  ).toEqual(["small case meaning-liveness did not run"]);
  expect(
    write({
      cases: every.map((one) =>
        one.id === "meaning-fill-batch" ? smallCase(one.id, "unproven") : one
      ),
    }).summary.reasons
  ).toEqual(["small case meaning-fill-batch: unproven"]);
  write();
  rmSync(join(dir, "meaning-cases.json"));
  const noMeaning = Bun.spawnSync([
    process.execPath,
    SCRIPT,
    "diagnostic-summary",
    "--run",
    dir,
    "--out",
    join(dir, "diagnostic-summary.json"),
  ]);
  expect(noMeaning.exitCode).toBe(1);
  expect(JSON.parse(readFileSync(join(dir, "diagnostic-summary.json"), "utf8")).reasons).toEqual([
    "the run holds no meaning-cases.json",
    ...MEANING_CASE_IDS.map((id) => `small case ${id} did not run`),
  ]);
  expect(
    write({
      record: {
        ...search.record,
        holds: {
          ...search.record.holds,
          meaning: { ...search.record.holds.meaning, error: "lock timeout" },
        },
      },
    }).summary.reasons
  ).toEqual(["small case search-exclusion: fail"]);
  expect(
    write({ analysis: (a) => (a.meaning_search.catalog.sha256 = "0".repeat(64)) }).summary.reasons
  ).toEqual(["small case search-exclusion: unproven"]);
  expect(
    write({
      analysis: (a) => {
        for (const report of a.lock_waits) if (report.id === "edit-owner") report.driven = false;
      },
    }).summary.reasons
  ).toEqual(["1 scheduled sites not driven whole: edit-owner"]);
  // The load cases are judged on the post-window load's own storage, not the measured window's: an
  // I/O-only timing failure on storage slower than production's proves nothing; on faster storage it
  // fails; with the pair unproven it stays a failure, named, and a pass proves nothing.
  const ioCase = [smallCase("version-insert", "fail", true), ...every.slice(1)];
  const slower = write({
    analysis: (a) => (a.pressure.time_per_block_read.storage = "same"),
    cases: ioCase,
  });
  expect(slower.summary.small_cases[0]).toMatchObject({ verdict: "unproven" });
  expect(slower.summary.reasons).toEqual(["small case version-insert: unproven"]);
  expect(slower.summary.post_window.storage).toMatchObject({
    speed: "slower",
    ms_per_block_read: 1,
  });
  const faster = write({
    analysis: (a) => (a.pressure.time_per_block_read.storage = "slower"),
    cases: ioCase,
    storage: postGate(450),
  });
  expect(faster.summary.small_cases[0].verdict).toBe("fail");
  expect(faster.summary.small_cases.slice(1, 3).map((one: SmallCase) => one.verdict)).toEqual([
    "unproven",
    "unproven",
  ]);
  const unknown = write({ cases: ioCase, storage: undefined });
  expect(unknown.summary.small_cases[0]).toMatchObject({
    verdict: "fail",
    reasons: expect.arrayContaining([
      expect.stringContaining(
        "it stays a failure: an I/O-only timing is not judged on storage of unknown speed"
      ),
    ]),
  });
  expect(unknown.summary.small_cases[1]).toMatchObject({ verdict: "unproven" });
  rmSync(join(dir, "analysis.json"));
  expect(
    Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "diagnostic-summary",
      "--run",
      dir,
      "--out",
      join(dir, "diagnostic-summary.json"),
    ]).exitCode
  ).toBe(1);
  expect(JSON.parse(readFileSync(join(dir, "diagnostic-summary.json"), "utf8")).reasons).toContain(
    "the run holds no analysis.json"
  );
}, 60_000);

/**
 * The statements a comment-list read runs, as pg_stat_statements kept their texts when a Postgres
 * 18 ran the builds' statements (comment_queries.go, comment_list_rows.go), their column lists cut:
 * the list's basis, which every read reads; the whole build's read of the owner's comments; the
 * update's read of the comments marked past the kept list, and its read of those comments.
 */
const COMMENT_LIST_TEXTS = {
  basis:
    "select coalesce(w.seq, $2) from (values ($3)) as one(x) left join (select seq, xmin from comment_watermarks where issue_key = $1) w on true",
  whole:
    "select id::text, issue_key, body, created_at from comments where issue_key = $1 and ($2 = $3 or anchor->>$4 = $2) order by created_at, id",
  marks:
    "select coalesce(w.seq, $3), array(select m.comment_id from comment_list_marks m where m.issue_key = $1 and m.seq > $2 order by m.comment_id) from (values (1)) as one(x) left join (select seq, xmin from comment_watermarks where issue_key = $1) w on true",
  among:
    "select id::text, issue_key, body, created_at from comments where issue_key = $1 and ($2 = $4 or anchor->>$5 = $2) and id = any($3::uuid[]) order by created_at, id",
  loop: "select ... from embeddings",
};
const COMMENT_LIST_IDS = { basis: "10", whole: "11", marks: "12", among: "13", loop: "22" };
const commentListQueries = () =>
  new Map(
    (Object.keys(COMMENT_LIST_IDS) as (keyof typeof COMMENT_LIST_IDS)[]).map((name) => [
      COMMENT_LIST_IDS[name],
      COMMENT_LIST_TEXTS[name],
    ])
  );

/**
 * commentListStandIns stands in for the head's server and main's over one database: each answers a
 * list read 304 to the ETag of the database's present version and 200 otherwise, logs each read's
 * headers, and runs a server's statements: the basis for every read; a whole build where it keeps
 * no list (its first read, or each read of a build that does not keep it, keeps[name] false); the
 * update of its kept list where a write has passed it; nothing more for its kept answer. A write
 * moves the version. snapshot answers the calls as pg_stat_statements would, with a server loop's
 * statement that runs beside every third read.
 */
function commentListStandIns(warmStatus = 200, keeps = { head: true, main: true }) {
  const database = { version: 0, loop: 0, snapshots: 0 };
  const calls = { basis: 0, whole: 0, marks: 0, among: 0 };
  const kept: Record<"head" | "main", number | null> = { head: null, main: null };
  const log: {
    build: string;
    path: string;
    etag: string | null;
    trees: string | null;
    cookie: string | null;
    gzip: boolean;
    version: number;
  }[] = [];
  const serve = (name: "head" | "main") =>
    Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        const etag = `"${name}-${database.version}"`;
        const sent = request.headers.get("if-none-match");
        log.push({
          build: name,
          path: new URL(request.url).pathname,
          etag: sent,
          trees: request.headers.get("dispatch-trees"),
          cookie: request.headers.get("cookie"),
          gzip: (request.headers.get("accept-encoding") ?? "").includes("gzip"),
          version: database.version,
        });
        if (log.length <= 2 && warmStatus !== 200)
          return new Response("no", { status: warmStatus });
        calls.basis++;
        if (sent === etag) return new Response(null, { status: 304, headers: { ETag: etag } });
        const list = kept[name];
        if (list === null || !keeps[name]) {
          calls.whole++;
          if (keeps[name]) kept[name] = database.version;
        } else if (list < database.version) {
          calls.marks++;
          calls.among++;
          kept[name] = database.version;
        }
        return Response.json([{ id: "c", version: database.version }], { headers: { ETag: etag } });
      },
    });
  const servers = { head: serve("head"), main: serve("main") };
  const builds: CommentListBuild[] = (["head", "main"] as const).map((name) => ({
    name,
    url: servers[name].url.origin,
    cookie: `dsession=${name}`,
  }));
  const writes: string[] = [];
  const io: CommentListIO = {
    read: commentListRead,
    write: async (key) => {
      writes.push(key);
      database.version++;
      return null;
    },
    snapshot: async () => {
      if (++database.snapshots % 6 === 0) database.loop++;
      return new Map(
        (["basis", "whole", "marks", "among", "loop"] as const).map((name) => [
          COMMENT_LIST_IDS[name],
          {
            calls: name === "loop" ? database.loop : calls[name],
            query: COMMENT_LIST_TEXTS[name],
          },
        ])
      );
    },
  };
  const stop = () => {
    servers.head.stop(true);
    servers.main.stop(true);
  };
  return { database, log, builds, writes, io, stop };
}

test("G1: the comment-list measurement reads each list as the web app does, the two builds in turn, in each form, with one comment written before each read after a write, and counts each read's statements", async () => {
  const stand = commentListStandIns();
  let measured: Awaited<ReturnType<typeof measureCommentList>>;
  try {
    measured = await measureCommentList("LWP-7", stand.builds, stand.io, Date.now() + 60_000, {
      "after-write": 3,
      revalidate: 4,
      kept: 4,
    });
  } finally {
    stand.stop();
  }
  expect(measured.stopped).toBeNull();
  expect(measured.writes).toBe(3);
  expect(stand.writes).toEqual(["LWP-7", "LWP-7", "LWP-7"]);
  // Every read is the web app's: its cookie, the trees and gzip, on the issue's list.
  for (const read of stand.log) {
    expect(read).toMatchObject({
      path: "/api/v1/issues/LWP-7/comments",
      trees: "1",
      cookie: `dsession=${read.build}`,
      gzip: true,
    });
  }
  const order = stand.log.map((read) => `${read.build} ${read.etag ?? "-"} ${read.version}`);
  expect(order).toEqual([
    // The warm reads keep each build's list and answer.
    "head - 0",
    "main - 0",
    // Revalidation with the ETag each build gave, the first build first in even rounds.
    'head "head-0" 0',
    'main "main-0" 0',
    'main "main-0" 0',
    'head "head-0" 0',
    'head "head-0" 0',
    'main "main-0" 0',
    'main "main-0" 0',
    'head "head-0" 0',
    // The kept answer, read with no tag.
    "head - 0",
    "main - 0",
    "main - 0",
    "head - 0",
    "head - 0",
    "main - 0",
    "main - 0",
    "head - 0",
    // After each write, each build revalidates with the ETag it last gave, which the write made old.
    'head "head-0" 1',
    'main "main-0" 1',
    'main "main-1" 2',
    'head "head-1" 2',
    'head "head-2" 3',
    'main "main-2" 3',
  ]);
  for (const build of ["head", "main"] as const) {
    expect(measured.forms.revalidate[build].map((read) => read.status)).toEqual([
      304, 304, 304, 304,
    ]);
    expect(measured.forms.kept[build].map((read) => read.status)).toEqual([200, 200, 200, 200]);
    expect(measured.forms["after-write"][build].map((read) => read.status)).toEqual([
      200, 200, 200,
    ]);
  }
  // The statements of each read, from the counts around it; the loop's statement, beside a few
  // reads, counts for none. Each read took its form's path, so every round matched.
  const record = commentListRecord({ which: "large", key: "LWP-7", comments: 9 }, measured, {
    "after-write": 3,
    revalidate: 4,
    kept: 4,
  });
  expect(record.forms.revalidate).toMatchObject({ rounds: 4, matched: 4, unproven: null });
  expect(record.forms.revalidate.head).toMatchObject({
    expected_status: 304,
    reads: 4,
    unexpected: 0,
    unwitnessed: 0,
    statements_per_read: 1,
    round_trips_per_read: 1,
    statements: [{ queryid: "10", query: COMMENT_LIST_TEXTS.basis, per_read: 1 }],
  });
  // The kept answer runs the basis alone; the read after a write, the update of the kept list.
  expect(record.forms.kept.main).toMatchObject({ unwitnessed: 0, statements_per_read: 1 });
  expect(record.forms["after-write"]).toMatchObject({ matched: 3, unproven: null });
  expect(record.forms["after-write"].head.statements_per_read).toBe(3);
  expect(record.forms["after-write"].head.statements.map((statement) => statement.queryid)).toEqual(
    ["10", "12", "13"]
  );
  expect(Object.keys(record.forms)).toEqual(["after-write", "revalidate", "kept"]);
});

test("G1: the comment-list measurement stops, saying why, at its bound, at a warm read that is not a 200 and at a write that fails", async () => {
  const late = commentListStandIns();
  try {
    const stopped = await measureCommentList("LWP-7", late.builds, late.io, Date.now() - 1);
    expect(stopped.stopped).toBe("the measurement's bound passed during revalidate of LWP-7");
    expect(stopped.forms.revalidate.head).toEqual([]);
  } finally {
    late.stop();
  }
  const refused = commentListStandIns(500);
  try {
    const stopped = await measureCommentList(
      "LWP-7",
      refused.builds,
      refused.io,
      Date.now() + 60_000
    );
    expect(stopped.stopped).toBe("the warm read of LWP-7 at head answered 500");
  } finally {
    refused.stop();
  }
  const failing = commentListStandIns();
  try {
    const stopped = await measureCommentList(
      "LWP-7",
      failing.builds,
      { ...failing.io, write: async () => "500 the write failed" },
      Date.now() + 60_000,
      { "after-write": 2, revalidate: 1, kept: 1 }
    );
    expect(stopped.stopped).toBe("a comment written to LWP-7 failed: 500 the write failed");
    expect(stopped.forms.kept.head).toHaveLength(1);
    expect(stopped.forms["after-write"].head).toEqual([]);
  } finally {
    failing.stop();
  }
});

test("G2: the summary reports each list's forms with the head/main ratio, the read after a write first, flags a ratio over 1.2 on the large list alone, and names what the record lacks, counted for nothing", () => {
  // Each read runs the basis, and a read after a write the update of the kept list too.
  const reads = (status: number, times: number[], update = false): CommentListRead[] =>
    times.map((ms) => ({
      status,
      ms,
      bytes: 100,
      statements: (update ? { "10": 1, "12": 1 } : { "10": 1 }) as Record<string, number>,
    }));
  const measured = (headMs: number[], mainMs: number[]) => ({
    forms: {
      "after-write": { head: reads(200, headMs, true), main: reads(200, mainMs, true) },
      revalidate: { head: reads(304, [1, 1, 1]), main: reads(304, [1, 1, 1]) },
      kept: {
        head: [...reads(200, [4, 4, 4]), { status: 500, ms: 1, bytes: 0, statements: null }],
        main: reads(200, [4, 4, 4]),
      },
    },
    queries: commentListQueries(),
    writes: 3,
    stopped: null,
  });
  const repeats = (afterWrite: number) => ({ "after-write": afterWrite, revalidate: 3, kept: 3 });
  const large = commentListRecord(
    { which: "large", key: "LWP-1", comments: 4000 },
    measured([30, 31, 32, 33, 40], [20, 20, 21, 22, 30]),
    repeats(5)
  );
  expect(large.forms["after-write"]).toMatchObject({
    head: { median_ms: 32, p90_ms: 40, statements_per_read: 2 },
    main: { median_ms: 21, p90_ms: 30 },
    ratio: { median: 1.524, p90: 1.333 },
  });
  // A read that answered another status counts in no figure.
  expect(large.forms.kept.head).toMatchObject({ reads: 4, unexpected: 1, median_ms: 4 });
  const median = commentListRecord(
    { which: "median", key: "LWP-2", comments: 3 },
    measured([30, 30, 30], [10, 10, 10]),
    repeats(3)
  );
  const summary = commentListSpeedSummary({ lists: [large, median], problems: [] });
  expect(summary.counts_for).toContain("nothing");
  expect(summary.flags).toEqual([
    "the large list's after-write read (LWP-1, 4000 comments): the head's median 32 ms is 1.524 times main's 21 ms, over 1.2",
  ]);
  expect(summary.problems).toEqual([
    "1 of the large list's kept reads at head answered another status than 200",
    "1 of the median list's kept reads at head answered another status than 200",
  ]);
  expect(Object.keys((summary.lists[0] as { forms: object }).forms)).toEqual([
    "after-write",
    "revalidate",
    "kept",
  ]);
  expect(commentListSpeedSummary(null).problems).toEqual([
    "the run holds no comment-list-speed.json: the comment-list read was not timed against main",
  ]);
  expect(
    commentListSpeedSummary({
      lists: [median],
      problems: ["main's server did not boot: x"],
      statements_unread: "pg_stat_statements must be loaded via shared_preload_libraries",
    }).problems
  ).toEqual([
    "main's server did not boot: x",
    "pg_stat_statements was not read, so no read's statements are counted: pg_stat_statements must be loaded via shared_preload_libraries",
    "comment-list-speed.json holds no large list",
    "1 of the median list's kept reads at head answered another status than 200",
  ]);
});

test("G3: the post-window bounds count the comment-list step, two boots, the warm-ups, the timed reads and the stops, and the meaning cases' bound, in the diagnostic's total", () => {
  const bounds = JSON.parse(
    Bun.spawnSync([process.execPath, SCRIPT, "post-window-bounds"]).stdout.toString()
  );
  // Two boots of 300 s, the warm-ups' 600 s, the reads' 1200 s, the stops' 45 s and a minute.
  expect(bounds.comment_list_s).toBe(2505);
  // Three fill try drives, each a 120 s reach, a 6 s hold and a 200 s wait for its row's copy
  // (978); the claim, owed and coverage drives, each its reach (120, 120, 780 s), a 6 s hold, its
  // writer's bound (10, 200, 780 s) and the commit's 200 s for the work to come through (2,628);
  // the renewal, retry and owed-retry drives, each three stagings of two budget waits (150, 45,
  // 45 s) with their claim's 30 s and 15 s past the call, a 6 s hold and a 125 s claim, then its
  // writer's bound and the commit's (4,494); B1's 1,200 s span and a cold reset (1,500); B2's
  // copy and build of 1,800 s each, a cold reset, its 120 s PATCH and its 200 s wait for the write
  // (4,220); B6's cold reset and 600 s span (900); B3's cold reset and 180 s span (480); B5's 780 s
  // span, within which B7 runs, the longest writer's 780 s bound past it and the commit's 200 s
  // (1,760); eleven statement logs, each two 10 s reloads and three 5 s settling reads (385); and
  // 30 statements of 60 s (1,800).
  expect(bounds.meaning_cases_s).toBe(19145);
  expect(bounds.total_s).toBe(
    bounds.small_cases_s +
      bounds.meaning_cases_s +
      bounds.window_row_s +
      bounds.search_exclusion_s +
      bounds.storage_s +
      bounds.load_stop_s +
      bounds.comment_list_s
  );
  expect(postWindowBounds().comment_list_s).toBe(2505);
});

test("G4: the drive times the comment-list read under its bound with both builds' boots, keeps their logs, and records nothing without main's build", () => {
  const root = join(work, `comment-list-step-${runs++}`);
  for (const dir of ["out/logs", "work", "boot-work/logs"])
    mkdirSync(join(root, dir), { recursive: true });
  for (const name of ["comment-list-head", "comment-list-main"])
    writeFileSync(join(root, "boot-work", "logs", `${name}.log`), `${name}\n`);
  const record = join(root, "record");
  const body = String.raw`
st_ts=ts st_out=$ST_ROOT/out st_work=$ST_ROOT/work st_root=/repo commit=headsha database=st_run
baseline_token=t baseline_workspace=/repo baseline_work=$ST_ROOT/boot-work baseline_signin_key=k
baseline_listen_limit=60 BASELINE_EXTRA_ENV=X=1 baseline_binary=/bin/head baseline_database_url=db
admin_conninfo=admin stats_conninfo=stats fixture_json=f main_binary=$MAIN_BINARY main_commit=mainsha
st_log() { printf 'log %s\n' "$*" >>"$ST_RECORD"; }
st_die() { printf 'died: %s\n' "$*" >>"$ST_RECORD"; exit 1; }
st_write_boot_script() { printf 'boot script %s\n' "$1" >>"$ST_RECORD"; : >"$1"; }
timeout() { printf 'timeout %s\n' "$3" >>"$ST_RECORD"; shift 3; "$@"; }
bun() {
  case "$2" in
    get) printf '2505\n' ;;
    comment-list-speed)
      printf 'run %s\n' "${"$"}{*:2}" >>"$ST_RECORD"
      printf 'env %s %s %s %s\n' "$ST_BOOT_BINARY" "$ST_SPEED_ADMIN" "$ST_SPEED_STATS" "$ST_BOOT_WORK" >>"$ST_RECORD"
      ;;
  esac
}
st_comment_list_speed
`;
  const step = (mainBinary: string) => {
    writeFileSync(record, "");
    const ran = recipeShell(["st_comment_list_speed"], body, [], {
      ST_ROOT: root,
      ST_RECORD: record,
      MAIN_BINARY: mainBinary,
    });
    expect(ran.stderr.toString()).toBe("");
    expect(ran.exitCode).toBe(0);
    return readFileSync(record, "utf8").split("\n").filter(Boolean);
  };
  expect(step("/bin/main")).toEqual([
    `boot script ${root}/work/second-boot.sh`,
    "log the comment-list read is timed at the head's server and at main's (logs/comment-list-speed.log, comment-list-speed.json)",
    "timeout 2505s",
    `run comment-list-speed --boot-script ${root}/work/second-boot.sh --head-commit headsha --main-binary /bin/main --main-commit mainsha --token-env ST_AGENT_TOKEN --admin-env ST_SPEED_ADMIN --stats-env ST_SPEED_STATS --database st_run --fixture f --out ${root}/out/comment-list-speed.json`,
    `env /bin/head admin stats ${root}/boot-work`,
  ]);
  for (const name of ["comment-list-head", "comment-list-main"])
    expect(readFileSync(join(root, "out", "logs", `${name}.log`), "utf8")).toBe(`${name}\n`);
  expect(step("")).toEqual([
    "log no --main-server-binary: the comment-list read is not timed against main (the summary names it missing)",
  ]);
});

test("G5: a drive takes main's build only for a diagnostic, and its binary and commit together", () => {
  const root = join(work, `main-flags-${runs++}`);
  const fixture = join(root, "fixture");
  mkdirSync(fixture, { recursive: true });
  const record = join(root, "record");
  writeFileSync(record, "");
  const drive = (...extra: string[]) => {
    const ran = recipeShell(
      ["st_drive", "st_value"],
      FIRST_BOOT_SHELL,
      [
        record,
        root,
        "st_drive",
        "--admin-dsn-env",
        "ST_ADMIN",
        "--app-dsn-env",
        "ST_APP",
        "--fixture-dir",
        fixture,
        "--database",
        "st_run",
        "--server-commit",
        "0".repeat(40),
        "--loadgen-binary",
        process.execPath,
        "--lock-waits",
        "none",
        ...extra,
        "--out",
        join(root, `out-${runs++}`),
      ],
      { TMPDIR: root }
    );
    return { exit: ran.exitCode, stderr: ran.stderr.toString() };
  };
  expect(
    drive("--main-server-binary", process.execPath, "--main-server-commit", "1".repeat(40))
  ).toEqual({
    exit: 2,
    stderr:
      "short-transactions.sh: --main-server-binary and --main-server-commit need --diagnostic\n",
  });
  expect(drive("--diagnostic", "--main-server-binary", process.execPath)).toEqual({
    exit: 2,
    stderr: "short-transactions.sh: --main-server-binary and --main-server-commit go together\n",
  });
  expect(drive("--diagnostic", "--main-server-commit", "1".repeat(40))).toEqual({
    exit: 2,
    stderr: "short-transactions.sh: --main-server-binary and --main-server-commit go together\n",
  });
});

test("G6: a comment-list form counts a round only where both builds answered it as the form expects, takes its figures and ratio from those rounds alone, and is not timed short of every read after a write or 95 % of the others", () => {
  const queries = commentListQueries();
  const kept = (ms: number, status = 200): CommentListRead => ({
    status,
    ms,
    bytes: 10,
    statements: { "10": 1 },
  });
  const after = (ms: number, status = 200): CommentListRead => ({
    status,
    ms,
    bytes: 10,
    statements: { "10": 1, "12": 1, "13": 1 },
  });
  expect(
    (["after-write", "revalidate", "kept"] as const).map((form) => commentListRequired(form))
  ).toEqual([40, 190, 190]);
  // Round 4: the head answered, main did not, so the head's slow read there is in no figure.
  const pair = commentListFormPair(
    "kept",
    [kept(4), kept(4), kept(4), kept(100)],
    [kept(2), kept(2), kept(2), kept(1, 500)],
    queries,
    { "after-write": 1, revalidate: 1, kept: 3 }
  );
  expect(pair).toMatchObject({
    rounds: 4,
    matched: 3,
    required: 3,
    unproven: null,
    head: { reads: 4, unexpected: 0, median_ms: 4, p90_ms: 4 },
    main: { reads: 4, unexpected: 1, median_ms: 2, p90_ms: 2 },
    ratio: { median: 2, p90: 2 },
  });
  // One read after a write missing at main leaves 39 of 40: that form is not timed at all.
  const short = commentListFormPair(
    "after-write",
    Array.from({ length: 40 }, () => after(90)),
    Array.from({ length: 40 }, (_, index) => after(10, index === 7 ? 500 : 200)),
    queries
  );
  expect(short).toMatchObject({
    rounds: 40,
    matched: 39,
    required: 40,
    unproven:
      "39 of its 40 rounds were answered 200 by the kept list's update at both builds, short of the 40 it needs",
    head: { median_ms: null, p90_ms: null, statements_per_read: null, statements: [] },
    ratio: { median: null, p90: null },
  });
  // 190 of 200 revalidations is 95 %, and 189 is short.
  const revalidations = (failed: number) =>
    commentListFormPair(
      "revalidate",
      Array.from({ length: 200 }, () => kept(1, 304)),
      Array.from({ length: 200 }, (_, index) => kept(1, index < failed ? 500 : 304)),
      queries
    );
  expect(revalidations(10)).toMatchObject({ matched: 190, unproven: null, ratio: { median: 1 } });
  expect(revalidations(11)).toMatchObject({
    matched: 189,
    unproven: "189 of its 200 rounds were answered 304 at both builds, short of the 190 it needs",
    ratio: { median: null },
  });
  // A form not timed is named, and flags nothing however slow the head's reads were.
  const summary = commentListSpeedSummary({
    lists: [
      {
        which: "large",
        key: "LWP-1",
        comments: 4000,
        writes: 40,
        stopped: null,
        forms: { "after-write": short, revalidate: revalidations(10), kept: revalidations(10) },
      },
    ],
    problems: [],
  });
  expect(summary.flags).toEqual([]);
  expect(summary.problems).toContain(
    "the large list's after-write read is not timed: 39 of its 40 rounds were answered 200 by the kept list's update at both builds, short of the 40 it needs"
  );
});

test("G7: a comment-list read counts for its form only by its form's path, told by the statements both builds share, and the large-list figure is of the largest list both builds keep", async () => {
  const queries = commentListQueries();
  const read = (statements: Record<string, number> | null, status = 200): CommentListRead => ({
    status,
    ms: 1,
    bytes: 1,
    statements,
  });
  expect(commentListReach(read({ "10": 1, "11": 1 }), queries)).toBe("whole");
  expect(commentListReach(read({ "10": 1, "12": 1, "13": 1 }), queries)).toBe("update");
  expect(commentListReach(read({ "10": 1, "22": 1 }), queries)).toBe("none");
  expect(commentListReach(read(null), queries)).toBeNull();
  // The head's fix orders and limits the marks it reads: still the update.
  const fixed = new Map(queries);
  fixed.set(
    "12",
    COMMENT_LIST_TEXTS.marks.replace("order by m.comment_id", "order by m.seq limit $4")
  );
  expect(commentListReach(read({ "12": 1 }), fixed)).toBe("update");
  // A read after a write that built the list whole, or whose statements were not read, is not
  // the update's; a tagless read that updated the list is not the kept answer.
  const repeats = { "after-write": 3, revalidate: 2, kept: 2 };
  const afterWrite = commentListFormPair(
    "after-write",
    [read({ "10": 1, "12": 1 }), read({ "10": 1, "11": 1 }), read(null)],
    [read({ "10": 1, "12": 1 }), read({ "10": 1, "12": 1 }), read({ "10": 1, "12": 1 })],
    queries,
    repeats
  );
  expect(afterWrite).toMatchObject({
    matched: 1,
    unproven:
      "1 of its 3 rounds were answered 200 by the kept list's update at both builds, short of the 3 it needs",
    head: { unexpected: 0, unwitnessed: 2 },
    main: { unwitnessed: 0 },
  });
  const keptForm = commentListFormPair(
    "kept",
    [read({ "10": 1 }), read({ "10": 1, "12": 1, "13": 1 })],
    [read({ "10": 1 }), read({ "10": 1 })],
    queries,
    repeats
  );
  expect(keptForm).toMatchObject({ matched: 1, head: { unwitnessed: 1 } });
  // A revalidation is its 304, whatever its statements.
  expect(
    commentListFormPair(
      "revalidate",
      [read(null, 304), read(null, 304)],
      [read(null, 304), read(null, 304)],
      queries,
      repeats
    )
  ).toMatchObject({ matched: 2, unproven: null });
  const summary = commentListSpeedSummary({
    lists: [
      {
        which: "large",
        key: "LWP-1",
        comments: 4000,
        writes: 3,
        stopped: null,
        forms: { "after-write": afterWrite, revalidate: keptForm, kept: keptForm },
      },
    ],
    problems: [],
  });
  expect(summary.problems).toContain(
    "2 of the large list's after-write reads at head took another path than the form's"
  );
  // The probe: a build that keeps the list reads it after a write by the update, one that does not
  // builds it whole.
  for (const [keeps, expected] of [
    [
      { head: true, main: true },
      { head: "update", main: "update" },
    ],
    [
      { head: true, main: false },
      { head: "update", main: "whole" },
    ],
  ] as const) {
    const stand = commentListStandIns(200, { ...keeps });
    try {
      expect(await commentListKept("LWP-7", stand.builds, stand.io, Date.now() + 60_000)).toEqual(
        expected
      );
      expect(stand.writes).toEqual(["LWP-7"]);
    } finally {
      stand.stop();
    }
  }
  // The largest list both builds keep, largest first, naming each larger one passed over.
  const reaches: Record<string, Record<"head" | "main", string | null>> = {
    "LWP-1": { head: "whole", main: "whole" },
    "LWP-2": { head: "update", main: null },
    "LWP-3": { head: "update", main: "update" },
    "LWP-4": { head: "update", main: "update" },
  };
  const candidates = [5000, 4000, 3000, 2000].map((comments, index) => ({
    key: `LWP-${index + 1}`,
    comments,
  }));
  const probed: string[] = [];
  const choice = await chooseKeptList(candidates, async (key) => {
    probed.push(key);
    return reaches[key] as Record<"head" | "main", string | null>;
  });
  expect(probed).toEqual(["LWP-1", "LWP-2", "LWP-3"]);
  expect(choice).toEqual({
    chosen: { key: "LWP-3", comments: 3000 },
    unkept: [
      { key: "LWP-1", comments: 5000, not_kept_at: ["head", "main"] },
      { key: "LWP-2", comments: 4000, not_kept_at: ["main"] },
    ],
  });
  expect(
    commentListSpeedSummary({
      lists: [
        { which: "large", key: "LWP-3", comments: 3000, writes: 0, stopped: null, forms: {} },
      ],
      unkept: choice.unkept,
      problems: [],
    }).problems.slice(0, 2)
  ).toEqual([
    "the list of LWP-1 (5000 comments) is not kept at head and main, so the large-list figure is LWP-3's (3000 comments)",
    "the list of LWP-2 (4000 comments) is not kept at main, so the large-list figure is LWP-3's (3000 comments)",
  ]);
  expect(
    await chooseKeptList(
      candidates.slice(0, 2),
      async (key) => reaches[key] as Record<"head" | "main", string | null>
    )
  ).toMatchObject({ chosen: null });
});

test("G8: the comment-list measurement times nothing unless both builds' boots logged the end of their warm-up of comment lists", () => {
  const line = 'time=2026-12-14T05:00:02Z level=INFO msg="dispatch: warmed comment lists" lists=0';
  expect(commentListUnwarmed({ head: { line }, main: { line } })).toEqual([]);
  expect(commentListUnwarmed({ head: { line }, main: { line: null } })).toEqual([
    "main's boot logged no end of its warm-up of comment lists within 600 s, so nothing was timed",
  ]);
  expect(commentListUnwarmed({ head: { line: null }, main: { line: null } })).toEqual([
    "head's boot logged no end of its warm-up of comment lists within 600 s, so nothing was timed",
    "main's boot logged no end of its warm-up of comment lists within 600 s, so nothing was timed",
  ]);
});

const WATERMARK_SITES = [
  "delivery-resolution",
  "mention-role-wait",
  "mention-claim-refresh",
  "mention-claim-release",
  "mention-queued-claim",
];

test("B1: a watermark drive's holder takes the issue's owner, then its watermark row for update, in one transaction; another row hold takes its row alone", () => {
  expect(rowHoldStatements("watermark-row", ["LW-7"])).toEqual([
    {
      sql: "select pg_advisory_xact_lock(1331121746, hashtext($1::text))",
      args: ["issue:LW-7"],
    },
    { sql: "select 1 from comment_watermarks where issue_key = $1 for update", args: ["LW-7"] },
  ]);
  expect(rowHoldStatements("owner-row", ["LW-7"])).toEqual([
    { sql: "select 1 from issues where key = $1 for no key update", args: ["LW-7"] },
  ]);
  // Every watermark drive is a site of the plan, held on its issue's row, on the auxiliary server.
  for (const id of WATERMARK_SITES) {
    const planned = SITES.find((candidate) => candidate.id === id);
    expect(planned).toMatchObject({ lock: "watermark-row", on: "aux" });
    expect(
      planned?.key({
        session: "s",
        login: "l",
        project: "P",
        otherProject: "Q",
        o: { key: "LW-7" },
      })
    ).toBe("LW-7");
  }
});

test("B2: the head's watermark writer pairs with its write under the owner key it queued on, the base's with its write of the row in the transaction that waited", () => {
  const head = analyze(writeRun({}), "head");
  const base = analyze(
    baselineRun(() => true),
    "baseline"
  );
  for (const id of WATERMARK_SITES) {
    const atHead = head.lock_waits.find((wait) => wait.id === id);
    expect(atHead?.contention).toMatchObject({ verdict: "separate", problems: [] });
    const atBase = base.lock_waits.find((wait) => wait.id === id);
    expect(atBase?.contention).toMatchObject({ verdict: "shared", problems: [] });
  }
  expect(head.failures.filter((line) => WATERMARK_SITES.some((id) => line.includes(id)))).toEqual(
    []
  );
  expect(base.failures).toEqual([]);
});

test("B3: an unmeasured site takes the measured time of the drive most like it in the schedule and stays missing", () => {
  const table = {
    recipe_sha256: "r",
    rows: [
      { id: "delivery-claim", status: "ok", elapsed_s: 120 },
      { id: "delivery-settle", status: "ok", elapsed_s: 140 },
    ],
  };
  const schedule = lockWaitSchedule(
    ["delivery-resolution", "mention-role-wait", "mention-claim-release"],
    table,
    "r"
  );
  const estimated = Object.fromEntries(
    schedule.waves.flatMap((wave) => wave.sites).map((site) => [site.id, site])
  );
  expect(estimated["delivery-resolution"]).toMatchObject({
    estimated_s: 120,
    measured: false,
    estimated_from: "delivery-claim",
  });
  expect(estimated["mention-role-wait"]).toMatchObject({
    estimated_s: 140,
    estimated_from: "delivery-settle",
  });
  // undeliverable-mention is not measured here, so its like takes the default.
  expect(estimated["mention-claim-release"]).toMatchObject({ estimated_s: 900 });
  expect(estimated["mention-claim-release"]).not.toHaveProperty("estimated_from");
  expect(schedule.missing.sort()).toEqual([
    "delivery-resolution",
    "mention-claim-release",
    "mention-role-wait",
  ]);
  expect(lockWaitBudget(schedule, 86400).pass).toBe(false);
});

test("B4: the listener gate answers its held call itself when armed with an answer, and forwards every other call", async () => {
  const seen: string[] = [];
  const listener = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      seen.push(`${request.method} ${new URL(request.url).pathname}`);
      return Response.json({ ok: true });
    },
  });
  const gate = startListenerGate(listener.url.origin);
  try {
    const held = gate.arm("POST", "/v1/messages/send", {
      status: 404,
      body: { error: "kept nothing", code: "role_not_kept" },
    });
    const sent = fetch(`${gate.url}/v1/messages/send`, { method: "POST", body: "{}" });
    await held.arrived;
    await held.open();
    const answer = await sent;
    expect(answer.status).toBe(404);
    expect(await answer.json()).toEqual({ error: "kept nothing", code: "role_not_kept" });
    // The answer was the gate's alone; the next send, unarmed, goes to the listener.
    const next = await fetch(`${gate.url}/v1/messages/send`, { method: "POST", body: "{}" });
    expect(next.status).toBe(200);
    const plain = gate.arm("GET", "/v1/registry/s");
    const lookup = fetch(`${gate.url}/v1/registry/s`);
    await plain.arrived;
    await plain.open();
    expect((await lookup).status).toBe(200);
    expect(seen).toEqual(["POST /v1/messages/send", "GET /v1/registry/s"]);
  } finally {
    gate.stop();
    listener.stop(true);
  }
});

test("B5: a request carries the extra headers it is given beside its credential, as a keyed repeat carries its Idempotency-Key", async () => {
  const got: { key: string | null; bearer: string | null } = { key: null, bearer: null };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      got.key = request.headers.get("idempotency-key");
      got.bearer = request.headers.get("authorization");
      return Response.json({ id: "c" }, { status: 201 });
    },
  });
  try {
    const answer = await call(
      server.url.origin,
      "POST",
      "/api/v1/issues/LW-1/comments",
      { bearer: "token" },
      { body: "x" },
      { "Idempotency-Key": "k-1" }
    );
    expect(answer.status).toBe(201);
    expect(got).toEqual({ key: "k-1", bearer: "Bearer token" });
  } finally {
    server.stop(true);
  }
});

test("R9-1: a site's request goes to the auxiliary server serving when it is sent, the one booted after its setup stopped the first", async () => {
  const dir = join(work, `restart-send-${runs++}`);
  mkdirSync(join(dir, "logs"), { recursive: true });
  // Each boot is a stand-in server that logs each request it answers under its boot's name.
  const standin = join(dir, "standin.ts");
  writeFileSync(
    standin,
    [
      'import { appendFileSync } from "node:fs";',
      "const [name, requests] = process.argv.slice(2);",
      "const server = Bun.serve({",
      '  hostname: "127.0.0.1",',
      "  port: 0,",
      "  fetch(request) {",
      '    const key = request.headers.get("idempotency-key") ?? "-";',
      '    const line = [name, request.method, new URL(request.url).pathname, key].join(" ");',
      '    appendFileSync(requests, line + "\\n");',
      "    return Response.json({ id: name }, { status: 201 });",
      "  },",
      "});",
      'console.log(["listening", server.url.origin, process.pid].join(" "));',
      'process.on("SIGTERM", () => {',
      "  server.stop(true);",
      "  process.exit(0);",
      "});",
      "",
    ].join("\n")
  );
  const script = join(dir, "boot.sh");
  writeFileSync(
    script,
    [
      `echo 'time=2026-12-14T05:00:00Z level=INFO msg="dispatch: transaction evidence threshold" threshold_ms=2500' >"${dir}/logs/$1.log"`,
      `echo 'time=2026-12-14T05:00:01Z level=INFO msg="dispatch: listening" addr=127.0.0.1:9' >>"${dir}/logs/$1.log"`,
      `exec "${process.execPath}" "${standin}" "$1" "${dir}/requests.log"`,
      "",
    ].join("\n")
  );
  // Each read of the auxiliary server's backends shows one it had not shown, so each boot
  // confirms its pool carries the name (confirmCohort).
  let backend = 7000;
  const phase = {
    bootScript: script,
    gate: { url: "http://127.0.0.1:1" },
    model: { url: "http://127.0.0.1:1" },
    plan: { boot_reach_limit_s: 30, poll_ms: 10 },
    watch: async () => [{ pid: backend++ }],
    aux: null,
    natsUrl: "nats://127.0.0.1:1",
    auxStarts: 0,
    url: "http://127.0.0.1:1",
    bearer: { bearer: "token" },
    person: { cookie: "" },
  } as unknown as Parameters<typeof siteEndpoint>[0];
  const planned = SITES.find((candidate) => candidate.id === "mention-queued-claim");
  if (planned === undefined) throw new Error("no mention-queued-claim site");
  const body = { body: "a keyed comment" };
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: { key: "LW-1", queuedKey: "k-1", queuedBody: JSON.stringify(body) },
  };
  await withBootWork(dir, async () => {
    // driveSite makes its caller before the site's setup runs.
    const callRequest = siteCaller(phase, planned, c);
    try {
      const first = await callRequest({
        method: "POST",
        path: "/api/v1/issues/LW-1/comments",
        as: "agent",
        body,
        headers: { "Idempotency-Key": "k-1" },
      });
      expect(first.status).toBe(201);
      // owed-keyed-mention stops the auxiliary server, its drain gives the claim back, and
      // another boots for the keyed repeat.
      await restartAuxServer(phase, async () => {});
      const repeat = await callRequest(planned.request(c));
      expect(repeat.status).toBe(201);
      expect(JSON.parse(repeat.text)).toEqual({ id: "boot-aux-nats-1" });
      expect(readFileSync(join(dir, "requests.log"), "utf8").trim().split("\n")).toEqual([
        "boot-aux-nats-0 POST /api/v1/issues/LW-1/comments k-1",
        "boot-aux-nats-1 POST /api/v1/issues/LW-1/comments k-1",
      ]);
    } finally {
      await phase.aux?.booted.stop();
    }
  });
}, 60_000);

test("R9-2: a parked-lane site's reach is only its intended writer's own statement at the base and its name at the head, and the site keeps the intake server's publisher off", () => {
  const named = (id: string) => {
    const found = SITES.find((candidate) => candidate.id === id);
    if (found === undefined) throw new Error(`no ${id} site`);
    return found;
  };
  const refresh = named("mention-claim-refresh");
  const release = named("mention-claim-release");
  const queued = named("mention-queued-claim");
  // The base's statements as pg_stat_activity shows them, and the head's hold before its
  // transaction (31c9b42d and 444f01fe, api/comment_mention_claims.go, store/hold.go), which the
  // head's writer waits in under its own name.
  const refreshed =
    "\n\t\tupdate comment_deliveries d set claimed_at = now()\n\t\tfrom unnest($1::uuid[], $2::text[], $3::int[], $4::timestamptz[])\n\t\t\tas queued(comment_id, target, attempt, claimed_at)";
  const released =
    "\n\t\tupdate comment_deliveries d set claimed_at = null\n\t\tfrom unnest($1::uuid[], $2::text[], $3::int[], $4::timestamptz[])\n\t\t\tas held(comment_id, target, attempt, claimed_at)";
  const claimed =
    "\n\t\tupdate comment_deliveries set claimed_at = now()\n\t\twhere comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and (claimed_at is null or claimed_at < now() - interval '1 minute')\n\t\treturning claimed_at";
  const hold = "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold";
  // A take-over retry's renewal and an ordinary send's take, which the holder can block too.
  const renewed =
    "\n\t\tupdate comment_deliveries set claimed_at = now()\n\t\twhere comment_id = $1 and target = $2 and attempt = $3 and state = 'pending' and claimed_at = $4\n\t\treturning claimed_at";
  const taken =
    "\n\t\tupdate comment_deliveries set claimed_at = now()\n\t\twhere comment_id = $1 and target = $2 and attempt = $3\n\t\treturning claimed_at";
  const atBase = (site: typeof refresh, query: string) =>
    writerReach(site, { query, application_name: "short-transactions-aux" }, null);
  const atHead = (site: typeof refresh, query: string, application: string) =>
    writerReach(
      site,
      { query, application_name: application },
      { name: writerName(site, "head") ?? "", boot: FIXTURE_BOOT }
    );
  expect(writerName(refresh, "base")).toBeNull();
  expect(atBase(refresh, refreshed)).toBe(true);
  expect(atBase(release, released)).toBe(true);
  expect(atBase(queued, claimed)).toBe(true);
  const names = [
    "dispatch-comment-refresh",
    "dispatch-comment-release",
    "dispatch-comment-claim-queued",
  ];
  for (const [index, site] of [refresh, release, queued].entries()) {
    const name = names[index] ?? "";
    expect(site.writerName).toBe(name);
    expect(atHead(site, hold, `${name}:${FIXTURE_BOOT}:7`)).toBe(true);
    // Another caller of the same hold, unnamed or another writer's, the same writer of another
    // boot, or one with no invocation, is not this site's writer; nor is the base's statement or
    // the hold without a name at the base.
    for (const other of [
      "short-transactions-aux",
      ...names.filter((_, at) => at !== index).map((one) => `${one}:${FIXTURE_BOOT}:7`),
      `${name}:b-other:7`,
      `${name}:${FIXTURE_BOOT}`,
      name,
    ])
      expect(atHead(site, hold, other)).toBe(false);
    expect(atBase(site, hold)).toBe(false);
    for (const other of [renewed, taken, "commit"]) expect(atBase(site, other)).toBe(false);
  }
  expect(atHead(refresh, refreshed, "short-transactions-aux")).toBe(false);
  expect(atBase(refresh, released)).toBe(false);
  expect(atBase(release, refreshed)).toBe(false);
  expect(atBase(refresh, claimed)).toBe(false);
  // A site that names no statement takes any blocked backend at the base, and at the head only
  // its writer's test-hook name.
  const resolution = named("delivery-resolution");
  expect(atBase(resolution, "commit")).toBe(true);
  expect(atHead(resolution, hold, `dispatch-comment-resolution:${FIXTURE_BOOT}:7`)).toBe(true);
  expect(atHead(resolution, hold, "short-transactions-aux")).toBe(false);
  // Every watermark site pairs with its own delivery to the site's listener session.
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: { comment: "c-a", queuedComment: "c-q", listenerSession: "ls" },
  };
  expect(WATERMARK_SITES.map((id) => named(id).delivery?.(c))).toEqual([
    { comment_id: "c-a", target: "session:ls" },
    { comment_id: "c-a", target: "session:ls" },
    { comment_id: "c-q", target: "session:ls" },
    { comment_id: "c-q", target: "session:ls" },
    { comment_id: "c-q", target: "session:ls" },
  ]);
  // No publisher may run beside a parked lane, so no intake site shares its wave.
  const schedule = lockWaitSchedule(["mention-claim-refresh", "mention-queued-claim"]);
  for (const lane of schedule.waves.flatMap((wave) => wave.sites))
    expect(lane.resources).toContain("intake/durables");
});

test("R9-3: a watermark row wait pairs only with its own backend's write of the site's delivery; a missing write, another backend's, or an earlier other write leaves the drive without a verdict", () => {
  const planned = site("mention-claim-refresh");
  const tx = (pid: number, vxid: string, from: number): Tx => ({
    pid,
    vxid,
    from,
    to: from + 9 * S,
    query: "update comment_deliveries d set claimed_at = now() from unnest($1::uuid[])",
  });
  const w1 = tx(901, "9/1", LOAD_END + 1.5 * S);
  const w2 = tx(902, "9/2", LOAD_END + 1.6 * S);
  const record = (waiters: Tx[], pairing: "separate" | "shared") =>
    structuredClone(wait(planned, waiters, "blocked waiter", pairing)) as unknown as WaitRecord;
  const verdict = (one: WaitRecord) => {
    const judged = contentionVerdict(one);
    return {
      verdict: judged.verdict,
      pairs: judged.pairs.map((pair) => `${pair.pid} ${pair.request_vxid} ${pair.write_vxid}`),
      problems: judged.problems,
    };
  };
  // The base's form, one writer: its wait and its writes in one transaction.
  expect(verdict(record([w1], "shared"))).toEqual({
    verdict: "shared",
    pairs: ["901 9/1 9/1"],
    problems: [],
  });
  // Two writers whose protected writes came in the other order: each pairs with its own
  // backend's, and the second writer's write of the delivery first shows another writer reached it.
  const reordered = record([w1, w2], "shared");
  const swap = <T extends { at_us: number }>(rows: T[]) => {
    const [first, second] = rows;
    if (first === undefined || second === undefined) throw new Error("two rows");
    [first.at_us, second.at_us] = [second.at_us, first.at_us];
    rows.reverse();
  };
  swap(reordered.row_lock?.rows ?? []);
  swap(reordered.delivery_rows?.rows ?? []);
  expect(verdict(reordered)).toEqual({
    verdict: null,
    pairs: ["901 9/1 9/1", "902 9/2 9/2"],
    problems: [
      "pid 902 wrote the delivery before the call of the transactionid request of pid 901 (9/1) did, so another writer reached it",
    ],
  });
  // A writer whose protected writes are missing pairs with no other's.
  const missing = record([w1, w2], "shared");
  for (const kept of [missing.row_lock, missing.delivery_rows])
    if (kept) kept.rows = kept.rows.filter((row) => row.pid !== 901);
  expect(verdict(missing)).toEqual({
    verdict: null,
    pairs: ["902 9/2 9/2"],
    problems: [
      "the transactionid request of pid 901 (9/1) has no write of the watermark row and of its delivery in one transaction of its own backend",
    ],
  });
  // A write of the watermark row in a transaction that wrote no delivery of the site's (another
  // comment's write raises the same row) is no call's.
  const noDelivery = record([w1], "shared");
  if (noDelivery.delivery_rows) noDelivery.delivery_rows.rows = [];
  expect(verdict(noDelivery)).toEqual({
    verdict: null,
    pairs: [],
    problems: [
      "the transactionid request of pid 901 (9/1) has no write of the watermark row and of its delivery in one transaction of its own backend",
    ],
  });
  // The head's form: a wait for the owner before the transaction, its backend's own write after.
  expect(verdict(record([w1], "separate"))).toEqual({
    verdict: "separate",
    pairs: ["901 9/1 9/11"],
    problems: [],
  });
  // Another backend's write of the delivery is never the waiting call's: each writer waits and
  // writes on one session (watermarkVerdict), so one other backend's write, two, or a write under
  // the owner's key that is not of the delivery pair with nothing.
  const other = (pid: number, at: number) => ({
    at_us: at,
    pid,
    backend_start_us: BACKEND_START,
    vxid: `${pid}/1`,
    relation: "comment_deliveries",
    operation: "UPDATE",
    row: { comment_id: "c-1", target: "session:s" },
  });
  const unpaired = (name: string) =>
    `the advisory request of pid 901 (9/1) has no write of its delivery on its own backend in a later transaction carrying ${name}:${FIXTURE_BOOT}:901`;
  for (const [id, name] of [
    ["delivery-resolution", "dispatch-comment-resolution"],
    ["mention-claim-refresh", "dispatch-comment-refresh"],
  ] as const) {
    for (const rows of [
      [other(903, w1.to + 0.1 * S)],
      [other(903, w1.to + 0.1 * S), other(904, w1.to + 0.2 * S)],
    ]) {
      const moved = structuredClone(
        wait(site(id), [w1], "blocked waiter", "separate")
      ) as unknown as WaitRecord;
      if (moved.delivery_rows) moved.delivery_rows.rows = rows;
      expect(verdict(moved)).toEqual({ verdict: null, pairs: [], problems: [unpaired(name)] });
    }
  }
  const unrelated = record([w1], "separate");
  if (unrelated.delivery_rows) unrelated.delivery_rows.rows = [];
  if (unrelated.contention)
    unrelated.contention.writes = [
      {
        at_us: w1.to + 0.1 * S,
        pid: 905,
        backend_start_us: BACKEND_START,
        vxid: "905/1",
        relation: "comment_deliveries",
        operation: "UPDATE",
        advisory: [[1, 2, 1]],
      },
    ];
  expect(verdict(unrelated)).toMatchObject({
    verdict: null,
    problems: [unpaired("dispatch-comment-refresh")],
  });
  // The intended writer the drive saw reach the site must be its writer and among the paired
  // calls; one no poll saw cannot be placed after its probe's park either (parkedProblems).
  const elsewhere = record([w1], "separate");
  if (elsewhere.reached)
    elsewhere.reached.by = {
      pid: 950,
      backend_start_us: BACKEND_START,
      vxid: "95/1",
      query: "x",
      application_name: "",
    };
  expect(verdict(elsewhere)).toMatchObject({
    verdict: null,
    problems: [
      "its intended writer, pid 950, is among no waiters seen, so whether it came after its probe's send parked is unknown",
      `the reach, pid 950, carried no name, not its writer's name, dispatch-comment-refresh, of boot ${FIXTURE_BOOT}`,
      "the intended writer that reached the site, pid 950, has no protected write paired",
    ],
  });
});

test("R10-1: a parked mention's site records its outbox publisher hold kept through every renewal and its release, and fails where one found it lost or lapsed", async () => {
  // The duty_holds row as the recipe's statements find it: each renewal's and the release's
  // reading of whether the row was still the recipe's and live, or no row at all.
  const drive = async (renewal: { live: boolean }[], release: { live: boolean }[]) => {
    const stage = (async (strings: TemplateStringsArray) => {
      const text = strings.join("$");
      if (text.includes("insert into duty_holds")) return [{ holder: "h" }];
      if (text.includes("with before as")) return renewal;
      if (text.includes("delete from duty_holds")) return release;
      throw new Error(`unexpected statement: ${text}`);
    }) as unknown as Parameters<typeof holdOutboxPublisher>[0];
    const record: Parameters<typeof holdOutboxPublisher>[2] & { failures: string[] } = {
      failures: [],
    };
    const cleanups: (() => void | Promise<void>)[] = [];
    await holdOutboxPublisher(stage, { reach_limit_s: 1, poll_ms: 10 }, record, cleanups);
    await Bun.sleep(1150);
    await runSiteCleanups(record, cleanups);
    return record;
  };
  const live = [{ live: true }];
  const lapsed = [{ live: false }];
  const [kept, renewalLapsed, renewalLost, releaseLost] = await Promise.all([
    drive(live, live),
    drive(lapsed, live),
    drive([], live),
    drive(live, []),
  ]);
  expect(kept.failures).toEqual([]);
  expect(kept.publisher_hold).toMatchObject({ kept: true });
  expect(kept.publisher_hold?.renewals).toBeGreaterThanOrEqual(1);
  expect(kept.publisher_hold?.released_us).toBeGreaterThan(kept.publisher_hold?.taken_us ?? 0);
  const lost =
    "site cleanup failed: the recipe's outbox publisher hold was lost or lapsed before its site ended, so an event may have been published";
  for (const failed of [renewalLapsed, renewalLost, releaseLost]) {
    expect(failed.failures).toEqual([lost]);
    expect(failed.publisher_hold?.kept).toBe(false);
  }
});

test("R10-2: each parked-lane site runs on the auxiliary server with NATS, so its copy rule waits, and only the keyed repeat's names the delivery sweep as its competitor", () => {
  const parked = SITES.filter((candidate) =>
    ["mention-claim-refresh", "mention-claim-release", "mention-queued-claim"].includes(
      candidate.id
    )
  );
  expect(parked.map((candidate) => [candidate.id, candidate.on, candidate.nats])).toEqual([
    ["mention-claim-refresh", "aux", true],
    ["mention-claim-release", "aux", true],
    ["mention-queued-claim", "aux", true],
  ]);
  expect(
    SITES.filter((candidate) => candidate.competitor !== undefined).map((candidate) => candidate.id)
  ).toEqual(["mention-queued-claim"]);
});

test("R10-3: the keyed repeat's wait has a verdict only where its writer reached the site while its request was in flight and before the delivery sweep could take its attempt, and never from another backend's write alone", () => {
  const planned = site("mention-queued-claim");
  const w1: Tx = {
    pid: 901,
    vxid: "9/1",
    from: LOAD_END + 1.5 * S,
    to: LOAD_END + 10.5 * S,
    query: "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold",
  };
  const record = () =>
    structuredClone(wait(planned, [w1], "blocked waiter", "separate")) as unknown as WaitRecord;
  const verdict = (one: WaitRecord) => {
    const judged = contentionVerdict(one);
    return {
      verdict: judged.verdict,
      pairs: judged.pairs.map((pair) => `${pair.pid} ${pair.request_vxid} ${pair.write_vxid}`),
      problems: judged.problems,
    };
  };
  // Its writer reached the site in flight, a minute before the sweep could take the attempt.
  expect(verdict(record())).toEqual({ verdict: "separate", pairs: ["901 9/1 9/11"], problems: [] });
  const sweep = "the delivery sweep (api.resumeOwedDeliveries, in the maintenance pass)";
  // Its delivery's write, at w1.to + 0.04 s, past the margin before an attempt created 56 s
  // before it may be taken.
  const lateWrite = record();
  const written = w1.to + 0.04 * S;
  if (lateWrite.owed_attempt) lateWrite.owed_attempt.created_us = written - 56 * S;
  expect(verdict(lateWrite)).toEqual({
    verdict: null,
    pairs: ["901 9/1 9/11"],
    problems: [
      `pid 901 wrote its delivery at ${isoOf(written)}, less than ${SWEEP_ELIGIBILITY_MARGIN_S} s before ${sweep} may take its attempt from ${isoOf(written + 4 * S)} (created ${isoOf(written - 56 * S)}, plus a 60 s claim lapse from the code's default)`,
    ],
  });
  // The run's own lapse decides: 120 s leaves that write well before the sweep's turn.
  const setting = record();
  if (setting.owed_attempt)
    setting.owed_attempt = { created_us: written - 56 * S, lapse_s: 120, lapse_from: "setting" };
  expect(verdict(setting).verdict).toBe("separate");
  // The poll first saw its writer past the margin, though its writes stand earlier.
  const lateReach = record();
  const seen = lateReach.waiters[0];
  if (seen && lateReach.owed_attempt) {
    seen.first_us = lateReach.owed_attempt.created_us + 56 * S;
  }
  expect(verdict(lateReach).problems).toEqual([
    expect.stringMatching(
      /^its intended writer reached the site at .*, less than 5 s before the delivery sweep .* may take its attempt from /
    ),
  ]);
  // A writer seen before the keyed request was sent is not that request's.
  const early = record();
  if (early.reached && early.answer) early.reached.t_us = early.answer.sent_us - 1;
  expect(verdict(early)).toMatchObject({
    verdict: null,
    problems: [
      `its intended writer was not seen reaching the site while its request was in flight, so the waiting call cannot be told from ${sweep}`,
    ],
  });
  const unread = record();
  unread.owed_attempt = null;
  expect(verdict(unread)).toMatchObject({
    verdict: null,
    problems: [
      `its drive recorded no attempt of its delivery, so when ${sweep} could take it is unknown`,
    ],
  });
  // Another backend's write of the delivery, which might be the sweep's, is no evidence here, as
  // on any comment-list site (R9-3).
  const other = record();
  if (other.delivery_rows)
    other.delivery_rows.rows = [
      {
        at_us: w1.to + 0.1 * S,
        pid: 903,
        backend_start_us: BACKEND_START,
        vxid: "903/1",
        relation: "comment_deliveries",
        operation: "UPDATE",
        row: { comment_id: "c-1", target: "session:s" },
      },
    ];
  expect(verdict(other)).toEqual({
    verdict: null,
    pairs: [],
    problems: [
      `the advisory request of pid 901 (9/1) has no write of its delivery on its own backend in a later transaction carrying dispatch-comment-claim-queued:${FIXTURE_BOOT}:901`,
      "the intended writer that reached the site, pid 901, has no protected write paired",
    ],
  });
});

test("R11a-1: a parked mention's tripwire takes only its probe's own send, by its session and the mention's idempotency key, and forwards every other send untouched", async () => {
  const forwarded: string[] = [];
  const listener = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      forwarded.push(await request.text());
      return Response.json({ id: "env-1" });
    },
  });
  const gate = startListenerGate(`http://127.0.0.1:${listener.port}`);
  try {
    const tripwire = gate.arm("POST", "/v1/messages/send", undefined, (body) =>
      probeSend(body, "c-probe", "s-probe")
    );
    let tripped = false;
    void tripwire.arrived.then(() => {
      tripped = true;
      void tripwire.open();
    });
    // Both builds' send body: the target session and the mention's key, comment:target:mode.
    const sendBody = (session: string, comment: string) =>
      JSON.stringify({
        source: "dispatch",
        message: "a mention",
        idempotency_key: `${comment}:session:${session}:btw`,
        target_session: session,
      });
    const post = (body: string) =>
      fetch(`${gate.url}/v1/messages/send`, {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body,
      });
    // A sweep's send of an earlier site's attempt, and of an earlier probe of the same site's
    // session, reach the listener as if no gate were armed.
    for (const unrelated of [sendBody("s-old", "c-old"), sendBody("s-probe", "c-earlier")]) {
      const answer = await post(unrelated);
      expect(answer.status).toBe(200);
      expect(tripped).toBe(false);
    }
    expect(forwarded).toHaveLength(2);
    // The probe's own send trips it, and still goes on to the listener once opened.
    const probe = await post(sendBody("s-probe", "c-probe"));
    expect(probe.status).toBe(200);
    expect(tripped).toBe(true);
    expect(forwarded).toHaveLength(3);
  } finally {
    gate.stop();
    listener.stop(true);
  }
  // A body that names the probe's comment for another session, or is no JSON, is not its send.
  expect(
    probeSend(
      JSON.stringify({ target_session: "s-other", idempotency_key: "c-probe:session:s-other:btw" }),
      "c-probe",
      "s-probe"
    )
  ).toBe(false);
  expect(probeSend("not json", "c-probe", "s-probe")).toBe(false);
});

test("R11a-2: a parked probe is witnessed only by three copy-rule reads with no other pending attempt to read it, its attempt pending and claimed", () => {
  const read = (change: Partial<ParkedRead> = {}): ParkedRead => ({
    others: 0,
    calls: 13,
    pending: true,
    claimed: true,
    ...change,
  });
  expect(parkedState(read(), 10)).toBe("parked");
  expect(parkedState(read({ calls: 12 }), 10)).toBe("waiting");
  expect(parkedState(read({ claimed: false }), 10)).toBe("waiting");
  // A second parked copy reads the same copy rule, so the calls are not the probe's.
  expect(parkedState(read({ others: 1 }), 10)).toEqual({
    problem:
      "1 other pending mention attempt could read the copy rule, so its calls are not the probe's alone",
  });
  expect(parkedState(read({ pending: false }), 10)).toEqual({
    problem: "the probe's attempt is no longer pending",
  });
});

test("R11a-3: a parked-lane drive has a verdict only where its intended writer came after its probe's send was seen parked, with no other pending attempt at the hold", () => {
  const planned = site("mention-claim-refresh");
  const w1: Tx = {
    pid: 901,
    vxid: "9/1",
    from: LOAD_END + 1.5 * S,
    to: LOAD_END + 10.5 * S,
    query: "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold",
  };
  const record = () => {
    const one = structuredClone(
      wait(planned, [w1], "blocked waiter", "separate")
    ) as unknown as WaitRecord;
    if (one.reached)
      one.reached.by = {
        pid: 901,
        backend_start_us: BACKEND_START,
        vxid: "9/1",
        query: w1.query,
        application_name: `dispatch-comment-refresh:${FIXTURE_BOOT}:901`,
      };
    return one;
  };
  const verdict = (one: WaitRecord) => {
    const judged = contentionVerdict(one);
    return { verdict: judged.verdict, problems: judged.problems };
  };
  expect(verdict(record())).toEqual({ verdict: "separate", problems: [] });
  // The probe's first send still starting when the holder took the lock: its owner wait was
  // seen before the park was.
  const early = record();
  if (early.parked) early.parked.witness_us = w1.from + 1;
  expect(verdict(early)).toEqual({
    verdict: null,
    problems: [
      `its intended writer was first seen at ${isoOf(w1.from)}, before its probe's send was seen parked at ${isoOf(w1.from + 1)}, so the reach may be that send's first try`,
    ],
  });
  const crowded = record();
  if (crowded.parked) crowded.parked.others_at_hold = 1;
  expect(verdict(crowded)).toEqual({
    verdict: null,
    problems: [
      "1 other pending mention attempts stood at the hold, so another lane could reach the site in the probe's place",
    ],
  });
  const unwitnessed = record();
  unwitnessed.parked = null;
  expect(verdict(unwitnessed)).toEqual({
    verdict: null,
    problems: [
      "its drive recorded no witness that its probe's send parked, so its reach may be that send's first try",
    ],
  });
});

test("R11b-1: a stopped auxiliary server's copy-rule read that ends after the settle is drained before the baseline, so it never counts toward the probe", async () => {
  // The stopped server's backend 77 was in a copy-rule read when its process exited: it ends that
  // read 150 ms later, when pg_stat_statements counts the call, and only then goes.
  let calls = 10;
  let standing = true;
  setTimeout(() => {
    calls += 1;
    standing = false;
  }, 150);
  const drain = await drainRetired(
    async () => (standing ? [77] : []),
    async () => {},
    { drain_ms: 2000, terminate_ms: 500, poll_ms: 10 }
  );
  expect(drain).toMatchObject({ drained: true, terminated: [] });
  expect(drain.drain_ms).toBeGreaterThanOrEqual(140);
  // The setup takes its baseline once the drain is done, and the probe's first try and one
  // parked retry come after.
  const before = calls;
  await Bun.sleep(200);
  calls += 2;
  const read = { others: 0, pending: true, claimed: true };
  expect(parkedState({ ...read, calls }, before)).toBe("waiting");
  calls += 1;
  expect(parkedState({ ...read, calls }, before)).toBe("parked");
});

test("R11b-2: a stopped server's backend left past the drain is terminated, and one that survives that leaves the parked drive without a verdict", async () => {
  let killed = false;
  const terminatedThenGone = await drainRetired(
    async () => (killed ? [] : [78]),
    async (pids) => {
      expect(pids).toEqual([78]);
      killed = true;
    },
    { drain_ms: 50, terminate_ms: 500, poll_ms: 10 }
  );
  expect(terminatedThenGone).toMatchObject({ drained: true, terminated: [78] });
  const survives = await drainRetired(
    async () => [79],
    async () => {},
    { drain_ms: 30, terminate_ms: 30, poll_ms: 10 }
  );
  expect(survives).toMatchObject({ drained: false, terminated: [79] });
  const record = structuredClone(
    wait(site("mention-claim-refresh"), [], "blocked waiter", "separate")
  ) as unknown as WaitRecord;
  record.retired = (record.retired ?? []).map((one) =>
    one.application === "short-transactions-aux" ? { ...one, ...survives } : one
  );
  expect(contentionVerdict(record).problems).toContain(
    `the stopped short-transactions-aux backends did not all end within ${survives.drain_ms} ms, though 1 were terminated, so a copy-rule read of theirs may count among the probe's`
  );
  expect(contentionVerdict(record).verdict).toBeNull();
});

/**
 * cohortStandIn is a boot script whose server starts one backend of its pool, named by the
 * PGAPPNAME pair it is booted with: the backend outlives the server's exit by 400 ms, as a
 * PostgreSQL backend ends a statement after its client has gone, and only then appends its
 * application to the calls file, as pg_stat_statements counts a call when the statement ends. Its
 * watch answers the backends still standing by name and its stage terminates one by pid, as the
 * phase's connections read pg_stat_activity and call pg_terminate_backend.
 */
function cohortStandIn(dir: string) {
  mkdirSync(join(dir, "logs"), { recursive: true });
  const calls = join(dir, "calls.log");
  writeFileSync(calls, "");
  const backend = join(dir, "backend.ts");
  writeFileSync(
    backend,
    [
      'import { appendFileSync } from "node:fs";',
      "const [server, calls, app] = process.argv.slice(2);",
      "const timer = setInterval(() => {",
      "  try {",
      "    process.kill(Number(server), 0);",
      "  } catch {",
      "    clearInterval(timer);",
      "    setTimeout(() => {",
      '      appendFileSync(calls, app + "\\n");',
      "      process.exit(0);",
      "    }, 400);",
      "  }",
      "}, 20);",
      "",
    ].join("\n")
  );
  const standin = join(dir, "standin.ts");
  writeFileSync(
    standin,
    [
      'import { mkdirSync, writeFileSync } from "node:fs";',
      'import { join } from "node:path";',
      "const [name, app, dir, backend, calls] = process.argv.slice(2);",
      "const child = Bun.spawn([process.execPath, backend, String(process.pid), calls, app], {",
      '  stdio: ["ignore", "ignore", "ignore"],',
      "});",
      "child.unref();",
      'mkdirSync(join(dir, "backends", app), { recursive: true });',
      'writeFileSync(join(dir, "backends", app, String(child.pid)), "");',
      "const server = Bun.serve({",
      '  hostname: "127.0.0.1",',
      "  port: 0,",
      "  fetch: () => Response.json({ id: name }, { status: 201 }),",
      "});",
      'console.log(["listening", server.url.origin, process.pid].join(" "));',
      'process.on("SIGTERM", () => {',
      "  server.stop(true);",
      "  process.exit(0);",
      "});",
      "",
    ].join("\n")
  );
  const script = join(dir, "boot.sh");
  writeFileSync(
    script,
    [
      'app=""',
      'for pair in "$@"; do case "$pair" in PGAPPNAME=*) app="$(printf %s "$pair" | cut -d= -f2-)" ;; esac; done',
      `echo 'time=2026-12-14T05:00:00Z level=INFO msg="dispatch: transaction evidence threshold" threshold_ms=2500' >"${dir}/logs/$1.log"`,
      `echo 'time=2026-12-14T05:00:01Z level=INFO msg="dispatch: listening" addr=127.0.0.1:9' >>"${dir}/logs/$1.log"`,
      `exec "${process.execPath}" "${standin}" "$1" "$app" "${dir}" "${backend}" "${calls}"`,
      "",
    ].join("\n")
  );
  const alive = (pid: number): boolean => {
    try {
      process.kill(pid, 0);
      return true;
    } catch {
      return false;
    }
  };
  const watch = async (strings: TemplateStringsArray, ...values: unknown[]) => {
    const text = strings.join("$");
    if (!text.includes("from pg_stat_activity")) throw new Error(`unexpected read: ${text}`);
    const application = String(values[0]);
    const named = join(dir, "backends", application);
    if (!existsSync(named)) return [];
    return readdirSync(named)
      .map(Number)
      .filter(alive)
      .map((pid) => ({ pid, start_us: String(pid), application_name: application }));
  };
  const stage = async (strings: TemplateStringsArray, ...values: unknown[]) => {
    if (!strings.join("$").includes("pg_terminate_backend"))
      throw new Error("unexpected statement");
    process.kill(Number(values[0]), "SIGKILL");
    return [{ pg_terminate_backend: true }];
  };
  standInDirs.add(dir);
  return {
    script,
    watch,
    stage,
    counted: () => readFileSync(calls, "utf8").split("\n").filter(Boolean),
    end: () => endProcessesOf(dir),
  };
}

/** Every stand-in's directory, whose processes the file's end kills if a case left any. */
const standInDirs = new Set<string>();

/** The pid of each live process whose command line names a file of dir. */
function processesOf(dir: string): number[] {
  return readdirSync("/proc")
    .filter((name) => /^\d+$/.test(name))
    .flatMap((name) => {
      try {
        const args = readFileSync(`/proc/${name}/cmdline`, "utf8").split("\0");
        return args.some((arg) => arg.startsWith(`${dir}/`)) ? [Number(name)] : [];
      } catch {
        return [];
      }
    });
}

/**
 * endProcessesOf kills every process of dir's stand-in, its server and the backend that outlives
 * it, by their command lines, so it finds them after a case failed or timed out and after its
 * directory is gone, and answers those still alive after 5 s.
 */
async function endProcessesOf(dir: string): Promise<number[]> {
  for (let tries = 0; tries < 100; tries++) {
    const live = processesOf(dir);
    if (live.length === 0) return [];
    for (const pid of live) {
      try {
        process.kill(pid, "SIGKILL");
      } catch {}
    }
    await Bun.sleep(50);
  }
  return processesOf(dir);
}

afterAll(async () => {
  for (const dir of standInDirs) await endProcessesOf(dir);
});

test("R11c-1: the auxiliary stop and the intake's retirement drain their stopped backends, so a copy-rule read one ends after its stop lands before the baseline", async () => {
  const dir = join(work, `cohort-retire-${runs++}`);
  const standIn = cohortStandIn(dir);
  const phase = {
    bootScript: standIn.script,
    gate: { url: "http://127.0.0.1:1" },
    model: { url: "http://127.0.0.1:1" },
    plan: { boot_reach_limit_s: 30, poll_ms: 10 },
    watch: standIn.watch,
    stage: standIn.stage,
    aux: null,
    intake: null,
    natsUrl: "nats://127.0.0.1:1",
    auxStarts: 0,
  } as unknown as Parameters<typeof siteEndpoint>[0];
  const planned = SITES.find((candidate) => candidate.id === "mention-queued-claim");
  if (planned === undefined) throw new Error("no mention-queued-claim site");
  const c = { session: "s", login: "l", project: "P", otherProject: "Q", o: {} };
  const record: { retired?: WaitRecord["retired"] } = {};
  let survivors: number[] = [];
  await withBootWork(dir, async () => {
    try {
      // The intake runs with its own name; the parked setup stops it first.
      const booted = bootServer(
        standIn.script,
        "boot-intake-0",
        { PGAPPNAME: "short-transactions-intake" },
        30
      );
      expect((await booted.answer).status).toBe(200);
      phase.intake = {
        booted,
        stopGitHub: () => {},
        restoreSettings: async () => {},
      } as unknown as typeof phase.intake;
      await retireIntake(phase, record);
      expect(standIn.counted()).toEqual(["short-transactions-intake"]);
      // The auxiliary server, booted with NATS, is stopped and drained before whileStopped,
      // where the parked setup settles and then takes its baseline.
      await siteEndpoint(phase, planned, c);
      let atBaseline: string[] = [];
      await restartAuxServer(
        phase,
        async () => {
          atBaseline = standIn.counted();
        },
        record
      );
      expect(atBaseline).toEqual(["short-transactions-intake", "short-transactions-aux"]);
    } finally {
      await phase.aux?.booted.stop();
      survivors = await standIn.end();
    }
  });
  expect(survivors).toEqual([]);
  expect(
    record.retired?.map((one) => [one.application, one.cohort.length, one.terminated, one.drained])
  ).toEqual([
    ["short-transactions-intake", 1, [], true],
    ["short-transactions-abandoned", 0, [], true],
    ["short-transactions-window", 0, [], true],
    ["short-transactions-aux", 1, [], true],
  ]);
}, 60_000);

test("R11c-2: a drain that does not finish ends the setup at once with its evidence, and a parked hold whose contention drive passed still answers for it", async () => {
  // A backend that neither ends nor goes when terminated; the drain runs its real bounds, 10 s
  // and then 5 s after the termination.
  const phase = {
    plan: { poll_ms: 10 },
    watch: async () => [{ pid: 91, start_us: "91", application_name: AUX_APPLICATION }],
    stage: async () => [{ pg_terminate_backend: true }],
    aux: {
      booted: { stop: async () => {} },
      nats: true,
      specRoots: "",
      cohort: { application: AUX_APPLICATION, backends: new Map(), missed: 0 },
    },
  } as unknown as Parameters<typeof restartAuxServer>[0];
  const record: { retired?: WaitRecord["retired"] } = {};
  let stoppedStepRan = false;
  const failed = await restartAuxServer(
    phase,
    async () => {
      stoppedStepRan = true;
    },
    record
  ).then(
    () => "restarted",
    (error: Error) => error.message
  );
  expect(failed).toMatch(
    /^the stopped short-transactions-aux backends did not all end within \d+ ms, though 1 were terminated, so a copy-rule read of theirs could count after the baseline$/
  );
  expect(stoppedStepRan).toBe(false);
  expect(record.retired).toMatchObject([
    { application: "short-transactions-aux", cohort: [91], terminated: [91], drained: false },
  ]);
  // mention-claim-release's hold carries a contention drive, whose verdict stands for the hold's:
  // its hold's failed drain is still refused.
  const hold = structuredClone(
    wait(site("mention-claim-release"), [], "blocked waiter", "separate")
  ) as unknown as WaitRecord;
  expect(hold.contention_drive).not.toBeNull();
  const plan = inputs.lock_waits as unknown as Parameters<typeof waitProblems>[1];
  const before = waitProblems(hold, plan);
  hold.retired = (hold.retired ?? []).map((one) =>
    one.application === "short-transactions-aux"
      ? { ...one, terminated: [91], drained: false, drain_ms: 15000 }
      : one
  );
  expect(waitProblems(hold, plan)).toEqual([
    ...before,
    "the stopped short-transactions-aux backends did not all end within 15000 ms, though 1 were terminated, so a copy-rule read of theirs may count among the probe's",
  ]);
}, 30_000);

test("R11c-3: a boot whose pool shows no outbox LISTEN connection of its own by its name fails", async () => {
  // A pool that took another name shows only the stopped server's backend, or none.
  const watch = (async () => [{ pid: 41 }]) as unknown as Parameters<typeof confirmCohort>[0];
  const failed = await confirmCohort(watch, "short-transactions-aux", 10, [41], 50).then(
    () => "confirmed",
    (error: Error) => error.message
  );
  expect(failed).toBe(
    "the boot listened with no outbox LISTEN connection of its own named short-transactions-aux within 50 ms, so its pool did not take that name and a drain could not see it"
  );
  expect(await confirmCohort(watch, "short-transactions-aux", 10, [], 50)).toEqual([41]);
});

test("R11d-1: the measured server boots with NATS off, a run that sets BASELINE_NATS_URL is refused, and the phase admits no site where the server reports NATS", async () => {
  const body = `
set -euo pipefail
st_refuse() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 2; }
baseline_boot() { printf 'boot nats=[%s]\\n' "\${BASELINE_NATS_URL:-}"; baseline_boot_pid=1; baseline_boot_url=u; }
st_conninfo=x st_work=/tmp st_deployment=d st_tokens_per_minute=1 baseline_binary=b baseline_database_url=d
st_server_inputs commit "" 1 2
printf 'inputs nats=[%s]\\n' "$BASELINE_NATS_URL"
BASELINE_NATS_URL=nats://127.0.0.1:9
st_reboot reboot
`;
  const clear = recipeShell(["st_server_inputs", "st_reboot"], body, [], {});
  expect(clear.exitCode).toBe(0);
  expect(clear.stdout.toString()).toBe("inputs nats=[]\nboot nats=[]\n");
  const inherited = recipeShell(["st_server_inputs", "st_reboot"], body, [], {
    BASELINE_NATS_URL: "nats://127.0.0.1:4222",
  });
  expect(inherited.exitCode).toBe(2);
  expect(inherited.stderr.toString()).toBe(
    "short-transactions.sh: BASELINE_NATS_URL is set, but the measured server runs with NATS off: the recipe starts NATS for its second boots alone\n"
  );
  // The server's own report, as both builds' /healthz gives it: nats null and outbox_publisher
  // false with NATS disabled.
  let report: unknown = { ok: true, nats: null, outbox_publisher: false };
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => Response.json(report),
  });
  try {
    const url = `http://127.0.0.1:${server.port}`;
    const off: Parameters<typeof admitMeasuredServer>[2] = { failures: [] };
    expect(await admitMeasuredServer(url, { bearer: "t" }, off)).toBe(true);
    expect(off).toMatchObject({
      failures: [],
      measured_server: { status: 200, nats: null, outbox_publisher: false },
    });
    for (const [given, nats, publisher] of [
      [{ nats: true, outbox_publisher: false }, "true", "false"],
      [{ nats: false, outbox_publisher: true }, "false", "true"],
      [{ ok: true }, '"absent"', '"absent"'],
    ] as const) {
      report = given;
      const on: Parameters<typeof admitMeasuredServer>[2] = { failures: [] };
      expect(await admitMeasuredServer(url, { bearer: "t" }, on)).toBe(false);
      expect(on.failures).toEqual([
        `the measured server's /healthz (200) reports nats ${nats} and outbox_publisher ${publisher}, not null and false: it runs NATS, so its outbox or its sends can read the copy rule outside the boots a parked lane drains`,
      ]);
    }
  } finally {
    server.stop(true);
  }
});

test("R11d-2: a copy-rule boot whose LISTEN connection carries another name, as a DSN's application_name gives it over PGAPPNAME, fails at its boot and is stopped", async () => {
  // pg_stat_activity as the boot's backends show it: its outbox's LISTEN connection under the
  // name the DSN set, read by the same filters the recipe's reads send.
  const backends = [
    { pid: 61, app: "other", query: "listen dispatch_events; listen dispatch_duty_holds" },
  ];
  const watch = (async (strings: TemplateStringsArray, ...values: unknown[]) => {
    const text = strings.join("$");
    const named = text.includes("application_name =");
    const listening = text.includes("query ~*");
    const ping = values[named ? 2 : 1];
    return backends
      .filter(({ app }) => !named || app === values[0])
      .filter(
        ({ query }) => !listening || /\blisten\s+dispatch_events\b/i.test(query) || query === ping
      )
      .map(({ pid }) => ({ pid }));
  }) as unknown as Parameters<typeof confirmCohort>[0];
  const dir = join(work, `misnamed-aux-${runs++}`);
  const standIn = cohortStandIn(dir);
  const phase = {
    bootScript: standIn.script,
    gate: { url: "http://127.0.0.1:1" },
    model: { url: "http://127.0.0.1:1" },
    plan: { boot_reach_limit_s: 30, poll_ms: 10 },
    watch,
    aux: null,
    natsUrl: "nats://127.0.0.1:1",
    auxStarts: 0,
  } as unknown as Parameters<typeof siteEndpoint>[0];
  const parked = SITES.find((candidate) => candidate.id === "mention-queued-claim");
  if (parked === undefined || parked.nats !== true) throw new Error("no NATS auxiliary site");
  const c = { session: "s", login: "l", project: "P", otherProject: "Q", o: {} };
  let survivors: number[] = [];
  try {
    const failed = await withBootWork(dir, () =>
      siteEndpoint(phase, parked, c).then(
        () => "booted",
        (error: Error) => error.message
      )
    );
    expect(failed).toBe(
      "the boot listened with no outbox LISTEN connection of its own named short-transactions-aux within 10000 ms, so its pool did not take that name and a drain could not see it"
    );
    expect(phase.aux).toBeNull();
    // The stopped server's own backend ends its read 400 ms after the server exits.
    await Bun.sleep(700);
    expect(standIn.counted()).toEqual(["short-transactions-aux"]);
  } finally {
    survivors = await standIn.end();
  }
  // Neither the stand-in server nor its backend outlives the case.
  expect(survivors).toEqual([]);
}, 30_000);

test("R11d-3: only a copy-rule boot confirms its name, by its outbox's LISTEN connection, which no pool's idle settings close", async () => {
  // pg_stat_activity as a boot's backends show it: a filter on the LISTEN statement or the ping
  // keeps only those, as the confirmation's own read does.
  let backends: { pid: number; query: string }[] = [];
  const watch = (async (strings: TemplateStringsArray, ...values: unknown[]) => {
    const listening = strings.join("$").includes("query ~*");
    return backends
      .filter(
        ({ query }) =>
          !listening || /\blisten\s+dispatch_events\b/i.test(query) || query === values[2]
      )
      .map(({ pid }) => ({ pid }));
  }) as unknown as Parameters<typeof confirmCohort>[0];
  const confirm = () =>
    confirmCohort(watch, "short-transactions-aux", 10, [], 50).then(
      (pids) => pids,
      (error: Error) => error.message
    );
  // A pooled connection a pool's idle settings can close is no evidence.
  backends = [{ pid: 51, query: "select 1" }];
  expect(await confirm()).toBe(
    "the boot listened with no outbox LISTEN connection of its own named short-transactions-aux within 50 ms, so its pool did not take that name and a drain could not see it"
  );
  backends = [{ pid: 52, query: "listen dispatch_events; listen dispatch_duty_holds" }];
  expect(await confirm()).toEqual([52]);
  backends = [{ pid: 53, query: "-- ping" }];
  expect(await confirm()).toEqual([53]);
  // A plain auxiliary boot runs no outbox, so it confirms nothing and boots with none listening.
  const dir = join(work, `plain-aux-${runs++}`);
  const standIn = cohortStandIn(dir);
  backends = [];
  const phase = {
    bootScript: standIn.script,
    gate: { url: "http://127.0.0.1:1" },
    model: { url: "http://127.0.0.1:1" },
    plan: { boot_reach_limit_s: 30, poll_ms: 10 },
    watch,
    aux: null,
    auxStarts: 0,
  } as unknown as Parameters<typeof siteEndpoint>[0];
  const plain = SITES.find((candidate) => candidate.id === "delivery-resolution");
  if (plain === undefined || plain.nats === true) throw new Error("no plain auxiliary site");
  const c = { session: "s", login: "l", project: "P", otherProject: "Q", o: {} };
  let survivors: number[] = [];
  await withBootWork(dir, async () => {
    try {
      expect(await siteEndpoint(phase, plain, c)).toStartWith("http://127.0.0.1:");
    } finally {
      await phase.aux?.booted.stop();
      survivors = await standIn.end();
    }
  });
  expect(survivors).toEqual([]);
}, 30_000);

test("R11f-1: an attempt row, an ownerless watermark row and the publisher hold's row are each held alone, a watermark row is made uncommitted where the list has none, and the paths tell the round's waits apart", () => {
  expect(rowHoldStatements("comment-attempt-row", ["c-1", "session:s", "2"])).toEqual([
    {
      sql: "select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for no key update",
      args: ["c-1", "session:s", "2"],
    },
  ]);
  expect(rowHoldStatements("comment-watermark-unowned", ["LW-7"])).toEqual([
    { sql: "select 1 from comment_watermarks where issue_key = $1 for update", args: ["LW-7"] },
  ]);
  expect(rowHoldStatements("publisher-hold-row", ["dispatch-outbox"])).toEqual([
    {
      sql: "select 1 from duty_holds where name = $1 for no key update",
      args: ["dispatch-outbox"],
    },
  ]);
  expect(WATERMARK_MADE_HOLD).toBe(
    "insert into comment_watermarks (issue_key, seq) values ($1, 1) returning 1"
  );
  expect(SITES.filter((one) => one.rowMade).map((one) => [one.id, one.lock])).toEqual([
    ["delivery-watermark-made", "comment-watermark-unowned"],
  ]);
  expect(SITES.filter((one) => one.arm !== undefined).map((one) => [one.id, one.arm])).toEqual([
    ["expiry-publisher-hold-row", ["owed-expiry"]],
  ]);
  // The head's waits (api/comment_delivery.go commentAttemptWait, commentWatermarkMade,
  // commentWatermarkWait; outbox/role_expiry.go publisherHoldRowWait), the base's last statement
  // of the expiry record (31c9b42d, lockPublisherHold), and duty's own statements on the hold's
  // row (duty/hold.go renewHold, takeHold), as pg_stat_activity shows them.
  const attemptWait =
    "select 1 from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3 for no key update";
  const made =
    "insert into comment_watermarks (issue_key, artifact_id, seq) values ($1, $2, 0) on conflict do nothing";
  const watermarkWait =
    "select 1 from comment_watermarks where issue_key = $1 or artifact_id = $2 for update";
  const headShare = "select 1 from duty_holds where name = $1 for share";
  const headTake =
    "\n\t\tselect holder = $2 and expires_at > now() from duty_holds where name = $1 for share nowait\n\t";
  const baseShare =
    "\n\t\tselect holder = $2 and expires_at > now() from duty_holds where name = $1 for share\n\t";
  const renewal =
    "update duty_holds set expires_at = now() + make_interval(secs => $3)\n\t\twhere name = $1 and holder = $2";
  const take =
    "insert into duty_holds (name, holder, token, expires_at)\n\t\tvalues ($1, $2, $3, now() + make_interval(secs => $4))\n\t\ton conflict (name) do update";
  const matches = (id: string, text: string) =>
    (productionPathTable.paths.find((path) => path.id === id)?.statements ?? []).some((pattern) =>
      new RegExp(pattern, "i").test(text)
    );
  expect(matches("comment-attempt-row", attemptWait)).toBe(true);
  expect(matches("comment-watermark-unowned", made)).toBe(true);
  expect(matches("comment-watermark-unowned", watermarkWait)).toBe(true);
  // The watermark row's own path is the deferred upsert of the schema's table, never the head's
  // make of the row outside the transaction.
  expect(matches("comment-watermark-row", made)).toBe(false);
  expect(matches("comment-watermark-row", watermarkWait)).toBe(false);
  expect(matches("comment-attempt-row", watermarkWait)).toBe(false);
  const share = new RegExp(PUBLISHER_HOLD_SHARE_STATEMENT, "i");
  for (const text of [headShare, headTake, baseShare]) expect(share.test(text)).toBe(true);
  for (const text of [renewal, take]) expect(share.test(text)).toBe(false);
  expect(site("expiry-publisher-hold-row")).toMatchObject({ lock: "publisher-hold-row" });
  const declared = SITES.find((one) => one.id === "expiry-publisher-hold-row");
  expect(declared?.writer).toEqual([PUBLISHER_HOLD_SHARE_STATEMENT]);
});

test("R11f-2: an attempt row's or an ownerless watermark row's wait pairs with its own backend's write of the row and of its delivery in one transaction; the head's make of the row in its wait is passed over for its next transaction", () => {
  const waiter: Tx = {
    pid: 901,
    vxid: "9/1",
    from: LOAD_END + 1.5 * S,
    to: LOAD_END + 10.5 * S,
    query: "select 1",
  };
  // At the base the waiter waits in its writer's own statement (BASE_SITE_STATEMENTS).
  const record = (id: string, pairing: "separate" | "shared") =>
    structuredClone(
      wait(
        site(id),
        [pairing === "shared" ? { ...waiter, query: BASE_SITE_STATEMENTS[id] ?? "" } : waiter],
        "blocked waiter",
        pairing
      )
    ) as unknown as WaitRecord;
  const judged = (one: WaitRecord) => {
    const verdict = contentionVerdict(one);
    return {
      verdict: verdict.verdict,
      pairs: verdict.pairs.map((pair) => `${pair.pid} ${pair.request_vxid} ${pair.write_vxid}`),
      problems: verdict.problems,
    };
  };
  for (const id of [
    "delivery-attempt-row",
    "delivery-watermark-unowned",
    "delivery-watermark-made",
  ]) {
    expect(judged(record(id, "shared"))).toEqual({
      verdict: "shared",
      pairs: ["901 9/1 9/1"],
      problems: [],
    });
    expect(judged(record(id, "separate"))).toEqual({
      verdict: "separate",
      pairs: ["901 9/1 9/11"],
      problems: [],
    });
  }
  // The head's make of the list's row: its wait's own statement inserts it once the holder has
  // rolled back, with no delivery, before the transaction that writes the attempt raises it.
  const made = record("delivery-watermark-made", "separate");
  const raised = made.row_lock?.rows[0];
  if (made.row_lock === undefined || made.row_lock === null || raised === undefined)
    throw new Error("the made site records its row's writes");
  const insert = { ...raised, at_us: waiter.to + 0.01 * S, vxid: "9/1", operation: "INSERT" };
  made.row_lock.rows = [insert, raised];
  expect(judged(made)).toEqual({ verdict: "separate", pairs: ["901 9/1 9/11"], problems: [] });
  made.row_lock.rows = [insert];
  expect(judged(made)).toEqual({
    verdict: null,
    pairs: [],
    problems: [
      `the transactionid request of pid 901 (9/1) has no write of the watermark row and of its delivery in one transaction of its own backend carrying dispatch-comment-resolution:${FIXTURE_BOOT}:901`,
    ],
  });
  const undelivered = record("delivery-attempt-row", "separate");
  if (undelivered.delivery_rows) undelivered.delivery_rows.rows = [];
  expect(judged(undelivered)).toEqual({
    verdict: null,
    pairs: [],
    problems: [
      `the transactionid request of pid 901 (9/1) has no write of the attempt row and of its delivery in one transaction of its own backend carrying dispatch-comment-resolution:${FIXTURE_BOOT}:901`,
    ],
  });
});

test("R11f-3: the publisher hold row's verdict counts only the expiry record's read of the row, and pairs it with the expiry's one settle, before the wait in its transaction at the base and after it at the head", () => {
  const planned = site("expiry-publisher-hold-row");
  const waiter = (pid: number, vxid: string, query: string): Tx => ({
    pid,
    vxid,
    from: LOAD_END + 1.5 * S,
    to: LOAD_END + 3.5 * S,
    query,
  });
  const baseShare =
    "select holder = $2 and expires_at > now() from duty_holds where name = $1 for share";
  const headShare = "select 1 from duty_holds where name = $1 for share";
  const renewal =
    "update duty_holds set expires_at = now() + make_interval(secs => $3) where name = $1 and holder = $2";
  const record = (waiters: Tx[], pairing: "separate" | "shared") =>
    structuredClone(wait(planned, waiters, "blocked waiter", pairing)) as unknown as WaitRecord;
  const judged = (one: WaitRecord) => {
    const verdict = contentionVerdict(one);
    return {
      verdict: verdict.verdict,
      pairs: verdict.pairs.map((pair) => `${pair.pid} ${pair.request_vxid} ${pair.write_vxid}`),
      problems: verdict.problems,
    };
  };
  expect(judged(record([waiter(901, "9/1", baseShare)], "shared"))).toEqual({
    verdict: "shared",
    pairs: ["901 9/1 9/1"],
    problems: [],
  });
  expect(judged(record([waiter(901, "9/1", headShare)], "separate"))).toEqual({
    verdict: "separate",
    pairs: ["901 9/1 9/11"],
    problems: [],
  });
  // Duty's renewal, blocked beside the record, is not the site's and pairs with nothing.
  const beside = record([waiter(901, "9/1", headShare)], "separate");
  const renewing = beside.contention?.requests[0];
  if (beside.contention === null || renewing === undefined)
    throw new Error("the drive holds the record's request");
  beside.contention.requests.push({ ...renewing, pid: 902, vxid: "9/2", query: renewal });
  expect(judged(beside)).toEqual({ verdict: "separate", pairs: ["901 9/1 9/11"], problems: [] });
  // The renewal alone: the record never read the row.
  const renewalOnly = record([waiter(902, "9/2", renewal)], "separate");
  expect(judged(renewalOnly)).toEqual({
    verdict: null,
    pairs: [],
    problems: [
      "no read of pg_locks saw the record's read of the publisher hold's row wait on the holder",
    ],
  });
  // The pass's claim of the expiry writes no settle; a settle in a second transaction is not once.
  const twice = record([waiter(901, "9/1", headShare)], "separate");
  const settle = twice.expiry_rows?.rows[0];
  if (twice.expiry_rows === undefined || twice.expiry_rows === null || settle === undefined)
    throw new Error("the drive records its expiry's settle");
  const claim = {
    ...settle,
    at_us: LOAD_END + S,
    vxid: "8/1",
    row: { ...settle.row, settled_at: null },
  };
  twice.expiry_rows.rows = [claim, settle];
  expect(judged(twice).verdict).toBe("separate");
  twice.expiry_rows.rows = [claim, settle, { ...settle, at_us: settle.at_us + S, vxid: "9/12" }];
  expect(judged(twice)).toEqual({
    verdict: null,
    pairs: ["901 9/1 9/11"],
    problems: ["its expiry was settled in 2 transactions, not once"],
  });
  twice.expiry_rows.rows = [claim];
  expect(judged(twice)).toEqual({
    verdict: null,
    pairs: [],
    problems: ["the transactionid request of pid 901 (9/1) has no settle of its expiry"],
  });
});

test("R11f-4: no two drives that need the publisher hold's row share a wave, an arm's steps count as the site's, and each expiry drive bounds its base at the record's 5 s and lets go inside it", () => {
  const holding = [
    "expiry-publisher-hold-row",
    "expiry-event-owner",
    "mention-claim-refresh",
    "mention-queued-claim",
  ];
  const schedule = lockWaitSchedule([...holding, "delivery-attempt-row"]);
  for (const wave of schedule.waves)
    expect(
      wave.sites.filter((lane) => lane.resources.includes("outbox-publisher-hold")).length
    ).toBeLessThanOrEqual(1);
  expect(
    schedule.waves
      .flatMap((wave) => wave.sites)
      .filter((lane) => lane.resources.includes("outbox-publisher-hold"))
      .map((lane) => lane.id)
      .sort()
  ).toEqual([...holding].sort());
  for (const id of ["expiry-event-owner", "expiry-publisher-hold-row"]) {
    const planned = site(id);
    expect(planned.base_bound?.bound_ms).toBe(5000);
    const contention = planned.contention;
    if (contention === undefined) throw new Error(`${id} has no contention drive`);
    expect(contention.release_after_ms).toBeLessThan(contention.deadline_ms);
    expect(contention.deadline_ms).toBeLessThanOrEqual(5000);
  }
  // The hold survives a stall of 2.75 s from any offset to its last renewal (INFRA-1568).
  expect(site("expiry-publisher-hold-row").contention?.deadline_ms).toBe(2750);
});

/** publisherWaiter is the head's record waiting on the publisher hold's row, outside its transaction. */
const PUBLISHER_WAITER: Tx = {
  pid: 901,
  vxid: "9/1",
  from: LOAD_END + 1.8 * S,
  to: LOAD_END + 3.5 * S,
  query: "select 1 from duty_holds where name = $1 for share",
};

/** judgedPairs is contentionVerdict of one record, its pairs as `pid request write`. */
function judgedPairs(one: WaitRecord) {
  const verdict = contentionVerdict(one);
  return {
    verdict: verdict.verdict,
    pairs: verdict.pairs.map((pair) => `${pair.pid} ${pair.request_vxid} ${pair.write_vxid}`),
    problems: verdict.problems,
  };
}

/**
 * laterPass is one with its expiry's only settle a later pass's: the first record committed
 * nothing, and once its claim lapsed another pass claimed the row again and settled it once, under
 * a claim of its own.
 */
function laterPass(one: WaitRecord): WaitRecord {
  const settle = one.expiry_rows?.rows[0];
  if (one.expiry_rows === undefined || one.expiry_rows === null || settle === undefined)
    throw new Error("the drive records its expiry's settle");
  const claim = EXPIRY_CLAIM_US + 61 * S;
  one.expiry_rows.rows = [
    {
      ...settle,
      at_us: LOAD_END + 62 * S,
      pid: 950,
      vxid: "11/1",
      row: { ...settle.row, settled_at: null },
      claim_us: claim,
    },
    { ...settle, at_us: LOAD_END + 62.1 * S, pid: 950, vxid: "12/1", claim_us: claim },
  ];
  return one;
}

test("R11g-2: the publisher hold row's contention drive pairs only a settle under the claim the waiting record held, and only the long hold may complete through a later pass", () => {
  const planned = site("expiry-publisher-hold-row");
  const drive = (mode: "hold" | "contention") =>
    structuredClone(
      wait(planned, [PUBLISHER_WAITER], "blocked waiter", "separate", mode)
    ) as unknown as WaitRecord;
  expect(judgedPairs(drive("contention"))).toEqual({
    verdict: "separate",
    pairs: ["901 9/1 9/11"],
    problems: [],
  });
  // The first record aborts and a later pass settles once: no verdict for the contention drive.
  expect(judgedPairs(laterPass(drive("contention")))).toEqual({
    verdict: null,
    pairs: [],
    problems: [
      "the transactionid request of pid 901 (9/1) has no settle of its expiry under the claim the waiting record held",
    ],
  });
  const unclaimed = drive("contention");
  unclaimed.expiry_claim = null;
  expect(judgedPairs(unclaimed)).toEqual({
    verdict: null,
    pairs: [],
    problems: [
      "its drive recorded no claim of the waiting record, so no settle is known to be that record's",
      "the transactionid request of pid 901 (9/1) has no settle of its expiry under the claim the waiting record held",
    ],
  });
  // The long hold's record gives up at its bound by design; the next pass completes it.
  expect(judgedPairs(laterPass(drive("hold")))).toEqual({
    verdict: "separate",
    pairs: ["901 9/1 12/1"],
    problems: [],
  });
});

test("R11g-3: the publisher hold row's contention drive counts the hold's whole stall from just before its take, and an attempt past 2.75 s from it has no verdict", () => {
  const planned = site("expiry-publisher-hold-row");
  expect(planned.contention).toMatchObject({
    release_after_ms: 2000,
    deadline_ms: 2750,
    from: "held",
  });
  const drive = () =>
    structuredClone(
      wait(planned, [PUBLISHER_WAITER], "blocked waiter", "separate", "contention")
    ) as unknown as WaitRecord;
  const marked = (one: WaitRecord, what: string) => {
    const found = one.marks.find((mark) => mark.what === what);
    if (found === undefined) throw new Error(`no ${what} mark`);
    return found;
  };
  // Taken 300 ms before the reach and let go 2 s after it: 2,300 ms of stall.
  expect(judgedPairs(drive()).verdict).toBe("separate");
  // Taken 1.3 s before the reach: its release 2 s after the reach stands 3,300 ms after the take,
  // which a deadline counted from the reach would have passed.
  const early = drive();
  marked(early, "taking the held row").mono_ms = 700;
  const stalled =
    "the holder held the row 3300 ms from just before its take, not within 2750 ms, the site's deadline counted from the take, so the attempt's timing is unusable";
  expect(judgedPairs(early)).toEqual({
    verdict: null,
    pairs: ["901 9/1 9/11"],
    problems: [stalled],
  });
  const plan = inputs.lock_waits as unknown as Parameters<typeof waitProblems>[1];
  expect(waitProblems(early, plan)).toContain(stalled);
  // Let go 3 s after the reach: charged once, from the take, not again from the reach.
  const late = drive();
  marked(late, "released").mono_ms = 5000;
  const lateProblems = waitProblems(late, plan);
  expect(lateProblems).toContain(stalled);
  expect(lateProblems.join("\n")).not.toContain("of the waiting request");
  const unmarked = drive();
  unmarked.marks = unmarked.marks.filter((mark) => mark.what !== "taking the held row");
  expect(judgedPairs(unmarked).problems).toEqual([
    "its drive marked no take of the held row, so how long the hold stalled others from its take is unknown",
  ]);
  // Only a deadline counted from the take is charged so; the long hold is not.
  const contention = planned.contention;
  if (contention === undefined) throw new Error("the site has a contention drive");
  expect(stallProblems({ marks: early.marks }, { ...contention, from: undefined })).toEqual([]);
  const hold = structuredClone(
    wait(planned, [PUBLISHER_WAITER], "blocked waiter", "separate")
  ) as unknown as WaitRecord;
  expect(judgedPairs(hold).verdict).toBe("separate");
});

/** duty's renewal of the publisher hold, as pg_stat_activity shows it (duty/hold.go renewHold). */
const DUTY_RENEWAL =
  "update duty_holds set expires_at = now() + make_interval(secs => $3)\n\t\twhere name = $1 and holder = $2";

/** dutyWaiter is duty's renewal waiting on the holder for txS seconds, as a waiter of a drive. */
function dutyWaiter(tx: Tx) {
  return {
    pid: tx.pid,
    backend_start_us: BACKEND_START,
    vxid: tx.vxid,
    application_name: "",
    wait_event: "Lock:transactionid",
    query: tx.query,
    query_start_us: tx.from,
    first_us: tx.from,
    last_us: tx.to,
    sightings: 10,
  };
}

/**
 * dutyBesideBaseline is a base run in which expiry-publisher-hold-row's record waits under 5 s and
 * R3 records it not, while duty's renewal waits beside it on the same holder for 6.5 s, seen and
 * confirmed long; its contention drive in pairing.
 */
function dutyBesideBaseline(pairing: "separate" | "shared") {
  const id = "expiry-publisher-hold-row";
  const n = R1_STATEMENTS.length + sites().findIndex((planned) => planned.id === id);
  const duty: Tx = {
    pid: 960,
    vxid: "9/960",
    from: LOAD_END + 1 * S,
    to: LOAD_END + 7.5 * S,
    query: DUTY_RENEWAL,
    waitType: "Lock",
  };
  const transactions = baselineTransactions().map((tx, index) =>
    index === n ? { ...tx, to: tx.from + 2 * S } : tx
  );
  const waiters = transactions.slice(R1_STATEMENTS.length);
  return analyze(
    writeRun({
      arm: "base",
      transactions: [...transactions, duty],
      r3: {
        Transactions: [...transactions, duty]
          .filter((_, index) => index !== n)
          .map((tx) => r3Of(tx, 7000)),
      },
      waits: sites().map((planned, index) => {
        const record = wait(
          planned,
          waiters.slice(index, index + 1),
          "blocked waiter",
          planned.id === id ? pairing : "shared"
        );
        if (planned.id === id) record.waiters.push(dutyWaiter(duty));
        return record;
      }),
    }),
    "baseline"
  );
}

const R11H_1 =
  "R11h-1: only the intended writer's waits choose a moved wait's control and take its path; duty's long renewal beside the publisher hold's short record stands apart";

test(`${R11H_1}: at the base the record's short wait keeps the bounded-base control on a shared drive`, () => {
  expect(dutyBesideBaseline("shared").failures.join("\n")).not.toContain(
    "expiry-publisher-hold-row"
  );
});

test(`${R11H_1}: at the base a separate drive fails it, and duty's renewal is listed apart`, () => {
  const line =
    "moved wait expiry-publisher-hold-row, which the base bounds at 5000 ms (recordTimeout:";
  // The record's own wait is short, so its drive decides, whatever duty's renewal showed.
  const separate = dutyBesideBaseline("separate");
  expect(separate.failures).toContainEqual(expect.stringContaining(line));
  const report = (
    separate.lock_waits as unknown as {
      id: string;
      sampled_over_5s: number;
      other_waiting_transactions: { pid: number }[];
    }[]
  ).find((one) => one.id === "expiry-publisher-hold-row");
  expect(report?.sampled_over_5s).toBe(0);
  expect(report?.other_waiting_transactions.map((one) => one.pid)).toEqual([960]);
});

test(`${R11H_1}: at the head duty's long renewal is the census's other, and a parked lane's head wait is its writer's only under its name`, () => {
  const id = "expiry-publisher-hold-row";
  const n = sites().findIndex((planned) => planned.id === id);
  const duty: Tx = {
    pid: 961,
    vxid: "9/961",
    from: LOAD_END + 2 * S,
    to: LOAD_END + 10 * S,
    query: DUTY_RENEWAL,
    waitType: "Lock",
  };
  const head = analyze(
    writeRun({
      transactions: [...headTries(), duty],
      waits: headWaits().map((record, index) => {
        if (index !== n) return record;
        const own = wait(site(id), [headTry(n) as Tx]);
        own.waiters.push(dutyWaiter(duty));
        return own;
      }),
    }),
    "head"
  );
  expect(head.failures.join("\n")).not.toContain("pid 961");
  expect(head.census.transactions).toContainEqual(
    expect.objectContaining({ pid: 961, path: "other" })
  );
  // A parked lane's head wait in the owner's hold is its intended writer's only under its name.
  const hold = "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold";
  const parked = {
    id: "mention-claim-refresh",
    writer_name: "dispatch-comment-refresh",
    writer_boot: FIXTURE_BOOT,
    waiters: [
      {
        ...dutyWaiter(duty),
        query: hold,
        application_name: `dispatch-comment-refresh:${FIXTURE_BOOT}:961`,
      },
      { ...dutyWaiter(duty), pid: 962, query: hold, application_name: "short-transactions-aux" },
    ],
  };
  expect(intendedWaiters(parked as never).map((one) => one.pid)).toEqual([961]);
});

test("R11h-2: expiry-event-owner's contention drive pairs only a write of the transaction that settled the expiry under the claim the waiting record held; the long hold may complete through a later pass", () => {
  const planned = site("expiry-event-owner");
  const waiter: Tx = {
    pid: 901,
    vxid: "9/1",
    from: LOAD_END + 1.8 * S,
    to: LOAD_END + 3.5 * S,
    query: "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold",
  };
  const drive = (mode: "hold" | "contention") =>
    structuredClone(
      wait(planned, [waiter], "blocked waiter", "separate", mode)
    ) as unknown as WaitRecord;
  // The first record aborts, writing nothing; a later pass's backend writes under the same owner
  // once the claim lapsed, and settles the expiry under its own claim.
  const aborted = (one: WaitRecord): WaitRecord => {
    const write = one.contention?.writes[0];
    if (one.contention === null || write === undefined)
      throw new Error("the drive records its write");
    one.contention.writes = [{ ...write, at_us: LOAD_END + 62.1 * S, pid: 950, vxid: "12/1" }];
    return laterPass(one);
  };
  expect(judgedPairs(drive("contention"))).toEqual({
    verdict: "separate",
    pairs: ["901 9/1 9/11"],
    problems: [],
  });
  expect(judgedPairs(aborted(drive("contention")))).toEqual({
    verdict: null,
    pairs: [],
    problems: [
      "the advisory request of pid 901 (9/1) has no write in the transaction that settled its expiry under the claim the waiting record held",
      "no captured write of a waiting backend holds the lock it waited for, so no protected write of the same call is known",
    ],
  });
  const unclaimed = drive("contention");
  unclaimed.expiry_claim = null;
  expect(judgedPairs(unclaimed).problems).toContain(
    "its drive recorded no claim of the waiting record, so no settle is known to be that record's"
  );
  expect(judgedPairs(aborted(drive("hold")))).toEqual({
    verdict: "separate",
    pairs: ["901 9/1 12/1"],
    problems: [],
  });
});

/** The owner's hold before the transaction, as a head writer and a comment's window arm run it. */
const OWNER_HOLD = "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold";

test("R11i-1: a parked lane pairs only its named writer: another caller's wait in the owner's hold for the same issue's key pairs with nothing beside the writer, and leaves the drive without a verdict in its place", () => {
  const writer: Tx = {
    pid: 901,
    vxid: "9/1",
    from: LOAD_END + 1.5 * S,
    to: LOAD_END + 3.5 * S,
    query: OWNER_HOLD,
  };
  // A comment's window arm (docs.windowItem), which waits in the same hold for the issue's key,
  // unnamed, and writes no delivery.
  const windowing: Tx = {
    pid: 960,
    vxid: "96/1",
    from: LOAD_END + 1.2 * S,
    to: LOAD_END + 3.5 * S,
    query: OWNER_HOLD,
    application: AUX_APPLICATION,
  };
  const drive = (id: string, waiters: Tx[], mode: "hold" | "contention") => {
    const one = structuredClone(
      wait(site(id), waiters, "blocked waiter", "separate", mode)
    ) as unknown as WaitRecord;
    if (one.delivery_rows)
      one.delivery_rows.rows = one.delivery_rows.rows.filter((row) => row.pid !== windowing.pid);
    return one;
  };
  for (const [id, mode, name] of [
    ["mention-claim-refresh", "hold", "dispatch-comment-refresh"],
    ["mention-claim-release", "contention", "dispatch-comment-release"],
  ] as const) {
    expect(judgedPairs(drive(id, [writer], mode))).toEqual({
      verdict: "separate",
      pairs: ["901 9/1 9/11"],
      problems: [],
    });
    // Beside the named writer, which waits and writes on its own session.
    expect(judgedPairs(drive(id, [writer, windowing], mode))).toEqual({
      verdict: "separate",
      pairs: ["901 9/1 9/11"],
      problems: [],
    });
    // In its place: the other caller reached the site, and the writer, which never waited, wrote
    // the delivery after the release.
    const alone = drive(id, [windowing], mode);
    const write = drive(id, [writer], mode).delivery_rows?.rows[0];
    if (
      alone.delivery_rows === undefined ||
      alone.delivery_rows === null ||
      alone.reached === null ||
      write === undefined
    )
      throw new Error("the drive records its reach and its delivery");
    alone.delivery_rows.rows = [{ ...write, at_us: LOAD_END + 9 * S }];
    alone.reached.by = {
      pid: windowing.pid,
      backend_start_us: BACKEND_START,
      vxid: windowing.vxid,
      query: OWNER_HOLD,
      application_name: AUX_APPLICATION,
    };
    expect(judgedPairs(alone)).toEqual({
      verdict: null,
      pairs: [],
      problems: [
        `no read of pg_locks saw a request carrying its writer's name, ${name}, of boot ${FIXTURE_BOOT}, so no protected write of the same call is known`,
        `the reach, pid 960, carried ${AUX_APPLICATION}, not its writer's name, ${name}, of boot ${FIXTURE_BOOT}`,
        "the intended writer that reached the site, pid 960, has no protected write paired",
      ],
    });
  }
});

test("R11i-2: a parked lane's witness comes once the issue's documents and the setup's comments have finished their background work in the owner's hold; a drive that recorded no such wait, or saw it done after the witness, has no verdict", async () => {
  const writer: Tx = {
    pid: 901,
    vxid: "9/1",
    from: LOAD_END + 1.5 * S,
    to: LOAD_END + 3.5 * S,
    query: OWNER_HOLD,
  };
  const drive = () =>
    structuredClone(
      wait(site("mention-claim-refresh"), [writer], "blocked waiter", "separate")
    ) as unknown as WaitRecord;
  const parked = (one: WaitRecord) => {
    if (one.parked === undefined || one.parked === null) throw new Error("a parked witness");
    return one.parked;
  };
  expect(judgedPairs(drive()).verdict).toBe("separate");
  const unwaited =
    "its drive recorded no wait for the issue's documents and comments to finish their background work, so a call of that work may wait in the owner's hold in its writer's place";
  const none = drive();
  parked(none).windowed_us = null;
  expect(judgedPairs(none)).toMatchObject({ verdict: null, problems: [unwaited] });
  // A record written before the wait has no windowed_us at all.
  const older = drive();
  delete (parked(older) as { windowed_us?: number | null }).windowed_us;
  expect(judgedPairs(older)).toMatchObject({ verdict: null, problems: [unwaited] });
  const late = drive();
  const witness = parked(late).witness_us;
  parked(late).windowed_us = witness + 1000;
  expect(judgedPairs(late)).toMatchObject({
    verdict: null,
    problems: [
      `the issue's documents and comments were seen with their background work done at ${isoOf(witness + 1000)}, after its probe's send was seen parked at ${isoOf(witness)}, so a call of that work may wait in the owner's hold in its writer's place`,
    ],
  });
  // The wait reads on until both comments are indexed and windowed and neither owes forms, and
  // answers that read's time.
  const phaseOf = (reads: { windowed: number; forms: boolean; t_us: number }[], limitS: number) => {
    const asked: unknown[][] = [];
    const watch = async (_strings: TemplateStringsArray, ...values: unknown[]) => {
      asked.push(values);
      return [reads[Math.min(asked.length - 1, reads.length - 1)]];
    };
    return {
      asked,
      phase: {
        watch,
        plan: { census_reach_limit_s: limitS, poll_ms: 1 },
      } as unknown as Parameters<typeof awaitQuietComments>[0],
    };
  };
  const quiet = phaseOf(
    [
      { windowed: 1, forms: false, t_us: 10 },
      { windowed: 2, forms: true, t_us: 20 },
      { windowed: 2, forms: false, t_us: 30 },
    ],
    5
  );
  const setup: WaitRecord["setup"] = [];
  expect(await awaitQuietComments(quiet.phase, "parked-mention", ["c-1", "c-2"], { setup })).toBe(
    30
  );
  expect(quiet.asked).toEqual([
    ["{c-1,c-2}", "{c-1,c-2}"],
    ["{c-1,c-2}", "{c-1,c-2}"],
    ["{c-1,c-2}", "{c-1,c-2}"],
  ]);
  expect(setup).toEqual([
    {
      name: "parked-mention",
      status: 200,
      detail: expect.stringMatching(
        /^comments c-1, c-2 indexed and windowed with no forms owed, \d+ ms after the wait began$/
      ),
    },
  ]);
  const owed = phaseOf([{ windowed: 1, forms: true, t_us: 10 }], 0.05);
  await expect(
    awaitQuietComments(owed.phase, "parked-mention", ["c-1", "c-2"], { setup: [] })
  ).rejects.toThrow(
    "1 of comments c-1, c-2 were indexed and windowed, and forms were still owed, after 0.05 s"
  );
});

test("R11j-1: at the head a named site's writer is its name alone: an unnamed waiter on the same owner hold beside it is no request of its writer, takes no moved path and no control count, and is listed apart", () => {
  const id = "delivery-resolution";
  const n = sites().findIndex((planned) => planned.id === id);
  // An unnamed waiter the holder keeps 8 s beside the named writer's short wait, in a statement
  // that names no path, so only its waiter selection could give it the moved one.
  const candidate: Tx = {
    pid: 963,
    vxid: "9/963",
    from: LOAD_END + 2 * S,
    to: LOAD_END + 10 * S,
    query: "select 1",
    waitType: "Lock",
    application: AUX_APPLICATION,
  };
  const own = () => {
    const record = wait(site(id), [headTry(n) as Tx, candidate]);
    const rows = record.delivery_rows?.rows.filter((row) => row.pid !== candidate.pid) ?? [];
    return { ...record, delivery_rows: { ...record.delivery_rows, rows } };
  };
  expect(judgedPairs(own() as unknown as WaitRecord)).toEqual({
    verdict: "separate",
    pairs: [`${1000 + n} 5/${10 + n} 5/${10 + n}1`],
    problems: [],
  });
  const head = analyze(
    writeRun({
      transactions: [...headTries(), candidate],
      waits: headWaits().map((record, index) => (index === n ? own() : record)),
    }),
    "head"
  );
  expect(head.failures.join("\n")).not.toContain("963");
  expect(head.census.transactions).toContainEqual(
    expect.objectContaining({ pid: 963, path: "other" })
  );
  const report = (
    head.lock_waits as unknown as {
      id: string;
      sampled_over_5s: number;
      other_waiting_transactions: { pid: number }[];
    }[]
  ).find((one) => one.id === id);
  expect(report?.sampled_over_5s).toBe(0);
  expect(report?.other_waiting_transactions.map((one) => one.pid)).toEqual([963]);
});

test("R11j-2: a named wait pairs only with a write of its own invocation, by its whole test-hook name, on its own backend in a later transaction: a reused session, a later call of the same writer, a write in the waiting transaction or under another name leaves the drive without a verdict", () => {
  const name = "dispatch-comment-refresh";
  const invocation = (seq: number) => `${name}:${FIXTURE_BOOT}:${seq}`;
  const writer: Tx = {
    pid: 901,
    vxid: "9/1",
    from: LOAD_END + 1.5 * S,
    to: LOAD_END + 3.5 * S,
    query: OWNER_HOLD,
  };
  const drive = (waiters: Tx[]) =>
    structuredClone(
      wait(site("mention-claim-refresh"), waiters, "blocked waiter", "separate")
    ) as unknown as WaitRecord;
  const evidence = (one: WaitRecord) => {
    if (one.contention === null) throw new Error("the drive records its contention");
    return one.contention;
  };
  // One invocation's wait and its write carry the same whole name: they pair.
  const ok = { verdict: "separate" as const, pairs: ["901 9/1 9/11"], problems: [] as string[] };
  const one = drive([writer]);
  expect(evidence(one).requests[0]?.application_name).toBe(invocation(901));
  expect(one.delivery_rows?.rows[0]?.application_name).toBe(invocation(901));
  expect(judgedPairs(one)).toEqual(ok);
  // The hold's own later waits carry the same whole name, between its owner wait and its write.
  const ownLater = drive([writer]);
  const request = evidence(ownLater).requests[0];
  if (request === undefined) throw new Error("the drive records its request");
  evidence(ownLater).requests.push({ ...request, vxid: "9/5", locktype: "transactionid" });
  expect(judgedPairs(ownLater)).toEqual({ ...ok, pairs: ["901 9/1 9/11", "901 9/5 9/11"] });
  // A reused session: another caller waited on it unnamed and ended; the writer, which never
  // waited, borrowed it later and wrote its delivery under its name.
  const reused = drive([{ ...writer, application: AUX_APPLICATION }]);
  for (const row of reused.delivery_rows?.rows ?? []) row.application_name = invocation(902);
  expect(judgedPairs(reused)).toEqual({
    verdict: null,
    pairs: [],
    problems: [
      `no read of pg_locks saw a request carrying its writer's name, ${name}, of boot ${FIXTURE_BOOT}, so no protected write of the same call is known`,
    ],
  });
  // An aborted named call followed by a same-named call on the session, with only work between
  // them that neither blocks nor writes (a read-only reread): the second invocation's write
  // carries another seq, so it is no write of the call that waited.
  const aborted = drive([writer]);
  for (const row of aborted.delivery_rows?.rows ?? []) row.application_name = invocation(902);
  const later = `the advisory request of pid 901 (9/1) has no write of its delivery on its own backend in a later transaction carrying ${invocation(901)}`;
  expect(judgedPairs(aborted)).toEqual({ verdict: null, pairs: [], problems: [later] });
  // A write under the whole name in the waiting transaction itself, or an earlier one, is no
  // write after the wait.
  const same = drive([writer]);
  for (const row of same.delivery_rows?.rows ?? []) row.vxid = "9/1";
  expect(judgedPairs(same).problems).toEqual([later]);
  // A later write of the delivery on the same session under another name is another call's.
  const unnamed = drive([writer]);
  for (const row of unnamed.delivery_rows?.rows ?? []) row.application_name = AUX_APPLICATION;
  expect(judgedPairs(unnamed).problems).toEqual([later]);
});

test("R11j-3: a boot's drain covers its backends in a writer's named wait, by its boot id or by pid and start recorded across its life, and no other boot's named backend or a reused pid", async () => {
  // pg_stat_activity as the reads see it: 41 and 43 idle under the auxiliary server's name, 42
  // another boot's backend in a named wait.
  let activity = [
    { pid: 41, start_us: "1000", application_name: AUX_APPLICATION },
    { pid: 42, start_us: "2000", application_name: "dispatch-comment-refresh:b-other:3" },
    { pid: 43, start_us: "3000", application_name: AUX_APPLICATION },
  ];
  let reads = 0;
  let failing = false;
  const watch = (async (strings: TemplateStringsArray, ...values: unknown[]) => {
    const text = strings.join("$");
    if (!text.includes("from pg_stat_activity")) throw new Error(`unexpected read: ${text}`);
    if (failing) throw new Error("the read failed");
    reads++;
    const application = String(values[0]);
    const pids = String(values[1] ?? "{}")
      .slice(1, -1)
      .split(",")
      .filter((pid) => pid !== "")
      .map(Number);
    return activity.filter(
      (row) =>
        row.application_name === application ||
        (text.includes("like '%:%:%'") && row.application_name.split(":").length >= 3) ||
        (text.includes("any(") && pids.includes(row.pid))
    );
  }) as unknown as Parameters<typeof recordCohort>[0];
  const cohort: BootCohort = recordCohort(watch, AUX_APPLICATION, 60_000);
  cohort.bootId = "b-aux";
  await cohort.read();
  expect([...cohort.backends]).toEqual([
    [41, "1000"],
    [43, "3000"],
  ]);
  // At the stop 41 is in the drain's named release, 43's pid is another boot's backend, and 47,
  // which no read saw under the boot's own name, waits named with the boot's id.
  cohort.stop();
  activity = [
    { pid: 41, start_us: "1000", application_name: "dispatch-comment-release" },
    { pid: 42, start_us: "2000", application_name: "dispatch-comment-refresh:b-other:3" },
    { pid: 43, start_us: "4000", application_name: "dispatch-comment-refresh:b-other:4" },
    { pid: 47, start_us: "9000", application_name: "dispatch-comment-release:b-aux:6" },
  ];
  expect(await cohortBackends(watch, AUX_APPLICATION, cohort)).toEqual([41, 47]);
  expect(await cohortBackends(watch, AUX_APPLICATION)).toEqual([]);
  // The drain waits for 41 and 47, which end after a few reads, and terminates nothing.
  const drained = { retired: [] as NonNullable<WaitRecord["retired"]> };
  const phase = {
    watch: (async (strings: TemplateStringsArray, ...values: unknown[]) => {
      if (reads >= 8) activity = activity.filter((row) => row.pid !== 41 && row.pid !== 47);
      return (watch as unknown as typeof phase.watch)(strings, ...values);
    }) as unknown as Parameters<typeof retireCohort>[0]["watch"],
    stage: (async () => {
      throw new Error("nothing is terminated");
    }) as unknown as Parameters<typeof retireCohort>[0]["stage"],
    plan: { poll_ms: 1 },
  } as unknown as Parameters<typeof retireCohort>[0];
  await retireCohort(phase, drained, AUX_APPLICATION, [41], cohort);
  expect(drained.retired).toMatchObject([
    { application: AUX_APPLICATION, cohort: [41], terminated: [], drained: true },
  ]);
  expect(reads).toBeGreaterThanOrEqual(8);
  // cohortBoot gives the cohort the boot's id, and its stop reads the cohort once more while the
  // boot runs, then stops the boot: a backend no earlier read saw is recorded then, under the
  // boot's name or in a test-hook name of its id.
  activity = [{ pid: 44, start_us: "5000", application_name: AUX_APPLICATION }];
  const late = recordCohort(watch, AUX_APPLICATION, 60_000);
  await late.read();
  const order: string[] = [];
  const booted = cohortBoot(
    {
      answer: Promise.resolve({ status: 200, text: "", endUs: 0 }) as never,
      stop: async () => {
        order.push(`stopped with ${[...late.backends.keys()].join(",")} recorded`);
      },
      bootId: "b-late",
    },
    late
  );
  expect(late.bootId).toBe("b-late");
  expect(booted.bootId).toBe("b-late");
  activity = [
    { pid: 44, start_us: "5000", application_name: AUX_APPLICATION },
    { pid: 45, start_us: "6000", application_name: AUX_APPLICATION },
    { pid: 48, start_us: "8000", application_name: "dispatch-comment-refresh:b-late:2" },
    { pid: 49, start_us: "8500", application_name: "dispatch-comment-refresh:b-other:2" },
  ];
  await booted.stop();
  expect(order).toEqual(["stopped with 44,45,48 recorded"]);
  // A restart of the auxiliary server and the intake's retirement drain the stopped server by
  // its recorded cohort: a backend in the release's named wait still stands at the stop, and
  // setup goes on only once it has ended.
  for (const [server, application] of [
    ["aux", AUX_APPLICATION],
    ["intake", "short-transactions-intake"],
  ] as const) {
    activity = [{ pid: 46, start_us: "7000", application_name: application }];
    const recorded = recordCohort(watch, application, 60_000);
    await recorded.read();
    recorded.stop();
    activity = [{ pid: 46, start_us: "7000", application_name: "dispatch-comment-release" }];
    let drainReads = 0;
    let standing: number[] | null = null;
    const draining = {
      plan: { poll_ms: 1 },
      watch: async (strings: TemplateStringsArray, ...values: unknown[]): Promise<unknown[]> => {
        drainReads++;
        if (drainReads >= 5) activity = [];
        // The intake's drain has ended once the next boot's begins.
        if (values[0] === "short-transactions-abandoned")
          standing ??= activity.map((row) => row.pid);
        return (
          watch as unknown as (
            strings: TemplateStringsArray,
            ...values: unknown[]
          ) => Promise<unknown[]>
        )(strings, ...values);
      },
      stage: async () => {
        throw new Error("nothing is terminated");
      },
      aux:
        server === "aux"
          ? { booted: { stop: async () => {} }, nats: true, specRoots: "", cohort: recorded }
          : null,
      intake:
        server === "intake"
          ? {
              booted: { stop: async () => {} },
              stopGitHub: () => {},
              restoreSettings: async () => {},
              cohort: recorded,
            }
          : null,
    };
    if (server === "aux")
      await restartAuxServer(
        draining as unknown as Parameters<typeof restartAuxServer>[0],
        async () => {
          standing = activity.map((row) => row.pid);
        },
        { retired: [] }
      ).catch(() => undefined);
    else
      await retireIntake(draining as unknown as Parameters<typeof retireIntake>[0], {
        retired: [],
      });
    expect(standing as number[] | null).toEqual([]);
  }
  // A read that failed while the boot ran fails the drain, which may have missed a backend.
  failing = true;
  const missed = recordCohort(watch, AUX_APPLICATION, 60_000);
  await missed.read();
  missed.stop();
  failing = false;
  activity = [];
  expect(missed.missed).toBe(2);
  const failed = await retireCohort(phase, { retired: [] }, AUX_APPLICATION, [], missed).then(
    () => "drained",
    (error: Error) => error.message
  );
  expect(failed).toBe(
    `2 reads of the ${AUX_APPLICATION} backends failed while it ran, so its drain may have missed one in a writer's named wait`
  );
});

test("R11j-4: at the base a named site's writer is its own statement, or its COMMIT in a transaction that wrote the site's delivery: another transaction blocked beside it counts toward no control, takes no path and pairs with nothing", () => {
  const writer = (id: string): Tx => ({
    pid: 901,
    vxid: "9/1",
    from: LOAD_END + 1.5 * S,
    to: LOAD_END + 7.5 * S,
    query: BASE_SITE_STATEMENTS[id] ?? "",
  });
  // Another writer of the same comment list, blocked on the same row in its COMMIT, which wrote
  // none of the site's delivery.
  const other: Tx = {
    pid: 902,
    vxid: "9/2",
    from: LOAD_END + 1.6 * S,
    to: LOAD_END + 7.6 * S,
    query: "COMMIT",
  };
  for (const id of [
    "delivery-resolution",
    "mention-role-wait",
    "delivery-attempt-row",
    "delivery-watermark-unowned",
    "delivery-watermark-made",
  ]) {
    const base = structuredClone(
      wait(site(id), [writer(id), other], "blocked waiter", "shared")
    ) as unknown as WaitRecord;
    if (base.delivery_rows)
      base.delivery_rows.rows = base.delivery_rows.rows.filter((row) => row.pid !== other.pid);
    expect([id, intendedWaiters(base).map((waiter) => waiter.pid)]).toEqual([id, [901]]);
    expect(judgedPairs(base)).toEqual({
      verdict: "shared",
      pairs: ["901 9/1 9/1"],
      problems: [],
    });
  }
  // A COMMIT whose transaction wrote no delivery of the site is no writer's, the writer's own
  // COMMIT included until its write is captured.
  const lone = structuredClone(
    wait(site("delivery-resolution"), [writer("delivery-resolution")], "blocked waiter", "shared")
  ) as unknown as WaitRecord;
  if (lone.delivery_rows) lone.delivery_rows.rows = [];
  expect(intendedWaiters(lone)).toEqual([]);
});

test("R11k-1: a head writer is its name and the boot of the server serving its site, in a test-hook name: the same writer in another boot, the intake's beside the auxiliary server's, a name with no number or a malformed boot, or a drive with no boot read is never the writer", () => {
  expect(hookName("dispatch-comment-refresh:b1a2-c:17")).toEqual({
    name: "dispatch-comment-refresh",
    boot: "b1a2-c",
    seq: "17",
  });
  // Unset, the boot is the process's pid.
  expect(hookName("dispatch-settlement:4242:3")?.boot).toBe("4242");
  for (const malformed of [
    "dispatch-comment-refresh",
    "dispatch-comment-refresh:b1",
    ":b1:3",
    "dispatch-comment-refresh:b1:",
    "dispatch-comment-refresh:b1:3a",
    "dispatch-comment-refresh:B1:3",
    "dispatch-comment-refresh:b123456789abc:3",
    AUX_APPLICATION,
  ])
    expect(hookName(malformed)).toBeNull();
  const refresh = SITES.find((candidate) => candidate.id === "mention-claim-refresh");
  if (refresh === undefined) throw new Error("no mention-claim-refresh site");
  const hold = "select pg_advisory_lock($1, hashtext($2::text)) as owner_lock_hold";
  const writer = { name: "dispatch-comment-refresh", boot: "b-aux" };
  const reach = (application: string, boot: string | null = writer.boot) =>
    writerReach(refresh, { query: hold, application_name: application }, { ...writer, boot });
  expect(reach("dispatch-comment-refresh:b-aux:5")).toBe(true);
  expect(reach("dispatch-comment-refresh:b-intake:5")).toBe(false);
  expect(reach("dispatch-comment-refresh")).toBe(false);
  expect(reach("dispatch-comment-refresh:b-aux:5", null)).toBe(false);
  // The boot a drive records is the one of the server serving its site as the holder takes the
  // lock; the measured server, or no server serving, has none.
  const servers = {
    aux: { booted: { bootId: "b-aux" } },
    intake: { booted: { bootId: "b-intake" } },
  } as unknown as Parameters<typeof siteBootId>[0];
  expect(siteBootId(servers, refresh)).toBe("b-aux");
  expect(siteBootId(servers, { on: "spec" })).toBe("b-aux");
  expect(siteBootId(servers, { on: "intake" })).toBe("b-intake");
  expect(siteBootId(servers, { on: "window-intake" })).toBe("b-intake");
  expect(siteBootId(servers, {})).toBeNull();
  expect(siteBootId({ aux: null, intake: null }, refresh)).toBeNull();
  // At the head the intake's same writer on the site's issue, in another boot, waits 8 s beside
  // the auxiliary server's short wait: listed apart, with no moved path and no control count.
  const id = "delivery-resolution";
  const n = sites().findIndex((planned) => planned.id === id);
  const intake: Tx = {
    pid: 964,
    vxid: "9/964",
    from: LOAD_END + 2 * S,
    to: LOAD_END + 10 * S,
    query: "select 1",
    waitType: "Lock",
    application: "dispatch-comment-resolution:b-intake:2",
  };
  const own = () => {
    const record = wait(site(id), [headTry(n) as Tx, intake]);
    const rows = record.delivery_rows?.rows.filter((row) => row.pid !== intake.pid) ?? [];
    return { ...record, delivery_rows: { ...record.delivery_rows, rows } };
  };
  expect(intendedWaiters(own() as unknown as WaitRecord).map((one) => one.pid)).toEqual([1000 + n]);
  expect(judgedPairs(own() as unknown as WaitRecord)).toEqual({
    verdict: "separate",
    pairs: [`${1000 + n} 5/${10 + n} 5/${10 + n}1`],
    problems: [],
  });
  const head = analyze(
    writeRun({
      transactions: [...headTries(), intake],
      waits: headWaits().map((record, index) => (index === n ? own() : record)),
    }),
    "head"
  );
  expect(head.failures.join("\n")).not.toContain("964");
  expect(head.census.transactions).toContainEqual(
    expect.objectContaining({ pid: 964, path: "other" })
  );
  const report = (
    head.lock_waits as unknown as {
      id: string;
      sampled_over_5s: number;
      other_waiting_transactions: { pid: number }[];
    }[]
  ).find((one) => one.id === id);
  expect(report?.sampled_over_5s).toBe(0);
  expect(report?.other_waiting_transactions.map((one) => one.pid)).toEqual([964]);
});

test("P1: every writer name the recipe reads is one of the server's writer prefixes, spelled as the server's Go source spells it", () => {
  const go = [
    "../internal/dispatch/api/comment_delivery.go",
    "../internal/dispatch/api/issue_patch.go",
    "../internal/dispatch/docs/testhooks.go",
  ].map((file) => readFileSync(join(import.meta.dir, file), "utf8"));
  // Every tree defines the issue patch's and the settlement's, so the read reaches the source.
  for (const constant of ["IssuePatchApplicationName", "SettlementApplicationName"])
    expect(go.some((source) => new RegExp(`\\b${constant}\\s*=\\s*"`).test(source))).toBe(true);
  expect(serverWriterPrefixProblems(go)).toEqual([]);
  expect(new Set(Object.values(SERVER_WRITER_PREFIXES)).size).toBe(8);
  // A server that spells a writer another way than the recipe is refused by name.
  expect(
    serverWriterPrefixProblems([
      'const (\n\tCommentClaimRefreshApplicationName = "dispatch-comment-claim-refresh"\n)',
    ])
  ).toEqual([
    'the server spells CommentClaimRefreshApplicationName "dispatch-comment-claim-refresh", the recipe "dispatch-comment-refresh"',
  ]);
});

test("R12 A2: a concurrent index build's transaction open past 5 s in the measured window is listed apart with its length, never in the census, fails nothing, and the analysis tells the architect", () => {
  const build: Tx = {
    pid: 821,
    vxid: "12/21",
    from: LOAD_END + 2 * S,
    to: LOAD_END + 11 * S,
    query:
      'create index concurrently if not exists "meaning_vectors_p_alpha_hnsw" on public."meaning_vectors_p_alpha" using hnsw (embedding_prefix halfvec_cosine_ops)',
  };
  const dropped: Tx = {
    ...build,
    pid: 822,
    vxid: "12/22",
    query: 'drop index concurrently if exists public."meaning_vectors_p_alpha_hnsw"',
  };
  const result = analyze(writeRun({ transactions: [...headTries(), build, dropped] }), "head");
  expect(result.failures).toEqual([]);
  expect(result.exit).toBe(0);
  // The undo control: counted as an ordinary transaction, each would stand in the census.
  expect(result.census.transactions.filter((tx) => tx.pid === 821 || tx.pid === 822)).toEqual([]);
  expect(result.concurrent_index_builds.map((tx) => [tx.pid, tx.phase])).toEqual([
    [821, "measured"],
    [822, "measured"],
  ]);
  for (const tx of result.concurrent_index_builds)
    expect(tx.open_at_least_ms as number).toBeGreaterThan(5000);
  expect(result.concurrent_index_builds[0]?.statement).toBe(build.query);
  expect(result.notes).toContainEqual(
    expect.stringContaining(
      "2 transactions of a concurrent index build (CREATE or DROP INDEX CONCURRENTLY) stood in the window"
    )
  );
  // An ordinary index build is no concurrent one: it stays the census's.
  const plain = analyze(
    writeRun({
      transactions: [
        ...headTries(),
        {
          ...build,
          query: "create index meaning_vectors_p_alpha_id on meaning_vectors_p_alpha (id)",
        },
      ],
    }),
    "head"
  );
  expect(plain.concurrent_index_builds).toEqual([]);
  expect(plain.census.transactions).toContainEqual(expect.objectContaining({ pid: 821 }));
}, 20_000);

test("R13 1: only a sampled statement that opens with CREATE or DROP INDEX CONCURRENTLY is a concurrent index build; the words in a comment or a later clause are not, and a long transaction R3 alone saw with a build's stack stays unresolved and fails", () => {
  // An R3-only transaction has no statement, whatever its stack names.
  const build = unseenR3(
    841,
    "dispatch/store.(*Store).createMeaningVectorIndex meaning_vectors_indexes.go:160 < dispatch/store.(*Store).BuildMeaningVectorIndexes meaning_vectors_indexes.go:60 < dispatch/api.RunMeaningVectorIndexBuild"
  );
  const unseen = analyze(
    writeRun({ transactions: headTries(), r3: { Transactions: [build] } }),
    "head"
  );
  expect(unseen.exit).toBe(1);
  expect(unseen.failures).toContainEqual(
    expect.stringContaining(
      `R3 confirmed 841@${BACKEND_START}#13/841 long (9000 ms), a transaction no sample saw`
    )
  );
  // A statement that names the build in a comment, or after its own verb, is no build: its long
  // transaction stays the census's, never apart.
  for (const query of [
    "/* create index concurrently */ select * from meaning_vectors_p_alpha",
    "select 'drop index concurrently' as note from projects",
  ]) {
    const result = analyze(
      writeRun({
        transactions: [
          ...headTries(),
          { pid: 851, vxid: "12/51", from: LOAD_END + 2 * S, to: LOAD_END + 11 * S, query },
        ],
      }),
      "head"
    );
    expect(result.concurrent_index_builds).toEqual([]);
    expect(result.census.transactions).toContainEqual(expect.objectContaining({ pid: 851 }));
  }
  expect(CONCURRENT_INDEX_BUILD.test("  CREATE UNIQUE INDEX CONCURRENTLY x on y (z)")).toBe(true);
}, 20_000);

test("R12 A3: a partition attach open past 5 s in the measured window fails the head as the meaning-default path's transaction; one under 5 s passes", () => {
  const attach: Tx = {
    pid: 831,
    vxid: "12/31",
    from: LOAD_END + 2 * S,
    to: LOAD_END + 11 * S,
    query:
      "alter table public.meaning_vectors attach partition public.\"meaning_vectors_p_beta\" for values in ('BETA')",
  };
  const long = analyze(writeRun({ transactions: [...headTries(), attach] }), "head");
  expect(long.exit).toBe(1);
  expect(long.failures).toEqual([
    expect.stringMatching(
      /^a meaning-default-lock transaction \(pid 831, vxid 12\/31,.*was open at least/
    ),
  ]);
  // The undo control: judged as an ordinary census transaction, it would fail nothing.
  expect(long.census.transactions.filter((tx) => tx.pid === 831)).toEqual([]);
  const lock = analyze(
    writeRun({
      transactions: [
        ...headTries(),
        {
          ...attach,
          query: "lock table only public.meaning_vectors_default in access exclusive mode nowait",
        },
      ],
    }),
    "head"
  );
  expect(lock.failures).toEqual([
    expect.stringMatching(/^a meaning-default-lock transaction \(pid 831,/),
  ]);
  const short = analyze(
    writeRun({ transactions: [...headTries(), { ...attach, to: LOAD_END + 4 * S }] }),
    "head"
  );
  expect(short.failures).toEqual([]);
  expect(short.exit).toBe(0);
}, 20_000);

const MEANING_INVOCATION = { what: "w", started_us: 0, ended_us: 0, status: null, detail: "" };

/**
 * meaningFigures is one server transaction of a case: its start logged, its upper end 300 ms after
 * it, its own lines as long, 1,000 pages read or hit.
 */
function meaningFigures(key: string, change: Partial<MeaningFigures> = {}): MeaningFigures {
  return {
    statement: "the server's transaction",
    key,
    backend_pid: 7,
    vxid: "3/1",
    rows: 1,
    blocks_read: 100,
    read_ms: 100,
    ms_per_block_read: 1,
    blocks_touched: 1000,
    unsized: [],
    started_ms: 1000,
    start_by: "sampled",
    length_ms: 300,
    ran_ms: change.length_ms ?? 300,
    ...change,
  };
}

/** meaningBatch is one of B1's fill batches of the server's: 200 copies inserted. */
function meaningBatch(
  kind: string,
  index: number,
  lengthMs: number,
  change: Partial<FillBatch> = {}
): FillBatch {
  return {
    ...meaningFigures(`7@1797000000#3/${kind}-${index}`, { length_ms: lengthMs }),
    kind,
    size: 200,
    written: 200,
    refused: false,
    timed_out: false,
    ...change,
  };
}

const MEANING_FILL = { size: 200, source: "the server's default" };

test("R13 B1: the fill batch case needs 20 batches with copies inserted in each kind, each under 2.5 s by its elapsed length and by its upper estimate; a refused batch counts apart, a failed one fails, a batch past the sized span or with no buffer count proves nothing", () => {
  const kinds = ["ask_part", "comment_block", "document_block", "issue", "message_block"];
  const fillKinds = kinds.map((kind) => ({
    kind,
    sources: 4400,
    advances: 20,
    ended: false,
    cold: { applied: true, qualified: true, detail: "x" },
  }));
  const fast = kinds.flatMap((kind) =>
    Array.from({ length: 20 }, (_, index) => meaningBatch(kind, index, 100 + index * 10))
  );
  const refused = meaningBatch("issue", 99, 3, {
    refused: true,
    error: "meaning vector fill span has a key a writer holds",
    written: null,
  });
  const judged = (batches: FillBatch[], change: Partial<(typeof fillKinds)[number]> = {}) =>
    fillBatchCase(
      batches,
      fillKinds.map((kind) => ({ ...kind, ...change })),
      MEANING_FILL,
      0.687,
      MEANING_INVOCATION,
      false
    );
  const passed = judged([...fast, refused]);
  expect(passed).toMatchObject({ verdict: "pass", reasons: [] });
  expect(passed.witness).toMatchObject({
    fill_batch: { size: 200, source: "the server's default", uncopied_per_kind: 4400 },
    kinds: expect.arrayContaining([
      expect.objectContaining({
        kind: "issue",
        batches: 20,
        p50: 200,
        p90: 280,
        max: 290,
        estimate_ms: expect.objectContaining({ max: 687 }),
      }),
    ]),
    refused: 1,
  });
  // Elapsed under the bound, the upper estimate over it: 4,000 pages at 0.687 ms is 2,748 ms.
  const costly = meaningBatch("issue", 5, 300, { blocks_touched: 4000 });
  expect(judged([...fast, costly])).toMatchObject({
    verdict: "fail",
    reasons: [
      `${costly.key}'s upper estimate, 4000 pages read or hit at 0.687 ms each, is 2748 ms, not under 2500 ms`,
    ],
  });
  // Its control: the same batch with 3,000 pages (2,061 ms) passes.
  expect(judged([...fast, { ...costly, blocks_touched: 3000 }]).verdict).toBe("pass");
  const slow = meaningBatch("comment_block", 7, 3100);
  expect(judged([...fast, slow]).reasons).toEqual([`${slow.key} took 3100 ms, not under 2500 ms`]);
  expect(judged([...fast, meaningBatch("issue", 6, 300, { blocks_touched: null })])).toMatchObject({
    verdict: "unproven",
    reasons: [
      "1 successful batches have no buffer counts in the statement log, so no upper estimate",
    ],
  });
  expect(judged([...fast, meaningBatch("issue", 8, 300, { size: 400 })]).reasons).toEqual([
    "1 batches ran past the 200 rows (the server's default) the case sized its uncopied span for",
  ]);
  const timedOut = meaningBatch("issue", 9, 3500, {
    error: "canceling statement due to statement timeout",
    written: null,
    timed_out: true,
  });
  expect(judged([...fast, timedOut]).reasons).toEqual([
    `a batch of 200 rows (${timedOut.key}) passed its 3.5 s statement bound and rolled back`,
  ]);
  // A batch that inserted nothing (its copies stood) is no successful batch.
  const empty = fast.map((batch) => (batch.kind === "issue" ? { ...batch, written: 0 } : batch));
  expect(judged(empty).reasons).toEqual([
    "issue: 0 successful batches with copies inserted, not the 20 B1 needs",
  ]);
  expect(
    judged(
      fast.filter((batch) => batch.kind !== "issue"),
      { ended: true }
    ).reasons
  ).toEqual([
    "issue: 0 successful batches with copies inserted, not one before the fill ended the kind",
  ]);
  // fillBatchCase judges the batches alone; the resets' qualification is judged around it
  // (requireCold, R16 6).
  expect(
    judged(fast, { cold: { applied: false, qualified: false, detail: "no hint" } }).verdict
  ).toBe("pass");
});

test("R13 B1: meaning-cases sizes its uncopied span from the server's batch setting, the server's default where it is unset, and refuses one the server would refuse", () => {
  expect(meaningFillBatch(undefined)).toEqual({ size: 200, source: "the server's default" });
  expect(meaningFillBatch(" ")).toEqual({ size: 200, source: "the server's default" });
  expect(meaningFillBatch("400")).toEqual({ size: 400, source: "DISPATCH_MEANING_FILL_BATCH" });
  for (const raw of ["0", "-5", "2.5", "many"])
    expect(() => meaningFillBatch(raw)).toThrow("is no positive whole number of sources");
});

test("R13 bounded: a meaning case judges each committed transaction by its elapsed length and its upper estimate, fails one its own timeout ended, and is unproven on one with no buffer count or no proven end", () => {
  const judged = (figures: MeaningFigures[]) =>
    meaningBoundedCase("meaning-repair-cold", "s", figures, 2500, 0.687, MEANING_INVOCATION, {});
  const quick = meaningFigures("7@1#3/1");
  expect(judged([quick])).toMatchObject({ verdict: "pass", reasons: [] });
  expect(judged([quick]).witness).toMatchObject({
    transactions: [expect.objectContaining({ estimate_ms: 687 })],
    largest_estimate_ms: 687,
    floor_ms: 0.687,
  });
  // Elapsed 300 ms passes; 3,700 pages charged cold (2,541.9 ms) fail it.
  expect(judged([meaningFigures("7@1#3/2", { blocks_touched: 3700 })])).toMatchObject({
    verdict: "fail",
    reasons: [
      "7@1#3/2's upper estimate, 3700 pages read or hit at 0.687 ms each, is 2542 ms, not under 2500 ms",
    ],
  });
  expect(judged([meaningFigures("7@1#3/3", { length_ms: 2600 })]).reasons).toEqual([
    "7@1#3/3 took 2600 ms, not under 2500 ms",
  ]);
  expect(
    judged([
      quick,
      meaningFigures("7@1#3/4", { error: "terminating connection due to transaction timeout" }),
    ]).verdict
  ).toBe("fail");
  expect(judged([meaningFigures("7@1#3/5", { blocks_touched: null })])).toMatchObject({
    verdict: "unproven",
    reasons: ["1 transactions have no buffer counts in the statement log, so no upper estimate"],
  });
  expect(judged([meaningFigures("7@1#3/6", { length_ms: null })]).reasons).toEqual([
    "1 transactions have no end the statement log bounds",
  ]);
  expect(judged([]).reasons).toEqual(["no transaction of it ran whole"]);
  expect(estimateMs({ blocks_touched: null }, 0.687)).toBeNull();
});

/**
 * activityRecord is a case log's finalized sampler record: its first and last successful reads
 * at firstUs and lastUs (each a point), the gaps given and the sightings given.
 */
function activityRecord(
  sightings: ActivitySighting[],
  firstUs: number,
  lastUs: number,
  gaps: ActivityRecord["gaps"] = []
): ActivityRecord {
  return {
    started_us: firstUs,
    stopped_us: lastUs,
    first_read: { from_us: firstUs, to_us: firstUs },
    last_read: { from_us: lastUs, to_us: lastUs },
    reads: 2,
    failed_reads: 0,
    gaps,
    sightings,
  };
}

/** sightingOf is a sighting of transaction tx's own session and virtual transaction at xactUs. */
function sightingOf(
  tx: ServerTransaction,
  xactUs: number,
  change: Partial<ActivitySighting> = {}
): ActivitySighting {
  const read = { from_us: xactUs, to_us: xactUs };
  return {
    pid: tx.pid,
    backend_start_us: tx.session_start_s * 1_000_000,
    vxid: tx.vxid,
    xact_start_us: xactUs,
    first_seen: read,
    last_seen: read,
    ...change,
  };
}

/**
 * sampledAtLoggedStarts is transactions as a case's activity sampler with no gap proves them when
 * it saw each open from its logged start, so a length runs from the start the log shows.
 */
function sampledAtLoggedStarts(transactions: ServerTransaction[]): ServerTransaction[] {
  const ends = transactions.map((tx) => ((tx.ended_ms ?? tx.last_ms) + 1) * 1000);
  return sampledStarts(
    transactions,
    activityRecord(
      transactions.map((tx) => sightingOf(tx, tx.started_ms * 1000)),
      Math.min(0, ...transactions.map((tx) => tx.started_ms * 1000)),
      Math.max(0, ...ends)
    )
  ).transactions;
}

/** serverTx is one transaction of a server's session as the statement log shows it. */
function serverTx(change: Partial<ServerTransaction> = {}): ServerTransaction {
  return {
    key: "7@1797000000#3/1",
    pid: 7,
    session_start_s: 1797000000,
    vxid: "3/1",
    xid: null,
    app: "envoy-dispatch",
    started_ms: 1000,
    start_logged: true,
    ended_ms: 1300,
    last_ms: change.ended_ms ?? 1300,
    outcome: "committed",
    statements: [],
    errors: [],
    plans: [],
    utility: [],
    ...change,
  };
}

/** serverPlan is one of a server transaction's plans: 900 pages read or hit, 90 of them read. */
function serverPlan(
  query: string,
  change: Partial<ServerTransaction["plans"][number]> = {}
): ServerTransaction["plans"][number] {
  return {
    query,
    nested: false,
    context_function: null,
    own_pages: false,
    modified_rows: null,
    inserted_rows: null,
    returned_rows: 1,
    blocks_touched: 900,
    blocks_read: 90,
    read_ms: 60,
    ...change,
  };
}

const FILL_TEXT = "select written, done, paused from public.meaning_vectors_fill_batch($1)";

test("R13 cold: the server's fill batch is read from its own transaction, its size from its bound parameter, its copies from its nested insert's rows inserted and its pages from its own plan; a refusal and a statement timeout are told apart", () => {
  const batch = serverTx({
    statements: [
      {
        text: "select set_config('statement_timeout', $1, true), set_config('lock_timeout', '1ms', true)",
        params: "parameters: $1 = '3500'",
        at_ms: 1000,
        ended_ms: 1001,
      },
      { text: FILL_TEXT, params: "parameters: $1 = '200'", at_ms: 1001, ended_ms: 1300 },
    ],
    plans: [
      serverPlan("select set_config('statement_timeout', $1, true)", { blocks_touched: 0 }),
      serverPlan(FILL_TEXT),
      serverPlan("insert into public.meaning_vectors as v (project_key, kind, id) select 1", {
        nested: true,
        inserted_rows: 180,
        modified_rows: 200,
      }),
    ],
  });
  expect(fillBatchOf(batch, "issue")).toMatchObject({
    kind: "issue",
    size: 200,
    written: 180,
    refused: false,
    timed_out: false,
    blocks_touched: 900,
    length_ms: 300,
  });
  const refusedText = "meaning vector fill span has a key a writer holds";
  expect(
    fillBatchOf(
      {
        ...batch,
        outcome: "rolled back",
        ended_ms: 1003,
        errors: [{ at_ms: 1003, text: refusedText }],
      },
      "issue"
    )
  ).toMatchObject({ refused: true, timed_out: false, written: null, error: refusedText });
  expect(
    fillBatchOf(
      {
        ...batch,
        outcome: "rolled back",
        errors: [{ at_ms: 4500, text: "canceling statement due to statement timeout" }],
      },
      "issue"
    )
  ).toMatchObject({ refused: false, timed_out: true });
  expect(
    fillBatchOf(
      serverTx({ statements: [{ text: "select 1", params: null, at_ms: 1, ended_ms: 2 }] }),
      "issue"
    )
  ).toBeNull();
  // A plan's top node holds the whole statement's pages, shared and local, read and hit.
  const text = "select last_id, changed from public.meaning_vectors_repair_owner_batch($1, $2)";
  const log = [
    witnessLine("05.000", 31, "9/4", "LOG", "statement: begin"),
    witnessLine("05.010", 31, "9/4", "LOG", `execute s1: ${text}`),
    witnessLine(
      "05.300",
      31,
      "9/4",
      "LOG",
      `duration: 290.000 ms  plan:\n\tQuery Text: ${text}\n\tFunction Scan on meaning_vectors_repair_owner_batch  (actual rows=1.00 loops=1)\n\t  Buffers: shared hit=3000 read=600 dirtied=4, local hit=20 read=5\n\t  I/O Timings: shared read=420.5`
    ),
    witnessLine("05.400", 31, "9/4", "LOG", "statement: commit"),
    witnessLine("05.401", 31, "9/4", "LOG", "duration: 0.200 ms"),
  ].join("\n");
  const [repair] = serverTransactions(log);
  expect(repair?.outcome).toBe("committed");
  expect(repair?.plans).toEqual([
    expect.objectContaining({ blocks_touched: 3625, blocks_read: 600 }),
  ]);
  const figures = txFigures(repair as ServerTransaction, "a repair batch");
  expect(figures).toMatchObject({ blocks_touched: 3625, blocks_read: 600 });
  expect(estimateMs(figures, 0.687)).toBe(2490.375);
});

test("R13 cold: the cold reset's page-cache hint names its command first, as short-transactions.sh reads it, and --postgres-control after it", () => {
  const tools = { recipeSh: "/r/st.sh", control: "/scratch/ctl", data: "/pg", work: "/w" };
  const argv = pageCacheArgv(tools, "16384", "/w/r.json", "/w/o.json");
  expect(argv.slice(0, 6)).toEqual([
    "bash",
    "/r/st.sh",
    "postgres-act",
    "--postgres-control",
    "/scratch/ctl",
    "page-cache",
  ]);
  expect(argv.slice(6)).toEqual([
    "--running",
    "true",
    "--data",
    "/pg",
    "--database-oid",
    "16384",
    "--relations",
    "/w/r.json",
    "--out",
    "/w/o.json",
  ]);
  expect(pageCacheArgv({ ...tools, control: "" }, "1", "r", "o").slice(2, 4)).toEqual([
    "postgres-act",
    "page-cache",
  ]);
});

test("R13 14: a sampled request whose own transaction the statement log shows refused within 1 s is a bounded refusal, the try's 1 ms backstop at work; one refused later, one not refused and one with no backend start are not", () => {
  const start = 0x6b1f90b1 * 1_000_000;
  const log = [
    witnessLine("07.000", 41, "8/3", "LOG", "execute s1: with v as (select 1)"),
    witnessLine("07.001", 41, "8/3", "ERROR", "canceling statement due to lock timeout"),
    witnessLine("07.001", 41, "8/3", "STATEMENT", "with v as (select 1)"),
    witnessLine("09.000", 42, "9/3", "LOG", "execute s1: with v as (select 1)"),
    witnessLine("10.500", 42, "9/3", "ERROR", "canceling statement due to lock timeout"),
    witnessLine("10.500", 42, "9/3", "STATEMENT", "with v as (select 1)"),
    witnessLine("11.000", 43, "10/3", "LOG", "execute s1: with v as (select 1)"),
    witnessLine("11.200", 43, "10/4", "LOG", "statement: select 1"),
  ].join("\n");
  const requests = [
    { pid: 41, backend_start_us: start, vxid: "8/3" },
    { pid: 42, backend_start_us: start, vxid: "9/3" },
    { pid: 43, backend_start_us: start, vxid: "10/3" },
    { pid: 41, backend_start_us: null, vxid: "8/3" },
  ];
  expect(boundedRefusals(log, requests)).toEqual([
    {
      pid: 41,
      backend_start_us: start,
      vxid: "8/3",
      length_ms: 1,
      proven: false,
      error: "canceling statement due to lock timeout",
    },
  ]);
});

test("R13 B2: the server's commit is found by the issue it carries and counts only where its update wrote the row", () => {
  const params = "parameters: $1 = '{issue,issue}', $2 = '{LW-12,LW-3}'";
  expect(arrayParamHas(params, "LW-12")).toBe(true);
  expect(arrayParamHas(params, "LW-3")).toBe(true);
  expect(arrayParamHas(params, "LW-1")).toBe(false);
  expect(arrayParamHas(null, "LW-3")).toBe(false);
  const commitText =
    "with v as ( select * from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as v(kind, id, content_hash, embedding) ), locked as materialized (select 1)";
  const commit = (modified: number, outcome: ServerTransaction["outcome"] = "committed") =>
    serverTx({ outcome, plans: [serverPlan(commitText, { modified_rows: modified })] });
  expect(commitWrote(commit(1))).toBe(true);
  // The held row's commit, which wrote nothing, and a rolled back one count as no write.
  expect(commitWrote(commit(0))).toBe(false);
  expect(commitWrote(commit(1, "rolled back"))).toBe(false);
});

test("R13 D: a fill try drive passes where the server's batch in the hold was refused within 1 s and the held row's copy was written after the release; an unbounded wait, a late refusal, a failure or no copy after fails, and a hold not past 5 s or a batch that never met the lock proves nothing", () => {
  const drive = (change: Partial<TryDrive> = {}): TryDrive => ({
    holder: "begin; select 1",
    held_ms: 6000,
    waits: [],
    during: {
      key: "7@1#3/1",
      length_ms: 2,
      refused_after_ms: 2,
      start_by: "interval",
      outcome: "refused",
      detail: "a key a writer holds",
    },
    after: { key: "7@1#3/2", length_ms: 300, written: 180 },
    refusals: [],
    copied_us: 9,
    passed_us: 8,
    observed_us: 0,
    released_us: 0,
    ...change,
  });
  const judged = (change: Partial<TryDrive>) =>
    tryDriveCase("meaning-fill-row-try", "w", drive(change), MEANING_INVOCATION);
  expect(judged({})).toMatchObject({ verdict: "pass", reasons: [] });
  // A sighting of the 1 ms backstop before it refused is a bounded refusal, no wait.
  expect(judged({ waits: [{ pid: 7, vxid: "3/1", bounded: true }] }).verdict).toBe("pass");
  expect(judged({ waits: [{ pid: 7, vxid: "3/1", bounded: false }] })).toMatchObject({
    verdict: "fail",
    reasons: [
      "the server's batch waited on the held lock (pid 7 3/1) while the holder held it, where the head refuses at once",
    ],
  });
  expect(
    judged({
      during: {
        key: "k",
        length_ms: 1500,
        refused_after_ms: 1500,
        start_by: "interval",
        outcome: "refused",
        detail: "lock timeout",
      },
    }).reasons
  ).toEqual(["the server's batch answered its refusal after 1500 ms, not within 1000 ms"]);
  expect(
    judged({
      during: {
        key: "k",
        length_ms: 30,
        refused_after_ms: null,
        start_by: "interval",
        outcome: "error",
        detail: "boom",
      },
    }).reasons
  ).toEqual(["the server's batch in the hold failed otherwise than by a refusal: boom"]);
  expect(judged({ copied_us: null, passed_us: null }).reasons).toEqual([
    `the held row's copy was not written with its vector, model and owner within ${WRITER_BOUNDS.commit.bound_s} s of the release`,
  ]);
  expect(judged({ held_ms: 4000 }).verdict).toBe("unproven");
  expect(judged({ during: null }).verdict).toBe("unproven");
  expect(
    judged({
      during: {
        key: "k",
        length_ms: 300,
        refused_after_ms: null,
        start_by: "interval",
        outcome: "written",
        detail: "wrote 180 copies",
      },
    }).verdict
  ).toBe("unproven");
});

/** logAt is a statement log second of witnessLine's minute as milliseconds since the epoch. */
function logAt(seconds: number): number {
  return Date.parse("2026-12-14T05:00:00.000Z") + seconds * 1000;
}

test("R14 3: a server transaction with no xid, or ended in an error, ends only at the next line its backend logged, so an end bounded past the case's bound is unproven and one its own lines prove long fails", () => {
  const text = "select last_id, changed from public.meaning_vectors_repair_owner_batch($1, $2)";
  const plan = `duration: 290.000 ms  plan:\n\tQuery Text: ${text}\n\tFunction Scan on meaning_vectors_repair_owner_batch  (actual rows=1.00 loops=1)\n\t  Buffers: shared hit=30 read=6`;
  const log = [
    witnessLine("05.000", 31, "9/4", "LOG", `duration: 0.500 ms  bind s1: ${text}`),
    witnessLine("05.000", 31, "9/4", "LOG", `execute s1: ${text}`),
    witnessLine("05.300", 31, "9/4", "LOG", plan, 812),
    witnessLine("05.300", 31, "9/4", "LOG", "duration: 300.000 ms", 812),
    witnessLine("06.000", 32, "8/2", "LOG", `duration: 0.500 ms  bind s1: ${text}`),
    witnessLine("06.000", 32, "8/2", "LOG", `execute s1: ${text}`),
    witnessLine("06.001", 32, "8/2", "ERROR", "canceling statement due to lock timeout"),
    witnessLine("06.001", 32, "8/2", "STATEMENT", text),
    witnessLine("06.002", 32, "", "LOG", "disconnection: session time: 0:00:01.002"),
    witnessLine("09.000", 31, "9/5", "LOG", "statement: select 1"),
    witnessLine("09.001", 31, "9/5", "LOG", "duration: 1.000 ms"),
  ].join("\n");
  const read = serverTransactions(log).filter((one) => one.vxid !== "9/5");
  const tx = (vxid: string, from: ServerTransaction[]) =>
    from.find((one) => one.vxid === vxid) as ServerTransaction;
  // The repair's own lines end at 05.300; only its backend's next line, 4 s on, bounds its end.
  expect(tx("9/4", read)).toMatchObject({
    xid: "812",
    outcome: "committed",
    started_ms: logAt(5) - 0.5,
    start_logged: true,
    ended_ms: logAt(9),
    last_ms: logAt(5.3),
  });
  expect(tx("8/2", read)).toMatchObject({ outcome: "rolled back", ended_ms: logAt(6.002) });
  const judged = (transactions: ServerTransaction[]) =>
    meaningBoundedCase(
      "meaning-repair-cold",
      "s",
      sampledAtLoggedStarts(transactions).map((one) => txFigures(one, "a repair batch")),
      2500,
      0.687,
      MEANING_INVOCATION,
      {}
    );
  expect(judged(read)).toMatchObject({
    verdict: "unproven",
    reasons: [
      `${tx("9/4", read).key}'s upper end, the next line its backend logged, came 4001 ms after its start, not under 2500 ms`,
    ],
  });
  const bounded = (change: Partial<MeaningFigures>) =>
    meaningBoundedCase(
      "c",
      "s",
      [meaningFigures("7@1#3/9", { length_ms: 4000, ...change })],
      2500,
      0.687,
      MEANING_INVOCATION,
      {}
    );
  expect(bounded({ ran_ms: 3000 })).toMatchObject({
    verdict: "fail",
    reasons: ["7@1#3/9 took 3000 ms, not under 2500 ms"],
  });
  expect(bounded({ length_ms: 2000, ran_ms: 300 }).verdict).toBe("pass");

  // A refusal is timed by its error line, which ends its lock wait, whatever its bound end.
  const refusal = serverTx({
    ended_ms: 6000,
    outcome: "rolled back",
    statements: [{ text: "with v as (select 1)", params: null, at_ms: 1000, ended_ms: null }],
    errors: [{ at_ms: 1002, text: "canceling statement due to lock timeout" }],
  });
  expect(refusedAfterMs(refusal)).toEqual({ ms: 2, proven: false });
  expect(refusedAfterMs(serverTx())).toBeNull();
  const tryDrive: TryDrive = {
    holder: "begin; select 1",
    held_ms: 6000,
    waits: [],
    during: {
      key: "7@1#3/1",
      length_ms: 1500,
      refused_after_ms: 2,
      start_by: "interval",
      outcome: "refused",
      detail: "a key a writer holds",
    },
    after: { key: "7@1#3/2", length_ms: 300, written: 180 },
    refusals: [],
    copied_us: 9,
    passed_us: null,
    observed_us: 0,
    released_us: 0,
  };
  expect(tryDriveCase("meaning-fill-row-try", "w", tryDrive, MEANING_INVOCATION).verdict).toBe(
    "pass"
  );
  // A diagnostic's PostgreSQL records commit timestamps only where postgres-start is asked to.
  const start = (value: string) =>
    Bun.spawnSync([
      "bash",
      join(import.meta.dir, "short-transactions.sh"),
      "postgres-start",
      "--pgbin",
      "/nonexistent",
      "--dir",
      "/nonexistent-dir",
      "--port",
      "1",
      "--commit-timestamps",
      value,
    ]);
  const refused = start("maybe");
  expect(refused.exitCode).toBe(2);
  expect(refused.stderr.toString()).toContain("--commit-timestamps takes on or off");
  // The control: on passes the flag's check and stops at the missing binaries.
  const accepted = start("on");
  expect(accepted.exitCode).not.toBe(0);
  expect(accepted.stderr.toString()).toContain(
    "--pgbin '/nonexistent/initdb' is not an executable"
  );
});

test("R14 4: a transaction's pages are its top plans', each holding its nested statements', and the nested plans no top node holds: an AFTER trigger's (from pg_trigger) and a DO block's; a function's plan run inside a node is not counted twice", () => {
  const plan = (query: string, node: string, hit: number, read: number) =>
    `duration: 10.000 ms  plan:\n\tQuery Text: ${query}\n\t${node}  (actual rows=1.00 loops=1)\n\t  Buffers: shared hit=${hit} read=${read}`;
  const update = "update embeddings set embedding = $1 where kind = 'issue' and id = $2";
  const sync = "insert into public.meaning_vectors (kind, id) values ('issue', 'A-1')";
  const inner = "select 1 from public.meaning_vectors_fill";
  const nop = "delete from only public.meaning_vectors_default where false";
  const log = [
    witnessLine("05.000", 31, "9/4", "LOG", `execute s1: ${update}`),
    witnessLine("05.100", 31, "9/4", "LOG", plan(inner, "Seq Scan on meaning_vectors_fill", 7, 0)),
    witnessLine(
      "05.100",
      31,
      "9/4",
      "CONTEXT",
      `SQL statement "${inner}" PL/pgSQL function public.embedding_touch() line 3 at PERFORM`
    ),
    witnessLine("05.200", 31, "9/4", "LOG", plan(sync, "Insert on meaning_vectors", 400, 40)),
    witnessLine(
      "05.200",
      31,
      "9/4",
      "CONTEXT",
      `SQL statement "${sync}" PL/pgSQL function public.meaning_vectors_sync() line 5 at SQL statement`
    ),
    witnessLine("05.300", 31, "9/4", "LOG", plan(update, "Update on embeddings", 1000, 100), 812),
    witnessLine("05.300", 31, "9/4", "LOG", "duration: 300.000 ms", 812),
    witnessLine("06.000", 31, "9/5", "LOG", `statement: do $$ begin ${nop}; end $$`),
    witnessLine("06.010", 31, "9/5", "LOG", plan(nop, "Delete on meaning_vectors_default", 3, 0)),
    witnessLine(
      "06.010",
      31,
      "9/5",
      "CONTEXT",
      `SQL statement "${nop}" PL/pgSQL function inline_code_block line 1 at SQL statement`
    ),
    witnessLine("06.011", 31, "9/5", "LOG", "duration: 11.000 ms"),
  ].join("\n");
  const read = serverTransactions(log);
  const [write, probe] = markAfterTriggers(read, new Set(["meaning_vectors_sync"]));
  expect(write?.plans.map((one) => [one.context_function, one.nested, one.own_pages])).toEqual([
    ["embedding_touch", true, false],
    ["meaning_vectors_sync", true, true],
    [null, false, false],
  ]);
  expect(txFigures(write as ServerTransaction, "the embedding commit").blocks_touched).toBe(1540);
  // The undo control: with no AFTER trigger read from pg_trigger, its 440 pages are left out.
  expect(txFigures(read[0] as ServerTransaction, "the embedding commit").blocks_touched).toBe(1100);
  // The DO block has no plan of its own: its statement's plan is its pages, and no utility.
  expect(probe?.utility).toEqual([]);
  expect(txFigures(probe as ServerTransaction, "a probe").blocks_touched).toBe(3);
});

test("R14 5: a utility statement is charged one full scan of every relation it names and their indexes, an attach also its parent's default partition; one the recipe cannot size leaves the estimate incomplete and the case unproven", () => {
  const attach = `alter table public.meaning_vectors attach partition "public"."meaning_vectors_beta" for values in ('BETA')`;
  const log = [
    witnessLine("05.000", 31, "9/4", "LOG", "statement: begin"),
    witnessLine(
      "05.001",
      31,
      "9/4",
      "LOG",
      "statement: lock table only public.meaning_vectors_default in access exclusive mode"
    ),
    witnessLine("05.002", 31, "9/4", "LOG", `statement: ${attach}`),
    witnessLine("05.900", 31, "9/4", "LOG", "statement: commit", 812),
    witnessLine("05.901", 31, "9/4", "LOG", "duration: 1.000 ms", 812),
    witnessLine("06.000", 31, "9/5", "LOG", "statement: begin"),
    witnessLine(
      "06.001",
      31,
      "9/5",
      "LOG",
      "statement: create table public.p (a int) partition by list (a)"
    ),
    witnessLine(
      "06.002",
      31,
      "9/5",
      "LOG",
      "statement: create table public.x partition of public.meaning_vectors for values in ('X')"
    ),
    witnessLine("06.003", 31, "9/5", "LOG", "statement: commit"),
  ].join("\n");
  const read = serverTransactions(log);
  expect(read.map((tx) => tx.utility.map((one) => one.relations))).toEqual([
    [["public.meaning_vectors", '"public"."meaning_vectors_beta"']],
    [["public.p"], ["public.x", "public.meaning_vectors"]],
  ]);
  const [tx] = withCommitTimes(read.slice(0, 1), new Map([["812", logAt(5.9)]]));
  const pages = new Map([
    ["public.meaning_vectors", 0],
    ['"public"."meaning_vectors_beta"', 120],
    ["meaning_vectors_default", 7400],
  ]);
  const defaults = new Map([["public.meaning_vectors", "meaning_vectors_default"]]);
  const judged = (sizedPages: Map<string, number>, sizedDefaults: Map<string, string>) =>
    meaningBoundedCase(
      "meaning-attach-move",
      "s",
      sampledAtLoggedStarts(sizeUtility([tx as ServerTransaction], sizedPages, sizedDefaults)).map(
        (one) => txFigures(one, "the server's partition attach")
      ),
      5000,
      0.687,
      MEANING_INVOCATION,
      {}
    );
  // 7,520 pages at 0.687 ms is 5,166 ms: the attach's validation scan of the default fails it.
  expect(judged(pages, defaults)).toMatchObject({
    verdict: "fail",
    reasons: [
      `${tx?.key}'s upper estimate, 7520 pages read or hit at 0.687 ms each, is 5166 ms, not under 5000 ms`,
    ],
  });
  // The undo control: without the default partition's scan the attach passes.
  expect(judged(pages, new Map()).verdict).toBe("pass");
  expect(judged(new Map(), defaults)).toMatchObject({
    verdict: "unproven",
    reasons: [
      `1 transactions have a utility statement whose relations the recipe could not size (${attach}), so their estimate is incomplete`,
    ],
  });
});

test("R14 6: a bounded case keeps every attempt: a refusal is exempt only where the next line its backend logged came within the bound, fails where its own lines prove it ran past it, and is unproven otherwise", () => {
  const refusal = (key: string, change: Partial<MeaningFigures> = {}) =>
    meaningFigures(key, {
      error: "canceling statement due to lock timeout",
      length_ms: 4,
      ran_ms: 2,
      ...change,
    });
  const judged = (figures: MeaningFigures[]) =>
    meaningBoundedCase("meaning-commit-graphs", "s", figures, 2500, 0.687, MEANING_INVOCATION, {});
  const commit = meaningFigures("7@1#3/1");
  expect(judged([commit, refusal("7@1#3/2")])).toMatchObject({
    verdict: "pass",
    reasons: [],
    witness: { exempt_refusals: ["7@1#3/2"] },
  });
  expect(judged([commit, refusal("7@1#3/3", { length_ms: 3000 })])).toMatchObject({
    verdict: "unproven",
    reasons: [
      "a refusal (7@1#3/3) is bounded only by the next line its backend logged 3000 ms after its start, not under 2500 ms",
    ],
  });
  expect(judged([commit, refusal("7@1#3/4", { length_ms: 3000, ran_ms: 2600 })])).toMatchObject({
    verdict: "fail",
    reasons: ["a refusal (7@1#3/4) ran 2600 ms by its own lines, not under 2500 ms"],
  });
  expect(judged([commit, meaningFigures("7@1#3/5", { length_ms: 2600 })]).verdict).toBe("fail");
});

test("R14 12: a fill try drive arms its holder before it resumes the server's fill, and where the holder holds the fill's own row the fill's lease gates the pass until the holder stands", () => {
  expect(tryDriveOrder(false)).toEqual(["arm", "resume"]);
  expect(tryDriveOrder(true)).toEqual(["gate", "resume", "arm", "ungate"]);
});

test("R14 13: W9's proof at the head needs the issue's task-progress stamp written again by a later publish, not its count's version alone", () => {
  const head = taskProgressProof({ o: { key: "A-1", stampRemoved: "true" } });
  const base = taskProgressProof({ o: { key: "A-1" } });
  expect(head).toMatchObject({ params: ["A-1"] });
  expect("sql" in head ? head.sql : "").toContain("issue_task_progress_rules");
  expect("sql" in base ? base.sql : "").not.toContain("issue_task_progress_rules");
  expect(SITES.find((site) => site.id === "meaning-task-progress-try")?.proof).toBe(
    taskProgressProof
  );
});

/** livenessHistory is a refused owner's history, each event at its second of the fixture. */
function livenessHistory(...events: [number, "refused" | "written"][]): LivenessHistory {
  return events.map(([at, what]) => ({ at_us: at * S, what }));
}

/** debtToken is one owed period's debt as a read captured it at atUs, the epoch where not given. */
function debtToken(token: string | null, atUs = 0): DebtToken {
  return { at_us: atUs, token };
}

test("R14 7: the liveness record of every converted writer comes from the staged drives and B5 together: each owed period must end in its own debt written within its writer's bound, and a writer never seen refused and then written leaves it unproven", () => {
  const owner = (
    site: string,
    name: string,
    history: LivenessHistory,
    observedS = 1000
  ): LivenessOwner => ({
    site,
    owner: name,
    source: "B5",
    history,
    tokens: history
      .filter((event) => event.what === "refused")
      .map(() => debtToken('{"captured":true}')),
    completed_us: history.at(-1)?.what === "written" ? (history.at(-1)?.at_us ?? null) : null,
    observed_us: observedS * S,
  });
  const written = livenessHistory([0, "refused"], [2, "written"]);
  const all = MAIN_WAITS_TRY_SITES.map((site) => owner(site, `issue/${site}`, written));
  expect(livenessCase(all, {}, [], MEANING_INVOCATION)).toMatchObject({
    verdict: "pass",
    reasons: [],
  });
  // The undo control: round 13's empty record passed; each writer unseen now leaves it unproven.
  const none = livenessCase([], { claim: 4 }, [], MEANING_INVOCATION);
  expect(none.verdict).toBe("unproven");
  expect(none.reasons).toHaveLength(MAIN_WAITS_TRY_SITES.length);
  expect(none.reasons).toContain(
    "the claim writer was never seen refused and then its debt written (0 owed periods of named owners, 4 refusals naming no owner)"
  );
  const rest = all.filter((one) => one.site !== "repair");
  const due = livenessCase(
    [
      ...rest,
      owner("repair", "comment_block/x", written),
      owner("repair", "comment_block/y", livenessHistory([950, "refused"])),
    ],
    {},
    [],
    MEANING_INVOCATION
  );
  expect(due).toMatchObject({
    verdict: "pass",
    witness: { sites: { repair: { owners: 2, not_yet_due: ["comment_block/y"] } } },
  });
  expect(
    livenessCase(
      [...rest, owner("repair", "comment_block/x", livenessHistory([0, "refused"]), 200)],
      {},
      [],
      MEANING_INVOCATION
    ).reasons[0]
  ).toMatch(
    /^repair comment_block\/x \(B5\) was refused at .* and its debt not written within its writer's 70 s of its refusal at .*$/
  );
  // A later refusal opens a new period and leaves the earlier write standing.
  const again = owner(
    "fill",
    "issue/A-3",
    livenessHistory([0, "refused"], [2, "written"], [500, "refused"], [590, "written"])
  );
  expect(livenessCase([...all, again], {}, [], MEANING_INVOCATION).reasons).toEqual([
    expect.stringMatching(
      /^fill issue\/A-3 \(B5\) was written 90 s after its refusal at .*, past its writer's 69.5 s$/
    ),
  ]);
  expect(livenessCase(all, {}, ["BETA"], MEANING_INVOCATION).reasons).toEqual([
    "1 projects' partitions never attached within the span: BETA",
  ]);

  // The staged drives: a lock-wait phase site its owner's refusal reached, completed by its proof,
  // and a meaning case's refusals with the drive's own proof of their work.
  const refusal = (atS: number, site: string, name: string) => ({
    at_us: atS * S,
    site,
    owner: name,
    line: "",
  });
  const commitSite = SITES.find((site) => site.tries?.site === "commit")?.id ?? "";
  const reached = {
    how: "refused try" as const,
    t_us: S,
    mono_ms: 0,
    refusal: refusal(1, "commit", "issue/W-1"),
  };
  const completion = { ok: true, detail: "", t_us: 9 * S };
  expect(lockWaitOwners([{ id: commitSite, arm: "head", reached, completion }])).toEqual([
    {
      site: "commit",
      owner: "issue/W-1",
      source: `lock-waits ${commitSite}`,
      history: livenessHistory([1, "refused"], [9, "written"]),
      tokens: [debtToken(JSON.stringify({ proof: commitSite }), 9 * S)],
      completed_us: 9 * S,
      observed_us: 9 * S,
    },
  ]);
  expect(lockWaitOwners([{ id: commitSite, arm: "base", reached, completion }])).toEqual([]);
  expect(
    lockWaitOwners([
      { id: commitSite, arm: "head", reached, completion: { ...completion, ok: false } },
    ])[0]?.history
  ).toEqual(livenessHistory([1, "refused"]));
  const proof: StagedProof = {
    site: "attach",
    owner: "BETA",
    token: '{"project":"BETA"}',
    written_us: 5 * S,
    completed_us: 5 * S,
    released_us: S,
  };
  expect(
    stagedOwners(
      "meaning-attach-move",
      [
        refusal(1, "attach", "BETA"),
        refusal(2, "attach", "BETA"),
        refusal(3, "fill", ""),
        refusal(4, "attach", "GAMMA"),
      ],
      proof,
      6 * S
    )
  ).toEqual([
    {
      site: "attach",
      owner: "BETA",
      source: "meaning-attach-move",
      history: livenessHistory([1, "refused"], [2, "refused"], [5, "written"]),
      tokens: [debtToken('{"project":"BETA"}', 6 * S)],
      completed_us: 5 * S,
      observed_us: 6 * S,
      released_us: S,
    },
    // The drive's proof is its own owner's alone: another owner's debt was captured by nothing.
    {
      site: "attach",
      owner: "GAMMA",
      source: "meaning-attach-move",
      history: livenessHistory([4, "refused"]),
      tokens: [debtToken(null, 6 * S)],
      completed_us: null,
      observed_us: 6 * S,
      released_us: S,
    },
  ]);
  expect(
    ownerlessRefusals([
      refusal(3, "fill", ""),
      refusal(4, "fill", ""),
      refusal(5, "comment-delete", ""),
    ])
  ).toEqual({ fill: 2 });
});

test("R14 8: a refused owner's embedding come all the way through is read apart from its writer's transition: an owed issue no longer owed and embedded after it, the owner's rows settled and copied with their vectors and model; a site whose debt is no embedding, or a refusal naming no owner, has none to read", () => {
  // The undo control: round 13 read any change of the fill's cursor for an ownerless refusal.
  expect(completionProbe("fill", "", 1)).toBeNull();
  expect(completionProbe("claim", "", 1)).toBeNull();
  const owed = completionProbe("owed", "issue/A-1", 5_000_000);
  expect(owed?.params).toEqual(["issue", "A-1", "5000000"]);
  expect(owed?.sql).toContain(
    "o.issue_key = $2 and (o.owed_at > to_timestamp($3::float8 / 1e6)) is not true"
  );
  expect(owed?.sql).toContain("e.embedded_at >= to_timestamp($3::float8 / 1e6)");
  // An owed text that did not change leaves the embedding as it was: its hash still the text's.
  expect(owed?.sql).toContain(`or e.content_hash = ${OWED_TEXT_HASH}`);
  expect(OWED_TEXT_HASH.replace(/\s+/g, " ")).toContain(
    "encode(sha256(convert_to( issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex') from issues i where i.key = $2"
  );
  const commit = completionProbe("commit", "comment_block/c-1", 7);
  const commitSql = commit?.sql.replace(/\s+/g, " ") ?? "";
  expect(commit?.params).toEqual(["comment_block", "c-1", "7"]);
  expect(commitSql).toContain(
    "v.model = e.model and v.embedding = e.embedding::public.halfvec(1536)"
  );
  expect(commitSql).toContain(
    "coalesce(e.pending_since, e.created_at) <= to_timestamp($3::float8 / 1e6)"
  );
  expect(commitSql).not.toContain("project_key is null");
  expect(completionProbe("project-key-fill", "issue/A-1", 7)?.sql).toContain(
    "and e.project_key is not null) is not true"
  );
  expect(completionProbe("repair", "comment_block/c-1", 7)).toBeNull();
  expect(completionProbe("attach", "BETA", 7)).toBeNull();
});

test("R12 B: meaning-cases binds its arrays as PostgreSQL literals and refuses a storage floor that is not a positive number", () => {
  expect(pgTextArray(["issue", 'a"b\\c'])).toBe('{"issue","a\\"b\\\\c"}');
  const fixture = join(work, `meaning-fixture-${runs++}.json`);
  writeFileSync(fixture, JSON.stringify({ project: "ALPHA" }));
  const run = (floor: string) =>
    Bun.spawnSync(
      [
        process.execPath,
        SCRIPT,
        "meaning-cases",
        "--url",
        "http://127.0.0.1:9",
        "--token-env",
        "ST_MEANING_TOKEN",
        "--admin-env",
        "ST_MEANING_ADMIN",
        "--fixture",
        fixture,
        "--server-log",
        "/dev/null",
        "--min-ms-per-block",
        floor,
        "--recipe-sh",
        "x",
        "--postgres-data",
        "x",
        "--work",
        "x",
        "--backup-ref",
        "x",
        "--out",
        "x",
      ],
      {
        env: {
          ...process.env,
          ST_MEANING_TOKEN: "t",
          ST_MEANING_ADMIN: "dbname='x' host='127.0.0.1' port='9' user='u' password='p'",
        },
      }
    );
  for (const floor of ["0", "-1", "fast"]) {
    const refused = run(floor);
    expect(refused.exitCode).toBe(2);
    expect(refused.stderr.toString()).toContain(
      "--min-ms-per-block must be a positive number of milliseconds"
    );
  }
});

/**
 * growingBacklog is a refusal backlog record over the fixture's window in which the pending
 * embeddings grow from 40 to 55, the commit of issue/A-1 is refused three times in the window and
 * never found written, the claim of issue/A-2 is refused three times and found written after its
 * last refusal there, the fill is refused three times naming no owner, and one commit refusal
 * falls before the window.
 */
function growingBacklog(): RefusalBacklogRecord {
  const flat = flatBacklog(T0, WINDOW_END + 2 * S);
  const refusal = (at_us: number, site: string, owner: string) => ({
    at_us,
    site,
    owner,
    line: `msg="${MAIN_WAITS_REFUSAL}" site=${site} owner=${owner}`,
  });
  const commits = [5, 10, 15].map((s) => LOAD_END + s * S);
  const claims = [6, 11, 16].map((s) => LOAD_END + s * S);
  const fills = [12, 13, 14].map((s) => LOAD_END + s * S);
  const refused = (at_us: number) => ({ at_us, what: "refused" as const });
  return {
    ...flat,
    samples: [
      flat.samples[0] as BacklogSampleFixture,
      {
        ...(flat.samples[1] as BacklogSampleFixture),
        figures: { ...(flat.samples[1] as BacklogSampleFixture).figures, pending_embeddings: 55 },
      },
    ],
    refusals: [
      refusal(T0, "commit", "issue/A-1"),
      ...commits.map((at) => refusal(at, "commit", "issue/A-1")),
      ...claims.map((at) => refusal(at, "claim", "issue/A-2")),
      ...fills.map((at) => refusal(at, "fill", "")),
    ],
    owners: [
      {
        site: "commit",
        owner: "issue/A-1",
        history: [T0, ...commits].map(refused),
        tokens: [debtToken('{"captured":true}')],
      },
      {
        site: "claim",
        owner: "issue/A-2",
        history: [...claims.map(refused), { at_us: LOAD_END + 20 * S, what: "written" }],
        tokens: [debtToken('{"captured":true}')],
      },
      { site: "fill", owner: "", history: fills.map(refused), tokens: [debtToken(null)] },
    ],
  };
}

type BacklogSampleFixture = RefusalBacklogRecord["samples"][number];

test("R14 9 10: the refusal backlog follows each backlog's first cohort by identity and each refused owner's history through the window, and fails the head where a backlog grew, a row of its cohort still owed at the end, a named owner refused 3 times in the window was never written after its latest refusal there, or no record was kept", () => {
  const section = refusalBacklogSection(growingBacklog(), WINDOW_START, WINDOW_END);
  expect(section.refusals_by_site).toMatchObject({ commit: 3, claim: 3, fill: 3, attach: 0 });
  expect(section.backlog.pending_embeddings).toMatchObject({
    start: 40,
    end: 55,
    grew: true,
    cohort: { owed: 40, followed: 40, stuck: 0, stuck_ids: [] },
    samples: [40, 55],
  });
  expect(section.refused.map((one) => [one.site, one.written_at === null, one.debt])).toEqual([
    ["commit", true, "owed"],
    ["claim", false, "owed"],
    ["fill", true, "ownerless"],
  ]);
  // The fill's refusals name no owner: no read can tell their debt, so they are never stuck.
  expect(section.stuck).toEqual([
    {
      site: "commit",
      owner: "issue/A-1",
      refused_at: [5, 10, 15].map((s) => new Date((LOAD_END + s * S) / 1000).toISOString()),
      written_at: null,
    },
  ]);
  expect(section.failures).toEqual([
    "the pending_embeddings backlog grew from 40 at the window's start to 55 at its end",
    expect.stringMatching(
      /^commit issue\/A-1 was refused 3 times in the window \(.*\) and no probe found its debt written after its latest refusal there before the window's end$/
    ),
  ]);
  const claim = (record: RefusalBacklogRecord) => record.owners[1] as RefusedOwner;
  // The undo control of finding 10: a refusal after the window, which round 13 counted as the
  // latest, leaves the in-window write standing.
  const after = growingBacklog();
  claim(after).history.push({ at_us: WINDOW_END + S, what: "refused" });
  // That refusal opens a second owed period, which the follower captures too.
  claim(after).tokens = [debtToken('{"captured":true}'), debtToken('{"captured":true}')];
  expect(refusalBacklogSection(after, WINDOW_START, WINDOW_END).stuck).toHaveLength(1);
  // A write found before the owner's latest refusal in the window, or after the window, is none.
  const early = growingBacklog();
  claim(early).history = [
    ...claim(early).history.slice(0, 3),
    { at_us: LOAD_END + 7 * S, what: "written" },
  ];
  // The follower captures the owner's second owed period too, as it reads at every sample.
  claim(early).tokens = [debtToken('{"captured":true}'), debtToken('{"captured":true}')];
  expect(
    refusalBacklogSection(early, WINDOW_START, WINDOW_END).stuck.map((one) => one.site)
  ).toEqual(["commit", "claim"]);
  const late = growingBacklog();
  claim(late).history = [
    ...claim(late).history.slice(0, 3),
    { at_us: WINDOW_END + S, what: "written" },
  ];
  expect(refusalBacklogSection(late, WINDOW_START, WINDOW_END).stuck).toHaveLength(2);
  const unread = growingBacklog();
  (unread.owners[0] as RefusedOwner).read_errors = [
    {
      period: 0,
      at_us: LOAD_END + 16 * S,
      error: "canceling statement due to statement timeout",
      cleared_us: null,
    },
  ];
  expect(refusalBacklogSection(unread, WINDOW_START, WINDOW_END).failures).toContainEqual(
    expect.stringMatching(
      /and its debt could not be read: the latest read of its period refused at .* failed at .*: canceling statement due to statement timeout$/
    )
  );
  // The undo control of finding 9: the oldest owed row drained (its age fell from 20 s to 3 s), and
  // a younger row of the cohort still owed at the end fails it.
  const stale = growingBacklog();
  stale.cohorts.owed_issues = {
    owed: 2,
    ids: ["\tB-1\t1", "\tB-2\t1"],
    left_sample: [1, null],
    truncated: false,
  };
  expect(refusalBacklogSection(stale, WINDOW_START, WINDOW_END).failures).toContainEqual(
    "1 of the 2 owed_issues rows owed at the window's start still owed the same generation at its end (\tB-2\t1)"
  );
  // A row first found gone only by a sample after the endpoint is still owed at it.
  const leftLate = growingBacklog();
  leftLate.cohorts.owed_issues = {
    owed: 2,
    ids: ["\tB-1\t1", "\tB-2\t1"],
    left_sample: [1, 2],
    truncated: false,
  };
  expect(
    refusalBacklogSection(leftLate, WINDOW_START, WINDOW_END).backlog.owed_issues.cohort
  ).toEqual({ owed: 2, followed: 2, truncated: false, stuck: 1, stuck_ids: ["\tB-2\t1"] });
  const unidentified = growingBacklog();
  unidentified.cohorts.pending_embeddings = null;
  expect(refusalBacklogSection(unidentified, WINDOW_START, WINDOW_END).failures).toContainEqual(
    "the pending_embeddings backlog's 40 rows at the window's start were not identified, so whether the window drained them is not known"
  );
  const unstarted = growingBacklog();
  unstarted.samples = unstarted.samples.map((sample, index) =>
    index === 0 ? { ...sample, at_us: WINDOW_START + S } : sample
  );
  expect(refusalBacklogSection(unstarted, WINDOW_START, WINDOW_END).failures).toContainEqual(
    "the backlogs were not read both at or before the window's start and at or after its end (refusal-backlog.json)"
  );
  // The head's analysis counts the section's failures, and keeps the section.
  const head = analyze(writeRun({ backlog: growingBacklog() }), "head");
  expect(head.exit).toBe(1);
  expect(head.failures).toEqual(section.failures);
  expect(
    (head as unknown as { refusal_backlog: { stuck: unknown[] } }).refusal_backlog.stuck
  ).toHaveLength(1);
  expect(analyze(writeRun({ backlog: null }), "head").failures).toEqual([
    "the run holds no refusal-backlog.json, so no turned try's backlog was read",
  ]);
  expect(analyze(writeRun({}), "head").failures).toEqual([]);
}, 30_000);

test("R14 3 cold restart: the start after a cold case's stop passes track_commit_timestamp as the stopped server ran it, beside the sizes and the I/O settings", () => {
  // st_admin_psql stands in for PostgreSQL: it answers each SHOW, and pg_settings' string_agg for
  // exactly the names the query lists, in name order.
  const psql = `st_admin_psql() {
  case "$2" in
    "show shared_buffers") echo 2GB ;;
    "show maintenance_work_mem") echo 1GB ;;
    *)
      local names out="" n v
      names=$(printf '%s' "$2" | grep -o "name in (.*)" | grep -o "'[a-z_]*'" | tr -d "'" | sort)
      for n in $names; do
        case $n in track_commit_timestamp) v=on ;; io_method) v=worker ;; *) v=16 ;; esac
        out+="-c $n=$v "
      done
      printf '%s\\n' "\${out% }" ;;
  esac
}`;
  const run = recipeShell(["st_restart_settings"], `${psql}\nst_restart_settings`, [], {});
  expect(run.exitCode).toBe(0);
  expect(run.stdout.toString().trim()).toBe(
    "-c shared_buffers=2GB -c maintenance_work_mem=1GB -c effective_io_concurrency=16 -c io_combine_limit=16 -c io_method=worker -c io_workers=16 -c maintenance_io_concurrency=16 -c track_commit_timestamp=on"
  );
  const failed = recipeShell(
    ["st_restart_settings"],
    "st_admin_psql() { return 1; }\nst_restart_settings",
    [],
    {}
  );
  expect(failed.exitCode).toBe(1);
});

test("R14 11: each NOWAIT writer's write again is read from the server's own line (api rowsHeldRewrite) and counted by writer in the refusal backlog", () => {
  expect(NOWAIT_REWRITE_WRITERS).toEqual([
    "issue-title-patch",
    "comment-delete",
    "message-delete",
    "issue-link-reads",
  ]);
  expect(NOWAIT_REWRITE_LINE).toBe("dispatch: a write found its rows held; writing it again");
  const line = (writer: string, owner: string, at: number) =>
    `time=${new Date(at / 1000).toISOString()} level=INFO msg="${NOWAIT_REWRITE_LINE}" writer=${writer} owner=${owner} error="lock not available (SQLSTATE 55P03)"`;
  const read = tryRefusals(
    [
      line("issue-title-patch", "LW-1", LOAD_END + 3 * S),
      line("comment-delete", "c-1", LOAD_END + 4 * S),
      line("message-delete", "m-1", LOAD_END + 5 * S),
      line("message-delete", "m-1", LOAD_END + 6 * S),
    ].join("\n")
  );
  expect(read.map((one) => [one.site, one.owner])).toEqual([
    ["issue-title-patch", "LW-1"],
    ["comment-delete", "c-1"],
    ["message-delete", "m-1"],
    ["message-delete", "m-1"],
  ]);
  const backlog = growingBacklog();
  backlog.refusals = [...backlog.refusals, ...read];
  expect(refusalBacklogSection(backlog, WINDOW_START, WINDOW_END).refusals_by_site).toMatchObject({
    commit: 3,
    "issue-title-patch": 1,
    "comment-delete": 1,
    "message-delete": 2,
  });
  expect(refusalBacklogSection(null, WINDOW_START, WINDOW_END).refusals_by_site).toMatchObject({
    "message-delete": 0,
  });
});

/** writerDrive is a staged writer drive's record: its refusal at 2 s, its debt captured, written at 9 s. */
function writerDrive(change: Partial<WriterDrive> = {}): WriterDrive {
  return {
    id: "meaning-retry-try",
    site: "retry",
    owner: "comment_block/c-1",
    held_us: { from: S, to: 8 * S },
    reached_us: 2 * S,
    refusals: [{ at_us: 2 * S, site: "retry", owner: "comment_block/c-1", line: "" }],
    token: '[{"id":"c-1#0"}]',
    written_us: 9 * S,
    completed_us: 12 * S,
    observed_us: 20 * S,
    attempts: 1,
    throttle_arms: [],
    unstaged: null,
    ...change,
  };
}

test("R15 1: a commit timestamp raises a transaction's lower end only: it passes only where the next line its backend logged came within the bound, fails where its stamp is past it, and is unproven between", () => {
  const text = "update public.embeddings set embedding = $1 where kind = 'issue' and id = $2";
  const judged = (next: string, commitS: number) => {
    const log = [
      witnessLine("05.000", 41, "7/1", "LOG", `duration: 0.000 ms  bind s1: ${text}`),
      witnessLine("05.000", 41, "7/1", "LOG", `execute s1: ${text}`),
      witnessLine("07.400", 41, "7/1", "LOG", "duration: 2400.000 ms", 900),
      witnessLine(next, 41, "7/2", "LOG", "statement: select 1"),
    ].join("\n");
    const read = withCommitTimes(
      serverTransactions(log).filter((tx) => tx.vxid === "7/1"),
      new Map([["900", logAt(commitS)]])
    );
    // The log holds no plan of the statement, so its pages are given here.
    const figures = sampledAtLoggedStarts(read).map((tx) => ({
      ...txFigures(tx, "a commit"),
      blocks_touched: 1,
      unsized: [],
    }));
    return {
      read,
      case: meaningBoundedCase("c", "s", figures, 2500, 0.687, MEANING_INVOCATION, {}),
    };
  };
  expect(judged("07.450", 7.41).case.verdict).toBe("pass");
  // The undo control: round 14 ended the transaction at its stamp, 2,410 ms, and passed it.
  const late = judged("07.700", 7.41);
  expect(late.read[0]).toMatchObject({ ended_ms: logAt(7.7), last_ms: logAt(7.41) });
  expect(late.case).toMatchObject({
    verdict: "unproven",
    reasons: [
      `${late.read[0]?.key}'s upper end, the next line its backend logged, came 2700 ms after its start, not under 2500 ms`,
    ],
  });
  expect(judged("07.700", 7.6).case).toMatchObject({
    verdict: "fail",
    reasons: [`${late.read[0]?.key} took 2600 ms, not under 2500 ms`],
  });
});

test("R15 2: a transaction starts at its first message, a parse's or bind's completion line less its duration; one whose first message has no line, or whose COMMIT has no BEGIN, has no proven start and is unproven", () => {
  const text = "select 1 from public.embeddings";
  const parsed = serverTransactions(
    [
      witnessLine("05.400", 51, "8/1", "LOG", `duration: 400.000 ms  parse <unnamed>: ${text}`),
      witnessLine("05.450", 51, "8/1", "LOG", `duration: 10.000 ms  bind <unnamed>: ${text}`),
      witnessLine("05.450", 51, "8/1", "LOG", `execute <unnamed>: ${text}`),
      witnessLine("05.500", 51, "8/1", "LOG", "duration: 50.000 ms"),
      witnessLine("05.600", 51, "8/2", "LOG", "statement: select 2"),
    ].join("\n")
  ).find((tx) => tx.vxid === "8/1");
  // The undo control: the execute line's own start leaves the parse's 400 ms out.
  expect(parsed).toMatchObject({ started_ms: logAt(5), start_logged: true });
  const unlogged = serverTransactions(
    [
      witnessLine("05.450", 51, "8/1", "LOG", `execute <unnamed>: ${text}`),
      witnessLine("05.500", 51, "8/1", "LOG", "duration: 50.000 ms"),
      witnessLine("05.600", 51, "8/2", "LOG", "statement: select 2"),
    ].join("\n")
  ).find((tx) => tx.vxid === "8/1") as ServerTransaction;
  expect(unlogged).toMatchObject({ started_ms: logAt(5.45), start_logged: false });
  // A start is proven by the activity sampler alone (R16 7): with none, the case is unproven.
  expect(
    meaningBoundedCase(
      "c",
      "s",
      [{ ...txFigures(unlogged, "a read"), blocks_touched: 1, unsized: [] }],
      2500,
      0.687,
      MEANING_INVOCATION,
      {}
    ).reasons
  ).toEqual([
    "1 transactions have no start the activity sampler proves (its reads did not bracket each at most 100 ms apart: meaning-cases.json activity_sampler.cases lists each with why)",
  ]);
  const unbegun = serverTransactions(
    [
      witnessLine(
        "05.000",
        52,
        "9/1",
        "LOG",
        "statement: update public.embeddings set model = null"
      ),
      witnessLine("05.010", 52, "9/1", "LOG", "statement: commit"),
      witnessLine("05.020", 52, "9/1", "LOG", "duration: 1.000 ms"),
    ].join("\n")
  )[0];
  expect(unbegun?.start_logged).toBe(false);
});

test("R15 3: each refusal's debt is captured as its own site's token and judged by that site's own transition; a period no read captured is not judged, and a written owner whose embedding never came through leaves the case unproven", () => {
  const token = (site: string, owner = "comment_block/c-1") =>
    (debtTokenRead(site, owner)?.sql ?? "").replace(/\s+/g, " ");
  const written = (site: string, owner = "comment_block/c-1") =>
    (debtWrittenRead(site, owner, "[]")?.sql ?? "").replace(/\s+/g, " ");
  expect(token("coverage")).toContain(
    "e.model is distinct from (select a.identity from public.embedder_active a)"
  );
  expect(written("coverage")).toContain("e.embedding is null or e.model is distinct from t.model");
  // A comment's windows are owned by `comment/<uuid>` (refs.ItemKind.WindowOwnerKey, R16 3).
  const commentWindows = "comment_block/comment/0d0d0d0d-0000-4000-8000-000000000001";
  expect(token("window-write", commentWindows)).toContain(
    "from public.comment_block_state s where s.comment_id = $1::uuid"
  );
  expect(written("window-write", commentWindows)).toContain(
    "(s.windows_owed_at is null or s.windows_owed_at > ($2::text::jsonb ->> 'owed_at')::timestamptz) is not true"
  );
  expect(token("retry")).toContain("'attempts', e.attempt_count, 'next', e.next_attempt_at");
  expect(written("retry")).toContain(
    "e.content_hash = t.hash and e.attempt_count > t.attempts and e.next_attempt_at > t.next"
  );
  // The undo control: round 14 read eventual completion, the copy in meaning_vectors, for every site.
  expect(written("retry")).not.toContain("meaning_vectors");
  expect(written("renew")).toContain(
    "e.embedded_hash is distinct from e.content_hash and not e.dead and e.next_attempt_at > t.next"
  );
  expect(token("owed", "issue/A-1")).toContain("json_build_object('owed_at', o.owed_at)");
  expect(written("owed", "issue/A-1")).not.toContain("embedded_at");
  expect(written("owed-retry", "issue/A-1")).toContain("e.attempt_count > 0");
  expect(written("project-key-fill")).toContain("e.project_key = t.project");
  expect(debtTokenRead("fill", "")).toBeNull();
  const owner = (site: string, change: Partial<LivenessOwner> = {}): LivenessOwner => ({
    site,
    owner: `issue/${site}`,
    source: "B5",
    history: livenessHistory([0, "refused"], [2, "written"]),
    tokens: [debtToken('{"captured":true}')],
    completed_us: 3 * S,
    observed_us: 1000 * S,
    ...change,
  });
  const all = MAIN_WAITS_TRY_SITES.map((site) => owner(site));
  expect(livenessCase(all, {}, [], MEANING_INVOCATION).verdict).toBe("pass");
  const uncaptured = owner("retry", {
    owner: "comment_block/x",
    history: livenessHistory([10, "refused"]),
    tokens: [debtToken(null)],
  });
  expect(livenessCase([...all, uncaptured], {}, [], MEANING_INVOCATION).reasons).toEqual([
    expect.stringMatching(
      /^retry comment_block\/x \(B5\), refused at .*, owed nothing a read captured, so its write is not judged$/
    ),
  ]);
  expect(
    livenessCase(
      [...all.filter((one) => one.site !== "commit"), owner("commit", { completed_us: null })],
      {},
      [],
      MEANING_INVOCATION
    ).reasons
  ).toEqual([
    "commit issue/commit (B5) was written but its embedding was not read come all the way through (completionProbe)",
  ]);
});

test("R15 4: each writer's liveness bound is its own scheduling interval's longest jittered wait and one pass, with file:line, coverage's the longest, B5's span as long, and an assumed pass named", () => {
  for (const site of MAIN_WAITS_TRY_SITES) {
    const bound = WRITER_BOUNDS[site];
    expect(bound.bound_s).toBe(bound.interval_s + bound.pass_s);
    expect(bound.source).toMatch(/\.go:\d+/);
  }
  expect(WRITER_BOUNDS.coverage).toMatchObject({ interval_s: 660, pass_s: 120, bound_s: 780 });
  expect(WRITER_BOUNDS.coverage.assumption).toContain("120 s");
  expect(WRITER_BOUNDS.commit.bound_s).toBe(200);
  expect(WRITER_BOUNDS.claim.bound_s).toBe(10);
  expect(LONGEST_WRITER_BOUND_S).toBe(780);
  // The undo control: round 14's one 180 s bound would have judged coverage's 11 min wait late.
  const coverage: LivenessOwner = {
    site: "coverage",
    owner: "comment_block/c",
    source: "meaning-coverage-try",
    history: livenessHistory([0, "refused"], [700, "written"]),
    tokens: [debtToken('{"captured":true}')],
    completed_us: 701 * S,
    observed_us: 800 * S,
  };
  expect(livenessCase([coverage], {}, [], MEANING_INVOCATION).witness).toMatchObject({
    sites: { coverage: { written_in_time: 1, late: [] } },
  });
});

test("R15 6: a fill try drive is proven by the held row's own copy with its vector, model and owner, never by its cursor", () => {
  expect(SOURCE_COPIED.replace(/\s+/g, " ")).toContain(
    "v.model = e.model and v.embedding = e.embedding::public.halfvec(1536) and v.project_key is not distinct from o.project_key and v.owner_id is not distinct from o.owner_id and v.author_kind is not distinct from o.author_kind"
  );
  const drive: TryDrive = {
    holder: "begin; select 1",
    held_ms: 6000,
    waits: [],
    during: {
      key: "k",
      length_ms: 2,
      refused_after_ms: 2,
      start_by: "interval",
      outcome: "refused",
      detail: "",
    },
    after: { key: "k2", length_ms: 300, written: 180 },
    refusals: [],
    copied_us: null,
    passed_us: 9 * S,
    observed_us: 10 * S,
    released_us: 8 * S,
  };
  // The undo control: round 14 passed a drive whose cursor passed the row and whose later batch wrote.
  expect(tryDriveCase("meaning-fill-key-try", "w", drive, MEANING_INVOCATION)).toMatchObject({
    verdict: "fail",
    reasons: [
      `the held row's copy was not written with its vector, model and owner within ${WRITER_BOUNDS.commit.bound_s} s of the release, though the fill's cursor passed it`,
    ],
  });
  expect(
    tryDriveCase("meaning-fill-key-try", "w", { ...drive, copied_us: 8 * S }, MEANING_INVOCATION)
      .verdict
  ).toBe("pass");
});

test("R15 7 8 9: the whole first cohort is followed by debt generation in chunks read with = any, a cohort past 100,000 rows is unproven, and a row is judged by what the endpoint sample's own read observed", () => {
  expect(BACKLOG_COHORT_LIMIT).toBe(100_000);
  const ids = [
    ...Array.from({ length: BACKLOG_COHORT_CHUNK + 1 }, (_, index) => `issue\tA-${index}\t7`),
    "comment_block\tc-1#0\t9",
  ];
  const chunks = cohortChunks(ids);
  expect(chunks.map(([group, keys]) => [group, keys.length])).toEqual([
    ["issue", BACKLOG_COHORT_CHUNK],
    ["issue", 1],
    ["comment_block", 1],
  ]);
  const truncated = growingBacklog();
  truncated.cohorts.owed_issues = { owed: 100_001, ids: [], left_sample: [], truncated: true };
  const section = refusalBacklogSection(truncated, WINDOW_START, WINDOW_END);
  // The undo control: round 14 followed the oldest 5,000 and judged the rest unseen.
  expect(section.unproven).toEqual([
    "the owed_issues backlog's first cohort held more than 100000 rows, so whether the window drained it is not proven",
  ]);
  expect(section.backlog.owed_issues.cohort).toMatchObject({ truncated: true });
  const drained: BacklogCohort = {
    owed: 1,
    ids: ["\tB-1\t5"],
    left_sample: [1],
    truncated: false,
  };
  const atEnd = growingBacklog();
  atEnd.cohorts.owed_issues = drained;
  expect(refusalBacklogSection(atEnd, WINDOW_START, WINDOW_END).backlog.owed_issues.cohort).toEqual(
    { owed: 1, followed: 1, truncated: false, stuck: 0, stuck_ids: [] }
  );
});

test("R15 10: B5 takes in a refusal logged within its span alone, a known owner's too, and no NOWAIT writer's write again", () => {
  const refusal = (atS: number, site = "commit") => ({
    at_us: atS * S,
    site,
    owner: "issue/A-1",
    line: "",
  });
  expect(admittedToB5(refusal(5), 0, 780 * S)).toBe(true);
  // The undo control: round 14 kept a known owner's refusals after its span.
  expect(admittedToB5(refusal(781), 0, 780 * S)).toBe(false);
  expect(admittedToB5(refusal(-1), 0, 780 * S)).toBe(false);
  expect(admittedToB5(refusal(5, "comment-delete"), 0, 780 * S)).toBe(false);
});

test("R14b: each writer's staged drive takes its target's lock and stages its debt as the server's own code needs it, and names why it staged nothing where it did not", () => {
  const row = { kind: "comment_block", id: "c-1#0" };
  expect(claimDriveSpec(row)).toMatchObject({
    site: "claim",
    owner: "comment_block/c-1",
    stage_first: false,
    reach_s: 120,
  });
  expect(owedDriveSpec("A-1")).toMatchObject({
    site: "owed",
    owner: "issue/A-1",
    stage: OWED_STAGE,
  });
  // The owed claim clears an owed text the row already holds, so the stage settles another hash.
  expect(OWED_STAGE).toContain("set content_hash = s.hash, embedded_hash = s.hash");
  expect(coverageDriveSpec(row)).toMatchObject({
    site: "coverage",
    stage_first: true,
    args: ["comment_block", "c-1#0", FOREIGN_IDENTITY],
    reach_s: 780,
  });
  expect(renewDriveSpec(row)).toMatchObject({
    site: "renew",
    hold_after_claim: true,
    claimed: ROW_CLAIMED,
    digest: null,
    wait_s: 150,
  });
  expect(renewDriveSpec(row).hold.take).toContain("for share");
  expect(retryDriveSpec(row)).toMatchObject({
    site: "retry",
    hold_after_claim: true,
    wait_s: 45,
    digest: ROW_TEXT_DIGEST,
  });
  expect(owedRetryDriveSpec("A-1")).toMatchObject({
    site: "owed-retry",
    hold_after_claim: false,
    claimed: OWED_CLAIMED,
    digest: OWED_TEXT_DIGEST,
  });
  expect(ROW_TEXT_DIGEST).toContain("encode(sha256(convert_to(e.text_snapshot, 'UTF8')), 'hex')");
  expect(budgetRate(1_000_000)).toBe(666_666 / 60);
  expect(BUDGET_DEBT).toContain("set tokens_available = -$1::float8, last_refill_at = now()");
  expect(KEY_FILL_TARGET).toContain(
    "e.project_key = public.embeddings_owner_project_key(e.kind, e.id)"
  );
  expect(KEY_FILL_STAGE).toContain("set kind = $3, id = $4, done = false");
  expect(writerDriveReason(writerDrive())).toBeNull();
  expect(writerDriveReason(writerDrive({ refusals: [] }))).toBe(
    "the meaning-retry-try drive held comment_block/c-1 7 s and no retry refusal of it came"
  );
  expect(writerDriveReason(writerDrive({ token: null }))).toBe(
    "the meaning-retry-try drive's retry refusal of comment_block/c-1 left no debt a read captured"
  );
  const unstaged = writerDrive({
    unstaged: "the queue did not claim comment_block/c-1 within 30 s",
  });
  expect(writerDriveReason(unstaged)).toBe(
    "the meaning-retry-try drive staged nothing: the queue did not claim comment_block/c-1 within 30 s"
  );
  // The undo control: a drive that staged nothing gives no token, so its period is never judged late.
  expect(writerDriveProof(unstaged)).toMatchObject({ token: null });
  expect(writerDriveProof(writerDrive())).toMatchObject({
    token: '[{"id":"c-1#0"}]',
    written_us: 9 * S,
  });
  const record = livenessCase([], {}, [], MEANING_INVOCATION, {
    retry: writerDriveReason(unstaged) ?? "",
  });
  expect(record.reasons).toContain(
    "the retry writer was never seen refused and then its debt written (0 owed periods of named owners, 0 refusals naming no owner): the meaning-retry-try drive staged nothing: the queue did not claim comment_block/c-1 within 30 s"
  );
});

/**
 * MEANING_ONLY_SHELL runs st_drive (or st_cold_case) with every step around it standing in, each
 * writing its name to the record ($1): the stub names the loadgen it runs, the first boot listens
 * at once, its fills and preflight pass, st_reboot names the boot it makes, and each
 * short-transactions.ts command a meaning-only drive runs writes its name (lock-waits its witness
 * sites; meaning-cases its server log; manifest its first pair; timeout its bound). Every other
 * command, such as a sampler or the load, writes its name and fails. meaning-summary answers
 * ST_TEST_VERDICT.
 */
const MEANING_ONLY_SHELL = `
set -euo pipefail
record=$1 root=$2
shift 2
st_ts=short-transactions.ts st_root=$root st_self=$root/short-transactions.sh
st_case="" st_case_pgbin="" st_case_dir="" st_event_at=60 st_reconnect_limit=300
st_stub_pid="" st_key_fill_pid="" st_tokens_per_minute=1000000 st_postgres_control="" st_postgres_data=""
st_meaning_only_sites=meaning-owner-window-write,meaning-task-progress-try
declare -A st_log_names=()
st_log() { :; }
st_refuse() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 2; }
st_die() { printf 'short-transactions.sh: %s\\n' "$*" >&2; exit 1; }
for stub in require_commands st_database_name st_commit st_executable st_positive \\
  baseline_read_listen_limit st_fixture_files st_check_postgres st_postgres_setup_record \\
  st_resources st_arm_cleanup st_create_database st_index_ratio st_server_inputs \\
  st_check_commit st_evidence_boot st_meaning_catalog_generation st_copy_server_logs \\
  st_rollback_rows st_stop_pid st_write_boot_script st_timer_setup st_timer_mark st_spans_wait; do
  eval "$stub() { :; }"
done
st_start_stub() { printf 'stub %s\\n' "\${1##*/}" >>"$record"; : >"$st_work/stub-embed.log"; }
BASELINE_EXTRA_ENV=""
st_guard_dsns() { st_admin_env=$1 st_app_env=$2; }
st_sha256() { printf 'sha\\n'; }
st_recipe_sha256() { printf 'sha\\n'; }
st_now_us() { date +%s%6N; }
st_admin_psql() {
  case "$*" in
    *track_commit_timestamp*) printf 'on\\n' ;;
    *pg_current_logfile*) printf '\\n' ;;
    *) printf 'short-transactions fixture fp\\n' ;;
  esac
}
st_psql() { case "$*" in *parent_status_fix*) printf '1\\n' ;; *) printf '0\\n' ;; esac; }
run_database_url_env() { printf -v "$1" 'dbname=%s' "$3"; }
baseline_start() {
  printf 'boot1\\n' >>"$record"
  baseline_url=http://127.0.0.1:9 baseline_log="$root/boot1.log" baseline_pid=$$ baseline_token=token
  baseline_work=$root baseline_binary=$root/dispatch baseline_workspace=$root baseline_signin_key=key
  baseline_listen_limit=3600 baseline_database_url=postgres://run
}
st_reboot() { printf 'reboot %s\\n' "$1" >>"$record"; baseline_log="$root/$1.log"; }
baseline_stop_server() { printf 'stop\\n' >>"$record"; }
timeout() { printf 'timeout %s\\n' "$3" >>"$record"; shift 3; "$@"; }
bun() {
  local key
  case "$2" in
    get)
      for key in \${6//,/ }; do
        case "$key" in
          database) printf 'st_fixture\\n' ;;
          fingerprint) printf 'fp\\n' ;;
          stub_port) printf '18443\\n' ;;
          loadgen_sha256 | query_vectors_sha256) printf 'sha\\n' ;;
          embedder_identity) printf 'stub\\n' ;;
          sample_interval_ms) printf '50\\n' ;;
          duration_s) printf '720\\n' ;;
          cold_s) printf '300\\n' ;;
          meaning_cases_s) printf '19632\\n' ;;
          meaning_only_sites_s) printf '2700\\n' ;;
          verdict) printf '%s\\n' "$ST_TEST_VERDICT" ;;
          *) return 1 ;;
        esac
      done
      ;;
    inputs) printf '{}\\n' ;;
    capture) printf 'capture %s\\n' "$3" >>"$record" ;;
    key-fill-drive | fills | preflight | post-window-bounds) printf '%s\\n' "$2" >>"$record" ;;
    lock-waits)
      while [[ "$1" != --witness-sites ]]; do shift; done
      printf 'lock-waits %s\\n' "$2" >>"$record"
      ;;
    meaning-cases)
      while [[ "$1" != --server-log ]]; do shift; done
      printf 'meaning-cases %s\\n' "\${2##*/}" >>"$record"
      ;;
    manifest) printf 'manifest %s\\n' "$6" >>"$record" ;;
    meaning-summary)
      printf 'meaning-summary\\n' >>"$record"
      [[ "$ST_TEST_VERDICT" == pass ]]
      ;;
    *) printf 'unexpected %s\\n' "$2" >>"$record"; return 1 ;;
  esac
}
"$@"
`;

test("the meaning cases' smoke stage: drive --meaning-only runs the first boot, then only the meaning cases against the measured boot, with no window, and exits on their summary; it belongs to a diagnostic drive with no lock-wait phase", () => {
  const root = join(work, `meaning-only-${runs++}`);
  const fixture = join(root, "fixture");
  const caseDir = join(root, "case");
  mkdirSync(fixture, { recursive: true });
  mkdirSync(join(caseDir, "data"), { recursive: true });
  writeFileSync(join(fixture, "fixture.json"), "{}\n");
  writeFileSync(join(fixture, "query-vectors.json"), "[]\n");
  writeFileSync(join(caseDir, "data", "postmaster.pid"), "1\n");
  const drive = [
    "--admin-dsn-env",
    "ST_ADMIN",
    "--app-dsn-env",
    "ST_APP",
    "--fixture-dir",
    fixture,
    "--database",
    "st_meaning_smoke",
    "--server-commit",
    "0".repeat(40),
    "--loadgen-binary",
    process.execPath,
  ];
  const stubLoadgen = [
    "--stub-loadgen-binary",
    join(root, "stub-loadgen"),
    "--stub-loadgen-commit",
    "1".repeat(40),
  ];
  const run = (verdict: "pass" | "fail", command: string[]) => {
    const record = join(root, `record-${runs++}`);
    writeFileSync(record, "");
    const ran = recipeShell(
      [
        "st_drive",
        "st_cold_case",
        "st_value",
        "st_meaning_only",
        "st_meaning_cases",
        "st_capture_remove",
        "st_keep_run_logs",
        "st_lock_wait_phase",
      ],
      MEANING_ONLY_SHELL,
      [record, root, ...command, "--out", join(root, `out-${runs++}`)],
      { TMPDIR: root, ST_TEST_VERDICT: verdict, ST_ADMIN: "dbname=postgres" }
    );
    return {
      exit: ran.exitCode,
      stderr: ran.stderr.toString(),
      steps: readFileSync(record, "utf8")
        .split("\n")
        .filter((step) => step !== ""),
    };
  };
  const smoke = [
    "st_drive",
    ...drive,
    "--lock-waits",
    "none",
    "--diagnostic",
    "--meaning-only",
    ...stubLoadgen,
  ];
  const steps = [
    "stub stub-loadgen",
    "key-fill-drive",
    "boot1",
    "fills",
    "preflight",
    "stop",
    "capture install",
    "post-window-bounds",
    "reboot measured",
    "timeout 2700s",
    "lock-waits meaning-owner-window-write,meaning-task-progress-try",
    "timeout 19632s",
    "meaning-cases measured.log",
    "stop",
    "capture remove",
    "manifest meaning_only:b=true",
    "meaning-summary",
  ];
  // The undo control: round 15's drive ran the window after its first boot, whose first command
  // is the activity sampler, so its record would hold "unexpected sample" after "capture install".
  expect(run("pass", smoke)).toEqual({ exit: 0, stderr: "", steps });
  expect(run("fail", smoke)).toEqual({ exit: 1, stderr: "", steps });
  for (const [command, refusal] of [
    [
      ["st_drive", ...drive, "--lock-waits", "none", "--meaning-only"],
      "--meaning-only belongs to drive, with --diagnostic",
    ],
    [
      ["st_drive", ...drive, "--diagnostic", "--meaning-only"],
      "--meaning-only runs no window, lock-wait phase or comment-list timing: give it --lock-waits none and no --witness-sites, --site-times or --main-server-binary",
    ],
    [
      [...smoke, "--witness-sites", "commit"],
      "--meaning-only runs no window, lock-wait phase or comment-list timing: give it --lock-waits none and no --witness-sites, --site-times or --main-server-binary",
    ],
    [
      [
        "st_cold_case",
        "--case",
        "restart",
        "--pgbin",
        root,
        "--dir",
        caseDir,
        ...drive,
        "--r3-reader",
        process.execPath,
        "--diagnostic",
        "--meaning-only",
      ],
      "--meaning-only belongs to drive, with --diagnostic",
    ],
    [
      ["st_drive", ...drive, "--lock-waits", "none", "--diagnostic", "--meaning-only"],
      "--diagnostic needs --stub-loadgen-binary and --stub-loadgen-commit: its stub's throttle control is newer than a sealed fixture's loadgen",
    ],
    [
      ["st_drive", ...drive, "--lock-waits", "none", ...stubLoadgen],
      "--stub-loadgen-binary and --stub-loadgen-commit need --diagnostic",
    ],
  ] as const) {
    expect(run("pass", [...command])).toEqual({
      exit: 2,
      stderr: `short-transactions.sh: ${refusal}\n`,
      steps: [],
    });
  }
});

test("the meaning cases' smoke summary passes only where every meaning case ran and passed, and meaning-summary exits on it", () => {
  const passed = (id: string): SmallCase => ({
    id,
    fixture_state: "",
    invocation: { what: "", started_us: 0, ended_us: 0, status: null, detail: "" },
    witness: null,
    verdict: "pass",
    reasons: [],
  });
  const all = MEANING_CASE_IDS.map(passed);
  expect(meaningSummary({ cases: all })).toEqual({
    counts_for: "no check",
    verdict: "pass",
    reasons: [],
    cases: all,
  });
  const short = [
    ...all.filter((one) => one.id !== "meaning-liveness" && one.id !== "meaning-attach-move"),
    { ...passed("meaning-attach-move"), verdict: "unproven" as const },
  ];
  // The undo control: a summary that read only the verdicts of the cases present would pass a
  // record missing the liveness case.
  expect(meaningSummary({ cases: short }).reasons).toEqual([
    "small case meaning-liveness did not run",
    "small case meaning-attach-move: unproven",
  ]);
  expect(meaningSummary(null)).toMatchObject({
    verdict: "fail",
    reasons: [
      "the run holds no meaning-cases.json",
      ...MEANING_CASE_IDS.map((id) => `small case ${id} did not run`),
    ],
  });
  expect(caseReasons(["a"], [])).toEqual(["small case a did not run"]);
  const dir = join(work, `meaning-summary-${runs++}`);
  mkdirSync(dir, { recursive: true });
  const summarize = () =>
    Bun.spawnSync([
      process.execPath,
      SCRIPT,
      "meaning-summary",
      "--run",
      dir,
      "--out",
      join(dir, "meaning-summary.json"),
    ]);
  expect(summarize().exitCode).toBe(1);
  expect(JSON.parse(readFileSync(join(dir, "meaning-summary.json"), "utf8"))).toMatchObject({
    run: dir,
    verdict: "fail",
  });
  writeFileSync(join(dir, "meaning-cases.json"), JSON.stringify({ cases: all }));
  expect(summarize().exitCode).toBe(0);
  expect(JSON.parse(readFileSync(join(dir, "meaning-summary.json"), "utf8")).verdict).toBe("pass");
});

test("R16 1: a universal debt read fails each row whose success predicate is not true, so a null field is no success, and completion's settled branch reads a null embedded_hash as unsettled", () => {
  const written = (site: string, owner = "issue/A-1") =>
    (debtWrittenRead(site, owner, "[]")?.sql ?? "").replace(/\s+/g, " ");
  // The undo control: round 15's `where not (<predicate>)` left a row whose predicate is null out
  // of the failures, so an unlabelled row read as labelled.
  expect(written("project-key-fill")).toContain("where (e.project_key = t.project) is not true");
  expect(written("commit")).toContain(
    "where (e.embedded_hash = e.content_hash and e.pending_since >= t.since) is not true"
  );
  expect(written("owed")).toContain(
    "(o.owed_at > ($2::text::jsonb ->> 'owed_at')::timestamptz) is not true"
  );
  expect(written("window-write", "document_block/0d0d0d0d-0000-4000-8000-000000000001")).toContain(
    "(s.windows_owed_at is null or s.windows_owed_at > ($2::text::jsonb ->> 'owed_at')::timestamptz) is not true"
  );
  // A "some" read counts only a row whose predicate is true: a null one is no transition.
  expect(written("retry")).toContain(
    "where e.content_hash = t.hash and e.attempt_count > t.attempts and e.next_attempt_at > t.next) as ok"
  );
  const probe = (completionProbe("commit", "issue/A-1", 7)?.sql ?? "").replace(/\s+/g, " ");
  expect(probe).toContain("e.embedded_hash is not distinct from e.content_hash");
  expect(probe).toContain(") is not true) as ok");
});

test("R16 2: a staged writer's recovery is timed from its drive's release, its refusal the witness that it was reached; a refusal B5 met is timed from the refusal", () => {
  const owner = (change: Partial<LivenessOwner> = {}): LivenessOwner => ({
    site: "project-key-fill",
    owner: "issue/A-1",
    source: "meaning-project-key-fill-try",
    history: livenessHistory([0, "refused"], [11, "written"]),
    tokens: [debtToken('[{"id":"A-1","project":"P"}]')],
    completed_us: 12 * S,
    observed_us: 20 * S,
    ...change,
  });
  const others = MAIN_WAITS_TRY_SITES.filter((site) => site !== "project-key-fill").map((site) =>
    owner({
      site,
      owner: `issue/${site}`,
      history: livenessHistory([0, "refused"], [1, "written"]),
    })
  );
  // Held 6 s past its refusal, the fill wrote 5 s after the release, within its 6 s bound.
  expect(
    livenessCase([...others, owner({ released_us: 6 * S })], {}, [], MEANING_INVOCATION)
  ).toMatchObject({
    verdict: "pass",
  });
  // The undo control: round 15 timed it from the refusal, 11 s, past the bound it cannot meet.
  const spontaneous = livenessCase([...others, owner()], {}, [], MEANING_INVOCATION);
  expect(spontaneous.verdict).toBe("fail");
  expect(spontaneous.reasons[0]).toMatch(
    /was written 11 s after its refusal at .*, past its writer's 6 s$/
  );
  const proof: StagedProof = {
    site: "project-key-fill",
    owner: "issue/A-1",
    token: "[]",
    written_us: 11 * S,
    completed_us: 12 * S,
    released_us: 6 * S,
  };
  const [staged] = stagedOwners(
    "meaning-project-key-fill-try",
    [{ at_us: 0, site: "project-key-fill", owner: "issue/A-1", line: "" }],
    proof,
    20 * S
  );
  expect(staged?.released_us).toBe(6 * S);
  expect(writerDriveProof(writerDrive({ held_us: { from: S, to: 8 * S } }))).toMatchObject({
    site: "retry",
    released_us: 8 * S,
  });
});

test("R16 3: an item window's owner is `<item kind>/<uuid>` and its state row is read by that uuid; an owner of neither grammar fails the read rather than finding no debt", () => {
  const id = "0d0d0d0d-0000-4000-8000-000000000001";
  expect(windowOwnerId("comment_block", `comment/${id}`)).toBe(id);
  expect(windowOwnerId("message_block", `message/${id}`)).toBe(id);
  expect(windowOwnerId("ask_part", `ask/${id}`)).toBe(id);
  expect(windowOwnerId("document_block", id)).toBe(id);
  // The undo control: round 15 bound `comment/<uuid>` itself as the uuid.
  expect(debtTokenRead("window-write", `comment_block/comment/${id}`)?.params).toEqual([id]);
  expect(debtWrittenRead("window-write", `message_block/message/${id}`, "{}")?.params).toEqual([
    id,
    "{}",
  ]);
  expect(() => windowOwnerId("comment_block", "c-1")).toThrow(
    "comment_block/c-1 is not a window owner: its key must be comment/<uuid>"
  );
  expect(() => windowOwnerId("comment_block", `message/${id}`)).toThrow("is not a window owner");
  expect(() => windowOwnerId("document_block", `comment/${id}`)).toThrow("its key must be a uuid");
});

test("R16 4: evidence is bound to its writer, its refused rows and their generation: a staged single-row drive's token holds its row alone, and a drive's proof stands for its own writer's refusal only", () => {
  const read = debtTokenRead("retry", "comment_block/c-1", "c-1#0");
  expect(read?.params).toEqual(["comment_block", "c-1", "c-1#0"]);
  // The undo control: round 15 captured every pending row of the owner.
  expect(read?.sql.replace(/\s+/g, " ")).toContain("and e.id = $3)::text as token");
  expect(debtTokenRead("retry", "comment_block/c-1")?.params).toEqual(["comment_block", "c-1"]);
  const row = { kind: "comment_block", id: "c-1#0" };
  for (const spec of [
    retryDriveSpec(row),
    renewDriveSpec(row),
    claimDriveSpec(row),
    coverageDriveSpec(row),
  ])
    expect(spec.row).toBe("c-1#0");
  expect(owedRetryDriveSpec("A-1").row).toBeUndefined();
  const proof: StagedProof = {
    site: "commit",
    owner: "issue/A-1",
    token: '{"copy_of":"issue/A-1"}',
    written_us: 9 * S,
    completed_us: 9 * S,
    released_us: 8 * S,
  };
  const owners = stagedOwners(
    "lock-waits meaning-owner-commit",
    [
      { at_us: 2 * S, site: "commit", owner: "issue/A-1", line: "" },
      { at_us: 3 * S, site: "owed", owner: "issue/A-1", line: "" },
    ],
    proof,
    10 * S
  );
  // The undo control: round 15 matched the proof by owner alone, so the commit's copy stood for
  // the owed write's refusal too.
  expect(
    owners.map((one) => [one.site, one.tokens.map((each) => each.token), one.history.length])
  ).toEqual([
    ["commit", ['{"copy_of":"issue/A-1"}'], 2],
    ["owed", [null], 1],
  ]);
});

test("R16 5: a read error fails the backlog closed whatever was captured and however few the refusals, a successful read that found no debt is recorded apart, and the liveness record tells a period no read of which succeeded from one that owed nothing", () => {
  const record = flatBacklog(WINDOW_START - S, WINDOW_END + S);
  const refused = (at: number) => ({ at_us: at, what: "refused" as const });
  record.owners = [
    {
      site: "commit",
      owner: "issue/A-1",
      history: [refused(WINDOW_START + S)],
      tokens: [],
      read_errors: [
        {
          period: 0,
          at_us: WINDOW_START + 2 * S,
          error: "canceling statement due to statement timeout",
          cleared_us: null,
        },
      ],
    },
    {
      site: "claim",
      owner: "issue/A-2",
      history: [refused(WINDOW_START + 2 * S)],
      tokens: [debtToken(null)],
    },
    { site: "fill", owner: "", history: [refused(WINDOW_START + 3 * S)], tokens: [] },
  ];
  const section = refusalBacklogSection(record, WINDOW_START, WINDOW_END);
  expect(section.refused.map((one) => [one.site, one.debt])).toEqual([
    ["commit", "unread"],
    ["claim", "none"],
    ["fill", "ownerless"],
  ]);
  // The undo control: round 15 skipped an owner with no token before it read its error.
  expect(section.failures).toEqual([
    expect.stringMatching(
      /^commit issue\/A-1 was refused 1 times in the window \(.*\), and its debt could not be read: the latest read of its period refused at .* failed at .*: canceling statement due to statement timeout$/
    ),
  ]);
  const owner = (change: Partial<LivenessOwner>): LivenessOwner => ({
    site: "retry",
    owner: "comment_block/x",
    source: "B5",
    history: livenessHistory([10, "refused"]),
    tokens: [],
    completed_us: null,
    observed_us: 1000 * S,
    ...change,
  });
  const all = MAIN_WAITS_TRY_SITES.map((site) =>
    owner({
      site,
      owner: `issue/${site}`,
      history: livenessHistory([0, "refused"], [2, "written"]),
      tokens: [debtToken('{"captured":true}')],
      completed_us: 3 * S,
    })
  );
  expect(livenessCase([...all, owner({})], {}, [], MEANING_INVOCATION).reasons).toEqual([
    expect.stringMatching(
      /^retry comment_block\/x \(B5\), refused at .*, had no read of its debt succeed, so its write is not judged$/
    ),
  ]);
  expect(
    livenessCase([...all, owner({ tokens: [debtToken(null)] })], {}, [], MEANING_INVOCATION).reasons
  ).toEqual([expect.stringMatching(/owed nothing a read captured, so its write is not judged$/)]);
});

test("R16 6: a cold reset qualifies only where its hint applied to every file and each target other than a planning catalog's kept at most 1% of its pages; a case whose reset did not qualify cannot pass", () => {
  for (const catalog of ["pg_class", "pg_attribute", "pg_index", "pg_statistic"])
    expect(PLANNING_CATALOGS).toContain(`pg_catalog.${catalog}`);
  expect(COLD_KEPT_FRACTION).toBe(0.01);
  const tally = (resident: number, unmeasured = 0) => ({
    files: 2,
    pages: 200,
    resident_before: 200,
    resident_after: resident,
    unmeasured_files: unmeasured,
  });
  const target = (change: Partial<ColdTarget> = {}): ColdTarget => ({
    relation: "public.embeddings",
    filenode: "16400",
    catalog: false,
    pages: 200,
    buffers_left: 2,
    page_cache: tally(2),
    ...change,
  });
  expect(coldQualification(true, [target()])).toEqual([]);
  // The undo control: round 15 judged no residency, so a warm target passed.
  expect(
    coldQualification(true, [target({ buffers_left: 3 }), target({ page_cache: tally(3) })])
  ).toEqual([
    "public.embeddings kept 3 of its 200 pages in shared buffers",
    "public.embeddings kept 3 of its 200 pages in the page cache",
  ]);
  expect(
    coldQualification(false, [target({ page_cache: tally(0, 1) }), target({ page_cache: null })])
  ).toEqual([
    "the page-cache hint did not apply to every file",
    "public.embeddings's page-cache residency was not read for 1 files",
    "public.embeddings's page-cache residency was not read",
  ]);
  expect(
    coldQualification(true, [target({ pages: 0, buffers_left: 0, page_cache: null })])
  ).toEqual([]);
  const reset = (qualified: boolean): ColdReset => ({
    applied: true,
    qualified,
    detail: qualified ? "kept little" : "pg_class kept 3 of its 200 pages in shared buffers",
    record: null,
  });
  const passed: SmallCase = {
    id: "meaning-repair-cold",
    fixture_state: "",
    invocation: MEANING_INVOCATION,
    witness: null,
    verdict: "pass",
    reasons: [],
  };
  expect(requireCold(passed, [reset(true)])).toBe(passed);
  expect(requireCold(passed, [reset(true), reset(false)])).toMatchObject({
    verdict: "unproven",
    reasons: ["its cold reset did not qualify: pg_class kept 3 of its 200 pages in shared buffers"],
  });
  expect(
    requireCold({ ...passed, verdict: "fail", reasons: ["late"] }, [reset(false)]).verdict
  ).toBe("fail");
});

test("R16 7: a meaning case's start is the activity sampler's: the xact_start it saw, else the first logged message less its 100 ms interval; a gap past the interval in the case leaves every start unproven, and no other transaction's start stands in", async () => {
  expect(ACTIVITY_INTERVAL_MS).toBe(100);
  const tx = (change: Partial<ServerTransaction>) =>
    serverTx({ pid: 7, started_ms: 1000, ended_ms: 1300, last_ms: 1300, ...change });
  const record = (
    sightings: ActivitySighting[],
    gaps: ActivityRecord["gaps"] = [],
    firstUs = 500_000
  ) => activityRecord(sightings, firstUs, 1_500_000, gaps);
  const one = tx({});
  const {
    transactions: [seen],
  } = sampledStarts([one], record([sightingOf(one, 900_000)]));
  expect(seen).toMatchObject({ started_ms: 1000, proven_start_ms: 900, start_by: "sampled" });
  expect(txFigures(seen as ServerTransaction, "a commit")).toMatchObject({
    started_ms: 900,
    start_by: "sampled",
    length_ms: 400,
  });
  // The undo control: round 15 took the first logged message as the start, with no interval.
  const {
    transactions: [unseen],
  } = sampledStarts([one], record([]));
  expect(unseen).toMatchObject({ proven_start_ms: 900, start_by: "interval" });
  expect(startOf(unseen as ServerTransaction)).toBe(900);
  // The same backend's earlier transaction's start never stands for a later one's.
  const earlier = tx({ vxid: "3/0", started_ms: 100, ended_ms: 200, last_ms: 200 });
  const {
    transactions: [, later],
  } = sampledStarts([earlier, one], record([sightingOf(earlier, 100_000)], [], 0));
  expect(later).toMatchObject({ proven_start_ms: 900, start_by: "interval" });
  // A gap past the interval within the transaction's span leaves its start unproven.
  const gapped = sampledStarts(
    [one],
    record([sightingOf(one, 900_000)], [{ from_us: 1_000_000, to_us: 1_250_000 }])
  ).transactions;
  expect(gapped[0]?.start_by).toBeUndefined();
  expect(txFigures(gapped[0] as ServerTransaction, "a commit").start_by).toBeNull();
  // A gap outside the span leaves it proven.
  expect(
    sampledStarts([one], record([], [{ from_us: 0, to_us: 300_000 }])).transactions[0]?.start_by
  ).toBe("interval");
  // The sampler keeps each read's open transactions, each with its backend's virtual transaction,
  // and each gap past the interval: a stand-in database answers five reads, the fourth 300 ms
  // after the third, and the test awaits the fifth.
  const reads = [0, 50, 100, 400, 450].map((ms) => 1_000_000 + ms * 1000);
  const fifth = Promise.withResolvers<void>();
  let at = 0;
  const fake = {
    unsafe: async (query: string) => {
      if (query === ACTIVITY_LOCKS) {
        at = reads.shift() ?? 1_450_000;
        return [{ from_us: at, held: JSON.stringify([[42, "5/7"]]) }];
      }
      if (reads.length === 0) fifth.resolve();
      return [{ to_us: at, open: JSON.stringify([[42, 1_797_000_000_000_000, 999_000]]) }];
    },
  } as unknown as SQL;
  const sampler = startActivitySampler(fake);
  await fifth.promise;
  const stopped = await sampler.stop();
  expect(stopped.sightings).toEqual([
    expect.objectContaining({
      pid: 42,
      backend_start_us: 1_797_000_000_000_000,
      vxid: "5/7",
      xact_start_us: 999_000,
      first_seen: { from_us: 1_000_000, to_us: 1_000_000 },
    }),
  ]);
  expect(stopped.gaps).toContainEqual({ from_us: 1_100_000, to_us: 1_400_000 });
});

test("R16 9: a meaning-only drive's lock-wait sites are the window write's and the task-progress publish's drives, under their own bound, and lock-waits asks for a listener or NATS only for sites it drives", () => {
  expect(MEANING_ONLY_SITES).toEqual(["meaning-owner-window-write", "meaning-task-progress-try"]);
  expect(readFileSync(join(import.meta.dir, "short-transactions.sh"), "utf8")).toContain(
    `readonly st_meaning_only_sites=${MEANING_ONLY_SITES.join(",")}\n`
  );
  expect(postWindowBounds().meaning_only_sites_s).toBe(2700);
  const dir = join(work, `meaning-only-sites-${runs++}`);
  mkdirSync(dir, { recursive: true });
  writeFileSync(join(dir, "inputs.json"), JSON.stringify(inputs));
  writeFileSync(join(dir, "fixture.json"), JSON.stringify({ fingerprint: "0".repeat(64) }));
  writeFileSync(
    join(dir, "capture.json"),
    JSON.stringify({ installed_us: 1, removed_us: null, tables: 0, row_tables: [] })
  );
  const phase = (...flags: string[]) =>
    Bun.spawnSync(
      [
        process.execPath,
        SCRIPT,
        "lock-waits",
        "--url",
        "http://127.0.0.1:9",
        "--token-env",
        "ST_SITES_TOKEN",
        "--database-env",
        "ST_SITES_DATABASE",
        "--stats-env",
        "ST_SITES_DATABASE",
        "--inputs",
        join(dir, "inputs.json"),
        "--fixture",
        join(dir, "fixture.json"),
        "--capture",
        join(dir, "capture.json"),
        "--out",
        join(dir, "lock-waits.json"),
        "--boot-script",
        join(dir, "second-boot.sh"),
        "--phase-limit-s",
        "2700",
        ...flags,
      ],
      {
        env: {
          ...process.env,
          ST_SITES_TOKEN: "token",
          ST_SITES_DATABASE: "host=127.0.0.1 port=9 user=nobody dbname=nothing",
        },
      }
    ).stderr.toString();
  // The undo control: round 15 asked every site's needs of a witness subset, the listener's too.
  expect(
    phase("--diagnostic", "true", "--witness-sites", MEANING_ONLY_SITES.join(","))
  ).not.toContain("which need --");
  // Without a witness subset the diagnostic drives every site, an auxiliary server's among them.
  expect(phase("--diagnostic", "true")).toContain("which need --boot-script and --listener-url");
});

test("R16 10: a throttled drive writes its target a unique text, arms the stub for that text alone before the claim, and counts its refusal only where the stub logged that very arm consumed", () => {
  const row = { kind: "comment_block", id: "c-1#0" };
  // The undo control: round 15 made the row pending at a random hash over its own text.
  expect(retryDriveSpec(row)).toMatchObject({ stage: THROTTLE_ROW_STAGE, digest: ROW_TEXT_DIGEST });
  expect(THROTTLE_ROW_STAGE).toContain(
    "set text_snapshot = $3, content_hash = encode(sha256(convert_to($3, 'UTF8')), 'hex')"
  );
  expect(owedRetryDriveSpec("A-1")).toMatchObject({
    stage: OWED_THROTTLE_STAGE,
    digest: OWED_TEXT_DIGEST,
  });
  expect(OWED_THROTTLE_STAGE).toContain("update public.issues set title = $2 where key = $1");
  expect(renewDriveSpec(row).digest).toBeNull();
  const text = throttleText("meaning-retry-try", "comment_block/c-1", 1, 5);
  expect(text).toBe(
    "short-transactions throttle target meaning-retry-try comment_block/c-1 attempt 1 5"
  );
  expect(throttleText("meaning-retry-try", "comment_block/c-1", 2, 5)).not.toBe(text);
  const digest = "a".repeat(64);
  const log = [
    `loadgen stub-embed: throttle: consumed arm-1 ${"b".repeat(64)}`,
    `loadgen stub-embed: throttle: armed arm-2 ${digest} for 2m0s`,
    "loadgen stub-embed: POST /embeddings: 1 texts, 10 bytes, HTTP 429",
  ].join("\n");
  // An arm, another digest's consumption or a 429 line alone is no consumption of this arm.
  expect(throttleConsumed(log, 0, "arm-2", digest)).toBe(false);
  const consumed = `${log}\nloadgen stub-embed: throttle: consumed arm-2 ${digest}`;
  expect(throttleConsumed(consumed, 0, "arm-2", digest)).toBe(true);
  expect(throttleConsumed(consumed, consumed.length, "arm-2", digest)).toBe(false);
});

test("R17 1: a transaction takes a sighting's xact_start only from its own session and virtual transaction, at or after that session's previous transaction's end in the log and at or before its own first logged message, so a reused backend's transaction from an earlier case log lends a later one no start", () => {
  const session = (change: Partial<ServerTransaction>) =>
    serverTx({ pid: 7, session_start_s: 1797000000, ...change });
  // Case A's log: the pooled backend runs a transaction the sampler saw open from 0.9 s.
  const a1 = session({ vxid: "3/1", started_ms: 1000, ended_ms: 1300, last_ms: 1300 });
  const a1Seen = sightingOf(a1, 900_000);
  expect(
    sampledStarts([a1], activityRecord([a1Seen], 500_000, 1_500_000)).transactions[0]
  ).toMatchObject({ proven_start_ms: 900, start_by: "sampled" });
  // Case B's log: the same backend's next transaction, short and between two reads, with no
  // transaction of its session before it in this log. The undo control: round 16 matched a
  // sighting by its pid alone, so a sampler holding a1's sighting gave b1 a1's start.
  const b1 = session({ vxid: "3/9", started_ms: 5000, ended_ms: 5010, last_ms: 5010 });
  const reused = sampledStarts(
    [b1],
    activityRecord(
      [
        a1Seen,
        sightingOf(b1, 4_920_000, { backend_start_us: (b1.session_start_s + 1) * 1_000_000 }),
      ],
      4_000_000,
      7_000_000
    )
  );
  expect(reused.transactions[0]).toMatchObject({ proven_start_ms: 4900, start_by: "interval" });
  expect(reused.coverage.uncovered).toEqual([]);
  // The session's previous transaction in the log bounds a sighting from below, and the
  // transaction's own first logged message from above.
  const b0 = session({ vxid: "3/8", started_ms: 4300, ended_ms: 4500, last_ms: 4500 });
  const b2 = session({ vxid: "3/10", started_ms: 6000, ended_ms: 6010, last_ms: 6010 });
  const { transactions, coverage } = sampledStarts(
    [b0, b1, b2],
    activityRecord(
      [sightingOf(b1, 4_400_000), sightingOf(b1, 4_960_000), sightingOf(b2, 6_005_000)],
      4_000_000,
      7_000_000
    )
  );
  expect(coverage).toEqual({ transactions: 3, uncovered: [] });
  expect(transactions.map((tx) => [tx.vxid, tx.start_by, tx.proven_start_ms])).toEqual([
    ["3/8", "interval", 4200],
    ["3/9", "sampled", 4960],
    ["3/10", "interval", 5900],
  ]);
  expect(txFigures(transactions[1] as ServerTransaction, "a commit").length_ms).toBe(50);
  // Each read takes the session and virtual transaction a sighting is matched by.
  expect(ACTIVITY_LOCKS).toContain(
    "where locktype = 'virtualxid' and granted and mode = 'ExclusiveLock' and pid is not null"
  );
  expect(ACTIVITY_OPEN).toContain("(extract(epoch from backend_start) * 1e6)::float8");
});

test("R17 2: a case's starts stand only where its sampler, stopped and finalized before the case is judged, read successfully before its first transaction began and after its last ended, with no stretch past 100 ms between, the stretch from its last read to its stop included", async () => {
  const one = serverTx({ pid: 7, vxid: "3/1", started_ms: 1000, ended_ms: 1300, last_ms: 1300 });
  expect(
    sampledStarts([one], activityRecord([], 900_000, 1_301_000)).transactions[0]?.start_by
  ).toBe("interval");
  const unproven = (record: ActivityRecord, why: RegExp) => {
    const { transactions, coverage } = sampledStarts([one], record);
    expect(transactions[0]?.start_by).toBeUndefined();
    expect(coverage.uncovered).toEqual([
      { key: one.key, begin_us: 900_000, end_us: 1_301_000, why: expect.stringMatching(why) },
    ]);
  };
  // The undo control: round 16 took a sampler that never answered, or whose first read came
  // after the case began or last read before it ended, as covering it.
  unproven(
    { ...activityRecord([], 0, 0), first_read: null, last_read: null, reads: 0, failed_reads: 3 },
    /^the sampler had no successful read \(3 failed\)$/
  );
  unproven(
    activityRecord([], 900_001, 2_000_000),
    /^the sampler's first read ended at .*, after the transaction began at /
  );
  unproven(
    activityRecord([], 0, 1_300_999),
    /^the sampler's last read began at .*, before the transaction ended at /
  );
  unproven(
    activityRecord([], 0, 2_000_000, [{ from_us: 1_250_000, to_us: 1_400_000 }]),
    /^the sampler had no read for 150 ms from .* past its 100 ms interval$/
  );
  expect(
    activityGap(
      activityRecord([], 0, 2_000_000, [{ from_us: 0, to_us: 500_000 }]),
      900_000,
      1_301_000
    )
  ).toBeNull();
  // A stand-in database answers three reads, 50 ms apart, then fails every one: the stop counts
  // the stretch since the last answer as a gap, and answers the same record however often called.
  let reads = 0;
  const fake = {
    unsafe: async (query: string) => {
      if (query === ACTIVITY_LOCKS) {
        reads++;
        if (reads > 3) throw new Error("connection lost");
        return [{ from_us: reads * 50_000, held: "[]" }];
      }
      return [{ to_us: reads * 50_000, open: "[]" }];
    },
  } as unknown as SQL;
  const sampler = startActivitySampler(fake);
  await sampler.firstRead(5_000);
  while (reads < 6) await Bun.sleep(20);
  const stopped = await sampler.stop();
  expect(await sampler.stop()).toBe(stopped);
  expect(stopped).toMatchObject({
    reads: 3,
    first_read: { from_us: 50_000, to_us: 50_000 },
    last_read: { from_us: 150_000, to_us: 150_000 },
  });
  expect(stopped.failed_reads).toBeGreaterThan(0);
  expect(stopped.gaps).toEqual([{ from_us: 150_000, to_us: stopped.stopped_us }]);
  const tail = serverTx({ pid: 7, vxid: "3/1", started_ms: 160, ended_ms: 200, last_ms: 200 });
  expect(sampledStarts([tail], stopped).coverage.uncovered[0]?.why).toMatch(
    /^the sampler's last read began at /
  );
});

test("R17 3: a cold reset's targets take each planning catalog's TOAST relation and its index; a planning catalog's target qualifies only keeping no page, any other target at most 1% of its pages; and the record calls it a qualification of the reset, not proof that planning ran cold", () => {
  expect(COLD_TARGETS).toContain(
    "select c.reltoastrelid, true, true from leaves l join pg_class c on c.oid = l.relid"
  );
  expect(COLD_TARGETS).toContain("where l.catalog and c.reltoastrelid <> 0");
  const tally = (resident: number) => ({
    files: 1,
    pages: 200,
    resident_before: 200,
    resident_after: resident,
    unmeasured_files: 0,
  });
  const target = (change: Partial<ColdTarget>): ColdTarget => ({
    relation: "pg_toast.pg_toast_2619",
    filenode: "2840",
    pages: 200,
    catalog: true,
    buffers_left: 0,
    page_cache: tally(0),
    ...change,
  });
  expect(
    coldQualification(true, [
      target({}),
      target({
        relation: "public.embeddings",
        catalog: false,
        buffers_left: 2,
        page_cache: tally(2),
      }),
    ])
  ).toEqual([]);
  // The undo control: round 16 let a planning catalog's target keep 1% of its pages.
  expect(
    coldQualification(true, [target({ buffers_left: 1 }), target({ page_cache: tally(1) })])
  ).toEqual([
    "pg_toast.pg_toast_2619 kept 1 of its 200 pages in shared buffers (a planning catalog's target may keep none)",
    "pg_toast.pg_toast_2619 kept 1 of its 200 pages in the page cache (a planning catalog's target may keep none)",
  ]);
  expect(COLD_RESET_LIMITS).toContain("a qualification of the reset");
  expect(COLD_RESET_LIMITS).toContain("not proof that planning ran cold");
  expect(COLD_RESET_LIMITS).toContain("each backend's own catalog caches stay warm");
  expect(readFileSync(join(import.meta.dir, "../loadtest/README.md"), "utf8")).toContain(
    "not proof that planning ran cold"
  );
});

test("R17 4: each throttle arm is told by the id the stub answered for it: arming the same text again gets a new id, and an earlier arm's consumption is no consumption of the next", () => {
  const digest = "c".repeat(64);
  const log = [
    `loadgen stub-embed: throttle: armed arm-1 ${digest} for 2m0s`,
    `loadgen stub-embed: throttle: consumed arm-1 ${digest}`,
    `loadgen stub-embed: throttle: armed arm-2 ${digest} for 2m0s`,
  ].join("\n");
  expect(throttleConsumed(log, 0, "arm-1", digest)).toBe(true);
  // The undo control: round 16 looked for the digest alone, so the first arm's consumption
  // served the second.
  expect(throttleConsumed(log, 0, "arm-2", digest)).toBe(false);
  expect(
    throttleConsumed(
      `${log}\nloadgen stub-embed: throttle: consumed arm-2 ${digest}`,
      0,
      "arm-2",
      digest
    )
  ).toBe(true);
  expect(
    throttleConsumed(`loadgen stub-embed: throttle: consumed arm-10 ${digest}`, 0, "arm-1", digest)
  ).toBe(false);
  // The line is the stub's own (its arms, and its test, are in loadtest/stubembed.go).
  expect(readFileSync(join(import.meta.dir, "../loadtest/stubembed.go"), "utf8")).toContain(
    's.lg.Printf("throttle: consumed %s %s", one.id, one.digest)'
  );
});

test("R17 5: a cancellation is recorded as the stub answered it, cancelled, or the arm already consumed, expired or cancelled, else failed; a drive whose arm may still stand leaves its writer unproven", () => {
  const answer = (status: number, state: string, arm = "arm-3") => ({
    status,
    answer: { arm, sha256: "d".repeat(64), state },
  });
  expect(throttleCancel("arm-3", answer(200, "cancelled"))).toEqual({
    state: "cancelled",
    detail: "the stub cancelled the arm",
  });
  expect(throttleCancel("arm-3", answer(409, "consumed")).state).toBe("consumed");
  expect(throttleCancel("arm-3", answer(409, "expired")).state).toBe("expired");
  expect(throttleCancel("arm-3", answer(409, "cancelled")).state).toBe("cancelled");
  // The undo control: round 16 marked an arm cancelled whatever its DELETE answered.
  expect(
    throttleCancel("arm-3", { status: 404, answer: { error: { code: "no_such_arm" } } })
  ).toEqual({ state: "failed", detail: 'the stub answered 404 {"error":{"code":"no_such_arm"}}' });
  expect(throttleCancel("arm-3", answer(200, "cancelled", "arm-4")).state).toBe("failed");
  expect(throttleCancel("arm-3", answer(409, "armed")).state).toBe("failed");
  expect(throttleCancel("arm-3", new Error("connect ECONNREFUSED"))).toEqual({
    state: "failed",
    detail: "connect ECONNREFUSED",
  });
  const arm = (change: Partial<ThrottleArm>): ThrottleArm => ({
    id: "arm-3",
    digest: "d".repeat(64),
    armed_us: 3 * S,
    consumed_us: null,
    cancel: null,
    ...change,
  });
  expect(
    armLeftStanding(
      writerDrive({
        throttle_arms: [
          arm({ consumed_us: 4 * S }),
          arm({ id: "arm-4", cancel: { state: "expired", detail: "the arm was already expired" } }),
        ],
      })
    )
  ).toBeNull();
  const failed = writerDrive({
    throttle_arms: [arm({ cancel: { state: "failed", detail: "connect ECONNREFUSED" } })],
  });
  const standing =
    "the meaning-retry-try drive could not cancel its throttle arms (arm-3: connect ECONNREFUSED), so an arm may have stood past the drive";
  expect(armLeftStanding(failed)).toBe(standing);
  expect(armLeftStanding(writerDrive({ throttle_arms: [arm({})] }))).toContain(
    "arm-3: no cancellation was answered"
  );
  const owners: LivenessOwner[] = MAIN_WAITS_TRY_SITES.map((site) => ({
    site,
    owner: `issue/${site}`,
    source: "B5",
    history: livenessHistory([0, "refused"], [2, "written"]),
    tokens: [debtToken('{"captured":true}')],
    completed_us: 3 * S,
    observed_us: 1000 * S,
  }));
  expect(livenessCase(owners, {}, [], MEANING_INVOCATION).verdict).toBe("pass");
  expect(livenessCase(owners, {}, [], MEANING_INVOCATION, {}, { retry: standing })).toMatchObject({
    verdict: "unproven",
    reasons: [`the retry writer is unproven: ${standing}`],
  });
});

test("R17 6: a failed read belongs to the owed period it read for, with its time: the backlog judges only an owner's periods refused in the window, so a later period's failed read leaves an earlier proven write standing, and the liveness record judges each period by its own reads", () => {
  const failure = (period: number, atUs: number, clearedUs: number | null = null): ReadError => ({
    period,
    at_us: atUs,
    error: "canceling statement due to statement timeout",
    cleared_us: clearedUs,
  });
  const record = flatBacklog(WINDOW_START - S, WINDOW_END + 3 * S);
  record.owners = [
    {
      site: "claim",
      owner: "issue/A-2",
      history: [
        { at_us: WINDOW_START + S, what: "refused" },
        { at_us: WINDOW_START + 2 * S, what: "written" },
        { at_us: WINDOW_END + S, what: "refused" },
      ],
      tokens: [debtToken('{"captured":true}')],
      read_errors: [failure(1, WINDOW_END + 2 * S)],
    },
    {
      site: "commit",
      owner: "issue/A-1",
      history: [{ at_us: WINDOW_START + S, what: "refused" }],
      tokens: [debtToken('{"captured":true}')],
      read_errors: [failure(0, WINDOW_START + 2 * S, WINDOW_START + 3 * S)],
    },
  ];
  const section = refusalBacklogSection(record, WINDOW_START, WINDOW_END);
  // The undo control: round 16 read the owner's latest error and every period's token, so the
  // later period's failed read made the window's written debt unread and failed the head.
  expect(section.refused.map((one) => [one.site, one.debt, one.written_at !== null])).toEqual([
    ["claim", "owed", true],
    ["commit", "owed", false],
  ]);
  expect(section.failures).toEqual([]);
  const standing = flatBacklog(WINDOW_START - S, WINDOW_END + 3 * S);
  standing.owners = [
    {
      site: "commit",
      owner: "issue/A-1",
      history: [{ at_us: WINDOW_START + S, what: "refused" }],
      tokens: [debtToken('{"captured":true}')],
      read_errors: [failure(0, WINDOW_START + 2 * S)],
    },
  ];
  expect(refusalBacklogSection(standing, WINDOW_START, WINDOW_END).failures).toEqual([
    expect.stringMatching(
      /^commit issue\/A-1 was refused 1 times in the window \(.*\), and its debt could not be read: the latest read of its period refused at .* failed at .*: canceling statement due to statement timeout$/
    ),
  ]);
  expect(standingReadError({ read_errors: [failure(0, 5, 6)] }, 0, 10)).toBeUndefined();
  expect(standingReadError({ read_errors: [failure(0, 5)] }, 1, 10)).toBeUndefined();
  expect(standingReadError({ read_errors: [failure(1, 5)] }, 1, 10)).toEqual(failure(1, 5));
  const owners: LivenessOwner[] = MAIN_WAITS_TRY_SITES.map((site) => ({
    site,
    owner: `issue/${site}`,
    source: "B5",
    history: livenessHistory([0, "refused"], [2, "written"]),
    tokens: [debtToken('{"captured":true}')],
    completed_us: 3 * S,
    observed_us: 1000 * S,
  }));
  const retry = owners.find((one) => one.site === "retry") as LivenessOwner;
  retry.history = livenessHistory([0, "refused"], [2, "written"], [5, "refused"]);
  retry.read_errors = [failure(1, 6 * S)];
  const judged = livenessCase(owners, {}, [], MEANING_INVOCATION);
  expect(judged.reasons).toEqual([
    expect.stringMatching(
      /^retry issue\/retry \(B5\), refused at 1970-01-01T00:00:05\.000Z, had its latest read fail at 1970-01-01T00:00:06\.000Z \(canceling statement due to statement timeout\), so its write is not judged$/
    ),
  ]);
  expect(judged.witness).toMatchObject({ sites: { retry: { written_in_time: 1 } } });
});

const B7_PROJECT = "STATTACH1";
const B7_OWNERS = ["STATTACH1-1", "STATTACH1-2", "STATTACH1-3"];
const B7_CANARY = "STATTACH1-4";
const b7At = (s: number) => new Date(s * 1000).toISOString();

/** b7Line is one line of a server's text log s seconds after the epoch. */
function b7Line(s: number, level: string, msg: string, fields: string): string {
  return `time=${b7At(s)} level=${level} msg="${msg}" ${fields}`;
}

/** b7Log is the server's log of a B7 run: its boot, one attach rolled back, the attach and a repair. */
const b7Log = [
  b7Line(1, "INFO", "dispatch: transaction evidence threshold", "threshold_ms=2500"),
  b7Line(1, "INFO", "dispatch: listening", "addr=127.0.0.1:1"),
  b7Line(
    70,
    "WARN",
    "dispatch: a meaning vector partition attach passed its bound and rolled back",
    `project=${B7_PROJECT} statement="move of the project's rows" timeout=statement_timeout bound=900ms rows=0 error="canceling statement due to statement timeout"`
  ),
  b7Line(
    75,
    "INFO",
    "dispatch: a meaning vector partition was attached",
    `project=${B7_PROJECT} rows=0 duration=1.25s`
  ),
  b7Line(
    90,
    "INFO",
    "dispatch: meaning vector owner repair batch committed",
    `owner=issue/${B7_CANARY} project=${B7_PROJECT} phase=insert batch=500 after="" through=${B7_CANARY} changed=1 duration=12ms`
  ),
].join("\n");

/**
 * b7Sample is one read of B7's project at s seconds: each expected owner's source as staged, copied
 * once in the project's partition where it is attached (no copy read where it is not), but as
 * changed.
 */
function b7Sample(
  s: number,
  attached: boolean,
  change: Record<string, Partial<AttachOwnerState>> = {}
): AttachSample {
  return {
    at_us: s * S,
    attached,
    owners: [...B7_OWNERS, B7_CANARY].map((id) => ({
      id,
      vector: true,
      repairs: 0,
      content_hash: `h-${id}`,
      digest: `d-${id}`,
      copies: attached ? 1 : null,
      copy_digest: attached ? `d-${id}` : null,
      ...change[id],
    })),
  };
}

/** b7Debt is a read under the key: every owner written, its repair queued, no copy anywhere. */
const b7Debt = b7Sample(
  5,
  false,
  Object.fromEntries([...B7_OWNERS, B7_CANARY].map((id) => [id, { repairs: 1, copies: 0 }]))
);

/** No copy of an owner in the project's attached partition, its repair queued. */
const B7_UNCOPIED: Partial<AttachOwnerState> = { repairs: 1, copies: 0, copy_digest: null };

/**
 * b7Run is a B7 run that passes: the canary settled and staged, the debt, the release bracketed
 * from 10 s, the attach at 76 s, every owner copied by 91 s, and the same at the read after the
 * writes.
 */
function b7Run(change: Partial<AttachLivenessRun> = {}): AttachLivenessRun {
  return {
    project: B7_PROJECT,
    owners: B7_OWNERS,
    canary: B7_CANARY,
    held_us: 1 * S,
    settled_us: 3 * S,
    debt: b7Debt,
    staged: { content_hash: `h-${B7_CANARY}`, digest: `d-${B7_CANARY}` },
    release: { from_us: 10 * S, to_us: 10 * S + 4000 },
    span: { started_us: 10 * S, ended_us: 145 * S },
    samples: [
      b7Sample(20, false, { [B7_CANARY]: { repairs: 1 } }),
      b7Sample(76, true, { [B7_CANARY]: B7_UNCOPIED }),
      b7Sample(91, true),
    ],
    final: b7Sample(92, true),
    writes: {
      writers: 3,
      count: 9000,
      failed: 0,
      first_error: null,
      written: {
        [B7_OWNERS[0] ?? ""]: 3000,
        [B7_OWNERS[1] ?? ""]: 3000,
        [B7_OWNERS[2] ?? ""]: 3000,
        [B7_CANARY]: 1,
      },
      uncovered_ms: 0,
    },
    attaches: [
      meaningFigures("41@1797000000#5/8", {
        error: "canceling statement due to statement timeout",
        length_ms: 950,
      }),
      meaningFigures("41@1797000000#5/9", { length_ms: 1260 }),
    ],
    repairs: [meaningFigures("42@1797000000#6/1", { length_ms: 40 })],
    floor_ms: 0.687,
    ...change,
  };
}

test("R17 7: under continuous writes a new project must get its partition and all its vectors within the attach interval and one repair pass; a repair that never runs, a backlog that grows, or an attach or repair transaction of 2.5 s or more fails it", () => {
  const judged = attachLivenessCase(b7Run(), b7Log, MEANING_INVOCATION);
  expect(judged).toMatchObject({ id: "meaning-attach-liveness", verdict: "pass", reasons: [] });
  expect(judged.witness).toMatchObject({
    attached_us: 76 * S,
    done_us: 91 * S,
    repaired: true,
    attempts: [
      { outcome: "rolled back", bound: "900ms" },
      { outcome: "attached", duration_ms: 1250 },
    ],
  });
  // The undo control: the partition attached and a vector still uncopied at the span's end fails.
  const stuck = attachLivenessCase(
    b7Run({
      samples: [
        b7Sample(76, true, { [B7_CANARY]: B7_UNCOPIED }),
        b7Sample(145, true, { [B7_CANARY]: B7_UNCOPIED }),
      ],
    }),
    b7Log,
    MEANING_INVOCATION
  );
  expect(stuck).toMatchObject({
    verdict: "fail",
    reasons: [
      `${B7_PROJECT} did not get its partition and every expected vector, each copied once, within the attach interval and one repair pass (135 s) of the release: at ${b7At(145)} its partition was attached, lacking ${B7_CANARY} (0 copies)`,
    ],
  });
  // A repair that never ran: repairs still queued at the end, and no repair line since the attach.
  const queued = { [B7_CANARY]: B7_UNCOPIED };
  const unrepaired = attachLivenessCase(
    b7Run({ samples: [b7Sample(76, true, queued), b7Sample(145, true, queued)] }),
    b7Log.split("\n").slice(0, 4).join("\n"),
    MEANING_INVOCATION
  );
  expect(unrepaired.reasons).toContain(
    `the owner repair of ${B7_PROJECT}'s vectors never ran: its partition was attached at ${b7At(76)}, 1 repairs were still queued at ${b7At(145)}, and no "${OWNER_REPAIR_LINE}" line since the release names the insertion of one of its owners`
  );
  // A backlog that grew after the attach fails it, whatever was copied at last.
  expect(
    attachLivenessCase(
      b7Run({
        samples: [
          b7Sample(76, true, queued),
          b7Sample(80, true, { [B7_CANARY]: { ...B7_UNCOPIED, repairs: 3 } }),
          b7Sample(91, true),
        ],
      }),
      b7Log,
      MEANING_INVOCATION
    ).reasons
  ).toEqual([
    `${B7_PROJECT}'s owner repair backlog grew after its partition was attached at ${b7At(76)}: from 1 to 3 at ${b7At(80)}`,
  ]);
  // An attach or repair transaction R3 proved open 2.5 s or more fails it; another path's does not.
  const evidence = (s: number, path: string) =>
    b7Line(
      s,
      "INFO",
      "dispatch: transaction open past the evidence threshold",
      `tx=41@1797000000#5/9 age_ms=2600 threshold_ms=2500 initiating_path="${path}"`
    );
  const store = "github.com/sjawhar/envoy/internal/dispatch/store";
  expect(
    attachLivenessCase(
      b7Run(),
      [
        b7Log,
        evidence(72, `${store}.(*Store).attachMeaningVectorPartition`),
        evidence(88, `${store}.RepairMeaningVectorOwners`),
        evidence(89, `${store}.(*Store).CommitEmbeddings`),
      ].join("\n"),
      MEANING_INVOCATION
    ).reasons
  ).toEqual([
    `an attach transaction (41@1797000000#5/9) was open 2600 ms at ${b7At(72)}, 2.5 s or more (R3's evidence line)`,
    `an owner repair transaction (41@1797000000#5/9) was open 2600 ms at ${b7At(88)}, 2.5 s or more (R3's evidence line)`,
  ]);
  const writes = b7Run().writes;
  expect(
    attachLivenessCase(
      b7Run({ writes: { ...writes, failed: 2, first_error: "deadlock detected" } }),
      b7Log,
      MEANING_INVOCATION
    ).reasons
  ).toEqual([`2 of ${B7_PROJECT}'s vector writes failed (first: deadlock detected)`]);
  expect(ATTACH_AWAITED_STATE).toContain("public.meaning_vectors_owner_repairs r");
  expect(ATTACH_EMBEDDING_WRITE).toContain("returning id");
  expect([goDurationMs("1m2.5s"), goDurationMs("850µs"), goDurationMs("12ms")]).toEqual([
    62_500, 0.85, 12,
  ]);
  expect(goDurationMs("1.5x")).toBeNaN();
  expect(MEANING_CASE_IDS).toContain("meaning-attach-liveness");
});

test("R18 1: B7 is staged behind the attach key: without a read showing every expected owner's repair debt before the release it is unproven, and the canary, written once before the release, must reach meaning_vectors", () => {
  const expected = [...B7_OWNERS, B7_CANARY];
  const written = b7Run().writes.written;
  expect(attachDebt(b7Debt, expected, written)).toBe(true);
  // The undo control: round 17 staged no debt, so a project attached before its writes passed.
  expect(
    attachLivenessCase(b7Run({ debt: null, samples: [] }), b7Log, MEANING_INVOCATION)
  ).toMatchObject({
    verdict: "unproven",
    reasons: [
      `the attach key was held 30 s and no read showed ${B7_PROJECT}'s repair debt (each expected owner written, its vector held, an owner repair queued, no copy in meaning_vectors, the partition unattached)`,
    ],
  });
  // A read is no debt where the partition is attached, a vector is already copied, an owner's
  // repair is not queued, or an owner was never written.
  const debtWith = (owner: Partial<AttachOwnerState>) =>
    b7Sample(
      5,
      false,
      Object.fromEntries(
        expected.map((id) => [id, { repairs: 1, copies: 0, ...(id === B7_CANARY ? owner : {}) }])
      )
    );
  expect(attachDebt({ ...b7Debt, attached: true }, expected, written)).toBe(false);
  expect(attachDebt(debtWith({ copies: 1 }), expected, written)).toBe(false);
  expect(attachDebt(debtWith({ repairs: 0 }), expected, written)).toBe(false);
  expect(attachDebt(b7Debt, expected, { ...written, [B7_CANARY]: 0 })).toBe(false);
  // The canary, never written after the release, gets its copy only through the repair.
  const uncopied = attachLivenessCase(
    b7Run({
      samples: [b7Sample(76, true, { [B7_CANARY]: { repairs: 0, copies: 0, copy_digest: null } })],
    }),
    b7Log,
    MEANING_INVOCATION
  );
  expect(uncopied.verdict).toBe("fail");
  expect(uncopied.reasons[0]).toContain(`lacking ${B7_CANARY} (0 copies)`);
  const script = readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8");
  expect(script).toMatch(
    /await keyHolder\.unsafe\(`select pg_advisory_lock\(\$\{MEANING_ATTACH_KEY\}::bigint\)`\);/
  );
  // The key is released only after a read showed the debt, with the case log open.
  expect(script).toMatch(
    /if \(debt === null\) return attachLivenessCase\([^\n]*\n\s*const log = await openCaseLog\([^\n]*\n\s*const releasingUs = nowMicros\(\);\s*await keyHolder\.unsafe\(`select pg_advisory_unlock/
  );
});

test("R18 2: every expected owner, its issues and its canary, needs a write that wrote its row and its vector in meaning_vectors exactly once, under the project, at the end", () => {
  const expected = [...B7_OWNERS, B7_CANARY];
  const canary = { id: B7_CANARY, digest: `d-${B7_CANARY}` };
  expect(attachComplete(b7Sample(91, true), expected, canary)).toBe(true);
  // The undo control: round 17 took one copied vector of any owner for all of them.
  const twice = b7Sample(91, true, { [B7_OWNERS[1] ?? ""]: { copies: 2 } });
  expect(attachComplete(twice, expected, canary)).toBe(false);
  expect(
    attachComplete(
      b7Sample(91, true, { [B7_OWNERS[2] ?? ""]: { vector: false } }),
      expected,
      canary
    )
  ).toBe(false);
  expect(
    attachComplete(
      b7Sample(91, true, { [B7_OWNERS[0] ?? ""]: { copy_digest: "d-another" } }),
      expected,
      canary
    )
  ).toBe(false);
  expect(
    attachLivenessCase(b7Run({ samples: [twice] }), b7Log, MEANING_INVOCATION).reasons[0]
  ).toContain(`lacking ${B7_OWNERS[1]} (2 copies)`);
  const writes = b7Run().writes;
  expect(
    attachLivenessCase(
      b7Run({
        writes: {
          ...writes,
          written: { ...writes.written, [B7_OWNERS[2] ?? ""]: 0, [B7_CANARY]: 2 },
        },
      }),
      b7Log,
      MEANING_INVOCATION
    ).reasons
  ).toEqual([
    `no write of ${B7_OWNERS[2]} wrote its row`,
    `the canary ${B7_CANARY} was written 2 times, not once before the release`,
  ]);
  const script = readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8");
  expect(script).toContain("writes.written[canary] = canaryRows.length;");
  expect(script).toMatch(
    /if \(rows\.length !== 1\) throw new Error\(`a write of \$\{owner\} wrote/
  );
});

test("R18 3: the writes' cover is their inner intervals, each from its write's completion to just before its COMMIT was sent, and it must hold from the release to the completing read", () => {
  const inner: [number, number][] = [
    [9_000, 40_000],
    [30_000, 70_000],
    [60_000, 100_000],
  ];
  expect(uncoveredMs(inner, 10_000, 95_000)).toBe(0);
  // The undo control: round 17 unioned client envelopes and measured only their inner gaps, so a
  // stretch before the first or after the last write within the interval went unseen.
  expect(uncoveredMs(inner, 0, 110_000)).toBe(19);
  expect(
    uncoveredMs(
      [
        [0, 30_000],
        [42_000, 80_000],
      ],
      0,
      80_000
    )
  ).toBe(12);
  const writes = b7Run().writes;
  expect(
    attachLivenessCase(
      b7Run({ writes: { ...writes, uncovered_ms: 12 } }),
      b7Log,
      MEANING_INVOCATION
    ).reasons
  ).toEqual([
    `${B7_PROJECT}'s writes left 12 ms with no write open between the release and the completing read, so they were not continuous`,
  ]);
  expect(
    attachLivenessCase(
      b7Run({ writes: { ...writes, uncovered_ms: null } }),
      b7Log,
      MEANING_INVOCATION
    ).reasons
  ).toEqual([`no read of ${B7_PROJECT} followed the release, so its writes' cover is not shown`]);
  // Each inner interval opens once the write's statement has answered and closes before COMMIT.
  expect(readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8")).toMatch(
    /await writer\.unsafe\("begin"\);\s*const rows: unknown\[\] = await writer\.unsafe\(ATTACH_EMBEDDING_WRITE, \[[^\]]*\]\);\s*const innerFromUs = nowMicros\(\);\s*await writer\.unsafe\(`select pg_sleep\([^`]*`\);\s*const innerToUs = nowMicros\(\);\s*await writer\.unsafe\("commit"\);/
  );
});

test("R18 4: B7's attach and owner repair transactions, failed attempts included, are graded from their own bounds and estimate at 2.5 s: one past it fails, one not bounded leaves the case unproven, and no committed attach proves nothing", () => {
  const run = b7Run();
  // The undo control: round 17 took the absence of an R3 line as proof of the bound.
  const rolledLong = meaningFigures("41@1797000000#5/7", {
    error: "canceling statement due to statement timeout",
    length_ms: 2600,
  });
  expect(
    attachLivenessCase(
      b7Run({ attaches: [...run.attaches, rolledLong] }),
      b7Log,
      MEANING_INVOCATION
    )
  ).toMatchObject({
    verdict: "fail",
    reasons: ["41@1797000000#5/7 took 2600 ms, not under 2500 ms"],
  });
  expect(
    attachLivenessCase(
      b7Run({ repairs: [meaningFigures("42@1797000000#6/2", { length_ms: 3000 })] }),
      b7Log,
      MEANING_INVOCATION
    ).verdict
  ).toBe("fail");
  expect(
    attachLivenessCase(
      b7Run({ repairs: [meaningFigures("42@1797000000#6/3", { start_by: null })] }),
      b7Log,
      MEANING_INVOCATION
    )
  ).toMatchObject({ verdict: "unproven" });
  expect(
    attachLivenessCase(
      b7Run({ repairs: [meaningFigures("42@1797000000#6/4", { length_ms: null, ran_ms: 40 })] }),
      b7Log,
      MEANING_INVOCATION
    ).reasons
  ).toEqual(["1 attach and owner repair transactions have no end the statement log bounds"]);
  expect(
    attachLivenessCase(
      b7Run({ attaches: [run.attaches[0] as MeaningFigures] }),
      b7Log,
      MEANING_INVOCATION
    ).reasons
  ).toEqual([`the statement log holds no attach of ${B7_PROJECT}'s partition that committed`]);
  expect(
    ATTACH_KEY_STATEMENT.test(
      "select pg_try_advisory_xact_lock($1), exists(select 1 from pg_inherits h"
    )
  ).toBe(true);
});

test("R18 5: before a case log stops its sampler it waits, boundedly, for a read that began after its last transaction ended, and the sampling session is named as the recipe's own", async () => {
  let at = 1_000_000;
  const fake = {
    unsafe: async (query: string) => {
      if (query === ACTIVITY_LOCKS) {
        at += 50_000;
        return [{ from_us: at, held: "[]" }];
      }
      return [{ to_us: at, open: "[]" }];
    },
  } as unknown as SQL;
  const sampler = startActivitySampler(fake);
  await sampler.firstRead(5_000);
  // The undo control: round 17 stopped at once, with no read past the last end.
  expect(await sampler.readAfter(1_200_000, 5_000)).toBe(true);
  const stopped = await sampler.stop();
  expect(stopped.last_read?.from_us ?? 0).toBeGreaterThanOrEqual(1_200_000);
  const never = startActivitySampler({
    unsafe: async () => {
      throw new Error("connection lost");
    },
  } as unknown as SQL);
  expect(await never.readAfter(0, 200)).toBe(false);
  await never.stop();
  const script = readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8");
  expect(script).toContain(
    'await nameSession(sampling, "watch", "short-transactions-meaning-sampler"),'
  );
  expect(script).toContain("await log.sampler.readAfter(lastEndUs, ACTIVITY_CLOSING_READ_MS);");
});

test("R18 6: a read error is judged as of the endpoint observation: one that failed after it, or a clearing after it, does not change what the endpoint saw", () => {
  const failure = (atUs: number, clearedUs: number | null = null): ReadError => ({
    period: 0,
    at_us: atUs,
    error: "canceling statement due to statement timeout",
    cleared_us: clearedUs,
  });
  expect(standingReadError({ read_errors: [failure(5)] }, 0, 4)).toBeUndefined();
  expect(standingReadError({ read_errors: [failure(5, 9)] }, 0, 6)).toEqual(failure(5, 9));
  expect(standingReadError({ read_errors: [failure(5, 9)] }, 0, 9)).toBeUndefined();
  const owner = (errors: ReadError[], writtenUs: number | null = null) => {
    const record = flatBacklog(WINDOW_START - S, WINDOW_END + S);
    record.owners = [
      {
        site: "commit",
        owner: "issue/A-1",
        history: [
          { at_us: WINDOW_START + S, what: "refused" },
          ...(writtenUs === null ? [] : [{ at_us: writtenUs, what: "written" as const }]),
        ],
        tokens: [debtToken('{"captured":true}')],
        read_errors: errors,
      },
    ];
    return refusalBacklogSection(record, WINDOW_START, WINDOW_END);
  };
  // The undo control: round 17 read every error the owner ever had, so a read failed after the
  // endpoint made the window's debt unread.
  expect(owner([failure(WINDOW_END + 5 * S)]).failures).toEqual([]);
  const unread = [
    expect.stringMatching(
      /and its debt could not be read: the latest read of its period refused at /
    ),
  ];
  expect(owner([failure(WINDOW_START + 2 * S, WINDOW_END + 4 * S)]).failures).toEqual(unread);
  // A period written only after the endpoint was still owed there, so its failed read stands.
  expect(owner([failure(WINDOW_START + 2 * S)], WINDOW_END + 10 * S).failures).toEqual(unread);
});

test("R19 1: while B7 waits for the attach its reads open neither meaning_vectors nor its default partition: the catalogs, the queue and the embeddings until the partition is attached, then that partition alone; only the read under the held key scans meaning_vectors", () => {
  const scan = /(from|join)\s+public\.meaning_vectors(_default)?\s/;
  // The undo control: round 18 counted copies through meaning_vectors at every read after the
  // release, so its ACCESS SHARE on the default partition could refuse the attach's NOWAIT lock.
  expect(ATTACH_AWAITED_STATE).not.toMatch(scan);
  expect(ATTACH_AWAITED_STATE).toContain("from pg_inherits h join pg_class c");
  expect(ATTACH_AWAITED_STATE).toContain("from public.meaning_vectors_owner_repairs r");
  const copies = attachCopyState("meaning_vectors_stattach1");
  expect(copies).not.toMatch(scan);
  expect(copies).toContain('from public."meaning_vectors_stattach1" v');
  expect(attachCopyState('a"b')).toContain('from public."a""b" v');
  expect(ATTACH_STAGED_STATE).toMatch(scan);
  const script = readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8");
  expect(script).toContain("const sample = await sampleOf(ATTACH_STAGED_STATE);");
  expect(script).toMatch(
    /if \(statement === ATTACH_AWAITED_STATE && rows\[0\]\?\.attached === true\)\s*rows = await reader\.unsafe\(copyState, params\);/
  );
  expect(script).toMatch(
    /for \(;;\) \{\s*const sample = await sampleOf\(ATTACH_AWAITED_STATE\);\s*run\.samples\.push\(sample\);/
  );
});

test("R19 2: the canary's copy must hold the identity staged with the debt, and a repair line must name its insertion; a change of the canary's row after staging leaves the case unproven", () => {
  const expected = [...B7_OWNERS, B7_CANARY];
  const staged = { id: B7_CANARY, digest: `d-${B7_CANARY}` };
  // The canary's row rewritten after the attach, and its copy made from that row: the copy matches
  // the row as it stands but not as it was staged.
  const rewritten = { content_hash: "h-queue", digest: "d-queue", copy_digest: "d-queue" };
  const after = b7Sample(91, true, { [B7_CANARY]: rewritten });
  // The undo control: round 18 compared the canary's copy with its row as it stood at the end.
  expect(attachComplete(after, expected, staged)).toBe(false);
  expect(attachComplete(after, expected, { id: B7_CANARY, digest: "d-queue" })).toBe(true);
  const changed = attachLivenessCase(
    b7Run({
      samples: [b7Sample(76, true, { [B7_CANARY]: B7_UNCOPIED }), after],
      final: b7Sample(92, true, { [B7_CANARY]: rewritten }),
    }),
    b7Log,
    MEANING_INVOCATION
  );
  expect(changed).toMatchObject({
    verdict: "unproven",
    reasons: [
      `the canary ${B7_CANARY}'s embeddings row changed after staging: at ${b7At(91)} its content hash was h-queue (staged h-${B7_CANARY}) and its vector's digest d-queue (staged d-${B7_CANARY}), so its copy may not be the repair's`,
    ],
  });
  expect(changed.witness).toMatchObject({ canary_changed_us: 91 * S });
  // A repair line that names another owner, or the canary's delete phase alone, is no insertion.
  const insertion = `no "${OWNER_REPAIR_LINE}" line of ${B7_PROJECT} since the release names the canary's insertion (owner issue/${B7_CANARY}, phase insert, changed 1 or more), so its copy is not the repair's`;
  const withRepair = (fields: string) =>
    [
      ...b7Log.split("\n").slice(0, 4),
      b7Line(90, "INFO", "dispatch: meaning vector owner repair batch committed", fields),
    ].join("\n");
  for (const fields of [
    `owner=issue/${B7_OWNERS[0]} project=${B7_PROJECT} phase=insert changed=1`,
    `owner=issue/${B7_CANARY} project=${B7_PROJECT} phase=delete changed=1`,
    `owner=issue/${B7_CANARY} project=${B7_PROJECT} phase=insert changed=0`,
    `owner=issue/${B7_CANARY} project=OTHER phase=insert changed=1`,
  ])
    expect(attachLivenessCase(b7Run(), withRepair(fields), MEANING_INVOCATION)).toMatchObject({
      verdict: "fail",
      reasons: [insertion],
    });
  expect(
    attachLivenessCase(
      b7Run(),
      withRepair(`owner=issue/${B7_CANARY} project=${B7_PROJECT} phase=insert changed=1`),
      MEANING_INVOCATION
    ).verdict
  ).toBe("pass");
  const script = readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8");
  expect(script).toContain("const stagedCanary = canaryRows[0];");
  expect(ATTACH_STAGED_STATE).toContain("e.content_hash");
  expect(ATTACH_STAGED_STATE).toContain(
    "encode(sha256(convert_to(e.model || ' ' || (e.embedding)::public.halfvec(1536)::text, 'UTF8')), 'hex')"
  );
});

test("R19 3: the completing read stays under the writes, and a read after every write has finished must find each owner's final vector copied exactly once", () => {
  // The undo control: round 18 judged the completing read alone, so a write that committed after
  // it and left its copy stale went unseen.
  const stale = attachLivenessCase(
    b7Run({ final: b7Sample(92, true, { [B7_OWNERS[0] ?? ""]: { copy_digest: "d-before" } }) }),
    b7Log,
    MEANING_INVOCATION
  );
  expect(stale).toMatchObject({
    verdict: "fail",
    reasons: [
      `after every write of ${B7_PROJECT} had finished, its read at ${b7At(92)} found its partition attached, lacking ${B7_OWNERS[0]} (1 copy, not of its vector)`,
    ],
  });
  expect(attachLivenessCase(b7Run({ final: null }), b7Log, MEANING_INVOCATION)).toMatchObject({
    verdict: "unproven",
    reasons: [`${B7_PROJECT} was not read again after every write had finished`],
  });
  const script = readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8");
  expect(script).toMatch(
    /writing = false;\s*await Promise\.all\(loops\);\s*run\.final = await sampleOf\(ATTACH_AWAITED_STATE\);\s*const closing = run\.samples\.at\(-1\);/
  );
});

test("R19 4: each transaction's start is proven over its own span: an unrelated transaction that began before the sampler's first read, or a gap only in its span, takes no other transaction's start away", () => {
  const session = (change: Partial<ServerTransaction>) =>
    serverTx({ pid: 7, session_start_s: 1797000000, ...change });
  const early = session({
    key: "early",
    vxid: "3/1",
    started_ms: 900,
    ended_ms: 3000,
    last_ms: 3000,
  });
  const graded = serverTx({
    key: "graded",
    pid: 8,
    session_start_s: 1797000000,
    vxid: "4/1",
    started_ms: 2000,
    ended_ms: 2100,
    last_ms: 2100,
  });
  // The undo control: round 18 judged coverage from the earliest start of all of them, so the
  // early transaction's took the bracketed one's start away too.
  const { transactions, coverage } = sampledStarts(
    [early, graded],
    activityRecord([sightingOf(early, 850_000)], 1_000_000, 4_000_000)
  );
  expect(transactions.map((tx) => [tx.key, tx.start_by])).toEqual([
    ["early", undefined],
    ["graded", "interval"],
  ]);
  expect(coverage).toEqual({
    transactions: 2,
    uncovered: [
      {
        key: "early",
        begin_us: 850_000,
        end_us: 3_001_000,
        why: expect.stringMatching(
          /^the sampler's first read ended at .*, after the transaction began at /
        ),
      },
    ],
  });
  // A gap in the early transaction's span but past the graded one's end leaves the graded one proven.
  const gapped = sampledStarts(
    [early, graded],
    activityRecord([], 0, 4_000_000, [{ from_us: 2_500_000, to_us: 2_800_000 }])
  );
  expect(gapped.transactions.map((tx) => [tx.key, tx.start_by])).toEqual([
    ["early", undefined],
    ["graded", "interval"],
  ]);
});

test("R19 5: each token capture and each no-debt observation has its time, and the endpoint judges a capture only where it came at or before it", () => {
  const owner = { tokens: [debtToken('{"captured":true}', 5), debtToken(null, 7)] };
  expect([4, 5, 6, 7].map((at) => [tokenAsOf(owner, 0, at), tokenAsOf(owner, 1, at)])).toEqual([
    [undefined, undefined],
    ['{"captured":true}', undefined],
    ['{"captured":true}', undefined],
    ['{"captured":true}', null],
  ]);
  expect(tokenAsOf(owner, 2, 9)).toBeUndefined();
  const endpoint = WINDOW_END + S;
  const section = (token: DebtToken) => {
    const record = flatBacklog(WINDOW_START - S, endpoint);
    record.owners = [
      {
        site: "commit",
        owner: "issue/A-1",
        history: [1, 2, 3].map((n) => ({ at_us: WINDOW_START + n * S, what: "refused" as const })),
        tokens: [token],
      },
    ];
    return refusalBacklogSection(record, WINDOW_START, WINDOW_END);
  };
  // The undo control: round 18 took a token by its place in the array, so a no-debt capture after
  // the endpoint read the owner, refused three times in the window, as owing nothing.
  const late = section(debtToken(null, endpoint + S));
  expect(late.refused.map((one) => one.debt)).toEqual(["unread"]);
  expect(late.failures).toEqual([
    expect.stringMatching(/its debt could not be read: no read of an owed period succeeded$/),
  ]);
  expect(section(debtToken('{"captured":true}', endpoint + S)).refused[0]?.debt).toBe("unread");
  expect(section(debtToken(null, endpoint)).refused[0]?.debt).toBe("none");
  const owed = section(debtToken('{"captured":true}', endpoint));
  expect(owed.refused[0]?.debt).toBe("owed");
  expect(owed.stuck).toHaveLength(1);
  // The liveness record judges a capture by its follower's last read.
  const followed: LivenessOwner = {
    site: "commit",
    owner: "issue/A-1",
    source: "B5",
    history: livenessHistory([10, "refused"]),
    tokens: [debtToken(null, 30 * S)],
    completed_us: null,
    observed_us: 20 * S,
  };
  expect(livenessCase([followed], {}, [], MEANING_INVOCATION).reasons).toContainEqual(
    expect.stringMatching(/had no read of its debt succeed, so its write is not judged$/)
  );
  expect(readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8")).toContain(
    "one.tokens.push({ at_us: nowMicros(), token });"
  );
});

test("R19 6: an attach the server rolled back at one of its bounds is recorded from the server's own line, with its statement, timeout, bound and rows", () => {
  // The undo control: round 18 matched the server's earlier text, so every such rollback of the
  // supplied server was missing from the attempts.
  expect(ATTACH_ROLLED_BACK_LINE).toBe(
    "dispatch: a meaning vector partition attach passed its bound and rolled back"
  );
  const line = b7Line(
    70,
    "WARN",
    ATTACH_ROLLED_BACK_LINE,
    `project=${B7_PROJECT} statement="read of its key and partition" timeout=transaction_timeout bound=2.5s rows=-1 error="the attach's read of its key and partition passed its transaction_timeout of 2.5s"`
  );
  expect(attachAttempts(line, B7_PROJECT)).toEqual([
    {
      at_us: 70 * S,
      outcome: "rolled back",
      statement: "read of its key and partition",
      timeout: "transaction_timeout",
      bound: "2.5s",
      rows: -1,
      duration_ms: null,
      error: "the attach's read of its key and partition passed its transaction_timeout of 2.5s",
    },
  ]);
  expect(attachLivenessCase(b7Run(), b7Log, MEANING_INVOCATION).witness).toMatchObject({
    attempts: [{ outcome: "rolled back", timeout: "statement_timeout", bound: "900ms" }, {}],
  });
});

test("R20 1: a transaction the activity sampler does not cover gives no bound from its first logged message: its refusal times nothing in a try drive or a sampled backstop, and only a lower bound already past the bound fails", () => {
  const refusedTx = serverTx({
    pid: 7,
    vxid: "3/1",
    started_ms: 7000,
    ended_ms: 7020,
    last_ms: 7010,
    outcome: "rolled back",
    errors: [{ at_ms: 7010, text: "canceling statement due to lock timeout" }],
  });
  // Sighted open from 1 s, with two gaps in its life: the sampler does not cover it.
  const gaps = [
    { from_us: 2_000_000, to_us: 2_300_000 },
    { from_us: 5_000_000, to_us: 5_400_000 },
  ];
  const record = activityRecord([sightingOf(refusedTx, 1_000_000)], 500_000, 8_000_000, gaps);
  const [uncovered] = sampledStarts([refusedTx], record).transactions;
  expect(startOf(uncovered as ServerTransaction)).toBeNull();
  // The undo control: round 19 timed the refusal from the first logged message, 10 ms.
  expect(refusedAfterMs(uncovered)).toEqual({ ms: 10, proven: false });
  const [covered] = sampledStarts(
    [refusedTx],
    activityRecord([sightingOf(refusedTx, 1_000_000)], 500_000, 8_000_000)
  ).transactions;
  expect(refusedAfterMs(covered)).toEqual({ ms: 6010, proven: true });
  expect(txFigures(uncovered as ServerTransaction, "a try")).toMatchObject({
    start_by: null,
    started_ms: 7000,
    ran_ms: 10,
  });
  const drive = (during: TryDrive["during"], waits: TryDrive["waits"] = []): TryDrive => ({
    holder: "begin; select 1",
    held_ms: 6000,
    waits,
    during,
    after: null,
    refusals: [],
    copied_us: 9,
    passed_us: null,
    observed_us: 0,
    released_us: 0,
  });
  const during = (refusedAfter: number, startBy: "interval" | null): TryDrive["during"] => ({
    key: "7@1#3/1",
    length_ms: 20,
    refused_after_ms: refusedAfter,
    start_by: startBy,
    outcome: "refused",
    detail: "a key a writer holds",
  });
  const judged = (one: TryDrive) =>
    tryDriveCase("meaning-fill-row-try", "w", one, MEANING_INVOCATION);
  expect(judged(drive(during(10, null)))).toMatchObject({
    verdict: "unproven",
    reasons: [
      "the server's batch answered its refusal 10 ms after its first logged message, but the activity sampler does not prove its start, so that bounds nothing",
    ],
  });
  expect(judged(drive(during(1500, null))).verdict).toBe("fail");
  expect(judged(drive(during(10, "interval"))).verdict).toBe("pass");
  expect(
    judged(drive(during(10, "interval"), [{ pid: 7, vxid: "3/1", bounded: null }]))
  ).toMatchObject({
    verdict: "unproven",
    reasons: [
      "1 sightings waited on the held lock with a refusal within 1000 ms of its transaction's first logged message, whose start the activity sampler does not prove (pid 7 3/1)",
    ],
  });
  // A sampled backstop of the lock-wait phase is told the same way: one refused soon after its
  // first logged message only leaves the turned site unproven, not passed.
  const turned = structuredClone(
    wait(site("meaning-owner-commit"), [], "blocked waiter", "separate")
  ) as unknown as WaitRecord;
  const backstop = {
    pid: 7,
    backend_start_us: 1_000_000,
    vxid: "3/1",
    length_ms: 2,
    error: "canceling statement due to lock timeout",
  };
  const unprovedProblem =
    "1 requests the samples saw ungranted were refused within 1000 ms of their transactions' first logged messages, but nothing proves those transactions' starts, so they may have waited";
  turned.bounded_refusals = [{ ...backstop, proven: false }];
  expect(contentionVerdict(turned).problems).toContain(unprovedProblem);
  turned.bounded_refusals = [{ ...backstop, proven: true }];
  expect(contentionVerdict(turned).problems).not.toContain(unprovedProblem);
  expect(readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8")).toContain(
    "after === null || after.ms > MEANING_TRY_ANSWER_MS ? false : after.proven ? true : null,"
  );
});

test("R20 2: the canary is staged only once its own embedding has settled, and its identity is the row its one staging write left", () => {
  // The undo control: round 19 wrote the canary at once, so a queue call claimed before that
  // write could land after it.
  expect(attachLivenessCase(b7Run({ settled_us: null }), b7Log, MEANING_INVOCATION)).toMatchObject({
    verdict: "unproven",
    reasons: [
      `the canary ${B7_CANARY}'s own embedding did not settle within ${WRITER_BOUNDS.commit.bound_s} s of its creation (its vector written at its own text, no queue call of it pending, no text owed), so a queue call of it could still overwrite its staging write`,
    ],
  });
  expect(ATTACH_CANARY_SETTLED).toContain("e.embedded_hash is not distinct from e.content_hash");
  expect(ATTACH_CANARY_SETTLED).toContain("not e.dead");
  expect(ATTACH_CANARY_SETTLED).toContain(
    "not exists (select 1 from public.embeddings_issue_owed o where o.issue_key = $1)"
  );
  expect(ATTACH_EMBEDDING_WRITE).toContain(
    "returning id, content_hash, encode(sha256(convert_to(model || ' ' || (embedding)::public.halfvec(1536)::text, 'UTF8')), 'hex') as digest"
  );
  const script = readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8");
  expect(script).toMatch(
    /while \(run\.settled_us === null && nowMicros\(\) < settleByUs\) \{[\s\S]{0,300}\}\s*if \(run\.settled_us === null\)\s*return attachLivenessCase\([^\n]*\n\s*const canaryRows[^=]*= await reader\.unsafe\(\s*ATTACH_EMBEDDING_WRITE,\s*\[canary, 0\.5, model\]/
  );
  expect(script).toContain("const stagedCanary = canaryRows[0];");
  // A canary already changed when the debt was read leaves the case unproven too.
  const moved = b7Sample(5, false, {
    [B7_CANARY]: { repairs: 1, copies: 0, digest: "d-queue" },
  });
  expect(
    attachLivenessCase(b7Run({ debt: moved }), b7Log, MEANING_INVOCATION).reasons
  ).toContainEqual(
    expect.stringMatching(
      new RegExp(`^the canary ${B7_CANARY}'s embeddings row changed after staging: at ${b7At(5)}`)
    )
  );
});

test("R20 3: the release is bracketed by the moment before the unlock is sent and the one after it is answered, and the evidence and the deadline run from the earlier", () => {
  // The canary's repair logged between the two: admitted, from the earlier.
  const early = [
    ...b7Log.split("\n").slice(0, 4),
    `time=${new Date(10_002).toISOString()} level=INFO msg="dispatch: meaning vector owner repair batch committed" owner=issue/${B7_CANARY} project=${B7_PROJECT} phase=insert changed=1`,
  ].join("\n");
  expect(attachLivenessCase(b7Run(), early, MEANING_INVOCATION).verdict).toBe("pass");
  // The undo control: round 19 started the span at the unlock's answer, so that line fell before it.
  expect(
    attachLivenessCase(
      b7Run({ span: { started_us: 10 * S + 4000, ended_us: 145 * S + 4000 } }),
      early,
      MEANING_INVOCATION
    ).verdict
  ).toBe("fail");
  const script = readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8");
  expect(script).toMatch(
    /const releasingUs = nowMicros\(\);\s*await keyHolder\.unsafe\(`select pg_advisory_unlock[^\n]*\n\s*held = false;\s*run\.release = \{ from_us: releasingUs, to_us: nowMicros\(\) \};\s*run\.span = \{\s*started_us: releasingUs,\s*ended_us: releasingUs \+ MEANING_ATTACH_LIVENESS_SPAN_S \* 1_000_000,/
  );
  expect(script).toContain("uncoveredMs(spans, releasingUs, closing.at_us)");
});

test("R20 4: a project's vectors arrive in its owner repair's insert lines that changed a copy, as the server writes them, and no wait line is needed", () => {
  expect(OWNER_REPAIR_LINE).toBe("dispatch: meaning vector owner repair batch committed");
  const line = (s: number, fields: string) =>
    b7Line(s, "INFO", OWNER_REPAIR_LINE, `${fields} batch=500 after="" through=x duration=12ms`);
  const log = [
    line(20, `owner=issue/A-1 project=P phase=delete changed=3`),
    line(21, `owner=issue/A-1 project=P phase=insert changed=1`),
    line(22, `owner=comment_block/comment/0d1e project=P phase=insert changed=2`),
    line(23, `owner=issue/A-2 project=P phase=insert changed=0`),
    line(24, `owner=issue/A-3 project=Q phase=insert changed=1`),
    line(5, `owner=issue/A-4 project=P phase=insert changed=1`),
    b7Line(
      25,
      "INFO",
      "dispatch: meaning vector owner repair waits for its project's partition",
      "owner=issue/A-5 project=P"
    ),
  ].join("\n");
  // The undo control: round 19 took any line naming an owner, the delete phase or another
  // project's included.
  expect(repairArrivals(log, "P", 10 * S)).toEqual(["issue/A-1", "comment_block/comment/0d1e"]);
  expect(b7Log).not.toContain("waits for its project's partition");
  expect(attachLivenessCase(b7Run(), b7Log, MEANING_INVOCATION).verdict).toBe("pass");
});

test("R20 5: the server's default-partition holds are gone, so the recipe neither drives nor probes them: no B4, no admission probe, and B3 stages its own attach", () => {
  expect(MEANING_CASE_IDS).not.toContain("meaning-attach-wait");
  expect(MEANING_CASE_IDS).toContain("meaning-attach-move");
  const script = readFileSync(join(import.meta.dir, "short-transactions.ts"), "utf8");
  // The undo control: round 19 drove B4 and probed the admission's DO block.
  expect(script).not.toContain("meaning-attach-wait");
  expect(script).not.toContain("meaning_vectors_default where false");
  expect(script).toContain("B3's staging did not detach the project's partition");
  expect(readFileSync(join(import.meta.dir, "..", "loadtest", "README.md"), "utf8")).not.toContain(
    "meaning-attach-wait"
  );
});

// --- the length proof by the database's own timer (Verification v30) ------------------------------

/** A moment of the timer tests: 2026-12-14 06:00 UTC, in microseconds. */
const TT = Date.parse("2026-12-14T06:00:00Z") * 1000;

/** RFC 3339 with microseconds, UTC, as the span records write their times. */
function rfcUs(us: number): string {
  return `${new Date(Math.floor(us / 1000)).toISOString().slice(0, -1)}${String(us % 1000).padStart(3, "0")}Z`;
}

/** A line of PostgreSQL 18's log under the timer's log_line_prefix, as the server writes it. */
function pgLine(
  us: number,
  pid: number,
  user: string,
  app: string,
  level: string,
  text: string,
  backendStartS = Math.floor((TT - 60 * S) / S)
): string {
  const at = new Date(Math.floor(us / 1000)).toISOString().replace("T", " ").replace("Z", " UTC");
  return `${at} [${pid}] ${user}@st_run ${app} xid=0 vxid=3/7 session=${backendStartS.toString(16)}.${pid.toString(16)} ${level}:  ${text}`;
}

/** The opening paths of a span: an R1 group's, a census path's, the search by meaning's, two sites'. */
const PATH_OF = {
  commit:
    "github.com/sjawhar/envoy/internal/dispatch/embedqueue.commitEmbeddings queue.go:1352 < github.com/sjawhar/envoy/internal/dispatch/embedqueue.ProcessBatch queue.go:600",
  keyword:
    "github.com/sjawhar/envoy/internal/dispatch/api.(*server).beginSearchScan search.go:1336 < github.com/sjawhar/envoy/internal/dispatch/api.(*server).runKeywordsOnly search.go:900",
  meaning:
    "github.com/sjawhar/envoy/internal/dispatch/api.(*server).beginMeaningScan search.go:1392 < github.com/sjawhar/envoy/internal/dispatch/api.(*server).runMeaningSearch search.go:1200",
  attach:
    "github.com/sjawhar/envoy/internal/dispatch/store.(*Store).attachMeaningVectorPartition meaning_vectors_partitions.go:125 < github.com/sjawhar/envoy/internal/dispatch/store.(*Store).EnsureMeaningVectorPartitions meaning_vectors_partitions.go:90",
  repair:
    "github.com/sjawhar/envoy/internal/dispatch/store.repairMeaningVectorOwnerBatch meaning_vectors_owner_repair.go:250 < github.com/sjawhar/envoy/internal/dispatch/store.repairOneMeaningVectorOwner meaning_vectors_owner_repair.go:140",
};

/** A span's open record and, where it ended, its end record, as the transaction watch logs them. */
function spanLines(span: {
  pid: number;
  seq?: number;
  start: number;
  end?: number;
  kind?: string;
  path: string;
  exempt?: boolean;
  /** The backend_start text; by default the backend of every pgLine, a minute before TT. */
  backendStart?: string;
}): string[] {
  const common = `process=p1 exempt=${span.exempt ?? false} span=p1/${span.pid}/${span.seq ?? 1} pid=${span.pid} backend_start=${span.backendStart ?? rfcUs(TT - 60 * S)} application=dispatch span_start=${rfcUs(span.start)} threshold_ms=${SPANS_AFTER_MS} initiating_path=${JSON.stringify(span.path)}`;
  const open = `time=${rfcUs(span.start + S)} level=INFO msg="dispatch: transaction span open" ${common}`;
  return span.end === undefined
    ? [open]
    : [
        open,
        `time=${rfcUs(span.end)} level=INFO msg="dispatch: transaction span ended" ${common} span_end=${rfcUs(span.end)} length_us=${span.end - span.start} end=${span.kind ?? "commit"}`,
      ];
}

const MEASURED_WINDOW: TimerWindow = {
  name: "measured",
  from_us: TT,
  to_us: TT + 600 * S,
  limit_ms: 5000,
  at_limit: false,
  set: "r1-moved",
};
const COLD_WINDOW: TimerWindow = { ...MEASURED_WINDOW, name: "cold", set: "every" };
const FAILOVER_WINDOW: TimerWindow = {
  ...MEASURED_WINDOW,
  name: "failover",
  limit_ms: 2500,
  at_limit: true,
  set: "every",
};

/** The failover window's making inside the barrier, at transactionMs. */
function barrierMade(transactionMs: number = ROLE_TIMER.failover_transaction_timeout_ms) {
  return {
    window: "failover",
    at_us: TT + 1000,
    transaction_timeout_ms: transactionMs,
    settings: roleSettings(transactionMs),
  };
}

/** judgeTimer judges the given records over windows, each clean unless given. */
function judgeTimer(given: {
  windows?: TimerWindow[];
  arm?: "head" | "base";
  spans?: string[];
  serverLog?: string[];
  pg?: string[];
  role?: RoleTimerRecord | null;
  barrier?: ReturnType<typeof barrierMade> | null;
  inventory?: TimerInventory | null;
}) {
  const windows = given.windows ?? [MEASURED_WINDOW];
  return timerJudgement({
    arm: given.arm ?? "head",
    windows,
    serverLogs: [
      {
        name: "logs/measured.log",
        text: [...SPAN_BOOT, ...(given.spans ?? []), ...(given.serverLog ?? [])].join("\n"),
      },
    ],
    pgLog: (given.pg ?? []).join("\n"),
    role: given.role === undefined ? roleTimerOf(windows) : given.role,
    barrierMade: given.barrier ?? null,
    inventory: given.inventory === undefined ? CLEAN_INVENTORY : given.inventory,
  });
}

test("Timer 1: the run sets the role's timeouts after the first boot, reads them at each window's start and end, and fails a backend of the role older than the setting, a Dispatch drive logged in as another role and a recipe session logged in as the role", () => {
  expect(roleTimerStatements("dispatch", "st_run", 5000)).toEqual([
    `alter role "dispatch" in database "st_run" set transaction_timeout = '5000ms'`,
    `alter role "dispatch" in database "st_run" set idle_in_transaction_session_timeout = '4900ms'`,
    `alter role "dispatch" in database "st_run" set trace_notify = 'on'`,
    `alter role "dispatch" in database "st_run" set log_min_messages = 'debug1'`,
  ]);
  expect(roleSettings(2500).slice(0, 2)).toEqual([
    "transaction_timeout=2500ms",
    "idle_in_transaction_session_timeout=4900ms",
  ]);
  expect(dsnTimerProblems("postgres://dispatch@127.0.0.1:5432/st_run?sslmode=disable")).toEqual([]);
  // The launcher's own form, libpq's keywords.
  expect(
    dsnTimerProblems("host=127.0.0.1 port=5432 user=dispatch dbname=st_run sslmode=disable")
  ).toEqual([]);
  expect(
    dsnTimerProblems(
      "host=127.0.0.1 user=dispatch dbname=st_run options='-c transaction_timeout=0'"
    )
  ).toEqual(["Dispatch's connection string's options set a timeout at startup"]);
  expect(
    dsnTimerProblems(
      "postgres://dispatch@127.0.0.1:5432/st_run?options=-c%20transaction_timeout%3D0"
    )
  ).toEqual(["Dispatch's connection string's options set a timeout at startup"]);
  expect(
    dsnTimerProblems("postgres://dispatch@h/st_run?idle_in_transaction_session_timeout=0")
  ).toEqual(["Dispatch's connection string sets idle_in_transaction_session_timeout at startup"]);
  const clean = judgeTimer({});
  expect(clean.problems).toEqual([]);
  expect(clean.windows[0]).toMatchObject({ evidence: true, failures: [], unproven: [] });

  const role = roleTimerOf([MEASURED_WINDOW]);
  const start = role.marks.find((mark) => mark.at === "start");
  if (start === undefined) throw new Error("no start mark");
  start.census = [
    {
      pid: 71,
      backend_start_us: TT - 2 * S,
      user: "dispatch",
      application: "dispatch-health",
      backend_type: "client backend",
    },
    {
      pid: 72,
      backend_start_us: TT - 0.5 * S,
      user: "dispatch",
      application: "short-transactions-holder",
      backend_type: "client backend",
    },
  ];
  const old = judgeTimer({
    role,
    pg: [
      pgLine(
        TT + S,
        73,
        "postgres",
        "[unknown]",
        "LOG",
        "connection authorized: user=postgres database=st_run application_name=dispatch-rooms"
      ),
      // The recipe's reads of the database before the role setting stands (the fixture's checks
      // before the first boot) count for nothing; one once it stands is a misused login.
      pgLine(
        TT - 10 * S,
        74,
        "dispatch",
        "[unknown]",
        "LOG",
        "connection authorized: user=dispatch database=st_run application_name=psql"
      ),
      pgLine(
        TT + 2 * S,
        75,
        "dispatch",
        "[unknown]",
        "LOG",
        "connection authorized: user=dispatch database=st_run application_name=psql"
      ),
    ],
  });
  expect(old.windows[0]?.failures.join("\n")).toContain(
    `backend 71 of dispatch (dispatch-health) serving at measured's start logged in at ${isoOf(TT - 2 * S)}, before the role setting`
  );
  expect(old.problems.join("\n")).toContain(
    "the recipe's session short-transactions-holder (pid 72) logged in as dispatch, the Dispatch role"
  );
  expect(old.problems.join("\n")).toContain(
    "a drive of Dispatch's code (dispatch-rooms, pid 73) logged in as postgres, not dispatch"
  );
  expect(old.problems.join("\n")).toContain("the recipe's session psql (pid 75)");
  expect(old.problems.join("\n")).not.toContain("(pid 74)");
  role.marks = role.marks.filter((mark) => mark.at !== "end");
  expect(judgeTimer({ role }).windows[0]?.failures).toContain(
    "the role's defaults were not read at measured's end"
  );
  expect(judgeTimer({ role: null }).problems).toContain(
    "role-timer.json is missing: the run shows no role setting"
  );
});

test("Timer 2: PostgreSQL's log gives each backend's login and disconnection, each 25P04 and 25P03 with its statement, each NOTIFY transaction's start and end, and each lock wait", () => {
  // Lines a private PostgreSQL 18 cluster wrote under the timer's settings.
  const log = timerLog(
    [
      "2026-12-16 05:28:40.185 UTC [54214] dispatch@run [unknown] xid=0 vxid=3/1 session=6b222188.d3c6 LOG:  connection authorized: user=dispatch database=run application_name=dispatch-probe",
      "2026-12-16 05:28:41.688 UTC [54214] dispatch@run dispatch-probe xid=0 vxid=3/2 session=6b222188.d3c6 FATAL:  terminating connection due to transaction timeout",
      "2026-12-16 05:28:41.688 UTC [54214] dispatch@run dispatch-probe xid=0 vxid=3/2 session=6b222188.d3c6 STATEMENT:  select pg_sleep(3)",
      "2026-12-16 05:28:41.688 UTC [54214] dispatch@run dispatch-probe xid=0 vxid= session=6b222188.d3c6 LOG:  disconnection: session time: 0:00:01.505 user=dispatch database=run host=[local]",
      "2026-12-16 05:28:42.481 UTC [54217] dispatch@run dispatch-probe xid=0 vxid=4/2 session=6b222189.d3c9 FATAL:  terminating connection due to idle-in-transaction timeout",
      "2026-12-16 05:28:42.483 UTC [54217] dispatch@run dispatch-probe xid=0 vxid= session=6b222189.d3c9 LOG:  disconnection: session time: 0:00:00.710 user=dispatch database=run host=[local]",
      "2026-12-16 05:28:43.467 UTC [54229] dispatch@run dispatch-probe xid=0 vxid=7/2 session=6b22218b.d3d5 LOG:  process 54229 still waiting for AccessShareLock on relation 16386 of database 16384 after 100.239 ms at character 15",
      "2026-12-16 05:28:43.467 UTC [54229] dispatch@run dispatch-probe xid=0 vxid=7/2 session=6b22218b.d3d5 DETAIL:  Process holding the lock: 54227. Wait queue: 54229.",
      "2026-12-16 05:28:43.773 UTC [54229] dispatch@run dispatch-probe xid=0 vxid=7/2 session=6b22218b.d3d5 LOG:  process 54229 acquired AccessShareLock on relation 16386 of database 16384 after 406.765 ms at character 15",
      "2026-12-16 05:28:44.413 UTC [54235] dispatch@run dispatch-listen xid=0 vxid=8/0 session=6b22218b.d3db DEBUG:  ProcessIncomingNotify",
      "2026-12-16 05:28:44.413 UTC [54235] dispatch@run dispatch-listen xid=0 vxid=8/0 session=6b22218b.d3db DEBUG:  ProcessIncomingNotify: done",
    ].join("\n")
  );
  const session = 0x6b222188;
  expect(log.backends.get(`54214.${session}`)).toEqual({
    pid: 54214,
    session_start_s: session,
    user: "dispatch",
    database: "run",
    application: "dispatch-probe",
    authorized_ms: Date.parse("2026-12-16T05:28:40.185Z"),
    ended_ms: Date.parse("2026-12-16T05:28:41.688Z"),
  });
  expect(
    log.cuts.map(({ pid, code, statement, user }) => ({ pid, code, statement, user }))
  ).toEqual([
    { pid: 54214, code: "25P04", statement: "select pg_sleep(3)", user: "dispatch" },
    { pid: 54217, code: "25P03", statement: null, user: "dispatch" },
  ]);
  expect(log.notifies).toEqual([
    {
      pid: 54235,
      session_start_s: 0x6b22218b,
      user: "dispatch",
      started_ms: Date.parse("2026-12-16T05:28:44.413Z"),
      done_ms: Date.parse("2026-12-16T05:28:44.413Z"),
    },
  ]);
  expect(
    log.lock_waits.map((wait) => wait.line.split("LOG:  ")[1]?.split(" on relation")[0])
  ).toEqual([
    "process 54229 still waiting for AccessShareLock",
    "process 54229 acquired AccessShareLock",
  ]);
});

test("Timer 3: a span ended by the server's reply bounds its transaction; one ended closed or by a transport error counts from its start to its backend's disconnection, or is unproven; an open span is unproven; the search by meaning and exempt spans stand apart", () => {
  const verdict = judgeTimer({
    spans: [
      ...spanLines({ pid: 101, start: TT + 10 * S, end: TT + 14.9 * S, path: PATH_OF.commit }),
      ...spanLines({ pid: 102, start: TT + 20 * S, end: TT + 25.2 * S, path: PATH_OF.commit }),
      ...spanLines({ pid: 103, start: TT + 30 * S, end: TT + 36 * S, path: PATH_OF.keyword }),
      ...spanLines({
        pid: 104,
        start: TT + 40 * S,
        end: TT + 41.2 * S,
        kind: "closed",
        path: PATH_OF.commit,
      }),
      ...spanLines({
        pid: 105,
        start: TT + 50 * S,
        end: TT + 51.2 * S,
        kind: "transport_error",
        path: PATH_OF.commit,
      }),
      ...spanLines({ pid: 106, start: TT + 60 * S, path: PATH_OF.commit }),
      ...spanLines({
        pid: 107,
        start: TT + 70 * S,
        end: TT + 77 * S,
        path: PATH_OF.commit,
        exempt: true,
      }),
      ...spanLines({ pid: 108, start: TT + 80 * S, end: TT + 87 * S, path: PATH_OF.meaning }),
      `time=${rfcUs(TT + 700 * S)} level=INFO msg="dispatch: transaction observer stopped" process=p1 open_spans=1 open_span_ids=p1/106/1`,
    ],
    pg: [
      pgLine(
        TT + 41.5 * S,
        104,
        "dispatch",
        "dispatch",
        "LOG",
        "disconnection: session time: 0:01:41.500 user=dispatch database=st_run host=127.0.0.1 port=5"
      ),
    ],
  });
  const window = verdict.windows[0];
  expect(window?.failures).toEqual([
    "p1/102/1 (embedding-commit) was open 5200 ms by its span, ended by the server's reply (commit), past the window's 5000 ms",
  ]);
  expect(window?.unproven).toEqual([
    "p1/105/1 (embedding-commit): its span ended transport_error and PostgreSQL's log shows no end of backend 105",
    "p1/106/1 (embedding-commit): its process's stop record names it open",
  ]);
  expect(window?.census.map((entry) => [entry.key, entry.path, entry.bound_ms])).toEqual([
    ["p1/103/1", "keyword-search", 6000],
  ]);
  expect(window?.apart.map((entry) => entry.key)).toEqual(["p1/107/1", "p1/108/1"]);
  expect(window?.evidence).toBe(true);
  // The same census span decides c-cold-index's set, and the failover window counts 2.5 s itself.
  expect(
    judgeTimer({
      windows: [COLD_WINDOW],
      spans: spanLines({ pid: 103, start: TT + 30 * S, end: TT + 36 * S, path: PATH_OF.keyword }),
    }).windows[0]?.failures
  ).toEqual([
    "p1/103/1 (keyword-search) was open 6000 ms by its span, ended by the server's reply (commit), past the window's 5000 ms",
  ]);
  expect(
    judgeTimer({
      windows: [FAILOVER_WINDOW],
      barrier: barrierMade(),
      spans: spanLines({ pid: 109, start: TT + 30 * S, end: TT + 32.5 * S, path: PATH_OF.keyword }),
    }).windows[0]?.failures
  ).toEqual([
    "p1/109/1 (keyword-search) was open 2500 ms by its span, ended by the server's reply (commit), at or past the window's 2500 ms",
  ]);
});

/** The lines of an attach cut by its own 2.5 s timer: its span, the cut, its backend's end, the site's refusal and its retry. */
function attachCut(
  given: {
    code?: string | null;
    boundS?: number;
    retried?: boolean;
    codeName?: "25P04" | "25P03";
  } = {}
) {
  const start = TT + 100 * S;
  const cutAt = start + 2.4 * S;
  const ended = start + (given.boundS ?? 2.45) * S;
  const code = given.codeName ?? "25P04";
  const message =
    code === "25P04"
      ? "terminating connection due to transaction timeout"
      : "terminating connection due to idle-in-transaction timeout";
  return {
    spans: spanLines({
      pid: 201,
      start,
      end: cutAt + 0.01 * S,
      kind: "transport_error",
      path: PATH_OF.attach,
    }),
    serverLog: [
      `time=${rfcUs(cutAt + 0.02 * S)} level=WARN msg="dispatch: a meaning vector partition attach passed its bound and rolled back" project=P1 statement=move timeout=transaction_timeout${given.code === null ? "" : ` code=${given.code ?? code}`} bound=2.5s rows=10`,
      ...(given.retried === false
        ? []
        : [
            `time=${rfcUs(cutAt + 60 * S)} level=INFO msg="dispatch: a meaning vector partition was attached" project=P1 rows=10`,
          ]),
    ],
    pg: [
      pgLine(cutAt, 201, "dispatch", "dispatch", "FATAL", message),
      pgLine(
        ended,
        201,
        "dispatch",
        "dispatch",
        "LOG",
        "disconnection: session time: 0:01:02.450 user=dispatch database=st_run host=127.0.0.1 port=5"
      ),
    ],
  };
}

test("Timer 4: a 25P04 or 25P03 of the Dispatch role voids its window, on any path, unless its site's own shorter timer explains it: the site's zero-first timeout, its idle timeout for a 25P03, its path, its refusal line naming the code and a whole lifetime under the limit", () => {
  const start = TT + 30 * S;
  const untied = judgeTimer({
    spans: spanLines({
      pid: 301,
      start,
      end: start + 5.01 * S,
      kind: "transport_error",
      path: PATH_OF.commit,
    }),
    pg: [
      pgLine(
        start + 5 * S,
        301,
        "dispatch",
        "dispatch",
        "FATAL",
        "terminating connection due to transaction timeout"
      ),
      pgLine(
        start + 5 * S,
        301,
        "dispatch",
        "dispatch",
        "STATEMENT",
        "update embeddings set embedding = $1"
      ),
      pgLine(
        start + 5.002 * S,
        301,
        "dispatch",
        "dispatch",
        "LOG",
        "disconnection: session time: 0:01:35.002 user=dispatch database=st_run host=127.0.0.1 port=5"
      ),
    ],
  }).windows[0];
  expect(untied?.evidence).toBe(false);
  expect(untied?.no_evidence[0]).toContain("a 25P04 on backend 301 of dispatch");
  expect(untied?.no_evidence[0]).toContain("the run must go again");
  expect(untied?.failures.join("\n")).toContain("25P04 on backend 301 (path embedding-commit)");
  expect(untied?.cuts[0]).toMatchObject({
    span: "p1/301/1",
    path: "embedding-commit",
    bound_ms: 5003,
  });

  // One role-timer 25P04 on a census path makes the window no evidence too.
  const census = judgeTimer({
    spans: spanLines({
      pid: 302,
      start,
      end: start + 5.01 * S,
      kind: "transport_error",
      path: PATH_OF.keyword,
    }),
    pg: [
      pgLine(
        start + 5 * S,
        302,
        "dispatch",
        "dispatch",
        "FATAL",
        "terminating connection due to transaction timeout"
      ),
      pgLine(
        start + 5.002 * S,
        302,
        "dispatch",
        "dispatch",
        "LOG",
        "disconnection: session time: 0:01:35.002 user=dispatch database=st_run host=127.0.0.1 port=5"
      ),
    ],
  }).windows[0];
  expect(census?.evidence).toBe(false);
  expect(census?.failures).toEqual([]);
  expect(census?.census.map((entry) => entry.key)).toEqual(["p1/302/1", "25P04 on backend 302"]);

  // A cut by the attach's own 2.5 s timer, tied by every condition, keeps the window.
  const tied = judgeTimer(attachCut()).windows[0];
  expect(tied?.evidence).toBe(true);
  expect(tied?.failures).toEqual([]);
  expect(tied?.unproven).toEqual([]);
  expect(tied?.cuts[0]?.tie).toMatchObject({ site: "attach", tied: true, reasons: [] });
  expect(tied?.cuts[0]?.tie.refusal).toContain("code=25P04");
  expect(tied?.cuts[0]?.tie.retried).toContain("dispatch: a meaning vector partition was attached");
  expect(tied?.cuts[0]?.bound_ms).toBe(2451);

  // Without the code on the refusal line, the same cut voids the window.
  const uncoded = judgeTimer(attachCut({ code: null })).windows[0];
  expect(uncoded?.evidence).toBe(false);
  expect(uncoded?.cuts[0]?.tie.reasons).toEqual([
    "no attach refusal line naming code 25P04 follows the cut in logs/measured.log",
  ]);
  // A 25P03 at the owner repair, which sets no idle timeout of its own, is the role's.
  const repairStart = TT + 200 * S;
  const repair = judgeTimer({
    spans: spanLines({
      pid: 401,
      start: repairStart,
      end: repairStart + 1.2 * S,
      kind: "transport_error",
      path: PATH_OF.repair,
    }),
    serverLog: [
      `time=${rfcUs(repairStart + 1.25 * S)} level=WARN msg="dispatch: a meaning vector owner repair batch passed its bound and rolled back" owner=issue/A-1 project=P1 phase=insert code=25P03`,
      `time=${rfcUs(repairStart + 30 * S)} level=INFO msg="dispatch: meaning vector owner repair batch committed" owner=issue/A-1 project=P1 phase=insert`,
    ],
    pg: [
      pgLine(
        repairStart + 1.1 * S,
        401,
        "dispatch",
        "dispatch",
        "FATAL",
        "terminating connection due to idle-in-transaction timeout"
      ),
      pgLine(
        repairStart + 1.101 * S,
        401,
        "dispatch",
        "dispatch",
        "LOG",
        "disconnection: session time: 0:03:21.101 user=dispatch database=st_run host=127.0.0.1 port=5"
      ),
    ],
  }).windows[0];
  expect(repair?.evidence).toBe(false);
  expect(repair?.cuts[0]?.tie.reasons).toEqual([
    "the repair site sets no idle_in_transaction_session_timeout of its own, so a 25P03 there is the role's",
  ]);
  // A 25P03 at the attach, which sets its own idle timeout, is the site's.
  expect(judgeTimer(attachCut({ codeName: "25P03" })).windows[0]?.evidence).toBe(true);
  // A whole lifetime past the limit, or a site whose code sets no 0 first, ties nothing.
  expect(judgeTimer(attachCut({ boundS: 5.2 })).windows[0]?.cuts[0]?.tie.reasons).toEqual([
    "its whole lifetime is bounded at 5201 ms, not under 5000 ms",
  ]);
  expect(
    judgeTimer({
      ...attachCut(),
      inventory: {
        ...CLEAN_INVENTORY,
        sites: { ...CLEAN_INVENTORY.sites, attach: { zero_first: false, idle: true } },
      },
    }).windows[0]?.cuts[0]?.tie.reasons
  ).toEqual(["the attach site does not set its own transaction_timeout after 0"]);
  // A tied cut of the check's set whose site shows no later committed work leaves its retry unproven.
  expect(judgeTimer(attachCut({ retried: false })).windows[0]?.unproven[0]).toContain(
    "no line of the site's committed work follows its refusal, so its retry is not shown"
  );
});

test("Timer 5: at the base a 25P04 under the role's 5 s shows a transaction over 5 s and voids nothing; a span over 5 s alone shows nothing", () => {
  const start = TT + 30 * S;
  const base = judgeTimer({
    arm: "base",
    spans: spanLines({ pid: 502, start: TT + 60 * S, end: TT + 67 * S, path: PATH_OF.commit }),
    pg: [
      pgLine(
        start + 5 * S,
        501,
        "dispatch",
        "dispatch",
        "FATAL",
        "terminating connection due to transaction timeout"
      ),
      pgLine(
        start + 5 * S,
        501,
        "dispatch",
        "dispatch",
        "STATEMENT",
        "update embeddings e set embedding = v.embedding::vector from unnest($1) v where e.id = v.id"
      ),
    ],
  }).windows[0];
  expect(base?.evidence).toBe(true);
  expect(base?.base_evidence.map((cut) => [cut.pid, cut.code])).toEqual([[501, "25P04"]]);
  const spanOnly = judgeTimer({
    arm: "base",
    spans: spanLines({ pid: 502, start: TT + 60 * S, end: TT + 67 * S, path: PATH_OF.commit }),
  }).windows[0];
  expect(spanOnly?.base_evidence).toEqual([]);
  // A cut by a site's own zero-first timer is no evidence of 5 s at the base.
  expect(judgeTimer({ ...attachCut(), arm: "base" }).windows[0]?.base_evidence).toEqual([]);
});

test("Timer 6: the inventory of the tested commit's code reads each site's zero-first transaction_timeout and its own idle timeout, and lists a positive value set without 0, a 0 kept, a startup option and a QueryExecModeExec connection", () => {
  const files = new Map([
    [
      "packages/envoy/internal/dispatch/store/meaning_vectors_partitions.go",
      "\tif _, err := tx.Exec(ctx, `set local transaction_timeout = 0; set local transaction_timeout = `+\n\t\tmillis(meaningVectorsAttachTransactionBound)+\n\t\t`; set local idle_in_transaction_session_timeout = `+millis(meaningVectorsAttachIdleBound)+\n\t\t`; set local statement_timeout = `+millis(step)); err != nil {\n",
    ],
    [
      "packages/envoy/internal/dispatch/store/meaning_vectors_owner_repair.go",
      "const meaningVectorOwnerRepairBatchBounds = `set local transaction_timeout = 0; set local transaction_timeout = '2500ms'; set local statement_timeout = '2500ms'; set local lock_timeout = '1ms'`\n",
    ],
    [
      "packages/envoy/internal/dispatch/docs/task_progress.go",
      '// transaction_timeout is set to 0 first: set local transaction_timeout = 10 in prose.\n\t\t"begin isolation level read committed",\n\t\t"set local transaction_timeout = 0",\n\t\t"set local transaction_timeout = " + millis(b.transaction),\n\t\tstore.StatementTimeoutSetting(b.statement),\n\t\t"set local lock_timeout = " + millis(b.lock),\n\t\t"set local idle_in_transaction_session_timeout = " + millis(b.idle),\n',
    ],
    [
      "packages/envoy/internal/dispatch/store/embedding_project_key_fill.go",
      "\tset_config('transaction_timeout', '0', true), set_config('transaction_timeout', $2, true),\n\tset_config('idle_in_transaction_session_timeout', $3, true)`\n",
    ],
    [
      "packages/envoy/internal/dispatch/docs/old_progress.go",
      '\t"set local transaction_timeout = 4000",\n',
    ],
    [
      "packages/envoy/internal/dispatch/store/transaction_fixture.go",
      "const liftTransactionDeadline = \"set_config('transaction_timeout', '0', true)\"\n",
    ],
    [
      "packages/envoy/internal/dispatch/store/store.go",
      '\tconfig.RuntimeParams["transaction_timeout"] = "5s"\n\tconfig.DefaultQueryExecMode = pgx.QueryExecModeExec\n',
    ],
  ]);
  const inventory = timerInventory("c0ffee", files);
  expect(inventory.sites).toEqual({
    attach: { zero_first: true, idle: true },
    repair: { zero_first: true, idle: false },
    "task-progress": { zero_first: true, idle: true },
    "project-key-fill": { zero_first: true, idle: true },
  });
  expect(inventory.positive_without_zero).toEqual([
    "packages/envoy/internal/dispatch/docs/old_progress.go:1",
  ]);
  expect(inventory.keeps_zero).toEqual([
    "packages/envoy/internal/dispatch/store/transaction_fixture.go:1",
  ]);
  expect(inventory.startup_options).toEqual([
    "packages/envoy/internal/dispatch/store/store.go:1 (transaction_timeout)",
  ]);
  expect(inventory.exec_batch_configs).toEqual([
    "packages/envoy/internal/dispatch/store/store.go:2",
  ]);
  const judged = judgeTimer({ windows: [COLD_WINDOW, MEASURED_WINDOW], inventory });
  expect(judged.problems).toEqual([
    "packages/envoy/internal/dispatch/docs/old_progress.go:1 sets a positive transaction_timeout without first setting 0",
    "packages/envoy/internal/dispatch/store/store.go:1 (transaction_timeout): a Dispatch startup option sets a timeout",
  ]);
  // A connection whose batches pgx writes past the watch leaves c-cold-index's set unproven.
  expect(judged.windows[0]?.unproven).toEqual([
    "QueryExecModeExec batches of packages/envoy/internal/dispatch/store/store.go:2 (unwatched-exec-batch): pgx writes them past the watch, and no record of the database ends them",
  ]);
  expect(judged.windows[1]?.unproven).toEqual([]);
  expect(judged.windows[1]?.census.map((entry) => entry.path)).toEqual(["unwatched-exec-batch"]);
});

test("Timer 7: PostgreSQL's own NOTIFY transactions are bounded by trace_notify's start and done lines; one with no done line is unproven in c-cold-index's set and listed for the census in c-short-transactions'", () => {
  const notify = [
    pgLine(TT + 10 * S, 601, "dispatch", "dispatch-listener", "DEBUG", "ProcessIncomingNotify"),
    pgLine(
      TT + 10.003 * S,
      601,
      "dispatch",
      "dispatch-listener",
      "DEBUG",
      "ProcessIncomingNotify: done"
    ),
    pgLine(TT + 20 * S, 601, "dispatch", "dispatch-listener", "DEBUG", "ProcessIncomingNotify"),
  ];
  const [cold, measured] = judgeTimer({
    windows: [COLD_WINDOW, MEASURED_WINDOW],
    pg: notify,
  }).windows;
  expect(cold?.notifies).toEqual({ count: 2, unbounded: 1, longest_ms: 4 });
  expect(cold?.unproven).toEqual([
    `notify 601.${Math.floor((TT - 60 * S) / S)} at ${isoOf(TT + 20 * S)} (postgres-notify): trace_notify logged its start and no done line`,
  ]);
  expect(measured?.unproven).toEqual([]);
  expect(measured?.census.map((entry) => entry.path)).toEqual(["postgres-notify"]);
});

test("Timer 8: every boot at the head takes the span setting, and a failover window whose role setting is not 2.5 s is no failover evidence", () => {
  expect(
    spansBoots([
      { name: "logs/measured.log", text: SPAN_BOOT.join("\n") },
      {
        name: "logs/boot-a.log",
        text: SPAN_BOOT.map((line) => line.replace(/ spans_after_ms=\d+/, "")).join("\n"),
      },
    ])
  ).toEqual([
    { log: "logs/measured.log", spans_after_ms: SPANS_AFTER_MS },
    { log: "logs/boot-a.log", spans_after_ms: null },
  ]);
  const unset = judgeTimer({ serverLog: [], spans: [] });
  expect(unset.problems).toEqual([]);
  const noSpans = timerJudgement({
    arm: "head",
    windows: [MEASURED_WINDOW],
    serverLogs: [{ name: "logs/measured.log", text: SPAN_BOOT[1] ?? "" }],
    pgLog: "",
    role: roleTimerOf([MEASURED_WINDOW]),
    barrierMade: null,
    inventory: CLEAN_INVENTORY,
  });
  expect(noSpans.problems).toEqual([
    "logs/measured.log booted with spans_after_ms unset, not 1000: its spans are not the run's",
  ]);
  expect(
    timerJudgement({
      arm: "base",
      windows: [MEASURED_WINDOW],
      serverLogs: [{ name: "logs/measured.log", text: SPAN_BOOT[1] ?? "" }],
      pgLog: "",
      role: roleTimerOf([MEASURED_WINDOW]),
      barrierMade: null,
      inventory: CLEAN_INVENTORY,
    }).problems
  ).toEqual([]);
  const failover = judgeTimer({ windows: [FAILOVER_WINDOW], barrier: barrierMade(5000) })
    .windows[0];
  expect(failover?.evidence).toBe(false);
  expect(failover?.no_evidence[0]).toContain(
    "no failover evidence: failover ran under the role's transaction_timeout=5000ms"
  );
  expect(
    judgeTimer({ windows: [FAILOVER_WINDOW], barrier: barrierMade() }).windows[0]?.evidence
  ).toBe(true);
  expect(
    timerWindowsOf({
      window_start_us: TT,
      load_start_us: TT + 300 * S,
      load_end_us: TT + 900 * S,
      tail_s: 10,
      cold_case: { case: "failover", postmaster_start_us: TT + 400 * S } as never,
    }).map(({ name, limit_ms, at_limit, set }) => [name, limit_ms, at_limit, set])
  ).toEqual([
    ["cold", 5000, false, "every"],
    ["failover", 2500, true, "every"],
  ]);
});

test("Timer 9: the analysis of a head decides on the timer: an untied cut in its measured window makes it no evidence, and a clean run's timer fails nothing", () => {
  const start = LOAD_START + 5 * S;
  const cut = analyze(
    writeRun({
      timer: {
        serverLog: spanLines({
          pid: 701,
          start,
          end: start + 5.01 * S,
          kind: "transport_error",
          path: PATH_OF.commit,
        }),
        pgLog: [
          pgLine(
            start + 5 * S,
            701,
            "dispatch",
            "dispatch",
            "FATAL",
            "terminating connection due to transaction timeout"
          ),
          pgLine(
            start + 5.002 * S,
            701,
            "dispatch",
            "dispatch",
            "LOG",
            "disconnection: session time: 0:01:35.002 user=dispatch database=st_run host=127.0.0.1 port=5"
          ),
        ],
      },
    }),
    "head"
  );
  expect(cut.failures.join("\n")).toContain(
    "measured: no evidence: a 25P04 on backend 701 of dispatch"
  );
  const clean = analyze(writeRun({}), "head");
  expect(clean.failures.join("\n")).not.toContain("the database's timer");
  expect(clean.failures.join("\n")).not.toContain("no evidence");
});

test("Timer 10: the launcher sets the role's timeouts after the first boot and reads them at each window's edges, reads the code's timers, boots every server with the span setting, waits for open spans before the stop, logs each login, disconnection and lock wait, and keeps samplers and holders off the Dispatch role", () => {
  const script = readFileSync(join(import.meta.dir, "short-transactions.sh"), "utf8");
  for (const part of [
    "DISPATCH_TRANSACTION_SPANS_AFTER=1s",
    // biome-ignore lint/suspicious/noTemplateCurlyInString: the launcher's own shell expansion
    'timer-inventory --repo "${server_repo:-$baseline_workspace}" --commit "$commit"',
    "role-timer --action set",
    "--timeout-ms 5000",
    "st_timer_mark cold start",
    "st_timer_mark cold end",
    "st_timer_mark measured start",
    "st_timer_mark measured end",
    "st_timer_mark restart start",
    'st_timer_mark "$st_case" end',
    'spans-wait --log "$baseline_log"',
    `log_line_prefix = '${WITNESS_LOG_PREFIX}'`,
    "log_connections = on",
    "log_disconnections = on",
    "log_lock_waits = on",
    "deadlock_timeout = '100ms'",
  ])
    expect(script).toContain(part);
  expect(script.match(/ {2}st_spans_wait\n/g)?.length).toBe(2);
  expect(script).not.toContain('ST_SAMPLE_DATABASE="$st_conninfo"');
  expect(script).not.toContain('ST_LOCK_DATABASE="$st_conninfo"');
});

test("Timer 11: a span whose records carry an empty backend_start, as the connect-time read's own do, is bounded through its pid's latest login at or before its start; with no such login it is unproven, and a backend_start that is no time is a problem", () => {
  const newSession = Math.floor((TT + 9 * S) / S);
  const disconnection = (us: number, pid: number, sessionS?: number) =>
    pgLine(
      us,
      pid,
      "dispatch",
      "dispatch",
      "LOG",
      "disconnection: session time: 0:00:06.100 user=dispatch database=st_run host=127.0.0.1 port=5",
      sessionS
    );
  const verdict = judgeTimer({
    spans: [
      ...spanLines({
        pid: 301,
        start: TT + 10 * S,
        end: TT + 10.4 * S,
        kind: "transport_error",
        path: PATH_OF.commit,
        backendStart: '""',
      }),
      ...spanLines({
        pid: 302,
        start: TT + 20 * S,
        end: TT + 20.4 * S,
        kind: "transport_error",
        path: PATH_OF.commit,
        backendStart: '""',
      }),
      ...spanLines({ pid: 303, start: TT + 30 * S, path: PATH_OF.commit, backendStart: "soon" }),
    ],
    pg: [
      // An earlier backend of the same pid ended before the span began, so it bounds nothing.
      pgLine(
        TT - 59 * S,
        301,
        "dispatch",
        "dispatch",
        "LOG",
        "connection authorized: user=dispatch database=st_run application_name=dispatch"
      ),
      disconnection(TT + 5 * S, 301),
      pgLine(
        TT + 9.5 * S,
        301,
        "dispatch",
        "dispatch",
        "LOG",
        "connection authorized: user=dispatch database=st_run application_name=dispatch",
        newSession
      ),
      disconnection(TT + 15.6 * S, 301, newSession),
      disconnection(TT + 21 * S, 302, newSession),
    ],
  });
  const window = verdict.windows[0];
  expect(window?.failures).toEqual([
    "p1/301/1 (embedding-commit) was open 5601 ms by its span's start to backend 301's disconnection in PostgreSQL's log (span ended transport_error), past the window's 5000 ms",
  ]);
  expect(window?.unproven).toEqual([
    "p1/302/1 (embedding-commit): its span ended transport_error and PostgreSQL's log shows no end of backend 302",
  ]);
  expect(
    verdict.problems.filter((one) => one.includes("names no span, backend or start"))
  ).toHaveLength(1);
  expect(verdict.problems.join("\n")).toContain("pid=303 backend_start=soon");
});

test("the lock-wait phase makes the listener's copied buckets on its own NATS server before the listener starts, since no listener creates them", () => {
  const script = readFileSync(join(import.meta.dir, "short-transactions.sh"), "utf8");
  const start = script.indexOf("st_start_listener() {");
  const body = script.slice(start, script.indexOf("\n}\n", start));
  const made = body.indexOf('"$buckets" -url "nats://$nats_address"');
  expect(body.indexOf("Listening for client connections on")).toBeLessThan(made);
  expect(made).toBeGreaterThan(0);
  expect(made).toBeLessThan(body.indexOf("ENVOY_LISTEN_HOST=127.0.0.1"));
  expect(body).toContain("st_die \"the listener's buckets could not be made");
  expect(script).toContain('st_start_listener "$natsd" "$listener" "$oidc_issuer" "$buckets"');
  expect(script).toContain('st_executable --fixture-buckets-binary "$buckets"');
});

/** A git repo with two commits of cmd/dispatch: without the evidence setting, then with it. */
function evidenceSourceRepo(): { repo: string; without: string; withSetting: string } {
  const repo = join(work, `evidence-source-${runs++}`);
  const cmd = join(repo, "packages", "envoy", "cmd", "dispatch");
  mkdirSync(cmd, { recursive: true });
  const git = (...args: string[]) => {
    const run = Bun.spawnSync(
      ["git", "-C", repo, "-c", "user.name=t", "-c", "user.email=t@example.invalid", ...args],
      { stdout: "pipe", stderr: "pipe" }
    );
    if (run.exitCode !== 0) throw new Error(run.stderr.toString());
    return run.stdout.toString().trim();
  };
  git("init", "-q");
  writeFileSync(join(cmd, "main.go"), "package main\n\nfunc main() {}\n");
  // A test file naming the setting is no reading of it by the server.
  writeFileSync(
    join(cmd, "main_test.go"),
    'package main\n\nconst named = "DISPATCH_TRANSACTION_EVIDENCE_AFTER"\n'
  );
  git("add", ".");
  git("commit", "-qm", "without");
  const without = git("rev-parse", "HEAD");
  writeFileSync(
    join(cmd, "evidence.go"),
    'package main\n\nconst evidenceAfter = "DISPATCH_TRANSACTION_EVIDENCE_AFTER"\n'
  );
  git("add", ".");
  git("commit", "-qm", "with");
  return { repo, without, withSetting: git("rev-parse", "HEAD") };
}

test("a base whose own source never reads the evidence setting waives its check, naming why, and its second boots go on to be judged by 25P04s; a head arm, or a base whose source has the setting, keeps the check", async () => {
  const { repo, without, withSetting } = evidenceSourceRepo();
  const source = (commit: string) => readGitSource(repo, commit, EVIDENCE_SETTING_PATHS);
  const waived = evidenceWaiver("base", without, source(without));
  expect(waived?.commit).toBe(without);
  expect(waived?.why).toContain("never reads DISPATCH_TRANSACTION_EVIDENCE_AFTER");
  expect(waived?.why).toContain(
    "judged by PostgreSQL's 25P04s, each tied by backend and logged statement"
  );
  expect(evidenceWaiver("head", without, source(without))).toBeNull();
  expect(evidenceWaiver("base", withSetting, source(withSetting))).toBeNull();
  expect(evidenceWaiver("base", without, new Map())).toBeNull();
  // Under the waiver a second boot that logs no threshold is answered; with none, it is refused.
  const dir = join(work, `evidence-waived-${runs++}`);
  const script = fakeBootScript(dir);
  await withBootWork(dir, async () => {
    setEvidenceWaiver(waived);
    const answered = bootServer(script, "waived-untaken", {}, 10);
    try {
      expect((await answered.answer).status).toBe(200);
    } finally {
      await answered.stop();
      setEvidenceWaiver(null);
    }
    const refused = bootServer(script, "kept-untaken", {}, 10);
    try {
      expect((await refused.answer).error).toContain(
        "without taking DISPATCH_TRANSACTION_EVIDENCE_AFTER=2500ms"
      );
    } finally {
      await refused.stop();
    }
  });
});

test("Timer 12: a 25P04 cut while it waits for a row keeps the statement PostgreSQL logs after the cut's DETAIL and CONTEXT lines, its continuation lines joined", () => {
  const at = TT + 10 * S;
  const cut = timerLog(
    [
      pgLine(
        at,
        701,
        "dispatch",
        "dispatch",
        "FATAL",
        "terminating connection due to transaction timeout"
      ),
      pgLine(
        at,
        701,
        "dispatch",
        "dispatch",
        "CONTEXT",
        'while updating tuple (0,6) in relation "comment_deliveries"'
      ),
      pgLine(at, 701, "dispatch", "dispatch", "STATEMENT", ""),
      "\t\t\tupdate comment_deliveries",
      "\t\t\tset claimed_at = now() where comment_id = $1",
      pgLine(
        at + 1000,
        701,
        "dispatch",
        "dispatch",
        "LOG",
        "disconnection: session time: 0:00:06.146 user=dispatch database=st_run host=127.0.0.1 port=5"
      ),
    ].join("\n")
  ).cuts;
  expect(cut.map((one) => [one.pid, one.code, one.statement])).toEqual([
    [701, "25P04", "update comment_deliveries set claimed_at = now() where comment_id = $1"],
  ]);
});

test("a drive's own boot of a baseline or control server whose source never reads the evidence setting is waived, naming why in evidence-waiver.json, once /healthz reports that commit; a head, a base whose source has the setting, or another served commit keeps the refusal", async () => {
  const { repo, without, withSetting } = evidenceSourceRepo();
  const dir = join(work, `evidence-boot-${runs++}`);
  mkdirSync(dir, { recursive: true });
  const log = join(dir, "measured.log");
  writeFileSync(
    log,
    'time=2026-12-14T05:00:01Z level=INFO msg="dispatch: listening" addr=127.0.0.1:1\n'
  );
  let served = without;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: () => Response.json({ commit: served }),
  });
  const evidence = async (arm: string, commit: string, out: string) => {
    const child = Bun.spawn(
      [
        process.execPath,
        SCRIPT,
        "transaction-evidence",
        "--log",
        log,
        "--arm",
        arm,
        "--server-repo",
        repo,
        "--server-commit",
        commit,
        "--url",
        `http://127.0.0.1:${server.port}`,
        "--token-env",
        "ST_EVIDENCE_TOKEN",
        "--waiver-out",
        out,
      ],
      { env: { ...process.env, ST_EVIDENCE_TOKEN: "t" }, stdout: "pipe", stderr: "pipe" }
    );
    const text =
      (await new Response(child.stdout).text()) + (await new Response(child.stderr).text());
    return { code: await child.exited, text };
  };
  try {
    const waived = await evidence("base", without, join(dir, "waived.json"));
    expect(waived.code).toBe(0);
    expect(waived.text).toContain("evidence setting: waived:");
    const record = JSON.parse(readFileSync(join(dir, "waived.json"), "utf8"));
    expect(record.commit).toBe(without);
    expect(record.why).toContain("never reads DISPATCH_TRANSACTION_EVIDENCE_AFTER");
    expect((await evidence("head", without, join(dir, "head.json"))).code).toBe(2);
    served = withSetting;
    expect((await evidence("base", withSetting, join(dir, "with.json"))).code).toBe(2);
    served = withSetting;
    const other = await evidence("base", without, join(dir, "other.json"));
    expect(other.code).toBe(2);
    expect(other.text).toContain(
      `the measured server reports commit ${withSetting}, not --server-commit ${without}`
    );
    expect(existsSync(join(dir, "head.json")) || existsSync(join(dir, "with.json"))).toBe(false);
  } finally {
    server.stop(true);
  }
  // The drive takes base for a baseline or control expectation and head otherwise.
  const script = readFileSync(join(import.meta.dir, "short-transactions.sh"), "utf8");
  const start = script.indexOf("st_evidence_boot() {");
  const body = script.slice(start, script.indexOf("\n}\n", start) + 2);
  const bin = join(dir, "bin");
  mkdirSync(bin);
  writeFileSync(join(bin, "bun"), `#!/bin/sh\nprintf '%s\\n' "$@" >"${dir}/args"\n`);
  chmodSync(join(bin, "bun"), 0o755);
  const armOf = (expectation: string) => {
    const run = Bun.spawnSync(
      [
        "bash",
        "-c",
        `${body}\nst_refuse() { exit 3; }\nexpect=${expectation} server_repo=/r commit=c baseline_boot_url=u baseline_token=t baseline_log=l st_ts=s st_out=${dir}; mkdir -p ${dir}/logs; st_evidence_boot`,
      ],
      { env: { ...process.env, PATH: `${bin}:${process.env.PATH}` } }
    );
    if (run.exitCode !== 0) throw new Error(run.stderr.toString());
    const args = readFileSync(join(dir, "args"), "utf8").split("\n");
    return args[args.indexOf("--arm") + 1];
  };
  expect(["baseline", "control", "head", "none"].map(armOf)).toEqual([
    "base",
    "base",
    "head",
    "head",
  ]);
});

test("the expiry record's proof types every use of its event id: the payload's text meets $1 cast back from bigint, never bare, which PostgreSQL refuses as text = bigint on any schema", () => {
  const site = SITES.find((candidate) => candidate.id === "expiry-publisher-hold-row");
  if (site === undefined) throw new Error("no expiry-publisher-hold-row site");
  const proof = site.proof(
    {
      session: "s",
      login: "l",
      project: "P",
      otherProject: "Q",
      o: { expiryEvent: "5", expiryRole: "r" },
    },
    null
  );
  if (!("sql" in proof)) throw new Error("the proof reads no row");
  expect(proof.sql).toContain("event_id = $1::bigint");
  expect(proof.sql).toContain("payload ->> 'event_id' = $1::bigint::text");
  expect(proof.sql).not.toMatch(/->> 'event_id' = \$1(?!::)/);
  expect(proof.params).toEqual(["5", "r"]);
});

test("A-moves: a head row, a repository's snippet generation and a GitHub connection are held as their writers hold them and the snippet cache by its key; the first sites name their frames, their holders' keys and their proofs", () => {
  expect(rowHoldStatements("head-row", ["o/r", "7"])).toEqual([
    {
      sql: "select 1 from pull_request_heads where repo = $1 and number = $2 for update",
      args: ["o/r", "7"],
    },
  ]);
  expect(rowHoldStatements("github-snippet-row", ["o/r"])).toEqual([
    {
      sql: "select 1 from github_repository_generations where repository = $1 for update",
      args: ["o/r"],
    },
  ]);
  expect(rowHoldStatements("github-account-row", ["https://github.com", "42"])).toEqual([
    {
      sql: "select 1 from github_connections where issuer = $1 and subject = $2 for update",
      args: ["https://github.com", "42"],
    },
  ]);
  expect(HOLDS["github-snippet-cache"]).toEqual({
    take: "select pg_advisory_lock(hashtext('dispatch-github-snippet-cache'), 0)",
    free: "select pg_advisory_unlock(hashtext('dispatch-github-snippet-cache'), 0) as freed",
    keyed: false,
  });
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: { key: "P-1", intakeNumber: "100007", intakeHeadSha: "abc", delivery: "d-1" },
  };
  const site = (id: string) => {
    const found = SITES.find((candidate) => candidate.id === id);
    if (found === undefined) throw new Error(`no site ${id}`);
    return found;
  };
  const settle = site("check-states-publish");
  expect([settle.lock, settle.reach, settle.afterHold, settle.key(c)]).toEqual([
    "owner",
    "pass",
    ["check-states-owed"],
    "issue:P-1",
  ]);
  const drop = site("head-row-drop");
  expect([drop.lock, drop.on, drop.key(c)]).toEqual([
    "head-link-read",
    "intake",
    "pull-request-link-read:short-transactions/intake#100007",
  ]);
  const dropped = drop.proof(c, null);
  if (!("sql" in dropped)) throw new Error("the drop's proof reads no row");
  expect(dropped.params).toEqual([
    "Short-Transactions/Intake",
    "100007",
    "abc",
    "short-transactions/intake",
  ]);
  const authority = site("github-authority-repository");
  expect([authority.lock, authority.key(c), authority.writer]).toEqual([
    "github-snippet-row",
    "short-transactions/intake",
    ["\\bupdate\\s+github_repository_generations\\b"],
  ]);
  const ended = authority.proof(c, null);
  if (!("sql" in ended)) throw new Error("the authority's proof reads no row");
  expect(ended.sql).toContain("delivery_id = $2 and effect = 'github_authority'");
  expect(ended.params).toEqual(["short-transactions/intake", "d-1"]);
});

test("A-moves A6: the CI record watch's refusal line is read as the record-watch try of its pull request, the line shapes every site's refusal is read by, and the site holds the head row and proves the expiry written", () => {
  const line = `time=2026-12-16T10:00:00.5Z level=INFO msg="${RECORD_WATCH_REFUSAL}" repository=short-transactions/intake pr=200007 sha=abc`;
  expect(tryRefusals(line)).toEqual([
    {
      at_us: Date.parse("2026-12-16T10:00:00.5Z") * 1000,
      site: "record-watch",
      owner: "short-transactions/intake#200007",
      line,
    },
  ]);
  expect(REFUSAL_LINES.map((shape) => shape.msg)).toContain(MAIN_WAITS_REFUSAL);
  const watch = SITES.find((candidate) => candidate.id === "record-watch-write");
  if (watch === undefined) throw new Error("no record-watch-write site");
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: { key: "P-1", intakeNumber: "200007", intakeHeadSha: "abc" },
  };
  expect([watch.lock, watch.rowKey?.(c), watch.tries?.site, watch.tries?.owner(c)]).toEqual([
    "head-row",
    ["short-transactions/intake", "200007"],
    "record-watch",
    "short-transactions/intake#200007",
  ]);
  const proof = watch.proof(c, null);
  if (!("sql" in proof)) throw new Error("the record watch's proof reads no row");
  expect(proof.sql).toContain("ci_record_expires_at is not null");
  expect(proof.params).toEqual(["short-transactions/intake", "200007", "abc"]);
  // The next put after the release is the request's own put again.
  const put = { ...c, o: { ...c.o, publishSubject: "$KV.envoy_ci_state.k", publishBody: "{}" } };
  expect(watch.afterRelease?.(put)).toEqual({ subject: "$KV.envoy_ci_state.k", body: "{}" });
});

test("A-moves A1b: the check-states expiry site holds the head row, stages its due mark again until the proof, proves the cleared expiry stored again, and restageUntilStopped stages in turn until stopped and throws a failed run's error", async () => {
  const expiry = SITES.find((candidate) => candidate.id === "check-states-expiry");
  if (expiry === undefined) throw new Error("no check-states-expiry site");
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: { key: "P-1", intakeNumber: "200009", intakeHeadSha: "def" },
  };
  expect([
    expiry.lock,
    expiry.rowKey?.(c),
    expiry.setup,
    expiry.afterHold,
    expiry.restageMs,
    expiry.reach,
  ]).toEqual([
    "head-row",
    ["short-transactions/intake", "200009"],
    [
      "issue",
      "ci-verification",
      "intake-head-record",
      "ci-linked-issues",
      "intake-head-record-put",
    ],
    ["check-states-owed"],
    1500,
    "pass",
  ]);
  expect(expiry.site.startsWith("api.checkStatesSettler.recordCIExpiry")).toBe(true);
  const proof = expiry.proof(c, null);
  if (!("sql" in proof)) throw new Error("the expiry proof reads no row");
  expect(proof.sql).toContain("ci_record_expires_at is not null");
  expect(proof.params).toEqual(["short-transactions/intake", "200009", "def"]);

  let running = 0;
  let most = 0;
  let runs = 0;
  const restage = restageUntilStopped(async () => {
    running++;
    most = Math.max(most, running);
    await Bun.sleep(5);
    running--;
    runs++;
  }, 10);
  await Bun.sleep(80);
  const times = await restage.stop();
  expect(times).toBe(runs);
  expect(times).toBeGreaterThan(1);
  expect(most).toBe(1);
  await Bun.sleep(40);
  expect(runs).toBe(times);

  // The linked issues' links: eight spellings of one pull request's URL, each its own text.
  const spellings = Array.from(
    { length: 8 },
    (_, index) =>
      `${index % 2 === 0 ? "https" : "HTTPS"}://${caseSpelling("github.com", index >> 1)}`
  );
  expect(new Set(spellings).size).toBe(8);
  expect(new Set(spellings.map((one) => one.toLowerCase()))).toEqual(
    new Set(["https://github.com"])
  );
  expect(caseSpelling("github.com", 0b101)).toBe("GiThub.com");

  const failing = restageUntilStopped(async () => {
    throw new Error("the mark was refused");
  }, 5);
  await Bun.sleep(30);
  await expect(failing.stop()).rejects.toThrow("the mark was refused");
});

// Main's (31c43bc4) statements of the CI reconcile's head writes, as pg_stat_activity shows them;
// the head's are the same texts sent as tries.
const RECONCILE_STATEMENTS: Record<string, string> = {
  "reconcile-advance-expiry":
    "\n\t\tupdate pull_request_heads\n\t\tset ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz, now() + make_interval(secs => $5::float8))\n\t\twhere repo = $1 and number = $2 and head_sha = $3\n\t",
  "reconcile-leave-expired":
    "\n\t\tupdate pull_request_heads set ci_read_sha = null, ci_record_expires_at = coalesce(ci_record_expires_at, now())\n\t\twhere repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is not distinct from $4::timestamptz\n\t\treturning ci_record_expires_at\n\t",
  "reconcile-give-up":
    "\n\t\tupdate pull_request_heads set ci_read_sha = $3, ci_gave_up_sha = $3\n\t\twhere repo = $1 and number = $2 and head_sha = $3\n\t",
  "reconcile-clear-expiry":
    "\n\t\tupdate pull_request_heads set ci_record_expires_at = null,\n\t\t  ci_read_sha = case when $5::boolean then null else ci_read_sha end\n\t\twhere repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is not distinct from $4::timestamptz\n\t",
  "reconcile-keep-expiry":
    "\n\t\tupdate pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz)\n\t\twhere repo = $1 and number = $2 and head_sha = $3 and ci_record_expires_at is distinct from greatest(ci_record_expires_at, $4::timestamptz)\n\t",
  "reconcile-leave-unread":
    "\n\t\tupdate pull_request_heads set ci_read_sha = null\n\t\twhere repo = $1 and number = $2 and head_sha = $3 and ci_read_sha = $3\n\t",
  "reconcile-stamp-read":
    "\n\t\tupdate pull_request_heads set ci_read_sha = $3, ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz)\n\t\twhere repo = $1 and number = $2 and head_sha = $3\n\t\t  and (ci_read_sha is distinct from $3 or ci_record_expires_at is distinct from greatest(ci_record_expires_at, $4::timestamptz))\n\t",
};

// The write= each reconcile write's held-row line names (cireconcile noteHeadWrite's failed text
// at the A-moves head).
const RECONCILE_WRITES: Record<string, string> = {
  "reconcile-advance-expiry": "ci reconcile did not move on when a head's CI record expires",
  "reconcile-leave-expired": "ci reconcile did not leave unread a head whose CI record is gone",
  "reconcile-give-up": "ci reconcile did not stamp a head it gave up",
  "reconcile-clear-expiry": "ci reconcile did not clear when a head's CI record expires",
  "reconcile-keep-expiry": "ci reconcile did not keep when a head's CI record expires",
  "reconcile-leave-unread": "ci reconcile did not leave unread a head whose record carries nothing",
  "reconcile-stamp-read": "ci reconcile did not stamp a head it took up",
};

// The other writers of the same row a reconcile drive can meet: the CI record watch's and the
// settle's expiry.
const RECONCILE_NEIGHBOURS = [
  "with expiry as (\n\tupdate pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz)\n\twhere lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $3 and state = 'open'",
  "\n\t\t\t\t\tupdate pull_request_heads\n\t\t\t\t\tset ci_record_expires_at = greatest(coalesce(ci_record_expires_at, '-infinity'::timestamptz), $3)",
];

test("A-moves reconcile: each CI reconcile site holds its staged head's row, boots its reconcile intake under the hold, is told by its own write's refusal line and statement alone, and proves the write after the release", () => {
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: { key: "P-1", intakeNumber: "200011", intakeHeadSha: "abc" },
  };
  const ids = Object.keys(RECONCILE_STATEMENTS);
  for (const id of ids) {
    const site = SITES.find((candidate) => candidate.id === id);
    if (site === undefined) throw new Error(`no ${id} site`);
    expect([id, site.lock, site.rowKey?.(c), site.setup, site.afterHold, site.on]).toEqual([
      id,
      "head-row",
      ["short-transactions/intake", "200011"],
      ["issue", "reconcile-head"],
      ["reconcile-intake"],
      undefined,
    ]);
    expect(RECONCILE_HEADS[id]).toBeDefined();
    const writer = (site.writer ?? []).map((pattern) => new RegExp(pattern, "i"));
    const statement = RECONCILE_STATEMENTS[id] ?? "";
    expect([id, writer.some((pattern) => pattern.test(statement))]).toEqual([id, true]);
    for (const [other, text] of Object.entries(RECONCILE_STATEMENTS))
      if (other !== id)
        expect([id, other, writer.some((pattern) => pattern.test(text))]).toEqual([
          id,
          other,
          false,
        ]);
    for (const text of RECONCILE_NEIGHBOURS)
      expect([id, text.slice(0, 40), writer.some((pattern) => pattern.test(text))]).toEqual([
        id,
        text.slice(0, 40),
        false,
      ]);
    const write = site.tries?.site ?? "";
    expect([id, write]).toEqual([id, RECONCILE_WRITES[id] ?? ""]);
    const line = `time=2026-12-16T10:00:01Z level=INFO msg="${RECONCILE_HEAD_REFUSAL}" write="${write}" repository=short-transactions/intake pr=200011 sha=abc`;
    expect(tryRefusals(line).map((one) => [one.site, one.owner])).toEqual([
      [write, site.tries?.owner(c) ?? ""],
    ]);
    expect(site.tries?.owner(c)).toBe("short-transactions/intake#200011");
    const proof = site.proof(c, null);
    if (!("sql" in proof)) throw new Error(`${id}'s proof reads no row`);
    expect(proof.params).toEqual(["short-transactions/intake", "200011", "abc"]);
  }
  const proofs = ids.map((id) => {
    const proof = SITES.find((candidate) => candidate.id === id)?.proof(c, null);
    // rowProof reads its statement as `select exists (...) as ok`.
    return proof !== undefined && "sql" in proof
      ? proof.sql
          .split("and ")
          .at(-1)
          ?.replace(/\) as ok$/, "")
          .trim()
      : "";
  });
  expect(proofs).toEqual([
    "ci_record_expires_at > now()",
    "ci_read_sha is null",
    "ci_gave_up_sha = head_sha",
    "ci_record_expires_at is null",
    "ci_record_expires_at is not null",
    "ci_read_sha is null",
    "ci_read_sha = head_sha",
  ]);

  const link = SITES.find((candidate) => candidate.id === "reconcile-head-link-read");
  if (link === undefined) throw new Error("no reconcile-head-link-read site");
  expect([
    link.lock,
    link.key(c),
    link.setup,
    link.afterHold,
    link.tries,
    link.readWitness,
  ]).toEqual([
    "head-link-read",
    "pull-request-link-read:short-transactions/intake#200011",
    ["issue", "reconcile-head"],
    ["reconcile-intake"],
    undefined,
    "pull_request_heads",
  ]);
  expect(RECONCILE_HEADS["reconcile-head-link-read"]?.github).toBe("empty");

  // Each head is staged so that a pass's first write of its row is its site's own.
  expect(RECONCILE_HEADS).toEqual({
    "reconcile-advance-expiry": {
      stamped: false,
      takenUp: false,
      expiry: "passed",
      record: "plain",
      github: null,
    },
    "reconcile-leave-expired": {
      stamped: true,
      takenUp: false,
      expiry: "passed",
      record: null,
      github: null,
    },
    "reconcile-give-up": {
      stamped: false,
      takenUp: true,
      expiry: null,
      record: null,
      github: null,
    },
    "reconcile-clear-expiry": {
      stamped: false,
      takenUp: true,
      expiry: "ahead",
      record: null,
      github: "failing",
    },
    "reconcile-keep-expiry": {
      stamped: false,
      takenUp: true,
      expiry: null,
      record: "plain",
      github: "failing",
    },
    "reconcile-leave-unread": {
      stamped: true,
      takenUp: true,
      expiry: "ahead",
      record: "plain",
      github: "empty",
    },
    "reconcile-stamp-read": {
      stamped: false,
      takenUp: true,
      expiry: null,
      record: "carried",
      github: null,
    },
    "reconcile-head-link-read": {
      stamped: false,
      takenUp: true,
      expiry: "ahead",
      record: null,
      github: "empty",
    },
  });
  // A carried record overflowed, the one record that carries its head beside the drives' listener.
  const carried = JSON.parse(ciRecordPut(200011, "abc", "carried").body);
  expect([carried.overflowed, carried.webhook]).toEqual([true, undefined]);

  const put = ciRecordPut(200011, "abc");
  expect(put.subject).toBe("$KV.envoy_ci_state.short-transactions.intake.pr200011.abc");
  expect(JSON.parse(put.body)).toMatchObject({
    number: "200011",
    sha: "abc",
    checks: {},
    suites: {},
  });
  expect(JSON.parse(put.body).webhook).toBeUndefined();
});

test("A-moves no-wait: every try site's drive runs a further pass with no new input, which fails where the work's recorded state changed, none was recorded, or the held row was written again", () => {
  const tried = SITES.filter((site) => site.tries !== undefined).map((site) => site.id);
  expect(tried.length).toBeGreaterThan(10);
  // These leave their refused work to the pull request's next event or read, not to a later pass
  // of the same writer, so they have no pass to repeat (README, "Drives of the A-moves waits").
  expect(
    SITES.filter((site) => site.tries !== undefined && site.further === undefined).map(
      (site) => site.id
    )
  ).toEqual([
    "leave-linked-heads-unread",
    "leave-overtaken-head-unread",
    "owe-overtaken-window-read",
  ]);
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: { key: "P-1", intakeNumber: "200013", intakeHeadSha: "abc", comment: "c-1" },
  };
  for (const id of tried) {
    const further = SITES.find((site) => site.id === id)?.further;
    if (further === undefined) continue;
    const state = further.state(c);
    expect([id, /\bas state\b/.test(state.sql)]).toEqual([id, true]);
    expect([id, further.passMs >= 10_000]).toEqual([id, true]);
  }
  // A reconcile site's further pass outlasts a whole pass of its intake.
  expect(SITES.find((site) => site.id === "reconcile-give-up")?.further?.passMs).toBe(20_000);
  expect(furtherProblems('{"a":1}', '{"a":1}', 0)).toEqual([]);
  expect(furtherProblems('{"a":1}', '{"a":1}', null)).toEqual([]);
  expect(furtherProblems('{"a":1}', '{"a":2}', 0)).toEqual([
    'the further pass, with no new input, changed the work\'s recorded state ({"a":1} then {"a":2})',
  ]);
  expect(furtherProblems(null, null, null)).toEqual([
    "the further pass found no recorded state of the work the later pass committed",
  ]);
  expect(furtherProblems('{"a":1}', '{"a":1}', 2)).toEqual([
    "the further pass wrote the held row again: 2 committed writes",
  ]);
});

test("A-moves A3: a pass site's protected read after its probe's answer is still its witness, the proof's completion ending the invocation; a request site's read after its answer is none", () => {
  const cases = [
    ["reconcile-head-link-read", "pull_request_heads", false],
    ["existing-external-issue", "issues", true],
  ] as const;
  for (const [id, table, missing] of cases) {
    const n = sites().findIndex((candidate) => candidate.id === id);
    const record = wait(site(id), [headTry(n) as Tx]) as unknown as WaitRecord;
    const seen = record.read_witness?.seen_us ?? 0;
    expect([id, seen > 0, readWitnessMissing(record, table)]).toEqual([id, true, false]);
    if (record.answer === null) throw new Error(`${id} has no answer`);
    record.answer = { ...record.answer, end_us: seen - 1 };
    record.completion = { ok: true, detail: "found", t_us: seen + 1_000_000 };
    expect([id, readWitnessMissing(record, table)]).toEqual([id, missing]);
  }
});

test("A-moves delivery: a delivery write of head rows is told by its own site and pull request or branch, and the refused head's stamp holds its row, boots the delivery reconcile under the hold and proves the stamp after the release", () => {
  const byPull = `time=2026-12-16T10:00:01Z level=INFO msg="${DELIVERY_HEAD_REFUSAL}" site=mark-head-checked sqlstate=55P03 repository=short-transactions/lock-waits pr=100002`;
  const byBranch = `time=2026-12-16T10:00:02Z level=INFO msg="${DELIVERY_HEAD_REFUSAL}" site=leave-closed-heads-unread sqlstate=55P03 repository=short-transactions/intake branch=feature`;
  expect(tryRefusals(`${byPull}\n${byBranch}`).map((one) => [one.site, one.owner])).toEqual([
    ["mark-head-checked", "short-transactions/lock-waits#100002"],
    ["leave-closed-heads-unread", "short-transactions/intake#feature"],
  ]);
  const site = SITES.find((candidate) => candidate.id === "mark-head-checked");
  if (site === undefined) throw new Error("no mark-head-checked site");
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: { key: "P-1", githubRepo: "short-transactions/lock-waits", refusedNumber: "100002" },
  };
  expect([
    site.lock,
    site.rowKey?.(c),
    site.setup,
    site.reach,
    site.tries?.site,
    site.tries?.owner(c),
  ]).toEqual([
    "head-row",
    ["short-transactions/lock-waits", "100002"],
    ["issue", "github-refused-head"],
    "boot",
    "mark-head-checked",
    "short-transactions/lock-waits#100002",
  ]);
  const request = site.request(c);
  expect(request.method).toBe("BOOT");
  expect(request.env?.DISPATCH_TEST_RECONCILE_AT_START).toBe("1");
  expect(request.env?.DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL).toBe("15s");
  const writer = (site.writer ?? []).map((pattern) => new RegExp(pattern, "i"));
  expect(
    writer.some((pattern) =>
      pattern.test(
        "update pull_request_heads set checked_at = $3, attribution_rule = $4 where repo = $1 and number = $2"
      )
    )
  ).toBe(true);
  const proof = site.proof(c, null);
  if (!("sql" in proof)) throw new Error("the stamp's proof reads no row");
  expect(proof.sql).toContain("checked_at is not null and attribution_rule > 0");
});

test("A-moves delivery head write: the intake's write of a merged pull request's head holds the open row the setup staged and proves the envelope's close written after the release", () => {
  const site = SITES.find((candidate) => candidate.id === "head-write");
  if (site === undefined) throw new Error("no head-write site");
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: { key: "P-1", intakeNumber: "200019" },
  };
  expect([site.lock, site.rowKey?.(c), site.setup, site.tries]).toEqual([
    "head-row",
    ["short-transactions/intake", "200019"],
    ["issue", "intake-pull-request", "intake-pull-request-row"],
    undefined,
  ]);
  const proof = site.proof(c, null);
  if (!("sql" in proof)) throw new Error("the head write's proof reads no row");
  expect(proof.sql).toContain("closed_at is not null");
});

test("A-moves delivery push: a push deleting an open head's branch is told by its branch, publishes its next delivery after the release, and proves the head left unread", () => {
  const site = SITES.find((candidate) => candidate.id === "leave-closed-heads-unread");
  if (site === undefined) throw new Error("no leave-closed-heads-unread site");
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: {
      key: "P-1",
      intakeNumber: "200017",
      intakeHeadSha: "abc",
      closedBranch: "closed-200017",
      publishSubject: "notifications.github.short-transactions.intake.push.branch.closed-200017",
      publishBody: "first",
      publishBodyAgain: "second",
    },
  };
  expect([site.lock, site.rowKey?.(c), site.setup, site.tries?.site, site.tries?.owner(c)]).toEqual(
    [
      "head-row",
      ["short-transactions/intake", "200017"],
      ["issue", "intake-closed-push"],
      "leave-closed-heads-unread",
      "short-transactions/intake#closed-200017",
    ]
  );
  expect([site.request(c).body, site.afterRelease?.(c).body]).toEqual(["first", "second"]);
  const proof = site.proof(c, null);
  if (!("sql" in proof)) throw new Error("the push's proof reads no row");
  expect(proof.sql).toContain("checked_at is null");
});

test("A-moves delivery links: a delivery write of head rows that names its pull requests is one refusal of each, and the merge window's stamp of a refused head boots the reconcile with the window and proves the owed read", () => {
  const quoted = `time=2026-12-16T10:00:03Z level=INFO msg="${DELIVERY_HEAD_REFUSAL}" site=leave-linked-heads-unread sqlstate=55P03 pulls="[short-transactions/intake#200007 short-transactions/intake#200008]"`;
  const bare = `time=2026-12-16T10:00:04Z level=INFO msg="${DELIVERY_HEAD_REFUSAL}" site=leave-linked-heads-unread sqlstate=55P03 pulls=[short-transactions/intake#200009]`;
  expect(tryRefusals(`${quoted}\n${bare}`).map((one) => [one.site, one.owner])).toEqual([
    ["leave-linked-heads-unread", "short-transactions/intake#200007"],
    ["leave-linked-heads-unread", "short-transactions/intake#200008"],
    ["leave-linked-heads-unread", "short-transactions/intake#200009"],
  ]);
  const site = SITES.find((candidate) => candidate.id === "stamp-refused-window-head");
  if (site === undefined) throw new Error("no stamp-refused-window-head site");
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: {
      key: "P-1",
      githubRepo: "short-transactions/lock-waits",
      refusedNumber: "100002",
      windowNats: "nats://127.0.0.1:4222",
    },
  };
  expect([site.lock, site.rowKey?.(c), site.setup, site.tries?.site, site.tries?.owner(c)]).toEqual(
    [
      "head-row",
      ["short-transactions/lock-waits", "100002"],
      ["issue", "github-refused-window-head"],
      "stamp-refused-window-head",
      "short-transactions/lock-waits#100002",
    ]
  );
  const env = site.request(c).env ?? {};
  expect([
    env.DISPATCH_MERGE_WINDOW_REPOS,
    env.BASELINE_NATS_URL,
    env.PGAPPNAME,
    env.DISPATCH_TEST_RECONCILE_AT_START,
  ]).toEqual([
    "short-transactions/lock-waits",
    "nats://127.0.0.1:4222",
    "short-transactions-window-head",
    "1",
  ]);
  const writer = (site.writer ?? []).map((pattern) => new RegExp(pattern, "i"));
  expect(
    writer.some((pattern) => pattern.test(BASE_SITE_STATEMENTS["stamp-refused-window-head"] ?? ""))
  ).toBe(true);
  const proof = site.proof(c, null);
  if (!("sql" in proof)) throw new Error("the window stamp's proof reads no row");
  expect(proof.sql).toContain("from pull_request_link_reads l where l.repo = lower($1)");
});

test("A-moves delivery links: an issue's link to a pull request marks its held head through the intake and proves the pull request's next event after the release; on a window intake the link's owed read holds its row and proves the read owed again", () => {
  const linked = SITES.find((candidate) => candidate.id === "leave-linked-heads-unread");
  const reads = SITES.find((candidate) => candidate.id === "issue-link-reads");
  if (linked === undefined || reads === undefined) throw new Error("no link sites");
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: {
      key: "P-1",
      intakeNumber: "200007",
      publishSubject: "notifications.github.short-transactions.intake.pr.200007",
      publishBody: "merged",
      linkRead: "300001",
      linkGeneration: "41",
    },
  };
  expect([
    linked.lock,
    linked.rowKey?.(c),
    linked.on,
    linked.tries?.site,
    linked.tries?.owner(c),
    linked.afterRelease?.(c).body,
  ]).toEqual([
    "head-row",
    ["short-transactions/intake", "200007"],
    "intake",
    "leave-linked-heads-unread",
    "short-transactions/intake#200007",
    "merged",
  ]);
  const patch = linked.request(c);
  expect([
    patch.method,
    patch.path,
    (patch.body as { external_links?: unknown }).external_links,
  ]).toEqual([
    "PATCH",
    "/api/v1/issues/P-1",
    [
      {
        url: "https://github.com/short-transactions/intake/pull/200007",
        kind: "github_pull_request",
      },
    ],
  ]);
  const writer = (linked.writer ?? []).map((pattern) => new RegExp(pattern, "i"));
  expect(
    writer.some((pattern) => pattern.test(BASE_SITE_STATEMENTS["leave-linked-heads-unread"] ?? ""))
  ).toBe(true);
  const linkedProof = linked.proof(c, null);
  if (!("sql" in linkedProof)) throw new Error("the link mark's proof reads no row");
  expect([linkedProof.sql.includes("closed_at is not null"), linkedProof.params]).toEqual([
    true,
    [
      "short-transactions/intake",
      "200007",
      "P-1",
      "https://github.com/short-transactions/intake/pull/200007",
    ],
  ]);
  expect([
    reads.lock,
    reads.rowKey?.(c),
    reads.setup,
    reads.on,
    reads.tries,
    reads.waitingApplication,
  ]).toEqual([
    "link-read-row",
    ["short-transactions/intake", "300001"],
    ["issue", "window-owed-read"],
    "window-intake",
    undefined,
    undefined,
  ]);
  expect(rowHoldStatements("link-read-row", ["short-transactions/intake", "300001"])).toEqual([
    {
      sql: "select 1 from pull_request_link_reads where repo = $1 and number = $2 for update",
      args: ["short-transactions/intake", "300001"],
    },
  ]);
  const readsProof = reads.proof(c, null);
  if (!("sql" in readsProof)) throw new Error("the owed read's proof reads no row");
  expect([readsProof.sql.includes("r.generation > $5::bigint"), readsProof.params.at(-1)]).toEqual([
    true,
    "41",
  ]);
  const rewrite = `time=2026-12-16T10:00:05Z level=INFO msg="${NOWAIT_REWRITE_LINE}" writer=issue-link-reads owner=P-1 error="busy"`;
  const [again] = tryRefusals(rewrite);
  if (again === undefined) throw new Error("the link write's rewrite is no refusal");
  expect([again.site, again.owner, admittedToB5(again, 0, Number.MAX_SAFE_INTEGER)]).toEqual([
    "issue-link-reads",
    "P-1",
    false,
  ]);
});

test("A-moves overtaken: each overtaken site holds its own row through the tries, stages its refresh in two stages under the window boot, and is told by its site and the refreshed pull request", () => {
  const leave = SITES.find((candidate) => candidate.id === "leave-overtaken-head-unread");
  const owe = SITES.find((candidate) => candidate.id === "owe-overtaken-window-read");
  if (leave === undefined || owe === undefined) throw new Error("no overtaken sites");
  const c = {
    session: "s",
    login: "l",
    project: "P",
    otherProject: "Q",
    o: {
      key: "P-1",
      githubRepo: "short-transactions/lock-waits",
      overtakenRepo: "Short-transactions/lock-waits",
      overtakenOther: "short-transactions/lock-waits",
      overtakenNumber: "100004",
      windowNats: "nats://127.0.0.1:4222",
    },
  };
  expect([leave.lock, leave.rowKey?.(c), leave.setup, leave.reach]).toEqual([
    "head-row",
    ["short-transactions/lock-waits", "100004"],
    ["issue", "github-overtaken-head", "overtaken-second-spelling"],
    "boot",
  ]);
  expect([owe.lock, owe.rowKey?.(c), owe.setup]).toEqual([
    "link-read-row",
    ["short-transactions/lock-waits", "100004"],
    ["issue", "github-overtaken-head", "overtaken-owed-read"],
  ]);
  for (const site of [leave, owe]) {
    expect([site.overtake?.(c), site.request(c).env?.DISPATCH_MERGE_WINDOW_REPOS]).toEqual([
      {
        row: ["Short-transactions/lock-waits", "100004"],
        issue: "P-1",
        url: "https://github.com/short-transactions/lock-waits/pull/100004",
      },
      "short-transactions/lock-waits",
    ]);
    const writer = (site.writer ?? []).map((pattern) => new RegExp(pattern, "i"));
    expect([
      site.id,
      writer.some((pattern) => pattern.test(BASE_SITE_STATEMENTS[site.id] ?? "")),
    ]).toEqual([site.id, true]);
    const proof = site.proof(c, null);
    if (!("sql" in proof)) throw new Error(`${site.id}'s proof reads no row`);
    expect([proof.sql.includes("and issue_key = $3"), proof.params]).toEqual([
      true,
      ["Short-transactions/lock-waits", "100004", "P-1"],
    ]);
  }
  // The other's writer is not this one's: each drive's reach is its own try.
  expect(
    (owe.writer ?? []).some((pattern) =>
      new RegExp(pattern, "i").test(BASE_SITE_STATEMENTS["leave-overtaken-head-unread"] ?? "")
    )
  ).toBe(false);
  const lines = [
    `time=2026-12-16T10:00:06Z level=INFO msg="${DELIVERY_HEAD_REFUSAL}" site=leave-overtaken-head-unread sqlstate=55P03 repository=Short-transactions/lock-waits pr=100004`,
    `time=2026-12-16T10:00:07Z level=INFO msg="${DELIVERY_HEAD_REFUSAL}" site=owe-overtaken-window-read sqlstate=55P03 repository=Short-transactions/lock-waits pr=100004`,
  ];
  expect(tryRefusals(lines.join("\n")).map((one) => [one.site, one.owner])).toEqual([
    [leave.tries?.site ?? "", leave.tries?.owner(c) ?? ""],
    [owe.tries?.site ?? "", owe.tries?.owner(c) ?? ""],
  ]);
});

test("A-moves no-wait base: a turned try's base drive is met by the pass's backend asking for the held lock while it is held, with no captured write of the call a 25P04 rolled back; with no such request it is not", () => {
  for (const id of [
    "leave-overtaken-head-unread",
    "owe-overtaken-window-read",
    "mark-head-checked",
  ]) {
    const n = sites().findIndex((planned) => planned.id === id);
    const waiter = baselineTransactions().slice(R1_STATEMENTS.length)[n] as Tx;
    const record = structuredClone(
      wait(site(id), [waiter], "blocked waiter", "shared")
    ) as unknown as WaitRecord;
    record.arm = "base";
    record.row_lock = null;
    if (record.contention === null) throw new Error(`${id} has no contention record`);
    record.contention.writes = [];
    expect([id, contentionVerdict(record).verdict, contentionVerdict(record).problems]).toEqual([
      id,
      "waited",
      [],
    ]);
    record.contention.requests = record.contention.requests.map((request) => ({
      ...request,
      query: "select 1",
    }));
    expect([id, contentionVerdict(record).verdict, contentionVerdict(record).problems]).toEqual([
      id,
      null,
      [
        "no read of pg_locks saw a request of the site's own statement that the holder blocked while it held",
      ],
    ]);
  }
});
