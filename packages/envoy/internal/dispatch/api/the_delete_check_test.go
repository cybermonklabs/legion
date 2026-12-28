package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheDeleteCheck(t *testing.T) {
	f0, f0NoCount, v44 := deleteCheckPage(false, "0"), deleteCheckPage(false, ""), deleteCheckPageV44("0")

	t.Run("count zero answers from admission even under the room lock", func(t *testing.T) {
		rig := newDeleteCheckRig(t)
		closed := issueIn(t, rig.server.Config.Handler, "DSC", "Closed socket check")
		closedDocument := flagTestDocument(t, rig.server.Config.Handler, closed, "Closed notes.md")
		closeIssue(t, rig.server.Config.Handler, closed)
		capable := deleteCheckPage(true, "0")
		outsideSchema := deleteCheckPage(true, "0")
		outsideSchema.Set("schema_creatable", strconv.Itoa(pmdoc.SchemaCreatable()+1))
		// Keep both rooms resident so this measures the token answer, not a cold room load.
		residentScope := docstest.ExpectedScope(t, rig.database.Pool, rig.document, capable)
		for _, row := range []struct{ document, scope string }{{rig.document, residentScope}, {closedDocument, "readonly"}} {
			rig.open(t, "resident "+row.scope, row.document, capable).authenticate(t, row.scope, time.Time{})
		}
		rows := []struct {
			name, document, scope string
			page                  url.Values
		}{
			{"capable page", rig.document, residentScope, capable},
			{"F0 page", rig.document, docstest.ExpectedScope(t, rig.database.Pool, rig.document, f0), f0},
			{"F0 page with no count", rig.document, docstest.ExpectedScope(t, rig.database.Pool, rig.document, f0NoCount), f0NoCount},
			{"v44.1.0 page", rig.document, docstest.ExpectedScope(t, rig.database.Pool, rig.document, v44), v44},
			{"closed issue", closedDocument, "readonly", capable},
			{"page outside the schema", rig.document, docstest.ExpectedScope(t, rig.database.Pool, rig.document, outsideSchema), outsideSchema},
		}
		rig.lockRooms(t, rig.document, closedDocument)
		for _, row := range rows {
			peer := rig.open(t, row.name, row.document, row.page)
			sent := time.Now()
			peer.authenticate(t, row.scope, sent.Add(100*time.Millisecond))
			if elapsed := time.Since(sent); elapsed >= 100*time.Millisecond {
				t.Fatalf("%s: token answered in %s under the room lock, want under 100 ms", row.name, elapsed)
			}
		}
	})

	t.Run("an earlier-page socket at count 1", func(t *testing.T) {
		t.Parallel()
		rig := newDeleteCheckRig(t)
		for _, page := range []url.Values{f0, f0NoCount, v44} {
			scope := docstest.ExpectedScope(t, rig.database.Pool, rig.document, page)
			earlier := rig.open(t, "earlier page at count zero: "+page.Encode(), rig.document, page)
			earlier.authenticate(t, scope, time.Time{})
			_ = earlier.conn.Close()
		}
		if err := rig.service.Evict(testwait.Context(t), rig.document); err != nil {
			t.Fatalf("evict the count-zero room before the new upgrade: %v", err)
		}
		rig.setDeleted(t, true)
		rig.requireUpgradeRefused(t, "F0 while still deleted", f0, http.StatusConflict, "EARLIER_PAGE_REFUSED:")
		rig.requireUpgradeRefused(t, "F0 with no count while still deleted", f0NoCount, http.StatusConflict, "EARLIER_PAGE_REFUSED:")
		rig.requireUpgradeRefused(t, "capable page while still deleted", deleteCheckPage(true, "1"), http.StatusNotFound, "")
		rig.requireUpgradeRefused(t, "v44.1.0 while still deleted", v44, http.StatusConflict, "EARLIER_PAGE_REFUSED:")

		rig.setDeleted(t, false)
		for _, page := range []url.Values{f0NoCount, f0, deleteCheckPage(false, "1"), v44, deleteCheckPageV44("1")} {
			rig.requireUpgradeRefused(t, "earlier page after restore", page, http.StatusConflict, "EARLIER_PAGE_REFUSED:")
		}
		fresh := deleteCheckPage(true, "1")
		scope := docstest.ExpectedScope(t, rig.database.Pool, rig.document, fresh)
		rig.open(t, "capable page at count one", rig.document, fresh).authenticate(t, scope, time.Time{})
	})

	t.Run("a capable page below the count closes at admission", func(t *testing.T) {
		t.Parallel()
		rig := newDeleteCheckRig(t)
		rig.deleteAndRestore(t)
		for _, count := range []string{"0", ""} {
			peer := rig.open(t, fmt.Sprintf("capable page carrying count %q", count), rig.document, deleteCheckPage(true, count))
			peer.requireClose(t, 4410, nil)
		}
	})

	currentWithoutCapability := deleteCheckPage(true, "0")
	currentWithoutCapability.Del("web_capabilities")
	for _, page := range []struct {
		name  string
		query url.Values
		close int
	}{
		{"capable page", deleteCheckPage(true, "0"), 4410},
		{"current schema without the capability", currentWithoutCapability, 4412},
		{"F0 page", f0, 4412},
		{"F0 page with no count", f0NoCount, 4412},
		{"v44.1.0 page", v44, 4412},
	} {
		t.Run("before token/"+page.name, func(t *testing.T) {
			t.Parallel()
			rig := newDeleteCheckRig(t)
			cached, stored := rig.withStoredParagraphDeletion(t)

			release := rig.arm(t, docs.SocketPauseBeforeToken)
			peer := rig.open(t, page.name, rig.document, page.query)
			peer.requestState(t, cached)
			answer := peer.readUntil(t, "SyncStep2", stored, time.Time{})
			if err := crdt.ApplyUpdateV1(cached, answer, nil); err != nil {
				t.Fatalf("read the stored deletion from SyncStep2: %v", err)
			}
			if text := renderDocument(t, cached); text != flagTestMarkdown {
				t.Fatalf("the stored deletion's SyncStep2 rendered %q, want %q", text, flagTestMarkdown)
			}
			peer.sendToken(t)
			rig.awaitPause(t, docs.SocketPauseBeforeToken)

			const refusedEdit = "The paused page tried to write before the token answer."
			peer.sendEdit(t, refusedEdit)
			rig.deleteAndRestore(t)
			release()
			peer.requireClose(t, page.close, stored, "SyncStep1", "Awareness", "SyncStep2")
			rig.requireEditAbsent(t, refusedEdit)
		})

		t.Run("after token read/"+page.name, func(t *testing.T) {
			t.Parallel()
			rig := newDeleteCheckRig(t)
			capableQuery := deleteCheckPage(true, "0")
			capableScope := docstest.ExpectedScope(t, rig.database.Pool, rig.document, capableQuery)
			capable := rig.open(t, "capable reader", rig.document, capableQuery)
			capable.authenticate(t, capableScope, time.Time{})
			if capableScope != "read-write" {
				t.Fatal("the fixture's current page must be able to store the edit")
			}
			var earlierReaders []*deleteCheckSocket
			for _, reader := range []struct {
				name  string
				query url.Values
			}{{"F0 reader", f0}, {"F0 reader with no count", f0NoCount}, {"v44.1.0 reader", v44}} {
				scope := docstest.ExpectedScope(t, rig.database.Pool, rig.document, reader.query)
				peer := rig.open(t, reader.name, rig.document, reader.query)
				peer.authenticate(t, scope, time.Time{})
				earlierReaders = append(earlierReaders, peer)
			}
			const keptEdit = "A real socket stored this new paragraph."
			capable.sendEdit(t, keptEdit)
			capable.readUntil(t, "SyncStatus 1", nil, time.Time{})
			stored := rig.stored(t)
			if !bytes.Contains(stored, []byte(keptEdit)) {
				t.Fatalf("doc_updates lacks the edit %q after the writer's receipt", keptEdit)
			}
			for _, reader := range earlierReaders {
				relay := reader.readUntil(t, "Update", stored, time.Time{})
				if !bytes.Contains(relay, []byte(keptEdit)) {
					t.Fatalf("%s did not receive the stored edit %q", reader.name, keptEdit)
				}
			}

			writerScope := docstest.ExpectedScope(t, rig.database.Pool, rig.document, page.query)
			release := rig.arm(t, docs.SocketPauseAfterTokenRead)
			writer := rig.open(t, page.name+" writer", rig.document, page.query)
			writer.sendToken(t)
			rig.awaitPause(t, docs.SocketPauseAfterTokenRead)
			rig.deleteAndRestore(t)
			release()
			writer.readUntil(t, "Authenticated "+writerScope, nil, time.Time{})
			const refusedEdit = "The stale room must not store or relay this paragraph."
			writer.sendEdit(t, refusedEdit)
			if writerScope == "readonly" {
				writer.readUntil(t, "SyncStatus 0", stored, time.Time{})
				capable.sendEdit(t, refusedEdit)
			}

			writer.requireClose(t, page.close, stored, "SyncStep1", "Awareness", "SyncStep2", "Update")
			capable.requireClose(t, 4410, stored, "SyncStep1", "Awareness", "SyncStep2", "Update")
			for _, reader := range earlierReaders {
				reader.requireClose(t, 4412, stored, "SyncStep1", "Awareness", "SyncStep2", "Update")
			}
			rig.requireEditAbsent(t, refusedEdit)
		})
	}
}

type deleteCheckRig struct {
	server   *httptest.Server
	database *store.Store
	service  *docs.Service
	document string
}

func newDeleteCheckRig(t *testing.T) deleteCheckRig {
	t.Helper()
	// Leave the room notification listener stopped: its ordinary close would race the token and
	// append checks. The API still commits and publishes the actual delete and restore.
	handler, database, deps := newTestServer(t, testServerOptions{
		documentDeleteFile: documentDeleteOn(t), documentSocket: true, documentTestHooks: true, settle: pastTheRun,
	})
	issue := createInteractionIssue(t, handler, "DSC", "Socket delete check", "The primary spec.\n").Key
	document := flagTestDocument(t, handler, issue, "Socket notes.md")
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	return deleteCheckRig{server: server, database: database, service: deps.Docs.(*docs.Service), document: document}
}

func (r deleteCheckRig) withStoredParagraphDeletion(t *testing.T) (*crdt.Doc, []byte) {
	t.Helper()
	const paragraph = "The cached page held this paragraph."
	response := dispatchRequest(t, r.server.Config.Handler, http.MethodPost, "/api/v1/artifacts/"+r.document+"/edits",
		map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": paragraph}}}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("append the fixture paragraph: %d %s", response.Code, response.Body.String())
	}
	withParagraph := r.stored(t)
	cached, err := docspeer.AnswerDoc([][]byte{withParagraph})
	if err != nil || !strings.Contains(renderDocument(t, cached), paragraph) {
		t.Fatalf("the document stored before the paragraph deletion does not contain it: %v", err)
	}
	doc, err := docspeer.AnswerDoc([][]byte{withParagraph})
	if err != nil {
		t.Fatal(err)
	}
	fragment := doc.GetXmlFragment("prosemirror")
	if fragment.Len() != 2 {
		t.Fatalf("the deletion fixture has %d paragraphs, want 2", fragment.Len())
	}
	writer := r.open(t, "writer of a stored deletion", r.document, deleteCheckPage(true, "0"))
	defer writer.conn.Close()
	writer.authenticate(t, "read-write", time.Time{})
	deletion := docspeer.Transact(doc, func(txn *crdt.Transaction) { fragment.Delete(txn, 1, 1) })
	writer.send(t, 0, ygsync.EncodeUpdate(deletion))
	writer.readUntil(t, "SyncStatus 1", nil, time.Time{})

	stored := r.stored(t)
	after, err := docspeer.AnswerDoc([][]byte{stored})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(cached.StateVector(), after.StateVector()) || renderDocument(t, after) != flagTestMarkdown {
		t.Fatal("the store must hold the paragraph deletion without adding structures to the cached state vector")
	}
	return cached, stored
}

func (r deleteCheckRig) deleteAndRestore(t *testing.T) {
	t.Helper()
	r.setDeleted(t, true)
	r.setDeleted(t, false)
}

func (r deleteCheckRig) setDeleted(t *testing.T, marked bool) {
	t.Helper()
	path := "/api/v1/artifacts/" + r.document
	method, status := http.MethodDelete, http.StatusNoContent
	if !marked {
		path += "/restores"
		method, status = http.MethodPost, http.StatusOK
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), method, r.server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	response, err := r.server.Client().Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != status {
		t.Fatalf("%s %s: status=%d body=%s err=%v, want %d", method, path, response.StatusCode, body, err, status)
	}
	var count int
	var storedMark bool
	if err := r.database.Pool.QueryRow(t.Context(), `select delete_count, deleted_at is not null from artifact_deletions where artifact_id = $1`, r.document).Scan(&count, &storedMark); err != nil {
		t.Fatalf("read the committed mark after %s: %v", method, err)
	}
	if count != 1 || storedMark != marked {
		t.Fatalf("after %s: delete_count=%d, marked=%t, want 1 and %t", method, count, storedMark, marked)
	}
}

func (r deleteCheckRig) lockRooms(t *testing.T, documents ...string) func() {
	t.Helper()
	tx, err := r.database.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	for _, document := range documents {
		if err := docs.LockDocumentRoom(testwait.Context(t), tx, document); err != nil {
			t.Fatalf("lock document %s: %v", document, err)
		}
	}
	return func() {
		if err := tx.Rollback(testwait.Context(t)); err != nil {
			t.Fatalf("release the document lock: %v", err)
		}
	}
}

func (r deleteCheckRig) arm(t *testing.T, point docs.SocketPausePoint) func() {
	t.Helper()
	if err := r.service.ArmSocketPause(r.document, point); err != nil {
		t.Fatalf("arm %s: %v", point, err)
	}
	testcleanup.Add(t, func() { _, _ = r.service.ReleaseSocketPause(r.document, point) })
	return func() {
		t.Helper()
		if parked, err := r.service.ReleaseSocketPause(r.document, point); err != nil || !parked {
			t.Fatalf("release %s: parked=%t err=%v", point, parked, err)
		}
	}
}

func (r deleteCheckRig) awaitPause(t *testing.T, point docs.SocketPausePoint) {
	t.Helper()
	if err := r.service.AwaitSocketParked(testwait.Context(t), r.document, point); err != nil {
		t.Fatalf("await %s: %v", point, err)
	}
}

func (r deleteCheckRig) stored(t *testing.T) []byte {
	t.Helper()
	rows, err := r.database.Pool.Query(testwait.Context(t), `select update from doc_updates where artifact_id = $1 order by version`, r.document)
	if err != nil {
		t.Fatal(err)
	}
	updates, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil || len(updates) == 0 {
		t.Fatalf("read doc_updates: %d rows, err=%v, want at least the written document", len(updates), err)
	}
	doc, err := docspeer.AnswerDoc(updates)
	if err != nil {
		t.Fatalf("decode doc_updates: %v", err)
	}
	if !strings.Contains(renderDocument(t, doc), strings.TrimSpace(flagTestMarkdown)) {
		t.Fatal("doc_updates lost the written document")
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

func (r deleteCheckRig) requireEditAbsent(t *testing.T, text string) {
	t.Helper()
	if bytes.Contains(r.stored(t), []byte(text)) {
		t.Fatalf("doc_updates holds the refused edit %q", text)
	}
	var carried bool
	if err := r.database.Pool.QueryRow(testwait.Context(t), `
		select exists (select 1 from doc_updates where artifact_id = $1 and position($2::bytea in update) > 0)
	`, r.document, []byte(text)).Scan(&carried); err != nil || carried {
		t.Fatalf("check for the refused bytes in doc_updates: found=%t err=%v", carried, err)
	}
}

func deleteCheckPage(capable bool, count string) url.Values {
	page := url.Values{"schema_version": {"18"}, "schema_creatable": {"16"}}
	if capable {
		page.Set("schema_version", strconv.Itoa(pmdoc.SchemaVersion()))
		page.Set("schema_creatable", strconv.Itoa(pmdoc.SchemaCreatable()))
		page.Set("web_capabilities", "document-delete")
	}
	if count != "" {
		page.Set("delete_count", count)
	}
	return page
}

func deleteCheckPageV44(count string) url.Values {
	return url.Values{"schema_version": {"22"}, "schema_creatable": {"18"}, "delete_count": {count}}
}

func (r deleteCheckRig) dial(t *testing.T, document string, page url.Values) (*gws.Conn, *http.Response, error) {
	t.Helper()
	return dialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(r.server.URL, "http")+"/ws/doc/"+document+"?"+page.Encode(),
		http.Header{"X-Dispatch-User": {"alice"}})
}

func (r deleteCheckRig) requireUpgradeRefused(t *testing.T, when string, page url.Values, status int, code string) {
	t.Helper()
	conn, response, err := r.dial(t, r.document, page)
	if conn != nil {
		_ = conn.Close()
		t.Fatalf("the upgrade is refused with %d: %s (%s) was upgraded", status, when, page.Encode())
	}
	if err == nil || response == nil {
		t.Fatalf("the upgrade is refused with %d: %s (%s): response=%v err=%v", status, when, page.Encode(), response, err)
	}
	body, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != status || (code != "" && !strings.HasPrefix(string(body), code)) {
		t.Fatalf("the upgrade is refused with %d %s: %s (%s) got HTTP %d body=%q err=%v", status, code, when, page.Encode(), response.StatusCode, body, readErr)
	}
	t.Logf("%s (%s): HTTP %d %s, no upgraded socket", when, page.Encode(), response.StatusCode, code)
}

func (r deleteCheckRig) open(t *testing.T, name, document string, page url.Values) *deleteCheckSocket {
	t.Helper()
	conn, response, err := r.dial(t, document, page)
	if err != nil {
		if response != nil {
			body, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			t.Fatalf("upgrade %s: HTTP %d %q: %v", name, response.StatusCode, body, err)
		}
		t.Fatalf("upgrade %s: %v", name, err)
	}
	testcleanup.Add(t, func() { _ = conn.Close() })
	return &deleteCheckSocket{conn: conn, name: name, document: document, token: page.Get("schema_version")}
}

type deleteCheckSocket struct {
	conn                  *gws.Conn
	name, document, token string
}

func (p *deleteCheckSocket) send(t *testing.T, kind uint64, body []byte) {
	t.Helper()
	frame := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString(p.document)
		e.WriteVarUint(kind)
		e.WriteRaw(body)
	})
	if err := p.conn.WriteMessage(gws.BinaryMessage, frame); err != nil {
		t.Fatalf("%s: send frame type %d: %v", p.name, kind, err)
	}
}

func (p *deleteCheckSocket) sendToken(t *testing.T) {
	t.Helper()
	p.send(t, 2, encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(0)
		e.WriteVarString(p.token)
	}))
}

func (p *deleteCheckSocket) requestState(t *testing.T, known *crdt.Doc) {
	t.Helper()
	p.send(t, 0, ygsync.EncodeSyncStep1(known))
}

func (p *deleteCheckSocket) sendEdit(t *testing.T, text string) {
	t.Helper()
	tree, err := pmdoc.Parse(text + "\n")
	if err != nil {
		t.Fatal(err)
	}
	doc := crdt.New()
	fragment := doc.GetXmlFragment("prosemirror")
	var applyErr error
	update := docspeer.Transact(doc, func(txn *crdt.Transaction) { applyErr = pmdoc.Update(txn, fragment, tree) })
	if applyErr != nil || !bytes.Contains(update, []byte(text)) {
		t.Fatalf("encode the edit %q: %d bytes, err=%v", text, len(update), applyErr)
	}
	p.send(t, 0, ygsync.EncodeUpdate(update))
}

func (p *deleteCheckSocket) authenticate(t *testing.T, scope string, deadline time.Time) {
	t.Helper()
	p.sendToken(t)
	p.readUntil(t, "Authenticated "+scope, nil, deadline)
}

func (p *deleteCheckSocket) read(t *testing.T, deadline time.Time) (kind string, update []byte, err error) {
	t.Helper()
	if deadline.IsZero() {
		deadline = time.Now().Add(5 * time.Second)
		if end, ok := testwait.GiveUpAt(t); ok && end.Before(deadline) {
			deadline = end
		}
	}
	if err := p.conn.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	messageType, message, err := p.conn.ReadMessage()
	if err != nil {
		t.Logf("%s: %v", p.name, err)
		return "", nil, err
	}
	if messageType != gws.BinaryMessage {
		t.Fatalf("%s: want a binary frame, got type %d (%x)", p.name, messageType, message)
	}
	d := encoding.NewDecoder(message)
	room, roomErr := d.ReadVarString()
	tag, tagErr := d.ReadVarUint()
	if roomErr != nil || tagErr != nil || room != p.document {
		t.Fatalf("%s: invalid frame for document %q: %x", p.name, p.document, message)
	}
	kind = fmt.Sprintf("frame type %d", tag)
	switch tag {
	case 0:
		var subtype uint64
		subtype, err = d.ReadVarUint()
		switch subtype {
		case ygsync.MsgSyncStep1:
			kind = "SyncStep1"
		case ygsync.MsgSyncStep2, ygsync.MsgUpdate:
			kind = "SyncStep2"
			if subtype == ygsync.MsgUpdate {
				kind = "Update"
			}
			update, err = d.ReadVarBytes()
		default:
			kind = fmt.Sprintf("sync type %d", subtype)
		}
	case 1:
		kind = "Awareness"
	case 2:
		subtype, authErr := d.ReadVarUint()
		var scope string
		scope, err = d.ReadVarString()
		if authErr == nil && subtype == 2 {
			kind = "Authenticated " + scope
		} else {
			kind = fmt.Sprintf("auth type %d (%s)", subtype, scope)
		}
	case 8:
		var status uint64
		status, err = d.ReadVarUint()
		kind = fmt.Sprintf("SyncStatus %d", status)
	}
	if err != nil {
		t.Fatalf("%s: malformed %s frame: %x (%v)", p.name, kind, message, err)
	}
	t.Logf("%s: %s (%d bytes)", p.name, kind, len(message))
	return kind, update, nil
}

func (p *deleteCheckSocket) readUntil(t *testing.T, want string, stored []byte, deadline time.Time) []byte {
	t.Helper()
	for {
		kind, update, err := p.read(t, deadline)
		if err != nil {
			t.Fatalf("%s: waiting for %s: %v", p.name, want, err)
		}
		switch kind {
		case "SyncStep1", "Awareness", want:
		case "SyncStep2", "Update":
			if stored == nil || want == "SyncStep2" {
				t.Fatalf("%s: unexpected %s before %s", p.name, kind, want)
			}
		default:
			t.Fatalf("%s: unexpected %s before %s", p.name, kind, want)
		}
		p.requireStoredFrame(t, kind, update, stored)
		if kind == want {
			return update
		}
	}
}

func (p *deleteCheckSocket) requireClose(t *testing.T, code int, stored []byte, allowed ...string) {
	t.Helper()
	for {
		kind, update, err := p.read(t, time.Time{})
		if err != nil {
			var closed *gws.CloseError
			if !errors.As(err, &closed) || closed.Code != code {
				t.Fatalf("%s: got %v, want close frame %d", p.name, err, code)
			}
			return
		}
		if !slices.Contains(allowed, kind) {
			t.Fatalf("%s: forbidden %s before close %d", p.name, kind, code)
		}
		p.requireStoredFrame(t, kind, update, stored)
	}
}

func (p *deleteCheckSocket) requireStoredFrame(t *testing.T, kind string, update, stored []byte) {
	t.Helper()
	if kind != "SyncStep2" && kind != "Update" {
		return
	}
	doc, err := docspeer.AnswerDoc([][]byte{stored})
	if err != nil {
		t.Fatalf("decode the store snapshot: %v", err)
	}
	before := crdt.EncodeStateAsUpdateV1(doc, nil)
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		t.Fatalf("%s: decode %s: %v", p.name, kind, err)
	}
	if pending := doc.PendingStats(); pending.Items != 0 || pending.DeleteRanges != 0 || pending.Guarded != 0 {
		t.Fatalf("%s: %s carried unstored bytes that did not apply: %+v", p.name, kind, pending)
	}
	if after := crdt.EncodeStateAsUpdateV1(doc, nil); !bytes.Equal(before, after) {
		t.Fatalf("%s: %s carried an edit not in doc_updates", p.name, kind)
	}
}
