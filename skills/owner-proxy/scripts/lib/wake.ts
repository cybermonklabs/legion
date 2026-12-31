import { parseArgs } from "node:util";
import { dispatchKindSources } from "../kinds/dispatch/source.ts";
import { type GitHubReviewDelivery, registerSource } from "../kinds/registry.ts";
import {
  ConfigError,
  loadConfig,
  type ProxyConfig,
  ReportDestinationConfigError,
} from "./config.ts";
import { asObject } from "./json.ts";
import type { openLedger } from "./ledger.ts";
import { stopForConfigError } from "./lifecycle.ts";
import { withLedgerLocationLock } from "./lifecycle-location.ts";
import { checkWakeDeadline, WakeDeadlineExceeded, withWakeDeadline } from "./wake-deadline.ts";
import { expiredWake } from "./wake-engine.ts";
import { runWakeCommand } from "./wake-runtime.ts";

for (const source of dispatchKindSources) registerSource(source);

function readDelivery(value: unknown): GitHubReviewDelivery {
  const { repository, number, at, action } = asObject(value) ?? {};
  if (
    typeof repository !== "string" ||
    !/^[\w.-]+\/[\w.-]+$/.test(repository) ||
    typeof number !== "number" ||
    !Number.isSafeInteger(number) ||
    number < 1 ||
    typeof at !== "string" ||
    !Number.isFinite(Date.parse(at)) ||
    typeof action !== "string" ||
    !action
  ) {
    throw new Error("The GitHub delivery must name a repository, pull request, time and action");
  }
  return { repository, number, at, action };
}

export async function wakeCommand(
  args: string[],
  configPath?: string,
  ledgerFor?: typeof openLedger
) {
  const now = new Date();
  try {
    return await withWakeDeadline({}, async () => {
      const { values } = parseArgs({ args, options: { "github-event-json": { type: "string" } } });
      const input = values["github-event-json"];
      if (input !== undefined && input !== "-")
        throw new Error("Use --github-event-json - to read a GitHub delivery");
      const githubDelivery = input ? readDelivery(JSON.parse(await Bun.stdin.text())) : undefined;
      checkWakeDeadline();
      let config: ProxyConfig;
      try {
        config = loadConfig(configPath);
      } catch (error) {
        checkWakeDeadline();
        if (!(error instanceof ConfigError) || error instanceof ReportDestinationConfigError)
          throw error;
        return withLedgerLocationLock(configPath, false, async () => {
          await stopForConfigError(configPath, error);
          return { stopped: true, error: error.message };
        });
      }
      return withLedgerLocationLock(config.path, false, () =>
        runWakeCommand(config, now, githubDelivery, ledgerFor)
      );
    });
  } catch (error) {
    if (error instanceof WakeDeadlineExceeded) return expiredWake();
    throw error;
  }
}
