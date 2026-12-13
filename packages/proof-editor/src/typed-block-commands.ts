// The subpath and not the package root, for the reason `block-pointers.ts` gives.
import { blockPointersProblem, parentProblem } from "@legion/contracts/dispatch-block-ref";
import type { NodeType, Node as ProseMirrorNode } from "@milkdown/kit/prose/model";
import type { EditorState, Transaction } from "@milkdown/kit/prose/state";

import {
  askReferenceProblem,
  blockPointerRefusal,
  findBlock,
  otherIssueRefusal,
} from "./block-pointers.js";
import {
  type BlockAttributeSchema,
  type BlockSchema,
  type BlockTypeSchema,
  creatable,
  creatableValue,
} from "./block-schema.js";
import { BLOCK_ID_ATTR, blockIdOf } from "./editor/schema/block-ids.js";
import { recordAtomTransfer } from "./html-atom-facts";
import { validateMinutesAttribute } from "./minutes-attribute.js";

export type TypedBlockAttributeValue = string | boolean | number | readonly string[];
export type TypedBlockAttributes = Readonly<Record<string, TypedBlockAttributeValue>>;

export interface TypedBlockCommandContext {
  blockSchema?: BlockSchema;
  /** The open document's unversioned reference, which a `block[]` pointer to one of its own
   *  blocks names; without it, no pointer is refused for its target's type. */
  documentRef?: string;
  getState(): EditorState;
  dispatch(transaction: Transaction): void;
}

export interface TypedBlockMenuItem {
  label: string;
  run(): boolean;
}

export interface TypedBlockCommands {
  /** Inserts a typed block containing an empty paragraph at the selection. */
  insertTypedBlock(typeName: string, attrs?: TypedBlockAttributes): boolean;
  /** Replaces one block with a typed block while preserving its stable block id. */
  retypeBlock(blockId: string, typeName: string, attrs?: TypedBlockAttributes): boolean;
  /** Updates client-owned attributes of a typed block. */
  setBlockAttributes(blockId: string, attrs: TypedBlockAttributes): boolean;
  /** Items a host can render in its block menu for the current selection. */
  blockMenuItems(): readonly TypedBlockMenuItem[];
}

interface LocatedBlock {
  node: ProseMirrorNode;
  pos: number;
}

function findType(schema: BlockSchema, typeName: string): BlockTypeSchema {
  const type = schema.types.find((candidate) => candidate.name === typeName);
  if (!type) throw new Error(`typed block schema does not declare ${JSON.stringify(typeName)}`);
  return type;
}

function findCreatableType(schema: BlockSchema, typeName: string): BlockTypeSchema {
  const type = findType(schema, typeName);
  if (!creatable(schema.version, type))
    throw new Error(`this editor cannot create typed block ${JSON.stringify(typeName)} yet`);
  return type;
}

function nodeType(state: EditorState, type: BlockTypeSchema): NodeType {
  const result = state.schema.nodes[type.name];
  if (!result)
    throw new Error(`editor schema does not declare typed block ${JSON.stringify(type.name)}`);
  return result;
}

function validateValue(
  typeName: string,
  name: string,
  attribute: BlockAttributeSchema,
  value: TypedBlockAttributeValue
): void {
  switch (attribute.kind) {
    case "string":
    case "actor":
    case "timestamp":
      if (typeof value !== "string")
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a string`
        );
      return;
    case "ask": {
      const problem =
        typeof value === "string" ? askReferenceProblem(value) : "must be an ask reference";
      if (problem !== undefined)
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)}: ${problem}`
        );
      return;
    }
    case "bool":
      if (typeof value !== "boolean")
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a boolean`
        );
      return;
    case "minutes":
      validateMinutesAttribute(typeName, name, value);
      return;
    case "enum":
      if (typeof value !== "string" || !attribute.choices?.includes(value)) {
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be one of ${attribute.choices?.join(", ")}`
        );
      }
      return;
    case "string[]":
      if (!Array.isArray(value) || value.some((item) => typeof item !== "string")) {
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be a string array`
        );
      }
      return;
    case "block[]": {
      if (!Array.isArray(value) || value.some((item) => typeof item !== "string")) {
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)} must be an array of block references`
        );
      }
      const problem =
        blockPointersProblem(value as readonly string[]) ??
        parentProblem(name, value as readonly string[]);
      if (problem !== undefined)
        throw new Error(
          `typed block ${JSON.stringify(typeName)} attribute ${JSON.stringify(name)}: ${problem}`
        );
    }
  }
}

function clientAttributes(
  schema: BlockSchema,
  type: BlockTypeSchema,
  attrs: TypedBlockAttributes | undefined
): Record<string, TypedBlockAttributeValue> {
  const result: Record<string, TypedBlockAttributeValue> = {};
  for (const [name, value] of Object.entries(attrs ?? {})) {
    const attribute = type.attributes[name];
    if (!attribute)
      throw new Error(
        `typed block ${JSON.stringify(type.name)} does not declare attribute ${JSON.stringify(name)}`
      );
    if (attribute.server)
      throw new Error(
        `typed block ${JSON.stringify(type.name)} attribute ${JSON.stringify(name)} is server-owned`
      );
    validateValue(type.name, name, attribute, value);
    if (!creatableValue(schema.version, attribute, value)) {
      throw new Error(
        `this editor cannot write ${JSON.stringify(value)} into typed block ${JSON.stringify(type.name)} attribute ${JSON.stringify(name)} yet`
      );
    }
    result[name] = value;
  }
  return result;
}

function selectedParagraph(state: EditorState): LocatedBlock | null {
  for (let depth = state.selection.$head.depth; depth > 0; depth -= 1) {
    const node = state.selection.$head.node(depth);
    if (node.type.name !== "paragraph") continue;
    const id = blockIdOf(node);
    if (id === null) return null;
    return { node, pos: state.selection.$head.before(depth) };
  }
  return null;
}

/** Dispatches `tr`, or throws the refusal of the block it leaves, unchanged: a `block[]` pointer
 *  at a block of the document whose type the attribute does not allow (`blockPointerRefusal`), or
 *  something of another issue than the document's (`otherIssueRefusal`). */
function dispatchUnlessRefused(
  context: TypedBlockCommandContext,
  tr: Transaction,
  type: BlockTypeSchema,
  prior: ProseMirrorNode | null,
  attrs: Readonly<Record<string, unknown>>
): void {
  const refusal =
    blockPointerRefusal(tr.doc, type, prior, attrs, context.documentRef) ??
    otherIssueRefusal(type, attrs, context.documentRef);
  if (refusal !== undefined) throw new Error(refusal);
  context.dispatch(tr);
}

function insert(
  context: TypedBlockCommandContext,
  schema: BlockSchema,
  typeName: string,
  attrs?: TypedBlockAttributes
): boolean {
  const state = context.getState();
  const type = findCreatableType(schema, typeName);
  const typedNode = nodeType(state, type);
  const paragraph = state.schema.nodes.paragraph.createAndFill();
  if (paragraph === null) throw new Error("editor schema cannot create an empty paragraph");
  const block = typedNode.createAndFill(clientAttributes(schema, type, attrs), paragraph);
  if (block === null)
    throw new Error(`typed block ${JSON.stringify(typeName)} cannot contain a paragraph body`);
  dispatchUnlessRefused(context, state.tr.replaceSelectionWith(block), type, null, block.attrs);
  return true;
}

/** The body `source` gives a `typedNode` block it is retyped into: its own node without its id,
 *  or null where the typed node's content does not take it, so no block is retyped into a block
 *  it cannot be. */
function retypedBody(typedNode: NodeType, source: LocatedBlock): ProseMirrorNode | null {
  const body = source.node.type.create(
    { ...source.node.attrs, [BLOCK_ID_ATTR]: null },
    source.node.content,
    source.node.marks
  );
  return typedNode.contentMatch.matchType(body.type)?.validEnd ? body : null;
}

function retype(
  context: TypedBlockCommandContext,
  schema: BlockSchema,
  blockId: string,
  typeName: string,
  attrs?: TypedBlockAttributes
): boolean {
  const state = context.getState();
  const source = findBlock(state.doc, blockId);
  if (source === null) return false;
  const type = findCreatableType(schema, typeName);
  const typedNode = nodeType(state, type);
  const body = retypedBody(typedNode, source);
  if (body === null) return false;
  const replacement = typedNode.createChecked(
    {
      ...clientAttributes(schema, type, attrs),
      [BLOCK_ID_ATTR]: blockId,
    },
    body
  );
  const transaction = state.tr.replaceWith(
    source.pos,
    source.pos + source.node.nodeSize,
    replacement
  );
  recordAtomTransfer(transaction, {
    source: { step: 0, from: source.pos, to: source.pos + source.node.nodeSize },
    destination: { step: 0, from: source.pos + 1, to: source.pos + 1 + source.node.nodeSize },
  });
  dispatchUnlessRefused(context, transaction, type, source.node, replacement.attrs);
  return true;
}

function setAttributes(
  context: TypedBlockCommandContext,
  schema: BlockSchema,
  blockId: string,
  attrs: TypedBlockAttributes
): boolean {
  const state = context.getState();
  const located = findBlock(state.doc, blockId);
  if (located === null) return false;
  const type = findType(schema, located.node.type.name);
  const changes = clientAttributes(schema, type, attrs);
  if (Object.keys(changes).length === 0) return true;
  dispatchUnlessRefused(
    context,
    state.tr.setNodeMarkup(
      located.pos,
      undefined,
      { ...located.node.attrs, ...changes },
      located.node.marks
    ),
    type,
    located.node,
    changes
  );
  return true;
}

function canRetype(
  state: EditorState,
  schema: BlockSchema,
  source: LocatedBlock,
  type: BlockTypeSchema
): boolean {
  try {
    const typedNode = nodeType(state, type);
    const body = retypedBody(typedNode, source);
    if (body === null) return false;
    typedNode.createChecked({ [BLOCK_ID_ATTR]: blockIdOf(source.node) }, body);
    return true;
  } catch {
    return false;
  }
}

/**
 * Creates the command set exposed by a browser editor handle. Keeping the commands
 * independent of the editor view also lets hosts wrap dispatch for their own state
 * management and makes their document-level behavior testable without a DOM.
 */
export function createTypedBlockCommands(context: TypedBlockCommandContext): TypedBlockCommands {
  const schema = context.blockSchema;
  if (!schema) {
    return {
      insertTypedBlock: () => false,
      retypeBlock: () => false,
      setBlockAttributes: () => false,
      blockMenuItems: () => [],
    };
  }

  return {
    insertTypedBlock(typeName, attrs) {
      return insert(context, schema, typeName, attrs);
    },
    retypeBlock(blockId, typeName, attrs) {
      return retype(context, schema, blockId, typeName, attrs);
    },
    setBlockAttributes(blockId, attrs) {
      return setAttributes(context, schema, blockId, attrs);
    },
    blockMenuItems() {
      const state = context.getState();
      // A type naming parents stands only at the end of one of them, never where the selection
      // is, so the menu offers it nowhere.
      const types = schema.types.filter(
        (type) => creatable(schema.version, type) && (type.parents?.length ?? 0) === 0
      );
      const items: TypedBlockMenuItem[] = types.map((type) => ({
        label: `Insert ${type.name.slice(0, 1).toUpperCase()}${type.name.slice(1)}`,
        run: () => insert(context, schema, type.name),
      }));
      const paragraph = selectedParagraph(state);
      if (paragraph === null) return items;
      for (const type of types) {
        if (!canRetype(state, schema, paragraph, type)) continue;
        const blockId = blockIdOf(paragraph.node);
        if (blockId === null) continue;
        items.push({
          label: `Turn into ${type.name.slice(0, 1).toUpperCase()}${type.name.slice(1)}`,
          run: () => retype(context, schema, blockId, type.name),
        });
      }
      return items;
    },
  };
}
