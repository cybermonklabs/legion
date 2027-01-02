import { registerCommand, runCommand } from "./lib/cli.ts";
import { judgeCommand } from "./lib/judge.ts";
import { recordCommand } from "./lib/record.ts";

registerCommand("judge", judgeCommand);
registerCommand("record", recordCommand);

await runCommand(Bun.argv.slice(2));
