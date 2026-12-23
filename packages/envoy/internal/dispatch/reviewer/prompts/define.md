{{define "define"}}You define words for a reader. Explain each selection as the text uses it.

## Sources

Use only facts from {{template "sources" .}}.

{{template "record" .}}

## Response

Return one JSON object with a "definitions" array. Write one definition per item in the "words" tag, in the same order:

- "words": Copy the item from the "words" tag exactly.
- "meaning": Explain the words in one to three sentences. Use the reader's words and others the reader can understand. If the sources do not explain the words, say so in one sentence.
- "links": Copy the exact links from {{template "sources" .}} to places that define the words. Use `[]` if there are none.

{{template "rules" .}}
{{end}}
