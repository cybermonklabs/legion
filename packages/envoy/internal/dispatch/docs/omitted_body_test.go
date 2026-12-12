package docs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// omittedBodyService keeps the version's metadata but removes its body. The warm case first
// opens the recorded empty document, so a resident room cannot conceal the later absence.
// These SQL fixtures exercise reads, not an import protocol.
func omittedBodyService(t *testing.T, warm bool) (*Service, string, string) {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	service, server := newTestServiceInstance(t, database)
	if warm {
		admitSocket(t, server.URL, artifactID, "the recorded empty document before its body is omitted")
	}
	if stamp := readStamp(t, NewPgVersioned(database), artifactID); stamp.Version != 0 {
		t.Fatalf("the fixture has durable document state %+v, want only version metadata", stamp)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update artifact_versions set markdown = null, content = null, sha256 = null
		where artifact_id = $1
	`, artifactID); err != nil {
		t.Fatalf("omit the version's body: %v", err)
	}
	return service, artifactID, server.URL
}

func TestOmittedBodyColdAndResidentReaders(t *testing.T) {
	t.Parallel()
	for _, warm := range []bool{false, true} {
		name := "cold"
		if warm {
			name = "resident"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, _ := omittedBodyService(t, warm)
			ctx := t.Context()
			for _, read := range []struct {
				name string
				call func() error
			}{
				{"text", func() error { _, err := service.Text(ctx, artifactID); return err }},
				{"text and token", func() error { _, _, err := service.TextWithToken(ctx, artifactID); return err }},
				{"text and blocks", func() error { _, _, err := service.TextWithBlocks(ctx, artifactID); return err }},
				{"text token and blocks", func() error { _, _, _, err := service.TextWithTokenAndBlocks(ctx, artifactID); return err }},
				{"blocks", func() error { _, err := service.Blocks(ctx, artifactID); return err }},
				{"block path", func() error { _, err := service.BlockPath(ctx, artifactID, "absent"); return err }},
				{"asked text", func() error { _, err := service.TextWithAsks(ctx, artifactID, false); return err }},
				{"asked text and blocks", func() error { _, err := service.TextWithAsks(ctx, artifactID, true); return err }},
				{"kept text", func() error { _, err := service.KeptText(ctx, artifactID, false); return err }},
				{"kept text and blocks", func() error { _, err := service.KeptText(ctx, artifactID, true); return err }},
			} {
				err := read.call()
				var absent *DocumentBodyAbsentError
				if !errors.Is(err, ErrDocumentBodyAbsent) || !errors.As(err, &absent) {
					t.Errorf("%s: %v, want the absent-body refusal, never empty success or target-not-found", read.name, err)
					continue
				}
				if absent.ArtifactID != artifactID || absent.Version != 1 || errors.Is(err, ErrServiceUnavailable) || errors.Is(err, ErrDocumentUnloadable) {
					t.Errorf("%s: %+v, want the absent body of %s version 1, not a failed service or corrupt history", read.name, err, artifactID)
				}
			}
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			if _, err := service.Text(cancelled, artifactID); !errors.Is(err, context.Canceled) {
				t.Errorf("cancelled read: %v, want context.Canceled", err)
			}
		})
	}
}

func TestOmittedBodySocketRefusedBeforeSync(t *testing.T) {
	t.Parallel()
	for _, warm := range []bool{false, true} {
		name := "cold"
		if warm {
			name = "resident"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID, serverURL := omittedBodyService(t, warm)
			before := registeredConnections(service)
			connection, response, err := documentDialer(t).Dial(socketURL(serverURL, artifactID), http.Header{"X-Dispatch-User": []string{"alice"}})
			if connection != nil {
				_ = connection.Close()
				t.Fatal("the omitted document upgraded a socket that could synchronize an empty editor")
			}
			if !errors.Is(err, gws.ErrBadHandshake) || response == nil {
				t.Fatalf("open the omitted document: response=%v err=%v, want refusal before upgrade", response, err)
			}
			defer response.Body.Close()
			body, readErr := io.ReadAll(response.Body)
			if readErr != nil || response.StatusCode != http.StatusConflict || !strings.Contains(string(body), "DOCUMENT_BODY_ABSENT") ||
				!strings.Contains(string(body), "body is absent") || !strings.Contains(string(body), artifactID) {
				t.Fatalf("open the omitted document: %d %q (%v), want 409 naming the absent body", response.StatusCode, body, readErr)
			}
			if after := registeredConnections(service); after != before {
				t.Errorf("the refused socket left %d connections, want the original %d", after, before)
			}
			if !warm && service.srv.GetDoc(artifactID) != nil {
				t.Error("the refused cold socket loaded an empty room")
			}
		})
	}
}

func TestOmittedBodyDoesNotRejectRecordedEmptyOrMissingMetadata(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		write string
	}{
		{name: "recorded empty Markdown"},
		{name: "present empty bytes", write: `update artifact_versions set markdown = null, content = ''::bytea where artifact_id = $1`},
		{name: "an object-backed file version", write: `update artifact_versions set markdown = null, sha256 = repeat('0', 64) where artifact_id = $1`},
		{name: "no version metadata", write: `delete from artifact_versions where artifact_id = $1`},
		{name: "no artifact metadata"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "")
			service := newReadCacheService(t, database, NewPgVersioned(database))
			if row.write != "" {
				if _, err := database.Pool.Exec(t.Context(), row.write, artifactID); err != nil {
					t.Fatalf("seed %s: %v", row.name, err)
				}
			}
			if row.name == "no artifact metadata" {
				artifactID = "00000000-0000-0000-0000-000000000000"
			}
			if text, err := service.Text(t.Context(), artifactID); err != nil || text != "" {
				t.Errorf("read %s: %q (%v), want the existing empty no-state answer", row.name, text, err)
			}
			if _, err := service.BlockPath(t.Context(), artifactID, "absent"); !errors.Is(err, pmdoc.ErrTargetNotFound) {
				t.Errorf("block path of %s: %v, want target-not-found", row.name, err)
			}
		})
	}
}

func TestOmittedBodyLatestVersionDoesNotUseEarlierEmptyBody(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	service := newReadCacheService(t, database, NewPgVersioned(database))
	if _, err := database.Pool.Exec(t.Context(), `insert into artifact_versions (artifact_id, number) values ($1, 2)`, artifactID); err != nil {
		t.Fatalf("record the latest version without its body: %v", err)
	}
	_, err := service.Text(t.Context(), artifactID)
	var absent *DocumentBodyAbsentError
	if !errors.As(err, &absent) || absent.Version != 2 {
		t.Fatalf("read beside an earlier recorded empty body: %v, want the absent body of version 2", err)
	}
}

type omittedBodyDeleteStore struct {
	*PgVersioned
}

func (s omittedBodyDeleteStore) LoadDocument(ctx context.Context, artifactID string) (LoadedDocument, error) {
	if err := s.Delete(ctx, artifactID); err != nil {
		return LoadedDocument{}, err
	}
	return s.PgVersioned.LoadDocument(ctx, artifactID)
}

func TestOmittedBodyColdReadAfterConcurrentStateDeletion(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	versioned := NewPgVersioned(database)
	appendUpdates(t, versioned, artifactID, newProofHistory(t, 101).write("Before the state was removed.\n"))
	if _, err := database.Pool.Exec(t.Context(), `update artifact_versions set markdown = null where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("omit the saved version's body: %v", err)
	}
	service := newReadCacheService(t, database, omittedBodyDeleteStore{PgVersioned: versioned})
	if _, err := service.Text(t.Context(), artifactID); !errors.Is(err, ErrDocumentBodyAbsent) {
		t.Fatalf("read whose stamp had state but whose fold has none: %v, want the absent-body refusal", err)
	}
}

// Each pass has already read a typed absence when its own backend queues on the owner lock.
// A body committed before that lock is granted must leave the historical projections untouched
// and the pass owed for a new read. Empty Markdown and bytes are bodies too, as is a file hash.
// Control: remove the locked absenceChanged check from windowDocument or indexOwedDocument.
func TestOmittedBodyIndexAndWindowsLeaveWorkOwedWhenABodyAppears(t *testing.T) {
	t.Parallel()
	for _, pass := range []string{"index", "windows"} {
		for _, body := range []struct {
			name, write string
			// owesIndex: the write inserts a Markdown version, which fires
			// artifact_versions_block_index_owed (migration 0122) and nulls the index stamp.
			owesIndex bool
		}{
			{"Markdown", `update artifact_versions set markdown = 'The current body.' where artifact_id = $1 and number = 8`, false},
			{"empty Markdown", `update artifact_versions set markdown = '' where artifact_id = $1 and number = 8`, false},
			{"empty bytes", `update artifact_versions set content = ''::bytea where artifact_id = $1 and number = 8`, false},
			{"file hash", `update artifact_versions set sha256 = repeat('0', 64) where artifact_id = $1 and number = 8`, false},
			{"a newer version", `insert into artifact_versions (artifact_id, number, markdown) values ($1, 9, 'The newer body.')`, true},
		} {
			t.Run(pass+"/"+body.name, func(t *testing.T) {
				database := storetest.Open(t)
				ctx := t.Context()
				document := createDocument(t, database, "The historical paragraph cites dispatch://DOC-1.\n")
				if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number) values ($1, 8)`, document); err != nil {
					t.Fatalf("record the absent latest body: %v", err)
				}
				writer := newReadCacheService(t, database, NewPgVersioned(database))
				if indexed, _, err := writer.indexOwedDocument(ctx, owedDocument{id: document, version: 1}, nil); err != nil || !indexed {
					t.Fatalf("index the historical baseline: indexed=%t (%v)", indexed, err)
				}
				if windowed, err := writer.windowDocument(ctx, document); err != nil || !windowed {
					t.Fatalf("window the historical baseline: windowed=%t (%v)", windowed, err)
				}
				if pass == "index" {
					if err := oweDocumentIndex(ctx, database.Pool, document, writer.markingRule); err != nil {
						t.Fatal(err)
					}
				} else if _, err := database.Pool.Exec(ctx, `update document_block_versions set windows_owed_at = now() where artifact_id = $1`, document); err != nil {
					t.Fatalf("owe the historical windows again: %v", err)
				}
				before := indexHeldOf(t, database, document)
				if pass == "windows" && (before.at == nil || *before.at != 1) {
					t.Fatalf("the windows baseline's index stands at %v, want version 1", derefOrNil(before.at))
				}
				covers := windowsOf(t, database, refs.DocumentWindowKind, document)
				texts := windowTextsOf(t, database, refs.DocumentWindowKind, document)
				call := storetest.SingleConnection(t, database)
				reader := newReadCacheService(t, call, NewPgVersioned(call))
				var pid uint32
				if err := call.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
					t.Fatal(err)
				}
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(ctx)
				if _, _, err := lockArtifactOwner(ctx, holder, document); err != nil {
					t.Fatal(err)
				}
				type result struct {
					wrote, ahead bool
					err          error
				}
				done := make(chan result, 1)
				go func() {
					var got result
					if pass == "index" {
						got.wrote, got.ahead, got.err = reader.indexOwedDocument(ctx, owedDocument{id: document, version: 1}, nil)
					} else {
						got.wrote, got.err = reader.windowDocument(ctx, document)
					}
					done <- got
				}()
				if got, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
					t.Fatalf("the %s pass returned %+v before its absent read reached the owner lock", pass, got)
				}
				if running := statementOf(t, database, pid); !strings.Contains(running, "as owner_lock") {
					t.Fatalf("the %s pass waits at %q, want the owner lock after its unlocked read", pass, running)
				}
				if _, err := holder.Exec(ctx, body.write, document); err != nil {
					t.Fatalf("store %s while the pass waits: %v", body.name, err)
				}
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if got := testwait.Receive(t, "the absent-body pass after the body appears", done); got.err != nil || got.wrote || got.ahead {
					t.Fatalf("the %s pass returned %+v, want no write, no live-ahead memo and no error", pass, got)
				}
				assertSameIndex(t, before, indexHeldOf(t, database, document), pass, "the historical document's")
				wantAt := before.at
				if body.owesIndex {
					wantAt = nil
				}
				if at := blockIndexAt(t, database, document); !reflect.DeepEqual(at, wantAt) {
					t.Errorf("after the skipped %s pass the index stands at %v, want %v", pass, derefOrNil(at), derefOrNil(wantAt))
				}
				if after := windowsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(after, covers) {
					t.Errorf("the %s pass changed historical window coverage from %+v to %+v", pass, covers, after)
				}
				if after := windowTextsOf(t, database, refs.DocumentWindowKind, document); !reflect.DeepEqual(after, texts) {
					t.Errorf("the %s pass changed historical window text from %+v to %+v", pass, texts, after)
				}
				if pass == "index" {
					if at := blockIndexAt(t, database, document); at != nil {
						t.Errorf("the skipped index stands at %d, want still owed", *at)
					}
				} else {
					var owed bool
					if err := database.Pool.QueryRow(ctx, `select windows_owed_at is not null from document_block_versions where artifact_id = $1`, document).Scan(&owed); err != nil || !owed {
						t.Errorf("the skipped windows are owed=%t (%v), want true", owed, err)
					}
				}
			})
		}
	}
}

// An absent-body observation is not authority to erase excerpts once that body appears. The
// same-version cases retain the owed rows and freshness; a newer version is skipped. Every body
// availability check reads only NULL tests, including empty-body and object-backed boundaries.
// Control: remove recordReconciledExcerpts' stillAbsent check (the same-version owed cut is erased and stamped current).
func TestOmittedBodyExcerptReconciliationRechecksTheListedAbsence(t *testing.T) {
	t.Parallel()
	for _, body := range []struct {
		name, write string
	}{
		{"Markdown", `update artifact_versions set markdown = 'The current body.' where artifact_id = $1 and number = 8`},
		{"empty Markdown", `update artifact_versions set markdown = '' where artifact_id = $1 and number = 8`},
		{"empty bytes", `update artifact_versions set content = ''::bytea where artifact_id = $1 and number = 8`},
		{"file hash", `update artifact_versions set sha256 = repeat('0', 64) where artifact_id = $1 and number = 8`},
		{"a newer version", `insert into artifact_versions (artifact_id, number, markdown) values ($1, 9, 'The newer body.')`},
	} {
		t.Run(body.name, func(t *testing.T) {
			database := storetest.Open(t)
			ctx := t.Context()
			document := createDocument(t, database, "The historical body.\n")
			if _, err := database.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number) values ($1, 8)`, document); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `
				insert into refs (from_kind, from_id, to_kind, to_id, excerpt_block_id, excerpt_text)
				values ('artifact', $1, 'issue', 'DOC-1', 'historical', 'The historical cut.')
			`, document); err != nil {
				t.Fatal(err)
			}
			service := newReadCacheService(t, database, NewPgVersioned(database))
			before := heldCuts(t, database, document)
			var changed bool
			service.afterExcerptRead = func(id string) {
				if id != document {
					t.Fatalf("read unexpected document %s", id)
				}
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				if _, _, err := lockArtifactOwner(ctx, tx, document); err != nil {
					t.Fatal(err)
				}
				if _, err := tx.Exec(ctx, body.write, document); err != nil {
					t.Fatalf("store %s after the absent read: %v", body.name, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				changed = true
			}
			count, full, err := service.ReconcileReferenceExcerpts(ctx)
			if err != nil || full || count != 0 || !changed {
				t.Fatalf("reconcile across %s appearing=(%d, %t, %v), raced=%t, want no recorded absence", body.name, count, full, err, changed)
			}
			if after := heldCuts(t, database, document); !reflect.DeepEqual(after, before) {
				t.Errorf("the absent-body record changed owed excerpts from %+v to %+v", before, after)
			}
			if freshness := excerptFreshnessOf(t, database, document); freshness != nil {
				t.Errorf("the absent-body record advanced freshness to %d after the body appeared", *freshness)
			}
		})
	}
}

// No historical Markdown is required to recognize current excerpt absence. This uses the same
// no-body fixture as the ordinary readers, and never creates blocks or a replacement version.
// Control: remove reconcileReferenceExcerpts' typed-absence arm (the document is deferred).
func TestOmittedBodyWithoutStoredMarkdownRecordsKnownExcerptAbsence(t *testing.T) {
	t.Parallel()
	service, document, _ := omittedBodyService(t, false)
	database := service.store
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'DOC-1')
	`, document); err != nil {
		t.Fatal(err)
	}
	if count, full, err := service.ReconcileReferenceExcerpts(ctx); err != nil || full || count != 1 {
		t.Fatalf("reconcile no-body document=(%d, %t, %v), want one known absence", count, full, err)
	}
	rows := readStoredRefs(t, database, document)
	row, found := rows[refs.Target{Kind: "issue", ID: "DOC-1"}]
	if !found || row.ExcerptVersion == nil || *row.ExcerptVersion != 1 || row.ExcerptBlockID != nil || row.ExcerptText != nil {
		t.Fatalf("the no-body document's mentions=%+v, want known absence stamped 1", rows)
	}
	if freshness := excerptFreshnessOf(t, database, document); freshness == nil || *freshness != 1 {
		t.Fatalf("the no-body document's freshness=%v, want 1", freshness)
	}
	if marked, err := refs.MarkStaleExcerpts(ctx, database.Pool); err != nil || marked != 0 {
		t.Fatalf("mark known absence stale=%d (%v), want a no-op", marked, err)
	}
	if count, full, err := service.ReconcileReferenceExcerpts(ctx); err != nil || full || count != 0 {
		t.Fatalf("second reconciliation=(%d, %t, %v), want a no-op", count, full, err)
	}
	if _, err := service.Text(ctx, document); !errors.Is(err, ErrDocumentBodyAbsent) {
		t.Errorf("the excerpt record made the body readable: %v", err)
	}
}

// A historical index and its windows do not create the live state a socket could synchronize.
// Exercise both a cold document and a room admitted before its latest body was omitted.
// Control: remove requireDocumentBody's absent refusal (the socket upgrades after the passes).
func TestOmittedBodyHistoricalIndexAndWindowsDoNotAdmitASocket(t *testing.T) {
	t.Parallel()
	for _, warm := range []bool{false, true} {
		name := "cold"
		if warm {
			name = "resident"
		}
		t.Run(name, func(t *testing.T) {
			service, document, serverURL := omittedBodyService(t, warm)
			ctx := t.Context()
			if _, err := service.store.Pool.Exec(ctx, `
				update artifact_versions set markdown = 'The selected historical body.' where artifact_id = $1
			`, document); err != nil {
				t.Fatal(err)
			}
			if _, err := service.store.Pool.Exec(ctx, `insert into artifact_versions (artifact_id, number) values ($1, 8)`, document); err != nil {
				t.Fatal(err)
			}
			if indexed, _, err := service.indexOwedDocument(ctx, owedDocument{id: document, version: 1}, nil); err != nil || !indexed {
				t.Fatalf("historical index: indexed=%t (%v)", indexed, err)
			}
			if windowed, err := service.windowDocument(ctx, document); err != nil || !windowed {
				t.Fatalf("historical windows: windowed=%t (%v)", windowed, err)
			}
			before := registeredConnections(service)
			connection, response, err := documentDialer(t).Dial(socketURL(serverURL, document), http.Header{"X-Dispatch-User": []string{"alice"}})
			if connection != nil {
				_ = connection.Close()
				t.Fatal("historical indexing admitted a socket for a document with no current body")
			}
			if !errors.Is(err, gws.ErrBadHandshake) || response == nil {
				t.Fatalf("open the historically indexed document: response=%v (%v), want refusal before upgrade", response, err)
			}
			defer response.Body.Close()
			body, readErr := io.ReadAll(response.Body)
			if readErr != nil || response.StatusCode != http.StatusConflict ||
				!strings.Contains(string(body), "DOCUMENT_BODY_ABSENT") || !strings.Contains(string(body), "version 8") {
				t.Fatalf("open the historically indexed document: %d %q (%v), want version 8's absent-body refusal", response.StatusCode, body, readErr)
			}
			if after := registeredConnections(service); after != before {
				t.Errorf("the refused socket left %d connections, want %d", after, before)
			}
		})
	}
}
