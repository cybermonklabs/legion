package docs

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func largePlanMarkdown() string {
	sentence := "It says **this** first. " + strings.TrimSpace(strings.Repeat("The quick brown fox jumps over the lazy dog. ", 11))
	var markdown strings.Builder
	markdown.WriteString("# Plan\n\nEach edit replaces the one word Kestrel.\n\n")
	for section := 0; markdown.Len() < 1000<<10; section++ {
		fmt.Fprintf(&markdown, "## Section %[1]d\n\nParagraph %[1]d. %[2]s\n\n- item %[1]d one: %[2]s\n- item %[1]d two\n\n", section, sentence)
		fmt.Fprintf(&markdown, ":::plan_task{#t%[1]d}\nTask %[1]d. %[2]s\n:::\n\n", section, sentence)
		if section%10 == 0 {
			fmt.Fprintf(&markdown, ":::ask{#a%[1]d urgency=\"med\" multiple=\"false\"}\nQuestion %[1]d?\n\n- one: First.\n- two: Second.\n:::\n\n", section)
			fmt.Fprintf(&markdown, "| table %[1]d | b | c |\n| --- | --- | --- |\n| row %[1]d | b | c |\n| last %[1]d | b | c |\n\n", section)
		}
	}
	return markdown.String()
}

func BenchmarkE2xEdit(b *testing.B) {
	fixture := newLockHoldFixture(b, 4<<10, "agent-edit-rows")
	service := fixture.service
	artifactID := createIssueDocument(b, service.store, 2, "# Second")
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SeedText(ctx, artifactID, largePlanMarkdown(), model.Actor{Kind: "user", ID: "seed"})
		return err
	}); err != nil {
		b.Fatal(err)
	}
	if live := service.srv.GetDoc(artifactID); live != nil {
		evictRoomLoadRoom(b, service, artifactID)
	}
	word, next := "Kestrel", "Harrier"
	var took time.Duration
	edit := func() {
		ctx, err := loadEdit(context.Background(), service, artifactID)
		if err != nil {
			b.Fatal(err)
		}
		if err := joinedWriteContext(ctx, service, func(joined context.Context) error {
			started := time.Now()
			_, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: word, With: next}}, lockHoldAgent, nil)
			took += time.Since(started)
			return err
		}); err != nil {
			b.Fatal(err)
		}
		word, next = next, word
	}
	for range 3 {
		edit()
	}
	took = 0
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		edit()
	}
	b.ReportMetric(float64(took.Nanoseconds())/float64(b.N), "ns/apply")
}
