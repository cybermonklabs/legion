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
const THRESHOLD = "10m00s";
const WINDOW = "24h00m00s";

const LAUNCHED_AT = Date.now() - 3 * 60 * MINUTE;
const LAST_WRITE_MS = LAUNCHED_AT + 60 * MINUTE;

const at = (offset: number): string => new Date(LAUNCHED_AT + offset).toISOString();

const line = (offset: number, fields: Record<string, unknown>): string =>
  JSON.stringify({ ...fields, timestamp: at(offset) });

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

interface Fixture {
  readonly id: string;
  readonly role: string;
  readonly lines: readonly string[];
  readonly tailInPart?: true;
  readonly directory?: string;
}

const ARRIVED = 2 * MINUTE;
const ARRIVAL = at(ARRIVED);

const HELD: Fixture = {
  id: "01a10000-0000-7000-8000-000000000001",
  role: "example-implementer",
  lines: [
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
  lines: [card(ARRIVED, { event_id: "evt-example" }), assistant(16 * MINUTE)],
};

const INERT: Fixture = {
  id: "01a10000-0000-7000-8000-000000000006",
  role: "example-architect",
  lines: [card(ARRIVED, { handOver: "inert" }), assistant(15 * MINUTE)],
};

const LOCAL_NOTICE: Fixture = {
  id: "01a10000-0000-7000-8000-000000000007",
  role: "example-watcher",
  lines: [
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

const OLD = -20 * DAY;

const ARCHIVED: Fixture = {
  id: "01a10000-0000-7000-8000-000000000008",
  role: "example-historian",
  lines: [
    card(OLD + ARRIVED, { envoyCard: "11110000-0000-7000-8000-000000000008", handOver: "idle" }),
    assistant(OLD + 18 * MINUTE),
  ],
  tailInPart: true,
};

const ABSOLUTE: Fixture = {
  id: "01a10000-0000-7000-8000-000000000009",
  role: "example-archivist",
  directory: "abs:/example/elsewhere",
  lines: [
    card(OLD + ARRIVED, { envoyCard: "11110000-0000-7000-8000-000000000009", handOver: "startup" }),
    assistant(OLD + 21 * MINUTE),
  ],
};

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

const ARCHIVE_WINDOW = "30d";
const ARCHIVE_WINDOW_PRINTED = "720h00m00s";
const ARCHIVE_HOST = "legion-example";

const DIRECTORY = "/example/sessions";
const labelOf = (session: Fixture): string => `${session.role} ${session.id}`;

interface Stored {
  readonly path: string;
  readonly content: string;
  readonly part: string;
  readonly mtimeMs: number;
  readonly byteLen: number;
}

const stored = (session: Fixture, since = 0): Stored => {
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

const DSN_FILE = join(scratch, "session-store.url");
const archive = new StandInArchive(join(scratch, "archive"));

let stand: BucketStandIn | null = null;
let canary: ProxyCanary | null = null;
const standIn = (): BucketStandIn => {
  if (stand === null) throw new Error("the stand-in bucket was never started");
  return stand;
};
const bucketEnv = (): Record<string, string> => ({
  GCE_METADATA_HOST: `127.0.0.1:${standIn().port}`,
  STORAGE_EMULATOR_HOST: `127.0.0.1:${standIn().port}`,
});

afterAll(async () => {
  await stand?.stop();
  await canary?.stop();
  await rm(scratch, { recursive: true, force: true });
  await store.close();
  await admin.unsafe(`drop database if exists ${DATABASE} with (force)`);
  await admin.close();
}, 200_000);

interface Run {
  readonly code: number;
  readonly stderr: string;
  readonly printed: readonly string[];
}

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

const ran = (run: Run): void => {
  expect({ code: run.code, stderr: run.stderr }).toEqual({ code: 0, stderr: "" });
};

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

let code = -1;
let stderr = "";
let printed: readonly string[] = [];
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
  for (const session of [ARCHIVED, ABSOLUTE, REVISED]) await writeSession(store, session, OLD);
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

const waitLine = (wait: string, held: string, state: string, session: Fixture): string =>
  `  ${wait}  ${ARRIVAL}  ${held}  hand-over: ${state}  ${labelOf(session)}`;
const NO_CALL = "open: none  no call ran during the wait";

const SESSIONS = FIXTURES.length;
const WITH_ARRIVALS = SESSIONS - 1;
const MEASURED = 5;
const HELD_OVER = 1;
const UNHELD_OVER = MEASURED - HELD_OVER;
const NOT_ANSWERED = 1;

const EXPECTED: string[] = [
  `${SESSIONS} sessions launched within ${WINDOW} of now; ${WITH_ARRIVALS} of them took an ` +
    "Envoy message",
  "each line below: the wait, the arrival, the calls open at the arrival (the calls the " +
    "verdict turns on), the call that took the longest part of the wait, the host state when " +
    "the plugin handed the card over, and the session; the plugin's own notices and its own " +
    "wake are in no count and on no line, and a card written before the plugin stamped the " +
    "state prints unstamped",
  "",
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
  `arrivals no assistant message answered (no measured wait): ${NOT_ANSWERED}`,
  `  38m00s to the session's last record  ${ARRIVAL}  ${NO_CALL}  hand-over: prompt-setup  ` +
    labelOf(UNANSWERED),
  "",
  `verdict: ${MEASURED} arrivals measured, ${MEASURED} waited ${THRESHOLD} or more, ` +
    `${HELD_OVER} of those with a bash or task call open. ` +
    "The measurement passes only while that last count is 0.",
  "",
];

test("the run reports the fixture's waits, line by line", () => {
  expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
  expect(printed).toEqual(EXPECTED);
});

const oldLine = (wait: string, state: string, session: Fixture): string =>
  `  ${wait}  ${at(OLD + ARRIVED)}  ${NO_CALL}  hand-over: ${state}  ${labelOf(session)}`;
const ARCHIVED_LINE = oldLine("16m00s", "idle", ARCHIVED);
const ABSOLUTE_LINE = oldLine("19m00s", "startup", ABSOLUTE);
const REVISED_LINE = oldLine("17m00s", "idle", REVISED);
const scopeLine = (sessions: number, withArrivals: number): string =>
  `${sessions} sessions launched within ${ARCHIVE_WINDOW_PRINTED} of now; ${withArrivals} of ` +
  "them took an Envoy message";

test("a window past 14 days reads the archive, and reads the same with those rows deleted", () => {
  ran(withRows);
  ran(fromArchive);
  expect(withRows.printed[0]).toBe(scopeLine(FIXTURES.length + 3, WITH_ARRIVALS + 3));
  for (const wanted of [ARCHIVED_LINE, ABSOLUTE_LINE, REVISED_LINE]) {
    expect(withRows.printed).toContain(wanted);
  }
  expect(fromArchive.printed).toEqual(withRows.printed);
});

test("with no archive named, the deleted sessions are in no line and in no count", () => {
  ran(withoutArchive);
  expect(withoutArchive.printed[0]).toBe(scopeLine(FIXTURES.length + 1, WITH_ARRIVALS + 1));
  expect(withoutArchive.printed).not.toContain(ARCHIVED_LINE);
  expect(withoutArchive.printed).not.toContain(ABSOLUTE_LINE);
  expect(withoutArchive.printed).toContain(REVISED_LINE);
});

test("no request goes through a proxy the environment names", () => {
  expect(canaryConnections).toBe(0);
  ran(throughProxy);
  expect(throughProxy.printed).toEqual(withRows.printed);
  expect(proxyRequests.length).toBeGreaterThan(0);
});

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
