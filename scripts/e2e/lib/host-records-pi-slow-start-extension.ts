import { appendFileSync } from "node:fs";
import { join } from "node:path";

interface ExtensionApi {
  on(event: "session_start", handler: () => Promise<void>): void;
}

/** Makes the start of Oh My Pi long, as slow tool servers do. It loads after the plugin, so the plugin's own start has ended by then. */
export default function slowStart(pi: ExtensionApi): void {
  const evidence = process.env.LEGION_HOST_RECORDS_PROOF_DIR;
  const ms = Number(process.env.HOST_RECORDS_SLOW_START_MS);
  if (evidence === undefined || !(ms > 0)) throw new Error("The slow start has no directory or no length");
  pi.on("session_start", async () => {
    const from = Date.now();
    await Bun.sleep(ms);
    appendFileSync(join(evidence, "slow-start.jsonl"), `${JSON.stringify({ from, to: Date.now() })}\n`);
  });
}
