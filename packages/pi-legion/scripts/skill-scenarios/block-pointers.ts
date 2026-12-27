import type { DispatchBlockReference } from "@legion/contracts";
import type { CaseBlockSchema, PointerAttribute } from "./block-schema";
import type { ParsedText } from "./dispatch-blocks";

type BlockPointer = {
  readonly block: string;
  readonly type: string;
  readonly attribute: PointerAttribute;
  readonly pointer: string;
  readonly reference: DispatchBlockReference;
};

function pointerKey({ block, type, attribute, pointer }: BlockPointer): string {
  return JSON.stringify([block, type, attribute.name, pointer]);
}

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

function typesById(text: ParsedText, schema: CaseBlockSchema): ReadonlyMap<string, string> {
  const types = new Map<string, string>();
  for (const { id, type } of text.blocks) {
    if (schema.pointerAttributes.has(type) && id !== "" && !types.has(id)) types.set(id, type);
  }
  return types;
}

export type WritingDocument = {
  readonly issueKey: string;
  readonly id: unknown;
  readonly text: ParsedText | undefined;
  readonly prior: ParsedText | undefined;
};

export type PointerLookups = {
  readonly pointedDocument: (
    key: string,
    document: string
  ) => { readonly id: unknown; readonly text: ParsedText | undefined } | undefined;
  readonly above: (key: string) => string[] | undefined;
};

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
