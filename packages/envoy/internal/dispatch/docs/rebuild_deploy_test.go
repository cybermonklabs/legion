package docs

import (
	"context"
	"errors"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestARebuildIsRefusedBesideAProcessOfAnotherBuild(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		join        func(*testing.T, *Service) func()
		cause, next string
	}{
		{"a process of another build", func(t *testing.T, service *Service) func() {
			return registerProcess(t, service.store, service.buildCommit+"-next")
		}, roomOtherBuild, "Ask again after the deploy, in a few minutes"},
		{"a process that does not answer, beside a process of another build", func(t *testing.T, service *Service) func() {
			deregister, disconnect := registerProcess(t, service.store, service.buildCommit+"-next"), silentMember(t, service)
			return func() { deregister(); disconnect() }
		}, roomUnanswered, "Ask again after the deploy, in a few minutes"},
		{"a process that does not answer", silentMember, roomUnanswered, "Stop. Ask a person whether to rebuild the document after two minutes"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "Saved.\n")
			service := newTestServiceOn(t, database)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Saved.\n")
			if err := service.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("close the document's room: %v", err)
			}
			corruptStoredHistory(t, database, artifactID)
			history, saved := historyCountOf(t, service, artifactID), savedVersionsOf(t, service, artifactID)
			leave := test.join(t, service)

			_, _, err := rebuildDocument(t, service, artifactID, nil)
			if !errors.Is(err, ErrDocumentLive) || !strings.Contains(err.Error(), test.cause) || !strings.Contains(err.Error(), test.next) {
				t.Fatalf("the rebuild answered %v, want ErrDocumentLive, %q and %q", err, test.cause, test.next)
			}
			if after := historyCountOf(t, service, artifactID); after != history {
				t.Fatalf("the refused rebuild left the history %+v, want %+v", after, history)
			}
			if after := savedVersionsOf(t, service, artifactID); !maps.Equal(after, saved) {
				t.Fatalf("the refused rebuild left the versions %v, want %v", after, saved)
			}
			if retired, err := readRetiredClients(context.Background(), database.Pool, artifactID); err != nil || len(retired) != 0 {
				t.Fatalf("the refused rebuild recorded the old clients %v (%v), want none", retired, err)
			}

			leave()
			if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
				t.Fatalf("rebuild once that process left: %v", err)
			}
			if text, err := service.Text(context.Background(), artifactID); err != nil || text != "Saved.\n" {
				t.Fatalf("the rebuilt document reads %q (%v), want its saved version", text, err)
			}
		})
	}
}

func TestARebuildIsRefusedWhereAProcessOfAnotherBuildStartsWhileItReads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "One.\n")
	first, second, _ := sourceUpdates(t)
	appendUpdates(t, NewPgVersioned(database), artifactID, first, second)
	service, held, _ := newUnloadableService(t, database)
	held.broken.Store(true)
	held.afterSourceRead = func() { registerProcess(t, database, service.buildCommit+"-next") }
	history := historyCountOf(t, service, artifactID)

	_, _, err := rebuildDocument(t, service, artifactID, nil)
	if !errors.Is(err, ErrDocumentLive) || !strings.Contains(err.Error(), roomOtherBuild) || !strings.Contains(err.Error(), "Ask again after the deploy, in a few minutes") {
		t.Fatalf("the rebuild answered %v, want ErrDocumentLive, because a process of another build started meanwhile", err)
	}
	if after := historyCountOf(t, service, artifactID); after != history {
		t.Fatalf("the refused rebuild left the history %+v, want %+v", after, history)
	}
}
