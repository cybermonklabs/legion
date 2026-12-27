import { afterAll, beforeAll, expect } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { type OwnDatabase, ownDatabase } from "@legion/test-fixtures/postgres";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { SQL } from "bun";
import {
  COUNTED_AT,
  commentId,
  DAY_BEFORE,
  makeTables,
  PLANTED,
  plant,
  RELEASE_AT,
  SESSION_LIST,
  SEVEN_DAYS,
  TRANSCRIPTS,
} from "../__fixtures__/older-plugin-cases/planted.ts";
import { READ_TABLES, readComments } from "../older-plugin-cases/dispatch-records.ts";
import type { Report, WindowReport } from "../older-plugin-cases/report.ts";
import { CASES } from "../older-plugin-cases/rule.ts";
import { DATABASE_VARIABLE } from "../older-plugin-cases.ts";

const SCRIPT = join(import.meta.dir, "..", "older-plugin-cases.ts");
const gate = hostGate({
  ...(process.env.LEGION_TEST_PG_DSN
    ? {}
    : { reason: "LEGION_TEST_PG_DSN names no PostgreSQL server for this test's own database." }),
});
const scratch = temporaryDirectory("older-plugin-cases");
const LIST = join(scratch, "sessions.json");
const STORED = join(scratch, "transcripts.json");

interface Printed {
  readonly code: number;
  readonly stdout: string;
  readonly stderr: string;
}

async function command(url: string | undefined, args: readonly string[]): Promise<Printed> {
  const child = Bun.spawn([process.execPath, SCRIPT, ...args], {
    env: { ...process.env, [DATABASE_VARIABLE]: url },
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, code] = await Promise.all([
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
    child.exited,
  ]);
  return { code, stdout, stderr };
}

const LISTS = ["--sessions-attached", LIST, "--sessions-now", LIST];
const AFTER_SEVEN_DAYS = [
  ...["--release-at", RELEASE_AT, "--from", SEVEN_DAYS.from, "--to", SEVEN_DAYS.to],
  ...["--counted-at", COUNTED_AT, ...LISTS, "--transcripts", STORED],
];

gate.describe("the count over planted rows", () => {
  let database: OwnDatabase;
  let sql: SQL;
  let printed: Printed;
  let report: Report;

  beforeAll(async () => {
    database = await ownDatabase("older_plugin_cases");
    sql = new SQL(database.url, { max: 2 });
    await makeTables(sql, "after");
    await plant(sql);
    await writeFile(LIST, JSON.stringify({ sessions: SESSION_LIST }));
    await writeFile(STORED, JSON.stringify(TRANSCRIPTS));
    printed = await command(database.url, [...AFTER_SEVEN_DAYS, "--json"]);
    if (printed.code !== 0) throw new Error(printed.stderr);
    report = JSON.parse(printed.stdout);
  });
  afterAll(async () => {
    await sql?.close();
    await database?.drop();
  });

  const found = (window: WindowReport | null, name: string, session: string) =>
    window?.pairs.find((p) => p.commentId === commentId(name) && p.sessionId === session);

  for (const { name, session, outcome, list, before } of PLANTED) {
    gate.test(`finds ${name}`, () => {
      expect(found(before ? report.before : report.after, name, session)).toMatchObject({
        outcome,
        list,
      });
    });
  }

  gate.test("counts each accepted case once, and no other pair as one", () => {
    const cases = report.after?.pairs.filter((pair) => pair.outcome.startsWith("case_"));
    expect(cases?.map((pair) => pair.outcome).sort()).toEqual([...CASES]);
  });

  gate.test("gives the comments of the day before beside those after the release", () => {
    expect(report.after?.comments).toBe(PLANTED.length - 1);
    expect(report.before.comments).toBe(1);
    expect(report.before.window.from).toBe(`${DAY_BEFORE}T00:00:00.000Z`);
  });

  gate.test("prints each limit with its number, and each loss under Report at once", async () => {
    const { stdout } = await command(database.url, AFTER_SEVEN_DAYS);
    const [, limits] = stdout.split("## What this report cannot see");
    expect(limits).toContain("not stored: 1 (Oh My Pi 0, Claude Code 1");
    expect(limits).toContain("a role's hand-over brought");
    expect(limits).not.toContain("72 hours");
    const [, atOnce] = stdout.split("## Report at once");
    for (const name of ["case 6", "case 7", "a lost first btw"]) {
      expect(atOnce).toContain(commentId(name));
    }
    expect(atOnce).not.toContain(commentId("case 1"));
  });

  gate.test("says after one day that case 2 needs 72 hours", async () => {
    const { stdout } = await command(database.url, [
      ...[
        "--release-at",
        RELEASE_AT,
        "--day",
        "2026-12-28",
        "--counted-at",
        "2026-12-29T00:10:00Z",
      ],
      ...[...LISTS, "--transcripts", STORED],
    ]);
    expect(stdout).toContain("Case 2, which needs 72 hours");
  });

  gate.test("writes nothing, since its transaction is read only", async () => {
    const read = sql.begin("isolation level repeatable read read only", (transaction) =>
      transaction.unsafe("delete from comments")
    );
    expect(read).rejects.toThrow("read-only transaction");
    const tables = await sql.unsafe("select tablename from pg_tables where schemaname = 'public'");
    expect(tables.map(({ tablename }: { tablename: string }) => tablename).sort()).toEqual(
      [...READ_TABLES].sort()
    );
  });

  gate.test("takes the database from its environment variable alone", async () => {
    const unset = await command(undefined, AFTER_SEVEN_DAYS);
    expect(unset).toMatchObject({ code: 1, stdout: "" });
    expect(unset.stderr).toContain(DATABASE_VARIABLE);
    const onArgv = await command(database.url, [...AFTER_SEVEN_DAYS, "postgres://example/db"]);
    expect(onArgv).toMatchObject({ code: 1, stdout: "" });
  });
});

gate.test("the count reads a database that the release has not migrated yet", async () => {
  const database = await ownDatabase("older_plugin_cases");
  const sql = new SQL(database.url, { max: 1 });
  try {
    await makeTables(sql, "before");
    await plant(
      sql,
      PLANTED.filter((planted) => planted.before),
      "before"
    );
    const comments = await readComments(
      sql,
      { from: `${DAY_BEFORE}T00:00:00.000Z`, to: "2026-12-26T00:00:00.000Z" },
      false
    );
    expect(comments).toHaveLength(1);
  } finally {
    await sql.close();
    await database.drop();
  }
});
