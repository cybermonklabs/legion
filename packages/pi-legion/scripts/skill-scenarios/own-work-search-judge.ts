import { createHash } from "node:crypto";
import { copyFile, mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import path from "node:path";
import type { z } from "zod";
import {
  beforeMergeChecks,
  hasCiCheck,
  headPasses,
  KindJudgment,
  pretty,
  recorder,
} from "./own-work-search-model";
import { type Candidate, type Note, reviewerPassEvidence } from "./own-work-search-replay";
import { reviewBody } from "./own-work-search-sources";

type Verdict = z.infer<typeof KindJudgment>;
export type Judgment = { name: string; verdict: Verdict };
export type VerdictIndex = Pick<Verdict, "review" | "ownPass" | "behaviorFindings"> & {
  id: string;
};
type JudgmentScope = { only: "review" | "own-pass"; keep: VerdictIndex };
export class JudgeFailure extends Error {}

const providerEnv: Readonly<Record<string, readonly string[]>> = {
  openai: ["OPENAI_API_KEY", "OPENAI_BASE_URL", "OPENAI_ORGANIZATION", "OPENAI_PROJECT"],
  anthropic: ["ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL", "ANTHROPIC_OAUTH_TOKEN"],
  google: ["GEMINI_API_KEY", "GOOGLE_API_KEY"],
  openrouter: ["OPENROUTER_API_KEY"],
  "azure-openai": ["AZURE_OPENAI_API_KEY", "AZURE_OPENAI_BASE_URL", "AZURE_OPENAI_API_VERSION"],
};
export const judgeModel = (env: NodeJS.ProcessEnv) =>
  env.OWN_WORK_JUDGE_MODEL ?? "openai/gpt-6.2-sol";

/** Oh My Pi reads a provider's base URL and key command from `models.yml` in its agent directory,
 * not from the environment, so a gateway-routed model needs that file in the judge's fresh HOME. */
export async function judgeHome(dir: string, env: NodeJS.ProcessEnv) {
  const home = await mkdtemp(path.join(dir, "judge-home."));
  const models = env.OWN_WORK_JUDGE_MODELS;
  if (models) {
    const agent = path.join(home, ".omp", "agent");
    await mkdir(agent, { recursive: true });
    await copyFile(models, path.join(agent, "models.yml"));
  }
  return home;
}

// The judge cannot load the caller's settings, plugins, session storage, or service credentials.
function judgeEnvironment(home: string, model: string, env: NodeJS.ProcessEnv) {
  const provider = model.split("/", 1)[0] ?? "";
  const clean: NodeJS.ProcessEnv = { HOME: home, TMPDIR: home, PATH: env.PATH };
  for (const key of ["NODE_EXTRA_CA_CERTS", ...(providerEnv[provider] ?? [])]) {
    if (env[key] !== undefined) clean[key] = env[key];
  }
  return clean;
}

type JudgeCommand = (argv: string[], cwd: string, env: NodeJS.ProcessEnv) => Promise<string>;
async function runJudge(argv: string[], cwd: string, env: NodeJS.ProcessEnv) {
  const process = Bun.spawn(argv, { cwd, env, stdin: "ignore", stdout: "pipe", stderr: "ignore" });
  const [out, code] = await Promise.all([new Response(process.stdout).text(), process.exited]);
  if (code !== 0) throw new Error(`omp exited ${code}`);
  return out;
}

function parseVerdict(output: string) {
  try {
    const text = output.trim();
    const json = /^```(?:json)?\s*\n([\s\S]+)\n```$/.exec(text)?.[1] ?? text;
    const parsed = KindJudgment.safeParse(JSON.parse(json));
    return parsed.success ? parsed.data : undefined;
  } catch {
    return undefined;
  }
}

export class Judge {
  private rubric?: Promise<string>;

  constructor(
    private readonly dir: string,
    private readonly env: NodeJS.ProcessEnv = process.env,
    private readonly command: JudgeCommand = runJudge
  ) {}

  async judge(name: string, input: unknown, scope?: JudgmentScope): Promise<Verdict> {
    if (!/^Review\d+$/.test(name)) throw new Error("Invalid review judge identifier");
    const folder = path.join(this.dir, "judges", name);
    await mkdir(folder, { recursive: true, mode: 0o700 });
    this.rubric ??= readFile(new URL("rubrics/own-work-kinds.md", import.meta.url), "utf8");
    const rubric = await this.rubric;
    // A refresh may discover the other case of this act. Freeze the already listed axis in
    // code as well as in the prompt: the model cannot change a previously recorded verdict.
    const instruction = !scope
      ? ""
      : scope.only === "own-pass"
        ? `\nOnly decide ownPass. Copy review=${scope.keep.review} and behaviorFindings=${JSON.stringify(scope.keep.behaviorFindings)} without reclassifying the review.`
        : `\nOnly decide review and behaviorFindings. Copy ownPass=${scope.keep.ownPass} without re-evaluating it.`;
    const inputText = `# Recorded review evidence\n\n\`\`\`json\n${pretty(input)}\n\`\`\`\n`;
    const digest = createHash("sha256")
      .update(JSON.stringify([rubric + instruction, inputText]))
      .digest("hex");
    const file = path.join(folder, `${digest}.json`);
    const kept = parseVerdict(await readFile(file, "utf8").catch(() => ""));
    if (kept) return kept;
    // Reuse judgments written before the cache keyed its files by the rubric and input.
    const [oldInput, oldRubric] = await Promise.all([
      readFile(path.join(folder, "judge-input.md"), "utf8").catch(() => undefined),
      readFile(path.join(folder, "rubric.md"), "utf8").catch(() => undefined),
    ]);
    if (!scope && oldInput === inputText && oldRubric === rubric) {
      const old = parseVerdict(
        await readFile(path.join(folder, "judgment.json"), "utf8").catch(() => "")
      );
      if (old) return old;
    }

    const model = judgeModel(this.env);
    const failures: string[] = [];
    for (let attempt = 1; attempt <= 3; attempt++) {
      const home = await judgeHome(this.dir, this.env);
      // Keep evidence off argv. The judge starts elsewhere with a fresh HOME.
      const work = await mkdtemp(path.join(this.dir, "judge-input."));
      const inputFile = path.join(work, "evidence.md");
      try {
        await writeFile(inputFile, inputText, { mode: 0o600 });
        const raw = await this.command(
          [
            "omp",
            "--print",
            "--mode",
            "text",
            "--no-session",
            "--no-context-files",
            "--no-skills",
            "--no-rules",
            "--no-extensions",
            "--no-title",
            "--no-tools",
            "--model",
            model,
            "--thinking",
            "low",
            "--max-time",
            "3m",
            "--system-prompt",
            `${rubric}\n\nUse the supplied document as judge-input.md. Do not write a file. Return exactly the judgment JSON as your answer.${instruction}`,
            `@${inputFile}`,
          ],
          work,
          judgeEnvironment(home, model, this.env)
        );
        const verdict = parseVerdict(raw);
        if (verdict) {
          if (scope?.only === "own-pass") {
            verdict.review = scope.keep.review;
            verdict.behaviorFindings = scope.keep.behaviorFindings;
            verdict.reviewEvidence = "Recorded verdict";
          } else if (scope) {
            verdict.ownPass = scope.keep.ownPass;
            verdict.ownPassEvidence = "Recorded verdict";
          }
          // fixture-secret-next-line: a private review classification, not a credential.
          await writeFile(file, `${JSON.stringify(verdict)}\n`, { mode: 0o600 });
          return verdict;
        }
        failures.push(`attempt ${attempt}: output does not match the rubric's judgment form`);
      } catch (error) {
        failures.push(`attempt ${attempt}: ${String(error).slice(0, 200)}`);
      } finally {
        await Promise.all([rm(work, { recursive: true }), rm(home, { recursive: true })]);
      }
    }
    throw new JudgeFailure(
      `judge ${name} gave no valid judgment in 3 attempts: ${failures.join(" | ")}`
    );
  }
}

export async function judgeCandidate(
  judge: Judge,
  candidate: Candidate,
  scope?: JudgmentScope
): Promise<Judgment | undefined> {
  const { facts, review } = candidate;
  if (!review) return;
  const observed = candidate.findings ?? [];
  const checks = beforeMergeChecks(facts.checks, facts.pull.head.ref);
  const possibleOwnPass = checks.some(
    (check) => headPasses(check, facts.head, facts.turn.at).length > 0
  );
  if (!possibleOwnPass && (review.state !== "CHANGES_REQUESTED" || !observed.length)) return;
  const name = `Review${review.id}`;
  const verdict = await judge.judge(
    name,
    {
      review: { state: review.state, body: reviewBody(review.body ?? "") },
      findings: observed.map((finding, index) => ({ number: index + 1, ...finding })),
      at: facts.turn.at,
      head: facts.head,
      branch: facts.pull.head.ref,
      recordsComplete: facts.completeCommits,
      checks: checks.map((check) => ({
        id: check.block_id,
        when: check.when,
        hasCiCheck: hasCiCheck(check),
        results: headPasses(check, facts.head, facts.turn.at).map((result) => ({
          id: result.id,
          session: recorder(result),
          commit: result.commit_sha,
        })),
      })),
      commitTrailers: facts.trailers,
      implementationRoles: facts.records
        .filter((step) => step.type === "implementation")
        .map(({ role, session }) => ({ role, session })),
    },
    scope
  );
  return { name, verdict };
}

export function applyJudgment(
  candidate: Candidate,
  settled: PromiseSettledResult<Judgment | undefined>,
  note: Note
): VerdictIndex | undefined {
  const { facts } = candidate;
  if (settled.status === "rejected") {
    if (!(settled.reason instanceof JudgeFailure)) throw settled.reason;
    note("judge", `${facts.issue} #${facts.pull.number}: ${settled.reason.message}`);
    return;
  }
  if (!candidate.review || !settled.value) return;
  const { name, verdict } = settled.value;
  const index = {
    id: name,
    review: verdict.review,
    ownPass: verdict.ownPass,
    behaviorFindings: verdict.behaviorFindings,
  };
  applyVerdict(candidate, index, note);
  return index;
}

export function applyVerdict(candidate: Candidate, verdict: VerdictIndex, note: Note) {
  const { facts, review } = candidate;
  if (!review) return;
  const observed = candidate.findings ?? [];
  const behavior = new Set(verdict.behaviorFindings);
  if (
    review.state === "CHANGES_REQUESTED" &&
    observed.length &&
    [...behavior].every((index) => index <= observed.length) &&
    ((verdict.review === "cleanup" && !behavior.size) ||
      (verdict.review === "behavior" && behavior.size))
  ) {
    candidate.evidence.push({
      kind: verdict.review === "cleanup" ? "own-work-1" : "own-work-2",
      head: facts.head,
      review: review.html_url,
      findings: observed.map((finding, index) => ({
        ...finding,
        behavior: behavior.has(index + 1),
      })),
    });
  } else if (review.state === "CHANGES_REQUESTED") {
    note(
      "review-kind",
      `${facts.issue} #${facts.pull.number} review ${review.id}: unclassified findings (${verdict.review}).`
    );
  }
  const pass = reviewerPassEvidence(facts);
  if (pass && verdict.ownPass === "yes") candidate.evidence.push(pass);
  else if (pass || verdict.ownPass === "yes" || verdict.ownPass === "unknown")
    note(
      "own-pass",
      `${facts.issue} #${facts.pull.number} review ${review.id}: own-pass unresolved (${verdict.ownPass}).`
    );
}
