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
  PLANTED,
  plant,
  RELEASE_AT,
} from "../__fixtures__/older-plugin-cases/planted.ts";
import {
  type CommentRecord,
  DATABASE_VARIABLE,
  readComments,
  readEvents,
} from "../older-plugin-cases/dispatch-records.ts";

const SCRIPT = join(import.meta.dir, "..", "older-plugin-cases.ts");
const COUNT_BEFORE = join(import.meta.dir, "../__fixtures__/older-plugin-cases/count-before.json");
const gate = hostGate({
  ...(process.env.LEGION_TEST_PG_DSN
    ? {}
    : { reason: "LEGION_TEST_PG_DSN names no PostgreSQL server for this test's own database." }),
});
const scratch = temporaryDirectory("older-plugin-cases");

const HOURS = { from: `${DAY_AFTER}T10:00:00.000Z`, to: `${DAY_AFTER}T16:00:00.000Z` };

gate.describe("the count over planted posts", () => {
  let database: OwnDatabase;
  let read: CommentRecord[];

  const connect = () => new SQL(database.url, { max: 1 });

  beforeAll(async () => {
    database = await ownDatabase("older_plugin_cases");
    const sql = connect();
    try {
      await sql.begin(plant);
      const events = await readEvents(connect, HOURS.from, HOURS.to, async () => {});
      read = await readComments(connect, HOURS, events);
    } finally {
      await sql.close();
    }
  });
  afterAll(async () => {
    await database?.drop();
  });

  for (const { name, day, reads = {} } of PLANTED) {
    const id = commentId(name);
    test(`${day === "never" ? "leaves out" : "reads"} ${name}`, () => {
      expect(read.filter((comment) => comment.id === id)).toMatchObject(
        day === "after" ? [reads] : []
      );
    });
  }

  test("prints the day after the release beside the day that a saved count holds", async () => {
    const shown = [
      { sessionId: "s-copy", post: "a comment with a copy, a refused copy and an edit" },
      {
        sessionId: "s-worker",
        post: "a role's mention that waited, was withdrawn, and got a Retry with no intent",
      },
    ];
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
        shown.map(({ sessionId, post }) => ({
          sessionId,
          at: `${DAY_AFTER}T11:01:00.000Z`,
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
    const lists = join(scratch, "sessions.json");
    await writeFile(lists, "[]");
    const child = Bun.spawn(
      [
        ...[process.execPath, SCRIPT, "--release-at", RELEASE_AT, "--day", DAY_AFTER],
        ...["--sessions-attached", lists, "--before", COUNT_BEFORE],
        ...["--counted-at", "2026-12-29T01:00:00.000Z"],
      ],
      {
        env: {
          ...process.env,
          PATH: `${scratch}:${process.env.PATH}`,
          [DATABASE_VARIABLE]: database.url,
        },
        stdout: "pipe",
        stderr: "pipe",
      }
    );
    const [stdout, stderr, code] = await Promise.all([
      new Response(child.stdout).text(),
      new Response(child.stderr).text(),
      child.exited,
    ]);
    expect({ code, stderr }).toEqual({ code: 0, stderr: "" });
    expect(stdout).toContain(
      `After the release: ${RELEASE_AT} to 2026-12-29T00:00:00.000Z, 5 comments sent to a session.`
    );
    expect(stdout).toContain(
      "Before the release: 2026-12-25T00:00:00.000Z to 2026-12-26T00:00:00.000Z, 3 comments sent to a session."
    );
    expect(stdout).toContain("| Shown once | 2 / 2 | 0 / 0 | 0 / 0 | 0 / 0 | 0 / 0 | 2 / 2 |");
  });
});
