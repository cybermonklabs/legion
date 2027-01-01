package envoy

import (
	"context"
	"log/slog"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const listenerRoleSendsFixture = "packages/envoy/cmd/listener/testdata/dispatch-role-sends.json"

type askedRoleService struct{ body []byte }

func (s *askedRoleService) MaxPayload() int64 { return 0 }

func (s *askedRoleService) Request(_ context.Context, body []byte, _ func() bool) (envoybus.RoleServiceAnswer, error) {
	s.body = body
	return envoybus.RoleServiceAnswer{}, envoybus.ErrNobodyListens
}

// The role service hands each of these requests to a listener, whose test of this file reads them as it does then.
func TestTheListenersRoleSendsAreWhatDispatchWrites(t *testing.T) {
	t.Parallel()
	const role = "INFRA.reviewer"
	claim, err := contracts.RoleClaimOf(role)
	if err != nil {
		t.Fatal(err)
	}
	caller, err := NewRoleCaller("example-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	send := func(item contracts.Envelope, publicationID string) (rolesend.Answer, []byte) {
		asked := &askedRoleService{}
		answer := NewRoleSender(caller, asked, clock.Real(), slog.New(slog.DiscardHandler)).Send(testwait.Context(t), rolesend.Request{
			Role: role, Envelope: item, PublicationID: publicationID, Projects: []string{"INFRA"},
		})
		return answer, asked.body
	}

	post := contracts.Envelope{
		EventID: "role-send-post", Source: "dispatch",
		SourceEventID: envoybus.DispatchPostEventID(listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: frameComment}),
		Topic:         contracts.RoleTopicPrefix + role, DedupeKey: envoybus.PublishDedupePrefix + "role-send-post",
		IssuedAt: frameCreated.UnixMilli(), PayloadSummary: "a person's comment", TraceID: "role-send-trace",
	}
	event := post
	event.EventID, event.SourceEventID, event.DedupeKey, event.PayloadSummary = "dispatch-4711", "4711", "dispatch.event.4711", "an issue's event"
	small, misnumbered, unnumbered := event, event, event
	small.Payload = `{"payload_omitted":true}`
	misnumbered.SourceEventID, unnumbered.SourceEventID = "not-a-number", ""

	written := map[string]string{}
	for _, row := range []struct {
		name          string
		item          contracts.Envelope
		publicationID string
	}{
		{"a post", post, post.DedupeKey},
		{"an event", event, event.DedupeKey},
		{"an event's small copy", small, small.DedupeKey},
		{"an event that is kept again", event, envoybus.KeptAttemptMsgID(event.DedupeKey, claim.Key, 2)},
		{"a post that is kept again", post, envoybus.KeptAttemptMsgID(post.DedupeKey, claim.Key, 3)},
		{"the control: an event whose origin is no number", misnumbered, misnumbered.DedupeKey},
	} {
		_, body := send(row.item, row.publicationID)
		written[row.name] = string(body)
	}
	holdListenerFixture(t, listenerRoleSendsFixture, written)

	answer, body := send(unnumbered, unnumbered.DedupeKey)
	if want := (rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}); answer != want {
		t.Errorf("Dispatch's sender answers %+v for an event without its number, want %+v", answer, want)
	}
	if body != nil {
		t.Errorf("Dispatch sent %s for an event without its number, want nothing", body)
	}
}
