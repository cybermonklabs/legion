# lib/url-query.ts

`sortQueryParameters(text)` puts each URL in `text` that has a query in one normal form, so two reads that name the same request compare equal whatever order its query's parameters come in.
`results-many-heads-answers.ts` applies it to every string of an answer and to every printed line before it compares a head read with its baseline.

```ts
import { sortQueryParameters } from "./lib/url-query";
sortQueryParameters("GET https://api.github.test/r/check-runs?filter=all&per_page=100&page=1: 500");
// "GET <url https://api.github.test/r/check-runs?filter=all&page=1&per_page=100>: 500"
```

A URL in free text starts at `http://` or `https://` and runs to whitespace, a quote, `<`, `>` or a backquote.
What a sentence puts right after a URL is the text's, not the URL's: a final `.`, `,`, `:`, `;`, `!`, `?` and a closing `)`, `]` or `}`.
The WHATWG URL parser checks what remains, `URLSearchParams` parses its query, sorts the parameters by name, a stable sort that keeps a repeated name's values in their order, and writes them out, and the URL is marked `<url …>`, so where it ends is part of what compares.
Writing them out decodes each name and value and encodes it again, so two spellings of one value compare equal: `:` and `%3A`, `%20` and `+`, `/` and `%2F`, `a` and `a=`.

Everything else stays byte for byte:

- the text around each URL;

- its scheme, host, path and fragment;

- a URL with no query, and a candidate the parser refuses.

Two queries with the same parameters and values in another order compare equal.
A value that differs still differs, even when the only difference is a trailing `.` (`?a=1&b=2.` against `?b=2.&a=1`, where the first `.` ends a sentence), and so does a repeated name whose values come in another order.

`url-query.test.ts` holds these cases, among them the three a hand-split query string got wrong: a trailing `]` or `!`, a `:` inside a value, and a value that ends in `.`.
