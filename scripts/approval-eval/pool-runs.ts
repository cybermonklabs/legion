import { createHash } from "node:crypto";
import type { Dirent } from "node:fs";
import { mkdir, readdir, readFile, writeFile } from "node:fs/promises";
import { join } from "node:path";
import { parseArgs } from "node:util";
import {
  CannotRunError,
  count,
  counted,
  num,
  outDirectory,
  randomStream,
  readCorpus,
  signed,
  span,
  table,
  UsageError,
  whole,
} from "./corpus-io";
import {
  type AnswerRow,
  type ArmName,
  answersPath,
  finishedAtOf,
  heldAnswers,
  readAnswerRows,
  readShapes,
  type Shape,
  shapeOf,
} from "./fresh-agent";
import { OWNER_PROXY_SKILL_PATH } from "./owner-paths";
import { DEFAULT_CONFIDENCE, type Interval, regularizedIncompleteBeta } from "./stats";

/**
 * The pooled reading over several runs of one fresh-agent comparison.
 *
 * Several runs of one comparison over one case list are several observations per case, and not
 * several experiments: every run puts the same cases to the same two arms, and the runs given
 * are held to that, whatever their count - `readRun` refuses a run that answers one arm and not
 * the other, and `caseListOf` refuses runs whose case lists differ. So what a run adds is
 * another judgement of each case and not another question, and the estimator is read per case
 * and never per run:
 *
 * - each case carries the mean over the runs of the skill arm's outcome (1 where that arm
 *   agreed with the person, 0 where it did not) and the mean of the control's, and the case's
 *   difference is the first mean less the second;
 * - the pooled estimate is the mean of those case-level differences;
 * - its interval is a paired bootstrap over the case-level differences, resampling the cases
 *   with replacement, stated two-sided at 90 and at 95 per cent, with the resample count and
 *   the seed printed beside the bounds.
 *
 * The bootstrap, and not McNemar, because a case's outcome is no longer binary once several
 * runs have judged it: a case the skill arm agreed on in three runs of five carries 0.6, which
 * no 2x2 table of discordant pairs can hold, and McNemar's exact interval is built over exactly
 * that table. McNemar stays where a single run is reported, which is `fresh-agent.ts`, where
 * each case's outcome is one judgement and the table is the whole of the evidence.
 *
 * A t interval over the same case-level differences is printed beside the bootstrap one, so a
 * reader sees whether the two agree. They are two readings of one quantity and not two
 * quantities.
 *
 * **Every interval this record states names its level and its sidedness where its numbers are,
 * and every reading is stated at two levels.** A reader who meets a pair of bounds under no
 * level reads into it the level they came with, which is usually 95 per cent, and this
 * record's own level is 90. So each pair carries `two-sided at 90 per cent` or `two-sided at
 * 95 per cent` in the line it is quoted in, and both levels are stated of every reading the
 * record makes: the reading over every run, and each build's. Neither level is a flag, so a
 * reader reads the one they came for off the record rather than off the command line.
 *
 * **Both levels are read off one measurement.** The bootstrap draws its resamples once, under
 * the seed printed beside them, and takes the 90 and the 95 per cent quantiles of those same
 * resample means; the t takes one mean and one standard error of the same differences and
 * changes only its quantile. So the wider interval is the narrower one read further out on one
 * draw, which is what makes the two comparable: two draws under two seeds would have differed
 * by the draw as well as by the level, and no reader could have told which difference was
 * which.
 *
 * **No interval this record states beside an estimate excludes it.** Either reading fails to be
 * read at all on an input the command takes, and each then carries what it lacks, in the words
 * the record prints, and no bounds at all: the t interval under two case-level differences,
 * where there is no standard error to take and Student t has 0 degrees of freedom; the
 * bootstrap where the means drawn fall wholly to one side of the estimate, which `--resamples
 * 1` does whenever the one mean it draws is not the estimate itself — one resample being one
 * mean printed as both bounds — which cases that differ make possible rather than certain and
 * which one case-level difference never does. A reading read at neither level says so once,
 * naming the levels together, since the reason it carries is one reason; a draw whose narrower
 * pair alone misses the estimate states the wider pair and says of the narrower one what it
 * lacks. A pair of numbers there reads as an interval measured, and as one that excludes the
 * estimate printed above it.
 *
 * **The bootstrap holds the runs fixed.** Resampling cases says what the expected difference is
 * given these runs, and carries nothing of the variation between them. So this prints each
 * run's own difference, their range and their standard deviation beside the pooled interval,
 * and says in words that the pooled interval does not include that spread. Each build of
 * several runs prints that same spread over its own runs in its own section, so a reader of one
 * build's reading reads its spread there and does not take the table of every run apart by hand.
 *
 * **One run is an input too.** The command pools whatever runs `--run` names, down to one, so
 * every sentence of the record is written to hold over one run as over several: a count goes
 * into a sentence beside the noun it counts, the paragraph on the estimator says that one run
 * gives one observation per case and that the mean over runs is then that run's own outcome,
 * and the spread section says there is no spread to read rather than printing a lowest, a
 * highest and a range over a set of one, which would read as a spread measured and found to
 * be none.
 *
 * The record names the runs it pooled by their directories, and groups them by the build each
 * was made against: a run directory holds the copy of the skill that run's skill arm read, so
 * the sha256 of that copy is the name of that run's build, read off the run itself and written
 * by hand nowhere. A pooled number over runs of two builds is a number of neither, so the
 * record carries the reading over every run named and, beside it, one reading per build, each
 * naming its own runs and carrying its own interval, resamples and seed. Every reading narrower
 * than the reading over every run carries one sentence, generated from the two estimates,
 * saying which runs it leaves out and whether leaving them out raises or lowers the estimate
 * and by how much. A run whose directory holds no copy of the skill is of no build: it is
 * named, its provenance is said to be unrecorded, and it is left out of every per-build reading
 * while staying in the reading over every run.
 *
 * This checkout is compared against the builds the runs fall into and never against a constant.
 * Where this checkout's own skill bytes are none of them, the record says why no run can ever
 * be of the bytes that quote its own result: writing a measured number into a file changes the
 * file.
 */

/** The shape of run this pools where no `--shape` names another. */
const DEFAULT_SHAPE: Shape = "without";

/** How many resamples the bootstrap takes where no `--resamples` names a count. */
const DEFAULT_RESAMPLES = 20_000;

/** The seed the bootstrap is drawn under where no `--seed` names one. */
const DEFAULT_SEED = 7;

/**
 * The two-sided levels every interval the record states is read at, narrowest first. Both are
 * stated of every reading always: a reader who came for one of them reads it off the record
 * rather than running the command again under the other, and both are quantiles of one draw,
 * so the wider is the narrower read further out and not another measurement.
 *
 * Each level has a name, and every reading of one is taken by that name through `readingAt`:
 * a pair read off by its place in this list swaps the moment somebody reorders the list.
 */
const NARROWER_LEVEL = DEFAULT_CONFIDENCE;
const WIDER_LEVEL = 0.95;
const LEVELS: readonly number[] = [NARROWER_LEVEL, WIDER_LEVEL];

/** How many case ids a refusal names before it counts the rest. */
const NAMED_CASES = 10;

/** How many characters of a sha256 a line carries, which is enough to tell two builds apart. */
const DIGEST_SHOWN = 16;

/** Where this checkout's own copy of the command and of the skill sits. */
const COMMAND_PATH = join(import.meta.dir, "fresh-agent.ts");
const SKILL_PATH = join(import.meta.dir, "..", "..", OWNER_PROXY_SKILL_PATH, "SKILL.md");

/** How far the bisection that answers a t quantile may look, which no t of this size reaches. */
const T_CEILING = 1_000;

/** Bisection steps of that quantile: 80 already reaches the spacing of a double at this size. */
const T_STEPS = 80;

/**
 * How many differences a t interval needs. One difference has no standard error to take — the
 * sample variance of one number is 0/0 — and leaves Student t 0 degrees of freedom, which is
 * not a t at all, so under this count the reading carries no interval and says so.
 */
const T_LEAST = 2;

/**
 * The bounds every reading that was not read carries, beside the `read: false` that tells it
 * from a reading that was: no lower bound and no upper one, which no reader can take for a
 * measurement and which the JSON carries as null.
 */
const NO_BOUNDS = {
  read: false,
  lower: Number.NEGATIVE_INFINITY,
  upper: Number.POSITIVE_INFINITY,
} as const;

/** The reading was made. */
const EXIT_OK = 0;

/** The reading could not be made at all. */
const EXIT_CANNOT_RUN = 2;

const USAGE = `usage: bun scripts/approval-eval/pool-runs.ts --corpus <dir> --run <dir> \\
  [--run <dir>]... [--shape <with|without>] [--resamples <n>] [--seed <n>] [--out <dir>]

Pools several runs of one fresh-agent comparison over one case list, reading each case as the
mean over the runs of each arm's outcome, and prints the pooled difference with paired
bootstrap intervals over the case-level differences, two-sided at 90 and at 95 per cent and
both read off one draw.

Options:
  --corpus <dir>     Required. The corpus the runs were made from. A run holding a case this
                     corpus does not hold is refused, since the reserve of INFRA-2897's next
                     final test (reserve.ts) may hold that case.
  --run <dir>        Required, and repeated: each a directory fresh-agent.ts wrote, holding
                     answers-<shape>.jsonl. Two runs that do not cover one case list are
                     refused, naming the cases.
  --shape <shape>    Which shape of run is pooled: with or without. Default ${DEFAULT_SHAPE}.
  --resamples <n>    How many resamples the bootstrap takes. Default ${DEFAULT_RESAMPLES}.
  --seed <n>         The seed the bootstrap is drawn under, printed beside the intervals so the
                     same ones are drawn again. Default ${DEFAULT_SEED}.
  --out <dir>        Where pool-runs.json and pool-runs.md are written. An absolute path
                     outside this repository's workspace.

Exits ${EXIT_OK} when the reading was made and ${EXIT_CANNOT_RUN} when it could not be.`;

/** The runs named cannot be pooled, and the message says which and why. */
export class PoolError extends CannotRunError {
  override readonly name = "PoolError";
}

/** Whether each arm agreed with the person on one case, in one run. */
export interface ArmOutcome {
  skill: boolean;
  control: boolean;
}

/** One run read back: what each arm answered on each case, and what the run itself was. */
export interface RunOutcomes {
  directory: string;
  /** One entry per case both arms answered, which a refusal keeps the same across the runs. */
  cases: Map<string, ArmOutcome>;
  /** When the run finished, as its `fresh-agent.json` records it, and null where it records none. */
  finishedAt: string | null;
  /** The sha256 of the skill this run's own copy holds, and null where it holds no copy. */
  skillSha: string | null;
}

/** One run as the pooled record names it: where it is, when it ran, and what it alone measured. */
export interface RunReading {
  directory: string;
  finishedAt: string | null;
  skillSha: string | null;
  cases: number;
  skill: number;
  control: number;
  difference: number;
}

/** One case of the pooled reading: the mean of each arm over the runs, and the difference. */
export interface PooledCase {
  caseId: string;
  runs: number;
  skill: number;
  control: number;
  difference: number;
  /** Whether the two arms differed on this case in at least one of the runs. */
  differed: boolean;
}

/**
 * The bootstrap interval where it was read, at the level it was read at: the bounds the tails
 * of the resample means give, and the two-sided level those tails were taken at. `read` is what
 * tells it from the reading that has no interval, in the markdown and in the JSON alike, as it
 * is of the t reading below, and `confidence` is what tells a reader of either which level
 * these bounds are.
 */
export interface BootstrapRead extends Interval {
  read: true;
  /** The two-sided level these bounds were read at, which the line beside them names. */
  confidence: number;
}

/**
 * What a reading that was not read carries in place of bounds, which both readings below share
 * as the two that were read share `Interval`. The bounds are the only bounds a reading that
 * bounds nothing has: no lower bound and no upper one, which are minus and plus infinity here
 * and `null` in the JSON, since JSON holds no infinity. Neither is a number a reader can
 * mistake for a measurement, and a reading that bounds nothing still holds the estimate it is
 * printed beside, which a pair of zeros did not.
 */
export interface Unread {
  read: false;
  /** The two-sided level this reading would have been read at, had it been read at all. */
  confidence: number;
  /** No lower bound: minus infinity, which the JSON carries as null. */
  lower: number;
  /** No upper bound: plus infinity, which the JSON carries as null. */
  upper: number;
  /**
   * Why there is no interval, in the words the record prints after naming the levels it was
   * not read at. The level is this reading's own `confidence`, so a program holding one of
   * these alone holds both the reason and the level it holds of.
   */
  noInterval: string;
}

/**
 * The bootstrap interval of the mean at one level, or what it lacks where the means drawn bound
 * nothing of the estimate: both tails of them fall to one side of it, which one resample does
 * whenever the one mean it draws is not the estimate itself, one resample being one mean and
 * both tails being then that one draw. Cases that differ make that possible rather than
 * certain, and one case-level difference never does it. An interval that excludes the estimate
 * it is printed beside is a measurement to read and a wrong one, so the reading then carries no
 * bounds at all and says why in the words the record prints in their place.
 */
export type BootstrapReading = BootstrapRead | Unread;

/**
 * The t interval where it was read, at the level it was read at: the bounds, the two-sided
 * level, and the degrees of freedom the quantile was taken on. `read` is what tells it from the
 * reading that has no interval, in the markdown and in the JSON alike, so neither a person nor
 * a program meets a bound without meeting whether it was measured and which level it is.
 */
export interface TRead extends Interval {
  read: true;
  /** The two-sided level the quantile was taken at, which the line beside it names. */
  confidence: number;
  /** The degrees of freedom of the quantile, which is one less than the differences read. */
  freedom: number;
}

/**
 * What the t reading carries where it was not read, which is under `T_LEAST` differences: the
 * bounds of a reading that bounds nothing, and the degrees of freedom there were to read it
 * on, which are why it was not read.
 */
export interface TUnread extends Unread {
  /** The degrees of freedom there were, which is 0 or fewer and is why there is no interval. */
  freedom: number;
}

/** The t interval of the mean, or what it lacks where fewer than `T_LEAST` differences read it. */
export type TReading = TRead | TUnread;

/** How far the runs' own differences spread, which the pooled interval does not carry. */
export interface Spread {
  lowest: number;
  highest: number;
  range: number;
  /** The sample standard deviation over the runs, and null where one run cannot have one. */
  deviation: number | null;
}

/** The pooled reading whole, as it is printed and written. */
export interface Pooling {
  shape: Shape;
  runs: RunReading[];
  cases: PooledCase[];
  /** How many runs each case carries, which every case carries equally or the runs are refused. */
  runsPerCase: number;
  difference: number;
  /**
   * The bootstrap interval of the estimate at `NARROWER_LEVEL`, or what it lacks where the
   * means drawn miss the estimate.
   */
  bootstrap: BootstrapReading;
  /**
   * That same draw read at the wider level stated beside it: the same resample means under the
   * same seed, with the tails taken further out, so the two differ by the level and by nothing
   * else.
   */
  bootstrapWider: BootstrapReading;
  resamples: number;
  seed: number;
  /** The t interval of that same estimate at `NARROWER_LEVEL`. */
  t: TReading;
  /** That same mean and standard error read at the wider level, the quantile alone differing. */
  tWider: TReading;
  spread: Spread;
  /** How many cases the two arms differed on in at least one run. */
  differedInSomeRun: number;
}

/** One run as a reading that is not the whole one names it: where it sits, and what it holds. */
export interface RunPlace {
  /** Where the run sits among the runs given, counting from one, as every line names it. */
  place: number;
  directory: string;
  /** The sha256 of the run's own copy of the skill, and null where it holds no copy. */
  skillSha: string | null;
}

/**
 * One build the runs fall into: the skill bytes the runs of it hold their own copies of, and
 * the reading over those runs alone. The bytes are the build's only name, since a run records
 * no other name for what its skill arm read.
 */
export interface BuildReading {
  /** The sha256 of the skill every run of this build holds its own copy of. */
  skillSha: string;
  /** The runs of this build, in the order the runs were given. */
  runs: RunPlace[];
  /** The reading over those runs alone, drawn as the reading over every run is drawn. */
  pooling: Pooling;
  /** The runs this reading leaves out, which is empty where it is over every run given. */
  leftOut: RunPlace[];
  /** How far this reading's estimate sits from the reading over every run, signed. */
  shift: number;
}

/** The record whole: the reading over every run, each build's reading, and this checkout. */
export interface PooledRecord {
  /** The reading over every run given, whichever build each of them was made against. */
  whole: Pooling;
  /** One reading per build, in the order the runs first name each build. */
  builds: BuildReading[];
  /** The runs holding no copy of the skill, which are of no build and in no build's reading. */
  unrecorded: RunPlace[];
  /** What this checkout holds now of the command and of the skill. */
  checkout: CheckoutBuild;
  /** The build this checkout's skill bytes are, and null where they are none of the builds. */
  checkoutBuild: string | null;
}

/** The flags, as the command reads them. */
interface Flags {
  corpus: string;
  runs: string[];
  shape: Shape;
  resamples: number;
  seed: number;
  out: string | null;
}

/** The sha256 of one file, and null where there is no such file to read. */
async function sha256Of(path: string): Promise<string | null> {
  try {
    return createHash("sha256")
      .update(await readFile(path))
      .digest("hex");
  } catch {
    return null;
  }
}

/**
 * One run's held answer rows, as `heldAnswers` reads them (the owner of that reading, so the
 * last row of each arm and case wins here exactly as it does in the run's own resume), as
 * outcomes by case and then by arm.
 */
function outcomesOf(held: Iterable<AnswerRow>): Map<string, Partial<Record<ArmName, boolean>>> {
  const outcomes = new Map<string, Partial<Record<ArmName, boolean>>>();
  for (const row of held) {
    const outcome = outcomes.get(row.caseId) ?? {};
    outcomes.set(row.caseId, outcome);
    // A faulted row is never an agreement, which is how a single run's own reading counts it.
    outcome[row.arm] = row.fault === null && row.agreed === true;
  }
  return outcomes;
}

/**
 * One run read back: one outcome per case and arm, the last row of each winning, as the run's
 * own resume reads them. A case only one arm answered is refused rather than dropped: a run
 * missing half a pair is a run whose difference is read over cases it never paired. A run whose
 * held rows carry the `model` fault is refused too: such a row is a verdict no record ties to
 * the measured model, as every row written before rows recorded the agent's own model is, and
 * pooling it as a non-agreement would print a measured zero for a run that measured nothing.
 */
export async function readRun(directory: string, shape: Shape): Promise<RunOutcomes> {
  const path = answersPath(directory, shape);
  const rows = await readAnswerRows(path);
  if (rows === null) {
    throw new PoolError(
      `${path} could not be read: --run takes a directory fresh-agent.ts wrote with ` +
        `--neighbours ${shape}`
    );
  }
  const heldRows = [...heldAnswers(rows).values()];
  const unmodelled = heldRows.filter((row) => row.fault === "model");
  if (unmodelled.length > 0) {
    const caseIds = [...new Set(unmodelled.map((row) => row.caseId))].sort();
    throw new PoolError(
      `${path} holds ${counted(unmodelled.length, "answer")} of the model fault, on ` +
        `${counted(caseIds.length, "case")} (${named(caseIds)}): no record ties those verdicts ` +
        "to the measured model, so the run is not pooled. Missing model provenance cannot " +
        "be recovered from these result rows; use c8.ts for new measurements."
    );
  }
  const held = outcomesOf(heldRows);
  const cases = new Map<string, ArmOutcome>();
  const half: string[] = [];
  for (const [caseId, outcome] of [...held].sort(([one], [two]) => one.localeCompare(two))) {
    const skill = outcome["with-skill"];
    const control = outcome["no-skill"];
    if (skill === undefined || control === undefined) half.push(caseId);
    else cases.set(caseId, { skill, control });
  }
  if (half.length > 0) {
    throw new PoolError(
      `${path} answers one arm and not the other on ${counted(half.length, "case")}: ${named(half)}`
    );
  }
  if (cases.size === 0) throw new PoolError(`${path} holds no case both arms answered`);
  return {
    directory,
    cases,
    finishedAt: finishedAtOf(await readShapes(directory), shape),
    skillSha: await stagedSkillHash(directory),
  };
}

async function stagedSkillHash(directory: string): Promise<string | null> {
  const root = join(directory, "skills");
  let entries: Dirent[];
  try {
    entries = await readdir(root, { withFileTypes: true });
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return null;
    throw error;
  }
  const hashes = (
    await Promise.all(
      entries
        .filter((entry) => entry.isDirectory())
        .map((entry) => sha256Of(join(root, entry.name, "SKILL.md")))
    )
  ).filter((hash): hash is string => hash !== null);
  if (hashes.length > 1) throw new PoolError(`${root} holds more than one staged skill`);
  return hashes[0] ?? null;
}

/** Some case ids of a refusal, named, with the rest counted. */
function named(caseIds: readonly string[]): string {
  const head = caseIds.slice(0, NAMED_CASES).join(", ");
  return caseIds.length <= NAMED_CASES
    ? head
    : `${head}, and ${count(caseIds.length - NAMED_CASES)} more`;
}

/** One run's own reading: its agreement in each arm, and the difference it alone measured. */
function runReadingOf(run: RunOutcomes): RunReading {
  const outcomes = [...run.cases.values()];
  const share = (of: (one: ArmOutcome) => boolean): number =>
    outcomes.filter((one) => of(one)).length / outcomes.length;
  const skill = share((one) => one.skill);
  const control = share((one) => one.control);
  return {
    directory: run.directory,
    finishedAt: run.finishedAt,
    skillSha: run.skillSha,
    cases: outcomes.length,
    skill,
    control,
    difference: skill - control,
  };
}

/**
 * The one case list the runs are pooled over, or a refusal naming the cases they differ on.
 * Pooling is per case, so a case one run never judged is not a case this reading has an
 * observation of in every run, and averaging over runs of different case lists would weigh the
 * cases unequally without saying so.
 */
function caseListOf(runs: readonly RunOutcomes[]): string[] {
  const first = runs[0];
  if (first === undefined) throw new PoolError("--run names no run, so there is nothing to pool");
  const wanted = [...first.cases.keys()];
  const held = new Set(wanted);
  for (const run of runs.slice(1)) {
    const missing = wanted.filter((caseId) => !run.cases.has(caseId));
    const extra = [...run.cases.keys()].filter((caseId) => !held.has(caseId));
    if (missing.length === 0 && extra.length === 0) continue;
    const says = [
      missing.length === 0
        ? null
        : `does not cover ${count(missing.length)} of them: ${named(missing)}`,
      extra.length === 0 ? null : `covers ${count(extra.length)} it does not: ${named(extra)}`,
    ].filter((one): one is string => one !== null);
    throw new PoolError(
      `the runs do not cover one case list: ${first.directory} covers ` +
        `${counted(wanted.length, "case")} and ${run.directory} ${says.join(", and ")}`
    );
  }
  return wanted;
}

/**
 * The mean of a sample, summed in the order given. Every mean this file reads of the
 * case-level differences is taken here: the estimate `pooledOf` prints, the estimate
 * `bootstrapIntervals` reads its bounds against, and the means `tIntervals` and `spreadOf`
 * build their own numbers on. The bootstrap's branch turns on whether its bounds fall either
 * side of the estimate the record prints, so taking both from one place is what makes them
 * the same number bit for bit.
 */
function meanOf(values: readonly number[]): number {
  return values.reduce((one, two) => one + two, 0) / values.length;
}

/** The quantile of a sorted sample, by linear interpolation between its order statistics. */
function quantileOf(sorted: Float64Array, at: number): number {
  const last = sorted.length - 1;
  if (last < 0) return 0;
  const place = Math.min(last, Math.max(0, at * last));
  const below = Math.floor(place);
  const above = Math.min(last, below + 1);
  const part = place - below;
  return (sorted[below] as number) * (1 - part) + (sorted[above] as number) * part;
}

/** How the bootstrap's absent-interval sentence opens: what was drawn, of what, under what. */
function atThisCount(resamples: number, size: number, seed: number): string {
  return (
    `no interval at this resample count (${counted(resamples, "resample")} of the ` +
    `${counted(size, "case-level difference")} under seed ${seed})`
  );
}

/**
 * The paired bootstrap intervals of the mean of `differences`, one per level of `levels`:
 * `resamples` resamples of the cases themselves, with replacement, each giving one mean, with
 * each tail of each level taking half of what that level leaves. The resamples are drawn once
 * and every level is a pair of quantiles of those same means, so the two levels differ by the
 * level and by nothing else; the same seed over the same differences draws them all again,
 * which is what makes the seed worth printing beside them.
 *
 * Where both tails of a level fall to one side of that mean they are the interval of no number
 * the record prints, and a reader meets them beside the mean they exclude. `--resamples 1` is
 * an input the command takes and does this at every level whenever the one mean it draws is not
 * that mean — one resample is one mean, and both tails of every level are then that one draw —
 * which cases that differ make possible rather than certain and which one case-level difference
 * never does. What comes back for such a level says it was not read, and carries no bound a
 * reader could take for a measurement.
 */
export function bootstrapIntervals(
  differences: readonly number[],
  resamples: number,
  seed: number,
  levels: readonly number[] = LEVELS
): BootstrapReading[] {
  const size = differences.length;
  if (size === 0 || resamples === 0) {
    const noInterval = `${atThisCount(resamples, size, seed)}: no mean was drawn to take a tail of`;
    return levels.map((confidence) => ({ ...NO_BOUNDS, confidence, noInterval }));
  }
  // The estimate the bounds are read against, taken as `pooledOf` takes the one it prints.
  const mean = meanOf(differences);
  const next = randomStream(seed);
  const means = new Float64Array(resamples);
  for (let resample = 0; resample < resamples; resample += 1) {
    let total = 0;
    for (let drawn = 0; drawn < size; drawn += 1) {
      total += differences[Math.min(size - 1, Math.floor(next() * size))] as number;
    }
    means[resample] = total / size;
  }
  means.sort();
  // One draw, read at each level: what follows takes quantiles of it and draws nothing.
  return levels.map((confidence): BootstrapReading => {
    const tail = (1 - confidence) / 2;
    const lower = quantileOf(means, tail);
    const upper = quantileOf(means, 1 - tail);
    if (lower > mean || upper < mean) {
      return {
        ...NO_BOUNDS,
        confidence,
        noInterval:
          `${atThisCount(resamples, size, seed)}: the tails of the means drawn both fall ` +
          `${lower > mean ? "above" : "below"} the estimate of ${signed(mean)}, so they bound ` +
          "those means and not the estimate they would be printed beside, which more resamples " +
          "would reach",
      };
    }
    return { read: true, confidence, lower, upper };
  });
}

/**
 * The two-sided Student t quantile at `confidence` on `freedom` degrees of freedom, by
 * bisection on the incomplete beta: the probability a t exceeds `value` in size is
 * I_x(freedom / 2, 1 / 2) at x = freedom / (freedom + value squared), which only falls as the
 * value rises.
 */
function tQuantile(confidence: number, freedom: number): number {
  const wanted = 1 - confidence;
  let low = 0;
  let high = T_CEILING;
  for (let step = 0; step < T_STEPS; step += 1) {
    const middle = (low + high) / 2;
    const size = regularizedIncompleteBeta(freedom / (freedom + middle * middle), freedom / 2, 0.5);
    if (size > wanted) low = middle;
    else high = middle;
  }
  return (low + high) / 2;
}

/**
 * The t intervals of the mean of `differences`, one per level of `levels`, on the standard
 * error of those same differences. They are printed beside the bootstrap ones so that a reader
 * sees the two agree or not: they are two readings of one quantity, and a reader told only one
 * of them cannot tell whether the shape of the differences made the difference. One mean and
 * one standard error are taken for every level, and only the quantile differs, so the two
 * levels are comparable here as they are of the bootstrap.
 *
 * Under `T_LEAST` differences there is no interval to read at any level, and what comes back
 * says so: every level carries `read: false` and the words the record prints in place of a pair
 * of numbers. A caller reading a bound off one of them reads no bound at all rather than a
 * zero, since a pair of zeros is a measurement to look at and, over a difference of +1.000, one
 * that excludes the estimate it was printed beside.
 */
export function tIntervals(
  differences: readonly number[],
  levels: readonly number[] = LEVELS
): TReading[] {
  const size = differences.length;
  if (size < T_LEAST) {
    const freedom = size - 1;
    const noInterval =
      `no interval at this count (${counted(size, "case-level difference")}, ` +
      `${T_LEAST} needed): a standard error needs two differences, and Student t is not ` +
      "defined below one degree of freedom";
    return levels.map((confidence) => ({ ...NO_BOUNDS, confidence, freedom, noInterval }));
  }
  const mean = meanOf(differences);
  const variance =
    differences.reduce((total, one) => total + (one - mean) * (one - mean), 0) / (size - 1);
  const error = Math.sqrt(variance / size);
  const freedom = size - 1;
  // One mean and one standard error, read at each level: only the quantile below changes.
  return levels.map((confidence): TReading => {
    const half = tQuantile(confidence, freedom) * error;
    return { read: true, confidence, lower: mean - half, upper: mean + half, freedom };
  });
}

/**
 * The one reading of `readings` taken at `level`, found by the level it carries and never by
 * its place in the list. Both interval readers come back one reading per level of `LEVELS`,
 * and the two differ in `confidence` alone, so a caller taking them by position puts the wider
 * pair where the narrower belongs the day somebody reorders that list.
 */
function readingAt<Reading extends { confidence: number }>(
  readings: readonly Reading[],
  level: number
): Reading {
  const found = readings.find((reading) => reading.confidence === level);
  if (found === undefined) {
    const levels = readings.map((reading) => reading.confidence).join(", ");
    throw new PoolError(`no reading was taken at ${level}: the levels read were ${levels}`);
  }
  return found;
}

/** How far the runs' own differences spread, which is the variation the bootstrap holds fixed. */
export function spreadOf(runs: readonly RunReading[]): Spread {
  const differences = runs.map((run) => run.difference);
  if (differences.length === 0) return { lowest: 0, highest: 0, range: 0, deviation: null };
  const lowest = Math.min(...differences);
  const highest = Math.max(...differences);
  if (differences.length < 2) {
    return { lowest, highest, range: highest - lowest, deviation: null };
  }
  const mean = meanOf(differences);
  const variance =
    differences.reduce((total, one) => total + (one - mean) * (one - mean), 0) /
    (differences.length - 1);
  return { lowest, highest, range: highest - lowest, deviation: Math.sqrt(variance) };
}

/** How the pooling is drawn, where the caller names anything other than the defaults. */
export interface PoolOptions {
  resamples?: number;
  seed?: number;
  shape?: Shape;
}

/**
 * The pooled reading over the runs: one observation per case per run, the case-level
 * differences, their mean, and the two intervals of that mean, beside what each run alone
 * measured and how far those measurements spread.
 */
export function pooledOf(runs: readonly RunOutcomes[], options: PoolOptions = {}): Pooling {
  const { resamples = DEFAULT_RESAMPLES, seed = DEFAULT_SEED, shape = DEFAULT_SHAPE } = options;
  const caseIds = caseListOf(runs);
  const cases: PooledCase[] = caseIds.map((caseId) => {
    const outcomes = runs.map((run) => run.cases.get(caseId) as ArmOutcome);
    const mean = (of: (one: ArmOutcome) => boolean): number =>
      outcomes.filter((one) => of(one)).length / outcomes.length;
    const skill = mean((one) => one.skill);
    const control = mean((one) => one.control);
    return {
      caseId,
      runs: outcomes.length,
      skill,
      control,
      difference: skill - control,
      differed: outcomes.some((one) => one.skill !== one.control),
    };
  });
  const differences = cases.map((one) => one.difference);
  const readings = runs.map(runReadingOf);
  // One draw read at both levels, and one mean and one standard error read at both: each
  // reading is taken by the level it carries, so the narrower and the wider cannot swap.
  const bootstraps = bootstrapIntervals(differences, resamples, seed);
  const ts = tIntervals(differences);
  return {
    shape,
    runs: readings,
    cases,
    runsPerCase: runs.length,
    difference: meanOf(differences),
    bootstrap: readingAt(bootstraps, NARROWER_LEVEL),
    bootstrapWider: readingAt(bootstraps, WIDER_LEVEL),
    resamples,
    seed,
    t: readingAt(ts, NARROWER_LEVEL),
    tWider: readingAt(ts, WIDER_LEVEL),
    spread: spreadOf(readings),
    differedInSomeRun: cases.filter((one) => one.differed).length,
  };
}

/** What this checkout holds now of the command and of the skill, each read off this checkout. */
export interface CheckoutBuild {
  command: string | null;
  skill: string | null;
}

/**
 * The record over the runs given: the reading over every one of them, one reading per build
 * they fall into, the runs whose provenance no copy of the skill records, and this checkout
 * beside those builds. Every hash it carries is one read off a file.
 */
export function recordOf(
  runs: readonly RunOutcomes[],
  checkout: CheckoutBuild,
  options: PoolOptions = {}
): PooledRecord {
  const whole = pooledOf(runs, options);
  // One place per run given, in the order they were given, which every line that names a run
  // reads out of this list rather than recovering it from the pooled reading.
  const runPlaces: RunPlace[] = runs.map((run, at) => ({
    place: at + 1,
    directory: run.directory,
    skillSha: run.skillSha,
  }));
  // Insertion order, so the builds are read in the order the runs first name them.
  const byBuild = new Map<string, number[]>();
  const unrecorded: RunPlace[] = [];
  runs.forEach((run, at) => {
    if (run.skillSha === null) {
      unrecorded.push(runPlaces[at] as RunPlace);
      return;
    }
    const held = byBuild.get(run.skillSha) ?? [];
    byBuild.set(run.skillSha, held);
    held.push(at);
  });
  const builds = [...byBuild].map(([skillSha, places]): BuildReading => {
    const kept = new Set(places);
    const leftOut: RunPlace[] = [];
    for (let at = 0; at < runs.length; at += 1) {
      if (!kept.has(at)) leftOut.push(runPlaces[at] as RunPlace);
    }
    // A build holding every run is the reading over every run: the same runs in the same
    // order under the same options, and the bootstrap draws the same interval under the same
    // seed. So the reading already in hand is that reading, and its resamples are not redrawn.
    const pooling =
      places.length === runs.length
        ? whole
        : pooledOf(
            places.map((at) => runs[at] as RunOutcomes),
            options
          );
    return {
      skillSha,
      runs: places.map((at) => runPlaces[at] as RunPlace),
      pooling,
      leftOut,
      shift: pooling.difference - whole.difference,
    };
  });
  return {
    whole,
    builds,
    unrecorded,
    checkout,
    checkoutBuild: builds.find((build) => build.skillSha === checkout.skill)?.skillSha ?? null,
  };
}

/** The record as the JSON beside the markdown carries it, each build under its own hash. */
export interface RecordJson {
  whole: Pooling;
  builds: Record<string, BuildReading>;
  unrecorded: RunPlace[];
  checkout: CheckoutBuild & { build: string | null };
}

/**
 * The record as JSON. Its readers are other programs, so it carries every fact the markdown
 * carries: the whole reading, each build's reading under that build's hash, the runs of
 * unrecorded provenance, and this checkout's own bytes with the build they are.
 *
 * A reading that was not read — the bootstrap where the means drawn miss the estimate, the t
 * under two differences — carries `read: false`, the words the markdown prints in place of an
 * interval, and `null` for each bound, which is what JSON holds of an infinity and is the one
 * thing a bound that bounds nothing can be. So a program reading this file alone tells an
 * absent interval from a measured one by `read`, and never by a pair of zeros.
 *
 * Every reading carries both levels, as the markdown states both: `bootstrap` and `t` carry the
 * level stated first, `bootstrapWider` and `tWider` carry that same draw at the wider level,
 * and each of the four carries the two-sided `confidence` it was read at. So a program reading
 * this file alone tells which bounds are which level off the reading that holds them, and never
 * off the name of its field alone.
 */
export function recordJson(record: PooledRecord): RecordJson {
  return {
    whole: record.whole,
    builds: Object.fromEntries(record.builds.map((build) => [build.skillSha, build])),
    unrecorded: record.unrecorded,
    checkout: { ...record.checkout, build: record.checkoutBuild },
  };
}

/** The runs pooled, named by their directories, with what each one alone measured. */
function runLines(pooling: Pooling): string[] {
  return table(
    ["run", "directory", "finished", "skill arm", "control", "difference", "skill bytes"],
    pooling.runs.map((run, at) => [
      `${at + 1}`,
      run.directory,
      run.finishedAt ?? "not recorded",
      num(run.skill),
      num(run.control),
      signed(run.difference),
      // The build this run was made against: the digest of the run's own copy of the skill.
      run.skillSha === null
        ? "no copy of the skill under this run, so it cannot be told"
        : run.skillSha.slice(0, DIGEST_SHOWN),
    ])
  );
}

/** The runs named as every line that names one names them: where each sits, and where it is. */
function placesSay(places: readonly RunPlace[]): string {
  return places.map((place) => `run ${place.place} (${place.directory})`).join(", ");
}

/**
 * Which way a reading narrower than the reading over every run cuts: which runs it leaves out,
 * and whether leaving them out raises or lowers the estimate, and by how much. It is generated
 * from the two estimates, so a narrowing that moves the number towards a claim carries it, and
 * one that moves the number away from a claim earns its trust by carrying it too.
 */
function narrowingSays(build: BuildReading, whole: Pooling): string {
  // The sentence prints the shift at the precision `num` prints at, so the branch is decided
  // at that same precision: a shift that prints as 0.000 is not said to raise or lower
  // anything, and two estimates that are equal in arithmetic are rarely equal bit for bit.
  const moved = num(Math.abs(build.shift));
  const way =
    moved === num(0)
      ? "leaves the estimate where it is"
      : `${build.shift > 0 ? "raises" : "lowers"} the estimate by ${moved}`;
  const one = build.leftOut.length === 1;
  const all = counted(whole.runs.length, "run");
  const kept = counted(build.pooling.runs.length, "run");
  return (
    `This reading is narrower than the reading over all ${all}: it leaves out ` +
    `${placesSay(build.leftOut)}, and leaving ${one ? "that run" : "those runs"} out ${way}, ` +
    `from ${signed(whole.difference)} over ${all} to ${signed(build.pooling.difference)} ` +
    `over ${kept}.`
  );
}

/**
 * One build's reading: the bytes that name it, its runs, its estimate, its own spread, and
 * what it leaves out. The spread is over the runs of this build alone, read as the spread over
 * every run is read: a reader of one build's section reads how far its runs ranged there
 * rather than taking the table of every run apart by hand. A build of one run has no spread,
 * and the sentence under a reading of one run says so in place of a range of 0.000.
 */
function buildLines(build: BuildReading, whole: Pooling): string[] {
  const runs = build.pooling.runs.length;
  const lines = [
    `### Build ${build.skillSha.slice(0, DIGEST_SHOWN)} — ${counted(runs, "run")}`,
    "",
    `skill bytes       sha256 ${build.skillSha}`,
    `runs              ${placesSay(build.runs)}`,
    "",
    ...estimateLines(build.pooling),
    "",
  ];
  if (runs === 1) {
    lines.push(
      "One run holds these bytes, so this is that run's own reading and not a pooling of " +
        "several: its interval is drawn over its own cases, and it has no spread between runs " +
        "to read.",
      ""
    );
  } else {
    lines.push(
      ...spreadFields(build.pooling),
      "",
      `The interval above holds these ${counted(runs, "run")} fixed and carries none of the ` +
        `variation between them. ${rangedSays(build.pooling, "build")}`,
      ""
    );
  }
  if (build.leftOut.length > 0) lines.push(narrowingSays(build, whole), "");
  return lines;
}

/** The builds the runs fall into, each read on its own, and the runs that are of no build. */
function buildsLines(record: PooledRecord): string[] {
  const { whole, builds, unrecorded } = record;
  const oneRun = whole.runs.length === 1;
  const recorded = whole.runs.length - unrecorded.length;
  // A heading names a build only where some run records one: a run holding no copy of the skill
  // falls into no build, which is what the sentence under the heading then says of it.
  const told = builds.length > 0;
  const lines = [
    oneRun
      ? `## The build this run ${told ? "falls into" : "does not record"}`
      : `## The builds these runs ${told ? "fall into" : "do not record"}`,
    "",
    "A run directory holds the copy of skills/*/SKILL.md that run's skill arm " +
      "read, so the sha256 of that copy is the build of that run, read off the run itself and " +
      "written by hand nowhere. A pooled number over runs of two builds is a number of " +
      "neither, so each build is read on its own here, beside the reading over every run above.",
    "",
  ];
  if (builds.length === 0) {
    lines.push(
      oneRun
        ? "The one run holds no copy of the skill, so its build cannot be told and there is " +
            "no reading of one build to make."
        : `No one of the ${counted(whole.runs.length, "run")} holds a copy of the skill, so ` +
            "no run's build can be told and there is no reading of one build to make.",
      ""
    );
  } else {
    lines.push(
      `The ${counted(recorded, "run")} whose provenance is recorded ` +
        `${recorded === 1 ? "falls" : "fall"} into ${counted(builds.length, "build")}.`,
      ""
    );
    for (const build of builds) lines.push(...buildLines(build, whole));
  }
  if (unrecorded.length > 0) {
    const one = unrecorded.length === 1;
    // Over one run the paragraph above has already said that run holds no copy of the skill,
    // so this one opens from what it adds: which run that is.
    const which = oneRun
      ? `That run is ${placesSay(unrecorded)}`
      : `${count(unrecorded.length)} of the ${counted(whole.runs.length, "run")} ` +
        `${one ? "holds" : "hold"} no copy of the skill: ${placesSay(unrecorded)}`;
    lines.push(
      `${which}. ${one ? "Its" : "Their"} provenance is unrecorded — the bytes ` +
        `${one ? "that arm" : "those arms"} read are recorded nowhere — so ` +
        `${one ? "it is" : "they are"} of no build and ${one ? "is" : "are"} left out of every ` +
        "per-build reading here, while staying in the reading over every run above.",
      ""
    );
  }
  return lines;
}

/**
 * Why no run can be of the bytes that quote its own result, which is a different sentence over
 * one run and over several: the bytes a reading was made against are the bytes of its runs, and
 * this command takes one run as readily as several.
 */
function quotingSays(runs: number): string {
  const made =
    runs === 1 ? "the bytes the run was made against" : "the bytes the runs were made against";
  return (
    "These bytes are none of the builds above, and no run can ever be of the bytes that " +
    "quote its own result, because writing a measured number into a file changes the " +
    `file. So a number quoted in this checkout's skill is a number of ${made} ` +
    "and never of the bytes that quote it, which is a standing " +
    "property of this measurement and not a fault to be put right."
  );
}

/** This checkout's own bytes beside the builds the runs fall into. */
function checkoutLines(record: PooledRecord): string[] {
  const { checkout, checkoutBuild, whole } = record;
  const lines = ["## This checkout beside those builds", ""];
  if (checkout.skill === null) {
    lines.push(
      "This checkout holds no skills/owner-proxy/SKILL.md to read, so its own bytes are " +
        "none of the builds above."
    );
  } else {
    lines.push(
      `skills/owner-proxy/SKILL.md  sha256 ${checkout.skill}`,
      "",
      checkoutBuild === null
        ? quotingSays(whole.runs.length)
        : `These bytes are build ${checkoutBuild.slice(0, DIGEST_SHOWN)} above, so that ` +
            "build's reading is a reading of the skill bytes this checkout holds now."
    );
  }
  lines.push(
    "",
    "A historical run records no copy of its executable, so its original producer bytes " +
      "cannot be recovered from the result file. The current result-reader library is " +
      `${checkout.command === null ? "unavailable" : `sha256 ${checkout.command}`}.`
  );
  return lines;
}

/** One level as every line that states an interval at it names it. */
function atLevel(confidence: number): string {
  return `two-sided at ${Math.round(confidence * 100)} per cent`;
}

/**
 * The levels one interval was not read at, as the line that says so names them: all of them in
 * one sentence, since a reading read at neither level was read at neither for one reason.
 */
function levelsSay(levels: readonly number[]): string {
  const said = levels.map((one) => `at ${Math.round(one * 100)} per cent`);
  const last = said.pop() ?? "";
  return said.length === 0 ? `${last} two-sided` : `${said.join(", ")} and ${last} two-sided alike`;
}

/**
 * What the levels of one interval that were not read say, which is one sentence for all of
 * them: they are named together and the reason is given once. Null where every level was read,
 * which is where that sentence has nothing to say.
 */
function absentSays(readings: readonly (BootstrapReading | TReading)[]): string | null {
  const unread = readings.filter((one): one is Unread => !one.read);
  const first = unread[0];
  if (first === undefined) return null;
  return `${levelsSay(unread.map((one) => one.confidence))}, ${first.noInterval}`;
}

/**
 * The bootstrap of one reading, in one statement per level read and one for the levels not
 * read. The first statement names the resamples and the seed the means were drawn under, and
 * the second names them as those same resamples: one draw is read at both levels, and a reader
 * told twice over where the numbers came from would be reading two draws.
 */
function bootstrapStatements(pooling: Pooling): string[] {
  const levels = [pooling.bootstrap, pooling.bootstrapWider];
  const said: string[] = [];
  const absent = absentSays(levels);
  if (absent !== null) said.push(absent);
  levels.forEach((reading, at) => {
    if (!reading.read) return;
    const drawn =
      at === 0
        ? `from ${counted(pooling.resamples, "resample")} of the ` +
          `${counted(pooling.cases.length, "case-level difference")} under seed ${pooling.seed}`
        : `from those same ${counted(pooling.resamples, "resample")} under that same seed`;
    said.push(`${span(reading)} ${atLevel(reading.confidence)}, ${drawn}`);
  });
  return said;
}

/**
 * The t of one reading, in one statement per level read and one for the levels not read. A t
 * interval is read at `T_LEAST` differences or more, so the noun it is read over here is always
 * the plural one.
 */
function tStatements(pooling: Pooling): string[] {
  const differences = counted(pooling.cases.length, "difference");
  const said: string[] = [];
  const absent = absentSays([pooling.t, pooling.tWider]);
  if (absent !== null) said.push(absent);
  for (const reading of [pooling.t, pooling.tWider]) {
    if (!reading.read) continue;
    said.push(
      `${span(reading)} ${atLevel(reading.confidence)}, on those same ${differences}, ` +
        `${counted(reading.freedom, "degree")} of freedom`
    );
  }
  return said;
}

/** Each statement of one interval under the label that says which interval it is. */
function labelled(label: string, statements: readonly string[]): string[] {
  const head = `  ${label}`.padEnd(18);
  return statements.map((says) => `${head}${says}`);
}

/**
 * The estimate and both of its intervals, in the lines each reading states them in: the
 * estimate, then the bootstrap at each level it was read at, then the t at each of its own.
 * Every line that carries a pair of bounds names the level and the sidedness of that pair where
 * the pair is, and a level that could not be read says what it lacks in place of its bounds: a
 * pair of numbers there is a measurement to read, and one that excludes the estimate above it.
 */
function estimateLines(pooling: Pooling): string[] {
  // A reading over one run is that run's own reading, and calling it pooled would dress it as
  // a pooling of several that it is not.
  const named = (pooling.runs.length === 1 ? "difference" : "pooled difference").padEnd(17);
  return [
    `${named} ${signed(pooling.difference)} over ${counted(pooling.cases.length, "case")}`,
    ...labelled("bootstrap", bootstrapStatements(pooling)),
    ...labelled("t interval", tStatements(pooling)),
  ];
}

/**
 * Why McNemar's exact test is not the interval printed here, which is a different sentence
 * over one run and over several. Over one run each case carries one judgement, so it is binary
 * and does fit the 2x2 table of discordant pairs that test is built over, which is why the
 * test belongs where a single run is reported. Over several runs a case carries a share of the
 * runs, which no such table holds.
 */
function mcnemarSays(runs: number): string {
  if (runs === 1) {
    return (
      "McNemar's exact test is not printed here. One run judges each case once, so every case " +
      "of this reading carries 0 or 1 and does fit the 2x2 table of discordant pairs McNemar's " +
      "exact interval is built over. One judgement per case being binary is exactly why McNemar " +
      "is printed where a single run is reported, in fresh-agent.ts. This command reads over " +
      "any number of runs, so it prints the estimator that holds over all of them: the " +
      "bootstrap over the case-level differences."
    );
  }
  return (
    "McNemar's exact test is not printed here. A case's outcome is no longer binary once " +
    `${counted(runs, "run")} have judged it — a case the skill arm agreed on in one of them ` +
    `carries ${num(1 / runs)} — and McNemar's exact interval is built over a 2x2 table of ` +
    "discordant pairs, which no such case fits. McNemar stays where a single run is reported, " +
    "in fresh-agent.ts, where each case's outcome is one judgement."
  );
}

/**
 * Why the estimator is read per case, which is a different sentence over one run and over
 * several. Over several runs a case carries a share of those runs, which are repeated
 * observations of one case list and not experiments of their own. Over one run the mean over
 * runs is that run's own outcome, so the sentence that counts observations against
 * experiments has one of each to count.
 */
function estimatorSays(pooling: Pooling): string {
  const runs = pooling.runs.length;
  const differences = counted(pooling.cases.length, "case-level difference");
  if (runs === 1) {
    return (
      "Each case carries this run's own outcome in the skill arm and in the control, since " +
      "the mean over one run is that run's own outcome; the estimate is the mean of the " +
      `${differences}. One run of one comparison over one case list is one observation per ` +
      "case and not one experiment, which is why the estimator is read per case."
    );
  }
  const over = counted(runs, "run");
  return (
    `Each case carries the mean over the ${over} of the skill arm's outcome and the mean of ` +
    `the control's; the pooled estimate is the mean of the ${differences}. ${over} of one ` +
    `comparison over one case list are ${counted(runs, "observation")} per case and not ` +
    `${counted(runs, "experiment")}, which is why the estimator is read per case.`
  );
}

/**
 * The runs' own differences and how far they spread, in the lines every reading that has a
 * spread prints them in: the reading over every run, and each build of several runs. One
 * reading's spread is read the same way as another's, so both print it from here.
 */
function spreadFields(pooling: Pooling): string[] {
  const { lowest, highest, range } = pooling.spread;
  // Two runs or more, which is the reading `spreadOf` reads a deviation of: a set of one has
  // no spread to print, and a reading of no run at all is refused before it is drawn.
  const deviation = pooling.spread.deviation as number;
  return [
    `run differences   ${pooling.runs.map((run) => signed(run.difference)).join(", ")}`,
    `lowest            ${signed(lowest)}`,
    `highest           ${signed(highest)}`,
    `range             ${num(range)}`,
    `standard deviation ${num(deviation)}`,
  ];
}

/**
 * How far single runs of one reading ranged, in the one sentence both readings that have a
 * spread close with: the reading over every run, which ranged over runs of this comparison,
 * and a build of several runs, which ranged over runs of that build. Only the noun differs,
 * so only the noun is passed.
 */
function rangedSays(pooling: Pooling, of: "build" | "comparison"): string {
  const { lowest, highest, range } = pooling.spread;
  return (
    `Single runs of this ${of} ranged over ${num(range)} of agreement, from ` +
    `${signed(lowest)} to ${signed(highest)}.`
  );
}

/**
 * The spread between the runs, which is a section over several runs and a sentence saying
 * there is none over one. A set of one has a lowest and a highest that are the one number and
 * a range of 0.000, and printing those is a spread measured and found to be none, which is a
 * claim one run cannot carry: the build of one run above already says so of itself. The branch
 * is decided by the run count, which is what every other sentence here that turns on it reads.
 */
function spreadLines(pooling: Pooling): string[] {
  const cases = counted(pooling.cases.length, "case");
  if (pooling.runs.length === 1) {
    return [
      "## The spread between runs, which one run cannot show",
      "",
      "One run gives one difference, so there is no spread between runs to read here: a " +
        "lowest, a highest and a range over a set of one are that one difference and 0.000, " +
        "which would read as a spread measured and found to be none. The interval above is " +
        `drawn over the ${cases} of this one run and holds the run itself fixed, ` +
        "so it carries none of the variation between runs of this comparison — pooling a " +
        "second run of it is what would first read that variation.",
      "",
    ];
  }
  return [
    "## The spread between the runs",
    "",
    ...spreadFields(pooling),
    "",
    "The pooled interval does not include the spread between the runs: the bootstrap " +
      `resamples the ${cases} and holds these ${counted(pooling.runs.length, "run")} ` +
      "fixed, so it says what the expected difference is given these runs and carries none of " +
      `the variation between them. ${rangedSays(pooling, "comparison")}`,
    "",
  ];
}

/**
 * The record as it is printed and written: the reading over every run, the reading of each
 * build those runs fall into, the spread between the runs, and this checkout beside those
 * builds. No line of it carries a hash a person typed.
 */
export function reportLines(record: PooledRecord): string[] {
  const pooling = record.whole;
  const runs = pooling.runs.length;
  const cases = pooling.cases.length;
  const unrecorded = record.unrecorded.length;
  const one = runs === 1;
  return [
    "# The pooled reading of the fresh-agent comparison",
    "",
    `shape             ${pooling.shape}`,
    `runs pooled       ${count(runs)}`,
    `cases             ${count(cases)}, each carried by ${counted(pooling.runsPerCase, "run")}`,
    `arms differed on  ${count(pooling.differedInSomeRun)} of ${counted(cases, "case")} in at ` +
      "least one run",
    `builds            ${count(record.builds.length)} by ` +
      (one ? "the run's own copy of the skill" : "the runs' own copies of the skill") +
      (unrecorded === 0 ? "" : `, and ${counted(unrecorded, "run")} of unrecorded provenance`),
    "",
    one ? "## The run pooled" : "## The runs pooled",
    "",
    ...runLines(pooling),
    "",
    "## The reading over every run",
    "",
    ...estimateLines(pooling),
    "",
    estimatorSays(pooling),
    "",
    mcnemarSays(runs),
    "",
    ...buildsLines(record),
    ...spreadLines(pooling),
    ...checkoutLines(record),
  ];
}

function readFlags(argv: readonly string[]): Flags {
  let values: {
    corpus?: string;
    run?: string[];
    shape?: string;
    resamples?: string;
    seed?: string;
    out?: string;
  };
  try {
    ({ values } = parseArgs({
      args: [...argv],
      options: {
        corpus: { type: "string" },
        run: { type: "string", multiple: true },
        shape: { type: "string" },
        resamples: { type: "string" },
        seed: { type: "string" },
        out: { type: "string" },
      },
      strict: true,
      allowPositionals: false,
    }));
  } catch {
    // parseArgs names what it refused, so its message is never repeated.
    throw new UsageError(USAGE);
  }
  const corpus = values.corpus?.trim();
  const runs = (values.run ?? []).map((one) => one.trim()).filter((one) => one !== "");
  if (!corpus || runs.length === 0) throw new UsageError(USAGE);
  return {
    corpus,
    runs,
    shape: shapeOf(values.shape, "--shape", DEFAULT_SHAPE, USAGE),
    resamples: whole(values.resamples, "--resamples", DEFAULT_RESAMPLES, 1, USAGE),
    seed: whole(values.seed, "--seed", DEFAULT_SEED, 0, USAGE),
    out: values.out?.trim() || null,
  };
}

/**
 * Refuses a run holding a case the corpus does not hold: such a case is one the reserve left out
 * (`reserve.ts`), whose outcomes are agreements with the person's answers on INFRA-2897's next
 * final test, or one of another corpus, which nothing here can say is not reserved.
 */
export function refuseRunsOutside(
  runs: readonly RunOutcomes[],
  corpus: ReadonlyMap<string, unknown>
): void {
  for (const run of runs) {
    const outside = [...run.cases.keys()].filter((caseId) => !corpus.has(caseId)).length;
    if (outside > 0) {
      throw new PoolError(
        `${run.directory} holds ${counted(outside, "case")} the corpus does not hold, which ` +
          "the reserve may hold (reserve.ts), so it is not pooled"
      );
    }
  }
}

/** The reading as the command makes it: the runs off a disk, and the record printed and written. */
async function pool(flags: Flags): Promise<number> {
  const corpus = await readCorpus(flags.corpus);
  const runs: RunOutcomes[] = [];
  for (const directory of flags.runs) runs.push(await readRun(directory, flags.shape));
  refuseRunsOutside(runs, corpus.byCaseId);
  const options = { resamples: flags.resamples, seed: flags.seed, shape: flags.shape };
  // The two digests are of two files and neither is read from the other, so they are read
  // together: the record carries both and the order they came back in is in nothing it prints.
  const [command, skill] = await Promise.all([sha256Of(COMMAND_PATH), sha256Of(SKILL_PATH)]);
  const checkout: CheckoutBuild = { command, skill };
  // The builds are the runs' own, read off each run's copy of the skill: which builds there
  // are is the runs' to say, and a reading over runs of two builds is a number of neither.
  const record = recordOf(runs, checkout, options);
  const lines = reportLines(record);
  console.log(lines.join("\n"));
  if (flags.out !== null) {
    const out = await outDirectory(flags.out);
    await mkdir(out, { recursive: true });
    await writeFile(
      join(out, "pool-runs.json"),
      `${JSON.stringify(recordJson(record), null, 2)}\n`,
      "utf8"
    );
    await writeFile(join(out, "pool-runs.md"), `${lines.join("\n")}\n`, "utf8");
    console.log("");
    console.log(`written           ${join(out, "pool-runs.json")}`);
    console.log(`                  ${join(out, "pool-runs.md")}`);
  }
  return EXIT_OK;
}

export async function main(argv: readonly string[]): Promise<number> {
  try {
    return await pool(readFlags(argv));
  } catch (error) {
    if (error instanceof CannotRunError) {
      console.error(error.message);
      return EXIT_CANNOT_RUN;
    }
    throw error;
  }
}

// Only when run: a test that imports `pooledOf` must not run a command.
if (import.meta.main) process.exit(await main(Bun.argv.slice(2)));
