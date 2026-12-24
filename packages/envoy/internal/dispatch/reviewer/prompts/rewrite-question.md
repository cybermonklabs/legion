{{define "rewrite-question"}}Tell Dispatch what the reader needs to {{if .Ask}}answer{{else}}understand{{end}} your {{.Kind}} {{.ID}} without seeing your conversation. Dispatch rewrites from its record and may also use your reply.
{{- if .Ask}}

{{template "ask-parts" true}}
{{- end}}

Give only facts you know. Use words the reader knows or explain unfamiliar words and names. Reply with the facts instead of editing the {{.Kind}}.

Original {{.Kind}}:

{{.Text}}
{{end}}
