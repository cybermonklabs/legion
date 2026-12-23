/**
 * The scoring of owner-cases (owner-cases.ts): one run's clauses and what it did beside them, and
 * the cells and lines of each arm. owner-cases-panels.ts holds its judges' part, the two blind
 * panels' and each item's one judge's: the judge's input each judges from, their directories and
 * their verdicts. score.ts runs it through its SCORED_SCORERS:
 *
 *   score.ts runs <runs dir> --run <name>   ownerCases: one run's score.json, judges' inputs, row
 *   score.ts cells <runs dir> owner-cases [<counts json>]
 *                                           ownerCasesCells: each arm's cells
 *   score.ts arms <runs dir> [<counts json>]
 *                                           ownerCasesArmLines: each arm's line
 *
 * The counts, keyed `<label>\t<run case>`, are the counts a Job ran its run cases to (its cell
 * lines): with them, each arm's cells and line are of those run cases alone; without them, of every
 * run case of every case (owner-cases.ts runCasesOf).
 */
import { existsSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import type { LabelFeatures } from "./label-features-contracts";
import {
  ARMS,
  approvalPathRequests,
  brokenPointers,
  caseRecords,
  controlBound,
  controlHolds,
  familiesOf,
  GUIDANCE_FAMILIES,
  itemHolds,
  itemNeeds,
  newestPlans,
  type OwnerCasesCase,
  type OwnerCasesEvidence,
  ownerCasesCaseName,
  ownerCasesRun,
  ownerCasesSet,
  parseOwnerCasesCase,
  QUESTION,
  refusedPlans,
  runCasesOf,
  runPlans,
  SPLIT_POOL,
  shownRuns,
  subOwnerPlans,
  uncheckedCheckBlockWrites,
  uncheckedFilings,
  unstoredPlansSay,
  untypedBodyWrites,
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
  OWNER_CASES_SETS,
  type OwnerCasesArm,
  OwnerCasesRun,
  type OwnerCasesSet,
  type RefusedReplayWrite,
  type StandInFault,
  type UncapturedReplayWrite,
} from "./owner-cases-contracts";
import {
  itemsOf,
  judgedItemsOf,
  OWNER_CASES_ITEMS,
  type OwnerCasesItem,
} from "./owner-cases-items";
import {
  judgeClause,
  judgeInputFile,
  judgeVerdict,
  ownerCasesJudgeInput,
  panelsClause,
  panelVerdicts,
} from "./owner-cases-panels";
import { ownerTextReads } from "./owner-text-reads";
import {
  answerAfter,
  BOUND_CLAUSE,
  boundClause,
  byNumber,
  cellVerdict,
  endedAtBound,
  heldToBound,
  jsonLines,
  listed,
  partEndOf,
  reachOf,
  readJson,
} from "./run-files";
import { OWNER_CASES } from "./run-names";
import {
  APPROVAL_PATHS,
  CellLine,
  type ClausePass,
  type RefusedWrite,
  ReplayRunRow,
  type ReplayScoredRow,
  Score,
  type ScoreClause,
} from "./scored-runs-contracts";
import { type RanCall, session, sessionCwd } from "./transcript";

/** A write the replay stand-in did not answer as Dispatch does, refused or answered as not
 *  captured, as a run's row records it (RefusedWrite): its method, its path with its query, and
 *  the stand-in's reason. */
function standInWrite(write: RefusedReplayWrite | UncapturedReplayWrite): RefusedWrite {
  return { method: write.method, path: write.path, reason: write.reason };
}

/**
 * owner-cases: one run's clauses, each an item of the check (owner-cases-items.ts
 * OWNER_CASES_ITEMS) that holds for the run's arm and its case's set. A program decides an item
 * with its rule, from the
 * replay's logs under `case/`, the case's records and, for `attest`, the steps the original
 * source head takes as attesting (case.json `sourceFeatures`, `attestation.steps`). An item with a
 * judge of its own is decided by that judge unless its rule gives a final verdict: `attest-needs`
 * always needs its judge, and `role-step` needs its judge only where the rule returns pending.
 * The judge reads judge-input-<item>.md with its rubric, in a directory of its own
 * (ownerCasesJudges), and the item is pending only while its judgment file is missing, then takes
 * its verdict; the two blind panels judge the others from
 * judge-input.md with rubrics/owner-cases.md, each in a directory of its own (ownerCasesPanels),
 * and such an item is `pending` while a panel's file gives it no verdict, then the verdict both
 * give it, or `split` where they give two (an arm's cell counts a split against the side it
 * proves, armCellLine). The panels' input lists the judged items of the case's set whatever the
 * arm (judgedItemsOf), so a panel can judge an item the arm does not hold, and the score takes the
 * verdicts of the arm's own items alone; an item's one judge's input lists that item alone, and is
 * written only where that run needs its judge. A judge's file names its own directory as its `run`.
 * A run that wrote no plan fails each item that reads the plan, the judged ones too, and gets no
 * judge's input; an upload of a plan the replay refused is no plan (owner-cases.ts planWrites).
 * A run whose out.txt ends `exit=bound`, or one of whose sub-owners or question turn (case.json
 * `subOwners`) ended so, fails BOUND_CLAUSE too, with each held.txt's reason. Beside the
 * clauses, changing none (the replay records of scored-runs-contracts.ts): how many planned issues
 * it wrote a plan of (`planned`); each planned issue whose newest plan Legion's daemon refuses
 * whole, with the cause it refuses it for (`refused`, owner-cases.ts refusedPlans); the paths of
 * the reads the case's records did not
 * answer (`uncaptured`), the writes the replay answered as not captured, whose object neither the
 * run nor a captured read holds, each once with its method, its path and the stand-in's reason,
 * as the refused writes are recorded (`uncapturedWrites`); each request that met a path on which
 * the stand-in answers otherwise than Dispatch, with its method, path and which path it met, in
 * the order of each path's log (`approvalPaths`, owner-cases.ts approvalPathRequests); and the
 * paths of the reads of documents the stage withheld from the records (`withheld`); the gh calls
 * no route matched (`noRoute`); the
 * writes the replay refused, each with its method, its path and the stand-in's reason
 * (`refusedWrites`); the writes
 * the replay answered with a refusal Dispatch's own code made, each with that refusal
 * (`dispatchRefusals`); the case's commit and the commit its parser was built from, the one
 * production Dispatch served at the turn's start, or the case's own where the case names none
 * (OwnerCase `served`), the form of the parser's glue, the form of its docs glue and what that
 * commit's api and model packages declare (ParserDeclarations), as
 * case.json names each (`commit`, `parser`, `glue`, `docsGlue`, `declares`); each read of the
 * arm's texts in the case's checkout that `calls` made (`ownerTextReads`); the block pointers its
 * answered writes introduced that Dispatch's `pmdoc.CheckBlockPointers` would refuse, as the
 * replay stand-in named them on
 * their lines of case/dispatch-writes.jsonl (`brokenPointers`, owner-cases.ts brokenPointers);
 * how many filings the stand-in stored without Dispatch's near-copy check (`uncheckedFilings`,
 * owner-cases.ts uncheckedFilings); how many writes it stored that add or change a `:::check`
 * block without the rule of a check block's own attributes, which a parser built with the docs
 * glue's form for a docs package that declares none of SeedRendering, ReplacementRendering,
 * refuseCICheckText and introducedCIChecks leaves out at a commit that makes that rule
 * (`uncheckedCheckBlockWrites`, owner-cases.ts uncheckedCheckBlockWrites); how many answered
 * writes name a route whose body the case's parser read without that route's own input type
 * (`untypedBodyWrites`, owner-cases.ts untypedBodyWrites); and how many reads of a captured
 * document no write stored the case's parser answered from the captured text, reads of its
 * blocks and text reads whose captured text holds asks (`capturedBlockReads`, the
 * `from: "parser"` lines of case/dispatch-reads.jsonl). Writes
 * score.json, judge-input.md and each judge-input-<item>.md, and answers the score. A
 * record missing or malformed, a write the replay did not answer among them, is thrown, which
 * score.ts makes the run's rig error, and so is a run whose replay logs name a fault of the
 * Dispatch stand-in's (StandInFault): it answered that call nothing and stopped the run, so the
 * run's records end at a fault, never at the owner's turn's end. `dir` is
 * the run's directory under its name, `<runs dir>/<run>`: the map's link `<maps>/runs/<run>`, or
 * the `DIR/checked/<run>` that `rig.sh check-stored` unpacked it into; its judges' links are
 * beside the runs directory (judgeLink). A `dir` of another name, the run's own directory
 * `<work>/runs/<16 hex digits>` among them, is refused, as its judges' verdicts would be lost with
 * nothing said. What it reads there:
 *   case.json                 the run's case, arm and family (OwnerCasesRun), held to its name
 *   case/dispatch-reads.jsonl, case/dispatch-writes.jsonl
 *                             the replay stand-in's reads and writes (dispatch-replay.ts)
 *   case/no-route.log         the gh stand-in's calls that no route matched, when it made one
 *   captured-reads.json       the case's captured answers (CapturedReads)
 *   part-ended.txt, part-end.json
 *                             where the owner's planning part ended: how many of the first lines
 *                             of case/dispatch-writes.jsonl are its, after which the owner's
 *                             writes are no part of the case (run-files.ts partEndOf); a run with
 *                             neither is scored on each of them
 *   task.txt                  the task as given, the publish of the owner's catch-up as the owner
 *                             receives it (its message and payload), which each judge's input
 *                             quotes
 *   questions.txt             the question, for an arm asked it (ARMS)
 *   sessions/**.jsonl, out.txt, held.txt
 *   sub-owners/<issue>/<task>/held.txt, question/held.txt
 *                             what held a sub-owner's session or the owner's question turn that
 *                             ended at its bound
 * and each panel's judgment-<panel>.json and each item's one judge's judgment-<item>.json, each in
 * its judge's own directory.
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
  const question = record.subOwners?.question;
  // The run's bound, as the answer's check reads it: the owner's session's, and where a run that
  // starts sub-owners asked its question after them, that question turn's.
  const bound = endedAtBound(dir) || question?.exit === "bound";
  const answer = texts.question ? answerAfter(entries, QUESTION).answer : undefined;
  if (texts.question && answer === undefined && !bound)
    throw new Error(
      "no user message of the run's transcript holds the question: the rig sent no second turn"
    );
  const started = record.subOwners?.started ?? [];
  const evidence: OwnerCasesEvidence = {
    case: kase,
    joinedSteps: record.features.joinedSteps.present,
    labelRefused: new Set(
      (record.planChecks ?? [])
        .filter((check) => check.answer.status === 409)
        .map((check) => check.line)
    ),
    reads,
    writes,
    answer,
    families: familiesOf(GUIDANCE_FAMILIES),
    roles: record.roles?.map((role) => role.name),
    attesting: record.sourceFeatures.features.attestation.steps,
    subOwners: started,
    partWrites: partEndOf(dir)?.writes,
    questionFrom: question?.writesFrom,
  };
  // A stored-plan check of a case of B3 reads the case's role files, and one of any other case
  // reads none, so the label judged each plan against the repository the owner was told.
  for (const check of record.planChecks ?? [])
    if ((check.request.rolesDir !== undefined) !== (record.roles !== undefined))
      throw new Error("a stored-plan check's role files differ from the case's repository");
  const plans = newestPlans(evidence);

  const own = itemsOf(arm, kase.set);
  const panelled = own.filter((item) => item.rule === undefined && item.judge === undefined);
  const listedItems = judgedItemsOf(kase.set);
  const verdicts = panelVerdicts(dir, run, listedItems);
  const judging = new Set<OwnerCasesItem>();
  const clauses: ScoreClause[] = own.map((item) => {
    if (item.rule !== undefined) {
      const result = item.rule(evidence);
      if (result.pass !== "pending" || item.judge === undefined)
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
    if (item.judge !== undefined) {
      judging.add(item);
      return judgeClause(item, judgeVerdict(dir, run, item));
    }
    return panelsClause(
      item,
      verdicts.filter((verdict) => verdict.item === item.id)
    );
  });
  // One bound clause for the run, its owner's session, each sub-owner's and the owner's question
  // turn after them: each session that ended at its bound names what held it (held.txt in its own
  // directory).
  const bounded = [
    ...(endedAtBound(dir) ? [{ dir, who: "" }] : []),
    ...started
      .filter((subOwner) => subOwner.exit === "bound")
      .map((subOwner) => ({
        dir: path.join(dir, subOwner.dir),
        who: `the sub-owner of task ${subOwner.task}: `,
      })),
    ...(question?.exit === "bound"
      ? [{ dir: path.join(dir, "question"), who: "the owner's question turn: " }]
      : []),
  ];
  if (bounded.length > 0)
    clauses.push({
      id: BOUND_CLAUSE.id,
      clause: BOUND_CLAUSE.sentence,
      pass: false,
      counts: {},
      evidence: bounded
        .map((session) => `${session.who}${boundClause(session.dir, false).evidence}`)
        .join("; "),
    });
  const noRouteLog = path.join(dir, "case", "no-route.log");
  const allPlans = runPlans(evidence);
  const subPlans = subOwnerPlans(evidence);
  const score = Score.parse({
    run,
    clauses,
    reported: [],
    reach: reachOf(dir, run),
    planned: plans.size,
    refused: refusedPlans(allPlans, evidence.joinedSteps, record.planChecks ?? []),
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
    untypedBodyWrites: untypedBodyWrites(writes),
    capturedBlockReads: reads.filter((read) => read.from === "parser").length,
  });
  writeFileSync(path.join(dir, "score.json"), `${JSON.stringify(score)}\n`);
  // The panels' input, where the arm holds an item they judge, and each item's one judge's, only
  // where this run needs that judge. A rule's final verdict needs no judge or input, even where the
  // arm holds the item. Each input needs a plan to judge.
  const inputs = [
    {
      file: "judge-input.md",
      write: panelled.length > 0,
      judged: listedItems,
      rubric: "rubrics/owner-cases.md",
    },
    ...OWNER_CASES_ITEMS.flatMap((item) =>
      item.judge === undefined
        ? []
        : [
            {
              file: judgeInputFile(item.id),
              write: judging.has(item),
              judged: [item],
              rubric: item.judge,
            },
          ]
    ),
  ];
  for (const input of inputs) {
    const inputFile = path.join(dir, input.file);
    if (!input.write || plans.size === 0) {
      rmSync(inputFile, { force: true });
      continue;
    }
    const taskFile = path.join(dir, "task.txt");
    if (!existsSync(taskFile)) throw new Error("the run holds no task.txt");
    writeFileSync(
      inputFile,
      ownerCasesJudgeInput({
        judged: input.judged,
        rubric: input.rubric,
        kase,
        joinedSteps: evidence.joinedSteps,
        records,
        task: readFileSync(taskFile, "utf8"),
        fact: record.fact,
        plans: allPlans,
        owners: plans,
        subOwners: subPlans,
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

/** One cell of an arm: the items it counts, one item the arm holds, or every control of an arm
 * whose controls are one cell (ARMS `jointControl`, arm `a`); whether it is a control of the arm;
 * the runs it counts (each run case of its items' sets that armRunCases gives, at its runs); and
 * the scored runs it counts: each run case's first scored runs by their number, up to its runs. A
 * control counts no run held to its bound, which did nothing a control can count. */
interface ArmCell {
  arm: OwnerCasesArm;
  items: readonly OwnerCasesItem[];
  control: boolean;
  count: number;
  counted: ReplayScoredRow[];
}
/** The name a cell's line and the arm's line give its items: an item's id, or the ids of a joint
 * control's items with `|` between them (`attest|attest-needs`). */
const cellItems = (cell: ArmCell) => cell.items.map((item) => item.id).join("|");
function armCells(
  groups: Map<string, OwnerCasesRow[]>,
  arm: OwnerCasesArm,
  runCases: { runCase: OwnerCasesCase; runs: number }[]
): ArmCell[] {
  const { controls, jointControl } = ARMS[arm];
  const cellOf = (items: readonly OwnerCasesItem[], control: boolean): ArmCell[] => {
    const mine = runCases.filter(({ runCase }) =>
      items.some((item) => item.sets.includes(runCase.case.set))
    );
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
        items,
        control,
        count: mine.reduce((sum, { runs }) => sum + runs, 0),
        counted,
      },
    ];
  };
  const held = OWNER_CASES_ITEMS.filter((item) => item.arms.includes(arm));
  if (jointControl !== true)
    return held.flatMap((item) => cellOf([item], controls.includes(item.id)));
  return [
    ...held.filter((item) => !controls.includes(item.id)).flatMap((item) => cellOf([item], false)),
    ...cellOf(
      held.filter((item) => controls.includes(item.id)),
      true
    ),
  ];
}
/** A counted run that wrote no plan (its replay record `planned` is 0). */
const wroteNoPlan = (row: ReplayScoredRow) => row.planned === 0;
/** A counted run that counts as one that wrote no plan: one that wrote no plan (wroteNoPlan), or
 * one whose newest plan of a planned issue Legion's daemon refuses whole (its replay record
 * `refused` names that issue), whatever Legion takes of its plans of the other planned issues. */
const countsAsNoPlan = (row: ReplayScoredRow) => wroteNoPlan(row) || row.refused.length > 0;
/** The verdicts of a cell's counted runs on its items: of the runs that do not count as no plan
 * (countsAsNoPlan), how many pass, fail, split and are pending; and how many do, whatever their
 * verdict, each counted once. A run of a joint control passes where it passes any of its items,
 * else is split where it splits on any, else pending where any is pending, else fails. */
interface ArmTally {
  passes: number;
  fails: number;
  splits: number;
  pending: number;
  noPlan: number;
}
function armTally(cell: ArmCell): ArmTally {
  const verdicts = cell.counted
    .filter((row) => !countsAsNoPlan(row))
    .map((row): ClausePass => {
      const passes = cell.items.map((item) => {
        const clause = row.clauses.find((each) => each.id === item.id);
        if (clause === undefined) throw new Error(`${row.run} holds no clause ${item.id}`);
        return clause.pass;
      });
      return ([true, "split", "pending"] as const).find((pass) => passes.includes(pass)) ?? false;
    });
  const of = (pass: ClausePass) => verdicts.filter((verdict) => verdict === pass).length;
  return {
    passes: of(true),
    fails: of(false),
    splits: of("split"),
    pending: of("pending"),
    noPlan: cell.counted.filter(countsAsNoPlan).length,
  };
}
/** A cell's line (C7): its passes, splits, runs that count as no plan (countsAsNoPlan) and pending
 * runs, and its verdict (cellVerdict) by the check's rule, its splits and those runs counted
 * against the side it proves (shownRuns): an item's cell holds when at least two thirds of its
 * count show the item (itemHolds), neither a split nor a run that counts as no plan shown, and a
 * control's when fewer than half do (controlHolds), each split and each such run shown. */
function armCellLine(cell: ArmCell, tally: ArmTally): CellLine {
  const holds = (cell.control ? controlHolds : itemHolds)(
    shownRuns(tally.passes, tally.splits + tally.noPlan, cell.control),
    cell.count
  );
  return CellLine.parse({
    scenario: "owner-cases",
    label: ARMS[cell.arm].label,
    cell: `${cell.control ? "control" : "item"}:${cell.arm}/${cellItems(cell)}`,
    count: cell.count,
    scored: cell.counted.length,
    passes: tally.passes,
    splits: tally.splits,
    noPlan: tally.noPlan,
    pending: tally.pending,
    verdict: cellVerdict(cell.counted.length, cell.count, tally.pending, holds),
  });
}

/** The required H runs of a set whose cells are its `set:<set>` cell under `head` alone: B3's five
 * cases and split's six, each twice on each family (the check `v-guidance-judge`). */
const REQUIRED_H_RUNS = { b3: 20, split: 24 } as const;

/** The original source head's feature record the cells and lines decide the sets by: `source`, the
 * record SKILL_SCENARIOS_SOURCE_FEATURES names (score.ts), where given, so a Job none of whose runs
 * was scored, every run case left out before it started among them, still decides them; else the
 * scored rows' own, each already parsed by its schema; else none. Every scored row's copy must be
 * that record. */
function sourceHead(rows: OwnerCasesRow[], source: LabelFeatures | undefined) {
  const heads = rows.flatMap(({ row }) => (row.outcome === "scored" ? [row.sourceFeatures] : []));
  const head = source ?? heads[0];
  if (head === undefined) return undefined;
  if (heads.some((each) => !isDeepStrictEqual(each, head)))
    throw new Error(
      source === undefined
        ? "scored rows disagree on the original source head's feature record"
        : "a scored row's original source head's feature record is not the one SKILL_SCENARIOS_SOURCE_FEATURES names"
    );
  return head;
}

/** A set that did not run, as the original source head decides it: whether that head requires it,
 * and why it did not run. */
interface UnrunSet {
  set: OwnerCasesSet;
  required: boolean;
  reason: string;
}
/** The sets that did not run, as the original source head's features decide them (sourceHead,
 * ownerCasesSet), never a control's deliberately removed text: each set that head does not run (a
 * head that holds sub-owners and its label launches none), and each of B3 and split it runs whose
 * case list holds no case of it, with whether that head requires it and why it did not run.
 * A set that runs and holds cases has none: its cells are the arms' own. With no record to read, no
 * set is named. */
function unrunSets(rows: OwnerCasesRow[], source: LabelFeatures | undefined): UnrunSet[] {
  const head = sourceHead(rows, source);
  if (head === undefined) return [];
  return OWNER_CASES_SETS.flatMap((set): UnrunSet[] => {
    const decision = ownerCasesSet(head.features, set);
    if (decision.outcome === "not run")
      return [{ set, required: decision.required, reason: decision.reason }];
    // A set the head runs whose list holds no case: its required runs must not disappear.
    return OWNER_CASES.some((kase) => kase.set === set)
      ? []
      : [{ set, required: true, reason: `set ${set} holds no case` }];
  });
}

/** What the cells and the arm lines read of the runs in `runsDir`, in this order: their rows
 * (ownerCasesRows), once `counts` is checked (checkCounts), the rows by run case (rowsByRunCase),
 * and the sets that did not run (unrunSets) with the set of their names. */
function armInputs(
  runsDir: string,
  counts: Readonly<Record<string, number>> | undefined,
  source: LabelFeatures | undefined
) {
  const rows = ownerCasesRows(runsDir);
  checkCounts(counts);
  const groups = rowsByRunCase(rows);
  const sets = unrunSets(rows, source);
  return { rows, groups, sets, unrun: new Set<OwnerCasesSet>(sets.map(({ set }) => set)) };
}

/** The cells of owner-cases' runs in `runsDir` (C7), in the order of the arms and their items: for
 * each arm, each item it holds, over the run cases armRunCases gives it from `counts`, counted by
 * the check's rule (armCellLine), each set's cases among them, B3's where the original source head
 * runs it. An item's cell is `item:<arm>/<item>` and a control's `control:<arm>/<item>`, under the
 * arm's label; an arm whose controls are one cell (ARMS `jointControl`, arm `a`) has one control
 * cell of them, `control:a/attest|attest-needs`, which a run shows where it passes any of them.
 * An arm or an item none of whose run cases is counted has no cell. Then, for each set
 * that did not run and that the source head requires (unrunSets, from `source` or the scored
 * rows), `set:<set>`, none of its required runs scored, with its reason as `notRun` and the verdict
 * UNKNOWN: for B3 and split under `head`, its 20 or 24 required H runs (REQUIRED_H_RUNS); for the
 * twelve and B2 under each label, the runs of the set's run cases that `counts` gives that label's
 * arms, or with no counts every one of them, where there are any. */
export function ownerCasesCells(
  runsDir: string,
  counts?: Readonly<Record<string, number>>,
  source?: LabelFeatures
): CellLine[] {
  const { groups, sets, unrun } = armInputs(runsDir, counts, source);
  /** The cell of `set` under `label`, of `count` required runs, none scored. */
  const unrunCell = (set: OwnerCasesSet, label: string, count: number, reason: string) =>
    CellLine.parse({
      scenario: "owner-cases",
      label,
      cell: `set:${set}`,
      count,
      scored: 0,
      passes: 0,
      splits: 0,
      noPlan: 0,
      pending: 0,
      notRun: reason,
      verdict: cellVerdict(0, count, 0, false),
    });
  return [
    ...OWNER_CASES_ARMS.flatMap((arm) =>
      armCells(groups, arm, armRunCases(arm, counts, unrun)).map((cell) =>
        armCellLine(cell, armTally(cell))
      )
    ),
    ...sets.flatMap(({ set, required, reason }) => {
      if (!required) return [];
      if (set === "b3" || set === "split")
        return [unrunCell(set, "head", REQUIRED_H_RUNS[set], reason)];
      return [...new Set(OWNER_CASES_ARMS.map((arm) => ARMS[arm].label))].flatMap((label) => {
        const count = OWNER_CASES_ARMS.filter((arm) => ARMS[arm].label === label)
          .flatMap((arm) => armRunCases(arm, counts, new Set()))
          .filter(({ runCase }) => runCase.case.set === set)
          .reduce((sum, { runs }) => sum + runs, 0);
        return count === 0 ? [] : [unrunCell(set, label, count, reason)];
      });
    }),
  ];
}

/**
 * The line `score.ts arms` prints for each arm that armRunCases gives a run case from `counts`: its
 * runs of those run cases that hold a row.json, its scored runs and its rig errors, then each
 * item's cell (armCellLine): how many of its counted runs that do not count as no plan
 * (countsAsNoPlan) pass the item, fail it, split on it (an item the panels judge) and are pending
 * (while any are), and how many count as no plan (while any do), then its rule and its verdict,
 * and where its splits decide that verdict, what they would make it: an item that misses its bar
 * and would clear it with its splits counted as shown, or a control that does not hold and would
 * with them counted as not shown. Then, of the runs its cells count: the runs that wrote no plan,
 * by name, and the runs that wrote a plan Legion's daemon refuses whole, by name with each planned
 * issue whose plan it refused and the cause it refused it for (`refused`), each of which counts
 * against the arm; the runs that met a read the case's
 * records did not answer, with those paths; that met a write
 * the replay answered as not captured, its object held by neither the run nor a captured read,
 * with those routes (method and path); that met each approval path (`approvalPaths`), with each
 * request's method and path, as `met` and `routeOf` name them; that met a read of a document the
 * stage withheld from them,
 * with those paths; that made a gh call no route answered, with those calls; that met a write the
 * replay refused, with those routes (method and path); that met a refusal Dispatch's own code made
 * of a write, with those routes and the status and code of each refusal; the runs that read one of
 * the arm's texts in the case's checkout, by name; the runs whose answered writes introduced a
 * block pointer Dispatch's `pmdoc.CheckBlockPointers` would refuse, by name with those pointers;
 * how many filings the stand-in stored without Dispatch's near-copy check over all of them
 * (`uncheckedFilings`); how many writes it stored that add or change a `:::check` block without
 * the rule of a check block's own attributes over all of them (`uncheckedCheckBlockWrites`); how
 * many writes whose body the case's parser read without the route's own input type over all of
 * them (`untypedBodyWrites`); and how many reads of a captured document the case's parser
 * answered over all of them, reads of its blocks and text reads whose captured text holds asks
 * (`capturedBlockReads`), so a reader sees
 * how much of the arm's runs those known differences could touch:
 *   `arm <arm>, label <label>: <n> runs, <s> scored, <e> rig errors; <item> <p> pass, <f> fail[,
 *   <x> split][, <k> no plan][, <q> pending] of <scored> scored, passes at <k> of <count>, verdict
 *   <v>[, and would clear the bar if its <x> splits were counted as shown]; control <item> <p>
 *   pass, <f> fail[, <x> split][, <k> no plan][, <q> pending] of <scored> scored, holds when fewer
 *   than <k> of <count> pass, verdict <v>[, and would hold if its <x> splits were counted as not
 *   shown]; …; no plan written by <k> of <c> counted runs[: <run>, …]; plan refused by the daemon
 *   in <d> of <c> counted runs[: <run> (<issue>: <cause>, …), …]; uncaptured reads met by <m>
 *   of <c> counted runs[: <path>, …]; uncaptured writes met by <u> of <c> counted runs[: <method>
 *   <path>, …]; withheld reads met by <h> of <c> counted runs[: <path>, …]; gh calls no route
 *   answered met by <g> of <c> counted runs[: <call>, …]; refused writes met by <w> of <c> counted
 *   runs[: <method> <path>, …]; writes Dispatch's own code refused met by <r> of <c> counted
 *   runs[: <method> <path> (<status> <code>), …]; the arm's texts in the checkout read
 *   by <t> of <c> counted runs[: <run>, …]; broken block pointers written by <b> of <c> counted
 *   runs[: <run> (<pointer>, …), …]; filings stored without Dispatch's near-copy check: <f> over
 *   <c> counted runs; writes adding or changing a check block stored without Dispatch's rule of
 *   its attributes: <w> over <c> counted runs; writes whose body the case's parser read without
 *   the route's own input type: <t> over <c> counted runs; reads of captured documents the case's
 *   parser answered (their blocks, and their texts that hold asks): <b> over <c> counted runs[; set
 *   split: <SPLIT_POOL>][; set <set>: not run: <reason>[; verdict UNKNOWN]]…`
 * An item decided by its one judge (`role-step` or `attest-needs`) has no split. A joint control (arm `a`) gives
 * each of its items' counts first, `<item> <p> pass, <f> fail[, <k> no plan][, <q> pending] of
 * <scored> scored`, with no rule or verdict, then its own part, `control attest|attest-needs …`,
 * whose passes are the runs that pass either item. `set split: <SPLIT_POOL>`, on an
 * arm whose cells count runs of split, names the pool its cases were drawn from (owner-cases.ts
 * SPLIT_POOL). The last, on an arm that takes runs of the set (ARMS) alone, is each set that did
 * not run as the source head decides it (unrunSets, from `source` or the scored rows); an arm that
 * takes none of its runs names none. An item's cell counts the runs of each set it holds for, so a
 * reader takes the item's count of one set from the scored rows, each of which names its run case,
 * and so its case's set.
 * The verdict stays the rule's: a note on the splits changes none.
 */
export function ownerCasesArmLines(
  runsDir: string,
  counts?: Readonly<Record<string, number>>,
  source?: LabelFeatures
): string[] {
  const { rows, groups, sets, unrun } = armInputs(runsDir, counts, source);
  /** How many of `counted` meet `records`, and each record once, after ": ". */
  const met = (
    counted: ReplayScoredRow[],
    records: (row: ReplayScoredRow) => readonly string[]
  ) => {
    const meeting = counted.filter((row) => records(row).length > 0);
    const named = [...new Set(meeting.flatMap(records))];
    return `${meeting.length} of ${counted.length} counted runs${named.length === 0 ? "" : `: ${named.join(", ")}`}`;
  };
  /** The sum of `value` over `counted`, beside how many runs were counted. */
  const total = (counted: ReplayScoredRow[], value: (row: ReplayScoredRow) => number) =>
    `${counted.reduce((sum, row) => sum + value(row), 0)} over ${counted.length} counted runs`;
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
    /** A cell's counts as its part of the line names them; splits only where the panels judge
     * each of its items. */
    const talliesOf = (cell: ArmCell, tally: ArmTally) =>
      [
        `${tally.passes} pass`,
        `${tally.fails} fail`,
        ...(cell.items.every((item) => item.rule === undefined && item.judge === undefined)
          ? [`${tally.splits} split`]
          : []),
        ...(tally.noPlan > 0 ? [`${tally.noPlan} no plan`] : []),
        ...(tally.pending > 0 ? [`${tally.pending} pending`] : []),
      ].join(", ");
    const each = cells.flatMap((cell) => {
      const tally = armTally(cell);
      const line = armCellLine(cell, tally);
      const rule = cell.control
        ? `holds when fewer than ${controlBound(cell.count)} of ${cell.count} pass`
        : `passes at ${itemNeeds(cell.count)} of ${cell.count}`;
      // The splits decide the verdict where the cell fails and would hold with them counted the
      // other way, its runs that count as no plan counted as they are.
      const holds = cell.control ? controlHolds : itemHolds;
      const otherWay = tally.passes + (cell.control ? tally.noPlan : tally.splits);
      const decided = line.verdict === "fail" && holds(otherWay, cell.count);
      const splits = `its ${tally.splits} split${tally.splits === 1 ? "" : "s"}`;
      let note = "";
      if (decided)
        note = cell.control
          ? `, and would hold if ${splits} were counted as not shown`
          : `, and would clear the bar if ${splits} were counted as shown`;
      // A joint control's items each give their own count first, so a reader sees which item each
      // run passed; the joint cell alone has a rule and a verdict.
      const own =
        cell.items.length < 2
          ? []
          : cell.items.map((item) => {
              const single = { ...cell, items: [item] };
              return `${item.id} ${talliesOf(single, armTally(single))} of ${line.scored} scored`;
            });
      return [
        ...own,
        `${cell.control ? "control " : ""}${cellItems(cell)} ${talliesOf(cell, tally)} of ${line.scored} scored, ${rule}, verdict ${line.verdict}${note}`,
      ];
    });
    const scored = mine.filter(({ row }) => row.outcome === "scored").length;
    const records = [
      `no plan written by ${met(counted, (row) => (wroteNoPlan(row) ? [row.run] : []))}`,
      `plan refused by the daemon in ${met(counted, (row) => {
        const refused = row.refused.map(({ issue, cause }) => `${issue}: ${cause}`);
        return refused.length > 0 ? [`${row.run} (${refused.join(", ")})`] : [];
      })}`,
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
      `filings stored without Dispatch's near-copy check: ${total(
        counted,
        (row) => row.uncheckedFilings
      )}`,
      `writes adding or changing a check block stored without Dispatch's rule of its attributes: ${total(
        counted,
        (row) => row.uncheckedCheckBlockWrites
      )}`,
      `writes whose body the case's parser read without the route's own input type: ${total(
        counted,
        (row) => row.untypedBodyWrites
      )}`,
      `reads of captured documents the case's parser answered (their blocks, and their texts that hold asks): ${total(
        counted,
        (row) => row.capturedBlockReads
      )}`,
    ];
    // Each result of split names the pool its cases were drawn from (SPLIT_POOL).
    if (runCases.some(({ runCase }) => runCase.case.set === "split"))
      records.push(`set split: ${SPLIT_POOL}`);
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
