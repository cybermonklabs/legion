package docs

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAColdEditOfAHistoryAlreadyPastTheDecodeCapIsRefused(t *testing.T) {
	ops := []model.EditOp{{Op: "replace", Find: editBefore, With: editAfter}}
	agent := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	stored := func(more ...[]byte) (*Service, string) {
		t.Helper()
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		appendUpdates(t, NewPgVersioned(service.store), artifactID, append([][]byte{typedParagraph(t, editBefore)}, more...)...)
		return service, artifactID
	}
	service, artifactID := stored()
	if edit, err := joinedApplyOps(service, artifactID, ops, agent, nil); err != nil || !edit.Changed || edit.Applied != 1 {
		t.Fatalf("the edit of the paragraph alone: changed %t, applied %d, error %v; want one applied edit", edit.Changed, edit.Applied, err)
	}

	service, artifactID = stored(oversizedHistory(t)...)
	history := historyCountOf(t, service, artifactID)
	edit, err := joinedApplyOps(service, artifactID, ops, agent, nil)
	if !errors.Is(err, ErrDocumentUnloadable) || errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("a cold edit of a history already past the decode cap: changed %t, error %v; want ErrDocumentUnloadable and not ErrServiceUnavailable", edit.Changed, err)
	}
	if now := historyCountOf(t, service, artifactID); now != history {
		t.Fatalf("the refused edit left the stored history %+v, want it as it was, %+v", now, history)
	}
}
