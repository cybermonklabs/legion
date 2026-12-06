import { expect, it } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { windowCovered } from "./own-work-search-discovery";
import { at, head, noStores, reader, repo } from "./own-work-search-fixtures";
import { SearchIndex } from "./own-work-search-index";
import { Sources, sessionStores } from "./own-work-search-sources";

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

it("discovers across every configured store with bounded quoted queries and retains the original cached read times", async () => {
  const dir = pageDirs();
  const window = { from: at, until: "2026-01-01T12:00:05.000Z" };
  const times = ["2026-01-02T12:00:00.000Z", "2026-01-02T12:00:01.000Z"];
  const script = `#!${process.execPath}
const argv = Bun.argv.slice(2), sql = await Bun.stdin.text();
const must = (condition) => { if (!condition) process.exit(19); };
const value = argv.find((arg) => arg.startsWith("capture_window="));
must(value && sql.includes(":'capture_window'::jsonb"));
const window = JSON.parse(value.slice("capture_window=".length));
must(window.from === ${JSON.stringify(at)} && window.maxCandidates > 0 && window.maxResultBytes === 8388608);
must(!sql.includes(window.from) && !sql.includes(window.until));
const first = argv.includes("--dbname=service=first");
console.log(JSON.stringify({ readAt: first ? ${JSON.stringify(times[0])} : ${JSON.stringify(times[1])}, candidateCap: false, answerSizeCap: false, unreadableLines: 0, patchedCalls: 0, candidates: first ? [{
  path: "/example/unrelated-session.jsonl", call: "outside-role-registry", tool: "bash",
  arguments: { command: "gh api repos/example/tools/pulls/12 -X PATCH -f title=changed" },
  at: ${JSON.stringify(at)}, outputAt: ${JSON.stringify(window.until)},
  failed: false, pruned: false, asynchronous: false, truncated: false
}] : [] }));
`;
  await writeFile(path.join(dir, "psql"), script, { mode: 0o700 });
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
  await writeFile(
    path.join(dir, "psql"),
    `#!${process.execPath}
import { appendFileSync } from "node:fs";
await Bun.stdin.text();
const store = Bun.argv.find((arg) => arg.startsWith("--dbname=service="))?.slice(17);
appendFileSync(${JSON.stringify(loads)}, store + "\\n");
console.log(JSON.stringify({ readAt: "2026-01-02T12:00:00.000Z", candidateCap: false, answerSizeCap: false, unreadableLines: 0, patchedCalls: 0, candidates: store === "two" ? [{
  path: "/example/other-session.jsonl", call: "store-two-write", tool: "bash",
  arguments: { command: "gh pr close 12" }, at: ${JSON.stringify(at)}, outputAt: ${JSON.stringify(at)},
  failed: false, pruned: false, asynchronous: false, truncated: false
}] : [] }));
`,
    { mode: 0o700 }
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
  await writeFile(
    path.join(dir, "psql"),
    `#!${process.execPath}
await Bun.stdin.text();
console.log(JSON.stringify({ readAt: "2026-01-16T00:00:00.000Z", candidateCap: false, answerSizeCap: false, unreadableLines: 0, patchedCalls: 0, candidates: [] }));
`,
    { mode: 0o700 }
  );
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
  await writeFile(
    path.join(dir, "psql"),
    `#!${process.execPath}
await Bun.stdin.text();
const answers = ${JSON.stringify(answers)};
const store = Bun.argv.find((arg) => arg.startsWith("--dbname=service="))?.slice(17);
if (store === "third") process.exit(3);
if (store === "fourth") console.log("not an answer");
else console.log(JSON.stringify(answers[store]));
`,
    { mode: 0o700 }
  );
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
      causes: ["candidate-cap", "patch-adds-tool-call"],
      covered: false,
    },
    { store: "third", complete: false, causes: ["store-read-failed"], covered: false },
    { store: "fourth", complete: false, causes: ["answer-unreadable"], covered: false },
  ]);
});
