// One record behind the real graph.ts writer, for performAct tests.
import type { ActDeps } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/act.ts";
import {
  type GraphAct,
  type GraphEntry,
  type GraphVerdict,
  parseGraphEntry,
} from "../../../../skills/owner-proxy/scripts/kinds/graph-items/entry.ts";
import { sha256Hex } from "../../../../skills/owner-proxy/scripts/kinds/graph-items/frontmatter.ts";
import { cli, fakeCtx, RECORD } from "./graph-cli.ts";
import { entry, NOW, work } from "./graph-kind.ts";

export const PATH = "q/a.md";
export const H = sha256Hex(RECORD);
export const ITEM = work(PATH, { mode: "decide", revision: H });
export const MADE = "https://dispatch.example/issues/REC-9";
export const HAND_ON = { type: "hand_on", via: "issue", url: "", to: "legion", tracked_by: "" };
export const NEW_LINK = { type: "link", urls: ["https://dispatch.example/issues/ACME-4"] };
export const OPTIONS = { dryRunAsks: false };

export const judgedOf = (act: GraphAct) =>
  entry({
    id: ITEM.entry_id,
    item: PATH,
    mode: "decide",
    state: "final",
    verdict: act.type as GraphVerdict,
    act,
    evidence: ["slack:C1/1"],
    reason: "Tracked.",
  });

// When `lose` holds, the first final row's append fails.
export function world(put: Parameters<typeof fakeCtx>[1] = {}, lose = true) {
  const ctx = fakeCtx({ [PATH]: RECORD }, put);
  const calls: string[] = [];
  const rows: GraphEntry[] = [];
  const plans: string[] = [];
  const deps: ActDeps = {
    graph: async (argv: string[]) => {
      const planned = argv.at(-1) === "--dry-run";
      calls.push(planned ? "plan" : `graph ${argv[0]}`);
      const { code, json } = await cli(argv, ctx);
      if (planned) plans.push(String(json.sha_expected));
      return { code, json };
    },
    dispatch: async (argv: string[]) => {
      calls.push(`dispatch ${argv[0]}`);
      return { code: 0, stdout: `Created REC-9: Renew a → ${MADE}\n` };
    },
    appendEntry: async (e: GraphEntry) => {
      if (e.state === "final" && lose) {
        lose = false;
        calls.push("final lost");
        throw new Error("the day document refused the append");
      }
      calls.push(e.state);
      rows.push(parseGraphEntry(e));
    },
    now: () => NOW,
    repoProjects: new Map<string, string>(),
  };
  return { ctx, calls, rows, plans, deps };
}

// The argv of a printed reverse command, whose quoted words hold no space.
export function argvOf(command: string): string[] {
  return command
    .split(" ")
    .slice(1)
    .map((word) => word.replace(/^'(.*)'$/, "$1"));
}
