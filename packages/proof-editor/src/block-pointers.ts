import {
  blockPointerValueProblem,
  parentProblem,
  parseBlockPointerValue,
  parseCanonicalBlockReference,
} from "@legion/contracts/dispatch-block-ref";
import { hasControlCharacter } from "@legion/contracts/dispatch-href";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import type { BlockTypeSchema } from "./block-schema";

const PROJECT_KEY = PROJECT_KEY_PATTERN.source.slice(1, -1);
const ISSUE_KEY = `${PROJECT_KEY}-[1-9][0-9]*`;
const ISSUE_KEY_ONLY = new RegExp(`^${ISSUE_KEY}$`);
const ISSUE_REFERENCE = new RegExp(`^dispatch://${ISSUE_KEY}$`);
const ASK_REFERENCE = new RegExp(`^dispatch://(${ISSUE_KEY})/ask/([^/?#\\s'"<>\`\\[\\]|]+)$`);
const ASK_PART_REFERENCE = new RegExp(`^dispatch://${ISSUE_KEY}/ask/[^/?#\\s]+#b-`);
const TRIMMED_END = /[.,;:!?*_~]$/;
const DOCUMENT_OWNER = new RegExp(`^dispatch://(${PROJECT_KEY}(?:-[1-9][0-9]*)?)/`);

export function askReferenceIssue(value: string): string | undefined {
  const match = ASK_REFERENCE.exec(value);
  const id = match?.[2] ?? "";
  const unopened =
    id.endsWith(")") && (id.match(/\(/g)?.length ?? 0) < (id.match(/\)/g)?.length ?? 0);
  if (match === null || hasControlCharacter(value) || TRIMMED_END.test(id) || unopened) {
    return undefined;
  }
  let decoded: string;
  try {
    decoded = decodeURIComponent(id);
  } catch {
    return undefined;
  }
  return decoded === id ? match[1] : undefined;
}

function askReferenceProblem(value: string): string | undefined {
  if (ASK_PART_REFERENCE.test(value)) {
    return `${JSON.stringify(value)} is a part of an ask: an ask attribute names the ask itself, dispatch://<ISSUE>/ask/<id>`;
  }
  if (askReferenceIssue(value) === undefined) {
    return `${JSON.stringify(value)} is not an ask of an issue as Dispatch writes one: dispatch://<ISSUE>/ask/<id>`;
  }
  return undefined;
}

function issueReferenceProblem(value: string): string | undefined {
  if (!ISSUE_REFERENCE.test(value)) {
    return `${JSON.stringify(value)} is not an issue as Dispatch writes one: dispatch://<KEY>`;
  }
  return undefined;
}

function scalarReferenceProblem(kind: "ask" | "issue", value: unknown): string | undefined {
  if (typeof value !== "string") return `must be an ${kind} reference`;
  return kind === "issue" ? issueReferenceProblem(value) : askReferenceProblem(value);
}

export function assertScalarReference(
  typeName: string,
  name: string,
  kind: "ask" | "issue",
  value: unknown
): void {
  const problem = scalarReferenceProblem(kind, value);
  if (problem !== undefined) {
    throw new Error(
      `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)}: ${problem}`
    );
  }
}

export function parseBlockPointers(typeName: string, name: string, value: string): string[] {
  const pointers = parseBlockPointerValue(value);
  const problem =
    pointers === undefined ? blockPointerValueProblem(value) : parentProblem(name, pointers);
  if (problem !== undefined || pointers === undefined) {
    throw new Error(
      `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)}: ${problem}`
    );
  }
  return pointers;
}

export function otherIssueRefusal(
  type: BlockTypeSchema,
  attrs: Readonly<Record<string, unknown>>,
  documentRef: string | undefined
): string | undefined {
  const owner = documentRef === undefined ? undefined : DOCUMENT_OWNER.exec(documentRef)?.[1];
  if (owner === undefined || !ISSUE_KEY_ONLY.test(owner)) {
    return undefined;
  }
  for (const name of Object.keys(attrs).sort()) {
    const attribute = type.attributes[name];
    const value = attrs[name];
    if (attribute?.kind === "ask" && typeof value === "string") {
      const issue = askReferenceIssue(value);
      if (issue !== undefined && issue !== owner) {
        return `typed block ${JSON.stringify(type.name)} attribute ${JSON.stringify(name)} names ${value}, an ask of ${issue}; it names only an ask of this document's issue, ${owner}`;
      }
      continue;
    }
    if (
      attribute?.kind !== "block[]" ||
      (attribute.targets?.length ?? 0) > 0 ||
      !Array.isArray(value)
    ) {
      continue;
    }
    for (const pointer of value as readonly string[]) {
      const reference = parseCanonicalBlockReference(pointer);
      const issue = reference?.issue ?? reference?.project;
      if (reference !== undefined && issue !== owner) {
        return `typed block ${JSON.stringify(type.name)} attribute ${JSON.stringify(name)} points at ${pointer}, a block of ${issue}; it points only at a block of this document's issue, ${owner}`;
      }
    }
  }
  return undefined;
}
