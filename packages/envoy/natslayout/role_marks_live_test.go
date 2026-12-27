package natslayout_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

const (
	marksStream        = "KV_envoy_session_marks"
	marksReader        = "envoy-roles-envoy_session_marks"
	marksFence         = "$KV.envoy_session_marks.roles-fence"
	marksReconciled    = "$KV.envoy_fanout.marks-reconciled"
	marksReconciledGet = "$JS.API.DIRECT.GET.KV_envoy_fanout." + marksReconciled
	ownerWake          = "notifications.envoy.ownerwake.owner"
)

func quotedSubjects(subjects []string) string {
	quoted := make([]string, len(subjects))
	for i, subject := range subjects {
		quoted[i] = fmt.Sprintf("%q", subject)
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func layoutUser(name string, grant natsgrant.Permissions) string {
	rules := func(allow, deny []string) string {
		if len(deny) == 0 {
			return "{allow: " + quotedSubjects(allow) + "}"
		}
		return "{allow: " + quotedSubjects(allow) + ", deny: " + quotedSubjects(deny) + "}"
	}
	return fmt.Sprintf("{user: %q, password: %q, permissions: {publish: %s, subscribe: %s}}", name, name,
		rules(grant.Publish, grant.PublishDeny), rules(grant.Subscribe, grant.SubscribeDeny))
}

func accountsConfig(t *testing.T, l natslayout.Layout, users map[string][]string) string {
	t.Helper()
	responses := map[topology.ResponseType]string{
		topology.ResponseSingleton: `, response_type: "singleton"`,
		topology.ResponseStream:    `, response_type: "stream"`,
	}
	var b strings.Builder
	b.WriteString("jetstream {}\naccounts {\n")
	list := func(key string, entries []string) {
		if len(entries) > 0 {
			fmt.Fprintf(&b, "    %s: [%s]\n", key, strings.Join(entries, ", "))
		}
	}
	for _, account := range l.Accounts {
		var exports, imports []string
		for _, e := range account.ServiceExports {
			exports = append(exports, fmt.Sprintf("{service: %q, accounts: %s%s}", e.Subject, quotedSubjects(e.To), responses[e.Response.Type]))
		}
		for _, e := range account.StreamExports {
			exports = append(exports, fmt.Sprintf("{stream: %q, accounts: %s}", e.Subject, quotedSubjects(e.To)))
		}
		for _, i := range account.ServiceImports {
			require.Empty(t, i.Alias, "%s imports %s under an alias", account.Name, i.Subject)
			imports = append(imports, fmt.Sprintf("{service: {account: %q, subject: %q}}", i.From, i.Subject))
		}
		for _, i := range account.StreamImports {
			require.Equal(t, natslayout.SameName(), i.Local, "%s maps its import of %s", account.Name, i.Subject)
			imports = append(imports, fmt.Sprintf("{stream: {account: %q, subject: %q}}", i.From, i.Subject))
		}
		fmt.Fprintf(&b, "  %s {\n", account.Name)
		if account.JetStream != nil {
			b.WriteString("    jetstream: enabled\n")
		}
		list("users", users[account.Name])
		list("exports", exports)
		list("imports", imports)
		b.WriteString("  }\n")
	}
	b.WriteString("}\n")
	return b.String()
}

func layoutAnswers(t *testing.T, conn *nats.Conn, subject string, body []byte, n int) ([]*nats.Msg, error) {
	t.Helper()
	inbox := conn.NewInbox()
	replies, err := conn.SubscribeSync(inbox)
	require.NoError(t, err)
	defer func() { require.NoError(t, replies.Unsubscribe()) }()
	before := conn.LastError()
	require.NoError(t, conn.PublishRequest(subject, inbox, body))
	ctx := testnats.Context(t)
	require.NoError(t, conn.FlushWithContext(ctx))
	if refused := conn.LastError(); refused != before {
		return nil, refused
	}
	answers := make([]*nats.Msg, 0, n)
	for range n {
		msg, err := replies.NextMsgWithContext(ctx)
		if err != nil {
			return answers, err
		}
		answers = append(answers, msg)
	}
	return answers, nil
}

func TestRoleMarksCallsCrossFromTheirStoresIntoROLEAlone(t *testing.T) {
	keys := []string{"$KV.envoy_session_marks.mark.ses_a", "$KV.envoy_session_marks.mark.ses_b"}
	calls := []struct {
		name, subject, body string
		answers             []string
	}{
		{"reconciled", marksReconciledGet, "", []string{"value of " + marksReconciled}},
		{"fenced-read", "$JS.API.DIRECT.GET." + marksStream, `{"multi_last":["` + keys[0] + `","` + keys[1] + `"]}`, []string{"value of " + keys[0], "value of " + keys[1], ""}},
		{"reader-next", "$JS.API.CONSUMER.MSG.NEXT." + marksStream + "." + marksReader, `{"batch":2,"no_wait":true}`, []string{"value of " + keys[0], "value of " + keys[1]}},
		{"stream-info", "$JS.API.STREAM.INFO." + marksStream, "", nil},
		{"leader-walk", "$JS.API.STREAM.MSG.GET." + marksStream, `{"seq":1,"next_by_subj":"$KV.envoy_session_marks.mark.*"}`, nil},
		{"reader-info", "$JS.API.CONSUMER.INFO." + marksStream + "." + marksReader, "", nil},
	}
	everything := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		t.Run(string(step), func(t *testing.T) {
			l, err := natslayout.Declared(step, natslayout.Inputs{})
			require.NoError(t, err)
			holder := natslayout.StoreAccount
			if step == natslayout.StepFirstHold {
				holder = natslayout.JetStreamAccount
			}
			users := map[string][]string{natslayout.RoleAccount: {layoutUser("role-storage", natsgrant.RoleStorage())}}
			var clients []string
			for _, account := range l.Accounts {
				users[account.Name] = append(users[account.Name], layoutUser("any-"+account.Name, everything))
				if account.JetStream == nil && account.Name != natslayout.RoleAccount && account.Name != natslayout.FanoutAccount {
					clients = append(clients, account.Name)
				}
			}
			_, url := testnats.StartConfig(t, accountsConfig(t, l, users), nil, false)
			connect := func(user string, options ...nats.Option) *nats.Conn {
				conn, err := testnats.AwaitConnectSeed(t, url, "", append(options, nats.UserInfo(user, user))...)
				require.NoError(t, err, user)
				t.Cleanup(conn.Close)
				return conn
			}
			store := func(account, stream, subject string) (jetstream.JetStream, jetstream.Stream) {
				js, err := jetstream.New(testnats.Connect(t, url, nats.UserInfo("any-"+account, "any-"+account)), testnats.RequestTimeout(t))
				require.NoError(t, err)
				t.Cleanup(js.Conn().Close)
				made, err := js.CreateStream(testnats.Context(t), jetstream.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: jetstream.MemoryStorage, AllowDirect: true})
				require.NoError(t, err)
				return js, made
			}
			marksJS, marks := store(holder, marksStream, "$KV.envoy_session_marks.>")
			fanoutJS, fanout := store(holder, "KV_envoy_fanout", "$KV.envoy_fanout.>")
			_, notifications := store(natslayout.JetStreamAccount, "ENVOY_NOTIFICATIONS", "notifications.envoy.ownerwake.>")
			for _, key := range keys {
				_, err := marksJS.Publish(testnats.Context(t), key, []byte("value of "+key))
				require.NoError(t, err)
			}
			_, err = fanoutJS.Publish(testnats.Context(t), marksReconciled, []byte("value of "+marksReconciled))
			require.NoError(t, err)
			durable, err := marks.CreateConsumer(testnats.Context(t), jetstream.ConsumerConfig{
				Durable: marksReader, FilterSubject: "$KV.envoy_session_marks.mark.>", AckPolicy: jetstream.AckNonePolicy,
			})
			require.NoError(t, err)
			type state struct {
				marks, fanout, notifications, delivered uint64
				consumers                               int
			}
			read := func() state {
				var got state
				for stream, last := range map[jetstream.Stream]*uint64{marks: &got.marks, fanout: &got.fanout, notifications: &got.notifications} {
					info, err := stream.Info(testnats.Context(t))
					require.NoError(t, err)
					*last = info.State.LastSeq
					got.consumers += info.State.Consumers
				}
				position, err := durable.Info(testnats.Context(t))
				require.NoError(t, err)
				got.delivered = position.Delivered.Consumer
				return got
			}

			storage := connect("role-storage", nats.CustomInboxPrefix(natsgrant.RoleStorageInbox))
			for _, call := range calls {
				t.Run("role/"+call.name, func(t *testing.T) {
					answers, err := layoutAnswers(t, storage, call.subject, []byte(call.body), max(len(call.answers), 1))
					require.NoError(t, err)
					for i, want := range call.answers {
						require.Equal(t, want, string(answers[i].Data))
					}
					if call.answers == nil {
						var answer struct {
							Type  string          `json:"type"`
							Error json.RawMessage `json:"error"`
						}
						require.NoError(t, json.Unmarshal(answers[0].Data, &answer))
						require.NotEmpty(t, answer.Type)
						require.Empty(t, answer.Error)
					}
				})
			}
			for _, row := range []struct {
				subject string
				stream  jetstream.Stream
			}{{marksFence, marks}, {ownerWake, notifications}} {
				t.Run("role/"+row.subject, func(t *testing.T) {
					answers, err := layoutAnswers(t, storage, row.subject, []byte("stored"), 1)
					require.NoError(t, err)
					var ack jetstream.PubAck
					require.NoError(t, json.Unmarshal(answers[0].Data, &ack))
					require.Equal(t, row.stream.CachedInfo().Config.Name, ack.Stream)
					stored, err := row.stream.GetMsg(testnats.Context(t), ack.Sequence)
					require.NoError(t, err)
					require.Equal(t, row.subject, stored.Subject)
					require.Equal(t, "stored", string(stored.Data))
				})
			}

			before := read()
			require.Equal(t, state{marks: 3, fanout: 1, notifications: 1, delivered: 2, consumers: 1}, before)
			unanswered := func(account string, subjects ...string) {
				conn := connect("any-" + account)
				for _, subject := range subjects {
					t.Run(account+"/"+subject, func(t *testing.T) {
						_, err := layoutAnswers(t, conn, subject, []byte("forged"), 1)
						require.ErrorIs(t, err, nats.ErrNoResponders)
					})
				}
			}
			unanswered(natslayout.RoleAccount,
				"$JS.API.STREAM.INFO.KV_envoy_fanout", "$JS.API.STREAM.MSG.GET.KV_envoy_fanout", "$JS.API.DIRECT.GET.KV_envoy_fanout",
				"$JS.API.DIRECT.GET.KV_envoy_fanout.$KV.envoy_fanout.wake-key", marksReconciled, keys[0],
				"$JS.API.CONSUMER.INFO."+marksStream+".other", "$JS.API.CONSUMER.CREATE."+marksStream+".rogue",
				"$JS.API.CONSUMER.RESET."+marksStream+"."+marksReader, "$JS.ACK."+marksStream+"."+marksReader+".1.1.1.1.0",
				"$JS.API.STREAM.INFO.KV_envoy_session_ends", ownerWake+".extra",
			)
			reads := []string{marksReconciledGet}
			for _, call := range calls[1:] {
				reads = append(reads, call.subject)
			}
			for _, account := range clients {
				subjects := []string{marksFence, ownerWake}
				if slices.Contains([]string{natslayout.ServingAccount, natslayout.ClickHouseAccount, natslayout.CatchupStoreAccount, natslayout.IntakeAccount}, account) || account == natslayout.ClientsAccount && step == natslayout.StepContainment {
					subjects = append(subjects, reads...)
				}
				unanswered(account, subjects...)
			}
			require.Equal(t, before, read(), "an unanswered call changed a store")
		})
	}
}

var (
	unrestricted     = natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
	collectorStreams = []string{"KV_envoy_role_leases", "KV_envoy_role_succession"}
)

type collectorCall struct{ subject, body string }

type collectorGraph struct {
	url    string
	stream jetstream.Stream
	calls  []collectorCall
}

type collectorState struct {
	messages, delivered uint64
	consumers           []string
}

func startCollectorGraph(t *testing.T, l natslayout.Layout, stream string, users map[string][]string) collectorGraph {
	t.Helper()
	holder := slices.IndexFunc(l.Accounts, func(account natslayout.Account) bool {
		return account.JetStream != nil && slices.Contains(account.JetStream.Streams, stream)
	})
	require.GreaterOrEqual(t, holder, 0, "no account holds %s", stream)
	account := l.Accounts[holder].Name
	users[account] = append(users[account], layoutUser("admin", unrestricted))
	_, url := testnats.StartConfig(t, accountsConfig(t, l, users), nil, false)
	js, err := jetstream.New(testnats.Connect(t, url, nats.UserInfo("admin", "admin")), testnats.RequestTimeout(t))
	require.NoError(t, err)
	t.Cleanup(js.Conn().Close)
	keys := "$KV." + strings.TrimPrefix(stream, "KV_") + "."
	made, err := js.CreateStream(testnats.Context(t), jetstream.StreamConfig{Name: stream, Subjects: []string{keys + ">"}, Storage: jetstream.MemoryStorage})
	require.NoError(t, err)
	for _, key := range []string{"ended", "live"} {
		_, err := js.Publish(testnats.Context(t), keys+key, []byte(key))
		require.NoError(t, err)
	}
	consumer := func(name string) jetstream.ConsumerConfig {
		return jetstream.ConsumerConfig{Name: name, AckPolicy: jetstream.AckNonePolicy, InactiveThreshold: time.Hour}
	}
	_, err = made.CreateConsumer(testnats.Context(t), consumer("role_markers_held"))
	require.NoError(t, err)
	create, err := json.Marshal(map[string]any{"stream_name": stream, "config": consumer("role_markers_made")})
	require.NoError(t, err)
	return collectorGraph{url: url, stream: made, calls: []collectorCall{
		{"$JS.API.CONSUMER.CREATE." + stream + ".role_markers_made", string(create)},
		{"$JS.API.CONSUMER.INFO." + stream + ".role_markers_held", ""},
		{"$JS.API.CONSUMER.MSG.NEXT." + stream + ".role_markers_held", `{"batch":1,"no_wait":true}`},
		{"$JS.API.CONSUMER.DELETE." + stream + ".role_markers_held", ""},
		{"$JS.API.STREAM.PURGE." + stream, `{"filter":"` + keys + `ended","seq":2}`},
	}}
}

func (g collectorGraph) connect(t *testing.T, user string, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, g.url, "", append(options, nats.UserInfo(user, user))...)
	require.NoError(t, err, user)
	t.Cleanup(conn.Close)
	return conn
}

func (g collectorGraph) state(t *testing.T) collectorState {
	t.Helper()
	info, err := g.stream.Info(testnats.Context(t))
	require.NoError(t, err)
	got := collectorState{messages: info.State.Msgs}
	listed := g.stream.ListConsumers(testnats.Context(t))
	for consumer := range listed.Info() {
		got.consumers = append(got.consumers, consumer.Name)
		got.delivered += consumer.Delivered.Consumer
	}
	require.NoError(t, listed.Err())
	return got
}

func (g collectorGraph) requireCollects(t *testing.T, conn *nats.Conn) {
	t.Helper()
	for _, call := range g.calls {
		answers, err := layoutAnswers(t, conn, call.subject, []byte(call.body), 1)
		require.NoError(t, err, call.subject)
		if strings.Contains(call.subject, ".MSG.NEXT.") {
			require.Equal(t, "ended", string(answers[0].Data))
			continue
		}
		var answer struct {
			Type  string          `json:"type"`
			Error json.RawMessage `json:"error"`
		}
		require.NoError(t, json.Unmarshal(answers[0].Data, &answer), call.subject)
		require.NotEmpty(t, answer.Type, call.subject)
		require.Empty(t, answer.Error, call.subject)
	}
	require.Equal(t, collectorState{messages: 1, consumers: []string{"role_markers_made"}}, g.state(t))
	left, err := g.stream.GetMsg(testnats.Context(t), 2)
	require.NoError(t, err)
	require.Equal(t, "live", string(left.Data))
}

func TestCollectorCallsCrossFromTheirStoresIntoROLEAlone(t *testing.T) {
	session, err := natsgrant.Session("ses_collector")
	require.NoError(t, err)
	fixtures := reviewed.WriterGrants()
	identities := []struct {
		name     string
		occupant natslayout.Occupant
		grant    natsgrant.Permissions
	}{
		{"role-rpc", natslayout.Occupant{Kind: natsgrant.KindRoleRPC, User: natscred.RoleRPCUser}, natsgrant.RoleRPC()},
		{"session", natslayout.Occupant{Kind: natslayout.KindSession}, session},
		{"fanout", natslayout.Occupant{Kind: natsgrant.KindFanout, User: natscred.ServiceUser}, fixtures[reviewed.IdentityFanout]},
		{"catchup-store", natslayout.Occupant{Kind: natsgrant.KindCatchupStore, User: natscred.ServiceUser}, fixtures[reviewed.IdentityCatchupStore]},
	}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		for _, stream := range collectorStreams {
			t.Run(string(step)+"/"+stream, func(t *testing.T) {
				l, err := natslayout.Declared(step, natslayout.Inputs{})
				require.NoError(t, err)
				users := map[string][]string{natslayout.RoleAccount: {layoutUser("role-storage", natsgrant.RoleStorage())}}
				for _, identity := range identities {
					account := l.Place(identity.occupant)
					users[account] = append(users[account], layoutUser(identity.name, identity.grant))
				}
				// The first hold imports the whole JetStream API into CLIENTS, so only the grants bound a client there.
				closed := []string{natslayout.ServingAccount, natslayout.FanoutAccount, natslayout.CatchupStoreAccount}
				if step == natslayout.StepContainment {
					closed = append(closed, natslayout.ClientsAccount)
				}
				for _, account := range closed {
					users[account] = append(users[account], layoutUser("any-"+account, unrestricted))
				}
				g := startCollectorGraph(t, l, stream, users)
				before := g.state(t)
				require.Equal(t, collectorState{messages: 2, consumers: []string{"role_markers_held"}}, before)
				for _, identity := range identities {
					conn := g.connect(t, identity.name)
					for _, call := range g.calls {
						require.NoError(t, conn.PublishRequest(call.subject, "_INBOX.refused", []byte(call.body)))
						require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
						refused := conn.LastError()
						require.ErrorIs(t, refused, nats.ErrPermissionViolation, "%s sent %s", identity.name, call.subject)
						require.ErrorContains(t, refused, `Publish to "`+call.subject+`"`, identity.name)
					}
				}
				for _, account := range closed {
					conn := g.connect(t, "any-"+account)
					for _, call := range g.calls {
						_, err := layoutAnswers(t, conn, call.subject, []byte(call.body), 1)
						require.ErrorIs(t, err, nats.ErrNoResponders, "%s reached %s", account, call.subject)
					}
				}
				require.Equal(t, before, g.state(t), "a refused collector call changed %s", stream)
				g.requireCollects(t, g.connect(t, "role-storage", nats.CustomInboxPrefix(natsgrant.RoleStorageInbox)))
			})
		}
	}
}

func TestASharedCollectorImportLetsAnotherAccountCollect(t *testing.T) {
	for _, stream := range collectorStreams {
		t.Run(stream, func(t *testing.T) {
			l, err := natslayout.Declared(natslayout.StepContainment, natslayout.Inputs{})
			require.NoError(t, err)
			role, ok := l.Account(natslayout.RoleAccount)
			require.True(t, ok)
			for i := range l.Accounts {
				account := &l.Accounts[i]
				for j, export := range account.ServiceExports {
					if strings.Contains(export.Subject, stream) && slices.Contains(export.To, natslayout.RoleAccount) {
						account.ServiceExports[j].To = append(slices.Clone(export.To), natslayout.ServingAccount)
					}
				}
				if account.Name != natslayout.ServingAccount {
					continue
				}
				for _, call := range role.ServiceImports {
					if strings.Contains(call.Subject, stream) {
						account.ServiceImports = append(account.ServiceImports, call)
					}
				}
			}
			g := startCollectorGraph(t, l, stream, map[string][]string{natslayout.ServingAccount: {layoutUser("any", unrestricted)}})
			g.requireCollects(t, g.connect(t, "any"))
		})
	}
}
