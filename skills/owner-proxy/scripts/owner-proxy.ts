import { githubVerdictValidator, registerGitHubKinds } from "./kinds/github/register.ts";
import { registeredKind, type WorkItem } from "./kinds/registry.ts";
import { registerCommand, runCommand } from "./lib/cli.ts";
import { judgeCommand } from "./lib/judge.ts";
import { registerLoopCommands } from "./lib/loop-commands.ts";
import { prepareDispatchPackets } from "./lib/prepare-dispatch-packets.ts";
import { recordCommand } from "./lib/record.ts";

registerGitHubKinds();
registerCommand("judge", (args, configPath) =>
  judgeCommand<WorkItem>(args, configPath, {
    preparePackets: prepareDispatchPackets,
    registeredJudge: (kind) => registeredKind(kind)?.judge,
  })
);
registerCommand("record", (args, configPath) =>
  recordCommand(args, configPath, { verdictValidator: githubVerdictValidator })
);
registerLoopCommands();

await runCommand(Bun.argv.slice(2));
