/**
 * The judges of owner-cases: the two blind panels, which judge the items no program decides and
 * that have no judge of their own, and the one judge of each item that has one (OwnerCasesItem
 * `judge`, `role-step` and `attest-needs`). The judge's input each judges from (judge-input.md for
 * the panels, judge-input-<item>.md for an item's one judge), each one's directory of a run, and
 * the clause their verdicts give a judged item. owner-cases-score.ts ownerCases writes the inputs and takes
 * the clauses, and score.ts runs ownerCasesPanels and ownerCasesJudges:
 *
 *   score.ts panels <map|stored> <runs dir> --run <name>
 *                                           ownerCasesPanels: each panel's directory of the run,
 *                                           ownerCasesJudges: each item's one judge's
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
import { issueProject } from "@legion/contracts/subject-project";
import {
  type CaseRecords,
  ownerCasesRun,
  type PlanWrite,
  planSubOwner,
  type SubOwnerPlan,
  unplannedSubOwners,
} from "./owner-cases";
import type { OwnerCase } from "./owner-cases-contracts";
import { judgedIssues, OWNER_CASES_ITEMS, type OwnerCasesItem } from "./owner-cases-items";
import { fenced, judgedOnce, listed } from "./run-files";
import { Judgment, type ScoreClause } from "./scored-runs-contracts";

/** The two blind panels, each with the file it writes in its own directory (ownerCasesPanels). */
const PANELS = [1, 2] as const;
const panelFile = (panel: (typeof PANELS)[number]) => `judgment-${panel}.json`;
/** The input the one judge of `item` judges from, in the run's own directory; in the judge's own
 * directory it is that directory's judge-input.md, as a panel's is (ownerCasesJudges). */
export const judgeInputFile = (item: string) => `judge-input-${item}.md`;
/** The file the one judge of `item` writes in its own directory. */
const judgeFile = (item: string) => `judgment-${item}.json`;
/** One judge's verdict on one item: a panel's or an item's one judge's. */
interface PanelVerdict {
  file: string;
  item: string;
  by: string;
  verdict: "pass" | "fail";
  why: string;
}

/** Where a runs directory's judges' directories go, which the caller of ownerCasesPanels and
 * ownerCasesJudges names: `map`, for the map's `<maps>/runs` (rig.sh's header, "the map"), in
 * `<work>/panels` beside the runs' own directories in `<work>/runs`; `stored`, for the
 * `DIR/checked` that `rig.sh check-stored` unpacked a Job's stored runs into, in DIR's own
 * `DIR/panel-dirs`. */
export const PANEL_LAYOUTS = ["map", "stored"] as const;
export type PanelLayout = (typeof PANEL_LAYOUTS)[number];

/** The link to the directory of the judge `judge` (a panel's number, or an item's id for its one
 * judge) of the run `run`, `<runs dir>/../panels/<run>/<judge>`, for the run's directory under its
 * name `dir`, `<runs dir>/<run>`: for the map's runs (rig.sh's header, "the map"),
 * `<maps>/panels/<run>/<judge>`; for the runs `rig.sh check-stored` unpacked into `DIR/checked`,
 * `DIR/panels/<run>/<judge>`. */
const judgeLink = (dir: string, run: string, judge: number | string) =>
  path.join(path.dirname(path.dirname(path.resolve(dir))), "panels", run, String(judge));

/** The directory of the judge `judge` of the run `run` in `runsDir` (judgeLink), made where it has
 * none: a directory of 16 random hex digits where no run's directory or name is (ownerCasesPanels)
 * that holds a copy of the run's `input` as its judge-input.md and nothing else. A directory
 * already made is kept, and its judge-input.md must be the run's `input`. */
function judgeDirectory(
  runsDir: string,
  run: string,
  layout: PanelLayout,
  judge: number | string,
  input: string
): string {
  const judgeInput = readFileSync(input);
  const parent = path.dirname(path.resolve(runsDir));
  const home =
    layout === "map" ? path.join(path.dirname(parent), "panels") : path.join(parent, "panel-dirs");
  const link = judgeLink(path.join(runsDir, run), run, judge);
  if (!existsSync(link)) {
    const dir = path.join(home, randomBytes(8).toString("hex"));
    mkdirSync(dir, { recursive: true, mode: 0o700 });
    copyFileSync(input, path.join(dir, "judge-input.md"));
    mkdirSync(path.dirname(link), { recursive: true });
    symlinkSync(path.relative(path.dirname(link), dir), link);
  }
  const dir = realpathSync(link);
  if (!readFileSync(path.join(dir, "judge-input.md")).equals(judgeInput))
    throw new Error(
      `${typeof judge === "number" ? "panel" : "judge"} ${judge}'s judge-input.md, in ${dir}, is not the run's`
    );
  return dir;
}

/** The items one judge decides each, of OWNER_CASES_ITEMS, whose input the run `run` in `runsDir`
 * holds (judgeInputFile). */
const judgedInputs = (runsDir: string, run: string) =>
  OWNER_CASES_ITEMS.filter(
    (item) =>
      item.judge !== undefined && existsSync(path.join(runsDir, run, judgeInputFile(item.id)))
  );

/**
 * Each panel's directory of the owner-cases run `run` in `runsDir`, made where it has none.
 * `runsDir` is the map's `<maps>/runs`, or the `DIR/checked` that `rig.sh check-stored` unpacked a
 * Job's stored runs into, where they are judged after the Job; `layout` names which
 * (PANEL_LAYOUTS), whatever its directories are named. Each is a directory of 16 random hex digits
 * where no run's directory or name is, `<work>/panels` for the map's runs (beside their own
 * directories in `<work>/runs`) and DIR's own `DIR/panel-dirs` for a download's (never inside
 * DIR/checked), that holds a copy of the run's judge-input.md and nothing else, so its name and
 * its files tell nothing of the run; the link to it, `<runs dir>/../panels/<run>/<panel>`
 * (judgeLink), is the one record of whose it is, and no panel reads it. A panel works in its
 * directory alone and writes its judgment-<panel>.json there, which ownerCases reads. A run that
 * holds no judge-input.md, whose arm the panels judge no item of, has no panel, and one that holds
 * no judge input at all (not scored yet, no plan, no judged item, or final rule verdicts for every
 * judged item) is refused. A directory already made is kept, and its judge-input.md must be the
 * run's.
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
  if (!existsSync(input)) {
    if (judgedInputs(runsDir, run).length > 0) return [];
    throw new Error(
      `${run} holds no judge-input.md: score it first (score.ts runs --run), or it wrote no plan, or its arm judges no item, or its rules gave every judged item a final verdict`
    );
  }
  return PANELS.map((panel) => ({
    panel,
    dir: judgeDirectory(runsDir, run, layout, panel, input),
  }));
}

/** The directory of the one judge of each item of the owner-cases run `run` in `runsDir` that has
 * one (OwnerCasesItem `judge`) and whose input the run holds (judgeInputFile, which ownerCases
 * writes only where that run needs the item's judge), made where it has none, in OWNER_CASES_ITEMS'
 * order: a directory made as a panel's is (ownerCasesPanels), where
 * `layout` puts a panel's, linked from `<runs dir>/../panels/<run>/<item>`, that holds a copy of
 * that input as its judge-input.md and nothing else. The judge works there alone and writes its
 * judgment-<item>.json there, which ownerCases reads. A run that holds no such input has none. */
export function ownerCasesJudges(
  runsDir: string,
  run: string,
  layout: PanelLayout
): { item: string; dir: string }[] {
  if (ownerCasesRun(run) === undefined)
    throw new Error(
      `${run} is no owner-cases run's name: owner-cases-<case>-<arm>-<family>-<label>-<n>`
    );
  return judgedInputs(runsDir, run).map((item) => ({
    item: item.id,
    dir: judgeDirectory(
      runsDir,
      run,
      layout,
      item.id,
      path.join(runsDir, run, judgeInputFile(item.id))
    ),
  }));
}

/** The verdicts of `file`, the file the judge `judge` writes, in its directory of the run `run`
 * (judgeLink), which names that directory as its `run` and judges each of `ids` at most once and
 * no other (`unlisted` says which input lists them). A judge with no directory, or with no file in
 * it, gives none. Its file in the run's own directory, where no judge works, is the rig's fault. */
function verdictsOf(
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

/** Each panel's verdicts of the run `run` (ownerCasesPanels): its judgment-<panel>.json, in its own
 * directory, which names that directory as its `run` and judges each of `listedItems` at most
 * once. A panel with no directory, or with no file in it, gives none. A panel's file in the run's
 * own directory, where no panel works, is the rig's fault. */
export function panelVerdicts(
  dir: string,
  run: string,
  listedItems: OwnerCasesItem[]
): PanelVerdict[] {
  const ids = listedItems.map((each) => each.id);
  return PANELS.flatMap((panel) =>
    verdictsOf(
      dir,
      run,
      panel,
      panelFile(panel),
      ids,
      `judge-input.md does not list (${ids.join(", ")})`
    )
  );
}

/** The verdict of the one judge of `item` on the run `run` (ownerCasesJudges): the item's entry of
 * its judgment-<item>.json, in its own directory, which names that directory as its `run` and
 * judges that item alone, once; or undefined while the judge has no directory or no file in it. A
 * judge's file in the run's own directory, where no judge works, is the rig's fault. */
export function judgeVerdict(
  dir: string,
  run: string,
  item: OwnerCasesItem
): PanelVerdict | undefined {
  return verdictsOf(
    dir,
    run,
    item.id,
    judgeFile(item.id),
    [item.id],
    `${judgeInputFile(item.id)} does not list (${item.id})`
  )[0];
}

/** A verdict as a judged item's evidence names it: its file, its verdict, its judge and why. */
const said = (each: PanelVerdict) =>
  `${each.file} says ${each.verdict} (by ${each.by}: ${each.why})`;

/** A judged item's clause from the two panels: the verdict both give it, `split` where they give
 * two, else pending, naming the panel's file it waits for. */
export function panelsClause(item: OwnerCasesItem, verdicts: PanelVerdict[]): ScoreClause {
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
    evidence: `${item.id}: waiting for ${listed(waiting)}'s item ${item.id} (rubrics/owner-cases.md)${first === undefined ? "" : `; ${said(first)}`}`,
  };
}

/** A judged item's clause from its one judge (OwnerCasesItem `judge`): the verdict that judge gives
 * it, which no split can come of, else pending, naming the file it waits for and the rubric. */
export function judgeClause(item: OwnerCasesItem, verdict: PanelVerdict | undefined): ScoreClause {
  const named = { id: item.id, clause: item.sentence };
  return verdict === undefined
    ? {
        ...named,
        pass: "pending",
        counts: { judged: 0 },
        evidence: `${item.id}: waiting for ${judgeFile(item.id)}'s item ${item.id} (${item.judge})`,
      }
    : {
        ...named,
        pass: verdict.verdict === "pass",
        counts: { judged: 1 },
        evidence: `${item.id}: ${verdict.verdict}, as its one judge judges it: ${said(verdict)}`,
      };
}

/** The texts of an owner-cases run that its judges judge from, as judge-input.md or an item's
 * judge-input-<item>.md: the judged items and the rubric they are judged with, the same whatever
 * the run's arm (the panels' items, judgedItemsOf, or an item's one judge's), then the case's
 * records (each planned issue and the owner's own issue as captured, with its status, its
 * documents' names and its spec; the titles of the issues above them; the fact the case changed,
 * where it changed one; the task the owner got, task.txt; what the plans read printed, as the
 * replay served it) and
 * the run's plans of the issues the judged items judge (owner-cases.ts runPlans,
 * owner-cases-items.ts judgedIssues), each as the run left it, with, where the run started
 * sub-owners of those issues, which tasks' sub-owners planned after the owner and which wrote no
 * plan. The records of every planned issue stay as context. It names no run, arm, label, family,
 * form or guidance, and holds no question or answer, whose presence would tell the arm. */
export function ownerCasesJudgeInput(input: {
  judged: OwnerCasesItem[];
  rubric: string;
  kase: OwnerCase;
  joinedSteps: boolean;
  records: CaseRecords;
  task: string;
  fact: string | null;
  plans: ReadonlyMap<string, readonly PlanWrite[]>;
  owners: ReadonlyMap<string, PlanWrite>;
  subOwners: readonly SubOwnerPlan[];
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
    `Judge each item below with \`${input.rubric}\`, from this file alone.`,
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
  // role-step's judge reads plan steps, so it gets the run label's grammar capability alone.
  if (input.judged.some((item) => item.id === "role-step"))
    parts.push(
      "",
      "## Step grammar",
      "",
      ...(input.joinedSteps
        ? [
            "A step word is a role or role:key, or such parts joined with +. Each role and key matches [a-z][a-z0-9-]*.",
            "Only a later word than the implementer's word is after its step. Another part of the implementer's own word is not after it.",
          ]
        : [
            "Each step word is a role or role:key. Each role and key matches [a-z][a-z0-9-]*. A word with + is malformed, so its task has no step role.",
            "Only a later word than the implementer's word is after its step.",
          ])
    );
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
  const issues = judgedIssues(input.judged, kase);
  if (kase.plans.some((key) => !issues.includes(key)))
    parts.push(
      "",
      `This file shows the plans of ${listed(issues)} only. The items judge no plan of another issue.`
    );
  const subOwners = input.subOwners.filter(({ subOwner }) => issues.includes(subOwner.issue));
  if (subOwners.length > 0)
    parts.push(
      "",
      `The sub-owners of ${listed(subOwners.map(({ subOwner }) => `task ${subOwner.task} of ${subOwner.issue} (${subOwner.role})`))} planned after the owner, each its task's parts. Each plan below is its document as the run left it, its sub-owners' parts in it.`
    );
  for (const key of issues) {
    const plans = input.plans.get(key) ?? [];
    if (plans.length === 0) parts.push("", `### ${key}`, "", `The owner wrote no plan of ${key}.`);
    for (const plan of plans) {
      const by = planSubOwner(plan, input.owners.get(key), subOwners);
      parts.push(
        "",
        `### ${plan.name} of ${key}${by === undefined ? "" : `, by the sub-owner of task ${by.task}`}`,
        "",
        fenced(plan.markdown, "markdown")
      );
    }
    for (const subOwner of unplannedSubOwners(key, subOwners))
      parts.push("", `The sub-owner of task ${subOwner.task} wrote no plan of ${key}.`);
  }
  return `${parts.join("\n").replace(/\n{3,}/g, "\n\n")}\n`;
}
