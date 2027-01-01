import { effectiveMode, loadConfig, type ProxyConfig } from "../../lib/config.ts";
import type { ProxyEntry } from "../../lib/entry.ts";
import { field } from "../../lib/json.ts";
import { readJudgeInstructions } from "../../lib/judge-instructions.ts";
import { resumeJudge, startJudge } from "../../lib/judge-runtime.ts";
import { type JudgeWork, matchesWork, readWork } from "../../lib/judge-work.ts";
import { LedgerConflictError, openLedger } from "../../lib/ledger.ts";
import { requireCurrentLedger } from "../../lib/lifecycle-location.ts";
import { withWakeDeadline } from "../../lib/wake-deadline.ts";
import { prepareReviewPackets } from "../code-owner-reviews/packets.ts";
import { reviewSource } from "../code-owner-reviews/source.ts";
import { prepareDeploymentPackets } from "../deployments/packets.ts";
import { deploymentSource } from "../deployments/source.ts";
import { registeredSources, registerKind, sourceScopeForMode, type WorkItem } from "../registry.ts";
import { withGitHubResumePacket } from "./packets.ts";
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

type GitHubVerdictEntry = Pick<
  ProxyEntry,
  "kind" | "item" | "project" | "mode" | "instructions_revision"
>;

export function githubVerdictSnapshotValidator(
  { kind, item, project, mode, instructions_revision }: GitHubVerdictEntry,
  readConfig: () => ProxyConfig,
  verifyInstructions?: (config: ProxyConfig, snapshot: readonly ProxyEntry[]) => Promise<boolean>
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
    const config = readConfig();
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
      !(await (verifyInstructions
        ? verifyInstructions(config, snapshot)
        : readJudgeInstructions(config, project, snapshot).then(
            ({ revision }) => revision === instructions_revision
          )))
    )
      throw new GitHubAuthorityChanged(
        "GitHub instructions changed before the verdict was recorded"
      );
  };
}

export function githubVerdictValidator(
  entry: GitHubVerdictEntry,
  configPath?: string,
  verifyInstructions?: (config: ProxyConfig, snapshot: readonly ProxyEntry[]) => Promise<boolean>
) {
  return githubVerdictSnapshotValidator(entry, () => loadConfig(configPath), verifyInstructions);
}

function judgeWith(prepare: (work: WorkItem, config: ProxyConfig) => Promise<string>) {
  return (raw: unknown, config: ProxyConfig) =>
    withWakeDeadline({}, async () => {
      const work = readWork(raw);
      const item = raw as WorkItem;
      const entries = await openLedger(requireCurrentLedger(config)).readDays();
      const latest = entries.findLast((entry) => matchesWork(entry, work));
      const resume =
        field(raw, "reason") === "resume" &&
        latest &&
        ["judging", "verdict_before"].includes(latest.type) &&
        typeof latest.judge_session === "string"
          ? latest.judge_session
          : undefined;
      if (!latest || latest.project !== work.project || (work.entry_id === null && !resume)) {
        throw new LedgerConflictError(
          `No current GitHub work record binds ${work.item} to ${work.project}`
        );
      }
      const checkScope = async () => {
        if (!(await githubWorkInScope(work, config, entries))) {
          throw new LedgerConflictError(`GitHub work no longer belongs to ${work.project}`);
        }
      };
      if (resume) {
        const resumeWith = (readPacket: () => Promise<string>) =>
          resumeJudge(resume, config, async () => {
            await checkScope();
            return readPacket();
          });
        return work.packetDir
          ? withGitHubResumePacket(work.item, work.packetDir, resumeWith)
          : resumeWith(() => prepare(item, config));
      }
      return await startJudge({ ...work, packetDir: undefined }, config, async () => {
        await checkScope();
        return prepare(item, config);
      });
    });
}

export const judgeCodeOwnerReview = judgeWith(prepareReviewPackets);
export const judgeDeployment = judgeWith(prepareDeploymentPackets);

export function registerGitHubKinds() {
  const sources = registeredSources();
  const defaults = [
    { kind: "code_owner_reviews", source: reviewSource, judge: judgeCodeOwnerReview },
    { kind: "deployments", source: deploymentSource, judge: judgeDeployment },
  ];
  for (const registration of defaults) {
    if (!sources.some(({ kind }) => kind === registration.kind)) registerKind(registration);
  }
}
