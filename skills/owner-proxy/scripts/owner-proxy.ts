import { registerCommand, runCommand } from "./lib/cli.ts";
import { judgeCommand } from "./lib/judge.ts";
import { registerLoopCommands } from "./lib/loop-commands.ts";
import { prepareDispatchPackets } from "./lib/prepare-dispatch-packets.ts";
import type { WorkItem } from "./kinds/registry.ts";
import { recordCommand } from "./lib/record.ts";

registerCommand("judge", (args, configPath) => judgeCommand<WorkItem>(args, configPath, {
  preparePackets: prepareDispatchPackets,
}));
registerCommand("record", recordCommand);
registerLoopCommands();

await runCommand(Bun.argv.slice(2));
