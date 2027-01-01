import { mkdir } from "node:fs/promises";
import { homedir } from "node:os";
import { join } from "node:path";
import { captureCommand } from "./commands.ts";
import { loadConfig } from "./config.ts";
import { runDailyLearning } from "./learning-daily.ts";
import { openLedger } from "./ledger.ts";
import { requireCurrentLedger, requireReportDestination } from "./lifecycle-location.ts";
import { remainingWakeMs, withWakeDeadline } from "./wake-deadline.ts";

export async function dailyRunCommand(args: string[], configPath?: string) {
  if (args.length) throw new Error("Usage: owner-proxy daily-run [--config <path>]");
  const config = loadConfig(configPath);
  await requireReportDestination(config);
  if (config.learning === "off") return { state: "off" };
  const ledger = requireCurrentLedger(config);
  const dir = join(
    process.env.XDG_STATE_HOME ?? join(homedir(), ".local", "state"),
    "legion",
    "owner-proxy"
  );
  await mkdir(dir, { recursive: true, mode: 0o700 });
  const lock = join(dir, `learning-${Bun.hash(ledger).toString(16)}.lock`);
  return withWakeDeadline({}, async () => {
    const worker = [process.execPath, import.meta.path, config.path];
    const result = await captureCommand(["flock", "-n", "-E", "73", "-F", lock, ...worker], {
      timeoutMs: remainingWakeMs(),
    });
    if (result.code === 73) return { state: "running" };
    if (result.code !== 0)
      throw new Error(result.stderr.trim() || "The daily learning worker did not complete");
    return JSON.parse(result.stdout);
  });
}

if (import.meta.main) {
  try {
    const startedAt = new Date();
    const [, , configPath] = process.argv;
    if (!configPath) throw new Error("Daily learning needs a config");
    const day = startedAt.toISOString().slice(0, 10);
    const config = loadConfig(configPath);
    await requireReportDestination(config);
    const ledger = openLedger(requireCurrentLedger(config));
    const result = await withWakeDeadline({}, () =>
      runDailyLearning(config, ledger, day, startedAt)
    );
    console.log(JSON.stringify(result));
  } catch (error) {
    process.exitCode = 1;
    console.error(error instanceof Error ? error.message : String(error));
  }
}
