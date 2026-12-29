import type { GraphConfig } from "../../../skills/owner-proxy/scripts/lib/graph-config.ts";
import { agreementLine } from "./daily-agreement.ts";
import { type ActedOnDeps, actedOnCostLine, type KeptRuns, modelCostLine } from "./daily-cost.ts";
import { modeLines, modesOfDay, statusLine, unknownWritesLine, wakesLine } from "./daily-counts.ts";
import type { GraphEntry } from "./entry.ts";
import type { RecordOutcomes } from "./outcome.ts";
import { printable } from "./print.ts";
import type { WakeRecord } from "./wakes.ts";

export interface GraphDailyInput {
  entries: readonly GraphEntry[];
  wakes: readonly WakeRecord[];
  kept: KeptRuns;
}

export interface GraphDailyDeps extends ActedOnDeps {
  outcomesOf: (path: string) => Promise<RecordOutcomes>;
}

export async function graphDailyLines(
  config: GraphConfig,
  day: string,
  input: GraphDailyInput,
  deps: GraphDailyDeps
): Promise<string[]> {
  const lines = [statusLine(config)];
  lines.push(...modeLines(config, input.entries, day));
  if (config.mode !== "off") lines.push(wakesLine(input.wakes, day));
  for (const mode of modesOfDay(config, input.entries, day)) {
    lines.push(modelCostLine(input.kept, mode, day));
  }
  if (config.mode !== "off") {
    lines.push(await actedOnCostLine(config, day, input.wakes, deps));
    if (config.mode === "shadow") {
      lines.push(await agreementLine(input.entries, deps.outcomesOf, deps.now()));
    }
  }
  const unknown = unknownWritesLine(input.entries);
  if (unknown !== null) lines.push(unknown);
  return lines.map(printable);
}
