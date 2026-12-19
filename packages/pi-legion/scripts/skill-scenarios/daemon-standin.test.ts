// daemon-standin.ts as the rig runs it: a real process, given a command line it must refuse
// before it listens (daemon-standin-harness.ts's refused).
import { expect, setDefaultTimeout, test } from "bun:test";
import { existsSync, writeFileSync } from "node:fs";
import path from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { PROJECT, REPO, refused } from "./daemon-standin-harness";
import { worldIssueKey } from "./rig-world";

// Each row starts a Bun process.
setDefaultTimeout(60_000);

const freshDir = temporaryDirectories("daemon-standin");

<<<<<<< b4efd9f1a9617cf0226d0c4c58657c12256af32b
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

=======
>>>>>>> 4d31ff3f99786b9b928adc09b6fd645c94a534d7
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
