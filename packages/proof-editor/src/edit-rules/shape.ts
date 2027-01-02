import {
  blockPointersProblem,
  parentProblem,
  parseCanonicalBlockReference,
} from "@legion/contracts/dispatch-block-ref";
import type { NodeType, Node as ProseMirrorNode } from "@milkdown/prose/model";
import { scalarReferenceProblem } from "../block-pointers.js";
import type { BlockAttributeSchema, BlockContentRule, BlockTypeSchema } from "../block-schema.js";
import { blockIdOf } from "../editor/schema/block-ids.js";
import { blockNoun } from "../typed-content.js";
import type { Cause } from "./messages.js";
import { quoted } from "./quoted.js";
import { changesBetween } from "./seats.js";

const OUTSIDE = "outside Proof schema";

const REQUIRED: Readonly<Record<string, string>> = {
  blockquote: "blockquote requires block children",
  bullet_list: "bullet_list requires list items",
  code_block: "code block requires text children",
  doc: "doc requires block children",
  footnote_definition: "footnote_definition requires block children",
  frontmatter: "frontmatter requires text children",
  heading: "heading requires inline children",
  list_item: "list item requires a paragraph followed by blocks",
  ordered_list: "ordered_list requires list items",
  paragraph: "paragraph requires inline children",
  table: "table requires a header row followed by rows",
  table_cell: "table_cell requires one paragraph",
  table_header: "table_header requires one paragraph",
  table_header_row: "table header row requires header cells",
  table_row: "table row requires cells",
};

const HOLDS_BLOCKS: ReadonlySet<string> = new Set([
  "blockquote",
  "doc",
  "footnote_definition",
  "list_item",
]);

const REQUIRED_BY_RULE: Readonly<Record<BlockContentRule, string>> = {
  "block+": "one or more blocks",
  "paragraph+": "one or more paragraphs",
  "paragraph+ bullet_list?": "paragraphs followed by an optional bullet list",
};

const TYPE_NAMES: Readonly<Record<string, string>> = {
  boolean: "bool",
  number: "float64",
  object: "map[string]interface {}",
  string: "string",
};

const JSON_STRINGS = /"(?:[^"\\]|\\.)*"/g;

export function outsideSchema(sentence: string): Cause {
  return { wraps: OUTSIDE, message: `${OUTSIDE}: ${sentence}` };
}

export function typedBlockOf(type: NodeType | undefined): BlockTypeSchema | undefined {
  return type?.spec.typedBlock as BlockTypeSchema | undefined;
}

function parentsOf(type: NodeType): readonly string[] {
  return typedBlockOf(type)?.parents ?? [];
}

function misplacedBlock(children: readonly ProseMirrorNode[]): string | undefined {
  const placed = children.find(({ type }) => parentsOf(type).length > 0);
  if (placed === undefined) return undefined;
  const parents = parentsOf(placed.type).map(blockNoun).join(" or ");
  return `typed block ${quoted(placed.type.name)} ${quoted(blockIdOf(placed) ?? "")} stands only at the end of ${parents}, after that block's own content`;
}

function fitsExpression({ type, content }: ProseMirrorNode): boolean {
  return type.contentMatch.matchFragment(content)?.validEnd === true;
}

function keepsAnyOrder({ name, schema }: NodeType, typed: BlockTypeSchema): boolean {
  return (
    typed.waits_on_person === true ||
    Object.values(schema.nodes).some((type) => parentsOf(type).includes(name))
  );
}

function ruleProblem(
  node: ProseMirrorNode,
  { name, content }: BlockTypeSchema
): string | undefined {
  if (fitsExpression(node)) return undefined;
  let end = node.childCount;
  while (end > 0 && parentsOf(node.child(end - 1).type).includes(name)) end--;
  return (
    misplacedBlock(node.children.slice(0, end)) ??
    `typed block ${quoted(name)} content ${quoted(content)} requires ${REQUIRED_BY_RULE[content]}`
  );
}

function contentProblem(node: ProseMirrorNode): string | undefined {
  const { name } = node.type;
  const typed = typedBlockOf(node.type);
  if (typed !== undefined) {
    if (!keepsAnyOrder(node.type, typed)) return ruleProblem(node, typed);
    const fits = node.type.validContent(node.content);
    return fits ? undefined : `typed block ${quoted(name)} requires block children`;
  }
  const misplaced = HOLDS_BLOCKS.has(name) ? misplacedBlock(node.children) : undefined;
  if (misplaced !== undefined) return misplaced;
  const lacksOnlyWhatWasNotGiven = name === "doc" && node.childCount === 0;
  if (!node.isLeaf && !lacksOnlyWhatWasNotGiven && !fitsExpression(node)) return REQUIRED[name];
  if (name !== "code_block") return undefined;
  const marks = node.children.flatMap((text) => text.marks);
  const refused = marks.find(({ type }) => !node.type.allowsMarkType(type));
  return refused && `code block cannot contain mark ${quoted(refused.type.name)}`;
}

function typeNameOf(value: unknown): string {
  if (value === null) return "<nil>";
  return Array.isArray(value) ? "[]interface {}" : TYPE_NAMES[typeof value];
}

function isText(value: unknown): value is string {
  return typeof value === "string";
}

export function inGoQuotes(sentence: string): string {
  return sentence.replace(JSON_STRINGS, (written) => quoted(JSON.parse(written)));
}

function pointersProblem(
  type: string,
  attribute: string,
  { issue_tree_creatable_since: issueTreeCreatableSince }: BlockAttributeSchema,
  attrs: Readonly<Record<string, unknown>>,
  values: readonly string[]
): string | undefined {
  return blockPointersProblem(values, { type, attribute, attrs, issueTreeCreatableSince });
}

function valueProblem(
  type: string,
  name: string,
  attribute: BlockAttributeSchema,
  value: unknown
): string | undefined {
  const got = `got ${typeNameOf(value)}`;
  switch (attribute.kind) {
    case "string":
    case "actor":
      return isText(value) ? undefined : `must be a string, ${got}`;
    case "timestamp":
      return isText(value) ? undefined : `must be an RFC 3339 timestamp string, ${got}`;
    case "bool":
      return typeof value === "boolean" ? undefined : `must be a bool, ${got}`;
    case "minutes":
      return Number.isSafeInteger(value) && (value as number) >= 0
        ? undefined
        : `attribute ${quoted(name)} must be a non-negative safe whole number of minutes`;
    case "enum": {
      const choices = attribute.choices ?? [];
      if (isText(value) && choices.includes(value)) return undefined;
      return `must be one of ${choices.join(", ")}, ${isText(value) ? `got ${quoted(value)}` : got}`;
    }
    case "string[]":
      if (!Array.isArray(value)) return `must be a string array, ${got}`;
      if (!value.every(isText)) return "must be a string array";
      return value.includes("") ? "must not contain an empty string" : undefined;
    case "block[]": {
      if (!Array.isArray(value) || !value.every(isText)) {
        return `must be an array of block references, ${got}`;
      }
      const problem = pointersProblem(type, name, attribute, { role: "any" }, value);
      return problem === undefined ? parentProblem(name, value) : inGoQuotes(problem);
    }
    case "ask":
    case "issue": {
      if (!isText(value)) return `must be an ${attribute.kind} reference, ${got}`;
      const problem = scalarReferenceProblem(attribute.kind, value);
      return problem === undefined ? undefined : inGoQuotes(problem);
    }
  }
}

function attributesProblem({ type, attrs }: ProseMirrorNode): string | undefined {
  for (const [name, attribute] of Object.entries(typedBlockOf(type)?.attributes ?? {})) {
    const value: unknown = attrs[name];
    const hasDefault = (type.spec.attrs?.[name].default ?? null) !== null;
    if (value === undefined || (value === null && !hasDefault)) continue;
    const problem = valueProblem(type.name, name, attribute, value);
    if (problem !== undefined) {
      return `typed block ${quoted(type.name)} attribute ${quoted(name)}: ${problem}`;
    }
    if (attribute.kind !== "block[]") continue;
    const pointers = value as readonly string[];
    if (pointersProblem(type.name, name, attribute, attrs, pointers) !== undefined) {
      const need = pointers.find((each) => parseCanonicalBlockReference(each) === undefined);
      return `block pointer refused: plan_task needs ${quoted(need ?? "")} require a task that declares a role without steps or an owner`;
    }
  }
  return undefined;
}

function problemIn(
  before: ProseMirrorNode | undefined,
  after: ProseMirrorNode
): string | undefined {
  let problem: string | undefined;
  if (!after.isTextblock) {
    for (const { from, to, nodes } of changesBetween(before?.children ?? [], after.children)) {
      for (const [index, node] of nodes.entries()) {
        const held = nodes.length === to - from ? before?.child(from + index) : undefined;
        problem ??= problemIn(held, node);
      }
    }
  }
  return problem ?? contentProblem(after) ?? attributesProblem(after);
}

function refusalOf(problem: string | undefined): Cause | undefined {
  return problem === undefined ? undefined : outsideSchema(problem);
}

export function typedContentRefusal(node: ProseMirrorNode): Cause | undefined {
  const typed = typedBlockOf(node.type);
  return typed && refusalOf(ruleProblem(node, typed));
}

export function contentRefusal(node: ProseMirrorNode): Cause | undefined {
  return refusalOf(contentProblem(node));
}

export function shapeRefusal(before: ProseMirrorNode, after: ProseMirrorNode): Cause | undefined {
  return refusalOf(problemIn(before, after));
}
