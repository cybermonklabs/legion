import { isMainThread, parentPort, Worker } from "node:worker_threads";
import { type LaunchTrialPrompt, trialLineageFor } from "./arm-prompt-exposure";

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
  const lookup = (sessionID: string) =>
    "resolveChild" in lineage && typeof lineage.resolveChild === "function"
      ? lineage.resolveChild(sessionID, 1000)
      : lineage.child(sessionID, roster.list());

  port.on("message", async (registered: boolean) => {
    if (registered) {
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

  test("a Task worker thread receives only arm metadata authorized by the host roster", async () => {
    const trial: LaunchTrialPrompt = {
      prompt: "Private root role.\n\nUse the revised instructions.",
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
    const roster = { list: () => [root, child, foreignRoot, foreignChild] };
    const lineage = trialLineageFor(roster);
    const unrelated = trialLineageFor({ list: () => [foreignRoot] });
    unrelated.register("foreign-root-session", { prompt: "Unrelated private prompt.", arms: [] });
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
}
