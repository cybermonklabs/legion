import { scrubProcessStreams } from "@legion/contracts/held-secrets";
import { stopOnSignals } from "../../../packages/claude-envoy/src/codex/codex-process-reads";
import {
  runCodexEnvoyServer,
  runCodexEnvoyStandby,
} from "../../../packages/claude-envoy/src/codex/codex-server";
import { installCodexStandbyLog } from "../../../packages/claude-envoy/src/codex/codex-standby";
import { exitProcess } from "../../../packages/claude-envoy/src/process-exit";

const args = process.argv.slice(2);
const standby = args[0] === "--codex-standby";
const codex = standby || args.join(" ") === "--host codex";

if (codex) stopOnSignals();

if (standby) installCodexStandbyLog();

scrubProcessStreams();

try {
  if (standby)
    await runCodexEnvoyStandby(Number(args[1]), args[2] ?? "", args[3] === "--from-hook");
  else await (codex ? runCodexEnvoyServer() : process.exit(2));
  await exitProcess(0);
} catch (error) {
  const message = error instanceof Error ? error.message : "unknown channel server failure";
  process.stderr.write(`Codex Envoy channel server failed: ${message}\n`);
  await exitProcess(1);
}
