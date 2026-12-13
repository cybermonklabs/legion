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
