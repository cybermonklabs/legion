package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestABlockThatComesBackWithOtherWordsIsOpenAndReworded(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	const paragraph = "Context\n"
	asking := func(words string) string {
		return paragraph + "\n:::ask{#moved urgency=\"med\" multiple=\"false\"}\n" + words + "\n:::\n"
	}
	rewrite := func(markdown string) {
		t.Helper()
		editLiveTree(t, service, artifactID, func(*pmdoc.Node) *pmdoc.Node {
			tree, err := pmdoc.Parse(markdown)
			if err != nil {
				t.Fatalf("parse %q: %v", markdown, err)
			}
			return tree
		})
		settleCurrentGeneration(t, service, artifactID)
	}
	holds := func(stage, want string) {
		t.Helper()
		var held string
		if err := service.store.Pool.QueryRow(context.Background(), `
			select count(*) over () || ' ' || a.state || ' ' || coalesce(v.resolution->>'kind', 'no resolution') || ': ' || a.question
			from asks a join ask_answers v on v.ask_id = a.id where a.block_artifact_id = $1 and a.block_id = 'moved'
		`, artifactID).Scan(&held); err != nil {
			t.Fatalf("%s: read the question of the block: %v", stage, err)
		}
		if held != want {
			t.Errorf("%s the question is %q, want %q", stage, held, want)
		}
	}
	seedServiceText(t, service, artifactID, asking("Which region?"))
	settleCurrentGeneration(t, service, artifactID)
	holds("when its block is written", "1 open no resolution: Which region?")
	rewrite(paragraph)
	holds("when its block has left", "1 resolved retracted: Which region?")
	rewrite(asking("Which zone?"))
	holds("when its block is back with other words", "1 open no resolution: Which zone?")
}
