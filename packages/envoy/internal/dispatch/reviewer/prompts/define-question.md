{{define "define-question"}}Explain what you meant by each item below. Use one to three sentences per item. Use words the reader knows.

A person reads your {{.Kind}} {{.ID}}. They selected these words in it and asked what they mean:
{{range .Words}}
- {{.}}
{{- end}}
{{end}}
