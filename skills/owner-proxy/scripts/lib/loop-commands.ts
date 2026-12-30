import { registerCommand } from "./cli.ts";
import { switchLedgerCommand } from "./ledger-switch.ts";
import { runStart, runStatus, runStop } from "./lifecycle.ts";
import { wakeCommand } from "./wake.ts";
import { withWakeReportLimit } from "./wake-report-limit.ts";

export function registerLoopCommands(): void {
  registerCommand("start", runStart);
  registerCommand("stop", runStop);
  registerCommand("status", runStatus);
  registerCommand("wake", (args, configPath) =>
    withWakeReportLimit(() => wakeCommand(args, configPath))
  );
  registerCommand("switch-ledger", switchLedgerCommand);
}
