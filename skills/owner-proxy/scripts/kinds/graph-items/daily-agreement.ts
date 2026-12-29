import type { GraphConfig } from "../../lib/graph-config.ts";
import type { GhGet } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";
import { DAY_MS } from "./day.ts";
import type { GraphEntry } from "./entry.ts";
import { OUTCOMES, outcomeEvents, type RecordOutcomes } from "./outcome.ts";
import { agreementOf, verdictOutcomes } from "./outcome-agreement.ts";
import { datedFacts } from "./outcome-facts.ts";
import { githubHistory, rfc3339 } from "./outcome-history.ts";
import type { DispatchGet } from "../../lib/commands.ts";

const AGREEMENT_LINE = "graph_items shadow, outcome within 7 days:";
const EPOCH = "1970-01-01T00:00:00Z";

export interface OutcomeDeps {
  ctx: RunCtx;
  get: DispatchGet;
  gh: GhGet;
  now: () => Date;
}

export function recordOutcomes(
  config: GraphConfig,
  deps: OutcomeDeps
): (path: string) => Promise<RecordOutcomes> {
  const who = { person: config.person, github: config.ownerGithub, email: config.ownerEmail };
  const history = githubHistory(config.repository, deps.gh);
  const facts = datedFacts(deps.ctx, deps.get, deps.gh);
  const read = new Map<string, Promise<RecordOutcomes>>();
  return (path) => {
    let known = read.get(path);
    if (known === undefined) {
      known = history(path, EPOCH, rfc3339(deps.now().getTime())).then((versions) =>
        outcomeEvents(path, versions, who, facts)
      );
      read.set(path, known);
    }
    return known;
  };
}

export async function agreementLine(
  entries: readonly GraphEntry[],
  outcomesOf: (path: string) => Promise<RecordOutcomes>,
  now: Date
): Promise<string> {
  const window = {
    from: new Date(now.getTime() - 14 * DAY_MS).toISOString(),
    to: new Date(now.getTime() - 7 * DAY_MS).toISOString(),
  };
  const rows = await verdictOutcomes(entries, outcomesOf, window);
  const unreadable = rows.find((row) => row.unreadable !== null)?.unreadable;
  if (typeof unreadable === "string") return `${AGREEMENT_LINE} unreadable: ${unreadable}`;
  const reading = agreementOf(rows);
  const classes = OUTCOMES.map(
    (o) => `${o} ${reading.byVerdict[o].agreed}/${reading.byVerdict[o].total}`
  ).join(", ");
  const undated = reading.undated === 0 ? "" : `; ${reading.undated} with an outcome of no date`;
  return `${AGREEMENT_LINE} ${reading.agreed} of ${reading.total} agree (${classes}); ${reading.none} with no outcome${undated}`;
}
