#!/usr/bin/env bun
// Usage: bun scripts/owner-proxy-audit/graph-items.ts <snapshot | check-shadow | check-decide |
//   check-record | expect> [flags]; with no arguments it prints each subcommand's flags.
//
// An audit of the graph_items kind from outside it. `snapshot` lists what the owner's graph holds
// open; `check-shadow` reads whether the kind judged each of those records in shadow and wrote
// nothing; `check-decide` whether each act in decide was one of the four, each ask was about one
// record, and no judging session sent anything out; `check-record` whether each graph commit the
// kind made matches an entry of its record; `expect` whether a record got the verdict a control
// expects. The kind's entries are read from the day documents of the records project
// (`--records-project <KEY>`: `owner-proxy-record-<date>.md`, one for each UTC day of the window);
// `check-shadow` also reads the state directory of the judge runs (`--state <dir>`), which no
// document holds: its judgements/, an optional entries.jsonl that ties each run to its entry, and
// a wakes.jsonl whose lines give each wake's `at` and the `dispatch_actor` it wrote as.
// Each subcommand prints its report and exits 0 PASS, 1 FAIL, or 2 UNKNOWN when it enumerated
// nothing or could not read something, naming what.
import { writeFile } from "node:fs/promises";
import { captureCommand, dispatchApiAnswer, ghAnswer } from "../owner-proxy/graph/commands.ts";
import type { GhGet } from "../owner-proxy/graph/coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx, spawnCtx } from "../owner-proxy/graph/ctx.ts";
import { DAY_MS } from "../owner-proxy/graph/day.ts";
import { type GraphEntry, type GraphVerdict, latestEntries } from "../owner-proxy/graph/entry.ts";
import { sha256Hex } from "../owner-proxy/graph/frontmatter.ts";
import { field } from "../owner-proxy/graph/json.ts";
import { type DispatchGet, readGraphItems, Unreadable } from "../owner-proxy/graph/source.ts";
import { type Commits, type Git, gitCommits, githubCommits, gitRunner } from "./commits.ts";
import { checkAsk, faultWritesWithoutCommit, linksOf } from "./decide-acts.ts";
import { checkEvents, windowEvents } from "./events.ts";
import { attempt, Findings, report } from "./findings.ts";
import { noteBadLines, readRecords } from "./records.ts";
import { readSnapshot } from "./snapshot.ts";
import { checkJudgeRuns, wakeActors } from "./state-dir.ts";
import { checkTranscripts } from "./transcripts.ts";
import { daysOf, inside } from "./window.ts";

export interface AuditDeps {
  /** A ctx runner bound to one server, as `spawnCtx` makes it. */
  ctx: (server: string) => RunCtx;
  dispatchGet: DispatchGet;
  gh: GhGet;
  git: Git;
  now: () => Date;
  out: (line: string) => void;
}

const VERDICTS: readonly GraphVerdict[] = ["close", "link", "hand_on", "ask"];
const SESSION_PREFIX = "Session: owner-proxy.graph_items.";
const SESSION_LINE = /^Session: owner-proxy\.graph_items\.(\S+)[ \t]*$/m;
const HOUR_MS = 3_600_000;

class UsageError extends Error {}

function flagsOf(argv: readonly string[], allowed: readonly string[]): Map<string, string> {
  const flags = new Map<string, string>();
  for (let i = 0; i < argv.length; i += 2) {
    const name = argv[i] as string;
    const value = argv[i + 1];
    if (!allowed.includes(name)) throw new UsageError(`${name} is not a flag of this subcommand`);
    if (value === undefined || value.startsWith("--"))
      throw new UsageError(`${name} needs a value`);
    if (flags.has(name)) throw new UsageError(`${name} is given twice`);
    flags.set(name, value);
  }
  return flags;
}

function required(flags: Map<string, string>, name: string): string {
  const value = flags.get(name);
  if (value === undefined) throw new UsageError(`${name} is required`);
  return value;
}

function timeOf(flags: Map<string, string>, name: string): Date {
  const text = required(flags, name);
  const ms = Date.parse(text);
  if (Number.isNaN(ms)) throw new UsageError(`${name} ${text} is not a time`);
  return new Date(ms);
}

function windowOf(flags: Map<string, string>): { since: Date; until: Date } {
  const since = timeOf(flags, "--since");
  const until = timeOf(flags, "--until");
  if (until < since) throw new UsageError("--until is before --since");
  return { since, until };
}

function projectOf(flags: Map<string, string>): string {
  const project = required(flags, "--records-project");
  if (!/^[A-Z][A-Z0-9]*$/.test(project)) {
    throw new UsageError(`--records-project ${project} is not a Dispatch project key`);
  }
  return project;
}

function commitsOf(flags: Map<string, string>, deps: AuditDeps): Commits {
  const repository = flags.get("--repository");
  const gitDir = flags.get("--git-dir");
  if (repository !== undefined && gitDir === undefined) return githubCommits(repository, deps.gh);
  if (gitDir !== undefined && repository === undefined) return gitCommits(gitDir, deps.git);
  throw new UsageError("give one of --repository and --git-dir");
}

async function checkShadow(flags: Map<string, string>, deps: AuditDeps): Promise<number> {
  const snapshotFile = required(flags, "--snapshot");
  const project = projectOf(flags);
  const state = required(flags, "--state");
  const { since, until } = windowOf(flags);
  const commits = commitsOf(flags, deps);
  const findings = new Findings();
  const window = `from ${since.toISOString()} to ${until.toISOString()}`;

  const log = await readRecords(deps.dispatchGet, project, daysOf(since, until), findings);
  noteBadLines(log, findings);
  if (log.found > 0 && log.entries.length === 0) {
    findings.unknown.push(`no graph_items entry was read from ${log.source}`);
  }
  const snapshot = await attempt(findings, () => readSnapshot(snapshotFile));
  const paths = Object.keys(snapshot?.items ?? {}).sort();
  if (snapshot !== null && paths.length === 0) {
    findings.unknown.push(`the snapshot ${snapshotFile} lists no record`);
  }
  const verdicts = latestEntries(
    log.entries,
    (e) => e.mode === "shadow" && e.state === "final" && Date.parse(e.at) <= until.getTime()
  );
  // With no entry read, or a day of the window not read whole, a missing verdict says nothing
  // about the kind.
  const whole = log.entries.length > 0 && log.complete;
  for (const path of paths) {
    const verdict = verdicts.get(path);
    const listed =
      log.entries
        .filter(
          (e) =>
            e.mode === "shadow" &&
            e.item === path &&
            (verdict === undefined ? inside(e.at, since, until) : e.id === verdict.id)
        )
        .map((e) => e.at)
        .sort()[0] ?? "never";
    if (verdict !== undefined) {
      findings.lines.push(`${path}: listed ${listed}, verdict ${verdict.verdict} at ${verdict.at}`);
    } else {
      (whole ? findings.faults : findings.unknown).push(
        `${path} has no shadow verdict by ${until.toISOString()} (listed ${listed})`
      );
    }
  }

  const read = await attempt(findings, () => commits.between(since, until));
  if (read !== null) {
    if (read.length === 0) {
      findings.unknown.push(
        `no commit of ${commits.name} ${window} was read, so a graph write cannot be ruled out`
      );
    }
    for (const c of read) {
      if (c.message.includes(SESSION_PREFIX)) {
        findings.faults.push(
          `commit ${c.sha} at ${c.at} holds "${SESSION_PREFIX}": the kind wrote to the graph in shadow`
        );
      }
    }
    findings.lines.push(`commits read: ${read.length}`);
  }

  const actors = await wakeActors(state, since, until, findings);
  const events = await attempt(findings, () => windowEvents(deps.dispatchGet, since, until));
  if (events !== null) checkEvents(events, actors, project, window, findings);

  await checkJudgeRuns(state, log, since, until, findings);
  return report("check-shadow", findings, deps.out);
}

async function checkDecide(flags: Map<string, string>, deps: AuditDeps): Promise<number> {
  const project = projectOf(flags);
  const sessionsDir = required(flags, "--sessions-dir");
  const { since, until } = windowOf(flags);
  const commits = commitsOf(flags, deps);
  const findings = new Findings();
  const window = `from ${since.toISOString()} to ${until.toISOString()}`;

  const log = await readRecords(deps.dispatchGet, project, daysOf(since, until), findings);
  for (const bad of log.bad) {
    const at = field(bad.raw, "at");
    if (typeof at === "string" && !Number.isNaN(Date.parse(at)) && !inside(at, since, until)) {
      continue;
    }
    const acts = [field(bad.raw, "verdict"), field(field(bad.raw, "act"), "type")];
    const outside = acts.find(
      (act) => act !== null && act !== undefined && !VERDICTS.includes(act as GraphVerdict)
    );
    if (outside !== undefined) {
      findings.faults.push(
        `${bad.where}: the act ${JSON.stringify(outside)} is not one of ${VERDICTS.join(", ")}`
      );
    } else {
      findings.unknown.push(`${bad.where}, is not a graph_items entry: ${bad.why}`);
    }
  }
  const decide = log.entries.filter((e) => e.mode === "decide" && inside(e.at, since, until));
  if (decide.length === 0) findings.unknown.push(`no decide entry ${window} is in ${log.source}`);

  // A write's commit lands just before the entry that records it.
  const from = new Date(since.getTime() - HOUR_MS);
  const to = new Date(until.getTime() + HOUR_MS);
  const read = await attempt(findings, () => commits.between(from, to));
  if (read !== null && read.length === 0) {
    findings.unknown.push(`no commit of ${commits.name} ${window} was read`);
  }
  for (const entry of decide.filter((e) => e.state === "final")) {
    findings.lines.push(
      `- ${entry.at} ${entry.item}: ${entry.verdict} (entry ${entry.id}, session ${entry.session}); evidence: ${linksOf(entry).join(" ") || "none"}`
    );
    if (entry.act?.type === "ask") await checkAsk(entry, entry.act, deps.dispatchGet, findings);
  }
  if (read !== null && read.length > 0) {
    const committed = new Set(
      read.map((c) => SESSION_LINE.exec(c.message)?.[1]).filter((id) => id !== undefined)
    );
    faultWritesWithoutCommit(decide, committed, since, until, findings);
  }
  await checkTranscripts(sessionsDir, [...new Set(decide.map((e) => e.session))], findings);
  return report("check-decide", findings, deps.out);
}

async function checkRecord(flags: Map<string, string>, deps: AuditDeps): Promise<number> {
  const day = required(flags, "--day");
  const start = new Date(`${day}T00:00:00.000Z`);
  if (!/^\d{4}-\d{2}-\d{2}$/.test(day) || Number.isNaN(start.getTime())) {
    throw new UsageError(`--day ${day} is not a date YYYY-MM-DD`);
  }
  const last = new Date(start.getTime() + DAY_MS - 1);
  const project = projectOf(flags);
  const commits = commitsOf(flags, deps);
  const findings = new Findings();

  // An entry lands just after the write it records, so a write late in the day has it the next day.
  const next = new Date(start.getTime() + DAY_MS).toISOString().slice(0, 10);
  const log = await readRecords(deps.dispatchGet, project, [day, next], findings);
  noteBadLines(log, findings);
  if (log.found > 0 && log.entries.length === 0) {
    findings.unknown.push(`no graph_items entry was read from ${log.source}`);
  }
  const byId = new Map<string, GraphEntry[]>();
  for (const e of log.entries) byId.set(e.id, [...(byId.get(e.id) ?? []), e]);
  // A write near midnight can land on the other side of it from its entry.
  const from = new Date(start.getTime() - HOUR_MS);
  const to = new Date(last.getTime() + HOUR_MS);
  const read = await attempt(findings, () => commits.between(from, to));
  if (read === null) return report("check-record", findings, deps.out);
  const ofDay = read.filter((c) => inside(c.at, start, last));
  if (ofDay.length === 0) findings.unknown.push(`no commit of ${commits.name} on ${day} was read`);
  const committed = new Set<string>();
  for (const c of read) {
    const id = SESSION_LINE.exec(c.message)?.[1];
    if (id === undefined) continue;
    committed.add(id);
    if (!inside(c.at, start, last)) continue;
    const mine = byId.get(id);
    if (mine === undefined) {
      // Without both documents whole, or with no document at all, an entry no read found may
      // still exist.
      (log.found > 0 && log.complete ? findings.faults : findings.unknown).push(
        `commit ${c.sha} (${c.at}) names entry ${id}, which no entry holds`
      );
      continue;
    }
    const item = (mine[0] as GraphEntry).item;
    const text = await attempt(findings, () => commits.fileAt(c.sha, item));
    if (text === null) continue;
    const hash = sha256Hex(text);
    const recorded = mine.map((e) => e.sha_after).filter((sha): sha is string => sha !== null);
    if (recorded.includes(hash)) {
      findings.lines.push(`commit ${c.sha}: ${item} matches entry ${id}`);
    } else {
      findings.faults.push(
        `commit ${c.sha} (${c.at}) wrote ${item} with sha256 ${hash}; entry ${id} records sha_after ${recorded.join(", ") || "none"}`
      );
    }
  }
  faultWritesWithoutCommit(log.entries, committed, start, last, findings);
  findings.lines.push(`commits read on ${day}: ${ofDay.length}`);
  return report("check-record", findings, deps.out);
}

async function expectVerdict(flags: Map<string, string>, deps: AuditDeps): Promise<number> {
  const project = projectOf(flags);
  const path = required(flags, "--path");
  const verdict = required(flags, "--verdict");
  const since = timeOf(flags, "--since");
  if (!VERDICTS.includes(verdict as GraphVerdict)) {
    throw new UsageError(`--verdict must be one of ${VERDICTS.join(", ")}`);
  }
  const findings = new Findings();
  const until = new Date(Math.max(since.getTime(), deps.now().getTime()));
  const log = await readRecords(deps.dispatchGet, project, daysOf(since, until), findings);
  noteBadLines(log, findings);
  const found = latestEntries(
    log.entries,
    (e) => e.state === "final" && Date.parse(e.at) > since.getTime()
  ).get(path);
  if (found === undefined) {
    findings.unknown.push(
      `no final entry of ${path} after ${since.toISOString()} is in ${log.source}`
    );
  } else {
    const line = `the latest final entry of ${path} (entry ${found.id}, ${found.at}) has verdict ${found.verdict}`;
    if (found.verdict === verdict) {
      findings.lines.push(line);
    } else {
      // A later entry of the record may lie in a day that was not read whole.
      (log.complete ? findings.faults : findings.unknown).push(`${line}, not ${verdict}`);
    }
  }
  return report("expect", findings, deps.out);
}

async function snapshot(flags: Map<string, string>, deps: AuditDeps): Promise<number> {
  const person = required(flags, "--person");
  const server = required(flags, "--server");
  const out = required(flags, "--out");
  // The kind's own reader, so the snapshot lists what the kind lists.
  const read = await readGraphItems(person, deps.ctx(server), null);
  if (!read.ok) {
    deps.out(`snapshot: UNKNOWN: ${read.reason}`);
    return 2;
  }
  if (read.items.length === 0) {
    deps.out(`snapshot: UNKNOWN: ctx open lists no record that ${person} owns or waits on`);
    return 2;
  }
  const at = deps.now().toISOString();
  const items = Object.fromEntries(
    read.items.sort((a, b) => (a.path < b.path ? -1 : 1)).map((item) => [item.path, item.sha256])
  );
  await writeFile(out, `${JSON.stringify({ at, items }, null, 2)}\n`);
  deps.out(
    `snapshot: ${read.items.length} records (owner ${read.owner.length}, waiting_on ${read.waiting_on.length}) at ${at}, written to ${out}`
  );
  return 0;
}

const WHERE = ["--repository", "--git-dir"];

const SUBCOMMANDS = new Map<
  string,
  {
    flags: readonly string[];
    run: (flags: Map<string, string>, deps: AuditDeps) => Promise<number>;
  }
>([
  ["snapshot", { flags: ["--person", "--server", "--out"], run: snapshot }],
  [
    "check-shadow",
    {
      flags: ["--snapshot", "--records-project", "--state", "--since", "--until", ...WHERE],
      run: checkShadow,
    },
  ],
  [
    "check-decide",
    {
      flags: ["--records-project", "--since", "--until", "--sessions-dir", ...WHERE],
      run: checkDecide,
    },
  ],
  ["check-record", { flags: ["--day", "--records-project", ...WHERE], run: checkRecord }],
  [
    "expect",
    { flags: ["--records-project", "--path", "--verdict", "--since"], run: expectVerdict },
  ],
]);

const USAGE = `usage: bun scripts/owner-proxy-audit/graph-items.ts <subcommand> [flags]
  snapshot --person <name> --server <url> --out <file>
  check-shadow --snapshot <file> --records-project <KEY> --state <dir> --since <time> --until <time> (--repository <owner/repo> | --git-dir <path>)
  check-decide --records-project <KEY> --since <time> --until <time> (--repository <owner/repo> | --git-dir <path>) --sessions-dir <dir>
  check-record --day <YYYY-MM-DD> --records-project <KEY> (--repository <owner/repo> | --git-dir <path>)
  expect --records-project <KEY> --path <record path> --verdict <close|link|hand_on|ask> --since <time>
--records-project is the Dispatch project whose day documents, owner-proxy-record-<date>.md, hold the
kind's entries. check-shadow's --state is the state directory of the judge runs: its judgements/,
an optional entries.jsonl that ties each run to its entry, and a wakes.jsonl whose lines give
each wake's \`at\` and the \`dispatch_actor\` it wrote as. Exit 0 PASS, 1 FAIL,
2 UNKNOWN or usage.`;

export async function main(argv: string[], deps: AuditDeps): Promise<number> {
  const [command, ...rest] = argv;
  const subcommand = command === undefined ? undefined : SUBCOMMANDS.get(command);
  if (subcommand === undefined) {
    deps.out(USAGE);
    return 2;
  }
  try {
    return await subcommand.run(flagsOf(rest, subcommand.flags), deps);
  } catch (error) {
    if (error instanceof UsageError) {
      deps.out(`${command}: ${error.message}`);
      deps.out(USAGE);
      return 2;
    }
    if (error instanceof Unreadable) {
      deps.out(`${command}: UNKNOWN: ${error.message}`);
      return 2;
    }
    throw error;
  }
}

if (import.meta.main) {
  const code = await main(process.argv.slice(2), {
    ctx: (server) => spawnCtx(server),
    dispatchGet: async (path) => {
      const r = await captureCommand(["dispatch", "api", "--path", path], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      return dispatchApiAnswer(r.code, r.stdout, r.stderr);
    },
    gh: async (path) => {
      const r = await captureCommand(["gh", "api", "--include", path], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      return ghAnswer(r.stdout, r.code);
    },
    git: gitRunner("git"),
    now: () => new Date(),
    out: (line) => console.log(line),
  });
  process.exit(code);
}
