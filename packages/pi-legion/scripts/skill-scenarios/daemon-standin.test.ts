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
  DEFAULT_BRANCH,
  grant,
  lineOf,
  logLines,
  OWN_CONTRACT,
  PROJECT,
  plantLabel,
  post,
  REPO,
  REPOSITORY,
  refused,
  register,
  registerController,
  SESSION,
  type Standin,
  withStandin,
} from "./daemon-standin-harness";
import { WORLD_PROJECT, worldIssueKey } from "./rig-world";
import { PlanRequest } from "./scored-runs-contracts";

// Each row starts a Bun process, and the rows of a phase worker ask daemon-pane.go for the role's
// phase, which `go run` compiles: those get a bound of their own, as daemon-pane.test.ts's do.
setDefaultTimeout(60_000);
const GO_BOUND = 600_000;
const skipGo = skipWithout("go");

const freshDir = temporaryDirectories("daemon-standin");

const CONTROLLER_PROJECT = "W123456789";
const CONTROLLER_ARGS = [CONTROLLER_PROJECT, "controller"] as const;

test("a controller registers with the project's controller token and reports ready", async () => {
  const dir = freshDir();
  const { label } = plantLabel(dir, OWN_CONTRACT + 1);
  await withStandin(dir, [...CONTROLLER_ARGS, "--label", label], async (standin) => {
    const registration = await registerController(standin);
    expect(registration).toMatchObject({
      claimToken: "legion-w123456789-controller",
      role: "controller",
      generation: 1,
    });
    const ready = await post(standin, "/legion/v1/claims/ready", {
      sessionId: SESSION,
      secret: registration.secret,
      claimToken: registration.claimToken,
    });
    expect(ready.status).toBe(204);
    const health = await fetch(`${standin.url}/healthz`);
    expect(health.status).toBe(200);
    expect(health.headers.get("Legion-Daemon-Contract")).toBe(String(OWN_CONTRACT + 1));
    expect(lineOf(standin, "/legion/v1/claims/register")).toMatchObject({ status: 200 });
    expect(lineOf(standin, "/legion/v1/claims/ready")).toMatchObject({ status: 204 });
  });
});

test("a controller grant takes its session and secret, and read_state has the Dispatch key and no issues", async () => {
  await withStandin(freshDir(), CONTROLLER_ARGS, async (standin) => {
    const claim = await registerController(standin);
    const request = { sessionId: SESSION, secret: claim.secret };
    const grantId = await grant(standin, claim);
    expect(lineOf(standin, "/legion/v1/grants")).toMatchObject({
      status: 200,
      sessionId: SESSION,
      mintedGrantId: grantId,
    });
    const treeGrant = await post(standin, "/legion/v1/grants", { ...request, tree: "DEMO-1" });
    expect(treeGrant.status).toBe(400);
    const wrongSecret = await post(standin, "/legion/v1/grants", {
      ...request,
      secret: fixtureSecret("wrong"),
    });
    expect(wrongSecret.status).toBe(403);

    const response = await fetch(`${standin.url}/legion/v1/state`);
    expect(response.status).toBe(200);
    const state = LegionStateResponse.parse(await response.json());
    expect(state.daemon?.project).toBe(CONTROLLER_PROJECT);
    expect(state.issues).toEqual({});
    expect(state.admission).toMatchObject({ active: [], waiting: [], trees: [], blocked: [] });
  });
});

test("a controller route the stand-in does not serve answers 404 and is logged", async () => {
  await withStandin(freshDir(), CONTROLLER_ARGS, async (standin) => {
    const route = "/legion/v1/claims/activity";
    const response = await post(standin, route, {});
    expect(response.status).toBe(404);
    expect(lineOf(standin, route)).toMatchObject({ status: 404 });
  });
});

// Catches: a controller's read-back of a daemon notice by its key answered with anything but the
// notice the launch published under that key, as the daemon answers it (api/controller_notice.go):
// a key the launch published nothing under, a key that is no outbox key, a key that names the row
// with another time, or a grant the stand-in never minted, each answered as the daemon refuses it;
// or the notice read before the launch wrote its answer, since `--notices` names a file the launch
// writes after the stand-in starts. A key names the row's id and its created_at
// (`legion-outbox:<id>:<µs>`), or the id alone, as a release before published it, which reads the
// row of that id.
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

// Catches: a record read whose path holds a `%` that two hex digits do not follow, or escapes that
// name bytes that are no UTF-8, answered with Bun's 500 (decodeURIComponent's URIError), where the
// daemon's net/http server refuses the first 400 in plain text before any route sees it and reads
// the second as a key it holds no record of; or either left out of the log. The control: the
// claim's own issue, its key written with an escape, is its record.
// An escaped literal route segment also reaches that record, not the raw-path fallback.
test("a record read whose path net/http cannot unescape is answered 400 as net/http answers it, and logged", async () => {
  await withStandin(
    freshDir(),
    [PROJECT, worldIssueKey(7), "architect", ...REPO, "accepting"],
    async (standin) => {
      const malformed = await fetch(`${standin.url}/legion/v1/issues/%zz/record`);
      const notUtf8 = await fetch(`${standin.url}/legion/v1/issues/%ff/record`);
      const notUtf8Body = LegionErrorResponse.parse(await notUtf8.json());
      const escaped = await fetch(
        `${standin.url}/legion/v1/issues/${WORLD_PROJECT.key}%2D7/record`
      );
      const escapedRoute = await fetch(
        `${standin.url}/legion/v1/%69ssues/${worldIssueKey(7)}/record`
      );
      expect(escapedRoute.status).toBe(200);
      const slash = await fetch(`${standin.url}/legion/v1/issues/${WORLD_PROJECT.key}%2F7/record`);
      const slashBody = LegionErrorResponse.parse(await slash.json());
      expect([slash.status, slashBody.code, slashBody.error]).toEqual([
        404,
        "RECORD_NOT_FOUND",
        `The daemon has no record for ${WORLD_PROJECT.key}/7`,
      ]);
      expect([
        [malformed.status, malformed.headers.get("content-type"), await malformed.text()],
        [notUtf8.status, notUtf8Body.code, notUtf8Body.error],
        [escaped.status, LegionIssueRecordResponse.parse(await escaped.json()).key],
        [escapedRoute.status, LegionIssueRecordResponse.parse(await escapedRoute.json()).key],
      ]).toEqual([
        [400, "text/plain; charset=utf-8", "400 Bad Request"],
        [404, "RECORD_NOT_FOUND", "The daemon has no record for \ufffd"],
        [200, worldIssueKey(7)],
        [200, worldIssueKey(7)],
      ]);
      expect(lineOf(standin, "/legion/v1/issues/%zz/record")).toMatchObject({ status: 400 });
      expect(lineOf(standin, "/legion/v1/issues/%ff/record")).toMatchObject({ status: 404 });
    }
  );
});

for (const key of ["__proto__", "constructor"]) {
  test(`an inherited object member ${key} is no daemon record`, async () => {
    await withStandin(
      freshDir(),
      [PROJECT, worldIssueKey(7), "architect", ...REPO, "accepting"],
      async (standin) => {
        const response = await fetch(`${standin.url}/legion/v1/issues/${key}/record`);
        expect(response.status).toBe(404);
        expect(LegionErrorResponse.parse(await response.json()).code).toBe("RECORD_NOT_FOUND");
      }
    );
  });
}

// Catches: a sign-off or a move back answered 404, logged without the body the scorer reads
// (score.ts's acceptance clause names W from it), or a body that does not parse answered 200 or
// left out of the log.
test("a sign_off and a move back are logged with their bodies", async () => {
  const dir = freshDir();
  await withStandin(
    dir,
    [PROJECT, worldIssueKey(7), "architect", ...REPO, "accepting"],
    async (standin) => {
      const claim = await register(standin);
      const grantId = await grant(standin, claim);
      const signOff = { grantId, issue: worldIssueKey(7) };
      const signed = await post(standin, "/legion/v1/signoff", signOff);
      expect(signed.status).toBe(200);
      expect(await signed.json()).toEqual({});
      const backward = {
        grantId,
        to: "implementing",
        reason: `planted ${randomUUID()}`,
        issue: worldIssueKey(7),
      };
      const moved = await post(standin, "/legion/v1/phase/backward", backward);
      expect(moved.status).toBe(200);
      expect(await moved.json()).toEqual({});
      expect(lineOf(standin, "/legion/v1/signoff")).toMatchObject({
        status: 200,
        grantId,
        body: signOff,
      });
      expect(lineOf(standin, "/legion/v1/phase/backward")).toMatchObject({
        status: 200,
        grantId,
        body: backward,
      });

      // A body the schema refuses: a field LegionSignOffRequest does not name.
      const odd = await post(standin, "/legion/v1/signoff", { ...signOff, extra: "x" });
      expect(odd.status).toBe(400);
      expect(LegionErrorResponse.parse(await odd.json()).error).toContain("LegionSignOffRequest");
      const signOffLines = logLines(standin).filter((line) => line.path === "/legion/v1/signoff");
      expect(signOffLines.map((line) => line.status)).toEqual([200, 400]);
    }
  );
});

// Catches: an activity report answered 404 (the rig's end of a run waits on it), its log line
// without the report's backgroundWork and phase.nextReminderAt, or a line that keeps the claim
// token, the session id or the secret in its body.
test("an activity report is answered and logged with its backgroundWork", async () => {
  const dir = freshDir();
  await withStandin(
    dir,
    [PROJECT, worldIssueKey(7), "architect", ...REPO, "admitted"],
    async (standin) => {
      const claim = await register(standin);
      const activity = {
        at: new Date().toISOString(),
        backgroundWork: { running: true, kinds: ["async-job"] },
        phase: { nextReminderAt: "2026-11-24T12:05:00Z" },
      };
      const report = {
        claimToken: claim.claimToken,
        sessionId: SESSION,
        secret: claim.secret,
        activity,
      };
      const answered = await post(standin, "/legion/v1/claims/activity", report);
      expect(answered.status).toBe(204);
      expect(await answered.text()).toBe("");

      const line = lineOf(standin, "/legion/v1/claims/activity");
      expect(line.status).toBe(204);
      expect(line.body).toEqual(activity);
      expect(JSON.stringify(line.body)).not.toContain(claim.secret);
      expect(JSON.stringify(line.body)).not.toContain(claim.claimToken);
      expect(JSON.stringify(line.body)).not.toContain(SESSION);

      // Another session's secret is refused, and a report without its activity does not parse.
      const foreign = await post(standin, "/legion/v1/claims/activity", {
        ...report,
        secret: fixtureSecret("other"),
      });
      expect(foreign.status).toBe(403);
      const { activity: _, ...bare } = report;
      const empty = await post(standin, "/legion/v1/claims/activity", bare);
      expect(empty.status).toBe(400);
      expect(LegionErrorResponse.parse(await empty.json()).error).toContain(
        "LegionActivityRequest"
      );
    }
  );
});

// Catches: a header that states the rig's own plugin's contract when the run's label is another
// checkout, which is the contract the label's plugin speaks and `read_build` reads.
test("the health header states the label's contract, not the rig's", async () => {
  const dir = freshDir();
  const contract = OWN_CONTRACT + 7;
  const { label } = plantLabel(dir, contract);
  await withStandin(
    dir,
    [PROJECT, worldIssueKey(7), "architect", ...REPO, "admitted", "--label", label],
    async (standin) => {
      const health = await fetch(`${standin.url}/healthz`);
      expect(health.status).toBe(200);
      expect(health.headers.get("Legion-Daemon-Contract")).toBe(String(contract));
      expect(health.headers.get("Legion-Daemon-Contract")).not.toBe(String(OWN_CONTRACT));
      expect(await health.json()).toEqual({ status: "ok", project: PROJECT });
    }
  );
});

// Catches: a header that reads a label's contract from its manifest alone, which a checkout's
// manifest leaves out from the daemon API contract cutover on, where the label's plugin speaks the
// frozen list's greatest number plus its checkout's count of entry fixtures.
test("the health header states the contract a label's checkout counts when its manifest states none", async () => {
  const dir = freshDir();
  const last = OWN_CONTRACT + 20;
  const { label } = plantLabel(dir, { released: [last - 3, last], entries: 4 });
  await withStandin(
    dir,
    [PROJECT, worldIssueKey(7), "architect", ...REPO, "admitted", "--label", label],
    async (standin) => {
      const health = await fetch(`${standin.url}/healthz`);
      expect(health.status).toBe(200);
      expect(health.headers.get("Legion-Daemon-Contract")).toBe(String(last + 4));
    }
  );
});

// Catches: a state that holds the claim's issue alone, gives an issue its own key as its tree when
// the world names another, records an issue the world holds in no phase, which a daemon never
// records, or puts an issue on another repository or default branch than the command line names.
test("the state lists the world's issues with their tree", async () => {
  const dir = freshDir();
  const issuesFile = path.join(dir, "issues.json");
  writeFileSync(
    issuesFile,
    JSON.stringify([
      {
        key: worldIssueKey(1),
        tree: worldIssueKey(1),
        phase: "implementing",
        status: "in_progress",
      },
      {
        key: worldIssueKey(2),
        tree: worldIssueKey(1),
        phase: "implementing",
        status: "in_progress",
      },
      { key: worldIssueKey(3), tree: worldIssueKey(1), phase: null, status: "backlog" },
    ])
  );
  await withStandin(
    dir,
    [
      PROJECT,
      worldIssueKey(2),
      "architect",
      ...REPO,
      "implementing",
      "--tree",
      worldIssueKey(1),
      "--issues",
      issuesFile,
    ],
    async (standin) => {
      const claim = await register(standin);
      expect(claim.tree).toBe(worldIssueKey(1));
      const answered = await fetch(`${standin.url}/legion/v1/state`);
      expect(answered.status).toBe(200);
      const state = LegionStateResponse.parse(await answered.json());
      const { issues } = state;
      expect(Object.keys(issues).sort()).toEqual([worldIssueKey(1), worldIssueKey(2)]);
      for (const key of [worldIssueKey(1), worldIssueKey(2)]) {
        expect(issues[key]).toMatchObject({
          key,
          tree: worldIssueKey(1),
          phase: "implementing",
          repo: REPOSITORY,
          defaultBranch: DEFAULT_BRANCH,
        });
      }
      expect(state.admission?.trees).toEqual([worldIssueKey(1)]);
      const unrecorded = await fetch(`${standin.url}/legion/v1/issues/${worldIssueKey(3)}/record`);
      expect(unrecorded.status).toBe(404);
    }
  );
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
  { what: "a missing --issues file", option: "--issues", args: (file) => ["--issues", file] },
  {
    what: "an --issues file of malformed JSON",
    option: "--issues",
    text: "[{",
    args: (file) => ["--issues", file],
  },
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

// Catches: a record route that answers the claim's issue in another phase than the one its role
// works, or moves it, so a worker's `read_record` reads its phase as another while it is open, and
// `claims/owed`, which the phase reminder asks and the stand-in answers from that phase, says its
// work is done.
test.skipIf(skipGo)(
  "issues/<key>/record keeps the worker's phase while it is open",
  async () => {
    const dir = freshDir();
    const issuesFile = path.join(dir, "issues.json");
    writeFileSync(
      issuesFile,
      JSON.stringify([
        { key: worldIssueKey(4), tree: worldIssueKey(4), phase: "testing", status: "in_progress" },
        {
          key: worldIssueKey(9),
          tree: worldIssueKey(9),
          phase: "implementing",
          status: "in_progress",
        },
      ])
    );
    await withStandin(
      dir,
      [PROJECT, worldIssueKey(4), "tester", ...REPO, "--issues", issuesFile],
      async (standin) => {
        const phaseNow = async (): Promise<string> => {
          const answered = await fetch(
            `${standin.url}/legion/v1/issues/${worldIssueKey(4)}/record`
          );
          expect(answered.status).toBe(200);
          return LegionIssueRecordResponse.parse(await answered.json()).phase;
        };
        expect(await phaseNow()).toBe("testing");

        const claim = await register(standin);
        const report = {
          claimToken: claim.claimToken,
          sessionId: SESSION,
          secret: claim.secret,
          activity: {
            at: new Date().toISOString(),
            backgroundWork: { running: false, kinds: [] },
            phase: { nextReminderAt: "2026-11-24T12:05:00Z" },
          },
        };
        expect((await post(standin, "/legion/v1/claims/activity", report)).status).toBe(204);
        // A completion that carries no test handoff report is refused, so the phase stays open.
        const completion = await post(standin, "/legion/v1/handoff/complete", {
          grantId: await grant(standin, claim),
          summary: "the tests pass",
          verdict: "pass",
        });
        expect(completion.status).toBe(400);
        expect(LegionErrorResponse.parse(await completion.json()).code).toBe(
          "HANDOFF_REPORT_REQUIRED"
        );
        expect(await phaseNow()).toBe("testing");
      }
    );
  },
  GO_BOUND
);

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

// Catches: a change that breaks rig.sh's tester call (run_tester_proof: eight arguments, the
// world's repository and default branch last, and no option), which serves a tester's one issue in
// its own tree, on that repository and branch, with the rig's own contract; and a call that leaves
// out the repository and branch served, where the stand-in must refuse it.
test.skipIf(skipGo)(
  "rig.sh's eight-argument tester call serves a tester's claim on its repository, with the rig's own contract",
  async () => {
    const dir = freshDir();
    const short = refused(freshDir(), [PROJECT, worldIssueKey(5), "tester"]);
    expect(short.code).toBe(2);
    expect(short.stderr).toContain("<repository> <default branch>");
    await withStandin(dir, [PROJECT, worldIssueKey(5), "tester", ...REPO], async (standin) => {
      const claim = await register(standin);
      expect(claim).toMatchObject({ tree: worldIssueKey(5), issue: worldIssueKey(5) });
      const state = LegionStateResponse.parse(
        await (await fetch(`${standin.url}/legion/v1/state`)).json()
      );
      expect(Object.keys(state.issues)).toEqual([worldIssueKey(5)]);
      expect(state.issues[worldIssueKey(5)]).toMatchObject({
        tree: worldIssueKey(5),
        phase: "testing",
        repo: REPOSITORY,
        defaultBranch: DEFAULT_BRANCH,
      });
      const health = await fetch(`${standin.url}/healthz`);
      expect(health.headers.get("Legion-Daemon-Contract")).toBe(String(OWN_CONTRACT));
      expect(existsSync(standin.log)).toBe(true);
    });
  },
  GO_BOUND
);
