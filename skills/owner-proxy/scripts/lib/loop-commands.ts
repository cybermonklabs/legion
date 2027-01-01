import { registerCommand } from "./cli.ts";
import { switchLedgerCommand } from "./ledger-switch.ts";
import { runStart, runStatus, runStop } from "./lifecycle.ts";
import { wakeCommand } from "./wake.ts";

export function registerLoopCommands(): void {
  registerCommand("start", runStart);
  registerCommand("stop", runStop);
  registerCommand("status", runStatus);
  registerCommand("wake", wakeCommand);
  registerCommand("switch-ledger", switchLedgerCommand);
}
