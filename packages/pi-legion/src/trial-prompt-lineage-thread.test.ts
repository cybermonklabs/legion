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

type WorkerRequest =
  | boolean
  | { sessionID: string; runs?: number }
  | { proceed: true }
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
    if (typeof request === "object" && "proceed" in request) return;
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
      if (!beforeStart?.length || !beforeRequest?.length) {
        throw new Error("Legion did not register Task prompt and journal hooks");
      }
      const preparation = {
        prompt: "Read the repository.",
        systemPrompt: ["Ordinary Task policy."],
      };
      let prepared: unknown;
      for (let run = 0; run < (request.runs ?? 1); run++) {
        if (run > 0) {
          const proceed = Promise.withResolvers<unknown>();
          port.once("message", proceed.resolve);
          port.postMessage({ isMainThread, prepared, entries });
          await proceed.promise;
        }
        for (const hook of beforeStart) prepared = (await hook(preparation, context)) ?? prepared;
        for (const hook of beforeRequest) await hook({ payload: {} }, context);
      }
      port.postMessage({ isMainThread, prepared, entries });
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
  const { until } = await import("@legion/test-fixtures/wait");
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
      worker.once("message", answer.resolve);
      worker.once("error", answer.reject);
      worker.once("exit", (code) =>
        answer.reject(new Error(`Task worker exited with code ${code}`))
      );
      worker.postMessage(request);
      return await answer.promise;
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

  test("with no trial, a Task worker thread gets the default module with its root's issue key, asked of the host once", async () => {
    const modulePath = join(vendorDirectory(), "vendor-base.ts");
    await Bun.write(
      modulePath,
      'export const VERSION = "v-default";\n' +
        'export function vendorBase(blocks) { return ["VENDOR", ...blocks.slice(1)]; }\n' +
        "export function vendorBasePayload() { return undefined; }\n"
    );
    const lineage = trialLineageFor({ list: () => [root, child] });
    lineage.registerIssue("trial-root-session", "REPO-43");
    const asked: unknown[] = [];
    const lookups = new BroadcastChannel("legion:trial-prompt:lookup:v1");
    lookups.onmessage = ({ data }: { data: unknown }) => {
      if (Reflect.get(Object(data), "want") === "issue")
        asked.push(Reflect.get(Object(data), "sessionID"));
    };
    try {
      const answer = await requestOnWorker(
        { sessionID: "trial-child-session" },
        { LEGION_VENDOR_BASE: modulePath }
      );
      expect(vendorRecordsOf(answer)).toEqual([
        {
          experiment: null,
          arm: null,
          issueKey: "REPO-43",
          status: "applied",
          version: "v-default",
          surface: "system_prompt",
          transform: "vendor-base",
        },
      ]);
      expect(Reflect.get(Object(Reflect.get(Object(answer), "prepared")), "systemPrompt")).toEqual([
        "VENDOR",
      ]);
      await until("the worker's issue lookup reaches the host", () => asked.length > 0);
      expect(asked).toEqual(["trial-child-session"]);
    } finally {
      lookups.close();
      lineage.forget("trial-root-session");
    }
  });

  test("with no trial, a Task worker asks again at its next run when the host had no issue for it, and not at each request", async () => {
    const modulePath = join(vendorDirectory(), "vendor-base.ts");
    await Bun.write(
      modulePath,
      'export const VERSION = "v-default";\n' +
        'export function vendorBase(blocks) { return ["VENDOR", ...blocks.slice(1)]; }\n' +
        "export function vendorBasePayload() { return undefined; }\n"
    );
    const lineage = trialLineageFor({ list: () => [root, child] });
    const record = (issueKey: string | null) => ({
      experiment: null,
      arm: null,
      issueKey,
      status: "applied",
      version: "v-default",
      surface: "system_prompt",
      transform: "vendor-base",
    });
    const asked: unknown[] = [];
    const lookups = new BroadcastChannel("legion:trial-prompt:lookup:v1");
    lookups.onmessage = ({ data }: { data: unknown }) => {
      if (Reflect.get(Object(data), "want") === "issue")
        asked.push(Reflect.get(Object(data), "sessionID"));
    };
    const worker = new Worker(new URL(import.meta.url), {
      env: { LEGION_VENDOR_BASE: modulePath },
    });
    let answer = Promise.withResolvers<unknown>();
    worker.on("message", (message: unknown) => answer.resolve(message));
    worker.on("error", (error) => answer.reject(error));
    worker.on("exit", (code) => answer.reject(new Error(`Task worker exited with code ${code}`)));
    try {
      worker.postMessage({ sessionID: "trial-child-session", runs: 2 });
      expect(vendorRecordsOf(await answer.promise)).toEqual([record(null)]);
      lineage.registerIssue("trial-root-session", "REPO-43");
      answer = Promise.withResolvers<unknown>();
      worker.postMessage({ proceed: true });
      expect(vendorRecordsOf(await answer.promise)).toEqual([record(null), record("REPO-43")]);
      await until("the worker's second issue lookup reaches the host", () => asked.length >= 2);
      expect(asked).toEqual(["trial-child-session", "trial-child-session"]);
    } finally {
      lookups.close();
      lineage.forget("trial-root-session");
      await worker.terminate();
    }
  });
}
