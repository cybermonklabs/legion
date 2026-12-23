package api

// INFRA-7437 throwaway, never committed, built at main (e8e1d26b) through -overlay: main's owner-lock
// hold for the comment row's crafted writes (row 5), with no comment beside them. The room write's
// hold runs from the settlement's first owner-lock take to its transaction's end; the upload's from
// its first take to its answer.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type zzTakes struct {
	mu    sync.Mutex
	first time.Time
	end   time.Time
	takes int
}

func (z *zzTakes) taken([]store.Owner) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.first.IsZero() {
		z.first = time.Now()
	}
	z.takes++
}

func zzServer(t *testing.T) (http.Handler, *docs.Service, model.Issue) {
	t.Helper()
	var service *docs.Service
	handler, _, _, _ := newInteractionServer(t, func(database *store.Store) docs.API {
		service = docs.New(docs.Deps{Store: database, Settle: 300 * time.Millisecond, MarkWait: 50 * time.Millisecond, Identity: headerIdentity(database)})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		return service
	})
	return handler, service, createArtifactIssue(t, handler)
}

func zzIdle(t *testing.T, service *docs.Service) {
	t.Helper()
	testwait.Until(t, "the document service to settle every room", func() (string, bool) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		err := service.IdleForTest(ctx)
		return fmt.Sprint(err), err == nil
	})
}

func TestZZMainHoldOfTheCommentRowWrites(t *testing.T) {
	t.Run("room", func(t *testing.T) {
		handler, service, issue := zzServer(t)
		artifact := uploadIssueDocument(t, handler, issue.Key, "room.md", "Start.\n")
		peer := connectBrowserPeer(t, service, artifact.ID)
		testcleanup.Add(t, peer.close)
		zzIdle(t, service)
		takes := &zzTakes{}
		var started time.Time
		service.BeforeSettleStartForTest(func(string) {
			if started.IsZero() {
				started = time.Now()
			}
		})
		settled := make(chan struct{})
		var once sync.Once
		service.ZZAfterSettleTransaction(func(string) {
			takes.mu.Lock()
			takes.end = time.Now()
			takes.mu.Unlock()
			once.Do(func() { close(settled) })
		})
		store.ZZOwnerLocked = takes.taken
		defer func() { store.ZZOwnerLocked = nil }()
		peer.edit(t, func(current *pmdoc.Node) error {
			current.Children = zzCraftedDocument().Children
			return nil
		})
		select {
		case <-settled:
		case <-time.After(time.Minute):
			t.Fatal("no settlement ended within a minute")
		}
		zzIdle(t, service)
		store.ZZOwnerLocked = nil
		if takes.first.IsZero() {
			t.Fatal("the settlement took no owner lock")
		}
		fmt.Printf("ZZMAIN comment-while-spelling path=room hold_ms=%.1f took_ms=%.1f takes=%d\n",
			zzMS(takes.end.Sub(takes.first)), zzMS(takes.end.Sub(started)), takes.takes)
	})
	t.Run("upload", func(t *testing.T) {
		markdown, err := os.ReadFile(os.Getenv("ZZ_UPLOAD"))
		if err != nil {
			t.Fatal(err)
		}
		handler, service, issue := zzServer(t)
		artifact := uploadIssueDocument(t, handler, issue.Key, "crafted.md", "Start.\n")
		peer := connectBrowserPeer(t, service, artifact.ID)
		testcleanup.Add(t, peer.close)
		zzIdle(t, service)
		owner := "/api/v1/issues/" + issue.Key + "/artifacts"
		request := newDispatchRequest(t, http.MethodPost, owner, map[string]any{
			"name": "crafted.md", "content": string(markdown) + "\nReplaced.\n",
			"precondition": uploadBaseNamed(t, handler, owner, "crafted.md"),
		}, "alice")
		takes := &zzTakes{}
		store.ZZOwnerLocked = takes.taken
		started := time.Now()
		recorder := serveZZ(handler, request)
		ended := time.Now()
		store.ZZOwnerLocked = nil
		hold := time.Duration(0)
		if !takes.first.IsZero() {
			hold = ended.Sub(takes.first)
		}
		fmt.Printf("ZZMAIN comment-while-spelling path=upload status=%d hold_ms=%.1f took_ms=%.1f takes=%d bytes=%d\n",
			recorder.Code, zzMS(hold), zzMS(ended.Sub(started)), takes.takes, len(markdown))
	})
}

func zzMS(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func serveZZ(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

// The crafted document, as head's pmdoctest draws it.
type zzSource struct{ state uint64 }

func (s *zzSource) intn(n int) int {
	s.state += 0x9e3779b97f4a7c15
	z := s.state
	z = (z ^ z>>30) * 0xbf58476d1ce4e5b9
	z = (z ^ z>>27) * 0x94d049bb133111eb
	return int((z ^ z>>31) % uint64(n))
}

func (s *zzSource) pick(choices []string) string { return choices[s.intn(len(choices))] }

func zzCraftedDocument() *pmdoc.Node {
	source := zzSource{state: 11}
	titles := []string{"a\n<span>\n+ b", "a\n# b", "a\n10. b", "a\n```\nb", "a\n|-|-|\nb", "a\n- b"}
	codes := []string{"&\n``", "a\n```\nb", "x\n|-|-|\ny", "a``b", "a\n~~~", "```", "x\n|-|\ny\nz", "a | b\n|-|-|\nc"}
	htmls := []string{"<span>", "<b>\n</b>", "<pre title=\"a\n```\">", "<x\n# b>", "<a\n|-|-|\nb=\"c\">", "#\n", "<br>", "~~~"}
	texts := []string{" w ", " a | b ", " ", "x", " \\` ", "!", " *a* "}
	var nodes []*pmdoc.Node
	for range 300 {
		nodes = append(nodes, &pmdoc.Node{Type: "text", Text: source.pick(texts)})
		switch source.intn(3) {
		case 0:
			link := pmdoc.Mark{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(source.pick(titles))}}}
			nodes = append(nodes, &pmdoc.Node{Type: "text", Text: "x", Marks: []pmdoc.Mark{link}})
		case 1:
			nodes = append(nodes, &pmdoc.Node{Type: "text", Text: source.pick(codes), Marks: []pmdoc.Mark{{Type: "inlineCode"}}})
		default:
			nodes = append(nodes, &pmdoc.Node{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some(source.pick(htmls))}}})
		}
	}
	nodes = append(nodes, &pmdoc.Node{Type: "text", Text: " end"})
	doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: nodes},
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "after"}}},
	}}
	pmdoc.EnsureBlockIDs(doc)
	return doc
}
