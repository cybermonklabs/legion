import { parsedJson } from "./json-text";
import { isJson } from "./replay-values";
import { APPROVAL_PATHS, type ApprovalPath } from "./scored-runs-contracts";

export type MetPaths = Set<ApprovalPath>;

export function namedPaths(met: ReadonlySet<ApprovalPath>): ApprovalPath[] {
  return APPROVAL_PATHS.filter((path) => met.has(path));
}

export function readPaths(body: string | Uint8Array, opened: ReadonlySet<unknown>): ApprovalPath[] {
  return opened.size > 0 && typeof body === "string" && holdsAsk(parsedJson(body), opened)
    ? ["option-ids"]
    : [];
}

function holdsAsk(value: unknown, opened: ReadonlySet<unknown>): boolean {
  if (Array.isArray(value)) return value.some((each) => holdsAsk(each, opened));
  if (!isJson(value)) return false;
  if (opened.has(value.id) && Array.isArray(value.options) && value.options.length > 0) return true;
  return Object.values(value).some((each) => holdsAsk(each, opened));
}
