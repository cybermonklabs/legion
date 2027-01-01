//go:build natslive

package presence_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestEachRefusedRequestOfThePresenceBucketWritesItsLine(t *testing.T) {
	first, _, _ := instanceVectors(t)
	listed := infoPage(1, 0, subjectsPerPage, "n1", first.Key)
	gone := `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`
	read := func(ctx context.Context, s *standIn) error {
		_, err := presence.ReadSession(ctx, s.client, "ses_a")
		return err
	}
	stop := func(ctx context.Context, s *standIn) error {
		_, err := presence.StopIf(ctx, s.client, "ses_a", presence.StopConditions{
			ClientInstanceID: first.record(t).ClientInstanceID, Revision: 7, EndedAt: time.Now().Add(time.Minute),
		})
		return err
	}
	for _, row := range []struct {
		name       string
		request    func(context.Context, *standIn) error
		unreadable []string
		pages      []string
		answers    bool
		want       []eventlinetest.APIError
	}{
		{"a record that left before its read, which the caller never learns", read, []string{"$KV." + native.PresenceBucket + "." + first.Key}, []string{listed, infoPage(0, 0, subjectsPerPage, "n1")}, true,
			[]eventlinetest.APIError{{Family: "STREAM.MSG.GET", Caller: "leaderMessages", Code: 10037}}},
		{"a key list of no stream", read, nil, []string{gone}, false, []eventlinetest.APIError{{Family: "STREAM.INFO", Caller: "leaderPage", Code: 10059}}},
		{"the look for the stream after a delete that nothing answered", stop, nil, []string{listed, gone}, false, []eventlinetest.APIError{{Family: "STREAM.INFO", Caller: "StopIf", Code: 10059}}},
		{"control: a delete that nothing answered while the stream stands", stop, nil, []string{listed, listed}, false, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			lines := eventlinetest.Install(t, eventline.Listener, "presence-errors", time.Hour)
			s := startStandIn(t)
			s.unreadable = row.unreadable
			s.serve(t, row.pages...)
			if err := row.request(testnats.Context(t), s); (err == nil) != row.answers {
				t.Fatalf("the request answered the error %v, want an answer: %t", err, row.answers)
			}
			if got := lines.APIErrors(t); !slices.Equal(got, row.want) {
				t.Fatalf("the request wrote the API error lines %+v, want %+v", got, row.want)
			}
		})
	}
}
