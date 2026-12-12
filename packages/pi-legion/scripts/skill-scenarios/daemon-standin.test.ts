// daemon-standin.ts as the rig runs it: a real process on a port of its own. Each row starts its
// own stand-in and reads what it answered and what it wrote to its log. register_plan's rows, with
// a stub Dispatch and a planted label entry, are daemon-standin-plan.test.ts's; what both files
// share is daemon-standin-harness.ts.
import { expect, setDefaultTimeout, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, writeFileSync } from "node:fs";
import path from "node:path";
import {
  LegionControllerNoticeResponse,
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

/** A listener that takes every publish and keeps each one's body and bearer, as `seen`. */
function publishListener(): {
  readonly url: string;
  readonly seen: { readonly body: unknown; readonly authorization: string | null }[];
  stop(): void;
} {
  const seen: { body: unknown; authorization: string | null }[] = [];
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/messages/publish") {
        return Response.json({ error: "not a publish" }, { status: 404 });
      }
      seen.push({
        body: await request.json(),
        authorization: request.headers.get("authorization"),
      });
      return Response.json({ holder: SESSION });
    },
  });
  return { url: server.url.origin, seen, stop: () => void server.stop(true) };
}

// Catches: a controller notice of the launch answer left unpublished at the controller's ready,
// published again at a later ready, published unlike the daemon's publisher (another body, a source
// session, keep or a hand-off, no bearer), a notice of no controller's published, or a read-back
// that does not answer the published notice under its key, or answers anything for a key no
// published notice has, a key that is no outbox key, or a grant it never minted.
test("a controller's first ready publishes the launch's controller notice as its daemon does, and its read-back answers it", async () => {
  const dir = freshDir();
  const listener = publishListener();
  const tokenFile = path.join(dir, "envoy-token");
  writeFileSync(tokenFile, "rig-envoy-token\n", { mode: 0o600 });
  const notice = { kind: "tick", origin: "daemon", class: "wake", key: "legion-outbox:1" };
  const tick = {
    topic: "notifications.role.legion-w123456789-controller",
    message: `tick on ${CONTROLLER_PROJECT}`,
    key: "legion-outbox:1",
    issue: CONTROLLER_PROJECT,
    notice,
  };
  const answer = path.join(dir, "launch-answer.json");
  writeFileSync(
    answer,
    JSON.stringify({
      systemPromptFile: path.join(dir, "system-prompt.md"),
      env: {},
      published: [
        { topic: "notifications.role.other", message: "an owner's", key: "outbox-9" },
        tick,
      ],
    })
  );
  try {
    await withStandin(
      dir,
      [...CONTROLLER_ARGS, "--launch-answer", answer, "--envoy", listener.url, tokenFile],
      async (standin) => {
        const claim = await registerController(standin);
        const readBack = async (key: string, grantId?: string) => {
          const response = await post(standin, "/legion/v1/controller/notice", {
            grantId: grantId ?? (await grant(standin, claim)),
            key,
          });
          return { status: response.status, body: await response.json() };
        };
        const notFound = await readBack(tick.key);
        expect([notFound.status, LegionErrorResponse.parse(notFound.body).code]).toEqual([
          404,
          "NOTICE_NOT_FOUND",
        ]);
        const ready = { sessionId: SESSION, secret: claim.secret, claimToken: claim.claimToken };
        expect((await post(standin, "/legion/v1/claims/ready", ready)).status).toBe(204);
        expect((await post(standin, "/legion/v1/claims/ready", ready)).status).toBe(204);
        expect(listener.seen).toEqual([
          {
            body: {
              topic: tick.topic,
              message: tick.message,
              payload: JSON.stringify(notice),
              dedupe_key: tick.key,
              handoff: false,
              keep: false,
            },
            authorization: "Bearer rig-envoy-token",
          },
        ]);
        const read = await readBack(tick.key);
        expect(read.status).toBe(200);
        expect(LegionControllerNoticeResponse.parse(read.body)).toEqual({
          issue: CONTROLLER_PROJECT,
          notice,
        });
        const refusals = [
          await readBack("legion-outbox:2"),
          await readBack("outbox-9"),
          await readBack(tick.key, randomUUID()),
        ].map(({ status, body }) => [status, LegionErrorResponse.parse(body).code ?? null]);
        expect(refusals).toEqual([
          [404, "NOTICE_NOT_FOUND"],
          [400, "INVALID_KEY"],
          [403, null],
        ]);
      }
    );
  } finally {
    listener.stop();
  }
});

// Catches: a controller stand-in started with launch notices and nowhere to publish them, or a
// tree's claim taking the controller's options, or an unreadable listener token, running at all.
test("the controller's notice options are refused with exit 2 apart, on a tree's claim, or with an unreadable token", () => {
  const dir = freshDir();
  const missing = path.join(dir, "missing-token");
  const rows = [
    refused(dir, [...CONTROLLER_ARGS, "--launch-answer", path.join(dir, "answer.json")]),
    refused(dir, [...CONTROLLER_ARGS, "--envoy", "http://127.0.0.1:9", missing]),
    refused(dir, [
      PROJECT,
      worldIssueKey(7),
      "architect",
      ...REPO,
      "implementing",
      "--envoy",
      "http://127.0.0.1:9",
      missing,
    ]),
    refused(dir, [
      ...CONTROLLER_ARGS,
      "--launch-answer",
      path.join(dir, "answer.json"),
      "--envoy",
      "http://127.0.0.1:9",
      missing,
    ]),
  ];
  expect(rows.map(({ code }) => code)).toEqual([2, 2, 2, 2]);
  expect(rows[0]?.stderr).toContain("--launch-answer and --envoy go together");
  expect(rows[1]?.stderr).toContain("--launch-answer and --envoy go together");
  expect(rows[2]?.stderr).toContain("--envoy is no tree claim option");
  expect(rows[3]?.stderr).toContain(`--envoy: cannot read the token file ${missing}`);
  expect(existsSync(path.join(dir, "daemon.log"))).toBe(false);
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
        // A completion that names no test record is refused, so the phase stays open.
        const completion = await post(standin, "/legion/v1/handoff/complete", {
          grantId: await grant(standin, claim),
          summary: "the tests pass",
          verdict: "pass",
        });
        expect(completion.status).toBe(400);
        expect(LegionErrorResponse.parse(await completion.json()).code).toBe(
          "HANDOFF_RECORD_REQUIRED"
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
