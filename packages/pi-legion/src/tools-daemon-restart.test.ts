import { afterEach, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import net from "node:net";
import path from "node:path";
import type { LegionRole } from "@legion/contracts";
import { renderInbound } from "@legion/envoy-client/delivery";
import { createLegionDaemonClient, type LegionDaemonClient } from "@legion/pi-shared/daemon-client";
import type { PiApi, RegisteredTool, SessionContext } from "@legion/pi-shared/pi-types";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { z } from "zod";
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

/** A port nothing listens on: a connection to it is refused, as it is while a daemon restarts. */
function refusingOrigin(): string {
  const server = Bun.serve({ port: 0, hostname: "127.0.0.1", fetch: () => new Response("") });
  const origin = `http://127.0.0.1:${server.port}`;
  server.stop(true);
  return origin;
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
 * failing there with the real fetch error) and every later one to the live daemon. */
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
  tree = role === "architect" ? "LEGION-207" : "LEGION-208"
) {
  const reported = { handoffId: HANDOFF_ID, handoffVersion: 1, commit: COMMIT };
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
    handoffReport: {
      at: async () => reported,
      left: async () => reported,
      standing: async () => reported,
    },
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

/** The commit the owner's implementer step stands on when it reports, and the one its workspace
 * stands on once it moved before the retry: the retried report names the first. */
const AT_CALL = "3333333333333333333333333333333333333333";
const MOVED_ON = "4444444444444444444444444444444444444444";

/** An `owner-step` notice of step 1 of task a, run 2, at implementing, as the session is shown it:
 * the card pi-envoy hands the host for the daemon's publish to the architect's role topic. */
function ownerStepShown() {
  const content = renderInbound(
    JSON.stringify({
      event_id: "owner-step-a-1-2",
      source: "agent",
      source_event_id: "agent.owner-step-a-1-2",
      topic: "notifications.role.legion-omp-legion-208-architect",
      dedupe_key: "outbox:2",
      issued_at: Date.parse("2026-11-29T08:00:00Z"),
      payload_summary: "owner-step on LEGION-208",
      payload: JSON.stringify({
        kind: "owner-step",
        role: "implementer",
        phase: "implementing",
        reason: "Build the widget.",
        ownerStep: { task: "a", kind: "step", place: 1, starts: 2 },
      }),
    }),
    "ses_208"
  ).content;
  return {
    type: "custom_message",
    customType: "envoy-message",
    content,
    display: true,
    timestamp: "2026-11-29T08:00:00.000Z",
  };
}

/** The daemon after its restart, answering the grant and the owner's report from the goldens and
 * keeping each report's body. */
function reportingDaemon() {
  const reports: unknown[] = [];
  const answered: string[] = [];
  const server = Bun.serve({
    port: 0,
    hostname: "127.0.0.1",
    fetch: async (request) => {
      const route = new URL(request.url).pathname;
      answered.push(route);
      const fixture = {
        "/legion/v1/grants": "grant.json",
        "/legion/v1/issues/LEGION-208/record": "issue-record.json",
        "/legion/v1/steps/complete": "step-complete.json",
      }[route];
      if (fixture === undefined) return new Response("no route", { status: 404 });
      if (route === "/legion/v1/steps/complete") reports.push(await request.json());
      return new Response(daemonFixture(fixture), {
        headers: { "Content-Type": "application/json" },
      });
    },
  });
  stops.push(() => server.stop(true));
  return { url: `http://127.0.0.1:${server.port}`, reports, answered };
}

/** A fetch to the daemon at `live` that sends the first request `failing` picks to `down`, where
 * it fails as it does while the daemon restarts, and every other to `live`; `moved` says whether
 * that failure happened, after which the owner's workspace stands on MOVED_ON. */
function outage(live: string, down: string, failing: (url: string) => boolean) {
  let failed = false;
  const fetchFn = ((input: string | URL | Request, init?: RequestInit) => {
    const url = String(input);
    if (!failed && failing(url)) {
      failed = true;
      return fetch(url.replace(live, down), init);
    }
    return fetch(url, init);
  }) as typeof fetch;
  return {
    client: createLegionDaemonClient(live, { pluginContract: CONTRACT, fetch: fetchFn }),
    moved: () => failed,
  };
}

/** The architect's tool over client, shown the owner-step of step 1, whose workspace stands on
 * AT_CALL until `moved` says the daemon's outage happened, and on MOVED_ON from then on. */
function ownersTool(
  client: LegionDaemonClient,
  moved: () => boolean,
  clock: { readonly now: () => number; readonly sleep: (ms: number) => Promise<void> }
) {
  const shown = ownerStepShown();
  const tool = createLegionTool({
    pi,
    daemon: () => client,
    session: () => ({
      kind: "architect",
      role: "architect",
      sessionID: "ses_208",
      tree: "LEGION-208",
      issue: "LEGION-208",
      secret: CLAIM_SECRET,
      claimToken: "legion-omp-legion-208-architect",
      generation: 1,
    }),
    controllerGrant: async () => {
      throw new Error("no controller grant expected");
    },
    onUpdateAnswered: () => undefined,
    handoffReport: {
      at: async () => ({
        handoffId: HANDOFF_ID,
        handoffVersion: 1,
        commit: moved() ? MOVED_ON : AT_CALL,
      }),
      left: async (role) => {
        throw new Error(`no report of a phase the ${role} left expected`);
      },
      standing: async () => {
        throw new Error("no read of the commit the workspace stands on expected");
      },
    },
    branchHead: async () => "",
    dispatch: async () => {
      throw new Error("no Dispatch read expected");
    },
    restartClock: { now: clock.now, sleep: clock.sleep },
  });
  const shownContext: SessionContext = {
    ...context,
    sessionManager: {
      ...context.sessionManager,
      getBranch: () => [shown],
      getEntries: () => [shown],
    },
  };
  return { tool, shownContext };
}

const OWNERS_REPORT = {
  grantId: "grant-208",
  issue: "LEGION-208",
  step: 1,
  task: "a",
  run: 2,
  summary: "Built the widget.",
  commit: AT_CALL,
  handoffId: HANDOFF_ID,
  handoffVersion: 1,
};

// The owner's complete_step of its implementer step is built once, at the call: its run, from the
// owner-step it was shown, and its record and commit, read from the workspace before any read of
// the daemon. A retry while the daemon restarts renews only its grant, so the report it sends
// again carries the original task and run, and the commit the workspace stood on at the call
// though the workspace moved since, as does a call whose first read of the daemon failed.
test("complete_step's retry after the daemon restarts carries the report it built at the call", async () => {
  // The first report goes to a daemon that closes the connection before answering: it does not
  // land, the workspace moves, and the retry sends the same report under a fresh grant.
  const live = reportingDaemon();
  const dropped = outage(live.url, await closingOrigin(), (url) =>
    url.endsWith("/legion/v1/steps/complete")
  );
  const owners = ownersTool(dropped.client, dropped.moved, virtualClock());
  const result = await owners.tool.execute(
    "",
    { op: "complete_step", issue: "LEGION-208", step: 1, summary: "Built the widget." },
    undefined,
    undefined,
    owners.shownContext
  );
  expect(result.isError).toBeUndefined();
  expect(dropped.moved()).toBeTrue();
  expect(live.reports).toEqual([{ ...OWNERS_REPORT, grantId: expect.any(String) }]);
  expect(live.answered.filter((route) => route === "/legion/v1/grants")).toHaveLength(2);

  // The first read of the daemon is refused while it restarts, before any report could be built
  // from it; the workspace moves before the retry, which still sends the commit read at the call.
  const later = reportingDaemon();
  const refused = outage(later.url, refusingOrigin(), () => true);
  const quiet = virtualClock();
  const owner = ownersTool(refused.client, refused.moved, quiet);
  const retried = await owner.tool.execute(
    "",
    { op: "complete_step", issue: "LEGION-208", step: 1, summary: "Built the widget." },
    undefined,
    undefined,
    owner.shownContext
  );
  expect(retried.isError).toBeUndefined();
  expect(refused.moved()).toBeTrue();
  expect(later.reports).toEqual([{ ...OWNERS_REPORT, grantId: expect.any(String) }]);
  expect(quiet.waits).toEqual([500]);
});
