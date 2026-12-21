// daemon-standin.ts as the rig runs it: a real process on a port of its own. Each row starts its
// own stand-in and reads what it answered and what it wrote to its log. register_plan's rows, with
// a stub Dispatch and a planted label entry, are daemon-standin-plan.test.ts's; what both files
// share is daemon-standin-harness.ts.
import { expect, setDefaultTimeout, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, writeFileSync } from "node:fs";
import path from "node:path";
import { LegionErrorResponse } from "@legion/contracts/legion-api";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  grant,
  lineOf,
  logLines,
  PROJECT,
  post,
  REPO,
  refused,
  register,
  registerController,
  withStandin,
} from "./daemon-standin-harness";
import { worldIssueKey } from "./rig-world";

// Each row starts a Bun process.
setDefaultTimeout(60_000);

const freshDir = temporaryDirectories("daemon-standin");

const CONTROLLER_PROJECT = "W123456789";
const CONTROLLER_ARGS = [CONTROLLER_PROJECT, "controller"] as const;

// Catches: a controller's read-back of a daemon notice by its key answered with anything but the
// notice the launch published under that key, as the daemon answers it (api/controller_notice.go):
// a key the launch published nothing under, a key that is no outbox key, or a grant the stand-in
// never minted, each answered as the daemon refuses it; or the notice read before the launch
// wrote its answer, since `--notices` names a file the launch writes after the stand-in starts.
test("a controller's read-back answers the notice its launch published under the key, and the daemon's refusals otherwise", async () => {
  const dir = freshDir();
  const answer = path.join(dir, "launch-answer.json");
  const key = "legion-outbox:18";
  const notice = { kind: "tick", origin: "daemon", class: "wake", key };
  await withStandin(dir, [...CONTROLLER_ARGS, "--notices", answer], async (standin) => {
    const claim = await registerController(standin);
    const grantId = await grant(standin, claim);
    writeFileSync(
      answer,
      JSON.stringify({
        systemPromptFile: path.join(dir, "system.md"),
        env: {},
        published: [
          {
            topic: "notifications.role.legion-w123456789-controller",
            message: `tick on ${CONTROLLER_PROJECT}`,
            key,
            issue: CONTROLLER_PROJECT,
            notice,
          },
        ],
      })
    );
    const read = await post(standin, "/legion/v1/controller/notice", { grantId, key });
    expect({ status: read.status, body: await read.json() }).toEqual({
      status: 200,
      body: { issue: CONTROLLER_PROJECT, notice },
    });
    const other = await post(standin, "/legion/v1/controller/notice", {
      grantId,
      key: "legion-outbox:19",
    });
    expect({
      status: other.status,
      code: LegionErrorResponse.parse(await other.json()).code,
    }).toEqual({
      status: 404,
      code: "NOTICE_NOT_FOUND",
    });
    // A key the daemon's parse refuses (record.ParseOutboxKey: a positive int64, written as
    // strconv.FormatInt writes it) is INVALID_KEY, as the daemon answers it, never
    // NOTICE_NOT_FOUND; the greatest int64 is a key, under which nothing was published.
    const codeOf = async (asked: string) => {
      const response = await post(standin, "/legion/v1/controller/notice", { grantId, key: asked });
      return {
        status: response.status,
        code: LegionErrorResponse.parse(await response.json()).code,
      };
    };
    const invalid = { status: 400, code: "INVALID_KEY" };
    expect({
      malformed: await codeOf("outbox-18"),
      leadingZero: await codeOf("legion-outbox:018"),
      zero: await codeOf("legion-outbox:0"),
      greatestInt64: await codeOf("legion-outbox:9223372036854775807"),
      pastInt64: await codeOf("legion-outbox:9223372036854775808"),
    }).toEqual({
      malformed: invalid,
      leadingZero: invalid,
      zero: invalid,
      greatestInt64: { status: 404, code: "NOTICE_NOT_FOUND" },
      pastInt64: invalid,
    });
    const unminted = await post(standin, "/legion/v1/controller/notice", {
      grantId: randomUUID(),
      key,
    });
    expect(unminted.status).toBe(403);
    expect(
      logLines(standin)
        .filter((line) => line.path === "/legion/v1/controller/notice")
        .map((line) => line.status)
    ).toEqual([200, 404, 400, 400, 400, 404, 400, 403]);
  });
});

// Catches: a `--generation` whose key names an issue the stand-in records nothing of, served as a
// stand-in that states that generation nowhere: the rig would read the owner's issue at 1 and see
// no refusal.
test("a --generation that names an issue the stand-in records nothing of is refused, naming it", () => {
  const dir = freshDir();
  const issuesFile = path.join(dir, "issues.json");
  writeFileSync(
    issuesFile,
    JSON.stringify([
      { key: worldIssueKey(1), tree: worldIssueKey(1), phase: "implementing", status: "todo" },
      { key: worldIssueKey(3), tree: worldIssueKey(1), phase: null, status: "backlog" },
    ])
  );
  for (const key of [worldIssueKey(3), worldIssueKey(9)]) {
    const result = refused(dir, [
      PROJECT,
      worldIssueKey(2),
      "architect",
      ...REPO,
      "planning",
      "--tree",
      worldIssueKey(1),
      "--issues",
      issuesFile,
      "--generation",
      "3",
      key,
    ]);
    expect({ key, code: result.code }).toEqual({ key, code: 2 });
    expect(result.stderr).toContain(
      `--generation 3 ${key}: this stand-in records nothing of ${key}, so no record of it states that generation`
    );
  }
});

/** A command-line file the stand-in cannot read or decode. */
const UNREADABLE: readonly {
  readonly what: string;
  readonly option: string;
  readonly text?: string;
  readonly args: (file: string) => string[];
}[] = [
  {
    what: "a missing --dispatch token file",
    option: "--dispatch",
    args: (file) => ["--dispatch", "http://127.0.0.1:9", file],
  },
  { what: "a missing boot token file", option: "boot token file", args: () => [] },
];

// The stand-in refuses an unreadable or malformed file before it listens.
for (const row of UNREADABLE)
  test(`${row.what} is refused with exit 2 before the stand-in listens, naming "${row.option}" and the file`, () => {
    const dir = freshDir();
    const file = path.join(dir, "input");
    if (row.text !== undefined) writeFileSync(file, row.text);
    const result = refused(
      dir,
      [PROJECT, worldIssueKey(7), "architect", ...REPO, "implementing", ...row.args(file)],
      row.option === "boot token file" ? file : undefined
    );
    expect(result.code).toBe(2);
    expect(result.stderr).toContain(row.option);
    expect(result.stderr).toContain(file);
    expect(existsSync(path.join(dir, "daemon.log"))).toBe(false);
  });

// Catches: tasks/stop, release_children (its route is POST /legion/v1/waves/release) or
// gates/register answered 404, answered with something other than {}, or logged without its body,
// a refused one included.
test("tasks/stop, release_children's waves/release and gates/register answer {} with a 200 and log the body", async () => {
  const dir = freshDir();
  await withStandin(
    dir,
    [PROJECT, worldIssueKey(7), "architect", ...REPO, "admitted"],
    async (standin) => {
      const claim = await register(standin);
      const grantId = await grant(standin, claim);
      const bodies = {
        "/legion/v1/tasks/stop": { grantId, issue: worldIssueKey(8), task: "rig-task" },
        "/legion/v1/waves/release": { grantId, issues: [worldIssueKey(8)] },
        "/legion/v1/gates/register": {
          grantId,
          issue: worldIssueKey(7),
          artifactId: randomUUID(),
          version: 2,
          step: "spec",
        },
      };
      for (const [route, body] of Object.entries(bodies)) {
        const response = await post(standin, route, body);
        expect(response.status).toBe(200);
        expect(await response.json()).toEqual({});
        expect(lineOf(standin, route)).toMatchObject({ status: 200, grantId, body });
      }

      // A grant the stand-in never minted is refused, and its line still keeps the body.
      const unknown = { grantId: randomUUID(), issue: worldIssueKey(8), task: "rig-task" };
      expect((await post(standin, "/legion/v1/tasks/stop", unknown)).status).toBe(403);
      expect(
        logLines(standin)
          .filter((line) => line.path === "/legion/v1/tasks/stop")
          .at(-1)
      ).toMatchObject({ status: 403, body: unknown });
    }
  );
});
