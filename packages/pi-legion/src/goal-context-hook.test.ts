import { afterEach, expect, test } from "bun:test";
import { mkdir, writeFile } from "node:fs/promises";
import path from "node:path";
import {
  ENVOY_PLUGIN_INTERFACE_KEY,
  ENVOY_PLUGIN_INTERFACE_VERSION,
} from "@legion/pi-shared/interface";
import {
  type Cleanup,
  isSummarization,
  messageStream,
  ompRoot,
  type Request,
  resumeId,
  serveStandin,
  spawnRpc,
  writeStandinProfile,
} from "@legion/pi-shared/test/omp-harness";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { settled } from "@legion/test-fixtures/wait";
import { createGoalContextHook } from "./goal-context-hook";

const marker = "Legion runtime: your goal and the board";
const root = "GOAL-1";
const omp = process.env.LEGION_TEST_OMP;
const skip = omp === undefined && process.env.GITHUB_ACTIONS !== "true";
const timeout = 300_000;
const cleanup: Cleanup = [];
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step();
}, timeout);

function copies(request: Request): number {
  return JSON.stringify(request.body).split(marker).length - 1;
}

async function startRig({ overloadFirst = false } = {}) {
  if (omp === undefined) throw new Error("LEGION_TEST_OMP is unset on GitHub Actions");
  const binary = omp;
  const {
    workspace,
    home,
    sessions,
    root: scratch,
  } = await ompRoot(binary, "goal-context-", cleanup);
  const state = path.join(scratch, "state");
  await mkdir(state);
  const bridge = path.join(scratch, "bridge.ts");
  // The test drives the host's wake and side turn without an external Envoy broker.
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
  let role = "architect";
  let issue = root;
  const bootToken = fixtureSecret("boot");
  const claimSecret = fixtureSecret("claim");
  const dispatchSecret = fixtureSecret("dsp");
  const claimToken = () => `legion-goal-${issue.toLowerCase()}-${role}`;
  const sideCompleted = Promise.withResolvers<unknown>();
  const standin = serveStandin(cleanup, (url, body, request) => {
    switch (url.pathname) {
      case "/fixture/side-completed":
        sideCompleted.resolve(body.error);
        return new Response(null, { status: 204 });
      case "/anthropic/v1/messages":
        starts += 1;
        if (overloadFirst && starts === 1) {
          return Response.json(
            { type: "error", error: { type: "overloaded_error", message: "Overloaded" } },
            { status: 529, headers: { "retry-after-ms": "50", "x-should-retry": "false" } }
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
        if (
          request.headers.get("Authorization") !== `Bearer ${claimSecret}` ||
          request.headers.get("Legion-Claim") !== claimToken()
        )
          return new Response(null, { status: 403 });
        return Response.json({
          issues: {
            [root]: {
              tree: root,
              phase: "accepting",
              status: "in_progress",
              priority: null,
              resolvedPriority: null,
              goal: { openedAt: "2026-12-01T00:00:00Z", nextCheckAt: "2026-12-01T01:00:00Z" },
              plan: { document: "plan", version: planVersion, source: "document" },
              tasks: [{ id: `task-plan-${planVersion}`, state: "running" }],
            },
          },
        });
    }
    if (url.pathname.startsWith("/api/v1/")) {
      if (request.headers.get("Authorization") !== `Bearer ${dispatchSecret}`) {
        return new Response(null, { status: 403 });
      }
      if (url.pathname === `/api/v1/issues/${root}`) {
        return Response.json({ primary_artifact_id: "spec" });
      }
      if (url.pathname === "/api/v1/artifacts/spec") return Response.json({ slug: "spec" });
      if (url.pathname === "/api/v1/artifacts/plan") return Response.json({ slug: "plan" });
      if (url.pathname === "/api/v1/artifacts/spec/reviews") {
        return Response.json([
          { version, state: "approved", kind: "person", actor: { kind: "user", id: "approver" } },
        ]);
      }
      if (url.pathname === `/api/v1/artifacts/spec/versions/${version}`) {
        return Response.json({
          number: version,
          markdown: `## Summary\n\nSpec version ${version}.`,
          blocks: [],
        });
      }
      if (url.pathname === `/api/v1/artifacts/plan/versions/${planVersion}`) {
        return Response.json({ number: planVersion, markdown: "Private plan text.", blocks: [] });
      }
      if (url.pathname === `/api/v1/issues/${root}/artifacts/goal-check-md/text`) {
        return Response.json({ version: 1, markdown: "## Outcome\n\nThe board was reviewed." });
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
    "retry:",
    "  enabled: true",
    "  maxRetries: 1",
    "  baseDelayMs: 50",
  ]);

  function open(options: { role?: string; issue?: string; resume?: string } = {}) {
    role = options.role ?? "architect";
    issue = options.issue ?? root;
    let observe: ((frame: object) => void) | undefined;
    const rpc = spawnRpc(
      binary,
      {
        extensions: [bridge, path.resolve(import.meta.dir, "..")],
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
        ...(options.resume === undefined ? {} : { args: ["--resume", options.resume] }),
        onFrame: (frame) => observe?.(frame),
      },
      cleanup
    );
    return {
      async step(
        label: string,
        command: Record<string, unknown>,
        completion: "run" | "response" | "side" = "run"
      ) {
        const start = requests.length;
        const ended = Promise.withResolvers<void>();
        observe = (frame) => {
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
        rpc.send({ ...command, id: label });
        await settled(label, Promise.race([ended.promise, rpc.closed]));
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
    resumeId: () => resumeId(sessions),
    registrations: () => requests.filter(({ path }) => path === "/legion/v1/claims/register"),
    stateReads: () => requests.filter(({ path }) => path === "/legion/v1/state").length,
    advanceSpec: () => {
      version += 1;
    },
    advancePlan: () => {
      planVersion += 1;
    },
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
  "only the first main request after startup, compaction, restart or hand-off reads the goal",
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
    await pane.end();

    rig.advancePlan();
    const resumed = rig.open({ resume: await rig.resumeId() });
    expectContext(
      await resumed.step("after restart", { type: "prompt", message: "After restart." }),
      4,
      8
    );
    await resumed.end();

    rig.advanceSpec();
    const handedOff = rig.open();
    expectContext(
      await handedOff.step("new session", { type: "prompt", message: "After hand-off." }),
      5,
      8
    );
    expectNoContext(
      await handedOff.step("next wake", { type: "prompt", message: "/phase-finished" })
    );
    await handedOff.end();
    expect(rig.stateReads()).toBe(4);
    const sessions = rig.registrations().map((registration) => registration.body.sessionId);
    expect(sessions).toHaveLength(3);
    expect(typeof sessions[0]).toBe("string");
    expect(typeof sessions[2]).toBe("string");
    expect(sessions[0]).toBe(sessions[1]);
    expect(sessions[2]).not.toBe(sessions[0]);
  },
  timeout
);

test.skipIf(skip)(
  "a provider retry gets the goal context until the first answer",
  async () => {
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
    await pane.end();
  },
  timeout
);

test.skipIf(skip)(
  "a phase worker and a child architect make no goal context read",
  async () => {
    const rig = await startRig();
    for (const options of [{ role: "tester" }, { issue: "GOAL-2" }]) {
      const pane = rig.open(options);
      expectNoContext(
        await pane.step("role prompt", { type: "prompt", message: "Work on the issue." })
      );
      await pane.end();
    }
    expect(rig.registrations()).toHaveLength(2);
    expect(rig.stateReads()).toBe(0);
  },
  timeout
);

test("a new compaction reads even when the previous anchor survives; a closed goal adds nothing", async () => {
  const hook = createGoalContextHook();
  const message = { role: "user", timestamp: 1 };
  const branch = [{ type: "message", id: "anchor", message }];
  let reads = 0;
  const request = {
    sessionID: "session",
    branch,
    messages: [message],
    compacting: false,
    read: async () => {
      reads += 1;
      return reads === 1
        ? { kind: "read" as const, at: "2026-12-01T00:00:00Z", text: `${marker}\nFirst read.` }
        : { kind: "closed" as const };
    },
  };
  expect(await hook.read(request)).toHaveLength(2);
  hook.replyCompleted(request.sessionID, "stop");
  expect(await hook.read(request)).toBeUndefined();
  expect(reads).toBe(1);
  const compacted = { ...request, branch: [...branch, { type: "compaction", id: "cut" }] };
  expect(await hook.read({ ...compacted, compacting: true })).toBeUndefined();
  expect(reads).toBe(1);
  expect(await hook.read(compacted)).toBeUndefined();
  expect(reads).toBe(2);
  expect(await hook.read(compacted)).toBeUndefined();
  expect(reads).toBe(2);
});
