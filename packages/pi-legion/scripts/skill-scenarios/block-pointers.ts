/**
 * The block pointers a write of the Dispatch replay stand-in (replay-writes.ts) introduced that
 * Dispatch's `pmdoc.CheckBlockPointers` (packages/envoy/internal/dispatch/pmdoc/pointers.go) would
 * refuse (`brokenPointers`). It reads the writing document and its text before the write, the
 * case's block schema (block-schema.ts), and of the replay only what the two lookups
 * `ReplayWrites` gives it answer (PointerLookups): a named document's id and text, and the issues
 * above an issue. Each text's typed blocks and its pointers are the case's parser's
 * (dispatch-blocks.ts, pmdoc.BlockPointers) where it reads the text, else each line's as
 * @legion/envoy-client's typedOpenerAt reads it (CheckedText). It refuses nothing and changes no
 * answer.
 */
import { type DispatchBlockReference, parseBlockPointerReferences } from "@legion/contracts";
import { typedOpenerAt, unescapedValue } from "@legion/envoy-client/typed-block-opener";
import type { CaseBlockSchema, PointerAttribute } from "./block-schema";
import type { ParsedText } from "./dispatch-blocks";
import { closesFence, fenceOpener } from "./markdown-blocks";

/** A text as the check reads it: the case's parser's reading of it (ParsedText), or, where the
 *  parser read none (a captured text it refused), the text as written. */
export type CheckedText = ParsedText | string;

/** A typed block of a text: its id ("" where none is known) and its type. */
type TypedBlock = { readonly id: string; readonly type: string };

/** A typed block of a text as written, with the value of each of its attributes as Dispatch reads
 *  it (`value`, empty for an attribute it does not hold, undefined where the reading cannot
 *  tell). */
type WrittenBlock = TypedBlock & { readonly value: (name: string) => string | undefined };

/** One pointer a typed block holds (`pmdoc.BlockPointer`): the block's id and type, the
 *  attribute, the canonical reference as written, and the block it names. */
type BlockPointer = {
  readonly block: string;
  readonly type: string;
  readonly attribute: PointerAttribute;
  readonly pointer: string;
  readonly reference: DispatchBlockReference;
};

/** What `pmdoc.CheckBlockPointers` tells a pointer apart by from the prior text's: its block's id
 *  and type, its attribute and its reference as written. */
function pointerKey({ block, type, attribute, pointer }: BlockPointer): string {
  return JSON.stringify([block, type, attribute.name, pointer]);
}

/** The typed blocks of `text` whose type `schema` declares, in document order: each block the
 *  case's parser lists of a parsed text, else each of the text as written (writtenBlocks). */
function typedBlocks(text: CheckedText, schema: CaseBlockSchema): TypedBlock[] {
  return typeof text === "string"
    ? writtenBlocks(text, schema)
    : text.blocks.filter((block) => schema.pointerAttributes.has(block.type));
}

/** The typed blocks of `text`, a text the case's parser does not read, whose type `schema`
 *  declares, in document order: each line outside a fenced code block that typedOpenerAt reads as
 *  a typed block's opening line, its id the one the line names and each attribute's value decoded
 *  by @legion/envoy-client's unescapedValue, the decoder of an `id="…"` too, undefined where that
 *  decoder cannot tell what Go decodes. */
function writtenBlocks(text: string, schema: CaseBlockSchema): WrittenBlock[] {
  const blocks: WrittenBlock[] = [];
  let fence: string | undefined;
  for (const line of text.replaceAll("\r\n", "\n").split("\n")) {
    if (fence !== undefined) {
      if (closesFence(line, fence)) fence = undefined;
      continue;
    }
    fence = fenceOpener(line);
    const opener = fence === undefined ? typedOpenerAt(line.replace(/^ {0,3}/, ""), 0) : undefined;
    if (opener === undefined || !schema.pointerAttributes.has(opener.name)) continue;
    blocks.push({
      id: opener.id ?? "",
      type: opener.name,
      value: (name) => {
        const written =
          opener.attributes.find((attribute) => attribute.name === name)?.text ?? name;
        return written === name ? "" : unescapedValue(written.slice(`${name}="`.length, -1));
      },
    });
  }
  return blocks;
}

/**
 * The pointers of `text` that `pmdoc.CheckBlockPointers` checks, in document order: the case's
 * parser's (pmdoc.BlockPointers, ParsedText `pointers`) where it reads the text, but a pointer
 * into a block of an ask, a comment or a message, which the replay holds no text of; else
 * writtenPointers'.
 */
function blockPointers(text: CheckedText, schema: CaseBlockSchema): BlockPointer[] {
  if (typeof text === "string") return writtenPointers(writtenBlocks(text, schema), schema);
  return text.pointers.flatMap((pointer) =>
    pointer.item === undefined
      ? [
          {
            block: pointer.block,
            type: pointer.type,
            attribute: { name: pointer.attribute, targets: pointer.targets, scope: pointer.scope },
            pointer: pointer.ref,
            reference: {
              issue: pointer.issue,
              project: pointer.project,
              document: pointer.document,
              block: pointer.target,
            },
          },
        ]
      : []
  );
}

/**
 * Each pointer of an attribute that `schema`, the case's block schema, names (its
 * `pointerAttributes`) that `blocks`, a text's typed blocks as written (writtenBlocks), hold, in
 * document order, as `pmdoc.BlockPointers` lists them: a block that repeats the id of a typed block
 * before it holds none, nor does a value whose reading cannot tell what Dispatch reads. A value is
 * read with @legion/contracts' parseBlockPointerReferences, which takes canonical block references
 * alone and gives each with the block it names, so each reference is parsed once; a value it
 * refuses holds none.
 */
function writtenPointers(blocks: readonly WrittenBlock[], schema: CaseBlockSchema): BlockPointer[] {
  const pointers: BlockPointer[] = [];
  const held = new Set<string>();
  for (const block of blocks) {
    const attributes = schema.pointerAttributes.get(block.type) ?? [];
    if (block.id !== "") {
      if (held.has(block.id)) continue;
      held.add(block.id);
    }
    for (const attribute of attributes) {
      const value = block.value(attribute.name);
      if (value === undefined) continue;
      for (const { pointer, reference } of parseBlockPointerReferences(value) ?? []) {
        pointers.push({ block: block.id, type: block.type, attribute, pointer, reference });
      }
    }
  }
  return pointers;
}

/** The type of the first typed block of each id among `blocks`, as the block index keeps the
 *  first holder of an id (`refs.uniqueBlocks`). */
function typesById(blocks: readonly TypedBlock[]): ReadonlyMap<string, string> {
  const types = new Map<string, string>();
  for (const { id, type } of blocks) {
    if (id !== "" && !types.has(id)) types.set(id, type);
  }
  return types;
}

/** The document a 2xx write left a text in: its issue's key, its artifact id, its text after the
 *  write (undefined for a file), and `prior`, its text before the write (undefined for a document
 *  the write made). */
export type WritingDocument = {
  readonly issueKey: string;
  readonly id: unknown;
  readonly text: CheckedText | undefined;
  readonly prior: CheckedText | undefined;
};

/** What the check reads of the replay (replay-writes.ts gives its own): `pointedDocument`, the
 *  document `document` of issue `key` names (its primary document for `spec`, else the one of that
 *  slug), with its artifact id and its live text, undefined where the replay lists none; and
 *  `above`, the issues above `key`, `parent` upward, undefined where an issue on the way up is
 *  unknown, so what stands above it is unknown. */
export type PointerLookups = {
  readonly pointedDocument: (
    key: string,
    document: string
  ) => { readonly id: unknown; readonly text: CheckedText | undefined } | undefined;
  readonly above: (key: string) => string[] | undefined;
};

/**
 * Each block pointer that `doc`'s text after a 2xx write introduces over its text before it
 * (`doc.prior`), that Dispatch's `pmdoc.CheckBlockPointers` would refuse under `schema`, the
 * case's block schema, as far as the replay's lookups tell; each once, in document order. The
 * pointers are blockPointers'; one is introduced when the prior text holds none with the same key
 * (pointerKey). One counts:
 * - when it names a block of a project's document, or of an issue that is neither `doc`'s nor
 *   one above it (`lookups.above`, read the first time a pointer names another issue), whether or
 *   not the replay holds that document's text;
 * - when its attribute is scoped to its own document and it names another, since Dispatch
 *   refuses it either way: that document holds no such block, or it is another document;
 * - else, when the text of the document it names is held (`lookups.pointedDocument`, `doc`'s own
 *   text for `doc`), when that text holds no typed block of its id, or one of a type outside its
 *   attribute's targets.
 * A pointer into a document whose text the replay does not hold, inside `doc`'s issue chain, does
 * not count: the stand-in cannot tell it from a good one. Nor does a pointer into another issue
 * where the chain above `doc`'s is unknown, unless the text it names tells.
 */
export function brokenPointers(
  doc: WritingDocument,
  lookups: PointerLookups,
  schema: CaseBlockSchema
): string[] {
  if (doc.text === undefined) return [];
  const pointers = blockPointers(doc.text, schema);
  if (pointers.length === 0) return [];
  const held = new Set(
    doc.prior === undefined ? [] : blockPointers(doc.prior, schema).map(pointerKey)
  );
  const introduced = pointers.filter((pointer) => !held.has(pointerKey(pointer)));
  if (introduced.length === 0) return [];
  let chain: { readonly above: string[] | undefined } | undefined;
  const own = typesById(typedBlocks(doc.text, schema));
  const named = new Map<
    string,
    { writing: boolean; types: ReadonlyMap<string, string> | undefined }
  >();
  const broken = new Set<string>();
  for (const { pointer, reference, attribute } of introduced) {
    const issue = reference.issue;
    if (issue === undefined) {
      broken.add(pointer);
      continue;
    }
    if (issue !== doc.issueKey) {
      chain ??= { above: lookups.above(doc.issueKey) };
      if (chain.above !== undefined && !chain.above.includes(issue)) {
        broken.add(pointer);
        continue;
      }
    }
    const where = `${issue}/${reference.document}`;
    let found = named.get(where);
    if (found === undefined) {
      const pointed = lookups.pointedDocument(issue, reference.document);
      const writing = pointed !== undefined && pointed.id === doc.id;
      found = {
        writing,
        types: writing
          ? own
          : pointed?.text === undefined
            ? undefined
            : typesById(typedBlocks(pointed.text, schema)),
      };
      named.set(where, found);
    }
    if (attribute.scope === "document" && !found.writing) {
      broken.add(pointer);
      continue;
    }
    const type = found.types?.get(reference.block);
    if (found.types !== undefined && (type === undefined || !attribute.targets.includes(type))) {
      broken.add(pointer);
    }
  }
  return [...broken];
}
