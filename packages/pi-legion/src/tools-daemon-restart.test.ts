import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import net from "node:net";
import path from "node:path";
import type { LegionRole } from "@legion/contracts";
import { bearerCredential } from "@legion/envoy-client/bearer";
import { DispatchClient } from "@legion/envoy-client/dispatch-http";
import { createLegionDaemonClient, type LegionDaemonClient } from "@legion/pi-shared/daemon-client";
import { captureHandoffReport, type HandoffReporter } from "@legion/pi-shared/handoff-record";
import type { PiApi, RegisteredTool, SessionContext } from "@legion/pi-shared/pi-types";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { refusingOrigin } from "@legion/test-fixtures/refused-port";
import { z } from "zod";
import { contextShown, ownerStepEntry } from "../test/owner-step-cards";
import { createLegionTool } from "./tools";

/** A contract the test's client states on every request. */
const CONTRACT = 60;

/** A response the daemon's own golden test wrote (`packages/daemon/internal/api`). */
function daemonFixture(name: string): string {
  return readFileSync(
    path.resolve(import.meta.dir, "../../contracts/fixtures/daemon-api", name),
    "utf8"
  );
}

const pi = {
  zod: z,
  sendMessage: () => undefined,
  appendEntry: () => undefined,
  getActiveTools: () => [],
  setActiveTools: async () => undefined,
  on: () => undefined,
  registerTool: () => undefined,
  registerCommand: () => undefined,
  registerMessageRenderer: () => undefined,
} as unknown as PiApi;

const context: SessionContext = {
  cwd: "/workspace",
  hasUI: true,
  setInterval: () => undefined,
  setTimeout: () => undefined,
  sessionManager: {
    getSessionId: () => "ses_208",
    getSessionFile: () => "/sessions/208.jsonl",
    ensureOnDisk: async () => undefined,
    getEntries: () => [],
  },
  ui: { notify: () => undefined },
};

const COMMIT = "210d53a9d1b109df97fbb5dd5041d659dbab1323";
const HANDOFF_ID = "0f6d2c1e-7a3b-4e59-9c8d-2b1a6e4f3d70";
/** The claim's registration secret: random, as the daemon's is, since the pane holds it. */
const CLAIM_SECRET = fixtureSecret("claim");
/** The daemon's HANDOFF_NOT_NEW answer to the implementer naming its previous phase's record. */
const NOT_NEW = `the implementer named handoff record ${HANDOFF_ID} for its previous phase of LEGION-208; write this phase's handoff with \`dispatch handoff-write --issue LEGION-208 --phase implement --body-file <file>\` before completing`;
const stops: Array<() => void> = [];
afterEach(() => {
  for (const stop of stops.splice(0)) stop();
});

/** The daemon after its restart: it answers each route from the golden fixtures, or `refuse`'s
 * status and body for the route it names, and records the path of every request it answered. */
function liveDaemon(refuse?: { path: string; status: number; body: object }) {
  const answered: string[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      const route = new URL(request.url).pathname;
      answered.push(route);
      if (refuse !== undefined && route === refuse.path) {
        return Response.json(refuse.body, { status: refuse.status });
      }
      const fixture = {
        "/legion/v1/state": "state.json",
        "/legion/v1/issues/LEGION-208/record": "issue-record.json",
        "/legion/v1/grants": "grant.json",
        "/legion/v1/handoff/complete": "handoff-complete.json",
        "/legion/v1/signoff": "signoff.json",
        "/legion/v1/gates/register": "gate-register.json",
        "/legion/v1/plans/register": "plan-register.json",
        "/legion/v1/tasks/stop": "task-stop.json",
      }[route];
      if (fixture === undefined) return new Response("no route", { status: 404 });
      return new Response(daemonFixture(fixture), {
        headers: { "Content-Type": "application/json" },
      });
    },
  });
  stops.push(() => server.stop(true));
  return { url: `http://127.0.0.1:${server.port}`, answered };
}

/** A listener that accepts each connection and closes it once the request arrives, before any
 * response: the daemon going down mid-request. */
async function closingOrigin(): Promise<string> {
  const server = net.createServer((socket) => {
    socket.on("data", () => socket.destroy());
  });
  const listening = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", listening.resolve);
  await listening.promise;
  stops.push(() => server.close());
  const address = server.address();
  if (address === null || typeof address === "string") throw new Error("no TCP address");
  return `http://127.0.0.1:${address.port}`;
}

/** The real daemon client over a fetch that sends its first `outage` requests to `down` (each
 * failing there with the real fetch error) and every later one to the live daemon. A row whose
 * daemon is restarting passes `refusingOrigin()` as `down`: a port the row holds bound and never
 * listens on, so a connection to it is refused, as it is while a daemon restarts, and no other
 * process can bind it and answer in the daemon's place. */
function restartingClient(live: string, down: string, outage: number) {
  let sent = 0;
  const fetchFn = ((input: string | URL | Request, init?: RequestInit) => {
    sent += 1;
    const url = String(input);
    return fetch(sent <= outage ? url.replace(live, down) : url, init);
  }) as typeof fetch;
  return createLegionDaemonClient(live, { pluginContract: CONTRACT, fetch: fetchFn });
}

/** A virtual clock: each wait is recorded and moves time on at once. */
function virtualClock() {
  let time = 0;
  const waits: number[] = [];
  return {
    waits,
    now: () => time,
    sleep: async (ms: number) => {
      waits.push(ms);
      time += ms;
    },
  };
}

function toolFor(
  role: LegionRole,
  client: LegionDaemonClient,
  clock: { readonly now: () => number; readonly sleep: (ms: number) => Promise<void> },
  tree = role === "architect" ? "LEGION-207" : "LEGION-208",
  handoffReport: HandoffReporter = async () => async () => ({
    handoffId: HANDOFF_ID,
    handoffVersion: 1,
    commit: COMMIT,
  })
) {
  return createLegionTool({
    pi,
    daemon: () => client,
    session: () => ({
      kind: role === "architect" ? "architect" : "phase-worker",
      role,
      sessionID: "ses_208",
      tree,
      issue: "LEGION-208",
      secret: CLAIM_SECRET,
      claimToken: `legion-omp-legion-208-${role}`,
      generation: 1,
    }),
    controllerGrant: async () => {
      throw new Error("no controller grant expected");
    },
    onUpdateAnswered: () => undefined,
    handoffReport,
    branchHead: async () => "",
    dispatch: async () => {
      throw new Error("no Dispatch read expected");
    },
    restartClock: { now: clock.now, sleep: clock.sleep },
  });
}

/** Runs one tool call, collecting each partial result the tool sends the agent. */
async function run(tool: RegisteredTool, parameters: Record<string, unknown>) {
  const updates: string[] = [];
  const onUpdate = (partial: { content: Array<{ text: string }> }) => {
    updates.push(partial.content.map((block) => block.text).join(""));
  };
  const result = await tool.execute("", parameters, undefined, onUpdate, context);
  return { result, updates };
}

test("handoff_complete waits out a daemon that refuses connections while it restarts, and tells the agent once", async () => {
  const live = liveDaemon();
  const clock = virtualClock();
  const tool = toolFor("implementer", restartingClient(live.url, refusingOrigin(), 4), clock);

  const { result, updates } = await run(tool, { op: "handoff_complete", summary: "Done." });

  expect(result.isError).toBeUndefined();
  expect(result.details).toEqual(JSON.parse(daemonFixture("handoff-complete.json")));
  expect(live.answered).toEqual([
    "/legion/v1/issues/LEGION-208/record",
    "/legion/v1/grants",
    "/legion/v1/handoff/complete",
  ]);
  expect(clock.waits).toEqual([500, 1000, 2000, 4000]);
  expect(updates).toHaveLength(1);
  expect(updates[0]).toContain("The Legion daemon is unreachable, most likely restarting");
  expect(updates[0]).toContain("handoff_complete is being retried for up to 10 minutes");
});

test("handoff_complete retries a connection the daemon closed before answering, and passes on the repeat's refusal marked as possibly following an applied attempt", async () => {
  // The first attempt's three requests are closed unanswered, so the completion may have landed;
  // the daemon answers the repeat ALREADY_RECORDED, which it also answers when that attempt was
  // refused, so the tool claims no success.
  const detail = `the implementer completion of phase implementing (round 0) naming handoff record ${HANDOFF_ID} (implement version 1) was already received; this call changed nothing`;
  const live = liveDaemon({
    path: "/legion/v1/handoff/complete",
    status: 409,
    body: { error: detail, code: "HANDOFF_ALREADY_RECORDED" },
  });
  const clock = virtualClock();
  const tool = toolFor("implementer", restartingClient(live.url, await closingOrigin(), 3), clock);

  const { result, updates } = await run(tool, { op: "handoff_complete", summary: "Done." });

  expect(result.isError).toBe(true);
  expect(result.content[0]).toEqual({
    type: "text",
    text: `POST /legion/v1/handoff/complete failed with 409 HANDOFF_ALREADY_RECORDED: ${detail} (an earlier attempt of handoff_complete lost its connection before the daemon answered, and may have been applied: read_record of your own issue says whether it landed)`,
  });
  expect(live.answered.filter((route) => route === "/legion/v1/handoff/complete")).toHaveLength(1);
  expect(updates).toHaveLength(1);
  expect(clock.waits).toEqual([500, 1000, 2000]);
});

test("a 409 after refused connections only is passed on unmarked, since a refused request was never sent", async () => {
  const detail = NOT_NEW;
  const live = liveDaemon({
    path: "/legion/v1/handoff/complete",
    status: 409,
    body: { error: detail, code: "HANDOFF_NOT_NEW" },
  });
  const clock = virtualClock();
  const tool = toolFor("implementer", restartingClient(live.url, refusingOrigin(), 2), clock);

  const { result } = await run(tool, { op: "handoff_complete", summary: "Done." });

  expect(result.content[0]).toEqual({
    type: "text",
    text: `POST /legion/v1/handoff/complete failed with 409 HANDOFF_NOT_NEW: ${detail}`,
  });
  expect(live.answered.filter((route) => route === "/legion/v1/handoff/complete")).toHaveLength(1);
  expect(clock.waits).toEqual([500, 1000]);
});

test("the daemon's own 502 or 503, which carries its code, is its answer and is not retried", async () => {
  const live = liveDaemon({
    path: "/legion/v1/signoff",
    status: 503,
    body: { error: "the daemon could not reach GitHub", code: "GITHUB_READ_FAILED" },
  });
  const clock = virtualClock();
  const tool = toolFor("architect", restartingClient(live.url, refusingOrigin(), 0), clock);

  const { result, updates } = await run(tool, { op: "sign_off", issue: "LEGION-208" });

  expect(result.isError).toBe(true);
  expect(live.answered).toEqual(["/legion/v1/grants", "/legion/v1/signoff"]);
  expect(clock.waits).toEqual([]);
  expect(updates).toEqual([]);
});

test("register_gate waits out a restarting daemon", async () => {
  const live = liveDaemon();
  const clock = virtualClock();
  const client = restartingClient(live.url, refusingOrigin(), 2);
  const tool = toolFor("architect", client, clock, "LEGION-208");

  const { result, updates } = await run(tool, {
    op: "register_gate",
    issue: "LEGION-208",
    artifactId: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093",
    version: 1,
  });

  expect(result).toEqual({ content: [{ type: "text", text: "{}" }], details: {} });
  expect(live.answered).toEqual(["/legion/v1/grants", "/legion/v1/gates/register"]);
  expect(clock.waits).toEqual([500, 1000]);
  expect(updates).toHaveLength(1);
});

// The owner's plan (contract 219): the daemon answers a registration it applied, given again, as
// taken while that version is in force, and a stop of a task already stopped changes nothing, so
// each waits out a restart.
test("register_plan and stop_task wait out a restarting daemon", async () => {
  const plan = "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11";
  for (const [parameters, route, answer] of [
    [
      { op: "register_plan", issue: "LEGION-209", artifactId: plan, version: 4 },
      "/legion/v1/plans/register",
      daemonFixture("plan-register.json"),
    ],
    [
      { op: "stop_task", issue: "LEGION-209", task: "a" },
      "/legion/v1/tasks/stop",
      daemonFixture("task-stop.json"),
    ],
  ] as const) {
    const live = liveDaemon();
    const clock = virtualClock();
    const client = restartingClient(live.url, refusingOrigin(), 2);
    const tool = toolFor("architect", client, clock, "LEGION-208");

    const { result, updates } = await run(tool, parameters);

    const details = JSON.parse(answer);
    expect(result).toEqual({ content: [{ type: "text", text: JSON.stringify(details) }], details });
    expect(live.answered).toEqual(["/legion/v1/grants", route]);
    expect(clock.waits).toEqual([500, 1000]);
    expect(updates).toHaveLength(1);
  }
});

test("an aborted call stops waiting and sends nothing more, even with the daemon back up", async () => {
  // Three attempts are refused; the daemon is back for the fourth, and the agent aborts during
  // the third wait, so the cancelled sign_off must never reach it.
  const live = liveDaemon();
  const clock = virtualClock();
  const abort = new AbortController();
  const tool = toolFor("architect", restartingClient(live.url, refusingOrigin(), 3), {
    now: clock.now,
    sleep: async (ms) => {
      await clock.sleep(ms);
      if (clock.waits.length === 3) abort.abort();
    },
  });

  const result = await tool.execute(
    "",
    { op: "sign_off", issue: "LEGION-208" },
    abort.signal,
    undefined,
    context
  );

  expect(result.isError).toBe(true);
  const [block] = result.content;
  expect(block?.type === "text" ? block.text : "").toBe(
    "sign_off: the Legion daemon was unreachable (ECONNREFUSED: Unable to connect. Is the computer able to access the url?) and the call was aborted; call it again once the daemon is back"
  );
  expect(clock.waits).toEqual([500, 1000, 2000]);
  expect(live.answered).toEqual([]);
});

test("a 409 from the daemon is its answer and is never retried", async () => {
  const live = liveDaemon({
    path: "/legion/v1/handoff/complete",
    status: 409,
    body: { error: NOT_NEW, code: "HANDOFF_NOT_NEW" },
  });
  const clock = virtualClock();
  const tool = toolFor("implementer", restartingClient(live.url, refusingOrigin(), 0), clock);

  const { result, updates } = await run(tool, { op: "handoff_complete", summary: "Done." });

  expect(result.isError).toBe(true);
  expect(result.content).toEqual([
    {
      type: "text",
      text: `POST /legion/v1/handoff/complete failed with 409 HANDOFF_NOT_NEW: ${NOT_NEW}`,
    },
  ]);
  expect(live.answered.filter((route) => route === "/legion/v1/handoff/complete")).toHaveLength(1);
  expect(clock.waits).toEqual([]);
  expect(updates).toEqual([]);
});

test("sign_off waits out a restarting daemon with a fresh grant on each attempt, and a 409 is not retried", async () => {
  const live = liveDaemon();
  const clock = virtualClock();
  const tool = toolFor("architect", restartingClient(live.url, refusingOrigin(), 2), clock);

  const { result, updates } = await run(tool, { op: "sign_off", issue: "LEGION-208" });

  expect(result).toEqual({ content: [{ type: "text", text: "{}" }], details: {} });
  expect(live.answered).toEqual(["/legion/v1/grants", "/legion/v1/signoff"]);
  expect(clock.waits).toEqual([500, 1000]);
  expect(updates).toHaveLength(1);
  expect(updates[0]).toContain("sign_off is being retried");

  const refusing = liveDaemon({
    path: "/legion/v1/signoff",
    status: 409,
    body: {
      error: "LEGION-208 is in phase reviewing, not accepting; this sign-off changed nothing",
      code: "SIGNOFF_OUTSIDE_ACCEPTING",
    },
  });
  const quiet = virtualClock();
  const refused = await run(
    toolFor("architect", restartingClient(refusing.url, refusingOrigin(), 0), quiet),
    { op: "sign_off", issue: "LEGION-208" }
  );
  expect(refused.result.isError).toBe(true);
  expect(refused.result.content[0]).toMatchObject({
    text: expect.stringContaining("409 SIGNOFF_OUTSIDE_ACCEPTING"),
  });
  expect(refusing.answered.filter((route) => route === "/legion/v1/signoff")).toHaveLength(1);
  expect(quiet.waits).toEqual([]);
});

test("a 503 from a proxy in front of the daemon is retried like a refused connection", async () => {
  let unavailable = 2;
  const answered: string[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      const route = new URL(request.url).pathname;
      answered.push(route);
      if (unavailable > 0) {
        unavailable -= 1;
        return new Response("<html>503 Service Unavailable</html>", { status: 503 });
      }
      return new Response(
        daemonFixture(route === "/legion/v1/grants" ? "grant.json" : "signoff.json")
      );
    },
  });
  stops.push(() => server.stop(true));
  const clock = virtualClock();
  const tool = toolFor(
    "architect",
    createLegionDaemonClient(`http://127.0.0.1:${server.port}`, { pluginContract: CONTRACT }),
    clock
  );

  const { result } = await run(tool, { op: "sign_off", issue: "LEGION-208" });

  expect(result.isError).toBeUndefined();
  expect(answered).toEqual([
    "/legion/v1/grants",
    "/legion/v1/grants",
    "/legion/v1/grants",
    "/legion/v1/signoff",
  ]);
  expect(clock.waits).toEqual([500, 1000]);
});

test("a daemon that stays down past the ten-minute budget fails the call with the reason", async () => {
  const live = liveDaemon();
  const clock = virtualClock();
  const tool = toolFor("architect", restartingClient(live.url, refusingOrigin(), 1_000), clock);

  const { result, updates } = await run(tool, { op: "sign_off", issue: "LEGION-208" });

  expect(result.isError).toBe(true);
  const [block] = result.content;
  expect(block?.type === "text" ? block.text : "").toBe(
    "sign_off: the Legion daemon was unreachable (ECONNREFUSED: Unable to connect. Is the computer able to access the url?) and stayed so for 10 minutes; call it again once the daemon is back"
  );
  expect(live.answered).toEqual([]);
  expect(clock.waits.reduce((sum, wait) => sum + wait, 0)).toBe(10 * 60_000);
  expect(Math.max(...clock.waits)).toBe(30_000);
  expect(updates).toHaveLength(1);
});

const AT_CALL = "3".repeat(40);
const MOVED_ON = "4".repeat(40);
const REVIEWED = "5".repeat(40);

function reportingDaemon(record?: Record<string, unknown>) {
  const reports: unknown[] = [];
  const answered: string[] = [];
  const claims: Array<string | null> = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const route = new URL(request.url).pathname;
      answered.push(route);
      if (route.endsWith("/record")) {
        claims.push(new URL(request.url).searchParams.get("claim"));
        return Response.json({ ...JSON.parse(daemonFixture("issue-record.json")), ...record });
      }
      if (route === "/legion/v1/grants")
        return new Response(daemonFixture("grant.json"), {
          headers: { "Content-Type": "application/json" },
        });
      if (route === "/legion/v1/steps/complete") {
        reports.push(await request.json());
        return new Response(daemonFixture("step-complete.json"), {
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response("no route", { status: 404 });
    },
  });
  stops.push(() => server.stop(true));
  return { url: `http://127.0.0.1:${server.port}`, reports, answered, claims };
}

// Allocate the refusing port only after all evidence servers exist. A later
// Bun.serve cannot reuse it and accidentally answer the first failed request.
function ownerOutage(
  live: string,
  transport: "refused" | "closed",
  failing: (url: string) => boolean
) {
  let failed = false;
  const fetchFn = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = String(input);
    if (!failed && failing(url)) {
      failed = true;
      const down = transport === "closed" ? await closingOrigin() : refusingOrigin();
      return fetch(url.replace(live, down), init);
    }
    return fetch(url, init);
  }) as typeof fetch;
  return {
    client: createLegionDaemonClient(live, { pluginContract: CONTRACT, fetch: fetchFn }),
    moved: () => failed,
  };
}

function ownersTool(
  client: LegionDaemonClient,
  moved: () => boolean,
  clock: { readonly now: () => number; readonly sleep: (ms: number) => Promise<void> },
  reporter?: HandoffReporter,
  shown = [ownerStepEntry(1, 2, "implementing", "implementer")]
) {
  let reportReads = 0;
  const tool = toolFor(
    "architect",
    client,
    clock,
    "LEGION-208",
    reporter ??
      (async () => {
        reportReads++;
        const report = {
          handoffId: HANDOFF_ID,
          handoffVersion: 1,
          commit: moved() ? MOVED_ON : AT_CALL,
        };
        return async () => report;
      })
  );
  return { tool, shownContext: contextShown(context, shown), reportReads: () => reportReads };
}

// The owner's report of its implementer step at implementing reads the issue's record once, after
// the report's evidence was captured, for the pull request it holds; a restart then fails the
// report's request or the grant's, and the retry carries the report built at the call.
test("complete_step's retry after the daemon restarts carries the report it built at the call", async () => {
  for (const first of ["report", "grant"] as const) {
    const live = reportingDaemon();
    const outage = ownerOutage(
      live.url,
      first === "report" ? "closed" : "refused",
      first === "report"
        ? (url) => url.endsWith("/legion/v1/steps/complete")
        : (url) => url.endsWith("/legion/v1/grants")
    );
    const clock = virtualClock();
    const owner = ownersTool(outage.client, outage.moved, clock);
    const result = await owner.tool.execute(
      "",
      { op: "complete_step", issue: "LEGION-208", step: 1, summary: "Built the widget." },
      undefined,
      undefined,
      owner.shownContext
    );
    expect(result.isError).toBeUndefined();
    expect(outage.moved()).toBeTrue();
    expect(owner.reportReads()).toBe(1);
    expect(live.reports).toEqual([
      {
        grantId: expect.any(String),
        issue: "LEGION-208",
        task: "a",
        step: 1,
        run: 2,
        summary: "Built the widget.",
        commit: AT_CALL,
        handoffId: HANDOFF_ID,
        handoffVersion: 1,
      },
    ]);
    expect(live.answered.filter((route) => route === "/legion/v1/grants")).toHaveLength(
      first === "report" ? 2 : 1
    );
    expect(live.answered.filter((route) => route.endsWith("/record"))).toHaveLength(1);
    expect(clock.waits).toEqual([500]);
  }
});

const CAPTURE_RECORDS: Readonly<Record<string, string>> = {
  plan: "10000000-0000-4000-8000-000000000001",
  implement: HANDOFF_ID,
  test: "20000000-0000-4000-8000-000000000002",
  review: "30000000-0000-4000-8000-000000000003",
};

function reportingPane(moved: () => boolean, deleted = false) {
  const reads: boolean[] = [];
  const workspace: boolean[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: (request) => {
      const word = /^\/api\/v1\/issues\/LEGION-208\/handoffs\/([^/]+)\/latest$/.exec(
        new URL(request.url).pathname
      )?.[1];
      const id = word === undefined ? undefined : CAPTURE_RECORDS[word];
      if (id === undefined || word === undefined)
        return new Response("no handoff", { status: 404 });
      reads.push(moved());
      return Response.json({
        id,
        version: moved() ? 2 : 1,
        issue_key: "LEGION-208",
        phase: word,
        author: { kind: "agent", session_id: "ses_208" },
        created_at: "2026-12-08T20:00:00Z",
        body: JSON.stringify({ head: moved() ? MOVED_ON : AT_CALL }),
      });
    },
  });
  stops.push(() => server.stop(true));
  const dispatch = new DispatchClient(
    `http://127.0.0.1:${server.port}`,
    bearerCredential(fixtureSecret("dispatch"))
  );
  const reporter: HandoffReporter = (role, record) =>
    captureHandoffReport(
      {
        env: { LEGION_ISSUE: "LEGION-208", LEGION_WORKSPACE: "/workspace" },
        latestHandoff: (issue, word) => dispatch.latestHandoff(issue, word),
        jj: async (args) => {
          workspace.push(moved());
          return deleted && args[2] !== "@-" ? "" : moved() ? MOVED_ON : AT_CALL;
        },
      },
      role,
      record
    );
  return { reporter, reads, workspace };
}

for (const transport of ["refused", "closed"] as const) {
  for (const row of [
    { phase: "implementing", aggregate: "implementing", word: "implement", deleted: false },
    { phase: "implementing", aggregate: "implementing", word: "implement", deleted: true },
    { phase: "planning", aggregate: "testing", word: "plan", deleted: false },
    { phase: "testing", aggregate: "reviewing", word: "test", deleted: false },
    { phase: "reviewing", aggregate: "testing", word: "review", deleted: false },
    { phase: "step", aggregate: "implementing", word: undefined, deleted: false },
  ] as const) {
    test(`call-time capture: owner without notice keeps ${row.phase} after first record connection is ${transport}${row.deleted ? " with a deleted branch" : ""}`, async () => {
      const live = reportingDaemon({
        phase: row.aggregate,
        completionPhase: row.phase,
        ...(row.phase === "step" ? { stepRole: "checker" } : {}),
        ...(row.deleted
          ? { pullRequest: { repo: "acme/widgets", number: 1247, state: "merged", head: AT_CALL } }
          : {}),
      });
      const outage = ownerOutage(live.url, transport, (url) =>
        new URL(url).pathname.endsWith("/record")
      );
      const pane = reportingPane(outage.moved, row.deleted);
      const owner = ownersTool(outage.client, outage.moved, virtualClock(), pane.reporter, []);
      const result = await owner.tool.execute(
        "",
        {
          op: "complete_step",
          issue: "LEGION-208",
          task: "explicit-task",
          step: 3,
          run: 7,
          summary: "Reported original work.",
          verdict: "pass",
          ...(row.phase === "reviewing" ? { commit: REVIEWED } : {}),
        },
        undefined,
        undefined,
        owner.shownContext
      );
      expect(live.reports).toEqual([
        {
          grantId: expect.any(String),
          issue: "LEGION-208",
          task: "explicit-task",
          step: 3,
          run: 7,
          summary: "Reported original work.",
          verdict: "pass",
          commit: row.phase === "reviewing" ? REVIEWED : AT_CALL,
          ...(row.word === undefined
            ? {}
            : { handoffId: CAPTURE_RECORDS[row.word], handoffVersion: 1 }),
        },
      ]);
      expect(result.isError).toBeUndefined();
      expect(pane.reads.every((afterFailure) => !afterFailure)).toBeTrue();
      expect(pane.workspace.every((afterFailure) => !afterFailure)).toBeTrue();
      expect(live.claims).toContain("legion-omp-legion-208-architect");
      expect(outage.moved()).toBeTrue();
    });
  }
  test(`call-time capture: rendered owner notice keeps its report across a ${transport} report connection`, async () => {
    const live = reportingDaemon();
    const outage = ownerOutage(live.url, transport, (url) =>
      url.endsWith("/legion/v1/steps/complete")
    );
    const pane = reportingPane(outage.moved);
    const owner = ownersTool(outage.client, outage.moved, virtualClock(), pane.reporter);
    const result = await owner.tool.execute(
      "",
      { op: "complete_step", issue: "LEGION-208", step: 1, summary: "Built X." },
      undefined,
      undefined,
      owner.shownContext
    );
    expect(result.isError).toBeUndefined();
    expect(live.reports).toEqual([
      {
        grantId: expect.any(String),
        issue: "LEGION-208",
        task: "a",
        step: 1,
        run: 2,
        summary: "Built X.",
        handoffId: HANDOFF_ID,
        handoffVersion: 1,
        commit: AT_CALL,
      },
    ]);
    expect(live.claims).toEqual(["legion-omp-legion-208-architect"]);
    expect(pane.reads.every((afterFailure) => !afterFailure)).toBeTrue();
    expect(pane.workspace.every((afterFailure) => !afterFailure)).toBeTrue();
    expect(live.answered.filter((route) => route === "/legion/v1/grants")).toHaveLength(2);
  });
}

// The owner's implementer step at implementing, shown its notice, on a pull request GitHub merged
// and whose branch it deleted, with the workspace at the merged head: the report reads the pull
// request from the issue's record, so the merged head is the round's commit (handoff-record's
// deleted-branch exception) and the report is sent, with no push asked for.
test("call-time capture: rendered owner notice at implementing reports the merged head of a deleted branch", async () => {
  const live = reportingDaemon({
    pullRequest: { repo: "acme/widgets", number: 1247, state: "merged", head: AT_CALL },
  });
  const pane = reportingPane(() => false, true);
  const owner = ownersTool(
    createLegionDaemonClient(live.url, { pluginContract: CONTRACT }),
    () => false,
    virtualClock(),
    pane.reporter
  );
  const result = await owner.tool.execute(
    "",
    { op: "complete_step", issue: "LEGION-208", step: 1, summary: "Built X." },
    undefined,
    undefined,
    owner.shownContext
  );
  expect(result.isError, JSON.stringify(result.content)).toBeUndefined();
  expect(live.reports).toEqual([
    {
      grantId: expect.any(String),
      issue: "LEGION-208",
      task: "a",
      step: 1,
      run: 2,
      summary: "Built X.",
      handoffId: HANDOFF_ID,
      handoffVersion: 1,
      commit: AT_CALL,
    },
  ]);
  expect(live.claims).toEqual(["legion-omp-legion-208-architect"]);
});

test("call-time capture: owner step 0 reads no daemon record, handoff or workspace", async () => {
  const live = reportingDaemon();
  const pane = reportingPane(() => false);
  const owner = ownersTool(
    createLegionDaemonClient(live.url, { pluginContract: CONTRACT }),
    () => false,
    virtualClock(),
    pane.reporter,
    []
  );
  const result = await owner.tool.execute(
    "",
    {
      op: "complete_step",
      issue: "LEGION-208",
      task: "retro-task",
      run: 4,
      step: 0,
      summary: "Retro done.",
      plan_rating: 5,
      plan_reason: "The plan covered the work.",
    },
    undefined,
    undefined,
    owner.shownContext
  );
  expect(result.isError).toBeUndefined();
  expect(live.reports).toEqual([
    {
      grantId: expect.any(String),
      issue: "LEGION-208",
      task: "retro-task",
      run: 4,
      step: 0,
      summary: "Retro done.",
      planRating: 5,
      planReason: "The plan covered the work.",
    },
  ]);
  expect(live.claims).toEqual([]);
  expect(pane.reads).toEqual([]);
  expect(pane.workspace).toEqual([]);
});

test("call-time capture: owner review reports only the explicit reviewed commit and refuses its omission", async () => {
  for (const [phase, role] of [
    ["reviewing", "reviewer"],
    ["accepting", "acceptance"],
  ] as const) {
    const live = reportingDaemon();
    const pane = reportingPane(() => true);
    const owner = ownersTool(
      createLegionDaemonClient(live.url, { pluginContract: CONTRACT }),
      () => true,
      virtualClock(),
      pane.reporter,
      [ownerStepEntry(1, 2, phase, role)]
    );
    const input = {
      op: "complete_step",
      issue: "LEGION-208",
      step: 1,
      summary: "Reviewed X.",
      verdict: "pass",
    };
    expect(
      (await owner.tool.execute("", input, undefined, undefined, owner.shownContext)).isError
    ).toBeTrue();
    expect(live.reports).toEqual([]);
    expect(live.answered).toEqual([]);
    expect(pane.reads).toEqual([]);
    expect(pane.workspace).toEqual([]);
    expect(
      (
        await owner.tool.execute(
          "",
          { ...input, commit: REVIEWED },
          undefined,
          undefined,
          owner.shownContext
        )
      ).isError
    ).toBeUndefined();
    expect(live.reports).toEqual([
      {
        grantId: expect.any(String),
        issue: "LEGION-208",
        task: "a",
        step: 1,
        run: 2,
        summary: "Reviewed X.",
        verdict: "pass",
        commit: REVIEWED,
        ...(phase === "reviewing" ? { handoffId: CAPTURE_RECORDS.review, handoffVersion: 2 } : {}),
      },
    ]);
    expect(live.claims).toEqual([]);
  }
});

test("call-time capture: owner pre-read refusals perform no record, handoff or workspace lookup", async () => {
  const live = reportingDaemon();
  const pane = reportingPane(() => false);
  const owner = ownersTool(
    createLegionDaemonClient(live.url, { pluginContract: CONTRACT }),
    () => false,
    virtualClock(),
    pane.reporter,
    []
  );
  const input = {
    op: "complete_step",
    issue: "LEGION-208",
    task: "explicit-task",
    run: 7,
    step: 3,
    summary: "Reported original work.",
  };
  for (const fields of [
    { issue: "LEGION-209" },
    { step: -1 },
    { step: 1.5 },
    { task: "" },
    { run: -1 },
    { task: undefined },
    { run: undefined },
    { commit: "not-a-commit" },
  ]) {
    expect(
      (
        await owner.tool.execute(
          "",
          { ...input, ...fields },
          undefined,
          undefined,
          owner.shownContext
        )
      ).isError
    ).toBeTrue();
  }
  expect(live.reports).toEqual([]);
  expect(live.answered).toEqual([]);
  expect(pane.reads).toEqual([]);
  expect(pane.workspace).toEqual([]);
  // A report with no summary, or with a verdict other than pass or fail, is refused naming the
  // field, before any read.
  for (const [fields, refusal] of [
    [{ summary: undefined }, "complete_step requires summary"],
    [{ summary: "" }, "complete_step requires summary"],
    [{ verdict: "pending" }, "complete_step's verdict is pass or fail"],
  ] as const) {
    const result = await owner.tool.execute(
      "",
      { ...input, ...fields },
      undefined,
      undefined,
      owner.shownContext
    );
    expect(result.isError, refusal).toBeTrue();
    expect(result.content).toEqual([{ type: "text", text: expect.stringContaining(refusal) }]);
  }
  expect(live.reports).toEqual([]);
  expect(live.answered).toEqual([]);
  expect(pane.reads).toEqual([]);
  expect(pane.workspace).toEqual([]);
});
