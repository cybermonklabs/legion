package corecmd

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/clikit"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	wirelegion "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatchcli"
)

func readHandoff(ctx context.Context, x dispatchcli.Exec, target readTarget, options readOptions) error {
	if options.asOf != "" || options.blocks || options.direction != "" {
		return clikit.Usage("A handoff takes a version in REF and an optional --output FILE.")
	}
	query := wirelegion.IssueHandoffsV2Query[string]{Phase: target.slug, Sort: "-version", Include: []string{"body"}, PageQuery: dispatchwire.PageQuery{Limit: 1}}
	if target.version > 0 {
		query.Sort = "version"
		query.Offset = target.version - 1
	}
	var page dispatchwire.Page[wirelegion.HandoffV2[issues.Actor, json.RawMessage]]
	if _, err := x.Step(ctx, "list-issue-handoff", dispatchcli.StepInput{Path: map[string]string{"key": target.owner}, Query: wirelegion.HandoffQueryValues(query)}, &page); err != nil {
		return err
	}
	if len(page.Items) != 1 || target.version > 0 && page.Items[0].Version != target.version {
		return readFailure("HANDOFF_NOT_FOUND", "No handoff matches this issue, phase and version.")
	}
	record := page.Items[0]
	if record.Body == nil {
		return readFailure("HANDOFF_BODY_MISSING", "Dispatch did not return the handoff body.")
	}
	parent := "dispatch://" + target.owner
	node := readNode{Kind: "handoff", Ref: fmt.Sprintf("%s/handoff/%s@v%d", parent, target.slug, record.Version), Parent: parent, MadeBy: record.Author.ID, ChangedBy: []string{record.Author.ID}}
	if !record.CreatedAt.IsZero() {
		node.MadeAt = &record.CreatedAt
		node.ChangedAt = &record.CreatedAt
	}
	out := documentReadOutput{Node: node, Handoff: record.Body, Versions: page.Total, Version: &record.Version, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(*record.Body)))}
	content := *record.Body
	if options.output == "-" {
		return printReadContent(x, []byte(content))
	}
	if options.output != "" {
		if err := saveReadOutput(options.output, []byte(content)); err != nil {
			return err
		}
		content = ""
	}
	var text strings.Builder
	if content != "" {
		text.WriteString(content)
		if !strings.HasSuffix(content, "\n") {
			text.WriteByte('\n')
		}
		text.WriteByte('\n')
	}
	text.WriteString(formatDocumentLines(out, false, false))
	return printReadDocument(x, out, text.String())
}
