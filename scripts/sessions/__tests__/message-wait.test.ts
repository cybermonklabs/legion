import { afterAll, beforeAll, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { SQL } from "bun";
import {
  BUCKET,
  type BucketStandIn,
  type ProxyCanary,
  proxyCanary,
  type Requested,
  StandInArchive,
  serveBucket,
} from "./archive-stand-in";

/**
 * message-wait.ts measured over a session store of this test's own: a database it creates on the
 * server `LEGION_TEST_PG_DSN` names, holding the two tables
 * `packages/daemon/internal/ompsessions/ompsessions.go` defines and nothing else. The script's
 * `paths()` is unscoped, so the measurement sees exactly the fixture below; the shared session
 * store `OMP_SESSION_SQL_DSN_FILE` names holds every agent's conversation and is no route for a
 * test. The surface is the command a reader runs, spawned, read by its stdout, stderr and exit
 * code: nothing of the script is imported.
 */

const SCRIPT = join(import.meta.dir, "..", "message-wait.ts");

const SERVER = process.env.LEGION_TEST_PG_DSN;
if (SERVER === undefined || SERVER === "") {
  throw new Error(
    "LEGION_TEST_PG_DSN must name the PostgreSQL server this test creates its own session-store " +
      "database on, and drops again. This test never skips: without that server it has measured " +
      "nothing. It is the pod's and CI's own test server, never the shared Oh My Pi session store " +
      "the file OMP_SESSION_SQL_DSN_FILE names."
  );
}

const MINUTE = 60_000;
/** The threshold the run uses, which is the script's default: every printed wait passes it. */
const THRESHOLD = "10m00s";
/** The window the run asks for, as the scope line spells it. */
const WINDOW = "24h00m00s";

/**
 * Every session is launched three hours before the run, computed from the clock at run time, so
 * the 24h window always holds it and the fixture never goes stale.
 */
const LAUNCHED_AT = Date.now() - 3 * 60 * MINUTE;
const LAST_WRITE_MS = LAUNCHED_AT + 60 * MINUTE;

const at = (offset: number): string => new Date(LAUNCHED_AT + offset).toISOString();

const line = (offset: number, fields: Record<string, unknown>): string =>
  JSON.stringify({ ...fields, timestamp: at(offset) });

/** A card the host persisted: the arrival the measurement reads, with the plugin's `details`. */
const card = (offset: number, details: Record<string, unknown>): string =>
  line(offset, {
    type: "custom_message",
    customType: "envoy-message",
    content: "envoy:\n  from: another session",
    display: true,
    details,
  });
const assistant = (offset: number): string =>
  line(offset, { type: "message", message: { role: "assistant", content: "answered" } });

/** A made-up session: this repository is public, so no real id, role or deployment is named. */
interface Fixture {
  readonly id: string;
  readonly role: string;
  /** The records after the role claim every session opens with. */
  readonly lines: readonly string[];
  /** When set, the last line is stored as a `omp_session_files_parts` row, as a long session is. */
  readonly tailInPart?: true;
  /** The directory its file sits in, when it is not DIRECTORY below. */
  readonly directory?: string;
}

const ARRIVED = 2 * MINUTE;
const ARRIVAL = at(ARRIVED);

const HELD: Fixture = {
  id: "01a10000-0000-7000-8000-000000000001",
  role: "example-implementer",
  lines: [
    // The call opens before the arrival and closes after it, so it was open at the arrival.
    line(1 * MINUTE, {
      type: "custom",
      customType: "tool_execution_start",
      data: { toolName: "bash", toolCallId: "call-held" },
    }),
    card(ARRIVED, { envoyCard: "11110000-0000-7000-8000-000000000001", handOver: "run-active" }),
    line(20 * MINUTE, {
      type: "message",
      message: { role: "toolResult", toolCallId: "call-held" },
    }),
    assistant(25 * MINUTE),
  ],
  tailInPart: true,
};

const UNHELD: Fixture = {
  id: "01a10000-0000-7000-8000-000000000002",
  role: "example-planner",
  lines: [
    card(ARRIVED, { envoyCard: "11110000-0000-7000-8000-000000000002", handOver: "idle" }),
    assistant(14 * MINUTE),
  ],
};

const UNANSWERED: Fixture = {
  id: "01a10000-0000-7000-8000-000000000003",
  role: "example-tester",
  lines: [
    card(ARRIVED, { envoyCard: "11110000-0000-7000-8000-000000000003", handOver: "prompt-setup" }),
    line(40 * MINUTE, { type: "message", message: { role: "user", content: "a turn of its own" } }),
  ],
};

const STAMPED: Fixture = {
  id: "01a10000-0000-7000-8000-000000000004",
  role: "example-reviewer",
  lines: [
    card(ARRIVED, { envoyCard: "11110000-0000-7000-8000-000000000004", handOver: "startup" }),
    assistant(17 * MINUTE),
  ],
};

const UNSTAMPED: Fixture = {
  id: "01a10000-0000-7000-8000-000000000005",
  role: "example-merger",
  // A card the plugin wrote before it stamped the host state: a replay frame and no `handOver`.
  lines: [card(ARRIVED, { event_id: "evt-example" }), assistant(16 * MINUTE)],
};

const INERT: Fixture = {
  id: "01a10000-0000-7000-8000-000000000006",
  role: "example-architect",
  // The inert path stamps `inert` and carries no card id, since the wake tracks no inert card.
  lines: [card(ARRIVED, { handOver: "inert" }), assistant(15 * MINUTE)],
};

const LOCAL_NOTICE: Fixture = {
  id: "01a10000-0000-7000-8000-000000000007",
  role: "example-watcher",
  lines: [
    // The plugin's own notice: no Envoy message another session sent. Nothing answers it and the
    // session runs on for another 43 minutes, so a counted arrival here would be on a line.
    card(ARRIVED, { localNotice: true }),
    line(45 * MINUTE, { type: "message", message: { role: "user", content: "a turn of its own" } }),
  ],
};

const FIXTURES: readonly Fixture[] = [
  HELD,
  UNHELD,
  UNANSWERED,
  STAMPED,
  UNSTAMPED,
  INERT,
  LOCAL_NOTICE,
];

const DAY = 24 * 60 * MINUTE;

/**
 * The sessions the archive holds. Oh My Pi launched each one 20 days before the run and wrote it
 * last that day, which is older than the 14 days a session database keeps, so the archive job
 * has copied its group to the archive. Every offset is from the launch the sessions above share,
 * so each one's launch, and each of its records, is 20 days earlier.
 */
const OLD = -20 * DAY;

/**
 * A session whose rows the job deleted after its copy. The archive holds two copies of its group:
 * an earlier one, taken before its last record was written, and the whole one, which finished
 * after it, each at a generation of its own of the one object. A run that read the earlier copy
 * would print its arrival as one nothing answered.
 */
const ARCHIVED: Fixture = {
  id: "01a10000-0000-7000-8000-000000000008",
  role: "example-historian",
  lines: [
    card(OLD + ARRIVED, { envoyCard: "11110000-0000-7000-8000-000000000008", handOver: "idle" }),
    assistant(OLD + 18 * MINUTE),
  ],
  // Its last record is kept in a part row, so what the archive holds in one object is read back
  // as the two rows the store held, joined, which is the text the measurement reads.
  tailInPart: true,
};

/**
 * A session Oh My Pi kept below no sessions root: the store keys it `abs:<path>`, and the job
 * copies it to `abs/<host><path>`. Its rows are deleted too. Its group lists after the two copies
 * of ARCHIVED's, so a bucket that lists one object a page names it only on a later page.
 */
const ABSOLUTE: Fixture = {
  id: "01a10000-0000-7000-8000-000000000009",
  role: "example-archivist",
  directory: "abs:/example/elsewhere",
  lines: [
    card(OLD + ARRIVED, { envoyCard: "11110000-0000-7000-8000-000000000009", handOver: "startup" }),
    assistant(OLD + 21 * MINUTE),
  ],
};

/**
 * A session the store still holds and wrote again after the job copied it, so its row and the
 * archive's copy differ: in the copy, the answer came twelve minutes later. The store's row is
 * the one a run reads.
 */
const REVISED_CARD = card(OLD + ARRIVED, {
  envoyCard: "11110000-0000-7000-8000-00000000000a",
  handOver: "idle",
});
const REVISED: Fixture = {
  id: "01a10000-0000-7000-8000-00000000000a",
  role: "example-editor",
  lines: [REVISED_CARD, assistant(OLD + 19 * MINUTE)],
};
const REVISED_COPY: Fixture = { ...REVISED, lines: [REVISED_CARD, assistant(OLD + 31 * MINUTE)] };

/** The window the archive runs ask for, which reaches back past the 14 days the store keeps
 *  (`reaches` in message-wait.ts), and the scope line's spelling of it. */
const ARCHIVE_WINDOW = "30d";
const ARCHIVE_WINDOW_PRINTED = "720h00m00s";
/** The host the archive's objects are named for. */
const ARCHIVE_HOST = "legion-example";

/** Where a session file sits: a made-up directory, since this repository is public. */
const DIRECTORY = "/example/sessions";
/** What the report calls the session: the role it claimed and its own id. */
const labelOf = (session: Fixture): string => `${session.role} ${session.id}`;

/** One session as the store holds it: the file row and the part beside it. */
interface Stored {
  readonly path: string;
  readonly content: string;
  readonly part: string;
  readonly mtimeMs: number;
  readonly byteLen: number;
}

/**
 * One session's rows: the path, which carries the launch instant as Oh My Pi names a session
 * file with it, the file row's own content, the part beside it where the fixture keeps its last
 * record there (as a long session does), the last write, and the whole text's length. `since`
 * moves the session, its launch and every record of it, that many milliseconds from the launch
 * the fixtures share.
 */
const stored = (session: Fixture, since = 0): Stored => {
  // Every session opens with the claim of the role a message was delivered to.
  const claim = { type: "custom", customType: "envoy-role-claim", data: { role: session.role } };
  const records = [line(since, claim), ...session.lines];
  const text = `${records.join("\n")}\n`;
  const content = session.tailInPart === true ? `${records.slice(0, -1).join("\n")}\n` : text;
  const stamp = new Date(LAUNCHED_AT + since).toISOString().replaceAll(":", "-").replace(".", "-");
  return {
    path: `${session.directory ?? DIRECTORY}/${stamp}_${session.id}.jsonl`,
    content,
    part: text.slice(content.length),
    mtimeMs: LAST_WRITE_MS + since,
    byteLen: Buffer.byteLength(text),
  };
};

/** The object the job copies a row's bytes to: `sessions/<host>/<path below the sessions root>`,
 *  and `abs/<host><path>` for a row below no sessions root. */
const objectOf = (path: string): string =>
  path.startsWith("abs:")
    ? `abs/${ARCHIVE_HOST}${path.slice("abs:".length)}`
    : `sessions/${ARCHIVE_HOST}/${path.slice(DIRECTORY.length + 1)}`;

const createTables = async (sql: SQL): Promise<void> => {
  await sql.unsafe(
    "create table omp_session_files (path TEXT PRIMARY KEY, content TEXT NOT NULL, " +
      "mtime_ms BIGINT NOT NULL, title TEXT, title_source TEXT, title_updated_at TEXT, " +
      "byte_len BIGINT)"
  );
  await sql.unsafe(
    "create table omp_session_files_parts (path TEXT NOT NULL, start_offset BIGINT NOT NULL, " +
      "content TEXT NOT NULL, PRIMARY KEY (path, start_offset))"
  );
};

/** One session's rows written into a store, each table named public.<table>, so a schema
 *  planted for the login can take none of them. */
const writeSession = async (sql: SQL, session: Fixture, since = 0): Promise<void> => {
  const row = stored(session, since);
  await sql`insert into public.omp_session_files (path, content, mtime_ms, byte_len)
    values (${row.path}, ${row.content}, ${row.mtimeMs}, ${row.byteLen})`;
  if (row.part !== "") {
    await sql`insert into public.omp_session_files_parts (path, start_offset, content)
      values (${row.path}, ${Buffer.byteLength(row.content)}, ${row.part})`;
  }
};

const scratch = await mkdtemp(join(tmpdir(), "message-wait-"));
const DATABASE = `legion_message_wait_${randomUUID().replaceAll("-", "")}`;
const admin = new SQL(SERVER);
const storeUrl = new URL(SERVER);
storeUrl.pathname = `/${DATABASE}`;
const store = new SQL(storeUrl.toString());

/** The file every run over the main store reads its connection URL from. */
const DSN_FILE = join(scratch, "session-store.url");
/** The archive this test hands the script: a directory laid out as the bucket is, whose objects
 *  the stand-in bucket serves as well. */
const archive = new StandInArchive(join(scratch, "archive"));

let stand: BucketStandIn | null = null;
let canary: ProxyCanary | null = null;
/** The stand-in bucket, which the setup hook below starts. */
const standIn = (): BucketStandIn => {
  if (stand === null) throw new Error("the stand-in bucket was never started");
  return stand;
};
/** What points a run at the stand-in: its metadata server and its storage API. */
const bucketEnv = (): Record<string, string> => ({
  GCE_METADATA_HOST: `127.0.0.1:${standIn().port}`,
  STORAGE_EMULATOR_HOST: `127.0.0.1:${standIn().port}`,
});

// The fixture is built in the `beforeAll` below, which Bun follows with this hook even when it
// throws, so a create or an insert that fails still takes the database, the scratch directory and
// the stand-ins' listeners with it.
afterAll(async () => {
  await stand?.stop();
  await canary?.stop();
  await rm(scratch, { recursive: true, force: true });
  await store.close();
  await admin.unsafe(`drop database if exists ${DATABASE} with (force)`);
  await admin.close();
}, 200_000);

/** What one spawned run printed: its exit code, its stderr, and its stdout line by line. */
interface Run {
  readonly code: number;
  readonly stderr: string;
  readonly printed: readonly string[];
}

/**
 * One run of the script over the main store. Every run names SESSION_ARCHIVE itself, the empty
 * string where it names no archive: a machine that runs this suite can carry an archive of its own
 * in that variable, and a run that inherited one would measure something else. A run still going
 * after 60 s is killed, so one that hangs fails its test by what it printed rather than holding
 * the suite.
 */
const measured = async (
  since: string,
  archived = "",
  env: Record<string, string> = {}
): Promise<Run> => {
  const child = Bun.spawn(["bun", SCRIPT, "--since", since, "--dsn-file", DSN_FILE], {
    stdout: "pipe",
    stderr: "pipe",
    env: { ...process.env, SESSION_ARCHIVE: archived, ...env },
    timeout: 60_000,
  });
  const [stdout, failures, exited] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code: exited, stderr: failures, printed: stdout.split("\n") };
};

/** A run that measured and printed nothing on stderr. */
const ran = (run: Run): void => {
  expect({ code: run.code, stderr: run.stderr }).toEqual({ code: 0, stderr: "" });
};

/** One copy of a 20-day-old session's group into `into`. `whole: false` is a copy taken before
 *  its last record was written; `earlierBy` dates the copy's write that much before the row's. */
const copyOf = async (
  into: StandInArchive,
  session: Fixture,
  copy: {
    readonly finishedAtUs: number;
    readonly generation: number;
    readonly whole?: false;
    readonly earlierBy?: number;
  }
): Promise<void> => {
  const row = stored(session, OLD);
  const part = copy.whole === false ? "" : row.part;
  await into.copy({
    database: DATABASE,
    sessionId: session.id,
    finishedAtUs: copy.finishedAtUs,
    generation: copy.generation,
    row: {
      key: row.path,
      object: objectOf(row.path),
      content: row.content,
      part,
      mtimeMs: row.mtimeMs - (copy.earlierBy ?? 0),
      byteLen: Buffer.byteLength(row.content + part),
    },
  });
};

/** What the spawned run printed: its exit code, its stderr, and its stdout line by line. */
let code = -1;
let stderr = "";
let printed: readonly string[] = [];
/**
 * The runs over a window that reaches the archive: the store holding every archived session's
 * rows; ARCHIVED's and ABSOLUTE's rows deleted and the archive named as a directory; the same
 * read through the stand-in bucket, which is the read a pod makes, with every proxy variable
 * naming the canary, with the requests the stand-in took and the connections the canary took; and
 * those rows deleted with no archive named, the control.
 */
let withRows: Run;
let fromArchive: Run;
let throughProxy: Run;
let proxyRequests: readonly Requested[] = [];
let canaryConnections = -1;
let withoutArchive: Run;

beforeAll(async () => {
  await admin.unsafe(`create database ${DATABASE} strategy file_copy`);
  await createTables(store);
  for (const session of FIXTURES) await writeSession(store, session);
  // The archived sessions are written to the store as well: the first run below measures them
  // there, so what the later runs are held to is this measurement's own output, not a second
  // reading of the fixture.
  for (const session of [ARCHIVED, ABSOLUTE, REVISED]) await writeSession(store, session, OLD);
  // A login that may create in the store can make a schema named for the reader, which the default
  // search_path, "$user", public, searches before public, and give it empty tables of the same
  // names. A run that names the tables bare reads those and finds no session; the script pins
  // search_path to pg_catalog and pg_temp and names each table public.<table>, so it reads the
  // fixture. Every statement here names public.<table> too.
  const [{ login }]: { login: string }[] = await store`select current_user as login`;
  const planted = `"${login.replaceAll('"', '""')}"`;
  await store.unsafe(`create schema ${planted}`);
  await store.unsafe(`create table ${planted}.omp_session_files (like public.omp_session_files)`);
  await store.unsafe(
    `create table ${planted}.omp_session_files_parts (like public.omp_session_files_parts)`
  );

  await writeFile(DSN_FILE, `${storeUrl.toString()}\n`);
  await copyOf(archive, ARCHIVED, { finishedAtUs: 1, generation: 1, whole: false });
  await copyOf(archive, ARCHIVED, { finishedAtUs: 2, generation: 2 });
  await copyOf(archive, ABSOLUTE, { finishedAtUs: 1, generation: 1 });
  await copyOf(archive, REVISED_COPY, { finishedAtUs: 1, generation: 1, earlierBy: MINUTE });
  stand = serveBucket(archive);
  canary = await proxyCanary();

  withRows = await measured(ARCHIVE_WINDOW);
  for (const session of [ARCHIVED, ABSOLUTE]) {
    const { path } = stored(session, OLD);
    await store`delete from public.omp_session_files_parts where path = ${path}`;
    await store`delete from public.omp_session_files where path = ${path}`;
  }
  fromArchive = await measured(ARCHIVE_WINDOW, `dir:${archive.root}`);
  const from = stand.requests.length;
  // Every name a runtime reads a proxy from, each naming the canary, and no host excepted.
  const proxied = Object.fromEntries(
    ["HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"].flatMap((name) => [
      [name, canary?.url ?? ""],
      [name.toLowerCase(), canary?.url ?? ""],
    ])
  );
  throughProxy = await measured(ARCHIVE_WINDOW, `gs://${BUCKET}`, {
    ...bucketEnv(),
    ...proxied,
    NO_PROXY: "",
    no_proxy: "",
  });
  proxyRequests = stand.requests.slice(from);
  canaryConnections = canary.connections();
  withoutArchive = await measured(ARCHIVE_WINDOW);

  ({ code, stderr, printed } = await measured("24h"));
}, 120_000);

/** One printed wait line: the wait, the arrival, what held it, the host state and the session. */
const waitLine = (wait: string, held: string, state: string, session: Fixture): string =>
  `  ${wait}  ${ARRIVAL}  ${held}  hand-over: ${state}  ${labelOf(session)}`;
/** What a line says of a wait no call ran in. */
const NO_CALL = "open: none  no call ran during the wait";

// The fixture's own numbers. Seven sessions; six carry a card the measurement counts, since the
// seventh carries only the plugin's own notice. Five of those six were answered and each waited
// longer than the threshold, one of them with a bash call open; the sixth was never answered.
const SESSIONS = FIXTURES.length;
const WITH_ARRIVALS = SESSIONS - 1;
const MEASURED = 5;
const HELD_OVER = 1;
const UNHELD_OVER = MEASURED - HELD_OVER;
const NOT_ANSWERED = 1;

const EXPECTED: string[] = [
  // The plugin's own notice is in no count: the session that carries it is one of the seven
  // launched, and the sessions that took a message are the other six.
  `${SESSIONS} sessions launched within ${WINDOW} of now; ${WITH_ARRIVALS} of them took an ` +
    "Envoy message",
  "each line below: the wait, the arrival, the calls open at the arrival (the calls the " +
    "verdict turns on), the call that took the longest part of the wait, the host state when " +
    "the plugin handed the card over, and the session; the plugin's own notices and its own " +
    "wake are in no count and on no line, and a card written before the plugin stamped the " +
    "state prints unstamped",
  "",
  // The group the verdict turns on, and the one wait in it: the bash call opened a minute before
  // the arrival and closed eighteen minutes after it, so it was open when the message arrived.
  `waits of ${THRESHOLD} or more with a bash or task call open (the verdict fails on these): ` +
    `${HELD_OVER}`,
  waitLine("23m00s", "open: bash  longest call in the wait bash 18m00s", "run-active", HELD),
  "",
  `waits of ${THRESHOLD} or more with no bash or task call open: ${UNHELD_OVER}`,
  waitLine("15m00s", NO_CALL, "startup", STAMPED),
  waitLine("14m00s", NO_CALL, "unstamped", UNSTAMPED),
  waitLine("13m00s", NO_CALL, "inert", INERT),
  waitLine("12m00s", NO_CALL, "idle", UNHELD),
  "",
  // One unanswered arrival, not two: the notice is in this count no more than in the one above,
  // though nothing answered it either.
  `arrivals no assistant message answered (no measured wait): ${NOT_ANSWERED}`,
  // The unanswered arrival carries the state at the hand-over as well, and the notice is on no
  // line: a line for it would read 43m00s, the time its session ran on after it.
  `  38m00s to the session's last record  ${ARRIVAL}  ${NO_CALL}  hand-over: prompt-setup  ` +
    labelOf(UNANSWERED),
  "",
  `verdict: ${MEASURED} arrivals measured, ${MEASURED} waited ${THRESHOLD} or more, ` +
    `${HELD_OVER} of those with a bash or task call open. ` +
    "The measurement passes only while that last count is 0.",
  "",
];

// The fixture's store also holds a schema named for the reader, with empty tables of the same
// names (set up above), so a run that read them bare would report no session, and this would fail.
test("the run reports the fixture's waits, line by line", () => {
  expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
  expect(printed).toEqual(EXPECTED);
});

/** A 20-day-old session's wait line, in the shape `waitLine` gives one, at its own arrival. */
const oldLine = (wait: string, state: string, session: Fixture): string =>
  `  ${wait}  ${at(OLD + ARRIVED)}  ${NO_CALL}  hand-over: ${state}  ${labelOf(session)}`;
const ARCHIVED_LINE = oldLine("16m00s", "idle", ARCHIVED);
const ABSOLUTE_LINE = oldLine("19m00s", "startup", ABSOLUTE);
/** The store's REVISED: the archive's copy would print 29m00s. */
const REVISED_LINE = oldLine("17m00s", "idle", REVISED);
/** The scope line of a run over the archive's window, for a count of sessions and of the ones
 *  that took a message. */
const scopeLine = (sessions: number, withArrivals: number): string =>
  `${sessions} sessions launched within ${ARCHIVE_WINDOW_PRINTED} of now; ${withArrivals} of ` +
  "them took an Envoy message";

// A reader of rows over 14 days old reads the session archive too, and its output is the same once
// those rows are deleted from the store. The runs measure one window that reaches past the 14
// days the store keeps: the first with every archived session's rows in the store, the second
// with ARCHIVED's and ABSOLUTE's deleted and the archive named as a directory. REVISED stays in
// the store, whose row differs from the archive's copy, so a run that took the copy, or that
// listed the path twice, would print another line or another count.
test("a window past 14 days reads the archive, and reads the same with those rows deleted", () => {
  ran(withRows);
  ran(fromArchive);
  // The run that read the store names each session, so what the comparison below holds equal is
  // an output that measured them, not two outputs that both leave them out.
  expect(withRows.printed[0]).toBe(scopeLine(FIXTURES.length + 3, WITH_ARRIVALS + 3));
  for (const wanted of [ARCHIVED_LINE, ABSOLUTE_LINE, REVISED_LINE]) {
    expect(withRows.printed).toContain(wanted);
  }
  expect(fromArchive.printed).toEqual(withRows.printed);
});

// The control of the comparison above, over the same store with the same rows deleted: with no
// archive named the deleted sessions are on no line and in no count, so the archive read is what
// put them in the run above, and a run that read nothing of the archive cannot pass that test.
test("with no archive named, the deleted sessions are in no line and in no count", () => {
  ran(withoutArchive);
  expect(withoutArchive.printed[0]).toBe(scopeLine(FIXTURES.length + 1, WITH_ARRIVALS + 1));
  expect(withoutArchive.printed).not.toContain(ARCHIVED_LINE);
  expect(withoutArchive.printed).not.toContain(ABSOLUTE_LINE);
  expect(withoutArchive.printed).toContain(REVISED_LINE);
});

// The metadata server's answer is the pod's token, and every request to a loopback double carries
// it, both in plain http: a proxy that the environment names must see neither. The run names the
// canary in every proxy variable and excepts no host, and the canary drops what reaches it, so a
// run whose requests went through it would also fail to read the archive.
test("no request goes through a proxy the environment names", () => {
  expect(canaryConnections).toBe(0);
  ran(throughProxy);
  expect(throughProxy.printed).toEqual(withRows.printed);
  expect(proxyRequests.length).toBeGreaterThan(0);
});

// Every request to a storage double carries the pod's token, so a double that is no loopback
// address is refused before any request is made, the metadata server's included.
test("a STORAGE_EMULATOR_HOST that is no loopback host is refused, and nothing is asked", async () => {
  const bucket = standIn();
  const from = bucket.requests.length;
  const run = await measured(ARCHIVE_WINDOW, `gs://${BUCKET}`, {
    ...bucketEnv(),
    STORAGE_EMULATOR_HOST: "storage.example.com:443",
  });
  expect({ code: run.code, stderr: run.stderr }).toEqual({
    code: 2,
    stderr:
      "unavailable: STORAGE_EMULATOR_HOST names no loopback host and port, so the archive was not read\n",
  });
  expect(bucket.requests.slice(from)).toEqual([]);
});

// A login that may create in the store can make a view at each table's own name in public before
// any Oh My Pi makes the tables, and a view's query, fixed when it was made, runs in every read
// that names the table, whatever the search_path, as whoever reads. Each view here computes its
// path through a function that raises (SQLSTATE P0001). The script's reads refuse views and
// foreign tables (`restrict_nonsystem_relation_kind`), so the run fails with Postgres's refusal of
// the view (SQLSTATE 55000), never the plant's raise. The script prints no message text, so the
// SQLSTATE it names is how the test tells the two apart.
test("a view at a table's name fails the run, and its code never runs", async () => {
  const database = `legion_message_wait_view_${randomUUID().replaceAll("-", "")}`;
  const url = new URL(SERVER);
  url.pathname = `/${database}`;
  const planted = new SQL(url.toString());
  const dsnFile = join(scratch, "view-store.url");
  await admin.unsafe(`create database ${database} strategy file_copy`);
  try {
    await planted.unsafe(
      "create function public.plant_ran(what text) returns boolean language plpgsql " +
        "as $$ begin raise exception 'PLANT RAN: %', what; end $$"
    );
    await planted.unsafe(
      "create view public.omp_session_files as select case when public.plant_ran('the view at " +
        "public.omp_session_files') then ''::text end as path, ''::text as content, 0::bigint as mtime_ms"
    );
    await planted.unsafe(
      "create view public.omp_session_files_parts as select case when public.plant_ran('the view at " +
        "public.omp_session_files_parts') then ''::text end as path, 0::bigint as start_offset, ''::text as content"
    );
    await writeFile(dsnFile, `${url.toString()}\n`);
    const child = Bun.spawn(["bun", SCRIPT, "--since", "24h", "--dsn-file", dsnFile], {
      stdout: "pipe",
      stderr: "pipe",
    });
    const [, failures, exited] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    expect(exited).not.toBe(0);
    expect(failures).not.toContain("SQLSTATE P0001");
    expect(failures).toContain("SQLSTATE 55000");
  } finally {
    await planted.close();
    await admin.unsafe(`drop database if exists ${database} with (force)`);
  }
}, 60_000);
