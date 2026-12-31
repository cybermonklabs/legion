//go:build testhooks

package delivery_test

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAStandInKeepsThePairsOrderAndHidesTheCommit(t *testing.T) {
	t.Parallel()
	low, high := "a1b2"+strings.Repeat("7", 35)+"1", "a1b2"+strings.Repeat("7", 35)+"2"
	other := "c3d4" + strings.Repeat("5", 36)
	longLow, longHigh := "e5f6"+strings.Repeat("9", 59)+"1", "e5f6"+strings.Repeat("9", 59)+"2"
	for _, row := range []struct {
		name, from, to string
		hidden         []string
	}{
		{"no commit", low, other, nil},
		{"from", low, other, []string{low}},
		{"to", low, other, []string{other}},
		{"both", other, low, []string{other, low}},
		{"both, which share all but their last digit", high, low, []string{high, low}},
		{"one that shares all but its last digit with the other", low, high, []string{low}},
		{"one commit twice", low, low, []string{low}},
		{"both of a SHA-256 repository", longLow, longHigh, []string{longLow, longHigh}},
	} {
		t.Run(row.name, func(t *testing.T) {
			hidden := map[string]bool{}
			for _, commit := range row.hidden {
				hidden[commit] = true
			}
			for range 20 {
				sent := api.ForwardMergeStandInsForTest(conflicts.ForwardMergePair{From: row.from, To: row.to}, hidden)
				if cmp.Compare(sent.From, sent.To) != cmp.Compare(row.from, row.to) {
					t.Fatalf("%s and %s were sent as %+v, which sorts another way", row.from, row.to, sent)
				}
				for _, side := range []struct{ requested, sent string }{{row.from, sent.From}, {row.to, sent.To}} {
					if !hidden[side.requested] {
						if side.sent != side.requested {
							t.Fatalf("the visible commit %s was sent as %s", side.requested, side.sent)
						}
						continue
					}
					if side.sent == side.requested || len(side.sent) != len(side.requested) || !commitid.Valid(side.sent) || side.sent[:4] != side.requested[:4] {
						t.Fatalf("the hidden commit %s was sent as %s, want another whole ID of its length and leading digits", side.requested, side.sent)
					}
				}
			}
		})
	}
}

func TestTheForwardMergeReadServesNothingOfAStandIn(t *testing.T) {
	t.Parallel()
	rig := newForwardItemsRig(t, "open")
	commit := rig.tips["open"]
	apitest.WriteHeadOf(t, rig.database, "Acme/Widgets", 1, "HIDE-1", apitest.PrEventOf("opened", commit, 0))
	target := forwardMergePath("Acme", "Widgets", forwardItemsDefault, rig.from, commit)

	read := func(t *testing.T, answer func(ctx context.Context, asked int, request conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error)) (*httptest.ResponseRecorder, []string) {
		t.Helper()
		var mu sync.Mutex
		var sent []string
		worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var request conflicts.ForwardMergeRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Pairs) != 1 {
				t.Errorf("the conflict worker was sent %+v (%v), want one pair", request, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			sent = append(sent, request.Pairs[0].To)
			asked := len(sent)
			mu.Unlock()
			response, err := answer(r.Context(), asked, request)
			if err != nil {
				t.Errorf("answer request %d: %v", asked, err)
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			if err := json.NewEncoder(w).Encode(response); err != nil {
				t.Error(err)
			}
		}))
		testcleanup.Add(t, worker.Close)
		serving := rig.serving
		serving.ConflictWorker = conflicts.NewClient(worker.URL, worker.Client())
		handler, _, _ := testserver.NewTestServer(t, serving)
		got := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "carol")
		mu.Lock()
		defer mu.Unlock()
		drawn := map[string]bool{commit: true}
		for _, id := range sent {
			if drawn[id] {
				t.Errorf("the conflict worker was sent %s, want an ID that is neither the hidden commit nor one sent before", id)
			}
			drawn[id] = true
			if strings.Contains(got.Body.String(), id) {
				t.Errorf("the answer names what the conflict worker was sent, %s: %s", id, got.Body.String())
			}
		}
		return got, sent
	}
	readAsCommit := func(request conflicts.ForwardMergeRequest) conflicts.ForwardMergeResponse {
		return conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
			Pair: request.Pairs[0], ForwardMergeOnly: true, BaseMergesOnly: true, ConflictMerges: []string{},
		}}}
	}

	t.Run("a stand-in that is a commit is drawn again", func(t *testing.T) {
		got, sent := read(t, func(ctx context.Context, asked int, request conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error) {
			if asked == 1 {
				return readAsCommit(request), nil
			}
			return rig.serving.ConflictWorker.ForwardMerges(ctx, request)
		})
		wantSameForwardMerge(t, "the second stand-in", got, "a repository that lacks the commit",
			apitest.DispatchRequest(t, rig.missing, http.MethodGet, target, nil, "alice"))
		if len(sent) != 2 {
			t.Errorf("the conflict worker was asked %d times, want 2", len(sent))
		}
	})

	t.Run("a worker that reads every ID as a commit is asked five times", func(t *testing.T) {
		got, sent := read(t, func(_ context.Context, _ int, request conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error) {
			return readAsCommit(request), nil
		})
		if answer := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, got); got.Code != http.StatusOK || answer.Read || answer.ForwardMergeOnly || answer.BaseMergesOnly ||
			answer.ConflictMerges != nil || answer.Reason == "" || answer.Base != rig.base || answer.From != rig.from || answer.To != commit {
			t.Errorf("answered %d %s, want read=false with a reason and the requested pair", got.Code, got.Body.String())
		}
		if len(sent) != 5 {
			t.Errorf("the conflict worker was asked %d times, want 5", len(sent))
		}
	})

	t.Run("a reason is cut after the requested commit is back in it", func(t *testing.T) {
		got, _ := read(t, func(_ context.Context, _ int, request conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error) {
			pair := request.Pairs[0]
			return conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{Pair: pair, Error: strings.Repeat("x", 1004) + pair.To}}}, nil
		})
		want := "the conflict worker could not read the pair: " + strings.Repeat("x", 1004) + commit[:20] +
			"… (conflict worker's error, cut to its first 1024 of 1044 bytes)"
		if answer := apitest.DecodeStrict[api.ForwardMergesResponseForTest](t, got); answer.Read || answer.Reason != want {
			t.Errorf("answered %d %s, want the reason %q", got.Code, got.Body.String(), want)
		}
	})
}
