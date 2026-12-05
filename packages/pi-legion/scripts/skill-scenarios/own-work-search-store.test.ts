import { expect, it } from "bun:test";
import { mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { noStores } from "./own-work-search-fixtures";
import { Sources, sessionStores } from "./own-work-search-sources";

const reader = "00000000-0000-4000-8000-000000000002";
const at = "2026-01-01T12:00:00.000Z";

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
    expect(await readdir(path.join(dir, "read-cache"))).toHaveLength(1);
  } finally {
    await rm(dir, { recursive: true });
  }
});
