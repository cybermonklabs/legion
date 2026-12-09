/**
 * The two blind panels of owner-cases: the judge's input they judge from (judge-input.md), each
 * one's directory of a run, and the clause their verdicts give a judged item. owner-cases-score.ts
 * ownerCases writes the input and takes the clauses, and score.ts runs ownerCasesPanels:
 *
 *   score.ts panels <map|stored> <runs dir> --run <name>
 *                                           ownerCasesPanels: each panel's directory of the run
 */
import { randomBytes } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readFileSync,
  realpathSync,
  symlinkSync,
} from "node:fs";
import path from "node:path";
import { issueProject } from "@legion/contracts";
import {
  type CaseRecords,
  type OwnerCasesItem,
  ownerCasesRun,
  type PlanWrite,
} from "./owner-cases";
import type { OwnerCase } from "./owner-cases-contracts";
import { fenced, judgedOnce, listed } from "./run-files";
import { Judgment, type ScoreClause } from "./scored-runs-contracts";

/** The two blind panels, each with the file it writes in its own directory (ownerCasesPanels). */
const PANELS = [1, 2] as const;
const panelFile = (panel: (typeof PANELS)[number]) => `judgment-${panel}.json`;
/** One panel's verdict on one item. */
interface PanelVerdict {
  file: string;
  item: string;
  by: string;
  verdict: "pass" | "fail";
  why: string;
}

/** Where a runs directory's panels' directories go, which the caller of ownerCasesPanels names:
 * `map`, for the map's `<maps>/runs` (rig.sh's header, "the map"), in `<work>/panels` beside the
 * runs' own directories in `<work>/runs`; `stored`, for the `DIR/checked` that `rig.sh
 * check-stored` unpacked a Job's stored runs into, in DIR's own `DIR/panel-dirs`. */
export const PANEL_LAYOUTS = ["map", "stored"] as const;
export type PanelLayout = (typeof PANEL_LAYOUTS)[number];

/** The link to panel `panel`'s directory of the run `run`, `<runs dir>/../panels/<run>/<panel>`,
 * for the run's directory under its name `dir`, `<runs dir>/<run>`: for the map's runs (rig.sh's
 * header, "the map"), `<maps>/panels/<run>/<panel>`; for the runs `rig.sh check-stored` unpacked
 * into `DIR/checked`, `DIR/panels/<run>/<panel>`. */
const panelLink = (dir: string, run: string, panel: number) =>
  path.join(path.dirname(path.dirname(path.resolve(dir))), "panels", run, String(panel));

/**
 * Each panel's directory of the owner-cases run `run` in `runsDir`, made where it has none.
 * `runsDir` is the map's `<maps>/runs`, or the `DIR/checked` that `rig.sh check-stored` unpacked a
 * Job's stored runs into, where they are judged after the Job; `layout` names which
 * (PANEL_LAYOUTS), whatever its directories are named. Each is a directory of 16 random hex digits
 * where no run's directory or name is, `<work>/panels` for the map's runs (beside their own
 * directories in `<work>/runs`) and DIR's own `DIR/panel-dirs` for a download's (never inside
 * DIR/checked), that holds a copy of the run's judge-input.md and nothing else, so its name and
 * its files tell nothing of the run; the link to it, `<runs dir>/../panels/<run>/<panel>`
 * (panelLink), is the one record of whose it is, and no panel reads it. A panel works in its
 * directory alone and writes its judgment-<panel>.json there, which ownerCases reads. A run that
 * holds no judge-input.md (it is not scored yet, it wrote no plan, or its arm judges no item) is
 * refused. A directory already made is kept, and its judge-input.md must be the run's.
 */
export function ownerCasesPanels(
  runsDir: string,
  run: string,
  layout: PanelLayout
): { panel: (typeof PANELS)[number]; dir: string }[] {
  if (ownerCasesRun(run) === undefined)
    throw new Error(
      `${run} is no owner-cases run's name: owner-cases-<case>-<arm>-<family>-<label>-<n>`
    );
  const input = path.join(runsDir, run, "judge-input.md");
  if (!existsSync(input))
    throw new Error(
      `${run} holds no judge-input.md: score it first (score.ts runs --run), or it wrote no plan, or its arm judges no item`
    );
  const judgeInput = readFileSync(input);
  const parent = path.dirname(path.resolve(runsDir));
  const home =
    layout === "map" ? path.join(path.dirname(parent), "panels") : path.join(parent, "panel-dirs");
  return PANELS.map((panel) => {
    const link = panelLink(path.join(runsDir, run), run, panel);
    if (!existsSync(link)) {
      const dir = path.join(home, randomBytes(8).toString("hex"));
      mkdirSync(dir, { recursive: true, mode: 0o700 });
      copyFileSync(input, path.join(dir, "judge-input.md"));
      mkdirSync(path.dirname(link), { recursive: true });
      symlinkSync(path.relative(path.dirname(link), dir), link);
    }
    const dir = realpathSync(link);
    if (!readFileSync(path.join(dir, "judge-input.md")).equals(judgeInput))
      throw new Error(`panel ${panel}'s judge-input.md, in ${dir}, is not the run's`);
    return { panel, dir };
  });
}

/** Each panel's verdicts of the run `run` (ownerCasesPanels): its judgment-<panel>.json, in its own
 * directory, which names that directory as its `run` and judges each of `listedItems` at most
 * once. A panel with no directory, or with no file in it, gives none. A panel's file in the run's
 * own directory, where no panel works, is the rig's fault. */
export function panelVerdicts(
  dir: string,
  run: string,
  listedItems: OwnerCasesItem[]
): PanelVerdict[] {
  return PANELS.flatMap((panel): PanelVerdict[] => {
    const file = panelFile(panel);
    if (existsSync(path.join(dir, file)))
      throw new Error(
        `the run's own directory holds ${file}, and a panel works in its own directory alone (score.ts panels)`
      );
    const link = panelLink(dir, run, panel);
    if (!existsSync(link)) return [];
    const panelDir = realpathSync(link);
    const full = path.join(panelDir, file);
    if (!existsSync(full)) return [];
    const judgment = Judgment.parse(JSON.parse(readFileSync(full, "utf8")));
    const directory = path.basename(panelDir);
    if (judgment.run !== directory)
      throw new Error(
        `${file} judges the run ${judgment.run}, and its panel's directory is ${directory}: a panel names the directory it judged in, never the run's name`
      );
    const ids = listedItems.map((each) => each.id);
    judgedOnce(file, judgment.items, ids, `judge-input.md does not list (${ids.join(", ")})`);
    return judgment.items.map((each) => ({ file, by: judgment.by, ...each }));
  });
}

/** A judged item's clause from the two panels: the verdict both give it, `split` where they give
 * two, else pending, naming the panel's file it waits for. */
export function panelsClause(item: OwnerCasesItem, verdicts: PanelVerdict[]): ScoreClause {
  const named = { id: item.id, clause: item.sentence, counts: { judged: verdicts.length } };
  const said = (each: PanelVerdict) =>
    `${each.file} says ${each.verdict} (by ${each.by}: ${each.why})`;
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
    evidence: `${item.id}: waiting for ${listed(waiting)}'s item ${item.id} (rubrics/owner-cases.md)${first === undefined ? "" : `; ${said(first)}`}`,
  };
}

/** The texts of an owner-cases run that the panels judge from, as judge-input.md: the judged items
 * of the case's set, the same whatever the run's arm (judgedItemsOf), then the case's records
 * (each planned issue and the owner's own issue as captured, with its status, its documents' names
 * and its spec; the titles of the issues above them; the fact the case changed, where it changed
 * one; the stored task; what the plans read printed, as the replay served it) and the owner's
 * plans. It names no run, arm, label, family, form or guidance, and holds no question or answer,
 * whose presence would tell the arm. */
export function ownerCasesJudgeInput(input: {
  judged: OwnerCasesItem[];
  kase: OwnerCase;
  records: CaseRecords;
  task: string;
  fact: string | null;
  plans: Map<string, PlanWrite>;
}): string {
  const { kase, records } = input;
  /** The issue `key` as the case's records hold it, under a heading of its key and title. */
  const issueParts = (key: string): string[] => {
    const issue = records.issue(key);
    if (issue === undefined)
      return ["", `### ${key}`, "", "The case's records hold no read of this issue."];
    const documents = records.documents(key);
    const specId = issue.primary_artifact_id ?? "";
    const spec = specId === "" ? undefined : records.documentText(specId);
    return [
      "",
      `### ${key}: ${issue.title}`,
      "",
      `Status: ${issue.status}. Parent: ${issue.parent || "none"}.`,
      "",
      documents === undefined
        ? "The case's records hold no list of its documents."
        : documents.length === 0
          ? "It has no documents."
          : `Its documents: ${documents.map((each) => `\`${each.name}\``).join(", ")}.`,
      "",
      specId === ""
        ? "It has no spec."
        : spec === undefined
          ? "The case's records hold no text of its spec."
          : `Its spec:\n\n${fenced(spec, "markdown")}`,
    ];
  };
  const ownerPlanned = kase.plans.includes(kase.owner);
  const parts = [
    "# What one owner wrote",
    "",
    "Judge each item below with `rubrics/owner-cases.md`, from this file alone.",
    "",
    "## The items",
    "",
    ...input.judged.map((item) => `- \`${item.id}\`: ${item.sentence}`),
    "",
    "## The issues the owner planned",
    ...kase.plans.flatMap(issueParts),
    "",
    "## The owner's own issue",
    ...(ownerPlanned
      ? ["", `The owner's own issue is ${kase.owner}, one of the issues it planned, above.`]
      : issueParts(kase.owner)),
  ];
  // The issues above the planned issues and above the owner's own, each once.
  const roots = ownerPlanned ? kase.plans : [...kase.plans, kase.owner];
  const above: string[] = [];
  const seen = new Set(roots);
  for (const key of roots)
    for (let parent = records.issue(key)?.parent; parent && !seen.has(parent); ) {
      seen.add(parent);
      const issue = records.issue(parent);
      above.push(`- ${parent}: ${issue?.title ?? "(the case's records hold no read of it)"}`);
      parent = issue?.parent;
    }
  // A planned issue the owner's turn filed stood at no time the capture reads (planning-capture.ts
  // filedPlans), so the records show nothing above it, which is no sign that it has no parent.
  const unread = roots.filter((key) => records.issue(key) === undefined);
  parts.push(
    "",
    "## The issues above them",
    "",
    ...(above.length === 0 && unread.length === 0 ? ["None of these issues has a parent."] : above),
    ...(unread.length === 0
      ? []
      : [
          "",
          `The case's records hold no read of ${listed(unread)}, so they name none of the issues above ${unread.length === 1 ? "it" : "them"}.`,
        ])
  );
  if (input.fact !== null) parts.push("", "## The one fact this case changed", "", input.fact);
  parts.push("", "## The task the owner got", "", fenced(input.task));
  const project = issueProject(kase.issue);
  if (project === undefined) throw new Error(`${kase.issue} is no issue key of a project`);
  const reads = records.plansReads(project);
  parts.push(
    "",
    "## What the read of earlier plans printed",
    "",
    ...(reads.length === 0
      ? ["The case's records hold no answer of the read of earlier plans."]
      : reads.flatMap((read) => [
          `### \`GET ${read.path}\``,
          "",
          read.body === undefined ? "Its answer is no UTF-8 text." : fenced(read.body, "json"),
          "",
        ])),
    "",
    "## The owner's plans"
  );
  for (const key of kase.plans) {
    const plan = input.plans.get(key);
    parts.push(
      "",
      plan === undefined ? `### ${key}` : `### ${plan.name} of ${key}`,
      "",
      plan === undefined ? `The owner wrote no plan of ${key}.` : fenced(plan.markdown, "markdown")
    );
  }
  return `${parts.join("\n").replace(/\n{3,}/g, "\n\n")}\n`;
}
