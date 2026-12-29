import { readFile } from "node:fs/promises";
import { isDeepStrictEqual } from "node:util";
import { effectiveMode, KINDS, type ProxyConfig } from "./config.ts";
import { newEntry, type ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { stopIsCurrent } from "./judge-work.ts";
import { github } from "./learning-github-api.ts";
import type { Ledger } from "./ledger.ts";

export interface GitHubOwnerDecision {
  kind: "code_owner_reviews" | "deployments";
  item: string;
  project: string;
  revision: NonNullable<ProxyEntry["revision"]>;
  login: string;
  action: string;
  link: string;
  at: string;
  body: string;
  proxyAct: boolean;
}

export function coverHadStopped(
  contents: string,
  decision: Pick<GitHubOwnerDecision, "kind" | "project" | "at">
) {
  if (!/^[A-Z][A-Z0-9]*$/.test(decision.project)) return false;
  const rows = new Map<string, { at: number; retained: string[] }>();
  const instant = Date.parse(decision.at);
  if (!Number.isFinite(instant)) return false;
  for (const line of contents.trim().split("\n").filter(Boolean)) {
    let value: Record<string, unknown> | null;
    try {
      value = asObject(JSON.parse(line));
    } catch {
      return false;
    }
    const kind = KINDS.find((candidate) => candidate === value?.kind);
    const project = value?.project;
    const at = typeof value?.at === "string" ? Date.parse(value.at) : NaN;
    const retained = value?.retained_projects ?? [];
    if (
      !kind ||
      (project !== null && (typeof project !== "string" || !/^[A-Z][A-Z0-9]*$/.test(project))) ||
      !Number.isFinite(at) ||
      !Array.isArray(retained) ||
      !retained.every((key) => typeof key === "string" && /^[A-Z][A-Z0-9]*$/.test(key))
    )
      return false;
    const key = `${kind}:${project ?? ""}`;
    if (rows.has(key)) return false;
    rows.set(key, { at, retained });
  }
  const specific = rows.get(`${decision.kind}:${decision.project}`);
  const owner = rows.get(`${decision.kind}:`);
  return specific
    ? specific.at < instant
    : Boolean(owner && owner.at < instant && !owner.retained.includes(decision.project));
}

export async function recordGitHubLearning(
  config: ProxyConfig,
  ledger: Ledger,
  decision: GitHubOwnerDecision
) {
  if (decision.proxyAct || decision.login.toLowerCase() !== config.owner.github.toLowerCase())
    return;
  if (
    !decision.link.startsWith(`${decision.item}#`) &&
    !decision.link.startsWith(`${decision.item}/`) &&
    decision.link !== decision.item
  )
    return;
  const records = await ledger.readDays();
  const mode = effectiveMode(config, records, decision.kind, decision.project);
  if (mode === "off" || stopIsCurrent(records)) return;
  const eventAt = Date.parse(decision.at);
  if (
    !Number.isFinite(eventAt) ||
    records.some((entry) => entry.type === "owner_answer" && entry.link === decision.link)
  )
    return;
  const cutoffPath = process.env.OWNER_COVER_CUTOFFS;
  if (!cutoffPath || !coverHadStopped(await readFile(cutoffPath, "utf8"), decision)) return;
  const sameItem = records.filter(
    (entry) =>
      entry.kind === decision.kind &&
      entry.item === decision.item &&
      isDeepStrictEqual(entry.revision, decision.revision) &&
      Date.parse(entry.at) <= eventAt
  );
  const verdict = sameItem.findLast((entry) => entry.type === "verdict");
  const confirmed = sameItem.findLast((entry) => entry.type === "confirmed");
  const normalize = (value: string) =>
    value
      .toLowerCase()
      .replace(/^approve$/, "approved")
      .replace(/^request_changes$/, "changes_requested");
  const proposal = typeof verdict?.action === "string" ? normalize(verdict.action) : undefined;
  const action = normalize(decision.action);
  const priorLink = confirmed?.link ?? confirmed?.act_link;
  if (
    priorLink === decision.link ||
    (confirmed && typeof priorLink !== "string") ||
    ((verdict?.sample === true || confirmed) && (!proposal || proposal === action))
  )
    return;
  const trigger =
    verdict?.sample === true ? "sampled_disagreement" : confirmed ? "correction" : "direct";
  const session =
    process.env.OMP_SESSION_ID ??
    process.env.ENVOY_SESSION_ID ??
    process.env.CLAUDE_CODE_SESSION_ID;
  if (!session) throw new Error("GitHub owner attribution needs an observing agent session");
  return ledger.append(
    newEntry({
      type: "owner_answer",
      kind: decision.kind,
      item: decision.item,
      mode,
      state: "final",
      project: decision.project,
      revision: decision.revision,
      actor: `person:${config.owner.email.toLowerCase()}`,
      session,
      source: "github",
      answered_at: new Date(eventAt).toISOString(),
      link: decision.link,
      answer: decision.body.trim() || decision.action,
      trigger,
      corrects: confirmed?.id ?? (trigger === "sampled_disagreement" ? verdict?.id : undefined),
    })
  );
}

export async function observeGitHubLearning(
  config: ProxyConfig,
  ledger: Ledger,
  records: ProxyEntry[]
) {
  const cutoffPath = process.env.OWNER_COVER_CUTOFFS;
  if (!cutoffPath) return;
  const found = records.filter(
    (entry) => entry.type === "decision_observed" && entry.kind === "code_owner_reviews"
  );
  if (!found.length) return;
  const cutoffs = await readFile(cutoffPath, "utf8");
  for (const entry of found) {
    const decision = asObject(entry.decision);
    const receipt = decision?.receipt;
    const at = decision?.at;
    const head = entry.revision;
    if (
      !entry.project ||
      !entry.item ||
      typeof receipt !== "string" ||
      typeof at !== "string" ||
      typeof head !== "string"
    )
      continue;
    if (
      records.some((row) => row.type === "owner_answer" && row.link === receipt) ||
      effectiveMode(config, records, "code_owner_reviews", entry.project) === "off" ||
      !coverHadStopped(cutoffs, { kind: "code_owner_reviews", project: entry.project, at })
    )
      continue;
    const match =
      /^https:\/\/github\.com\/([a-z\d_.-]+\/[a-z\d_.-]+)\/pull\/([1-9]\d*)#pullrequestreview-([1-9]\d*)$/i.exec(
        receipt
      );
    if (!match || receipt.split("#")[0] !== entry.item) continue;
    const review = asObject(
      await github(`repos/${match[1]}/pulls/${match[2]}/reviews/${match[3]}`)
    );
    const login = asObject(review?.user)?.login;
    const action = review?.state;
    const body = typeof review?.body === "string" ? review.body : "";
    if (
      review?.html_url !== receipt ||
      review.commit_id !== head ||
      typeof review.submitted_at !== "string" ||
      Date.parse(review.submitted_at) !== Date.parse(at) ||
      typeof login !== "string" ||
      (action !== "APPROVED" && action !== "CHANGES_REQUESTED")
    )
      continue;
    const answer = await recordGitHubLearning(config, ledger, {
      kind: "code_owner_reviews",
      item: entry.item,
      project: entry.project,
      revision: head,
      login,
      action,
      link: receipt,
      at,
      body,
      proxyAct: /owner(?:'s)? proxy|X-Owner-Proxy-Judge-Session/i.test(body),
    });
    if (answer) records.push(answer);
  }
}
