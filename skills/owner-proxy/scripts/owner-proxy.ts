import { registerFollowCommand } from "./kinds/follow/command.ts";
import { githubVerdictValidator, registerGitHubKinds } from "./kinds/github/register.ts";
import type { WorkItem } from "./kinds/registry.ts";
import { registerCommand, runCommand } from "./lib/cli.ts";
import { judgeCommand } from "./lib/judge.ts";
import { registerLoopCommands } from "./lib/loop-commands.ts";
import { prepareDispatchPackets } from "./lib/prepare-dispatch-packets.ts";
import { recordCommand } from "./lib/record.ts";

registerGitHubKinds();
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
registerCommand("record", (args, configPath) =>
  recordCommand(args, configPath, { verdictValidator: githubVerdictValidator })
);
registerLoopCommands();
registerFollowCommand();

await runCommand(Bun.argv.slice(2));
