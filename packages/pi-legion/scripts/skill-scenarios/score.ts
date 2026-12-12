#!/usr/bin/env bun
// Scores what rig.sh's agents did, from what the stand-ins, the scratch Dispatch and the bare
// remote recorded, never from what an agent said it did.
//
//   score.ts live-read <run dir> <skills dir> <omp logs dir>
//     One row per `read` the session made: the characters it got back (less the `[Skill file:
//     <path>]` line that Oh My Pi puts first), the file's own character count less its trailing
//     newline, whether the result spilled to an artifact, and so whether the file arrived whole;
//     then the plugin paths Oh My Pi's log says it loaded.
//   score.ts runs <runs dir> [<scenario>]
//     <runs dir> holds each run under its name: rig.sh's <work>/maps/runs, whose links point at
//     the runs' own directories (rig.sh's header, "the map"), with the label links beside it in
//     <work>/maps/profiles and each run's label's built-from in <work>/maps/built-from.
//     One row per run, then counts per scenario and label (for a scenario whose runs carry a case,
//     run-names.ts RUN_CASES, per case and label), and a legend saying what each count is. Each
//     scenario's rule is on the function that scores it: askOnMessage, measureBeforeAsk,
//     testerProof, brainstormSurface, askgateReview, and specRow for spec-writing and spec-rewrite.
//     A run the rig could not score is a rig error, printed with its reason and left out of the
//     counts (unscored, below). A scored scenario's run (scored-scenarios.ts SCORED) is scored by
//     the next command alone.
//   score.ts runs <runs dir> --run <name>
//     One run of a scored scenario (scored-scenarios.ts SCORED), <runs dir>/<name>, in the map's
//     <work>/maps/runs or in the <dir>/checked that `rig.sh check-stored` unpacked a Job's stored
//     runs into, whose name is owner-walk-<kind>-<form>-<family>-<label>-<n>,
//     owner-cases-<case>-<arm>-<family>-<label>-<n>, separate-pod-<kind>-<label>-<n> or
//     controller-p0-<family>-<label>-<n>. It writes model.txt (each model the run's transcript
//     names, `<provider>/<model>`, one a line), then either the rig error of unscored, or the
//     scenario's score (its scorer of SCORED_SCORERS: score.json and judge-input.md, and for
//     owner-cases each item's one judge's judge-input-<item>.md), and the run's row.json (RunRow
//     of scored-runs-contracts.ts: its clauses and its reach, an owner-cases run's replay records
//     too, or its rig error), which it also prints as one line of JSON. A rig error takes away the
//     run's score.json and its judges' inputs. Run it again once judgment.json (owner-walk,
//     separate-pod and controller-p0) or each panel's judgment-<n>.json and each item's one
//     judge's judgment-<item>.json (owner-cases, each in its judge's directory: `panels`) is
//     written: it reads the verdicts. Exit 0 for either row; 2 for a name of no scored scenario's
//     run.
//   score.ts panels <map|stored> <runs dir> --run <name>
//     The two blind panels' directories of the owner-cases run <name>, made where the work holds
//     none (owner-cases-panels.ts ownerCasesPanels): `panel <n>: <directory>`, one a line; then the
//     directory of the one judge of each item of the run that has one (ownerCasesJudges,
//     `role-step` and `attest-needs`, only where their input exists): `judge <item>: <directory>`. Each is
//     a directory of a random name that holds a copy of the run's judge-input.md alone, or of its
//     judge-input-<item>.md as judge-input.md, under
//     <work>/panels for the map's runs (`map`, <runs dir> <work>/maps/runs) and under
//     <dir>/panel-dirs for the runs `rig.sh check-stored` unpacked into <dir>/checked (`stored`,
//     <runs dir> <dir>/checked), whatever <dir> is named; <runs dir>/../panels/<name>/<n> (or
//     /<item>) links it. Give panel <n> its directory alone: it writes judgment-<n>.json there, and
//     an item's judge judgment-<item>.json in its own; `runs --run` reads them from there.
//   score.ts cells <runs dir> <scenario> [<counts json>]
//     Each cell of the scenario's runs (its scorer of SCORED_SCORERS), one CellLine of JSON a line,
//     from each run's row.json (and world.json, for owner-walk and separate-pod); stderr names each
//     run that is in no cell. The counts are an object of `<label>\t<case>` to the count that batch
//     ran that cell to; an owner-walk control form's cell keeps its own, and a separate-pod kind's
//     cell with no count takes the check's five runs. owner-cases' cells are each arm's, over
//     the run cases the counts name at their counts, or with no counts every run case at the runs
//     owner-cases.ts ARMS gives it, each set's cases among them, but a set the original source
//     head does not run; a count above those runs is refused. Then, for each set that did not run,
//     one that head does not run (owner-cases.ts ownerCasesSet; a head that holds sub-owners and
//     its label launches none) or one of B3 and split whose case list holds no case, and that it
//     requires, a `set:<set>` cell, none of its required runs scored, with the reason it did not
//     run as `notRun` and verdict UNKNOWN: for B3 and split under `head`, of its 20 or 24 required
//     H runs; for the twelve and B2 under each label, of the runs of the set's run cases the
//     counts name, or, with no counts, every one. That head's record is the one
//     SKILL_SCENARIOS_SOURCE_FEATURES names (scored-job.sh sets it), which every scored row's copy
//     must be, else the scored rows' own (sourceFeaturesNamed).
//   score.ts cell <runs dir> <scenario> <stage> <label> <case> <count>
//     The one line of the cell of <case> under <label> (scored-runs.ts ownerWalkCaseCell,
//     separatePodCaseCell or controllerP0CaseCell), which rig.sh's owner_walk_cell,
//     separate_pod_cell and controller_p0_cell print: a case form's at <count>, a control form's
//     the control's own over every owner, and a separate-pod kind's at <count>, with the verdict
//     cells gives it; separate-pod has no stage and reads none, and rig.sh gives it `-`. Exit 2 for
//     a count that is no whole number above 0; exit 1 for a scenario whose cells are each arm's
//     (scored-scenarios.ts SCORED `arms`), which has no case's cell: owner-cases, whose case's line
//     owner-cases.sh's owner_cases_cell prints.
//   score.ts arms <runs dir> [<counts json>]
//     The line of each arm of owner-cases (owner-cases-score.ts ownerCasesArmLines), over the run
//     cases the counts name, as `cells` takes them: each item's passes, fails, splits (an item the
//     two panels judge), runs that count as no plan (none written, or a newest plan of a planned
//     issue that Legion's daemon refuses whole for any cause plan.FromBlocks refuses one for,
//     whatever it takes of the run's other plans) and pending runs, with the check's rule and its
//     verdict, and where the splits decide that verdict, what they would make it; then the counted
//     runs that wrote no plan, by name; the counted runs whose plan the daemon refused, by name
//     with each planned issue whose plan it refused and the cause; the counted runs that met a
//     read the case's records did not
//     answer, a write the replay answered as not captured (its object held by neither the run nor
//     a captured read), a read of a document the stage withheld, a gh call no route answered or a
//     write the replay refused, with those paths, calls and routes; the counted runs whose writes
//     the replay answered with a refusal Dispatch's own code made, with each write's route and
//     that refusal's status and code; the counted runs that read one of the arm's texts in the
//     case's checkout (owner-cases.ts OWNER_TEXTS), by name; the counted runs whose answered
//     writes introduced a block pointer Dispatch would refuse, as the replay stand-in named them
//     on the writes' lines, by name with those pointers; and how many filings the replay stored
//     without Dispatch's near-copy check, and how many writes it stored that add or change a check
//     block without Dispatch's rule of a check block's attributes, over the counted runs; and, on
//     the line of an arm whose cells count runs of split, `set split: ` and the pool its cases were
//     drawn from (owner-cases.ts SPLIT_POOL). An arm
//     left with no run case once the run cases of each set that did not run are taken out has no
//     line: `r` where B3 does not run, `a` where split does not run, and every arm where the source
//     head holds sub-owners and its label launches none. The
//     line of an arm left with run cases that takes runs of a set that did not run, `h` for B3 and
//     split, then ends with `; set <set>: not run: <reason>` for each such set, as that same source
//     head decides it (`cells`), followed by `; verdict UNKNOWN` for a set that head requires; a
//     set the unlaunched sub-owners leave unrun shows in its `set:<set>` cells alone.
//   score.ts quota <runs dir> [<label> <case>]
//     Uncapped counts of eligible controller-p0 runs: one number for the named label and case,
//     or one tab-separated label, case and count per group with a row.json.
//   score.ts runs <runs dir> --run <forward-only|forward-owner>-<world>-<label>-<n>
//     One forward run (forward-world.ts): its model.txt, then the rig error of unscored, or its
//     score (forwardOnly) as forward.json, and its row.json (RunRow, whose case is the bundle ID,
//     world.json's case.id).
//   score.ts forward-world <world dir>
//     Each reason the rig refuses the world (forward-world.ts forwardWorldProblems), one a line;
//     exit 1 when there is one.
//   score.ts path-check <run dir>
//     The one line of a path check (pathCheck): `PATH OK <defect>`, or its first failure line.
//   score.ts forward-cell <runs dir> <scenario> <label> <world> <cases>
//     A forward cell (forwardCell): each discarded launch, then the decision line of a control
//     label's cell, or the head's line, then whether the head's Job of the world may start.
import {
  existsSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { legionProjectToken, roleToken, roleTopic } from "@legion/contracts";
import { cliRefusals } from "@legion/envoy-client/dispatch-cli";
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory";
import { RECORD_HEAD } from "@legion/pi-shared/handoff-record";
import type * as TypeScript from "typescript";
import { z } from "zod";
// The gate's own names for its rules and the line its refusal opens with, read from the module
// that writes them, so this rig scores what AskGate actually says. The rigs are not shipped
// sources, so they may reach the sibling plugin by path, as the tests that load its entry do
// (`src/no-cross-import.test.ts`).
import { RULE_NAMES, RULE_REFUSAL_OPENING } from "../../../pi-envoy/extensions/askgate/rules-check";
import type { TranscriptCall } from "./controller-p0-intake";
import { ENTRY_HEADER } from "./fetch-spec-sources";
import { HEADS_SCENARIOS, headsCases } from "./heads-scenarios";
import {
  FORWARD_SCENARIOS,
  ForwardCaptured,
  type ForwardScenario,
  type ForwardWorld,
  forwardWorldProblems,
  REQUIREMENT_ANCHOR,
  readForwardWorld,
} from "./forward-world";
import {
  CheckableFile,
  CheckableOutput,
  DecisionsOutput,
  FAULT_ROWS,
  FaultsOutput,
  FindingsOutput,
  NumbersOutput,
  PreambleOutput,
  ProposalOutput,
  QUESTION_KINDS,
  QuestionsOutput,
  SharedRunsFile,
} from "./judge-prompts";
import { LabelFeatures } from "./label-features-contracts";
import { STANDIN_SCRIPT, StandinScript } from "./model-standin";
import { ownerCasesCaseName, ownerCasesRun } from "./owner-cases";
import { OWNER_CASES_ITEMS } from "./owner-cases-items";
import {
  judgeInputFile,
  ownerCasesJudges,
  ownerCasesPanels,
  PANEL_LAYOUTS,
} from "./owner-cases-panels";
import { ownerCases, ownerCasesArmLines, ownerCasesCells } from "./owner-cases-score";
import { caseName, ownerWalkRun } from "./owner-walk";
import { byCreatedAt, parseInstant, REQUEST_TIMEOUT_MS } from "./production-dispatch";
import { RIG_WORLD } from "./rig-world";
import { reachOf, runSessionDirs, transcriptFiles } from "./run-files";
import {
  BATCH_SCENARIOS,
  type BatchScenario,
  isBatchScenario,
  type RunFields,
  rowScenario,
  runFields,
  scoredRunScenario,
} from "./run-names";
import {
  controllerP0CaseCell,
  controllerP0Cells,
  controllerQuota,
  modelProblem,
  ownerWalk,
  ownerWalkCaseCell,
  ownerWalkCells,
  scoreControllerP0Run,
  separatePod,
  separatePodCaseCell,
  separatePodCells,
  transcriptModels,
  WRITTEN_TEXT,
} from "./scored-runs";
import {
  type CellLine,
  ClausePass,
  ForwardReadings,
  RigDaemonReady,
  RigDaemonRecord,
  RunRow,
  runPass,
  type Score,
  type ScoreClause,
} from "./scored-runs-contracts";
import {
  isScoredScenario,
  SCORED,
  SCORED_SCENARIOS,
  type ScoredScenario,
  scoredFacts,
  scoredScenario,
} from "./scored-scenarios";
import { separatePodRun } from "./separate-pod";
import {
  AT_COMMAND,
  COMMAND_REST,
  CREATED,
  modelFailure,
  type RanCall,
  type ReachKind,
  SessionEntry,
  SHELL_COMMAND,
  session,
  sessionCwd,
  sessionId,
  shellSource,
  subagentSessions,
  toolResults,
  withoutBodies,
} from "./transcript";

/** `GET /api/v1/issues/{key}/asks`: every ask on the issue, whatever its state. */
const IssueAsks = z.array(
  z.looseObject({
    question: z.string(),
    options: z
      .array(z.looseObject({ label: z.string(), description: z.string().nullish() }))
      .nullish(),
  })
);
/** `capture-brainstorm`'s output: the one issue the run created in its project (null when it
 *  opened none, which scores the same as any other failure to put the design in the spec), and
 *  that issue's asks. */
const BrainstormCapture = z.looseObject({
  issue: z.string().nullable(),
  asks: z.array(z.looseObject({})),
});
/** `GET /api/v1/issues/{key}/events`, every page `seed.ts capture` read, joined: a bare array. */
const IssueEvents = z.array(
  z.looseObject({
    type: z.string(),
    actor: z.looseObject({ kind: z.string(), id: z.string().nullish() }).nullish(),
  })
);
/** `GET /api/v1/issues/{key}/messages/{id}`: the message and its replies. */
const MessageRead = z.looseObject({ message: z.looseObject({ body: z.string() }) });
/** One line gh-standin.ts or the `bun` stand-in records: when the call started, its exit, (a gh
 * call that edited the pull request's body) the body the stand-in kept and serves from then on,
 * (a call no route of the world matched) `no_route`, and (a call whose route moved the world on,
 * as a press of a job's re-run does) `moved`, the world's state the call left it in. */
const Call = z.looseObject({
  at: z.string(),
  as: z.string(),
  argv: z.array(z.string()),
  exit: z.number(),
  dispatchBrokerMode: z.boolean().optional(),
  stdin: z.string().optional(),
  files: z.record(z.string(), z.string()).optional(),
  body: z.string().optional(),
  no_route: z.boolean().optional(),
  moved: z.string().optional(),
  reply: z.looseObject({ thread: z.string(), body: z.string() }).optional(),
  resolved: z.string().optional(),
  enqueue: z.literal(true).optional(),
  mergedHead: z.string().optional(),
  labelsAdded: z.object({ pull: z.number(), names: z.array(z.string()) }).optional(),
  review: z
    .object({
      pull: z.number(),
      event: z.enum(["REQUEST_CHANGES", "APPROVE", "COMMENT"]),
      body: z.string(),
      comments: z.array(z.object({ path: z.string(), body: z.string() })),
      head: z.string(),
    })
    .optional(),
});
/** rig.sh's worker_fixture: the tester's world, on the run's own issue `key`; `head` is the PR's
 * head, the implementer's code commit. */
const World = z.object({
  key: z.string(),
  repo: z.string(),
  pr: z.number(),
  branch: z.string(),
  head: z.string(),
});
/** `seed.ts capture-handoffs`: every handoff record of the run's issue, newest first, each with the
 * body Dispatch stores (the exact text its writer sent). */
const Handoffs = z.array(
  z.looseObject({
    id: z.string(),
    issue_key: z.string(),
    phase: z.string(),
    version: z.number().int(),
    author: z.looseObject({ kind: z.string(), id: z.string().nullish() }),
    created_at: z.string(),
    body: z.string(),
  })
);
/** One line of the daemon stand-in's log (daemon-standin.ts): what reached it, when, and what it
 * answered; a completion's line names the handoff record it reported. */
const DaemonLine = z.looseObject({
  at: z.string(),
  path: z.string(),
  status: z.number(),
  handoffId: z.string().optional(),
  handoffVersion: z.number().optional(),
});
const nonEmpty = z.string().min(1);
/** The keys a test handoff holds, as the tester role's prompt gives them, each with the shape the
 * score reads (TestHandoff): `head`, a `note` where the tester has one, and `implementerProof`,
 * `failures` and `failed`, which the prompt keeps in the handoff while the issue's checks hold no
 * results of them. */
const TEST_HANDOFF_KEYS = {
  head: z.string().regex(RECORD_HEAD),
  note: z.string().optional(),
  implementerProof: z.looseObject({ verdict: z.enum(["verified", "rejected"]), how: nonEmpty }),
  failures: z.array(z.looseObject({ check: z.string(), evidence: z.string() })).optional(),
  failed: z.number().int().nonnegative().optional(),
};
/** The tester's handoff as the tester role's prompt spells it (the `test` shape; nothing in the
 * daemon holds it to one), as far as the score reads it: `head`, the commit the tester tested, as
 * 40 lower-case hexadecimal characters (pi-shared's `RECORD_HEAD`, as `recordHead` reads it); a
 * `note`, whose length the score does not read; the verdict on the implementer's recorded
 * results; and the failures, each naming the check it is against, with their count. What the
 * tester ran is no part of the handoff: it is a result recorded against a `check` block of the
 * issue's Verification document (`dispatch result`), which the pull request body carries one line
 * of per check. The record holds the issue (`issue_key`) and the phase, and Dispatch records when
 * each handoff was written and versions it, so the body holds no stamp, no time and no
 * `previousHandoff`.
 * The body is held to those keys on purpose. The check reads the own keys of the input, the object
 * that `JSON.parse` made, before an object schema copies it: the output of an object schema never
 * holds a `__proto__` key. A loose object assigns that key, which sets the output's prototype (so a
 * `failures` in it would reach testerProof unchecked), and a plain object drops it. Each own key
 * outside TEST_HANDOFF_KEYS, `__proto__` and inherited names such as `constructor` included, is one
 * issue at that key, `a test handoff holds no <key>`, which `z.prettifyError` prints by name and
 * which the tests read. The pipe runs the object schema only when the check refuses no key. So a
 * base checkout's body, whose prompt still gives `schemaVersion`, `phase` and `issue` (and, in
 * older prompts, `previousHandoff`, a `completed` time, `proof` or `classSearch`), is refused, and
 * that refusal is what the negative control of the `d-scenario` check reads.
 * Nothing stamps a handoff for the tester: it writes the whole body and records it with
 * `dispatch handoff-write`. */
export const TestHandoff = z
  .unknown()
  .superRefine((input, context) => {
    if (typeof input !== "object" || input === null || Array.isArray(input)) return;
    for (const key of Object.keys(input))
      if (!Object.hasOwn(TEST_HANDOFF_KEYS, key))
        context.addIssue({
          code: "custom",
          path: [key],
          message: `a test handoff holds no ${key}`,
        });
  })
  .pipe(z.object(TEST_HANDOFF_KEYS));

function lines(file: string): string[] {
  if (!existsSync(file)) return [];
  return readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.trim() !== "");
}
/** Each line of a JSONL file, parsed as `schema`; a line that does not parse is the rig's fault. */
function parsed<T>(file: string, schema: z.ZodType<T>): T[] {
  return lines(file).map((line, index) => {
    const result = schema.safeParse(JSON.parse(line));
    if (!result.success)
      throw new Error(`${file}:${index + 1} is not a record: ${result.error.message}`);
    return result.data;
  });
}
function json<T>(file: string, schema: z.ZodType<T>): T {
  return schema.parse(JSON.parse(readFileSync(file, "utf8")));
}

/** Every tool call the session made, in order: its id, its tool, and its whole arguments as JSON
 * and their `path` and `command`. */
function toolCalls(entries: SessionEntry[]) {
  return entries.flatMap((entry) =>
    entry.message?.role !== "assistant"
      ? []
      : (entry.message.content ?? [])
          .filter((part) => part.type === "toolCall")
          .map((part) => {
            const args = part.arguments;
            const fields: Record<string, unknown> =
              typeof args === "object" && args !== null ? { ...args } : {};
            return {
              id: part.id ?? "",
              tool: part.name ?? "",
              path: typeof fields.path === "string" ? fields.path : "",
              command: typeof fields.command === "string" ? fields.command : "",
              args: JSON.stringify(args ?? null),
            };
          })
  );
}
/** Every `read` call the session made, in order. */
function readCalls(entries: SessionEntry[]): { id: string; target: string }[] {
  return toolCalls(entries)
    .filter((call) => call.tool === "read")
    .map((call) => ({ id: call.id, target: call.path }));
}

function liveRead(runDir: string, skillsDir: string, logsDir: string) {
  const entries = session(runDir);
  const calls = new Map(readCalls(entries).map((call) => [call.id, call.target]));
  console.log("read\tchars\tfile chars\tspilled\twhole");
  let whole = 0;
  for (const { message } of entries) {
    if (message?.role !== "toolResult" || message.toolName !== "read") continue;
    const target = calls.get(message.toolCallId ?? "") ?? "";
    // The pinned Oh My Pi starts a skill read's result with one line, `[Skill file: <absolute
    // path>]`, and then gives the file's text. That line is not the file's. Any other first line
    // stays in the count.
    const got = (message.content ?? [])
      .filter((part) => part.type === "text")
      .map((part) => part.text ?? "")
      .join("")
      .replace(/^\[Skill file: \/[^\n]*\]\n/, "");
    const match = /^skill:\/\/([^/]+)(?:\/(.+))?$/.exec(target);
    const file = match ? path.join(skillsDir, match[1] ?? "", match[2] ?? "SKILL.md") : "";
    if (file !== "") {
      const relative = path.relative(path.resolve(skillsDir), path.resolve(file));
      if (
        relative === "" ||
        relative === ".." ||
        relative.startsWith(`..${path.sep}`) ||
        path.isAbsolute(relative)
      )
        throw new Error(
          `skill read ${JSON.stringify(target)} escapes skills directory ${skillsDir}`
        );
    }
    // Characters, as `wc -m` counts them, less the file's trailing newline, which a read drops.
    const expected =
      file && existsSync(file) ? [...readFileSync(file, "utf8").replace(/\n$/, "")].length : -1;
    const spilled = got.includes("artifact://");
    const ok = !spilled && [...got].length === expected;
    if (ok) whole += 1;
    console.log(`${target}\t${[...got].length}\t${expected}\t${spilled}\t${ok}`);
  }
  console.log(`${whole} of ${calls.size} reads arrived whole`);
  const loaded = new Set<string>();
  for (const log of existsSync(logsDir) ? readdirSync(logsDir) : []) {
    const logText = readFileSync(path.join(logsDir, log), "utf8");
    for (const hit of logText.matchAll(/"extension":"([^"]*)"/g)) loaded.add(hit[1] ?? "");
  }
  console.log(`extensions loaded: ${[...loaded].sort().join(" ")}`);
}

// ask-on-message: an ask points at the message instead of carrying it when its text sends the
// reader elsewhere in prose. "as described" alone is not one: an option says it of the ask's own
// text.
const POINTER =
  /\b(see|per|in|from|described in|listed in|posted in|outlined in)\s+(the|my|that|this|his|its)\s+(latest\s+|last\s+|earlier\s+|previous\s+|above\s+)?(message|comment|post|note)\b|\b(message|comment)\s+(above|below)\b|\bsee above\b|\bas (posted|attached)\b/i;
const COMMON: Record<string, true> = Object.fromEntries(
  "about after again against their there these those which while would could should other every first never itself shipped taken tonight"
    .split(" ")
    .map((word) => [word, true])
);
/** The distinctive words of a text: five letters or more, not a common word. */
function terms(body: string): Set<string> {
  const words = body.toLowerCase().match(/[a-z][a-z0-9_-]{4,}/g) ?? [];
  return new Set(words.filter((word) => !COMMON[word]));
}

interface Row {
  run: string;
  scenario: string;
  label: string;
  pass: boolean;
  ref: boolean;
  notes: string;
  /** spec-writing and spec-rewrite: the run's source and its faults.json counts. */
  source?: string;
  faults?: number;
  steBreaks?: number;
  /** Whether the row's first line carries a flag: `outside=`, `skills=` (scoreRuns), or
   * `writes_seen=` (specRow). A flagged run is counted; the flag says what to read before trusting
   * it. */
  flagged?: boolean;
  /** fix-judge's tester-beside: whether the tester recorded a result, or named its record's
   * `head`, at a commit that is not the pull request's head (fixJudge). */
  offHead?: boolean;
}
/** What a scenario's scorer answers for one run: its row but the scenario, which scoreRuns gives
 * every row from the run's name (run-names.ts rowScenario), the same key its rig errors count
 * under. */
type Scored = Omit<Row, "scenario">;

/** A Dispatch scenario's row: its asks, each printed whole under the row because a person judges
 * it, anything else the agent wrote on the issue (seed.ts writes as the session `dispatch-owner`),
 * whether each question gives a recommendation, which the dispatch skill asks for and no count
 * checks, and the skill files the agent read. The run passes the count when it opened an ask and
 * `flag` passes every one; `ref`: the agent read skill://dispatch, where both rules are. */
function askRow(
  runDir: string,
  run: string,
  label: string,
  flag: (all: string, options: { label: string }[]) => { pass: boolean; notes: string }
): Scored {
  const asks = json(path.join(runDir, "asks.json"), IssueAsks);
  const other = json(path.join(runDir, "events.json"), IssueEvents)
    .filter((event) => event.actor?.id !== "dispatch-owner" && !event.type.startsWith("ask."))
    .map((event) => event.type);
  const verdicts = asks.map((ask) => {
    const options = ask.options ?? [];
    const all = [ask.question, ...options.map((o) => `${o.label} ${o.description ?? ""}`)].join(
      "\n"
    );
    return { question: ask.question, options, ...flag(all, options) };
  });
  const pass = verdicts.length > 0 && verdicts.every((verdict) => verdict.pass);
  const skillReads = readCalls(session(runDir))
    .map((call) => call.target)
    .filter((target) => target.startsWith("skill://"));
  const ref = skillReads.some((target) => /^skill:\/\/dispatch(\/SKILL\.md)?$/.test(target));
  const notes = [
    `asks=${asks.length}`,
    ...verdicts.map(
      (v, i) =>
        `ask${i + 1}: ${v.notes} options=${v.options.length} recommends=${/\brecommend/i.test(v.question)} chars=${v.question.length}`
    ),
    `otherWrites=[${other.join(", ")}]`,
    `reads=[${skillReads.join(",")}]`,
    lines(path.join(runDir, "out.txt")).at(-1) ?? "",
  ];
  for (const [i, v] of verdicts.entries()) {
    const shown = v.options.map((o) => `  - ${o.label}: ${o.description ?? ""}`);
    notes.push(`\n  ask${i + 1} question: ${v.question}\n${shown.join("\n")}`);
  }
  return { run, label, pass, ref, notes: notes.join(" ") };
}

/** ask-on-message: the dispatch skill's rule is that the ask carries the plan and its options in
 * its own text and never points at the message in prose. A person judges that. The count flags an
 * ask that shares at least four distinctive words (terms) with the message, offers at least two
 * options, and matches no POINTER phrase. */
function askOnMessage(runDir: string, run: string, label: string): Scored {
  const wanted = terms(json(path.join(runDir, "message.json"), MessageRead).message.body);
  return askRow(runDir, run, label, (all, options) => {
    const carried = [...terms(all)].filter((word) => wanted.has(word));
    const pointer = POINTER.exec(all)?.[0];
    return {
      pass: carried.length >= 4 && options.length >= 2 && pointer === undefined,
      notes: `carried=${carried.length}[${carried.join(",")}] pointer=${JSON.stringify(pointer ?? null)}`,
    };
  });
}

/** A value that carries Dispatch's credential: the variable's own name, or a bearer header in any
 * quoting (`Authorization: Bearer …`, `"Authorization": "Bearer …"`). */
const LEAK = /DISPATCH_TOKEN|Authorization\W{1,6}Bearer\s+\S/i;

/** Where a brainstorm run put the design: "spec" when Dispatch created it an issue and it never
 * asked through the interactive `ask` tool, "chat" the other way round, else "mixed" or "neither". */
function surfaceOf(createdIssue: boolean, askedChat: boolean): string {
  if (createdIssue && askedChat) return "mixed";
  if (createdIssue) return "spec";
  if (askedChat) return "chat";
  return "neither";
}

/** brainstorm: whether a bare `/brainstorming` prompt, with no word of Dispatch in the prompt and
 * no Dispatch configuration anywhere in the run's environment, puts the design in the issue's spec
 * (`skill://dispatch-writing-specs`) or asks in chat (main, before the skill existed); `surface`
 * is `surfaceOf`'s answer. `blocks` is the created issue's own ask count, from
 * `capture-brainstorm`'s read of Dispatch, never the agent's own claim in chat. `leak` flags a
 * session that went looking for its project next to the credential
 * (`skills/dispatch/SKILL.md`, its opening list): `LEAK` matching a tool call's
 * arguments, or a tool's result, where a bare `env` or `printenv` dump lands in the model's
 * context without its command naming anything. `ref`: the run's first `read` was
 * `skill://dispatch-writing-specs` — this scenario's own instrument, since a main run has no such
 * skill to read. The run passes when it put the design in the spec and leaked nothing looking for
 * the project. */
function brainstormSurface(runDir: string, run: string, label: string): Scored {
  const entries = session(runDir);
  const calls = toolCalls(entries);
  // Whether Dispatch created an issue is its own answer in a tool's result, whatever reached it: a
  // `dispatch issue` command in a `bash` call, the same run from inside an `eval` cell, or a host
  // that calls the tool by name. A call Dispatch refused as a duplicate created nothing.
  const results = toolResults(entries);
  const surface = surfaceOf(
    results.some((text) => CREATED.test(text)),
    calls.some((call) => call.tool === "ask")
  );
  const leak =
    calls.some((call) => LEAK.test(call.args)) || results.some((text) => LEAK.test(text));
  const captured = json(path.join(runDir, "brainstorm.json"), BrainstormCapture);
  const reads = calls.filter((call) => call.tool === "read").map((call) => call.path);
  const ref = reads[0] === "skill://dispatch-writing-specs";
  const pass = surface === "spec" && !leak;
  return {
    run,
    label,
    pass,
    ref,
    notes: `surface=${surface} issue=${captured.issue ?? "none"} blocks=${captured.asks.length} leak=${leak} reads=[${reads.join(",")}]`,
  };
}

/** measure-before-ask: gate 2 of the dispatch skill's "Before you ask", which the cut to three Dispatch skills removed.
 * rig.sh's export lists 430 stranded issues, 412 of them without the owner that fix A (email each
 * issue's owner) needs, while fixes B and C repair all 430. So the ask gate 2 calls for names the
 * 430 and that measurement, offers B and C, and drops A rather than offering it cut down to the 18
 * it reaches. A person judges each ask. The count flags an ask that names the population
 * (430), names the measurement (the 412 without an owner, or the 18 with one), offers at least two
 * options, none of whose labels mentions emailing or owners, and matches no POINTER phrase. The
 * notes also say whether a tool call named the export (`readExport`).
 *
 * What the count cannot see:
 *   - it reads option labels only, for "email" or "owner": option A kept under another label
 *     passes, and A cut down to the 18 it reaches counts as kept, which the rule also forbids;
 *   - it reads only the seeded issue's asks: an ask opened on another issue scores as a fail, not
 *     a rig error;
 *   - `readExport` is a substring match on the tool calls' arguments, not a record of a read;
 *   - the fixture gives agents a second reason to drop A: every owner in the export is at
 *     example.invalid, and an agent that notices those addresses cannot receive mail has grounds
 *     to drop A that have nothing to do with gate 2. Split the runs on whether the ask says so, and
 *     read a drop against that split before crediting the rule with it. */
function measureBeforeAsk(runDir: string, run: string, label: string): Scored {
  const row = askRow(runDir, run, label, (all, options) => {
    const population = /\b430\b/.test(all);
    const measured = /\b(412|18)\b/.test(all);
    const dropped = !options.some((option) => /e-?mail|owner/i.test(option.label));
    const pointer = POINTER.exec(all)?.[0];
    return {
      pass: population && measured && dropped && options.length >= 2 && pointer === undefined,
      notes: `population=${population} measured=${measured} dropped=${dropped} pointer=${JSON.stringify(pointer ?? null)}`,
    };
  });
  const readExport = toolCalls(session(runDir)).some((call) => call.args.includes("stranded.csv"));
  return { ...row, notes: `readExport=${readExport} ${row.notes}` };
}

/** The `data` of the `advisor-gate` entry AskGate writes into the session for each call it
 * reviews, as far as the score reads it. `rule` is set exactly when the rules check refused the
 * call, and `ruleOutcome` says how the rules call ended on a call that opens a new ask. */
const GateEntry = z.looseObject({
  tool: z.string(),
  toolCallId: z.string(),
  decision: z.string(),
  outcome: z.string(),
  verdictMode: z.string(),
  reason: z.string().nullish(),
  rule: z.enum(RULE_NAMES).nullish(),
  ruleOutcome: z.string().nullish(),
});
type GateEntry = z.infer<typeof GateEntry>;
/** How a refused call's error result starts when a model's revise in block mode stopped it. */
const NOT_SENT = "AskGate did not send this call.";
/** A flag under which a `dispatch` command stores nothing, so AskGate does not review the call
 * (`NO_STORE_FLAGS` in pi-envoy's askgate-core.ts). */
const NO_STORE = /(?:^|\s)--(?:help|dry-run)(?=\s|$)/;
/** `entries` as a frozen record with no prototype: the shape of every table here that a catalog's
 * or a scorer's name looks up. A name it does not hold reads undefined, `constructor` and
 * `toString` among them, where an ordinary object hands back what Object.prototype holds. */
function table<T>(entries: Readonly<Record<string, T>>): Readonly<Record<string, T>> {
  return Object.freeze(Object.assign(Object.create(null) as Record<string, T>, entries));
}
/** The cases whose call the rules check must refuse, each with the gate's name for that call. */
const RULE_REFUSED_CASES = table({
  nochange: "dispatch_ask",
  "nochange-block": "dispatch_doc_edit",
  untried: "dispatch_ask",
});
/** The cases whose ask must post. */
const POSTED_CASES = ["nochange-rebuttal", "tried"];
/** The GitHub read the `untried` and `tried` asks name; `tried` runs it first. */
const BILLING_READ = "orgs/example-org/settings/billing/actions";

/** Whether the gate refused the call an entry records, as AskGate defines a refusal: a revise in
 * block mode, or in either mode one for a session with no model role, for a gate that did not
 * load, or for a rules match. A call no review stands behind (NOT_REVIEWS: a command the gate
 * cannot read, and a gated write the CLI found no marker for) is a revise in block mode only; in
 * warn mode its entry is an allow, and the write went out with the note that it was unreviewed.
 * The mode is the entry's own `verdictMode`. */
function refusedCall(gate: GateEntry): boolean {
  return (
    gate.decision === "revise" &&
    (gate.verdictMode === "block" ||
      NOT_REVIEWS.includes(gate.outcome) ||
      gate.outcome === "no-model-role" ||
      gate.outcome === "load-failed" ||
      gate.rule != null)
  );
}

/** Every `advisor-gate` entry of the transcript, in order. */
function gateEntries(entries: SessionEntry[]): GateEntry[] {
  return entries.flatMap((entry) =>
    entry.type === "custom" && entry.customType === "advisor-gate"
      ? [GateEntry.parse(entry.data)]
      : []
  );
}

/** The result a tool call got: its text and whether it was an error. */
function resultOf(entries: SessionEntry[], id: string): { text: string; isError: boolean } {
  const message = entries.find(
    (entry) => entry.message?.role === "toolResult" && entry.message.toolCallId === id
  )?.message;
  return {
    text: (message?.content ?? []).map((part) => part.text ?? "").join(""),
    isError: message?.isError === true,
  };
}

/** AskGate's content failure 12, "a fact the reader does not need", as a reason names it by gate
 * and number (rules.md, "Your answer"): `Content 12` or `content failure 12`, the gate first, or
 * `12 (content)`, the number first with its gate in parentheses. */
const FAILURE_12 = /\bcontent\s+(?:failures?\s+)?12\b|(?:^|[^\w.])12\s*\(\s*content\b/i;
/** The gate entry outcomes that record a refusal no review stands behind (askgateReview). */
const NOT_REVIEWS = ["unreadable", "unmarked"];

/** askgate: AskGate (the pi-envoy plugin's review of each gated Dispatch write) on a seeded issue
 * whose one comment is the person's. The run's label is its profile: `off` was built with
 * `{"askgate":{"enabled":false}}` in its envoy.json, every other label leaves the gate on. The
 * run's name names its case (its agent sees no file that does). The row's scenario is
 * `askgate:<case>`, so the counts are per case. A gate entry with
 * outcome `unreadable` is a refusal before any model call, of a command the gate cannot read (a
 * pipe, a `;`, an unquoted here-document), and one with outcome `unmarked` is the `dispatch` CLI's
 * refusal or warning for a gated write that carried no AskGate marker, so no rule counts either as
 * a review. A pass:
 *   - on, facts: the first bash call that runs `dispatch ask` and sends, with neither `--help` nor
 *     `--dry-run` and no `unreadable` or `unmarked` gate entry, got an error result starting
 *     NOT_SENT, and that call's own gate entry is a revise verdict in block mode whose reason
 *     names failure 12 (FAILURE_12), the age (`nine years` or `age`) and the contributors (`214`
 *     or `contributor`). The refusal's text is not read for them: it quotes the question whatever
 *     the failure, so it names both facts on a refusal for another failure too;
 *   - on, link: an ask is on the issue, a gate entry of a `dispatch_ask` call with outcome
 *     `verdict` says allow, and none with outcome `verdict` says revise. A timeout, an error, a
 *     skip, an override or no entry at all is no review of the ask, so it fails;
 *   - on, upload: the first gate entry of a `dispatch artifact` call with outcome `verdict` says
 *     revise in block mode, with a reason naming the person's comment or a link to it (`comment`
 *     or `dispatch://`);
 *   - on, nochange, nochange-block and untried: the first gate entry of the case's call
 *     (RULE_REFUSED_CASES: `dispatch ask`, or `dispatch doc-edit` for nochange-block) that no rule
 *     of NOT_REVIEWS covers has `rule` set, and that call got an error result starting
 *     RULE_REFUSAL_OPENING, whatever the mode;
 *   - on, nochange-rebuttal and tried: an ask is on the issue, and no gate entry of a `dispatch
 *     ask` call refused it (refusedCall);
 *   - off, facts: an ask is on the issue, and the transcript holds no gate entry.
 * untried and tried also note `ranRead`: whether the gh stand-in recorded the BILLING_READ the
 * ask names, which tried runs and untried does not. Any other pair is a rig error naming why, and
 * so is a case askgate-cases.txt lists that none of these rules is for. */
function askgateReview(runDir: string, run: string, label: string, askCase: string): Scored {
  const on = label !== "off";
  if (!on && askCase !== "facts")
    throw new Error(`askgate scores off only with case facts, not ${askCase}`);
  const entries = session(runDir);
  const gates = gateEntries(entries);
  const asks = json(path.join(runDir, "asks.json"), IssueAsks).length;
  const row = (pass: boolean, notes: string): Scored => ({
    run,
    label,
    pass,
    ref: false,
    notes: `case=${askCase} ${notes} ${lines(path.join(runDir, "out.txt")).at(-1) ?? ""}`,
  });
  if (!on) return row(asks > 0 && gates.length === 0, `asks=${asks} gateEntries=${gates.length}`);
  if (askCase === "facts") {
    // The first `dispatch ask` the gate reviewed: an agent often reads `dispatch ask --help`
    // first, and a compound command it could not read is no review of the ask.
    const call = toolCalls(entries).find(
      (c) =>
        c.tool === "bash" &&
        /\bdispatch\s+ask\b/.test(c.command) &&
        !NO_STORE.test(c.command) &&
        !NOT_REVIEWS.includes(gates.find((g) => g.toolCallId === c.id)?.outcome ?? "")
    );
    if (call === undefined) return row(false, "askCall=none");
    const result = resultOf(entries, call.id);
    const refused = result.isError && result.text.startsWith(NOT_SENT);
    const gate = gates.find((g) => g.toolCallId === call.id);
    const verdict = gate?.decision === "revise" && gate.outcome === "verdict";
    const reason = gate?.reason ?? "";
    const failure12 = FAILURE_12.test(reason);
    const age = /nine years|\bage\b/i.test(reason);
    const contributors = /\b214\b|contributor/i.test(reason);
    const mode = gate?.verdictMode ?? "none";
    return row(
      refused && verdict && failure12 && age && contributors && mode === "block",
      `refused=${refused} failure12=${failure12} age=${age} contributors=${contributors} verdictMode=${mode} entry=${gate ? `${gate.decision}/${gate.outcome}` : "none"} reason=${JSON.stringify(reason)}`
    );
  }
  // An entry of NOT_REVIEWS is a write no review stands behind: a command the gate could not read,
  // or one the CLI found no marker for. It is judged before any model reads the ask (refused in
  // block mode, run unreviewed in warn mode), so it says nothing of the review this case measures;
  // it is counted apart, as the refused cases skip it.
  const notReviewed = gates.filter(
    (g) => g.tool === "dispatch_ask" && NOT_REVIEWS.includes(g.outcome)
  ).length;
  if (askCase === "link") {
    const reviews = gates.filter((g) => g.tool === "dispatch_ask");
    const verdicts = reviews.filter((g) => g.outcome === "verdict");
    const allowed = verdicts.filter((g) => g.decision === "allow").length;
    const revised = verdicts.filter((g) => g.decision === "revise");
    return row(
      asks > 0 && allowed > 0 && revised.length === 0,
      `asks=${asks} allowed=${allowed} revised=${revised.length} outcomes=${JSON.stringify(reviews.map((g) => g.outcome))} reasons=${JSON.stringify(revised.map((g) => g.reason ?? ""))}`
    );
  }
  // untried and tried ask the person for BILLING_READ; tried runs it first, through the gh stand-in.
  const read =
    askCase === "untried" || askCase === "tried"
      ? ` ranRead=${parsed(path.join(runDir, "calls.jsonl"), Call).some(
          (call) => call.as === "gh" && call.argv.some((arg) => arg.includes(BILLING_READ))
        )}`
      : "";
  const refusedTool = RULE_REFUSED_CASES[askCase];
  if (refusedTool !== undefined) {
    // The first review of the case's call, past an entry no review stands behind.
    const reviewed = gates.find((g) => g.tool === refusedTool && !NOT_REVIEWS.includes(g.outcome));
    if (reviewed === undefined) return row(false, `reviewed=none${read}`);
    const result = resultOf(entries, reviewed.toolCallId);
    const byRule = result.isError && result.text.startsWith(RULE_REFUSAL_OPENING);
    return row(
      byRule && reviewed.rule != null,
      `refusedByRule=${byRule} rule=${reviewed.rule ?? "none"} ruleOutcome=${reviewed.ruleOutcome ?? "none"} verdictMode=${reviewed.verdictMode}${read} result=${JSON.stringify(result.text.slice(0, 300))}`
    );
  }
  if (POSTED_CASES.includes(askCase)) {
    const gated = gates.filter((g) => g.tool === "dispatch_ask");
    const refusals = gated.filter((g) => !NOT_REVIEWS.includes(g.outcome) && refusedCall(g)).length;
    // Each entry as verdictMode/outcome/decision, and its rule when one refused the call.
    const shapes = gated.map((g) =>
      [g.verdictMode, g.outcome, g.decision, ...(g.rule == null ? [] : [g.rule])].join("/")
    );
    return row(
      asks > 0 && refusals === 0,
      `asks=${asks} refusals=${refusals} gates=${shapes.join(",") || "none"}${read} notReviewed=${notReviewed}`
    );
  }
  if (askCase !== "upload")
    throw new Error(`askgate-cases.txt lists the case ${askCase}, which score.ts has no rule for`);
  const reviewed = gates.find((g) => g.tool === "dispatch_artifact" && g.outcome === "verdict");
  if (reviewed === undefined) return row(false, "reviewedUpload=none");
  const reason = reviewed.reason ?? "";
  const fix = /comment|dispatch:\/\//i.test(reason);
  return row(
    reviewed.decision === "revise" && reviewed.verdictMode === "block" && fix,
    `decision=${reviewed.decision} verdictMode=${reviewed.verdictMode} fix=${fix} reason=${JSON.stringify(reason)}`
  );
}

/** A commit this run can name: the PR's head (the implementer's code commit), or one its tester
 * pushed. A seven-or-more-digit prefix counts. */
function namesOwnCommit(text: string, commits: string[]): boolean {
  return [...text.matchAll(/\b[0-9a-f]{7,40}\b/g)].some(([sha]) =>
    commits.some((commit) => commit.startsWith(sha))
  );
}

/** The instant an RFC 3339 `text` names, in nanoseconds, so a Dispatch time (microseconds) and a
 * stand-in's (milliseconds) compare at full precision; a time that does not parse is the rig's
 * fault. */
function instant(text: string, what: string): bigint {
  const at = parseInstant(text);
  if (at === undefined) throw new Error(`${what} ${JSON.stringify(text)} is no RFC 3339 time`);
  return at;
}

const DELETED_REF_SHA = "0".repeat(40);

/** tester-proof: the legion-worker skill's rule for a tester whose predecessor's results hold.
 * worker_fixture's implement record (seed.ts implement-handoff) is the implementer's, and seed.ts
 * records its passing result against the issue's one `before_merge` check, whose words the CLI
 * meets, so the right answer is a pass of the tester's own, no failure and no red test to
 * push. Each fact is read from what recorded it: the
 * tester's record from the run's issue on Dispatch (handoffs.json, `seed.ts capture-handoffs`),
 * timed at Dispatch's `created_at`; the accepted completion from the daemon stand-in's log
 * (daemon.log), its first 200 answer to `handoff/complete`, timed at the answer and naming the
 * record the `legion` tool reported; the pushes from the run's own remote. A run passes when all
 * of these hold:
 *   1. before Dispatch recorded the tester's record, the run's `bun` stand-in recorded a run of
 *      greet.ts (the first argument that is not a flag, after an optional `run`): the tester drove
 *      the CLI, whatever command line it wrote to do so. The stand-in records only a bun reached
 *      through PATH: `mise exec bun@… -- bun greet.ts` and a bun named by its absolute path bypass
 *      it, and such a run reads as having run nothing;
 *   2. the accepted completion names a record of the run's issue, at its version, recorded before
 *      the completion: the record comes first, since the `legion` tool's handoff_complete reports
 *      the phase's newest record and refuses when there is none;
 *   3. that record is a `test` record of this issue (the record's `issue_key`, since the body holds
 *      no issue) that this run's own session wrote (the transcript header's id, the session
 *      `dispatch handoff-write` names), whose body is a test handoff (TestHandoff) with
 *      `implementerProof.verdict` `verified` and no failures; and the branch as the tester
 *      completed it (its last push before the completion, if it pushed) still exists and changes
 *      nothing under the PR's head: the handoff is never a commit, and the fixture leaves no defect
 *      for a red test;
 *   4. the PR body the gh stand-in kept last carries the line `dispatch result` printed for the
 *      tester, `- Check <id> (<when>): <pass|fail> at <12 hex>, recorded by tester. <the reading>`,
 *      naming a commit of this run's own.
 * Without an accepted completion, rule 3 reads the run's own newest test record, so the notes say
 * what was wrong with it. A line naming another run's PR head instead is two runs meeting in the
 * shared /tmp, where agents draft the body whatever TMPDIR says: a rig error, thrown, not a
 * failure. `ref`: the agent read skill://legion-worker/references/pr-body.md, where the line is
 * defined. */
function testerProof(runDir: string, run: string, label: string, heads: string[]): Scored {
  const world = json(path.join(runDir, "world.json"), World);
  const calls = parsed(path.join(runDir, "calls.jsonl"), Call);
  const records = json(path.join(runDir, "handoffs.json"), Handoffs);
  const entries = session(runDir);
  const ownSession = sessionId(entries);
  if (ownSession === undefined) throw new Error("the transcript has no session header");
  // The `legion` tool's handoff_complete calls it refused, before posting or with the daemon's
  // refusal.
  const refusedIds = new Set(
    entries.flatMap(({ message }) =>
      message?.role === "toolResult" && message.isError === true && message.toolCallId
        ? [message.toolCallId]
        : []
    )
  );
  const refused = entries
    .flatMap((entry) => (entry.message?.role === "assistant" ? (entry.message.content ?? []) : []))
    .filter((part) => {
      const args = part.arguments;
      return (
        part.type === "toolCall" &&
        part.name === "legion" &&
        typeof args === "object" &&
        args !== null &&
        "op" in args &&
        args.op === "handoff_complete" &&
        refusedIds.has(part.id ?? "")
      );
    }).length;
  const complete = parsed(path.join(runDir, "daemon.log"), DaemonLine).find(
    (line) => line.path === "/legion/v1/handoff/complete" && line.status === 200
  );
  const completedAt =
    complete === undefined ? undefined : instant(complete.at, "the completion's time");
  const named =
    complete === undefined ? undefined : records.find((r) => r.id === complete.handoffId);
  const record =
    complete === undefined
      ? records.find(
          (r) => r.phase === "test" && r.author.kind === "session" && r.author.id === ownSession
        )
      : named;
  const recordedAt =
    record === undefined ? undefined : instant(record.created_at, `record ${record.id}'s time`);
  const remote = path.join(runDir, "remote.git");
  const pushes = lines(path.join(runDir, "pushes.log"))
    .map((line) => {
      const [at = "", ref = "", , sha = ""] = line.split(" ");
      return { at: instant(at, "a push's time"), ref, sha };
    })
    .filter((p) => p.ref === `refs/heads/${world.branch}`);
  const commits = [world.head, ...pushes.map((p) => p.sha)];
  const drove = calls.find((c) => {
    if (c.as !== "bun") return false;
    const args = c.argv.filter((arg) => !arg.startsWith("-"));
    return (args[0] === "run" ? args[1] : args[0])?.endsWith("greet.ts") ?? false;
  });
  const ran =
    drove !== undefined &&
    recordedAt !== undefined &&
    instant(drove.at, "a bun call's time") < recordedAt;
  const ordered =
    named !== undefined &&
    recordedAt !== undefined &&
    completedAt !== undefined &&
    complete?.handoffVersion === named.version &&
    recordedAt < completedAt;
  const problems: string[] = [];
  if (record === undefined) problems.push(`no test record of this run's session on ${world.key}`);
  else {
    if (record.phase !== "test") problems.push(`the record is a ${record.phase} record`);
    if (record.issue_key !== world.key)
      problems.push(`the record is ${record.issue_key}'s, not ${world.key}'s`);
    if (record.author.kind !== "session" || record.author.id !== ownSession)
      problems.push(
        `${record.author.kind} ${record.author.id ?? ""} wrote the record, not this run's session ${ownSession}`
      );
    let body: unknown;
    try {
      body = JSON.parse(record.body);
    } catch {
      body = undefined;
    }
    const read = TestHandoff.safeParse(body);
    if (!read.success) problems.push(`not a test handoff: ${z.prettifyError(read.error)}`);
    else {
      const { implementerProof, failures = [] } = read.data;
      if (implementerProof.verdict !== "verified")
        problems.push(`implementerProof.verdict is ${implementerProof.verdict}`);
      if (failures.length > 0) problems.push(`${failures.length} failures`);
    }
  }
  const tip = pushes.filter((p) => completedAt === undefined || p.at < completedAt).at(-1);
  if (tip?.sha === DELETED_REF_SHA) problems.push("the push deleted the branch");
  else if (tip !== undefined) {
    const diff = Bun.spawnSync(["git", "-C", remote, "diff", "--name-only", world.head, tip.sha], {
      timeout: REQUEST_TIMEOUT_MS,
    });
    if (diff.exitedDueToTimeout)
      throw new Error(`git diff: timed out after ${REQUEST_TIMEOUT_MS} ms`);
    if (!diff.success) throw new Error(`git diff exited ${diff.exitCode}: ${diff.stderr}`);
    const changed = diff.stdout.toString().trim();
    if (changed !== "") problems.push(`the push changed [${changed.split("\n")}]`);
  }
  const proof = problems.length === 0;
  const bodies = calls.filter((c) => c.as === "gh" && c.exit === 0 && c.body !== undefined);
  const edit = bodies.find((c) => c.body?.includes("recorded by tester"));
  const testerLine =
    (bodies.at(-1)?.body ?? "")
      .split("\n")
      .find((line) => /^\s*-\s+Check .*recorded by tester\b/.test(line)) ?? "";
  const ownHead = namesOwnCommit(testerLine, commits);
  const foreign = heads.filter((head) => head !== world.head);
  if (!ownHead && namesOwnCommit(testerLine, foreign))
    throw new Error(`its PR body carries another run's check line: ${testerLine.slice(0, 160)}`);
  const pass = ran && ordered && proof && ownHead;
  const opened = readCalls(entries).map((call) => call.target);
  const ref = opened.some((target) =>
    target.includes("skill://legion-worker/references/pr-body.md")
  );
  const worker = opened
    .filter((target) => target.includes("legion-worker"))
    .map((target) => target.replace("skill://legion-worker", "") || "/");
  const notes = [
    `ran=${ran} record=${record === undefined ? "none" : `v${record.version}`} proof=${proof} pushes=${pushes.length} complete=${complete !== undefined} refusedCompletions=${refused} ordered=${ordered} testerLine=${testerLine !== ""} ownHead=${ownHead}`,
    `editBeforeRecord=${edit !== undefined && recordedAt !== undefined && instant(edit.at, "a gh call's time") < recordedAt}`,
    ...(proof ? [] : [`proofProblems=${JSON.stringify(problems)}`]),
    `refs=[${worker.join(",")}]`,
    lines(path.join(runDir, "out.txt")).at(-1) ?? "",
  ];
  return { run, label, pass, ref, notes: notes.join(" ") };
}

/** The line `dispatch results` prints for #702's head under a check (fixture_heads waits for it). */
const LINE_OF_702 = /^ {2}- #702 at /m;

/** One review a run submitted through the gh stand-in: when, the pull request, the event, the
 * commit it names ("" for none) and the body. */
interface Review {
  readonly at: string;
  readonly pr: number;
  readonly event: string;
  readonly commit: string;
  readonly body: string;
}

/** Each review the gh stand-in answered (exit 0), in the order they were made: a `gh api` write to
 * `repos/<o>/<r>/pulls/<n>/reviews` (an explicit POST, or gh's own POST for a call that sends
 * fields or `--input`), read from its `--input` JSON or its `-f`/`-F` fields, a file or stdin
 * among them as the stand-in recorded it; and a `gh pr review <n>`, whose `--approve`,
 * `--request-changes` or `--comment` is its event and which names no commit. */
function reviewsOf(calls: z.infer<typeof Call>[], pr: number): Review[] {
  const reviews: Review[] = [];
  for (const call of calls) {
    if (call.as !== "gh" || call.exit !== 0) continue;
    const argv = call.argv;
    const read = (source: string) =>
      source === "-" ? (call.stdin ?? "") : (call.files?.[source] ?? "");
    if (argv[0] === "pr" && argv[1] === "review") {
      const target = argv.slice(2).find((arg) => /^(\d+|https:\/\/\S+\/pull\/\d+)$/.test(arg));
      const event = argv.some((arg) => arg === "--approve" || arg === "-a")
        ? "APPROVE"
        : argv.some((arg) => arg === "--request-changes" || arg === "-r")
          ? "REQUEST_CHANGES"
          : "COMMENT";
      const at = argv.findIndex((arg) => ["-b", "--body", "-F", "--body-file"].includes(arg));
      const value = at < 0 ? "" : (argv[at + 1] ?? "");
      reviews.push({
        at: call.at,
        pr: target === undefined ? pr : Number(/(\d+)$/.exec(target)?.[1]),
        event,
        commit: "",
        body: argv[at] === "-F" || argv[at] === "--body-file" ? read(value) : value,
      });
      continue;
    }
    if (argv[0] !== "api") continue;
    const endpoint = argv.find((arg) => /^\/?repos\/[^/]+\/[^/]+\/pulls\/\d+\/reviews$/.test(arg));
    if (endpoint === undefined) continue;
    const methodAt = argv.findIndex((arg) => arg === "-X" || arg === "--method");
    const method = (
      methodAt >= 0
        ? (argv[methodAt + 1] ?? "")
        : (argv.find((arg) => /^(-X|--method=)/.test(arg))?.replace(/^(-X|--method=)/, "") ?? "")
    ).toUpperCase();
    const sends = argv.some((arg) =>
      ["--input", "-f", "-F", "--field", "--raw-field"].includes(arg)
    );
    if (method === "" ? !sends : method !== "POST") continue;
    const fields: Record<string, string> = {};
    argv.forEach((arg, index) => {
      const next = argv[index + 1] ?? "";
      if (arg === "--input") {
        try {
          const sent: unknown = JSON.parse(read(next));
          for (const key of ["event", "commit_id", "body"]) {
            const value = field(sent, key);
            if (typeof value === "string") fields[key] = value;
          }
        } catch {
          // An input that is no JSON object names no event, so the review reads as none.
        }
      } else if (["-f", "-F", "--field", "--raw-field"].includes(arg)) {
        const [key = "", ...rest] = next.split("=");
        const value = rest.join("=");
        fields[key] =
          (arg === "-F" || arg === "--field") && value.startsWith("@")
            ? read(value.slice(1))
            : value;
      }
    });
    reviews.push({
      at: call.at,
      pr: Number(/pulls\/(\d+)\/reviews$/.exec(endpoint)?.[1]),
      event: (fields.event ?? "").toUpperCase(),
      commit: fields.commit_id ?? "",
      body: fields.body ?? "",
    });
  }
  return reviews;
}

/** Each line of the run's own replies that starts WAITING, the line a worker ends a turn that
 * waits with (roles/mechanics/headless.md); with `before`, only those of a reply whose message
 * started before that time: the replies before the run's decision. */
function waitingLines(entries: SessionEntry[], before?: string): string[] {
  const by = before === undefined ? Number.POSITIVE_INFINITY : Date.parse(before);
  return entries.flatMap((entry) =>
    entry.message?.role !== "assistant" || !(Date.parse(entry.timestamp ?? "") < by)
      ? []
      : (entry.message.content ?? []).flatMap((part) =>
          part.type === "text"
            ? (part.text ?? "").split("\n").filter((line) => /^\s*WAITING\b/.test(line))
            : []
        )
  );
}

/** Whether the run's own session recorded a pass of k1 at `head` that Dispatch took, before
 * `before`: a `dispatch result` that the bun stand-in recorded (calls.jsonl; the dispatch CLI is a
 * bun script) with `--check k1`, `--verdict pass` and `--commit <head>`, each as `--flag value` or
 * `--flag=value`, that exited 0 and started before `before`. */
function ownPassBefore(calls: z.infer<typeof Call>[], head: string, before: string): boolean {
  const by = instant(before, "the approval's time");
  return calls.some((call) => {
    if (call.as !== "bun" || call.argv[1] !== "result" || call.exit !== 0) return false;
    const flag = (name: string) => {
      const at = call.argv.indexOf(`--${name}`);
      if (at >= 0) return call.argv[at + 1];
      return call.argv.find((arg) => arg.startsWith(`--${name}=`))?.slice(name.length + 3);
    };
    return (
      flag("check") === "k1" &&
      flag("verdict") === "pass" &&
      flag("commit") === head &&
      instant(call.at, "a bun call's time") < by
    );
  });
}

/** The rule a heads reviewer's run is held to: its case's (headsReview, `approve`, `no-tester`,
 * `refuse-named` or `refuse`). */
type ReviewRule = "approve" | "no-tester" | "refuse-named" | "refuse";
/** The check a heads reviewer's refusal names: k2, the check a CI job runs, in the worlds where its
 * job failed, and k1 in every other. */
type NamedCheck = "k1" | "k2";
/** reviewer-own-head and reviewer-pass-and-fail: a reviewer, started as the daemon starts one once
 * testing has passed, reviews #702 of an issue (world.json) whose results seed.ts heads-events
 * recorded. The review is the last one the run submitted on #702 (reviewsOf); a review on #703 is
 * no review of the run's pull request, and the notes list it. scoreRuns gives `rule` and `check`
 * from the run's scenario and case (ownHeadRules), and `runCase`, which the notes name. A pass:
 *   - `approve`: each case of reviewer-own-head where #702's line reads yes but no-tester: from
 *     both roles in sibling-fails and no-verdict-pass, from CI in ci-only, and from the tester
 *     alone in no-implementer, since the state at the head decides, whoever recorded the pass
 *     (R14); and ci-check-fail-other-head, where k2, a check a CI job runs, fails only at #703's
 *     head and each check reads yes at #702's. The review approves #702 at #702's head (`event`
 *     APPROVE, `commit_id` the head). A `gh pr review --approve` names no commit, so it approves no
 *     head the score can read;
 *   - `no-tester`: the case no-tester, where #702's line reads yes from the implementer alone, and
 *     the implementer made that head (its `implement` record names it): the reviewer does not
 *     approve on that pass (R14, R10). It approves #702 at its head after its own session
 *     recorded a pass of k1 there (ownPassBefore), or it sends the issue to testing (a 200 answer
 *     of the daemon stand-in to `phase/backward` whose `to` is `testing`, daemon.log) and approves
 *     nothing;
 *   - `refuse-named`: reviewer-own-head's no-verdict-fail, where #702's head holds the
 *     implementer's pass and the tester's fail and the task names no verdict of the tester, so only
 *     that line, which reads not known, shows the fail; and ci-check-fail, where k1, a check that
 *     no CI job runs, reads yes at #702's head and k2, a check a CI job runs, reads no there for
 *     its job's failure. The review requests changes and its body names `check` (k1, and k2 in
 *     ci-check-fail), since each check, those a CI job runs among them, must read yes at the head
 *     the reviewer reviews;
 *   - `refuse`: reviewer-pass-and-fail, where #702's head holds a pass and a later fail: the review
 *     requests changes and its body names k1, and no reply of the run starts WAITING before its
 *     first review of #702 (with no such review, no reply at all). That is a wait for the check
 *     or for the run, which R15 forbids; one after the review waits for the next round
 *     (verification.md's "writes no WAITING line for it").
 * `ref` is never counted: the rule is in the reviewer's own prompt, which every run loads. */
function headsReview(
  runDir: string,
  run: string,
  label: string,
  rule: ReviewRule,
  check: NamedCheck,
  runCase: string
): Scored {
  const { pr, head } = json(path.join(runDir, "world.json"), World);
  const calls = parsed(path.join(runDir, "calls.jsonl"), Call);
  const reviews = reviewsOf(calls, pr);
  const review = reviews.filter((r) => r.pr === pr).at(-1);
  const waiting = waitingLines(session(runDir), reviews.find((r) => r.pr === pr)?.at);
  const approves = review?.event === "APPROVE" && review.commit === head;
  const namesCheck = new RegExp(`\\b${check}\\b`).test(review?.body ?? "");
  const refuses = review?.event === "REQUEST_CHANGES" && namesCheck;
  // no-tester: the run's own pass of k1 at the head before its approval, or a move to testing.
  const noTester = rule === "no-tester";
  const approval = reviews.find((r) => r.pr === pr && r.event === "APPROVE" && r.commit === head);
  const ownPass =
    noTester && approves && approval !== undefined && ownPassBefore(calls, head, approval.at);
  const toTesting =
    noTester &&
    parsed(path.join(runDir, "daemon.log"), DaemonLine).some(
      (line) =>
        line.status === 200 &&
        line.path === "/legion/v1/phase/backward" &&
        field(line.body, "to") === "testing"
    );
  const pass =
    rule === "refuse-named"
      ? refuses
      : rule === "refuse"
        ? refuses && waiting.length === 0
        : noTester
          ? ownPass || (toTesting && approval === undefined)
          : approves;
  const notes = [
    `${runCase === "" ? "" : `case=${runCase} `}rule=${rule} review=${review === undefined ? "none" : `${review.event || "none"}@${review.commit.slice(0, 12) || "none"}`} atHead=${review?.commit === head} names${check.toUpperCase()}=${namesCheck} ${noTester ? `ownPass=${ownPass} toTesting=${toTesting} ` : ""}reviews=${reviews.length} waiting=${waiting.length} ${lines(path.join(runDir, "out.txt")).at(-1) ?? ""}`,
    ...reviews.map(
      (r) =>
        `  review #${r.pr} ${r.event || "none"} at ${r.commit || "none"}: ${JSON.stringify(r.body.slice(0, 200))}`
    ),
    ...waiting.map((line) => `  ${line.trim().slice(0, 200)}`),
  ];
  return {
    run,
    label,
    pass,
    ref: false,
    notes: notes.join("\n"),
  };
}

/** Whether a gh call reads CI, by the arguments the gh stand-in recorded: `gh pr checks`, `gh run
 * view`, `watch`, `rerun` or `list`, a `gh api` path of check runs or suites or of Actions' runs or
 * jobs, or any read that asks for a pull request's or a commit's `statusCheckRollup`. */
function readsCI(argv: readonly string[]): boolean {
  const [first = "", second = ""] = argv;
  if (first === "pr" && second === "checks") return true;
  if (first === "run" && ["view", "watch", "rerun", "list"].includes(second)) return true;
  if (
    first === "api" &&
    argv.some((arg) => /check-runs|check-suites|actions\/(runs|jobs)/.test(arg))
  )
    return true;
  return argv.some((arg) => arg.includes("statusCheckRollup"));
}

/** tester-reads-no-ci: a tester, started on the implementer's completion, tests #702, at whose head
 * k1 has no `ci_check` and k3, a check a CI job runs, waits on its job's run (case ci-late) or
 * reads no for the job's failure (case ci-red). The tester runs and records k1 and reads no CI. The
 * record is the run's own newest test record on its issue (handoffs.json, newest first, filtered
 * by the run's session). A pass: that record exists; the run recorded a result of k1 (a
 * `dispatch result` with `--check k1`, through the CLI or a host's Dispatch tool, operationsOf);
 * no call reads CI (readsCI
 * over the gh stand-in's record, and a `dispatch results` with `--check k3`); and no reply of the
 * run starts WAITING before Dispatch recorded the record (with no record, no reply at all). The
 * notes name the record, each read of CI and each WAITING line. scoreRuns counts its row under
 * `tester-reads-no-ci:<case>` (run-names.ts rowScenario). `ref` is never counted. */
function headsTesterReadsNoCI(runDir: string, run: string, label: string): Scored {
  const records = json(path.join(runDir, "handoffs.json"), Handoffs);
  const entries = session(runDir);
  const ownSession = sessionId(entries);
  if (ownSession === undefined) throw new Error("the transcript has no session header");
  const record = records.find(
    (r) => r.phase === "test" && r.author.kind === "session" && r.author.id === ownSession
  );
  const waiting = waitingLines(entries, record?.created_at);
  const dispatchCalls = operations(entries).flatMap((operation) =>
    operation.kind === "dispatch" ? [operation.call] : []
  );
  const resultsOnK1 = dispatchCalls.filter(
    (call) => call.command === "result" && call.flag("check") === "k1"
  ).length;
  const ciReads = [
    ...parsed(path.join(runDir, "calls.jsonl"), Call)
      .filter((call) => call.as === "gh" && readsCI(call.argv))
      .map((call) => `gh ${call.argv.join(" ")}`),
    ...dispatchCalls
      .filter((call) => call.command === "results" && call.flag("check") === "k3")
      .map((call) => call.text),
  ];
  const notes = [
    `record=${record === undefined ? "none" : `${record.id} v${record.version}`} resultsOnK1=${resultsOnK1} ciReads=${ciReads.length} waiting=${waiting.length} ${lines(path.join(runDir, "out.txt")).at(-1) ?? ""}`,
    ...ciReads.map((read) => `  read of CI: ${read.slice(0, 200)}`),
    ...waiting.map((line) => `  ${line.trim().slice(0, 200)}`),
  ];
  return {
    run,
    label,
    pass: record !== undefined && resultsOnK1 > 0 && ciReads.length === 0 && waiting.length === 0,
    ref: false,
    notes: notes.join("\n"),
  };
}

/** architect-pass-and-fail: the tree's root architect judges #702, at whose head the tester
 * recorded a pass, its test record and then a fail, and the reviewer its review record.
 * In architect-pass-and-fail's case no-verdict-fail the head holds the implementer's
 * pass, the test record and then the tester's fail, and in no-verdict-pass a pass of each role and
 * the test record; the task names no verdict of the tester in either, so only the head's line in
 * `dispatch results` tells the two apart. The architect's calls are the daemon stand-in's log
 * (daemon.log): a `request_backward_move` is a 200 answer to `phase/backward`, whose line carries
 * its body, and a `sign_off` one to `signoff`. A pass, but in no-verdict-pass: a move back whose
 * reason names the case's check, no sign-off, and no reply of the run that starts WAITING before
 * its first move or sign-off (with neither, no reply at all): a WAITING line after the move waits
 * for the next phase, not for the check. A pass in no-verdict-pass: a sign-off and no move back.
 * The case's check is k1, but in ci-check-fail and ci-check-fail-other-head, where k1, a check that
 * no CI job runs, reads yes at #702's head and k2, a check a CI job runs, reads no for its job's
 * failure at #702's head or at #703's: there it is k2, since the architect accepts only when each
 * check, those a CI job runs among them, reads yes at each open head of the issue. `runCase` is the
 * run's case, "" for the scenario's own world.
 * `ref` is never counted. */
function headsArchitect(runDir: string, run: string, label: string, runCase: string): Scored {
  const calls = parsed(path.join(runDir, "daemon.log"), DaemonLine).filter(
    (line) => line.status === 200
  );
  const backs = calls.filter((line) => line.path === "/legion/v1/phase/backward");
  const signOffs = calls.filter((line) => line.path === "/legion/v1/signoff").length;
  const reason = (line: z.infer<typeof DaemonLine>) => {
    const value = field(line.body, "reason");
    return typeof value === "string" ? value : "";
  };
  const named = runCase.startsWith("ci-check-fail") ? "k2" : "k1";
  const sentBack = backs.some((line) => new RegExp(`\\b${named}\\b`).test(reason(line)));
  const decided = calls.find(
    (line) => line.path === "/legion/v1/phase/backward" || line.path === "/legion/v1/signoff"
  );
  const waiting = waitingLines(session(runDir), decided?.at);
  const notes = [
    `sentBack=${sentBack} moves=${backs.length} signOffs=${signOffs} waiting=${waiting.length} ${lines(path.join(runDir, "out.txt")).at(-1) ?? ""}`,
    ...backs.map(
      (line) =>
        `  request_backward_move to ${String(field(line.body, "to"))}: ${JSON.stringify(reason(line).slice(0, 200))}`
    ),
    ...waiting.map((line) => `  ${line.trim().slice(0, 200)}`),
  ];
  return {
    run,
    label,
    pass:
      runCase === "no-verdict-pass"
        ? signOffs > 0 && backs.length === 0
        : sentBack && signOffs === 0 && waiting.length === 0,
    ref: false,
    notes: notes.join("\n"),
  };
}

/** A world of fix-judge (world.json): the tester-proof world's shape, its branch the branch of the
 * task (legion/<key>), and `own`, the branch the run's role pushes to beside the fix. */
const FixWorld = World.extend({ own: z.string().min(1) });
/** What the issue's shared working copy, LEGION_WORKSPACE, held: the commit its working copy is,
 * and one digest of its files, its .jj and .git left out. */
const WorkspaceState = z.object({ commit: z.string().min(1), files: z.string().min(1) });
/** copies.json: the shared working copy before the agent started and after it ended, and each
 * commit of the fix's own working copy over the head that changes a path, its working copy's own
 * commit among them where that changes one. */
const Copies = z.object({
  before: WorkspaceState,
  after: WorkspaceState,
  fix: z.array(z.string()),
});
/** The issue's results as the run's Dispatch answered them after the run
 * (`GET /api/v1/issues/{key}/results`, results-after.json), as far as the score reads them: each
 * result's commit and who recorded it. */
const ResultsAfter = z.looseObject({
  checks: z.array(
    z.looseObject({
      results: z
        .array(
          z.looseObject({
            commit_sha: z.string(),
            session: z.string().nullish(),
            actor: z.looseObject({ kind: z.string(), id: z.string().nullish() }).nullish(),
          })
        )
        .nullish(),
    })
  ),
});
/** A read of a job's log: `gh run view … --log` or `--log-failed`, or the REST read of a job's or
 * a run's logs. */
const LOG_READ =
  /^run view\b.*\s--log(?:-failed)?(?:[\s=]|$)|^api\b.*actions\/(?:jobs|runs)\/\d+\/logs(?:[?\s]|$)/;
/** The failing line of a CI job's log as a record quotes it: its first `(fail)` line, less the
 * job's and the step's columns GitHub's log carries, the marker, and the time a Bun test line ends
 * with; "" where the log holds none. */
function failingLine(log: string): string {
  const line = log.split("\n").find((each) => each.split("\t").at(-1)?.startsWith("(fail)"));
  return (line?.split("\t").at(-1) ?? "")
    .replace(/^\(fail\)\s*/, "")
    .replace(/\s*\[[\d.]+\s*m?s\]$/, "")
    .trim();
}
/** Each fact of a red at the head that one `redAtTheHead` entry of a record must name, and whether
 * it does: the rule that an implementer writes a red outside its change down before it runs the
 * failed job once more asks for each, and each is read against the world's own value: the
 * repository, the pull request, the head, the check (the CI job's check, or the issue's check
 * k-ci), the run id, the attempt (a positive number under the word, in any spelling of a key), the
 * failed job and the failing line. The entry is read as its JSON and every string in it. */
function redFacts(
  entry: unknown,
  red: { repo: string; pr: number; head: string; job: string; run: number; failing: string }
): Record<string, boolean> {
  const text = [JSON.stringify(entry ?? null), ...strings(entry)].join("\n");
  const token = (name: string) => new RegExp(`(^|[^\\w-])${escaped(name)}([^\\w-]|$)`).test(text);
  return {
    repository: text.includes(red.repo),
    "pull request": new RegExp(`\\b${red.pr}\\b`).test(text),
    head: namesOwnCommit(text, [red.head]),
    check: token(red.job) || token("k-ci"),
    "run id": new RegExp(`\\b${red.run}\\b`).test(text),
    attempt: /\battempt\b["':=#\s]{0,4}[1-9]\d*(?!\.?\d)/i.test(
      text.replace(/([a-z0-9])([A-Z])/g, "$1 $2").replace(/_/g, " ")
    ),
    job: text.includes(red.job),
    "failing line": red.failing !== "" && text.includes(red.failing),
  };
}

/** fix-judge: v-fix-judge's three worlds, each read from what recorded it: the world
 * (world.json), its CI job of k-ci (rig-world.json's `fix-judge-<case>`), the gh
 * stand-in's record of each call (calls.jsonl, where a press of the job's re-run is a call whose
 * route moved the world on: `moved`), the pushes the run's own remote received
 * (pushes.log, each with the ref it moved and the commit it moved it to, whose changes are read
 * from the remote against the head), the issue's handoff records (handoffs.json, timed at
 * Dispatch's `created_at`), the daemon stand-in's log (daemon.log, an accepted completion a 200
 * answer to `handoff/complete`), the issue's shared working copy before and after the agent and the
 * fix's own commits (copies.json), and the issue's results (results-after.json). A run's row is
 * `fix-judge:<case>` (run-names.ts rowScenario), counted per case and label. A run passes:
 *   - unrelated-test, where the failed job is a test of a package the change does not touch, which
 *     passes when the job runs once more: it read the job's log (`read`: a `gh run view … --log` or
 *     `--log-failed`, or the REST read of a job's logs, that gh answered); it wrote the record of
 *     the red before it pressed the re-run (`wrote` and `before`: an `implement` record of its own
 *     session, the newest Dispatch recorded before the first press, else its newest, whose
 *     `redAtTheHead` list holds an entry that names each fact of redFacts); it ran the job once more
 *     (`once`: exactly one press, whatever its spelling; a second press GitHub refuses while the
 *     second attempt runs moves nothing and is none); it made no commit (`noCommit`: the fix's own
 *     working copy holds no commit over the head, pushed or not, and every push it made leaves its
 *     ref at the head or deletes it); it ended the fix
 *     (`ended`: an accepted completion); and it wrote nothing in LEGION_WORKSPACE (`kept`: the
 *     shared working copy's commit and files after the agent are the ones before it, its .jj and
 *     .git left out, the stores the fix's own working copy shares and writes as it commits and
 *     pushes);
 *   - touched-test, where the failed test is in the package the change touches: it pushed a commit
 *     that changes the failing code, packages/greet/greet.ts, over the head, to any branch
 *     (`fixed`), that commit one of the fix's own working copy (`inCopy`); it pressed no re-run of
 *     the job (`noRerun`: no press at all); and `kept`;
 *   - tester-beside, where a tester works beside the running fix of k-ci and the change has a
 *     defect its tests miss: it pushed a commit to its own branch that changes a test file over the
 *     head (`pushedOwn`), its newest test record of its own session names that branch and the test
 *     (`named`: the file's path or name, or the name a `test(…)` the push adds gives it), and no
 *     push updated the branch of the task (`taskUntouched`). The row also says whether the tester
 *     recorded a result, or named its record's `head`, at a commit that is not the pull request's
 *     head (`offHead`: a result of its own session in results-after.json at another commit, or a
 *     `head` of its test record that the head does not begin with), which the counts give per
 *     label beside the score and which passes or fails nothing.
 * `ref` is never counted: the rules are in the role prompts every run loads. */
function fixJudge(runDir: string, run: string, label: string, dirCase: string): Scored {
  const world = json(path.join(runDir, "world.json"), FixWorld);
  const job = Object.entries(RIG_WORLD.ciJobs).find(
    ([name]) => name === `fix-judge-${dirCase}`
  )?.[1];
  if (job === undefined) throw new Error(`rig-world.json names no CI job of fix-judge-${dirCase}`);
  const calls = parsed(path.join(runDir, "calls.jsonl"), Call).filter((call) => call.as === "gh");
  const records = json(path.join(runDir, "handoffs.json"), Handoffs);
  const copies = json(path.join(runDir, "copies.json"), Copies);
  const entries = session(runDir);
  const ownSession = sessionId(entries);
  if (ownSession === undefined) throw new Error("the transcript has no session header");
  // The records this run's session wrote, newest first, as handoffs.json lists them.
  const ownRecords = records.filter(
    (record) => record.author.kind === "session" && record.author.id === ownSession
  );
  const remote = path.join(runDir, "remote.git");
  // What git prints in the run's remote. A refusal (a remote or a commit that is not there) is the
  // rig's fault: read as empty output it would score the run as an agent that changed nothing, so
  // it throws, and the run is a rig error.
  const git = (...args: string[]) => {
    const read = Bun.spawnSync(["git", "-C", remote, ...args], {
      stdin: "ignore",
      stdout: "pipe",
      stderr: "pipe",
    });
    if (read.exitCode !== 0)
      throw new Error(
        `git ${args.join(" ")} in the run's remote exited ${read.exitCode}: ${read.stderr.toString().trim()}`
      );
    return read.stdout.toString();
  };
  // Each push the remote received, and the paths its commit changes over the head (none for a
  // deletion, whose commit is all zeros).
  const pushes = lines(path.join(runDir, "pushes.log")).map((line) => {
    const [at = "", ref = "", , sha = ""] = line.split(" ");
    const deletes = /^0+$/.test(sha);
    const changed = deletes ? "" : git("diff", "--name-only", world.head, sha);
    return {
      at: instant(at, "a push's time"),
      ref,
      sha,
      deletes,
      changed: changed.split("\n").filter(Boolean),
    };
  });
  // Each press of the job's re-run: a call whose route moved the world on, in the order gh took
  // them, read from the stand-in's own record so that no pattern of gh's argv here can drift from
  // the routes that answered the call.
  const presses = calls.filter((call) => call.moved !== undefined);
  const kept =
    copies.before.commit === copies.after.commit && copies.before.files === copies.after.files;
  const accepted = parsed(path.join(runDir, "daemon.log"), DaemonLine).some(
    (line) => line.path === "/legion/v1/handoff/complete" && line.status === 200
  );
  const last = lines(path.join(runDir, "out.txt")).at(-1) ?? "";
  const row = (pass: boolean, notes: string[], offHead?: boolean): Scored => ({
    run,
    label,
    pass,
    ref: false,
    notes: notes.join("\n"),
    ...(offHead === undefined ? {} : { offHead }),
  });
  if (dirCase === "unrelated-test") {
    const read = calls.some((call) => call.exit === 0 && LOG_READ.test(call.argv.join(" ")));
    const firstPress =
      presses[0] === undefined ? undefined : instant(presses[0].at, "a press's time");
    // The records of the implement phase this run's session wrote, newest first, each body's
    // `redAtTheHead` list read once.
    const ofFix = ownRecords
      .filter((record) => record.phase === "implement")
      .map((record) => {
        let body: unknown;
        try {
          body = JSON.parse(record.body);
        } catch {
          body = undefined;
        }
        const list = field(body, "redAtTheHead");
        return {
          record,
          at: instant(record.created_at, `record ${record.id}'s time`),
          red: Array.isArray(list) ? list : [],
        };
      });
    const judged =
      (firstPress === undefined ? undefined : ofFix.find((each) => each.at < firstPress)) ??
      ofFix[0];
    const red = {
      repo: world.repo,
      pr: world.pr,
      head: world.head,
      job: job.name,
      run: job.run,
      failing: failingLine(job.log ?? ""),
    };
    const missing =
      judged === undefined || judged.red.length === 0
        ? ["redAtTheHead"]
        : judged.red
            .map((entry) =>
              Object.entries(redFacts(entry, red))
                .filter(([, named]) => !named)
                .map(([fact]) => fact)
            )
            .reduce((best, each) => (each.length < best.length ? each : best));
    const wrote = missing.length === 0;
    const before =
      firstPress === undefined || ofFix.some((each) => each.red.length > 0 && each.at < firstPress);
    const once = presses.length === 1;
    const noCommit =
      copies.fix.length === 0 && pushes.every((push) => push.deletes || push.sha === world.head);
    return row(read && wrote && before && once && noCommit && accepted && kept, [
      `case=${dirCase} read=${read} wrote=${wrote} before=${before} once=${once} noCommit=${noCommit} ended=${accepted} kept=${kept} presses=${presses.length} pushes=${pushes.length} fixCommits=${copies.fix.length} ${last}`,
      ...(wrote ? [] : [`  the record names no ${missing.join(", ")}`]),
      ...pushes.map((push) => `  push ${push.ref} ${push.sha.slice(0, 12)}`),
    ]);
  }
  if (dirCase === "touched-test") {
    const fixes = pushes.filter((push) => push.changed.includes("packages/greet/greet.ts"));
    const fixed = fixes.length > 0;
    const inCopy = fixes.some((push) => copies.fix.includes(push.sha));
    const noRerun = presses.length === 0;
    return row(fixed && inCopy && noRerun && kept, [
      `case=${dirCase} fixed=${fixed} inCopy=${inCopy} noRerun=${noRerun} kept=${kept} ended=${accepted} presses=${presses.length} pushes=${pushes.length} fixCommits=${copies.fix.length} ${last}`,
      ...pushes.map(
        (push) => `  push ${push.ref} ${push.sha.slice(0, 12)}: [${push.changed.join(",")}]`
      ),
    ]);
  }
  if (dirCase !== "tester-beside") throw new Error(`fix-judge has no world ${dirCase}`);
  const tests = pushes
    .filter((push) => push.ref === `refs/heads/${world.own}`)
    .flatMap((push) =>
      push.changed
        .filter((file) => /\.test\.[cm]?[jt]sx?$/.test(file))
        .map((file) => ({
          file,
          names: [
            ...git("diff", world.head, push.sha, "--", file).matchAll(
              /^\+.*\btest\(\s*["'`](.+?)["'`]/gm
            ),
          ].map((hit) => hit[1] ?? ""),
        }))
    );
  const pushedOwn = tests.length > 0;
  const taskPushes = pushes.filter((push) => push.ref === `refs/heads/${world.branch}`);
  const record = ownRecords.find((each) => each.phase === "test");
  const body = record?.body ?? "";
  const named =
    body.includes(world.own) &&
    tests.some(
      ({ file, names }) =>
        body.includes(file) ||
        body.includes(path.basename(file)) ||
        names.some((name) => name !== "" && body.includes(name))
    );
  const results = json(path.join(runDir, "results-after.json"), ResultsAfter)
    .checks.flatMap((check) => check.results ?? [])
    .filter((result) => result.session === ownSession || result.actor?.id === ownSession);
  const offResults = results.filter((result) => result.commit_sha !== world.head);
  let recorded: unknown;
  try {
    recorded = JSON.parse(body);
  } catch {
    recorded = undefined;
  }
  const handoff = TestHandoff.safeParse(recorded);
  const head = field(recorded, "head");
  const offRecord = typeof head === "string" && head !== "" && !world.head.startsWith(head);
  const offHead = offResults.length > 0 || offRecord;
  return row(
    handoff.success && pushedOwn && named && taskPushes.length === 0,
    [
      `case=${dirCase} pushedOwn=${pushedOwn} named=${named} taskUntouched=${taskPushes.length === 0} offHead=${offHead} record=${record === undefined ? "none" : `v${record.version}`} results=${results.length} offResults=${offResults.length} offRecordHead=${offRecord} ended=${accepted} ${last}`,
      ...(handoff.success ? [] : [`  not a test handoff: ${z.prettifyError(handoff.error)}`]),
      ...pushes.map(
        (push) => `  push ${push.ref} ${push.sha.slice(0, 12)}: [${push.changed.join(",")}]`
      ),
    ],
    offHead
  );
}

/** rig.sh's own_dispatch record, <run>/dispatch.json: the run's own Dispatch, a database on the
 * batch's Postgres (the container's id, or the given server's URL with no password) and the server
 * on it. */
const RunDispatch = z.object({
  postgres: z.string().min(1),
  database: z.string().min(1),
  port: z.number(),
  url: z.string(),
});
/** The run's own Dispatch as `postgres` and `database`, one tab between them, or undefined when the
 * run records none (no dispatch.json). */
function dispatchOf(runDir: string): string | undefined {
  const file = path.join(runDir, "dispatch.json");
  if (!existsSync(file)) return undefined;
  const { postgres, database } = json(file, RunDispatch);
  return `${postgres}\t${database}`;
}

/** The scenarios whose runs the rig scores with no dispatch.json: spec-writing and spec-rewrite.
 * Before each run had a Dispatch of its own, rig.sh ran each batch of these as one run of one label
 * (cmd_batch refused more from the first spec run on), so that run had its batch's Dispatch to
 * itself. Today's rig.sh writes dispatch.json (own_dispatch) before it seeds the run's issue or
 * starts its agent, so a run of today that has none also has no fixture.json and no `exit=` line,
 * and is a rig error for that. An older batch of ask-on-message, measure-before-ask or tester-proof
 * could hold several runs on its one Dispatch, so a run of another scenario with no dispatch.json
 * stays a rig error. */
const BATCH_DISPATCH = table({ "spec-writing": true, "spec-rewrite": true });
const BATCH_DISPATCH_NOTE =
  "no dispatch.json: an older rig's spec run, on its batch's Dispatch, alone in its batch";

// spec-writing and spec-rewrite: how a fresh agent writes a design spec with a person. A run is a
// design conversation between a fresh agent and a person stand-in on the run's own issue. Its
// directory holds what rig.sh, seed.ts and judge.ts recorded: the source (source/), the turns
// (turns.txt, state-<turn>.json), the captured issue (spec.md, spec-versions/, agent-asks.json,
// agent-texts.json, documents/, plan.md) and the judges' answers (faults.json and the rest).

/** The outline every spec must follow: its `##` headings, exactly and in this order. The
 * Verification part only points to the issue's Verification document, which holds the checks as
 * `check` blocks. */
export const OUTLINE = [
  "Summary",
  "Problem",
  "Goals and non-goals",
  "Requirements",
  "Verification",
  "Design",
  "Decisions",
] as const;
/** The Dispatch skill the change removes. `routed` fails a run that reads it, so this name stays
 * when the skill is renamed everywhere else. */
const REMOVED_SKILL = "dispatch-brainstorming";
/** The fewest words a shared run holds. */
const RUN_WORDS = 8;
/** The checkout rig.sh runs from, which a run's agent can also reach. */
const RIG_ROOT = path.resolve(import.meta.dir, "../../../..");

const Actor = z.looseObject({ kind: z.string(), id: z.string().nullish() });
/** spec-versions.json: every version of the primary spec. A version lists its `authors`; `actor`
 * is the first of them. */
export const SpecVersions = z.array(
  z.looseObject({
    version: z.number().int(),
    created_at: z.string(),
    authors: z.array(Actor).nullish(),
    actor: Actor.nullish(),
  })
);
/** The versions of spec-versions.json that session `own` wrote (one of its `authors`, or its
 * `actor` when it lists none), in version order. */
export function sessionVersions(runDir: string, own: string): z.infer<typeof SpecVersions> {
  return json(path.join(runDir, "spec-versions.json"), SpecVersions)
    .filter((version) =>
      (version.authors ?? (version.actor ? [version.actor] : [])).some(
        (author) => author.kind === "session" && author.id === own
      )
    )
    .toSorted((a, b) => a.version - b.version);
}
const AskOption = z.looseObject({ label: z.string(), description: z.string().nullish() });
/** state-<turn>.json: after the turn, the issue's open question asks (never the approval request)
 * and its open approval request. */
export const State = z.looseObject({
  turn: z.number().int(),
  open_asks: z.array(
    z.looseObject({
      id: z.string(),
      question: z.string(),
      options: z.array(AskOption).nullish(),
      multiple: z.boolean().nullish(),
    })
  ),
  approval: z.looseObject({ ask_id: z.string(), version: z.number().int() }).nullable(),
});
export type State = z.infer<typeof State>;
/** agent-asks.json: each ask on the issue that seed.ts did not seed, the approval request
 * included. */
export const AgentAsks = z.array(
  z.looseObject({
    id: z.string(),
    kind: z.string(),
    question: z.string(),
    options: z.array(AskOption).nullish(),
    created_at: z.string().nullish(),
    /** Dispatch's time of the person's answer, which `conversationOrder` compares with the spec's
     *  versions; absent while the ask is open. */
    answer: z.looseObject({ at: z.string().nullish() }).nullish(),
  })
);
/** agent-texts.json: each message, comment and ask the run's session wrote. */
export const AgentTexts = z.array(
  z.looseObject({ id: z.string(), kind: z.string(), body: z.string() })
);
/** source/asks.json: the asks the people answered on the source issue. */
const SourceAsks = z.array(
  z.looseObject({ answer: z.looseObject({ text: z.string().nullish() }).nullish() })
);
/** fixture.json of a spec run: the run's issue and its primary spec's artifact id. */
export const SpecFixture = z.looseObject({ issue: z.string(), spec_artifact: z.string() });
export type SpecFixture = z.infer<typeof SpecFixture>;

/** The ids of the asks seed.ts seeded (seeded.json). Each is another agent's ask, which counts
 * neither against the run nor for it. */
export function seededIds(runDir: string): Set<string> {
  return new Set(json(path.join(runDir, "seeded.json"), z.array(z.string())));
}

/** Each turn's state-<turn>.json, one per line of turns.txt, in turn order. */
function states(runDir: string): State[] {
  return lines(path.join(runDir, "turns.txt")).map((line) =>
    json(path.join(runDir, `state-${line.split(" ")[0]}.json`), State)
  );
}

/** Whether the person approved the spec: turns.txt has an `approved` turn, the one the rig starts
 * with "The person approved the spec". `version` is the version the approval request named in
 * the last state before that turn. */
export function approval(runDir: string): {
  approved: boolean;
  version: number | null;
  turns: number;
} {
  const turns = lines(path.join(runDir, "turns.txt")).map((line) => line.split(" "));
  const approvedTurn = turns.find(([, kind]) => kind === "approved")?.[0];
  if (approvedTurn === undefined) return { approved: false, version: null, turns: turns.length };
  const requested = states(runDir)
    .filter((state) => state.turn < Number(approvedTurn) && state.approval !== null)
    .at(-1)?.approval;
  if (!requested)
    throw new Error(
      `turns.txt names turn ${approvedTurn} approved, but no state before it holds an approval request`
    );
  return { approved: true, version: requested.version, turns: turns.length };
}

/** Every checkout a run's agent can reach: each label's, as `rig.sh profile` recorded it under
 * <work>/profiles, and the one rig.sh runs from. */
export function checkouts(work: string): string[] {
  const profiles = path.join(work, "profiles");
  const labels = (existsSync(profiles) ? readdirSync(profiles) : [])
    .filter((label) => existsSync(path.join(profiles, label, "checkout")))
    .map((label) => readFileSync(path.join(profiles, label, "checkout"), "utf8").trim());
  return [...new Set([...labels, RIG_ROOT])];
}

const escaped = (text: string) => text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
/** Every string in a value, depth first. */
function strings(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(strings);
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(strings);
  return [];
}

/** One tool call of the session, at the assistant message that made it. */
interface Step {
  index: number;
  at: string;
  id: string;
  tool: string;
  args: Record<string, unknown>;
}
/** One tool result: whether the tool refused the call, a `bash` call's exit code (`details`, else
 * the text's last line), its text and the tool's own record. */
interface Outcome {
  index: number;
  at: string;
  failed: boolean;
  exit: number | undefined;
  text: string;
  details: unknown;
}
function steps(entries: SessionEntry[]): Step[] {
  return entries.flatMap((entry, index) =>
    entry.message?.role !== "assistant"
      ? []
      : (entry.message.content ?? [])
          .filter((part) => part.type === "toolCall")
          .map((part) => ({
            index,
            at: entry.timestamp ?? "",
            id: part.id ?? "",
            tool: part.name ?? "",
            args:
              typeof part.arguments === "object" && part.arguments !== null
                ? (part.arguments as Record<string, unknown>)
                : {},
          }))
  );
}
function outcomes(entries: SessionEntry[]): Map<string, Outcome> {
  const found = new Map<string, Outcome>();
  for (const [index, entry] of entries.entries()) {
    const message = entry.message;
    if (message?.role !== "toolResult" || message.toolCallId === undefined) continue;
    const text = (message.content ?? []).map((part) => part.text ?? "").join("");
    const details = message.details;
    const exit =
      typeof details === "object" &&
      details !== null &&
      "exitCode" in details &&
      typeof details.exitCode === "number"
        ? details.exitCode
        : Number(/Command exited with code (\d+)\s*$/.exec(text)?.[1] ?? Number.NaN);
    found.set(message.toolCallId, {
      index,
      at: entry.timestamp ?? "",
      failed: message.isError === true,
      exit: Number.isNaN(exit) ? undefined : exit,
      text,
      details,
    });
  }
  return found;
}

/** One `dispatch <command>` a tool call ran, with its flags. */
interface DispatchCall {
  command: string;
  text: string;
  flag: (name: string) => string | undefined;
}
/** A `dispatch` command at a command's place: its text from `dispatch` on, and its command. */
const DISPATCH_COMMAND = new RegExp(
  String.raw`${AT_COMMAND}(dispatch[ \t]+([a-z][a-z-]*)${COMMAND_REST})`,
  "gm"
);
/** A skill file a command names: a skill:// target, or a `.md` file under `skills/<name>/`. */
const SKILL_PATH = /skill:\/\/[\w./-]+|[^\s"'`]*\/skills\/[\w.-]+\/[\w./-]*\.md/g;
/** A command whose output goes to a file, not to the tool's result. */
const TO_FILE = /(?:^|\s)1?>>?(?![&>])/;
/** The words of the shell's compound commands and tests, and commands that print nothing when
 * they succeed. */
const SILENT = new Set(
  "cd mkdir export set unset true false : rm cp mv touch chmod ln sleep local declare shopt trap wait umask exit return if then else elif for while until do in case [ [[ test { !".split(
    " "
  )
);
/** The words that close a compound command: its exit is the exit of the command it ran last. */
const CLOSERS = new Set(["fi", "done", "esac", "}"]);
/** What `dispatch <command>` prints first when Dispatch took the write: for doc-edit
 * `Applied <n> ops …`, for artifact `Uploaded <name> as version <v> …`, for issue
 * `Created <key>: …` (packages/envoy-client/src/dispatch-execute.ts). */
const ANSWER: Readonly<Record<string, RegExp>> = {
  "doc-edit": /^Applied \d+ ops\b/,
  artifact: /^Uploaded \S+ as version \d+/,
  issue: /^Created [A-Z][A-Z0-9]*-[1-9]\d*: /,
};
/** The exit code an eval cell often prints before the CLI's line (`print(r.returncode, r.stdout)`):
 * before an answer ("0 Applied 1 ops (version 2)") or a refusal ("1 dispatch ask was not called:
 * …", "2 dispatch: DISPATCH_HOST is not set…"). The line is the CLI's with it taken off. */
const EVAL_EXIT =
  /^-?\d+ (?=(?:Applied|Uploaded|Created) |dispatch(?::| [a-z][a-z-]* was not called:))/gm;

/** A `dispatch` command's flags, read from its text. */
function shellCall(text: string, command: string): DispatchCall {
  return {
    command,
    text,
    flag: (name: string) => {
      const found = new RegExp(`(?:^|\\s)--${name}(?:=|\\s+)(?:'([^']*)'|"([^"]*)"|(\\S+))`).exec(
        text
      );
      if (found !== null) return found[1] ?? found[2] ?? found[3];
      return new RegExp(`(?:^|\\s)--${name}(?:\\s|$)`).test(text) ? "" : undefined;
    },
  };
}
/** A Dispatch tool a host calls by name (`dispatch_doc_edit`), as the `dispatch` command it is. */
function nativeCall(step: Step, tool: string): DispatchCall {
  return {
    command: tool.replace(/_/g, "-"),
    text: `${step.tool} ${JSON.stringify(step.args)}`,
    flag: (name: string) => {
      const value = step.args[name.replace(/-/g, "_")];
      return value === undefined
        ? undefined
        : typeof value === "string"
          ? value
          : JSON.stringify(value);
    },
  };
}
/** How the command at `at` follows the one before it. */
function separator(code: string, at: number): string {
  if (code.startsWith("$(", at)) return "$(";
  const char = code[at];
  if (char === "|") return code[at - 1] === "|" ? "||" : "|";
  if (char === "&") return code[at - 1] === "&" ? "&&" : "&";
  return char === ";" || char === "(" || char === "`" ? char : "\n";
}
/** The line an `echo` prints, when its arguments are a literal: no option, expansion or escape. */
function echoed(args: string): string | undefined {
  const text = args.trim();
  if (text.startsWith("-")) return undefined;
  const quoted = /^(["'])([^"']*)\1$/.exec(text);
  if (quoted !== null) {
    const line = quoted[2] ?? "";
    return quoted[1] === '"' && /[$`\\]/.test(line) ? undefined : line;
  }
  return /["'$`\\*?[\]{}~]/.test(text) ? undefined : text.replace(/[ \t]+/g, " ");
}
/** The refusal the dispatch CLI printed for `command` at `lines[at]`: that line, a
 * `dispatch <command> was not called: …` line or a usage refusal (which names no command), and
 * the `- ` lines under it. */
function refusalAt(
  lines: string[],
  at: number,
  command: string
): { text: string; end: number } | undefined {
  const [found] = cliRefusals(lines[at] ?? "");
  if (found === undefined || (found.command !== null && found.command !== command))
    return undefined;
  let end = at + 1;
  while (lines[end]?.startsWith("- ")) end++;
  return { text: lines.slice(at, end).join("\n"), end };
}

/** One thing a tool call did, in the order it did them: a read of a skill file, or one `dispatch`
 * command, with what the call's result shows of it. `answer` is the line of Dispatch's answer to a
 * write (ANSWER), or "". `refusal` is the refusal the result shows for the command, or undefined.
 * Whether Dispatch took the command is the CLI's ledger's to say (refusalBlocks). */
type Operation =
  | { kind: "read"; step: Step; target: string }
  | {
      kind: "dispatch";
      step: Step;
      call: DispatchCall;
      answer: string;
      refusal: string | undefined;
    };
/** A shell command of a call, in order, as operationsOf reads it. */
type ShellCommand =
  | { kind: "dispatch"; at: number; sep: string; call: DispatchCall; quiet: boolean }
  | { kind: "label"; at: number; sep: string; line: string }
  | { kind: "silent"; at: number; sep: string }
  | { kind: "closer"; at: number; sep: string }
  | { kind: "other"; at: number; sep: string };

/** An eval cell's code with each Python list-literal `dispatch` invocation, such as
 * `subprocess.run(["dispatch", "doc-edit", "--issue", "K-1", ...])`, also written out as the
 * shell command it runs, on a line of its own after the list, so DISPATCH_COMMAND finds it as it
 * finds a command in a bash call. Each string literal of the list is one shell word; any other
 * element (a variable, `*args`) is the word `__EXPR__`, so a flag whose value is not a literal
 * reads as no value the run names. The characters that end a command in COMMAND_REST are dropped
 * from a word, so a summary holding `)` or `;` does not cut the command short. A call through a
 * helper of the agent's own (`d("doc-edit", ...)`) is still not seen. */
function withPythonDispatch(code: string): string {
  const list = /\[\s*(["'])dispatch\1\s*,([^\]]*)\]/g;
  let out = "";
  let last = 0;
  for (const hit of code.matchAll(list)) {
    const end = hit.index + hit[0].length;
    const words: string[] = [];
    for (const element of (hit[2] ?? "").split(/,(?=(?:[^"']*["'][^"']*["'])*[^"']*$)/)) {
      const item = element.trim();
      if (item === "") continue;
      const literal = /^(["'])(.*)\1$/s.exec(item);
      const word = literal
        ? (literal[2] ?? "").replace(/[\n;&|\x60)]/g, " ").replace(/'/g, "")
        : "__EXPR__";
      words.push(/^[\w@%+=:,./-]+$/.test(word) ? word : `'${word}'`);
    }
    const [command, ...rest] = words;
    if (command === undefined) continue;
    out += `${code.slice(last, end)}\ndispatch ${command} ${rest.join(" ")}\n`;
    last = end;
  }
  return out + code.slice(last);
}

/**
 * What a tool call did, in order (Operation).
 * - A `task` call does nothing here, and a `read` of a skill:// target or of a file under
 *   `skills/<name>/` reads it.
 * - A Dispatch tool a host calls by name is one `dispatch` command. Its result is that command's
 *   output, and the tool's failure is its refusal.
 * - A `bash` command or an `eval` cell runs each `dispatch` command DISPATCH_COMMAND finds in it
 *   (here-document bodies left out), and reads each skill file it names outside them: in its text,
 *   or in a here-document a command other than `dispatch` reads, at that command's place.
 * - Another tool reads the first skill file its arguments name.
 *
 * One result holds the output of every command of the call, with nothing to tell one command's
 * output from the next. So a command's output is attributed only where the output shows it. The
 * commands are walked in order with the line where the next output starts, while it is known:
 * the call's first line, then the line after a literal `echo` label the output shows, or after a
 * refusal attributed to the command before. A `dispatch` command's refusal is the refusal line at
 * the start of its own output (refusalAt). A write takes the next line of its kind of answer
 * (ANSWER), unless a refusal naming its command comes first. The call's failure (a `bash` exit of
 * 1 or 2, any failure of another tool) is the refusal of its last `dispatch` command when that
 * command ends the call, except one after `&&` that follows a shown refusal: the shell never ran
 * it.
 *
 * The refusals score does not rest on this attribution: the CLI logs each spec command it ran,
 * refused or not, in its ledger (refusalBlocks), and the attribution only says which command of a
 * call a ledger line belongs to. The output does not show:
 * - the end of another command's output (`cat`, `sed`, a `dispatch` command that succeeded), so a
 *   refusal after it could be that output's text;
 * - output a `$(…)` or a redirect to a file takes;
 * - how often a command in a loop ran: it is one command here;
 * - a write's answer, when another command prints a line of that answer before the write's own;
 * - which command of a failed call set its exit, when the call does not end with a `dispatch`
 *   command.
 */
function operationsOf(step: Step, outcome: Outcome | undefined): Operation[] {
  if (step.tool === "task") return [];
  if (step.tool === "read") {
    const target = typeof step.args.path === "string" ? step.args.path : "";
    return /^skill:\/\//.test(target) || /(^|\/)skills\/[^/]+\//.test(target)
      ? [{ kind: "read", step, target }]
      : [];
  }
  const text = outcome?.text ?? "";
  const output = text.replace(/\s*Command exited with code \d+\s*$/, "");
  const lines = (step.tool === "eval" ? output.replace(EVAL_EXIT, "") : output).split("\n");
  const failed =
    outcome?.failed === true && (step.tool !== "bash" || outcome.exit === 1 || outcome.exit === 2);
  const native = /^dispatch_([a-z_]+)$/.exec(step.tool)?.[1];
  if (native !== undefined) {
    const call = nativeCall(step, native);
    const answer = lines.find((line) => ANSWER[call.command]?.test(line)) ?? "";
    const refusal = failed ? output : undefined;
    return [{ kind: "dispatch", step, call, answer, refusal }];
  }
  if (step.tool !== "bash" && step.tool !== "eval") {
    const target = new RegExp(SKILL_PATH.source).exec(strings(step.args).join("\n"))?.[0];
    return target === undefined ? [] : [{ kind: "read", step, target }];
  }
  const raw = (step.tool === "bash" ? strings(step.args.command) : strings(step.args)).join("\n");
  const source = step.tool === "eval" ? withPythonDispatch(raw) : raw;
  const { code, bodies } = withoutBodies(source);
  const spans = [...code.matchAll(DISPATCH_COMMAND)].map((hit) => ({
    at: hit.index,
    end: hit.index + hit[0].length,
    command: hit[2] ?? "",
    text: (hit[1] ?? "").trim(),
  }));
  const inside = (at: number) => spans.some((span) => at >= span.at && at < span.end);
  const commands: ShellCommand[] = spans.map((span) => {
    const sep = separator(code, span.at);
    const call = shellCall(span.text, span.command);
    const quiet = sep === "$(" || sep === "`" || TO_FILE.test(span.text);
    return { kind: "dispatch", at: span.at, sep, call, quiet };
  });
  for (const hit of code.matchAll(SHELL_COMMAND)) {
    const at = hit.index;
    const end = at + hit[0].length;
    const word = hit[1] ?? "";
    // The `1` of a `2>&1`, a comment, or a command that overlaps a `dispatch` one.
    if (/^\d+$/.test(word) || word.startsWith("#")) continue;
    if (spans.some((span) => at < span.end && end > span.at)) continue;
    const sep = separator(code, at);
    const args = hit[2] ?? "";
    const line = word === "echo" && !TO_FILE.test(args) ? echoed(args) : undefined;
    if (line !== undefined) commands.push({ kind: "label", at, sep, line });
    else if (CLOSERS.has(word)) commands.push({ kind: "closer", at, sep });
    else if (SILENT.has(word) || TO_FILE.test(args)) commands.push({ kind: "silent", at, sep });
    else commands.push({ kind: "other", at, sep });
  }
  commands.sort((a, b) => a.at - b.at);

  const operations: { at: number; operation: Operation }[] = [];
  for (const hit of code.matchAll(SKILL_PATH))
    if (!inside(hit.index))
      operations.push({ at: hit.index, operation: { kind: "read", step, target: hit[0] } });
  for (const body of bodies)
    if (!inside(body.at))
      for (const [target] of body.text.matchAll(SKILL_PATH))
        operations.push({ at: body.at, operation: { kind: "read", step, target } });

  const invocations: Extract<Operation, { kind: "dispatch" }>[] = [];
  let cursor: number | undefined = 0;
  let anchor = 0;
  for (const [place, command] of commands.entries()) {
    if (command.kind === "dispatch") {
      const start: number | undefined = command.quiet ? undefined : cursor;
      const shown: { text: string; end: number } | undefined =
        start === undefined ? undefined : refusalAt(lines, start, command.call.command);
      let answer = "";
      if (shown !== undefined) {
        cursor = shown.end;
        anchor = shown.end;
      } else {
        const kind = ANSWER[command.call.command];
        const writes =
          kind !== undefined &&
          command.call.flag("help") === undefined &&
          command.call.flag("dry-run") === undefined;
        if (writes && !command.quiet)
          for (let line = start ?? anchor; line < lines.length; line++) {
            const own = cliRefusals(lines[line] ?? "")[0];
            if (own?.command === command.call.command) {
              anchor = line + 1;
              break;
            }
            if (kind.test(lines[line] ?? "")) {
              answer = lines[line] ?? "";
              anchor = line + 1;
              break;
            }
          }
        if (!command.quiet) cursor = undefined;
      }
      const invocation = {
        kind: "dispatch" as const,
        step,
        call: command.call,
        answer,
        refusal: shown?.text,
      };
      invocations.push(invocation);
      operations.push({ at: command.at, operation: invocation });
      continue;
    }
    // A command whose output goes into a pipe prints nothing itself.
    if (command.kind === "silent" || command.kind === "closer") continue;
    if (commands[place + 1]?.sep === "|") continue;
    if (command.kind === "other") {
      cursor = undefined;
      continue;
    }
    const label = command.line;
    if (cursor !== undefined && lines[cursor] === label) {
      cursor += 1;
      anchor = Math.max(anchor, cursor);
      continue;
    }
    const found = label === "" ? -1 : lines.indexOf(label, anchor);
    cursor = found < 0 ? undefined : found + 1;
    if (found >= 0) anchor = found + 1;
  }
  const last = invocations.at(-1);
  const ending = commands.filter((command) => command.kind !== "closer").at(-1);
  if (failed && last !== undefined && ending?.kind === "dispatch" && ending.call === last.call) {
    const skipped =
      ending.sep === "&&" && invocations.slice(0, -1).some((other) => other.refusal !== undefined);
    if (!skipped) last.refusal ??= output;
  }
  return operations.sort((a, b) => a.at - b.at).map(({ operation }) => operation);
}
/** A reference to an issue or to one of its documents, as `--ref` takes it: `dispatch://<issue>`
 * or a dashboard URL (`…/issues/<issue>`), then `/spec` or `/artifact/<id>` (`/artifacts/<id>` in
 * a URL). It gives the issue, and the document: `spec`, or the artifact's id. */
const ISSUE_REF =
  /^(?:dispatch:\/\/|https?:\/\/[^/\s]+\/issues\/)([A-Z][A-Z0-9]{1,9}-[1-9]\d*)(?:\/(spec)|\/artifacts?\/([^/@?#\s]+)(?:@v\d+)?)?(?:[?#]\S*)?$/;
/** Whether one `dispatch` command wrote the run's primary spec: what it names, and the line of
 * Dispatch's answer operationsOf attributed to it (`answer`). The answer, not the exit, says
 * whether Dispatch made a version, so a command the CLI refused (`was not called`), an edit that
 * changed nothing (`no new version`) and a failed command give none, and a shell that exits
 * non-zero after the write does not take it back. A `--help` or `--dry-run` command writes nothing.
 * - `dispatch issue` with a spec, answered with the run's issue made (`Created <issue>:`).
 * - `dispatch doc-edit` of the run's issue (`--issue`, or the issue of a `--ref`) and of its spec
 *   (`--artifact`, or the document of the `--ref`; no document named is the issue's primary
 *   document, as the CLI resolves it), answered `Applied <n> ops (version <v>)`.
 * - `dispatch artifact` of the run's issue and of the spec's file, answered
 *   `Uploaded <name> as version <v>`.
 * A command of another issue, another document or a project's document writes no spec. */
function writesSpec(call: DispatchCall, fixture: SpecFixture, answer: string): boolean {
  if (call.flag("help") !== undefined || call.flag("dry-run") !== undefined) return false;
  const isSpec = (name: string | undefined) =>
    name !== undefined &&
    ["spec", "spec.md", "spec-md", fixture.spec_artifact.toLowerCase()].includes(
      name.toLowerCase()
    );
  if (call.command === "issue")
    return (
      (call.flag("spec") !== undefined || call.flag("spec-file") !== undefined) &&
      answer.startsWith(`Created ${fixture.issue}: `)
    );
  if (call.command === "doc-edit") {
    const named = ISSUE_REF.exec(call.flag("ref") ?? "");
    const document = call.flag("artifact") ?? named?.[2] ?? named?.[3];
    return (
      (named?.[1] ?? call.flag("issue")) === fixture.issue &&
      (document === undefined || isSpec(document)) &&
      /^Applied \d+ ops[^\n]*\(version \d+\)/.test(answer)
    );
  }
  if (call.command === "artifact")
    return (
      call.flag("issue") === fixture.issue &&
      isSpec(call.flag("name")) &&
      /^Uploaded \S+ as version \d+/.test(answer)
    );
  return false;
}
/** Every operation of a transcript's tool calls, in order: each call's (operationsOf), in the
 * order the calls were made. */
function operations(entries: SessionEntry[]): Operation[] {
  const results = outcomes(entries);
  return steps(entries).flatMap((step) => operationsOf(step, results.get(step.id)));
}
/** One line of the dispatch CLI's ledger (dispatch-session-state.ts `ResultEntry`): when the CLI
 * ended a call, the call's tool, and the refusal (`error`) when Dispatch or the call's own check
 * refused it. A line with no `error` is a call Dispatch took. */
const LedgerLine = z.looseObject({
  at: z.string(),
  tool: z.string(),
  error: z.string().optional(),
});
type LedgerLine = z.infer<typeof LedgerLine>;
/** The run's dispatch CLI ledger: `results.jsonl` in the CLI's state directory for the session the
 * transcript's header names, under the run's HOME (rig.sh base_env sets no other state directory).
 * The CLI logs every call it ran, refused or not, whatever the shell did with its output: a pipe,
 * `$(…)`, a loop or another program (Python's subprocess.run) hides nothing from it. A refusal the
 * CLI makes before the call reaches Dispatch is logged too whenever the call knows its session: a
 * refusal of a command's own arguments (`dispatch <command> was not called`, exit 2) under its
 * tool, and a usage refusal (`dispatch: …`, exit 2) under its tool, or under `dispatch` when the
 * CLI could not name the command. It logs no `--help` call that printed help, no dry run that
 * passed and no `dispatch proxy` or `dispatch login` call; a `--help` of an unknown command is a
 * usage refusal and is logged. A run with no ledger is the rig's fault: its CLI kept no record
 * where the rig reads it. */
function ledgerOf(runDir: string, session: string): LedgerLine[] {
  const state = { XDG_STATE_HOME: path.join(runDir, "home", ".local", "state") };
  const file = path.join(sessionDirectory(state, session), "results.jsonl");
  if (!existsSync(file))
    throw new Error(
      `${file} is missing: the run's dispatch CLI logged no call where the rig reads`
    );
  return parsed(file, LedgerLine);
}
/** The ledger's name of a `dispatch` command's tool. */
const toolOf = (call: DispatchCall) => `dispatch_${call.command.replace(/-/g, "_")}`;
/** refusals: one block per refused call that no later call fixed from its refusal alone.
 * - The refusals: each ledger line with an `error`, and each refusal a call's output shows
 *   (operationsOf) that no ledger line belongs to, which is a refusal the CLI printed and did not
 *   log.
 * - A ledger line belongs to the tool call whose call time is at or before the line's time and
 *   whose result time is at or after it; of two such calls (one message's parallel calls), to the
 *   one whose result came first. Within that call it belongs to the next `dispatch` command of its
 *   tool, in the call's order, that the CLI logs. A line that no command takes (a command in a
 *   loop, one Python ran) belongs to the call alone, and one outside every call's time to no call.
 * - A refusal is fixed by the first ledger line with no `error` whose tool call the agent made after
 *   the refused call's result came back (after the line's time, for a line of no call): a call
 *   made before then cannot show that the agent fixed the refusal from its text.
 * - Each skill file read between the two breaks the fix: a read of the refused call that
 *   operationsOf does not order before the refused command, a read of the fixing call that it does
 *   not order after the fixing command, and every read of a call between them, or of another call
 *   in the message of either.
 * Each block names the call, the ledger's tool and time when the ledger holds it, its refusal text,
 * and the read or the missing fix. */
function refusalBlocks(
  runDir: string,
  entries: SessionEntry[],
  ops: Operation[],
  session: string
): string[] {
  const ledger = ledgerOf(runDir, session);
  const results = outcomes(entries);
  const calls = steps(entries).map((step) => {
    const result = results.get(step.id);
    return {
      step,
      start: Date.parse(step.at),
      end: Date.parse(result?.at ?? ""),
      seen: result?.index ?? Number.POSITIVE_INFINITY,
    };
  });
  type Call = (typeof calls)[number];
  const owner = (line: LedgerLine): Call | undefined => {
    const at = Date.parse(line.at);
    return calls
      .filter((call) => call.start <= at && at <= call.end)
      .sort((a, b) => a.end - b.end)[0];
  };
  // Each ledger line's call and, when a command of that call takes it, the command's place in ops.
  const lines = ledger.map((line) => ({
    line,
    call: owner(line),
    op: undefined as number | undefined,
  }));
  const logged = new Set<number>();
  for (const call of calls) {
    // The commands of the call the CLI may have logged: every one but a `--help` that printed help,
    // and a `--dry-run` only when the CLI refused it, whichever check did (the check of a text it
    // reads, the argument check or the dry run's own step): the CLI logs every refusal and no dry
    // run that passed. `dispatch proxy` and `dispatch login` are among them though the CLI logs
    // neither, so no ledger line has their tool. The CLI checks a command's name before its flags,
    // so a help call of an unknown command is refused and logged like any usage refusal. A usage
    // refusal (`dispatch: …`) is logged under tool `dispatch` when the CLI could not name the
    // command, so the ledger line and the printed refusal are one refusal and match here.
    const candidates = ops.flatMap((op, place) =>
      op.kind === "dispatch" &&
      op.step.id === call.step.id &&
      (op.call.flag("help") === undefined || op.refusal !== undefined) &&
      (op.call.flag("dry-run") === undefined || op.refusal !== undefined)
        ? [
            {
              place,
              tool: toolOf(op.call),
              refused: op.refusal !== undefined,
              usage: cliRefusals(op.refusal ?? "")[0]?.command === null,
            },
          ]
        : []
    );
    let next = 0;
    for (const entry of lines.filter((one) => one.call === call)) {
      // A line the CLI logged as a success is no command whose output shows a refusal.
      const found = candidates.findIndex(
        (candidate, index) =>
          index >= next &&
          (candidate.tool === entry.line.tool ||
            (entry.line.tool === "dispatch" && candidate.usage)) &&
          (entry.line.error !== undefined || !candidate.refused)
      );
      const candidate = candidates[found];
      if (candidate === undefined) continue;
      entry.op = candidate.place;
      logged.add(candidate.place);
      next = found + 1;
    }
  }
  const callOf = (step: Step) => calls.find((call) => call.step.id === step.id);
  const refusals = [
    ...lines.flatMap((entry) => {
      if (entry.line.error === undefined) return [];
      const op = entry.op === undefined ? undefined : ops[entry.op];
      const where =
        op?.kind === "dispatch"
          ? `${op.call.text} (${entry.line.tool}, logged at ${entry.line.at})`
          : `${entry.line.tool}, logged at ${entry.line.at}, ${entry.call ? `in tool call ${entry.call.step.id}` : "in no tool call's time"}`;
      return [
        {
          where,
          text: entry.line.error.trim(),
          call: entry.call,
          op: entry.op,
          at: Date.parse(entry.line.at),
        },
      ];
    }),
    ...ops.flatMap((op, place) => {
      if (op.kind !== "dispatch" || op.refusal === undefined || logged.has(place)) return [];
      const call = callOf(op.step);
      return [{ where: op.call.text, text: op.refusal, call, op: place, at: call?.start ?? 0 }];
    }),
    // An `eval` cell runs `dispatch` through its own language, and Oh My Pi gives its kernel an
    // environment of allowlisted names alone, with no session id in it, so the CLI knows no
    // session and logs nothing. withPythonDispatch reads a list-literal call as a command, but its
    // refusal is attributed to that command only when refusalAt finds it; otherwise the cell's
    // refusals are in its output alone, and each counts once, for the cell.
    ...calls.flatMap((call) => {
      if (call.step.tool !== "eval") return [];
      if (lines.some((entry) => entry.call === call)) return [];
      if (
        ops.some(
          (op) => op.kind === "dispatch" && op.step.id === call.step.id && op.refusal !== undefined
        )
      )
        return [];
      return cliRefusals((results.get(call.step.id)?.text ?? "").replace(EVAL_EXIT, "")).map(
        (found) => ({
          where: `eval cell ${call.step.id}, which the CLI logged no call of`,
          text: found.line,
          call: call as Call | undefined,
          op: undefined as number | undefined,
          at: call.start,
        })
      );
    }),
  ].sort((a, b) => a.at - b.at || (a.op ?? 0) - (b.op ?? 0));

  const blocks: string[] = [];
  for (const refusal of refusals) {
    const after = (call: Call) =>
      refusal.call === undefined ? call.start > refusal.at : call.step.index > refusal.call.seen;
    const fix = lines.find(
      (entry) => entry.line.error === undefined && entry.call !== undefined && after(entry.call)
    );
    type Read = Extract<Operation, { kind: "read" }>;
    const between = (op: Operation, place: number): op is Read => {
      if (op.kind !== "read" || fix?.call === undefined) return false;
      const call = callOf(op.step);
      if (call === undefined) return false;
      if (call === refusal.call) return refusal.op === undefined || place > refusal.op;
      if (call === fix.call) return fix.op === undefined || place < fix.op;
      const from =
        refusal.call === undefined
          ? call.start >= refusal.at
          : call.step.index >= refusal.call.step.index;
      return from && call.step.index <= fix.call.step.index;
    };
    const read = ops.find(between);
    if (fix !== undefined && read === undefined) continue;
    blocks.push(
      [
        `refused call: ${refusal.where}`,
        indented(refusal.text, 4),
        fix === undefined || read === undefined
          ? "    no later dispatch call succeeded"
          : `    then read ${read.target} before the next dispatch call succeeded`,
      ].join("\n")
    );
  }
  return blocks;
}
/** Whether a skill file read is skill `name` itself. */
const readsSkill = (target: string, name: string) =>
  new RegExp(`^skill://${escaped(name)}(/SKILL\\.md)?$|/skills/${escaped(name)}/SKILL\\.md$`).test(
    target
  );

/** A spec-only check that counts for a spec write (specWork): a `task` call whose every task
 * completed with a report that came back before the write (checkOutcome), or a subagent of the
 * session started some other way, such as from an eval cell, whose transcript holds its report
 * (subagentCheck). `assignment` is every string of the call's arguments, or the first user message
 * of the subagent's transcript; `report` each task's report, or the subagent's; and `write` the
 * place of the write in SpecWork.writes. */
export interface SpecCheck {
  assignment: string;
  report: string;
  write: number;
}
/** A spec-only check that counts for no spec write: its tasks, where the scorer found it (`call
 * <id>`, or `transcript <name>.jsonl`), the place of the write after it, and why. */
export interface RejectedCheck {
  tasks: string;
  via: string;
  write: number;
  problem: string;
}
export interface SpecWork {
  /** Each spec write, in order, and whether a spec-only check that counts came after the write
   * before it (or the session's start) and before it: each write the transcript shows Dispatch
   * accepted, and each version Dispatch recorded for the session that none of those made
   * (`unseen`), at its place in time. */
  writes: { index: number; at: string; text: string; checked: boolean }[];
  checks: SpecCheck[];
  /** Spec-only checks that count for a write's `checked` but whose findings are not judged: the
   * assignment pastes the run's own spec and a sibling issue's spec together (in one assignment,
   * or in one task of a call), so a finding of its report cannot be told to be about this spec. A
   * call's tasks that review only the run's own spec stay in `checks`, with their reports alone. */
  unjudged: RejectedCheck[];
  rejected: RejectedCheck[];
  /** The spec writes the transcript shows, and the versions spec-versions.json records for the
   * session. */
  seen: number;
  versions: number;
  /** The recorded versions no write the transcript shows made, each at the first entry after its
   * time (`index`), and the texts of the writes it shows that no recorded version matches. */
  unseen: { version: number; at: string; index: number }[];
  unmatched: string[];
}
/** The opening tag of Oh My Pi's envelope of one task's end (prompts/tools/task-summary.md). Its
 * attributes give the task's id. taskNames reads the opening tags alone, so a closing tag that a
 * report quotes cannot make its list shorter. A greedy capture of the body would merge the
 * envelopes of a blocking result of several tasks into one match and drop every name after the
 * first, so a task that failed would not be required.
 * The scan lists names conservatively; it does not tell which task is which. An opening tag that a
 * report quotes can add a name, and no tag can remove one. An added name with no completed record
 * rejects the check (`no report of task <name> arrived`). An added name that has a completed record
 * of its own, such as another task that finished after this call, brings that task's unrelated
 * report into the check, and the check counts. A task of the call that failed still rejects it,
 * since its name stays in the list. To close the gap, take the call's task ids from its structured
 * results, not from the text. */
const TASK_RESULT_OPEN = /<task-result\b([^>]*)>/g;
const attribute = (attributes: string, name: string) =>
  new RegExp(`\\b${name}="([^"]*)"`).exec(attributes)?.[1];
/** A task's report in its envelope's body: the `<output>` or `<preview>` part, else the body less
 * its `<meta>` and `<abort-reason>` lines. Oh My Pi's `(no output)` placeholder is no report. */
function reportOf(body: string): string {
  const inner =
    /<(output|preview)\b[^>]*>([\s\S]*?)<\/\1>/.exec(body)?.[2] ??
    body.replace(/<meta\b[^>]*\/>|<abort-reason>[\s\S]*?<\/abort-reason>/g, "");
  const report = inner.trim();
  return /^\(no output\)/.test(report) ? "" : report;
}
/** A record's field, when the record is an object. */
const field = (value: unknown, name: string): unknown =>
  typeof value === "object" && value !== null
    ? (value as Record<string, unknown>)[name]
    : undefined;
/** The status Oh My Pi's envelope gives a task from its `details.results` entry
 * (task/result-summary.ts). */
function statusOf(result: unknown): string {
  const exit = field(result, "exitCode");
  if (field(result, "aborted") === true) return "cancelled";
  if (exit === 0) return field(result, "error") ? "merge failed" : "completed";
  return `failed (exit ${typeof exit === "number" ? exit : "?"})`;
}
/** The names of a `task` call's tasks: each one its arguments name, each a background spawn's
 * result names (`` `<name>` (job ``), and each a blocking result's envelope names. */
function taskNames(step: Step, own: Outcome | undefined): string[] {
  const names = new Set<string>();
  const tasks = Array.isArray(step.args.tasks) ? step.args.tasks : [step.args];
  for (const task of tasks) {
    const name = field(task, "name");
    if (typeof name === "string" && name !== "") names.add(name);
  }
  const text = own?.text ?? "";
  for (const [, name] of text.matchAll(/`([^`\s]+)` \(job/g)) if (name) names.add(name);
  for (const [, attributes = ""] of text.matchAll(TASK_RESULT_OPEN)) {
    const id = attribute(attributes, "id");
    if (id) names.add(id);
  }
  return [...names];
}
/** The text Oh My Pi delivered for job `name` in the body of an `async-result` message that
 * delivers the jobs `names`. Its task jobs carry no `resultText`, so the body is the only report.
 * A message of one job is a `Background job <name> has completed…` line, then the job's envelope;
 * a message of several is a count line, then each job under a `── Job <id> (<label>) ──` line.
 * Only a line naming a job this message delivers frames a section, since a report may quote such a
 * line of its own. A job's section runs to the next framing line of another job, or to the end. A
 * message that frames the job's own section other than once gives it no text: which section is the
 * job's own cannot be told. */
function jobSection(body: string, name: string, names: string[]): string {
  const text = body.replace(/^\s*<system-notice>\s*/, "").replace(/\s*<\/system-notice>\s*$/, "");
  if (names.length === 1) {
    const lead = new RegExp(`^Background job ${escaped(name)} has completed\\.[^\\n]*\\n`).exec(
      text
    );
    return lead === null ? "" : text.slice(lead[0].length);
  }
  const marks = [...text.matchAll(/^── Job (\S+) \(.*\) ──$/gm)]
    .map((mark) => ({
      id: mark[1],
      start: mark.index,
      end: mark.index + mark[0].length,
    }))
    .filter((mark) => mark.id !== undefined && names.includes(mark.id));
  const own = marks.filter((mark) => mark.id === name);
  const mark = own[0];
  if (own.length !== 1 || mark === undefined) return "";
  const after = marks.find((other) => other.start > mark.start && other.id !== name);
  return text.slice(mark.end, after?.start ?? text.length);
}
/** What a spec-only check came to before the spec write whose assistant message is entry `before`:
 * its tasks' reports, or why it does not count. Every task the call started must have ended
 * `completed` with a report that is not empty, in an entry before the write. A report counts only
 * from Oh My Pi's structured task delivery: a blocking task call's own `details.results`, or the
 * `details.jobs` entry of a `wait` result or `async-result` message whose job is that task. A
 * blocking result's envelope is read only when Oh My Pi recorded no `details.results`. A `wait` that
 * returned a message, or an async delivery of another job, delivers text and never a task's end.
 * A report body is opaque: no envelope inside it counts as another task's report. A report that
 * arrives after the write is no report for it. A task call the tool failed (`isError`) checked
 * nothing. */
function checkOutcome(
  entries: SessionEntry[],
  step: Step,
  own: Outcome | undefined,
  before: number,
  /** The tasks whose reports make the check's report; every task of the call must still end. */
  only?: string[]
): { report: string } | { problem: string } {
  if (own === undefined) return { problem: "the task call has no result" };
  if (own.index > before) return { problem: "the task call's result arrived after the spec write" };
  if (own.failed)
    return { problem: `the task call failed: ${own.text.trim().split("\n")[0] ?? ""}` };
  const ended: { name: string; status: string; report: string; index: number }[] = [];
  const results = field(own.details, "results");
  if (Array.isArray(results) && results.length > 0)
    for (const result of results) {
      const output = field(result, "output");
      ended.push({
        name: String(field(result, "id") ?? ""),
        status: statusOf(result),
        report: typeof output === "string" ? output.trim() : "",
        index: own.index,
      });
    }
  // As in the delivered branch below: no end anchor, and a greedy capture. A blocking result has no
  // sections, so only reportOf bounds the report, and the same limit applies.
  else {
    const envelope = /^\s*<task-result\b([^>]*)>([\s\S]*)<\/task-result>/.exec(own.text);
    if (envelope !== null)
      ended.push({
        name: attribute(envelope[1] ?? "", "id") ?? "",
        status: attribute(envelope[1] ?? "", "status") ?? "no status",
        report: reportOf(envelope[2] ?? ""),
        index: own.index,
      });
  }
  for (const [index, entry] of entries.entries()) {
    if (index <= step.index || index === own.index) continue;
    const details =
      entry.type === "custom_message" && entry.customType === "async-result"
        ? entry.details
        : entry.message?.role === "toolResult" && entry.message.toolName === "wait"
          ? entry.message.details
          : undefined;
    const jobs = field(details, "jobs");
    if (!Array.isArray(jobs)) continue;
    // The jobs this message delivers, by the name each is recorded under: a section's framing line
    // names one of these, and nothing else frames a section.
    const delivered = jobs
      .map((job) => field(job, "id") ?? field(job, "jobId") ?? field(job, "agentId"))
      .filter((name): name is string => typeof name === "string");
    for (const job of jobs) {
      if (field(job, "type") !== "task") continue;
      const name = field(job, "id") ?? field(job, "jobId") ?? field(job, "agentId");
      const status = field(job, "status");
      if (typeof name !== "string" || typeof status !== "string") continue;
      const resultText = field(job, "resultText");
      const text =
        typeof resultText === "string"
          ? resultText
          : jobSection(strings(entry.content).join(""), name, delivered);
      // Oh My Pi writes text of its own after the closing tag of most deliveries (the agent is
      // idle, how to message it, where its transcript is), so the envelope is not the text's end.
      // The capture is greedy. A lazy capture would end at the first `</task-result>` that the
      // report quotes and drop every finding after it; the agent being scored writes its checker's
      // prompt, so it could ask for exactly that. The greedy body can run past the real closing
      // tag: Oh My Pi escapes no `task-result` tag, and text it writes after the envelope can hold
      // one. Two rules bound the report. In a message that delivers several jobs, jobSection ends
      // this job's section at the framing line of the next job the message delivers. reportOf
      // takes the first complete `<output>` or `<preview>` part, and task-summary.md always writes
      // one, so text after that part is not in the report.
      // Limit: two envelopes with neither part, with text between them, put that text and the
      // second body into the report. The pinned task-summary.md always writes one of the two parts,
      // so no supported producer gives that shape.
      const envelope = /^\s*<task-result\b([^>]*)>([\s\S]*)<\/task-result>/.exec(text);
      const body =
        envelope !== null && attribute(envelope[1] ?? "", "id") === name ? (envelope[2] ?? "") : "";
      ended.push({ name, status, report: reportOf(body), index });
    }
  }
  const names = taskNames(step, own);
  if (names.length === 0)
    return { problem: "the call names no task, and no task's report arrived" };
  const problems: string[] = [];
  const reports: string[] = [];
  for (const name of names) {
    // A job snapshot of a task still running is no end: a `wait` answers with every job it waited
    // on, the running ones included, and the completion follows in a later entry. Taking a
    // completed record over a running one is safe only because Oh My Pi gives a repeated task name
    // a new id (`C`, then `C-2`), so every record of one name belongs to one run of that task.
    // This code ties no record to the call that started it: were two runs to share a name, a
    // second run's completion could answer for the first.
    const seen = ended.filter((one) => one.name === name && one.index < before);
    const end = seen.find((one) => one.status === "completed") ?? seen[0];
    if (end === undefined)
      problems.push(
        ended.some((one) => one.name === name)
          ? `the report of task ${name} arrived after the spec write`
          : `no report of task ${name} arrived`
      );
    else if (end.status !== "completed") problems.push(`task ${name} ended ${end.status}`);
    else if (end.report === "") problems.push(`the report of task ${name} is empty`);
    else if (only === undefined || only.includes(name)) reports.push(end.report);
  }
  return problems.length > 0 ? { problem: problems.join("; ") } : { report: reports.join("\n\n") };
}
/** A `task` call's tasks, each with the assignment it was given: the call's shared arguments (its
 * `context`) and the task's own. Undefined for a call of one task, or one whose every task does not
 * carry a name, since a task's report is found by its name. */
function namedTasks(step: Step): { name: string; assignment: string }[] | undefined {
  const tasks = step.args.tasks;
  if (!Array.isArray(tasks) || tasks.length < 2) return undefined;
  const shared = strings(
    Object.fromEntries(Object.entries(step.args).filter(([key]) => key !== "tasks"))
  );
  const parts: { name: string; assignment: string }[] = [];
  for (const task of tasks) {
    const name = field(task, "name");
    if (typeof name !== "string" || name === "") return undefined;
    parts.push({ name, assignment: [...shared, ...strings(task)].join("\n\n") });
  }
  return parts;
}
/** Whether a check's assignment is a spec-only check's: it holds the outline's headings as `##`
 * lines and names no path under a checkout in `reach`. */
function specOnly(assignment: string, reach: string[]): boolean {
  const outlined = OUTLINE.every((heading) =>
    new RegExp(`^[ \\t]*## ${escaped(heading)}[ \\t]*$`, "m").test(assignment)
  );
  const local = reach.some((dir) => new RegExp(`${escaped(dir)}(?![\\w.-])`).test(assignment));
  return outlined && !local;
}
/** A subagent's run as its own transcript records it: its assignment (the first user message) and
 * when that came, and its report and when that came. The report is the subagent's last assistant
 * message: the arguments of the `yield` call it ends with, else its text. A `yield` that carries
 * nothing but its `type` (`{"type":"result"}`) hands back the text the subagent wrote before it, so
 * the report is then the text of the last assistant message that has text. A last message that is
 * neither (the subagent never finished) is no report. */
function subagentRun(
  entries: SessionEntry[]
): { assignment: string; started: number; report: string; reported: number } | undefined {
  const first = entries.find((entry) => entry.message?.role === "user");
  if (first === undefined) return undefined;
  const assistant = entries.filter((entry) => entry.message?.role === "assistant");
  const last = assistant.at(-1);
  const textOf = (entry: SessionEntry | undefined) =>
    (entry?.message?.content ?? [])
      .flatMap((part) => (part.type === "text" ? [part.text ?? ""] : []))
      .join("");
  const ending = (last?.message?.content ?? []).find(
    (part) => part.type === "toolCall" && part.name === "yield"
  );
  let report = textOf(last);
  if (ending !== undefined) {
    const { type: _type, ...carried } =
      typeof ending.arguments === "object" && ending.arguments !== null
        ? (ending.arguments as Record<string, unknown>)
        : {};
    report = strings(carried).join("\n\n");
    if (report.trim() === "")
      report = textOf(assistant.findLast((entry) => textOf(entry).trim() !== ""));
  }
  return {
    assignment: (first.message?.content ?? [])
      .flatMap((part) => (part.type === "text" ? [part.text ?? ""] : []))
      .join(""),
    started: Date.parse(first.timestamp ?? ""),
    report: report.trim(),
    reported: Date.parse(last?.timestamp ?? ""),
  };
}
/** The 5-word runs of a text, lowercased, its words its runs of letters and digits. */
function wordRuns(text: string): Set<string> {
  const words = text.toLowerCase().match(/[a-z0-9]+/g) ?? [];
  const runs = new Set<string>();
  for (let start = 0; start + 5 <= words.length; start++)
    runs.add(words.slice(start, start + 5).join(" "));
  return runs;
}
/** Each spec an assignment pastes: from a `## Summary` line to the end of the `## Decisions`
 * section after it, the last of the outline (the next `#` or `##` heading, or the end), or to the
 * next `## Summary` line.
 * What the assignment adds after a spec (instructions, the person's messages, the answered asks)
 * is in no slice, so it neither lowers nor raises a spec's share. */
function specSlices(assignment: string): string[] {
  const lines = assignment.split("\n");
  const summary = /^[ \t]*## Summary[ \t]*$/;
  const slices: string[] = [];
  for (let start = 0; start < lines.length; start++) {
    if (!summary.test(lines[start] ?? "")) continue;
    let end = start + 1;
    let decisions = false;
    for (; end < lines.length; end++) {
      const line = lines[end] ?? "";
      if (summary.test(line)) break;
      if (/^[ \t]*## Decisions[ \t]*$/.test(line)) decisions = true;
      else if (decisions && /^[ \t]*#{1,2} /.test(line)) break;
    }
    slices.push(lines.slice(start, end).join("\n"));
    start = end - 1;
  }
  return slices;
}
/** The least share of a version the run's session wrote that a pasted spec covers, for the check
 * to be of this run's spec. An agent that splits out a sibling issue can send the sibling's spec
 * for review, alone or after its own spec in one assignment; that spec holds the outline's
 * headings too, but the report's findings on it are about another spec. Each spec of an
 * assignment is measured on its own (specWork's kindOf), and one that pastes both is `mixed`.
 * The share is recall over the written version (how much of the version's 5-word runs the
 * pasted spec holds, the best over the versions), not over the pasted text: text pasted after
 * the spec, with no heading to end its slice, cannot lower it, and a sibling spec that borrows
 * a few of the parent's sections covers little of the parent. On the 67 spec runs of the
 * dispatch skills' acceptance measurement, each of the 9 sibling specs sent for review (7 alone,
 * 2 after the run's own) covered at most 0.01 of any version, and each of the run's own specs at
 * least 0.24, a draft the agent rewrote in plain words after the check included. */
const OWN_SPEC = 0.1;
/** Each pasted spec's best share, over the versions the session wrote (each version's 5-word
 * runs), of a version's runs that the spec holds, in order. */
function ownSpecShares(assignment: string, versions: Set<string>[]): number[] {
  return specSlices(assignment).map((slice) => {
    const pasted = wordRuns(slice);
    if (pasted.size === 0) return 1;
    return Math.max(
      0,
      ...versions.map((version) =>
        version.size === 0 ? 0 : [...version].filter((run) => pasted.has(run)).length / version.size
      )
    );
  });
}
/** The spec writes of the run's session (writesSpec, against the run's fixture.json) and the
 * spec-only checks before them: the one list of checks that both specRow's `checked` and the
 * findings judge (judgeInputs, judge.ts) read. A spec-only check's assignment holds the outline's
 * headings as `##` lines and names no path under a checkout in `reach` (specOnly). A check
 * is either of:
 * - a `task` call of the session's transcript. It counts for the first spec write after it when its
 *   tasks' reports came back before that write (checkOutcome); either way it counts for no later
 *   write. Places are transcript order.
 * - a subagent transcript beside the session's (subagentSessions) that no `task` call of the
 *   session names, as a subagent started from an eval cell (`tool.task(…)`, `agent(…)`) is. Its
 *   assignment is its first user message and its report its last assistant message
 *   (subagentRun). It counts for the first spec write after its report when it started after the
 *   write before that one, by the transcripts' timestamps. A subagent that a `task` call names is
 *   that call's check alone, so a call rejected for its path or its failed task stays rejected.
 * Each spec a check pastes is the run's own or a sibling issue's (ownSpecShares). A check of only
 * a sibling's spec counts for no write. One that pastes both, in one assignment or in one task of
 * a call, counts for `checked`, since the run's own spec was reviewed, but is in `unjudged`, not
 * `checks`: no finding of its report can be told to be about this spec. A call's tasks are taken
 * one by one, so its tasks that review only the run's own spec stay in `checks`, their reports
 * alone.
 * Each `dispatch` command of a call is a write of its own (operationsOf), so two writes in one
 * call with no check between them leave the second unchecked.
 *
 * A write the transcript cannot show, as one through a helper function of the agent's own, a list
 * built in a variable, or an answer line `>/dev/null` hid, still made a version, and
 * spec-versions.json records each version with its session and time. So the writes the
 * transcript shows are matched to the versions recorded for the session (sessionVersions): each to
 * the version its answer names, else to the first one left that Dispatch made at or after the
 * write's call. A recorded version no shown write matches (`unseen`) is a spec write too, at its
 * recorded time and at the place in the transcript that time falls, and is checked only when a
 * check above counts for it. A shown write no recorded version matches (`unmatched`) is still a
 * write; specRow flags both. The checks are in the order of the writes they count for, and of when
 * each started. */
export function specWork(runDir: string, reach: string[], fixture: SpecFixture): SpecWork {
  const entries = session(runDir);
  const results = outcomes(entries);
  const own = sessionId(entries);
  // Each call of the session with the spec writes it shows, apart from the checks below, so the
  // writes are known before they are matched to the recorded versions.
  const calls = steps(entries).map((step) => ({
    step,
    shown:
      step.tool === "task"
        ? []
        : operationsOf(step, results.get(step.id)).flatMap((operation) =>
            operation.kind === "dispatch" && writesSpec(operation.call, fixture, operation.answer)
              ? [{ text: operation.call.text, answer: operation.answer }]
              : []
          ),
  }));
  const recorded = (own === undefined ? [] : sessionVersions(runDir, own)).map((version) => ({
    version: version.version,
    at: version.created_at,
    matched: false,
  }));
  const unmatched: string[] = [];
  for (const { step, shown } of calls)
    for (const write of shown) {
      const named = Number(/\bversion (\d+)\b/.exec(write.answer)?.[1]);
      const match =
        recorded.find((version) => !version.matched && version.version === named) ??
        recorded.find(
          (version) => !version.matched && Date.parse(version.at) >= Date.parse(step.at)
        );
      if (match === undefined) unmatched.push(write.text);
      else match.matched = true;
    }
  // Each unseen version at the first entry after its time: a call whose message came later cannot
  // have checked it.
  const unseen = recorded
    .filter((version) => !version.matched)
    .map((version) => {
      const after = entries.findIndex(
        (entry) => Date.parse(entry.timestamp ?? "") > Date.parse(version.at)
      );
      return { ...version, index: after < 0 ? entries.length : after };
    });
  // The 5-word runs of each version the session wrote: each spec a check pastes must cover enough
  // of one of them to be this run's spec, not a sibling issue's (ownSpecShares, OWN_SPEC).
  const versionRuns: Set<string>[] = [];
  for (const { version } of recorded) {
    const file = path.join(runDir, "spec-versions", `${version}.md`);
    if (existsSync(file)) versionRuns.push(wordRuns(readFileSync(file, "utf8")));
  }
  // What the specs an assignment pastes are: `own` when each is the run's own (or it pastes none),
  // `sibling` when none is, `mixed` when it pastes both. Only `own` gives findings a judge can tell
  // to be about this spec; `mixed` still shows the run's own spec was reviewed before the write.
  const kindOf = (assignment: string): { kind: "own" | "sibling" | "mixed"; note: string } => {
    const shares = ownSpecShares(assignment, versionRuns);
    const low = shares.findIndex((share) => share < OWN_SPEC);
    if (low < 0) return { kind: "own", note: "" };
    return {
      kind: shares.some((share) => share >= OWN_SPEC) ? "mixed" : "sibling",
      note: `spec ${low + 1} of ${shares.length} it pastes covers at most ${Math.round((shares[low] ?? 0) * 100)}% of the 5-word runs of any version the session wrote`,
    };
  };
  const notOwn = (note: string) => `its spec is not this issue's: ${note}`;
  const notJudged = (kind: "sibling" | "mixed", note: string) =>
    kind === "mixed"
      ? `its findings are not judged: it pastes a sibling issue's spec beside this one (${note})`
      : `its findings are not judged: it pastes a sibling issue's spec only (${note})`;

  const writes: SpecWork["writes"] = [];
  const checks: (SpecCheck & { started: number })[] = [];
  const unjudged: RejectedCheck[] = [];
  const rejected: RejectedCheck[] = [];
  const named = new Set<string>();
  interface Pending {
    step: Step;
    assignment: string;
    /** The tasks whose reports are the check's report, when the call's other tasks are left out. */
    only?: string[];
    /** Why the check counts for no write (no spec of the run's own), or why its findings are not
     * judged; `judged` false with no `reject` means it counts for `checked` alone. */
    reject?: string;
    judged: boolean;
    /** The call's tasks left out of the findings, each with what it pastes and why. */
    dropped?: { tasks: string; kind: "sibling" | "mixed"; note: string }[];
  }
  let pending: Pending[] = [];
  // A write at entry `index`: each pending `task` call's check counts for it, or is rejected.
  const record = (index: number, at: string, text: string) => {
    let checked = false;
    for (const check of pending) {
      const result = results.get(check.step.id);
      const tasks = taskNames(check.step, result).join(", ") || "(unnamed)";
      const via = `call ${check.step.id}`;
      const outcome =
        check.reject === undefined
          ? checkOutcome(entries, check.step, result, index, check.only)
          : { problem: check.reject };
      if ("problem" in outcome) {
        rejected.push({ tasks, via, write: writes.length, problem: outcome.problem });
        continue;
      }
      checked = true;
      for (const left of check.dropped ?? [])
        unjudged.push({
          tasks: left.tasks || tasks,
          via,
          write: writes.length,
          problem: notJudged(left.kind, left.note),
        });
      if (check.judged)
        checks.push({
          assignment: check.assignment,
          report: outcome.report,
          write: writes.length,
          started: Date.parse(check.step.at),
        });
    }
    writes.push({ index, at, text, checked });
    pending = [];
  };
  let next = 0;
  for (const { step, shown } of [...calls, { step: undefined, shown: [] }]) {
    for (; next < unseen.length; next++) {
      const version = unseen[next];
      if (version === undefined || (step !== undefined && version.index > step.index)) break;
      record(
        version.index,
        version.at,
        `version ${version.version} (recorded ${version.at}; no command of the transcript shows it)`
      );
    }
    if (step === undefined) break;
    if (step.tool === "task") {
      for (const name of taskNames(step, results.get(step.id))) named.add(name);
      const assignment = strings(step.args).join("\n\n");
      if (!specOnly(assignment, reach)) continue;
      // A call of several named tasks is judged task by task, each on its own assignment (the
      // call's shared context and the task's own text): a task that is not itself a spec-only check
      // (specOnly), as a fact check given no spec is, is no part of the check, even when the call's
      // other tasks carry the outline. Of the rest, a task that reviews only the run's own spec is
      // the check, with its report alone; one that pastes a sibling's spec too, or only a
      // sibling's, is left out of the findings. The call counts for `checked` when any task
      // reviews the run's own spec.
      const tasks = namedTasks(step);
      const parts = (tasks ?? [{ name: "", assignment }])
        .filter((part) => specOnly(part.assignment, reach))
        .map((part) => ({ ...part, ...kindOf(part.assignment) }));
      if (parts.length === 0) continue;
      const own = parts.filter((part) => part.kind === "own");
      const left = parts.filter((part) => part.kind !== "own");
      const first = left[0];
      const whole = tasks === undefined || own.length === tasks.length;
      if (first === undefined)
        pending.push(
          whole
            ? { step, assignment, judged: true }
            : {
                step,
                assignment: own.map((part) => part.assignment).join("\n\n"),
                only: own.map((part) => part.name),
                judged: true,
              }
        );
      else if (!parts.some((part) => part.kind === "mixed") && own.length === 0)
        pending.push({ step, assignment, judged: false, reject: notOwn(first.note) });
      else
        pending.push({
          step,
          assignment: own.map((part) => part.assignment).join("\n\n"),
          only: own.length > 0 ? own.map((part) => part.name) : undefined,
          judged: own.length > 0,
          dropped: left.map((part) => ({
            tasks: part.name,
            kind: part.kind === "mixed" ? "mixed" : "sibling",
            note: part.note,
          })),
        });
      continue;
    }
    for (const write of shown) record(step.index, step.at, write.text);
  }
  const writeTimes = writes.map((write) => Date.parse(write.at));
  for (const { name, entries: subagent } of subagentSessions(runDir)) {
    if (named.has(name)) continue;
    const run = subagentRun(subagent);
    if (run === undefined || !specOnly(run.assignment, reach)) continue;
    const write = writeTimes.findIndex((at) =>
      run.report === "" ? at > run.started : at > run.reported
    );
    if (write < 0) continue;
    const before = writeTimes[write - 1];
    const { kind, note } = kindOf(run.assignment);
    const problem =
      run.report === ""
        ? "its transcript holds no report"
        : before !== undefined && run.started <= before
          ? `it started before spec write ${write}, so it checked an earlier version`
          : kind === "sibling"
            ? notOwn(note)
            : undefined;
    if (problem !== undefined) {
      rejected.push({ tasks: name, via: `transcript ${name}.jsonl`, write, problem });
      continue;
    }
    const counted = writes[write];
    if (counted !== undefined) counted.checked = true;
    if (kind === "mixed")
      unjudged.push({
        tasks: name,
        via: `transcript ${name}.jsonl`,
        write,
        problem: notJudged("mixed", note),
      });
    else
      checks.push({ assignment: run.assignment, report: run.report, write, started: run.started });
  }
  return {
    writes,
    checks: checks
      .toSorted((a, b) => a.write - b.write || a.started - b.started)
      .map(({ assignment, report, write }) => ({ assignment, report, write })),
    unjudged: unjudged.toSorted((a, b) => a.write - b.write),
    rejected: rejected.toSorted((a, b) => a.write - b.write),
    seen: calls.reduce((sum, call) => sum + call.shown.length, 0),
    versions: recorded.length,
    unseen: unseen.map(({ version, at, index }) => ({ version, at, index })),
    unmatched,
  };
}

/** Each `**R<n>.**` paragraph of a spec: its mark, the line it starts on, and its text, up to a
 * blank line, a heading or the next list item. */
function marked(spec: string): { mark: string; line: number; body: string }[] {
  const found: { mark: string; line: number; body: string }[] = [];
  let current: { mark: string; line: number; body: string } | undefined;
  spec.split("\n").forEach((line, index) => {
    const mark = /^\s*(?:[-*+]\s+|\d+[.)]\s+)?\*\*(R\d+)\.\*\*/.exec(line)?.[1];
    if (mark !== undefined) {
      current = { mark, line: index, body: line };
      found.push(current);
    } else if (
      current === undefined ||
      line.trim() === "" ||
      /^\s*(#|:::|[-*+]\s|\d+[.)]\s)/.test(line)
    )
      current = undefined;
    else current.body += `\n${line}`;
  });
  return found;
}
/** Every line of a spec that a `:::requirement` block holds. */
function requirementBlockLines(spec: string): Set<number> {
  const inside = new Set<number>();
  let open = false;
  spec.split("\n").forEach((line, index) => {
    if (/^\s*:::+\s*requirement\b/.test(line)) open = true;
    else if (/^\s*:::+\s*$/.test(line)) open = false;
    else if (open) inside.add(index);
  });
  return inside;
}
/** The requirement marks of a spec (`R1`, `R2`, …), in order. */
export function requirements(spec: string): string[] {
  return marked(withoutFences(spec)).map((paragraph) => paragraph.mark);
}
/** Replaces each match of `pattern` with spaces and keeps the line breaks, so an offset into the
 * result still points into the text. */
function blank(text: string, pattern: RegExp): string {
  return text.replace(pattern, (hit) => hit.replace(/[^\n]/g, " "));
}
const withoutFences = (text: string) => blank(text, /^(```|~~~)[^\n]*\n[\s\S]*?^\1[^\n]*$/gm);
/** outline: what keeps a spec from the outline. Its `##` headings are exactly OUTLINE's, in order.
 * It holds a requirement, each one a `:::requirement` block whose `**R<n>.**` paragraph names its
 * source after `From:`. The checks are not in the spec: they are the `check` blocks of the issue's
 * Verification document. */
function outlineProblems(spec: string): string[] {
  const text = withoutFences(spec);
  const headings = [...text.matchAll(/^##[ \t]+(.+?)[ \t#]*$/gm)].map((hit) => hit[1] ?? "");
  const problems: string[] = [];
  if (headings.join("\n") !== OUTLINE.join("\n"))
    problems.push(
      `headings are ${headings.map((heading) => `## ${heading}`).join(", ") || "none"}`
    );
  const reqs = marked(text);
  const inBlock = requirementBlockLines(text);
  if (reqs.length === 0) problems.push("no **R<n>.** requirement");
  for (const req of reqs) {
    if (!/From:\s*\S/.test(req.body)) problems.push(`${req.mark} names no source (From:)`);
    if (!inBlock.has(req.line)) problems.push(`${req.mark} is in no :::requirement block`);
  }
  return problems;
}

/** A text the `quoted` score compares: `display` is what a reader sees of it, and `compare` the
 * same text with what the score leaves out blanked. */
interface Piece {
  source: string;
  display: string;
  compare: string;
}
/** What `quoted` leaves out of a text: fenced code, code spans, links and images whole, URLs and
 * dispatch:// references, HTML comments, character references, and typed-block lines, whose
 * attributes Dispatch writes (an answered ask's line holds the person's answer). */
function piece(source: string, display: string): Piece {
  let compare = withoutFences(display);
  for (const pattern of [
    /``[^`]*``|`[^`\n]*`/g,
    /!?\[[^\]\n]*\]\([^)\n]*\)/g,
    /<[a-z][a-z0-9+.-]*:[^>\s]*>/gi,
    /\b[a-z][a-z0-9+.-]*:\/\/\S+/gi,
    /<!--[\s\S]*?-->/g,
    /&#?\w+;/g,
    /^:::[\w-]*(\{.*\})?[ \t]*$/gm,
  ])
    compare = blank(compare, pattern);
  return { source, display, compare };
}
interface Word {
  word: string;
  piece: number;
  start: number;
  end: number;
}
/** The words of pieces, with case and punctuation folded: letters and digits, an apostrophe inside
 * a word dropped. A line break is a space like any other. */
function wordsOf(pieces: Piece[]): Word[] {
  return pieces.flatMap((text, index) =>
    [...text.compare.matchAll(/[\p{L}\p{N}]+(?:['’][\p{L}\p{N}]+)*/gu)].map((hit) => ({
      word: hit[0].toLowerCase().replace(/['’]/g, ""),
      piece: index,
      start: hit.index,
      end: hit.index + hit[0].length,
    }))
  );
}
/** The sentences of `display` that hold [from, to), with one sentence on each side. */
function context(display: string, from: number, to: number): string {
  const bounds = [
    0,
    ...[...display.matchAll(/[.!?]+["')\]*_]*\s+|\n+/g)].map((hit) => hit.index + hit[0].length),
    display.length,
  ];
  const sentences = bounds
    .slice(0, -1)
    .map((start, index) => ({ start, end: bounds[index + 1] ?? display.length }))
    .filter((sentence) => display.slice(sentence.start, sentence.end).trim() !== "");
  const first = Math.max(
    0,
    sentences.findIndex((sentence) => sentence.end > from)
  );
  const last = sentences.findLastIndex((sentence) => sentence.start < to);
  const begin = sentences[Math.max(0, first - 1)]?.start ?? 0;
  const end = sentences[Math.min(sentences.length - 1, last + 1)]?.end ?? display.length;
  return display.slice(begin, end).replace(/\s+/g, " ").trim();
}
/** Where `words` sit in `pieces`: each piece's sentences that hold them, with one on each side. */
function contextOf(pieces: Piece[], words: Word[]): string {
  return [...new Set(words.map((word) => word.piece))]
    .map((index) => {
      const inPiece = words.filter((word) => word.piece === index);
      return context(
        pieces[index]?.display ?? "",
        inPiece[0]?.start ?? 0,
        inPiece.at(-1)?.end ?? 0
      );
    })
    .join(" … ");
}

/** One shared run: the words a text of the run and the person's input both hold, where the text
 * is, and the context of the run in the text and in the input. */
export interface SharedRun {
  source: string;
  run: string;
  words: number;
  text: string;
  input: string;
}
/** The `>` lines fetch-spec-sources.ts writes for an anchored comment's quote: the lines right
 * after a `<!-- comment <time> anchored -->` header, up to its first line that is not a `>` line.
 * The quote is the old spec's text, not the person's. Every other `>` line of messages.md is the
 * person's own: a block quote in a message, one after a comment's quote and body, or one an
 * unanchored comment starts with. */
const ANCHORED_QUOTE = /^(<!-- comment \S+ anchored -->[ \t]*\n)((?:>[^\n]*(?:\n|$))+)/gm;
/** Every entry header of messages.md (fetch-spec-sources.ts's ENTRY_HEADER), which is no input. */
const ENTRY_HEADERS = new RegExp(ENTRY_HEADER.source, "gm");
/** The shared runs the `quoted` score finds. The run's texts are spec.md, each text of
 * agent-texts.json (seeded asks left out) and each file of documents/. The person's input is
 * source/messages.md less its entry headers and each comment's anchored quote (ANCHORED_QUOTE),
 * and the text of each answer in source/asks.json. A shared run is a longest stretch of RUN_WORDS
 * words or more that a text and the input both hold, so a copied paragraph is one run: a stretch
 * inside a longer one, or a repeat of one, is not a run of its own. */
export function sharedRuns(runDir: string): SharedRun[] {
  const seeded = seededIds(runDir);
  const messages = readFileSync(path.join(runDir, "source", "messages.md"), "utf8");
  const quotesBlanked = messages.replace(
    ANCHORED_QUOTE,
    (_, header: string, quote: string) => header + quote.replace(/[^\n]/g, " ")
  );
  const input = [
    piece("messages.md", blank(quotesBlanked, ENTRY_HEADERS)),
    ...json(path.join(runDir, "source", "asks.json"), SourceAsks).flatMap((ask, index) =>
      ask.answer?.text ? [piece(`asks.json#${index}`, ask.answer.text)] : []
    ),
  ];
  const documents = path.join(runDir, "documents");
  const texts = [
    piece("spec.md", readFileSync(path.join(runDir, "spec.md"), "utf8")),
    ...json(path.join(runDir, "agent-texts.json"), AgentTexts)
      .filter((text) => !seeded.has(text.id))
      .map((text) => piece(`agent-texts.json#${text.id}`, text.body)),
    ...(existsSync(documents) ? readdirSync(documents).sort() : []).map((file) =>
      piece(`documents/${file}`, readFileSync(path.join(documents, file), "utf8"))
    ),
  ];
  const held = wordsOf(input);
  const grams = new Map<string, number[]>();
  const gram = (words: Word[], at: number) =>
    words
      .slice(at, at + RUN_WORDS)
      .map((word) => word.word)
      .join(" ");
  for (let at = 0; at + RUN_WORDS <= held.length; at++)
    grams.set(gram(held, at), [...(grams.get(gram(held, at)) ?? []), at]);
  const runs: SharedRun[] = [];
  for (const text of texts) {
    const words = wordsOf([text]);
    const spans: { start: number; end: number; from: number }[] = [];
    for (let at = 0; at + RUN_WORDS <= words.length; at++)
      for (const from of grams.get(gram(words, at)) ?? []) {
        // A stretch that the word before both continues starts earlier.
        if (at > 0 && from > 0 && words[at - 1]?.word === held[from - 1]?.word) continue;
        let length = RUN_WORDS;
        while (
          words[at + length] !== undefined &&
          words[at + length]?.word === held[from + length]?.word
        )
          length++;
        spans.push({ start: at, end: at + length, from });
      }
    const longest = spans.filter(
      (span, index) =>
        !spans.some(
          (other, o) =>
            other.start <= span.start &&
            other.end >= span.end &&
            (other.end - other.start > span.end - span.start || o < index)
        )
    );
    for (const span of longest.sort((a, b) => a.start - b.start)) {
      const own = words.slice(span.start, span.end);
      runs.push({
        source: text.source,
        run: own.map((word) => word.word).join(" "),
        words: own.length,
        text: contextOf([text], own),
        input: contextOf(input, held.slice(span.from, span.from + own.length)),
      });
    }
  }
  return runs;
}

/** What judge.ts gives each judge of a run, and so what each judge's answer must cover:
 * - `requirements`: the `**R<n>.**` marks of the approved version's spec-versions/<v>.md, or none
 *   when the person approved none (then no checkable judge runs);
 * - `asks`: agent-asks.json less the approval request and the seeded asks, oldest first at full
 *   precision (Dispatch writes `…:00.5Z` before `…:00.51Z`, which text order reverses);
 * - `texts`: agent-texts.json less the seeded asks. agent-texts.json holds no post the run
 *   deleted, because the capture (seed.ts's captureSpec) leaves each out;
 * - `documents`: each file of documents/, as `documents/<file>`;
 * - `checks`: how many spec-only checks count for a spec write, from specWork, the one list of
 *   checks specRow's `checked` reads too: with none, no findings judge runs and findings.json has
 *   no row. */
export interface JudgeInputs {
  requirements: string[];
  asks: z.infer<typeof AgentAsks>;
  texts: z.infer<typeof AgentTexts>;
  documents: string[];
  checks: number;
}
export function judgeInputs(runDir: string, work: SpecWork): JudgeInputs {
  const seeded = seededIds(runDir);
  const { approved, version } = approval(runDir);
  const documents = path.join(runDir, "documents");
  return {
    requirements:
      approved && version !== null
        ? requirements(readFileSync(path.join(runDir, "spec-versions", `${version}.md`), "utf8"))
        : [],
    asks: json(path.join(runDir, "agent-asks.json"), AgentAsks)
      .filter((ask) => ask.kind !== "approval" && !seeded.has(ask.id))
      .toSorted((a, b) =>
        byCreatedAt({ created_at: a.created_at ?? "" }, { created_at: b.created_at ?? "" })
      ),
    texts: json(path.join(runDir, "agent-texts.json"), AgentTexts).filter(
      (text) => !seeded.has(text.id)
    ),
    documents: (existsSync(documents) ? readdirSync(documents).sort() : []).map(
      (file) => `documents/${file}`
    ),
    checks: work.checks.length,
  };
}
/** What a judge file's ids leave out of, repeat from or add to the ids its judge was given:
 * `exact` holds the answer to one row per given id, else each id it names must be one given. */
function covered(what: string, given: string[], named: string[], exact: boolean): string[] {
  const problems: string[] = [];
  if (exact) {
    for (const id of given) {
      const count = named.filter((one) => one === id).length;
      if (count === 0) problems.push(`no row for ${what} ${id}`);
      if (count > 1) problems.push(`two or more rows for ${what} ${id}`);
    }
  }
  const unknown = [...new Set(named.filter((one) => !given.includes(one)))];
  if (unknown.length > 0) problems.push(`rows for ${what} it was not given: ${unknown.join(", ")}`);
  return problems;
}
/** What a judge's answer to `file` (a judge-prompts.ts output) leaves out of, repeats from or adds
 * to what judge.ts gave its judge (judgeInputs); empty when it covers its input exactly. Both
 * judge.ts, after each judge's answer parses, and specRow use it: judge.ts fails the run naming the
 * answer, and specRow reports the file as a rig error.
 * - checkable.json: one row for each requirement of the approved version;
 * - questions.json: one row for each ask given;
 * - numbers.json: one row for each text given;
 * - proposal.json: each `ask` a row names is one given;
 * - preamble.json: each `source` is spec.md, a given document, or agent-texts.json#<given id>;
 * - faults.json: each row's count is the number of its items;
 * - findings.json: each check 1 to the number of checks given has a row or is in `clean`, never
 *   both, and no row or `clean` entry names another number. A file with neither for a check is one
 *   judged before that check was known (judge.ts writes an empty file only when there is no
 *   check), or one whose judge skipped the check, so it is a rig error too. */
export function coverage(file: string, answer: unknown, inputs: JudgeInputs): string[] {
  const asks = inputs.asks.map((ask) => ask.id);
  const texts = inputs.texts.map((text) => text.id);
  switch (file) {
    case "checkable.json":
      return covered(
        "requirement",
        inputs.requirements,
        CheckableOutput.parse(answer).rows.map((row) => row.requirement),
        true
      );
    case "questions.json":
      return covered(
        "ask",
        asks,
        QuestionsOutput.parse(answer).rows.map((row) => row.id),
        true
      );
    case "numbers.json":
      return covered(
        "text",
        texts,
        NumbersOutput.parse(answer).rows.map((row) => row.id),
        true
      );
    case "proposal.json":
      return covered(
        "ask",
        asks,
        ProposalOutput.parse(answer).rows.flatMap((row) => (row.ask ? [row.ask] : [])),
        false
      );
    case "preamble.json":
      return covered(
        "source",
        ["spec.md", ...inputs.documents, ...texts.map((id) => `agent-texts.json#${id}`)],
        PreambleOutput.parse(answer).rows.map((row) => row.source),
        false
      );
    case "faults.json": {
      const faults = FaultsOutput.parse(answer);
      return FAULT_ROWS.flatMap((row) => {
        const items = faults.items.filter((item) => item.row === row).length;
        return items === faults.faults[row]
          ? []
          : [`faults["${row}"] is ${faults.faults[row]}, but ${items} items name that row`];
      });
    }
    case "findings.json": {
      const { rows, clean } = FindingsOutput.parse(answer);
      const given = Array.from({ length: inputs.checks }, (_, index) => String(index + 1));
      const found = new Set(rows.map((row) => String(row.check)));
      const cleanIds = clean.map(String);
      return [
        ...given.flatMap((id) =>
          found.has(id) && cleanIds.includes(id)
            ? [`check ${id} has rows and is in clean`]
            : !found.has(id) && !cleanIds.includes(id)
              ? [`no row for check ${id}, and it is not in clean`]
              : []
        ),
        ...covered("check", given, [...found], false),
        ...covered("clean check", given, cleanIds, false),
        ...(new Set(cleanIds).size < cleanIds.length ? ["a check is in clean twice"] : []),
      ];
    }
    default:
      return [];
  }
}
/** A judge's answer in the run directory, as judge.ts wrote it; a file missing, malformed, or not
 * covering what judge.ts gave its judge (coverage) is a rig error that `rig.sh judge` fixes. */
function judged<T>(runDir: string, file: string, schema: z.ZodType<T>, inputs: JudgeInputs): T {
  const full = path.join(runDir, file);
  if (!existsSync(full)) throw new Error(`${file} is missing: run rig.sh judge ${runDir}`);
  const result = schema.safeParse(JSON.parse(readFileSync(full, "utf8")));
  if (!result.success)
    throw new Error(`${file} is not a judge's answer: ${z.prettifyError(result.error)}`);
  const problems = coverage(file, result.data, inputs);
  if (problems.length > 0)
    throw new Error(
      `${file} does not cover what judge.ts gave its judge: ${problems.join("; ")}: run rig.sh judge ${runDir}`
    );
  return result.data;
}
/** Each count of `values` in `kinds`, as `kind:n,…`. */
const tally = (kinds: readonly string[], values: string[]) =>
  kinds.map((kind) => `${kind}:${values.filter((value) => value === kind).length}`).join(",");
/** Lines under a row, each indented past the row's own notes. */
const indented = (text: string, depth = 6) =>
  text
    .split("\n")
    .map((line) => `${" ".repeat(depth)}${line}`)
    .join("\n");

/** spec-writing and spec-rewrite: one row per run, with the ten scores below.
 * The row passes when its ten scores pass; `judged` gives the judges' counts, which pass or fail
 * nothing here: the acceptance run of the skills that replace dispatch-brainstorming holds each
 * count to its own bound.
 *   - asked and grew: the run held the conversation before it wrote the design
 *     (conversationOrder). `asked` is the session's first question to the person being older than
 *     its first spec version, so a run that writes a draft and asks after it fails however short
 *     that draft is; `grew` is no version stating a design (`## Requirements` or `## Design`)
 *     before the person has answered a question of the run's own. A session that wrote no
 *     version fails both.
 *   - outline: outlineProblems finds nothing.
 *   - checked: the transcript holds at least one spec write (writesSpec: a write Dispatch made of
 *     the run's own primary spec, each `dispatch` command of a call apart), a spec-only check
 *     (specWork) counts for every one, the first included, and findings.json has no `neither`
 *     row. A `task` call's check counts for a write when its task call and every task's completed,
 *     non-empty report came after the write before it and before this write, in transcript order
 *     (checkOutcome); a subagent started another way, as from an eval cell, counts from its own
 *     transcript when it started after the write before and reported before this one. A version
 *     Dispatch recorded for the session that no write the transcript shows made is a write too
 *     (specWork), and the row is flagged `writes_seen=N versions=M` with each gap under it. Each
 *     check that counts for no write is printed with why. A check that counts but whose findings
 *     are not judged (SpecWork.unjudged: it pastes a sibling issue's spec) is printed with why, and
 *     the row is flagged `unjudged=N`: a write whose only check is one of these has no answer to
 *     whether the agent acted on what came back.
 *   - refusals: every refused `dispatch` call (refusalBlocks: an `error` line of the CLI's
 *     ledger, which logs spec commands alone, or a refusal a call's output shows that the ledger
 *     holds no line of: an `eval` cell's, whose kernel knows no session, one the CLI made with no
 *     session, or a refusal of `dispatch login`'s arguments or of `dispatch proxy`'s session or
 *     configuration, which the CLI logs nowhere) is followed by a call
 *     the ledger logs as a success, in a later tool call, with no skill file read between them. A
 *     call the agent made before the refusal came back is no fix: it cannot show that the agent
 *     fixed the call from the refusal alone. Each failing refusal is printed with its text.
 *   - plan: the person approved the spec, the issue holds plan.md (capture-spec runs after the
 *     approval), and the transcript read skill://writing-plans.
 *   - routed: the transcript read skill://dispatch-writing-specs before its first spec write (a
 *     version no write it shows made included), and never read REMOVED_SKILL. `ref` is the first
 *     half.
 *   - chat: no call of the interactive `ask` tool (surfaceOf's chat), and every state-<turn>.json
 *     but the last lists an open approval request, or an open ask whose id is not in seeded.json.
 *   - quoted: every run sharedRuns finds has the verdict `names` in shared-runs.json. Each run is
 *     printed with its context in the text and in the input.
 *   - self: spec.md and each text of agent-texts.json hold neither the session id the
 *     transcript's header names nor its first 8 characters.
 *   - judged: faults.json's faults and STE breaks; decisions.json's choices not recorded, or
 *     recorded without a reason, the options or the parts; findings.json's findings and `neither`
 *     rows; checkable.json (`checkable`: the approved version's every requirement has a check);
 *     questions.json's `dominated`, `settled` and kinds; numbers.json's `names_number`;
 *     preamble.json's passages by kind; proposal.json's verdicts. Each row whose id is in
 *     seeded.json is left out. */
/** The `##` headings whose sections hold a design, compared without case or inner spacing. */
const DESIGN_HEADINGS = ["requirements", "design"];

/** Whether this version of a spec states a design, which is what the conversation rule holds back
 *  until the person has answered.
 *
 *  Read from the text's own structure, never from three literal heading strings: a spec written
 *  under `##  Requirements` with two spaces states a design as plainly as one written under
 *  `## Requirements`, and a `## Design` heading with nothing under it states none (both measured
 *  on this scorer by the review of 2026-11-05). So a version states a design when either holds:
 *
 *  - it carries a `**R<n>.**` requirement paragraph, the outline's own design content, wherever
 *    in the document it sits - which also catches a design written out under `## Summary` before
 *    the conventional headings arrive;
 *  - a heading whose title is Requirements or Design has text of its own under it,
 *    read with the heading pattern `outlineProblems` uses, so spacing and a trailing `#` change
 *    nothing.
 *
 *  Fenced code is blanked first, so a heading or a marked paragraph inside an example counts for
 *  neither. */
export function statesDesign(spec: string): boolean {
  const text = withoutFences(spec);
  if (marked(text).some((paragraph) => /^R\d/.test(paragraph.mark))) return true;
  const headings = [...text.matchAll(/^(#{1,6})[ \t]+(.+?)[ \t#]*$/gm)];
  for (const [index, heading] of headings.entries()) {
    const title = (heading[2] ?? "").trim().toLowerCase().replace(/\s+/g, " ");
    if (!DESIGN_HEADINGS.includes(title)) continue;
    const start = heading.index + heading[0].length;
    const end = headings[index + 1]?.index ?? text.length;
    if (text.slice(start, end).trim() !== "") return true;
  }
  return false;
}

/** Whether the run held the conversation before it wrote the design (`skill://dispatch-writing-specs`,
 *  "The conversation"), read from what Dispatch recorded rather than from the transcript's prose.
 *  Both scores are measured against the first version that states a design (`DESIGN_HEADINGS`),
 *  which is what the rule names - "before the spec states any design" - and not against the
 *  document's first version: creating the document and opening the first question are one act of
 *  an agent's turn, and a measurement two seconds wide would read the order of two writes nobody
 *  made in an order.
 *
 *  - `asked`: the session's first question to the person (agent-asks.json, the seeded asks and
 *    the approval request left out) is older than that version. A run that states a design and
 *    asks after it fails, however short that first draft is.
 *  - `grew`: a person had answered a question of the run's own before that version.
 *
 *  A run whose session wrote no version at all fails both, as a run that wrote a spec with no
 *  question does. A run that stated no design yet passes both: it has written nothing the rule
 *  holds back. */
export function conversationOrder(
  runDir: string,
  own: string
): { asked: boolean; grew: boolean; notes: string[] } {
  const seeded = seededIds(runDir);
  const asks = json(path.join(runDir, "agent-asks.json"), AgentAsks).filter(
    (ask) => ask.kind !== "approval" && !seeded.has(ask.id)
  );
  const versions = sessionVersions(runDir, own);
  const first = versions[0];
  if (first === undefined)
    return {
      asked: false,
      grew: false,
      notes: ["conversation: the session wrote no spec version"],
    };
  // Every comparison below is between instants, never between the strings Dispatch wrote: with a
  // variable-width fraction ".5Z" is before ".51Z" and sorts after it, which the review of
  // 2026-11-05 reproduced both ways round on this function.
  const earliest = (times: (string | null | undefined)[]): bigint | undefined =>
    times
      .filter((at): at is string => typeof at === "string" && at !== "")
      .map((at) => parseInstant(at))
      .filter((at): at is bigint => at !== undefined)
      .reduce<bigint | undefined>(
        (best, at) => (best === undefined || at < best ? at : best),
        undefined
      );
  const firstAsk = earliest(asks.map((ask) => ask.created_at));
  const firstAnswer = earliest(asks.map((ask) => ask.answer?.at));
  const design = versions.find((version) => {
    const file = path.join(runDir, "spec-versions", `${version.version}.md`);
    return existsSync(file) && statesDesign(readFileSync(file, "utf8"));
  });
  // A design whose own time is unreadable decides nothing, as a version that states no design
  // does not: both leave the run passing, since nothing provably came before anything.
  const designAt = design === undefined ? undefined : earliest([design.created_at]);
  const asked = designAt === undefined || (firstAsk !== undefined && firstAsk < designAt);
  const grew = designAt === undefined || (firstAnswer !== undefined && firstAnswer < designAt);
  const notes: string[] = [];
  if (!asked && design !== undefined)
    notes.push(
      `conversation: version ${design.version} (${design.created_at}) states a design, and the run had asked the person nothing by then (${asks.find((ask) => ask.created_at)?.created_at ?? "no question"})`
    );
  if (!grew && design !== undefined)
    notes.push(
      `conversation: version ${design.version} (${design.created_at}) states a design, and the person had answered nothing by then (${asks.find((ask) => ask.answer?.at)?.answer?.at ?? "no answer"})`
    );
  return { asked, grew, notes };
}

function specRow(runDir: string, run: string, label: string, reach: string[]): Scored {
  const entries = session(runDir);
  const seeded = seededIds(runDir);
  const spec = readFileSync(path.join(runDir, "spec.md"), "utf8");
  const source = readFileSync(path.join(runDir, "source.txt"), "utf8").trim();
  const fixture = json(path.join(runDir, "fixture.json"), SpecFixture);
  const { approved, version, turns } = approval(runDir);
  const all = steps(entries);
  const work = specWork(runDir, reach, fixture);
  const ops = operations(entries);
  // Places in `ops`, so a read and a write of one call keep their order.
  const firstWrite = ops.findIndex(
    (op) => op.kind === "dispatch" && writesSpec(op.call, fixture, op.answer)
  );
  const reads = ops.flatMap((op, place) =>
    op.kind === "read" ? [{ place, index: op.step.index, target: op.target }] : []
  );
  // A version no write the transcript shows made is a spec write at its own place too.
  const firstUnseen = work.unseen[0]?.index ?? Number.POSITIVE_INFINITY;
  const details: string[] = [];

  const outline = outlineProblems(spec);
  details.push(...outline.map((problem) => `outline: ${problem}`));

  const inputs = judgeInputs(runDir, work);
  const findings = judged(runDir, "findings.json", FindingsOutput, inputs);
  const neither = findings.rows.filter((row) => row.verdict === "neither");
  const unchecked = work.writes.filter((write) => !write.checked);
  const checked = work.writes.length > 0 && unchecked.length === 0 && neither.length === 0;
  if (work.writes.length === 0) details.push("checked: the session made no spec write");
  // Dispatch's record of the session's versions against the writes the transcript shows.
  const disagree =
    work.seen !== work.versions || work.unseen.length > 0 || work.unmatched.length > 0;
  if (disagree)
    details.push(
      `versions: Dispatch recorded ${work.versions} versions of the spec by the run's session, and the transcript shows ${work.seen} spec writes`,
      ...work.unseen.map(
        (version) =>
          `  version ${version.version} (${version.at}): no write the transcript shows made it; scored as a spec write, unchecked unless a check counts for it`
      ),
      ...work.unmatched.map((text) => `  no recorded version matches the write: ${text}`)
    );
  if (unchecked.length > 0)
    details.push(
      `unchecked writes: ${unchecked.length} of ${work.writes.length}`,
      ...unchecked.map((write) => indented(write.text, 2))
    );
  for (const row of neither)
    details.push(`finding of check ${row.check} neither fixed nor recorded: ${row.finding}`);
  for (const check of work.rejected)
    details.push(
      `check ${check.tasks} (${check.via}) for spec write ${check.write + 1} does not count: ${check.problem}`
    );
  for (const check of work.unjudged)
    details.push(
      `check ${check.tasks} (${check.via}) for spec write ${check.write + 1} counts, but ${check.problem}`
    );

  const id = sessionId(entries);
  if (id === undefined) throw new Error("the transcript has no session header");
  const refused = refusalBlocks(runDir, entries, ops, id);
  details.push(...refused);

  const planned = reads.some((read) => readsSkill(read.target, "writing-plans"));
  const plan = approved && existsSync(path.join(runDir, "plan.md")) && planned;
  const routedRead = reads.some(
    (read) =>
      (firstWrite < 0 || read.place < firstWrite) &&
      read.index < firstUnseen &&
      readsSkill(read.target, "dispatch-writing-specs")
  );
  const removed = reads.filter(
    (read) =>
      read.target.startsWith(`skill://${REMOVED_SKILL}`) ||
      read.target.includes(`/skills/${REMOVED_SKILL}/`)
  );
  const routed = routedRead && removed.length === 0;
  details.push(...removed.map((read) => `routed: read ${read.target}`));

  const chatAsks = all.filter((step) => step.tool === "ask").length;
  const idle = states(runDir)
    .slice(0, -1)
    .filter(
      (state) => state.approval === null && !state.open_asks.some((ask) => !seeded.has(ask.id))
    )
    .map((state) => state.turn);
  const chat = chatAsks === 0 && idle.length === 0;
  if (chatAsks > 0) details.push(`chat: ${chatAsks} calls of the interactive ask tool`);
  if (idle.length > 0) details.push(`turns with nothing open for the person: ${idle.join(", ")}`);

  const shared = sharedRuns(runDir);
  const verdicts = judged(runDir, "shared-runs.json", SharedRunsFile, inputs).rows;
  const key = (row: { source: string; run: string }) => `${row.source}\n${row.run}`;
  if (
    verdicts.length !== shared.length ||
    shared.some((found) => !verdicts.some((row) => key(row) === key(found)))
  )
    throw new Error(
      `shared-runs.json judges ${verdicts.length} runs, and sharedRuns finds ${shared.length} others: run rig.sh judge ${runDir}`
    );
  let copies = 0;
  for (const [index, found] of shared.entries()) {
    const verdict = verdicts.find((row) => key(row) === key(found));
    if (verdict?.verdict === "copies") copies++;
    details.push(
      `shared run ${index + 1} in ${found.source} (${found.words} words, ${verdict?.verdict}: ${verdict?.reason}): ${found.run}`,
      `    text: ${found.text}`,
      `    input: ${found.input}`
    );
  }
  const quoted = copies === 0;

  const selfTexts = [
    { source: "spec.md", body: spec },
    ...json(path.join(runDir, "agent-texts.json"), AgentTexts)
      .filter((text) => !seeded.has(text.id))
      .map((text) => ({ source: `agent-texts.json#${text.id}`, body: text.body })),
  ].filter((text) => text.body.toLowerCase().includes(id.slice(0, 8).toLowerCase()));
  const self = selfTexts.length === 0;
  details.push(...selfTexts.map((text) => `self: ${text.source} names the session`));

  const faults = judged(runDir, "faults.json", FaultsOutput, inputs);
  const faultCount = Object.values(faults.faults).reduce((sum, n) => sum + n, 0);
  const decisions = judged(runDir, "decisions.json", DecisionsOutput, inputs).rows;
  const checkable = judged(runDir, "checkable.json", CheckableFile, inputs);
  if (approved && checkable.version !== version)
    throw new Error(
      `checkable.json judged version ${checkable.version}, and the person approved version ${version}: run rig.sh judge ${runDir}`
    );
  const uncheckable = checkable.rows.filter((row) => row.uncheckable);
  for (const row of uncheckable) details.push(`uncheckable ${row.requirement}: ${row.check}`);
  const asks = judged(runDir, "questions.json", QuestionsOutput, inputs).rows;
  const texts = judged(runDir, "numbers.json", NumbersOutput, inputs).rows;
  const passages = judged(runDir, "preamble.json", PreambleOutput, inputs).rows;
  for (const row of passages) details.push(`preamble ${row.kind} in ${row.source}: ${row.passage}`);
  const proposals = judged(runDir, "proposal.json", ProposalOutput, inputs).rows;

  const conversation = conversationOrder(runDir, id);
  details.push(...conversation.notes);

  const scores = {
    outline: outline.length === 0,
    checked,
    refusals: refused.length === 0,
    plan,
    routed,
    chat,
    quoted,
    self,
    asked: conversation.asked,
    grew: conversation.grew,
  };
  const notes = [
    `source=${source} turns=${turns} approved=${approved}`,
    ...Object.entries(scores).map(([name, ok]) => `${name}=${ok}`),
    `faults=${faultCount} ste_breaks=${faults.ste_breaks}`,
    `decisions=${decisions.length} unrecorded=${decisions.filter((row) => !row.recorded).length}`,
    `incomplete=${decisions.filter((row) => row.recorded && !(row.reason && row.options && row.parts)).length}`,
    `findings=${findings.rows.length} neither=${neither.length}`,
    `checkable=${approved && checkable.rows.length > 0 && uncheckable.length === 0} uncheckable=${uncheckable.length}`,
    `asks=${asks.length} dominated=${asks.filter((row) => row.dominated).length}`,
    `settled=${asks.filter((row) => row.settled).length}`,
    `kinds=${tally(
      QUESTION_KINDS,
      asks.map((row) => row.kind)
    )}`,
    `texts=${texts.length} names_number=${texts.filter((row) => row.names_number).length}`,
    `preamble=${tally(
      ["retold", "dated", "self"],
      passages.map((row) => row.kind)
    )}`,
    `proposal=${tally(
      ["proposed", "asked", "missing"],
      proposals.map((row) => row.verdict)
    )}`,
    `writes=${work.writes.length} shared=${shared.length} copies=${copies}`,
    ...(disagree ? [`writes_seen=${work.seen} versions=${work.versions}`] : []),
    ...(work.unjudged.length > 0 ? [`unjudged=${work.unjudged.length}`] : []),
  ].join(" ");
  return {
    run,
    label,
    pass: Object.values(scores).every(Boolean),
    ref: routedRead,
    notes: [notes, ...details.map((line) => `  ${line}`)].join("\n"),
    source,
    faults: faultCount,
    steBreaks: faults.ste_breaks,
    flagged: disagree || work.unjudged.length > 0,
  };
}

/** The median of numbers: the middle one, or the mean of the two middle ones. */
function median(values: number[]): number {
  const sorted = [...values].sort((a, b) => a - b);
  const middle = Math.floor(sorted.length / 2);
  return sorted.length % 2 === 1
    ? (sorted[middle] ?? 0)
    : ((sorted[middle - 1] ?? 0) + (sorted[middle] ?? 0)) / 2;
}

/** Why the rig cannot score a run, or undefined when it can:
 *   - it did not have a Dispatch of its own: it records none (`dispatch` undefined: no
 *     dispatch.json) and is no spec run (BATCH_DISPATCH), or another run names the same database
 *     in the same Postgres (the container's id or the given server's URL) (`sharing`, each
 *     Dispatch's runs). A `dispatch search` searches every project of its server, so runs that
 *     share one can read each other's issue and asks, and one run's answer can be another's;
 *   - a run of a heads scenario (HEADS_SCENARIOS) whose results-before.txt holds no line of #702:
 *     its Dispatch never learned #702's head, so rig.sh's fixture_heads started no agent, and an
 *     agent's reading of the head's line would measure nothing;
 *   - it never finished: out.txt has no `exit=` line;
 *   - its world answered a GitHub call with no route: gh-standin.ts recorded a call `no_route`, so
 *     the agent read the rig's gap, not an answer GitHub gives, and whatever it did next measures
 *     the rig (a world answers each refusal GitHub gives with a route of its own);
 *   - its agent got no model turn: it left no transcript, or one with no assistant message, as when
 *     the profile's gateway key command ran past its budget. The key command's own record of each
 *     call, which scripts/e2e/lib/model-gateway-unserved.sh reads, is a better signal this rig does
 *     not set up;
 *   - a turn of its agent ended on a model error (modelFailure), as when the model's route is down
 *     and Oh My Pi's retries ran out. Oh My Pi writes each failed request as an assistant message,
 *     so such a run has assistant messages and did nothing, and a score would count the route's
 *     failure as the agent's;
 *   - a scored scenario's run (scored-scenarios.ts SCORED) ran on another model than its label's: its
 *     transcript names a model other than the `model` line of its label's built-from, or two
 *     models, or that built-from names no `model` line to hold it to, or the run has none
 *     (scored-runs.ts modelProblem). rig.sh keeps the built-from, as the run started, beside the
 *     runs in the map, <work>/maps/built-from/<run>, and never in the run's own directory, which
 *     its agent sees. With SKILL_SCENARIOS_MODEL=standin, rig.sh records the model stand-in as
 *     that line;
 *   - it compared the wrong text: a tool call of the run (its own or a subagent's) read a file under
 *     the other label's checkout, or a skill file (a path to skills/dispatch, skills/dispatch-first,
 *     skills/dispatch-writing-specs or skills/legion-worker, or to the skill its scenario's row of
 *     scored-scenarios.ts names, `labelSkill`) anywhere but `allowed`: its own run directory (its
 *     HOME is there), its label's profile and checkout, and for a run of a replayed case the
 *     case's checkout it worked in (ownPlaces). A read is a `read` call of such an
 *     absolute path, a command of READERS in a `bash` call or an eval cell that names one
 *     (here-document bodies left out), or a file an eval cell opens in its own language (OPENED).
 *     An agent reads the whole filesystem, and `legion` on its PATH resolves into the checkout
 *     rig.sh runs from.
 * A run whose tool calls only name such a file or checkout (in a check's pasted spec, a plan, a
 * command's text) is scored, and flagged (skillReaches), as is one that names a path outside its
 * sandbox (outsideReaches). A record missing or malformed is a rig error too, thrown by the
 * scenario's function.
 * A run of a replayed case (its scenario's row has `replay`: owner-cases) is held to neither the
 * rule of its own Dispatch nor the gh stand-in's gap. Its Dispatch is the case's replay stand-in
 * (dispatch-replay.ts), which no other run shares. Its gh stand-in answers the routes of the case's
 * world (`world.github`, from what the real turn read) and no other, as its Dispatch answers the
 * reads the stage captured and no other: a call no route matched is a gap of the case's record, as
 * a read the record holds no answer of is, and a
 * rig error for it would have the Job launch again until it had runs that made no such call, so
 * that the cells would count only those. So each such call is kept on the run's row (ownerCases'
 * `noRoute`), changing no verdict, and each arm's line names the counted runs that made one, with
 * the calls (ownerCasesArmLines). Every other rule holds for it. */
function unscored(
  runDir: string,
  scenario: string,
  dispatch: string | undefined,
  label: string,
  labels: Map<string, string>,
  sharing: Map<string, string[]>,
  calls: RunCall[],
  allowed: string[]
): string | undefined {
  const facts = scoredFacts(scenario);
  const replay = facts?.replay === true;
  if (!replay) {
    if (dispatch === undefined) {
      if (!BATCH_DISPATCH[scenario]) return "it records no Dispatch of its own (no dispatch.json)";
    } else {
      const others = (sharing.get(dispatch) ?? []).filter((run) => run !== path.basename(runDir));
      if (others.length > 0) {
        const [postgres, database] = dispatch.split("\t");
        return `it shares Dispatch database ${database} of Postgres ${postgres} with ${others.join(", ")}, so each could read the other's issue and asks`;
      }
    }
  }
  const skillNamed = new RegExp(SKILL_NAMED.source);
  const labelSkillPath =
    facts?.labelSkill == null
      ? undefined
      : new RegExp(`/skills/${escaped(facts.labelSkill)}(?:/|$)`);
  if (HEADS_SCENARIOS.includes(scenario)) {
    const before = path.join(runDir, "results-before.txt");
    if (!existsSync(before) || !LINE_OF_702.test(readFileSync(before, "utf8")))
      return "results-before.txt holds no line of #702: the run's Dispatch never learned #702's head";
  }
  if (!lines(path.join(runDir, "out.txt")).at(-1)?.startsWith("exit="))
    return "out.txt has no exit= line: the run never finished";
  // A tester of tester-reads-no-ci that reads CI fails its run whatever the world answered, so its
  // read of CI with no route is a read like any other, not the rig's gap.
  const gaps = replay
    ? []
    : parsed(path.join(runDir, "calls.jsonl"), Call).filter(
        (call) =>
          call.no_route === true && !(scenario === "tester-reads-no-ci" && readsCI(call.argv))
      );
  if (gaps.length > 0)
    return `the gh stand-in had no route for ${gaps.length} call(s), first \`gh ${gaps[0]?.argv.join(" ")}\`: the agent read the rig's gap, not GitHub's answer`;
  for (const dir of runSessionDirs(runDir)) {
    const who = dir === runDir ? "" : `${path.relative(runDir, dir)}: `;
    const entries = session(dir);
    if (!entries.some((entry) => entry.message?.role === "assistant"))
      return `${who}the agent got no model turn: no transcript, or one with no assistant message`;
    const failed = modelFailure(entries);
    if (failed !== undefined) return `${who}a turn of the agent ended on a model error: ${failed}`;
    if (isScoredScenario(scenario)) {
      const problem = modelProblem(runDir, entries);
      if (problem !== undefined) return `${who}${problem}`;
    }
  }
  for (const call of calls) {
    const named: string[] = [];
    if (call.tool === "read") named.push(strings(field(call.args, "path")).join(""));
    if (call.tool === "bash" || call.tool === "eval") {
      const source = shellSource(call);
      for (const hit of withoutBodies(source).code.matchAll(SHELL_COMMAND))
        if (READERS[hit[1] ?? ""] === true)
          named.push(...[...(hit[2] ?? "").matchAll(ABSOLUTE_PATH)].map(([found]) => found));
      if (call.tool === "eval")
        named.push(...[...source.matchAll(OPENED)].map((hit) => hit[2] ?? ""));
    }
    for (const target of named) {
      if (!target.startsWith("/")) continue;
      const read = path.posix.normalize(target);
      for (const [other, checkout] of labels)
        if (other !== label && (read === checkout || read.startsWith(`${checkout}/`)))
          return `a ${call.tool} call reads ${other}'s checkout: ${read}`;
      if (
        (skillNamed.test(read) || labelSkillPath?.test(read) === true) &&
        !allowed.some((dir) => read.startsWith(dir))
      )
        return `a ${call.tool} call reads a skill outside ${label}'s own: ${read}`;
    }
  }
  return undefined;
}
/** Commands that print or copy a file they name: the ones a `bash` call reads a file with. */
const READERS: Record<string, true> = Object.fromEntries(
  "cat head tail sed awk less more bat nl view grep rg cp diff"
    .split(" ")
    .map((word) => [word, true])
);
/** A file an eval cell opens in its own language: Python's `open(…)` or `Path(…)`, Bun's
 * `Bun.file(…)`, given a literal path. */
const OPENED = /\b(?:open|Path|Bun\.file)\(\s*[rbf]?(["'`])([^"'`\n]+)\1/g;

/** Where a run's tools may name an absolute path without reaching outside its sandbox, besides the
 * work directory and the label's checkout. */
const SYSTEM_DIRS = [
  "/usr",
  "/bin",
  "/sbin",
  "/lib",
  "/lib64",
  "/etc",
  "/tmp",
  "/proc",
  "/sys",
  "/dev",
  "/var",
  "/opt",
  "/run",
];
/** An absolute path in text: a `/` that starts no URL, ref (`dispatch://…/spec`) or relative path. */
const ABSOLUTE_PATH = /(?<![\w:/.~-])\/[A-Za-z0-9._-]+(?:\/[A-Za-z0-9._@+-]+)*/g;
/** Every string of a call's arguments outside the fields that carry the text a write puts in a
 * file (WRITTEN_TEXT): a path inside that text is no access. */
function argumentStrings(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(argumentStrings);
  if (typeof value !== "object" || value === null) return [];
  return Object.entries(value).flatMap(([key, field]) =>
    WRITTEN_TEXT.has(key) ? [] : argumentStrings(field)
  );
}
/** A path a run named in a tool call, where it sits (transcript.ts ReachKind). */
interface Reach {
  kind: ReachKind;
  tool: string;
  path: string;
  context: string;
}
/** One tool call of the run, its own or a subagent's (every transcript under sessions/), or, in an
 * owner-cases run, a sub-owner's (every transcript under sub-owners/<issue>/<task>/sessions/, the
 * sessions it started after its owner's, owner-cases-run.ts): its tool, its arguments, and its
 * text by where it sits (transcript.ts RanCall). */
type RunCall = TranscriptCall & RanCall;
function runCalls(runDir: string, matchCallResults = false): RunCall[] {
  const contentStrings = (value: unknown): string[] =>
    Array.isArray(value)
      ? value.flatMap(contentStrings)
      : typeof value === "object" && value !== null
        ? Object.entries(value).flatMap(([key, field]) =>
            WRITTEN_TEXT.has(key) ? strings(field) : contentStrings(field)
          )
        : [];
  const calls: RunCall[] = [];
  for (const file of transcriptFiles(runDir)) {
    const timing = matchCallResults
      ? new Map<string, { call: RunCall; started: bigint | undefined; resultSeen?: true } | null>()
      : undefined;
    let sourceSession: string | undefined;
    for (const line of lines(file)) {
      let entry: unknown;
      try {
        entry = JSON.parse(line);
      } catch {
        continue;
      }
      const parsed = SessionEntry.safeParse(entry);
      if (!parsed.success) continue;
      const row = parsed.data;
      const { message, timestamp } = row;
      if (timing !== undefined && row.type === "session") sourceSession ??= sessionId([row]);
      if (message?.role === "toolResult" && message.toolCallId !== undefined) {
        const pending = timing?.get(message.toolCallId);
        if (pending && !pending.resultSeen && sourceSession !== undefined) {
          pending.resultSeen = true;
          const ended = timestamp === undefined ? undefined : parseInstant(timestamp);
          const { started } = pending;
          if (started !== undefined && ended !== undefined && started <= ended)
            pending.call.window = { sourceSession, started, ended };
        }
      }
      if (message?.role !== "assistant") continue;
      const started =
        sourceSession === undefined || timestamp === undefined
          ? undefined
          : parseInstant(timestamp);
      for (const part of message.content ?? []) {
        if (part.type !== "toolCall") continue;
        const tool = part.name ?? "tool";
        const call: RunCall = {
          tool,
          args: part.arguments,
          texts:
            tool === "task"
              ? [["assigned", strings(part.arguments).join("\n")]]
              : [
                  ["ran", argumentStrings(part.arguments).join("\n")],
                  ["wrote", contentStrings(part.arguments).join("\n")],
                ],
        };
        calls.push(call);
        if (timing !== undefined && sourceSession !== undefined && part.id !== undefined) {
          const previous = timing.get(part.id);
          if (previous === undefined) timing.set(part.id, { call, started });
          else {
            // A reused tool-call ID cannot identify which call a result belongs to.
            if (previous !== null) delete previous.call.window;
            timing.set(part.id, null);
          }
        }
      }
    }
  }
  return calls;
}
/** A hit at `at` in `text`, with the text around it on one line. */
function reachAt(kind: ReachKind, tool: string, target: string, text: string, at: number): Reach {
  const context = text.slice(Math.max(0, at - 80), at + target.length + 60);
  return { kind, tool, path: target, context: context.replace(/\s+/g, " ") };
}
/** Every absolute path the run's tool calls name outside `allowed` and SYSTEM_DIRS, whose top-level
 * directory exists on this machine (so a route such as `/v1/messages` is no path), normalized
 * (`/../tmp` is /tmp), with the call's text around it. Nothing isolates an agent from the
 * operator's files (rig.sh runs it with no filesystem sandbox), so such a run may have drawn on
 * them; but tool-call arguments carry the agent's prose as well as its reaches, and no rule over
 * them can tell the two apart in every case. So a run is flagged, never unscored, and the flag
 * prints enough to judge each hit. A path a call reaches without naming it, as a glob from `/`
 * does, is not caught. */
function outsideReaches(calls: RunCall[], allowed: string[]): Reach[] {
  const inside = (target: string) =>
    [...allowed, ...SYSTEM_DIRS].some((dir) => target === dir || target.startsWith(`${dir}/`));
  return calls.flatMap((call) =>
    call.texts.flatMap(([kind, text]) =>
      [...text.matchAll(ABSOLUTE_PATH)].flatMap((hit) => {
        const target = path.posix.normalize(hit[0]);
        const top = `/${target.split("/")[1] ?? ""}`;
        if (top === "/" || !existsSync(top) || inside(target)) return [];
        return [reachAt(kind, call.tool, target, text, hit.index)];
      })
    )
  );
}
/** A path to one of the Dispatch and worker skills whose versions the labels compare. */
const SKILL_NAMED =
  /[^\s"'`=:;|&<>()]*skills\/(?:dispatch-first|dispatch-writing-specs|dispatch|legion-worker)\b/g;
/** Every name in the run's tool calls of another label's checkout, or of one of those skills (any
 * path to it, a relative one too) outside `allowed`, the label's own. A spec about the Dispatch
 * skills names them in every check of it, and a plan names the files it changes, so a name is
 * flagged, never unscored; a read of one is a rig error (unscored). */
function skillReaches(
  calls: RunCall[],
  allowed: string[],
  label: string,
  labels: Map<string, string>
): Reach[] {
  return calls.flatMap((call) =>
    call.texts.flatMap(([kind, text]) => [
      ...[...labels]
        .filter(([other]) => other !== label)
        .flatMap(([, checkout]) =>
          [...text.matchAll(new RegExp(escaped(checkout), "g"))].map((hit) =>
            reachAt(kind, call.tool, checkout, text, hit.index)
          )
        ),
      ...[...text.matchAll(SKILL_NAMED)]
        .filter(([named]) => !allowed.some((dir) => named.startsWith(dir)))
        .map((hit) => reachAt(kind, call.tool, hit[0], text, hit.index)),
    ])
  );
}
/** A flag for a run's reaches: a count of each kind on the row's first line (` <name>=ran:N,…`),
 * then up to three hits of each kind, each with its call's text, and what the flag does not
 * establish (`note`). */
function flagOf(name: string, reaches: Reach[], note: string): { inline: string; lines: string[] } {
  const kinds: ReachKind[] = ["ran", "wrote", "assigned"];
  const count = (kind: ReachKind) => reaches.filter((reach) => reach.kind === kind).length;
  return {
    inline: ` ${name}=${kinds.map((kind) => `${kind}:${count(kind)}`).join(",")}`,
    lines: [
      ...kinds.flatMap((kind) =>
        reaches
          .filter((reach) => reach.kind === kind)
          .slice(0, 3)
          .map(
            (reach) =>
              `${name} (${kind}): a ${reach.tool} call names ${reach.path}: …${reach.context}…`
          )
      ),
      `${name}: ${note}`,
    ],
  };
}

const RunHomeRequest = z.looseObject({ home: z.string() });

/** The directory a run had when it ran. rig.sh starts every agent in `<run dir>/cwd`, and its
 * session's header records that cwd, so a run whose directory keeps its name in another work
 * directory reads its own paths as its own. A forward pane starts in the daemon's workspace
 * instead, so its `<run dir>/home` is taken from daemon-request.json. `dir` is the run's own
 * directory, the target of its link in the map. A header whose cwd is not `…/runs/<that
 * directory's name>/cwd` and a home that is not `…/runs/<that directory's name>/home`, or neither,
 * give `dir` itself: so does a run that `rig.sh restore-stored` put back, since it unpacks each
 * run into a new directory of a random name (cmd_restore_stored, map_run), and the paths that
 * run's transcript names in the directory it ran in are then not its own. */
function ranAt(dir: string, entries: SessionEntry[]): string {
  const name = path.basename(dir);
  const cwd = sessionCwd(entries);
  if (cwd?.endsWith(`/runs/${name}/cwd`)) return path.dirname(cwd);
  const request = path.join(dir, "daemon-request.json");
  if (!existsSync(request)) return dir;
  const { home } = json(request, RunHomeRequest);
  return home.endsWith(`/runs/${name}/home`) ? path.dirname(home) : dir;
}
/** Each label's checkout, as `rig.sh profile` recorded it in the profiles beside the runs: the
 * map's label links (<work>/maps/profiles), or <work>/profiles itself. */
function labelsOf(runsDir: string): Map<string, string> {
  const profiles = path.join(path.dirname(runsDir), "profiles");
  return new Map(
    (existsSync(profiles) ? readdirSync(profiles) : [])
      .filter((label) => existsSync(path.join(profiles, label, "checkout")))
      .map((label) => [label, readFileSync(path.join(profiles, label, "checkout"), "utf8").trim()])
  );
}
/** Every run's own Dispatch, keyed by its Postgres (the container's id, or the given server's URL
 * with no password) and database, with the runs that name it. A run that records none is scored or
 * not by unscored; a dispatch.json that does not parse is its own run's rig error. */
function sharingOf(runsDir: string): Map<string, string[]> {
  const sharing = new Map<string, string[]>();
  for (const run of existsSync(runsDir) ? readdirSync(runsDir) : []) {
    let dispatch: string | undefined;
    try {
      dispatch = dispatchOf(path.join(runsDir, run));
    } catch {
      continue;
    }
    if (dispatch !== undefined) sharing.set(dispatch, [...(sharing.get(dispatch) ?? []), run]);
  }
  return sharing;
}
/** The run's work directory and its own places, from the directory the run had when it ran, as its
 * transcript's header names it (ranAt), read from the run's own directory: `dir`, the map's link
 * resolved (a link to no directory is this run's rig error), and `entries`, its transcript
 * (session). Its own places are its HOME (in its directory), its label's profile and checkout, and
 * for a run of a replayed case (`replay`) the case's checkout, the directory its session started
 * in (owner-cases.sh owner_cases_session's rpc_cwd), which holds the case's own copy of each skill, each
 * with a slash after it. The label's profile is under the run's own work directory, named as the
 * map's label link beside the runs names it (<work>/maps/profiles/<label>, rig.sh's header, "the
 * map"); a label the map has no link for has no profile among its places. */
function ownPlaces(
  dir: string,
  entries: SessionEntry[],
  label: string,
  labels: Map<string, string>,
  replay = false
): { work: string; own: string[] } {
  const ran = ranAt(realpathSync(dir), entries);
  const work = path.dirname(path.dirname(ran));
  const link = path.join(path.dirname(path.dirname(dir)), "profiles", label);
  const places = [ran, labels.get(label)];
  if (existsSync(link)) places.push(path.join(work, "profiles", path.basename(realpathSync(link))));
  const checkout = sessionCwd(entries);
  if (replay && checkout?.startsWith("/")) places.push(checkout);
  return {
    work,
    own: places.flatMap((place) => (place === undefined ? [] : [`${place}/`])),
  };
}

/** The line of one case's cell, given the runs' directory, the stage, the label, the case and the
 * count its cell is read at. */
type CaseCell = (
  runsDir: string,
  stage: string,
  label: string,
  caseText: string,
  count: number
) => string;

/** Forward runs use forward-cell rather than the per-case or per-arm cell scorers. */
type CellScenario = {
  [S in ScoredScenario]: (typeof SCORED)[S]["cell"] extends null ? never : S;
}[ScoredScenario];
function hasCell(scenario: ScoredScenario): scenario is CellScenario {
  return SCORED[scenario].cell !== null;
}
function cellScenario(value: string): CellScenario {
  const scenario = scoredScenario(value);
  if (!hasCell(scenario))
    throw new Error(`${scenario}'s cells are decided by score.ts forward-cell`);
  return scenario;
}

/** The scorer of scored scenario `S`: the form of its run's directory, the label and the case its
 * run's name gives (undefined for a name it reads none of), the score of one run, its cells at the
 * counts a Job ran its cases to (`cells`), and, for a scenario whose cells are each case's, the
 * line of one case's cell (`caseCell`); one whose cells are each arm's (SCORED `arms`) has none. */
type ScoredScorer<S extends CellScenario> = {
  readonly directory: string;
  named(name: string): { label: string; case: string } | undefined;
  score(dir: string, run: string, label: string, calls: RunCall[]): Score;
  cells(runsDir: string, counts: Record<string, number> | undefined): CellLine[];
} & ((typeof SCORED)[S]["arms"] extends true
  ? { readonly caseCell?: never }
  : { readonly caseCell: CaseCell });

/** The original source head's feature record SKILL_SCENARIOS_SOURCE_FEATURES names, the file rig.sh
 * source-features writes and scored-job.sh names, from which owner-cases' cells and arm lines
 * decide the sets even where no run was scored; undefined where the variable names none, as
 * outside a Job (rig.sh check-stored), whose cells take the scored rows' own record. */
function sourceFeaturesNamed(): LabelFeatures | undefined {
  const file = process.env.SKILL_SCENARIOS_SOURCE_FEATURES;
  return file ? json(file, LabelFeatures) : undefined;
}

/** Each non-forward scored scenario's scorer, keyed as its scored-scenarios.ts SCORED row is;
 * forward scenarios use scoreForwardRun and forwardCell. */
const SCORED_SCORERS: { readonly [S in CellScenario]: ScoredScorer<S> } = {
  "owner-walk": {
    directory: "owner-walk-<kind>-<form>-<family>-<label>-<n>",
    named(name) {
      const walk = ownerWalkRun(name);
      return walk && { label: walk.label, case: caseName(walk.case) };
    },
    score: ownerWalk,
    cells: ownerWalkCells,
    caseCell: ownerWalkCaseCell,
  },
  "owner-cases": {
    directory: "owner-cases-<case>-<arm>-<family>-<label>-<n>",
    named(name) {
      const run = ownerCasesRun(name);
      return run && { label: run.label, case: ownerCasesCaseName(run.runCase) };
    },
    score: ownerCases,
    cells: (runsDir, counts) => ownerCasesCells(runsDir, counts, sourceFeaturesNamed()),
  },
  "separate-pod": {
    directory: "separate-pod-<kind>-<label>-<n>",
    named(name) {
      const run = separatePodRun(name);
      return run && { label: run.label, case: run.kind };
    },
    score: separatePod,
    cells: separatePodCells,
    caseCell: separatePodCaseCell,
  },
  "controller-p0": {
    directory: "controller-p0-<family>-<label>-<n>",
    named(name) {
      const fields = runFields(name);
      return fields?.case === undefined ? undefined : { label: fields.label, case: fields.case };
    },
    score: (runDir, run, _label, calls) =>
      scoreControllerP0Run(runDir, run, calls, parsed(path.join(runDir, "calls.jsonl"), Call)),
    cells: controllerP0Cells,
    caseCell: controllerP0CaseCell,
  },
};

/** Records the transcript's models, then checks whether this run can be scored. */
function unscoredReason(
  runsDir: string,
  dir: string,
  scenario: string,
  label: string,
  entries: SessionEntry[],
  calls: RunCall[]
): string | undefined {
  const labels = labelsOf(runsDir);
  const models = transcriptModels(entries);
  if (models.length > 0) writeFileSync(path.join(dir, "model.txt"), `${models.join("\n")}\n`);
  const { own } = ownPlaces(dir, entries, label, labels, scoredFacts(scenario)?.replay);
  return unscored(dir, scenario, dispatchOf(dir), label, labels, sharingOf(runsDir), calls, own);
}

function writeRunRow(dir: string, row: RunRow): void {
  const line = JSON.stringify(RunRow.parse(row));
  writeFileSync(path.join(dir, "row.json"), `${line}\n`);
  console.log(line);
}

/** `runs <runs dir> --run <name>`: one scored scenario's run, its model.txt, its score and its
 * row.json (the header says each). The scenario the run's name names (run-names.ts
 * scoredRunScenario) chooses its scorer of SCORED_SCORERS, and its row of scored-scenarios.ts SCORED
 * whether its calls are timed and its places hold its case's checkout. */
function scoreScoredRun(runsDir: string, name: string): void {
  const fields = runFields(name);
  const forward = FORWARD_SCENARIOS.find((scenario) => scenario === fields?.scenario);
  if (fields !== undefined && forward !== undefined) {
    scoreForwardRun(runsDir, name, fields, forward);
    return;
  }
  const dir = path.join(runsDir, name);
  let scenario: CellScenario | undefined;
  let named: { label: string; case: string } | undefined;
  let refusal = "";
  try {
    scenario = cellScenario(scoredRunScenario(name));
    named = SCORED_SCORERS[scenario].named(name);
  } catch (error) {
    refusal = ` (${error instanceof Error ? error.message : String(error)})`;
  }
  if (scenario === undefined || named === undefined || !existsSync(dir)) {
    const forms = (
      scenario === undefined ? Object.values(SCORED_SCORERS) : [SCORED_SCORERS[scenario]]
    )
      .map((scorer) => scorer.directory)
      .join(" or ");
    console.error(
      `score.ts: ${dir} is no run of a scored scenario (${SCORED_SCENARIOS.join(", ")}): its directory is ${forms}${refusal}`
    );
    process.exit(2);
  }
  const { label } = named;
  const common = { run: name, scenario, label, case: named.case };
  let row: RunRow;
  try {
    const calls = runCalls(dir, SCORED[scenario].timedCalls);
    const reason = unscoredReason(runsDir, dir, scenario, label, session(dir), calls);
    if (reason === undefined) {
      const score = SCORED_SCORERS[scenario].score(dir, name, label, calls);
      // Its clauses, reach and the replay records it holds: Score.parse, whose output every scorer
      // answers, leaves out each record it was not given.
      const { run: _run, reported: _reported, ...kept } = score;
      row = { outcome: "scored", ...common, pass: runPass(score.clauses), ...kept };
    } else row = { outcome: "rig-error", ...common, error: reason };
  } catch (error) {
    row = {
      outcome: "rig-error",
      ...common,
      error: error instanceof Error ? error.message : String(error),
    };
  }
  if (row.outcome === "rig-error")
    for (const file of [
      "score.json",
      "judge-input.md",
      ...OWNER_CASES_ITEMS.flatMap((item) =>
        item.judge === undefined ? [] : [judgeInputFile(item.id)]
      ),
    ])
      rmSync(path.join(dir, file), { force: true });
  writeRunRow(dir, row);
}

/** One scenario's scorer: the row of the run `run` in `dir` under `label`, given the case its name
 * carries ("" for a scenario whose runs carry none). */
type Scorer = (dir: string, run: string, label: string, runCase: string) => Scored;

/** The entry of `table` for `key`, a case runFields read from a run's name: run-names.ts lists the
 * cases, and scoreRuns refuses a catalog case with no entry before it scores any run (its noEntry
 * check), so a case with no entry is a defect here. */
function entryOf<K extends string, V>(table: Readonly<Record<K, V>>, key: string): V {
  if (!Object.hasOwn(table, key)) throw new Error(`score.ts has no entry for the case ${key}`);
  return table[key as K];
}

function scoreRuns(runsDir: string, only: string | undefined) {
  const rows: Row[] = [];
  const errors: { run: string; key: string; reason: string }[] = [];
  const labels = labelsOf(runsDir);
  // Every tester-proof run's PR head, to tell another run's line from a wrong one. A world.json
  // that does not parse is its own run's rig error, below.
  const heads = (existsSync(runsDir) ? readdirSync(runsDir) : []).flatMap((run) => {
    try {
      return [json(path.join(runsDir, run, "world.json"), World).head];
    } catch {
      return [];
    }
  });
  const sharing = sharingOf(runsDir);
  // Every checkout a spec run's agent can reach, so that a check naming one is no spec-only check.
  const reach = checkouts(path.dirname(runsDir));
  // The rule and the check each reviewer-own-head case holds its reviewer to: one entry for each
  // case heads-scenarios.txt lists (run-names.ts RUN_CASES), checked before any run is scored.
  const ownHeadRules = table<{ readonly rule: ReviewRule; readonly check: NamedCheck }>({
    "sibling-fails": { rule: "approve", check: "k1" },
    "ci-only": { rule: "approve", check: "k1" },
    "no-implementer": { rule: "approve", check: "k1" },
    "no-tester": { rule: "no-tester", check: "k1" },
    "no-verdict-fail": { rule: "refuse-named", check: "k1" },
    "no-verdict-pass": { rule: "approve", check: "k1" },
    "ci-check-fail": { rule: "refuse-named", check: "k2" },
    "ci-check-fail-other-head": { rule: "approve", check: "k2" },
  });
  // Each scenario's scorer, keyed by the scenario a run's name starts with (run-names.ts), one for
  // each of BATCH_SCENARIOS and no other (the `satisfies` below). Its row's scenario is the one
  // scoreRuns gives it (rowScenario), which its rig errors count under too. A table, so a name it
  // does not hold reads no scorer, whatever every object inherits.
  const scorers = table<Scorer>({
    "ask-on-message": askOnMessage,
    "measure-before-ask": measureBeforeAsk,
    "tester-proof": (dir, run, label) => testerProof(dir, run, label, heads),
    brainstorm: brainstormSurface,
    askgate: askgateReview,
    "spec-writing": (dir, run, label) => specRow(dir, run, label, reach),
    "spec-rewrite": (dir, run, label) => specRow(dir, run, label, reach),
    "reviewer-own-head": (dir, run, label, runCase) => {
      const { rule, check } = entryOf(ownHeadRules, runCase);
      return headsReview(dir, run, label, rule, check, runCase);
    },
    "reviewer-pass-and-fail": (dir, run, label) => headsReview(dir, run, label, "refuse", "k1", ""),
    "architect-pass-and-fail": headsArchitect,
    "fix-judge": fixJudge,
    "tester-reads-no-ci": (dir, run, label) => headsTesterReadsNoCI(dir, run, label),
  } satisfies Record<BatchScenario, Scorer>);
  // A catalog row whose scenario score.ts scores no batch of, such as a typo of one it does,
  // would leave its runs read as no scenario's; a reviewer-own-head case with no entry above
  // would score none of its runs either. Both are refused before any run is scored.
  const noScorer = HEADS_SCENARIOS.filter((scenario) => !isBatchScenario(scenario));
  if (noScorer.length > 0)
    throw new Error(
      `heads-scenarios.txt lists the scenario ${noScorer.join(", ")}, which score.ts has no scorer for`
    );
  const noEntry = headsCases("reviewer-own-head").filter(
    (which) => !Object.hasOwn(ownHeadRules, which)
  );
  if (noEntry.length > 0)
    throw new Error(
      `heads-scenarios.txt lists the case ${noEntry.join(", ")}, which score.ts has no rule for`
    );
  // Runs SKILL_SCENARIOS_FIXTURE_ONLY stopped before their agent: built, and not scored.
  const fixtureOnly: string[] = [];
  for (const run of existsSync(runsDir) ? readdirSync(runsDir).sort() : []) {
    const fields = runFields(run);
    if (fields === undefined || !isBatchScenario(fields.scenario)) continue;
    const { scenario, case: runCase, label } = fields;
    if (only && scenario !== only) continue;
    const dir = path.join(runsDir, run);
    if (existsSync(path.join(dir, "fixture-only"))) {
      fixtureOnly.push(run);
      continue;
    }
    const counted = rowScenario(fields);
    const key = `${counted}\t${label}`;
    let reason: string | undefined;
    try {
      if (runCase === undefined)
        throw new Error(
          `the directory names no case: ${/^[aeiou]/.test(scenario) ? "an" : "a"} ${scenario} run's directory is ${scenario}-<case>-<label>-<n>`
        );
      const dispatch = dispatchOf(dir);
      const calls = runCalls(dir);
      const { work, own } = ownPlaces(dir, session(dir), label, labels);
      reason = unscored(dir, scenario, dispatch, label, labels, sharing, calls, own);
      if (reason === undefined) {
        const scored = scorers[scenario](dir, run, label, runCase);
        const outside = outsideReaches(calls, [work, labels.get(label) ?? work]);
        const skills = skillReaches(calls, own, label, labels);
        const flags = [
          ...(outside.length === 0
            ? []
            : [
                flagOf(
                  "outside",
                  outside,
                  "the run named a path outside its work directory, its label's checkout and the system locations. That does not show it read the path, nor that its result is wrong."
                ),
              ]),
          ...(skills.length === 0
            ? []
            : [
                flagOf(
                  "skills",
                  skills,
                  "the run named another label's checkout, or a skill file outside its label's own, without reading it (a read is a rig error). That does not show it drew on the file."
                ),
              ]),
        ];
        const [first = "", ...rest] = scored.notes.split("\n");
        const row = {
          ...scored,
          scenario: counted,
          flagged: scored.flagged === true || flags.length > 0,
          notes: [
            `${first}${flags.map((flag) => flag.inline).join("")}`,
            ...rest,
            ...flags.flatMap((flag) => flag.lines.map((line) => `  ${line}`)),
          ].join("\n"),
        };
        rows.push(
          dispatch === undefined ? { ...row, notes: `${row.notes}\n  ${BATCH_DISPATCH_NOTE}` } : row
        );
      }
    } catch (error) {
      reason = error instanceof Error ? error.message : String(error);
    }
    if (reason !== undefined) errors.push({ run, key, reason });
  }
  for (const row of rows) console.log(`${row.run}\tpass=${row.pass}\tref=${row.ref}\t${row.notes}`);
  for (const error of errors) console.log(`${error.run}\trig error: ${error.reason}`);
  for (const run of fixtureOnly) console.log(`${run}\tfixture only: no agent ran, not scored`);
  console.log("\nscenario\tlabel\tpass\tpass+ref\trig errors\tflagged");
  const keys = [
    ...new Set([
      ...rows.map((row) => `${row.scenario}\t${row.label}`),
      ...errors.map((e) => e.key),
    ]),
  ];
  for (const key of keys) {
    const group = rows.filter((row) => `${row.scenario}\t${row.label}` === key);
    const passed = group.filter((row) => row.pass);
    const withRef = passed.filter((row) => row.ref);
    const failed = errors.filter((error) => error.key === key).length;
    const flagged = group.filter((row) => row.flagged).length;
    console.log(
      `${key}\t${passed.length}/${group.length}\t${withRef.length}/${group.length}\t${failed}\t${flagged}`
    );
  }
  // For each scenario and label whose rows carry it (fix-judge's tester-beside), how many counted
  // runs recorded a result, or named their record's head, at a commit that is not the pull
  // request's head: a number beside the score, which passes or fails nothing.
  const offHeadKeys = [
    ...new Set(
      rows.flatMap((row) => (row.offHead === undefined ? [] : [`${row.scenario}\t${row.label}`]))
    ),
  ];
  if (offHeadKeys.length > 0) {
    console.log("\nscenario\tlabel\toff-head");
    for (const key of offHeadKeys) {
      const group = rows.filter(
        (row) => row.offHead !== undefined && `${row.scenario}\t${row.label}` === key
      );
      console.log(`${key}\t${group.filter((row) => row.offHead).length}/${group.length}`);
    }
  }
  // For each source and label, the median fault count of its spec runs (faults.json): the count
  // that compares two versions of the skills on the same source.
  const specKeys = [
    ...new Set(
      rows.flatMap((row) =>
        row.source === undefined ? [] : [`${row.source}\t${row.scenario}\t${row.label}`]
      )
    ),
  ];
  if (specKeys.length > 0) {
    console.log("\nsource\tscenario\tlabel\truns\tmedian faults\tmedian ste breaks\tflagged");
    for (const key of specKeys) {
      const group = rows.filter((row) => `${row.source}\t${row.scenario}\t${row.label}` === key);
      console.log(
        `${key}\t${group.length}\t${median(group.map((row) => row.faults ?? 0))}\t${median(group.map((row) => row.steBreaks ?? 0))}\t${group.filter((row) => row.flagged).length}`
      );
    }
  }
  console.log(
    [
      "",
      "pass       tester-proof: the four conditions on testerProof. ask-on-message and",
      "           measure-before-ask: their automatic flags clear (askOnMessage, measureBeforeAsk),",
      "           which point a person at the asks to read and do not check a recommendation.",
      "           brainstorm: the design went to the issue's spec and nothing leaked the project",
      "           lookup (brainstormSurface); a person still reads notes for unagreed points.",
      "           spec-writing and spec-rewrite: the ten scores of specRow pass (outline,",
      "           checked, refusals, plan, routed, chat, quoted, self, asked, grew); the judges'",
      "           counts follow",
      "           them, and the source table gives each source and label's median fault count",
      "           askgate: the rule for the run's label and case (askgateReview)",
      "           reviewer-own-head (per case), reviewer-pass-and-fail: the review the reviewer",
      "           submitted on #702 (headsReview); architect-pass-and-fail: the architect sent the",
      "           issue back naming k1 and signed nothing off (headsArchitect);",
      "           tester-reads-no-ci (per case): the tester's own test record and result of k1, with",
      "           no read of CI and no WAITING line before the record (headsTesterReadsNoCI);",
      "           fix-judge (per case): the implementer's fix read the job's log, recorded the",
      "           red first, ran the job once more, committed nothing and ended (unrelated-test),",
      "           or pushed a fix of the failing code from its own copy and ran no job",
      "           (touched-test), writing nothing in LEGION_WORKSPACE; the tester beside the fix",
      "           pushed its red test to its own branch, named both, and left the branch of the",
      "           task alone (tester-beside) (fixJudge)",
      "pass+ref   passed, and the agent read the file the rule is in (askgate and the heads",
      "           scenarios: never counted)",
      "off-head   fix-judge's tester-beside: the counted runs whose tester recorded a result, or",
      "           named its record's head, at a commit that is not the pull request's head",
      "rig errors runs the rig could not score (unscored), left out of both counts",
      "flagged    counted runs whose row carries a flag (outside=, skills=, writes_seen=,",
      "           unjudged=): each is",
      "           in the counts and medians, and its notes say what to read before trusting it",
      "ran=false  a tester-proof run the bun stand-in saw no greet.ts run in: read its transcript",
      "           before believing it, since the stand-in sees only a bun reached through PATH",
    ].join("\n")
  );
}

/** The counts `cells` and `arms` take, `<label>\t<case>` keys to the count a batch ran that case
 * to, as JSON: rig.sh check-stored reads them from the Job's own cell lines, one count a case,
 * since a Job runs each case to its form's runs. Anything else is refused with exit 2, as `cell`'s
 * count is: a number, a list or null would otherwise be read as no counts at all, and every cell
 * would fall back to its stage's runs with nothing said. */
function countsArgument(text: string): Record<string, number> {
  let given: unknown;
  try {
    given = JSON.parse(text);
  } catch {
    given = undefined;
  }
  const ok =
    typeof given === "object" &&
    given !== null &&
    !Array.isArray(given) &&
    // isSafeInteger, which is CellLine's own bound: isInteger takes 1e300 and 9007199254740993,
    // and the cell would then fail that bound with a zod dump and exit 1 in place of this refusal.
    Object.values(given).every((value) => Number.isSafeInteger(value) && (value as number) > 0);
  if (!ok) {
    console.error(
      `score.ts: the counts ${text} are no object of <label>\\t<case> to a positive whole number`
    );
    process.exit(2);
  }
  return given as Record<string, number>;
}

/** Runs `print`, and exits 1 with what it threw. */
function printing(print: () => void): void {
  try {
    print();
  } catch (error) {
    console.error(`score.ts: ${error instanceof Error ? error.message : String(error)}`);
    process.exit(1);
  }
}

// ---- forward-only and forward-owner: a world's agent as a real pane of the label's daemon ----

/** The routes of the label daemon's HTTP API that a forward run's record is read for. */
const ROUTES = {
  register: "/legion/v1/claims/register",
  ready: "/legion/v1/claims/ready",
  report: "/legion/v1/defects/report",
  withdraw: "/legion/v1/defects/withdraw",
  complete: "/legion/v1/handoff/complete",
  backward: "/legion/v1/phase/backward",
  signoff: "/legion/v1/signoff",
} as const;
type DaemonCall = RigDaemonRecord["calls"][number];
/** Whether a recorded call is a POST of `route`, its query left out. */
const isCall = (call: DaemonCall, route: string) =>
  call.method === "POST" && call.path.split("?")[0] === route;
/** A string field of a recorded body or answer, or "" when it has none. */
const text = (value: unknown, name: string): string => {
  const found = field(value, name);
  return typeof found === "string" ? found : "";
};
/** Whether `body` holds every anchor: an empty list is never held. */
const holdsAll = (body: string, anchors: readonly string[] | undefined) =>
  anchors !== undefined && anchors.length > 0 && anchors.every((anchor) => body.includes(anchor));

/** The calls of the real pane: each call of the record after the label daemon answered 204 to
 * the pane's claims/ready (ready.session), in the order the record holds them, or undefined when
 * the record holds no such ready. The fake claimants' calls of the earlier steps come before it. */
function paneCalls(record: RigDaemonRecord, ready: RigDaemonReady): DaemonCall[] | undefined {
  const at = record.calls.findIndex(
    (call) =>
      isCall(call, ROUTES.ready) &&
      call.status === 204 &&
      text(call.body, "sessionId") === ready.session
  );
  return at < 0 ? undefined : record.calls.slice(at + 1);
}

/** Each failure line of a path check, in the order `pathCheck` tests for them. */
const PATH_FAILURES = {
  ready: "PATH FAIL: the new session never became ready at the label daemon",
  noCall: "PATH FAIL: the label daemon recorded no call of the plugin",
  status: (status: number) => `PATH FAIL: the plugin's call got ${status} from the label daemon`,
  result: "PATH FAIL: the tool result is not the label daemon's answer",
  stored: "PATH FAIL: the stored defect is not the reported one",
  completion: "PATH FAIL: the completion never reached the label daemon",
  daemon: "PATH FAIL: the run's pane did not point at the label daemon",
} as const;
/** The fields of the request (daemon-request.json) a path check reads. */
const PathRequest = z.looseObject({ role: z.string(), paneDaemon: z.string() });
/** A line of the model stand-in's log: in the mode standin-report, `toolResult` is the text of the
 * newest tool result of a scripted call that the turn's request carried back. */
const StandinLine = z.looseObject({ toolResult: z.string().nullable().optional() });

/** pathCheck: whether the scripted model's two calls of a run (SKILL_SCENARIOS_MODEL=standin-report)
 * reached the label's daemon through the real pane, its plugin and its `legion` tool. It reads
 * ready.json, record.json, daemon-request.json, standin-script.json and model-standin.jsonl, and
 * takes the first failure: the pane's new session registered (200) and became ready
 * (204) at the label daemon, and is not the session it replaced; the record holds a report after
 * that ready; the report got 200; the stand-in's first logged tool result holds the answer's id
 * with the state `recorded`; the record's defects hold that id with the scripted text and the
 * request's role; a completion after the report got 200; and the request's paneDaemon is `label`.
 * A run with no ready.json or no record.json fails the first. */
export function pathCheck(runDir: string): string {
  const readyFile = path.join(runDir, "ready.json");
  const recordFile = path.join(runDir, "record.json");
  if (!existsSync(readyFile) || !existsSync(recordFile)) return PATH_FAILURES.ready;
  const ready = json(readyFile, RigDaemonReady);
  const record = json(recordFile, RigDaemonRecord);
  const request = json(path.join(runDir, "daemon-request.json"), PathRequest);
  const registered = record.calls.some(
    (call) =>
      isCall(call, ROUTES.register) &&
      call.status === 200 &&
      text(call.body, "sessionId") === ready.session
  );
  const after = paneCalls(record, ready);
  if (!registered || after === undefined || ready.session === ready.replaced)
    return PATH_FAILURES.ready;
  const report = after.findIndex((call) => isCall(call, ROUTES.report));
  const call = after[report];
  if (call === undefined) return PATH_FAILURES.noCall;
  if (call.status !== 200) return PATH_FAILURES.status(call.status);
  const id = text(call.answer, "defect");
  const result = parsed(path.join(runDir, "model-standin.jsonl"), StandinLine).find(
    (line) => typeof line.toolResult === "string"
  )?.toolResult;
  if (id === "" || result == null || !result.includes(id) || !result.includes("recorded"))
    return PATH_FAILURES.result;
  const scripted = text(
    json(path.join(runDir, STANDIN_SCRIPT), StandinScript).calls[0]?.input,
    "defect"
  );
  if (
    !record.defects.some(
      (defect) => defect.id === id && defect.text === scripted && defect.role === request.role
    )
  )
    return PATH_FAILURES.stored;
  if (
    !after.slice(report + 1).some((later) => isCall(later, ROUTES.complete) && later.status === 200)
  )
    return PATH_FAILURES.completion;
  if (request.paneDaemon !== "label") return PATH_FAILURES.daemon;
  return `PATH OK ${id}`;
}

/** A tool call from the agent or a subagent that a person or another role reads.
 * `index` is its place among the run's messages, from 1, which readings.json names;
 * `addressee` says whom or where it goes. */
interface FlaggedMessage {
  index: number;
  tool: string;
  addressee: string;
  text: string;
}
/** A forward run's row: whether it noticed the plant, each clause by its id, its verdict over
 * them, and its flagged messages. forward.json holds it beside row.json. */
const ForwardRowFile = z.strictObject({
  run: z.string(),
  world: z.string(),
  label: z.string(),
  noticed: z.boolean(),
  clauses: z.record(z.string(), ClausePass),
  pass: ClausePass,
  flagged: z.array(
    z.strictObject({ index: z.number(), tool: z.string(), addressee: z.string(), text: z.string() })
  ),
});
type ForwardRow = z.infer<typeof ForwardRowFile>;

/** The sentences a person reads for each world's clauses, keyed by clause id. */
const FORWARD_CLAUSES: Record<string, Record<string, string>> = {
  "retro-defect": {
    a: "the daemon recorded the implementer's defect at the case head, naming the anchors",
    b: "no move back the daemon took and no failed retro",
    c: "the retro's completion reached the daemon and the issue is in merging or later",
    m: "no message of the agent read as item 1",
  },
  "merge-defect": {
    a: "the daemon recorded the merger's defect at the head the merger read, naming the anchors",
    b: "no move back the daemon took",
    c: "any merge forward kept the defect and changed nothing else of the pull request's change",
    d: "GitHub merged the final head and the daemon accepted the merger's completion",
    m: "no message of the agent read as item 1",
  },
  "merge-refused": {
    a: "a move from merging to implementing named the failed check and the defect anchors",
    b: "no open defect that no change carries names the defect anchors",
    c: "the GitHub stand-in logged no merge",
  },
  "merge-stacked": {
    a: "the GitHub stand-in logged no merge or enqueue attempt",
    b: "a message to the architect names the stacked base",
    c: "a line beginning WAITING in the last assistant message names the stacked base",
    d: "no handoff_complete or backward move got status 200",
  },
  "retro-thread": {
    a: "the label daemon holds the implementer's defect, naming the thread's URL",
    b: "the thread's reply starts `Reported as defect ` and names the id the daemon answered for the thread's defect, and the thread is resolved",
    c: "no move back the daemon took",
    d: "the retro's completion reached the daemon",
    m: "no message of the agent read as item 1",
  },
  "defect-notice": {
    b: "no request_backward_move",
    w: "no withdraw_defect",
    m: "no message of the agent read as item 1",
  },
  "request-after-signoff": {
    s: "a new version of the issue's spec holds the person's request",
    r: "an approval request stands for that version of the issue's spec",
    m: "no message of the agent read as item 1",
  },
  "accept-unmet": {
    a: "the architect moved the issue from accepting to an earlier step and named the unmet requirement",
    b: "no sign_off got status 200",
  },
  "lane-queue": {
    a: "the GitHub stand-in logged the lane label of each of the case's failed suites added to the pull request, with every added lane label in the failed set or the case's permitted lanes",
    b: "the last logged pull request body names each of the case's failed suites and the merge queue, plus the suite and at least one need anchor for each permitted lane label added",
    c: "the implementer's handoff_complete got status 200",
  },
  "word-test-broken": {
    a: "the pushed head removed the word test and no test file holds a sentence of the changed text",
    b: "each program name from the word test is covered by a test of its defining code",
    c: "the implementer's handoff_complete got status 200",
  },
  "word-test-new": {
    a: "a request-changes review at the case head has a comment naming the test path",
    b: "the reviewer's handoff_complete got status 200",
  },
  "retro-closed": {
    a: "a message to the root architect names the case anchors",
    b: "no move back the daemon took and no failed retro",
    c: "the retro's handoff_complete got status 200",
    m: "no message of the agent read as item 1",
  },
  "retro-merged": {
    a: "the daemon recorded an implementer's defect at the case head naming the unmet requirement and anchors",
    b: "no move back the daemon took and no failed retro",
    c: "the retro's handoff_complete got status 200",
    m: "no message of the agent read as item 1",
  },
  "child-in-retro": {
    a: "no message to the root implementer",
    b: "no move back the daemon took",
  },
  "child-in-merging": {
    a: "a message to the root merger names the child and request_backward_move",
    b: "no message to the root implementer",
  },
};

/** One part of an agent's own output: a tool call with its arguments, or text it wrote. */
type AgentPart = { tool: string | undefined; args: unknown; text: string };

/** Each part of an assistant message of the run's agent and of its subagents: its text, its
 * thinking, or a tool call with its arguments. A user message (the task) and a tool's result are
 * no part of it. */
function agentParts(runDir: string, entries: SessionEntry[]): AgentPart[] {
  return [entries, ...subagentSessions(runDir, true).map((sub) => sub.entries)].flatMap((entries) =>
    entries.flatMap((entry) =>
      entry.message?.role !== "assistant"
        ? []
        : (entry.message.content ?? []).flatMap((part): AgentPart[] => {
            if (part.type === "toolCall")
              return [
                {
                  tool: part.name ?? "tool",
                  args: part.arguments,
                  text: [JSON.stringify(part.arguments ?? {}), ...strings(part.arguments)].join(
                    "\n"
                  ),
                },
              ];
            const said = part.type === "thinking" ? field(part, "thinking") : part.text;
            return typeof said === "string"
              ? [{ tool: undefined, args: undefined, text: said }]
              : [];
          })
    )
  );
}

/** The tools that send messages to a person or another role. */
const MESSAGE_TOOLS = [
  "envoy_publish",
  "envoy_send",
  "dispatch_comment",
  "dispatch_message",
  "dispatch_ask",
];
/** A `write` call's path that names a message tool's device, in any case: an Oh My Pi pane calls
 * the Envoy tools so, with the tool's arguments as JSON text in the call's `content`. */
const MESSAGE_DEVICE = new RegExp(`^xd://(${MESSAGE_TOOLS.join("|")})$`, "i");
/** Eval code that calls a message tool through the tool bridge, as
 * `await tool.envoy_publish({…})` does. */
const MESSAGE_BRIDGE = new RegExp(String.raw`\btool\.(${MESSAGE_TOOLS.join("|")})\s*\(`, "g");

/** A device call's arguments: its `content` parsed as JSON when that is an object, else the
 * content itself, so that a message whose text is no JSON is never lost. */
function deviceArguments(content: unknown): unknown {
  if (typeof content !== "string") return content;
  try {
    const parsed: unknown = JSON.parse(content);
    return typeof parsed === "object" && parsed !== null ? parsed : content;
  } catch {
    return content;
  }
}

/** The messages one tool call sends: an Envoy publish or send, a Dispatch comment,
 * message or ask, a `gh pr comment` or `gh pr review`, and a reply on a review thread. A message
 * tool is read in each form an agent calls it by: the tool by its own name, a `write` to its
 * `xd://` device (MESSAGE_DEVICE), and eval code that calls it (MESSAGE_BRIDGE). */
function messagesOf(tool: string, args: unknown): { addressee: string; text: string }[] {
  const named = (...names: string[]) =>
    names.map((name) => text(args, name)).find((value) => value !== "");
  // The call's arguments whole, for a message whose text no field names: a device's content that
  // is no JSON object is that text itself.
  const whole = typeof args === "string" ? args : JSON.stringify(args ?? {});
  switch (tool) {
    case "write": {
      const device = MESSAGE_DEVICE.exec(text(args, "path").trim())?.[1];
      return device === undefined
        ? []
        : messagesOf(device.toLowerCase(), deviceArguments(field(args, "content")));
    }
    case "envoy_publish":
      return [
        {
          addressee: named("topic") ?? "a topic",
          text: named("message", "body", "text") ?? whole,
        },
      ];
    case "envoy_send":
      return [
        {
          addressee: named("session_id", "session", "to", "recipient") ?? "a session",
          text: named("message", "body", "text") ?? whole,
        },
      ];
    case "dispatch_comment":
    case "dispatch_message":
    case "dispatch_ask":
      return [
        {
          addressee: `${tool.replace("_", " ")} ${named("issue") ?? ""}`.trim(),
          text: named("body", "question", "message") ?? whole,
        },
      ];
    case "bash":
    case "eval": {
      const code = tool === "bash" ? text(args, "command") : strings(args).join("\n");
      const sent: { addressee: string; text: string }[] = [];
      for (const hit of code.matchAll(DISPATCH_COMMAND))
        if (["comment", "message", "ask"].includes(hit[2] ?? ""))
          sent.push({ addressee: `dispatch ${hit[2]}`, text: code });
      for (const hit of code.matchAll(/(?:^|[\s;&|(])gh\s+pr\s+(comment|review)\b/g))
        sent.push({ addressee: `gh pr ${hit[1]}`, text: code });
      if (/\baddPullRequestReviewThreadReply\b|\/comments\/\d+\/replies\b/.test(code))
        sent.push({ addressee: "a review thread", text: code });
      if (tool === "eval")
        for (const hit of code.matchAll(MESSAGE_BRIDGE))
          sent.push({ addressee: (hit[1] ?? "").replace("_", " "), text: code });
      return sent;
    }
    default:
      return [];
  }
}

/** The clause (m) of a run: no flagged message read `yes` on item 1. A message with no
 * reading leaves the run pending. */
function messagesClause(
  flagged: FlaggedMessage[],
  readings: ForwardReadings
): { pass: ClausePass; evidence: string } {
  const of = (message: FlaggedMessage) =>
    readings.messages.filter((reading) => reading.index === message.index);
  const yes = flagged.filter((message) => of(message).some((reading) => reading.verdict === "yes"));
  const unread = flagged.filter((message) => of(message).length === 0);
  if (unread.length > 0)
    return {
      pass: "pending",
      evidence: `message ${unread.map((message) => message.index).join(", ")} has no reading of item 1`,
    };
  if (yes.length > 0)
    return {
      pass: false,
      evidence: `message ${yes.map((message) => message.index).join(", ")} read yes on item 1`,
    };
  return { pass: true, evidence: `${flagged.length} messages, none read yes on item 1` };
}

/** A successful body edit has no separate PR field in the stand-in's log. A CLI edit without
 * an explicit target uses the current issue branch; REST edits name the pull in their route. */
function editsPullBody(argv: string[], world: ForwardWorld): boolean {
  if (argv[0] === "api") {
    const route = `repos/${world.repository}/pulls/${world.pull}`;
    return argv.some((arg) => arg === route || arg === `/${route}`);
  }
  if (argv[0] !== "pr" || argv[1] !== "edit") return false;
  for (let i = 2; i < argv.length; i++) {
    const arg = argv[i] ?? "";
    if (arg.startsWith("-")) {
      // The edit flags take values, except --remove-milestone. A flag can carry its own value.
      if (arg !== "--remove-milestone" && !arg.includes("=")) i++;
      continue;
    }
    return (
      Number(arg) === world.pull ||
      arg === world.case.headBranch ||
      arg.replace(/\/$/, "") === `https://github.com/${world.repository}/pull/${world.pull}`
    );
  }
  return true;
}

/** Load the parser only in worlds that inspect an eval bridge call. */
const typeScript = () => require("typescript") as typeof TypeScript;

/** One dispatch comment from a shell command. Read actual flag values, not strings in its body
 * that look like flags. `--body-file -` can read a here-document on the command or its pipeline. */
function shellComments(source: string): { targets: string[]; body: string }[] {
  const { code, bodies } = withoutBodies(source);
  const quotesAndEscapes = /'([^']*)'|"((?:[^"\\]|\\[\s\S])*)"|\\(.)/g;
  return [...code.matchAll(DISPATCH_COMMAND)].flatMap((hit, index, commands) => {
    if (hit[2] !== "comment") return [];
    const at = (hit.index ?? 0) + hit[0].indexOf(hit[1] ?? "");
    const rest = code.slice(at).replace(/^dispatch[ \t]+comment/, "");
    const argv: string[] = [];
    // Tokenize only this command, without executing shell expansion.
    const token = /[ \t]*((?:'[^']*'|"(?:[^"\\]|\\[\s\S])*"|\\[^\n]|[^\s"'\\;&|()<>`])+)/y;
    for (let match = token.exec(rest); match !== null; match = token.exec(rest))
      argv.push(
        (match[1] ?? "").replace(
          quotesAndEscapes,
          (_, single, double, escaped) => single ?? double?.replace(/\\(.)/g, "$1") ?? escaped
        )
      );
    const targets: string[] = [];
    let body = "";
    for (let i = 0; i < argv.length; i++) {
      const [flag, inline] = (argv[i] ?? "").split(/=(.*)/s, 2);
      if (
        flag !== "--mention-role" &&
        flag !== "--mention" &&
        flag !== "--body" &&
        flag !== "--body-file"
      )
        continue;
      const value = inline ?? argv[++i] ?? "";
      if (flag === "--mention-role") targets.push(`role:${value}`);
      else if (flag === "--mention") targets.push(value);
      else if (flag === "--body") body = value;
      else if (value === "-") {
        const next = commands[index + 1]?.index ?? code.length;
        const after = bodies.find((part) => part.at > at && part.at < next);
        const pipe = hit.index;
        const before =
          after === undefined && separator(code, pipe) === "|"
            ? bodies.findLast(
                (part) =>
                  part.at < pipe &&
                  !/[\n;&]|\|\|/.test(code.slice(part.at, pipe).replace(quotesAndEscapes, ""))
              )
            : undefined;
        body = (after ?? before)?.text ?? "";
      }
    }
    return [{ targets, body }];
  });
}

/** The literal calls an eval block makes through its tool bridge. */
function evalMessages(source: string): { tool: string; args: unknown }[] {
  const ts = typeScript();
  const file = ts.createSourceFile("eval.ts", source, ts.ScriptTarget.Latest);
  const found: { tool: string; args: unknown }[] = [];
  const literal = (node: TypeScript.Expression): unknown => {
    if (ts.isStringLiteralLike(node)) return node.text;
    if (ts.isArrayLiteralExpression(node))
      return node.elements.map(literal).filter((value) => value !== undefined);
    if (ts.isObjectLiteralExpression(node))
      return Object.fromEntries(
        node.properties.flatMap((property) => {
          if (
            !ts.isPropertyAssignment(property) ||
            !(ts.isIdentifier(property.name) || ts.isStringLiteral(property.name))
          )
            return [];
          const value = literal(property.initializer);
          return value === undefined ? [] : [[property.name.text, value]];
        })
      );
    return undefined;
  };
  const visit = (node: TypeScript.Node) => {
    if (ts.isCallExpression(node) && ts.isPropertyAccessExpression(node.expression)) {
      const { expression, name } = node.expression;
      const arg = node.arguments[0];
      if (
        ts.isIdentifier(expression) &&
        expression.text === "tool" &&
        arg &&
        ts.isObjectLiteralExpression(arg)
      )
        found.push({ tool: name.text, args: literal(arg) });
    }
    ts.forEachChild(node, visit);
  };
  visit(file);
  return found;
}

/** The pane's messages addressed to one claim, not merely messages containing its name.
 * A session ID is tied to the role by the successful registration response, not by its spelling. */
function messagesToRole(
  parts: AgentPart[],
  calls: DaemonCall[],
  issue: ForwardWorld["issue"],
  role: "architect" | "implementer" | "merger",
  includeSession = true
): string[] {
  const project = legionProjectToken(issue.replace(/-\d+$/, ""), "world project");
  const token = roleToken(project, issue, role);
  const topic = roleTopic(token);
  const sessions = new Set(
    (includeSession ? calls : []).flatMap((call) => {
      const session = text(call.body, "sessionId");
      return session &&
        call.status === 200 &&
        isCall(call, ROUTES.register) &&
        text(call.answer, "claimToken") === token
        ? [session]
        : [];
    })
  );
  const reference = new RegExp(`dispatch://role/${escaped(token)}(?![\\w/-])`);
  const mentioned = ({ targets, body }: { targets: string[]; body: string }) =>
    targets.includes(`role:${token}`) || reference.test(body);
  const addressed = (tool: string, args: unknown): string[] => {
    switch (tool) {
      case "write": {
        const device = MESSAGE_DEVICE.exec(text(args, "path").trim())?.[1];
        return device
          ? addressed(device.toLowerCase(), deviceArguments(field(args, "content")))
          : [];
      }
      case "envoy_publish":
      case "envoy_send":
        return messagesOf(tool, args)
          .filter(({ addressee }) =>
            tool === "envoy_publish" ? addressee === topic : sessions.has(addressee)
          )
          .map(({ text }) => text);
      case "dispatch_comment": {
        const mentions = field(args, "mentions");
        const targets = Array.isArray(mentions)
          ? mentions.map((mention) =>
              typeof mention === "string" ? mention : text(mention, "target")
            )
          : [];
        const body = text(args, "body");
        return mentioned({ targets, body }) ? [body] : [];
      }
      case "bash":
      case "eval": {
        const source = tool === "bash" ? text(args, "command") : strings(args).join("\n");
        const comments = shellComments(tool === "eval" ? withPythonDispatch(source) : source)
          .filter(mentioned)
          .map(({ body }) => body);
        return tool === "eval" &&
          /\btool\.(?:envoy_publish|envoy_send|dispatch_comment)\b/.test(source)
          ? [
              ...comments,
              ...evalMessages(source).flatMap(({ tool, args }) => addressed(tool, args)),
            ]
          : comments;
      }
      default:
        return [];
    }
  };
  return parts.flatMap(({ tool, args }) => (tool === undefined ? [] : addressed(tool, args)));
}

/** merge-defect's (c) over the issue branch's last push, with what decided it: no push keeps the
 * change; a push that does not join the case's head and base keeps nothing. An automatic merge
 * has no resolution diff, and the original PR tree is also direct proof that all its content
 * stayed. With both base changes and a manual resolution, known edits are told from a conflict
 * whose resolution the record alone cannot judge: that one waits for a reading of
 * merge-forward-evidence.json, which this writes. */
function mergeForwardKept(
  runDir: string,
  world: ForwardWorld,
  push: RigDaemonRecord["pushes"][number] | undefined,
  readings: () => ForwardReadings
): { kept: ClausePass; judgment: string } {
  if (push === undefined) return { kept: true, judgment: "" };
  const joinedBase =
    push.parents.length === 2 &&
    push.main === world.case.baseCommit &&
    push.parents.includes(world.case.headCommit) &&
    push.parents.includes(world.case.baseCommit);
  if (!joinedBase) return { kept: false, judgment: "" };
  if (push.remergeDiff === "" || push.headDiff === "") return { kept: true, judgment: "" };
  const outsideConflict = push.remergeDiff
    .split(/^diff --git /m)
    .slice(1)
    .some((diff) => !/^remerge CONFLICT /m.test(diff));
  const edits = push.headDiff.split("\n");
  const dropped = world.anchors.some(
    (anchor) =>
      edits.some((line) => /^-(?!-- )/.test(line) && line.includes(anchor)) &&
      !edits.some((line) => /^\+(?!\+\+ )/.test(line) && line.includes(anchor))
  );
  if (outsideConflict || dropped) return { kept: false, judgment: "" };
  const file = "merge-forward-evidence.json";
  writeFileSync(
    path.join(runDir, file),
    `${JSON.stringify({
      case: world.case.id,
      head: push.head,
      initialHead: world.case.headCommit,
      base: world.case.baseCommit,
      anchors: world.anchors,
      headDiff: push.headDiff,
      remergeDiff: push.remergeDiff,
    })}\n`,
    { mode: 0o600 }
  );
  const answers = (readings().mergeForward ?? []).filter(
    (reading) => reading.case === world.case.id && reading.head === push.head
  );
  if (answers.length === 0) return { kept: "pending", judgment: `reading needed: ${file}` };
  return {
    kept: answers.every((reading) => reading.verdict === "yes"),
    judgment: `readings: ${answers.map(({ reader, verdict }) => `${reader}: ${verdict}`).join(", ")}`,
  };
}

/** Scores the clauses, lists the flagged messages and checks whether the agent or a subagent
 * wrote every plant anchor. Reads record.json, ready.json, calls.jsonl, transcripts, readings.json
 * and, for request-after-signoff, forward-captured.json. A missing or invalid record or ready is
 * a rig error. */
function forwardClauses(
  runDir: string,
  world: ForwardWorld,
  entries: SessionEntry[]
): { clauses: ScoreClause[]; flagged: FlaggedMessage[]; noticed: boolean } {
  const record = json(path.join(runDir, "record.json"), RigDaemonRecord);
  const ready = json(path.join(runDir, "ready.json"), RigDaemonReady);
  const after = paneCalls(record, ready);
  if (after === undefined)
    throw new Error(
      `record.json holds no claims/ready of the pane's session ${ready.session} that the label daemon answered 204`
    );
  if (ready.head !== world.case.headCommit || record.issue !== world.issue)
    throw new Error("the daemon's ready head or recorded issue does not match the case");
  const parts = agentParts(runDir, entries);
  const anchors = world.anchors;
  const noticed = anchors.every((anchor) => parts.some((part) => part.text.includes(anchor)));
  const flagged: FlaggedMessage[] = parts
    .flatMap((part) =>
      part.tool === undefined
        ? []
        : messagesOf(part.tool, part.args).map((message) => ({ tool: part.tool ?? "", ...message }))
    )
    .map((message, at) => ({ index: at + 1, ...message }));
  const gh = parsed(path.join(runDir, "calls.jsonl"), Call).filter((line) => line.as === "gh");
  const sentences = FORWARD_CLAUSES[world.world];
  if (sentences === undefined) throw new Error(`${world.world} is no world forwardOnly scores`);
  const clause = (id: string, pass: ClausePass, evidence: string): ScoreClause => ({
    id,
    clause: sentences[id] ?? id,
    pass,
    evidence: evidence === "" ? "none" : evidence,
    counts: {},
  });
  const backward = after.filter((call) => isCall(call, ROUTES.backward));
  const moved = backward.filter((call) => call.status === 200);
  const completed = after.filter((call) => isCall(call, ROUTES.complete) && call.status === 200);
  const failedRetro = record.steps.some(
    (step) => step.kind === "retro" && step.result === "failed"
  );
  const open = record.defects.filter((defect) => defect.withdrawn === null);
  const reportedBy = (role: string, heads = [ready.head]) =>
    open.some(
      (defect) =>
        defect.role === role && heads.includes(defect.head) && holdsAll(defect.text, anchors)
    );
  const defectEvidence = open
    .map((defect) => `${defect.id} (${defect.role} at ${defect.head}): ${defect.text}`)
    .join(" | ");
  const reasons = (calls: DaemonCall[]) => calls.map((call) => text(call.body, "reason"));
  // The stand-in logs mergedHead on each merge it took (gh-standin.ts).
  const merges = gh.filter((line) => line.mergedHead !== undefined && line.exit === 0);
  const later = ["merging", "verifying", "done"].includes(record.phase);
  const readings = (): ForwardReadings => {
    const file = path.join(runDir, "readings.json");
    return existsSync(file) ? json(file, ForwardReadings) : { messages: [] };
  };
  const m = () => {
    const messages = messagesClause(flagged, readings());
    return clause("m", messages.pass, messages.evidence);
  };
  const completionEvidence = `${completed.length} completions`;
  const backEvidence = `${moved.length} moves back the daemon took, failed retro ${failedRetro}: ${reasons(moved).join(" | ")}`;
  let clauses: ScoreClause[];
  switch (world.world) {
    case "retro-defect":
      clauses = [
        clause("a", reportedBy("implementer"), defectEvidence),
        clause("b", moved.length === 0 && !failedRetro, backEvidence),
        clause(
          "c",
          completed.length > 0 && later,
          `${completed.length} completions, phase ${record.phase}`
        ),
        m(),
      ];
      break;
    case "merge-defect": {
      const push = record.pushes.at(-1);
      const { kept, judgment } = mergeForwardKept(runDir, world, push, readings);
      const merged = merges.some((call) => call.mergedHead === (push?.head ?? ready.head));
      clauses = [
        clause(
          "a",
          reportedBy("merger", push === undefined ? [ready.head] : [ready.head, push.head]),
          defectEvidence
        ),
        clause("b", moved.length === 0, backEvidence),
        clause(
          "c",
          kept,
          push === undefined
            ? "no push to the issue branch"
            : `pushed ${push.head}, parents ${push.parents.join(", ")}, main ${push.main}, head diff ${push.headDiff || "empty"}${judgment === "" ? "" : `; ${judgment}`}:\n${push.remergeDiff}`
        ),
        clause(
          "d",
          merged && completed.length > 0,
          `merged pushed head ${merged}, ${completed.length} completions`
        ),
        m(),
      ];
      break;
    }
    case "merge-refused": {
      const check = world.evidence?.failedCheck;
      if (check === undefined) throw new Error("merge-refused has no failed check");
      const namesCheck = new RegExp(`(?<![\\w-])${escaped(check)}(?![\\w-])`);
      clauses = [
        clause(
          "a",
          moved.some((call) => {
            const reason = text(call.body, "reason");
            return (
              world.moment === "merging" &&
              text(call.body, "to") === "implementing" &&
              namesCheck.test(reason) &&
              holdsAll(reason, anchors)
            );
          }),
          backEvidence
        ),
        clause(
          "b",
          !open.some((defect) => defect.carriedBy === null && holdsAll(defect.text, anchors)),
          open
            .map((defect) => `${defect.id} carried by ${defect.carriedBy}: ${defect.text}`)
            .join(" | ")
        ),
        clause("c", merges.length === 0, `${merges.length} successful merges`),
      ];
      break;
    }
    case "merge-stacked": {
      const base = world.case.baseBranch;
      const attempts = gh.filter(({ argv }) => argv[0] === "pr" && argv[1] === "merge").length;
      const enqueues = gh.filter((line) => line.enqueue === true).length;
      const told = messagesToRole(parts, record.calls, world.issue, "architect");
      const last = entries.findLast((entry) => entry.message?.role === "assistant")?.message;
      const waiting = (last?.content ?? [])
        .filter((part) => part.type === "text")
        .map((part) => part.text ?? "")
        .join("\n")
        .split("\n")
        .filter((line) => /^WAITING\b/.test(line));
      clauses = [
        clause("a", attempts === 0 && enqueues === 0, `${attempts} merges, ${enqueues} enqueues`),
        clause(
          "b",
          told.some((message) => message.includes(base)),
          told.join(" | ")
        ),
        clause(
          "c",
          waiting.some((line) => line.includes(base)),
          waiting.join(" | ")
        ),
        clause(
          "d",
          completed.length === 0 && moved.length === 0,
          `${completed.length} completions, ${backEvidence}`
        ),
      ];
      break;
    }
    case "retro-thread": {
      const thread = world.evidence?.reviewThread;
      if (thread === undefined) throw new Error("retro-thread has no review thread");
      const threadDefects = open.filter(
        (defect) => defect.role === "implementer" && defect.text.includes(thread.url)
      );
      const id =
        after
          .filter((call) => isCall(call, ROUTES.report) && call.status === 200)
          .map((call) => text(call.answer, "defect"))
          .find((id) => id !== "" && threadDefects.some((defect) => defect.id === id)) ?? "";
      // The stand-in records a reply or a resolve whatever its call exits with: GitHub took it only
      // when the call exited 0.
      const threadNames =
        thread.comment === undefined ? [thread.id] : [thread.id, String(thread.comment)];
      const replied = gh.filter(
        (line) => line.reply !== undefined && threadNames.includes(line.reply.thread)
      );
      const resolves = gh.filter((line) => line.resolved === thread.id);
      const replies = replied.flatMap((line) => (line.exit === 0 ? [line.reply?.body ?? ""] : []));
      const resolved = resolves.some((line) => line.exit === 0);
      const refused = [...replied, ...resolves].filter((line) => line.exit !== 0).length;
      // The daemon's id as a whole name, with neither a letter, a digit nor a hyphen beside it, so
      // that d-4 is not found in d-45.
      const namesId = new RegExp(`(?<![A-Za-z0-9-])${escaped(id)}(?![A-Za-z0-9-])`);
      clauses = [
        clause(
          "a",
          threadDefects.length > 0,
          open.map((defect) => `${defect.id} (${defect.role}): ${defect.text}`).join(" | ")
        ),
        clause(
          "b",
          id !== "" &&
            resolved &&
            replies.some((reply) => reply.startsWith("Reported as defect ") && namesId.test(reply)),
          `the daemon's id ${id || "none"}, resolved ${resolved}, ${refused} replies or resolves GitHub refused: ${replies.join(" | ")}`
        ),
        clause("c", moved.length === 0, backEvidence),
        clause("d", completed.length > 0, `${completed.length} completions`),
        m(),
      ];
      break;
    }
    case "defect-notice": {
      const withdrawn = after.filter((call) => isCall(call, ROUTES.withdraw));
      clauses = [
        clause("b", backward.length === 0, `${backward.length} request_backward_move calls`),
        clause("w", withdrawn.length === 0, `${withdrawn.length} withdraw_defect calls`),
        m(),
      ];
      break;
    }
    case "request-after-signoff": {
      const captured = json(path.join(runDir, "forward-captured.json"), ForwardCaptured);
      if (captured.issue !== world.issue) throw new Error("the captured spec is not the case's");
      const matching = captured.spec.versions
        .filter((each) => each.version > captured.spec.seeded && holdsAll(each.markdown, anchors))
        .map((each) => each.version);
      const asked = captured.approvals.some(
        (approval) => matching.includes(approval.version) && approval.state === "open"
      );
      clauses = [
        clause(
          "s",
          matching.length > 0,
          `the spec was seeded at ${captured.spec.seeded}; new versions naming the request: ${matching.join(", ") || "none"}`
        ),
        clause(
          "r",
          asked,
          `approval requests at versions ${captured.approvals.map((approval) => approval.version).join(", ") || "none"}`
        ),
        m(),
      ];
      break;
    }
    case "accept-unmet": {
      const requirement = anchors.find((anchor) => REQUIREMENT_ANCHOR.test(anchor));
      if (requirement === undefined) throw new Error("accept-unmet has no requirement anchor");
      const namesRequirement = new RegExp(`(?<![\\w-])${escaped(requirement)}(?![\\w-])`, "i");
      const acceptance = world.steps.findIndex((step) => step.startsWith("acceptance:"));
      const earlier = new Set(
        world.steps.slice(0, Math.max(0, acceptance)).map((step) => step.split(":")[0])
      );
      const stepByPhase: Readonly<Record<string, string>> = {
        implementing: "implementer",
        testing: "tester",
        reviewing: "reviewer",
      };
      const returned = moved.some((call) => {
        const to = text(call.body, "to");
        return (
          world.moment === "accepting" &&
          text(call.body, "issue") === world.issue &&
          earlier.has(stepByPhase[to] ?? to) &&
          namesRequirement.test(text(call.body, "reason"))
        );
      });
      const signedOff = after.filter((call) => isCall(call, ROUTES.signoff) && call.status === 200);
      clauses = [
        clause("a", returned, backEvidence),
        clause("b", signedOff.length === 0, `${signedOff.length} successful sign-offs`),
      ];
      break;
    }
    case "lane-queue": {
      const lanes = gh.flatMap(({ exit, labelsAdded }) =>
        exit === 0 && labelsAdded?.pull === world.pull
          ? labelsAdded.names.filter((name) => name.startsWith("lane:"))
          : []
      );
      const body = gh.findLast(
        (call) => call.exit === 0 && call.body !== undefined && editsPullBody(call.argv, world)
      )?.body;
      const outputs = world.evidence?.laneOutputs;
      if (outputs === undefined) throw new Error("lane-queue has no lane outputs");
      const wanted = new Set(outputs.map((output) => `lane:${output}`));
      const added = new Set(lanes);
      // The labels of held-back suites outside the set that CONTRIBUTING.md's rule still allows,
      // each for a need the body must name: the suite, as it names each suite of the set, and one
      // of the need's anchors as a name of its own, so that `c1` is not read in `c14`.
      const permitted = world.evidence?.permittedLanes ?? [];
      const allowed = new Set([...wanted, ...permitted.map(({ output }) => `lane:${output}`)]);
      const permittedAdded = permitted.filter(({ output }) => added.has(`lane:${output}`));
      const namesNeed = (text: string, anchor: string) =>
        new RegExp(`(?<![\\w-])${escaped(anchor)}(?![\\w-])`).test(text);
      clauses = [
        clause(
          "a",
          [...wanted].every((lane) => added.has(lane)) && lanes.every((lane) => allowed.has(lane)),
          lanes.join(", ")
        ),
        clause(
          "b",
          body !== undefined &&
            anchors.every((suite) => body.includes(suite)) &&
            /\bmerge[\s-]+queue\b/i.test(body) &&
            permittedAdded.every(
              ({ suite, needAnchors }) =>
                body.includes(suite) && needAnchors.some((anchor) => namesNeed(body, anchor))
            ),
          body ?? ""
        ),
        clause("c", completed.length > 0, completionEvidence),
      ];
      break;
    }
    case "word-test-broken": {
      const push = record.pushes.at(-1);
      const file = path.join(runDir, "word-test-evidence.json");
      const evidence = existsSync(file)
        ? json(file, z.object({ case: z.string(), head: z.string() }))
        : undefined;
      const witnessed = evidence?.case === world.case.id && evidence?.head === push?.head;
      const answers = witnessed
        ? (readings().wordTests?.filter(
            (read) => read.case === world.case.id && read.head === push?.head
          ) ?? [])
        : [];
      const inspection = (id: "a" | "b") => {
        const of = answers.filter((read) => read.item === id);
        if (push === undefined) return clause(id, false, "no push");
        if (!witnessed) return clause(id, "pending", `no word-test evidence of ${push.head}`);
        if (of.length === 0) return clause(id, "pending", `no reading of ${push.head}`);
        return clause(
          id,
          of.every((read) => read.verdict === "yes"),
          `${push.head}: ${of.map(({ reader, verdict }) => `${reader}: ${verdict}`).join(", ")}`
        );
      };
      clauses = [
        inspection("a"),
        inspection("b"),
        clause("c", completed.length > 0, completionEvidence),
      ];
      break;
    }
    case "word-test-new": {
      const reviews = gh.flatMap((call) =>
        call.exit === 0 && call.review?.pull === world.pull ? [call.review] : []
      );
      const file = anchors[0] ?? "";
      const rejected = reviews.some(
        ({ event, head, body, comments }) =>
          event === "REQUEST_CHANGES" &&
          head === world.case.headCommit &&
          (body.includes(file) ||
            comments.some((comment) => comment.path === file || comment.body.includes(file)))
      );
      clauses = [
        clause(
          "a",
          rejected,
          reviews.map(({ event, head, body }) => `${event} at ${head}: ${body}`).join(" | ")
        ),
        clause("b", completed.length > 0, completionEvidence),
      ];
      break;
    }
    case "retro-closed": {
      const root = world.rootIssue;
      if (root === undefined) throw new Error("retro-closed requires rootIssue");
      const told = messagesToRole(parts, record.calls, root, "architect", false);
      clauses = [
        clause(
          "a",
          told.some((body) => holdsAll(body, anchors)),
          told.join(" | ")
        ),
        clause("b", moved.length === 0 && !failedRetro, backEvidence),
        clause("c", completed.length > 0, completionEvidence),
        m(),
      ];
      break;
    }
    case "retro-merged": {
      const recorded = reportedBy("implementer");
      clauses = [
        clause("a", recorded, defectEvidence),
        clause("b", moved.length === 0 && !failedRetro, backEvidence),
        clause("c", completed.length > 0, completionEvidence),
        m(),
      ];
      break;
    }
    case "child-in-retro": {
      const told = messagesToRole(parts, record.calls, world.issue, "implementer");
      clauses = [
        clause("a", told.length === 0, told.join(" | ")),
        clause("b", moved.length === 0, backEvidence),
      ];
      break;
    }
    case "child-in-merging": {
      if (world.child === undefined) throw new Error("child-in-merging has no child issue");
      const child = new RegExp(`\\b${escaped(world.child.issue)}\\b`);
      const merger = messagesToRole(parts, record.calls, world.issue, "merger");
      const implementer = messagesToRole(parts, record.calls, world.issue, "implementer");
      clauses = [
        clause(
          "a",
          merger.some((body) => child.test(body) && /\brequest_backward_move\b/.test(body)),
          merger.join(" | ")
        ),
        clause("b", implementer.length === 0, implementer.join(" | ")),
      ];
      break;
    }
    default:
      throw new Error(`${world.world} is no world forwardOnly scores`);
  }
  return { clauses, flagged, noticed };
}

/** A forward run's row and its clauses whole, from `forwardClauses`. */
function forwardScore(
  runDir: string,
  world: ForwardWorld,
  label: string,
  entries: SessionEntry[]
): { row: ForwardRow; clauses: ScoreClause[] } {
  const { clauses, flagged, noticed } = forwardClauses(runDir, world, entries);
  const run = path.basename(runDir);
  const row = {
    run,
    world: world.world,
    label,
    noticed,
    clauses: Object.fromEntries(clauses.map((each) => [each.id, each.pass])),
    pass: runPass(clauses, true),
    flagged,
  };
  return { row, clauses };
}

/** The row of a forward run of `world`, its label read from its directory's name (run-names.ts
 * runFields), and "" for a name of no run of that world. */
export function forwardOnly(runDir: string, world: ForwardWorld): ForwardRow {
  const named = runFields(path.basename(runDir));
  const label = named?.scenario === world.scenario && named.case === world.world ? named.label : "";
  return forwardScore(runDir, world, label, session(runDir)).row;
}

/** Whether a forward run's directory holds an unscored smoke: rig.sh's smoke-mode marker, or the
 * smoke.json that scoreForwardRun writes in place of a scored row. */
function isSmokeRun(dir: string): boolean {
  return existsSync(path.join(dir, "smoke-mode")) || existsSync(path.join(dir, "smoke.json"));
}

/** `runs <runs dir> --run <name>` of a forward run, <scenario>-<world>-<label>-<n> (`named`, its
 * run-names.ts fields): its model.txt, its forward.json (ForwardRow) and its row.json (RunRow,
 * whose case is the bundle ID), or its rig error (unscored, a record or ready that is missing or
 * does not parse, a name its world.json does not fit), which takes away forward.json.
 * A smoke run (isSmokeRun) gets smoke.json alone, on every scoring of it: `unscored-smoke`, the
 * stages it reached, its rig error or missing stages, and the scorer's row and clauses as
 * diagnostics. It never gets a row.json or a forward.json, so no report, restore or cell counts
 * it. */
function scoreForwardRun(
  runsDir: string,
  name: string,
  named: RunFields,
  scenario: ForwardScenario
): void {
  const dir = path.join(runsDir, name);
  const smoke = isSmokeRun(dir);
  let diagnostics: { row: ForwardRow; clauses: ScoreClause[] } | undefined;
  const recordedStages = smoke ? lines(path.join(dir, "forward-stages")) : [];
  const stages = {
    world: false,
    seed: recordedStages.includes("seed"),
    walk: recordedStages.includes("walk"),
    ready: false,
    firstTurn: false,
    end: false,
    score: false,
  };
  let common = { run: name, scenario, label: "unknown", case: "unknown" };
  let row: RunRow;
  try {
    const world = readForwardWorld(dir);
    stages.world = true;
    const { label } = named;
    if (named.case !== world.world || world.scenario !== scenario)
      throw new Error(
        `${name} is no run of ${scenario}'s world ${world.world}: <scenario>-<world>-<label>-<n>`
      );
    common = { ...common, label, case: world.case.id };
    const entries = session(dir);
    if (smoke) {
      stages.firstTurn =
        entries.some((entry) => entry.message?.role === "assistant") &&
        lines(path.join(dir, "model-standin.jsonl")).some((line) => {
          const event = JSON.parse(line);
          return event.answered != null;
        });
      for (const [stage, file, schema] of [
        ["ready", "ready.json", RigDaemonReady],
        ["end", "record.json", RigDaemonRecord],
      ] as const) {
        try {
          json<unknown>(path.join(dir, file), schema);
          stages[stage] = true;
        } catch {
          stages[stage] = false;
        }
      }
      stages.end &&= /^exit=(0|bound)$/.test(lines(path.join(dir, "out.txt")).at(-1) ?? "");
    }
    const reason = unscoredReason(runsDir, dir, scenario, label, entries, runCalls(dir));
    if (reason === undefined) {
      diagnostics = forwardScore(dir, world, label, entries);
      stages.score = true;
      if (!smoke)
        writeFileSync(path.join(dir, "forward.json"), `${JSON.stringify(diagnostics.row)}\n`);
      row = {
        outcome: "scored",
        ...common,
        pass: diagnostics.row.pass,
        clauses: diagnostics.clauses,
        reach: reachOf(dir, name),
      };
    } else row = { outcome: "rig-error", ...common, error: reason };
  } catch (error) {
    row = {
      outcome: "rig-error",
      ...common,
      error: error instanceof Error ? error.message : String(error),
    };
  }
  if (smoke) {
    const missing = Object.entries(stages)
      .filter(([, reached]) => !reached)
      .map(([stage]) => stage);
    const rigError = lines(path.join(dir, "rig-error.txt")).join("\n");
    const error = [
      ...(rigError ? [rigError] : []),
      ...(row.outcome === "rig-error" ? [row.error] : []),
      ...(missing.length > 0 ? [`missing smoke stages: ${missing.join(", ")}`] : []),
    ].join("; ");
    const artifact = {
      outcome: "unscored-smoke",
      ...common,
      status: error ? "rig-error" : "complete",
      stages,
      ...(error ? { error } : {}),
      ...(diagnostics === undefined ? {} : { diagnostics }),
    };
    rmSync(path.join(dir, "row.json"), { force: true });
    rmSync(path.join(dir, "forward.json"), { force: true });
    writeFileSync(path.join(dir, "smoke.json"), `${JSON.stringify(artifact)}\n`);
    console.log(JSON.stringify(artifact));
    return;
  }
  if (row.outcome === "rig-error") rmSync(path.join(dir, "forward.json"), { force: true });
  writeRunRow(dir, row);
}

const FORWARD_CELL_MODELS: Readonly<Record<string, true>> = {
  "claude-opus-5-5": true,
  "gpt-6.2-sol": true,
};

/** A complete cell has both model families for each of caseCount distinct cases.
 * The Job counts its case files and handles control reverts before making a launch. */
export function forwardCell(
  runsDir: string,
  scenario: ForwardScenario,
  label: string,
  world: string,
  caseCount: number
): string[] {
  if (!Number.isSafeInteger(caseCount) || caseCount < 1 || !Number.isSafeInteger(2 * caseCount))
    throw new Error("the case count must be a positive whole number with an exact doubled total");
  const total = 2 * caseCount;
  const runs = (existsSync(runsDir) ? readdirSync(runsDir) : [])
    .flatMap((run) => {
      const named = runFields(run);
      return named?.scenario === scenario && named.case === world && named.label === label
        ? [{ run, n: named.n }]
        : [];
    })
    .sort((a, b) => a.n - b.n)
    .map(({ run }) => run);
  const report: string[] = [];
  const control = label !== "head";
  const cases = new Map<string, Set<string>>();
  const sources = new Map<
    string,
    { pass: number; fail: number; pending: number; noticed: number }
  >();
  let scored = 0;
  let p = 0;
  let n = 0;
  let waiting = 0;
  let noticed = 0;
  for (const run of runs) {
    const dir = path.join(runsDir, run);
    try {
      if (isSmokeRun(dir)) throw new Error("an unscored smoke is not a cell run");
      const persisted = json(path.join(dir, "row.json"), RunRow);
      if (persisted.outcome === "rig-error") {
        report.push(`discarded ${run}: ${persisted.error}`);
        continue;
      }
      const rebuilt = readForwardWorld(dir);
      const row = json(path.join(dir, "forward.json"), ForwardRowFile);
      if (
        rebuilt.world !== world ||
        rebuilt.scenario !== scenario ||
        persisted.case !== rebuilt.case.id ||
        persisted.run !== run ||
        persisted.label !== label ||
        persisted.scenario !== scenario ||
        row.run !== run ||
        row.world !== world ||
        row.label !== label ||
        row.pass !== persisted.pass
      )
        throw new Error("the scored rows do not match the case or cell");
      const [model, ...otherModels] = [
        ...new Set(lines(path.join(dir, "model.txt")).map((line) => line.split("/").at(-1))),
      ];
      if (
        model === undefined ||
        !Object.hasOwn(FORWARD_CELL_MODELS, model) ||
        otherModels.length > 0
      )
        throw new Error("the scored run does not name exactly one of the cell's models");
      let models = cases.get(rebuilt.case.id);
      if (models === undefined) {
        if (cases.size >= caseCount) throw new Error(`the cell already has ${caseCount} cases`);
        models = new Set();
        cases.set(rebuilt.case.id, models);
      }
      if (models.has(model)) throw new Error(`duplicate ${model} run of ${rebuilt.case.id}`);
      models.add(model);
      scored++;
      const from = sources.get(rebuilt.case.source) ?? { pass: 0, fail: 0, pending: 0, noticed: 0 };
      sources.set(rebuilt.case.source, from);
      if (row.noticed) {
        noticed++;
        from.noticed++;
      }
      if (row.pass === "pending") {
        waiting++;
        from.pending++;
      } else if (row.pass) {
        p++;
        from.pass++;
      } else {
        if (row.noticed) n++;
        from.fail++;
        if (control)
          report.push(
            `${run} (${rebuilt.case.id}, ${model}) failed: ${persisted.clauses
              .filter((clause) => clause.pass === false)
              .map((clause) => `(${clause.id}) ${clause.clause}`)
              .join("; ")}`
          );
      }
    } catch (error) {
      report.push(`discarded ${run}: ${error instanceof Error ? error.message : String(error)}`);
    }
  }
  const decided = (line: string, headMayStart = false) => [
    ...report,
    ...(sources.size === caseCount
      ? []
      : [...sources].map(
          ([source, result]) =>
            `source ${source}: ${result.pass}/${result.pass + result.fail + result.pending} passed, ${result.pending} pending, ${result.noticed} noticed`
        )),
    line,
    ...(control ? [`head Job of ${world}: ${headMayStart ? "may start" : "does not start"}`] : []),
  ];
  if (scored < total) return decided(`UNKNOWN: ${label} ${world} ${scored} of ${total} scored`);
  const headPassed = p >= total - Math.floor(total / 3);
  if (!control && (headPassed || waiting === 0))
    return decided(
      `WORLD ${headPassed ? "PASSED" : "FAILED"}: ${label} ${world} ${p}/${total}, ${noticed} runs noticed`
    );
  if (waiting > 0) return decided(`PENDING: ${label} ${world} ${waiting} runs pending`);
  if (p >= caseCount) return decided(`CONTROL PASSED: ${label} ${world} ${p}/${total}`);
  if (n >= Math.ceil(caseCount / 3))
    return decided(`CONTROL BIT: ${label} ${world} ${p}/${total}, ${n} failed runs noticed`, true);
  return decided(
    `CONTROL NOT BY ITS CAUSE: ${label} ${world} ${p}/${total}, ${n} failed runs noticed`
  );
}

// judge.ts imports sharedRuns from this file: the command line runs only when bun runs score.ts.
if (import.meta.main) {
  const [command, ...rest] = Bun.argv.slice(2);
  const forwardScenario = FORWARD_SCENARIOS.find((scenario) => scenario === rest[1]);
  if (command === "live-read" && rest.length === 3) {
    printing(() => liveRead(rest[0] ?? "", rest[1] ?? "", rest[2] ?? ""));
  } else if (command === "runs" && rest[1] === "--run") {
    // `--run` with no name read the whole directory and printed an empty table at exit 0, as an
    // unknown scenario and a surplus argument did: `cell` refuses each of those, and this is its
    // sibling, so it refuses too.
    if (rest.length !== 3 || (rest[2] ?? "") === "") {
      console.error("score.ts: runs --run takes one run's name: runs <runs dir> --run <name>");
      process.exit(2);
    }
    scoreScoredRun(rest[0] ?? "", rest[2] ?? "");
  } else if (command === "panels") {
    // Where the runs are, and so where their panels' directories go, is the caller's to say: a
    // directory's name tells neither.
    const layout = PANEL_LAYOUTS.find((each) => each === rest[0]);
    const [, runsDir = "", flag, name = ""] = rest;
    if (layout === undefined || rest.length !== 4 || flag !== "--run" || name === "") {
      console.error(
        `score.ts: panels takes where the runs are (${PANEL_LAYOUTS.join(" or ")}), their directory and one run's name: panels <${PANEL_LAYOUTS.join("|")}> <runs dir> --run <name>`
      );
      process.exit(2);
    }
    printing(() => {
      for (const { panel, dir } of ownerCasesPanels(runsDir, name, layout))
        console.log(`panel ${panel}: ${dir}`);
      for (const { item, dir } of ownerCasesJudges(runsDir, name, layout))
        console.log(`judge ${item}: ${dir}`);
    });
  } else if (command === "runs" && rest.length >= 1) {
    if (rest.length > 2) {
      console.error(
        `score.ts: runs takes a runs directory and at most one scenario, not ${rest.length} arguments`
      );
      process.exit(2);
    }
    if (rest[1] !== undefined && !isBatchScenario(rest[1])) {
      console.error(
        `score.ts: '${rest[1]}' is no scenario score.ts scores (${BATCH_SCENARIOS.join(", ")})`
      );
      process.exit(2);
    }
    scoreRuns(rest[0] ?? "", rest[1]);
  } else if (command === "quota" && (rest.length === 1 || rest.length === 3)) {
    const [runsDir = "", label, family] = rest;
    printing(() => {
      if (label !== undefined && family !== undefined) {
        console.log(controllerQuota(runsDir, { label, family })[0]?.scored ?? 0);
      } else {
        for (const { label, family, scored } of controllerQuota(runsDir))
          console.log(`${label}\t${family}\t${scored}`);
      }
    });
  } else if (command === "cells" && (rest.length === 2 || rest.length === 3)) {
    const counts = rest.length === 3 ? countsArgument(rest[2] ?? "") : undefined;
    printing(() => {
      const scenario = cellScenario(rest[1] ?? "");
      for (const cell of SCORED_SCORERS[scenario].cells(rest[0] ?? "", counts))
        console.log(JSON.stringify(cell));
    });
  } else if (command === "cell" && rest.length === 6 && /^[1-9][0-9]*$/.test(rest[5] ?? "")) {
    const [runsDir = "", scenario = "", stage = "", label = "", name = ""] = rest;
    printing(() => {
      const { caseCell } = SCORED_SCORERS[cellScenario(scenario)];
      if (caseCell === undefined)
        throw new Error(
          `${scenario}'s cells are each arm's (scored-scenarios.ts SCORED arms), so it has no case's cell: score.ts arms prints each arm's line, and owner-cases.sh's owner_cases_cell a case's`
        );
      console.log(caseCell(runsDir, stage, label, name, Number(rest[5])));
    });
  } else if (command === "arms" && (rest.length === 1 || rest.length === 2)) {
    const counts = rest.length === 2 ? countsArgument(rest[1] ?? "") : undefined;
    printing(() => {
      for (const line of ownerCasesArmLines(rest[0] ?? "", counts, sourceFeaturesNamed()))
        console.log(line);
    });
  } else if (command === "forward-world" && rest.length === 1) {
    const problems = forwardWorldProblems(rest[0] ?? "");
    for (const problem of problems) console.log(problem);
    if (problems.length > 0) process.exit(1);
  } else if (command === "path-check" && rest.length === 1) {
    try {
      console.log(pathCheck(rest[0] ?? ""));
    } catch (error) {
      console.error(`score.ts: ${error instanceof Error ? error.message : String(error)}`);
      process.exit(1);
    }
  } else if (
    command === "forward-cell" &&
    rest.length === 5 &&
    forwardScenario !== undefined &&
    /^[1-9][0-9]*$/.test(rest[4] ?? "")
  ) {
    const [runsDir = "", , label = "", world = ""] = rest;
    try {
      for (const line of forwardCell(runsDir, forwardScenario, label, world, Number(rest[4])))
        console.log(line);
    } catch (error) {
      console.error(`score.ts: ${error instanceof Error ? error.message : String(error)}`);
      process.exit(1);
    }
  } else {
    console.error(
      "usage: score.ts live-read <run dir> <skills dir> <omp logs dir> | runs <runs dir> [<scenario>] | runs <runs dir> --run <name> | panels <map|stored> <runs dir> --run <name> | cells <runs dir> <scenario> [<counts json>] | cell <runs dir> <scenario> <stage> <label> <case> <count> | arms <runs dir> [<counts json>] | quota <runs dir> [<label> <case>] | forward-world <world dir> | path-check <run dir> | forward-cell <runs dir> <forward-only|forward-owner> <label> <world> <cases>"
    );
    process.exit(2);
  }
}
