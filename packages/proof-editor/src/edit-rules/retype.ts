import type { Node as ProseMirrorNode } from "@milkdown/prose/model";
import type { BlockTypeSchema } from "../block-schema.js";
import { BLOCK_ID_ATTR } from "../editor/schema/block-ids.js";
import { lineFeedText } from "../line-feeds.js";
import type { AgentChange, Cause } from "./messages.js";
import { quoted } from "./quoted.js";
import { EditRefused, type HeldBlock, invalidOp, type Rule, type Run } from "./run.js";
import { contentRefusal, outsideSchema, shapeRefusal, typedBlockOf } from "./shape.js";

type Attributes = Readonly<Record<string, unknown>>;

const MAX_ATTRIBUTE_NESTING = 100;

function withLineFeeds(value: unknown): unknown {
  return typeof value === "string" ? lineFeedText(value).text : value;
}

function attributesGiven(typed: BlockTypeSchema, { attributes = {} }: AgentChange): Attributes {
  const given = Object.entries(attributes).filter(
    ([name]) =>
      name !== BLOCK_ID_ATTR &&
      !(Object.hasOwn(typed.attributes, name) && typed.attributes[name].server)
  );
  return Object.fromEntries(
    given.map(([name, value]) => [
      name,
      Array.isArray(value) ? value.map(withLineFeeds) : withLineFeeds(value),
    ])
  );
}

function nestsPast(value: unknown, limit: number): boolean {
  if (typeof value !== "object" || value === null) return false;
  return limit < 1 || Object.values(value).some((item) => nestsPast(item, limit - 1));
}

function nestingRefusal({ name }: BlockTypeSchema, given: Attributes): Cause | undefined {
  const [deep] = Object.keys(given)
    .filter((attribute) => nestsPast(given[attribute], MAX_ATTRIBUTE_NESTING))
    .sort();
  if (deep === undefined) return undefined;
  return outsideSchema(
    `node ${quoted(name)} attribute ${quoted(deep)} nests more than ${MAX_ATTRIBUTE_NESTING} arrays and objects`
  );
}

function undeclaredRefusal(typed: BlockTypeSchema, given: Attributes): Cause | undefined {
  const names = Object.keys(given)
    .filter((name) => !Object.hasOwn(typed.attributes, name))
    .sort();
  if (names.length === 0) return undefined;
  const plural = names.length === 1 ? "" : "s";
  return outsideSchema(
    `typed block ${quoted(typed.name)} does not declare attribute${plural} ${names.map(quoted).join(", ")}`
  );
}

function blockNamed(run: Run, id: string): HeldBlock {
  const held = run.block(id);
  if (held === undefined) {
    throw new EditRefused({
      kind: "block not found",
      block: id,
      op: "retype",
      field: "block",
      quote: "",
      current: "",
    });
  }
  const { type } = held.node;
  if (type.name !== "paragraph" && typedBlockOf(type) === undefined) {
    const { message } = outsideSchema(
      `block cannot be retyped: block ${quoted(id)} is a ${type.name}; retype accepts a paragraph or a typed block`
    );
    throw invalidOp("block", message);
  }
  return held;
}

function withNodeAt(doc: ProseMirrorNode, pos: number, node: ProseMirrorNode): ProseMirrorNode {
  const $pos = doc.resolve(pos);
  let next = node;
  for (let depth = $pos.depth; depth >= 0; depth--) {
    const holder = $pos.node(depth);
    next = holder.copy(holder.content.replaceChild($pos.index(depth), next));
  }
  return next;
}

export const retypeBlock: Rule<AgentChange> = (run, change) => {
  const { block: id, type: name } = change;
  if (!id) throw invalidOp("block");
  if (!name) throw invalidOp("type");
  const type = run.schema.nodes[name];
  const typed = typedBlockOf(type);
  if (typed === undefined) {
    throw invalidOp("type", outsideSchema(`unknown typed block ${quoted(name)}`).message);
  }
  const { node, pos } = blockNamed(run, id);
  const $pos = run.doc.resolve(pos);
  if (run.seatsAt($pos.depth === 0 ? pos : $pos.before(1)) !== undefined) {
    throw run.lacksBlockAt(pos);
  }
  const given = attributesGiven(typed, change);
  const content =
    typedBlockOf(node.type) === undefined
      ? node.type.create({ ...node.attrs, [BLOCK_ID_ATTR]: null }, node.content)
      : node.content;
  const retyped = type.create({ ...given, [BLOCK_ID_ATTR]: id }, content);
  const next = withNodeAt(run.doc, pos, retyped);
  const refusal =
    nestingRefusal(typed, given) ??
    contentRefusal(retyped) ??
    undeclaredRefusal(typed, given) ??
    shapeRefusal(run.doc, next);
  if (refusal !== undefined) throw invalidOp("attributes", refusal.message);
  run.read = [retyped];
  return run.step(next);
};
