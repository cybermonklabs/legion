import { existsSync } from "node:fs";
import { join } from "node:path";
import { parseScriptArgs } from "./args.ts";
import { lines } from "./lines.ts";

const cuts = 12;
const kindsAtMost = 3;
const kept = "packages/envoy/internal/dispatch/pmdoc/testdata/diffcorpus";
const rounds = ["lines", "letters", "letters", "letters"] as const;

interface Fault {
  state: string;
  kind: string;
  head: { id: string; md: string; doc?: object };
}

interface Shortened {
  fault: string;
  md: string;
}

function* without(units: readonly string[]): Generator<string> {
  const step = Math.max(1, Math.ceil(units.length / cuts));
  for (let from = 0; from < units.length; from += step) {
    for (let to = from + step; to < units.length + step; to += step) {
      const kept = [...units.slice(0, from), ...units.slice(to)];
      if (kept.length > 0) yield kept.join("");
    }
  }
}

export function shorterTexts(md: string, round: number): string[] {
  return [...new Set(without(rounds[round] === "lines" ? md.split(/(?<=\n)/) : [...md]))];
}

const byLength = (a: string, b: string) => a.length - b.length || (a < b ? -1 : 1);

function textsByFault(report: string): Map<string, string[]> {
  const found = new Map<string, string[]>();
  for (const line of lines(report)) {
    const { state, kind, head } = JSON.parse(line) as Fault;
    if (state === "HELD" || head.md === "") continue;
    const fault = `${state} ${kind}`;
    found.set(fault, [...(found.get(fault) ?? []), head.md]);
  }
  for (const texts of found.values()) texts.sort(byLength);
  return found;
}

export function shortestDocuments(report: string): Shortened[] {
  const found = new Map<string, string[]>();
  for (const line of lines(report)) {
    const { state, kind, head } = JSON.parse(line) as Fault;
    if (state === "HELD") continue;
    const fault = `${state} ${kind}`;
    found.set(fault, [...(found.get(fault) ?? []), head.doc ? JSON.stringify(head.doc) : ""]);
  }
  return [...found]
    .filter(([, documents]) => documents.every(Boolean))
    .slice(0, kindsAtMost)
    .map(([fault, documents]) => ({ fault, md: documents.sort(byLength)[0] }));
}

export function shortened(reports: readonly string[]): Shortened[] {
  const [first, ...later] = reports.map(textsByFault);
  return [...first].slice(0, kindsAtMost).map(([fault, [start]]) => {
    let md = start;
    later.forEach((found, round) => {
      const tried = new Set(shorterTexts(md, round));
      md = found.get(fault)?.find((text) => tried.has(text)) ?? md;
    });
    return { fault, md };
  });
}

if (import.meta.main) {
  const usage = "usage: bun shorten.ts [--keep] <directory of differential.sh>";
  const { positionals, values } = parseScriptArgs(usage, {
    options: { keep: { type: "boolean", default: false } },
    allowPositionals: true,
  });
  const [out, ...more] = positionals;
  if (!out || more.length > 0) {
    console.error(usage);
    process.exit(2);
  }
  const reports = [out, ...rounds.map((_, round) => join(out, "shorter", String(round)))]
    .map((at) => join(at, "report.jsonl"))
    .filter((report) => existsSync(report));
  const found = shortened(reports);
  if (!values.keep) {
    const texts = new Set(found.flatMap(({ md }) => shorterTexts(md, reports.length - 1)));
    for (const md of texts) console.log(JSON.stringify({ id: "shorter", md }));
  } else {
    const quoted = (json: string) => `<<< '${json.replaceAll("'", "\\u0027")}'`;
    for (const { fault, md } of found) {
      console.log(`${fault}, made shorter: ${JSON.stringify(md)}`);
      console.log(`  keep it: jq -rj . ${quoted(JSON.stringify(md))} > ${kept}/<name>.md`);
    }
    for (const { fault, md } of shortestDocuments(join(out, "report.jsonl"))) {
      console.log(`${fault}, only in documents that no text gives`);
      console.log(`  keep the shortest: jq . ${quoted(md)} > ${kept}/<name>.json`);
    }
  }
}
