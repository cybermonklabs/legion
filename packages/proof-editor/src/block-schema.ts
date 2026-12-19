import type {
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockContentRule,
  BlockContentVersions,
  BlockElementVersions,
  BlockSchema,
  BlockSchemaElement,
  BlockSchemaNode,
  BlockTypeSchema,
} from "@legion/contracts";
import { PARENT_ATTRIBUTE } from "@legion/contracts";
import {
  type DOMOutputSpec,
  DOMParser,
  type Fragment,
  type Node as ProseMirrorNode,
  type Schema,
} from "@milkdown/kit/prose/model";
import type { NodeSchema, MarkdownNode as ParsedMarkdownNode } from "@milkdown/kit/transformer";
import { $nodeSchema } from "@milkdown/kit/utils";

import { assertScalarReference, otherIssueRefusal, parseBlockPointers } from "./block-pointers.js";
import { readContentShapeNode, uncreatableShape } from "./content-shapes.js";
import { maxDirectiveNesting } from "./directive-container.js";
import { withBlockIdSpec } from "./editor/schema/block-ids.js";
import { withDomAttributes } from "./editor/schema/dom-attributes.js";
import {
  minutesText,
  minutesValue,
  parseMinutesAttribute,
  parseWrittenMinutesAttribute,
} from "./minutes-attribute.js";
import { firstRefusedParagraphLine } from "./paragraph-lines.js";
import { markdownSource } from "./typed-block-drawing.js";
import { UncreatableShapeError } from "./uncreatable-shape-error.js";

// The shape the server declares (packages/contracts/schemas/block-schema.schema.json) is the one
// this editor draws: its types are re-exported here, so an importer of this module and the server
// read one shape. `validateBlockSchema` below still checks a schema's values at runtime, since
// the JSON it is given comes off the wire.
export type {
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockContentRule,
  BlockContentVersions,
  BlockElementVersions,
  BlockSchema,
  BlockSchemaElement,
  BlockSchemaNode,
  BlockTypeSchema,
};

/** Whether an editor of schema version `version` may create `element`. */
export function creatable(version: number, element: BlockElementVersions | undefined): boolean {
  return (element?.creatable_since ?? 1) <= version;
}

/** Whether an editor of schema version `version` may write `value` into `attribute`. */
export function creatableValue(
  version: number,
  attribute: BlockAttributeSchema,
  value: unknown
): boolean {
  if (!creatable(version, attribute)) return false;
  return (
    attribute.kind !== "enum" ||
    typeof value !== "string" ||
    creatable(version, attribute.choice_versions?.[value])
  );
}

/**
 * The manifest's numbers of the node or mark `name` of the Proof schema (a typed block is a
 * node), or undefined when the manifest names none.
 */
export function elementVersions(
  schema: BlockSchema,
  kind: "node" | "mark",
  name: string
): BlockElementVersions | undefined {
  if (kind === "mark") return schema.marks?.find((mark) => mark.name === name);
  return (
    schema.nodes?.find((node) => node.name === name) ??
    schema.types.find((type) => type.name === name)
  );
}

function uncreatableNode(schema: BlockSchema, node: ProseMirrorNode): Error | undefined {
  const name = node.type.name;
  const type = schema.types.find((candidate) => candidate.name === name);
  if (!creatable(schema.version, elementVersions(schema, "node", name))) {
    return new Error(
      `this editor cannot create ${type ? "typed block" : "node"} ${JSON.stringify(name)} yet`
    );
  }
  for (const mark of node.marks) {
    if (!creatable(schema.version, elementVersions(schema, "mark", mark.type.name))) {
      return new Error(`this editor cannot create mark ${JSON.stringify(mark.type.name)} yet`);
    }
  }
  for (const [attributeName, attribute] of Object.entries(type?.attributes ?? {})) {
    const value: unknown = node.attrs[attributeName];
    if (
      value !== undefined &&
      value !== null &&
      !creatableValue(schema.version, attribute, value)
    ) {
      return new Error(
        `this editor cannot write ${JSON.stringify(value)} into typed block ${JSON.stringify(name)} attribute ${JSON.stringify(attributeName)} yet`
      );
    }
  }
  const shape = uncreatableShape(schema, node);
  return shape === undefined ? undefined : new UncreatableShapeError(shape);
}

export function assertCreatable(schema: BlockSchema, content: Fragment): void {
  let refusal: Error | undefined;
  content.descendants((node) => {
    refusal ??= uncreatableNode(schema, node);
    return refusal === undefined;
  });
  if (refusal !== undefined) throw refusal;
}

/**
 * `schema`'s DOM parser, which reads pasted and dropped HTML, without the rules of each node and
 * mark that an editor built from `blockSchema` may not create yet: such an element is not read,
 * and its content is kept without it, as a typed block's section with an attribute the editor
 * may not write is (`parsedDomAttrs`).
 */
export function creatableDomParser(schema: Schema, blockSchema: BlockSchema): DOMParser {
  const rules = DOMParser.fromSchema(schema).rules.filter((rule) => {
    if ("node" in rule && rule.node !== undefined)
      return creatable(blockSchema.version, elementVersions(blockSchema, "node", rule.node));
    return (
      rule.mark === undefined ||
      creatable(blockSchema.version, elementVersions(blockSchema, "mark", rule.mark))
    );
  });
  return new DOMParser(schema, rules);
}

export type HostBlockRenderer = (node: ProseMirrorNode, type: BlockTypeSchema) => DOMOutputSpec;

type MarkdownNode = {
  type: string;
  name?: string;
  attributes?: Record<string, string>;
  children?: MarkdownNode[];
  position?: {
    start?: { line?: number; offset?: number };
    end?: { offset?: number };
  };
};

function directiveName(name: string): boolean {
  return /^[A-Za-z0-9_-]+$/.test(name);
}

function knownNames(schema: BlockSchema): string {
  return [...schema.types]
    .map(({ name }) => name)
    .sort()
    .join(", ");
}

/** Every content rule, which keys a content_versions entry. */
const contentRules: Record<BlockContentRule, true> = {
  "paragraph+": true,
  "block+": true,
  "paragraph+ bullet_list?": true,
};

/**
 * Refuses `entries`, the content_versions of `owner` in a schema of version `version`, unless each
 * is keyed by a content rule and holds a `since` from 1 to `version` and a `creatable_since` that
 * is null or from `since` on. A missing `creatable_since` is refused, never read as 1: null is how
 * a manifest keeps the shape uncreatable at every version. A member an entry holds beyond these two
 * is one a later release added, which this editor ignores.
 */
function validateContentVersions(
  owner: string,
  entries: Readonly<Record<string, BlockContentVersions>>,
  version: number
): void {
  for (const [rule, entry] of Object.entries(entries)) {
    if (!Object.hasOwn(contentRules, rule))
      throw new Error(`${owner} content_versions key ${JSON.stringify(rule)} is no content rule`);
    const where = `${owner} content_versions ${JSON.stringify(rule)}`;
    if (!Object.hasOwn(entry, "creatable_since"))
      throw new Error(`${where}: creatable_since is required; null means creation is off`);
    const { since, creatable_since: creatableSince } = entry;
    if (!Number.isInteger(since) || since < 1 || since > version)
      throw new Error(`${where}: since must be a whole schema version from 1 to ${version}`);
    if (creatableSince !== null && (!Number.isInteger(creatableSince) || creatableSince < since))
      throw new Error(
        `${where}: creatable_since must be null or a whole schema version from ${since} on`
      );
  }
}

export function validateBlockSchema(schema: BlockSchema): void {
  if (!Number.isInteger(schema.version) || schema.version <= 0) {
    throw new Error("block schema version must be a positive integer");
  }
  if (schema.types.length === 0) throw new Error("block schema must declare at least one type");
  const names = new Set<string>();
  for (const type of schema.types) {
    if (!directiveName(type.name))
      throw new Error(`typed block name ${JSON.stringify(type.name)} is invalid`);
    if (names.has(type.name))
      throw new Error(`typed block ${JSON.stringify(type.name)} is declared twice`);
    names.add(type.name);
    if (typeof type.content !== "string" || type.content.trim() === "") {
      throw new Error(
        `typed block ${JSON.stringify(type.name)} must declare a non-empty content rule`
      );
    }
    if (type.render !== "host")
      throw new Error(
        `typed block ${JSON.stringify(type.name)} has unsupported render ${JSON.stringify(type.render)}`
      );
    for (const [name, attribute] of Object.entries(type.attributes)) {
      if (!directiveName(name))
        throw new Error(
          `typed block ${JSON.stringify(type.name)} attribute ${JSON.stringify(name)} is invalid`
        );
      if (attribute.kind === "enum" && (attribute.choices?.length ?? 0) === 0) {
        throw new Error(
          `typed block ${JSON.stringify(type.name)} attribute ${JSON.stringify(name)} enum has no choices`
        );
      }
      if (attribute.kind === "minutes" && attribute.default !== undefined) {
        minutesValue(type.name, name, attribute.default);
      }
      if (attribute.targets !== undefined && attribute.kind !== "block[]") {
        throw new Error(
          `typed block ${JSON.stringify(type.name)} attribute ${JSON.stringify(name)} has targets, which only a block[] attribute may carry`
        );
      }
      if (name === PARENT_ATTRIBUTE && attribute.kind !== "block[]") {
        throw new Error(
          `typed block ${JSON.stringify(type.name)} attribute ${JSON.stringify(name)} places a block in its tree, so it must be a block[] attribute`
        );
      }
    }
    if (type.content_versions !== undefined)
      validateContentVersions(
        `typed block ${JSON.stringify(type.name)}`,
        type.content_versions,
        schema.version
      );
  }
  for (const type of schema.types) {
    const parents = type.parents ?? [];
    for (const [index, parent] of parents.entries()) {
      if (!names.has(parent))
        throw new Error(
          `typed block ${JSON.stringify(type.name)} names the parent ${JSON.stringify(parent)}, which is no type the schema declares`
        );
      if (parent === type.name)
        throw new Error(`typed block ${JSON.stringify(type.name)} names itself as its parent`);
      if (parents.indexOf(parent) !== index)
        throw new Error(
          `typed block ${JSON.stringify(type.name)} names the parent ${JSON.stringify(parent)} twice`
        );
    }
  }
  // The document service reads a core node's content_versions for list_item alone.
  for (const node of schema.nodes ?? []) {
    if (node.content_versions === undefined) continue;
    if (node.name !== "list_item")
      throw new Error(
        `node ${JSON.stringify(node.name)} carries content_versions, which no node but list_item may`
      );
    validateContentVersions(`node "list_item"`, node.content_versions, schema.version);
  }
  for (const mark of schema.marks ?? []) {
    if (Object.hasOwn(mark, "content_versions"))
      throw new Error(
        `mark ${JSON.stringify(mark.name)} carries content_versions, which no mark may`
      );
  }
}

/**
 * The typed blocks `schema` declares that a block of `parent` admits after its own content: each
 * type whose `parents` name it, in the schema's order (pmdoc's TypedContent). A type naming
 * parents is in no node group, so it stands only there.
 */
export function admittedAfterContent(schema: BlockSchema, parent: string): string[] {
  return schema.types
    .filter((type) => type.parents?.includes(parent) === true)
    .map((type) => type.name);
}

/**
 * The ProseMirror content expression of `type`: its own content rule, then any number of each
 * type it admits after that content (`admittedAfterContent`), so `ask`'s `paragraph+ bullet_list?`
 * reads `paragraph+ bullet_list? reading*`.
 */
export function typedBlockContent(type: BlockTypeSchema, admitted: readonly string[]): string {
  return [type.content, ...admitted.map((name) => `${name}*`)].join(" ");
}

function parseAttribute(
  typeName: string,
  name: string,
  attribute: BlockAttributeSchema,
  value: string,
  written = false
): string | boolean | number | string[] {
  switch (attribute.kind) {
    case "string":
    case "actor":
    case "timestamp":
      return value;
    case "ask":
    case "issue":
      assertScalarReference(typeName, name, attribute.kind, value);
      return value;
    case "bool":
      if (value !== "true" && value !== "false")
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be true or false`
        );
      return value === "true";
    case "minutes":
      return written
        ? parseWrittenMinutesAttribute(typeName, name, value)
        : parseMinutesAttribute(typeName, name, value);
    case "enum":
      if (!attribute.choices?.includes(value)) {
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be one of ${attribute.choices?.join(", ")}, got ${JSON.stringify(value)}`
        );
      }
      return value;
    case "string[]": {
      let values: unknown;
      try {
        values = JSON.parse(value);
      } catch {
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a JSON string array`
        );
      }
      if (!Array.isArray(values) || values.some((item) => typeof item !== "string")) {
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a JSON string array`
        );
      }
      return values;
    }
    case "block[]":
      return parseBlockPointers(typeName, name, value);
  }
}

type TypedAttributeValue = string | boolean | number | readonly string[] | null | undefined;

/**
 * An attribute with no default introduced below this manifest version keeps its
 * unset key (`writtenDefault`). One introduced at this version or later holds null
 * when absent. y-prosemirror omits null attributes from new Yjs elements, so older
 * readers receive no unknown keys. An older reader rejects an unknown attribute
 * even when its key has no value.
 */
const absentAsNullSince = 6;

/**
 * The value a block that names none holds for `attribute`, in an editor of schema version
 * `version`, as the document service's writtenDefault reads it: the attribute's default, with
 * exceptions that hold none. A server attribute: the server writes it into a block or nobody does,
 * and a block it is not written into - an ask's `state` once the fleet keeps an answer on the ask's
 * node alone - is read without it, so an edit inside the block never writes a value for it into the
 * live document (y-prosemirror writes every attribute the editor's node holds into the shared one;
 * a node the editor creates, as a paste does, carries it as undefined, which y-prosemirror writes
 * as a key with no value and the server reads as null, so as absent: pmdoc's nullReadsAbsent).
 * And an attribute this editor may not create yet, and one with no default that manifest version
 * `absentAsNullSince` or a later one added, once the editor may create it, which hold null:
 * y-prosemirror omits null attributes from new Yjs elements, but writes undefined ones, and an
 * older reader that does not know the attribute rejects even an unset key. Each staged attribute
 * (its `creatable_since` above its `since`) is such an attribute, and so is one that its version
 * both reads and creates.
 */
function writtenDefault(attribute: BlockAttributeSchema, version: number): TypedAttributeValue {
  if (!creatable(version, attribute)) return null;
  if (attribute.default === undefined && (attribute.since ?? 1) >= absentAsNullSince) return null;
  return attribute.server ? undefined : attribute.default;
}

/** A block that names no value for an attribute holds its written default (`writtenDefault`). */
function schemaAttrs(
  type: BlockTypeSchema,
  version: number
): Record<string, { default: TypedAttributeValue }> {
  return Object.fromEntries(
    Object.entries(type.attributes).map(([name, attribute]) => [
      name,
      { default: writtenDefault(attribute, version) },
    ])
  );
}

// An attribute whose `markdown` field is false (pmdoc `InMarkdown`) is never written into markdown,
// and markdown that names it is read as if it did not, since its value lives on the block's node.
// A write's parse (`written`) reads a value of an attribute the editor creates as a write sets it,
// as pmdoc's typedDirectiveRefusal does.
function directiveAttrs(
  type: BlockTypeSchema,
  attrs: Record<string, string> | undefined,
  version: number,
  written = false
): Record<string, TypedAttributeValue> {
  const parsed: Record<string, TypedAttributeValue> = {};
  for (const [name, attribute] of Object.entries(type.attributes)) {
    const value = attribute.markdown === false ? undefined : attrs?.[name];
    parsed[name] =
      value === undefined
        ? writtenDefault(attribute, version)
        : parseAttribute(
            type.name,
            name,
            attribute,
            value,
            written && creatable(version, attribute)
          );
  }
  for (const name of Object.keys(attrs ?? {})) {
    if (name !== "id" && name !== "className" && !(name in type.attributes)) {
      throw new Error(
        `typed block ${JSON.stringify(type.name)} does not declare attribute ${JSON.stringify(name)}`
      );
    }
    if (name === "className") {
      throw new Error(
        `typed block ${JSON.stringify(type.name)} does not declare attribute "class"`
      );
    }
  }
  if (attrs?.id) parsed.blockId = attrs.id;
  return parsed;
}

function attributeText(
  typeName: string,
  name: string,
  attribute: BlockAttributeSchema,
  value: unknown
): string {
  if (attribute.kind === "minutes") return minutesText(typeName, name, value);
  if (attribute.kind === "string[]") return JSON.stringify(value);
  if (attribute.kind === "block[]") return (value as readonly string[]).join(" ");
  return String(value);
}

function markdownAttrs(type: BlockTypeSchema, node: ProseMirrorNode): Record<string, string> {
  const attributes: Record<string, string> = {};
  const blockId = node.attrs.blockId;
  if (typeof blockId !== "string" || blockId === "")
    throw new Error(`typed block ${JSON.stringify(type.name)} is missing blockId`);
  attributes.id = blockId;
  for (const [name, definition] of Object.entries(type.attributes)) {
    const value = node.attrs[name];
    if (value === undefined || value === null || definition.markdown === false) continue;
    attributes[name] = attributeText(type.name, name, definition, value);
  }
  return attributes;
}

/** The DOM attribute that carries a typed block's attribute `name` through HTML. */
function domAttributeName(name: string): string {
  return `data-proof-block-attr-${name}`;
}

/**
 * A typed block's client-owned attributes as DOM attributes, so the block's HTML - a copy on the
 * clipboard - carries them back. A server-owned attribute is the server's to set, and a copy of a
 * block is a new block, so none is written. A server-owned value a browser puts in the live
 * document anyway is never what the server records: a decision's author is the credential of the
 * write that first stored it, and settlement overwrites a decision's `decided_by`, `kept_by` and
 * `kept_text_sum` in the live document with what the store holds, taking out one it holds none
 * of (the document service's reconcileDecisionBlocks).
 */
function domAttrs(type: BlockTypeSchema, node: ProseMirrorNode): Record<string, string> {
  const attributes: Record<string, string> = {};
  for (const [name, definition] of Object.entries(type.attributes)) {
    const value = node.attrs[name];
    if (definition.server || value === undefined || value === null) continue;
    attributes[domAttributeName(name)] = attributeText(type.name, name, definition, value);
  }
  return attributes;
}

/**
 * The client-owned attributes a typed block's section carries, parsed as its markdown would be;
 * the others keep their defaults. A section whose attribute the schema refuses, or holds a value an
 * editor of schema version `version` may not write yet, is not read as the typed block at all (the
 * rule does not match), since this editor never writes one. So is one naming something of another
 * issue than the document's, `documentRef` (`otherIssueRefusal`), which the document service
 * refuses on every write that takes markdown and records no tie of on a browser's write: a paste -
 * HTML, or plain text, which the editor reads through this rule too - builds no block a write of
 * the document would be refused for. A section is read only from a paste or a drop, so each value
 * is read as a write sets it (`parseAttribute`'s `written`).
 */
function parsedDomAttrs(
  type: BlockTypeSchema,
  dom: HTMLElement,
  version: number,
  documentRef: string | undefined
): Record<string, unknown> | false {
  const attributes: Record<string, unknown> = {};
  for (const [name, definition] of Object.entries(type.attributes)) {
    if (definition.server) continue;
    const value = dom.getAttribute(domAttributeName(name));
    if (value === null) continue;
    try {
      attributes[name] = parseAttribute(type.name, name, definition, value, true);
    } catch {
      return false;
    }
    if (!creatableValue(version, definition, attributes[name])) return false;
  }
  if (otherIssueRefusal(type, attributes, documentRef) !== undefined) return false;
  return attributes;
}

/** What the spec of one typed block reads off the rest of the schema and the open document. */
export interface TypedBlockSpecContext {
  /** The typed blocks this one admits after its own content (`admittedAfterContent`). */
  readonly admitted?: readonly string[];
  /** The open document's unversioned reference, which a paste is held to (`parsedDomAttrs`). */
  readonly documentRef?: string;
}

/**
 * The ProseMirror node spec of the typed block `type`, drawn by `renderBlock` when given, for an
 * editor of schema version `version`: a block it makes holds no attribute it may not create yet.
 * Its content is its own rule and then the types it admits after it (`typedBlockContent`), and a
 * type that names parents (`type.parents`) is in no node group, so it stands only there; the spec
 * carries those parents for the editor's other readers of content (`relaxContentChecks`).
 */
export function typedBlockSpec(
  type: BlockTypeSchema,
  renderBlock?: HostBlockRenderer,
  version = Number.POSITIVE_INFINITY,
  context: TypedBlockSpecContext = {}
): NodeSchema {
  const placed = (type.parents?.length ?? 0) > 0;
  return withBlockIdSpec({
    attrs: schemaAttrs(type, version),
    content: typedBlockContent(type, context.admitted ?? []),
    ...(placed ? { parents: type.parents } : { group: "block" }),
    defining: true,
    isolating: true,
    parseDOM: [
      {
        tag: `section[data-proof-block-type="${type.name}"]`,
        getAttrs: (dom) => parsedDomAttrs(type, dom, version, context.documentRef),
        contentElement: (dom) => dom.querySelector("[data-proof-block-content]") ?? dom,
      },
    ],
    toDOM: (node) =>
      withDomAttributes(
        renderBlock?.(node, type) ?? [
          "section",
          {
            class: `proof-typed-block proof-typed-block-${type.name}`,
            "data-proof-block-type": type.name,
          },
          0,
        ],
        domAttrs(type, node)
      ),
    parseMarkdown: {
      match: (node) =>
        (node as MarkdownNode).type === "containerDirective" &&
        (node as MarkdownNode).name === type.name,
      runner: (state, node, nodeType) => {
        const directive = node as MarkdownNode;
        state.openNode(nodeType, directiveAttrs(type, directive.attributes, version));
        state.next(directive.children as unknown as ParsedMarkdownNode[]);
        // A read keeps a block whose content follows a content shape's wider rule, which
        // Milkdown's `createAndFill` refuses (./content-shapes.ts).
        const open = state.top();
        const read =
          open === undefined ? undefined : readContentShapeNode(nodeType, open.attrs, open.content);
        if (read === undefined) {
          state.closeNode();
        } else {
          state.close();
          state.push(read);
        }
      },
    },
    toMarkdown: {
      match: (node) => node.type.name === type.name,
      runner: (state, node) => {
        state.openNode("containerDirective", undefined, {
          name: type.name,
          attributes: markdownAttrs(type, node),
        });
        state.next(node.content);
        state.closeNode();
      },
    },
  });
}

/** The typed blocks of `schema` as editor plugins, a paste held to the document `documentRef`. */
export function blockSchemaPlugins(
  schema: BlockSchema,
  renderBlock?: HostBlockRenderer,
  documentRef?: string
) {
  validateBlockSchema(schema);
  return schema.types.map((type) =>
    $nodeSchema(type.name, () =>
      typedBlockSpec(type, renderBlock, schema.version, {
        admitted: admittedAfterContent(schema, type.name),
        documentRef,
      })
    )
  );
}

/**
 * Why the schema refuses the container directive `node`, as `visit` throws it, or undefined when it
 * is accepted. `written` marks a write's parse (`directiveAttrs`).
 */
export function typedBlockRefusal(
  schema: BlockSchema,
  node: { name?: string; attributes?: Record<string, string> },
  written = false
): string | undefined {
  const name = node.name ?? "";
  const type = schema.types.find((candidate) => candidate.name === name);
  if (!type)
    return `unknown typed block ${JSON.stringify(name)} (known types: ${knownNames(schema)})`;
  try {
    directiveAttrs(type, node.attributes, schema.version, written);
  } catch (error) {
    return (error as Error).message;
  }
  return undefined;
}

function visit(node: MarkdownNode, schema: BlockSchema): void {
  if (node.type === "containerDirective") {
    const refusal = typedBlockRefusal(schema, node);
    if (refusal !== undefined) throw new Error(refusal);
  }
  for (const child of node.children ?? []) visit(child, schema);
}

/** The document service's reason for refusing a paragraph line that opens with `:`
 *  (pmdoc `unsupportedDirectiveReason`), or undefined when the line is ordinary text. The
 *  parser itself only knows the `:::name{...}` container, so these lines would otherwise
 *  parse here as text the server then refuses on settlement. `directives` is how many container
 *  directives stand around the line: a `:::name{...}` opener inside `maxDirectiveNesting` of them
 *  does not open (./directive-container) and is read as text, which the server refuses. */
export function unsupportedDirectiveReason(line: string, directives: number): string | undefined {
  if (line.startsWith(":::")) {
    if (line === ":::") return undefined;
    if (/^:::[A-Za-z0-9_-]+\{.*\}$/.test(line)) {
      if (directives < maxDirectiveNesting) return undefined;
      return `a typed block opens inside ${maxDirectiveNesting} typed blocks; a document nests at most ${maxDirectiveNesting} typed blocks`;
    }
    return "typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported";
  }
  if (/^::[A-Za-z0-9_-]/.test(line)) return "leaf directives (::name) are not supported";
  if (/^:[A-Za-z0-9_-]/.test(line) && line.includes("{"))
    return "text directives (:name{...}) are not supported";
  return undefined;
}

export function rejectUnsupportedDirectiveSyntax(tree: MarkdownNode, markdown: string): void {
  const refusal = firstRefusedParagraphLine(tree, markdown, unsupportedDirectiveReason);
  if (refusal !== undefined) throw new Error(refusal);
}

export function remarkTypedBlocks(schema: BlockSchema) {
  validateBlockSchema(schema);
  return (tree: MarkdownNode, file: { toString(): string }) => {
    rejectUnsupportedDirectiveSyntax(tree, markdownSource(file));
    for (const child of tree.children ?? []) visit(child, schema);
  };
}
