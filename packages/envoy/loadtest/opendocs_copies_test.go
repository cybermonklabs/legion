package main

import (
	"context"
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

func TestOpenDocsReadsTheCopyOfEachProcessWhileItsPageIsOpen(t *testing.T) {
	const nonce = 7
	vector := func(d *crdt.Doc) { editParagraph(d, rand.New(rand.NewPCG(1, 2)), markerTag(nonce, 1), true, true) }
	whole := crdt.New()
	vector(whole)
	for _, tc := range []struct {
		name     string
		live     *crdt.Doc
		answers  string
		silent   bool
		pageEnds bool
		want     string
	}{
		{name: "the process holds the edit", live: whole, answers: "pod"},
		{name: "the process lost the edit", live: crdt.New(), answers: "pod", want: "differ"},
		{name: "another process answers", live: whole, answers: "other", want: "answers as process other"},
		{name: "the process sends no copy", answers: "pod", silent: true, want: "sent no copy"},
		{name: "the page leaves during the read", live: whole, answers: "pod", pageEnds: true, want: "left while its copy was read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := &editorConn{process: "pod", ydoc: whole, ended: make(chan struct{})}
			page.synced.Store(true)
			upgrader := gws.Upgrader{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, http.Header{"X-Dispatch-Process": []string{tc.answers}})
				if err != nil {
					return
				}
				defer conn.Close()
				if tc.silent {
					return
				}
				step2, err := ygsync.EncodeSyncStep2(tc.live, encoding.EncodeBytes(func(e *encoding.Encoder) {
					e.WriteVarUint(ygsync.MsgSyncStep1)
					e.WriteVarBytes([]byte{0})
				}))
				if err != nil {
					t.Error(err)
					return
				}
				if tc.pageEnds {
					close(page.ended)
				}
				if err := conn.WriteMessage(gws.BinaryMessage, encoding.EncodeBytes(func(e *encoding.Encoder) {
					e.WriteVarString("doc")
					e.WriteVarUint(hocuspocusSync)
					e.WriteRaw(step2)
				})); err != nil {
					return
				}
				for {
					if _, _, err := conn.ReadMessage(); err != nil {
						return
					}
				}
			}))
			defer server.Close()
			markers := newOpenDocsMarkers(1)
			markers.nonce = nonce
			markers.answer(0, markers.next(0), true)
			drive := &openDocsDrive{markers: markers, targets: newOpenDocsTargets([]string{server.URL}), docs: []*openDocsDocument{{id: "doc", sockets: 1}},
				stored: func(context.Context, string) (*crdt.Doc, error) { return whole, nil }}
			drive.targets.recordProcess(server.URL, "pod")
			socket := &openDocsDriveSocket{login: "browser", path: "/ws/doc/doc"}
			socket.current.Store(page)
			document, err := drive.readCopies(t.Context(), 0, []*openDocsDriveSocket{socket}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(document.Serving, []string{"pod"}) {
				t.Fatalf("the document is served by %q, want pod", document.Serving)
			}
			faults := openDocsCopyFaults(document, nonce)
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
			document, err = drive.readCopies(t.Context(), 0, []*openDocsDriveSocket{socket}, document.Unread)
			if err != nil {
				t.Fatal(err)
			}
			if faults := openDocsLiveFaults(document); len(faults) != 1 || !strings.Contains(faults[0], "process pod has no live copy") {
				t.Fatalf("a process that could not be read before its page left: %v", faults)
			}
		})
	}
}
