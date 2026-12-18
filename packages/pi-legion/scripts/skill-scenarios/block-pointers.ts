/**
 * The block pointers a write of the Dispatch replay stand-in (replay-writes.ts) introduced that
 * Dispatch's `pmdoc.CheckBlockPointers` (packages/envoy/internal/dispatch/pmdoc/pointers.go) would
 * refuse (`brokenPointers`). It reads the writing document and its text before the write, the
 * case's block schema (block-schema.ts), and of the replay only what the two lookups
 * `ReplayWrites` gives it answer (PointerLookups): a named document's id and text, and the issues
 * above an issue. Each text's typed blocks and its pointers are the case's parser's
 * (dispatch-blocks.ts, pmdoc.BlockPointers); a text the parser refuses is read as no text, as
 * CheckBlockPointers reads a tree outside the schema. It refuses nothing and changes no answer.
 */
import type { DispatchBlockReference } from "@legion/contracts/dispatch-block-ref";
import type { CaseBlockSchema, PointerAttribute } from "./block-schema";
import type { ParsedText } from "./dispatch-blocks";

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

/**
 * The pointers of `text` that `pmdoc.CheckBlockPointers` checks, in document order: the case's
 * parser's (pmdoc.BlockPointers, ParsedText `pointers`), but a pointer into a block of an ask, a
 * comment or a message, which the replay holds no text of.
 */
function blockPointers(text: ParsedText): BlockPointer[] {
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

/** The type of the first typed block of each id among the blocks of `text`, as the case's parser
 *  lists them, whose type `schema` declares, as the block index keeps the first holder of an id
 *  (`refs.uniqueBlocks`). */
function typesById(text: ParsedText, schema: CaseBlockSchema): ReadonlyMap<string, string> {
  const types = new Map<string, string>();
  for (const { id, type } of text.blocks) {
    if (schema.pointerAttributes.has(type) && id !== "" && !types.has(id)) types.set(id, type);
  }
  return types;
}

/** The document a 2xx write left a text in: its issue's key, its artifact id, its text after the
 *  write as the case's parser reads it (undefined for a file), and `prior`, its text before the
 *  write as the parser reads it: undefined for a document the write made, and for one whose text
 *  the parser refuses, which holds no pointer, as `pmdoc.CheckBlockPointers` reads a prior tree
 *  outside the schema ("A nil prior (a new document, or one outside the schema) holds none"). */
export type WritingDocument = {
  readonly issueKey: string;
  readonly id: unknown;
  readonly text: ParsedText | undefined;
  readonly prior: ParsedText | undefined;
};

/** What the check reads of the replay (replay-memory.ts gives its own): `pointedDocument`, the
 *  document `document` of issue `key` names (its primary document for `spec`, else the one of that
 *  slug), with its artifact id and its live text as the case's parser reads it, the text undefined
 *  where the replay holds none or the parser refuses it, undefined where the replay lists no such
 *  document; and `above`, the issues above `key`, `parent` upward, undefined where an issue on the
 *  way up is unknown, so what stands above it is unknown. */
export type PointerLookups = {
  readonly pointedDocument: (
    key: string,
    document: string
  ) => { readonly id: unknown; readonly text: ParsedText | undefined } | undefined;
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
 * - else, when the text of the document it names is held and the case's parser reads it
 *   (`lookups.pointedDocument`, `doc`'s own text for `doc`), when that text holds no typed block
 *   of its id, or one of a type outside its attribute's targets.
 * A pointer into a document whose text the replay does not hold, or the parser refuses, inside
 * `doc`'s issue chain, does not count: the stand-in cannot tell it from a good one. Nor does a
 * pointer into another issue where the chain above `doc`'s is unknown, unless the text it names
 * tells.
 */
export function brokenPointers(
  doc: WritingDocument,
  lookups: PointerLookups,
  schema: CaseBlockSchema
): string[] {
  if (doc.text === undefined) return [];
  const pointers = blockPointers(doc.text);
  if (pointers.length === 0) return [];
  const held = new Set(doc.prior === undefined ? [] : blockPointers(doc.prior).map(pointerKey));
  const introduced = pointers.filter((pointer) => !held.has(pointerKey(pointer)));
  if (introduced.length === 0) return [];
  let chain: { readonly above: string[] | undefined } | undefined;
  const own = typesById(doc.text, schema);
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
            : typesById(pointed.text, schema),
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
