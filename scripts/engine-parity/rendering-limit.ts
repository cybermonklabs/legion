// rendering-limit.ts - the class of a stored text of at most 1 MiB whose rendering is over 1 MiB.
// The document store bounds a document's rendered Markdown at 1,048,576 bytes, so a text under
// the bound that a writer renders past it (the engine pads table cells, for one) is refused when
// it is next stored. The rendering is each revision's writing of the text's parse tree, as the
// store renders a version. The head's rendering decides membership; main may have refused the
// original text, so its absent rendering is reported separately, never taken as within the bound.
export const RENDERING_LIMIT_CLASS = "rendering-over-1mib";
export const STORE_LIMIT = 1_048_576;

/** Where `markdown` is within the store's bound and the head wrote it, whether each available
 *  rendering is over the bound; undefined otherwise. */
export function renderingOverLimit(
  markdown: string,
  base: string | undefined,
  head: string | undefined
): { base?: boolean; head: boolean } | undefined {
  if (head === undefined || Buffer.byteLength(markdown, "utf8") > STORE_LIMIT) return undefined;
  return {
    ...(base === undefined ? {} : { base: Buffer.byteLength(base, "utf8") > STORE_LIMIT }),
    head: Buffer.byteLength(head, "utf8") > STORE_LIMIT,
  };
}
