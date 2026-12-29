import { registerCommand } from "./cli.ts";
import { runStart, runStatus, runStop } from "./lifecycle.ts";
import { wakeCommand } from "./wake.ts";

export function registerLoopCommands(): void {
  registerCommand("start", runStart);
  registerCommand("stop", runStop);
  registerCommand("status", runStatus);
  registerCommand("wake", wakeCommand);
}
