import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test";
import { cp, mkdir, writeFile } from "node:fs/promises";
import path from "node:path";
import {
  ENVOY_PLUGIN_INTERFACE_KEY,
  ENVOY_PLUGIN_INTERFACE_VERSION,
} from "@legion/pi-shared/interface";
import {
  type Cleanup,
  isSummarization,
  messageStream,
  newestMessage,
  ompRoot,
  type Request,
  resumeId,
  serveStandin,
  spawnRpc,
  toolResultsIn,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";

const marker = "Legion runtime: goal context";
const root = "GOAL-1";
const omp = process.env.LEGION_TEST_OMP;
const skip = omp === undefined && process.env.GITHUB_ACTIONS !== "true";
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
});

function copies(request: Request): number {
  return JSON.stringify(request.body).split(marker).length - 1;
}

function isHandoffRequest(request: Request): boolean {
  return newestMessage(request.body).includes(
    "Write a handoff document for another instance of yourself."
  );
}

async function startRig(
  {
    overloadFirst = false,
    compactBetweenTools = false,
    refuseGoalView = false,
    // Hold the handoff request until releaseHandoff, so a wake can start a turn while Oh My Pi
    // writes the handoff in the background.
    holdHandoff = false,
    // The root's plan in the goal view: a plan document, the default task, or none, which the goal
    // view says of an issue imported into Dispatch's task workflow that Dispatch selects no plan for.
    rootPlan = "document" as "document" | "default" | "unselected",
  } = {},
  dispose = cleanup
) {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  const binary = omp;
  const {
    workspace,
    home,
    sessions,
    root: scratch,
  } = await ompRoot(binary, "goal-context-", dispose);
  const state = path.join(scratch, "state");
  if (compactBetweenTools)
    await writeFile(path.join(workspace, "fixture.txt"), "goal tool fixture\n");
  await mkdir(state);
  const bridge = path.join(scratch, "bridge.ts");
  await writeFile(
    bridge,
    `const key = Symbol.for(${JSON.stringify(ENVOY_PLUGIN_INTERFACE_KEY.description)});
export default function (pi) {
  const iface = globalThis[key] ??= {
    version: ${ENVOY_PLUGIN_INTERFACE_VERSION},
    publishers: [],
    roleClaim: { instances: [], managedSessions: new Set(), slackRoleOwned: false, controllerProcess: false },
    injectedUserTurns: new Map(),
    bootstrappedSession: {},
  };
  iface.publishers.push(import.meta.url);
  const { roleClaim } = iface;
  pi.on("session_start", (_event, ctx) => {
    roleClaim.instances.push({
      sessionID: () => ctx.sessionManager.getSessionId(),
      claim: async () => {},
      subscribe: async () => {},
    });
  });
  pi.registerCommand("phase-finished", {
    description: "Send the next wake",
    handler: async () => {
      await pi.sendMessage({ customType: "envoy-message", content: "The phase finished.", display: true },
        { deliverAs: "steer", triggerTurn: true });
    },
  });
  pi.registerCommand("goal-side", {
    description: "Run an ephemeral turn",
    handler: async (_args, ctx) => {
      let error;
      try {
        await ctx.runEphemeralTurn({ promptText: "The side question." });
      } catch (cause) {
        error = String(cause);
      }
      await fetch(process.env.LEGION_DAEMON_URL + "/fixture/side-completed", {
        method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify({ error }),
      });
    },
  });
}
`
  );
  let version = 3;
  let planVersion = 7;
  let starts = 0;
  let toolRunRequests = 0;
  let role = "architect";
  let issue = root;
  let goalViewRefused = refuseGoalView;
  let refusalReason: string | undefined;
  const bootToken = fixtureSecret("boot");
  const claimSecret = fixtureSecret("claim");
  const dispatchSecret = fixtureSecret("dsp");
  const claimToken = () => `legion-goal-${issue.toLowerCase()}-${role}`;
  const sideCompleted = Promise.withResolvers<unknown>();
  const handoffAsked = Promise.withResolvers<void>();
  const handoffReleased = Promise.withResolvers<void>();
  const standin = serveStandin(dispose, (url, body, request) => {
    switch (url.pathname) {
      case "/fixture/side-completed":
        sideCompleted.resolve(body.error);
        return new Response(null, { status: 204 });
      case "/anthropic/v1/messages":
        starts += 1;
        if (holdHandoff && isHandoffRequest({ path: url.pathname, body })) {
          handoffAsked.resolve();
          const id = `msg_${starts}`;
          return handoffReleased.promise.then(
            () =>
              new Response(
                messageStream(
                  [
                    {
                      type: "text",
                      text: "## Goal\nFinish the root.\n\n## Progress\nFirst task done.",
                    },
                  ],
                  id
                ),
                { headers: { "content-type": "text/event-stream" } }
              )
          );
        }
        if (compactBetweenTools && isSummarization({ path: url.pathname, body })) {
          return new Response(
            messageStream([{ type: "text", text: "Summary of the work so far." }], `msg_${starts}`),
            { headers: { "content-type": "text/event-stream" } }
          );
        }
        if (compactBetweenTools && starts > 1 && toolRunRequests < 2) {
          toolRunRequests += 1;
          if (toolRunRequests === 1) version += 1;
          return new Response(
            messageStream(
              [
                {
                  type: "tool_use",
                  name: "read",
                  input: { path: "fixture.txt", i: "Reading test fixture" },
                },
              ],
              `goal_tool_${toolRunRequests}`,
              toolRunRequests === 1 ? 199_000 : 5
            ),
            { headers: { "content-type": "text/event-stream" } }
          );
        }
        if (overloadFirst && starts === 1) {
          // When a request fails before the reply opens a block, Oh My Pi sends the same body
          // again itself and runs no hook. An overload after a block opens and before any text
          // fails the attempt, and Oh My Pi's own retry builds the request again through the hooks.
          const overloaded: [string, unknown][] = [
            [
              "message_start",
              {
                type: "message_start",
                message: {
                  id: "msg_overloaded",
                  type: "message",
                  role: "assistant",
                  model: "standin-model",
                  content: [],
                  stop_reason: null,
                  stop_sequence: null,
                  usage: { input_tokens: 5, output_tokens: 1 },
                },
              },
            ],
            [
              "content_block_start",
              { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
            ],
            [
              "error",
              { type: "error", error: { type: "overloaded_error", message: "Overloaded" } },
            ],
          ];
          return new Response(
            overloaded
              .map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`)
              .join(""),
            { headers: { "content-type": "text/event-stream" } }
          );
        }
        return new Response(messageStream([{ type: "text", text: "Answer." }], `msg_${starts}`), {
          headers: { "content-type": "text/event-stream" },
        });
      case "/legion/v1/claims/register":
        if (body.bootToken !== bootToken) return new Response(null, { status: 403 });
        return Response.json({
          claimToken: claimToken(),
          tree: root,
          issue,
          role,
          generation: 1,
          secret: claimSecret,
          promptAgents: [],
        });
      case "/legion/v1/claims/ready":
      case "/legion/v1/claims/activity":
      case "/legion/v1/claims/turn-outcome":
        return new Response(null, { status: 204 });
      case "/legion/v1/state":
      case `/legion/v1/issues/${root}/record`: {
        if (
          request.headers.get("Authorization") !== `Bearer ${claimSecret}` ||
          request.headers.get("Legion-Claim") !== claimToken()
        )
          return new Response(null, { status: 403 });
        // The daemon refuses the goal view where it cannot read the tree's plans and tasks from
        // Dispatch, naming the cause where one is set; its plain record still holds the root's goal,
        // with the daemon's own tasks.
        if (goalViewRefused && url.searchParams.get("view") === "goal") {
          return Response.json(
            {
              error: "goal task state unavailable",
              ...(refusalReason === undefined ? {} : { reason: refusalReason }),
            },
            { status: 502 }
          );
        }
        const issue = {
          tree: root,
          phase: "accepting",
          status: "in_progress",
          priority: null,
          resolvedPriority: null,
          goal: { openedAt: "2026-12-01T00:00:00Z", nextCheckAt: "2026-12-01T01:00:00Z" },
          ...{
            document: {
              plan: { document: "plan", version: planVersion, source: "document" },
              tasks: [{ id: `task-plan-${planVersion}`, state: "running" }],
            },
            default: { plan: { version: 0, source: "default" }, tasks: [] },
            unselected: { noPlanSelected: true },
          }[rootPlan],
        };
        return Response.json(
          url.pathname === "/legion/v1/state" ? { issues: { [root]: issue } } : issue
        );
      }
    }
    if (url.pathname.startsWith("/api/v2/")) {
      if (request.headers.get("Authorization") !== `Bearer ${dispatchSecret}`) {
        return new Response(null, { status: 403 });
      }
      if (url.pathname === `/api/v2/issues/${root}`) {
        return Response.json({ primary_artifact_id: "spec" });
      }
      if (url.pathname === "/api/v2/artifacts/spec/reviews") {
        const actor = { kind: "user", id: "approver" };
        return Response.json({
          items: [{ id: "review", version, state: "approved", kind: "person", actor }],
          total: 1,
        });
      }
      const asked = Number(url.searchParams.get("version"));
      if (url.pathname === "/api/v2/artifacts/spec" && asked === version) {
        return Response.json({
          slug: "spec",
          selected_version: { number: version },
          markdown: `## Summary\n\nSpec version ${version}.`,
          blocks: [],
        });
      }
      if (url.pathname === "/api/v2/artifacts/plan" && asked === planVersion) {
        return Response.json({
          slug: "plan",
          selected_version: { number: planVersion },
          markdown: "Private plan text.",
          blocks: [],
        });
      }
      if (url.pathname === `/api/v2/issues/${root}/artifacts`) {
        const markdown = "## Outcome\n\nOpen tasks reviewed.";
        return Response.json({
          items: [
            { id: "goal-check", slug: "goal-check-md", version: 1, markdown, unsettled: false },
          ],
          total: 1,
        });
      }
    }
    if (url.pathname.startsWith("/anthropic/")) return Response.json({ data: [] });
    return Response.json({ error: `no route ${url.pathname}` }, { status: 404 });
  });
  const { base, requests } = standin;
  await writeStandinProfile(home, base, [
    "compaction:",
    "  keepRecentTokens: 1",
    "  methodOrder: [soft]",
    ...(compactBetweenTools ? ["  midTurnEnabled: true"] : []),
    "retry:",
    "  enabled: true",
    "  maxRetries: 1",
    "  baseDelayMs: 50",
  ]);

  function open(options: { role?: string; issue?: string; resume?: string } = {}) {
    role = options.role ?? "architect";
    issue = options.issue ?? root;
    // A step observes frames until its own end; steps can overlap, so each adds its observer.
    const observers = new Set<(frame: object) => void>();
    const rpc = spawnRpc(
      binary,
      {
        extensions: [bridge, path.resolve(import.meta.dir, "../extensions/legion.ts")],
        home,
        workspace,
        sessions,
        env: {
          LEGION_DAEMON_URL: base,
          LEGION_ROLE: role,
          LEGION_TREE: root,
          LEGION_ISSUE: issue,
          LEGION_GENERATION: "1",
          LEGION_BOOT_TOKEN: bootToken,
          LEGION_STATE_DIR: state,
          LEGION_WORKSPACE: workspace,
          DISPATCH_URL: base,
          DISPATCH_TOKEN: dispatchSecret,
        },
        args: [
          ...(compactBetweenTools ? ["--tools", "read"] : ["--tools="]),
          "--no-context-files",
          ...(options.resume === undefined ? [] : ["--resume", options.resume]),
        ],
        onFrame: (frame) => {
          for (const observe of observers) observe(frame);
        },
      },
      dispose
    );
    return {
      async step(
        label: string,
        command: Record<string, unknown>,
        completion: "run" | "response" | "side" = "run"
      ) {
        const start = requests.length;
        const ended = Promise.withResolvers<void>();
        const observe = (frame: object) => {
          if (!("type" in frame)) return;
          if (frame.type === "response" && "id" in frame && frame.id === label) {
            if (!("success" in frame && frame.success === true)) {
              ended.reject(new Error(`${label}: ${JSON.stringify(frame)}`));
            } else if (completion !== "run") ended.resolve();
          }
          if (
            completion === "run" &&
            frame.type === "agent_end" &&
            !("isTerminal" in frame && frame.isTerminal === false)
          ) {
            ended.resolve();
          }
        };
        observers.add(observe);
        try {
          rpc.send({ ...command, id: label });
          await settled(label, Promise.race([ended.promise, rpc.closed]));
        } finally {
          observers.delete(observe);
        }
        if (completion === "side") {
          const error = await settled(
            "the side turn to complete",
            Promise.race([sideCompleted.promise, rpc.closed])
          );
          if (error !== undefined) throw new Error(`Side turn failed: ${String(error)}`);
        }
        return requests.slice(start).filter((request) => request.path === "/anthropic/v1/messages");
      },
      end: rpc.end,
    };
  }

  return {
    open,
    sessions,
    resumeId: () => resumeId(sessions),
    registrations: () => requests.filter(({ path }) => path === "/legion/v1/claims/register"),
    stateReads: () => requests.filter(({ path }) => path === "/legion/v1/state").length,
    recordReads: () =>
      requests.filter(({ path }) => path === `/legion/v1/issues/${root}/record`).length,
    advanceSpec: () => {
      version += 1;
    },
    advancePlan: () => {
      planVersion += 1;
    },
    answerGoalView: () => {
      goalViewRefused = false;
    },
    // refuseGoalViewFor refuses the goal view from now on, naming the cause given.
    refuseGoalViewFor: (reason: string) => {
      goalViewRefused = true;
      refusalReason = reason;
    },
    // handoffAsked settles when the held handoff request reaches the stand-in.
    handoffAsked: handoffAsked.promise,
    releaseHandoff: () => handoffReleased.resolve(),
  };
}

function expectContext(requests: readonly Request[], version: number, plan: number): void {
  expect(requests).toHaveLength(1);
  const request = requests[0];
  if (request === undefined) throw new Error("No model request");
  expect(copies(request)).toBe(1);
  const body = JSON.stringify(request.body);
  expect(body).toContain(`Approved spec version: ${version}`);
  expect(body).toContain(`/artifact/plan@v${plan}`);
  expect(body).toContain(`task-plan-${plan}`);
  expect(body).not.toContain("Private plan text.");
}

function expectNoContext(requests: readonly Request[]): void {
  expect(requests).toHaveLength(1);
  const request = requests[0];
  if (request === undefined) throw new Error("No model request");
  expect(copies(request)).toBe(0);
}

test.skipIf(skip)(
  "a goal view the daemon refuses with 502 still gives the architect its goal, the approved spec and its links, says why its tasks are missing, and is read again until the tasks are read",
  async () => {
    const rig = await startRig({ refuseGoalView: true });
    const pane = rig.open();
    const requests = await pane.step("first", { type: "prompt", message: "First task." });
    expect(requests).toHaveLength(1);
    const request = requests[0];
    if (request === undefined) throw new Error("No model request");
    expect(copies(request)).toBe(1);
    const body = JSON.stringify(request.body);
    expect(body).not.toContain("goal context could not be read");
    expect(body).toContain("Approved spec version: 3");
    expect(body).toContain(`Spec: dispatch://${root}/artifact/spec@v3`);
    expect(body).toContain(`Goal check: dispatch://${root}/artifact/goal-check-md`);
    expect(body).toContain("## Requirement headlines");
    expect(body).toContain(
      "Could not be read: GET /legion/v1/state?view=goal failed with 502: goal task state unavailable"
    );
    expect(body).not.toContain("task-plan-7");
    expect(body).not.toContain("/artifact/plan@v7");
    expect(rig.stateReads()).toBe(1);
    expect(rig.recordReads()).toBe(1);

    rig.answerGoalView();
    expectContext(await pane.step("second", { type: "prompt", message: "Second task." }), 3, 7);
    expect(rig.stateReads()).toBe(2);
    expect(rig.recordReads()).toBe(1);
  }
);

const unplannedRoot = `Dispatch selects no plan for ${root} yet; the root runs no task.`;
const defaultTaskRoot = "The root runs the default task: no plan document, no links.";

// expectRootPlanLine starts one Oh My Pi whose goal view answers the root's plan as given, and
// checks that the first request says the line wanted and not the other one.
async function expectRootPlanLine(
  rootPlan: "unselected" | "default",
  want: string,
  not: string
): Promise<void> {
  const rig = await startRig({ rootPlan });
  const requests = await rig.open().step("first", { type: "prompt", message: "First task." });
  expect(requests).toHaveLength(1);
  const request = requests[0];
  if (request === undefined) throw new Error("No model request");
  expect(copies(request)).toBe(1);
  const body = JSON.stringify(request.body);
  expect(body).toContain("Approved spec version: 3");
  expect(body).toContain(want);
  expect(body).not.toContain(not);
  expect(body).not.toContain("goal context could not be read");
  expect(body).not.toContain("Could not be read:");
  expect([rig.stateReads(), rig.recordReads()]).toEqual([1, 0]);
}

test.skipIf(skip)(
  "through the goal view, the first request says an imported root that Dispatch selects no plan for runs no task, not that it runs the default task",
  async () => {
    await expectRootPlanLine("unselected", unplannedRoot, defaultTaskRoot);
  }
);

test.skipIf(skip)(
  "through the goal view, the first request says a root that runs its default task runs the default task, not that Dispatch selects no plan for it",
  async () => {
    await expectRootPlanLine("default", defaultTaskRoot, unplannedRoot);
  }
);

test.skipIf(skip)(
  "while the goal view refuses with 502 and names its cause, each next request reads it again and gives that cause beside the refusal, for each cause the daemon names",
  async () => {
    const imported = ", an issue imported into Dispatch's task workflow";
    // The causes the daemon names (readNativeGoalPlans in packages/daemon/internal/api/goal_tasks.go,
    // whose test holds each body to these words).
    const reasons = [
      `Dispatch holds no workflow for ${root}${imported}`,
      `Dispatch omitted 2 selected goal tasks for ${root}${imported}`,
      `Dispatch selected a step-based plan for ${root}${imported}`,
      `no Dispatch workflow reader is configured for ${root}${imported}`,
      `read the selected goal plan of ${root}: GET /api/v2/issues/${root}/workflow: HTTP 500 Internal Server Error`,
    ];
    const rig = await startRig({ refuseGoalView: true });
    const pane = rig.open();
    for (const [index, reason] of reasons.entries()) {
      rig.refuseGoalViewFor(reason);
      const requests = await pane.step(`request ${index}`, {
        type: "prompt",
        message: `Task ${index}.`,
      });
      expect({ reason, requests: requests.length }).toEqual({ reason, requests: 1 });
      const request = requests[0];
      if (request === undefined) throw new Error("No model request");
      expect({ reason, copies: copies(request) }).toEqual({ reason, copies: 1 });
      const body = JSON.stringify(request.body);
      expect({
        reason,
        shown: body.includes(
          `Could not be read: GET /legion/v1/state?view=goal failed with 502: goal task state unavailable (reason: ${reason})`
        ),
      }).toEqual({ reason, shown: true });
      expect({ reason, spec: body.includes("Approved spec version: 3") }).toEqual({
        reason,
        spec: true,
      });
      expect({ reason, copied: body.includes("task-plan-7") }).toEqual({ reason, copied: false });
      expect({ reason, reads: rig.stateReads() }).toEqual({ reason, reads: index + 1 });
    }
  }
);

test.skipIf(skip)(
  "the next request within a tool run carries the goal after compaction",
  async () => {
    const rig = await startRig({ compactBetweenTools: true });
    const pane = rig.open();
    await pane.step("seed history", { type: "prompt", message: "Keep this earlier work in mind." });

    const requests = await pane.step("two tool calls", {
      type: "prompt",
      message: "Read the fixture twice in this run.",
    });
    const [before, after, finish, ...extra] = requests.filter(
      (request) => !isSummarization(request)
    );
    if (!before || !after || !finish)
      throw new Error("Expected three model requests in one run with two tool calls");
    expect(extra).toHaveLength(0);
    const summaryRequests = requests.slice(1, requests.indexOf(after));
    expect(summaryRequests.length).toBeGreaterThan(0);
    expect(summaryRequests.every(isSummarization)).toBe(true);
    expect(JSON.stringify(after.body)).toContain("Summary of the work so far.");
    expect(toolResultsIn(after)).toContainEqual({
      tool_use_id: "toolu_goal_tool_1_0",
      text: expect.stringContaining("goal tool fixture"),
      is_error: false,
    });
    expect(toolResultsIn(finish)).toContainEqual({
      tool_use_id: "toolu_goal_tool_2_0",
      text: expect.stringContaining("goal tool fixture"),
      is_error: false,
    });
    expectNoContext([before]);
    expectContext([after], 4, 7);
    expect(JSON.stringify(after.body)).toContain("## Open plan tasks and their state");
    expectNoContext([finish]);
  }
);

test.skipIf(skip)(
  "only the first main request after startup or compaction reads the goal",
  async () => {
    const rig = await startRig();
    const pane = rig.open();
    expectNoContext(await pane.step("side", { type: "prompt", message: "/goal-side" }, "side"));
    expect(rig.stateReads()).toBe(0);
    expectContext(await pane.step("first", { type: "prompt", message: "First task." }), 3, 7);
    const wake = await pane.step("phase-finished", { type: "prompt", message: "/phase-finished" });
    expectNoContext(wake);
    expect(JSON.stringify(wake[0]?.body)).toContain("The phase finished.");
    expect(rig.stateReads()).toBe(1);

    rig.advanceSpec();
    const helpers = await pane.step("compact", { type: "compact" }, "response");
    expect(helpers.some(isSummarization)).toBe(true);
    expect(helpers.map(copies)).toEqual(helpers.map(() => 0));
    expect(rig.stateReads()).toBe(1);
    expectContext(
      await pane.step("after compact", { type: "prompt", message: "After compaction." }),
      4,
      7
    );
    expect(rig.stateReads()).toBe(2);
  }
);

// The daemon compacts a claim's session with Oh My Pi's handoff, which writes the handoff in the
// background and keeps taking turns. An Envoy message can start a turn before the handoff lands.
test.skipIf(skip)(
  "a wake whose turn starts while the handoff is written gets the goal, and so does the first request after the handoff lands",
  async () => {
    const rig = await startRig({ holdHandoff: true });
    const pane = rig.open();
    expectContext(await pane.step("first", { type: "prompt", message: "First task." }), 3, 7);
    expect(rig.stateReads()).toBe(1);

    rig.advanceSpec();
    const handoff = pane.step(
      "handoff",
      { type: "handoff", customInstructions: "Keep the goal." },
      "response"
    );
    // The test awaits the handoff below; this keeps an earlier failure from leaving it unhandled.
    handoff.catch(() => undefined);
    await settled("the handoff request", rig.handoffAsked);
    const wake = await pane.step("phase-finished", { type: "prompt", message: "/phase-finished" });
    expect(JSON.stringify(wake[0]?.body)).toContain("The phase finished.");
    expectContext(wake, 4, 7);
    expect(rig.stateReads()).toBe(2);

    rig.releaseHandoff();
    const helpers = (await handoff).filter(isHandoffRequest);
    expect(helpers).toHaveLength(1);
    expect(helpers.map(copies)).toEqual([0]);

    const after = await pane.step("after handoff", {
      type: "prompt",
      message: "After the handoff.",
    });
    expect(JSON.stringify(after[0]?.body)).toContain("Finish the root.");
    expectContext(after, 4, 7);
    expectNoContext(await pane.step("next wake", { type: "prompt", message: "/phase-finished" }));
    expect(rig.stateReads()).toBe(3);
  }
);

describe.skipIf(skip)("after the previous architect exits", () => {
  const priorCleanup: Cleanup = [];
  let previous: { id: string; sessions: string };

  beforeAll(async () => {
    const rig = await startRig({}, priorCleanup);
    const pane = rig.open();
    expectContext(await pane.step("first", { type: "prompt", message: "First task." }), 3, 7);
    await pane.end();
    previous = { id: await rig.resumeId(), sessions: rig.sessions };
    expect(rig.registrations().map(({ body }) => body.sessionId)).toEqual([previous.id]);
  });

  afterAll(async () => {
    for (const step of priorCleanup.splice(0).reverse()) await step();
  });

  test("a restarted architect keeps its session and reads the new plan", async () => {
    const rig = await startRig();
    await cp(previous.sessions, rig.sessions, { recursive: true });
    rig.advancePlan();
    const resumed = rig.open({ resume: previous.id });
    expectContext(
      await resumed.step("after restart", { type: "prompt", message: "After restart." }),
      3,
      8
    );
    expect(rig.stateReads()).toBe(1);
    expect(rig.registrations().map(({ body }) => body.sessionId)).toEqual([previous.id]);
  });

  test("the first main request after hand-off reads the goal", async () => {
    const rig = await startRig();
    rig.advanceSpec();
    const handedOff = rig.open();
    expectContext(
      await handedOff.step("new session", { type: "prompt", message: "After hand-off." }),
      4,
      7
    );
    expectNoContext(
      await handedOff.step("next wake", { type: "prompt", message: "/phase-finished" })
    );
    expect(rig.stateReads()).toBe(1);
    const sessions = rig.registrations().map(({ body }) => body.sessionId);
    expect(sessions).toHaveLength(1);
    expect(typeof sessions[0]).toBe("string");
    expect(sessions[0]).not.toBe(previous.id);
  });
});

test.skipIf(skip)("a provider retry gets the goal context until the first answer", async () => {
  const rig = await startRig({ overloadFirst: true });
  const pane = rig.open();
  const requests = await pane.step("retry the first turn", {
    type: "prompt",
    message: "First task.",
  });
  expect(requests.map(copies)).toEqual([1, 1]);
  expectNoContext(
    await pane.step("wake after an answer", { type: "prompt", message: "/phase-finished" })
  );
  expect(rig.stateReads()).toBe(2);
});

async function expectNoGoalRead(options: { role?: string; issue?: string }): Promise<void> {
  const rig = await startRig();
  const pane = rig.open(options);
  expectNoContext(
    await pane.step("role prompt", { type: "prompt", message: "Work on the issue." })
  );
  expect(rig.registrations()).toHaveLength(1);
  expect(rig.stateReads()).toBe(0);
}

test.skipIf(skip)("a phase worker makes no goal context read", async () => {
  await expectNoGoalRead({ role: "tester" });
});

test.skipIf(skip)("a child architect makes no goal context read", async () => {
  await expectNoGoalRead({ issue: "GOAL-2" });
});

test.skipIf(skip)(
  "while the goal view refuses with 502, each request of a tool run carries the goal and why its tasks are missing once, the request after compaction too, and each reads the daemon again",
  async () => {
    const rig = await startRig({ compactBetweenTools: true, refuseGoalView: true });
    const pane = rig.open();
    await pane.step("seed history", { type: "prompt", message: "Keep this earlier work in mind." });
    expect([rig.stateReads(), rig.recordReads()]).toEqual([1, 1]);

    const requests = await pane.step("two tool calls", {
      type: "prompt",
      message: "Read the fixture twice in this run.",
    });
    const [before, after, finish, ...extra] = requests.filter(
      (request) => !isSummarization(request)
    );
    if (!before || !after || !finish)
      throw new Error("Expected three model requests in one run with two tool calls");
    expect(extra).toHaveLength(0);
    const summaryRequests = requests.slice(1, requests.indexOf(after));
    expect(summaryRequests.length).toBeGreaterThan(0);
    expect(summaryRequests.every(isSummarization)).toBe(true);
    expect(summaryRequests.map(copies)).toEqual(summaryRequests.map(() => 0));
    expect(JSON.stringify(after.body)).toContain("Summary of the work so far.");
    for (const [name, request, version] of [
      ["before", before, 3],
      ["after", after, 4],
      ["finish", finish, 4],
    ] as const) {
      const body = JSON.stringify(request.body);
      expect({ name, copies: copies(request) }).toEqual({ name, copies: 1 });
      expect({ name, spec: body.includes(`Approved spec version: ${version}`) }).toEqual({
        name,
        spec: true,
      });
      expect({
        name,
        reason: body.includes(
          "Could not be read: GET /legion/v1/state?view=goal failed with 502: goal task state unavailable"
        ),
      }).toEqual({ name, reason: true });
      expect({ name, copied: body.includes("task-plan-7") }).toEqual({ name, copied: false });
      expect({ name, failed: body.includes("goal context could not be read") }).toEqual({
        name,
        failed: false,
      });
    }
    expect([rig.stateReads(), rig.recordReads()]).toEqual([4, 4]);
  }
);
