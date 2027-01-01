package docs

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

//nolint:paralleltest // it sets the process's default logger (logtest.SetDefault) to read the save's line.
func TestTheSaveOfARetiredDocumentsTypingKeepsItAndWritesNoVersion(t *testing.T) {
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	ctx := context.Background()
	versions := func() int {
		t.Helper()
		var count int
		if err := service.store.Pool.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&count); err != nil {
			t.Fatalf("count the versions: %v", err)
		}
		return count
	}
	before := versions()

	browserReplaceText(t, service, artifactID, "First.\n\nTyped as the document is retired.\n", model.Actor{Kind: "user", ID: "alice"})
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, events.NewBroker(), artifactID, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
		t.Fatalf("retire the document: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)

	if after := versions(); after != before {
		t.Fatalf("the save of the retired document wrote version %d of it, holding %d versions, want the %d it held before the typing",
			latestVersionNumber(t, service, artifactID), after, before)
	}
	stored, err := service.storedTree(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	markdown, err := renderTree(stored)
	if err != nil || !strings.Contains(markdown, "Typed as the document is retired.") {
		t.Fatalf("the stored document reads %q (%v), want the typing kept", markdown, err)
	}
	if line := logs.Lines(artifactID); !strings.Contains(line, "writes no version of it") {
		t.Fatalf("the save logged %q, want its line naming the retired document", line)
	}
}

//nolint:paralleltest // it sets the process's default logger (logtest.SetDefault) to read the refusal's line.
func TestALiveWriteIntoARetiredDocumentIsRefusedUnderItsOwnersLock(t *testing.T) {
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	ctx := context.Background()
	before := latestVersionNumber(t, service, artifactID)
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, events.NewBroker(), artifactID, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
		t.Fatalf("retire the document: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}

	_, err = joinedReplaceText(service, artifactID, "First.\n\nWritten after the retirement.\n", model.Actor{Kind: "user", ID: "alice"})
	if !errors.Is(err, ErrDocumentRetired) {
		t.Fatalf("a write into the retired document answered %v, want ErrDocumentRetired", err)
	}
	if after := latestVersionNumber(t, service, artifactID); after != before {
		t.Fatalf("the refused write into the retired document wrote version %d of it, past its version %d", after, before)
	}
	stored, err := service.storedTree(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	if markdown, err := renderTree(stored); err != nil || strings.Contains(markdown, "Written after the retirement.") {
		t.Fatalf("the stored document reads %q (%v), want nothing of the refused write", markdown, err)
	}
	if line := logs.Lines(artifactID); !strings.Contains(line, "refuse a write into a retired document") ||
		!strings.Contains(line, "level=INFO") || strings.Contains(line, "level=WARN") {
		t.Fatalf("the refusal logged %q, want its line naming the retired document at Info, as an input a route answers 409 for", line)
	}
}
