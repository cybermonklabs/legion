import type {
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockContentRule,
  BlockElementVersions,
  BlockSchema,
  BlockSchemaElement,
  BlockTypeSchema,
} from "@legion/contracts";
import { blockPointersProblem, PARENT_ATTRIBUTE } from "@legion/contracts/dispatch-block-ref";
import {
  type DOMOutputSpec,
  DOMParser,
  type Fragment,
  type Node as ProseMirrorNode,
  type Schema,
} from "@milkdown/kit/prose/model";
import type { NodeSchema, MarkdownNode as ParsedMarkdownNode } from "@milkdown/kit/transformer";

import { assertScalarReference, otherIssueRefusal, parseBlockPointers } from "./block-pointers.js";
import { maxDirectiveNesting } from "./directive-container.js";
import { blockIdOf, withBlockIdSpec } from "./editor/schema/block-ids.js";
import { withDomAttributes } from "./editor/schema/dom-attributes.js";
import type { NamedNodeSchema } from "./editor/schema/headless-schemas.js";
import {
  minutesText,
  minutesValue,
  parseMinutesAttribute,
  parseWrittenMinutesAttribute,
} from "./minutes-attribute.js";
import { firstRefusedParagraphLine } from "./paragraph-lines.js";
import { markdownSource } from "./typed-block-drawing.js";

export type {
  BlockAttributeKind,
  BlockAttributeSchema,
  BlockContentRule,
  BlockElementVersions,
  BlockSchema,
  BlockSchemaElement,
  BlockTypeSchema,
};

export function creatable(version: number, element: BlockElementVersions | undefined): boolean {
  return (element?.creatable_since ?? 1) <= version;
}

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

export function createsImageLinks(schema: BlockSchema): boolean {
  const image = schema.nodes?.find((node) => node.name === "image");
  return creatable(schema.version, image?.attribute_versions?.link);
}

function uncreatableNode(schema: BlockSchema, node: ProseMirrorNode): string | undefined {
  const name = node.type.name;
  const type = schema.types.find((candidate) => candidate.name === name);
  if (!creatable(schema.version, elementVersions(schema, "node", name))) {
    return `this editor cannot create ${type ? "typed block" : "node"} ${JSON.stringify(name)} yet`;
  }
  for (const mark of node.marks) {
    if (!creatable(schema.version, elementVersions(schema, "mark", mark.type.name))) {
      return `this editor cannot create mark ${JSON.stringify(mark.type.name)} yet`;
    }
  }
  for (const [attributeName, attribute] of Object.entries(type?.attributes ?? {})) {
    const value: unknown = node.attrs[attributeName];
    const stagedIssueNeed =
      name === "plan_task" &&
      attributeName === "needs" &&
      schema.version < (attribute.issue_tree_creatable_since ?? 0) &&
      Array.isArray(value) &&
      blockPointersProblem(value) !== undefined;
    if (
      value !== undefined &&
      value !== null &&
      (stagedIssueNeed || !creatableValue(schema.version, attribute, value))
    ) {
      return `this editor cannot write ${JSON.stringify(value)} into typed block ${JSON.stringify(name)} attribute ${JSON.stringify(attributeName)} yet`;
    }
  }
  return undefined;
}

export function assertCreatable(schema: BlockSchema, content: Fragment): void {
  let refusal: string | undefined;
  content.descendants((node) => {
    refusal ??= uncreatableNode(schema, node);
    return refusal === undefined;
  });
  if (refusal !== undefined) throw new Error(refusal);
}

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
}

export function admittedAfterContent(schema: BlockSchema, parent: string): string[] {
  return schema.types
    .filter((type) => type.parents?.includes(parent) === true)
    .map((type) => type.name);
}

export function typedBlockContent(type: BlockTypeSchema, admitted: readonly string[]): string {
  return [type.content, ...admitted.map((name) => `${name}*`)].join(" ");
}

function parseAttribute(
  typeName: string,
  name: string,
  attribute: BlockAttributeSchema,
  value: string,
  written = false,
  attrs?: Readonly<Record<string, string>>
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
      return parseBlockPointers(
        {
          type: typeName,
          attribute: name,
          attrs,
          issueTreeCreatableSince: attribute.issue_tree_creatable_since,
        },
        value
      );
  }
}

type TypedAttributeValue = string | boolean | number | readonly string[] | null | undefined;

const absentAsNullSince = 6;

function writtenDefault(attribute: BlockAttributeSchema, version: number): TypedAttributeValue {
  if (!creatable(version, attribute)) return null;
  if (attribute.default === undefined && (attribute.since ?? 1) >= absentAsNullSince) return null;
  return attribute.server ? undefined : attribute.default;
}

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
            written && creatable(version, attribute),
            !written || (attribute.issue_tree_creatable_since ?? 0) <= version ? attrs : undefined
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

let writingClipboard = false;

export function writingClipboardMarkdown<T>(write: () => T): T {
  const outer = writingClipboard;
  writingClipboard = true;
  try {
    return write();
  } finally {
    writingClipboard = outer;
  }
}

function markdownAttrs(type: BlockTypeSchema, node: ProseMirrorNode): Record<string, string> {
  const attributes: Record<string, string> = {};
  const blockId = blockIdOf(node);
  if (blockId !== null) attributes.id = blockId;
  else if (!writingClipboard)
    throw new Error(`typed block ${JSON.stringify(type.name)} is missing blockId`);
  for (const [name, definition] of Object.entries(type.attributes)) {
    const value = node.attrs[name];
    if (value === undefined || value === null || definition.markdown === false) continue;
    attributes[name] = attributeText(type.name, name, definition, value);
  }
  return attributes;
}

function domAttributeName(name: string): string {
  return `data-proof-block-attr-${name}`;
}

function domAttrs(type: BlockTypeSchema, node: ProseMirrorNode): Record<string, string> {
  const attributes: Record<string, string> = {};
  for (const [name, definition] of Object.entries(type.attributes)) {
    const value = node.attrs[name];
    if (definition.server || value === undefined || value === null) continue;
    attributes[domAttributeName(name)] = attributeText(type.name, name, definition, value);
  }
  return attributes;
}

function parsedDomAttrs(
  type: BlockTypeSchema,
  dom: HTMLElement,
  version: number,
  documentRef: string | undefined
): Record<string, unknown> | false {
  const rawAttributes: Record<string, string> = Object.create(null);
  for (const [name, definition] of Object.entries(type.attributes)) {
    if (definition.server) continue;
    const value = dom.getAttribute(domAttributeName(name));
    if (value !== null) rawAttributes[name] = value;
  }
  const attributes: Record<string, unknown> = {};
  for (const [name, definition] of Object.entries(type.attributes)) {
    const value = rawAttributes[name];
    if (value === undefined) continue;
    try {
      attributes[name] = parseAttribute(
        type.name,
        name,
        definition,
        value,
        true,
        (definition.issue_tree_creatable_since ?? 0) <= version ? rawAttributes : undefined
      );
    } catch {
      return false;
    }
    if (!creatableValue(version, definition, attributes[name])) return false;
  }
  if (otherIssueRefusal(type, attributes, documentRef) !== undefined) return false;
  return attributes;
}

export interface TypedBlockSpecContext {
  readonly admitted?: readonly string[];
  readonly documentRef?: string;
}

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
        state.closeNode();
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

export function typedBlockSpecs(
  schema: BlockSchema,
  renderBlock?: HostBlockRenderer,
  documentRef?: string
): NamedNodeSchema[] {
  validateBlockSchema(schema);
  return schema.types.map(
    (type): NamedNodeSchema => [
      type.name,
      typedBlockSpec(type, renderBlock, schema.version, {
        admitted: admittedAfterContent(schema, type.name),
        documentRef,
      }),
    ]
  );
}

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
