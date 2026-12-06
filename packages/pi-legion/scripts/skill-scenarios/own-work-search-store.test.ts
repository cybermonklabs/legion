import { afterAll, beforeAll, describe, expect, it } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { available, type OwnDatabase, ownDatabase } from "@legion/test-fixtures/postgres";
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories";
import {
  discoveryBatchBytes,
  discoveryBatchQuery,
  type WriteCandidate,
  type WriteDiscovery,
  windowCovered,
} from "./own-work-search-discovery";
import { at, head, noStores, reader, repo } from "./own-work-search-fixtures";
import { SearchIndex } from "./own-work-search-index";
import { CutObservations, observationWindow } from "./own-work-search-observations";
import { Sources, sessionStores } from "./own-work-search-sources";
import { readSessionStoreSnapshot, type SessionStoreEnvironment } from "./rebuild";

it("requires named libpq stores and passes only the intended psql environment", () => {
  expect(() => sessionStores({})).toThrow("OWN_WORK_SESSION_STORES");
  expect(() => sessionStores({ OWN_WORK_SESSION_STORES: "service=other" })).toThrow(
    "OWN_WORK_SESSION_STORES"
  );
  expect(() => sessionStores({ OWN_WORK_SESSION_STORES: "example" })).toThrow(
    "SKILL_REBUILD_PG_SERVICE_FILE and SKILL_REBUILD_PG_PASS_FILE"
  );
  expect(
    sessionStores({
      OWN_WORK_SESSION_STORES: "first, second, first",
      SKILL_REBUILD_PG_SERVICE_FILE: "/example/service",
      SKILL_REBUILD_PG_PASS_FILE: "/example/passfile",
      PGDATABASE: "irrelevant",
      PATH: "/example/bin",
    })
  ).toEqual({
    services: ["first", "second"],
    env: {
      PGSERVICEFILE: "/example/service",
      PGPASSFILE: "/example/passfile",
      PATH: "/example/bin",
    },
  });
});

it("reads a transcript through the named psql services with parameterized read-only queries", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-search-store."));
  const transcriptPath = `/example/with'quote_${reader}.jsonl`;
  const header = JSON.stringify({ type: "session", id: reader });
  const message = JSON.stringify({
    type: "message",
    id: "task",
    timestamp: at,
    message: { role: "user", content: "Read the case." },
  });
  const script = `#!${process.execPath}
const argv = Bun.argv.slice(2);
const sql = await Bun.stdin.text();
const must = (condition) => { if (!condition) process.exit(19); };
must(Bun.env.PGSERVICEFILE === "/example/service" && Bun.env.PGPASSFILE === "/example/passfile");
must(Bun.env.PGPASSWORD === undefined && Bun.env.PGDATABASE === undefined);
for (const arg of ${JSON.stringify([
    "--single-transaction",
    "SET TRANSACTION READ ONLY",
    "SET LOCAL search_path = pg_catalog, pg_temp",
    "SET LOCAL restrict_nonsystem_relation_kind = 'view, foreign-table'",
    "SET LOCAL row_security = off",
  ])}) must(argv.includes(arg));
if (argv.includes("session_suffix=_${reader}.jsonl")) {
  must(sql.includes(":'session_suffix'") && !sql.includes(${JSON.stringify(reader)}));
  if (argv.includes("--dbname=service=second")) console.log(JSON.stringify(${JSON.stringify(transcriptPath)}));
} else if (argv.includes(${JSON.stringify(`session_path=${transcriptPath}`)})) {
  must(argv.includes("--dbname=service=second"));
  must(sql.includes(":'session_path'") && !sql.includes(${JSON.stringify(transcriptPath)}));
  for (const part of ${JSON.stringify([`${header}\n${message.slice(0, 8)}`, message.slice(8)])})
    console.log(JSON.stringify(part));
} else process.exit(20);
`;
  try {
    await writeFile(path.join(dir, "psql"), script, { mode: 0o700 });
    const stores = sessionStores({
      PATH: dir,
      OWN_WORK_SESSION_STORES: "first,second",
      SKILL_REBUILD_PG_SERVICE_FILE: "/example/service",
      SKILL_REBUILD_PG_PASS_FILE: "/example/passfile",
      PGPASSWORD: fixtureSecret("pg"),
      PGDATABASE: "not-for-psql",
    });
    const sources = new Sources(dir, stores);
    await expect(sources.session(reader)).resolves.toEqual({
      path: transcriptPath,
      turns: [{ at, entry: "task", text: "Read the case.", commands: [] }],
    });
    const queries = await readFile(path.join(dir, "queries.jsonl"), "utf8");
    expect(queries.match(/service=(?:first|second)/g)).toEqual([
      "service=first",
      "service=second",
      "service=second",
    ]);
  } finally {
    await rm(dir, { recursive: true });
  }
});

it.each([
  {
    error: "connection to server was lost",
    status: 2,
    codes: [0, 2, 2, 0],
    waits: [5_000, 15_000],
  },
  { error: "ERROR: statement timed out", status: 1, codes: [0, 1], waits: [] },
])("psql exit $status retries only a lost connection", async ({ error, status, codes, waits }) => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-store-retry."));
  const transcriptPath = `/example/retry_${reader}.jsonl`;
  const header = JSON.stringify({ type: "session", id: reader });
  const privateDiagnostic = fixtureSecret("pg");
  const script = `#!${process.execPath}
import { appendFileSync, existsSync, readFileSync } from "node:fs";
import path from "node:path";
await Bun.stdin.text();
if (Bun.argv.includes("session_suffix=_${reader}.jsonl")) {
  console.log(JSON.stringify(${JSON.stringify(transcriptPath)}));
} else {
  const attempts = path.join(import.meta.dir, "attempts");
  const count = existsSync(attempts) ? readFileSync(attempts, "utf8").length : 0;
  appendFileSync(attempts, ".");
  if (count < 2) {
    process.stdout.write("partial result");
    console.error(${JSON.stringify(`${error}; ${privateDiagnostic}`)});
    process.exit(${status});
  }
  console.log(JSON.stringify(${JSON.stringify(header)}));
}
`;
  try {
    await writeFile(path.join(dir, "psql"), script, { mode: 0o700 });
    const slept: number[] = [];
    const sources = new Sources(
      dir,
      sessionStores({
        PATH: dir,
        OWN_WORK_SESSION_STORES: "first",
        SKILL_REBUILD_PG_SERVICE_FILE: "/example/service",
        SKILL_REBUILD_PG_PASS_FILE: "/example/passfile",
      }),
      async (ms) => {
        slept.push(ms);
      }
    );
    if (status === 2)
      await expect(sources.session(reader)).resolves.toEqual({ path: transcriptPath, turns: [] });
    else await expect(sources.session(reader)).rejects.toThrow("psql exit 1");
    const ledger = await readFile(path.join(dir, "queries.jsonl"), "utf8");
    expect(ledger).not.toContain(privateDiagnostic);
    expect(
      ledger
        .trim()
        .split("\n")
        .map((row) => JSON.parse(row).code)
    ).toEqual([...codes]);
    expect(slept).toEqual([...waits]);
  } finally {
    await rm(dir, { recursive: true });
  }
});

it("gives two concurrent loads of one key the first value written, and neither throws", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "own-work-store-cache."));
  const route = "issues/12/comments?per_page=100";
  const secondRead = Promise.withResolvers<void>();
  const firstServed = Promise.withResolvers<void>();
  let reads = 0;
  // Both loads miss the cache: the first read answers only once the second has started, and the
  // second only once the first load has written its value.
  class RacingSources extends Sources {
    override async command() {
      if (++reads === 1) {
        await secondRead.promise;
        return JSON.stringify([["first"]]);
      }
      secondRead.resolve();
      await firstServed.promise;
      return JSON.stringify([["second"]]);
    }
  }
  try {
    const sources = new RacingSources(dir, noStores);
    const first = sources.githubPages<string>(route);
    const second = sources.githubPages<string>(route);
    expect(await first).toEqual(["first"]);
    firstServed.resolve();
    expect(await second).toEqual(["first"]);
    expect(reads).toBe(2);
    expect(await sources.githubPages<string>(route)).toEqual(["first"]);
    expect(reads).toBe(2);
  } finally {
    await rm(dir, { recursive: true });
  }
});

const pageDirs = temporaryDirectories("own-work-paged-cache");

it("keeps original object pages after the shared index's bounded memory cache evicts their key", async () => {
  class PagedSources extends Sources {
    version = 1;
    readonly reads = new Map<string, number>();
    override async command(argv: string[]) {
      const endpoint = argv.at(-1) ?? "";
      this.reads.set(endpoint, (this.reads.get(endpoint) ?? 0) + 1);
      return JSON.stringify([{ check_runs: [{ id: this.version }] }]);
    }
  }
  const sources = new PagedSources(pageDirs(), noStores);
  const index = new SearchIndex(sources);
  const route = `commits/${head}/check-runs?filter=all&per_page=100`;
  const first = await index.githubObjectPages<{ check_runs: { id: number }[] }>(route);
  sources.version = 2;
  for (let i = 0; i < 32; i++)
    await index.githubObjectPages(
      `actions/runs?head_sha=${i.toString(16).padStart(40, "0")}&per_page=100`
    );
  expect(await index.githubObjectPages(route)).toEqual(first);
  expect(first).toEqual({ value: [{ check_runs: [{ id: 1 }] }] });
  expect(sources.reads.get(`repos/${repo}/${route}`)).toBe(1);
});

it.each([
  ["2026-01-02T00:00:00.000Z", "2026-01-02T00:01:00.000Z", true],
  ["2026-01-01T23:59:59.999Z", "2026-01-02T00:01:00.000Z", false],
  ["2026-01-01T23:59:00.000Z", "2026-01-01T23:59:59.999Z", false],
])("uses the actual read's 14-day retention boundary for %s through %s", (from, until, covered) => {
  expect(windowCovered({ from, until }, "2026-01-16T00:00:00.000Z")).toBe(covered);
});

/** A framed transport stand-in for cache/receipt tests, not a SQL semantic proof. The PostgreSQL
 * row below exercises the actual statements and transaction boundaries. */
async function discoveryTransport(
  dir: string,
  answers: Record<string, Record<string, unknown> | number | string>,
  loads?: string
) {
  await writeFile(
    path.join(dir, "psql"),
    `#!${process.execPath}
import { appendFileSync } from "node:fs";
import { sessionStoreLines } from ${JSON.stringify(path.join(import.meta.dir, "rebuild.ts"))};
const store = Bun.argv.find(arg => arg.startsWith("--dbname=service="))?.slice(17);
if (${JSON.stringify(loads)} !== undefined) appendFileSync(${JSON.stringify(loads)}, store + "\\n");
const answer = ${JSON.stringify(answers)}[store];
if (typeof answer === "number") process.exit(answer);
if (typeof answer === "string") { console.log(answer); process.exit(0); }
let query = "";
for await (const line of sessionStoreLines(Bun.stdin.stream())) {
  const boundary = /^SELECT '({"end":".*"})';$/.exec(line);
  if (!boundary) { query += line + "\\n"; continue; }
  const data = /SELECT (\\$capture_*\\$)(.*?)\\1::jsonb/.exec(query);
  if (!data) console.log(JSON.stringify({ kind: "snapshot", readAt: answer.readAt }));
  else for (const window of JSON.parse(data[2]).windows) {
    for (const item of answer.candidates ?? [])
      console.log(JSON.stringify({ kind: "candidate", window: window.id, item }));
    console.log(JSON.stringify({ kind: "summary", window: window.id,
      count: answer.candidateCap ? 2049 : (answer.candidates ?? []).length,
      bytes: 0, answered: (answer.candidates ?? []).length,
      unreadableLines: answer.unreadableLines, patchedCalls: answer.patchedCalls }));
  }
  console.log(boundary[1]);
  query = "";
}
`,
    { mode: 0o700 }
  );
}

it("discovers across every configured store with bounded quoted queries and retains the original cached read times", async () => {
  const dir = pageDirs();
  const window = { from: at, until: "2026-01-01T12:00:05.000Z" };
  const times = ["2026-01-02T12:00:00.000Z", "2026-01-02T12:00:01.000Z"];
  await discoveryTransport(dir, {
    first: {
      readAt: times[0],
      unreadableLines: 0,
      patchedCalls: 0,
      candidates: [
        {
          path: "/example/unrelated-session.jsonl",
          call: "outside-role-registry",
          tool: "bash",
          arguments: { command: "gh api repos/example/tools/pulls/12 -X PATCH -f title=changed" },
          at,
          outputAt: window.until,
          failed: false,
          pruned: false,
          asynchronous: false,
          truncated: false,
        },
      ],
    },
    second: { readAt: times[1], unreadableLines: 0, patchedCalls: 0, candidates: [] },
  });
  const sources = new Sources(
    dir,
    sessionStores({
      PATH: dir,
      OWN_WORK_SESSION_STORES: "first,second",
      SKILL_REBUILD_PG_SERVICE_FILE: "/example/service",
      SKILL_REBUILD_PG_PASS_FILE: "/example/passfile",
    })
  );
  const [first, concurrent] = await Promise.all([
    sources.recordedWrites(window),
    sources.recordedWrites(window),
  ]);
  expect(concurrent).toEqual(first);
  expect(first.covered).toBe(true);
  expect(first.candidates.map(({ call }) => call)).toEqual(["outside-role-registry"]);
  expect(first.reads).toEqual(
    times.map((readAt, index) => ({
      store: index === 0 ? "first" : "second",
      window,
      readAt,
      retentionDays: 14,
      complete: true,
      covered: true,
    }))
  );
  // No successful subprocess can run now. A cache replay must not invent a new read time.
  await writeFile(path.join(dir, "psql"), "#!/bin/sh\nexit 23\n", { mode: 0o700 });
  expect(await sources.recordedWrites(window)).toEqual(first);
  expect((await readFile(path.join(dir, "queries.jsonl"), "utf8")).trim().split("\n")).toHaveLength(
    2
  );
});

it("never answers a wider store list from a narrower cached discovery, and reuses an unchanged one", async () => {
  const dir = pageDirs();
  const window = { from: at, until: "2026-01-01T12:00:05.000Z" };
  const loads = path.join(dir, "loads");
  await discoveryTransport(
    dir,
    {
      one: {
        readAt: "2026-01-02T12:00:00.000Z",
        unreadableLines: 0,
        patchedCalls: 0,
        candidates: [],
      },
      two: {
        readAt: "2026-01-02T12:00:00.000Z",
        unreadableLines: 0,
        patchedCalls: 0,
        candidates: [
          {
            path: "/example/other-session.jsonl",
            call: "store-two-write",
            tool: "bash",
            arguments: { command: "gh pr close 12" },
            at,
            outputAt: at,
            failed: false,
            pruned: false,
            asynchronous: false,
            truncated: false,
          },
        ],
      },
    },
    loads
  );
  const configured = (stores: string) =>
    new Sources(
      dir,
      sessionStores({
        PATH: dir,
        OWN_WORK_SESSION_STORES: stores,
        SKILL_REBUILD_PG_SERVICE_FILE: "/example/service",
        SKILL_REBUILD_PG_PASS_FILE: "/example/passfile",
      })
    );
  const loaded = async () => (await readFile(loads, "utf8")).trim().split("\n");
  const narrow = await configured("one").recordedWrites(window);
  expect(narrow.covered).toBe(true);
  expect(narrow.reads.map(({ store }) => store)).toEqual(["one"]);
  const wide = configured("one,two");
  const [first, concurrent] = await Promise.all([
    wide.recordedWrites(window),
    wide.recordedWrites(window),
  ]);
  expect(concurrent).toEqual(first);
  expect(first.covered).toBe(true);
  expect(first.reads.map(({ store }) => store)).toEqual(["one", "two"]);
  expect(first.candidates.map(({ call }) => call)).toEqual(["store-two-write"]);
  expect(await loaded()).toEqual(["one", "one", "two"]);
  // The same stores, statement and limits reuse each first answer without another read.
  expect(await configured("one,two").recordedWrites(window)).toEqual(first);
  expect(await configured("one").recordedWrites(window)).toEqual(narrow);
  expect(await loaded()).toEqual(["one", "one", "two"]);
});

it("marks a source-filtered read uncovered when its window crosses retention rather than treating an empty result as no write", async () => {
  const dir = pageDirs();
  await discoveryTransport(dir, {
    first: {
      readAt: "2026-01-16T00:00:00.000Z",
      unreadableLines: 0,
      patchedCalls: 0,
      candidates: [],
    },
  });
  const sources = new Sources(
    dir,
    sessionStores({
      PATH: dir,
      OWN_WORK_SESSION_STORES: "first",
      SKILL_REBUILD_PG_SERVICE_FILE: "/example/service",
      SKILL_REBUILD_PG_PASS_FILE: "/example/passfile",
    })
  );
  const discovery = await sources.recordedWrites({
    from: "2026-01-01T23:59:59.999Z",
    until: "2026-01-02T00:00:01.000Z",
  });
  expect(discovery.covered).toBe(false);
  expect(discovery.reads).toEqual([
    {
      store: "first",
      window: { from: "2026-01-01T23:59:59.999Z", until: "2026-01-02T00:00:01.000Z" },
      readAt: "2026-01-16T00:00:00.000Z",
      retentionDays: 14,
      complete: true,
      covered: false,
    },
  ]);
});

it("names why a store's answer is incomplete and covers nothing from it", async () => {
  const dir = pageDirs();
  const answers = {
    first: {
      readAt: "2026-01-02T12:00:00.000Z",
      candidateCap: false,
      answerSizeCap: false,
      unreadableLines: 2,
      patchedCalls: 0,
      candidates: [],
    },
    second: {
      readAt: "2026-01-02T12:00:01.000Z",
      candidateCap: true,
      answerSizeCap: false,
      unreadableLines: 0,
      patchedCalls: 1,
      candidates: [],
    },
  };
  await discoveryTransport(dir, { ...answers, third: 3, fourth: "not an answer" });
  const sources = new Sources(
    dir,
    sessionStores({
      PATH: dir,
      OWN_WORK_SESSION_STORES: "first,second,third,fourth",
      SKILL_REBUILD_PG_SERVICE_FILE: "/example/service",
      SKILL_REBUILD_PG_PASS_FILE: "/example/passfile",
    })
  );
  const discovery = await sources.recordedWrites({ from: at, until: "2026-01-01T12:00:05.000Z" });
  expect(discovery.covered).toBe(false);
  expect(
    discovery.reads.map(({ store, complete, causes, covered }) => ({
      store,
      complete,
      causes,
      covered,
    }))
  ).toEqual([
    { store: "first", complete: false, causes: ["unreadable-relevant-lines"], covered: false },
    {
      store: "second",
      complete: false,
      causes: ["candidate-cap", "answer-size-cap", "patch-adds-tool-call"],
      covered: false,
    },
    { store: "third", complete: false, causes: ["store-read-failed"], covered: false },
    { store: "fourth", complete: false, causes: ["answer-unreadable"], covered: false },
  ]);
});

// What the statements mean is PostgreSQL's answer to them, so this row runs the real psql on a
// database of its own, on the server LEGION_TEST_PG_DSN names: an issue pod's test server, never a
// session store. The pi-legion CI job has no Postgres, so the row skips there. Where psql or the
// server is missing, the run prints one line naming what it lacks, composed as
// packages/dispatch/e2e/__tests__/psql-session.test.ts composes its gate.
const psql = hostTool("psql");
const missing = [
  ...(psql === null ? ["psql on this host's PATH"] : []),
  ...(available() ? [] : ["LEGION_TEST_PG_DSN, naming a server this run may create a database on"]),
];
const live = missing.length === 0;
if (!live) {
  console.warn(
    `Skipped the tests in ${import.meta.path} that need a database. This run does not have: ` +
      `${missing.join("; ")}. Supply what is missing and run the tests again.`
  );
}

// The row carries the skip, not its describe: Bun 1.4.4 counts each hook of a describe it skips as
// a skipped test, which would report five skips for this one row. A describe whose rows all skip
// still runs its hooks, so the one that makes the database does nothing then.
describe("recorded-write discovery on PostgreSQL", () => {
  const files = temporaryDirectory("own-work-discovery-store");
  // psql's whole environment, as a deployment gives it: the host's own psql, which the client
  // starts by name, and libpq's two files. A password in the server's URL goes to psql through
  // the password file alone, never in an argument.
  const env: SessionStoreEnvironment = {
    PATH: psql === null ? undefined : path.dirname(psql),
    PGSERVICEFILE: path.join(files, "service.conf"),
    PGPASSFILE: path.join(files, "pgpass"),
  };
  let database: OwnDatabase | undefined;

  beforeAll(async () => {
    if (!live) return;
    database = await ownDatabase("own_work_discovery");
    // The server's URL as a libpq service entry, without its password: the URL's query
    // parameters are libpq's own settings, and a host in brackets is an IPv6 address.
    const url = new URL(database.url);
    const service = [
      ["host", url.hostname.replace(/^\[(.*)\]$/, "$1")],
      ["port", url.port],
      ["user", decodeURIComponent(url.username)],
      ["dbname", database.name],
      ...url.searchParams,
    ].flatMap(([key, value]) => (value ? [`${key}=${value}\n`] : []));
    await writeFile(env.PGSERVICEFILE, `[synthetic]\n${service.join("")}`, { mode: 0o600 });
    const password = decodeURIComponent(url.password);
    await writeFile(
      env.PGPASSFILE,
      password === "" ? "" : `*:*:${database.name}:*:${password.replace(/[\\:]/g, "\\$&")}\n`,
      { mode: 0o600 }
    );
  }, 60_000);

  // Drops the one database this file made, with force, so a psql a failed row left behind does
  // not keep it on the shared test server.
  afterAll(async () => {
    await database?.drop();
  }, 60_000);

  it.skipIf(!live)(
    "capture keeps zero-sized roots before batch-sized and unknown-length ones, late patches, first-later duplicate results, shared windows and snapshot provenance",
    async () => {
      const sql = async (query: string) => {
        const proc = Bun.spawn(
          ["psql", "-XqwtA", "--set=ON_ERROR_STOP=1", "--dbname=service=synthetic"],
          {
            env,
            stdin: new Blob([query]),
            stdout: "pipe",
            stderr: "pipe",
          }
        );
        const [text, err, code] = await Promise.all([
          new Response(proc.stdout).text(),
          new Response(proc.stderr).text(),
          proc.exited,
        ]);
        if (code !== 0) throw new Error(err);
        return text.trim();
      };
      const from = new Date(Date.now() - 60_000).toISOString();
      const until = new Date(Date.now() - 30_000).toISOString();
      const turn = JSON.stringify({
        type: "message",
        id: "assistant",
        timestamp: from,
        message: {
          role: "assistant",
          content: [
            {
              type: "toolCall",
              id: "same",
              name: "bash",
              arguments: { command: "gh pr close 12" },
            },
            {
              type: "toolCall",
              id: "same",
              name: "bash",
              arguments: { command: "gh pr merge 12" },
            },
          ],
        },
      });
      const result = (id: string, text: string, call = "same") =>
        JSON.stringify({
          type: "message",
          id,
          timestamp: until,
          message: {
            role: "toolResult",
            toolCallId: call,
            content: [{ type: "text", text }],
          },
        });
      const transcript = [
        result("before", "earlier result"),
        turn,
        result("first", "first later result"),
        result("second", "not first"),
        JSON.stringify({
          type: "custom",
          customType: "tool_result_prune",
          data: { results: [{ entryId: "first", notice: "[pruned]", prunedAt: until }] },
        }),
        JSON.stringify({
          type: "custom",
          customType: "entry_patch",
          data: {
            patches: [
              {
                entryId: "first",
                message: { content: [{ type: "text", text: "late patch" }], prunedAt: "" },
              },
            ],
          },
        }),
      ].join("\n");
      // One recorded write and its result: what a root holds that no size may skip.
      const write = (call: string) =>
        [
          JSON.stringify({
            type: "message",
            id: "assistant",
            timestamp: from,
            message: {
              role: "assistant",
              content: [
                {
                  type: "toolCall",
                  id: call,
                  name: "bash",
                  arguments: { command: "gh pr close 12" },
                },
              ],
            },
          }),
          result(`${call}-result`, `${call} ran`, call),
        ].join("\n");
      // In path order, each root that reports zero bytes comes just before a root that runs alone:
      // one of exactly a batch's bytes, and one of unknown length. byte_len is the store's
      // metadata and all that sizing reads, so the batch-sized root states its size without
      // holding 16 MiB. A zero says nothing of a root's content or of its parts.
      const zeroContent = "/synthetic/a-zero-content.jsonl";
      const batchSized = "/synthetic/b-batch-sized.jsonl";
      const zeroParts = "/synthetic/c-zero-parts.jsonl";
      const unknown = "/synthetic/é.jsonl";
      const quoted = (text: string) => `'${text.replaceAll("'", "''")}'`;
      const root = (file: string, content: string, bytes: number | null) =>
        `INSERT INTO public.omp_session_files VALUES(${quoted(file)},${quoted(content)},${bytes ?? "NULL"});`;
      const parts = (file: string, content: string) => {
        const rows: string[] = [];
        for (let offset = 0; offset < content.length; offset += 41)
          rows.push(
            `INSERT INTO public.omp_session_files_parts VALUES(${quoted(file)},${offset},${quoted(content.slice(offset, offset + 41))});`
          );
        return rows;
      };
      await sql(
        [
          "CREATE TABLE public.omp_session_files(path text PRIMARY KEY,content text,byte_len bigint);",
          "CREATE TABLE public.omp_session_files_parts(path text,start_offset bigint,content text);",
          root(zeroContent, write("zero-content"), 0),
          root(batchSized, write("batch-sized"), discoveryBatchBytes),
          root(zeroParts, "", 0),
          ...parts(zeroParts, write("zero-parts")),
          root(unknown, "", null),
          ...parts(unknown, transcript),
        ].join("\n")
      );
      // The store's own collation puts the roots in that order, or the row proves nothing.
      expect(
        JSON.parse(
          await sql(
            "SELECT jsonb_agg(jsonb_build_array(path, byte_len) ORDER BY path) FROM public.omp_session_files;"
          )
        )
      ).toEqual([
        [zeroContent, 0],
        [batchSized, discoveryBatchBytes],
        [zeroParts, 0],
        [unknown, null],
      ]);
      const windows = [
        { from, until },
        { from: until, until },
      ];
      // The trusted answer: the one statement over the whole corpus, with no range and no chunk.
      const expected: WriteCandidate[][] = [];
      await readSessionStoreSnapshot("synthetic", env, async (select) => {
        for (const [id, window] of windows.entries()) {
          const items: WriteCandidate[] = [];
          await select(
            discoveryBatchQuery([{ ...window, id, count: 0, bytes: 0, answered: 0 }], null, null),
            (line) => {
              const row = JSON.parse(line);
              if (row.kind === "candidate") items.push(row.item);
            }
          );
          expected.push(items);
        }
      });
      const source = new Sources(pageDirs(), { services: ["synthetic"], env });
      await source.prepareRecordedWrites([...windows, windows[0]!]);
      const captures = await Promise.all(windows.map((window) => source.recordedWrites(window)));
      expect(captures.map(({ candidates }) => candidates)).toEqual(expected);
      // Each zero-sized root's write is in the prepared answer, before the root that runs alone
      // after it, and the duplicate call id's two calls each keep the late patch.
      expect(
        captures[0]?.candidates.map(({ path: file, call, output }) => [file, call, output])
      ).toEqual([
        [zeroContent, "zero-content", "zero-content ran"],
        [batchSized, "batch-sized", "batch-sized ran"],
        [zeroParts, "zero-parts", "zero-parts ran"],
        [unknown, "same", "late patch"],
        [unknown, "same", "late patch"],
      ]);
      expect(captures.every(({ covered }) => covered)).toBe(true);
      expect(captures[0]!.reads[0]!.readAt).toBe(captures[1]!.reads[0]!.readAt);
      expect(await source.recordedWrites(windows[0]!)).toEqual(captures[0]!);
      await readSessionStoreSnapshot("synthetic", env, async (select) => {
        const counts: string[] = [];
        await select(
          "SELECT json_build_object('isolation',current_setting('transaction_isolation'),'readOnly',current_setting('transaction_read_only'));",
          (line) => {
            expect(JSON.parse(line)).toEqual({ isolation: "repeatable read", readOnly: "on" });
          }
        );
        await select("SELECT count(*) FROM public.omp_session_files;", (line) => {
          counts.push(line);
        });
        await sql("INSERT INTO public.omp_session_files VALUES('/synthetic/new.jsonl','',0);");
        await select("SELECT count(*) FROM public.omp_session_files;", (line) => {
          counts.push(line);
        });
        // The four roots of the fixture, before and after the concurrent write of a fifth.
        expect(counts).toEqual(["4", "4"]);
      });
    },
    60_000
  );
});

it("cannot authorize historical fields from any capped partial candidate array, including an empty one", () => {
  const outputAt = "2026-01-01T12:00:01.000Z";
  const turn = {
    at,
    entry: "read",
    text: "",
    commands: [
      {
        at,
        outputAt,
        command: "gh pr view 99999 --json body",
        output: '{"body":"recorded body"}',
      },
    ],
  };
  const partial: WriteCandidate = {
    path: "/synthetic/other.jsonl",
    call: "partial",
    tool: "bash",
    arguments: { command: `gh pr close 12 --repo ${repo}` },
    at,
    outputAt,
    output: "ok",
    failed: false,
    pruned: false,
    asynchronous: false,
    truncated: false,
  };
  for (const candidates of [[], [partial], [{ ...partial, call: "different-partial" }]]) {
    for (const covered of [true, false]) {
      const discovery: WriteDiscovery = {
        source: "synthetic-corpus",
        covered,
        candidates,
        reads: [
          {
            store: "synthetic",
            window: { from: at, until: outputAt },
            readAt: "2026-01-02T00:00:00.000Z",
            retentionDays: 14,
            complete: covered,
            covered,
            ...(!covered && { causes: ["candidate-cap"] }),
          },
        ],
      };
      const observations = new CutObservations(
        turn,
        { number: 99999, head },
        observationWindow(turn),
        discovery,
        "/synthetic/case.jsonl"
      );
      if (covered) expect(observations.pullValues.body).toBe("recorded body");
      else {
        expect(observations.pullValues).not.toHaveProperty("body");
        expect(observations.invalidViewFields.get("body")).toBe("write-window-uncovered");
        expect(observations.reads[0]?.unavailable?.reason).toBe("write-window-uncovered");
      }
    }
  }
});
