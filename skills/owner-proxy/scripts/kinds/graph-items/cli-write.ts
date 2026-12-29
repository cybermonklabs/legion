import { isDispatchAct } from "./act.ts";
import { ArgsError, type Flags, parseFlags, shellArg, TRACKED_BY } from "./args.ts";
import { graphAskLine } from "../../lib/ask-marker.ts";
import type { GraphConfig, Mode } from "../../lib/graph-config.ts";
import { CoverageUnreadable, type GhGet, type PullRequest, reviewCoverage } from "./coverage.ts";
import type { RunCtx } from "./ctx.ts";
import type { GraphAct, GraphEntry } from "./entry.ts";
import { recordFacts } from "./frontmatter.ts";
import type { RecordChange } from "./record-edit.ts";
import type { DispatchGet } from "../../lib/commands.ts";
import { runWrite, type ShownRecord, showRecord, type WriteResult } from "./writer.ts";
import { answer, EXIT, type GraphCliDeps, usage } from "./cli.ts";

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

export async function writeCommand(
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

export async function readCommand(argv: string[], deps: GraphCliDeps): Promise<number> {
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
