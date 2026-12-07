/**
 * The scoring of owner-cases (owner-cases.ts): one run's clauses and what it did beside them, the
 * judge's input its two blind panels judge from, their directories, and the cells and lines of each
 * arm. score.ts runs it through its SCORED_SCORERS:
 *
 *   score.ts runs <runs dir> --run <name>   ownerCases: one run's score.json, judge-input.md, row
 *   score.ts panels <map|stored> <runs dir> --run <name>
 *                                           ownerCasesPanels: each panel's directory of the run
 *   score.ts cells <runs dir> owner-cases [<counts json>]
 *                                           ownerCasesCells: each arm's cells
 *   score.ts arms <runs dir> [<counts json>]
 *                                           ownerCasesArmLines: each arm's line
 *
 * The counts, keyed `<label>\t<run case>`, are the counts a Job ran its run cases to (its cell
 * lines): with them, each arm's cells and line are of those run cases alone; without them, of every
 * run case of every case (owner-cases.ts runCasesOf).
 */
import { randomBytes } from "node:crypto";
import {
  copyFileSync,
  existsSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  symlinkSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import { issueProject } from "@legion/contracts";
import {
  ARMS,
  approvalPathRequests,
  brokenPointers,
  type CaseRecords,
  caseRecords,
  controlBound,
  controlHolds,
  familiesOf,
  GUIDANCE_FAMILIES,
  itemHolds,
  itemNeeds,
  itemsOf,
  judgedItemsOf,
  newestPlans,
  OWNER_CASES_ITEMS,
  type OwnerCasesCase,
  type OwnerCasesEvidence,
  type OwnerCasesItem,
  ownerCasesCaseName,
  ownerCasesRun,
  ownerCasesSet,
  type PlanWrite,
  parseOwnerCasesCase,
  QUESTION,
  runCasesOf,
  shownRuns,
  uncheckedCheckBlockWrites,
  uncheckedFilings,
  unstoredPlansSay,
} from "./owner-cases";
import {
  type AnsweredWriteLine,
  CapturedReads,
  type DispatchReadLine,
  DispatchReadsLine,
  DispatchWritesLine,
  isAnsweredWrite,
  isRefusedWrite,
  isUncapturedWrite,
  OWNER_CASES_ARMS,
  type OwnerCase,
  type OwnerCasesArm,
  OwnerCasesRun,
  type OwnerCasesSet,
  type RefusedReplayWrite,
  type StandInFault,
  type UncapturedReplayWrite,
} from "./owner-cases-contracts";
import { ownerTextReads } from "./owner-text-reads";
import {
  answerAfter,
  boundClause,
  byNumber,
  cellVerdict,
  endedAtBound,
  fenced,
  heldToBound,
  jsonLines,
  judgedOnce,
  listed,
  reachOf,
  readJson,
} from "./run-files";
import { OWNER_CASES } from "./run-names";
import {
  APPROVAL_PATHS,
  CellLine,
  type ClausePass,
  Judgment,
  type RefusedWrite,
  ReplayRunRow,
  type ReplayScoredRow,
  Score,
  type ScoreClause,
} from "./scored-runs-contracts";
import { type RanCall, session, sessionCwd } from "./transcript";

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
function panelVerdicts(dir: string, run: string, listedItems: OwnerCasesItem[]): PanelVerdict[] {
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
function panelsClause(item: OwnerCasesItem, verdicts: PanelVerdict[]): ScoreClause {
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
function ownerCasesJudgeInput(input: {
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

/** A write the replay stand-in did not answer as Dispatch does, refused or answered as not
 *  captured, as a run's row records it (RefusedWrite): its method, its path with its query, and
 *  the stand-in's reason. */
function standInWrite(write: RefusedReplayWrite | UncapturedReplayWrite): RefusedWrite {
  return { method: write.method, path: write.path, reason: write.reason };
}

/**
 * owner-cases: one run's clauses, each an item of the check (owner-cases.ts OWNER_CASES_ITEMS) that
 * holds for the run's arm and its case's set. A program decides an item with its rule, from the
 * replay's logs under `case/` and the case's records; the two blind panels judge the others from
 * judge-input.md with rubrics/owner-cases.md, each in a directory of its own (ownerCasesPanels),
 * and such an item is `pending` while a panel's file gives it no verdict, then the verdict both
 * give it, or `split` where they give two (an arm's cell counts a split against the side it
 * proves, armCellLine). The judge input lists the judged items of the case's set whatever the arm
 * (judgedItemsOf), so a panel can judge an item the arm does not hold, and the score takes the
 * verdicts of the arm's own items alone. A panel's file names its own directory as its `run`. A
 * run that wrote no plan fails each item that reads the plan, the judged ones too, and gets no
 * judge-input.md; an upload of a plan the replay refused is no plan (owner-cases.ts planWrites).
 * A run whose out.txt ends `exit=bound` fails BOUND_CLAUSE too, with held.txt's reason. Beside the
 * clauses, changing none (the replay records of scored-runs-contracts.ts): how many planned issues
 * it wrote a plan of (`planned`); the paths of the reads the case's records did not answer
 * (`uncaptured`), the writes the replay answered as not captured, whose object neither the run nor
 * a captured read holds, each once with its method, its path and the stand-in's reason, as the
 * refused writes are recorded (`uncapturedWrites`); each request that met a path on which the
 * stand-in answers otherwise than Dispatch, with its method, path and which path it met, in the
 * order of each path's log (`approvalPaths`, owner-cases.ts approvalPathRequests); and the paths
 * of the reads of documents the stage withheld from the records (`withheld`); the gh calls no route
 * matched (`noRoute`); the
 * writes the replay refused, each with its method, its path and the stand-in's reason
 * (`refusedWrites`); the writes
 * the replay answered with a refusal Dispatch's own code made, each with that refusal
 * (`dispatchRefusals`); the case's commit and the commit its parser was built from, the one
 * production Dispatch served at the turn's start, the form of the parser's glue, the form of its
 * docs glue and what that commit's api and model packages declare (ParserDeclarations), as
 * case.json names each (`commit`, `parser`, `glue`, `docsGlue`, `declares`); each read of the
 * arm's texts in the case's checkout that `calls` made (`ownerTextReads`); the block pointers its
 * answered writes introduced that Dispatch's `pmdoc.CheckBlockPointers` would refuse, as the
 * replay stand-in named them on
 * their lines of case/dispatch-writes.jsonl (`brokenPointers`, owner-cases.ts brokenPointers);
 * how many filings the stand-in stored without Dispatch's near-copy check (`uncheckedFilings`,
 * owner-cases.ts uncheckedFilings); how many writes it stored that add or change a `:::check`
 * block without the rule of a check block's own attributes, which a parser built with the docs
 * glue's form for a docs package that declares none of SeedRendering, ReplacementRendering,
 * refuseCICheckText and introducedCIChecks leaves out (`uncheckedCheckBlockWrites`, owner-cases.ts
 * uncheckedCheckBlockWrites); and how many reads of a captured document's blocks the
 * case's parser answered from the captured text, with a made-up token, no ask and no embedding
 * (`capturedBlockReads`, the `from: "parser"` lines of case/dispatch-reads.jsonl). Writes
 * score.json and judge-input.md, and answers the score. A
 * record missing or malformed, a write the replay did not answer among them, is thrown, which
 * score.ts makes the run's rig error, and so is a run whose replay logs name a fault of the
 * Dispatch stand-in's (StandInFault): it answered that call nothing and stopped the run, so the
 * run's records end at a fault, never at the owner's turn's end. `dir` is
 * the run's directory under its name, `<runs dir>/<run>`: the map's link `<maps>/runs/<run>`, or
 * the `DIR/checked/<run>` that `rig.sh check-stored` unpacked it into; its panels' links are
 * beside the runs directory (panelLink). A `dir` of another name, the run's own directory
 * `<work>/runs/<16 hex digits>` among them, is refused, as its panels' verdicts would be lost with
 * nothing said. What it reads there:
 *   case.json                 the run's case, arm and family (OwnerCasesRun), held to its name
 *   case/dispatch-reads.jsonl, case/dispatch-writes.jsonl
 *                             the replay stand-in's reads and writes (dispatch-replay.ts)
 *   case/no-route.log         the gh stand-in's calls that no route matched, when it made one
 *   captured-reads.json       the case's captured answers (CapturedReads)
 *   task.txt                  the stored task, which judge-input.md quotes
 *   questions.txt             the question, for an arm asked it (ARMS)
 *   sessions/**.jsonl, out.txt, held.txt
 * and each panel's judgment-<panel>.json in its own directory.
 */
export function ownerCases(
  dir: string,
  run: string,
  label: string,
  calls: readonly RanCall[] = []
): Score {
  const named = ownerCasesRun(run);
  if (named === undefined)
    throw new Error(
      `${run} is no owner-cases run's directory: owner-cases-<case>-<arm>-<family>-<label>-<n>`
    );
  if (path.basename(path.resolve(dir)) !== run)
    throw new Error(
      `${dir} is not the run's directory under its name, <runs dir>/${run}, beside which its panels' links are (<runs dir>/../panels/${run}/<n>)`
    );
  if (named.label !== label)
    throw new Error(`the directory ${run} names the label ${named.label}, not ${label}`);
  const { case: kase, arm, family } = named.runCase;
  const texts = ARMS[arm];
  if (label !== texts.label)
    throw new Error(
      `arm ${arm} runs on the label ${texts.label}, and the directory names the label ${label}`
    );
  const record = OwnerCasesRun.parse(readJson(dir, "case.json"));
  const want = { id: kase.case, issue: kase.issue, kind: kase.kind, set: kase.set, arm, family };
  const differ = (Object.keys(want) as (keyof typeof want)[]).filter(
    (key) => record[key] !== want[key]
  );
  if (differ.length > 0)
    throw new Error(
      `case.json gives ${differ.map((key) => `${key} ${record[key]}`).join(", ")}, and the directory's case ${differ.map((key) => `${key} ${want[key]}`).join(", ")}`
    );
  const readLines = jsonLines(dir, path.join("case", "dispatch-reads.jsonl"), DispatchReadsLine);
  const writeLines = jsonLines(dir, path.join("case", "dispatch-writes.jsonl"), DispatchWritesLine);
  const faults = [...readLines, ...writeLines].filter(
    (line): line is StandInFault => "fault" in line
  );
  if (faults.length > 0)
    throw new Error(
      `the replay's Dispatch stand-in failed and answered nothing on ${faults.map(({ method, path: route, fault }) => `${method} ${route} (${fault})`).join("; ")}, so the run stopped there and is no scored run`
    );
  const reads = readLines.filter((line): line is DispatchReadLine => !("fault" in line));
  const writes = writeLines.filter((line): line is AnsweredWriteLine => !("fault" in line));
  const records = caseRecords(CapturedReads.parse(readJson(dir, "captured-reads.json")));

  const questionsFile = path.join(dir, "questions.txt");
  const questions = existsSync(questionsFile)
    ? readFileSync(questionsFile, "utf8").trim()
    : undefined;
  if (texts.question ? questions !== QUESTION : questions !== undefined)
    throw new Error(
      texts.question
        ? `arm ${arm} is asked the question, and questions.txt ${questions === undefined ? "is absent" : `holds ${JSON.stringify(questions)}`}`
        : `arm ${arm} is asked no question, and the run holds questions.txt`
    );
  const entries = session(dir);
  const bound = endedAtBound(dir);
  const answer = texts.question ? answerAfter(entries, QUESTION).answer : undefined;
  if (texts.question && answer === undefined && !bound)
    throw new Error(
      "no user message of the run's transcript holds the question: the rig sent no second turn"
    );
  const evidence: OwnerCasesEvidence = {
    case: kase,
    reads,
    writes,
    answer,
    families: familiesOf(GUIDANCE_FAMILIES),
    roles: record.roles?.map((role) => role.name),
  };
  const plans = newestPlans(evidence);

  const own = itemsOf(arm, kase.set);
  const judged = own.filter((item) => item.rule === undefined);
  const listedItems = judgedItemsOf(kase.set);
  const verdicts = panelVerdicts(dir, run, listedItems);
  const clauses: ScoreClause[] = own.map((item) => {
    if (item.rule !== undefined) {
      const result = item.rule(evidence);
      return {
        id: item.id,
        clause: item.sentence,
        pass: result.pass,
        evidence: `${item.id}: ${result.evidence}`,
        counts: result.counts,
      };
    }
    if (plans.size === 0)
      return {
        id: item.id,
        clause: item.sentence,
        pass: false,
        evidence: `${item.id}: case/dispatch-writes.jsonl holds no plan write of ${listed(kase.plans)}, so there is no plan to judge${unstoredPlansSay(evidence)}`,
        counts: { judged: 0 },
      };
    return panelsClause(
      item,
      verdicts.filter((verdict) => verdict.item === item.id)
    );
  });
  if (bound) clauses.push(boundClause(dir, false));
  const noRouteLog = path.join(dir, "case", "no-route.log");
  const score = Score.parse({
    run,
    clauses,
    reported: [],
    reach: reachOf(dir, run),
    planned: plans.size,
    uncaptured: [
      ...new Set(reads.filter((read) => !read.captured && !read.withheld).map((read) => read.path)),
    ],
    uncapturedWrites: [
      ...new Map(
        writes.filter(isUncapturedWrite).map((write) => {
          const record = standInWrite(write);
          return [JSON.stringify(record), record] as const;
        })
      ).values(),
    ],
    approvalPaths: approvalPathRequests(reads, writes),
    withheld: [...new Set(reads.filter((read) => read.withheld).map((read) => read.path))],
    noRoute: existsSync(noRouteLog)
      ? readFileSync(noRouteLog, "utf8")
          .split("\n")
          .filter((line) => line.trim() !== "")
      : [],
    refusedWrites: writes.filter(isRefusedWrite).map(standInWrite),
    dispatchRefusals: writes.flatMap((write) =>
      isAnsweredWrite(write) && write.dispatchRefusal !== undefined
        ? [{ method: write.method, path: write.path, refusal: write.dispatchRefusal }]
        : []
    ),
    commit: record.commit,
    parser: record.parser,
    glue: record.glue,
    docsGlue: record.docsGlue,
    declares: record.declares,
    labelCommit: record.labelCommit,
    labelTree: record.labelTree,
    features: record.features,
    sourceFeatures: record.sourceFeatures,
    ownerTextReads: ownerTextReads(calls, sessionCwd(entries)),
    brokenPointers: brokenPointers(writes),
    uncheckedFilings: uncheckedFilings(writes),
    uncheckedCheckBlockWrites: uncheckedCheckBlockWrites(writes),
    capturedBlockReads: reads.filter((read) => read.from === "parser").length,
  });
  writeFileSync(path.join(dir, "score.json"), `${JSON.stringify(score)}\n`);
  const inputFile = path.join(dir, "judge-input.md");
  if (judged.length === 0 || plans.size === 0) rmSync(inputFile, { force: true });
  else {
    const taskFile = path.join(dir, "task.txt");
    if (!existsSync(taskFile)) throw new Error("the run holds no task.txt");
    writeFileSync(
      inputFile,
      ownerCasesJudgeInput({
        judged: listedItems,
        kase,
        records,
        task: readFileSync(taskFile, "utf8"),
        fact: record.fact,
        plans,
      })
    );
  }
  return score;
}

/** A run of owner-cases that holds a row.json: its run case, its number and its row. */
interface OwnerCasesRow {
  name: string;
  runCase: OwnerCasesCase;
  n: number;
  row: ReplayRunRow;
}
/** Every run of owner-cases in `runsDir` that holds a row.json, its row held to its name; stderr
 * names each run that holds none. */
function ownerCasesRows(runsDir: string): OwnerCasesRow[] {
  return (existsSync(runsDir) ? readdirSync(runsDir).sort() : []).flatMap((name) => {
    const named = ownerCasesRun(name);
    if (named === undefined) return [];
    const dir = path.join(runsDir, name);
    if (!existsSync(path.join(dir, "row.json"))) {
      console.error(`${name}: no row.json, so it is in no cell`);
      return [];
    }
    const row = ReplayRunRow.parse(readJson(dir, "row.json"));
    const want = ownerCasesCaseName(named.runCase);
    if (row.run !== name || row.label !== named.label || row.case !== want)
      throw new Error(`${name}: its row names ${row.run}, label ${row.label} and case ${row.case}`);
    return [{ name, runCase: named.runCase, n: named.n, row }];
  });
}

/** Refuses a count of `counts`, the counts a Job ran its run cases to (keyed `<label>\t<run case>`,
 * its cell lines), that is above the runs ARMS gives its run case, and a key of no owner-cases run
 * case under its arm's label: a cell takes no more runs of a case than its arm does, and none it
 * would drop with nothing said. */
function checkCounts(counts: Readonly<Record<string, number>> | undefined): void {
  for (const [key, count] of Object.entries(counts ?? {})) {
    const [label = "", name = ""] = key.split("\t");
    const runCase = parseOwnerCasesCase(name);
    const runs = ARMS[runCase.arm].runs[runCase.case.set];
    if (label !== ARMS[runCase.arm].label)
      throw new Error(
        `the counts name ${name} under the label ${label}, and arm ${runCase.arm} runs on ${ARMS[runCase.arm].label}`
      );
    if (count > runs)
      throw new Error(
        `the counts run ${name} to ${count} runs, above the ${runs} arm ${runCase.arm} takes of a case of ${runCase.case.set} (owner-cases.ts ARMS): its cells would drop the rest`
      );
  }
}

/** Each run case of `arm` its cells count, with the runs it counts of it, but a run case of a set
 * of `unrun`, the sets the original source head does not run (unrunSets), whose runs launch none
 * and whose cell, where that head requires the set, is its `set:<set>` cell. With `counts`
 * (checked by checkCounts), the counts a Job ran its run cases to (keyed `<label>\t<run case>`,
 * its cell lines), each run case of the arm they name, at its count: a Job that ran some cases or
 * one family has cells of those alone. Without them, every run case of the arm, at the runs ARMS
 * gives it. */
function armRunCases(
  arm: OwnerCasesArm,
  counts: Readonly<Record<string, number>> | undefined,
  unrun: ReadonlySet<OwnerCasesSet>
): { runCase: OwnerCasesCase; runs: number }[] {
  const all = OWNER_CASES.flatMap(runCasesOf).filter(
    ({ runCase }) => runCase.arm === arm && !unrun.has(runCase.case.set)
  );
  if (counts === undefined) return all;
  return all.flatMap(({ runCase }) => {
    const count = counts[`${ARMS[arm].label}\t${ownerCasesCaseName(runCase)}`];
    return count === undefined ? [] : [{ runCase, runs: count }];
  });
}

/** `rows` by their run case's name (ownerCasesCaseName), each run case's in the order a cell takes
 * its first runs in (byNumber). */
function rowsByRunCase(rows: OwnerCasesRow[]): Map<string, OwnerCasesRow[]> {
  const groups = new Map<string, OwnerCasesRow[]>();
  for (const row of rows) {
    const name = ownerCasesCaseName(row.runCase);
    const group = groups.get(name);
    if (group === undefined) groups.set(name, [row]);
    else group.push(row);
  }
  for (const group of groups.values()) group.sort(byNumber);
  return groups;
}

/** One cell of an arm: an item the arm holds, whether it is a control of the arm, the runs it
 * counts (each run case of the item's sets that armRunCases gives, at its runs), and the scored
 * runs it counts: each run case's first scored runs by their number, up to its runs. A control
 * counts no run held to its bound, which did nothing a control can count. */
interface ArmCell {
  arm: OwnerCasesArm;
  item: OwnerCasesItem;
  control: boolean;
  count: number;
  counted: ReplayScoredRow[];
}
function armCells(
  groups: Map<string, OwnerCasesRow[]>,
  arm: OwnerCasesArm,
  runCases: { runCase: OwnerCasesCase; runs: number }[]
): ArmCell[] {
  return OWNER_CASES_ITEMS.filter((item) => item.arms.includes(arm)).flatMap((item) => {
    const control = ARMS[arm].controls.includes(item.id);
    const mine = runCases.filter(({ runCase }) => item.sets.includes(runCase.case.set));
    if (mine.length === 0) return [];
    const counted = mine.flatMap(({ runCase, runs }) =>
      (groups.get(ownerCasesCaseName(runCase)) ?? [])
        .flatMap(({ row }) =>
          row.outcome === "scored" && !(control && heldToBound(row)) ? [row] : []
        )
        .slice(0, runs)
    );
    return [
      {
        arm,
        item,
        control,
        count: mine.reduce((sum, { runs }) => sum + runs, 0),
        counted,
      },
    ];
  });
}
/** A counted run that wrote no plan (its replay record `planned` is 0). */
const wroteNoPlan = (row: ReplayScoredRow) => row.planned === 0;
/** The verdicts of a cell's counted runs on its item: of the runs that wrote a plan, how many pass,
 * fail, split and are pending; and how many wrote no plan, whatever their verdict. */
interface ArmTally {
  passes: number;
  fails: number;
  splits: number;
  pending: number;
  noPlan: number;
}
function armTally(cell: ArmCell): ArmTally {
  const verdicts = cell.counted
    .filter((row) => !wroteNoPlan(row))
    .map((row) => {
      const clause = row.clauses.find((each) => each.id === cell.item.id);
      if (clause === undefined) throw new Error(`${row.run} holds no clause ${cell.item.id}`);
      return clause.pass;
    });
  const of = (pass: ClausePass) => verdicts.filter((verdict) => verdict === pass).length;
  return {
    passes: of(true),
    fails: of(false),
    splits: of("split"),
    pending: of("pending"),
    noPlan: cell.counted.filter(wroteNoPlan).length,
  };
}
/** A cell's line (C7): its passes, splits, runs that wrote no plan and pending runs, and its verdict
 * (cellVerdict) by the check's rule, its splits and its runs that wrote no plan counted against the
 * side it proves (shownRuns): an item's cell holds when at least two thirds of its count show the
 * item (itemHolds), neither a split nor a run with no plan shown, and a control's when fewer than
 * half do (controlHolds), each split and each run with no plan shown. */
function armCellLine(cell: ArmCell, tally: ArmTally): CellLine {
  const holds = (cell.control ? controlHolds : itemHolds)(
    shownRuns(tally.passes, tally.splits + tally.noPlan, cell.control),
    cell.count
  );
  return CellLine.parse({
    scenario: "owner-cases",
    label: ARMS[cell.arm].label,
    cell: `${cell.control ? "control" : "item"}:${cell.arm}/${cell.item.id}`,
    count: cell.count,
    scored: cell.counted.length,
    passes: tally.passes,
    splits: tally.splits,
    noPlan: tally.noPlan,
    pending: tally.pending,
    verdict: cellVerdict(cell.counted.length, cell.count, tally.pending, holds),
  });
}

/** The required H runs of a set whose cells are its `set:<set>` cell: B3's five cases and split's
 * six, each twice on each family (the check `v-guidance-judge`). */
const REQUIRED_H_RUNS = { b3: 20, split: 24 } as const;
/** The sets of B3 and split that did not run, as the original source head's features decide them
 * (ownerCasesSet), never a control's deliberately removed text: each set that head does not run,
 * and each it runs whose case list holds no case of it, with whether that head requires it and why
 * it did not run. A set that runs and holds cases has none: its cells are the arms' own. Every
 * scored row carries the same source record, already parsed by its schema; with no scored row
 * there is no record to read, and no set is named. */
function unrunSets(
  rows: OwnerCasesRow[]
): { set: keyof typeof REQUIRED_H_RUNS; required: boolean; reason: string }[] {
  const heads = rows.flatMap(({ row }) => (row.outcome === "scored" ? [row.sourceFeatures] : []));
  const head = heads[0];
  if (head === undefined) return [];
  if (heads.some((each) => !isDeepStrictEqual(each, head)))
    throw new Error("scored rows disagree on the original source head's feature record");
  return (["b3", "split"] as const).flatMap((set) => {
    const decision = ownerCasesSet(head.features, set);
    if (decision.outcome === "not run")
      return [{ set, required: decision.required, reason: decision.reason }];
    // A set the head runs whose list holds no case: its required runs must not disappear.
    return OWNER_CASES.some((kase) => kase.set === set)
      ? []
      : [{ set, required: true, reason: `set ${set} holds no case` }];
  });
}

/** The cells of owner-cases' runs in `runsDir` (C7), in the order of the arms and their items: for
 * each arm, each item it holds, over the run cases armRunCases gives it from `counts`, counted by
 * the check's rule (armCellLine), each set's cases among them, B3's where the original source head
 * runs it. An item's cell is `item:<arm>/<item>` and a control's `control:<arm>/<item>`, under the
 * arm's label. An arm or an item none of whose run cases is counted has no cell. Then, for each set
 * that did not run and that the source head requires (unrunSets), `set:<set>` under `head`: its 20
 * (B3) or 24 (split) required H runs, none scored, with its reason as `notRun` and the verdict
 * UNKNOWN. */
export function ownerCasesCells(
  runsDir: string,
  counts?: Readonly<Record<string, number>>
): CellLine[] {
  const rows = ownerCasesRows(runsDir);
  checkCounts(counts);
  const groups = rowsByRunCase(rows);
  const sets = unrunSets(rows);
  const unrun = new Set<OwnerCasesSet>(sets.map(({ set }) => set));
  return [
    ...OWNER_CASES_ARMS.flatMap((arm) =>
      armCells(groups, arm, armRunCases(arm, counts, unrun)).map((cell) =>
        armCellLine(cell, armTally(cell))
      )
    ),
    ...sets.flatMap((set) => {
      if (!set.required) return [];
      const count = REQUIRED_H_RUNS[set.set];
      return [
        CellLine.parse({
          scenario: "owner-cases",
          label: "head",
          cell: `set:${set.set}`,
          count,
          scored: 0,
          passes: 0,
          splits: 0,
          noPlan: 0,
          pending: 0,
          notRun: set.reason,
          verdict: cellVerdict(0, count, 0, false),
        }),
      ];
    }),
  ];
}

/**
 * The line `score.ts arms` prints for each arm that armRunCases gives a run case from `counts`: its
 * runs of those run cases that hold a row.json, its scored runs and its rig errors, then each
 * item's cell (armCellLine): how many of its counted runs that wrote a plan pass the item, fail it,
 * split on it (an item the panels judge) and are pending (while any are), and how many of them
 * wrote no plan (while any did), then its rule and its verdict, and where its splits decide that
 * verdict, what they would make it: an item that misses its bar and would clear it with its splits
 * counted as shown, or a control that does not hold and would with them counted as not shown. Then,
 * of the runs its cells count: the runs that wrote no plan, by name, which count against the arm;
 * the runs that met a read the case's records did not answer, with those paths; that met a write
 * the replay answered as not captured, its object held by neither the run nor a captured read,
 * with those routes (method and path); that met each of the five `approvalPaths`, with each
 * request's method and path, as `met` and `routeOf` name them; that met a read of a document the
 * stage withheld from them,
 * with those paths; that made a gh call no route answered, with those calls; that met a write the
 * replay refused, with those routes (method and path); that met a refusal Dispatch's own code made
 * of a write, with those routes and the status and code of each refusal; the runs that read one of
 * the arm's texts in the case's checkout, by name; the runs whose answered writes introduced a
 * block pointer Dispatch's `pmdoc.CheckBlockPointers` would refuse, by name with those pointers;
 * how many filings the stand-in stored without Dispatch's near-copy check over all of them
 * (`uncheckedFilings`); how many writes it stored that add or change a `:::check` block without
 * the rule of a check block's own attributes over all of them (`uncheckedCheckBlockWrites`); and
 * how many reads of a captured document's blocks the case's parser answered over all of them
 * (`capturedBlockReads`), so a reader sees how much of the arm's runs those known differences
 * could touch:
 *   `arm <arm>, label <label>: <n> runs, <s> scored, <e> rig errors; <item> <p> pass, <f> fail[,
 *   <x> split][, <k> no plan][, <q> pending] of <scored> scored, passes at <k> of <count>, verdict
 *   <v>[, and would clear the bar if its <x> splits were counted as shown]; control <item> <p>
 *   pass, <f> fail[, <x> split][, <k> no plan][, <q> pending] of <scored> scored, holds when fewer
 *   than <k> of <count> pass, verdict <v>[, and would hold if its <x> splits were counted as not
 *   shown]; …; no plan written by <k> of <c> counted runs[: <run>, …]; uncaptured reads met by <m>
 *   of <c> counted runs[: <path>, …]; uncaptured writes met by <u> of <c> counted runs[: <method>
 *   <path>, …]; withheld reads met by <h> of <c> counted runs[: <path>, …]; gh calls no route
 *   answered met by <g> of <c> counted runs[: <call>, …]; refused writes met by <w> of <c> counted
 *   runs[: <method> <path>, …]; writes Dispatch's own code refused met by <r> of <c> counted
 *   runs[: <method> <path> (<status> <code>), …]; the arm's texts in the checkout read
 *   by <t> of <c> counted runs[: <run>, …]; broken block pointers written by <b> of <c> counted
 *   runs[: <run> (<pointer>, …), …]; filings stored without Dispatch's near-copy check: <f> over
 *   <c> counted runs; writes adding or changing a check block stored without Dispatch's rule of
 *   its attributes: <w> over <c> counted runs; captured documents' blocks read with a made-up
 *   token, no ask and no embedding: <b> over <c> counted runs[; set <set>: not run: <reason>[;
 *   verdict UNKNOWN]]…`
 * The last, on an arm that takes runs of the set (ARMS) alone, is each set that did not run as the
 * source head decides it (unrunSets); an arm that takes none of its runs names none. An item's
 * cell counts the runs of each set it holds for, so a reader takes the item's count of one set
 * from the scored rows, each of which names its run case, and so its case's set.
 * The verdict stays the rule's: a note on the splits changes none.
 */
export function ownerCasesArmLines(
  runsDir: string,
  counts?: Readonly<Record<string, number>>
): string[] {
  const rows = ownerCasesRows(runsDir);
  checkCounts(counts);
  const groups = rowsByRunCase(rows);
  const sets = unrunSets(rows);
  const unrun = new Set<OwnerCasesSet>(sets.map(({ set }) => set));
  /** How many of `counted` meet `records`, and each record once, after ": ". */
  const met = (
    counted: ReplayScoredRow[],
    records: (row: ReplayScoredRow) => readonly string[]
  ) => {
    const meeting = counted.filter((row) => records(row).length > 0);
    const named = [...new Set(meeting.flatMap(records))];
    return `${meeting.length} of ${counted.length} counted runs${named.length === 0 ? "" : `: ${named.join(", ")}`}`;
  };
  /** A request as the line names it: its method and path. */
  const routeOf = (request: Pick<RefusedWrite, "method" | "path">) =>
    `${request.method} ${request.path}`;
  return OWNER_CASES_ARMS.flatMap((arm) => {
    const runCases = armRunCases(arm, counts, unrun);
    if (runCases.length === 0) return [];
    const names = new Set(runCases.map(({ runCase }) => ownerCasesCaseName(runCase)));
    const mine = rows.filter((each) => names.has(ownerCasesCaseName(each.runCase)));
    const cells = armCells(groups, arm, runCases);
    const counted = [
      ...new Map(cells.flatMap((cell) => cell.counted).map((row) => [row.run, row])).values(),
    ];
    const each = cells.map((cell) => {
      const tally = armTally(cell);
      const line = armCellLine(cell, tally);
      const tallies = [
        `${tally.passes} pass`,
        `${tally.fails} fail`,
        ...(cell.item.rule === undefined ? [`${tally.splits} split`] : []),
        ...(tally.noPlan > 0 ? [`${tally.noPlan} no plan`] : []),
        ...(tally.pending > 0 ? [`${tally.pending} pending`] : []),
      ].join(", ");
      const rule = cell.control
        ? `holds when fewer than ${controlBound(cell.count)} of ${cell.count} pass`
        : `passes at ${itemNeeds(cell.count)} of ${cell.count}`;
      // The splits decide the verdict where the cell fails and would hold with them counted the
      // other way, its runs with no plan counted as they are.
      const holds = cell.control ? controlHolds : itemHolds;
      const otherWay = tally.passes + (cell.control ? tally.noPlan : tally.splits);
      const decided = line.verdict === "fail" && holds(otherWay, cell.count);
      const splits = `its ${tally.splits} split${tally.splits === 1 ? "" : "s"}`;
      let note = "";
      if (decided)
        note = cell.control
          ? `, and would hold if ${splits} were counted as not shown`
          : `, and would clear the bar if ${splits} were counted as shown`;
      return `${cell.control ? "control " : ""}${cell.item.id} ${tallies} of ${line.scored} scored, ${rule}, verdict ${line.verdict}${note}`;
    });
    const scored = mine.filter(({ row }) => row.outcome === "scored").length;
    const records = [
      `no plan written by ${met(counted, (row) => (wroteNoPlan(row) ? [row.run] : []))}`,
      `uncaptured reads met by ${met(counted, (row) => row.uncaptured)}`,
      `uncaptured writes met by ${met(counted, (row) => row.uncapturedWrites.map(routeOf))}`,
      ...APPROVAL_PATHS.map(
        (approvalPath) =>
          `${approvalPath} met by ${met(counted, (row) =>
            row.approvalPaths.filter((entry) => entry.approvalPath === approvalPath).map(routeOf)
          )}`
      ),
      `withheld reads met by ${met(counted, (row) => row.withheld)}`,
      `gh calls no route answered met by ${met(counted, (row) => row.noRoute)}`,
      `refused writes met by ${met(counted, (row) => row.refusedWrites.map(routeOf))}`,
      `writes Dispatch's own code refused met by ${met(counted, (row) =>
        row.dispatchRefusals.map(
          ({ method, path, refusal }) => `${method} ${path} (${refusal.status} ${refusal.code})`
        )
      )}`,
      `the arm's texts in the checkout read by ${met(counted, (row) =>
        row.ownerTextReads.length > 0 ? [row.run] : []
      )}`,
      `broken block pointers written by ${met(counted, (row) =>
        row.brokenPointers.length > 0
          ? [`${row.run} (${row.brokenPointers.map((entry) => entry.pointer).join(", ")})`]
          : []
      )}`,
      `filings stored without Dispatch's near-copy check: ${counted.reduce(
        (sum, row) => sum + row.uncheckedFilings,
        0
      )} over ${counted.length} counted runs`,
      `writes adding or changing a check block stored without Dispatch's rule of its attributes: ${counted.reduce(
        (sum, row) => sum + row.uncheckedCheckBlockWrites,
        0
      )} over ${counted.length} counted runs`,
      `captured documents' blocks read with a made-up token, no ask and no embedding: ${counted.reduce(
        (sum, row) => sum + row.capturedBlockReads,
        0
      )} over ${counted.length} counted runs`,
    ];
    records.push(
      ...sets
        .filter((set) => ARMS[arm].runs[set.set] > 0)
        .map(
          (set) =>
            `set ${set.set}: not run: ${set.reason}${set.required ? "; verdict UNKNOWN" : ""}`
        )
    );
    return [
      `arm ${arm}, label ${ARMS[arm].label}: ${mine.length} runs, ${scored} scored, ${mine.length - scored} rig errors; ${[...each, ...records].join("; ")}`,
    ];
  });
}
