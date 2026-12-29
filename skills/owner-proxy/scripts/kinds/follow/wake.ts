import type { ProxyConfig } from "../../lib/config.ts";
import { LedgerConflictError } from "../../lib/ledger.ts";
import { stableRevision, type WakeState } from "../../lib/wake-state.ts";
import type { JsonValue, SourceEvent } from "../registry.ts";
import { discoverGitHubReviews, probeDeploymentDecision } from "./github.ts";
import { inspectFollow } from "./inspect.ts";
import {
  currentRevisionEntry,
  decisionFields,
  followDecision,
  followDue,
  followMarker,
  latestDecisionEntries,
  pendingObservation,
} from "./records.ts";
import { nextDue } from "./steps.ts";
import type { FollowDecision } from "./types.ts";
import { dueFields, recordedProgress } from "./worker.ts";

const CLAIM_WINDOW_MS = 20 * 60_000;

interface FollowSources {
  discoverGitHub: typeof discoverGitHubReviews;
  probeDeployment: typeof probeDeploymentDecision;
  inspect: typeof inspectFollow;
}

const sources: FollowSources = {
  discoverGitHub: discoverGitHubReviews,
  probeDeployment: probeDeploymentDecision,
  inspect: inspectFollow,
};

async function observe(
  state: WakeState,
  decisions: readonly FollowDecision[],
  mode: "shadow" | "decide",
  config: ProxyConfig,
  audit?: { scope: string; status: number }
) {
  for (const decision of decisions) {
    if (
      !state.records.some(
        (entry) =>
          entry.type === "decision_observed" &&
          followDecision(entry.decision).receipt === decision.receipt
      )
    ) {
      await state.append({
        ...decisionFields(decision, mode),
        type: "decision_observed",
        decision,
        ...(audit && { audit }),
      });
    }
  }
  const decision = decisions.at(-1);
  if (!decision) return;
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
    [followDecision({ ...event.answer, kind: scope.kind, item, project, revision })],
    mode,
    config
  );
}

async function unreadable(
  state: WakeState,
  kind: string,
  item: string,
  identity: string,
  error: unknown
) {
  await state.report({
    type: "source_unreadable",
    key: `follow-read:${identity}`,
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
    const source = state.runtime.sources.find((scope) => scope.kind === kind);
    if (!source) continue;
    const mode = source.mode(project);
    if (mode === "off") continue;
    const modeFor = source.mode.bind(source);
    const revision = entry.revision as JsonValue;
    const revisionKey = JSON.stringify([kind, item, stableRevision(revision)]);
    if (kind === "deployments" && answered.has(revisionKey)) continue;
    try {
      const candidate = {
        kind,
        item,
        project,
        revision,
        arrived: typeof entry.arrived === "string" ? entry.arrived : null,
        observedAt: typeof entry.observed_at === "string" ? entry.observed_at : undefined,
      };
      if (kind === "deployments") {
        const previous = state.records.findLast(
          (row) =>
            row.type === "deployment_pending" &&
            row.item === item &&
            row.project === project &&
            row.revision !== undefined &&
            stableRevision(row.revision as JsonValue) === stableRevision(revision)
        );
        const probe = await followSources.probeDeployment(
          candidate,
          config,
          previous ? pendingObservation(previous.pending) : undefined,
          modeFor
        );
        if (probe.state === "pending") {
          await state.append({
            type: "deployment_pending",
            kind,
            item,
            project,
            revision,
            mode,
            pending: probe.observation,
          });
        } else if (probe.state === "decided") {
          await observe(state, [probe.decision], mode, config, probe.audit);
        } else if (probe.state === "unknown") {
          await unreadable(state, kind, item, revisionKey, probe.reason);
        }
      } else {
        const decisions = await followSources.discoverGitHub(candidate, config, modeFor);
        await observe(state, decisions, mode, config);
      }
    } catch (error) {
      await unreadable(state, kind, item, revisionKey, error);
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
    const source = state.runtime.sources.find((scope) => scope.kind === decision.kind);
    if (!source) continue;
    const mode = source.mode(decision.project);
    if (mode === "off") continue;
    let entry = latest;
    if (!entry || (entry.type === "followed" && entry.next)) {
      const pending = entry ? followDue(entry.next) : nextDue(decision, config.due);
      if (pending.step === "merge") continue;
      entry = await state.append(dueFields(pending, mode));
    }
    if (entry.type !== "next_due" && entry.type !== "follow_claim") continue;
    const pending = followDue(entry.follow);
    if (
      pending.step === "merge" ||
      Date.parse(pending.due) > now ||
      (entry.type === "follow_claim" && now - Date.parse(entry.at) < CLAIM_WINDOW_MS)
    )
      continue;
    const sending = entry.type === "follow_claim" && entry.state === "sending";
    try {
      const observed = await followSources.inspect(
        pending,
        followMarker(pending),
        config,
        true,
        source.mode.bind(source)
      );
      if (observed.outOfScope) continue;
      if (observed.progress) {
        await state.append(
          {
            ...recordedProgress(pending, observed.progress, mode),
            ...(sending && { claim_id: entry.id }),
          },
          currentRevisionEntry(state.records, decision)?.id ?? entry.id
        );
        continue;
      }
      if (entry.type === "follow_claim" && !sending)
        entry = await state.append(dueFields(pending, mode));
      eligible.add(entry.id);
    } catch (error) {
      if (error instanceof LedgerConflictError) continue;
      const key = JSON.stringify([decision.receipt, pending.step]);
      await unreadable(state, decision.kind, decision.item, key, error);
    }
  }
  return eligible;
}
