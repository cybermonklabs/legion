import { registeredKind, type WorkItem } from "./kinds/registry.ts";
import { registerCommand, runCommand } from "./lib/cli.ts";
import { reconcileDailyFeedback, registerDailyCommands } from "./lib/daily-commands.ts";
import { scheduledDailyWakeWork } from "./lib/daily-schedule.ts";
import { judgeCommand } from "./lib/judge.ts";
import { registerLoopCommands } from "./lib/loop-commands.ts";
import { prepareDispatchPackets } from "./lib/prepare-dispatch-packets.ts";
import { recordCommand } from "./lib/record.ts";
import { registerWakeHooks } from "./lib/wake-hooks.ts";

registerCommand("judge", (args, configPath) =>
  judgeCommand<WorkItem>(args, configPath, {
    preparePackets: prepareDispatchPackets,
    registeredJudge: (kind) => registeredKind(kind)?.judge,
  })
);
registerCommand("record", recordCommand);
registerLoopCommands();
registerDailyCommands();
registerWakeHooks({ beforeWork: reconcileDailyFeedback, scheduledWork: scheduledDailyWakeWork });

await runCommand(Bun.argv.slice(2));
