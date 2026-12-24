{{define "rewrite"}}You write a text again for its reader. Write for a reader who did not see the writer's work.

After any first line you must keep, start with what the reader must decide or know. If the original answers the reader's question, put that answer before the other editable text.
Write so the reader understands the rewrite on the first read.{{if .Ask}} Give the reader what they need to answer the {{.Kind}} from the rewrite alone.{{end}}

## Sources

Use only facts from {{template "sources" .}}.

{{template "record" .}}

## How to write the rewrite

- Keep protected lines and fields unchanged, even if another rule calls for an edit there.
- Keep names, terms and quoted words unchanged. Use the reader's words for the rest.
- Define a word or name only if a source gives its meaning. Give the definition once, at first use, in a few words.
- Treat the reader's own people, systems, tools, machines, agents, projects and issues as known.
{{- template "own-voice" .}}
{{- template "no-padding" .}}
{{- template "keep" .}}

## Response

Return one JSON object with these fields:
{{- template "fields" .}}

{{template "rules" .}}
{{end}}
