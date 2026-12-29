package docs

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSceneASettlementBesideTheOneItsTimerStarted(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		settle  func(*Service, string)
		settled bool
	}{
		{"the helper as it was", settleNow, false},
		{"the helper as it is", settleBesideItsTimer, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "")
			service := newSchemaRepairService(database)
			var armed atomic.Bool
			locked, release := make(chan struct{}), make(chan struct{})
			free := sync.OnceFunc(func() { close(release) })
			service.afterSettleLock = func(string) {
				if armed.CompareAndSwap(true, false) {
					close(locked)
					<-release
				}
			}
			testcleanup.Add(t, func() {
				free()
				drainToGiveUp(t, service)
				if err := service.Shutdown(context.Background()); err != nil {
					t.Errorf("shutdown: %v", err)
				}
			})
			seedServiceText(t, service, artifactID, "before\n")
			settleCurrentGeneration(t, service, artifactID)
			armed.Store(true)
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				ask := parsedBlock(t, ":::ask{#ask-options urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich month?\n\n- May\n:::\n")
				ask.Children[0].Children = nil
				tree.Children = append(tree.Children, ask)
				return tree
			})
			testwait.Receive(t, "the timer's settlement to hold the issue's lock", locked)
			time.AfterFunc(500*time.Millisecond, free)
			row.settle(service, artifactID)
			stored, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			t.Logf("SCENE: after %s, the text is %q", row.name, stored)
			if got := !strings.Contains(stored, `state="open"`); got != row.settled {
				t.Fatalf("settled = %t, want %t", got, row.settled)
			}
		})
	}
}
