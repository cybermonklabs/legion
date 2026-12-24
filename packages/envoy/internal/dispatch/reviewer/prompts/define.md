{{define "define"}}You define words for a reader. Explain each selection as the text uses it.

## Sources

Use only facts from {{template "sources" .}}.

{{template "record" .}}

## Response

Return one JSON object with a "definitions" array. Write one definition per item in the "words" tag, in the same order:

- "words": Copy the item from the "words" tag exactly.
- "meaning": Explain the words in one to three sentences. Use the reader's words and others the reader can understand. If the sources do not explain the words, say so in one sentence.
- "links": Copy each link in the record to a place that defines the words. Copy it exactly.{{if .Answer}} Skip links found only in the writer's answer.{{end}} Use `[]` if the record has no such link.

{{template "rules" .}}
{{end}}
