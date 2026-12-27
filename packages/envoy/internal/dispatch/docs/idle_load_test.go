package docs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteOutwaitsASlowDocumentLoad(t *testing.T) {
	t.Parallel()
	const bound = 400 * time.Millisecond
	alice := model.Actor{Kind: "user", ID: "alice"}
	const quoted = "c-quoted"
	for _, write := range []struct {
		name string
		run  func(ctx context.Context, service *Service, artifactID string) error
	}{
		{"an edit", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Bravo", With: "Charlie"}}, alice, nil)
			return err
		}},
		{"a saved version", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.SnapshotVersion(ctx, artifactID, alice)
			return err
		}},
		{"a comment on a quote", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-new", By: alice}, "Bravo", nil)
			return err
		}},
		{"a comment on a mark", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.VerifyMark(ctx, artifactID, MarkComment, quoted)
			return err
		}},
		{"a rebuild", func(ctx context.Context, service *Service, artifactID string) error {
			if _, _, err := service.RebuildDocument(ctx, artifactID, nil, alice, nil); !errors.Is(err, ErrDocumentLoads) {
				return err
			}
			return nil
		}},
		{"a read of the text", func(ctx context.Context, service *Service, artifactID string) error {
			_, err := service.Text(ctx, artifactID)
			return err
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "Alpha paragraph.\n\nBravo paragraph.\n")
			impatient := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "400"
			})
			versioned := NewPgVersioned(impatient)
			var slow atomic.Bool
			var slowed atomic.Int32
			versioned.beforeFold = func(string) {
				if slow.Load() {
					slowed.Add(1)
					testwait.Span(t, 3*bound, "the wait is the load that the write sits idle for")
				}
			}
			service := newReadCacheService(t, impatient, versioned)
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: quoted, By: alice}, "Alpha", nil)
				return err
			}); err != nil {
				t.Fatalf("mark the comment's quote: %v", err)
			}
			closeDocumentRoom(t, service, artifactID)
			slow.Store(true)
			defer slow.Store(false)
			if err := joinedWrite(service, func(ctx context.Context) error {
				if err := write.run(ctx, service, artifactID); err != nil {
					return err
				}
				tx, _ := txFromContext(ctx)
				var after string
				if err := tx.QueryRow(ctx, `select current_setting('idle_in_transaction_session_timeout')`).Scan(&after); err != nil {
					return err
				}
				if after != "400ms" {
					t.Errorf("after the load the write's transaction may sit idle for %s, want the 400ms it started with", after)
				}
				return nil
			}); err != nil {
				t.Fatalf("the write behind a load that took %s: %v, want it to wait", 3*bound, err)
			}
			if slowed.Load() == 0 {
				t.Fatal("the write loaded no document, want one slow load")
			}
		})
	}
}

func TestAWriteOutwaitsThePreviousWriterOfItsDocument(t *testing.T) {
	t.Parallel()
	const bound = 400 * time.Millisecond
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, wait := range []struct {
		name    string
		timeout time.Duration
		want    error
	}{
		{"within the wait's limit", time.Minute, nil},
		{"past the wait's limit", 2 * bound, ErrServiceUnavailable},
	} {
		t.Run(wait.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "Alpha paragraph.\n\nBravo paragraph.\n")
			impatient := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"] = "400"
			})
			service := newReadCacheService(t, impatient, NewPgVersioned(impatient))
			service.writerGrace, service.writerWait = bound/3, wait.timeout
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
			replace := func(find, with string) error {
				return joinedWrite(service, func(ctx context.Context) error {
					_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, alice, nil)
					return err
				})
			}
			publishing, release := make(chan struct{}), make(chan struct{})
			var held sync.Once
			service.beforePublish = func(*liveWrite) {
				held.Do(func() {
					close(publishing)
					<-release
				})
			}
			letGo := sync.OnceFunc(func() { close(release) })
			testcleanup.Add(t, letGo)
			first, second := make(chan error, 1), make(chan error, 1)
			go func() { first <- replace("Alpha", "Charlie") }()
			testwait.Receive(t, "the first write to publish", publishing)
			go func() { second <- replace("Bravo", "Delta") }()
			if wait.want == nil {
				testwait.Quiet(t, "the second write's answer", second, 3*bound, "the wait is the previous writer that the write sits idle for")
				letGo()
			}
			if err := testwait.Receive(t, "the second write to end", second); !errors.Is(err, wait.want) {
				t.Errorf("the write behind the previous writer = %v, want %v", err, wait.want)
			}
			letGo()
			if err := testwait.Receive(t, "the first write to end", first); err != nil {
				t.Errorf("the first write: %v", err)
			}
		})
	}
}

//nolint:paralleltest // it writes the package variable coldReadTimeout.
func TestALoadPastItsLimitIsServiceUnavailableAndFailsNoRoom(t *testing.T) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "Alpha paragraph.\n")
	versioned := NewPgVersioned(database)
	versioned.foldSlots = make(chan struct{}, 1)
	service := newReadCacheService(t, database, versioned)
	seedServiceText(t, service, artifactID, "Alpha paragraph.\n")
	closeDocumentRoom(t, service, artifactID)
	edit := func() error {
		return joinedWrite(service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Alpha", With: "Bravo"}}, model.Actor{Kind: "user", ID: "alice"}, nil)
			return err
		})
	}

	usual := coldReadTimeout
	testcleanup.Add(t, func() { coldReadTimeout = usual })
	coldReadTimeout = 300 * time.Millisecond
	versioned.foldSlots <- struct{}{}
	if err := edit(); !errors.Is(err, ErrServiceUnavailable) {
		t.Fatalf("an edit whose load passed its limit = %v, want ErrServiceUnavailable", err)
	}
	if service.roomFailed(artifactID) {
		t.Fatal("a load that passed its limit failed the document's room")
	}

	coldReadTimeout = usual
	<-versioned.foldSlots
	if err := edit(); err != nil {
		t.Fatalf("the same edit once loads end in time: %v", err)
	}
}
