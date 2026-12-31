package natsgrant_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	nats "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/githubrateevents"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestEveryDaemonGrantRowIsAcceptedByFreshNaming(t *testing.T) {
	t.Parallel()
	const project = "ACME1"
	family, err := consumernames.DaemonFamily(project)
	require.NoError(t, err)
	rows, err := natsgrant.DaemonConsumers(project)
	require.NoError(t, err)
	var names []string
	for _, row := range rows {
		names = append(names, row.Name)
		_, err := consumernames.FamilyNaming(family, row.Name)
		require.NoError(t, err, "grant row %s", row.Name)
	}
	require.ElementsMatch(t, []string{
		"legion-go-ACME1-dispatch", "legion-go-ACME1-project", "legion-go-ACME1-project-access",
		"legion-go-ACME1-github", "legion-go-ACME1-wake", "legion-go-ACME1-kept", "legion-go-ACME1-private-dispatch",
		"legion-go-ACME1-private-project", "legion-go-ACME1-private-wake",
		"legion-go-ACME1-wake-project", "legion-go-acme1-answers",
	}, names)
}

func TestTheStreamCarriesWhatEachOfADaemonsIntakeConsumersFilters(t *testing.T) {
	t.Parallel()
	rows, err := natsgrant.DaemonConsumers("ACME1")
	require.NoError(t, err)
	var private []string
	for _, row := range rows {
		if !row.Intake {
			continue
		}
		require.True(t, slices.ContainsFunc(bus.StreamCarriedSubjects(), func(carried string) bool {
			return bus.SubjectContains(carried, row.Filter)
		}), "the stream carries nothing that holds %q, the filter of %s, so that consumer takes no message", row.Filter, row.Name)
		if strings.HasPrefix(row.Filter, contracts.PrivatePrefix) {
			private = append(private, row.Filter)
		}
	}
	require.ElementsMatch(t, []string{
		"private.ACME1.notifications.dispatch.issue.>",
		"private.ACME1.notifications.dispatch.project.ACME1.project.*",
		"private.ACME1.notifications.legion.wake",
	}, private)
}

func TestDaemonGrantProtectsProjectWakesAndReplies(t *testing.T) {
	t.Parallel()
	const account = "system:serviceaccount:example:daemon-acme"
	const create = "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS."
	const get = "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS"
	const info = "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS"
	const own = "private.ACME.notifications.legion.wake"
	const foreign = "private.PEER.notifications.legion.wake"
	const foreignInbox = "_INBOX.other.daemon"
	const rateSubject = "notifications.envoy.github_rate._none.legion-daemon"
	const rateFilter = "notifications.envoy.github_rate.>"
	for _, layout := range []string{"global", "CLIENTS", "serving-without-JetStream"} {
		t.Run(layout, func(t *testing.T) {
			t.Parallel()
			scopedSeed, scopedKey := testnats.User(t)
			legacySeed, legacyKey := testnats.User(t)
			adminSeed, adminKey := testnats.User(t)
			peerSeed, peerKey := testnats.User(t)
			noRateSeed, noRateKey := testnats.User(t)
			wideSeed, wideKey := testnats.User(t)
			scoped, err := natsgrant.WithinProjects(natsgrant.Daemon(), []string{"ACME"}, account)
			require.NoError(t, err)
			const privateDispatch = "legion-go-ACME-private-dispatch"
			wide := scoped
			wide.Publish = append(slices.Clone(scoped.Publish), create+privateDispatch+".private.>")
			legacy := natsgrant.Daemon()
			noRate := scoped
			noRate.Publish = slices.DeleteFunc(slices.Clone(scoped.Publish), func(entry string) bool { return entry == rateFilter })
			user := func(key string, grant natsgrant.Permissions) string {
				quote := func(subjects []string) string {
					var quoted []string
					for _, subject := range subjects {
						quoted = append(quoted, fmt.Sprintf("%q", subject))
					}
					return "[" + strings.Join(quoted, ",") + "]"
				}
				return fmt.Sprintf(`{nkey: %q, permissions: {publish: %s, subscribe: %s}}`, key, quote(grant.Publish), quote(grant.Subscribe))
			}
			open := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
			clients := strings.Join([]string{user(scopedKey, scoped), user(legacyKey, legacy), user(peerKey, open), user(noRateKey, noRate), user(wideKey, wide)}, ",")
			admin := user(adminKey, open)
			config := "authorization: {users: [" + clients + "," + admin + "]}"
			if layout == "CLIENTS" {
				config = "accounts: {CLIENTS: {jetstream: enabled, users: [" + clients + "," + admin + "]}}"
			}
			if layout == "serving-without-JetStream" {
				config = "accounts: {STORE: {jetstream: enabled, users: [" + admin + `], exports: [
					{service: '$JS.API.>', response_type: stream}, {service: '$JS.ACK.>'}, {service: 'notifications.envoy.github_rate.>'}]},
					DAEMON: {jetstream: disabled, users: [` + clients + `], imports: [
					{service: {account: STORE, subject: '$JS.API.>'}}, {service: {account: STORE, subject: '$JS.ACK.>'}},
					{service: {account: STORE, subject: 'notifications.envoy.github_rate.>'}}]}}`
			}
			dir := t.TempDir()
			file := filepath.Join(dir, "nats.conf")
			require.NoError(t, os.WriteFile(file, []byte(config), 0600))
			opts, err := natsserver.ProcessConfigFile(file)
			require.NoError(t, err)
			opts.Host, opts.Port, opts.JetStream, opts.StoreDir, opts.NoSigs = "127.0.0.1", -1, true, filepath.Join(dir, "js"), true
			server, _ := testnats.StartOptions(t, opts)
			connect := func(seed string, options ...nats.Option) (*nats.Conn, <-chan error) {
				t.Helper()
				errs := make(chan error, 16)
				c, err := testnats.AwaitConnectSeed(t, server.ClientURL(), seed, append(options, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
					errs <- err
				}))...)
				require.NoError(t, err)
				t.Cleanup(c.Close)
				return c, errs
			}
			ctx := testnats.Context(t)
			store, _ := connect(adminSeed)
			js, err := jetstream.New(store)
			require.NoError(t, err)
			stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream,
				Subjects: []string{"notifications.>", "private.*.notifications.>"}, AllowDirect: true})
			require.NoError(t, err)
			_, err = js.CreateStream(ctx, jetstream.StreamConfig{Name: "OTHER", Subjects: []string{"other.>"}})
			require.NoError(t, err)
			_, err = js.Publish(ctx, foreign, []byte("foreign wake body"))
			require.NoError(t, err)

			conn, denied := connect(scopedSeed, nats.CustomInboxPrefix(natsgrant.InboxPrefix(account)))
			legacyConn, _ := connect(legacySeed)
			peer, _ := connect(peerSeed)
			refused := func(subject string) {
				t.Helper()
				select {
				case err := <-denied:
					require.ErrorIs(t, err, nats.ErrPermissionViolation)
					require.Contains(t, err.Error(), subject)
				case <-time.After(5 * time.Second):
					t.Fatalf("no broker refusal for %s", subject)
				}
				t.Logf("refused %s", subject)
			}
			got, err := conn.RequestWithContext(ctx, info, nil)
			require.NoError(t, err)
			require.Contains(t, string(got.Data), `"name":"ENVOY_NOTIFICATIONS"`)
			publish := func(c *nats.Conn, subject, body string) {
				t.Helper()
				require.NoError(t, c.Publish(subject, []byte(body)))
				require.NoError(t, c.FlushWithContext(ctx))
			}
			legacySub, err := legacyConn.SubscribeSync(foreignInbox)
			require.NoError(t, err)
			require.NoError(t, legacyConn.FlushWithContext(ctx))
			publish(peer, foreignInbox, "another client's reply")
			msg, err := legacySub.NextMsgWithContext(ctx)
			require.NoError(t, err)
			require.Equal(t, "another client's reply", string(msg.Data))
			got, err = legacyConn.RequestWithContext(ctx, get, []byte(`{"seq":1}`))
			require.NoError(t, err)
			require.Contains(t, string(got.Data), foreign)
			multi := []byte(`{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"legion-go-ACME-private-dispatch","ack_policy":"explicit","filter_subjects":["private.ACME.notifications.dispatch.issue.>","private.PEER.notifications.dispatch.issue.>"]}}`)
			const bareCreate = create + "legion-go-ACME-private-dispatch"
			got, err = legacyConn.RequestWithContext(ctx, bareCreate, multi)
			require.NoError(t, err)
			var multiAnswer struct{ Error *jetstream.APIError }
			require.NoError(t, json.Unmarshal(got.Data, &multiAnswer))
			require.Nil(t, multiAnswer.Error, "the legacy grant must actually allow a multi-filter create")
			require.NoError(t, stream.DeleteConsumer(ctx, "legion-go-ACME-private-dispatch"))
			publish(conn, bareCreate, string(multi))
			refused(bareCreate)
			oldJS, err := jetstream.New(legacyConn)
			require.NoError(t, err)
			_, err = oldJS.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: "legion-go-PEER-private-wake", FilterSubject: foreign, AckPolicy: jetstream.AckExplicitPolicy})
			require.NoError(t, err)
			direct := "$JS.API.DIRECT.GET.ENVOY_NOTIFICATIONS."
			got, err = peer.RequestWithContext(ctx, direct+foreign, nil)
			require.NoError(t, err)
			require.Equal(t, "foreign wake body", string(got.Data))
			got, err = peer.RequestWithContext(ctx, "$JS.API.STREAM.INFO.OTHER", nil)
			require.NoError(t, err)
			require.Contains(t, string(got.Data), `"name":"OTHER"`)
			t.Log("legacy control created the peer consumer, read its wake by sequence and received its reply")

			foreignCreate := create + "legion-go-ACME-private-wake." + foreign
			const peerDurable = "ENVOY_NOTIFICATIONS.legion-go-PEER-private-wake"
			const kept, peerKept = "legion-go-ACME-kept", "legion-go-PEER-kept"
			ownNotice, peerNotice := bus.KeptDaemonSubject("ACME", "legion-acme-controller"), bus.KeptDaemonSubject("PEER", "legion-peer-controller")
			for _, subject := range []string{foreignCreate, create + "legion-go-PEER-private-wake." + foreign,
				create + "legion-go-ACME-wake-project%2." + own, create + "legion-go-ACME-wake-project%2.notifications.legion.acme.wake",
				get, direct + foreign, direct + "notifications.legion.peer.wake", "$JS.API.STREAM.INFO.OTHER", foreign,
				"$JS.API.CONSUMER.INFO." + peerDurable, "$JS.API.CONSUMER.MSG.NEXT." + peerDurable,
				"$JS.API.CONSUMER.DELETE." + peerDurable, "$JS.ACK." + peerDurable + ".1.1.1.1.0",
				"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.clickhouse-notifications",
				"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.clickhouse-notifications",
				create + kept + "." + bus.KeptDaemonPrefix + "PEER.>", create + kept + "." + bus.KeptDaemonPrefix + ">",
				create + peerKept + "." + bus.KeptDaemonPrefix + "PEER.>", "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS." + peerKept, direct + peerNotice,
				"envoy.roles.v1.send.daemon.peer", "envoy.roles.v1.read.daemon.peer", "envoy.roles.v1.send.daemon",
				"envoy.roles.v1.send.session.ses_a.ctx_a", "envoy.roles.v1.send.dispatch.dispatch-a", "envoy.roles.v1.read.dispatch.dispatch-a",
				"_INBOX_envoy.daemon.acme.roles.answer"} {
				publish(conn, subject, "{}")
				refused(subject)
			}
			for _, subject := range []string{foreignInbox, "_INBOX_envoy.daemon.peer.roles.>", "_INBOX_envoy.daemon.*.roles.>",
				"_INBOX_envoy.dispatch.dispatch-a.roles.>", "envoy.roles.v1.send.daemon.acme"} {
				_, err = conn.SubscribeSync(subject)
				require.NoError(t, err)
				require.NoError(t, conn.FlushWithContext(ctx))
				refused(subject)
			}
			_, err = peer.Subscribe("envoy.roles.v1.*.daemon.acme", func(call *nats.Msg) { _ = call.Respond([]byte("answer to " + call.Subject)) })
			require.NoError(t, err)
			require.NoError(t, peer.FlushWithContext(ctx))
			answers, err := conn.SubscribeSync("_INBOX_envoy.daemon.acme.roles.>")
			require.NoError(t, err)
			for _, subject := range []string{"envoy.roles.v1.send.daemon.acme", "envoy.roles.v1.read.daemon.acme"} {
				require.NoError(t, conn.PublishRequest(subject, "_INBOX_envoy.daemon.acme.roles.answer", nil))
				answer, err := answers.NextMsg(10 * time.Second)
				require.NoError(t, err)
				require.Equal(t, "answer to "+subject, string(answer.Data))
			}
			ownJS, err := jetstream.New(conn)
			require.NoError(t, err)
			for _, filter := range []string{
				`"filter_subject":"` + foreign + `"`,
				`"filter_subject":"` + own + `","filter_subjects":["` + foreign + `"]`,
			} {
				body := `{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"legion-go-ACME-private-wake","ack_policy":"explicit",` + filter + `}}`
				got, err := conn.RequestWithContext(ctx, create+"legion-go-ACME-private-wake."+own, []byte(body))
				require.NoError(t, err)
				var answer struct{ Error *jetstream.APIError }
				require.NoError(t, json.Unmarshal(got.Data, &answer))
				require.NotNil(t, answer.Error, "JetStream must reject a different filter in the body")
			}
			consumer, err := ownJS.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: "legion-go-ACME-private-wake", FilterSubject: own, AckPolicy: jetstream.AckExplicitPolicy})
			require.NoError(t, err)
			_, err = js.Publish(ctx, own, []byte("own wake body"))
			require.NoError(t, err)
			m, err := consumer.Next(jetstream.FetchMaxWait(10 * time.Second))
			require.NoError(t, err)
			require.Equal(t, "own wake body", string(m.Data()))
			require.NoError(t, m.DoubleAck(ctx))
			for _, notice := range []string{peerNotice, ownNotice} {
				_, err = js.Publish(ctx, notice, nil)
				require.NoError(t, err)
			}
			notices, err := ownJS.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: kept, FilterSubject: bus.KeptDaemonPrefix + "ACME.>", AckPolicy: jetstream.AckExplicitPolicy})
			require.NoError(t, err)
			m, err = notices.Next(jetstream.FetchMaxWait(10 * time.Second))
			require.NoError(t, err)
			require.Equal(t, ownNotice, m.Subject())
			_, err = js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: "legion-go-ACME-wake-project", FilterSubject: "notifications.legion.acme.wake", AckPolicy: jetstream.AckExplicitPolicy})
			require.NoError(t, err)
			_, err = js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: "legion-go-ACME-wake", FilterSubject: bus.LegionWakeTopic, AckPolicy: jetstream.AckExplicitPolicy})
			require.NoError(t, err)
			for _, subject := range []string{
				"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-ACME-private-wake",
				"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-ACME-wake-project",
				"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-ACME-wake-project%2",
				"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-ACME-wake",
				"$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-ACME-wake-project%3",
			} {
				publish(conn, subject, "")
				refused(subject)
			}
			const privateIssue = "private.ACME.notifications.dispatch.issue.ACME.ACME-1.issue.updated"
			const foreignIssue = "private.PEER.notifications.dispatch.issue.PEER.PEER-1.issue.updated"
			_, err = js.Publish(ctx, foreignIssue, []byte("foreign issue"))
			require.NoError(t, err)
			_, err = js.Publish(ctx, privateIssue, []byte("own issue"))
			require.NoError(t, err)
			const peerFilter = "private.PEER.notifications.dispatch.issue.>"
			wideConn, _ := connect(wideSeed, nats.CustomInboxPrefix(natsgrant.InboxPrefix(account)))
			wideJS, err := jetstream.New(wideConn)
			require.NoError(t, err)
			broad, err := wideJS.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
				Durable: privateDispatch, FilterSubject: peerFilter, AckPolicy: jetstream.AckExplicitPolicy, MemoryStorage: true,
			})
			require.NoError(t, err)
			m, err = broad.Next(jetstream.FetchMaxWait(10 * time.Second))
			require.NoError(t, err)
			require.Equal(t, foreignIssue, m.Subject(), "widening only the private create must expose the peer issue")
			require.NoError(t, stream.DeleteConsumer(ctx, privateDispatch))
			body := `{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"` + privateDispatch +
				`","ack_policy":"explicit","filter_subject":"` + peerFilter + `"}}`
			publish(conn, create+privateDispatch+"."+peerFilter, body)
			refused(create + privateDispatch + "." + peerFilter)
			privateConsumer, err := ownJS.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
				Durable: privateDispatch, FilterSubject: "private.ACME.notifications.dispatch.issue.>", AckPolicy: jetstream.AckExplicitPolicy,
			})
			require.NoError(t, err)
			m, err = privateConsumer.Next(jetstream.FetchMaxWait(10 * time.Second))
			require.NoError(t, err)
			require.Equal(t, privateIssue, m.Subject())
			require.NoError(t, m.DoubleAck(ctx))
			const privateProject = "legion-go-ACME-private-project"
			const ownProjectFilter = "private.ACME.notifications.dispatch.project.ACME.project.*"
			for _, peerEvent := range []struct{ filter, subject string }{
				{"private.PEER.notifications.dispatch.project.PEER.project.*", "private.PEER.notifications.dispatch.project.PEER.project.updated"},
				{"private.PEER.notifications.dispatch.document.>", "private.PEER.notifications.dispatch.document.PEER.design.artifact.version"},
				{"notifications.agent.PEER.>", "notifications.agent.PEER.ses_peer"},
				{"notifications.role.PEER.>", "notifications.role.PEER.reviewer"},
			} {
				_, err = js.Publish(ctx, peerEvent.subject, []byte("peer event"))
				require.NoError(t, err)
				for _, durable := range []string{privateDispatch, privateProject} {
					body := `{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"` + durable +
						`","ack_policy":"explicit","filter_subject":"` + peerEvent.filter + `"}}`
					publish(conn, create+durable+"."+peerEvent.filter, body)
					refused(create + durable + "." + peerEvent.filter)
				}
				publish(conn, direct+peerEvent.subject, "")
				refused(direct + peerEvent.subject)
				_, err = conn.SubscribeSync(peerEvent.subject)
				require.NoError(t, err)
				require.NoError(t, conn.FlushWithContext(ctx))
				refused(peerEvent.subject)
			}
			projectEvents := []string{"private.ACME.notifications.dispatch.project.ACME.project.updated", "private.ACME.notifications.dispatch.project.ACME.project.access_changed"}
			for _, subject := range projectEvents {
				_, err = js.Publish(ctx, subject, []byte("own project event"))
				require.NoError(t, err)
			}
			projectConsumer, err := ownJS.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
				Durable: privateProject, FilterSubject: ownProjectFilter, AckPolicy: jetstream.AckExplicitPolicy,
			})
			require.NoError(t, err)
			for _, subject := range projectEvents {
				m, err = projectConsumer.Next(jetstream.FetchMaxWait(10 * time.Second))
				require.NoError(t, err)
				require.Equal(t, subject, m.Subject())
				require.NoError(t, m.DoubleAck(ctx))
			}
			publish(conn, direct+own, "")
			refused(direct + own)
			const privateRoleExceptions = "private.ACME.notifications.envoy.exceptions.notifications.role.ACME.fixture"
			_, err = conn.SubscribeSync(privateRoleExceptions)
			require.NoError(t, err)
			require.NoError(t, conn.FlushWithContext(ctx))
			refused(privateRoleExceptions)

			_, err = js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{
				Durable: "clickhouse-notifications", FilterSubject: rateFilter, AckPolicy: jetstream.AckExplicitPolicy,
			})
			require.NoError(t, err)
			withoutRate, rateDenied := connect(noRateSeed, nats.CustomInboxPrefix(natsgrant.InboxPrefix(account)))
			publish(withoutRate, rateSubject, "without the rate grant")
			err = testwait.Receive(t, "the broker refusal of the rate publish without a rate grant", rateDenied)
			require.ErrorIs(t, err, nats.ErrPermissionViolation)
			require.Contains(t, err.Error(), rateSubject)
			_, err = stream.GetLastMsgForSubject(ctx, rateSubject)
			require.ErrorIs(t, err, jetstream.ErrMsgNotFound)
			require.NoError(t, githubrateevents.DurableReads(ownJS)(ctx))
			envelope := listenerwire.Envelope{Topic: rateSubject, SourceEventID: "scoped-daemon-rate"}
			require.NoError(t, githubrateevents.JetStreamPublish(ownJS)(ctx, envelope))
			stored, err := stream.GetLastMsgForSubject(ctx, rateSubject)
			require.NoError(t, err)
			var rate listenerwire.Envelope
			require.NoError(t, json.Unmarshal(stored.Data, &rate))
			require.Equal(t, envelope, rate)
			t.Log("rate publish was refused without the lane, and stored and acknowledged with the scoped grant")
		})
	}
}
