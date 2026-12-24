import { randomBytes } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { judgedOnce, listed } from "./run-files";
import { Judgment, type ScoreClause } from "./scored-runs-contracts";

export const PANELS = [1, 2] as const;
export type Panel = (typeof PANELS)[number];
export const panelFile = (panel: Panel) => `judgment-${panel}.json`;

export interface PanelVerdict {
  file: string;
  item: string;
  by: string;
  verdict: "pass" | "fail";
  why: string;
}

export const PANEL_LAYOUTS = ["map", "stored"] as const;
export type PanelLayout = (typeof PANEL_LAYOUTS)[number];

const judgeLink = (dir: string, run: string, judge: number | string) =>
  path.join(path.dirname(path.dirname(path.resolve(dir))), "panels", run, String(judge));

// A judge's directory has a random name and holds its input alone; the run's
// <runs dir>/../panels/<run>/<judge> link is the one record of whose it is.
export function judgeDirectory(
  runsDir: string,
  run: string,
  layout: PanelLayout,
  judge: number | string,
  files: (dir: string) => Readonly<Record<string, string | Uint8Array>>
): string {
  const parent = path.dirname(path.resolve(runsDir));
  const home =
    layout === "map" ? path.join(path.dirname(parent), "panels") : path.join(parent, "panel-dirs");
  const link = judgeLink(path.join(runsDir, run), run, judge);
  if (!existsSync(link)) {
    const dir = path.join(home, randomBytes(8).toString("hex"));
    mkdirSync(dir, { recursive: true, mode: 0o700 });
    for (const [name, content] of Object.entries(files(dir)))
      writeFileSync(path.join(dir, name), content);
    mkdirSync(path.dirname(link), { recursive: true });
    symlinkSync(path.relative(path.dirname(link), dir), link);
  }
  const dir = realpathSync(link);
  for (const [name, content] of Object.entries(files(dir))) {
    const full = path.join(dir, name);
    if (!existsSync(full) || !readFileSync(full).equals(Buffer.from(content)))
      throw new Error(
        `${typeof judge === "number" ? "panel" : "judge"} ${judge}'s ${name}, in ${dir}, is not the run's`
      );
  }
  return dir;
}

export function panelDirectories(
  runsDir: string,
  run: string,
  layout: PanelLayout,
  files: (panel: Panel, dir: string) => Readonly<Record<string, string | Uint8Array>>
): { panel: Panel; dir: string }[] {
  return PANELS.map((panel) => ({
    panel,
    dir: judgeDirectory(runsDir, run, layout, panel, (dir) => files(panel, dir)),
  }));
}

export function verdictsOf(
  dir: string,
  run: string,
  judge: number | string,
  file: string,
  ids: readonly string[],
  unlisted: string
): PanelVerdict[] {
  const kind = typeof judge === "number" ? "panel" : "judge";
  if (existsSync(path.join(dir, file)))
    throw new Error(
      `the run's own directory holds ${file}, and a ${kind} works in its own directory alone (score.ts panels)`
    );
  const link = judgeLink(dir, run, judge);
  if (!existsSync(link)) return [];
  const judgeDir = realpathSync(link);
  const full = path.join(judgeDir, file);
  if (!existsSync(full)) return [];
  const judgment = Judgment.parse(JSON.parse(readFileSync(full, "utf8")));
  const directory = path.basename(judgeDir);
  if (judgment.run !== directory)
    throw new Error(
      `${file} judges the run ${judgment.run}, and its ${kind}'s directory is ${directory}: a ${kind} names the directory it judged in, never the run's name`
    );
  judgedOnce(file, judgment.items, ids, unlisted);
  return judgment.items.map((each) => ({ file, by: judgment.by, ...each }));
}

export function panelVerdicts(
  dir: string,
  run: string,
  listedItems: readonly { id: string }[],
  input: string
): PanelVerdict[] {
  const ids = listedItems.map((each) => each.id);
  return PANELS.flatMap((panel) =>
    verdictsOf(dir, run, panel, panelFile(panel), ids, `${input} does not list (${ids.join(", ")})`)
  );
}

export const said = (each: PanelVerdict) =>
  `${each.file} says ${each.verdict} (by ${each.by}: ${each.why})`;

export function panelsClause(
  item: { id: string; sentence: string },
  verdicts: readonly PanelVerdict[],
  rubric: string
): ScoreClause {
  const named = { id: item.id, clause: item.sentence, counts: { judged: verdicts.length } };
  const [first, second] = verdicts;
  if (first !== undefined && second !== undefined)
    return first.verdict === second.verdict
      ? {
          ...named,
          pass: first.verdict === "pass",
          evidence: `${item.id}: ${first.verdict}, as both panels judge it: ${said(first)}; ${said(second)}`,
        }
      : {
          ...named,
          pass: "split",
          evidence: `${item.id}: split, as the panels disagree: ${said(first)}; ${said(second)}`,
        };
  const waiting = PANELS.map(panelFile).filter((file) => first?.file !== file);
  return {
    ...named,
    pass: "pending",
    evidence: `${item.id}: waiting for ${listed(waiting)}'s item ${item.id} (${rubric})${first === undefined ? "" : `; ${said(first)}`}`,
  };
}
