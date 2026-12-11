package docs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
