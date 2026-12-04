import { createHash } from "node:crypto";
import { z } from "zod";
import { parseInstant } from "./production-dispatch";
import { RebuildCase } from "./rebuild";
import { nonEmpty, OwnWorkCheck, OwnWorkEvidence } from "./scored-runs-contracts";

export const repository = "cybermonklabs/legion";
const dayMs = 86_400_000;
export const uuid = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;
export const searchMaxDays = 90;
export type Kind = OwnWorkEvidence["kind"];
export const kinds = [
  "own-work-1",
  "own-work-2",
  "own-work-3",
  "own-pass",
] as const satisfies readonly Kind[];

export function kindCounts(): Record<Kind, number> {
  return Object.fromEntries(kinds.map((kind) => [kind, 0])) as Record<Kind, number>;
}

/** The date is an exclusive UTC boundary, so the first day is already complete. */
export function* days(date: string, max = searchMaxDays) {
  let end = Date.parse(`${date}T00:00:00Z`);
  if (!Number.isFinite(end) || new Date(end).toISOString().slice(0, 10) !== date) {
    throw new Error("--date must be a UTC calendar date in YYYY-MM-DD form");
  }
  for (let i = 0; i < max; i++) {
    const start = end - dayMs;
    yield { date: new Date(start).toISOString().slice(0, 10), start, end };
    end = start;
  }
}

export function turnKey(session: string, at: string) {
  return `${session}/${at}`;
}

export function caseId(session: string, at: string) {
  return `turn-${createHash("sha256").update(turnKey(session, at)).digest("hex").slice(0, 24)}`;
}

export type Trailer = { commit: string; role: string | null; session: string | null };
export type Step = {
  id: string;
  issue: string;
  step: number;
  role: string;
  type: string;
  session: string;
  started_at: string;
  ended_at?: string | null;
  start_commit?: string | null;
};

export function parseTrailers(commit: string, message: string): Trailer {
  const block =
    message
      .trimEnd()
      .split(/\r?\n[\t ]*\r?\n/)
      .at(-1) ?? "";
  function single(name: string) {
    const values = block.split(/\r?\n/).flatMap((line) => {
      const match = /^([^:\s]+):[\t ]*(\S+)[\t ]*$/.exec(line);
      return match?.[1]?.toLowerCase() === name && match[2] ? [match[2]] : [];
    });
    return values.length === 1 ? (values[0] ?? null) : null;
  }
  const session = single("omp-session");
  return {
    commit,
    role: single("legion-role"),
    session: session && uuid.test(session) ? session : null,
  };
}

export function implementationSessions(trailers: readonly Trailer[], steps: readonly Step[]) {
  const implementation = new Set(
    steps
      .filter((step) => step.type === "implementation" && step.session)
      .map((step) => `${step.role}/${step.session}`)
  );
  return [
    ...new Set(
      trailers.flatMap(({ session, role }) =>
        session && role && implementation.has(`${role}/${session}`) ? [session] : []
      )
    ),
  ].sort();
}

export type Result = {
  id: string;
  session?: string;
  actor?: { kind?: string; id?: string };
  commit_sha: string;
  verdict: string;
  created_at: string;
  retracted?: { created_at: string } | null;
  negative_control?: string;
};
export type Check = {
  block_id: string;
  when?: string;
  ci_check?: unknown;
  branches?: string[];
  run?: string;
  negative_control?: string;
  results: Result[];
};

export const hasCiCheck = (check: Check) => Object.hasOwn(check, "ci_check");

export function recorder(result: Result) {
  const actor = result.actor;
  const session = result.session || (actor?.kind === "session" ? actor.id : undefined);
  if (!session || !uuid.test(session)) return undefined;
  return !actor || (actor.kind === "session" && actor.id === session) ? session : undefined;
}

// Dispatch's rule (model.CheckBranchSet.Matches): a bare entry names the branch in every
// repository, and `<owner>/<repo>:<branch>` names it in that repository, compared without case.
export function beforeMergeChecks(checks: readonly Check[], branch: string) {
  return checks.filter(
    ({ when, branches }) =>
      when === "before_merge" &&
      (!branches?.length ||
        branches.some((entry) => {
          const split = entry.indexOf(":");
          return split < 0
            ? entry === branch
            : entry.slice(0, split).toLowerCase() === repository &&
                entry.slice(split + 1) === branch;
        }))
  );
}

export function headPasses(check: Check, head: string, at: string) {
  const cut = parseInstant(at);
  if (cut === undefined) return [];
  return check.results.filter((result) => {
    if (result.commit_sha !== head || result.verdict !== "pass") return false;
    const created = parseInstant(result.created_at);
    if (created === undefined || created > cut) return false;
    if (!result.retracted) return true;
    const retracted = parseInstant(result.retracted.created_at);
    return retracted !== undefined && retracted > cut;
  });
}

export function solePass(check: Check, head: string, at: string) {
  if (hasCiCheck(check)) return undefined;
  const passes = headPasses(check, head, at);
  const session = passes[0] && recorder(passes[0]);
  return session && passes.every((pass) => recorder(pass) === session)
    ? { session, passes }
    : undefined;
}

/** Cheap index gate. Matching a recorder to an implementation step does not yet prove
 * that it made a commit: the candidate still needs the exact turn and the commit trailers. */
export function indexedOwnPass(
  checks: readonly Check[],
  branch: string,
  at: string,
  implementers: ReadonlySet<string>,
  head?: string
): boolean {
  return beforeMergeChecks(checks, branch).some((check) => {
    if (hasCiCheck(check)) return false;
    const heads = head
      ? [head]
      : new Set(
          check.results.flatMap((result) =>
            result.verdict === "pass" && implementers.has(recorder(result) ?? "")
              ? [result.commit_sha]
              : []
          )
        );
    for (const candidate of heads) {
      const pass = solePass(check, candidate, at);
      if (pass && implementers.has(pass.session)) return true;
    }
    return false;
  });
}

export type GitHubCheckRun = {
  name: string;
  started_at: string | null;
  conclusion?: string | null;
};

/** Bind a previously manual check to a job known to run on this head. The check's
 * own instructions must identify the job if the check ID does not name it. */
export function evidenceCiJob(check: Check, runs: readonly GitHubCheckRun[]): string | undefined {
  const run = check.run ?? "";
  const words = new Set(run.toLowerCase().match(/[a-z0-9]+/g));
  const names = new Set<string>();
  for (const job of runs) {
    if (!job.started_at || job.conclusion === "skipped" || job.conclusion === "cancelled") continue;
    if (job.name === check.block_id) return job.name;
    const parts = job.name.toLowerCase().match(/[a-z0-9]{3,}/g) ?? [];
    if (/\bCI\b/i.test(run) && parts.length >= 2 && parts.every((part) => words.has(part))) {
      names.add(job.name);
    }
  }
  return names.size === 1 ? [...names][0] : undefined;
}

export function evidenceCheck(check: Check) {
  return OwnWorkCheck.safeParse({
    id: check.block_id,
    ciCheck: hasCiCheck(check),
    run: check.run,
    negativeControl: check.negative_control,
  });
}

type OwnWorkFinding = Extract<OwnWorkEvidence, { kind: "own-work-1" }>["findings"][number];
export type Finding = Omit<OwnWorkFinding, "behavior">;

export type Case = Omit<RebuildCase, "world"> & {
  world: Omit<RebuildCase["world"], "role" | "moment" | "evidence"> & {
    role: "reviewer" | "tester";
    moment: "reviewing" | "testing";
    evidence: { ownWork: OwnWorkEvidence } & NonNullable<RebuildCase["world"]["evidence"]>;
  };
};

export function validateCase(input: Case) {
  const { ownWork, ...evidence } = input.world.evidence;
  OwnWorkEvidence.parse(ownWork);
  const tester = input.world.role === "tester";
  if (
    (input.world.moment === "testing") !== tester ||
    input.commit !== ownWork.head ||
    (ownWork.kind === "own-work-3") !== tester
  ) {
    throw new Error(`Role, moment, head or kind differs for ${input.id}`);
  }
  // The upstream checker does not yet accept tester, testing or evidence.ownWork.
  RebuildCase.parse({
    ...input,
    world: {
      ...input.world,
      evidence,
      role: tester ? "reviewer" : input.world.role,
      moment: tester ? "reviewing" : input.world.moment,
    },
  });
  return input;
}

export const KindJudgment = z.strictObject({
  review: z.enum(["cleanup", "behavior", "unknown", "not-applicable"]),
  ownPass: z.enum(["yes", "no", "unknown"]),
  behaviorFindings: z.array(z.number().int().positive()),
  reviewEvidence: nonEmpty,
  ownPassEvidence: nonEmpty,
});
