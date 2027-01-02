import { existsSync } from "node:fs";
import { join } from "node:path";
import { lines } from "./lines.ts";

const cuts = 12;
const kindsAtMost = 3;
const rounds = ["lines", "letters", "letters", "letters"] as const;

interface Fault {
  state: string;
  kind: string;
  head: { id: string; md: string };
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
  const [out, ...more] = process.argv.slice(2);
  if (!out || more.length > 0) {
    console.error("usage: bun shorten.ts <directory>");
    process.exit(2);
  }
  const reports = [out, ...rounds.map((_, round) => join(out, "shorter", String(round)))]
    .map((at) => join(at, "report.jsonl"))
    .filter((report) => existsSync(report));
  const round = reports.length - 1;
  const found = shortened(reports);
  if (round < rounds.length) {
    const texts = new Set(found.flatMap(({ md }) => shorterTexts(md, round)));
    for (const md of texts) console.log(JSON.stringify({ id: "shorter", md }));
  } else {
    for (const { fault, md } of found) {
      const text = JSON.stringify(md).replaceAll("'", "\\u0027");
      console.log(`${fault}, made shorter: ${JSON.stringify(md)}`);
      console.log(
        `  keep it: jq -rj . <<< '${text}' > packages/envoy/internal/dispatch/pmdoc/testdata/diffcorpus/<name>.md`
      );
    }
  }
}
