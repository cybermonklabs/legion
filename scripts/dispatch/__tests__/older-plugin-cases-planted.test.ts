import { afterAll, beforeAll, expect, test } from "bun:test";
import { writeFile } from "node:fs/promises";
import { join } from "node:path";
import { hostGate } from "@legion/test-fixtures/host-gate";
import { type OwnDatabase, ownDatabase } from "@legion/test-fixtures/postgres";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { SQL } from "bun";
import {
  commentId,
  DAY_AFTER,
  DAY_BEFORE,
  PLANTED,
  plantBeforeTheRelease,
  RELEASE_AT,
  release,
} from "../__fixtures__/older-plugin-cases/planted.ts";
import {
  type CommentRecord,
  DATABASE_VARIABLE,
  readComments,
} from "../older-plugin-cases/dispatch-records.ts";

const SCRIPT = join(import.meta.dir, "..", "older-plugin-cases.ts");
const gate = hostGate({
  ...(process.env.LEGION_TEST_PG_DSN
    ? {}
    : { reason: "LEGION_TEST_PG_DSN names no PostgreSQL server for this test's own database." }),
});
const scratch = temporaryDirectory("older-plugin-cases");

const hoursOf = (day: string) => ({ from: `${day}T10:00:00.000Z`, to: `${day}T16:00:00.000Z` });

gate.describe("the count over planted posts", () => {
  let database: OwnDatabase;
  let after: CommentRecord[];
  let before: CommentRecord[];
  let beforeWithoutTheRelease: CommentRecord[];

  const connect = () => new SQL(database.url, { max: 1 });

  beforeAll(async () => {
    database = await ownDatabase("older_plugin_cases");
    const sql = connect();
    try {
      await sql.begin(plantBeforeTheRelease);
      beforeWithoutTheRelease = await readComments(connect, hoursOf(DAY_BEFORE), false);
      await sql.begin(release);
      before = await readComments(connect, hoursOf(DAY_BEFORE), false);
      after = await readComments(connect, hoursOf(DAY_AFTER), true);
    } finally {
      await sql.close();
    }
  });
  afterAll(async () => {
    await database?.drop();
  });

  for (const { name, day, reads = {} } of PLANTED) {
    const id = commentId(name);
    test(`${day === "never" ? "leaves out" : `reads in the day ${day}`} ${name}`, () => {
      expect(after.filter((comment) => comment.id === id)).toMatchObject(
        day === "after" ? [reads] : []
      );
      expect(before.filter((comment) => comment.id === id)).toMatchObject(
        day === "before" ? [reads] : []
      );
    });
  }

  test("reads the day before alike in the schema without the release", () => {
    expect(beforeWithoutTheRelease).toEqual(before);
  });

  async function runScript(
    args: readonly string[],
    shown: readonly { readonly sessionId: string; readonly post: string; readonly at: string }[]
  ): Promise<{ code: number; stdout: string; stderr: string }> {
    const lines = (rows: readonly object[]) =>
      rows.map((row) => `${JSON.stringify(row)}\n`).join("");
    const times = { startedAt: null, endedAt: null, openCallAt: null };
    const stored = { host: "host-a", cwd: "/work", format: "omp", parent: null, ...times };
    const heads = join(scratch, "heads");
    const cards = join(scratch, "cards");
    await writeFile(heads, lines(shown.map(({ sessionId }) => ({ id: sessionId, ...stored }))));
    await writeFile(
      cards,
      lines(
        shown.map(({ sessionId, post, at }) => ({
          sessionId,
          at,
          role: "custom:envoy-message",
          text: `envoy:\n  dispatch:\n    type: comment.created\n    payload:\n      id: ${commentId(post)}`,
        }))
      )
    );
    await writeFile(
      join(scratch, "tq"),
      `#!/bin/sh\ncase "$(cat)" in *sessions_latest*) cat '${heads}' ;; *) cat '${cards}' ;; esac\n`,
      { mode: 0o755 }
    );
    const child = Bun.spawn([process.execPath, SCRIPT, "--release-at", RELEASE_AT, ...args], {
      env: {
        ...process.env,
        PATH: `${scratch}:${process.env.PATH}`,
        [DATABASE_VARIABLE]: database.url,
      },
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

  test("prints the day after the release beside the day before it", async () => {
    const lists = join(scratch, "sessions.json");
    await writeFile(lists, "[]");
    const at = `${DAY_AFTER}T11:01:00.000Z`;
    const { code, stdout, stderr } = await runScript(
      ["--day", DAY_AFTER, "--sessions-attached", lists],
      [
        { sessionId: "s-copy", post: "a comment with a copy, a refused copy and an edit", at },
        { sessionId: "s-comment", post: "a comment of the day before", at },
        { sessionId: "s-message", post: "a message of the day before, with a Retry", at },
      ]
    );
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(stdout).toContain(
      `After the release: ${RELEASE_AT} to 2026-12-29T00:00:00.000Z, 5 comments sent to a session.`
    );
    expect(stdout).toContain(
      `Before the release: ${DAY_BEFORE}T00:00:00.000Z to 2026-12-26T00:00:00.000Z, 3 comments sent to a session.`
    );
    expect(stdout).toContain("| Shown once | 1 / 2 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 1 / 2 |");
  });

  test("a day that holds no comment is an error, and a day with comments and no case is not", async () => {
    const empty = await runScript(["--day", "2026-12-23"], []);
    expect({ code: empty.code, stdout: empty.stdout }).toEqual({ code: 1, stdout: "" });
    expect(empty.stderr).toContain("2026-12-23T00:00:00.000Z");
    expect(empty.stderr).toContain(DATABASE_VARIABLE);

    const noCase = await runScript(["--day", DAY_BEFORE], []);
    expect({ code: noCase.code, stderr: noCase.stderr }).toEqual({ code: 0, stderr: "" });
    expect(noCase.stdout).toContain("3 comments sent to a session.");
  });
});
