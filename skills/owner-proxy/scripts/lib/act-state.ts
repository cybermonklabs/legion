import { isDeepStrictEqual } from "node:util";
import { orgInScope } from "../kinds/code-owner-reviews/scope.ts";
import { sourceScopeForMode } from "../kinds/registry.ts";
import type { ActWrite } from "./act-types.ts";
import {
  effectiveMode,
  effectiveModeResult,
  KINDS,
  type Kind,
  type ProxyConfig,
} from "./config.ts";
import { dispatchAskTarget } from "./dispatch-ask.ts";
import { isLifecycleEntry, newEntry, type ProxyEntry } from "./entry.ts";
import { indexProjectRepositories, projectInScope } from "./github-projects.ts";
import { stringField } from "./json.ts";
import { ATTRIBUTION, LEGACY_ATTRIBUTION } from "./judge-verdict.ts";
import { type Ledger, type LedgerAppendOptions, stopIsCurrent } from "./ledger.ts";
import { readProjectRepositories } from "./lifecycle.ts";

export interface ActResult {
  status: string;
  entry: string;
  linked_question?: ActResult;
}

export function actKind(entry: ProxyEntry): Kind {
  const kind = KINDS.find((value) => value === entry.kind);
  if (!kind || !entry.project || !entry.item) throw new Error("Entry does not bind an act item");
  return kind;
}

export function githubRepository(entry: ProxyEntry): string | undefined {
  const url = URL.parse(entry.item ?? "");
  if (url?.origin !== "https://github.com") return;
  return /^\/([\w.-]+\/[\w.-]+)\/(?:pull|actions\/runs)\/\d+$/.exec(url.pathname)?.[1];
}

export function actResult(entry: ProxyEntry, status = entry.type): ActResult {
  return { status, entry: entry.id };
}

export async function transitionAct(
  ledger: Ledger,
  previous: ProxyEntry,
  session: string,
  type: string,
  fields: Record<string, unknown> = {},
  {
    ifRunning = false,
    ifLatestItem = false,
    validateSnapshot,
  }: Pick<LedgerAppendOptions, "ifRunning" | "validateSnapshot"> & { ifLatestItem?: boolean } = {}
): Promise<ProxyEntry> {
  const { id, at: _at, ...data } = previous;
  return ledger.append(
    newEntry({ ...data, session, actor: session, type, state: type, ...fields }),
    {
      ...(previous.intent_id && !ifLatestItem ? { ifLatestAct: id } : { ifLatest: id }),
      ifRunning,
      validateSnapshot,
    }
  );
}

export function currentAct(records: readonly ProxyEntry[], entry: ProxyEntry): boolean {
  return (
    records.findLast(
      (row) => isLifecycleEntry(row) && row.kind === entry.kind && row.item === entry.item
    )?.id === entry.id
  );
}

export function currentActRevision(records: readonly ProxyEntry[], entry: ProxyEntry): boolean {
  const intent = entry.intent_id;
  return (
    records.findLast(
      (row) =>
        isLifecycleEntry(row) &&
        row.kind === entry.kind &&
        row.item === entry.item &&
        isDeepStrictEqual(row.revision, entry.revision) &&
        (!intent || row.intent_id === intent)
    )?.id === entry.id
  );
}

export async function authorizeAct(
  config: ProxyConfig,
  entries: readonly ProxyEntry[],
  entry: ProxyEntry,
  repositories = readProjectRepositories
): Promise<{ reason: string } | { scope: "owner" | "project" }> {
  const kind = actKind(entry);
  if (stopIsCurrent(entries)) return { reason: "The proxy is stopped" };
  const decision = effectiveModeResult(config, entries, kind, entry.project);
  if (decision.mode !== "decide" || !decision.scope)
    return { reason: "The item is no longer in decide" };
  const repo = githubRepository(entry);
  if (kind === "code_owner_reviews" || kind === "deployments") {
    if (!repo) return { reason: "The entry has no valid GitHub repository" };
    if (kind === "code_owner_reviews" && !orgInScope(config, repo.split("/")[0] ?? ""))
      return { reason: "The repository's organization is no longer in review scope" };
    const mode = (project?: string) =>
      project === entry.project ? decision.mode : effectiveMode(config, entries, kind, project);
    const scope = sourceScopeForMode(config, mode);
    const current = projectInScope(scope, indexProjectRepositories(await repositories()), repo);
    if (!current || current.project !== entry.project || current.mode !== "decide")
      return { reason: "The repository no longer belongs to the judged decide scope" };
  }
  const dispatch = repo || !entry.item ? undefined : dispatchAskTarget(entry.item);
  const keys = new Set([
    entry.item,
    entry.project,
    `kind:${entry.kind}`,
    repo,
    dispatch?.issue,
    dispatch?.artifact,
    dispatch?.id,
  ]);
  const explicit = config.always_ask.find((key) => keys.has(key));
  if (explicit) return { reason: `The owner's always_ask list names ${explicit}` };
  return { scope: decision.scope };
}

export function withoutActAttribution(text: string): string {
  return text
    .split("\n\n")
    .filter((paragraph) => paragraph !== ATTRIBUTION && paragraph !== LEGACY_ATTRIBUTION)
    .join("\n\n");
}

export function matchesActText(actual: unknown, expected: string): boolean {
  return (
    typeof actual === "string" && withoutActAttribution(actual) === withoutActAttribution(expected)
  );
}

export function matchesActWrite(
  actual: ActWrite,
  expected: ActWrite,
  textField: "comment" | "message"
): boolean {
  const text = expected.body[textField];
  return (
    typeof text === "string" &&
    matchesActText(actual.body[textField], text) &&
    isDeepStrictEqual({ ...actual, body: { ...actual.body, [textField]: text } }, expected)
  );
}

export function actMarker(entry: ProxyEntry): string {
  const session = stringField(entry, "judge_session");
  const intent = stringField(entry, "intent_id");
  if (!session || !intent || /[\r\n]/.test(session))
    throw new Error("The act needs the original judging session and an intent ID");
  return `Owner proxy act ${intent} (judge ${session}).`;
}

export function actText(entry: ProxyEntry): string {
  const text = withoutActAttribution(stringField(entry, "act_text").replace(/\r\n?/g, "\n").trim());
  if (!text) throw new Error("The act needs text beyond its disclosure");
  return `${text}\n\n${actMarker(entry)}\n\n${ATTRIBUTION}`;
}
