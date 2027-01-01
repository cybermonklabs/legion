package onesource_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/loadtest/onesource"
	"github.com/sjawhar/envoy/loadtest/signin"
)

type board struct {
	mu       sync.Mutex
	comments map[string]string
	open     map[string]bool
	runs     map[string]string
	word     string
	refuses  string
	touched  []string
}

func (b *board) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var body struct {
		Actor struct{ ID string }
		Ops   []struct{ Find, With string }
	}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	who := r.Header.Get("X-Dispatch-User") + body.Actor.ID
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	kind, id, last := parts[2], parts[min(3, len(parts)-1)], parts[len(parts)-1]
	made := func() string { return uuid.NewString() }
	answer := func(status int, id string) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
	}
	switch {
	case b.refuses != "" && strings.HasSuffix(r.Method+" "+r.URL.Path, b.refuses):
		answer(http.StatusInternalServerError, "")
	case kind == "issues" && last == "comments", kind == "artifacts" && last == "comments":
		id := made()
		b.comments[id], b.touched = who, append(b.touched, parts[3])
		answer(http.StatusCreated, id)
	case last == "asks":
		id := made()
		b.open[id], b.touched = true, append(b.touched, parts[3])
		answer(http.StatusCreated, id)
	case last == "going-requests":
		answer(http.StatusCreated, made())
	case last == "going-runs":
		id := made()
		b.runs[id] = who
		answer(http.StatusCreated, id)
	case kind == "going-runs" && b.runs[id] == who:
		delete(b.runs, id)
		answer(http.StatusOK, id)
	case kind == "artifacts" && last == "edits" && body.Ops[0].Find == b.word:
		b.word = body.Ops[0].With
		answer(http.StatusOK, "")
	case kind == "comments" && b.comments[id] == who && r.Method == http.MethodDelete:
		delete(b.comments, id)
		w.WriteHeader(http.StatusNoContent)
	case kind == "comments" && b.comments[id] != "" && r.Method != http.MethodDelete:
		answer(http.StatusOK, id)
	case kind == "asks" && b.open[id] && slices.Contains([]string{"resolve", "answer"}, last):
		delete(b.open, id)
		answer(http.StatusOK, id)
	case kind == "asks" && b.open[id] && len(parts) == 6:
		w.WriteHeader(http.StatusNoContent)
	default:
		answer(http.StatusNotFound, "")
	}
}

func shopOn(t *testing.T, b *board) *onesource.Shop {
	t.Helper()
	b.comments, b.open, b.runs, b.word = map[string]string{}, map[string]bool{}, map[string]string{}, "alpha"
	server := httptest.NewServer(b)
	t.Cleanup(server.Close)
	return &onesource.Shop{
		Client: onesource.NewClient(server.URL, "", &signin.People{}), Issues: []string{"ONE-1", "ONE-2"}, Documents: []string{"a-document"},
		Person: "writer@here.invalid", People: []string{"first@here.invalid", "second@here.invalid"}, Session: "a-session", Marked: "the-marked",
	}
}

func TestTheWritesAnswerAndLeaveNothingBehind(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := &board{}
	shop := shopOn(t, b)
	writes := onesource.Writes()
	if len(writes) != 18 {
		t.Errorf("%d writes; want the 18 of the check", len(writes))
	}
	for _, write := range writes {
		calls, err := write.Make(ctx, shop, 3)
		if err != nil {
			t.Fatalf("%s: %v", write.Name, err)
		}
		for i, call := range calls {
			answer, err := shop.Client.Do(ctx, call)
			if err != nil {
				t.Fatalf("%s, number %d: %v", write.Name, i+1, err)
			}
			shop.Made(call, answer)
		}
	}
	if len(b.comments) == 0 || len(b.open) == 0 || len(b.runs) == 0 {
		t.Fatalf("%d comments, %d questions, %d runs stand before the clean; the test shows nothing", len(b.comments), len(b.open), len(b.runs))
	}
	if left, err := shop.Clean(ctx); err != nil || left != 0 {
		t.Errorf("the clean leaves %d: %v", left, err)
	}
	if len(b.comments) > 0 || len(b.open) > 0 || len(b.runs) > 0 {
		t.Errorf("%d comments, %d questions, %d runs are left", len(b.comments), len(b.open), len(b.runs))
	}
	for _, place := range b.touched {
		if !slices.Contains([]string{"ONE-1", "ONE-2", "a-document"}, place) {
			t.Errorf("a write went to %s, which is none of the shop's", place)
		}
	}
}

func TestTheTimeOfAShortAnswerEndsWithItsFirstByte(t *testing.T) {
	t.Parallel()
	const open = time.Second
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.(http.Flusher).Flush()
		time.Sleep(open)
	}))
	defer server.Close()
	people, err := signin.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	acts := &onesource.Acts{Client: onesource.NewClient(server.URL, "token", people)}
	began := time.Now()
	if err := onesource.Stream(context.Background(), acts, "a-person@one.example", "1"); err != nil {
		t.Fatal(err)
	}
	if all, done := time.Since(began), acts.Done(); len(done) != 1 || done[0].Took > all-open/2 {
		t.Errorf("the acts are %+v, of a request that lasted %s and was open for %s after its first byte", done, all, open)
	}
}

func TestAWriteWithNoIssueRunsOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := &board{}
	shop := shopOn(t, b)
	for _, write := range onesource.Writes() {
		b.touched = nil
		calls, err := write.Make(ctx, shop, 1)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := shop.Client.Do(ctx, calls[0]); err != nil {
			t.Fatal(err)
		}
		onIssue := slices.ContainsFunc(b.touched, func(place string) bool { return strings.HasPrefix(place, "ONE-") })
		if write.Once == onIssue {
			t.Errorf("%s runs once: %v, and goes to an issue: %v", write.Name, write.Once, onIssue)
		}
	}
}

func TestACleanSaysHowMuchItLeaves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	b := &board{}
	shop := shopOn(t, b)
	for _, write := range onesource.Writes() {
		if _, err := write.Make(ctx, shop, 2); err != nil {
			t.Fatal(err)
		}
	}
	b.refuses = "/resolve"
	left, err := shop.Clean(ctx)
	if err == nil || left != len(b.open) || left == 0 {
		t.Errorf("%d left, %v; want the %d questions that the server would not close", left, err, len(b.open))
	}
}
