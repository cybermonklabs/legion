import { isMainThread, parentPort, Worker } from "node:worker_threads";
import type { PiApi, SessionContext } from "@legion/pi-shared/pi-types";
import { plugin } from "bun";
import {
  type LaunchTrialPrompt,
  systemPromptArmsVariable,
  trialLineageFor,
} from "./arm-prompt-exposure";

function agent(id: string, kind: "main" | "sub", sessionID: string, parentId?: string) {
  return {
    id,
    kind,
    ...(parentId === undefined ? {} : { parentId }),
    session: { sessionManager: { getSessionId: () => sessionID } },
  };
}

const root = agent("trial-root", "main", "trial-root-session");
const child = agent("trial-child", "sub", "trial-child-session", root.id);
const foreignRoot = agent("foreign-root", "main", "foreign-root-session");
const foreignChild = agent("foreign-child", "sub", "foreign-child-session", foreignRoot.id);

// The flags a test and its Task worker share while the test holds the root thread busy.
const rootBusy = 0;
const childReached = 1;

type WorkerRequest =
  | boolean
  | {
      readonly sessionID: string;
      /** The child's lookup bound; the product's own where unset. */
      readonly lookupMs?: number;
      /** Ends the child's session after its first request. */
      readonly endSession?: boolean;
      /**
       * Holds the root thread busy from before the child asks until the child has decided its
       * prompt ("prompt") or sent its first request ("request").
       */
      readonly busyRoot?: { readonly flags: Int32Array; readonly until: "prompt" | "request" };
    };

if (parentPort) {
  const port = parentPort;
  const roster = {
    list: () => [
      root,
      child,
      foreignRoot,
      // This worker's view cannot give its sibling a different parent or invent a new child.
      { ...foreignChild, parentId: root.id },
      agent("forged-child", "sub", "forged-child-session", root.id),
    ],
  };
  const lineage = trialLineageFor(roster);
  const lookup = async (sessionID: string) => {
    const asked = lineage.lookupChild(sessionID, 1_000);
    try {
      return await asked.answer;
    } finally {
      asked.close();
    }
  };

  port.on("message", async (request: WorkerRequest) => {
    if (typeof request === "object") {
      plugin({
        name: "trial-prompt-test-host",
        setup(build) {
          build.module("@oh-my-pi/pi-coding-agent", () => ({
            exports: { AgentRegistry: { global: () => roster } },
            loader: "object",
          }));
        },
      });
      // The workspace supplies the host module at run time through the plugin above.
      const {
        default: legionExtension,
        lateChildTrialSettledForTests,
        setLegionChildTrialLookupForTests,
      } = await import("../extensions/legion");
      setLegionChildTrialLookupForTests(request.lookupMs);
      const handlers = new Map<
        string,
        ((event: unknown, context: SessionContext) => Promise<unknown>)[]
      >();
      const entries: { customType: string; data: unknown }[] = [];
      const on: PiApi["on"] = (event, handler) => {
        const hooks = handlers.get(event) ?? [];
        hooks.push(handler as (event: unknown, context: SessionContext) => Promise<unknown>);
        handlers.set(event, hooks);
      };
      const promptHost = {
        on,
        registerCommand: () => {},
        appendEntry: (customType: string, data: unknown) => {
          entries.push({ customType, data });
        },
      } satisfies Pick<PiApi, "on" | "registerCommand" | "appendEntry">;
      legionExtension(promptHost as unknown as PiApi);
      const own = roster
        .list()
        .find((entry) => entry.session.sessionManager.getSessionId() === request.sessionID);
      if (!own) throw new Error(`No worker roster entry for ${request.sessionID}`);
      const context = {
        agent: { kind: own.kind, id: own.id },
        sessionManager: { getSessionId: () => request.sessionID },
      } as SessionContext;
      const beforeStart = handlers.get("before_agent_start");
      const beforeRequest = handlers.get("before_provider_request");
      const shutdown = handlers.get("session_shutdown");
      if (!beforeStart?.length || !beforeRequest?.length || !shutdown?.length) {
        throw new Error("Legion did not register Task prompt, journal and shutdown hooks");
      }
      const preparation = {
        prompt: "Read the repository.",
        systemPrompt: ["Ordinary Task policy."],
      };
      const busy = request.busyRoot;
      const reached = (flags: Int32Array) => {
        Atomics.store(flags, childReached, 1);
        Atomics.notify(flags, childReached);
      };
      if (busy) {
        port.postMessage("asking");
        Atomics.wait(busy.flags, rootBusy, 0);
      }
      let prepared: unknown;
      for (const hook of beforeStart) prepared = (await hook(preparation, context)) ?? prepared;
      let entriesAtReply: unknown[] | undefined;
      if (busy?.until === "prompt") {
        reached(busy.flags);
        await lateChildTrialSettledForTests();
        entriesAtReply = [...entries];
      }
      for (const hook of beforeRequest) await hook({ payload: {} }, context);
      if (busy?.until === "request") reached(busy.flags);
      if (request.endSession) for (const hook of shutdown) await hook({}, context);
      await lateChildTrialSettledForTests();
      port.postMessage({
        isMainThread,
        prepared,
        entries,
        ...(entriesAtReply === undefined ? {} : { entriesAtReply }),
      });
    } else if (request) {
      const [verified, foreign, forged] = await Promise.all([
        lookup("trial-child-session"),
        lookup("foreign-child-session"),
        lookup("forged-child-session"),
      ]);
      port.postMessage({ isMainThread, verified, foreign, forged });
    } else {
      port.postMessage(await lookup("trial-child-session"));
    }
  });
} else {
  // The Worker loads this file as its entry point, outside the test runner.
  const { expect, test } = await import("bun:test");
  // The shared wait imports `bun:test` too, which the Worker cannot load.
  const { settled, timeLeft } = await import("@legion/test-fixtures/wait");

  const trial: LaunchTrialPrompt = {
    arms: [
      {
        v: 1,
        live: {
          experiment: "prompt-trial",
          issueKey: "DEMO-43",
          arm: "new",
          intendedText: "Use the revised instructions.",
          surface: "system_prompt",
        },
      },
    ],
  };

  test("a Task worker thread receives only arm metadata authorized by the host roster", async () => {
    const roster = { list: () => [root, child, foreignRoot, foreignChild] };
    const lineage = trialLineageFor(roster);
    const unrelated = trialLineageFor({ list: () => [foreignRoot] });
    unrelated.attach("foreign-root-session");
    const worker = new Worker(new URL(import.meta.url), { env: {} });
    let answer = Promise.withResolvers<unknown>();
    worker.on("message", (message: unknown) => answer.resolve(message));
    worker.on("error", (error) => answer.reject(error));
    worker.on("exit", (code) => answer.reject(new Error(`Task worker exited with code ${code}`)));
    try {
      worker.postMessage(false);
      expect(await answer.promise).toBeUndefined();

      lineage.register("trial-root-session", trial);
      answer = Promise.withResolvers<unknown>();
      worker.postMessage(true);
      expect(await answer.promise).toEqual({
        isMainThread: false,
        foreign: undefined,
        forged: undefined,
        verified: { kind: "verified", rootSessionID: "trial-root-session", arms: trial.arms },
      });
    } finally {
      lineage.forget("trial-root-session");
      unrelated.forget("foreign-root-session");
      await worker.terminate();
    }
  });

  async function requestOnWorker(request: WorkerRequest, env: NodeJS.ProcessEnv = {}) {
    const worker = new Worker(new URL(import.meta.url), { env });
    try {
      const answer = Promise.withResolvers<unknown>();
      worker.on("message", (message: unknown) => {
        const busy = typeof request === "object" ? request.busyRoot : undefined;
        if (message !== "asking" || !busy) {
          answer.resolve(message);
          return;
        }
        Atomics.store(busy.flags, rootBusy, 1);
        Atomics.notify(busy.flags, rootBusy);
        // This thread answers the child's lookup, so the answer waits out this whole hold.
        if (Atomics.wait(busy.flags, childReached, 0, timeLeft()) === "timed-out") {
          answer.reject(new Error(`The Task child never reached its ${busy.until} step`));
        }
      });
      worker.once("error", answer.reject);
      worker.once("exit", (code) =>
        answer.reject(new Error(`Task worker exited with code ${code}`))
      );
      worker.postMessage(request);
      return await settled("the Task worker's report", answer.promise);
    } finally {
      await worker.terminate();
    }
  }

  // A root busy until the child reaches `until` outlasts any lookup bound.
  function busyRoot(until: "prompt" | "request") {
    return { flags: new Int32Array(new SharedArrayBuffer(8)), until } as const;
  }

  const lateTrialEntry = {
    customType: "experiments",
    data: {
      v: 1,
      live: { issueKey: null, ancestry: "unverified", rootSessionId: "trial-root-session" },
    },
  };

  test("the Task prompt hook uses the authenticated host reply without a manifest flag", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.register("trial-root-session", trial);
    try {
      // The bound outlasts the row, so only the host's reply decides the prompt.
      expect(
        await requestOnWorker({ sessionID: "trial-child-session", lookupMs: timeLeft() })
      ).toEqual({
        isMainThread: false,
        prepared: {
          systemPrompt: [
            "Ordinary Task policy.",
            "Use the revised instructions.",
            "Live instruction trial claim is active.",
          ],
          replaceSystemPromptPrefix: true,
        },
        entries: [
          {
            customType: "experiments",
            data: {
              v: 1,
              live: {
                experiment: "prompt-trial",
                issueKey: "DEMO-43",
                arm: "new",
                intendedText: "Use the revised instructions.",
                surface: "system_prompt",
                rootSessionId: "trial-root-session",
                ancestry: "verified",
              },
            },
          },
        ],
      });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("the Task prompt hook does not journal an unverified trial from a manifest flag and no host reply", async () => {
    // With no host to reply, the child's lookup settles only at its session's end.
    expect(
      await requestOnWorker(
        { sessionID: "trial-child-session", endSession: true },
        { [systemPromptArmsVariable]: "/nonexistent/trial.arms.json" }
      )
    ).toEqual({ isMainThread: false, prepared: undefined, entries: [] });
  });

  test("the Task prompt hook journals unverified ancestry when the host explicitly reports it", async () => {
    const disconnected = { ...child, parentId: "missing-parent" };
    const lineage = trialLineageFor({ list: () => [root, disconnected] });
    lineage.register("trial-root-session", trial);
    try {
      expect(await requestOnWorker({ sessionID: "trial-child-session" })).toEqual({
        isMainThread: false,
        prepared: undefined,
        entries: [
          {
            customType: "experiments",
            data: {
              v: 1,
              live: {
                issueKey: null,
                ancestry: "unverified",
                rootSessionId: "trial-root-session",
              },
            },
          },
        ],
      });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("a Task child whose busy root answers past the bound keeps its ordinary prompt and journals one unverified record", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.register("trial-root-session", trial);
    try {
      expect(
        await requestOnWorker({
          sessionID: "trial-child-session",
          lookupMs: 20,
          busyRoot: busyRoot("request"),
        })
      ).toEqual({ isMainThread: false, prepared: undefined, entries: [lateTrialEntry] });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("a late root answer that comes before the Task child's first request is journaled at that request", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.register("trial-root-session", trial);
    try {
      expect(
        await requestOnWorker({
          sessionID: "trial-child-session",
          lookupMs: 20,
          busyRoot: busyRoot("prompt"),
        })
      ).toEqual({
        isMainThread: false,
        prepared: undefined,
        entriesAtReply: [],
        entries: [lateTrialEntry],
      });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("a late no-trial answer journals nothing for the Task child", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.attach("trial-root-session");
    try {
      expect(
        await requestOnWorker({
          sessionID: "trial-child-session",
          lookupMs: 20,
          busyRoot: busyRoot("request"),
        })
      ).toEqual({ isMainThread: false, prepared: undefined, entries: [] });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("an ordinary Task worker gets no-trial only from its own host root", async () => {
    const list = () => [root, child, foreignRoot, foreignChild];
    const ordinary = trialLineageFor({ list });
    const optedIn = trialLineageFor({ list });
    try {
      if ("attach" in ordinary && typeof ordinary.attach === "function") {
        ordinary.attach("foreign-root-session");
      }
      expect(await requestOnWorker(false)).toBeUndefined();

      optedIn.register("trial-root-session", trial);
      expect(await requestOnWorker(true)).toMatchObject({
        isMainThread: false,
        verified: { kind: "verified", rootSessionID: "trial-root-session", arms: trial.arms },
        foreign: { kind: "no-trial" },
      });
      expect(await requestOnWorker({ sessionID: "foreign-child-session" })).toEqual({
        isMainThread: false,
        prepared: undefined,
        entries: [],
      });
    } finally {
      ordinary.forget("foreign-root-session");
      optedIn.forget("trial-root-session");
    }
  });
}
