//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// On a real nats-server holding the notification stream made with the bus's own subjects,
// Dispatch's user runs its CI intake's durable dispatch-ci and publishes a repair message on
// GitHub's lane. It creates the durable with several filter subjects, on the create subject that
// names no filter and with action create, and reads its info. It publishes a repository's CI repair
// message, which the stream acknowledges, pulls that message from dispatch-ci and acknowledges it,
// and the durable then shows the acknowledgement: nothing waits for one, and its acknowledgement
// floor is the message's stream sequence. The control is the same grant with GitHub's lane put
// back on its publish deny, as Dispatch's grant held it before: the server refuses that user the
// same repair publish by name. The control publishes first, so a deny that stopped nothing fails
// the test at the wait for its refusal, and the stream holds Dispatch's repair message alone.
func TestDispatchsUserRunsItsCIDurableAndPublishesRepairMessagesOnGitHubsLane(t *testing.T) {
	t.Parallel()
	const durable = bus.DispatchCIDurable
	repair := contracts.GithubCIRepairSubject("octo-org", "octo-repo")
	dispatchGrant := natsgrant.Dispatch("example-dispatch")
	deniedGrant := natsgrant.Dispatch("example-dispatch")
	deniedGrant.PublishDeny = append(slices.Clone(deniedGrant.PublishDeny), contracts.GithubTopicPrefix+">")
	dispatchSeed, dispatchPublic := testnats.User(t)
	deniedSeed, deniedPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: dispatchPublic, Grant: streamNamesServerGrant(dispatchGrant)},
		testnats.GrantedUser{Public: deniedPublic, Grant: streamNamesServerGrant(deniedGrant)},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream client: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Replicas: 1, Storage: natsgo.FileStorage,
	}); err != nil {
		t.Fatalf("make %s: %v", bus.Stream, err)
	}

	// Control: GitHub's lane on the deny refuses the repair publish by name.
	denied, deniedRefusals := streamNamesConnection(t, server.URL(), deniedSeed, "dispatch with GitHub's lane denied")
	if err := denied.Publish(repair, []byte(`{"from":"denied"}`)); err != nil {
		t.Fatalf("dispatch with GitHub's lane denied: publish %s: %v", repair, err)
	}
	if err := denied.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("dispatch with GitHub's lane denied: flush: %v", err)
	}
	for {
		err := testwait.Receive(t, "the refusal of "+repair+" under GitHub's lane on the deny", deniedRefusals)
		if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+repair+`"`) {
			break
		}
		t.Logf("dispatch with GitHub's lane denied: another asynchronous error: %v", err)
	}

	conn, refusals := streamNamesConnection(t, server.URL(), dispatchSeed, "dispatch")
	filters := contracts.DispatchCIFilterSubjects()
	if len(filters) < 2 {
		t.Fatalf("contracts.DispatchCIFilterSubjects() = %q, want several filter subjects", filters)
	}
	create, err := json.Marshal(struct {
		Stream string                `json:"stream_name"`
		Config natsgo.ConsumerConfig `json:"config"`
		Action string                `json:"action"`
	}{
		Stream: bus.Stream,
		Config: natsgo.ConsumerConfig{
			Durable:        durable,
			FilterSubjects: filters,
			AckPolicy:      natsgo.AckExplicitPolicy,
			DeliverPolicy:  natsgo.DeliverAllPolicy,
		},
		Action: "create",
	})
	if err != nil {
		t.Fatal(err)
	}
	var made dispatchCIConsumerAnswer
	decodeDispatchCI(t, dispatchCIRequest(t, conn, refusals, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+durable, create), &made)
	if made.Error != nil {
		t.Fatalf("the create of %s answered %+v", durable, made.Error)
	}
	info := dispatchCIInfo(t, conn, refusals, durable)
	if !slices.Equal(slices.Sorted(slices.Values(info.Config.FilterSubjects)), slices.Sorted(slices.Values(filters))) {
		t.Fatalf("%s holds filter subjects %q, want %q", durable, info.Config.FilterSubjects, filters)
	}

	body := []byte(`{"from":"dispatch"}`)
	var published struct {
		Stream   string           `json:"stream"`
		Sequence uint64           `json:"seq"`
		Error    *natsgo.APIError `json:"error"`
	}
	decodeDispatchCI(t, dispatchCIRequest(t, conn, refusals, repair, body), &published)
	if published.Error != nil || published.Stream != bus.Stream || published.Sequence == 0 {
		t.Fatalf("the stored publish of %s was acknowledged %+v, want a sequence of %s", repair, published, bus.Stream)
	}

	pulled := dispatchCIRequest(t, conn, refusals, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+durable, []byte(`{"batch":1,"expires":10000000000}`))
	if status := pulled.Header.Get("Status"); status != "" {
		t.Fatalf("the pull of %s answered status %s %s, want the repair message", durable, status, pulled.Header.Get("Description"))
	}
	if string(pulled.Data) != string(body) || !strings.HasPrefix(pulled.Reply, "$JS.ACK."+bus.Stream+"."+durable+".") {
		t.Fatalf("the pull of %s delivered %q with reply %q, want %q to acknowledge on %s's own subjects", durable, pulled.Data, pulled.Reply, body, durable)
	}
	// A synchronous acknowledgement: the server answers it once it has taken it.
	dispatchCIRequest(t, conn, refusals, pulled.Reply, []byte("+ACK"))
	testwait.Until(t, durable+" to show the acknowledgement of stream sequence "+strconv.FormatUint(published.Sequence, 10), func() (natsgo.ConsumerInfo, bool) {
		info := dispatchCIInfo(t, conn, refusals, durable)
		return info, info.NumAckPending == 0 && info.AckFloor.Stream == published.Sequence && info.AckFloor.Consumer == 1
	})

	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	if stream.State.Msgs != 1 || stream.State.LastSeq != published.Sequence {
		t.Fatalf("%s holds %d messages to sequence %d, want only Dispatch's repair message at %d", bus.Stream, stream.State.Msgs, stream.State.LastSeq, published.Sequence)
	}
}

// dispatchCIConsumerAnswer is the part of a consumer create or info answer the test reads.
type dispatchCIConsumerAnswer struct {
	natsgo.ConsumerInfo
	Error *natsgo.APIError `json:"error"`
}

// dispatchCIInfo reads durable's info as conn, failing the test on an error answer.
func dispatchCIInfo(t *testing.T, conn *natsgo.Conn, refusals <-chan error, durable string) natsgo.ConsumerInfo {
	t.Helper()
	var info dispatchCIConsumerAnswer
	decodeDispatchCI(t, dispatchCIRequest(t, conn, refusals, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+durable, nil), &info)
	if info.Error != nil {
		t.Fatalf("the info of %s answered %+v", durable, info.Error)
	}
	return info.ConsumerInfo
}

// decodeDispatchCI decodes answer's body into into.
func decodeDispatchCI(t *testing.T, answer *natsgo.Msg, into any) {
	t.Helper()
	if err := json.Unmarshal(answer.Data, into); err != nil {
		t.Fatalf("decode the answer %q: %v", answer.Data, err)
	}
}

// dispatchCIRequest sends request on subject as conn, with a reply inbox of its own, and returns
// the first message the server answers there. A permissions violation naming subject on refusals
// fails the test at once, rather than at the end of a wait for an answer that never comes.
func dispatchCIRequest(t *testing.T, conn *natsgo.Conn, refusals <-chan error, subject string, request []byte) *natsgo.Msg {
	t.Helper()
	answers := make(chan *natsgo.Msg, 1)
	reply := natsgo.NewInbox()
	sub, err := conn.ChanSubscribe(reply, answers)
	if err != nil {
		t.Fatalf("subscribe a reply inbox for %s: %v", subject, err)
	}
	defer sub.Unsubscribe()
	ctx := testnats.Context(t)
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush: %v", err)
	}
	if err := conn.PublishRequest(subject, reply, request); err != nil {
		t.Fatalf("request %s: %v", subject, err)
	}
	for {
		select {
		case msg := <-answers:
			return msg
		case err := <-refusals:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `"`+subject+`"`) {
				t.Fatalf("the server refused %s: %v", subject, err)
			}
			t.Logf("another asynchronous error: %v", err)
		case <-ctx.Done():
			t.Fatalf("%s drew neither an answer nor a refusal: %v", subject, ctx.Err())
		}
	}
}
