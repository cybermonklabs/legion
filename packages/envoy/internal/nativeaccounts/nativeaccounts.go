// Package nativeaccounts renders the native path's two accounts as a hub lays them out, with the
// grants of the users a test cluster and the load harness give them: catch-up's, the daemons',
// the operator's, a writer's and each session's (Accounts), fan-out's storage user's (FanoutGrant)
// and a role-service stand-in's (RoleServiceGrant). It imports no testing, so a test helper and a
// program render the same configuration from one definition.
package nativeaccounts

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fanout/router"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// The two accounts of the native path: a session reaches the store account only through what
// that account exports, so a reply a session aims at a store's subject lands in the session
// account, where no store is.
const (
	// StoreAccount has JetStream and holds every store and every trusted user: the catch-up
	// service's answering and storage users, each daemon, the operator and the writer.
	StoreAccount = "STORE"
	// SessionAccount has JetStream disabled and holds every session user.
	SessionAccount = "SESSION"
)

// The reply families of the store account's users.
const (
	// ImportReplies is where nats-server sends the answer to a request that crossed a service
	// import: it gives the request a reply subject under the importing account's reply prefix, _R_.,
	// in the exporting account, so the answering user answers an imported request there.
	ImportReplies = "_R_.>"
	// EnvoyInboxes holds each direct store-account caller's own reply prefix,
	// _INBOX_envoy.<kind>.<identity> (native.DaemonReplyPrefix for a daemon), where the answering
	// user answers a direct request.
	EnvoyInboxes = "_INBOX_envoy.>"
	// JetStreamInboxes is nats.go's own inbox family, where JetStream answers a store-account
	// client that sets no inbox prefix of its own.
	JetStreamInboxes = "_INBOX.>"
)

// FanoutInboxPrefix is the inbox prefix of fan-out's storage connections (router.InboxPrefix):
// every answer to one, JetStream's and a route request's, comes under it, the one reply family
// its grant lets it take.
const FanoutInboxPrefix = router.InboxPrefix

// fanoutRoutes are the router arm's route requests (router.RouteFamily), which a router publishes
// and a partition owner subscribes to, and a new owner's tail request, which an owner publishes
// and the router subscribes to, all as the storage user.
const fanoutRoutes = router.RouteFamily

// jetStreamAPI is the prefix of every subject of JetStream's API.
const jetStreamAPI = "$JS.API."

// PrivateWakeLane is the private wake lane of every project,
// private.<project>.notifications.legion.<token>.wake (listenerwire.ProjectWakeSubject), which the
// provisioning table's row of ENVOY_NOTIFICATIONS captures and fan-out publishes a private
// project's wake on.
var PrivateWakeLane = "private.*." + contracts.LegionWakeSubject("*")

// Layout is the users of the two accounts, each by its public nkey.
type Layout struct {
	// ResponseThreshold is the response threshold of each service export the session account
	// imports: the setting each export of listenerwire.CatchupSessionExports names
	// (listenerwire.CatchupResponseThresholdSetting).
	ResponseThreshold time.Duration
	// Answerer is the catch-up service's answering user: it publishes only answers, on
	// ImportReplies and EnvoyInboxes, and subscribes only to the catch-up endpoints and the NATS
	// Services discovery subjects ($SRV.>).
	Answerer string
	// Storage is the catch-up service's storage user, which reads and writes the stores: it
	// publishes the live subjects, the queue subjects of topology.CatchupRequestsStream with the
	// acknowledgements of its durable, the context and dead-letter records, the dead-letter notice
	// on a sender's direct subject, and JetStream's API and KV subjects, and subscribes to
	// JetStream's answers and under notifications.: a stored read's event-driven wait subscribes
	// the one subject it reads, never a wildcard, so a publish there tells it to read the store
	// again.
	Storage string
	// Operator may publish and subscribe to anything: the one store-account user that may
	// subscribe to ImportReplies or >.
	Operator string
	// Writer is the writer of stored state: it publishes into every store, ENVOY_NOTIFICATIONS and
	// ENVOY_MAILBOXES under notifications., the queue subjects and the KV subjects, and to
	// JetStream's API, and subscribes only to JetStream's answers.
	Writer string
	// Ready may only ask JetStream for the account's information.
	Ready string
	// Daemons are the daemon users, each publishing only its trusted read
	// (native.DaemonReadSubject) and subscribing only to its reply prefix
	// (native.DaemonReplyPrefix).
	Daemons []Daemon
	// Sessions are the session users of the session account, each publishing only its own
	// requests under each export (envoy.catchup.v1.*.session.<sid>.>) and subscribing only to its
	// own live subjects and its own reply prefixes.
	Sessions []Session
	// StoreUsers are further users of the store account, each held to exactly its grant.
	StoreUsers []User
}

// Daemon is a daemon user of the store account: the Legion project token it reads for, and its
// public nkey.
type Daemon struct {
	Token, NKey string
}

// Session is a session user of the session account: its session id and public nkey.
type Session struct {
	ID, NKey string
}

// User is a store-account user held to exactly its grant: Publish and Subscribe are the only
// subjects it may publish and subscribe to.
type User struct {
	NKey               string
	Publish, Subscribe []string
}

// Accounts is the accounts block of layout:
//
//   - StoreAccount, with JetStream, holds the store users, the daemon users and the further users
//     of layout. No user of it but the operator, and a further user whose grant names them, may
//     subscribe to ImportReplies or >. It exports each subject of
//     listenerwire.CatchupSessionExports as a service whose response threshold is
//     layout.ResponseThreshold, and the live subjects (native.SessionLivePrefix) as a stream.
//   - SessionAccount, with JetStream disabled, holds the session users. It imports each export
//     as a same-name wildcard service import, its local subject (to) the export's own, and the
//     live subjects as a stream.
//
// Each user authenticates with its nkey.
func Accounts(layout Layout) (string, error) {
	if layout.ResponseThreshold <= 0 {
		return "", fmt.Errorf("nativeaccounts: the response threshold is a duration above 0, not %v", layout.ResponseThreshold)
	}
	for _, key := range []struct{ name, nkey string }{
		{"answerer", layout.Answerer}, {"storage", layout.Storage}, {"operator", layout.Operator},
		{"writer", layout.Writer}, {"ready", layout.Ready},
	} {
		if key.nkey == "" {
			return "", fmt.Errorf("nativeaccounts: the %s user names no nkey", key.name)
		}
	}
	live := native.SessionLivePrefix + ">"
	var exports, imports, sessionRequests []string
	for _, export := range listenerwire.CatchupSessionExports {
		if export.ResponseThresholdSetting != listenerwire.CatchupResponseThresholdSetting {
			return "", fmt.Errorf("nativeaccounts: the session export %s takes its response threshold from %s, which a layout is not given", export.Subject, export.ResponseThresholdSetting)
		}
		under, ok := strings.CutSuffix(export.Subject, ">")
		if !ok {
			return "", fmt.Errorf("nativeaccounts: the session export %s does not end in >, so it names no subjects under a session id", export.Subject)
		}
		exports = append(exports, fmt.Sprintf("{ service: %q, response_threshold: %q }", export.Subject, layout.ResponseThreshold.String()))
		imports = append(imports, fmt.Sprintf("{ service: { account: %q, subject: %q }, to: %q }", StoreAccount, export.Subject, export.Subject))
		sessionRequests = append(sessionRequests, under)
	}
	exports = append(exports, fmt.Sprintf("{ stream: %q }", live))
	imports = append(imports, fmt.Sprintf("{ stream: { account: %q, subject: %q } }", StoreAccount, live))

	store := []string{
		UserEntry(layout.Answerer,
			[]string{ImportReplies, EnvoyInboxes},
			[]string{native.CatchupPrefix + ">", "$SRV.>"}),
		UserEntry(layout.Storage,
			[]string{
				live,
				topology.CatchupRequestsSubjects,
				// The acknowledgements of the queue's durable, in nats-server's subject form
				// $JS.ACK.<stream>.<consumer>.… and in the form its ack format v2 feature flag turns
				// on (FeatureFlagJsAckFormatV2, server/consumer.go in v2.15.1), which puts the domain
				// and the account's hash first.
				"$JS.ACK." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable + ".>",
				"$JS.ACK.*.*." + topology.CatchupRequestsStream + "." + topology.CatchupRequestsDurable + ".>",
				native.ContextPrefix + ">",
				native.DeadLetterPrefix + ">",
				// The dead-letter notice goes to the sender's direct subject,
				// notifications.agent.<project>.<sender sid>.
				contracts.AgentSubject("*", "*"),
				"$JS.API.>",
				"$KV.>",
			},
			[]string{JetStreamInboxes, "notifications.>"}),
		fmt.Sprintf("{ nkey: %q }", layout.Operator),
		UserEntry(layout.Writer,
			[]string{"notifications.>", topology.CatchupRequestsSubjects, "$KV.>", "$JS.API.>"},
			[]string{JetStreamInboxes}),
		UserEntry(layout.Ready, []string{"$JS.API.INFO"}, []string{JetStreamInboxes}),
	}
	for _, daemon := range layout.Daemons {
		read, err := native.DaemonReadSubject(daemon.Token)
		if err != nil {
			return "", fmt.Errorf("nativeaccounts: a daemon: %w", err)
		}
		prefix, err := native.DaemonReplyPrefix(daemon.Token)
		if err != nil {
			return "", fmt.Errorf("nativeaccounts: a daemon: %w", err)
		}
		store = append(store, UserEntry(daemon.NKey, []string{read}, []string{prefix + ".>"}))
	}
	for _, user := range layout.StoreUsers {
		if user.NKey == "" {
			return "", errors.New("nativeaccounts: a store user names no nkey")
		}
		store = append(store, UserEntry(user.NKey, user.Publish, user.Subscribe))
	}
	var sessions []string
	for _, session := range layout.Sessions {
		if !native.ValidNativeSessionID(session.ID) {
			return "", fmt.Errorf("nativeaccounts: %q is not a session id of the native path", session.ID)
		}
		publish := make([]string, len(sessionRequests))
		for i, under := range sessionRequests {
			publish[i] = under + session.ID + ".>"
		}
		sessions = append(sessions, UserEntry(session.NKey, publish,
			[]string{native.SessionLivePrefix + session.ID + ".>", native.SessionInboxPrefix + session.ID + ".>"}))
	}
	return fmt.Sprintf(`accounts {
  %q {
    jetstream: enabled
    users = [
      %s
    ]
    exports: [
      %s
    ]
  }
  %q {
    jetstream: disabled
    users = [
      %s
    ]
    imports: [
      %s
    ]
  }
}
`, StoreAccount, strings.Join(store, "\n      "), strings.Join(exports, "\n      "),
		SessionAccount, strings.Join(sessions, "\n      "), strings.Join(imports, "\n      ")), nil
}

// UserEntry is one nkey user of a configuration, with its grant.
func UserEntry(nkey string, publish, subscribe []string) string {
	return fmt.Sprintf("{ nkey: %q, permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } } }",
		nkey, quoted(publish), quoted(subscribe))
}

func quoted(subjects []string) string {
	out := make([]string, len(subjects))
	for index, subject := range subjects {
		out[index] = fmt.Sprintf("%q", subject)
	}
	return strings.Join(out, ", ")
}

// FanoutGrant is fan-out's storage user's grant, the permissions a deployment gives fan-out's
// store-account identity, each the least its writes and reads need, with the durables of
// ENVOY_NOTIFICATIONS it reads through by their canonical names. It publishes:
//
//   - session copies and markers, and mailbox fences, into ENVOY_MAILBOXES, and copy fences,
//     retirement requests, authority changes and pass records into ENVOY_NOTIFICATIONS;
//   - the stored-message reads of envoy_context_records' stream at its leader, by which the
//     head-record adapter reads a context's authority parts and topic texts, the stream's
//     information, and the conditional writes of its head keys, which fan-out makes for a
//     registration's confirmation alone;
//   - its readiness report on the shared wake lane (bus.LegionWakeTopic), and a project's wake on
//     its public lane, notifications.legion.<token>.wake, and its private one, PrivateWakeLane;
//   - deletes of single messages of both streams, by sequence, for the fence versions it replaces,
//     and their information and the stored-message reads a stream's leader answers;
//   - the information and next-message requests of each of its durables, and their
//     acknowledgements, in both of nats-server's acknowledgement subject forms;
//   - the ordered consumers it reads envoy_presence and envoy_session_positions through;
//   - envoy_fanout's writes (compare-and-set puts and atomic batches), direct gets, information and
//     the stored-message reads its leader answers, the liveness bucket's writes, direct gets and
//     information, and the direct gets and information of envoy_private_projects;
//   - the router arm's route requests and their answers, under FanoutInboxPrefix.
//
// It subscribes to its own inbox prefix and to the route requests.
func FanoutGrant(durables []string) (publish, subscribe []string) {
	notifications, mailboxes := bus.Stream, native.MailboxStream
	state := "KV_" + topology.FanoutStateBucket
	liveness := "KV_" + topology.FanoutLivenessBucket
	privateProjects := "KV_" + bus.PrivateProjectsBucket
	publish = []string{
		native.SessionMailboxPrefix + ">",
		native.MailboxFencePrefix + ">",
		native.CopyFencePrefix + ">",
		native.RetirePrefix + ">",
		native.AuthorityRecordPrefix + ">",
		native.AuthorityPassSubject,
		bus.LegionWakeTopic,
		contracts.LegionWakeSubject("*"),
		PrivateWakeLane,
		jetStreamAPI + "STREAM.MSG.DELETE." + mailboxes,
		jetStreamAPI + "STREAM.MSG.DELETE." + notifications,
		jetStreamAPI + "STREAM.INFO." + notifications,
		jetStreamAPI + "STREAM.INFO." + mailboxes,
		jetStreamAPI + "STREAM.MSG.GET." + notifications,
		jetStreamAPI + "STREAM.MSG.GET." + mailboxes,
		jetStreamAPI + "STREAM.MSG.GET.KV_" + native.ContextRecordsBucket,
		jetStreamAPI + "STREAM.INFO.KV_" + native.ContextRecordsBucket,
		"$KV." + native.ContextRecordsBucket + "." + native.ContextHeadKeyToken + ".>",
	}
	for _, durable := range durables {
		publish = append(publish,
			jetStreamAPI+"CONSUMER.INFO."+notifications+"."+durable,
			jetStreamAPI+"CONSUMER.MSG.NEXT."+notifications+"."+durable,
			// nats-server's acknowledgement subject, $JS.ACK.<stream>.<consumer>.…, and the form its
			// ack format v2 feature flag turns on, which puts the domain and the account's hash first.
			"$JS.ACK."+notifications+"."+durable+".>",
			"$JS.ACK.*.*."+notifications+"."+durable+".>",
		)
	}
	for _, bucket := range []string{"KV_" + native.PresenceBucket, "KV_" + native.PositionsBucket} {
		publish = append(publish, orderedReads(bucket)...)
	}
	publish = append(publish,
		"$KV."+topology.FanoutStateBucket+".>",
		jetStreamAPI+"DIRECT.GET."+state,
		jetStreamAPI+"DIRECT.GET."+state+".>",
		jetStreamAPI+"STREAM.INFO."+state,
		jetStreamAPI+"STREAM.MSG.GET."+state,
		"$KV."+topology.FanoutLivenessBucket+".>",
		jetStreamAPI+"DIRECT.GET."+liveness,
		jetStreamAPI+"DIRECT.GET."+liveness+".>",
		jetStreamAPI+"STREAM.INFO."+liveness,
		jetStreamAPI+"DIRECT.GET."+privateProjects,
		jetStreamAPI+"DIRECT.GET."+privateProjects+".>",
		jetStreamAPI+"STREAM.INFO."+privateProjects,
		fanoutRoutes,
		FanoutInboxPrefix+".>",
	)
	return publish, []string{FanoutInboxPrefix + ".>", fanoutRoutes}
}

// orderedReads are the publishes an ordered consumer of stream sends: the stream's information,
// the consumer's create, and its delete when it starts over, its pulls, and the answers to the
// server's flow control of a pushed one.
func orderedReads(stream string) []string {
	return []string{
		jetStreamAPI + "STREAM.INFO." + stream,
		jetStreamAPI + "CONSUMER.CREATE." + stream,
		jetStreamAPI + "CONSUMER.CREATE." + stream + ".>",
		jetStreamAPI + "CONSUMER.DELETE." + stream + ".>",
		jetStreamAPI + "CONSUMER.MSG.NEXT." + stream + ".>",
		"$JS.FC." + stream + ".>",
	}
}

// RoleServiceGrant is a role-service stand-in's grant: it publishes role mailbox copies and sender
// notices, the role service's writes fan-out reads or must leave alone, and asks JetStream's API,
// and takes its answers on nats.go's own inbox.
func RoleServiceGrant() (publish, subscribe []string) {
	return []string{native.RoleMailboxPrefix + ">", bus.KeptTopicPrefix + "session.>", jetStreamAPI + ">"}, []string{JetStreamInboxes}
}
