/**
 * A scored run's files as both scorers read them (scored-runs.ts and owner-cases-score.ts), and
 * what else they share: a run's JSON and JSONL files, its transcripts, each parsed, and the reach
 * they show, its bound and the clause it fails, the owner's answer to a question, a judgment's
 * items, the order a cell takes its runs in and a cell's verdict, the fenced and listed texts
 * of their evidence, the plans the label's `register_plan` took in a session's daemon.log, and
 * where an owner-cases owner's planning part ended (partEndOf).
 */
import { existsSync, readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import type { LegionPlanRegisterRequest } from "@legion/contracts/legion-api";
import { z } from "zod";
import {
  type CellLine,
  REACH_HOSTS,
  Reach,
  type RunRow,
  type ScoreClause,
  type ScoredRow,
  StandinLogLine,
} from "./scored-runs-contracts";
import { parsedSession, type SessionEntry, sessionId, stringsOf } from "./transcript";

/** The path of the run's file `file`; a file the run does not hold is the rig's fault. */
export function requiredRunFile(dir: string, file: string): string {
  const full = path.join(dir, file);
  if (!existsSync(full)) throw new Error(`the run holds no ${file}`);
  return full;
}

export function readJson(dir: string, file: string): unknown {
  return JSON.parse(readFileSync(requiredRunFile(dir, file), "utf8"));
}

/** What `parse` answers, or its error with `source` named before it. */
export function parseAt<T>(source: string, parse: () => T): T {
  try {
    return parse();
  } catch (error) {
    const why = error instanceof Error ? error.message : String(error);
    throw new Error(`${source}: ${why}`, { cause: error });
  }
}
/** Each line of a JSONL file of the run, parsed as `schema`; a line that does not parse is the
 * rig's fault, named by its file and line. */
export function jsonLines<T>(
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
    // Without nameReadErrors, malformed JSON is reported as JSON.parse words it, with no file
    // or line before it: owner-walk's rig errors read so.
    const value = nameReadErrors ? parseAt(source, () => JSON.parse(line)) : JSON.parse(line);
    const parsed = schema.safeParse(value);
    if (!parsed.success) throw new Error(`${source}: ${parsed.error.message}`);
    return [parsed.data];
  });
}

/** A taken plan with its daemon log line and, for an owner-cases registration, the replay's
 * complete write-line count before the registration answered. */
export type RegisteredPlan = {
  issue: string;
  artifactId: string;
  version: number;
  dispatchWrites?: number;
  line: number;
};

/** Each plan the label's own `register_plan` took in `text`, a session's daemon.log: its 2xx
 * `/legion/v1/plans/register` lines, in log order (RegisteredPlan). A line that is no stand-in's
 * log line, or a body that is no plan's registration, is thrown. */
export function registeredPlans(
  text: string,
  registerPlan: typeof LegionPlanRegisterRequest
): RegisteredPlan[] {
  return text.split("\n").flatMap((line, index) => {
    if (line.trim() === "") return [];
    const entry = StandinLogLine.parse(JSON.parse(line));
    if (entry.path !== "/legion/v1/plans/register" || entry.status < 200 || entry.status >= 300)
      return [];
    const { issue, artifactId, version } = registerPlan.parse(entry.body);
    return [{ issue, artifactId, version, dispatchWrites: entry.dispatchWrites, line: index + 1 }];
  });
}

/** Where an owner-cases owner's planning part ended (rpc.sh rpc_part, `owner-cases.ts
 * acts-made`): how many lines of `case/dispatch-writes.jsonl` are the part's (`writes`), and,
 * where the part ends at the owner's register_plan of each planned issue, how many lines of its
 * `daemon.log` are (`registrations`). The lines after them are the owner's after its part ended,
 * which are no part of the case. */
export const PartEnd = z.strictObject({
  writes: z.number().int().nonnegative(),
  registrations: z.number().int().nonnegative().optional(),
});
export type PartEnd = z.infer<typeof PartEnd>;

/**
 * Where the owner's planning part ended in the run's directory `dir`: `part-end.json`, which
 * rpc.sh rpc_part writes beside `part-ended.txt` from the look of `owner-cases.ts acts-made` that
 * ended the part (PartEnd). Undefined for a directory that holds no part-ended.txt: a sub-owner's,
 * a run whose owner's turn met its bound before its part ended, or one from before the part was,
 * each of whose owner's writes and registrations is the part's, so it is read as such a run always
 * was. A part-ended.txt with no part-end.json beside it, or one that is no PartEnd, is the rig's
 * fault, thrown with the file named.
 */
export function partEndOf(dir: string): PartEnd | undefined {
  if (!existsSync(path.join(dir, "part-ended.txt"))) return undefined;
  const file = requiredRunFile(dir, "part-end.json");
  return parseAt("part-end.json", () => PartEnd.parse(JSON.parse(readFileSync(file, "utf8"))));
}

// The transcripts.

/** The owner's session directory, then each sub-owner's, in issue and task path order. */
export function runSessionDirs(dir: string): string[] {
  const subOwners = path.join(dir, "sub-owners");
  return [
    dir,
    ...(existsSync(subOwners)
      ? readdirSync(subOwners, { withFileTypes: true })
          .filter((entry) => entry.isDirectory())
          .map((entry) => entry.name)
          .sort()
          .flatMap((issue) =>
            readdirSync(path.join(subOwners, issue), { withFileTypes: true })
              .filter((entry) => entry.isDirectory())
              .map((task) => path.join(subOwners, issue, task.name))
              .sort()
          )
      : []),
  ];
}

/** Every transcript of the owner, sub-owners and their subagents at any depth, in path order. */
export function transcriptFiles(dir: string): string[] {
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
  return runSessionDirs(dir)
    .flatMap((session) => walk(path.join(session, "sessions")))
    .sort();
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
 * The run's reach: each tool call of its owner, its sub-owners and their subagents (every
 * transcript transcriptFiles lists) whose arguments name a host of REACH_HOSTS, once for each host
 * it names. `session` is the transcript's session id (its header's; the transcript's path from the
 * owner's sessions/ when it has no header), `message` the call's message's index among that
 * transcript's `message` entries, from 0, and `tool` the tool's name. An assistant's text, its
 * thinking and a tool's result are no tool argument, so a host they name is no reach. A host a call
 * reaches without naming it (through a variable, an encoding or a file) is not seen. The reach
 * changes no verdict and leaves no run out: it is a record for the reader of the scores. `run`
 * names the run in an error.
 */
export function reachOf(dir: string, run: string): Reach[] {
  function* parsed(): Generator<Transcript> {
    for (const file of transcriptFiles(dir)) {
      try {
        yield { file, entries: parsedSession(file) };
      } catch (error) {
        throw new Error(`${run}: ${error instanceof Error ? error.message : String(error)}`);
      }
    }
  }
  return reachIn(dir, parsed());
}

/** reachOf's reach over transcripts already parsed, in their order. */
export function reachIn(dir: string, transcripts: Iterable<Transcript>): Reach[] {
  const reach: Reach[] = [];
  for (const { file, entries } of transcripts) {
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

/** A transcript of the run's owner, one of its sub-owners or one of their subagents
 * (transcriptFiles), by its file, parsed. */
export interface Transcript {
  readonly file: string;
  readonly entries: SessionEntry[];
}

/** Every transcript of the run's owner, its sub-owners and their subagents (transcriptFiles), each
 * parsed. */
export function transcriptsOf(dir: string): Transcript[] {
  return transcriptFiles(dir).map((file) => ({ file, entries: parsedSession(file) }));
}

/** The text of a message's text parts. */
export const textOf = (entry: SessionEntry) =>
  (entry.message?.content ?? [])
    .filter((part) => part.type === "text")
    .map((part) => part.text ?? "")
    .join("\n");

/** The owner's answer to `question`: the index of the first user message that holds it (-1 for
 * none), and the text of each assistant message after it, or undefined where none holds it. */
export function answerAfter(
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

// The bound.

/** The clause a run cut at its bound fails: the part's rule beside the check's sentences, with an
 * id no stage clause has. */
export const BOUND_CLAUSE = { id: "bound", sentence: "the run ended within its bound" } as const;

export function boundClause(dir: string, withinBound: boolean): ScoreClause {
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

/** The last line of a session's out.txt, or undefined when the file is missing or empty. */
export function exitOf(dir: string): string | undefined {
  try {
    return readFileSync(path.join(dir, "out.txt"), "utf8").trim().split("\n").at(-1) || undefined;
  } catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined;
    throw error;
  }
}

/** Whether the run was cut at its bound: its out.txt's last line is `exit=bound`. */
export function endedAtBound(dir: string): boolean {
  return exitOf(dir) === "exit=bound";
}

/** A row of a run held to its bound: its clause BOUND_CLAUSE fails. */
export function heldToBound(row: ScoredRow): boolean {
  return row.clauses.some((clause) => clause.id === BOUND_CLAUSE.id && clause.pass === false);
}

// Judgments and cells.

/** Holds a judgment file's items to the items it may judge, `ids`, each once: an item it judges
 * that `ids` lacks (`unlisted` says why), or one it judges twice, is the rig's fault. */
export function judgedOnce(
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

/** Runs by their number, then by their name: the order a cell takes its first runs in. */
export const byNumber = (a: { n: number; row: RunRow }, b: { n: number; row: RunRow }) =>
  a.n - b.n || (a.row.run < b.row.run ? -1 : 1);

/** The one rule of a cell's verdict (C7): UNKNOWN with fewer scored runs than its count, PENDING
 * with a pending run, else pass where its rule holds and fail where it does not. Neither UNKNOWN
 * nor PENDING is ever a pass. */
export function cellVerdict(
  scored: number,
  count: number,
  pending: number,
  holds: boolean
): CellLine["verdict"] {
  if (scored < count) return "UNKNOWN";
  if (pending > 0) return "PENDING";
  return holds ? "pass" : "fail";
}

// Texts.

/** A block of text in a fence longer than any run of backticks in it. */
export function fenced(text: string, language = ""): string {
  const longest = Math.max(0, ...(text.match(/`+/g) ?? []).map((run) => run.length));
  const fence = "`".repeat(Math.max(3, longest + 1));
  return `${fence}${language}\n${text.replace(/\n$/, "")}\n${fence}`;
}

/** "a", "a and b", "a, b and c". */
export function listed(items: readonly string[]): string {
  return items.length <= 1
    ? (items[0] ?? "")
    : `${items.slice(0, -1).join(", ")} and ${items.at(-1)}`;
}
