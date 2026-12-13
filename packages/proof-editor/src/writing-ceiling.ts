import { joinSplitReferences } from "./inline-attention.js";

/**
 * What a write given a ceiling throws where the output one of its writings has assembled passes
 * the ceiling (`WritingBound`, ./engine-host.ts). The host answers it as the write's refusal of
 * the kind `ceiling`, as a read answers the element stop it throws (./element-stop.ts). The writer's
 * choice among spellings beside U+0085 (./without-empty-texts.ts) takes it as a writing that does
 * not fit, and goes on with the writings it may still keep.
 */
export class PastTheCeiling extends Error {
  constructor(readonly ceiling: number) {
    super(`the writing passed ${ceiling} UTF-16 units of Markdown`);
  }
}

let keptCap: number | undefined;

/** Serialization and its internal syntax reads are synchronous. Restore an outer cap when a
 *  nested write finishes, including writes that stop at the construction ceiling. */
export function underTheCap<T>(cap: number | undefined, write: () => T): T {
  const outer = keptCap;
  keptCap = cap;
  try {
    return write();
  } finally {
    keptCap = outer;
  }
}

/** Whole-character references are joined after candidate selection, so count their final UTF-8
 *  bytes here rather than the intermediate UTF-16 units the construction ceiling counts. */
export function fitsTheCap(writing: string): boolean {
  if (keptCap === undefined) return true;
  return new TextEncoder().encode(joinSplitReferences(writing)).length <= keptCap;
}
