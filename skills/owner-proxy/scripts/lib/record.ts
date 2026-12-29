import { parseArgs } from "node:util";
import { loadConfig } from "./config.ts";
import { parseEntry } from "./entry.ts";
import { openLedger } from "./ledger.ts";

export async function recordCommand(args: string[], configPath?: string) {
  const { values } = parseArgs({
    args,
    options: {
      "entry-json": { type: "string" },
      ledger: { type: "string" },
    },
  });
  if (values["entry-json"] !== "-")
    throw new Error("Use --entry-json - to read the entry from stdin");
  const raw: unknown = JSON.parse(await Bun.stdin.text());
  const ref = values.ledger ?? loadConfig(configPath).ledger;
  return { entry: await openLedger(ref).append(parseEntry(raw)) };
}
