package mergebot

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type orderProof struct {
	answer conflicts.ForwardMergeAnswer
	err    error
}

func (p orderProof) ForwardMerges(_ context.Context, req conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error) {
	answer := p.answer
	answer.Pair = req.Pairs[0]
	return conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{answer}}, p.err
}

type orderTokens struct{}

func (orderTokens) ContentsWriteToken(context.Context, string) (string, error) { return "token", nil }
func (orderTokens) ActionsWriteToken(context.Context, string) (string, error)  { return "token", nil }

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
			got, err := personOrderHeadCovered(t.Context(), "cybermonklabs/legion", "base", tc.from, tc.to, tc.proof, orderTokens{})
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("covered = %t, %v; want %t, error=%t", got, err, tc.want, tc.wantErr)
			}
		})
	}
}
