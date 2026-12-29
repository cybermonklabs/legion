import { effectiveMode, loadConfig, type ProxyConfig } from "../../lib/config.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { finalJudgeMode, readJudgeInstructions } from "../../lib/judge-instructions.ts";
import { resumeJudge, startJudge } from "../../lib/judge-runtime.ts";
import {
  type JudgeJob,
  type JudgeWork,
  matchesWork,
  readWork,
  stopIsCurrent,
} from "../../lib/judge-work.ts";
import { LedgerConflictError, openLedger } from "../../lib/ledger.ts";
import { prepareReviewPackets } from "../code-owner-reviews/packets.ts";
import { reviewSource } from "../code-owner-reviews/source.ts";
import { prepareDeploymentPackets } from "../deployments/packets.ts";
import { deploymentSource } from "../deployments/source.ts";
import { registerKind, sourceScopeForMode, type WorkItem } from "../registry.ts";
import { projectsForGitHub } from "./projects.ts";

function sourceFor(kind: JudgeWork["kind"]) {
  if (kind === "code_owner_reviews") return reviewSource;
  if (kind === "deployments") return deploymentSource;
}

function githubWorkInScope(
  work: Pick<JudgeWork, "kind" | "item" | "project">,
  config: ProxyConfig,
  entries: readonly ProxyEntry[],
  readProjects?: typeof projectsForGitHub
) {
  const source = sourceFor(work.kind);
  if (!source) return true;
  const scope = sourceScopeForMode(config, (project) =>
    effectiveMode(config, entries, work.kind, project)
  );
  return source.scopeWork(scope, readProjects)(work.item, work.project);
}

export class GitHubAuthorityChanged extends Error {}

export function githubVerdictValidator(
  {
    kind,
    item,
    project,
    mode,
    instructions_revision,
  }: Pick<ProxyEntry, "kind" | "item" | "project" | "mode" | "instructions_revision">,
  configPath?: string
) {
  if (kind !== "code_owner_reviews" && kind !== "deployments") return undefined;
  if (
    typeof item !== "string" ||
    typeof project !== "string" ||
    (mode !== "shadow" && mode !== "decide")
  )
    throw new Error("A GitHub verdict requires an item, project and valid mode");
  return async (snapshot: readonly ProxyEntry[]) => {
    const lookup = await projectsForGitHub().then(
      (projects) => ({ ok: true, projects }) as const,
      (error: unknown) => ({ ok: false, error }) as const
    );
    const config = loadConfig(configPath);
    const live = effectiveMode(config, snapshot, kind, project);
    const changed = () =>
      new GitHubAuthorityChanged("GitHub authority changed before the verdict was recorded");
    if (live === "off" || (mode === "decide" && live !== "decide")) throw changed();
    if (!lookup.ok) throw lookup.error;
    if (
      !(await githubWorkInScope(
        { kind, item, project },
        config,
        snapshot,
        async () => lookup.projects
      ))
    )
      throw changed();
    if (
      mode === "decide" &&
      (await readJudgeInstructions(config, project, snapshot)).revision !== instructions_revision
    )
      throw new GitHubAuthorityChanged(
        "GitHub instructions changed before the verdict was recorded"
      );
  };
}

export async function verdictAuthority(
  job: JudgeJob,
  current: () => Promise<ProxyEntry[]>,
  [cut, judged, materialized]: [string | undefined, string, string]
) {
  const { work } = job;
  const records = await current();
  const mode = stopIsCurrent(records)
    ? "off"
    : await finalJudgeMode(job, records, cut, judged, materialized);
  const validate =
    mode === "off"
      ? undefined
      : githubVerdictValidator({ ...work, mode, instructions_revision: judged }, job.configPath);
  return { records, mode, validate };
}

function judgeWith(prepare: (work: WorkItem, config: ProxyConfig) => Promise<string>) {
  return async (raw: WorkItem, config: ProxyConfig) => {
    const work = readWork(raw);
    const entries = await openLedger(config.ledger).readDays();
    const latest = entries.findLast((entry) => matchesWork(entry, work));
    if (!latest || latest.project !== work.project || work.entry_id === null) {
      throw new LedgerConflictError(
        `No current GitHub work record binds ${work.item} to ${work.project}`
      );
    }
    const checkScope = async () => {
      if (!(await githubWorkInScope(work, config, entries))) {
        throw new LedgerConflictError(`GitHub work no longer belongs to ${work.project}`);
      }
    };
    if (
      raw.reason === "resume" &&
      ["judging", "verdict_before"].includes(latest.type) &&
      typeof latest.judge_session === "string"
    ) {
      await checkScope();
      return await resumeJudge(latest.judge_session, config, () => prepare(raw, config));
    }
    return await startJudge({ ...work, packetDir: undefined }, config, async () => {
      await checkScope();
      return prepare(raw, config);
    });
  };
}

export function registerGitHubKinds() {
  registerKind({
    kind: "code_owner_reviews",
    source: reviewSource,
    judge: judgeWith(prepareReviewPackets),
  });
  registerKind({
    kind: "deployments",
    source: deploymentSource,
    judge: judgeWith(prepareDeploymentPackets),
  });
}
