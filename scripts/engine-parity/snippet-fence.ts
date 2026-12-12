// snippet-fence.ts - the class of a code block that main's code reader misses and the head's
// reads, such as a fence opening after a closed HTML comment block:
//
//   <!-- a note
//
//   ```--> closes it
//
//   ```
//   `y-z` one two
//   ```
//
// Main's `text.CodeRanges` is a scanner that reads no HTML block; the head's reads the editor
// parser's tree (`text.ReadSyntax`). A text is in the class where a code block of the head's holds
// a byte other than whitespace that no code block of main's covers (the facts `code_ranges` of
// each revision, byte offsets); main's scanner may still pair the fences otherwise and cover the
// fence lines alone. A search hit there can take main's prose cut and the head's code-block cut, so
// for each text the run also compares the search snippets of the headlines the fact
// `snippet_fence_hits` picks (api/snippet_fence_test.go): equal, differing by code-block framing
// alone (a fence line in front, whole lines, lines between the fence and the cut), or differing
// otherwise.
export const SNIPPET_FENCE_CLASS = "code-block-after-html-block";

interface CodeRange {
  Start: number;
  End: number;
  Block: boolean;
}
interface Hit {
  Line: number;
  Answer: string;
}

export interface SnippetFence {
  /** The head reads a code block no block of main's overlaps. */
  inClass: boolean;
  /** A line opening with `<` stands before the first such block. */
  afterHtml: boolean;
  hits: number;
  framing: number;
  other: number;
}

const blocks = (value: unknown): CodeRange[] | undefined =>
  Array.isArray(value) ? (value as CodeRange[]).filter((range) => range.Block) : undefined;
const hitsOf = (value: unknown): Hit[] => (Array.isArray(value) ? (value as Hit[]) : []);
const LEADING_FENCE = /^ {0,3}(?:`{3,}|~{3,})[^\n]*(?:\n|$)/;
const TRAILING_FENCE = /\n {0,3}(?:`{3,}|~{3,})[^\n]*$/;
const unframed = (answer: string) => answer.replace(LEADING_FENCE, "").replace(TRAILING_FENCE, "");

/** Whether two different snippets differ by code-block framing alone: with their fence lines
 *  dropped, one holds the other. */
export function framingOnly(main: string, head: string): boolean {
  const left = unframed(main);
  const right = unframed(head);
  return left !== "" && right !== "" && (left.includes(right) || right.includes(left));
}

/** Where both revisions answer the code-range fact, the text's place in the class and its hits'
 *  outcomes; undefined otherwise. */
export function snippetFence(
  markdown: string,
  mainRanges: unknown,
  headRanges: unknown,
  mainHits: unknown,
  headHits: unknown
): SnippetFence | undefined {
  const main = blocks(mainRanges);
  const head = blocks(headRanges);
  if (main === undefined || head === undefined) return undefined;
  const bytes = Buffer.from(markdown, "utf8");
  const covered = (at: number) => main.some((range) => range.Start <= at && at < range.End);
  const blank = (at: number) => [0x20, 0x09, 0x0a, 0x0d].includes(bytes[at] ?? 0x20);
  let first: number | undefined;
  for (const range of head) {
    for (let at = range.Start; at < range.End && first === undefined; at++) {
      if (!blank(at) && !covered(at)) first = at;
    }
    if (first !== undefined) break;
  }
  const result: SnippetFence = {
    inClass: first !== undefined,
    afterHtml: first !== undefined && /^[ \t]*</m.test(bytes.subarray(0, first).toString("utf8")),
    hits: 0,
    framing: 0,
    other: 0,
  };
  const answers = new Map(hitsOf(headHits).map((hit) => [hit.Line, hit.Answer]));
  for (const hit of hitsOf(mainHits)) {
    const answer = answers.get(hit.Line);
    if (answer === undefined) continue;
    result.hits++;
    if (answer === hit.Answer) continue;
    if (framingOnly(hit.Answer, answer)) result.framing++;
    else result.other++;
  }
  return result;
}
