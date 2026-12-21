// daemon-standin.ts as the rig runs it: a real process, given a command line it must refuse
// before it listens (daemon-standin-harness.ts's refused), or, for a controller's notice read-back,
// listening on a port of its own.
import { expect, setDefaultTimeout, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, writeFileSync } from "node:fs";
import path from "node:path";
import { LegionErrorResponse } from "@legion/contracts/legion-api";
import { useRowGuard } from "@legion/test-fixtures/deadline";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  grant,
  logLines,
  PROJECT,
  post,
  REPO,
  refused,
  registerController,
  withStandin,
} from "./daemon-standin-harness";
import { worldIssueKey } from "./rig-world";

// Each row starts a Bun process. The row that waits for the stand-in's listening line declares the
// same guard for that wait.
const ROW_GUARD_MS = 60_000;
setDefaultTimeout(ROW_GUARD_MS);

const freshDir = temporaryDirectories("daemon-standin");

const CONTROLLER_PROJECT = "W123456789";
const CONTROLLER_ARGS = [CONTROLLER_PROJECT, "controller"] as const;

// Catches: a controller's read-back of a daemon notice by its key answered with anything but the
// notice the launch published under that key, as the daemon answers it (api/controller_notice.go):
// a key the launch published nothing under, a key that is no outbox key, a key that names the row
// with another time, or a grant the stand-in never minted, each answered as the daemon refuses it;
// or the notice read before the launch wrote its answer, since `--notices` names a file the launch
// writes after the stand-in starts. A key names the row's id and its created_at
// (`legion-outbox:<id>:<µs>`), or the id alone, as a release before published it, which reads the
// row of that id.
test("a controller's read-back answers the notice its launch published under the key, and the daemon's refusals otherwise", async () => {
  useRowGuard(ROW_GUARD_MS);
  const dir = freshDir();
  const answer = path.join(dir, "launch-answer.json");
  const key = "legion-outbox:18";
  const notice = { kind: "tick", origin: "daemon", class: "wake", key };
  const timedKey = "legion-outbox:20:1797665400123456";
  const timed = { kind: "tick", origin: "daemon", class: "wake", key: timedKey };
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
          {
            topic: "notifications.role.legion-w123456789-controller",
            message: `tick on ${CONTROLLER_PROJECT}`,
            key: timedKey,
            issue: CONTROLLER_PROJECT,
            notice: timed,
          },
        ],
      })
    );
    const read = await post(standin, "/legion/v1/controller/notice", { grantId, key });
    expect({ status: read.status, body: await read.json() }).toEqual({
      status: 200,
      body: { issue: CONTROLLER_PROJECT, notice },
    });
    for (const asked of [timedKey, "legion-outbox:20"]) {
      const read = await post(standin, "/legion/v1/controller/notice", { grantId, key: asked });
      expect({ asked, status: read.status, body: await read.json() }).toEqual({
        asked,
        status: 200,
        body: { issue: CONTROLLER_PROJECT, notice: timed },
      });
    }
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
    // A key the daemon's parse refuses (record.ParseOutboxKey: a positive int64, and after it a
    // positive int64 of microseconds, each written as strconv.FormatInt writes it) is INVALID_KEY,
    // as the daemon answers it, never NOTICE_NOT_FOUND; the greatest int64 is a key, under which
    // nothing was published, and so is a key naming a published row with another time.
    const codeOf = async (asked: string) => {
      const response = await post(standin, "/legion/v1/controller/notice", { grantId, key: asked });
      return {
        status: response.status,
        code: LegionErrorResponse.parse(await response.json()).code,
      };
    };
    const invalid = { status: 400, code: "INVALID_KEY" };
    const notFound = { status: 404, code: "NOTICE_NOT_FOUND" };
    expect({
      malformed: await codeOf("outbox-18"),
      leadingZero: await codeOf("legion-outbox:018"),
      zero: await codeOf("legion-outbox:0"),
      greatestInt64: await codeOf("legion-outbox:9223372036854775807"),
      pastInt64: await codeOf("legion-outbox:9223372036854775808"),
      anotherTime: await codeOf("legion-outbox:20:1797665400123457"),
      aTimeTheOldKeyNeverHad: await codeOf("legion-outbox:18:1797665400123456"),
      timeLeadingZero: await codeOf("legion-outbox:20:01797665400123456"),
      timeZero: await codeOf("legion-outbox:20:0"),
      timeEmpty: await codeOf("legion-outbox:20:"),
      timePastInt64: await codeOf("legion-outbox:20:9223372036854775808"),
    }).toEqual({
      malformed: invalid,
      leadingZero: invalid,
      zero: invalid,
      greatestInt64: notFound,
      pastInt64: invalid,
      anotherTime: notFound,
      aTimeTheOldKeyNeverHad: notFound,
      timeLeadingZero: invalid,
      timeZero: invalid,
      timeEmpty: invalid,
      timePastInt64: invalid,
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
    ).toEqual([200, 200, 200, 404, 400, 400, 400, 404, 400, 404, 404, 400, 400, 400, 400, 403]);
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

// Catches: a generation that is no positive whole number served as the claim's issue's, which no
// daemon records.
test("a --generation that is no positive whole number is refused, naming it", () => {
  const dir = freshDir();
  for (const generation of ["0", "2.5", "three"]) {
    const result = refused(dir, [
      PROJECT,
      worldIssueKey(7),
      "architect",
      ...REPO,
      "planning",
      "--generation",
      generation,
    ]);
    expect(result.code).toBe(2);
    expect(result.stderr).toContain(`--generation ${generation} is no positive whole number`);
  }
});

// Catches: an --issues file that would make the claim's own issue stand in another phase or tree
// than the stand-in's command line gives it, which the run's worker and owner read.
test("an --issues file that gives the claim's issue another phase or tree is refused, naming both", () => {
  const dir = freshDir();
  const issuesFile = path.join(dir, "issues.json");
  writeFileSync(
    issuesFile,
    JSON.stringify([
      {
        key: worldIssueKey(7),
        tree: worldIssueKey(7),
        phase: "implementing",
        status: "in_progress",
      },
    ])
  );
  const phase = refused(dir, [
    PROJECT,
    worldIssueKey(7),
    "architect",
    ...REPO,
    "accepting",
    "--issues",
    issuesFile,
  ]);
  expect(phase.code).toBe(2);
  expect(phase.stderr).toContain("implementing");
  expect(phase.stderr).toContain("accepting");
  const tree = refused(dir, [
    PROJECT,
    worldIssueKey(7),
    "architect",
    ...REPO,
    "implementing",
    "--tree",
    worldIssueKey(1),
    "--issues",
    issuesFile,
  ]);
  expect(tree.code).toBe(2);
  expect(tree.stderr).toContain(worldIssueKey(1));
  expect(tree.stderr).toContain(worldIssueKey(7));
});

/** A file of the command line the stand-in cannot read or decode: the option that names it (or
 *  `boot token file`), the text the file holds (none: the file is missing), and the words that name
 *  it after the claim. */
const UNREADABLE: readonly {
  readonly what: string;
  readonly option: string;
  readonly text?: string;
  readonly args: (file: string) => string[];
}[] = [
  { what: "a missing --roles file", option: "--roles", args: (file) => ["--roles", file] },
  {
    what: "a --roles file of malformed JSON",
    option: "--roles",
    text: "[{",
    args: (file) => ["--roles", file],
  },
  {
    what: "a --roles file whose role has a type no step has",
    option: "--roles",
    text: JSON.stringify([
      { name: "security-reviewer", type: "audit", promptFile: "/roles/security-reviewer.md" },
    ]),
    args: (file) => ["--roles", file],
  },
  { what: "a missing --issues file", option: "--issues", args: (file) => ["--issues", file] },
  { what: "a missing --label checkout", option: "--label", args: (file) => ["--label", file] },
  {
    what: "a missing --dispatch token file",
    option: "--dispatch",
    args: (file) => ["--dispatch", "http://127.0.0.1:9", file],
  },
  { what: "a missing boot token file", option: "boot token file", args: () => [] },
];

// Catches: a file of the command line that the stand-in cannot read or decode thrown out of it
// (exit 1, a stack trace) in place of the refusal every such file gets: exit 2, naming the option
// and the file, before it listens.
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
