import type { ProxyConfig } from "./config.ts";
import { explicitReviewChoices, reviewApprovalAction } from "./daily-review-choices.ts";
import type { ReviewComment } from "./daily-review-dispatch.ts";
import type { ProxyEntry } from "./entry.ts";
import { asObject } from "./json.ts";
import { ATTRIBUTION, LEGACY_ATTRIBUTION, withoutAttributionLines } from "./proxy-attribution.ts";

export interface ReviewRepairRequest {
  source: "dispatch" | "github";
  path: string;
  authority?: "owner" | "session";
  method?: "POST" | "PUT";
  body?: Record<string, unknown>;
  key?: string;
}

export interface ReviewRepairDelivery {
  session: string;
  readComments(document: string): Promise<ReviewComment[]>;
  request(input: ReviewRepairRequest): Promise<unknown>;
}

export interface ReviewRepairReceipt {
  id: string;
  link: string;
  at: string;
  decision?: string;
  source_event_id?: number;
}

export type ReviewRepairRead =
  | { state: "confirmed"; receipt: ReviewRepairReceipt }
  | { state: "absent" | "unknown" };

export type ReviewRepairResult =
  | { state: "confirmed"; repair: ReviewRepairReceipt; notice: ReviewRepairReceipt }
  | { state: "unknown"; reason: string; committedUnattributed?: true }
  | { state: "pending" | "refused" | "expired"; reason: string };

export type Replacement =
  | { kind: "question"; text?: string; selected: string[] }
  | { kind: "approval"; action: "changes_requested" | "approved"; reason: string }
  | { kind: "pull_request"; follow_up: string }
  | { kind: "deployment"; newer_run: string };

export interface RepairContext {
  config: ProxyConfig;
  original: ProxyEntry & { item: string };
  correction: ProxyEntry & { link: string; answered_at: string };
  delivery: ReviewRepairDelivery;
}

export interface NoticeTarget {
  source: "dispatch" | "github";
  path: string;
  recipient: string;
  link: string;
  thread?: string;
  artifactId?: string;
  newerRun?: string;
}

export interface DispatchRepairContext extends RepairContext {
  ask: Record<string, unknown>;
  path: string;
  notice: NoticeTarget;
}

export function matchesSettledDispatchAsk(
  value: Record<string, unknown>,
  ask: Record<string, unknown>
): boolean {
  return (
    value.id === ask.id &&
    value.kind === ask.kind &&
    value.issue_key === ask.issue_key &&
    value.artifact_id === ask.artifact_id &&
    value.state === "answered"
  );
}

export interface RepairOperation<T> {
  read(): Promise<T>;
  write?(key: string, session?: string): ReviewRepairRequest;
  match(
    value: T,
    session: string,
    key: string,
    tokenId?: string
  ): ReviewRepairReceipt | undefined | Promise<ReviewRepairReceipt | undefined>;
  current(value: T): boolean;
  notice: NoticeTarget;
}

export function prepareRepair<T>(operation: RepairOperation<T>, snapshot: T) {
  return {
    operation,
    current: operation.current(snapshot),
    receipt: (session: string, key: string, tokenId?: string) =>
      operation.match(snapshot, session, key, tokenId),
    async readBack(session: string, key: string, tokenId?: string): Promise<ReviewRepairRead> {
      const value = await operation.read();
      const receipt = await operation.match(value, session, key, tokenId);
      if (receipt) return { state: "confirmed", receipt };
      return { state: operation.current(value) ? "absent" : "unknown" };
    },
  };
}

export class RepairRefused extends Error {}

export async function readRepairSource<T>(read: () => Promise<T>, started: boolean): Promise<T> {
  try {
    return await read();
  } catch (error) {
    if (started && error instanceof RepairRefused) throw new Error(error.message, { cause: error });
    throw error;
  }
}

const repairMarker = (key: string) => `<!-- owner-proxy-repair:${key} -->`;

export function repairWords(words: string | undefined, key: string, owned: boolean): string {
  const marker = repairMarker(key);
  return (owned ? [withoutAttributionLines(words ?? ""), marker, ATTRIBUTION] : [words, marker])
    .filter(Boolean)
    .join("\n\n");
}

export function matchesOwnerRepairWords(value: unknown, words: string | undefined, key: string) {
  return (
    value === repairWords(words, key, true) ||
    value === [words, LEGACY_ATTRIBUTION, repairMarker(key)].filter(Boolean).join("\n\n")
  );
}

export function text(value: unknown): value is string {
  return typeof value === "string" && !!value.trim();
}

export function time(value: unknown): value is string {
  return typeof value === "string" && Number.isFinite(Date.parse(value));
}

export function sameLogin(value: unknown, expected: string): boolean {
  return typeof value === "string" && value.toLowerCase() === expected.toLowerCase();
}

export function selectedLabels(value: unknown): value is string[] {
  return Array.isArray(value) && value.every(text) && new Set(value).size === value.length;
}

export function replacementOf(correction: ProxyEntry): Replacement | undefined {
  const value = asObject(asObject(correction.owner_answer)?.replacement);
  if (!text(correction.answer)) return;
  const comment = correction.answer.replace(/\r\n?/g, "\n");
  if (correction.kind === "questions" && explicitReviewChoices(comment).length)
    return { kind: "question", selected: [] };
  if (!value) return;
  const excerpt = (raw: unknown) =>
    text(raw) && comment.includes(raw.replace(/\r\n?/g, "\n").trim());
  switch (value.kind) {
    case "question": {
      const selected = value.selected ?? [];
      if (
        !selectedLabels(selected) ||
        selected.some((label) => !excerpt(label)) ||
        (value.text !== undefined && !excerpt(value.text)) ||
        (!value.text && selected.length === 0)
      )
        return;
      return {
        kind: "question",
        selected,
        ...(text(value.text) && { text: value.text.replace(/\r\n?/g, "\n") }),
      };
    }
    case "approval": {
      const action = reviewApprovalAction(comment, value.action);
      if (action && text(value.reason) && excerpt(value.reason)) {
        return {
          kind: "approval",
          action,
          reason: value.reason.replace(/\r\n?/g, "\n").trim(),
        };
      }
      break;
    }
    case "pull_request":
      if (text(value.follow_up) && excerpt(value.follow_up))
        return { kind: "pull_request", follow_up: value.follow_up.trim() };
      break;
    case "deployment":
      if (text(value.newer_run) && excerpt(value.newer_run))
        return { kind: "deployment", newer_run: value.newer_run.trim() };
      break;
  }
}

export function repairDecision(correction: ProxyEntry | undefined): string {
  const replacement = correction && replacementOf(correction);
  switch (replacement?.kind) {
    case "question":
      return [...replacement.selected, replacement.text].filter(Boolean).join(", ");
    case "approval":
      return `${replacement.action}: ${replacement.reason}`;
    case "pull_request":
      return replacement.follow_up;
    case "deployment":
      return replacement.newer_run;
    default:
      return "Correction confirmed";
  }
}
