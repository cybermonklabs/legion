package mergebot

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// orderProof answers each order pair with answer, or err, and keeps the token each request
// fetched with.
type orderProof struct {
	answer  conflicts.ForwardMergeAnswer
	err     error
	fetched *[]string
}

func (p orderProof) ForwardMerges(_ context.Context, req conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error) {
	if p.fetched != nil {
		*p.fetched = append(*p.fetched, req.FetchToken)
	}
	answer := p.answer
	answer.Pair = req.Pairs[0]
	return conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{answer}}, p.err
}

type orderTokens struct{}

func (orderTokens) ContentsWriteToken(context.Context, string) (string, error) { return "write", nil }
func (orderTokens) WorkflowsWriteToken(context.Context, string) (string, error) {
	return "workflows", nil
}
func (orderTokens) FetchToken(context.Context, string) (string, error)      { return "read", nil }
func (orderTokens) StagingGranted(context.Context, string, ...string) error { return nil }

// The coverage check only fetches, so the worker fetches with the read token (FetchToken), never a
// write token of the App the bot writes as.
func TestPersonOrderHeadCoverage(t *testing.T) {
	for _, tc := range []struct {
		name, from, to string
		proof          orderProof
		want, wantErr  bool
	}{
		{name: "same head", from: "a", to: "a", want: true},
		{name: "base merge", from: "a", to: "b", proof: orderProof{answer: conflicts.ForwardMergeAnswer{BaseMergesOnly: true}}, want: true},
		{name: "ordinary commit", from: "a", to: "b"},
		{name: "worker unavailable", from: "a", to: "b", proof: orderProof{err: errors.New("unavailable")}, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var fetched []string
			tc.proof.fetched = &fetched
			got, err := personOrderHeadCovered(t.Context(), "cybermonklabs/legion", "base", tc.from, tc.to, tc.proof, orderTokens{})
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("covered = %t, %v; want %t, error=%t", got, err, tc.want, tc.wantErr)
			}
			for _, token := range fetched {
				if token != "read" {
					t.Errorf("the worker fetched with %q, want the read token", token)
				}
			}
		})
	}
}
