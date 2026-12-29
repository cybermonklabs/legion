#!/usr/bin/env bun
// The graph writer of the graph_items kind:
//   bun <skill>/scripts/graph.ts [--config <path>] read|write|reverse|settle-unknown|covered ...
// It reads and appends the kind's entries in the `## graph_records` section of the day's
// record document of the records project, and writes graph records through ctx.
import { main } from "./kinds/graph-items/cli.ts";
import { graphDeps } from "./kinds/graph-items/deps.ts";
import { readProjectMap } from "./kinds/graph-items/projects.ts";
import { appendGraphRecord, readGraphRecords } from "./kinds/graph-items/records.ts";
import { ConfigError, effectiveMode, loadConfig, type ProxyConfig } from "./lib/config.ts";
import { openLedger } from "./lib/ledger.ts";

const argv = Bun.argv.slice(2);
let config: ProxyConfig;
try {
  config = loadConfig(argv[0] === "--config" ? argv[1] : undefined);
} catch (error) {
  if (!(error instanceof ConfigError)) throw error;
  console.log(JSON.stringify({ result: "usage", error: error.message }));
  process.exit(2);
}
const deps = graphDeps(config);
const project = config.graph.recordsProject;
const code = await main(argv, {
  run: deps.run,
  readConfig: async () => config.graph,
  readEntry: async (id) =>
    (await readGraphRecords(deps.dispatchGet, project)).filter((entry) => entry.id === id),
  appendEntry: (entry) => appendGraphRecord(deps, project, entry),
  now: deps.now,
  gh: deps.gh,
  dispatchGet: deps.dispatchGet,
  modeOf: async (owner, repo) => {
    const { repoProjects } = await readProjectMap(deps.dispatchGet);
    const found = repoProjects.get(`${owner}/${repo}`.toLowerCase()) ?? null;
    const records = await openLedger(config.ledger).readDays();
    const mode = effectiveMode(config, records, "code_owner_reviews", found ?? undefined);
    return { mode, project: found };
  },
  orgs: config.github.orgs,
  teams: config.github.teams,
});
process.exit(code);
