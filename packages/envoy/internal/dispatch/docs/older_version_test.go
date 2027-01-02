package docs

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func TestAnOlderVersionsTextComesBackByteForByte(t *testing.T) {
	t.Parallel()
	const (
		heading = "Title\n====="
		first   = "__Strong__ words"
		second  = "_Weak_ ones"
		list    = "* " + first + "\n* " + second
		callout = ":::callout{title=\"T\" kind=\"note\" #c1}\nInside.\n:::"
		table   = "|A|B|\n|---|:-:|\n|a|b|"
		older   = heading + "\n\n\n" + list + "\n\n" + callout + "\n" + table + "\n"
	)
	want := []string{heading, list, first, second, callout, "Inside.", table}
	service, artifactID := newTestService(t)
	renderer := 1
	stored := versions.Stored{Text: older, RendererVersion: &renderer}
	for name, read := range map[string]func() (string, []model.ArtifactBlock, error){
		"its blocks": func() (string, []model.ArtifactBlock, error) {
			return VersionRenderingBlocks(context.Background(), doctext.Go(), artifactID, stored)
		},
		"its text with its blocks": func() (string, []model.ArtifactBlock, error) {
			served, err := service.VersionAskedText(context.Background(), artifactID, stored, true, false)
			return served.Markdown, served.Blocks, err
		},
	} {
		markdown, blocks, err := read()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if markdown != older {
			t.Errorf("%s: the text comes back as %q, want it as the version stores it, %q", name, markdown, older)
			continue
		}
		var texts []string
		for _, block := range blocks {
			texts = append(texts, markdown[block.From:block.To])
		}
		if !reflect.DeepEqual(texts, want) {
			t.Errorf("%s: the blocks stand at %q, want %q", name, texts, want)
		}
	}

	service.settle = time.Hour
	seedServiceText(t, service, artifactID, older)
	settleCurrentGeneration(t, service, artifactID)
	settled, agent := latestVersionMarkdown(t, service, artifactID), model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for _, words := range [][2]string{{"Inside.", "Inside, edited."}, {"Inside, edited.", "Inside."}} {
		if err := joinedWrite(service, func(ctx context.Context) error {
			if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: words[0], With: words[1]}}, agent, nil); err != nil {
				return err
			}
			_, err := service.SnapshotVersion(ctx, artifactID, agent)
			return err
		}); err != nil {
			t.Fatalf("replace %q with %q: %v", words[0], words[1], err)
		}
		if edited := latestVersionMarkdown(t, service, artifactID); (edited == settled) != (words[1] == "Inside.") {
			t.Errorf("after the edit to %q the newest version holds %q, and the version before both edits %q", words[1], edited, settled)
		}
	}
}
