import { registerCommand } from "./cli.ts";
import { switchLedgerCommand } from "./ledger-switch.ts";
import { runStart, runStatus, runStop } from "./lifecycle.ts";
import { withLifecycleLock } from "./lifecycle-location.ts";
import { wakeCommand } from "./wake.ts";

export function registerLoopCommands(): void {
  registerCommand("start", (args, configPath) =>
    withLifecycleLock(configPath, () => runStart(args, configPath))
  );
  registerCommand("stop", (args, configPath) =>
    withLifecycleLock(configPath, () => runStop(args, configPath))
  );
  registerCommand("status", runStatus);
  registerCommand("wake", wakeCommand);
  registerCommand("switch-ledger", switchLedgerCommand);
}
