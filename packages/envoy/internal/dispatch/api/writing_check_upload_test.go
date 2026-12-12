package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A query-local cancellation fails only the auxiliary read, not the request or primary write.
type previousWordingFault struct {
	armed atomic.Bool
	fired atomic.Bool
}

func (f *previousWordingFault) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "select coalesce((select markdown from artifact_versions") && f.armed.CompareAndSwap(true, false) {
		f.fired.Store(true)
		failed, cancel := context.WithCancel(ctx)
		cancel()
		return failed
	}
	return ctx
}

func (*previousWordingFault) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTheWritingCheckPreparationFaultRefusesNoUploadOrRebuild(t *testing.T) {
	t.Parallel()
	fault := &previousWordingFault{}
	rig := newWritingCheckRig(t, fault)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			target := version + "/issues/" + rig.fixture.issue + "/artifacts"
			name, id := "notes", rig.fixture.notesID
			if version == "/api/v2" {
				name, id = "notes two", rig.fixture.notesV2ID
			}
			precondition := uploadBase(t, rig.handler, id)
			rig.clearEvents()
			fault.fired.Store(false)
			fault.armed.Store(true)
			response := rig.asSession(http.MethodPost, target, map[string]any{
				"name": name, "content": "The upload survives the auxiliary read fault.", "precondition": precondition,
			})
			if response.Code != http.StatusCreated || !fault.fired.Load() {
				t.Fatalf("upload under a preparation fault: %d %s, fault fired %t", response.Code, response.Body.String(), fault.fired.Load())
			}
			if text := agentText(t, rig.handler, id); !strings.Contains(text, "The upload survives") {
				t.Fatalf("upload did not store its text: %s", text)
			}
			if event := rig.lastEvent("upload with failed preparation"); !strings.Contains(event.Detail, "previous wording could not be read") {
				t.Fatalf("the preparation fault was not recorded: %+v", event)
			}

			id, suffix := rig.fixture.rebuildID, "/rebuild"
			if version == "/api/v2" {
				id, suffix = rig.fixture.rebuildV2ID, "/rebuilds"
			}
			rig.breakNextLoad(id)
			rig.clearEvents()
			fault.fired.Store(false)
			fault.armed.Store(true)
			response = rig.send(rig.tokenWrite(checkWriter, http.MethodPost, version+"/artifacts/"+id+suffix,
				map[string]any{"markdown": "The rebuild survives the auxiliary read fault."}))
			if response.Code != http.StatusOK || !fault.fired.Load() {
				t.Fatalf("rebuild under a preparation fault: %d %s, fault fired %t", response.Code, response.Body.String(), fault.fired.Load())
			}
			if text := agentText(t, rig.handler, id); !strings.Contains(text, "The rebuild survives") {
				t.Fatalf("rebuild did not store its text: %s", text)
			}
			if event := rig.lastEvent("rebuild with failed preparation"); !strings.Contains(event.Detail, "previous wording could not be read") {
				t.Fatalf("the rebuild preparation fault was not recorded: %+v", event)
			}
		})
	}
}

// TestTheWritingCheckReadsAMarkdownUploadAndNotAFile: an upload stored as a Markdown document is
// read as inline content is, and any other file is stored unread. A new version uploaded whole is
// read for the blocks it adds alone.
func TestTheWritingCheckReadsAMarkdownUploadAndNotAFile(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	target := "/api/v1/issues/" + rig.fixture.issue + "/artifacts"
	rig.clearEvents()
	if response := rig.multipartUpload(target, "plan.md", "text/markdown", badProse+"\n", "", checkWriter); response.Code != http.StatusCreated {
		t.Errorf("a text/markdown upload: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("markdown upload"); event.Outcome != store.WritingCheckFindings || !slices.Equal(event.Fields, []string{"content"}) {
		t.Errorf("markdown upload event = %+v", event)
	}
	rig.clearEvents()
	if response := rig.multipartUpload(target, "trace.txt", "text/plain", badProse+"\n", "", checkWriter); response.Code != http.StatusCreated {
		t.Errorf("a text/plain upload: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("plain upload"); event.Outcome != store.WritingCheckExemptUnreadUpload || !strings.Contains(event.Detail, "text/plain") {
		t.Errorf("plain upload event = %+v", event)
	}
	// Each new version names the token of the version it replaces (`precondition`), which every
	// replacement of a document must.
	whole := "Seed paragraph here.\n\n" + cleanProse + "\n"
	rig.clearEvents()
	if response := rig.asSession(http.MethodPost, target, map[string]any{"name": "notes", "content": whole,
		"precondition": uploadBaseNamed(t, rig.handler, target, "notes")}); response.Code != http.StatusCreated {
		t.Fatalf("a clean new version: %d %s", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a clean new version"); event.Outcome != store.WritingCheckClean {
		t.Errorf("a clean new version: event = %+v, want clean", event)
	}
	rig.clearEvents()
	if response := rig.asSession(http.MethodPost, target, map[string]any{"name": "notes", "content": whole + "\n" + badProse + "\n",
		"precondition": uploadBaseNamed(t, rig.handler, target, "notes")}); response.Code != http.StatusCreated {
		t.Errorf("a new version adding a bad block: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a new version adding a bad block"); event.Outcome != store.WritingCheckFindings || !slices.Equal(event.Rules, []string{badRule}) {
		t.Errorf("a new version adding a bad block: event = %+v, want %s", event, store.WritingCheckFindings)
	}
}
