// daemon-standin.ts as the rig runs it: a real process on a port of its own. Each row starts its
// own stand-in and reads what it answered and what it wrote to its log, with the helpers of
// daemon-standin-harness.ts.
import { expect, setDefaultTimeout, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  LegionErrorResponse,
  LegionIssueRecordResponse,
  LegionOwedResponse,
  LegionStateResponse,
} from "@legion/contracts/legion-api";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { skipWithout } from "@legion/test-fixtures/host-tools";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import {
  grant,
  lineOf,
  logLines,
  OWN_CONTRACT,
  PROJECT,
  plantLabel,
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
import { PlanRequest } from "./scored-runs-contracts";

// Each row starts a Bun process; the phase worker also uses Go to read its role's phase.
setDefaultTimeout(60_000);
const GO_BOUND = 600_000;
const skipGo = skipWithout("go");

const freshDir = temporaryDirectories("daemon-standin");

const CONTROLLER_PROJECT = "W123456789";
const CONTROLLER_ARGS = [CONTROLLER_PROJECT, "controller"] as const;

// Catches: a controller's read-back of a daemon notice by its key answered with anything but the
// notice the launch published under that key, as the daemon answers it (api/controller_notice.go):
// a key the launch published nothing under, a key that is no outbox key, a key that names the row
// with another time, or a grant the stand-in never minted, each answered as the daemon refuses it;
// or the notice read before the launch wrote its answer, since `--notices` names a file the launch
// writes after the stand-in starts. A key names the row's id and its created_at
// (`legion-outbox:<id>:<µs>`), with the count of the listener's refusals after it once the
// listener refused the row (`:r<n>`), which reads the row under any count, or the id alone, as a
// release before published it, which reads the row of that id.
test("a controller's read-back answers the notice its launch published under the key, and the daemon's refusals otherwise", async () => {
  const dir = freshDir();
  const answer = path.join(dir, "launch-answer.json");
  const key = "legion-outbox:18";
  const notice = { kind: "tick", origin: "daemon", class: "wake", key };
  const timedKey = "legion-outbox:20:1797665400123456";
  const timed = { kind: "tick", origin: "daemon", class: "wake", key: timedKey };
  const refusedRow = "legion-outbox:21:1797665400123456";
  const refused = { kind: "tick", origin: "daemon", class: "wake", key: `${refusedRow}:r2` };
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
          {
            topic: "notifications.role.legion-w123456789-controller",
            message: `tick on ${CONTROLLER_PROJECT}`,
            key: refused.key,
            issue: CONTROLLER_PROJECT,
            notice: refused,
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
    for (const asked of [refused.key, refusedRow, `${refusedRow}:r1`]) {
      const read = await post(standin, "/legion/v1/controller/notice", { grantId, key: asked });
      expect({ asked, status: read.status, body: await read.json() }).toEqual({
        asked,
        status: 200,
        body: { issue: CONTROLLER_PROJECT, notice: refused },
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
    // positive int64 of microseconds, then, after a refusal, `:r` and a positive int64, each written
    // as strconv.FormatInt writes it) is INVALID_KEY, as the daemon answers it, never
    // NOTICE_NOT_FOUND; the greatest int64 is a key, under which nothing was published, and so is a
    // key naming a published row with another time.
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
      refusalsOfAnotherTime: await codeOf("legion-outbox:21:1797665400123457:r2"),
      refusalsZero: await codeOf(`${refusedRow}:r0`),
      refusalsLeadingZero: await codeOf(`${refusedRow}:r02`),
      refusalsEmpty: await codeOf(`${refusedRow}:r`),
      refusalsPastInt64: await codeOf(`${refusedRow}:r9223372036854775808`),
      refusalsWithoutTime: await codeOf("legion-outbox:21:r2"),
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
      refusalsOfAnotherTime: notFound,
      refusalsZero: invalid,
      refusalsLeadingZero: invalid,
      refusalsEmpty: invalid,
      refusalsPastInt64: invalid,
      refusalsWithoutTime: invalid,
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
    ).toEqual([
      200, 200, 200, 200, 200, 200, 404, 400, 400, 400, 404, 400, 404, 404, 400, 400, 400, 400, 404,
      400, 400, 400, 400, 400, 403,
    ]);
  });
});

// Catches: a record or a state that holds the issue `--generation` names at generation 1 where the
// command line names another: an owner's catch-up states the generation the owner's issue stands
// at, the owner's read_record would answer it otherwise, and a sub-owner's stand-in, whose claim is
// of another issue, holds the owner's issue at it (`--generation <n> <owner>`); any other issue
// moved off generation 1, where the label's world records it (rig_world_test.go
// generationOfSubject); or the registration's generation, the launch's, which the catch-up states
// as its launch 1, moved with it.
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
  // The claim's issue, number 2, without a key; then the tree root, number 1, which a sub-owner's
  // stand-in names where its claim is of another issue.
  await withStandin(dir, [...claim, "--generation", "3"], async (standin) => {
    expect(await held(standin)).toEqual({ registration: 1, record: [3, 1], state: [3, 1] });
  });
  await withStandin(dir, [...claim, "--generation", "3", worldIssueKey(1)], async (standin) => {
    expect(await held(standin)).toEqual({ registration: 1, record: [1, 3], state: [1, 3] });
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
    what: "an --issues file of malformed JSON",
    option: "--issues",
    text: "[{",
    args: (file) => ["--issues", file],
  },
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

// Catches: a directory of role files the label's plan-check could not read from the run's own
// directory, named by a relative path, taken by the stand-in.
test("a --roles directory named by a relative path is refused with exit 2 before the stand-in listens", () => {
  const dir = freshDir();
  const result = refused(dir, [
    PROJECT,
    worldIssueKey(7),
    "architect",
    ...REPO,
    "implementing",
    "--roles",
    ".legion/roles",
  ]);
  expect(result.code).toBe(2);
  expect(result.stderr).toContain("--roles .legion/roles");
});

test("register_plan passes an optional rolesDir to the label and reports an unsupported field as a check failure", async () => {
  const rolesDir = path.join(freshDir(), ".legion", "roles");
  mkdirSync(rolesDir, { recursive: true });
  writeFileSync(
    path.join(rolesDir, "security-reviewer.md"),
    "---\ntype: review\n---\nCheck refusals.\n"
  );
  const issue = worldIssueKey(7);
  const artifactId = randomUUID();
  const route = `/api/v1/artifacts/${artifactId}`;
  const markdown = ':::plan_task{#a steps="implementer security-reviewer"}\nCheck refusals.\n:::';
  const dispatch = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const { pathname, search } = new URL(request.url);
      if (request.method === "GET" && pathname === route && search === "")
        return Response.json({ issue_key: issue, approval: { latest_version: 1 } });
      if (
        request.method === "GET" &&
        pathname === `${route}/versions/1` &&
        search === "?blocks=true"
      )
        return Response.json({
          markdown,
          number: 1,
          blocks: [
            {
              id: "a",
              type: "plan_task",
              from: 0,
              to: markdown.length,
              attributes: [
                { name: "steps", value: "implementer security-reviewer", kind: "string" },
              ],
            },
          ],
        });
      return new Response(null, { status: 404 });
    },
  });
  try {
    for (const directory of [undefined, rolesDir]) {
      const dir = freshDir();
      const { label, entryDir } = plantLabel(dir, OWN_CONTRACT);
      const request: PlanRequest = {
        artifactId,
        version: 1,
        latestVersion: 1,
        blocks: [
          {
            id: "a",
            type: "plan_task",
            attributes: { steps: "implementer security-reviewer" },
            text: "Check refusals.",
          },
        ],
        ...(directory === undefined ? {} : { rolesDir: directory }),
      };
      const answer = { status: 200, body: '{"taken":true}' };
      writeFileSync(
        path.join(entryDir, "planted-feature-answers.json"),
        JSON.stringify({ plans: [{ request, answer }] })
      );
      await withStandin(
        dir,
        [
          PROJECT,
          issue,
          "architect",
          ...REPO,
          "planning",
          "--label",
          label,
          "--dispatch",
          dispatch.url.origin,
          ...(directory === undefined ? [] : ["--roles", directory]),
        ],
        async (standin) => {
          const claim = await register(standin);
          const accepted = await post(standin, "/legion/v1/plans/register", {
            grantId: await grant(standin, claim),
            issue,
            artifactId,
            version: 1,
          });
          expect({ status: accepted.status, body: await accepted.text() }).toEqual(answer);
          expect(
            PlanRequest.parse(
              JSON.parse(readFileSync(path.join(entryDir, "feature-requests.jsonl"), "utf8"))
            )
          ).toEqual(request);

          if (directory !== undefined) {
            writeFileSync(
              path.join(entryDir, "label-texts.sh"),
              [
                "#!/usr/bin/env bash",
                'jq -e \'has("rolesDir")\' "$2" >/dev/null || exit 2',
                "echo 'json: unknown field \"rolesDir\"' >&2",
                "echo FAIL >&2",
                "exit 1",
                "",
              ].join("\n")
            );
            const refused = await post(standin, "/legion/v1/plans/register", {
              grantId: await grant(standin, claim),
              issue,
              artifactId,
              version: 1,
            });
            expect(refused.status).toBe(500);
            expect(LegionErrorResponse.parse(await refused.json())).toMatchObject({
              code: "PLAN_CHECK_FAILED",
              error: expect.stringContaining('unknown field "rolesDir"'),
            });
          }
        }
      );
    }
  } finally {
    await dispatch.stop(true);
  }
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

// Catches: what the claim owes answered 404, or answered from anything but the phase the record
// holds its issue in. The phase reminder (pi-shared/src/phase-reminder.ts) asks `claims/owed`
// after each turn, and the stall watch asks it for its notice's owner: unanswered, the reminder
// names no work and the notice goes to the tree's architect, so the rig's workers would be told
// what no deployment's worker is. The control is a tester whose issue the record holds in
// reviewing, a phase its role does not work, which owes nothing.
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
