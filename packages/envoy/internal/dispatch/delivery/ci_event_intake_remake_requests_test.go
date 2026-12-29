package delivery

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

type recordedRequests struct {
	sent   []string
	answer func(subject string) string
}

func (r *recordedRequests) RequestWithContext(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
	r.sent = append(r.sent, subject)
	return &nats.Msg{Subject: subject, Data: []byte(r.answer(subject))}, nil
}

// A dedicated lane's requests reach the server only for its own stream's info, its durable's info,
// the create its topology row sends and its durable's reset. A stream's create is refused, so the
// lane cannot make a stream even when the stream is missing at its create.
func TestADedicatedLanesRequestsPassOnlyItsOwnCalls(t *testing.T) {
	t.Parallel()
	for _, lane := range dedicatedLaneCases() {
		t.Run(lane.name, func(t *testing.T) {
			t.Parallel()
			row, err := dedicatedCIRow(lane.stream, lane.durable)
			if err != nil {
				t.Fatal(err)
			}
			next := &recordedRequests{answer: func(string) string { return `{}` }}
			requests := newDedicatedCIRequests(next, lane.stream, row.Consumers[0].Config)
			durable := lane.stream + "." + lane.durable
			passed := []string{
				"$JS.API.STREAM.INFO." + lane.stream,
				"$JS.API.CONSUMER.INFO." + durable,
				"$JS.API.CONSUMER.CREATE." + durable + "." + lane.subjects,
				"$JS.API.CONSUMER.RESET." + durable,
			}
			for _, subject := range passed {
				if _, err := requests.RequestWithContext(t.Context(), subject, nil); err != nil {
					t.Errorf("%s: %v, want it passed", subject, err)
				}
			}
			other := cievidence.ReceiptsStream
			if lane.stream == other {
				other = cievidence.CopiesStream
			}
			for _, subject := range []string{
				"$JS.API.STREAM.CREATE." + lane.stream,
				"$JS.API.STREAM.UPDATE." + lane.stream,
				"$JS.API.STREAM.DELETE." + lane.stream,
				"$JS.API.CONSUMER.CREATE." + durable,
				"$JS.API.CONSUMER.DURABLE.CREATE." + durable,
				"$JS.API.CONSUMER.CREATE." + durable + ".other.>",
				"$JS.API.CONSUMER.DELETE." + durable,
				"$JS.API.CONSUMER.PAUSE." + durable,
				"$JS.API.CONSUMER.RESET." + lane.stream + ".other",
				"$JS.API.STREAM.INFO." + other,
			} {
				if _, err := requests.RequestWithContext(t.Context(), subject, nil); !errors.Is(err, errCIRequestRefused) {
					t.Errorf("%s: %v, want refused", subject, err)
				}
			}
			if !slices.Equal(next.sent, passed) {
				t.Errorf("sent %q, want only %q", next.sent, passed)
			}

			missing := &recordedRequests{answer: func(subject string) string {
				if strings.HasPrefix(subject, "$JS.API.STREAM.INFO.") {
					return `{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`
				}
				return `{}`
			}}
			changes, _, err := reconcile.CreateOnly(t.Context(), newDedicatedCIRequests(missing, lane.stream, row.Consumers[0].Config), row)
			if !errors.Is(err, errCIRequestRefused) || len(changes) != 0 {
				t.Errorf("the create of %s with its stream missing made %+v and answered %v, want the stream's create refused", lane.durable, changes, err)
			}
			if want := []string{"$JS.API.STREAM.INFO." + lane.stream}; !slices.Equal(missing.sent, want) {
				t.Errorf("with the stream missing sent %q, want only %q", missing.sent, want)
			}
		})
	}
}
