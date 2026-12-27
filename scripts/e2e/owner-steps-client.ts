import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { z } from "zod";
import {
  createPhaseHookEndpoint,
  phaseStallFile,
} from "../../packages/claude-envoy/src/legion-phase-hook";
import { answerLegionTool } from "../../packages/claude-envoy/src/legion-tool";
import { createLegionTool } from "../../packages/pi-legion/src/tools";
import { createPhaseReminder } from "../../packages/pi-shared/src/phase-reminder";
import { phaseStallEntryFrom } from "../../packages/pi-shared/src/phase-stall";
import { DEFAULT_STALL_LIMITS } from "../../packages/pi-shared/src/stall-limits";
import {
  answerRequest,
  branchHead,
  type HostRuntime,
  handoffReport,
} from "./owner-steps-client-calls";

const log = {
  debug: () => undefined,
  warn: (message: string, context?: Record<string, unknown>) =>
    console.error(
      `owner-steps-client: ${message}${context === undefined ? "" : ` ${JSON.stringify(context)}`}`
    ),
};

interface HostReminder {
  readonly waitDeclared: (id: string) => void;
  readonly news: (deliveryKey?: string) => Promise<void>;
}

function hostReminder(runtime: HostRuntime, host: string): HostReminder {
  const { client, claim, told } = runtime;
  const dir = runtime.stateDirectory();
  const reads: Pick<
    Parameters<typeof createPhaseReminder>[0],
    "claim" | "readOwed" | "readTask" | "reportNews" | "log"
  > = {
    claim: () => claim,
    readOwed: (input, signal) => client.owed(input, { signal }),
    readTask: (input, signal) => client.task(input, { signal }),
    reportNews: async (input, signal) => {
      const answer = await client.waitNews(input, { signal });
      told.push(answer);
      return answer;
    },
    log,
  };
  if (host === "omp") {
    const entryFile = join(dir, "legion-phase-stall-entry.json");
    const reminder = createPhaseReminder({
      ...reads,
      sendReminder: () => undefined,
      armTimer: () => undefined,
      saveEntry: (entry) => writeFileSync(entryFile, JSON.stringify(entry)),
      wakeChanged: () => undefined,
      publisher: async () => undefined,
      project: process.env.LEGION_PROJECT,
      limits: DEFAULT_STALL_LIMITS,
    });
    reminder.restore(
      existsSync(entryFile)
        ? phaseStallEntryFrom(JSON.parse(readFileSync(entryFile, "utf8")))
        : undefined
    );
    return reminder;
  }
  if (host === "claude") {
    return createPhaseHookEndpoint({
      ...reads,
      stateFile: phaseStallFile(dir, String(claim.sessionID)),
      booted: new Promise<void>(() => undefined),
      firstTurnStarted: () => undefined,
      sessionStateDirectory: () => dir,
      reportActivity: async () => undefined,
      inbox: async () => undefined,
      publish: undefined,
      env: process.env,
    });
  }
  throw new Error(`owner-steps-client: no host ${host}`);
}

async function hostTool(
  runtime: HostRuntime,
  host: string,
  input: Record<string, unknown>
): Promise<unknown> {
  const { client, claim } = runtime;
  const reminder = hostReminder(runtime, host);
  if (host === "omp") {
    const tool = createLegionTool({
      pi: { zod: z } as unknown as Parameters<typeof createLegionTool>[0]["pi"],
      daemon: () => client,
      session: () => ({
        kind: claim.role === "architect" ? "architect" : "phase-worker",
        ...claim,
      }),
      controllerGrant: async () => {
        throw new Error("owner-steps-client: no controller grant");
      },
      onUpdateAnswered: () => undefined,
      onWaitDeclared: (_context, id) => reminder.waitDeclared(id),
      env: process.env,
      handoffReport,
      branchHead,
      dispatch: async () => undefined,
    });
    const context = {} as Parameters<typeof tool.execute>[4];
    const result = await tool.execute("owner-steps-client", input, undefined, undefined, context);
    if (result.isError === true) {
      const [refusal] = result.content;
      throw new Error(refusal?.type === "text" ? refusal.text : "");
    }
    return result.details;
  }
  return answerLegionTool(
    { daemon: client, claim: () => claim, env: process.env, handoffReport, branchHead },
    input,
    {
      updateAnswered: () => undefined,
      sessionStateDirectory: runtime.stateDirectory,
      warn: (line) => console.error(line),
      waitDeclared: (id) => reminder.waitDeclared(id),
    }
  );
}

await answerRequest({
  tool: hostTool,
  news: (runtime, host, deliveryKey) => hostReminder(runtime, host).news(deliveryKey),
});
