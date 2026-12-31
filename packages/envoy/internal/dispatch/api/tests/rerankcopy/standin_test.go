//go:build testhooks

package rerankcopy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
)

type savedVector struct {
	mu       sync.Mutex
	vector   []float32
	identity string
	calls    int
}

func (e *savedVector) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	if e.vector == nil {
		return nil, errors.New("rerankcopy: this search has no vector")
	}
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = e.vector
	}
	return out, nil
}
func (e *savedVector) Identity() string { return e.identity }
func (e *savedVector) Limits() embed.Limits {
	return embed.Limits{MaxBatchTexts: 96, MaxBatchBytes: 1 << 20, BackgroundTokensPerMinute: 1 << 30}
}
func (e *savedVector) take(vector []float32) (calls int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	calls, e.calls, e.vector = e.calls, 0, vector
	return calls
}

type fixedToken struct{}

func (fixedToken) Token(context.Context) (string, error) { return "stand-in", nil }

func hexHash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func textKey(query, document string) string {
	return hexHash([]byte(query + "\x00" + document))
}

type recordUse struct {
	Search, Arm, Hash string
}

type standIn struct {
	mu             sync.Mutex
	replay         map[string]float64
	bodies         map[string][]byte
	uses           []recordUse
	search, arm    string
	calls, missing int
}

func (s *standIn) at(search, arm string) (calls, missing int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	calls, missing = s.calls, s.missing
	s.search, s.arm, s.calls, s.missing = search, arm, 0, 0
	return calls, missing
}

func answer(r *http.Request, status int, body []byte) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(body)), ContentLength: int64(len(body)), Request: r, Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1}
}

type rankedResult struct {
	Index int     `json:"index"`
	Score float64 `json:"relevance_score"`
}

func (s *standIn) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	_ = r.Body.Close()
	if err != nil {
		return nil, err
	}
	var request struct {
		Query     string   `json:"query"`
		Documents []string `json:"documents"`
	}
	if json.Unmarshal(body, &request) != nil || r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/models/v1/rerank") {
		return answer(r, http.StatusBadRequest, []byte(`{}`)), nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	results := make([]rankedResult, len(request.Documents))
	if s.replay == nil {
		hash := hexHash(body)
		if _, seen := s.bodies[hash]; !seen {
			s.bodies[hash] = body
		}
		s.uses = append(s.uses, recordUse{Search: s.search, Arm: s.arm, Hash: hash})
		for i := range results {
			results[i] = rankedResult{Index: i, Score: 1 - float64(i)/float64(len(results)+1)}
		}
	} else {
		for i, document := range request.Documents {
			score, found := s.replay[textKey(request.Query, document)]
			if !found {
				s.missing++
				return answer(r, http.StatusServiceUnavailable, []byte(`{}`)), nil
			}
			results[i] = rankedResult{Index: i, Score: score}
		}
		sort.SliceStable(results, func(a, b int) bool { return results[a].Score > results[b].Score })
	}
	out, _ := json.Marshal(map[string]any{"results": results})
	return answer(r, http.StatusOK, out), nil
}

func projectOf(owner string) string {
	key, number, found := strings.Cut(owner, "-")
	if found && number != "" && strings.IndexFunc(number, func(r rune) bool { return !unicode.IsDigit(r) }) < 0 {
		return key
	}
	return owner
}

type guarded struct {
	inner   rerank.Reranker
	leftOut map[string]bool
	mu      sync.Mutex
	blocked int
}

func (g *guarded) Identity() string { return g.inner.Identity() }

func (g *guarded) Rerank(ctx context.Context, query string, inputs []rerank.Input) ([]int, error) {
	bad := 0
	for _, in := range inputs {
		if g.leftOut[projectOf(in.OwnerKey)] {
			bad++
		}
	}
	if bad > 0 {
		g.mu.Lock()
		g.blocked += bad
		g.mu.Unlock()
		return nil, errors.New("rerankcopy: a text of a left-out project")
	}
	return g.inner.Rerank(ctx, query, inputs)
}

func (g *guarded) take() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	blocked := g.blocked
	g.blocked = 0
	return blocked
}
