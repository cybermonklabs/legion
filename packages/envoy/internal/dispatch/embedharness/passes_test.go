package embedharness

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// countingClient is a candidate's client that answers each text a vector of two floats holding
// the text's length, records each call's texts, and fails the calls of failures, in order, before
// it answers one.
type countingClient struct {
	limits embed.Limits

	mu       sync.Mutex
	calls    [][]string
	failures []error
}

func (c *countingClient) Identity() string     { return "counting" }
func (c *countingClient) Limits() embed.Limits { return c.limits }

func (c *countingClient) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, slices.Clone(texts))
	if len(c.failures) > 0 {
		err := c.failures[0]
		c.failures = c.failures[1:]
		return nil, err
	}
	vectors := make([][]float32, len(texts))
	for index, text := range texts {
		vectors[index] = []float32{float32(len(text)), 1}
	}
	return vectors, nil
}

// throttled is a failure a client marks as its model service's throttle (embed.IsThrottled).
type throttled struct{}

func (throttled) Error() string   { return "too many requests" }
func (throttled) Throttled() bool { return true }

// TestEmbedTextsKeepsToTheClientsLimitsAndTriesAThrottledCallAgain holds the harness's calls to
// what a candidate's client allows: each call holds at most the client's texts and bytes, the
// vectors come back in the texts' order whatever order the calls end in, a call the service
// throttles is sent again, and any other failure ends the run with no text in its error.
func TestEmbedTextsKeepsToTheClientsLimitsAndTriesAThrottledCallAgain(t *testing.T) {
	t.Parallel()
	texts := []string{"a", "bb", "ccc", "dddd", strings.Repeat("e", 20), "f", "gg"}
	client := &countingClient{limits: embed.Limits{MaxBatchTexts: 3, MaxBatchBytes: 8}, failures: []error{throttled{}}}
	vectors, err := EmbedTexts(context.Background(), client, 2, texts, embed.InputDocument, NewPace(client.Limits()), 1)
	if err != nil {
		t.Fatal(err)
	}
	for index, text := range texts {
		if len(vectors[index]) != 2 || vectors[index][0] != float32(len(text)) {
			t.Errorf("text %d came back as %v, want the vector of a text of %d bytes", index, vectors[index], len(text))
		}
	}
	// The first call is throttled and sent again. Three texts fill a call; the fourth cannot share
	// one with the twenty-byte text, which is a call of its own past the byte budget; the rest fit.
	want := [][]string{{"a", "bb", "ccc"}, {"a", "bb", "ccc"}, {"dddd"}, {texts[4]}, {"f", "gg"}}
	if !slices.EqualFunc(client.calls, want, func(a, b []string) bool { return slices.Equal(a, b) }) {
		t.Errorf("the client was called with %q, want %q", client.calls, want)
	}

	refused := &countingClient{limits: embed.Limits{MaxBatchTexts: 3}, failures: []error{errors.New("the service refused the request")}}
	if _, err := EmbedTexts(context.Background(), refused, 2, texts, embed.InputDocument, NewPace(refused.Limits()), 2); err == nil || strings.Contains(err.Error(), texts[4]) {
		t.Errorf("a failure that is no throttle answered %v, want the run ended with an error that names no text", err)
	}
	if _, err := EmbedTexts(context.Background(), &countingClient{limits: embed.Limits{MaxBatchTexts: 3}}, 3, texts, embed.InputDocument, NewPace(embed.Limits{}), 1); err == nil || !strings.Contains(err.Error(), "the candidate's size is 3") {
		t.Errorf("vectors of another size than the candidate's answered %v, want them refused", err)
	}
}

// TestTheRankingKeepsOneRowAnItemInTheProjectsItsQueryNames holds a Ranking to the two rules of a
// meaning list: an item is one row, at its nearest passage, with that passage's block, also where
// its passages come in several calls, as a read of a vector set hands them; and a query narrowed
// to a project ranks that project's items alone.
func TestTheRankingKeepsOneRowAnItemInTheProjectsItsQueryNames(t *testing.T) {
	t.Parallel()
	ranking, err := NewRanking([]RankedQuery{{Vector: []float32{1, 0}}, {Vector: []float32{2, 0}, Project: "BETA"}})
	if err != nil {
		t.Fatal(err)
	}
	document := RankedItem{Item: Item{Kind: KindDocument, ID: "d1"}, Project: "ACME", Owner: "ACME-1"}
	if err := ranking.Add(document, [][]float32{{0, 3}, {4, 3}, {1, 1}}, []string{"b1", "b2", "b3"}); err != nil {
		t.Fatal(err)
	}
	issue := RankedItem{Item: Item{Kind: KindIssue, ID: "BETA-1"}, Project: "BETA", Owner: "BETA-1"}
	if err := ranking.Add(issue, [][]float32{{3, 4}}, []string{""}); err != nil {
		t.Fatal(err)
	}
	every := ranking.Rows(0)
	if len(every) != 2 || every[0].Item != document.Item || every[0].BlockID != "b2" || every[0].Owner != "ACME-1" || every[0].Similarity < 0.799 || every[0].Similarity > 0.801 ||
		every[1].Item != issue.Item || every[1].Similarity < 0.599 || every[1].Similarity > 0.601 {
		t.Errorf("the query of every project ranks %+v, want the document at 0.8 by its second passage, then the issue at 0.6", every)
	}
	if narrowed := ranking.Rows(1); len(narrowed) != 1 || narrowed[0].Item != issue.Item {
		t.Errorf("the query narrowed to BETA ranks %+v, want BETA's issue alone", narrowed)
	}
	// The document again, one passage a call: a farther passage leaves its row where it was, and a
	// nearer one moves it, and the document stays one row.
	for _, passage := range []struct {
		vector []float32
		block  string
	}{{[]float32{0, 1}, "b4"}, {[]float32{3, 1}, "b5"}, {[]float32{1, 1}, "b6"}} {
		if err := ranking.Add(document, [][]float32{passage.vector}, []string{passage.block}); err != nil {
			t.Fatal(err)
		}
	}
	if again := ranking.Rows(0); len(again) != 2 || again[0].Item != document.Item || again[0].BlockID != "b5" || again[0].Similarity < 0.948 || again[0].Similarity > 0.949 || again[1].Item != issue.Item {
		t.Errorf("the query of every project ranks %+v after the document's passages came one a call, want the document once, at 0.949 by its passage b5, then the issue", again)
	}
	if err := ranking.Add(issue, [][]float32{{1, 2, 3}}, []string{""}); err == nil {
		t.Error("a vector of another size than the queries' was ranked")
	}
}

// TestParseCandidatesRefusesWhatNoRunCanMeasure holds the reading of a run's candidates: the
// defaults a candidate takes, and each list no run can measure.
func TestParseCandidatesRefusesWhatNoRunCanMeasure(t *testing.T) {
	t.Parallel()
	candidates, err := ParseCandidates("name=embed-v4,kind=azure,endpoint=https://example.invalid/models,deployment=embed-v-4-0,tokens_per_minute=3000000,current=true\n" +
		"name=embed-v5,kind=azure,endpoint=https://example.invalid/models,deployment=embed-v-5-pro,query_deployment=embed-v-5-fast,size=1024,tokens_per_minute=1000,steps=new\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []Candidate{
		{Name: "embed-v4", Kind: "azure", Endpoint: "https://example.invalid/models", Deployment: "embed-v-4-0", Size: embed.DefaultDimension, TokensPerMinute: 3000000, Current: true, Steps: StepsAll},
		{Name: "embed-v5", Kind: "azure", Endpoint: "https://example.invalid/models", Deployment: "embed-v-5-pro", QueryDeployment: "embed-v-5-fast", Size: 1024, TokensPerMinute: 1000, Steps: StepsNew},
	}
	if !slices.Equal(candidates, want) {
		t.Errorf("the candidates read as %+v, want %+v", candidates, want)
	}
	if _, err := NewClient(candidates[0], SignIn{}); err == nil || !strings.Contains(err.Error(), "keyless Azure sign-in") {
		t.Errorf("an azure candidate with no sign-in built a client: %v", err)
	}
	for name, lines := range map[string]string{
		"no candidate":                  "",
		"no candidate marked current":   "name=a,kind=dev",
		"two candidates marked current": "name=a,kind=dev,current=true\nname=b,kind=dev,current=true",
		"a name twice":                  "name=a,kind=dev,current=true\nname=a,kind=dev",
		"a name a label cannot hold":    "name=a.b,kind=dev,current=true",
		"a kind no client is built by":  "name=a,kind=bedrock,current=true",
		"a key no candidate has":        "name=a,kind=dev,current=true,model=x",
		"a size that is no number":      "name=a,kind=dev,current=true,size=large",
		"steps no run measures":         "name=a,kind=dev,current=true,steps=some",
	} {
		if _, err := ParseCandidates(lines); err == nil {
			t.Errorf("%s: the candidates were read", name)
		}
	}
}
