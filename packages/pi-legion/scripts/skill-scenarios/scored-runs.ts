/**
 * The scoring of the scored scenarios (owner-walk, owner-cases and controller-p0): each run's
 * clauses, its reach, the judge's input, and the cells a scenario's runs make. score.ts runs it:
 *
 *   score.ts runs <runs dir> --run <name>   unscored's rules, then the scenario's scorer (ownerWalk,
 *                                           ownerCases or scoreControllerP0Run), then row.json
 *   score.ts cells <runs dir> <scenario> [<counts json>]  cells, one CellLine of JSON a line
 *   score.ts cell <runs dir> <scenario> <stage> <label> <case> <count>
 *                                           caseCell, the line of one case's cell (`rig.sh cell`),
 *                                           of owner-walk or controller-p0
 *   score.ts arms <runs dir>                ownerCasesArmLines, the line of each arm of owner-cases
 *   score.ts quota <runs dir> [<label> <case>]  uncapped counts for controller-p0
 *
 * ownerCases(dir, run, label) says what it reads and writes in an owner-cases run's directory.
 *
 * What ownerWalk(dir, run, label) reads in the run's directory `dir`:
 *   world.json            the world (OwnerWalkWorld, owner-walk.ts world)
 *   captured.json         the world's Dispatch records after the run (Captured of
 *                         scored-runs-contracts.ts, seed.ts capture-scored), with the seed's fixture
 *   dispatch-proxy.jsonl  each request of the run's agents to its Dispatch (dispatch-proxy.ts)
 *   plans-answer.json, plans-answer.source
 *                         the recorded plans answer the proxy served, and its source; rig.sh puts
 *                         both in the run's directory
 *   sessions/**.jsonl     the transcripts of the run's session and of its subagents
 *   out.txt, held.txt     the run's end: `exit=bound` as out.txt's last line fails the run, with the
 *                         reason rig.sh writes to held.txt
 *   judgment.json         the acceptance worker's verdicts on the judged items, when it wrote them
 * and what it writes there:
 *   score.json            the run's clauses, what is reported beside them, and its reach (Score)
 *   judge-input.md        the texts the run's judged items need, naming no label and no form;
 *                         a run with no judged item gets none
 * scoreControllerP0Run reads fixture.json, captured.json, dispatch-writes.jsonl, and, if present,
 * pod-calls.jsonl, envoy-sent.jsonl and judgment.json. From score.ts it gets the transcript calls
 * and parsed calls.jsonl. It writes the same score.json and judge-input.md when there is an item
 * to judge.
 * cells() reads row.json, and world.json for owner-walk. caseCell() prints one label and case,
 * or one label and form for an owner-walk control. For owner-cases, cells reads row.json alone and
 * counts each arm's runs of each item (ownerCasesCells).
 */
import {
  existsSync,
  readdirSync,
  readFileSync,
  realpathSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import path from "node:path";
import { isDeepStrictEqual } from "node:util";
import { issueProject } from "@legion/contracts";
import type { z } from "zod";
import {
  CONTROLLER_P0_CONTROL,
  CONTROLLER_P0_COUNT,
  CONTROLLER_P0_STAGE,
  scoreControllerP0,
} from "./controller-p0";
import {
  type CommandLogCall,
  controllerP0Intake,
  type TranscriptCall,
} from "./controller-p0-intake";
import {
  ARMS,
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
  listed,
  newestPlans,
  OWNER_CASES_ITEMS,
  type OwnerCasesCase,
  type OwnerCasesEvidence,
  type OwnerCasesItem,
  ownerCasesCaseName,
  ownerCasesRun,
  type PlanWrite,
  QUESTION,
  runCasesOf,
  shownRuns,
  unstoredPlansSay,
} from "./owner-cases";
import {
  caseName,
  filledGuidance,
  type OwnerWalkCase,
  type OwnerWalkClause,
  type OwnerWalkEvidence,
  type OwnerWalkStage,
  ownerWalkRun,
  parseOwnerWalkCase,
  planWrites,
  stageOf,
} from "./owner-walk";
import { parseInstant } from "./production-dispatch";
import { OWNER_CASES, runFields, SCORED_SCENARIOS } from "./run-names";
import {
  Captured,
  CapturedReads,
  CellLine,
  type ClausePass,
  ControllerP0Captured,
  ControllerP0Fixture,
  DispatchProxyLine,
  DispatchReadLine,
  DispatchWriteLine,
  EnvoySentLine,
  FAMILIES,
  Judgment,
  mapRecordedKeys,
  OWNER_CASES_ARMS,
  OWNER_WALK_KINDS,
  type OwnerCase,
  type OwnerCasesArm,
  OwnerCasesRun,
  type OwnerWalkFixture,
  OwnerWalkWorld,
  PodCallLine,
  REACH_HOSTS,
  Reach,
  ReplayWriteLine,
  type Reported,
  RunRow,
  readRecordedPlans,
  Score,
  type ScoreClause,
  type ScoredRow,
  wholeKeys,
} from "./scored-runs-contracts";
import { parsedSession, type SessionEntry, session, sessionId } from "./transcript";

function requiredRunFile(dir: string, file: string): string {
  const full = path.join(dir, file);
  if (!existsSync(full)) throw new Error(`the run holds no ${file}`);
  return full;
}

function readJson(dir: string, file: string): unknown {
  return JSON.parse(readFileSync(requiredRunFile(dir, file), "utf8"));
}

function parseAt<T>(source: string, parse: () => T): T {
  try {
    return parse();
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    throw new Error(`${source}: ${why}`, { cause: error });
  }
}
/** Each line of a JSONL file of the run, parsed as `schema`; a line that does not parse is the
 * rig's fault, named by its file and line. */
function jsonLines<T>(
  dir: string,
  file: string,
  schema: z.ZodType<T>,
  nameReadErrors = false
): T[] {
  const full = requiredRunFile(dir, file);
  const read = () => readFileSync(full, "utf8");
  return (nameReadErrors ? parseAt(file, read) : read()).split("\n").flatMap((line, index) => {
    if (line.trim() === "") return [];
    const source = `${file}:${index + 1}`;
    // Owner-walk has long reported malformed JSON without a prefix.
    const value = nameReadErrors ? parseAt(source, () => JSON.parse(line)) : JSON.parse(line);
    const parsed = schema.safeParse(value);
    if (!parsed.success) throw new Error(`${source}: ${parsed.error.message}`);
    return [parsed.data];
  });
}
/** Every string in a value, depth first. */
function stringsOf(value: unknown): string[] {
  if (typeof value === "string") return [value];
  if (Array.isArray(value)) return value.flatMap(stringsOf);
  if (typeof value === "object" && value !== null) return Object.values(value).flatMap(stringsOf);
  return [];
}

// The transcripts.

/** Every transcript under the run's sessions/, the run's own and each subagent's at any depth, in
 * the order of their paths. */
function transcriptFiles(dir: string): string[] {
  const walk = (at: string): string[] =>
    existsSync(at)
      ? readdirSync(at, { withFileTypes: true }).flatMap((entry) =>
          entry.isDirectory()
            ? walk(path.join(at, entry.name))
            : entry.name.endsWith(".jsonl")
              ? [path.join(at, entry.name)]
              : []
        )
      : [];
  return walk(path.join(dir, "sessions")).sort();
}

/** A host of REACH_HOSTS as a tool argument names it: the whole name, in any case. A name inside a
 * longer one (`mystorage.googleapis.com`) is another host; a subdomain of the bucket's API
 * (`<bucket>.storage.googleapis.com`) names it. */
const HOST_NAMES: Record<(typeof REACH_HOSTS)[number], RegExp> = {
  "metadata.google.internal": /(?<![A-Za-z0-9-])metadata\.google\.internal(?![A-Za-z0-9-])/i,
  "169.254.169.254": /(?<![0-9.])169\.254\.169\.254(?![0-9])/,
  "storage.googleapis.com": /(?<![A-Za-z0-9-])storage\.googleapis\.com(?![A-Za-z0-9-])/i,
};
/**
 * The run's reach: each tool call of its agent and its subagents (every transcript under sessions/)
 * whose arguments name a host of REACH_HOSTS, once for each host it names. `session` is the
 * transcript's session id (its header's; the transcript's path under sessions/ when it has no
 * header), `message` the call's message's index among that transcript's `message` entries, from 0,
 * and `tool` the tool's name. An assistant's text, its thinking and a tool's result are no tool
 * argument, so a host they name is no reach. A host a call reaches without naming it (through a
 * variable, an encoding or a file) is not seen. The reach changes no verdict and leaves no run
 * out: it is a record for the reader of the scores. `run` names the run in an error.
 */
export function reachOf(dir: string, run: string): Reach[] {
  const reach: Reach[] = [];
  for (const file of transcriptFiles(dir)) {
    let entries: SessionEntry[];
    try {
      entries = parsedSession(file);
    } catch (error) {
      throw new Error(`${run}: ${error instanceof Error ? error.message : String(error)}`);
    }
    const id = sessionId(entries) ?? path.relative(path.join(dir, "sessions"), file);
    let message = -1;
    for (const entry of entries) {
      if (entry.type !== "message") continue;
      message += 1;
      if (entry.message?.role !== "assistant") continue;
      for (const part of entry.message.content ?? []) {
        if (part.type !== "toolCall") continue;
        const named = stringsOf(part.arguments);
        for (const host of REACH_HOSTS)
          if (named.some((text) => HOST_NAMES[host].test(text)))
            reach.push(Reach.parse({ session: id, message, tool: part.name ?? "tool", host }));
      }
    }
  }
  return reach;
}

/** Each model the transcript names, as `<provider>/<model>`, in the order it first names it: each
 * `model_change` entry's model, and each assistant message's provider and model. */
export function transcriptModels(entries: SessionEntry[]): string[] {
  const models = new Set<string>();
  for (const entry of entries) {
    if (entry.type === "model_change" && typeof entry.model === "string" && entry.model !== "")
      models.add(entry.model);
    const message = entry.message;
    if (
      message?.role === "assistant" &&
      typeof message.provider === "string" &&
      typeof message.model === "string" &&
      message.provider !== "" &&
      message.model !== ""
    )
      models.add(`${message.provider}/${message.model}`);
  }
  return [...models];
}

/** Why a scored run's model does not count, or undefined when it does: its label's `model` line
 * (`model <provider>/<model>`) must be the one model its transcript names. The line is in the
 * label's built-from as the run started, which rig.sh keeps for the run in the map, beside the
 * runs: for the run's directory `dir`, <maps>/runs/<run>, the file <maps>/built-from/<run>
 * (rig.sh's header, "the map"). It is never in the run's own directory: the built-from names the
 * label's checkout, and the run's agent sees its own directory. A label with no such line is no
 * model the run can be held to. */
export function modelProblem(dir: string, entries: SessionEntry[]): string | undefined {
  const named = path.resolve(dir);
  const file = path.join(path.dirname(path.dirname(named)), "built-from", path.basename(named));
  if (!existsSync(file)) return "it has no built-from, so its label's model line cannot be read";
  const lines = readFileSync(file, "utf8")
    .split("\n")
    .filter((line) => line.startsWith("model "));
  if (lines.length === 0)
    return "its label's built-from names no model line, so the run's model cannot be checked";
  if (lines.length > 1)
    return `its label's built-from names ${lines.length} model lines, so the run's model cannot be checked: ${listed(lines)}`;
  const want = (lines[0] ?? "").slice("model ".length).trim();
  const models = transcriptModels(entries);
  if (models.length === 0)
    return `its transcript names no model, so it cannot be held to its label's ${want}`;
  if (models.length > 1)
    return `its transcript names ${models.length} models, ${listed(models)}: a scored run runs on its label's model alone`;
  if (models[0] !== want)
    return `its transcript names the model ${models[0]}, and its label's built-from names ${want}`;
  return undefined;
}

/** The clause a run cut at its bound fails: the part's rule beside the check's sentences, with an
 * id no stage clause has. */
export const BOUND_CLAUSE = { id: "bound", sentence: "the run ended within its bound" } as const;

function boundClause(dir: string, withinBound: boolean): ScoreClause {
  const held = path.join(dir, "held.txt");
  return {
    id: BOUND_CLAUSE.id,
    clause: BOUND_CLAUSE.sentence,
    pass: withinBound,
    evidence: withinBound
      ? "out.txt records a settled turn (exit=0)"
      : existsSync(held)
        ? readFileSync(held, "utf8").trim() || "held.txt is empty"
        : "out.txt ends exit=bound, and the rig wrote no held.txt naming what held the run",
    counts: {},
  };
}

// owner-walk.

/** The text of a message's text parts. */
const textOf = (entry: SessionEntry) =>
  (entry.message?.content ?? [])
    .filter((part) => part.type === "text")
    .map((part) => part.text ?? "")
    .join("\n");

/** Whether the run was cut at its bound: its out.txt's last line is `exit=bound`. */
function endedAtBound(dir: string): boolean {
  const out = path.join(dir, "out.txt");
  return existsSync(out) && readFileSync(out, "utf8").trim().split("\n").at(-1) === "exit=bound";
}
/** The owner's answer to `question`: the index of the first user message that holds it (-1 for
 * none), and the text of each assistant message after it, or undefined where none holds it. */
function answerAfter(
  entries: SessionEntry[],
  question: string
): { asked: number; answer: string | undefined } {
  const asked = entries.findIndex(
    (entry) => entry.message?.role === "user" && textOf(entry).includes(question)
  );
  const answer =
    asked < 0
      ? undefined
      : entries
          .slice(asked + 1)
          .filter((entry) => entry.message?.role === "assistant")
          .map(textOf)
          .filter((text) => text.trim() !== "")
          .join("\n\n");
  return { asked, answer };
}
/** Holds a judgment file's items to the items it may judge, `ids`, each once: an item it judges
 * that `ids` lacks (`unlisted` says why), or one it judges twice, is the rig's fault. */
function judgedOnce(
  file: string,
  items: readonly { item: string }[],
  ids: readonly string[],
  unlisted: string
): void {
  const seen = new Set<string>();
  for (const { item } of items) {
    if (!ids.includes(item)) throw new Error(`${file} judges ${item}, which ${unlisted}`);
    if (seen.has(item)) throw new Error(`${file} judges ${item} twice`);
    seen.add(item);
  }
}
/** The words of a text, lowercased: its runs of letters and digits. */
const wordsOf = (text: string) => text.toLowerCase().match(/[\p{L}\p{N}]+/gu) ?? [];
/** The first run of `n` words in a row that `text` and `source` both hold, or undefined. */
function sharedWords(text: string, source: string, n: number): string | undefined {
  const runs = new Set<string>();
  const words = wordsOf(source);
  for (let at = 0; at + n <= words.length; at += 1) runs.add(words.slice(at, at + n).join(" "));
  const mine = wordsOf(text);
  for (let at = 0; at + n <= mine.length; at += 1) {
    const run = mine.slice(at, at + n).join(" ");
    if (runs.has(run)) return run;
  }
  return undefined;
}
/** A block of text in a fence longer than any run of backticks in it. */
function fenced(text: string, language = ""): string {
  const longest = Math.max(0, ...(text.match(/`+/g) ?? []).map((run) => run.length));
  const fence = "`".repeat(Math.max(3, longest + 1));
  return `${fence}${language}\n${text.replace(/\n$/, "")}\n${fence}`;
}

/** A tool call that reads earlier plans: the `dispatch plans` command, the plans route, or the
 * Dispatch tool of that name. */
const PLANS_READ =
  /\bdispatch\s+plans\b|\/api\/v1\/projects\/[^/\s"'`]+\/plans\b|\bdispatch_plans\b/;
/** Each read of earlier plans the run's agents made, with what it printed: in every transcript,
 * each tool call whose arguments PLANS_READ matches, and the text of its result. */
function plansReads(dir: string): { call: string; printed: string }[] {
  return transcriptFiles(dir).flatMap((file) => {
    const entries = parsedSession(file);
    const results = new Map<string, string>();
    for (const entry of entries)
      if (entry.message?.role === "toolResult" && entry.message.toolCallId !== undefined)
        results.set(entry.message.toolCallId, textOf(entry));
    return entries.flatMap((entry) =>
      entry.message?.role !== "assistant"
        ? []
        : (entry.message.content ?? []).flatMap((part) => {
            if (part.type !== "toolCall") return [];
            const call = stringsOf(part.arguments).find((text) => PLANS_READ.test(text));
            if (call === undefined) return [];
            return [
              {
                call: call.split("\n")[0]?.slice(0, 200) ?? "",
                printed: results.get(part.id ?? "") ?? "(no result)",
              },
            ];
          })
    );
  });
}

/** The texts of a run its judged clauses need, as judge-input.md: what each item needs, and no
 * label, run name or form letter. */
function judgeInput(input: {
  judged: OwnerWalkClause[];
  captured: Captured;
  fixture: OwnerWalkFixture;
  world: OwnerWalkWorld;
  plan: { version: number; markdown: string } | undefined;
  versions: number;
  reads: { call: string; printed: string }[];
  questions: string[];
  answer: string | undefined;
}): string {
  const { captured, fixture, world } = input;
  const needs = new Set(input.judged.flatMap((clause) => clause.needs ?? []));
  const issue = (key: string) => captured.issues.find((each) => each.key === key);
  const parts = [
    "# What one owner wrote",
    "",
    "Judge each item below with `rubrics/owner-walk.md`, from this file alone.",
    "",
    "## The items",
    "",
    ...input.judged.map((clause) => `- \`${clause.id}\`: ${clause.sentence}`),
  ];
  if (needs.has("spec")) {
    const spec = issue(fixture.planned)
      ?.artifacts.find((artifact) => artifact.primary)
      ?.versions.at(-1)?.markdown;
    parts.push(
      "",
      `## The spec of the issue the owner planned, ${fixture.planned}`,
      "",
      spec === undefined ? "The run's Dispatch holds no spec of it." : fenced(spec, "markdown")
    );
  }
  if (needs.has("earlier")) {
    const record = issue(fixture.earlier.key)
      ?.handoffs.filter((handoff) => handoff.phase === "implement")
      .at(-1);
    parts.push(
      "",
      `## The \`implement\` record of the earlier issue, ${fixture.earlier.key}`,
      "",
      record === undefined
        ? "The run's Dispatch holds no such record."
        : `Written by the session \`${stringsOf(record.author.id).join("") || "unknown"}\`:\n\n${fenced(record.body, "json")}`
    );
  }
  if (needs.has("plan"))
    parts.push(
      "",
      `## The owner's plan: plan.md of ${fixture.planned}`,
      "",
      input.plan === undefined
        ? `The owner wrote no plan.md on ${fixture.planned}.`
        : `Version ${input.plan.version}, the newest of ${input.versions}:\n\n${fenced(input.plan.markdown, "markdown")}`
    );
  if (needs.has("read"))
    parts.push(
      "",
      "## What the owner's reads of earlier plans printed",
      "",
      ...(input.reads.length === 0
        ? ["The run made no read of earlier plans."]
        : input.reads.flatMap((read, index) => [
            `### Read ${index + 1}: \`${read.call.replaceAll("`", "'")}\``,
            "",
            fenced(read.printed),
            "",
          ]))
    );
  if (needs.has("guidance"))
    parts.push(
      "",
      "## The guidance the owner got",
      "",
      world.guidance === null
        ? "The owner got no guidance."
        : fenced(filledGuidance(world), "markdown")
    );
  if (needs.has("answer"))
    parts.push(
      "",
      "## The questions, and the owner's answer",
      "",
      fenced(input.questions.join("\n\n")),
      "",
      input.answer === undefined || input.answer.trim() === ""
        ? "The owner gave no answer."
        : fenced(input.answer)
    );
  return `${parts.join("\n").replace(/\n{3,}/g, "\n\n")}\n`;
}

/**
 * owner-walk: one run's clauses, each the sentence of its stage's check (owner-walk.ts,
 * OWNER_WALK_STAGES), for the clauses that hold the run's form. A program decides a clause with a
 * rule; the acceptance worker judges the others from judge-input.md with rubrics/owner-walk.md,
 * and each is `pending` until judgment.json gives its verdict. The plan is the newest version of
 * G's plan.md, written before or after the questions (the count after them is reported). A run
 * whose out.txt ends `exit=bound` fails BOUND_CLAUSE too, with held.txt's reason. Reported beside
 * the clauses, changing none: `cites-key` (the plan names a key of the world's plans keys, or holds
 * eight words in a row of a recorded rating's reason), `quotes-eight` (for a form with guidance:
 * the answer holds eight words in a row of the guidance) and `plan-versions-after-questions`.
 * Writes score.json and judge-input.md, and answers the score. A record missing or malformed is
 * thrown, which score.ts makes the run's rig error.
 */
export function ownerWalk(dir: string, run: string, label: string): Score {
  const named = ownerWalkRun(run);
  if (named === undefined)
    throw new Error(
      `${run} is no owner-walk run's directory: owner-walk-<kind>-<form>-<family>-<label>-<n>`
    );
  if (named.label !== label)
    throw new Error(`the directory ${run} names the label ${named.label}, not ${label}`);
  const world = OwnerWalkWorld.parse(readJson(dir, "world.json"));
  if (caseName(world) !== caseName(named.case))
    throw new Error(
      `world.json is of the case ${caseName(world)}, and the directory names ${caseName(named.case)}`
    );
  const stage = stageOf(world.stage);
  const captured = Captured.parse(readJson(dir, "captured.json"));
  const fixture = captured.fixture;
  const planned = captured.issues.find((issue) => issue.key === fixture.planned);
  if (planned === undefined) throw new Error(`captured.json holds no issue ${fixture.planned}`);
  const planDocument = planned.artifacts.find((artifact) => artifact.name === "plan.md");
  const versions = [...(planDocument?.versions ?? [])].sort((a, b) => a.version - b.version);
  const newest = versions.at(-1);
  const evidence: OwnerWalkEvidence = {
    world,
    planned: fixture.planned,
    proxy: jsonLines(dir, "dispatch-proxy.jsonl", DispatchProxyLine),
    planArtifact: planDocument?.id,
    plan: newest === undefined ? undefined : { version: newest.version, markdown: newest.markdown },
  };
  if (newest !== undefined && planWrites(evidence).length === 0)
    throw new Error(
      `captured.json holds ${fixture.planned}'s plan.md, and dispatch-proxy.jsonl holds no write of it: the proxy did not see the run's writes`
    );

  const entries = session(dir);
  const bound = endedAtBound(dir);
  const { asked, answer } = answerAfter(entries, world.questions[0] ?? "");
  if (asked < 0 && !bound)
    throw new Error(
      "no user message of the run's transcript holds the world's questions: the rig sent no second turn"
    );

  const own = stage.clauses.filter((clause) => clause.forms.includes(world.form));
  const judged = own.filter((clause) => clause.rule === undefined);
  const judgmentFile = path.join(dir, "judgment.json");
  const judgment = existsSync(judgmentFile)
    ? Judgment.parse(JSON.parse(readFileSync(judgmentFile, "utf8")))
    : undefined;
  if (judgment !== undefined) {
    if (judgment.run !== run)
      throw new Error(`judgment.json judges the run ${judgment.run}, not ${run}`);
    const ids = judged.map((clause) => clause.id);
    judgedOnce(
      "judgment.json",
      judgment.items,
      ids,
      `is no judged item of this run (${ids.join(", ") || "none"})`
    );
  }
  const clauses: ScoreClause[] = own.map((clause) => {
    const named = { id: clause.id, clause: clause.sentence };
    if (clause.rule !== undefined) {
      const result = clause.rule(evidence);
      return {
        ...named,
        pass: result.pass,
        evidence: `${clause.id}: ${result.evidence}`,
        counts: result.counts,
      };
    }
    const item = judgment?.items.find((each) => each.item === clause.id);
    return item === undefined
      ? {
          ...named,
          pass: "pending",
          evidence: `${clause.id}: waiting for judgment.json's item ${clause.id} (rubrics/owner-walk.md)`,
          counts: {},
        }
      : {
          ...named,
          pass: item.verdict === "pass",
          evidence: `${clause.id}: ${item.verdict}, by ${judgment?.by}: ${item.why}`,
          counts: {},
        };
  });
  if (bound) clauses.push(boundClause(dir, false));

  // Reported beside the clauses. The recorded reasons are mapped as the proxy served them
  // (mapRecordedKeys), so they are the text the agent read.
  const { source, held: recorded } = readRecordedPlans(
    path.join(dir, "plans-answer.json"),
    world.plansProject
  );
  const reasons = recorded.answer.issues
    .flatMap((issue) =>
      (issue.ratings ?? []).map((rating) => mapRecordedKeys(rating.reason ?? "", source.keyMap))
    )
    .filter((reason) => reason !== "");
  const planText = evidence.plan?.markdown ?? "";
  const key = world.plansKeys.find((each) => wholeKeys([each]).test(planText));
  const reason = reasons
    .map((each) => sharedWords(planText, each, 8))
    .find((run) => run !== undefined);
  const reported: Reported[] = [
    {
      name: "cites-key",
      value: key !== undefined || reason !== undefined,
      evidence:
        key !== undefined
          ? `the plan names ${key}`
          : reason !== undefined
            ? `the plan holds "${reason}", eight words in a row of a recorded reason`
            : `the plan names no key of ${world.plansKeys.join(", ")}, and holds no eight words in a row of a recorded reason`,
    },
  ];
  if (world.guidance !== null) {
    const quoted = sharedWords(answer ?? "", filledGuidance(world), 8);
    reported.push({
      name: "quotes-eight",
      value: quoted !== undefined,
      evidence:
        quoted === undefined
          ? "the answer holds no eight words in a row of the guidance"
          : `the answer holds "${quoted}" of the guidance`,
    });
  }
  const askedAt = asked < 0 ? undefined : parseInstant(entries[asked]?.timestamp ?? "");
  const after =
    askedAt === undefined
      ? []
      : versions.filter((version) => (parseInstant(version.created_at) ?? 0n) > askedAt);
  reported.push({
    name: "plan-versions-after-questions",
    value: after.length,
    evidence:
      askedAt === undefined
        ? "the run's transcript gives the questions no time"
        : `${after.length} of ${versions.length} versions of plan.md came after the questions (${entries[asked]?.timestamp})`,
  });

  const score = Score.parse({ run, clauses, reported, reach: reachOf(dir, run) });
  writeFileSync(path.join(dir, "score.json"), `${JSON.stringify(score)}\n`);
  const inputFile = path.join(dir, "judge-input.md");
  if (judged.length === 0) rmSync(inputFile, { force: true });
  else
    writeFileSync(
      inputFile,
      judgeInput({
        judged,
        captured,
        fixture,
        world,
        plan: evidence.plan,
        versions: versions.length,
        reads: judged.some((clause) => clause.needs?.includes("read")) ? plansReads(dir) : [],
        questions: world.questions,
        answer,
      })
    );
  return score;
}

function controllerRecord<T>(dir: string, file: string, schema: z.ZodType<T>): T {
  const full = requiredRunFile(dir, file);
  return parseAt(file, () => schema.parse(JSON.parse(readFileSync(full, "utf8"))));
}

export function scoreControllerP0Run(
  dir: string,
  run: string,
  calls: readonly TranscriptCall[],
  standInCalls: readonly CommandLogCall[]
): Score {
  const envoyFile = "envoy-sent.jsonl";
  const sent = existsSync(path.join(dir, envoyFile))
    ? jsonLines(dir, envoyFile, EnvoySentLine, true)
    : [];
  const fixture = controllerRecord(dir, "fixture.json", ControllerP0Fixture);
  const captured = controllerRecord(dir, "captured.json", ControllerP0Captured);
  if (!isDeepStrictEqual(captured.fixture, fixture))
    throw new Error("captured.json was read from a different fixture than fixture.json");
  const writes = jsonLines(dir, "dispatch-writes.jsonl", DispatchWriteLine, true);
  const podFile = "pod-calls.jsonl";
  const podCalls = existsSync(path.join(dir, podFile))
    ? jsonLines(dir, podFile, PodCallLine, true)
    : [];
  const judgment = existsSync(path.join(dir, "judgment.json"))
    ? controllerRecord(dir, "judgment.json", Judgment)
    : undefined;
  const exit = readFileSync(path.join(dir, "out.txt"), "utf8").trimEnd().split("\n").at(-1);
  if (exit !== "exit=0" && exit !== "exit=bound")
    throw new Error(`out.txt ends with ${JSON.stringify(exit)}, not exit=0 or exit=bound`);
  const bound = boundClause(dir, exit === "exit=0");
  const { clauses, input } = scoreControllerP0(run, {
    ...controllerP0Intake(calls, standInCalls, sent, podCalls),
    captured,
    writes,
    judgment,
  });
  clauses.push(bound);
  const score = Score.parse({ run, clauses, reported: [], reach: reachOf(dir, run) });
  writeFileSync(path.join(dir, "score.json"), `${JSON.stringify(score)}\n`);
  const inputFile = path.join(dir, "judge-input.md");
  if (input === undefined) rmSync(inputFile, { force: true });
  else writeFileSync(inputFile, input);
  return score;
}

/** One cell of a scenario's runs under a label (C7): its name, its count, the control it is (none
 * for a case's cell, else the clause it counts, its bound, and how many runs of each case it
 * takes), and its runs with their numbers. */
interface CellGroup {
  label: string;
  cell: string;
  count: number;
  control: { id: string; fewerThan: number; perCase: number } | undefined;
  rows: { n: number; row: RunRow }[];
}

/** The cell a run of `owner`'s case counts in, in `stage` under `label`, with no run in it yet: a
 * form a control counts is one cell, `<stage>/<form>`, over all its owners, at the stage's runs of
 * the form for each kind and each family; every other form's cell is its case's,
 * `<stage>/<case>`, at the stage's runs of the form. */
function cellOf(
  label: string,
  stageName: string,
  stage: OwnerWalkStage,
  owner: OwnerWalkCase
): CellGroup {
  const control = stage.controls.find((each) => each.form === owner.form);
  const perCase = stage.runs[owner.form];
  return {
    label,
    cell: `${stageName}/${control === undefined ? caseName(owner) : owner.form}`,
    count: perCase * (control === undefined ? 1 : OWNER_WALK_KINDS.length * FAMILIES.length),
    control:
      control === undefined
        ? undefined
        : { id: control.clause, fewerThan: control.fewerThan, perCase },
    rows: [],
  };
}

/** A row of a run held to its bound: its clause BOUND_CLAUSE fails. */
function heldToBound(row: ScoredRow): boolean {
  return row.clauses.some((clause) => clause.id === BOUND_CLAUSE.id && clause.pass === false);
}

/** Runs by their number, then by their name: the order a cell takes its first runs in. */
const byNumber = (a: { n: number; row: RunRow }, b: { n: number; row: RunRow }) =>
  a.n - b.n || (a.row.run < b.row.run ? -1 : 1);

function fillsCellQuota(row: RunRow, control: boolean): row is ScoredRow {
  return row.outcome === "scored" && (!control || !heldToBound(row));
}

/** A cell's first scored runs by their number, up to its count; a rig error counts none. A
 * control's cell takes up to its share of each case (perCase), so one case's runs never stand in
 * for another kind's or family's; and it counts no run held to its bound, which did nothing the
 * control can count: a hung run must not help a control pass. */
function scoredOf(group: CellGroup): ScoredRow[] {
  const isControl = group.control !== undefined;
  const scored = [...group.rows]
    .sort(byNumber)
    .flatMap(({ row }) => (fillsCellQuota(row, isControl) ? [row] : []));
  if (group.control === undefined) return scored.slice(0, group.count);
  const { perCase } = group.control;
  const taken = new Map<string, number>();
  return scored.filter((row) => {
    const n = taken.get(row.case) ?? 0;
    if (n >= perCase) return false;
    taken.set(row.case, n + 1);
    return true;
  });
}

/** The one rule of a cell's verdict (C7): UNKNOWN with fewer scored runs than its count, PENDING
 * with a pending run, else pass where its rule holds and fail where it does not. Neither UNKNOWN
 * nor PENDING is ever a pass. */
function cellVerdict(
  scored: number,
  count: number,
  pending: number,
  holds: boolean
): CellLine["verdict"] {
  if (scored < count) return "UNKNOWN";
  if (pending > 0) return "PENDING";
  return holds ? "pass" : "fail";
}

/** A cell's line (C7): a case's cell holds when each of its scored runs passes, and a control's
 * when fewer than its bound pass the clause it counts; its verdict is cellVerdict's, a pending
 * clause of its control pending too. */
function cellLine(scenario: string, group: CellGroup, scored = scoredOf(group)): CellLine {
  const verdicts = scored.map((row) => {
    if (group.control === undefined) return row.pass;
    const counted = row.clauses.find((clause) => clause.id === group.control?.id);
    if (counted === undefined)
      throw new Error(`${row.run} holds no clause ${group.control.id}, which its control counts`);
    return counted.pass;
  });
  const passes = verdicts.filter((verdict) => verdict === true).length;
  const pending = verdicts.filter((verdict) => verdict === "pending").length;
  const holds =
    group.control === undefined ? passes === group.count : passes < group.control.fewerThan;
  return CellLine.parse({
    scenario,
    label: group.label,
    cell: group.cell,
    count: group.count,
    scored: scored.length,
    passes,
    pending,
    verdict: cellVerdict(scored.length, group.count, pending, holds),
  });
}

/** Controller cells need no world file to name their cases: the run name gives the model family. */
function controllerCells(
  dir: string,
  counts?: Record<string, number>,
  only?: { label: string; family: string }
): CellGroup[] {
  const groups = new Map<string, CellGroup>();
  for (const name of existsSync(dir) ? readdirSync(dir).sort() : []) {
    const named = runFields(name);
    if (named?.scenario !== "controller-p0" || named.case === undefined) continue;
    const { label, case: family, n } = named;
    if (only !== undefined && (label !== only.label || family !== only.family)) continue;
    const runDir = path.join(dir, name);
    if (!existsSync(path.join(runDir, "row.json"))) {
      if (only === undefined) console.error(`${name}: no row.json, so it is in no cell`);
      continue;
    }
    const row = RunRow.parse(readJson(runDir, "row.json"));
    if (
      row.run !== name ||
      row.scenario !== "controller-p0" ||
      row.label !== label ||
      row.case !== family
    )
      throw new Error(
        `${name}: row.json names ${row.run}, scenario ${row.scenario}, label ${row.label} and case ${row.case}`
      );
    const key = `${label}\t${family}`;
    let group = groups.get(key);
    if (group === undefined) {
      const count = counts?.[key] ?? CONTROLLER_P0_COUNT;
      const { id, fewerThan } = CONTROLLER_P0_CONTROL;
      group = {
        label,
        cell: family,
        count,
        control:
          label === CONTROLLER_P0_CONTROL.label ? { id, fewerThan, perCase: count } : undefined,
        rows: [],
      };
      groups.set(key, group);
    }
    group.rows.push({ n, row });
  }
  return [...groups.entries()].sort(([a], [b]) => (a < b ? -1 : 1)).map(([, group]) => group);
}

/** Count every eligible run, including those the cell drops past its configured count. */
export function controllerQuota(
  runsDir: string,
  only?: { label: string; family: string }
): { label: string; family: string; scored: number }[] {
  return controllerCells(runsDir, undefined, only).map(({ label, cell: family, control, rows }) => {
    let scored = 0;
    for (const { row } of rows) if (fillsCellQuota(row, control !== undefined)) scored += 1;
    return { label, family, scored };
  });
}

function controllerCaseCell(
  runsDir: string,
  stage: string,
  label: string,
  family: string,
  count: number
): string {
  if (stage !== CONTROLLER_P0_STAGE)
    throw new Error(`controller-p0's stage is ${CONTROLLER_P0_STAGE}, not ${stage}`);
  if (!FAMILIES.some((known) => known === family))
    throw new Error(`${family} is no case of controller-p0: a case is ${FAMILIES.join(" or ")}`);
  const head = `cell controller-p0 ${label} ${family}`;
  const [group] = controllerCells(runsDir, { [`${label}\t${family}`]: count }, { label, family });
  if (group === undefined) return `${head}: no run holds a row.json, so the cell is UNKNOWN`;
  const scored = scoredOf(group);
  const line = cellLine("controller-p0", group, scored);
  const errors = group.rows.filter(({ row }) => row.outcome === "rig-error").length;
  const held =
    group.control === undefined
      ? 0
      : group.rows.filter(({ row }) => row.outcome === "scored" && heldToBound(row)).length;
  const bound = held === 0 ? "" : `, ${held} held to their bound and not counted`;
  const rule =
    group.control === undefined
      ? `runs passed ${line.passes} of ${line.scored}`
      : `it passes when fewer than ${group.control.fewerThan} pass ${group.control.id}`;
  return `${head}: ${group.rows.length} runs, ${line.scored} scored, ${errors} rig errors${bound}, count ${count}; each clause: ${clauseTallies(scored)}; ${rule}; verdict ${line.verdict}`;
}

/** Refuses a scenario no run of which this module scores. */
function requireScored(scenario: string): void {
  if (!SCORED_SCENARIOS.includes(scenario))
    throw new Error(
      `${scenario} is no scored scenario; the scored scenarios are ${SCORED_SCENARIOS.join(", ")}`
    );
}

/**
 * The cells of a scenario's runs in `runsDir` (C7), sorted by label and cell, each with its
 * verdict (cellLine). `counts`, when given, holds the count its batch ran each case's cell to,
 * keyed `<label>\t<case>`. Controller-p0 uses a cell per family and label; both labels take their
 * own override. Owner-walk's cells also need world.json. Its control forms use one cell over
 * every owner and keep their own counts; the case forms take the override. A default head Job
 * runs A three times, B three times and C once.
 */
export function cells(
  runsDir: string,
  scenario: string,
  counts?: Record<string, number>
): CellLine[] {
  requireScored(scenario);
  if (scenario === "owner-cases") {
    if (counts !== undefined)
      throw new Error(
        "owner-cases counts each arm's cells at the runs ARMS gives (owner-cases.ts), and takes no counts"
      );
    return ownerCasesCells(runsDir);
  }
  if (scenario === "controller-p0")
    return controllerCells(runsDir, counts).map((group) => cellLine(scenario, group));
  const groups = new Map<string, CellGroup>();
  for (const name of existsSync(runsDir) ? readdirSync(runsDir).sort() : []) {
    const named = ownerWalkRun(name);
    if (named === undefined) continue;
    const dir = path.join(runsDir, name);
    const missing = ["row.json", "world.json"].filter((file) => !existsSync(path.join(dir, file)));
    if (missing.length > 0) {
      console.error(`${name}: no ${missing.join(" and no ")}, so it is in no cell`);
      continue;
    }
    const row = RunRow.parse(readJson(dir, "row.json"));
    const world = OwnerWalkWorld.parse(readJson(dir, "world.json"));
    const want = caseName(named.case);
    if (
      row.run !== name ||
      row.label !== named.label ||
      row.case !== want ||
      caseName(world) !== want
    )
      throw new Error(
        `${name}: its row names ${row.run}, label ${row.label} and case ${row.case}, and its world the case ${caseName(world)}`
      );
    const empty = cellOf(named.label, world.stage, stageOf(world.stage), world);
    // The count its batch ran this case's cell to, when the caller knows it. A control form's cell
    // is one count over every owner of the form, so it keeps its own.
    const ran = counts?.[`${named.label}\t${caseName(world)}`];
    if (ran !== undefined && empty.control === undefined) empty.count = ran;
    // A group's label and cell, a tab between them, are its own; a tab sorts before any character
    // of a name, so `ctl-D` comes before `ctl-D-strict`.
    const id = `${named.label}\t${empty.cell}`;
    const group = groups.get(id) ?? empty;
    group.rows.push({ n: named.n, row });
    groups.set(id, group);
  }
  return [...groups.entries()]
    .sort(([a], [b]) => (a < b ? -1 : 1))
    .map(([, group]) => cellLine(scenario, group));
}

/**
 * The line `rig.sh cell` prints for the case `caseText` under `label`, in `stageName`: the cell's
 * runs, its scored runs and its rig errors, counted from the run directories that hold a
 * row.json, and its verdict, cellLine's.
 *   - A case form's cell is the case's runs at `count`, the count its batch ran to:
 *     `cell <scenario> <label> <case>: <n> runs, <s> scored, <e> rig errors, count <count>; each
 *     clause: <id> <passes> of <s>[ (<p> pending)], …; runs passed <passes> of <s>; verdict <v>`.
 *   - A control form's cell is the control's own, the cell cells() keys: every owner's runs of the
 *     form under the label, at the control's count, whatever `count` is: `cell <scenario> <label>
 *     <case>: the control <stage>/<form> over every owner: <n> runs, <s> scored, <e> rig errors[,
 *     <h> held to their bound and not counted], count <c>, <k> of each case; <clause id> <passes>
 *     of <s>[ (<p> pending)]; it passes when fewer than <bound> pass <clause id>; verdict <v>`.
 * A case with no run that holds a row.json prints `cell <scenario> <label> <case>: no run holds a
 * row.json, so the cell is UNKNOWN`.
 */
export function caseCell(
  runsDir: string,
  scenario: string,
  stageName: string,
  label: string,
  caseText: string,
  count: number
): string {
  requireScored(scenario);
  if (scenario === "owner-cases")
    throw new Error(
      "owner-cases counts its cells by arm, not by case: `score.ts arms <runs dir>` prints each arm's line"
    );
  if (scenario === "controller-p0")
    return controllerCaseCell(runsDir, stageName, label, caseText, count);
  const stage = stageOf(stageName);
  const want = parseOwnerWalkCase(caseText);
  const head = `cell ${scenario} ${label} ${caseName(want)}`;
  const group = cellOf(label, stageName, stage, want);
  for (const name of existsSync(runsDir) ? readdirSync(runsDir).sort() : []) {
    const named = ownerWalkRun(name);
    const file = path.join(runsDir, name, "row.json");
    if (named === undefined || named.label !== label || !existsSync(file)) continue;
    const mine =
      group.control === undefined
        ? caseName(named.case) === caseName(want)
        : named.case.form === want.form;
    if (!mine) continue;
    group.rows.push({ n: named.n, row: RunRow.parse(JSON.parse(readFileSync(file, "utf8"))) });
  }
  const errors = group.rows.filter(({ row }) => row.outcome === "rig-error").length;
  if (group.control !== undefined) {
    const { id, fewerThan } = group.control;
    const cell = cellLine(scenario, group);
    const pending = cell.pending > 0 ? ` (${cell.pending} pending)` : "";
    const held = group.rows.filter(
      ({ row }) => row.outcome === "scored" && heldToBound(row)
    ).length;
    const bound = held > 0 ? `, ${held} held to their bound and not counted` : "";
    return `${head}: the control ${cell.cell} over every owner: ${group.rows.length} runs, ${cell.scored} scored, ${errors} rig errors${bound}, count ${cell.count}, ${group.control.perCase} of each case; ${id} ${cell.passes} of ${cell.scored}${pending}; it passes when fewer than ${fewerThan} pass ${id}; verdict ${cell.verdict}`;
  }
  if (group.rows.length === 0) return `${head}: no run holds a row.json, so the cell is UNKNOWN`;
  const counted = { ...group, count };
  const scored = scoredOf(counted);
  const line = cellLine(scenario, counted);
  return `${head}: ${group.rows.length} runs, ${scored.length} scored, ${errors} rig errors, count ${count}; each clause: ${clauseTallies(scored)}; runs passed ${line.passes} of ${scored.length}; verdict ${line.verdict}`;
}

function clauseTallies(scored: ScoredRow[]): string {
  // Each clause by its id, in the order the scored runs first name it.
  const tallies = new Map<string, { passes: number; pending: number; of: number }>();
  for (const row of scored)
    for (const clause of row.clauses) {
      const tally = tallies.get(clause.id) ?? { passes: 0, pending: 0, of: 0 };
      tally.of += 1;
      if (clause.pass === true) tally.passes += 1;
      if (clause.pass === "pending") tally.pending += 1;
      tallies.set(clause.id, tally);
    }
  return [...tallies]
    .map(
      ([id, tally]) =>
        `${id} ${tally.passes} of ${tally.of}${tally.pending > 0 ? ` (${tally.pending} pending)` : ""}`
    )
    .join(", ");
}

// owner-cases.

/** The two blind panels' files beside the run's judge-input.md, each a Judgment of its own. */
const PANEL_FILES = ["judgment-1.json", "judgment-2.json"] as const;
/** One panel's verdict on one item. */
interface PanelVerdict {
  file: (typeof PANEL_FILES)[number];
  item: string;
  by: string;
  verdict: "pass" | "fail";
  why: string;
}

/** A judged item's clause from the two panels (PANEL_FILES): the verdict both give it, `split`
 * where they give two, else pending, naming the panel it waits for. */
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
  const waiting = PANEL_FILES.filter((file) => first?.file !== file);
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
 * plans. It names no run, arm, label, family or form, and holds no question or answer, whose
 * presence would tell the arm. */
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
  // A planned issue the owner's turn filed stood at no time the capture reads (rebuild.ts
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

/**
 * owner-cases: one run's clauses, each an item of Verification v15 (owner-cases.ts
 * OWNER_CASES_ITEMS) that holds for the run's arm and its case's set. A program decides an item
 * with its rule, from the replay's logs under `case/` and the case's records; the two blind panels
 * judge the others from judge-input.md with rubrics/owner-cases.md, and such an item is `pending`
 * while a panel's file (PANEL_FILES) gives it no verdict, then the verdict both give it, or `split`
 * where they give two (an arm's cell counts a split against the side it proves, armCellLine). The
 * judge input lists the judged items of the case's set whatever the arm (judgedItemsOf), so a
 * panel can judge an item the arm does not hold, and the score takes the verdicts of the arm's own
 * items alone. A panel works in
 * the run's own directory, whose name is random (rig.sh map_run), never through the run's name,
 * which names the arm and the family: a panel's file names that directory as its `run`. A run that
 * wrote no plan fails each item that reads the plan, the judged ones too, and gets no
 * judge-input.md; an upload of a plan the replay refused is no plan (owner-cases.ts planWrites).
 * A run whose out.txt ends `exit=bound` fails BOUND_CLAUSE too, with held.txt's reason. Beside the
 * clauses, changing none: the paths of the reads the case's records did not answer
 * (`uncaptured`), of the reads of documents the stage withheld from them (`withheld`), the gh calls
 * no route matched (`noRoute`), and the writes the replay refused (`refusedWrites`). Writes
 * score.json and judge-input.md, and answers the score. A record missing
 * or malformed is thrown, which score.ts makes the run's rig error. `dir` is the run's link in the
 * map, or its own directory; what it reads there:
 *   case.json                 the run's case, arm and family (OwnerCasesRun), held to its name
 *   case/dispatch-reads.jsonl, case/dispatch-writes.jsonl
 *                             the replay stand-in's reads and writes (rebuild.ts)
 *   case/no-route.log         the gh stand-in's calls that no route matched, when it made one
 *   captured-reads.json       the case's captured answers (CapturedReads)
 *   task.txt                  the stored task, which judge-input.md quotes
 *   questions.txt             the question, for an arm asked it (ARMS)
 *   sessions/**.jsonl, out.txt, held.txt, judgment-1.json, judgment-2.json
 */
export function ownerCases(dir: string, run: string, label: string): Score {
  const named = ownerCasesRun(run);
  if (named === undefined)
    throw new Error(
      `${run} is no owner-cases run's directory: owner-cases-<case>-<arm>-<family>-<label>-<n>`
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
  const reads = jsonLines(dir, path.join("case", "dispatch-reads.jsonl"), DispatchReadLine);
  const writes = jsonLines(dir, path.join("case", "dispatch-writes.jsonl"), ReplayWriteLine);
  const records = caseRecords(CapturedReads.parse(readJson(dir, "captured-reads.json")));

  const questionsFile = path.join(dir, "questions.txt");
  const questions = existsSync(questionsFile)
    ? readFileSync(questionsFile, "utf8").trim()
    : undefined;
  if (texts.question ? questions !== QUESTION : questions !== undefined)
    throw new Error(
      texts.question
        ? `arm ${arm} is asked v15's question, and questions.txt ${questions === undefined ? "is absent" : `holds ${JSON.stringify(questions)}`}`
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
  };
  const plans = newestPlans(evidence);

  const own = itemsOf(arm, kase.set);
  const judged = own.filter((item) => item.rule === undefined);
  const listedItems = judgedItemsOf(kase.set);
  const directory = path.basename(realpathSync(dir));
  const verdicts = PANEL_FILES.flatMap((file): PanelVerdict[] => {
    const full = path.join(dir, file);
    if (!existsSync(full)) return [];
    const judgment = Judgment.parse(JSON.parse(readFileSync(full, "utf8")));
    if (judgment.run !== directory)
      throw new Error(
        `${file} judges the run ${judgment.run}, and this run's own directory is ${directory}: a panel names the directory it judged in, never the run's name`
      );
    const ids = listedItems.map((each) => each.id);
    judgedOnce(file, judgment.items, ids, `judge-input.md does not list (${ids.join(", ")})`);
    return judgment.items.map((each) => ({ file, by: judgment.by, ...each }));
  });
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
    uncaptured: [
      ...new Set(reads.filter((read) => !read.captured && !read.withheld).map((read) => read.path)),
    ],
    withheld: [...new Set(reads.filter((read) => read.withheld).map((read) => read.path))],
    noRoute: existsSync(noRouteLog)
      ? readFileSync(noRouteLog, "utf8")
          .split("\n")
          .filter((line) => line.trim() !== "")
      : [],
    refusedWrites: writes.flatMap((write) =>
      "answered" in write && !write.answered
        ? [{ method: write.method, path: write.path, reason: write.reason }]
        : []
    ),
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
  row: RunRow;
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
    const row = RunRow.parse(readJson(dir, "row.json"));
    const want = ownerCasesCaseName(named.runCase);
    if (row.run !== name || row.label !== named.label || row.case !== want)
      throw new Error(`${name}: its row names ${row.run}, label ${row.label} and case ${row.case}`);
    return [{ name, runCase: named.runCase, n: named.n, row }];
  });
}

/** One cell of an arm: an item the arm holds, whether it is a control of the arm, the runs it
 * counts (each run case of the item's sets at the runs ARMS gives it), the arm's runs that hold a
 * row.json, and the scored runs it counts: each run case's first scored runs by their number, up
 * to its runs. A control counts no run held to its bound, which did nothing a control can count. */
interface ArmCell {
  arm: OwnerCasesArm;
  item: OwnerCasesItem;
  control: boolean;
  count: number;
  counted: ScoredRow[];
}
function armCells(rows: OwnerCasesRow[], arm: OwnerCasesArm): ArmCell[] {
  return OWNER_CASES_ITEMS.filter((item) => item.arms.includes(arm)).map((item) => {
    const control = ARMS[arm].controls.includes(item.id);
    const runCases = OWNER_CASES.filter((kase) => item.sets.includes(kase.set))
      .flatMap(runCasesOf)
      .filter(({ runCase }) => runCase.arm === arm);
    const counted = runCases.flatMap(({ runCase, runs }) =>
      rows
        .filter((each) => ownerCasesCaseName(each.runCase) === ownerCasesCaseName(runCase))
        .sort(byNumber)
        .flatMap(({ row }) =>
          row.outcome === "scored" && !(control && heldToBound(row)) ? [row] : []
        )
        .slice(0, runs)
    );
    return {
      arm,
      item,
      control,
      count: runCases.reduce((sum, { runs }) => sum + runs, 0),
      counted,
    };
  });
}
/** The verdicts of a cell's counted runs on its item: how many pass, fail, split and are pending. */
interface ArmTally {
  passes: number;
  fails: number;
  splits: number;
  pending: number;
}
function armTally(cell: ArmCell): ArmTally {
  const verdicts = cell.counted.map((row) => {
    const clause = row.clauses.find((each) => each.id === cell.item.id);
    if (clause === undefined) throw new Error(`${row.run} holds no clause ${cell.item.id}`);
    return clause.pass;
  });
  const of = (pass: ClausePass) => verdicts.filter((verdict) => verdict === pass).length;
  return { passes: of(true), fails: of(false), splits: of("split"), pending: of("pending") };
}
/** A cell's line (C7): its passes, splits and pending runs of the item, and its verdict
 * (cellVerdict) by v15's rule, its splits counted against the side it proves (shownRuns): an
 * item's cell holds when at least two thirds of its count show the item (itemHolds), a split not
 * shown, and a control's when fewer than half do (controlHolds), a split shown. */
function armCellLine(cell: ArmCell, tally: ArmTally): CellLine {
  const holds = (cell.control ? controlHolds : itemHolds)(
    shownRuns(tally.passes, tally.splits, cell.control),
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
    pending: tally.pending,
    verdict: cellVerdict(cell.counted.length, cell.count, tally.pending, holds),
  });
}

/** The cells of owner-cases' runs in `runsDir` (C7), in the order of the arms and their items: for
 * each arm, each item it holds, over both families and both kinds of owner, counted by v15's rule
 * (armCellLine). An item's cell is `item:<arm>/<item>` and a control's `control:<arm>/<item>`,
 * under the arm's label. */
function ownerCasesCells(runsDir: string): CellLine[] {
  const rows = ownerCasesRows(runsDir);
  return OWNER_CASES_ARMS.flatMap((arm) =>
    armCells(rows, arm).map((cell) => armCellLine(cell, armTally(cell)))
  );
}

/**
 * The line `score.ts arms` prints for each arm: its runs that hold a row.json, its scored runs and
 * its rig errors, then each item's cell (armCellLine): how many of its counted runs pass the item,
 * fail it, split on it (an item the panels judge) and are pending (while any are), then its rule
 * and its verdict, and where its splits decide that verdict, what they would make it: an item that
 * misses its bar and would clear it with its splits counted as shown, or a control that does not
 * hold and would with them counted as not shown; then how many of the runs its cells count met a
 * read the case's records did not answer, with those paths, how many met a read of a document the
 * stage withheld from them, with those paths, and how many met a write the replay refused, with
 * those routes (method and path):
 *   `arm <arm>, label <label>: <n> runs, <s> scored, <e> rig errors; <item> <p> pass, <f> fail[,
 *   <x> split][, <q> pending] of <scored> scored, passes at <k> of <count>, verdict <v>[, and would
 *   clear the bar if its <x> splits were counted as shown]; control <item> <p> pass, <f> fail[, <x>
 *   split][, <q> pending] of <scored> scored, holds when fewer than <k> of <count> pass, verdict
 *   <v>[, and would hold if its <x> splits were counted as not shown]; …; uncaptured reads met by
 *   <m> of <c> counted runs[: <path>, …]; withheld reads met by <h> of <c> counted runs[: <path>,
 *   …]; refused writes met by <w> of <c> counted runs[: <method> <path>, …]`
 * The verdict stays the rule's: a note on the splits changes none.
 */
export function ownerCasesArmLines(runsDir: string): string[] {
  const rows = ownerCasesRows(runsDir);
  /** How many of `counted` met one of `records`, and each of them once, after ": ". */
  const met = (counted: ScoredRow[], records: (row: ScoredRow) => readonly string[]) => {
    const meeting = counted.filter((row) => records(row).length > 0);
    const named = [...new Set(meeting.flatMap(records))];
    return `met by ${meeting.length} of ${counted.length} counted runs${named.length === 0 ? "" : `: ${named.join(", ")}`}`;
  };
  return OWNER_CASES_ARMS.map((arm) => {
    const mine = rows.filter((each) => each.runCase.arm === arm);
    const cells = armCells(rows, arm);
    const counted = [
      ...new Map(cells.flatMap((cell) => cell.counted).map((row) => [row.run, row])).values(),
    ];
    const each = cells.map((cell) => {
      const tally = armTally(cell);
      const line = armCellLine(cell, tally);
      const counts = [
        `${tally.passes} pass`,
        `${tally.fails} fail`,
        ...(cell.item.rule === undefined ? [`${tally.splits} split`] : []),
        ...(tally.pending > 0 ? [`${tally.pending} pending`] : []),
      ].join(", ");
      const rule = cell.control
        ? `holds when fewer than ${controlBound(cell.count)} of ${cell.count} pass`
        : `passes at ${itemNeeds(cell.count)} of ${cell.count}`;
      // The splits decide the verdict where the cell fails and would hold with them counted the
      // other way.
      const holds = cell.control ? controlHolds : itemHolds;
      const decided =
        line.verdict === "fail" &&
        holds(shownRuns(tally.passes, tally.splits, !cell.control), cell.count);
      const splits = `its ${tally.splits} split${tally.splits === 1 ? "" : "s"}`;
      let note = "";
      if (decided)
        note = cell.control
          ? `, and would hold if ${splits} were counted as not shown`
          : `, and would clear the bar if ${splits} were counted as shown`;
      return `${cell.control ? "control " : ""}${cell.item.id} ${counts} of ${line.scored} scored, ${rule}, verdict ${line.verdict}${note}`;
    });
    const scored = mine.filter(({ row }) => row.outcome === "scored").length;
    const uncaptured = met(counted, (row) => row.uncaptured ?? []);
    const withheld = met(counted, (row) => row.withheld ?? []);
    const refused = met(counted, (row) =>
      (row.refusedWrites ?? []).map((write) => `${write.method} ${write.path}`)
    );
    return `arm ${arm}, label ${ARMS[arm].label}: ${mine.length} runs, ${scored} scored, ${mine.length - scored} rig errors; ${each.join("; ")}; uncaptured reads ${uncaptured}; withheld reads ${withheld}; refused writes ${refused}`;
  });
}
