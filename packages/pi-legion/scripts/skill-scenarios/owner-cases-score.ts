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

function standInWrite(write: RefusedReplayWrite | UncapturedReplayWrite): RefusedWrite {
  return { method: write.method, path: write.path, reason: write.reason };
}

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
  for (const check of record.planChecks ?? []) {
    const context = check.request.roles?.map(({ name, type }) => ({ name, type }));
    const expected = record.roles?.map(({ name, type }) => ({ name, type }));
    if (!isDeepStrictEqual(context, expected))
      throw new Error("a stored-plan check's roles differ from the case's deployment");
  }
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

interface OwnerCasesRow {
  name: string;
  runCase: OwnerCasesCase;
  n: number;
  row: ReplayRunRow;
}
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

interface ArmCell {
  arm: OwnerCasesArm;
  items: readonly OwnerCasesItem[];
  control: boolean;
  count: number;
  counted: ReplayScoredRow[];
}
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
const wroteNoPlan = (row: ReplayScoredRow) => row.planned === 0;
const countsAsNoPlan = (row: ReplayScoredRow) => wroteNoPlan(row) || row.refused.length > 0;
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

const REQUIRED_H_RUNS = { b3: 20, split: 24 } as const;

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

interface UnrunSet {
  set: OwnerCasesSet;
  required: boolean;
  reason: string;
}
function unrunSets(rows: OwnerCasesRow[], source: LabelFeatures | undefined): UnrunSet[] {
  const head = sourceHead(rows, source);
  if (head === undefined) return [];
  return OWNER_CASES_SETS.flatMap((set): UnrunSet[] => {
    const decision = ownerCasesSet(head.features, set);
    if (decision.outcome === "not run")
      return [{ set, required: decision.required, reason: decision.reason }];
    return OWNER_CASES.some((kase) => kase.set === set)
      ? []
      : [{ set, required: true, reason: `set ${set} holds no case` }];
  });
}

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

export function ownerCasesCells(
  runsDir: string,
  counts?: Readonly<Record<string, number>>,
  source?: LabelFeatures
): CellLine[] {
  const { groups, sets, unrun } = armInputs(runsDir, counts, source);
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

export function ownerCasesArmLines(
  runsDir: string,
  counts?: Readonly<Record<string, number>>,
  source?: LabelFeatures
): string[] {
  const { rows, groups, sets, unrun } = armInputs(runsDir, counts, source);
  const met = (
    counted: ReplayScoredRow[],
    records: (row: ReplayScoredRow) => readonly string[]
  ) => {
    const meeting = counted.filter((row) => records(row).length > 0);
    const named = [...new Set(meeting.flatMap(records))];
    return `${meeting.length} of ${counted.length} counted runs${named.length === 0 ? "" : `: ${named.join(", ")}`}`;
  };
  const total = (counted: ReplayScoredRow[], value: (row: ReplayScoredRow) => number) =>
    `${counted.reduce((sum, row) => sum + value(row), 0)} over ${counted.length} counted runs`;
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
      const holds = cell.control ? controlHolds : itemHolds;
      const otherWay = tally.passes + (cell.control ? tally.noPlan : tally.splits);
      const decided = line.verdict === "fail" && holds(otherWay, cell.count);
      const splits = `its ${tally.splits} split${tally.splits === 1 ? "" : "s"}`;
      let note = "";
      if (decided)
        note = cell.control
          ? `, and would hold if ${splits} were counted as not shown`
          : `, and would clear the bar if ${splits} were counted as shown`;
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
