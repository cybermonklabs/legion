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

/** The most UTF-8 bytes the Markdown a write keeps may hold, while a write given one is under way. */
let keptCap: number | undefined;

/** Runs `write` with the Markdown it keeps held to `cap` UTF-8 bytes (`fitsTheCap`). */
export function underTheCap<T>(cap: number | undefined, write: () => T): T {
  const outer = keptCap;
  keptCap = cap;
  try {
    return write();
  } finally {
    keptCap = outer;
  }
}

/** Whether `writing`, one writing of the document, is Markdown the write under way may keep: its
 *  answer, once each split surrogate pair's reference is joined (./whole-character-references.ts),
 *  holds at most the cap's bytes. Every writing fits where no cap is set. */
export function fitsTheCap(writing: string): boolean {
  if (keptCap === undefined) return true;
  return new TextEncoder().encode(joinSplitReferences(writing)).length <= keptCap;
}
