import { createHash } from "node:crypto";
import { z } from "zod";
import { RebuildCase } from "./rebuild";
import { nonEmpty, OwnWorkCheck, OwnWorkEvidence } from "./scored-runs-contracts";

export const repository = "cybermonklabs/legion";
const dayMs = 86_400_000;
export const sha = /^[a-f0-9]{40}$/;
export const uuid = /^[a-f0-9]{8}(?:-[a-f0-9]{4}){3}-[a-f0-9]{12}$/i;
export const kinds = ["own-work-1", "own-work-2", "own-work-3", "own-pass"] as const;
export type Kind = (typeof kinds)[number];

/** The date is an exclusive UTC boundary, so the first day is already complete. */
export function* days(date: string, max = 90) {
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

export function uniqueTurns<T extends { session: string; at: string }>(items: readonly T[]) {
  const groups = new Map<string, T[]>();
  for (const item of items) {
    const key = turnKey(item.session, item.at);
    const group = groups.get(key);
    if (group) group.push(item);
    else groups.set(key, [item]);
  }
  return groups;
}

export type Trailer = { commit: string; role: string | null; session: string | null };
export type Step = {
  id: string;
  issue: string;
  task: string;
  step: number;
  role: string;
  type: string;
  session: string;
  generation: number;
  attempt: number;
  started_at: string;
  ended_at?: string | null;
  start_commit?: string | null;
  end_commit?: string | null;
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

export function recorder(result: Result) {
  const actor = result.actor;
  const session = result.session || (actor?.kind === "session" ? actor.id : undefined);
  if (!session || !uuid.test(session)) return undefined;
  return !actor || (actor.kind === "session" && actor.id === session) ? session : undefined;
}

export function beforeMergeChecks(checks: readonly Check[], branch: string) {
  return checks.filter(
    ({ when, branches }) =>
      when === "before_merge" &&
      (!branches?.length ||
        branches.includes(branch) ||
        branches.includes(`${repository}:${branch}`))
  );
}

export function headPasses(check: Check, head: string, at: string) {
  const cut = microseconds(at);
  return check.results.filter(
    (result) =>
      result.commit_sha === head &&
      result.verdict === "pass" &&
      microseconds(result.created_at) <= cut &&
      (!result.retracted || microseconds(result.retracted.created_at) > cut)
  );
}

function microseconds(value: string) {
  const fraction = /\.(\d+)(?:Z|[+-]\d\d:\d\d)$/.exec(value)?.[1] ?? "";
  return Date.parse(value) * 1000 + Number(fraction.padEnd(6, "0").slice(3, 6));
}

export function solePass(check: Check, head: string, at: string) {
  if (Object.hasOwn(check, "ci_check")) return undefined;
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
    if (Object.hasOwn(check, "ci_check")) return false;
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
    ciCheck: Object.hasOwn(check, "ci_check"),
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

export const Judgment = z.strictObject({
  review: z.enum(["cleanup", "behavior", "unknown", "not-applicable"]),
  ownPass: z.enum(["yes", "no", "unknown"]),
  behaviorFindings: z.array(z.number().int().positive()),
  reviewEvidence: nonEmpty,
  ownPassEvidence: nonEmpty,
});
export type Judgment = z.infer<typeof Judgment>;
