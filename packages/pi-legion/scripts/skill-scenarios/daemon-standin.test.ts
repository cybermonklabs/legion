import { expect, setDefaultTimeout, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  LegionErrorResponse,
  LegionIssueRecordResponse,
  LegionOwedResponse,
  LegionStateResponse,
} from "@legion/contracts/legion-api";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { skipWithout } from "@legion/test-fixtures/host-tools";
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
  SESSION,
  type Standin,
  withStandin,
} from "./daemon-standin-harness";
import { worldIssueKey } from "./rig-world";

setDefaultTimeout(60_000);
const GO_BOUND = 600_000;
const skipGo = skipWithout("go");

const freshDir = temporaryDirectories("daemon-standin");

const CONTROLLER_PROJECT = "W123456789";
const CONTROLLER_ARGS = [CONTROLLER_PROJECT, "controller"] as const;

test("a controller's read-back answers the notice its launch published under the key, and the daemon's refusals otherwise", async () => {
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

test("the record and the state hold the issue --generation names, the claim's without a key, at that generation, and every other issue at 1", async () => {
  const dir = freshDir();
  const issuesFile = path.join(dir, "issues.json");
  writeFileSync(
    issuesFile,
    JSON.stringify([
      { key: worldIssueKey(1), tree: worldIssueKey(1), phase: "implementing", status: "todo" },
      { key: worldIssueKey(2), tree: worldIssueKey(1), phase: "planning", status: "in_progress" },
    ])
  );
  const held = async (standin: Standin) => {
    const recorded = async (key: string) => {
      const answered = await fetch(`${standin.url}/legion/v1/issues/${key}/record`);
      return LegionIssueRecordResponse.parse(await answered.json()).generation;
    };
    const state = LegionStateResponse.parse(
      await (await fetch(`${standin.url}/legion/v1/state`)).json()
    );
    return {
      registration: (await register(standin)).generation,
      record: [await recorded(worldIssueKey(2)), await recorded(worldIssueKey(1))],
      state: [
        state.issues[worldIssueKey(2)]?.generation,
        state.issues[worldIssueKey(1)]?.generation,
      ],
    };
  };
  const claim = [
    PROJECT,
    worldIssueKey(2),
    "architect",
    ...REPO,
    "planning",
    "--tree",
    worldIssueKey(1),
    "--issues",
    issuesFile,
  ];
  await withStandin(dir, [...claim, "--generation", "3"], async (standin) => {
    expect(await held(standin)).toEqual({ registration: 1, record: [3, 1], state: [3, 1] });
  });
  await withStandin(dir, [...claim, "--generation", "3", worldIssueKey(1)], async (standin) => {
    expect(await held(standin)).toEqual({ registration: 1, record: [1, 3], state: [1, 3] });
  });
});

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

const UNREADABLE: readonly {
  readonly what: string;
  readonly option: string;
  readonly text?: string;
  readonly args: (file: string) => string[];
}[] = [
  {
    what: "a --roles file of malformed JSON",
    option: "--roles",
    text: "[{",
    args: (file) => ["--roles", file],
  },
  {
    what: "a missing --dispatch token file",
    option: "--dispatch",
    args: (file) => ["--dispatch", "http://127.0.0.1:9", file],
  },
  { what: "a missing boot token file", option: "boot token file", args: () => [] },
];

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

test.skipIf(skipGo)(
  "claims/owed answers that a worker owes its phase while the record holds its issue there",
  async () => {
    const owedOf = async (standin: Standin) => {
      const claim = await register(standin);
      const ask = { claimToken: claim.claimToken, sessionId: SESSION, secret: claim.secret };
      const answered = await post(standin, "/legion/v1/claims/owed", ask);
      expect(answered.status).toBe(200);
      const foreign = { ...ask, secret: fixtureSecret("other") };
      expect((await post(standin, "/legion/v1/claims/owed", foreign)).status).toBe(403);
      return LegionOwedResponse.parse(await answered.json());
    };
    await withStandin(
      freshDir(),
      [PROJECT, worldIssueKey(4), "tester", ...REPO],
      async (standin) => {
        expect(await owedOf(standin)).toEqual({
          owes: true,
          work: `the testing phase of ${worldIssueKey(4)}`,
          architect: `legion-skillsstandin-${worldIssueKey(4).toLowerCase()}-architect`,
        });
      }
    );
    await withStandin(
      freshDir(),
      [PROJECT, worldIssueKey(4), "tester", ...REPO, "reviewing"],
      async (standin) => {
        expect(await owedOf(standin)).toEqual({
          owes: false,
          work: "",
          architect: `legion-skillsstandin-${worldIssueKey(4).toLowerCase()}-architect`,
        });
      }
    );
  },
  GO_BOUND
);
