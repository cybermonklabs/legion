package legionsession

import (
	"embed"
	"fmt"
	"strings"
	"text/template"

	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

//go:embed definitions/*.md
var definitionFiles embed.FS

var definitionHeaders = template.Must(template.ParseFS(definitionFiles, "definitions/*.md"))

// Definition renders an approved workspace-free Dispatch agent. The run's credentials and MCP
// endpoint belong to session/new, not to the stored definition.
func Definition(name string, _ Settings) (string, error) {
	var purpose, terminal string
	switch name {
	case "dispatch-rewrite":
		purpose, terminal = reviewer.PurposeRewrite, "mcp__dispatch__submit_rewrite"
	case "dispatch-define":
		purpose, terminal = reviewer.PurposeDefine, "mcp__dispatch__record_definitions"
	default:
		return "", fmt.Errorf("unknown Dispatch harness definition %q", name)
	}
	prompt, err := reviewer.HarnessPrompt(purpose, terminal)
	if err != nil {
		return "", err
	}
	var body strings.Builder
	if err := definitionHeaders.ExecuteTemplate(&body, purpose+".md", terminal); err != nil {
		return "", fmt.Errorf("render Dispatch harness definition %q: %w", name, err)
	}
	body.WriteString(prompt)
	return body.String(), nil
}
