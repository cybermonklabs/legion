import type { WorkItem } from "./kinds/registry.ts";
import { registerCommand, runCommand } from "./lib/cli.ts";
import { captureKeyedDispatchCreate } from "./lib/commands.ts";
import { judgeCommand } from "./lib/judge.ts";
import { readJudgeSpecGuidance } from "./lib/judge-spec-guidance.ts";
import { registerLoopCommands } from "./lib/loop-commands.ts";
import { prepareDispatchPackets } from "./lib/prepare-dispatch-packets.ts";
import { recordCommand } from "./lib/record.ts";
import { isolatedReportOrigin } from "./lib/report-destination.ts";
import { createSampleWakeAdapter } from "./lib/sample-wake-adapter.ts";
import { registerSpecRoundWork } from "./lib/spec-round-work.ts";
import { registerWakeHooks } from "./lib/wake-hooks.ts";

registerCommand("judge", (args, configPath) =>
  judgeCommand<WorkItem>(args, configPath, {
    preparePackets: async (work, config) => {
      if (work.kind === "approvals" || work.kind === "questions")
        return prepareDispatchPackets(work, config);
      if (!work.packetDir)
        throw new Error("A GitHub judge needs version-bound packets from its parent");
      return work.packetDir;
    },
  })
);
registerCommand("record", recordCommand);
registerLoopCommands();

registerWakeHooks(
  createSampleWakeAdapter({ dispatch: { captureKeyedDispatchCreate, isolatedReportOrigin } })
);
registerSpecRoundWork(readJudgeSpecGuidance);

await runCommand(Bun.argv.slice(2));
