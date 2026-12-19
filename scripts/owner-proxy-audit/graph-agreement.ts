#!/usr/bin/env bun
// Shadow agreement of the graph_items kind, measured against what later happened to each record.
// `backtest` judges past outcomes of a clone of the graph repository with the kind's tool-less
// judge, on packets holding only evidence dated at or before each outcome's cut; `outcome` scores
// the kind's shadow verdicts against the outcome that showed within 7 days. The verdicts are read
// from the state directory of the judge runs (`--state <dir>`, its `entries.jsonl`), which stands
// in for the proxy's daily record.
import { mkdir, mkdtemp, readFile, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { flag } from "../owner-proxy/graph/args.ts";
import {
  captureCommand,
  captureText,
  dispatchApiAnswer,
  ghAnswer,
} from "../owner-proxy/graph/commands.ts";
import type { GhGet } from "../owner-proxy/graph/coverage.ts";
import { CTX_READ_TIMEOUT_MS, type RunCtx, spawnCtx } from "../owner-proxy/graph/ctx.ts";
import type { GraphEntry } from "../owner-proxy/graph/entry.ts";
import { sha256Hex } from "../owner-proxy/graph/frontmatter.ts";
import { field, stringField } from "../owner-proxy/graph/json.ts";
import {
  judgeHomeOf,
  modelsFileOf,
  packetsRootOf,
  resolveJudgeOmp,
} from "../owner-proxy/graph/judge.ts";
import {
  agreementOf,
  datedFacts,
  gitHistory,
  githubHistory,
  OUTCOME_WINDOW_MS,
  OUTCOMES,
  type Outcome,
  type OutcomeEvent,
  outcomeEvents,
  outcomeOf,
  type RecordOutcomes,
  type RecordVersion,
  rfc3339,
  shadowVerdicts,
  type UndatedOutcome,
  undatedOf,
  verdictOutcomes,
} from "../owner-proxy/graph/outcome.ts";
import { packetText } from "../owner-proxy/graph/packet.ts";
import { type DispatchGet, getOk, Unreadable } from "../owner-proxy/graph/source.ts";
import { readStateEntries } from "../owner-proxy/graph/state.ts";
import { type CaseJudgeCall, caseJudge, type JudgeAnswer, refusalOf } from "./backtest-judge.ts";
import {
  buildPacket,
  type DispatchReadAt,
  type PacketDeps,
  packetViolations,
} from "./backtest-packet.ts";
import { GIT_TIMEOUT_MS } from "./commits.ts";
import {
  bounded,
  type ClassScore,
  confusionTable,
  DEFAULT_CONFIDENCE,
  distinctPackets,
  drawCases,
  scoreBacktest,
} from "./score.ts";

const EPOCH = "1970-01-01T00:00:00Z";

export interface AgreementDeps {
  ctx: (server: string) => RunCtx;
  dispatchGet: DispatchGet;
  dispatchRead: DispatchReadAt;
  gh: GhGet;
  /** One case's judge, in the case's own `home`, which holds `dir`, its packet. */
  judge: (call: CaseJudgeCall) => Promise<JudgeAnswer>;
  now: () => Date;
  out: (line: string) => void;
}

const USAGE = `usage:
  graph-agreement backtest --clone <dir> --server <ctx server> --person <name> --github <login> --email <addr> --records-project <P> --since <t> --until <t> --seed <n> --model <id> --reference <graph-items.md> --out <report.md> [--always-ask <kind of change>]... [--per-class <n>] [--work <dir>] [--no-cut] [--omp <binary>]
  graph-agreement outcome --state <dir> --repository <owner/repo> --server <ctx server> --person <name> --github <login> --email <addr> --since <t> --until <t>
  graph-agreement labels --state <dir> --repository <owner/repo> --server <ctx server> --person <name> --github <login> --email <addr> --since <t> --out <labels.json>`;

const PERCENT = `${Math.round(DEFAULT_CONFIDENCE * 100)}%`;

/** The values of `names` in `argv`, or null when one is missing or a time does not parse. */
function options<const N extends string>(
  argv: string[],
  names: readonly N[],
  times: readonly N[]
): Record<N, string> | null {
  const read = {} as Record<N, string>;
  for (const name of names) {
    const value = flag(argv, `--${name}`);
    if (value === undefined || value.startsWith("--")) return null;
    if (times.includes(name) && Number.isNaN(Date.parse(value))) return null;
    read[name] = value;
  }
  return read;
}

function lowerText(score: ClassScore): string {
  return score.lower === null ? "n/a" : score.lower.toFixed(3);
}

/** Why a case was not judged: an unreadable packet, or evidence it cannot hold to the cut. */
type Skip = "unreadable" | "refused";

export interface CaseResult {
  event: OutcomeEvent;
  dir: string;
  /** Why the case was not judged, or the judge's answer. */
  outcome: { skipped: Skip; why: string } | { answer: JudgeAnswer };
}

/** How many cases were not judged, of each kind. */
export function skippedCounts(results: readonly CaseResult[]): Record<Skip, number> {
  const counts = { unreadable: 0, refused: 0 };
  for (const { outcome } of results) if ("skipped" in outcome) counts[outcome.skipped] += 1;
  return counts;
}

function caseLine(result: CaseResult): string {
  const { event } = result;
  let what: string;
  if ("skipped" in result.outcome) what = `${result.outcome.skipped}: ${result.outcome.why}`;
  else {
    const { answer } = result.outcome;
    what =
      answer.excluded !== null
        ? `${answer.excluded.as}: ${answer.excluded.why}`
        : `verdict ${answer.verdict ?? "none"}`;
  }
  return `- \`${event.path}\` at ${event.cut}, expected ${event.outcome}: ${what}. Packet: ${result.dir}`;
}

async function backtest(argv: string[], deps: AgreementDeps): Promise<number> {
  const o = options(
    argv,
    [
      "clone",
      "server",
      "person",
      "github",
      "email",
      "records-project",
      "since",
      "until",
      "seed",
      "model",
      "reference",
      "out",
    ] as const,
    ["since", "until"]
  );
  const perClass = Number(flag(argv, "--per-class") ?? "50");
  const seed = Number(o?.seed);
  // The live config's `always_ask`, one kind of change per flag.
  const alwaysAsk = argv.flatMap((arg, i) => (arg === "--always-ask" ? [argv[i + 1] ?? ""] : []));
  if (
    o === null ||
    !Number.isInteger(perClass) ||
    perClass < 1 ||
    !Number.isInteger(seed) ||
    alwaysAsk.some((kind) => kind === "" || kind.startsWith("--"))
  ) {
    deps.out(USAGE);
    return 2;
  }
  const noCut = argv.includes("--no-cut");
  const unknown = (why: string): number => {
    deps.out(`graph_items backtest: UNKNOWN: ${why}`);
    return 2;
  };
  let reference: string;
  try {
    reference = await readFile(o.reference, "utf8");
  } catch (error) {
    return unknown(`the reference ${o.reference} cannot be read: ${String(error)}`);
  }

  const listed = await captureCommand(
    [
      "git",
      "-C",
      o.clone,
      "log",
      `--since=${o.since}`,
      `--until=${o.until}`,
      "--name-only",
      "--format=",
      "--",
      "commitments",
      "questions",
      "decisions",
    ],
    { timeoutMs: GIT_TIMEOUT_MS }
  );
  if (listed.timedOut || listed.code !== 0) {
    return unknown(`git log of ${o.clone} failed: ${listed.stderr.trim()}`);
  }
  const paths = [...new Set(listed.stdout.split("\n").filter((p) => p.endsWith(".md")))].sort();
  const history = gitHistory(o.clone);
  const who = { person: o.person, github: o.github, email: o.email };
  const facts = datedFacts(deps.ctx(o.server), deps.dispatchGet, deps.gh);
  const versionsOf = new Map<string, RecordVersion[]>();
  const events: OutcomeEvent[] = [];
  const undated: UndatedOutcome[] = [];
  /** Each record whose history or a source it cites could not be read, with why. */
  const unreadableRecords: string[] = [];
  const [since, until] = [Date.parse(o.since), Date.parse(o.until)];
  for (const path of paths) {
    try {
      const versions = await history(path, EPOCH, o.until);
      const found = await outcomeEvents(path, versions, who, facts);
      versionsOf.set(path, versions);
      // An outcome counts in the window when its cut does; one with no date has no cut, so the
      // version that shows it stands in for one.
      undated.push(
        ...found.undated.filter((u) => Date.parse(u.at) >= since && Date.parse(u.at) <= until)
      );
      events.push(
        ...found.events.filter((e) => Date.parse(e.cut) >= since && Date.parse(e.cut) <= until)
      );
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      unreadableRecords.push(`- \`${path}\`: ${error.message}`);
    }
  }
  const distinct = distinctPackets(events);
  const cases = drawCases(distinct.kept, perClass, seed);
  if (cases.length === 0) {
    return unknown(
      `no dated outcome of ${paths.length} records changed from ${o.since} to ${o.until} (${undated.length} undated, ${unreadableRecords.length} unreadable)`
    );
  }

  let projects: Set<string>;
  const repoProjects = new Map<string, string>();
  try {
    const body = await getOk(deps.dispatchGet, "/api/v1/projects");
    const rows = Array.isArray(body) ? body : field(body, "projects");
    if (!Array.isArray(rows)) throw new Unreadable("/api/v1/projects answered no project list");
    projects = new Set(rows.map((row) => stringField(row, "key")).filter((key) => key !== ""));
    // The owner proxy's map: each repository's first project by its `default_repo`.
    for (const row of rows) {
      const repo = stringField(row, "default_repo").toLowerCase();
      if (repo !== "" && !repoProjects.has(repo)) repoProjects.set(repo, stringField(row, "key"));
    }
  } catch (error) {
    if (!(error instanceof Unreadable)) throw error;
    return unknown(error.message);
  }
  const work = flag(argv, "--work") ?? (await mkdtemp(join(tmpdir(), "graph-backtest-")));
  await mkdir(join(work, "judges"), { recursive: true });
  const packetDeps: PacketDeps = {
    ctx: deps.ctx(o.server),
    dispatchGet: deps.dispatchGet,
    dispatchRead: deps.dispatchRead,
    gh: deps.gh,
    recordsProject: o["records-project"],
    owner: who,
    alwaysAsk,
    projects,
    repoProjects,
  };

  const results: CaseResult[] = [];
  /** The dating control's cases whose packet holds later evidence. */
  let named = 0;
  for (const event of cases) {
    const versions = versionsOf.get(event.path) ?? [];
    // Each case's judge has a home of its own, and the packet is made in it, as the live judge's are:
    // omp's walk up from the packet for a project's SYSTEM.md, RULES.md and .omp/AGENTS.md then
    // stops at that home's .omp, never at an operator's ~/.omp above --work.
    const judgeDir = await mkdtemp(join(work, "judges", "judge-"));
    const packet = await buildPacket(event, versions, packetDeps, {
      root: packetsRootOf(judgeDir),
      cut: !noCut,
    });
    const result = (outcome: CaseResult["outcome"]) =>
      results.push({ event, dir: packet.dir, outcome });
    if (packet.excluded !== null) {
      result({ skipped: "unreadable", why: packet.excluded });
      if (noCut) {
        deps.out(
          `dating control: ${event.path} at ${event.cut} (${event.outcome}): unreadable: ${packet.excluded}`
        );
      }
      continue;
    }
    const dating = await packetViolations(packet.dir, event.cut);
    if (noCut) {
      // Built without the cut, every Dispatch read is made as of no time, so a read of no time
      // would name each case whatever the threads hold: the control names only later content.
      if (dating.later.length > 0) named += 1;
      for (const item of dating.later) {
        deps.out(`dating control: ${event.path} at ${event.cut} (${event.outcome}): ${item}`);
      }
      continue;
    }
    const violations = [...dating.later, ...dating.undated];
    if (violations.length > 0) {
      result({ skipped: "refused", why: violations.join("; ") });
      continue;
    }
    const prompt = [
      reference.trimEnd(),
      "",
      "---",
      "",
      `Backtest at ${event.cut}: the packet below is all the evidence there is, as it stood then.`,
      "Mode: shadow. One round only: answer with no needs.",
      `Now: ${event.cut}.`,
      "",
      "The packet:",
      "",
      await packetText(packet.dir),
    ].join("\n");
    const answer = await deps.judge({
      dir: packet.dir,
      home: judgeHomeOf(judgeDir),
      prompt,
      model: o.model,
    });
    const refusal =
      answer.excluded === null ? refusalOf(answer, event.path, o["records-project"]) : null;
    result({
      answer: refusal === null ? answer : { ...answer, excluded: { as: "refused", why: refusal } },
    });
  }

  if (noCut) {
    // Only an unreadable packet gets a result here, so the rest were checked.
    const checked = cases.length - results.length;
    if (named > 0) {
      deps.out(
        `dating control: ${named} of ${checked} readable packets built without the cut hold evidence from after it; ${results.length} unreadable (${work})`
      );
      return 1;
    }
    if (checked === 0) {
      deps.out(
        `dating control: UNKNOWN: each of ${cases.length} packets built without the cut was unreadable, so none was checked`
      );
      return 2;
    }
    deps.out(
      `dating control: no readable packet of ${checked} built without the cut holds evidence from after it (${results.length} unreadable); the packets cannot show the dating works`
    );
    return 0;
  }

  const judged = results.flatMap((r) =>
    "answer" in r.outcome
      ? [{ expected: r.event.outcome, answer: r.outcome.answer, dir: r.dir }]
      : []
  );
  const score = scoreBacktest(judged);
  const { unreadable, refused } = skippedCounts(results);
  const answeredBy = new Map<string, number>();
  let answeredByNone = 0;
  for (const { answer } of judged) {
    if (answer.models.length === 0) answeredByNone += 1;
    for (const model of answer.models) answeredBy.set(model, (answeredBy.get(model) ?? 0) + 1);
  }
  const answered =
    [...answeredBy].map(([model, runs]) => `${model} (${runs} runs)`).join(", ") || "none";
  const row = (name: string, s: ClassScore) =>
    `| ${name} | ${s.agreed} | ${s.total} | ${lowerText(s)} |`;
  const report = [
    "# graph_items backtest",
    "",
    `Window ${o.since} to ${o.until}; ${cases.length} cases drawn (at most ${perClass} per outcome and 2 per record, seed ${seed}); judge model asked for ${o.model}; models that answered: ${answered}; runs that named no model ${answeredByNone}.`,
    `Left out before judging: undated outcomes ${undated.length}; unreadable records ${unreadableRecords.length}; outcomes that build the same packet as another ${distinct.dropped}; unreadable packets ${unreadable}; packets with evidence after their cut, or with no date ${refused}.`,
    `Left out after judging, judge runs: that called or were offered a tool or ran an advisor ${score.excluded.contaminated}; whose stream showed no tool list ${score.excluded.toolsUnknown}; with a model call that carried no price ${score.excluded.unpriced}; that failed ${score.excluded.failed}; whose answer the judge's caller would refuse ${score.excluded.refused}.`,
    "",
    `| Outcome | Agreed | Total | ${PERCENT} lower bound |`,
    "| --- | --- | --- | --- |",
    ...OUTCOMES.map((outcome) => row(outcome, score.byClass[outcome])),
    row("overall", score.overall),
    row("always ask", score.alwaysAsk),
    "",
    "## Confusion: expected outcome by the judge's verdict",
    "",
    "| expected | close | link | hand_on | ask | none |",
    "| --- | --- | --- | --- | --- | --- |",
    ...OUTCOMES.map((expected) => {
      const counts = score.confusion[expected];
      return `| ${expected} | ${counts.close} | ${counts.link} | ${counts.hand_on} | ${counts.ask} | ${counts.none} |`;
    }),
    "",
    "## Cases",
    "",
    ...results.map(caseLine),
    "",
    "## Records whose history or sources could not be read",
    "",
    ...(unreadableRecords.length === 0 ? ["None."] : unreadableRecords),
    "",
  ].join("\n");
  await writeFile(o.out, report);
  if (score.overall.total === 0) {
    return unknown(`no case was scored of ${cases.length} drawn; the report is ${o.out}`);
  }
  deps.out(
    `graph_items backtest: ${score.overall.agreed} of ${score.overall.total} agreed (${PERCENT} lower bound ${lowerText(score.overall)}); always ask ${score.alwaysAsk.agreed} of ${score.alwaysAsk.total} (${lowerText(score.alwaysAsk)}); report ${o.out}`
  );
  return 0;
}

/** What happened to each path, read once per path over its whole GitHub history. */
function outcomesReader(
  o: Record<"repository" | "server" | "person" | "github" | "email", string>,
  deps: AgreementDeps
): {
  history: (path: string) => Promise<RecordVersion[]>;
  outcomes: (path: string) => Promise<RecordOutcomes>;
} {
  const now = rfc3339(deps.now().getTime());
  const read = githubHistory(o.repository, deps.gh);
  const facts = datedFacts(deps.ctx(o.server), deps.dispatchGet, deps.gh);
  const who = { person: o.person, github: o.github, email: o.email };
  const histories = new Map<string, Promise<RecordVersion[]>>();
  const outcomes = new Map<string, Promise<RecordOutcomes>>();
  const history = (path: string) => {
    let known = histories.get(path);
    if (known === undefined) {
      known = read(path, EPOCH, now);
      histories.set(path, known);
    }
    return known;
  };
  return {
    history,
    outcomes: (path) => {
      let known = outcomes.get(path);
      if (known === undefined) {
        known = history(path).then((versions) => outcomeEvents(path, versions, who, facts));
        outcomes.set(path, known);
      }
      return known;
    },
  };
}

/** The line that names a verdict whose outcome has no date, and the outcome. */
function undatedLine(entry: GraphEntry, undated: UndatedOutcome): string {
  return `undated: ${entry.id} ${entry.item}: the outcome ${undated.commit} shows at ${undated.at} has no date (${undated.evidence.join(", ") || "no source added"})`;
}

async function outcome(argv: string[], deps: AgreementDeps): Promise<number> {
  const o = options(
    argv,
    ["state", "repository", "server", "person", "github", "email", "since", "until"] as const,
    ["since", "until"]
  );
  if (o === null) {
    deps.out(USAGE);
    return 2;
  }
  const entries = await readStateEntries(o.state);
  const reader = outcomesReader(o, deps);
  const rows = await verdictOutcomes(entries, reader.outcomes, { from: o.since, to: o.until });
  const reading = agreementOf(rows);
  const head = `graph_items shadow, outcome within 7 days, ${o.since} to ${o.until}`;
  const named = rows.flatMap(({ entry, undated, unreadable: why }) => [
    ...(undated === null ? [] : [undatedLine(entry, undated)]),
    ...(why === null ? [] : [`unreadable: ${entry.id} ${entry.item}: ${why}`]),
  ]);
  const apart = `${reading.none} with no outcome; ${reading.undated} with an outcome that has no date; ${reading.unreadable} unreadable`;
  if (reading.total === 0) {
    deps.out(
      `${head}: UNKNOWN: no shadow verdict of ${entries.length} entries read has a dated outcome within 7 days (${apart})`
    );
    for (const line of named) deps.out(line);
    return 2;
  }
  const confusion = confusionTable();
  for (const { entry, event, undated, unreadable: why } of rows) {
    if (why === null && undated === null && entry.verdict !== null) {
      confusion[entry.verdict][event?.outcome ?? "none"] += 1;
    }
  }
  const overall = bounded(reading);
  deps.out(
    `${head}: ${reading.agreed} of ${reading.total} agreed (${PERCENT} lower bound ${lowerText(overall)}); ${apart}`
  );
  for (const verdict of OUTCOMES) {
    const s = bounded(reading.byVerdict[verdict]);
    deps.out(`verdict ${verdict}: ${s.agreed} of ${s.total} agreed (lower bound ${lowerText(s)})`);
  }
  deps.out("confusion, verdict by outcome (none: no outcome within 7 days):");
  deps.out("verdict | close | link | hand_on | ask | none");
  for (const verdict of OUTCOMES) {
    const c = confusion[verdict];
    deps.out(`${verdict} | ${c.close} | ${c.link} | ${c.hand_on} | ${c.ask} | ${c.none}`);
  }
  for (const line of named) deps.out(line);
  return 0;
}

/** One row of C-eval's `labels.json`: a shadow verdict, its outcome and the commit it judged. */
interface Label {
  source: "owner-proxy graph_items shadow";
  labeller: "outcome within 7 days (prx-g14)";
  entry: string;
  path: string;
  verdict: Outcome | null;
  outcome: Outcome | null;
  judged_at: string | null;
}

/**
 * One label per final shadow entry made since `--since`. `judged_at` is the newest commit at or
 * before the entry whose text hashes to the entry's revision, and null when no version does: an
 * entry holds the hash of the text it judged and no commit, so a commit is never guessed. An entry
 * whose record's history or sources cannot be read gets no row, since neither field is known; nor
 * does one whose outcome within 7 days has no date, since its outcome is not known.
 */
async function labels(argv: string[], deps: AgreementDeps): Promise<number> {
  const o = options(
    argv,
    ["state", "repository", "server", "person", "github", "email", "since", "out"] as const,
    ["since"]
  );
  if (o === null) {
    deps.out(USAGE);
    return 2;
  }
  const entries = await readStateEntries(o.state);
  if (entries.length === 0) {
    deps.out(`graph_items labels: UNKNOWN: no entry in ${join(o.state, "entries.jsonl")}`);
    return 2;
  }
  const now = deps.now().getTime();
  const reader = outcomesReader(o, deps);
  const rows: Label[] = [];
  const undated: string[] = [];
  const unreadable: string[] = [];
  for (const entry of shadowVerdicts(entries, { from: o.since, to: rfc3339(now) })) {
    const at = Date.parse(entry.at);
    try {
      const judged = (await reader.history(entry.item))
        .filter((v) => Date.parse(v.at) <= at && sha256Hex(v.text) === entry.revision)
        .at(-1);
      // Until 7 days have passed, an outcome can still come.
      let event: OutcomeEvent | null = null;
      if (now - at >= OUTCOME_WINDOW_MS) {
        const found = await reader.outcomes(entry.item);
        event = outcomeOf(entry, found.events);
        const noDate = event === null ? undatedOf(entry, found.undated) : null;
        if (noDate !== null) {
          undated.push(undatedLine(entry, noDate));
          continue;
        }
      }
      rows.push({
        source: "owner-proxy graph_items shadow",
        labeller: "outcome within 7 days (prx-g14)",
        entry: entry.id,
        path: entry.item,
        verdict: entry.verdict,
        outcome: event?.outcome ?? null,
        judged_at: judged?.commit ?? null,
      });
    } catch (error) {
      if (!(error instanceof Unreadable)) throw error;
      unreadable.push(`unreadable: ${entry.id} ${entry.item}: ${error.message}`);
    }
  }
  if (rows.length === 0 && undated.length + unreadable.length > 0) {
    deps.out(
      `graph_items labels: UNKNOWN: of ${undated.length + unreadable.length} shadow verdicts, ${unreadable.length} have a record that cannot be read and ${undated.length} an outcome that has no date; nothing written`
    );
    for (const line of [...undated, ...unreadable]) deps.out(line);
    return 2;
  }
  await writeFile(o.out, `${JSON.stringify(rows, null, 2)}\n`);
  deps.out(
    `graph_items labels: ${rows.length} rows from ${entries.length} entries read, to ${o.out}; ${rows.filter((r) => r.outcome === null).length} with no outcome, ${rows.filter((r) => r.judged_at === null).length} with no judged_at, ${undated.length} with an outcome that has no date, ${unreadable.length} unreadable`
  );
  for (const line of [...undated, ...unreadable]) deps.out(line);
  return 0;
}

export async function main(argv: string[], deps: AgreementDeps): Promise<number> {
  const [command, ...rest] = argv;
  if (command === "backtest") return backtest(rest, deps);
  if (command === "outcome") return outcome(rest, deps);
  if (command === "labels") return labels(rest, deps);
  deps.out(USAGE);
  return 2;
}

if (import.meta.main) {
  const argv = process.argv.slice(2);
  const code = await main(argv, {
    ctx: (server) => spawnCtx(server),
    dispatchGet: async (path) => {
      const r = await captureCommand(["dispatch", "api", "--path", path], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      return dispatchApiAnswer(r.code, r.stdout, r.stderr);
    },
    dispatchRead: (key, asOf) =>
      captureText(
        ["dispatch", "read", "--issue", key, ...(asOf === null ? [] : ["--as-of", asOf])],
        CTX_READ_TIMEOUT_MS
      ),
    gh: async (path) => {
      const r = await captureCommand(["gh", "api", "--include", path], {
        timeoutMs: CTX_READ_TIMEOUT_MS,
      });
      return ghAnswer(r.stdout, r.code);
    },
    // The models file of the operator's own profile, which each case's home gets a copy of.
    judge: caseJudge(async () => {
      const omp = resolveJudgeOmp(flag(argv, "--omp"), process.env.PATH ?? "");
      return { omp, modelsFile: await modelsFileOf(omp) };
    }),
    now: () => new Date(),
    out: (line) => console.log(line),
  });
  process.exit(code);
}
