import { expect, it } from "bun:test";
import { mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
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
    const sources = new Sources(dir, Bun.sleep, stores);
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
