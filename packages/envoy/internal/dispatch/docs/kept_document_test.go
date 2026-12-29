//go:build testhooks

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAPersonsEditDoesNotKeepItsDocumentOpen(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	for name, write := range map[string]struct {
		run   func(t *testing.T, service *Service, artifactID string)
		keeps bool
	}{
		"a person's edit": {run: func(t *testing.T, service *Service, artifactID string) {
			t.Helper()
			appendAs(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
		}},
		"an agent's comment": {run: func(t *testing.T, service *Service, artifactID string) {
			t.Helper()
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: uuid.NewString(), By: agent}, "cap probe", nil)
				return err
			}); err != nil {
				t.Fatalf("comment on the document: %v", err)
			}
		}},
		"an agent's edit": {keeps: true, run: func(t *testing.T, service *Service, artifactID string) {
			t.Helper()
			appendAs(t, service, artifactID, agent)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			id := createDocuments(t, database, 1)[0]
			service, idle := newIdleClockService(t, database)
			openByRead(t, service, id)
			head := storedHead(t, database, id)
			write.run(t, service, id)
			if after := storedHead(t, database, id); after == head {
				t.Fatalf("the write stored nothing after version %d, so nothing here is tested", head)
			}
			idle.Advance(90 * time.Second)
			if !write.keeps {
				requireClosed(t, service, id, "90 s after the write")
				return
			}
			requireOpen(t, service, id, "90 s after the write")
			idle.Advance(27 * time.Minute)
			requireOpen(t, service, id, "28.5 minutes after the write")
			idle.Advance(2 * time.Minute)
			requireClosed(t, service, id, "30.5 minutes after the write")
		})
	}
}
