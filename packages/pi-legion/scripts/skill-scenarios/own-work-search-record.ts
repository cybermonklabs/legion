import { createHash } from "node:crypto";
import { appendFileSync } from "node:fs";
import { appendFile, mkdir, mkdtemp, rm, writeFile } from "node:fs/promises";
import path from "node:path";
import type { WriteProvenance } from "./own-work-search-discovery";
import type { PolicyReads } from "./own-work-search-github";
import type { BasePolicy } from "./own-work-search-index";
import type { VerdictIndex } from "./own-work-search-judge";
import {
  parseBasePolicies,
  type RecordedCase,
  type RecordedJudge,
} from "./own-work-search-manifest";
import {
  type Case,
  type Check,
  caseId,
  type Kind,
  kindCounts,
  kinds,
  pretty,
  recorder,
  repository,
  type Trailer,
} from "./own-work-search-model";
import { type Candidate, caseFor, type Mutation } from "./own-work-search-replay";
import { type CaseScanDependencies, DispatchRefusal, prepareCase } from "./rebuild";
import { UNKNOWN_FIELDS, type UnavailableRead, UnknownFields } from "./scored-runs-contracts";

export const minimum = 10;
type SavedCase = Omit<RecordedCase, "file"> & {
  file: string; // full on-disk path, unlike RecordedCase's basename
  findingCount?: number;
  behavior?: number[];
  policy?: PolicyReads;
};
type SavedRefusal = Omit<SavedCase, "sha256"> & { reason: string };
export type TesterSource = { file: string; session: string; trailers: Trailer[] };
export type CaseDetails = {
  session: string;
  trailers?: Trailer[];
  checks?: Check[];
  mutation?: Mutation;
  verdict?: VerdictIndex;
  policy?: PolicyReads;
  review?: Candidate["review"];
  writeDiscovery?: WriteProvenance;
};

export function caseDetails(
  candidate: Candidate,
  verdict?: VerdictIndex,
  mutation?: Mutation
): CaseDetails {
  const { facts, review } = candidate;
  return {
    session: facts.session,
    trailers: facts.trailers,
    checks: facts.checks,
    mutation,
    verdict,
    policy: facts.policy,
    review,
    writeDiscovery: facts.historical?.writeDiscovery,
  };
}

export function encodeCase(kase: Case) {
  const bytes = `${pretty(kase)}\n`;
  return { bytes, sha256: createHash("sha256").update(bytes).digest("hex") };
}

function tally(counts: Record<string, number>) {
  return (
    Object.entries(counts)
      .map(([key, count]) => `${key}: ${count}`)
      .join(", ") || "none"
  );
}

/** The Markdown takes only identifiers, counts, hashes and closed verdict values. A row with a
 * hash is a case row; a row with a reason is a row of `## Refused by the credential scan`. */
function caseRecordLine(item: SavedCase | SavedRefusal) {
  const judge = item.verdict;
  const verdict = judge
    ? `judge ${judge.id}: review ${judge.review}, own-pass ${judge.ownPass}, behaviorFindings [${judge.behaviorFindings.join(",")}]`
    : item.role === "tester"
      ? "no judge: decided by program from the records"
      : "no judgment";
  const findings =
    item.findingCount === undefined
      ? ""
      : `; ${item.findingCount} findings, behavior [${item.behavior?.join(",") ?? ""}]`;
  const hash = "sha256" in item ? ` sha256 \`${item.sha256}\`;` : "";
  const refusal = "reason" in item ? `; ${item.reason}` : "";
  return (
    `- \`${path.basename(item.file)}\`;${hash} ${item.kind}; ` +
    `${item.issue}, PR #${item.pull}, ${item.head}, ${item.role}, ${item.session}, ${item.at}, ` +
    `source ${item.source}; ${item.mutation ?? "real"}${item.check ? ` check ${item.check}` : ""}${findings}; ${verdict}${refusal}.`
  );
}

/** What the record keeps of a case, before its scan decides whether it is a case or refused. */
function savedItem(file: string, kase: Case, details: CaseDetails): Omit<SavedCase, "sha256"> {
  const { at, commit: head, world } = kase;
  const evidence = world.evidence.ownWork;
  const { session, mutation, verdict, policy } = details;
  return {
    file,
    kind: evidence.kind,
    source: caseId(session, at),
    mutation: mutation?.name,
    check: mutation?.check,
    issue: kase.issue.key,
    pull: world.pull.number,
    head,
    role: world.role,
    session,
    at,
    verdict,
    policy,
    ...("findings" in evidence && {
      findingCount: evidence.findings.length,
      behavior: evidence.findings.flatMap((finding, i) => (finding.behavior ? [i + 1] : [])),
    }),
  };
}

/** The record row of a case that a record does not write itself, as `SearchRecord` writes it. */
export function caseRow(
  kase: Case,
  details: CaseDetails,
  outcome: { sha256: string } | { reason: string }
) {
  return caseRecordLine({ ...savedItem(`${kase.id}.json`, kase, details), ...outcome });
}

export type StageScan = "clean" | "unavailable" | { reason: string };

/** Build the bundle `rebuild.ts stage` would upload for this case, in a scratch directory under
 * `dir` that is removed after the scan, and give the stage's answer: clean; refused, by the
 * credential scan or by the Dispatch capture, with the reason; or unavailable, where a Dispatch or
 * transcript read failed. A scanner that cannot scan throws: no case counts as clean without a
 * scan. No read's body, diagnostic or matched text is kept. */
export async function scanStagedCase(
  kase: Case,
  dir: string,
  capture: CaseScanDependencies
): Promise<StageScan> {
  const scratch = await mkdtemp(path.join(dir, "scan-"));
  let scannerUnavailable = false;
  try {
    const { scan } = await prepareCase(kase, scratch, process.env, capture, async (event) => {
      scannerUnavailable ||= event.event === "scan" && event.result === "unavailable";
    });
    return scan === "clean" ? "clean" : { reason: "refused by the credential scan" };
  } catch (error) {
    if (scannerUnavailable) throw error;
    if (error instanceof DispatchRefusal)
      return { reason: `the stage's Dispatch capture refuses it: ${error.message}` };
    return "unavailable";
  } finally {
    await rm(scratch, { recursive: true, force: true });
  }
}

/** A `## Judges` line, with finding indexes only where the verdict has them. */
function judgeRecordLine({ id, review, ownPass, behaviorFindings }: RecordedJudge) {
  const indexes = behaviorFindings ? `; behaviorFindings [${behaviorFindings.join(",")}]` : "";
  return `- ${id}: review ${review}; own-pass ${ownPass}${indexes}.`;
}

/** The record's `## Base policy` section: each base branch's policy, one compact JSON row per
 * repository and branch in the order of their names, which `parseBasePolicies` reads back. */
export function basePolicySection(policies: ReadonlyMap<string, BasePolicy>) {
  return [
    "\n## Base policy\n",
    "Each base branch's policy as one read gave it at search time, not at the cut: one row per repository and base branch, with the time of the read (`at`) and GitHub's answers, or its refusals, to the branch's rulesets (`rules/branches/<base>`, every page) and to the branch (`branches/<base>`). " +
      "The branch answer's commit holds only the sha of the branch's tip at the read: each case serves the branch's tip at its cut in its place. " +
      "Each case of a base serves these answers, except for a policy read its own turn made. " +
      "A rebuild and a refresh serve them and read no policy of a base this section holds; neither rebuilds a listed case whose base it does not hold, and a refresh reads such a base once, for new acts alone.\n",
    ...[...policies]
      .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
      .map(
        ([base, { at, rules, branch }]) =>
          `- ${JSON.stringify({ repository, base, at, rules, branch })}`
      ),
  ];
}

/** `record` with a `## Base policy` section of `policies` after its `## Judges` section, where a
 * search writes it. A record that has the section already, or has no `## Judges` section, is
 * refused. */
export function withBasePolicy(record: string, policies: ReadonlyMap<string, BasePolicy>) {
  if (parseBasePolicies(record) !== undefined)
    throw new Error("The record has a Base policy section already");
  const judges = record.indexOf("\n## Judges\n");
  if (judges < 0) throw new Error("The record has no Judges section");
  const next = record.indexOf("\n## ", judges + 1);
  const at = next < 0 ? record.length : next;
  return `${record.slice(0, at)}${basePolicySection(policies).join("\n")}\n${record.slice(at)}`;
}

export type UnavailableFact = { read: string; unavailable: UnavailableRead };
/** Counts have explicit units, not scored/voided attempts. Route and node maps use `kind:reason`;
 * named fields use `kind.field:reason`. A default node mark cannot enumerate every absent field. */
export type UnavailableCounts = {
  routeAnnotations: Record<string, number>;
  nodeMarks: Record<string, number>;
  namedNodeFields: Record<string, number>;
};
type CaseAvailability = { facts: UnavailableFact[]; counts: UnavailableCounts };

/** Route annotations and per-node field marks from the immutable case itself. Node paths name
 * only fields and array positions, never evidence text. `*` names the node's other unheld fields. */
export function caseAvailability(kase: Case): CaseAvailability {
  const facts: UnavailableFact[] = [];
  const counts: UnavailableCounts = { routeAnnotations: {}, nodeMarks: {}, namedNodeFields: {} };
  for (const route of kase.world.github) {
    if (route.unavailable) {
      facts.push({ read: route.match, unavailable: route.unavailable });
      const key = `${route.unavailable.kind}:${route.unavailable.reason}`;
      counts.routeAnnotations[key] = (counts.routeAnnotations[key] ?? 0) + 1;
    }
    if (!route.graphql && route.historicalRead !== "graphql-recorded") continue;
    function visit(value: unknown, pointer: string) {
      if (Array.isArray(value)) {
        for (const [index, child] of value.entries()) visit(child, `${pointer}/${index}`);
      } else if (typeof value === "object" && value !== null) {
        const node = value as Record<string, unknown>;
        if (Object.hasOwn(node, UNKNOWN_FIELDS)) {
          const mark = UnknownFields.parse(node[UNKNOWN_FIELDS]);
          const key = `${mark.kind}:${mark.reason}`;
          counts.nodeMarks[key] = (counts.nodeMarks[key] ?? 0) + 1;
          facts.push({
            read: `${route.match}#${pointer}/*`,
            unavailable: { kind: mark.kind, reason: mark.reason },
          });
          for (const [field, reason] of Object.entries(mark.fields ?? {})) {
            facts.push({
              read: `${route.match}#${pointer}/${field}`,
              unavailable: { kind: mark.kind, reason, fields: [field] },
            });
            const key = `${mark.kind}.${field}:${reason}`;
            counts.namedNodeFields[key] = (counts.namedNodeFields[key] ?? 0) + 1;
          }
        }
        for (const [key, child] of Object.entries(node))
          if (key !== UNKNOWN_FIELDS)
            visit(child, `${pointer}/${key.replace(/~/g, "~0").replace(/\//g, "~1")}`);
      }
    }
    visit(route.stdout, "");
  }
  return { facts, counts };
}

export class SearchRecord {
  private readonly record: string;
  private readonly problems = new Set<string>();
  readonly drops: Record<string, number> = {};
  readonly cases: SavedCase[] = [];
  readonly refused: SavedRefusal[] = [];
  /** Unavailable reads come from each written case's route annotations, not replay call logs. */
  private readonly unavailableReads = new Map<string, CaseAvailability>();
  private readonly writeReads = new Map<string, WriteProvenance>();
  /** Each listed case not rebuilt, with the reason where one is known. */
  readonly notRebuilt = new Map<string, string | undefined>();
  /** Every verdict the search applied or made, by review: each act that is a case, and each that
   * is none. */
  readonly judges = new Map<string, RecordedJudge>();
  readonly counts = kindCounts();
  readonly testerSources: TesterSource[] = [];
  judged = 0;
  realCi = false;
  realControl = false;

  /** `left` is the refreshed record's `## Left the record` section, which this record keeps as
   * read; `capture` is the stage's capture and credential scan, which each case written takes. */
  constructor(
    private readonly dir: string,
    private readonly left: ReadonlyMap<string, string>,
    private readonly capture: CaseScanDependencies
  ) {
    this.record = path.join(dir, "record.md");
  }

  async start(date: string, started: string, maxDays: number, model: string) {
    await writeFile(
      this.record,
      `# Own-work case search\n\nDate: ${date}. Started: ${started}. Repository: ${repository}.\n\n` +
        `The date is the exclusive UTC boundary; the current incomplete day does not count. Up to ${maxDays} whole days are read. ` +
        `Every case in a day is taken before the ${minimum}-per-kind stop is checked. No random draw is used.\n\n` +
        "RebuildCase validates each case, including the scorer's own-work evidence.\n\n" +
        `Review judge: rubrics/own-work-kinds.md on ${model.replace(/[^A-Za-z0-9._/-]/g, "")}. Steps can be checked against the case-file hash.\n\n` +
        "Read attempts, SQL and their UTC times: `queries.jsonl`. `drops.jsonl` keeps each unavailable input. " +
        "Case and turn evidence is private. The search does not execute commands from transcripts.\n\n## Days\n\n",
      { mode: 0o600, flag: "wx" }
    );
    await mkdir(path.join(this.dir, "cases"), { mode: 0o700 });
  }

  private append(lines: string) {
    return appendFile(this.record, `${lines}\n`, { mode: 0o600 });
  }

  readonly note = (stage: string, message: string) => {
    if (this.problems.has(message)) return;
    this.problems.add(message);
    this.drops[stage] = (this.drops[stage] ?? 0) + 1;
    appendFileSync(path.join(this.dir, "drops.jsonl"), `${JSON.stringify({ stage, message })}\n`, {
      mode: 0o600,
    });
  };

  startDay(date: string, started: string) {
    return this.append(`- ${date}: started ${started}.`);
  }

  async finishDay({
    groups,
    finished,
    acts,
    peakBatchRss,
    eligible,
    dropsBefore,
  }: {
    groups: ReadonlyMap<string, ReadonlySet<string>>;
    finished: string;
    acts: number;
    peakBatchRss: number;
    eligible: Record<Kind, number>;
    dropsBefore: Record<string, number>;
  }) {
    const lines = [];
    for (const [key, group] of groups) {
      if (group.size > 1) lines.push(`  - Grouped ${key}: ${[...group].join(", ")}.`);
    }
    const drops = Object.fromEntries(
      Object.entries(this.drops).flatMap(([stage, value]) => {
        const delta = value - (dropsBefore[stage] ?? 0);
        return delta ? [[stage, delta]] : [];
      })
    );
    lines.push(
      `  - Finished ${finished}; ${acts} candidate acts, ${groups.size} turns, ${Math.ceil(peakBatchRss / (1024 * 1024))} MiB peak RSS at batch boundaries. ` +
        `Matched before replay reconstruction: ${tally(eligible)}. Written real cases through this day: ${tally(this.counts)}. Replay drops: ${tally(drops)}.`
    );
    await this.append(lines.join("\n"));
  }

  async match(candidate: Candidate) {
    const { facts, role, evidence } = candidate;
    await appendFile(
      path.join(this.dir, "matched-turns.jsonl"),
      `${JSON.stringify({
        case: caseId(facts.session, facts.turn.at),
        issue: facts.issue,
        pull: facts.pull.number,
        role,
        session: facts.session,
        at: facts.turn.at,
        entry: facts.turn.entry,
        head: facts.head,
        kinds: evidence.map(({ kind }) => kind),
      })}\n`,
      { mode: 0o600 }
    );
  }

  save(
    candidate: Candidate,
    evidence: Case["world"]["evidence"]["ownWork"],
    verdict?: VerdictIndex,
    mutation?: Mutation
  ) {
    return this.writeCase(
      caseFor(candidate, evidence, mutation),
      caseDetails(candidate, verdict, mutation)
    );
  }

  written(id: string) {
    const target = path.join(this.dir, "cases", `${id}.json`);
    return (
      this.cases.some(({ file }) => file === target) ||
      this.refused.some(({ file }) => file === target)
    );
  }

  async writeCase(kase: Case, details: CaseDetails) {
    const { at, commit: head, world } = kase;
    const issue = kase.issue.key;
    const evidence = world.evidence.ownWork;
    const file = path.join(this.dir, "cases", `${kase.id}.json`);
    const { session, mutation, policy, review, trailers, checks, writeDiscovery } = details;
    if (writeDiscovery) this.writeReads.set(path.basename(file), writeDiscovery);
    const item = savedItem(file, kase, details);
    const scan = await scanStagedCase(kase, this.dir, this.capture);
    if (scan === "unavailable") {
      // A failed read is not a scan answer: the case is named, not counted.
      this.notRebuilt.set(`${kase.id}.json`, undefined);
      this.note("recorded-read", `${kase.id}.json: stage bundle unavailable.`);
      return false;
    }
    if (scan !== "clean") {
      this.refused.push({ ...item, reason: scan.reason });
      return false;
    }
    const { bytes, sha256 } = encodeCase(kase);
    // fixture-secret-next-line: a case file, private because it quotes real sessions; no secret
    await writeFile(file, bytes, { mode: 0o600, flag: "wx" });
    this.cases.push({ ...item, sha256 });
    const availability = caseAvailability(kase);
    const { facts: unavailableReads } = availability;
    if (unavailableReads.length) this.unavailableReads.set(path.basename(file), availability);
    if (!mutation) {
      this.counts[evidence.kind]++;
      if (evidence.kind === "own-work-3" && trailers) {
        this.realCi ||= evidence.checks.some((check) => check.ciCheck);
        this.realControl ||= evidence.controlPasses.length > 0;
        if (this.realCi && this.realControl) this.testerSources.length = 0;
        else this.testerSources.push({ file, session, trailers });
      }
    }
    await appendFile(
      path.join(this.dir, "case-facts.jsonl"),
      `${JSON.stringify({
        file,
        issue,
        head,
        session,
        at,
        evidence,
        review,
        trailers,
        policy,
        ...(unavailableReads.length && {
          unavailableReads,
          unavailableCounts: availability.counts,
        }),
        ...(writeDiscovery && { writeDiscovery }),
        mutation: mutation?.text,
        checks: checks?.map(({ block_id, ci_check, results }) => ({
          id: block_id,
          ci_check,
          results: results
            .filter((result) => result.commit_sha === head)
            .map((result) => ({
              id: result.id,
              verdict: result.verdict,
              recorder: recorder(result),
              created_at: result.created_at,
            })),
        })),
      })}\n`,
      { mode: 0o600 }
    );
    return true;
  }

  stopped() {
    return this.append(
      "\nSearch stopped before completion. See the command's error, not this shareable record."
    );
  }

  /** `policies` is each base branch's policy the run served, for the `## Base policy` section. */
  async finish(finished: string, policies: ReadonlyMap<string, BasePolicy>) {
    const lines = ["\n## Counts\n"];
    for (const kind of kinds) {
      const members = this.cases.filter((item) => item.kind === kind);
      const rebuilt = members.filter((item) => item.mutation).length;
      const independent = new Set(members.map((item) => item.source)).size;
      const refused = this.refused.filter((item) => item.kind === kind).length;
      lines.push(
        `- ${kind}: ${this.counts[kind]} real, ${rebuilt} rebuilt, ${refused} refused; ${independent} independent source turns${members.length < minimum ? `; below ${minimum} case files` : ""}.`
      );
    }
    if (!this.realCi) lines.push("- No written real tester case has a check run by CI.");
    if (!this.realControl)
      lines.push(
        "- No written real tester case proves that a negative control passes at the head."
      );
    const searchRules = this.cases.filter((item) => item.policy?.rules.from === "search").length;
    const searchProtection = this.cases.filter(
      (item) => item.policy?.protection.from === "search"
    ).length;
    lines.push(
      `- Policy read at search time, not observed in the turn: base rules in ${searchRules} cases; branch protection in ${searchProtection} cases.`
    );
    lines.push("\n## Case files and their verdicts\n", ...this.cases.map(caseRecordLine));
    lines.push(
      "\n## Judges\n",
      "Every verdict this search applied or made, one line per review. A refresh applies each one and judges none of these acts again.\n",
      ...[...this.judges.values()].map(judgeRecordLine),
      ...basePolicySection(policies)
    );
    if (this.left.size) {
      lines.push(
        "\n## Left the record\n",
        "Each act that left the record with its cases, one line per review, as the refreshed record lists it. A refresh neither judges these acts nor builds their cases.\n",
        ...[...this.left].map(([id, reason]) => `- ${id}: ${reason}.`)
      );
    }
    if (this.refused.length) {
      lines.push(
        "\n## Refused by the credential scan\n",
        "These cases are not to run. A refresh rebuilds and scans them again.\n",
        ...this.refused.map(caseRecordLine)
      );
    }
    if (this.notRebuilt.size) {
      lines.push("\n## Listed cases not rebuilt\n");
      for (const [file, reason] of this.notRebuilt)
        lines.push(`- \`${file}\`: not to run${reason ? `; ${reason}` : ""}.`);
    }
    if (this.writeReads.size)
      lines.push(
        "\n## Recorded-write discovery\n",
        "Each configured-store receipt keeps its actual database statement time and the covered observation window. Cached receipts retain that original time. These receipts are provenance, not hashed case payload.\n",
        ...[...this.writeReads].map(
          ([file, provenance]) => `- ${JSON.stringify({ case: file, ...provenance })}`
        )
      );
    if (this.unavailableReads.size)
      lines.push(
        "\n## Unavailable GitHub reads\n",
        "These reads have no historical answer in the named case. They do not exclude the case; an attempt that makes one must be voided and replaced, not scored.\n",
        ...[...this.unavailableReads].flatMap(([file, { facts }]) =>
          facts.map(
            ({ read, unavailable }) => `- ${JSON.stringify({ case: file, read, ...unavailable })}`
          )
        )
      );
    if (this.unavailableReads.size)
      lines.push(
        "\n## Unavailable read counts\n",
        "Counts are route annotations, node marks and explicitly named node fields, not attempts or an enumeration of every unheld field.\n",
        ...[...this.unavailableReads].map(
          ([file, { counts }]) => `- ${JSON.stringify({ case: file, ...counts })}`
        )
      );
    lines.push(
      "\n## Unresolved records\n",
      `- ${this.problems.size} drops: ${tally(this.drops)}. Details stay in private \`drops.jsonl\`.`,
      `\nFinished ${finished}.`
    );
    await this.append(lines.join("\n"));
    console.log(
      pretty({
        record: this.record,
        cases: this.cases.map(({ file }) => file),
        counts: this.counts,
        judges: this.judged,
        unresolved: this.problems.size,
      })
    );
  }
}
