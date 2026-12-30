import {
  type BlockPointerReading,
  blockPointerValueProblem,
  parentProblem,
  parseBlockPointerValue,
  parseCanonicalBlockReference,
} from "@legion/contracts/dispatch-block-ref";
import { hasControlCharacter } from "@legion/contracts/dispatch-href";
import { PROJECT_KEY_PATTERN } from "@legion/contracts/dispatch-tools-constants";
import type { Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { BlockTypeSchema } from "./block-schema";
import { blockIdOf } from "./editor/schema/block-ids";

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

export function findBlock(
  doc: ProseMirrorNode,
  id: string
): { node: ProseMirrorNode; pos: number } | null {
  let found: { node: ProseMirrorNode; pos: number } | null = null;
  doc.descendants((node, pos) => {
    if (found !== null) {
      return false;
    }
    if (blockIdOf(node) !== id) {
      return true;
    }
    found = { node, pos };
    return false;
  });
  return found;
}

export function parseBlockPointers(reading: BlockPointerReading, value: string): string[] {
  const pointers = parseBlockPointerValue(value, reading);
  const problem =
    pointers === undefined
      ? blockPointerValueProblem(value, reading)
      : parentProblem(reading.attribute, pointers);
  if (problem !== undefined || pointers === undefined) {
    throw new Error(
      `typed block ${JSON.stringify(reading.type)} attribute ${JSON.stringify(reading.attribute)}: ${problem}`
    );
  }
  return pointers;
}

export function blockPointerRefusal(
  doc: ProseMirrorNode,
  type: BlockTypeSchema,
  prior: ProseMirrorNode | null,
  attrs: Readonly<Record<string, unknown>>,
  documentRef: string | undefined
): string | undefined {
  if (documentRef === undefined) {
    return undefined;
  }
  const block = prior === null ? null : blockIdOf(prior);
  const held: Readonly<Record<string, unknown>> =
    prior !== null && prior.type.name === type.name ? prior.attrs : {};
  for (const name of Object.keys(attrs).sort()) {
    const targets = type.attributes[name]?.targets ?? [];
    const values = attrs[name];
    if (
      type.attributes[name]?.kind !== "block[]" ||
      targets.length === 0 ||
      !Array.isArray(values)
    ) {
      continue;
    }
    const heldValues: unknown = held[name];
    for (const value of values as readonly string[]) {
      const reference = parseCanonicalBlockReference(value);
      if (
        reference === undefined ||
        value.slice(0, value.indexOf("#")) !== documentRef ||
        (Array.isArray(heldValues) && heldValues.includes(value))
      ) {
        continue;
      }
      const target = findBlock(doc, reference.block)?.node.type.name;
      if (target !== undefined && !targets.includes(target)) {
        const at = block === null ? "" : ` #${block}`;
        return `typed block ${JSON.stringify(type.name)}${at} attribute ${JSON.stringify(name)} points at ${value}, a ${JSON.stringify(target)} block; it points only at ${targets.join(", ")}`;
      }
    }
  }
  return undefined;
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
