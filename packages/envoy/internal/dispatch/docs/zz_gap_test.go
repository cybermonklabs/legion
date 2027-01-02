//go:build testhooks && !race

package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestZZCommitTime measures the time that no check covers: from the last check before the COMMIT to the moment when
// the edit stands in the open document.
func TestZZCommitTime(t *testing.T) {
	for _, size := range []int{100 << 10, 1 << 20} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			service, _, _, id := newPreloadService(t, proseMarkdown(t, size))
			service.srv.RoomIdleTimeout = heldRoomIdleTimeout
			_ = newRoomPeer(t, service, id, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
			live := service.srv.GetDoc(id)
			if live == nil {
				t.Fatal("the document is closed")
			}
			for _, setting := range []string{"fsync", "synchronous_commit", "full_page_writes"} {
				var value string
				if err := service.store.Pool.QueryRow(context.Background(), "select current_setting($1)", setting).Scan(&value); err != nil {
					t.Fatal(err)
				}
				fmt.Printf("TIME | database: %s %s\n", setting, value)
			}
			for n := 1; n <= 16; n++ {
				loaded, err := loadEdit(context.Background(), service, id)
				if err != nil {
					t.Fatal(err)
				}
				began := time.Now()
				var read, versioned, checked, committed, shown time.Time
				service.afterForkRead = func(string) {
					if read.IsZero() {
						read = time.Now()
					}
				}
				service.beforePublish = func(*liveWrite) { committed = time.Now() }
				stop := live.OnUpdate(func([]byte, any) {
					if shown.IsZero() {
						shown = time.Now()
					}
				})
				tx, err := service.store.Pool.Begin(loaded)
				if err != nil {
					t.Fatal(err)
				}
				joined, ledger := service.Join(loaded, tx)
				phrase := fmt.Sprintf("Paragraph %d holds", 5+n*3)
				end := func(err error) {
					ledger.Discard()
					_ = tx.Rollback(context.Background())
					t.Fatal(err)
				}
				if _, err := service.ApplyOps(joined, id, []model.EditOp{{Op: "replace", Find: phrase, With: phrase + " again"}}, preloadedAgent, nil); err != nil {
					end(err)
				}
				if _, err := service.SnapshotVersion(joined, id, preloadedAgent); err != nil {
					end(err)
				}
				versioned = time.Now()
				if err := ledger.Commit(store.WithCommitCheck(loaded, func() error { checked = time.Now(); return nil })); err != nil {
					end(err)
				}
				stop()
				ledger.Discard()
				_ = tx.Rollback(context.Background())
				service.afterForkRead, service.beforePublish = nil, nil
				ms := func(from, to time.Time) float64 { return float64(to.Sub(from).Microseconds()) / 1000 }
				fmt.Printf("TIME | %7d bytes | #%d | begin to read %.2f ms | read to version %.2f | version to last check %.2f | last check to committed %.2f | committed to shown %.2f\n",
					size, n, ms(began, read), ms(read, versioned), ms(versioned, checked), ms(checked, committed), ms(committed, shown))
			}
		})
	}
}
