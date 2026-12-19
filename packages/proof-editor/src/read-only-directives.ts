import type { Schema } from "@milkdown/prose/model";
import {
  type BlockSchema,
  creatable,
  typedBlockRefusal,
  validateBlockSchema,
} from "./block-schema.js";
import { parseWrittenMinutesAttribute } from "./minutes-attribute.js";
import { type MdastNode, remarkDecideTypedBlocks } from "./typed-block-drawing.js";

/**
 * `node`'s attributes without those its block type marks `server` in `blockSchema`, so the parse
 * reads the block without them: a server attribute has no default in the editor's schema
 * (`writtenDefault` in ./block-schema). The block id and the client-owned attributes are kept.
 * Throws when `blockSchema` has no type of `node`'s name, which `typedBlockRefusal` refuses first.
 */
function clientAttributes(
  blockSchema: BlockSchema,
  node: MdastNode
): Record<string, string> | undefined {
  const type = blockSchema.types.find((candidate) => candidate.name === node.name);
  if (type === undefined) {
    throw new Error(`no block type for the accepted directive ":::${node.name ?? ""}"`);
  }
  if (node.attributes === undefined) return undefined;
  return Object.fromEntries(
    Object.entries(node.attributes).filter(([name]) => type.attributes[name]?.server !== true)
  );
}

/**
 * Drops, at any depth, every attribute the block schema marks `server` from each container
 * directive `remarkDecideTypedBlocks` kept a typed block (it draws every other one as
 * paragraphs), so each is read as absent: outside a document no server wrote them, so a body's
 * `:::ask{state="answered" …}` reads as the open ask its author wrote (a reader takes an ask with
 * no `state` as open), never as an answer nobody recorded. It runs after the decision, so a
 * forged server attribute with a value the schema refuses (`:::ask{state="bogus"}`) still has the
 * block drawn as its fence lines.
 */
function dropServerAttributes(nodes: MdastNode[], blockSchema: BlockSchema): void {
  for (const node of nodes) {
    if (node.type === "containerDirective") node.attributes = clientAttributes(blockSchema, node);
    if (node.children !== undefined) dropServerAttributes(node.children, blockSchema);
  }
}

/**
 * Writes, at any depth, each `minutes` value of an attribute the editor creates on a container
 * directive `remarkDecideTypedBlocks` kept a typed block as the plain count a write sets it to
 * (`parseWrittenMinutesAttribute`). A write's parse takes legion-envoy-v37.0.0's hours and minutes
 * (`1h30m`), which the parse's own read of the block, a load's (`directiveAttrs` in
 * ./block-schema), refuses, since no stored document holds them. It runs after the decision,
 * which draws as its lines a block holding a value no write may set, so each value read here is
 * one a write sets.
 */
function writtenMinutesAsCounts(nodes: MdastNode[], blockSchema: BlockSchema): void {
  for (const node of nodes) {
    const type =
      node.type === "containerDirective"
        ? blockSchema.types.find((candidate) => candidate.name === node.name)
        : undefined;
    const attributes = type === undefined ? undefined : node.attributes;
    for (const [name, value] of Object.entries(attributes ?? {})) {
      const attribute = type?.attributes[name];
      if (
        type !== undefined &&
        attributes !== undefined &&
        attribute?.kind === "minutes" &&
        attribute.markdown !== false &&
        creatable(blockSchema.version, attribute)
      ) {
        attributes[name] = String(parseWrittenMinutesAttribute(type.name, name, value));
      }
    }
    if (node.children !== undefined) writtenMinutesAsCounts(node.children, blockSchema);
  }
}

function acceptedTypedBlock(blockSchema: BlockSchema | undefined, written = false) {
  return (node: MdastNode): boolean =>
    blockSchema !== undefined && typedBlockRefusal(blockSchema, node, written) === undefined;
}

/**
 * The read-only counterpart of `remarkTypedBlocks`, for bodies that are only displayed. A body
 * the document service would refuse still has to be shown, and refusing it whole sends the
 * reader its raw source; so a container directive the block schema refuses (or any, without a
 * block schema) is drawn in place as its literal fence lines around its formatted content, and
 * the paragraph-line directive refusals are not applied, so those lines read as the text they
 * are. Accepted typed blocks stay typed, at any depth the tokenizer opens, as long as their
 * content fits their content rule: Milkdown drops a node whose content breaks its rule, silently
 * and with all its text, so checked against the ProseMirror `schema` the parse builds with, a
 * typed block whose content would not fit (a heading in a `paragraph+` block, or a drawn
 * directive's paragraphs after its list) is drawn as text too. Blocks are decided innermost first,
 * so a drawn block's lines are checked against its parent's rule in turn. Directives nest at most
 * `maxDirectiveNesting` (32) deep: an opener inside that many open directive containers is
 * already text from the tokenizer (./directive-container), so it reaches this transform as a line
 * of the paragraph it stands in and is drawn as that line. A typed block kept typed loses its
 * server attributes (`dropServerAttributes` says why). The lines are cut from the file without
 * one leading U+FEFF, which micromark drops before it counts the offsets the tree carries.
 */
export function remarkReadOnlyDirectives(blockSchema: BlockSchema | undefined, schema: Schema) {
  if (blockSchema !== undefined) validateBlockSchema(blockSchema);
  const decide = remarkDecideTypedBlocks(schema, acceptedTypedBlock(blockSchema));
  return (tree: MdastNode, file: { toString(): string }): void => {
    decide(tree, file);
    if (blockSchema !== undefined && tree.children !== undefined) {
      dropServerAttributes(tree.children, blockSchema);
    }
  };
}

/**
 * The live editor's typed-block step (sjawhar/legion#2433), the `'live'` mode of the parse list's
 * typed-block step (./remark-plugins.ts): the read-only parse's drawing decision, made against
 * the editor's schema, which `getSchema` answers and which is read the first time it parses (the
 * editor's remark processor is built before the schema is). A refusal thrown from a paste let the
 * browser insert the plain text itself, its lines joined, so a directive the block schema refuses
 * is drawn as its lines and a paragraph line that opens like a directive stays text, as in the
 * read-only parse.
 *
 * Unlike the read-only parse it keeps every `server` attribute. A paste carries a document the
 * server wrote, and that text can carry an answered ask block's `state`, `answered_by` and
 * `selected`, which the pasted block keeps as the live editor always did. Settlement owns them:
 * while two builds serve it writes each block's from its ask's row (`rollWindowAskAttributes`), so
 * a pasted `state="answered"` is put back to the row's state once the paste settles, and once the
 * fleet is one build it takes them off the live tree, since the answer is held on the ask's node
 * alone. (A past version is drawn from the tree its server read, through `setDocumentJSON`, and
 * parses here no longer.) It runs after the mark plugins, so a block-level mark span is a mark
 * node when the fit check reads it.
 *
 * `written` marks the parse of a write, the shared parser's (a paste, a suggestion's accept): it
 * draws as its lines a typed block holding a value no write may set, such as a `minutes` value
 * outside the bound or in a spelling no write reads (`typedBlockRefusal`), and gives each `minutes`
 * value it keeps as the plain count (`writtenMinutesAsCounts`). `setMarkdown`'s load is no write,
 * so it reads every value a stored document may hold, and no other.
 */
export function remarkLiveTypedBlocks(
  blockSchema: BlockSchema,
  getSchema: () => Schema,
  written = false
) {
  validateBlockSchema(blockSchema);
  let decide: ReturnType<typeof remarkDecideTypedBlocks> | undefined;
  return (tree: MdastNode, file: { toString(): string }): void => {
    decide ??= remarkDecideTypedBlocks(getSchema(), acceptedTypedBlock(blockSchema, written));
    decide(tree, file);
    if (written && tree.children !== undefined) {
      writtenMinutesAsCounts(tree.children, blockSchema);
    }
  };
}
