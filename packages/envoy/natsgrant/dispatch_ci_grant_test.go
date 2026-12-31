//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestDispatchsUserPublishesTheRepairSubjectAndPullsItsDurable(t *testing.T) {
	t.Parallel()
	const durable = bus.DispatchCIDurable
	repair := contracts.GithubCIRepairSubject("acme", "widgets")
	dispatchGrant := natsgrant.Dispatch("example-dispatch", storeWords)
	deniedGrant := natsgrant.Dispatch("example-dispatch", storeWords)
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
		Config: bus.DispatchCIDurableConfig(),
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
	var streamInfo struct {
		State natsgo.StreamState `json:"state"`
		Error *natsgo.APIError   `json:"error"`
	}
	decodeDispatchCI(t, dispatchCIRequest(t, conn, refusals, "$JS.API.STREAM.INFO."+bus.Stream, nil), &streamInfo)
	if streamInfo.Error != nil || streamInfo.State.LastSeq != published.Sequence {
		t.Fatalf("stream info = %+v, want sequence %d", streamInfo, published.Sequence)
	}
	var stored struct {
		Message struct {
			Subject  string `json:"subject"`
			Sequence uint64 `json:"seq"`
		} `json:"message"`
		Error *natsgo.APIError `json:"error"`
	}
	decodeDispatchCI(t, dispatchCIRequest(t, conn, refusals, "$JS.API.STREAM.MSG.GET."+bus.Stream,
		[]byte(`{"seq":1,"next_by_subj":"notifications.github.*.*.ci.repair"}`)), &stored)
	if stored.Error != nil || stored.Message.Subject != repair || stored.Message.Sequence != published.Sequence {
		t.Fatalf("next stored message = %+v, want %s at %d", stored, repair, published.Sequence)
	}

	pulled := dispatchCIRequest(t, conn, refusals, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+durable, []byte(`{"batch":1,"expires":10000000000}`))
	if status := pulled.Header.Get("Status"); status != "" {
		t.Fatalf("the pull of %s answered status %s %s, want the repair message", durable, status, pulled.Header.Get("Description"))
	}
	if string(pulled.Data) != string(body) || !strings.HasPrefix(pulled.Reply, "$JS.ACK."+bus.Stream+"."+durable+".") {
		t.Fatalf("the pull of %s delivered %q with reply %q, want %q to acknowledge on %s's own subjects", durable, pulled.Data, pulled.Reply, body, durable)
	}
	dispatchCIRequest(t, conn, refusals, pulled.Reply, []byte("+ACK"))
	testwait.Until(t, durable+" to show the acknowledgement of stream sequence "+strconv.FormatUint(published.Sequence, 10), func() (natsgo.ConsumerInfo, bool) {
		info := dispatchCIInfo(t, conn, refusals, durable)
		return info, info.NumAckPending == 0 && info.AckFloor.Stream == published.Sequence && info.AckFloor.Consumer == 1
	})
	deleteSubject := "$JS.API.CONSUMER.DELETE." + bus.Stream + "." + durable
	answers := make(chan *natsgo.Msg, 1)
	sub, err := conn.ChanSubscribe(natsgo.NewInbox(), answers)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishRequest(deleteSubject, sub.Subject, nil); err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	for {
		select {
		case msg := <-answers:
			t.Fatalf("delete was permitted: %s", msg.Data)
		case err := <-refusals:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `"`+deleteSubject+`"`) {
				goto refused
			}
			t.Logf("another asynchronous error: %v", err)
		case <-ctx.Done():
			t.Fatalf("delete drew neither an answer nor a refusal: %v", ctx.Err())
		}
	}
refused:

	stream, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	if stream.State.Msgs != 1 || stream.State.LastSeq != published.Sequence {
		t.Fatalf("%s holds %d messages to sequence %d, want only Dispatch's repair message at %d", bus.Stream, stream.State.Msgs, stream.State.LastSeq, published.Sequence)
	}
}

// Dispatch's grant names the hosted CI durable on the CI copy stream in three entries alone: its
// info, pulls and acknowledgements. It reads the stream's info through the CI intake's entry. No
// entry admits a create or update of that durable, with or without a filter token or by the
// durable form, its delete, pause or reset, a create of any other consumer of the stream, a pull or
// acknowledgement of a consumer that is not Dispatch's, a read of a stored message, or a change of
// the stream.
func TestDispatchsGrantReadsTheHostedCIDurableAndReachesNoOtherConsumerOfTheCICopyStream(t *testing.T) {
	t.Parallel()
	const stream, durable = "ENVOY_CI_COPIES", "dispatch-hosted-ci"
	publish := natsgrant.Dispatch("example-dispatch", storeWords).Publish
	var named []string
	for _, entry := range publish {
		if strings.Contains(entry, stream+"."+durable) {
			named = append(named, entry)
		}
	}
	want := []string{
		"$JS.API.CONSUMER.INFO." + stream + "." + durable,
		"$JS.API.CONSUMER.MSG.NEXT." + stream + "." + durable,
		"$JS.ACK." + stream + "." + durable + ".>",
	}
	if !slices.Equal(named, want) {
		t.Errorf("Dispatch's grant names %s on %s in\n%q\nwant\n%q", durable, stream, named, want)
	}
	if !slices.Contains(publish, "$JS.API.STREAM.INFO."+stream) {
		t.Errorf("Dispatch's grant holds no info of %s", stream)
	}
	refused := []string{
		"$JS.API.CONSUMER.CREATE." + stream,
		"$JS.API.CONSUMER.CREATE." + stream + "." + durable,
		"$JS.API.CONSUMER.CREATE." + stream + ".example-other",
		"$JS.API.CONSUMER.CREATE." + stream + ".dispatch-ci",
		"$JS.API.CONSUMER.CREATE." + stream + "." + durable + ".envoy.ci.copies.example-org.example-repo.workflow_run.completed",
		"$JS.API.CONSUMER.DURABLE.CREATE." + stream + "." + durable,
		"$JS.API.CONSUMER.DELETE." + stream + "." + durable,
		"$JS.API.CONSUMER.PAUSE." + stream + "." + durable,
		"$JS.API.CONSUMER.RESET." + stream + "." + durable,
		"$JS.API.CONSUMER.MSG.NEXT." + stream + ".example-other",
		"$JS.ACK." + stream + ".example-other.1.1.1.1.0",
		"$JS.API.STREAM.MSG.GET." + stream,
		"$JS.API.DIRECT.GET." + stream,
		"$JS.API.STREAM.CREATE." + stream,
		"$JS.API.STREAM.UPDATE." + stream,
		"$JS.API.STREAM.DELETE." + stream,
		"$JS.API.STREAM.PURGE." + stream,
	}
	for _, subject := range refused {
		for _, entry := range publish {
			if natsserver.SubjectMatchesFilter(subject, entry) {
				t.Errorf("Dispatch's grant entry %s admits %s", entry, subject)
			}
		}
	}
	for _, subject := range refused {
		if !natsserver.SubjectMatchesFilter(subject, "$JS.>") {
			t.Fatalf("the control: $JS.> does not admit %s", subject)
		}
	}
}

// Dispatch's user, under its grant with the protected consumers' denies as the auth service issues
// it, reads the CI copy stream's info and the hosted CI durable's info, pulls a workflow job's copy
// and acknowledges it. The server refuses its delete of the durable, its create or update of the
// durable without a filter token, with one or by the durable form, and its create of another
// consumer of the stream.
func TestDispatchsUserPullsTheHostedCIDurableAndCannotDeleteItOrMakeAnother(t *testing.T) {
	t.Parallel()
	const stream, durable = "ENVOY_CI_COPIES", "dispatch-hosted-ci"
	protected, err := natsgrant.NewProtectedConsumers([]string{"EXAMPLE"}, []string{"example-dispatch"})
	if err != nil {
		t.Fatal(err)
	}
	issued := protected.Deny(natsgrant.Dispatch("example-dispatch", storeWords), natsgrant.DispatchOwner("example-dispatch"))
	dispatchSeed, dispatchPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: dispatchPublic, Grant: streamNamesServerGrant(issued)},
	)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream client: %v", err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{
		Name: stream, Subjects: []string{topology.CICopiesSubjects}, Replicas: 1, Storage: natsgo.FileStorage,
	}); err != nil {
		t.Fatalf("make %s: %v", stream, err)
	}
	hosted, ok := topology.HostedCIConsumer([]string{"example-org/example-repo"})
	if !ok || len(hosted.Config.FilterSubjects) < 2 {
		t.Fatalf("topology.HostedCIConsumer = %+v, %t, want several filter subjects", hosted.Config, ok)
	}
	config := hosted.Config
	if _, err := js.AddConsumer(stream, &config); err != nil {
		t.Fatalf("make %s: %v", durable, err)
	}
	const subject = "envoy.ci.copies.example-org.example-repo.workflow_job.completed"
	published, err := js.Publish(subject, []byte(`{"from":"github"}`))
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}

	conn, refusals := streamNamesConnection(t, server.URL(), dispatchSeed, "dispatch")
	var streamInfo struct {
		Config natsgo.StreamConfig `json:"config"`
		Error  *natsgo.APIError    `json:"error"`
	}
	decodeDispatchCI(t, dispatchCIRequest(t, conn, refusals, "$JS.API.STREAM.INFO."+stream, nil), &streamInfo)
	if streamInfo.Error != nil || streamInfo.Config.Name != stream {
		t.Fatalf("the info of %s answered %+v", stream, streamInfo)
	}
	if info := hostedCIInfo(t, conn, refusals); info.Config.Durable != durable || info.NumPending != 1 {
		t.Fatalf("%s holds %+v, want one message to deliver", durable, info)
	}
	pulled := dispatchCIRequest(t, conn, refusals, "$JS.API.CONSUMER.MSG.NEXT."+stream+"."+durable, []byte(`{"batch":1,"expires":10000000000}`))
	if status := pulled.Header.Get("Status"); status != "" {
		t.Fatalf("the pull of %s answered status %s %s, want the workflow job", durable, status, pulled.Header.Get("Description"))
	}
	if pulled.Subject != subject || !strings.HasPrefix(pulled.Reply, "$JS.ACK."+stream+"."+durable+".") {
		t.Fatalf("the pull of %s delivered %s with reply %q, want %s to acknowledge on %s's own subjects", durable, pulled.Subject, pulled.Reply, subject, durable)
	}
	dispatchCIRequest(t, conn, refusals, pulled.Reply, []byte("+ACK"))
	testwait.Until(t, durable+" to show the acknowledgement of stream sequence "+strconv.FormatUint(published.Sequence, 10), func() (natsgo.ConsumerInfo, bool) {
		info := hostedCIInfo(t, conn, refusals)
		return info, info.NumAckPending == 0 && info.AckFloor.Stream == published.Sequence
	})
	for _, refused := range []string{
		"$JS.API.CONSUMER.DELETE." + stream + "." + durable,
		"$JS.API.CONSUMER.CREATE." + stream + "." + durable,
		"$JS.API.CONSUMER.CREATE." + stream + ".example-other",
		"$JS.API.CONSUMER.CREATE." + stream + "." + durable + "." + subject,
		"$JS.API.CONSUMER.DURABLE.CREATE." + stream + "." + durable,
	} {
		dispatchCIRefused(t, conn, refusals, refused)
	}
	if _, err := js.ConsumerInfo(stream, durable); err != nil {
		t.Fatalf("after Dispatch's refused calls the administrator reads no %s: %v", durable, err)
	}
	if _, err := js.ConsumerInfo(stream, "example-other"); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("after Dispatch's refused create the administrator reads example-other: %v", err)
	}
}

func hostedCIInfo(t *testing.T, conn *natsgo.Conn, refusals <-chan error) natsgo.ConsumerInfo {
	t.Helper()
	var info dispatchCIConsumerAnswer
	decodeDispatchCI(t, dispatchCIRequest(t, conn, refusals, "$JS.API.CONSUMER.INFO.ENVOY_CI_COPIES.dispatch-hosted-ci", nil), &info)
	if info.Error != nil {
		t.Fatalf("the info of dispatch-hosted-ci answered %+v", info.Error)
	}
	return info.ConsumerInfo
}

func dispatchCIRefused(t *testing.T, conn *natsgo.Conn, refusals <-chan error, subject string) {
	t.Helper()
	answers := make(chan *natsgo.Msg, 1)
	sub, err := conn.ChanSubscribe(natsgo.NewInbox(), answers)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	ctx := testnats.Context(t)
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	if err := conn.PublishRequest(subject, sub.Subject, nil); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case msg := <-answers:
			t.Fatalf("%s was permitted: %s", subject, msg.Data)
		case err := <-refusals:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `"`+subject+`"`) {
				return
			}
			t.Logf("another asynchronous error: %v", err)
		case <-ctx.Done():
			t.Fatalf("%s drew neither an answer nor a refusal: %v", subject, ctx.Err())
		}
	}
}

type dispatchCIConsumerAnswer struct {
	natsgo.ConsumerInfo
	Error *natsgo.APIError `json:"error"`
}

func dispatchCIInfo(t *testing.T, conn *natsgo.Conn, refusals <-chan error, durable string) natsgo.ConsumerInfo {
	t.Helper()
	var info dispatchCIConsumerAnswer
	decodeDispatchCI(t, dispatchCIRequest(t, conn, refusals, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+durable, nil), &info)
	if info.Error != nil {
		t.Fatalf("the info of %s answered %+v", durable, info.Error)
	}
	return info.ConsumerInfo
}

func decodeDispatchCI(t *testing.T, answer *natsgo.Msg, into any) {
	t.Helper()
	if err := json.Unmarshal(answer.Data, into); err != nil {
		t.Fatalf("decode the answer %q: %v", answer.Data, err)
	}
}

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
