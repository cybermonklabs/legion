package main

import (
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"
)

const copiesNonce = 7

type copiesRig struct {
	live     *crdt.Doc
	answers  string
	silent   bool
	pageEnds bool
	stored   openDocsStoredRead
}

func (rig copiesRig) start(t *testing.T, whole *crdt.Doc) (*openDocsDrive, *openDocsDriveSocket) {
	t.Helper()
	page := &editorConn{process: "pod", ydoc: whole, ended: make(chan struct{})}
	page.synced.Store(true)
	upgrader := gws.Upgrader{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, http.Header{"X-Dispatch-Process": []string{rig.answers}})
		if err != nil {
			return
		}
		defer conn.Close()
		if rig.silent {
			for range 2 {
				if _, _, err := conn.ReadMessage(); err != nil {
					return
				}
			}
			return
		}
		if rig.pageEnds {
			close(page.ended)
		}
		if err := sendWholeCopy(conn, rig.live); err != nil {
			return
		}
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	markers := newOpenDocsMarkers(1)
	markers.nonce = copiesNonce
	markers.answer(0, markers.next(0), true)
	if rig.stored == nil {
		rig.stored = func(context.Context, string) (*crdt.Doc, error) { return whole, nil }
	}
	drive := &openDocsDrive{markers: markers, targets: newOpenDocsTargets([]string{server.URL}),
		docs: []*openDocsDocument{{id: "doc", sockets: 1}}, stored: rig.stored}
	drive.targets.recordProcess(server.URL, "pod")
	socket := &openDocsDriveSocket{login: "browser", path: "/ws/doc/doc"}
	socket.current.Store(page)
	return drive, socket
}

func sendWholeCopy(conn *gws.Conn, doc *crdt.Doc) error {
	step2, err := ygsync.EncodeSyncStep2(doc, encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(ygsync.MsgSyncStep1)
		e.WriteVarBytes([]byte{0})
	}))
	if err != nil {
		return err
	}
	return conn.WriteMessage(gws.BinaryMessage, encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString("doc")
		e.WriteVarUint(hocuspocusSync)
		e.WriteRaw(step2)
	}))
}

func wholeCopy() *crdt.Doc {
	whole := crdt.New()
	editParagraph(whole, rand.New(rand.NewPCG(1, 2)), markerTag(copiesNonce, 1), true, true)
	return whole
}

func TestOpenDocsReadsTheCopyOfEachProcessWhileItsPageIsOpen(t *testing.T) {
	whole := wholeCopy()
	for _, tc := range []struct {
		name string
		rig  copiesRig
		want string
	}{
		{name: "the process holds the edit", rig: copiesRig{live: whole, answers: "pod"}},
		{name: "the process lost the edit", rig: copiesRig{live: crdt.New(), answers: "pod"}, want: "differ"},
		{name: "another process answers", rig: copiesRig{live: whole, answers: "other"}, want: "answers as process other"},
		{name: "the process sends no copy", rig: copiesRig{answers: "pod", silent: true}, want: "sent no copy"},
		{name: "the page leaves during the read", rig: copiesRig{live: whole, answers: "pod", pageEnds: true}, want: "left while its copy was read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drive, socket := tc.rig.start(t, whole)
			document, err := drive.readCopies(t.Context(), 0, []*openDocsDriveSocket{socket}, openDocsMarkersDocument{})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(document.Serving, []string{"pod"}) {
				t.Fatalf("the document is served by %q, want pod", document.Serving)
			}
			faults := openDocsCopyFaults(document, copiesNonce)
			if tc.want == "" {
				if len(faults) != 0 {
					t.Fatalf("a whole copy: %v", faults)
				}
				return
			}
			if !strings.Contains(strings.Join(faults, "; "), tc.want) {
				t.Fatalf("faults %q, want %q", faults, tc.want)
			}
			if document.Unread == nil {
				return
			}
			socket.current.Store(nil)
			document, err = drive.readCopies(t.Context(), 0, []*openDocsDriveSocket{socket}, document)
			if err != nil {
				t.Fatal(err)
			}
			if faults := openDocsLiveFaults(document); len(faults) != 1 || !strings.Contains(faults[0], "process pod has no live copy") {
				t.Fatalf("a process that could not be read before its page left: %v", faults)
			}
		})
	}
}

func TestOpenDocsRemembersAnUnreadProcessOverAFailedStoredRead(t *testing.T) {
	whole := wholeCopy()
	for _, tc := range []struct {
		name   string
		failed int
	}{
		{"the page left during the read before it", 2},
		{"the page left after it", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var socket *openDocsDriveSocket
			reads := 0
			rig := copiesRig{live: whole, answers: "pod", pageEnds: true, stored: func(context.Context, string) (*crdt.Doc, error) {
				reads++
				switch {
				case reads == tc.failed:
					socket.current.Store(nil)
					return nil, errors.New("the database went away")
				case reads > tc.failed:
					cancel()
				}
				return whole, nil
			}}
			var drive *openDocsDrive
			drive, socket = rig.start(t, whole)
			file, err := drive.collectMarkers(ctx, []*openDocsDriveSocket{socket})
			if reads != tc.failed+1 {
				t.Fatalf("%d reads of the stored text, want %d (%v)", reads, tc.failed+1, err)
			}
			if faults := openDocsLiveFaults(file.Documents[0]); len(faults) != 1 || !strings.Contains(faults[0], "process pod has no live copy") {
				t.Fatalf("the pass after a failed stored read forgot the process it could not read: %v", faults)
			}
		})
	}
}

func TestOpenDocsCountsAFaultyCopyUntilItIsReadAgain(t *testing.T) {
	whole := wholeCopy()
	for _, tc := range []struct {
		name                string
		live, page, stored  *crdt.Doc
		first, left, reopen string
	}{
		{name: "the process lost the edit", live: crdt.New(), page: whole, stored: whole,
			first: "is not in the copy live ", left: "is not in the copy live ", reopen: "is not in the copy live "},
		{name: "the browser lost the edit", live: whole, page: crdt.New(), stored: whole,
			first: "is not in the copy socket browser", left: "is not in the copy socket browser"},
		{name: "the stored text was behind", live: whole, page: whole, stored: crdt.New(), first: "differ"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := tc.stored
			drive, browser := copiesRig{live: tc.live, answers: "pod", stored: func(context.Context, string) (*crdt.Doc, error) { return stored, nil }}.start(t, tc.page)
			second, other := copiesRig{live: whole, answers: "second"}.start(t, whole)
			drive.targets.recordProcess(second.targets.base("pod"), "second")
			other.login, other.current.Load().process = "other", "second"
			var document openDocsMarkersDocument
			for _, pass := range []struct {
				name, want string
				page       *editorConn
			}{
				{"both pages open", tc.first, browser.current.Load()},
				{"the page left", tc.left, nil},
				{"the page is still away", tc.left, nil},
				{"the browser opened the document at the other process", tc.reopen, other.current.Load()},
			} {
				browser.current.Store(pass.page)
				var err error
				if document, err = drive.readCopies(t.Context(), 0, []*openDocsDriveSocket{browser, other}, document); err != nil {
					t.Fatal(err)
				}
				faults := strings.Join(openDocsCopyFaults(document, copiesNonce), "; ")
				if pass.want == "" && faults != "" || !strings.Contains(faults, pass.want) {
					t.Errorf("%s: faults %q, want %q", pass.name, faults, pass.want)
				}
				stored = whole
			}
		})
	}
}
