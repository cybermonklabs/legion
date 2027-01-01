import { BroadcastChannel, isMainThread, parentPort, Worker } from "node:worker_threads";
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

type LateReplyStep = "prompt" | "request" | "shutdown" | "replacement" | "switch";

const lookupChannel = "legion:trial-prompt:lookup:v1";
const rootBusy = 0;
const childReached = 1;

type WorkerRequest =
  | boolean
  | { sessionID: string; late?: { flags: Int32Array; step: LateReplyStep } }
  | { issueOf: readonly string[] }
  | { assigneeOf: readonly string[] };

if (parentPort) {
  const port = parentPort;
  const roster = {
    list: () => [
      root,
      child,
      foreignRoot,
      { ...foreignChild, parentId: root.id },
      agent("forged-child", "sub", "forged-child-session", root.id),
    ],
  };
  const lineage = trialLineageFor(roster);
  const lookup = (sessionID: string) => lineage.resolveChild(sessionID);

  port.on("message", async (request: WorkerRequest) => {
    if (typeof request === "object" && "issueOf" in request) {
      port.postMessage({
        isMainThread,
        issues: await Promise.all(request.issueOf.map((sessionID) => lineage.issueOf(sessionID))),
      });
    } else if (typeof request === "object" && "assigneeOf" in request) {
      port.postMessage({
        isMainThread,
        assignees: await Promise.all(request.assigneeOf.map((issue) => lineage.assigneeOf(issue))),
      });
    } else if (typeof request === "object") {
      plugin({
        name: "trial-prompt-test-host",
        setup(build) {
          build.module("@oh-my-pi/pi-coding-agent/registry/agent-registry", () => ({
            exports: { AgentRegistry: { global: () => roster } },
            loader: "object",
          }));
        },
      });
      const { default: legionExtension } = await import("../extensions/legion");
      const handlers = new Map<
        string,
        ((event: unknown, context: SessionContext) => Promise<unknown>)[]
      >();
      const entries: { type: "custom"; customType: string; data: unknown }[] = [];
      const journal = () => entries.map(({ customType, data }) => ({ customType, data }));
      const on: PiApi["on"] = (event, handler) => {
        const hooks = handlers.get(event) ?? [];
        hooks.push(handler as (event: unknown, context: SessionContext) => Promise<unknown>);
        handlers.set(event, hooks);
      };
      const promptHost = {
        on,
        registerCommand: () => {},
        appendEntry: (customType: string, data: unknown) => {
          entries.push({ type: "custom", customType, data });
        },
      } satisfies Pick<PiApi, "on" | "registerCommand" | "appendEntry">;
      legionExtension(promptHost as unknown as PiApi);
      const own = roster
        .list()
        .find((entry) => entry.session.sessionManager.getSessionId() === request.sessionID);
      if (!own) throw new Error(`No worker roster entry for ${request.sessionID}`);
      let sessionID = request.sessionID;
      let context = {
        agent: { kind: own.kind, id: own.id },
        sessionManager: {
          getSessionId: () => sessionID,
          getSessionFile: () => undefined,
          getBranch: () => entries,
        },
      } as unknown as SessionContext;
      const beforeStart = handlers.get("before_agent_start");
      const beforeRequest = handlers.get("before_provider_request");
      const shutdown = handlers.get("session_shutdown");
      const sessionSwitch = handlers.get("session_switch");
      if (
        !beforeStart?.length ||
        !beforeRequest?.length ||
        !shutdown?.length ||
        !sessionSwitch?.length
      ) {
        throw new Error("Legion did not register Task prompt, request and lifecycle hooks");
      }
      const preparation = {
        prompt: "Read the repository.",
        systemPrompt: ["Ordinary Task policy."],
      };
      const lookups = new Map<
        string,
        { closed: boolean; settled: Promise<void>; settle(): void }
      >();
      const late = request.late;
      if (late) {
        const postMessage = BroadcastChannel.prototype.postMessage;
        BroadcastChannel.prototype.postMessage = function (message: unknown) {
          if (
            this.name === lookupChannel &&
            typeof message === "object" &&
            message !== null &&
            !("want" in message) &&
            "reply" in message &&
            typeof message.reply === "string"
          ) {
            const closed = Promise.withResolvers<void>();
            lookups.set(`${lookupChannel}:${message.reply}`, {
              closed: false,
              settled: closed.promise,
              settle: closed.resolve,
            });
          }
          return postMessage.call(this, message);
        };
        const close = BroadcastChannel.prototype.close;
        BroadcastChannel.prototype.close = function () {
          const result = close.call(this);
          const lookup = lookups.get(this.name);
          if (lookup) {
            lookup.closed = true;
            setImmediate(lookup.settle);
          }
          return result;
        };
        port.postMessage("asking");
        Atomics.wait(late.flags, rootBusy, 0);
      }
      const prepare = async () => {
        let prepared: unknown;
        for (const hook of beforeStart) prepared = (await hook(preparation, context)) ?? prepared;
        return prepared;
      };
      const sendRequest = async () => {
        for (const hook of beforeRequest) await hook({ payload: {} }, context);
      };
      const prepared = await prepare();
      if (!late) {
        await sendRequest();
        port.postMessage({ isMainThread, prepared, entries: journal() });
        return;
      }
      if (late.step === "request" || late.step === "shutdown" || late.step === "switch") {
        await sendRequest();
      }
      if (late.step === "shutdown") {
        for (const hook of shutdown) await hook({}, context);
      }
      if (late.step === "switch") {
        sessionID = "foreign-child-session";
        context = { ...context, agent: { kind: "sub", id: foreignChild.id } } as SessionContext;
        for (const hook of sessionSwitch) await hook({}, context);
      }
      let closedBeforeReplacement: boolean | undefined;
      if (late.step === "replacement") {
        const prior = [...lookups.values()];
        const replacement = prepare();
        closedBeforeReplacement = prior.every((lookup) => lookup.closed);
        await replacement;
      }
      const closedBeforeReply = [...lookups.values()].every((lookup) => lookup.closed);
      Atomics.store(late.flags, childReached, 1);
      Atomics.notify(late.flags, childReached);
      await Promise.all([...lookups.values()].map((lookup) => lookup.settled));
      const entriesAtReply = journal();
      if (late.step !== "shutdown") {
        await sendRequest();
        await sendRequest();
      }
      for (const hook of shutdown) await hook({}, context);
      port.postMessage({
        isMainThread,
        prepared,
        entriesAtReply,
        entries: journal(),
        ...((late.step === "shutdown" || late.step === "switch") && { closedBeforeReply }),
        ...(closedBeforeReplacement === undefined ? {} : { closedBeforeReplacement }),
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
  const { expect, test } = await import("bun:test");
  const { join } = await import("node:path");
  const { bunModuleRoot } = await import("@legion/test-fixtures/bun-module-root");
  const { fixtureSecret } = await import("@legion/test-fixtures/fixture-secret");
  const { refusingOrigin } = await import("@legion/test-fixtures/refused-port");
  const { temporaryDirectories } = await import("@legion/test-fixtures/temporary-directories");
  // The worker cannot load bun:test, which this helper imports.
  const { settled, timeLeft } = await import("@legion/test-fixtures/wait");
  const vendorDirectory = temporaryDirectories("vendor-base-thread", { root: bunModuleRoot() });

  async function vendorTrialEnvironment(): Promise<NodeJS.ProcessEnv> {
    const directory = vendorDirectory();
    await Bun.write(
      join(directory, "vendor-base.ts"),
      'export const VERSION = "v-thread";\n' +
        'export function vendorBase(blocks) { return ["VENDOR", ...blocks.slice(1)]; }\n' +
        "export function vendorBasePayload() { return undefined; }\n"
    );
    await Bun.write(
      join(directory, "trial.json"),
      JSON.stringify({
        experiment: "vendor-base-hook-4",
        startsAt: "2026-01-01T00:00:00Z",
        endsAt: "2099-01-01T00:00:00Z",
        arms: [
          { name: "current", weight: 1 },
          { name: "vendor", weight: 1 },
        ],
        vendorArm: "vendor",
        assignee: "person@example.com",
        module: "vendor-base.ts",
      })
    );
    return {
      LEGION_VENDOR_BASE_TRIAL: join(directory, "trial.json"),
      DISPATCH_URL: refusingOrigin(),
      DISPATCH_TOKEN: fixtureSecret("dsp"),
    };
  }

  const vendorRecordsOf = (answer: unknown) =>
    ((Reflect.get(Object(answer), "entries") ?? []) as { customType: string; data: unknown }[])
      .map((entry) => Reflect.get(Object(entry.data), "live"))
      .filter((live) => Reflect.get(Object(live), "transform") === "vendor-base");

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

  test("a Task worker thread asks the host for the issue its claimed root registered", async () => {
    const lineage = trialLineageFor({ list: () => [root, child, foreignRoot, foreignChild] });
    const unrelated = trialLineageFor({ list: () => [foreignRoot] });
    unrelated.registerIssue("foreign-root-session", "REPO-7");
    const asked = { issueOf: ["trial-child-session", "foreign-child-session"] };
    try {
      expect(await requestOnWorker(asked)).toEqual({
        isMainThread: false,
        issues: [undefined, undefined],
      });
      lineage.registerIssue("trial-root-session", "REPO-43");
      expect(await requestOnWorker(asked)).toEqual({
        isMainThread: false,
        issues: ["REPO-43", undefined],
      });
    } finally {
      lineage.forget("trial-root-session");
      unrelated.forget("foreign-root-session");
    }
    expect(await requestOnWorker(asked)).toEqual({
      isMainThread: false,
      issues: [undefined, undefined],
    });
  });

  test("a Task worker thread gets the assignee the host last read, and nothing for an issue never read", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.registerIssue("trial-root-session", "REPO-43");
    lineage.registerAssignee("REPO-43", "person@example.com");
    lineage.registerAssignee("REPO-44", undefined);
    try {
      expect(await requestOnWorker({ assigneeOf: ["REPO-43", "REPO-44", "REPO-99"] })).toEqual({
        isMainThread: false,
        assignees: ["person@example.com", null, undefined],
      });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  async function requestOnWorker(request: WorkerRequest, env: NodeJS.ProcessEnv = {}) {
    const worker = new Worker(new URL(import.meta.url), { env });
    try {
      const answer = Promise.withResolvers<unknown>();
      worker.on("message", (message: unknown) => {
        const late =
          typeof request === "object" && "sessionID" in request ? request.late : undefined;
        if (message !== "asking" || !late) {
          answer.resolve(message);
          return;
        }
        Atomics.store(late.flags, rootBusy, 1);
        Atomics.notify(late.flags, rootBusy);
        if (Atomics.wait(late.flags, childReached, 0, timeLeft()) === "timed-out") {
          answer.reject(new Error(`The Task child never reached its ${late.step} step`));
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

  test("the Task prompt hook uses the authenticated host reply without a manifest flag", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.register("trial-root-session", trial);
    try {
      expect(await requestOnWorker({ sessionID: "trial-child-session" })).toEqual({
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
    expect(
      await requestOnWorker(
        { sessionID: "trial-child-session" },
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

  const lateTrialEntry = {
    customType: "experiments",
    data: {
      v: 1,
      live: { issueKey: null, ancestry: "unverified", rootSessionId: "trial-root-session" },
    },
  };

  function lateRequest(step: LateReplyStep) {
    return {
      sessionID: "trial-child-session",
      late: { flags: new Int32Array(new SharedArrayBuffer(8)), step },
    };
  }

  test("a late trial answer after the Task child's first request journals one unverified record immediately", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.register("trial-root-session", trial);
    try {
      expect(await requestOnWorker(lateRequest("request"))).toEqual({
        isMainThread: false,
        prepared: undefined,
        entriesAtReply: [lateTrialEntry],
        entries: [lateTrialEntry],
      });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("a late trial answer before the Task child's first request journals only at that request", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.register("trial-root-session", trial);
    try {
      expect(await requestOnWorker(lateRequest("prompt"))).toEqual({
        isMainThread: false,
        prepared: undefined,
        entriesAtReply: [],
        entries: [lateTrialEntry],
      });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("a late unverified host answer gives the Task child no issue, arm or trial text", async () => {
    const lineage = trialLineageFor({ list: () => [root, { ...child, parentId: "missing" }] });
    lineage.register("trial-root-session", trial);
    try {
      expect(await requestOnWorker(lateRequest("request"))).toEqual({
        isMainThread: false,
        prepared: undefined,
        entriesAtReply: [lateTrialEntry],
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
      expect(await requestOnWorker(lateRequest("request"))).toEqual({
        isMainThread: false,
        prepared: undefined,
        entriesAtReply: [],
        entries: [],
      });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("a Task child with no root answer closes its lookup at shutdown and journals nothing", async () => {
    expect(
      await requestOnWorker(lateRequest("shutdown"), {
        [systemPromptArmsVariable]: "/nonexistent/trial.arms.json",
      })
    ).toEqual({
      isMainThread: false,
      prepared: undefined,
      entriesAtReply: [],
      entries: [],
      closedBeforeReply: true,
    });
  });

  test("a Task child's shutdown closes its lookup before a late trial answer can journal", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.register("trial-root-session", trial);
    try {
      expect(await requestOnWorker(lateRequest("shutdown"))).toEqual({
        isMainThread: false,
        prepared: undefined,
        entriesAtReply: [],
        entries: [],
        closedBeforeReply: true,
      });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("a new Task preparation closes an abandoned lookup before asking again", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.register("trial-root-session", trial);
    try {
      expect(await requestOnWorker(lateRequest("replacement"))).toEqual({
        isMainThread: false,
        prepared: undefined,
        entriesAtReply: [],
        entries: [lateTrialEntry],
        closedBeforeReplacement: true,
      });
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("a late Task answer cannot journal into a different session", async () => {
    const lineage = trialLineageFor({ list: () => [root, child, foreignRoot, foreignChild] });
    lineage.register("trial-root-session", trial);
    lineage.attach("foreign-root-session");
    try {
      expect(await requestOnWorker(lateRequest("switch"))).toEqual({
        isMainThread: false,
        prepared: undefined,
        entriesAtReply: [],
        entries: [],
        closedBeforeReply: true,
      });
    } finally {
      lineage.forget("trial-root-session");
      lineage.forget("foreign-root-session");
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

  test("a Task worker whose Dispatch read fails takes the assignee the host read, and its root's arm", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.registerIssue("trial-root-session", "REPO-43");
    lineage.registerAssignee("REPO-43", "person@example.com");
    try {
      const answer = await requestOnWorker(
        { sessionID: "trial-child-session" },
        await vendorTrialEnvironment()
      );
      expect(vendorRecordsOf(answer)).toEqual([
        expect.objectContaining({
          experiment: "vendor-base-hook-4",
          arm: "vendor",
          issueKey: "REPO-43",
          status: "applied",
          version: "v-thread",
        }),
      ]);
      expect(Reflect.get(Object(Reflect.get(Object(answer), "prepared")), "systemPrompt")).toEqual([
        "VENDOR",
      ]);
    } finally {
      lineage.forget("trial-root-session");
    }
  });

  test("a Task worker whose Dispatch read fails, with no read in the host, is left out", async () => {
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.registerIssue("trial-root-session", "REPO-43");
    try {
      const answer = await requestOnWorker(
        { sessionID: "trial-child-session" },
        await vendorTrialEnvironment()
      );
      expect(vendorRecordsOf(answer)).toEqual([
        expect.objectContaining({
          issueKey: "REPO-43",
          status: "excluded",
          detail: expect.stringContaining("assignee unknown"),
        }),
      ]);
    } finally {
      lineage.forget("trial-root-session");
    }
  });
}
