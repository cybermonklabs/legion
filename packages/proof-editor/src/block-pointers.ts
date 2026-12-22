/**
 * A typed block's `block[]` attribute: the blocks it points at, as canonical block references.
 * Which values it may hold, and why one is refused, is decided by `@legion/contracts`
 * (`parseBlockPointerValue`, `blockPointerValueProblem`, `parseCanonicalBlockReference`), the
 * parsers the document service's twins are tested against with the same table, so the editor and
 * the service never disagree on a value. A pointer to a block of the editor's own document is
 * also refused when the block's type is not one the attribute's `targets` allow; a block of
 * another document is the service's to check, since only it knows that document's blocks. The
 * refusals follow the service's wording (pmdoc `ParseBlockPointerValue` and `CheckBlockPointers`)
 * but are not byte for byte the same: a value is quoted with `JSON.stringify` where Go uses `%q`,
 * which escapes a control or non-printing character differently, and a type refusal carries no
 * `block pointer refused:` prefix.
 */

// The subpaths, not the package root. The root (`src/index.ts` of `@legion/contracts`) exports
// every module of that package, and Rollup keeps each module whose top level builds a value:
// the text-reference table, the tool schemas and zod. The subpaths' modules and the modules they
// import (`dispatch-block-reader.ts`, `dispatch-href.ts` with the dashboard's pages file,
// `dispatch-text-rules.ts`, `dispatch-tools-constants.ts` and the constants and helpers that one
// reads) build no schema.
import {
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

// An issue key, as Go's `text` grammar reads one: a project key, `-` and a number from 1.
const PROJECT_KEY = PROJECT_KEY_PATTERN.source.slice(1, -1);
const ISSUE_KEY = `${PROJECT_KEY}-[1-9][0-9]*`;
const ISSUE_KEY_ONLY = new RegExp(`^${ISSUE_KEY}$`);
const ISSUE_REFERENCE = new RegExp(`^dispatch://${ISSUE_KEY}$`);
// An ask of an issue, `dispatch://<ISSUE>/ask/<id>`, and a part of one, which a `#b-` fragment
// follows. The id holds no `/`, `?`, `#` or whitespace, as Go's `itemSegment` reads it, and no
// character a reference ends at (`referenceEnd`: quotes, angle and square brackets, a backtick,
// `|`).
const ASK_REFERENCE = new RegExp(`^dispatch://(${ISSUE_KEY})/ask/([^/?#\\s'"<>\`\\[\\]|]+)$`);
const ASK_PART_REFERENCE = new RegExp(`^dispatch://${ISSUE_KEY}/ask/[^/?#\\s]+#b-`);
// What Go's `trimReference` takes off a reference's end: trailing punctuation, and a `)` no `(`
// opened.
const TRIMMED_END = /[.,;:!?*_~]$/;
// The owner key of a document's unversioned reference: an issue's or a project's.
const DOCUMENT_OWNER = new RegExp(`^dispatch://(${PROJECT_KEY}(?:-[1-9][0-9]*)?)/`);

/**
 * The issue key of `value` when it is an `ask` attribute's value as the document service takes
 * one (pmdoc `validateAskReference`): one ask of an issue, `dispatch://<ISSUE>/ask/<id>`, written
 * whole as every writer writes its address, the id needing no decoding. Undefined otherwise.
 */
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

/**
 * Why `value` is no `ask` attribute's value (`askReferenceIssue`), in the document service's
 * wording (pmdoc `validateAskReference`, the value quoted with `JSON.stringify` where Go uses
 * `%q`), or undefined when it is one. A part of an ask is refused with a reason of its own: it
 * names a block of the ask's text, not the ask a decision settles.
 */
function askReferenceProblem(value: string): string | undefined {
  if (ASK_PART_REFERENCE.test(value)) {
    return `${JSON.stringify(value)} is a part of an ask: an ask attribute names the ask itself, dispatch://<ISSUE>/ask/<id>`;
  }
  if (askReferenceIssue(value) === undefined) {
    return `${JSON.stringify(value)} is not an ask of an issue as Dispatch writes one: dispatch://<ISSUE>/ask/<id>`;
  }
  return undefined;
}

/** Why a value is not exactly one canonical issue address, as pmdoc validates it. An issue
 *  scalar may name another issue; it grants no execution assignment. */
function issueReferenceProblem(value: string): string | undefined {
  if (!ISSUE_REFERENCE.test(value)) {
    return `${JSON.stringify(value)} is not an issue as Dispatch writes one: dispatch://<KEY>`;
  }
  return undefined;
}

/** Why an ask or issue scalar is invalid, including a command's non-string value. */
function scalarReferenceProblem(kind: "ask" | "issue", value: unknown): string | undefined {
  if (typeof value !== "string") return `must be an ${kind} reference`;
  return kind === "issue" ? issueReferenceProblem(value) : askReferenceProblem(value);
}

/** Throws when the typed block `typeName`'s ask or issue attribute `name` may not hold `value`. */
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

/**
 * The first block of `doc` whose id is `id`, and its position, or null when no block has it. The
 * first holder of a repeated id is the block, as the document service reads it.
 */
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

/**
 * The pointers the typed block `typeName`'s `block[]` attribute `name` holds when markdown or a
 * pasted block writes it as `value`: none for the empty string, else canonical block references
 * joined by exactly one space. Any other value is refused, never normalised, and so is a parent
 * holding more than one (`@legion/contracts`' `parentProblem`).
 */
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

/**
 * Why a command may not leave `doc` with a typed block of `type` holding the attribute values
 * `attrs`, or undefined when it may. `prior` is the block the command replaces or changes (null
 * for a new one); its id names the block in the refusal, and its attributes are the pointers
 * already held when it is of `type` too, since a retype from another type that declares the same
 * name may narrow its `targets`. A `block[]` value the command introduces - one the prior block
 * does not already hold in that attribute - is refused when it names a block of `doc` whose type
 * the attribute's `targets` do not allow. A pointer names a block of `doc` when its document is
 * `documentRef`, the document's unversioned reference; without one nothing is refused here. A
 * pointer to a block `doc` lacks is accepted, as the service accepts one to an absent block.
 */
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

/** Refuses only new cross-issue values of an attribute whose issue-tree form is staged. */
export function issueTreeCreationRefusal(
  version: number,
  type: BlockTypeSchema,
  attrs: Readonly<Record<string, unknown>>,
  documentRef: string | undefined,
  held?: Readonly<Record<string, unknown>>
): string | undefined {
  if (documentRef === undefined) return undefined;
  const issue = DOCUMENT_OWNER.exec(documentRef)?.[1];
  if (issue === undefined || !ISSUE_KEY_ONLY.test(issue)) return undefined;
  for (const [name, attribute] of Object.entries(type.attributes)) {
    const since = attribute.issue_tree_creatable_since;
    const values = attrs[name];
    if (since === undefined || since <= version || !Array.isArray(values)) continue;
    const prior = held?.[name];
    for (const value of values as readonly string[]) {
      if (Array.isArray(prior) && prior.includes(value)) continue;
      const target = parseCanonicalBlockReference(value);
      if (target?.issue !== undefined && target.issue !== issue) {
        return `typed block ${JSON.stringify(type.name)} attribute ${JSON.stringify(name)} cannot introduce ${value} while qualified needs are staged`;
      }
    }
  }
  return undefined;
}

/**
 * Why a typed block of `type` holding the attribute values `attrs` may not stand in the document
 * `documentRef` (its unversioned reference), or undefined when it may: it names something of
 * another issue than the document's own. The document service refuses such a tie on every write
 * that takes markdown - an upload, an editor operation, an issue's first document, a rebuild -
 * quoting the attribute and the value (pmdoc.CheckIssueTies); a browser's write it never refuses,
 * and settlement stores the block with no tuple and no row for the tie to the other issue, while
 * a tie of the same block inside the issue stands. A `block[]` attribute with no `targets` (a
 * decision's or an ask's `shaped`) points at a block of any document of the document's own issue,
 * and an `ask` attribute (a decision's `from_ask`) names an ask of that issue. A command and a
 * paste are both held to it, so neither builds a document the service refuses or a tie it drops.
 * Without `documentRef`, or for a document no issue owns, nothing is refused here.
 */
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
