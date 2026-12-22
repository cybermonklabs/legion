// sortQueryParameters: the one normalization of a URL's query that live proofs use to compare two
// reads, so the same request written by two builds compares equal whatever order its query's
// parameters come in (results-many-heads-answers.ts; docs/lib/url-query.md).

/** A URL in free text: `http://` or `https://` up to whitespace, a quote, `<`, `>` or a backquote. */
const candidatePattern = /https?:\/\/[^\s"'<>`]+/g;

/** What a sentence puts right after a URL, which a URL ending does not take: `.`, `,`, `:`, `;`,
 *  `!`, `?` and a closing `)`, `]` or `}`, as a link's end is found in prose. */
const trailingPunctuation = /[.,:;!?)\]}]+$/;

/** Each URL in `text` that has a query, with its parameters in sorted order and the URL marked
 *  `<url …>`, so where it ends is part of what compares: the WHATWG URL parser checks the URL, and
 *  URLSearchParams parses its query, sorts the parameters by name (a stable sort, so a repeated
 *  name keeps its values' order) and writes them out, each name and value decoded and encoded again,
 *  so two spellings of one value (`:` and `%3A`, `%20` and `+`, `a` and `a=`) compare equal.
 *  Everything else is kept byte for byte: the text around each URL, its scheme, host, path and
 *  fragment, a URL with no query, and a candidate the parser refuses. Two queries that name the same
 *  parameters with the same values in another order compare equal; a value that differs, even only
 *  by a trailing `.`, still differs. */
export function sortQueryParameters(text: string): string {
  return text.replace(candidatePattern, (match) => {
    const trailing = trailingPunctuation.exec(match)?.[0] ?? "";
    const candidate = match.slice(0, match.length - trailing.length);
    const question = candidate.indexOf("?");
    if (question < 0) return match;
    try {
      new URL(candidate);
    } catch {
      return match;
    }
    const hash = candidate.indexOf("#", question);
    const end = hash < 0 ? candidate.length : hash;
    const parameters = new URLSearchParams(candidate.slice(question + 1, end));
    parameters.sort();
    return `<url ${candidate.slice(0, question)}?${parameters.toString()}${candidate.slice(end)}>${trailing}`;
  });
}
