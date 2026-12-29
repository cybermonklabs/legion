import { isDispatchAct } from "./graph/act.ts";
import { ArgsError, type Flags, parseFlags, shellArg, TRACKED_BY } from "./graph/args.ts";
import { graphAskLine } from "../../skills/owner-proxy/scripts/lib/ask-marker.ts";
import type { GraphConfig, Mode } from "../../skills/owner-proxy/scripts/lib/graph-config.ts";
import {
  CoverageUnreadable,
  type GhGet,
  type PullRequest,
  reviewCoverage,
} from "./graph/coverage.ts";
import type { RunCtx } from "./graph/ctx.ts";
import type { GraphAct, GraphEntry } from "./graph/entry.ts";
import { recordFacts } from "./graph/frontmatter.ts";
import type { RecordChange } from "./graph/record-edit.ts";
import type { DispatchGet } from "../../skills/owner-proxy/scripts/lib/commands.ts";
import { runWrite, type ShownRecord, showRecord, type WriteResult } from "./graph/writer.ts";

export interface GraphCliDeps {
  run: RunCtx;
  readConfig: (path?: string) => Promise<GraphConfig>;
  readEntry: (id: string) => Promise<GraphEntry[]>;
  appendEntry: (entry: GraphEntry) => Promise<void>;
  now: () => Date;
  gh: GhGet;
  dispatchGet: DispatchGet;
  modeOf: (owner: string, repo: string) => Promise<{ mode: Mode; project: string | null }>;
  orgs: readonly string[];
  teams: readonly string[];
}

const EXIT: Record<string, number> = {
  written: 0,
  unchanged: 0,
  confirmed: 0,
  requeued: 0,
  usage: 2,
  stale: 3,
  refused: 4,
  not_written: 5,
  unknown: 6,
};

function answer(out: Record<string, unknown>, code: number): number {
  console.log(JSON.stringify(out));
  return code;
}

function usage(error: string): number {
  return answer({ result: "usage", error }, EXIT.usage as number);
}

const WRITE_FLAGS = [
  "--path",
  "--expect-sha256",
  "--entry",
  "--status",
  "--tracked-by",
  "--remove-tracked-by",
  "--quote",
  "--source",
  "--tier",
  "--note",
];

function linksOf(found: Flags, name: string): string[] {
  const urls = found.all(name);
  for (const url of urls) {
    if (!TRACKED_BY.test(url)) {
      throw new ArgsError(`${name} takes an https:// or dispatch:// reference, not ${url}`);
    }
  }
  return urls;
}

function changeOf(found: Flags, entry: string, reversing: boolean): RecordChange {
  const change: RecordChange = {};
  const status = found.one("--status");
  if (status !== undefined) change.status = status;
  const adds = linksOf(found, "--tracked-by");
  if (adds.length > 0) change.addTrackedBy = adds;
  const removes = linksOf(found, "--remove-tracked-by");
  if (removes.length > 0) change.removeTrackedBy = removes;
  const quote = found.one("--quote");
  const source = found.one("--source");
  const tier = found.one("--tier");
  if (quote !== undefined || source !== undefined || tier !== undefined) {
    if (quote === undefined || source === undefined || tier === undefined) {
      throw new ArgsError("--quote, --source and --tier go together");
    }
    if (!/^\d+$/.test(tier)) throw new ArgsError(`--tier takes a whole number, not ${tier}`);
    change.addQuote = { quote, source, tier: Number(tier) };
  }
  if (reversing) change.note = `Reversed at the owner's word: owner proxy entry ${entry}`;
  else {
    const note = found.one("--note");
    if (note !== undefined) change.note = note;
  }
  return change;
}

function reversalOf(found: Flags, path: string, entry: string) {
  return (before: ShownRecord, shaAfter: string): string => {
    const parts = [
      "graph.ts reverse",
      `--path ${shellArg(path)}`,
      `--expect-sha256 ${shellArg(shaAfter)}`,
      `--entry ${shellArg(entry)}`,
    ];
    const front = recordFacts(before.text).front;
    const status = found.one("--status");
    const was = front.status;
    if (status !== undefined && typeof was === "string" && was !== status) {
      parts.push(`--status ${shellArg(was)}`);
    }
    const held = Array.isArray(front.tracked_by) ? front.tracked_by : [];
    for (const url of found.all("--tracked-by")) {
      if (!held.includes(url)) parts.push(`--remove-tracked-by ${shellArg(url)}`);
    }
    return parts.join(" ");
  };
}

async function writeCommand(
  argv: string[],
  deps: GraphCliDeps,
  reversing: boolean
): Promise<number> {
  const found = parseFlags(argv, WRITE_FLAGS);
  const path = found.one("--path");
  const expect = found.one("--expect-sha256");
  const entry = found.one("--entry");
  if (path === undefined || expect === undefined || entry === undefined) {
    return usage("--path, --expect-sha256 and --entry are required");
  }
  const result: WriteResult = await runWrite(deps.run, {
    path,
    expect,
    entry,
    change: changeOf(found, entry, reversing),
    reverseOf: reversing ? undefined : reversalOf(found, path, entry),
  });
  return answer({ ...result }, EXIT[result.result] as number);
}

async function readCommand(argv: string[], deps: GraphCliDeps): Promise<number> {
  const path = parseFlags(argv, ["--path"]).one("--path");
  if (path === undefined) return usage("--path is required");
  const shown = await showRecord(deps.run, path);
  if (!shown.ok) return answer({ result: "not_written", path }, EXIT.not_written as number);
  const facts = recordFacts(shown.text);
  return answer(
    {
      path,
      sha256: shown.sha256,
      text: shown.text,
      front: facts.front,
      pointers: facts.pointers,
      github: facts.github,
      dispatch: facts.dispatch,
      ask_line: graphAskLine(path),
    },
    0
  );
}

const CONFIRMED = "write confirmed by settle-unknown";
const REQUEUED = "write did not land; the next wake judges the item again";
const RESUMED = "write did not land; the next wake writes the act this entry holds again";
const MADE = "the act is made; the next wake writes its link";
const UNMADE = "the act was not made; the next wake judges the item again";
const ASK_ID = /\/ask\/([0-9a-f-]{36})$/;

function actMadeAt(act: GraphAct | null, where: string): GraphAct {
  if (!TRACKED_BY.test(where)) {
    throw new ArgsError(`--made takes an https:// or dispatch:// reference, not ${where}`);
  }
  if (act?.type === "hand_on") return { ...act, url: where, tracked_by: where };
  if (act?.type === "ask") {
    const id = ASK_ID.exec(where)?.[1];
    if (id === undefined) {
      throw new ArgsError(`--made takes the ask's dispatch:// reference, not ${where}`);
    }
    return { ...act, ask_id: id, tracked_by: where };
  }
  throw new ArgsError("--made answers a hand_on or an ask; this entry holds neither");
}

async function settleCommand(argv: string[], deps: GraphCliDeps): Promise<number> {
  const found = parseFlags(argv, ["--entry", "--made"], ["--not-made"]);
  const id = found.one("--entry");
  if (id === undefined) return usage("--entry is required");
  const where = found.one("--made");
  const notMade = found.has("--not-made");
  if (where !== undefined && notMade)
    return usage("--made and --not-made are two answers; give one");
  const last = (await deps.readEntry(id)).at(-1);
  if (last === undefined) return usage(`no entry ${id}`);
  if (last.state !== "unknown") return usage(`entry ${id} is ${last.state}, not unknown`);
  const at = deps.now().toISOString();
  const unwritten = last.sha_expected === last.revision;
  if (!unwritten && (where !== undefined || notMade)) {
    return usage(`entry ${id} holds a write to confirm, not an act: give --entry alone`);
  }
  if (unwritten && where === undefined && !notMade) {
    return usage(
      `entry ${id} holds an act Dispatch did not confirm: give --made <url or ask reference> or --not-made`
    );
  }
  if (where !== undefined) {
    const act = actMadeAt(last.act, where);
    const made = { ...last, at, state: "in_progress" as const, act };
    await deps.appendEntry({
      ...made,
      sha_after: null,
      sha_expected: null,
      reverse: null,
      reason: MADE,
    });
    return answer({ result: "made", item: last.item, tracked_by: where }, 0);
  }
  if (notMade) {
    const again = { ...last, at, state: "retry" as const, verdict: null, act: null };
    await deps.appendEntry({
      ...again,
      sha_after: null,
      sha_expected: null,
      reverse: null,
      reason: UNMADE,
    });
    return answer({ result: "requeued", item: last.item }, 0);
  }
  const shown = await showRecord(deps.run, last.item);
  if (!shown.ok)
    return answer({ result: "not_written", item: last.item }, EXIT.not_written as number);
  const confirmed = shown.sha256 === last.sha_expected;
  const held = isDispatchAct(last.act);
  await deps.appendEntry({
    ...last,
    at,
    state: confirmed ? "final" : held ? "in_progress" : "retry",
    sha_after: confirmed ? last.sha_expected : null,
    sha_expected: confirmed ? last.sha_expected : null,
    reverse: confirmed ? last.reverse : null,
    reason: confirmed ? CONFIRMED : held ? RESUMED : REQUEUED,
  });
  return answer(
    { result: confirmed ? "confirmed" : "requeued", item: last.item, sha_now: shown.sha256 },
    0
  );
}

const PR = /^([A-Za-z0-9_.-]+)\/([A-Za-z0-9_.-]+)#(\d+)$/;

async function coveredCommand(
  argv: string[],
  deps: GraphCliDeps,
  configPath: string | undefined
): Promise<number> {
  const named = PR.exec(parseFlags(argv, ["--pr"]).one("--pr") ?? "");
  if (named === null) return usage("--pr <owner>/<repo>#<n> is required");
  const pr: PullRequest = {
    owner: named[1] as string,
    repo: named[2] as string,
    number: Number(named[3]),
  };
  const config = await deps.readConfig(configPath);
  try {
    const coverage = await reviewCoverage(
      pr,
      {
        orgs: deps.orgs,
        teams: deps.teams,
        ownerGithub: config.ownerGithub,
        ownerEmail: config.ownerEmail,
        recordsProject: config.recordsProject,
        modeOf: deps.modeOf,
      },
      deps.gh,
      deps.dispatchGet
    );
    return answer({ ...coverage }, 0);
  } catch (error) {
    if (!(error instanceof CoverageUnreadable)) throw error;
    return answer({ result: "unknown", error: error.message }, EXIT.unknown as number);
  }
}

export async function main(argv: string[], deps: GraphCliDeps): Promise<number> {
  const configPath = argv[0] === "--config" ? argv[1] : undefined;
  const rest = argv[0] === "--config" ? argv.slice(2) : argv;
  const [command, ...flags] = rest;
  try {
    if (command === "read") return await readCommand(flags, deps);
    if (command === "write") return await writeCommand(flags, deps, false);
    if (command === "reverse") return await writeCommand(flags, deps, true);
    if (command === "settle-unknown") return await settleCommand(flags, deps);
    if (command === "covered") return await coveredCommand(flags, deps, configPath);
  } catch (error) {
    if (!(error instanceof ArgsError)) throw error;
    return usage(error.message);
  }
  return usage(`unknown subcommand ${command ?? ""}`);
}
