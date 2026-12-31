//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestOnlyTheWebhookListenersAndDispatchsUsersPublishOnTheCILaneAndAHostSubscribesToNoneOfIt(t *testing.T) {
	t.Parallel()
	subject := contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob)
	edge, err := natsgrant.Edge("edge-a", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	type user struct {
		role         string
		grant        natsgrant.Permissions
		stored       bool
		seed, public string
	}
	users := []*user{
		{role: "listener", grant: natsgrant.Listener("box-a", storeWords)},
		{role: "listener host", grant: natsgrant.ListenerHost("box-b", storeWords)},
		{role: "edge listener", grant: edge},
		{role: "host", grant: natsgrant.Host("box-c")},
		{role: "webhook listener", grant: natsgrant.WebhookListener("hook-a", storeWords), stored: true},
		{role: "webhook listener host", grant: natsgrant.WebhookListenerHost("hook-b", storeWords), stored: true},
		{role: "dispatch", grant: natsgrant.Dispatch("example-dispatch", storeWords), stored: true},
	}
	var granted []testnats.GrantedUser
	for _, u := range users {
		u.seed, u.public = testnats.User(t)
		granted = append(granted, testnats.GrantedUser{Public: u.public, Grant: streamNamesServerGrant(u.grant)})
	}
	server := testnats.StartGranted(t, granted...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream client: %v", err)
	}
	config := ciEventsConfig(t)
	if _, err := js.AddStream(&config); err != nil {
		t.Fatalf("make %s: %v", topology.CIEventsStream, err)
	}
	conns := make(map[string]*natsgo.Conn, len(users))
	refusals := make(map[string]<-chan error, len(users))
	for _, u := range users {
		conns[u.role], refusals[u.role] = streamNamesConnection(t, server.URL(), u.seed, u.role)
	}
	host := conns["host"]
	notifications, err := host.SubscribeSync("notifications.>")
	if err != nil {
		t.Fatalf("host: subscribe notifications.>: %v", err)
	}
	if err := host.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("host: flush: %v", err)
	}

	var want []string
	for _, u := range users {
		body := `{"from":"` + u.role + `"}`
		if u.stored {
			want = append(want, body)
		}
		if err := conns[u.role].Publish(subject, []byte(body)); err != nil {
			t.Fatalf("%s: publish %s: %v", u.role, subject, err)
		}
		if err := conns[u.role].FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("%s: flush: %v", u.role, err)
		}
	}
	held := testwait.Until(t, "the CI events stream to hold the webhook listeners' and Dispatch's messages", func() ([]string, bool) {
		stored, err := testnats.StoredMessages(js, topology.CIEventsStream)
		if err != nil {
			return nil, false
		}
		var held []string
		for _, msg := range stored {
			held = append(held, string(msg.Data))
		}
		for _, body := range want {
			if !slices.Contains(held, body) {
				return held, false
			}
		}
		return held, true
	})
	slices.Sort(held)
	sorted := slices.Sorted(slices.Values(want))
	if !slices.Equal(held, sorted) {
		t.Fatalf("the CI events stream holds %q, want only the accepted users' %q", held, sorted)
	}
	for _, u := range users {
		if u.stored {
			continue
		}
		for {
			err := testwait.Receive(t, u.role+"'s refusal of "+subject, refusals[u.role])
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
				break
			}
			t.Logf("%s: another asynchronous error: %v", u.role, err)
		}
	}

	agent := "notifications.agent.ses_ci_lane"
	if err := conns["webhook listener"].Publish(agent, []byte(`{"from":"webhook listener"}`)); err != nil {
		t.Fatalf("webhook listener: publish %s: %v", agent, err)
	}
	taken, err := notifications.NextMsgWithContext(testnats.Context(t))
	if err != nil || taken.Subject != agent {
		t.Fatalf("the host's notifications.> subscription took %v (%v) first, want %s and no CI message before it", taken, err, agent)
	}
	if _, err := host.SubscribeSync(contracts.CITopicPrefix + ">"); err != nil {
		t.Fatalf("host: subscribe %s>: %v", contracts.CITopicPrefix, err)
	}
	if err := host.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("host: flush: %v", err)
	}
	for {
		err := testwait.Receive(t, "the host's refusal of "+contracts.CITopicPrefix+">", refusals["host"])
		if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Subscription to "`+contracts.CITopicPrefix+`>"`) {
			break
		}
		t.Logf("host: another asynchronous error: %v", err)
	}
}

func TestOnlyWebhookListenersPublishPrivateCICopies(t *testing.T) {
	t.Parallel()
	const subject = "envoy.ci.copies.acme.widgets.workflow_job.completed"
	const stream = "ENVOY_CI_COPIES"
	const copyGet = "$JS.API.STREAM.MSG.GET." + stream
	session, err := natsgrant.Session("ses_ci_copies")
	if err != nil {
		t.Fatal(err)
	}
	edge, err := natsgrant.Edge("copy-test-edge", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	users := []struct {
		name      string
		grant     natsgrant.Permissions
		publishes bool
	}{
		{"session", session, false},
		{"host", natsgrant.Host("copy-test-host"), false},
		{"listener", natsgrant.Listener("copy-test-listener", storeWords), false},
		{"edge", edge, false},
		{"dispatch", natsgrant.Dispatch("copy-test-dispatch", storeWords), false},
		{"webhook", natsgrant.WebhookListener("copy-test-webhook", storeWords), true},
		{"static webhook", natsgrant.WebhookListenerHost("copy-test-static", storeWords), true},
		{"provisioner", natsgrant.Topology(), false},
	}
	seeds := make([]string, len(users))
	var grants []testnats.GrantedUser
	for i, user := range users {
		seed, public := testnats.User(t)
		seeds[i] = seed
		grants = append(grants, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(user.grant)})
	}
	server := testnats.StartGranted(t, grants...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"envoy.ci.copies.>"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(subject, []byte("stored copy")); err != nil {
		t.Fatal(err)
	}
	for i, user := range users {
		t.Run(user.name, func(t *testing.T) {
			conn, refusals := streamNamesConnection(t, server.URL(), seeds[i], user.name)
			if user.publishes {
				var ack natsgo.PubAck
				decodeDispatchCI(t, dispatchCIRequest(t, conn, refusals, subject, []byte(user.name)), &ack)
				if ack.Stream != stream || ack.Sequence == 0 {
					t.Fatalf("publish acknowledgement = %+v", ack)
				}
				return
			}
			requireRefusal := func(operation, target string) {
				t.Helper()
				err := testwait.Receive(t, operation+" refusal for "+target, refusals)
				if !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), operation+` "`+target+`"`) {
					t.Fatalf("%s %s: got %v, want permission refusal", operation, target, err)
				}
			}
			if err := conn.Publish(subject, []byte(user.name)); err != nil {
				t.Fatal(err)
			}
			requireRefusal("Publish to", subject)
			if user.name == "session" {
				if _, err := conn.SubscribeSync(subject); err != nil {
					t.Fatal(err)
				}
				requireRefusal("Subscription to", subject)
				const pull = "$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_COPIES.dispatch-ci"
				if err := conn.Publish(pull, []byte(`{"batch":1}`)); err != nil {
					t.Fatal(err)
				}
				requireRefusal("Publish to", pull)
			}
			switch user.name {
			case "dispatch":
				var result struct {
					Message struct{ Data []byte }
				}
				response := dispatchCIRequest(t, conn, refusals, copyGet, []byte(`{"seq":1}`))
				decodeDispatchCI(t, response, &result)
				if string(result.Message.Data) != "stored copy" {
					t.Fatalf("exact GET returned %q, want the copy already available through Dispatch's durable", result.Message.Data)
				}
				readableStreams := []string{stream, bus.Stream, topology.ControlStream}
				buckets := append(bus.ListenerBuckets(), bus.PrivacyAnswerBucket, bus.WebhookRedeliveryBucket,
					native.PresenceBucket, native.TransfersBucket)
				for _, bucket := range buckets {
					readableStreams = append(readableStreams, "KV_"+bucket)
				}
				for _, item := range topology.Declared() {
					if item.Stream == nil || slices.Contains(readableStreams, item.Stream.Name) {
						continue
					}
					get := "$JS.API.STREAM.MSG.GET." + item.Stream.Name
					if err := conn.Publish(get, []byte(`{"seq":1}`)); err != nil {
						t.Fatal(err)
					}
					requireRefusal("Publish to", get)
				}
			case "session", "host":
				if err := conn.Publish(copyGet, []byte(`{"seq":1}`)); err != nil {
					t.Fatal(err)
				}
				requireRefusal("Publish to", copyGet)
			}
			if user.name == "session" || user.name == "host" || user.name == "dispatch" {
				const directGet = "$JS.API.DIRECT.GET." + stream
				if err := conn.Publish(directGet, []byte(`{"seq":1}`)); err != nil {
					t.Fatal(err)
				}
				requireRefusal("Publish to", directGet)
			}
		})
	}
}

func TestTheCopyGetIsAServiceGrantNotABaseGrant(t *testing.T) {
	t.Parallel()
	const (
		stream = "ENVOY_CI_COPIES"
		get    = "$JS.API.STREAM.MSG.GET." + stream
	)
	edge, err := natsgrant.Edge("copy-get-edge", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	host, dispatch := natsgrant.Host("copy-get-host"), natsgrant.Dispatch("copy-get-dispatch", storeWords)
	withBaseGrantFault := func(grant natsgrant.Permissions) natsgrant.Permissions {
		grant.Publish = append(slices.Clone(grant.Publish), get)
		return grant
	}
	dispatchWithoutCopyGET := dispatch
	dispatchWithoutCopyGET.Publish = slices.DeleteFunc(slices.Clone(dispatch.Publish), func(subject string) bool { return subject == get })
	users := []struct {
		name  string
		grant natsgrant.Permissions
		gets  bool
	}{
		{"listener", natsgrant.Listener("copy-get-listener", storeWords), true},
		{"static listener", natsgrant.ListenerHost("copy-get-static", storeWords), true},
		{"edge", edge, true},
		{"host", host, false},
		{"dispatch", dispatch, true},
		{"host with base row fault", withBaseGrantFault(host), true},
		{"dispatch without the copy GET grant", dispatchWithoutCopyGET, false},
	}
	seeds := make([]string, len(users))
	grants := make([]testnats.GrantedUser, len(users))
	for i, user := range users {
		seed, public := testnats.User(t)
		seeds[i] = seed
		grants[i] = testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(user.grant)}
	}
	server := testnats.StartGranted(t, grants...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: stream, Subjects: []string{"envoy.ci.copies.>"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("envoy.ci.copies.acme.widgets.workflow_job.completed", []byte("stored copy")); err != nil {
		t.Fatal(err)
	}
	for i, user := range users {
		t.Run(user.name, func(t *testing.T) {
			var opts []natsgo.Option
			if user.name == "edge" {
				opts = append(opts, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("copy-get-edge")))
			}
			conn, refusals := streamNamesConnection(t, server.URL(), seeds[i], user.name, opts...)
			ctx := testnats.Context(t)
			answers := make(chan *natsgo.Msg, 1)
			inbox := conn.NewInbox()
			sub, err := conn.ChanSubscribe(inbox, answers)
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Unsubscribe()
			if err := conn.PublishRequest(get, inbox, []byte(`{"seq":1}`)); err != nil {
				t.Fatal(err)
			}
			select {
			case answer := <-answers:
				var result struct {
					Message struct{ Data []byte }
				}
				if err := json.Unmarshal(answer.Data, &result); !user.gets || err != nil || string(result.Message.Data) != "stored copy" {
					t.Fatalf("unexpected exact GET response: %s (%v), want readable=%t", answer.Data, err, user.gets)
				}
			case refusal := <-refusals:
				if user.gets || !errors.Is(refusal, natsgo.ErrPermissionViolation) || !strings.Contains(refusal.Error(), get) {
					t.Fatalf("unexpected GET refusal: %v, want readable=%t", refusal, user.gets)
				}
			case <-ctx.Done():
				t.Fatal("copy GET drew neither a response nor a grant refusal")
			}
		})
	}
}

func TestCopyMetadataIsReadableOnlyBySessionServingListenersAndExistingReaders(t *testing.T) {
	t.Parallel()
	const info = "$JS.API.STREAM.INFO.ENVOY_CI_COPIES"
	edge, err := natsgrant.Edge("copy-info-edge", []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	session, err := natsgrant.Session("ses_copy_info")
	if err != nil {
		t.Fatal(err)
	}
	users := []struct {
		name  string
		grant natsgrant.Permissions
		reads bool
	}{
		{"listener", natsgrant.Listener("copy-info-listener", storeWords), true},
		{"static listener", natsgrant.ListenerHost("copy-info-static", storeWords), true},
		{"edge", edge, true},
		{"webhook", natsgrant.WebhookListener("copy-info-webhook", storeWords), true},
		{"static webhook", natsgrant.WebhookListenerHost("copy-info-webhook-static", storeWords), true},
		{"dispatch", natsgrant.Dispatch("copy-info-dispatch", storeWords), true},
		{"host", natsgrant.Host("copy-info-host"), false},
		{"session", session, false},
		{"daemon", natsgrant.Daemon(), false},
	}
	seeds := make([]string, len(users))
	grants := make([]testnats.GrantedUser, len(users))
	for i, user := range users {
		seed, public := testnats.User(t)
		seeds[i] = seed
		grants[i] = testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(user.grant)}
	}
	server := testnats.StartGranted(t, grants...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: "ENVOY_CI_COPIES", Subjects: []string{"envoy.ci.copies.>"}}); err != nil {
		t.Fatal(err)
	}
	for i, user := range users {
		t.Run(user.name, func(t *testing.T) {
			if !user.reads {
				conn, refusals := streamNamesConnection(t, server.URL(), seeds[i], user.name)
				if err := conn.Publish(info, []byte(`{"deleted_details":true}`)); err != nil {
					t.Fatal(err)
				}
				refusal := testwait.Receive(t, "the copy metadata refusal", refusals)
				if !errors.Is(refusal, natsgo.ErrPermissionViolation) || !strings.Contains(refusal.Error(), `"`+info+`"`) {
					t.Fatalf("unexpected copy metadata refusal: %v", refusal)
				}
				return
			}
			var opts []natsgo.Option
			switch user.name {
			case "edge":
				opts = append(opts, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix("copy-info-edge")))
			}
			conn, refusals := streamNamesConnection(t, server.URL(), seeds[i], user.name, opts...)
			answers := make(chan *natsgo.Msg, 1)
			reply := conn.NewInbox()
			sub, err := conn.ChanSubscribe(reply, answers)
			if err != nil {
				t.Fatal(err)
			}
			defer sub.Unsubscribe()
			if err := conn.PublishRequest(info, reply, []byte(`{"deleted_details":true}`)); err != nil {
				t.Fatal(err)
			}
			select {
			case answer := <-answers:
				var result natsgo.StreamInfo
				if err := json.Unmarshal(answer.Data, &result); err != nil || result.Config.Name != "ENVOY_CI_COPIES" || result.Created.IsZero() {
					t.Fatalf("unexpected copy metadata: %s (%v)", answer.Data, err)
				}
			case refusal := <-refusals:
				t.Fatalf("copy metadata was refused: %v", refusal)
			case <-testnats.Context(t).Done():
				t.Fatal("copy metadata drew neither a response nor a grant refusal")
			}
			if user.name != "listener" && user.name != "static listener" && user.name != "edge" {
				return
			}
			for _, subject := range []string{
				"$JS.API.STREAM.INFO.ENVOY_CI_COPIES_OTHER",
				"$JS.API.STREAM.UPDATE.ENVOY_CI_COPIES",
				"$JS.API.STREAM.DELETE.ENVOY_CI_COPIES",
				"$JS.API.STREAM.PURGE.ENVOY_CI_COPIES",
				"$JS.API.STREAM.MSG.DELETE.ENVOY_CI_COPIES",
				"$JS.API.DIRECT.GET.ENVOY_CI_COPIES",
				"envoy.ci.copies.acme.widgets.workflow_job.completed",
			} {
				if err := conn.Publish(subject, []byte(`{}`)); err != nil {
					t.Fatal(err)
				}
				refusal := testwait.Receive(t, "the copy-stream grant refusal", refusals)
				if !errors.Is(refusal, natsgo.ErrPermissionViolation) || !strings.Contains(refusal.Error(), `"`+subject+`"`) {
					t.Fatalf("%s was not refused: %v", subject, refusal)
				}
			}
		})
	}
}

func ciEventsConfig(t *testing.T) natsgo.StreamConfig {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			config := store.Config()
			config.Replicas, config.MaxBytes = 1, 1<<20
			return config
		}
	}
	t.Fatalf("topology.Declared() holds no row of %s", topology.CIEventsStream)
	return natsgo.StreamConfig{}
}

func TestTheWebhookListenersUsersCreateTheCIEventsStreamAndAreRefusedItsUpdate(t *testing.T) {
	t.Parallel()
	const stream = topology.CIEventsStream
	type user struct {
		role         string
		grant        natsgrant.Permissions
		seed, public string
	}
	users := []*user{
		{role: "webhook listener", grant: natsgrant.WebhookListener("hook-a", storeWords)},
		{role: "webhook listener host", grant: natsgrant.WebhookListenerHost("hook-b", storeWords)},
		{role: "listener", grant: natsgrant.Listener("box-a", storeWords)},
	}
	var granted []testnats.GrantedUser
	for _, u := range users {
		u.seed, u.public = testnats.User(t)
		granted = append(granted, testnats.GrantedUser{Public: u.public, Grant: streamNamesServerGrant(u.grant)})
	}
	server := testnats.StartGranted(t, granted...)
	config := ciEventsConfig(t)
	create, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	refused := func(role string, refusals <-chan error, subject string) {
		t.Helper()
		for {
			err := testwait.Receive(t, role+"'s refusal of "+subject, refusals)
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
				return
			}
			t.Logf("%s: another asynchronous error: %v", role, err)
		}
	}
	for i, u := range users[:2] {
		conn, refusals := streamNamesConnection(t, server.URL(), u.seed, u.role)
		info := ciEventsAPI(t, u.role, conn, refusals, "$JS.API.STREAM.INFO."+stream, nil)
		if i == 0 && (info.Error == nil || info.Error.ErrorCode != natsgo.JSErrCodeStreamNotFound) {
			t.Fatalf("%s: the info of the absent %s answered %+v, want the stream-not-found error", u.role, stream, info.Error)
		}
		if i == 1 && info.Error != nil {
			t.Fatalf("%s: the info of %s answered %+v", u.role, stream, info.Error)
		}
		if made := ciEventsAPI(t, u.role, conn, refusals, "$JS.API.STREAM.CREATE."+stream, create); made.Error != nil {
			t.Fatalf("%s: the create of %s answered %+v", u.role, stream, made.Error)
		}
		update := "$JS.API.STREAM.UPDATE." + stream
		if err := conn.Publish(update, create); err != nil {
			t.Fatalf("%s: publish %s: %v", u.role, update, err)
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("%s: flush: %v", u.role, err)
		}
		refused(u.role, refusals, update)
	}
	listener := users[2]
	conn, refusals := streamNamesConnection(t, server.URL(), listener.seed, listener.role)
	for _, subject := range []string{"$JS.API.STREAM.INFO." + stream, "$JS.API.STREAM.CREATE." + stream} {
		if err := conn.Publish(subject, nil); err != nil {
			t.Fatalf("%s: publish %s: %v", listener.role, subject, err)
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("%s: flush: %v", listener.role, err)
		}
		refused(listener.role, refusals, subject)
	}
}

type ciEventsAnswer struct {
	Type  string           `json:"type"`
	Error *natsgo.APIError `json:"error"`
}

func ciEventsAPI(t *testing.T, role string, conn *natsgo.Conn, refusals <-chan error, subject string, request []byte) ciEventsAnswer {
	t.Helper()
	answers := make(chan *natsgo.Msg, 1)
	reply := natsgo.NewInbox()
	sub, err := conn.ChanSubscribe(reply, answers)
	if err != nil {
		t.Fatalf("%s: subscribe its reply inbox: %v", role, err)
	}
	defer sub.Unsubscribe()
	ctx := testnats.Context(t)
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("%s: flush: %v", role, err)
	}
	if err := conn.PublishRequest(subject, reply, request); err != nil {
		t.Fatalf("%s: request %s: %v", role, subject, err)
	}
	for {
		select {
		case msg := <-answers:
			var answer ciEventsAnswer
			if err := json.Unmarshal(msg.Data, &answer); err != nil {
				t.Fatalf("%s: decode the answer to %s %q: %v", role, subject, msg.Data, err)
			}
			return answer
		case err := <-refusals:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `"`+subject+`"`) {
				t.Fatalf("%s: the server refused %s: %v", role, subject, err)
			}
			t.Logf("%s: another asynchronous error: %v", role, err)
		case <-ctx.Done():
			t.Fatalf("%s: %s drew neither an answer nor a refusal: %v", role, subject, ctx.Err())
		}
	}
}
