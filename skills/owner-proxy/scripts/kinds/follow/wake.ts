import type { ProxyConfig } from "../../lib/config.ts";
import { stableRevision, type WakeState } from "../../lib/wake-state.ts";
import type { JsonValue, SourceEvent } from "../registry.ts";
import { discoverGitHubDecision } from "./github.ts";
import { inspectFollow } from "./inspect.ts";
import {
  decisionFields,
  followDecision,
  followDue,
  followMarker,
  latestDecisionEntries,
} from "./records.ts";
import { nextDue } from "./steps.ts";
import type { FollowDecision } from "./types.ts";
import { dueFields, recordedProgress } from "./worker.ts";

const CLAIM_WINDOW_MS = 20 * 60_000;

interface FollowSources {
  discoverGitHub: typeof discoverGitHubDecision;
  inspect: typeof inspectFollow;
}

const sources: FollowSources = { discoverGitHub: discoverGitHubDecision, inspect: inspectFollow };

async function observe(
  state: WakeState,
  decision: FollowDecision,
  mode: "shadow" | "decide",
  config: ProxyConfig
) {
  if (
    !state.records.some(
      (entry) =>
        entry.type === "decision_observed" &&
        followDecision(entry.decision).receipt === decision.receipt
    )
  ) {
    await state.append({ ...decisionFields(decision, mode), type: "decision_observed", decision });
  }
  if (
    !state.records.some(
      (entry) => entry.follow && followDue(entry.follow).decision.receipt === decision.receipt
    )
  ) {
    await state.append(dueFields(nextDue(decision, config.due), mode));
  }
}

export async function observeDispatchDecision(
  state: WakeState,
  event: SourceEvent,
  scope: { kind: string; mode(project: string): string },
  config: ProxyConfig
) {
  if (!event.answer || event.state !== "closed") return;
  const { item, project, revision } = event.item;
  const mode = scope.mode(project);
  if (mode !== "shadow" && mode !== "decide") return;
  await observe(
    state,
    followDecision({ ...event.answer, kind: scope.kind, item, project, revision }),
    mode,
    config
  );
}

async function unreadable(state: WakeState, kind: string, item: string, error: unknown) {
  await state.report({
    type: "source_unreadable",
    key: `follow-read:${state.at}:${item}`,
    kind,
    item,
    message: `Could not verify progress on ${item}: ${error instanceof Error ? error.message : String(error)}`,
  });
}

async function observeGitHubDecisions(
  state: WakeState,
  config: ProxyConfig,
  followSources: FollowSources
) {
  const answered = new Set(
    latestDecisionEntries(state.records).map(({ decision }) =>
      JSON.stringify([decision.kind, decision.item, stableRevision(decision.revision)])
    )
  );
  for (const entry of state.found.values()) {
    const { kind, item, project } = entry;
    if (
      (kind !== "code_owner_reviews" && kind !== "deployments") ||
      typeof item !== "string" ||
      typeof project !== "string" ||
      entry.revision === undefined
    )
      continue;
    const mode = state.runtime.sources.find((source) => source.kind === kind)?.mode(project);
    if (mode !== "shadow" && mode !== "decide") continue;
    const revision = entry.revision as JsonValue;
    if (answered.has(JSON.stringify([kind, item, stableRevision(revision)]))) continue;
    try {
      const decision = await followSources.discoverGitHub(
        { kind, item, project, revision, arrived: String(entry.arrived ?? entry.at) },
        config
      );
      if (decision) await observe(state, decision, mode, config);
    } catch (error) {
      await unreadable(state, kind, item, error);
    }
  }
}

export async function prepareFollowWork(
  state: WakeState,
  config: ProxyConfig,
  followSources: FollowSources = sources
): Promise<ReadonlySet<string>> {
  await observeGitHubDecisions(state, config, followSources);
  const eligible = new Set<string>();
  const now = state.runtime.now.getTime();
  for (const { decision, latest } of latestDecisionEntries(state.records)) {
    const mode = state.runtime.sources
      .find((source) => source.kind === decision.kind)
      ?.mode(decision.project);
    if (mode !== "shadow" && mode !== "decide") continue;
    let entry = latest;
    if (!entry || (entry.type === "followed" && entry.next)) {
      const pending = entry ? followDue(entry.next) : nextDue(decision, config.due);
      entry = await state.append(dueFields(pending, mode));
    }
    if (entry.type !== "next_due" && entry.type !== "follow_claim") continue;
    const pending = followDue(entry.follow);
    if (
      Date.parse(pending.due) > now ||
      (entry.type === "follow_claim" && now - Date.parse(entry.at) < CLAIM_WINDOW_MS)
    )
      continue;
    try {
      const observed = await followSources.inspect(pending, followMarker(pending), config);
      if (observed.progress) {
        const progress = recordedProgress(pending, observed.progress, mode, config.due);
        await state.append(progress);
        if (progress.next) await state.append(dueFields(progress.next, mode));
        continue;
      }
      if (entry.type === "follow_claim") entry = await state.append(dueFields(pending, mode));
      eligible.add(entry.id);
    } catch (error) {
      await unreadable(state, decision.kind, decision.item, error);
    }
  }
  return eligible;
}
