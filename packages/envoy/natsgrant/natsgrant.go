package natsgrant

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

type Permissions struct {
	Publish, Subscribe         []string
	PublishDeny, SubscribeDeny []string
}

const (
	jsAPI      = "$JS.API."
	jsAck      = "$JS.ACK."
	jsFlow     = "$JS.FC."
	kvStream   = "KV_"
	kvSubjects = "$KV."
)

const inboxes = nats.InboxPrefix + ">"

const resumeLane = bus.SessionResumeSubjectPrefix + ">"

func listenerGrant(machineID string) Permissions {
	durable := bus.ListenerDurable(machineID)
	publish := []string{
		bus.NotificationTopicPrefix + ">",
		jsAPI + "STREAM.INFO." + bus.Stream,
		jsAPI + "STREAM.CREATE." + bus.Stream,
		jsAPI + "STREAM.UPDATE." + bus.Stream,
		jsAPI + "STREAM.MSG.GET." + bus.Stream,
		jsAPI + "CONSUMER.INFO." + bus.Stream + "." + durable,
		jsAPI + "CONSUMER.CREATE." + bus.Stream + "." + durable,
		jsAck + bus.Stream + "." + durable + ".>",
		jsAPI + "INFO",
		jsAPI + "STREAM.NAMES",
	}
	for _, bucket := range bus.ListenerBuckets() {
		publish = append(publish, KVWrite(bucket)...)
	}
	publish = append(publish, ListenerState(machineID)...)
	publish = append(publish, LastSeen()...)
	publish = append(publish, jsAPI+"STREAM.PURGE."+kvStream+bus.InterestBucket, jsAPI+"STREAM.PURGE."+kvStream+bus.KnownSessionBucket)
	return Permissions{
		Publish: publish,
		Subscribe: []string{
			inboxes,
			contracts.RoleTopicPrefix + "> " + bus.ListenerQueue(machineID),
			contracts.RoleTopicPrefix + "> " + bus.RoleLaneQueue,
		},
		PublishDeny:   []string{dispatchLane, githubLane, ciLane},
		SubscribeDeny: []string{ciLane},
	}
}

func sessionConsumerCalls() []string {
	return []string{
		jsAPI + "CONSUMER.CREATE." + bus.Stream + ".*",
		jsAPI + "CONSUMER.CREATE." + bus.Stream + ".*.>",
		jsAPI + "CONSUMER.INFO." + bus.Stream + ".*",
		jsAPI + "CONSUMER.DELETE." + bus.Stream + ".*",
		jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + ".*",
		jsAPI + "CONSUMER.PAUSE." + bus.Stream + ".*",
		jsAPI + "CONSUMER.RESET." + bus.Stream + ".*",
		jsAPI + "CONSUMER.LIST." + bus.Stream,
		jsAck + bus.Stream + ".*.>",
	}
}

func ConsumerRepairs() []string {
	stream := kvStream + bus.ConsumerRepairsBucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.CREATE." + stream,
		jsAPI + "STREAM.MSG.GET." + stream,
		kvSubjects + bus.ConsumerRepairsBucket + ".>",
	}
}

func Listener(machineID string) Permissions {
	grant := listenerGrant(machineID)
	grant.Publish = append(grant.Publish, jsAPI+"STREAM.PURGE."+kvStream+bus.MergeStateBucket)
	grant.Publish = append(grant.Publish, sessionConsumerCalls()...)
	grant.Publish = append(grant.Publish, KVRecordStore(consumernames.SessionBucket)...)
	grant.Publish = append(grant.Publish, ConsumerRepairs()...)
	grant.Publish = append(grant.Publish, bus.DirectSendOriginSubject, bus.DirectSendHandledSubject)
	return grant
}

func ListenerHost(machineID string) Permissions {
	grant := Listener(machineID)
	grant.Subscribe = append(grant.Subscribe, bus.NotificationTopicPrefix+">")
	return grant
}

const edgeInboxPrefix = "_INBOX_envoy_edge_"

func EdgeInboxPrefix(machineID string) string {
	return edgeInboxPrefix + bus.ListenerSpelling(machineID)
}

func EdgeRelayReplyPrefix(machineID string) string {
	return bus.RelayReplyPrefix + bus.ListenerSpelling(machineID)
}

func Edge(machineID string, projects []string) (Permissions, error) {
	if !MachineIDToken(machineID) {
		return Permissions{}, fmt.Errorf("natsgrant: the edge's machine id %q is empty or holds a wildcard, a space or a control character", machineID)
	}
	if err := bus.CheckListenerMachineID(machineID); err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the edge's machine id %q %w", machineID, err)
	}
	if len(projects) == 0 {
		return Permissions{}, errors.New("natsgrant: the edge serves no project")
	}
	if err := oauthwire.ValidProjects(projects); err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the edge's projects %q are no list of project keys: %w", projects, err)
	}
	removed := []string{bus.NotificationTopicPrefix + ">"}
	for _, bucket := range bus.ListenerBuckets() {
		removed = append(removed, jsAPI+"DIRECT.GET."+kvStream+bucket+".>")
	}
	removed = append(removed, ListenerState(machineID)...)
	removed = append(removed, LastSeen()...)
	removed = append(removed, jsAPI+"STREAM.PURGE."+kvStream+bus.MergeStateBucket)
	publish := []string{contracts.AgentTopicPrefix + ">"}
	for _, project := range projects {
		publish = append(publish, contracts.RoleTopicPrefix+project+".>")
	}
	for _, project := range projects {
		publish = append(publish, bus.LegionReportSubject(project))
	}
	publish = append(publish,
		bus.DeliverSubjectPrefix+"*",
		bus.RelayReplyPrefix+">",
		bus.SessionResumeSubjectPrefix+">",
		bus.ExceptionTopicPrefix+contracts.AgentTopicPrefix+">",
	)
	for _, project := range projects {
		publish = append(publish, bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+project+".>")
	}
	listener := Listener(machineID)
	for _, entry := range listener.Publish {
		switch {
		case slices.Contains(removed, entry), configuresStream(entry), entry == bus.DirectSendOriginSubject:
		case entry == kvSubjects+consumernames.SessionBucket+".>":
			publish = append(publish, edgeSelectionWrites(machineID)...)
		default:
			publish = append(publish, entry)
		}
	}
	return Permissions{
		Publish:     publish,
		Subscribe:   []string{EdgeInboxPrefix(machineID) + ".>", bus.DeliverSubjectPrefix + "*", EdgeRelayReplyPrefix(machineID) + ".>"},
		PublishDeny: listener.PublishDeny,
	}, nil
}

func edgeSelectionWrites(machineID string) []string {
	return []string{
		kvSubjects + consumernames.SessionBucket + ".*",
		kvSubjects + consumernames.SessionBucket + "." + consumernames.DurableKey(bus.ListenerDurable(machineID)),
	}
}

func KVWrite(bucket string) []string {
	stream := kvStream + bucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.CREATE." + stream,
		jsAPI + "STREAM.UPDATE." + stream,
		jsAPI + "DIRECT.GET." + stream + ".>",
		jsAPI + "STREAM.MSG.GET." + stream,
		kvSubjects + bucket + ".>",
		jsAPI + "CONSUMER.CREATE." + stream + ".>",
		jsAPI + "CONSUMER.DELETE." + stream + ".>",
		jsFlow + stream + ".>",
	}
}

func KVRecordStore(bucket string) []string {
	return []string{
		jsAPI + "STREAM.MSG.GET." + kvStream + bucket,
		kvSubjects + bucket + ".>",
	}
}

func KVRead(bucket string) []string {
	stream := kvStream + bucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.MSG.GET." + stream,
	}
}

func ListenerState(machineID string) []string {
	durable := bus.ListenerDurable(machineID)
	return keyedBucketCalls(bus.ListenerStateBucket,
		bus.ListenerLeaseKey(machineID),
		bus.ListenerHandBackPrefix(durable)+"*",
		bus.ListenerLedgerPrefix(durable)+"*.*",
	)
}

func keyedBucketCalls(bucket string, keys ...string) []string {
	stream := kvStream + bucket
	calls := []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.CREATE." + stream,
		jsAPI + "STREAM.UPDATE." + stream,
	}
	for _, key := range keys {
		calls = append(calls, jsAPI+"DIRECT.GET."+stream+"."+kvSubjects+bucket+"."+key)
	}
	for _, key := range keys {
		calls = append(calls, kvSubjects+bucket+"."+key)
	}
	return calls
}

func LastSeen() []string {
	return keyedBucketCalls(bus.LastSeenBucket, bus.LastSeenPrefix+"*")
}

func PrivateProjectsRead() []string {
	return privateProjectsCalls(false)
}

func PrivateProjectsWrite() []string {
	return privateProjectsCalls(true)
}

func privateProjectsCalls(write bool) []string {
	const stream = kvStream + bus.PrivateProjectsBucket
	size := 5
	if write {
		size++
	}
	calls := make([]string, 0, size)
	calls = append(calls,
		jsAPI+"STREAM.INFO."+stream,
		jsAPI+"STREAM.MSG.GET."+stream,
		jsAPI+"CONSUMER.CREATE."+stream+".>",
		jsAPI+"CONSUMER.DELETE."+stream+".>",
		jsFlow+stream+".>",
	)
	if write {
		calls = append(calls, "$KV."+bus.PrivateProjectsBucket+".>")
	}
	return calls
}

func DispatchDurables() []string {
	return []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable, bus.DispatchLegionStateDurable}
}

func DispatchReservedDurables() []string {
	return append(DispatchDurables(), bus.DispatchCIDurable, bus.DispatchMergeBotRunnerDurable)
}

func Dispatch(machineID string) Permissions {
	listener := publishing(listenerGrant(machineID), dispatchLane, ciLane)
	listener = publishing(listener, githubLane)
	publish := listener.Publish
	publish = append(publish, bus.DirectSendOriginSubject)
	for _, durable := range DispatchDurables() {
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+bus.Stream+"."+durable,
			jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable+".>",
		)
		if durable == bus.DispatchDeliveryDurable {
			publish = append(publish, jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable)
		}
		publish = append(publish,
			jsAPI+"CONSUMER.DELETE."+bus.Stream+"."+durable,
			jsAck+bus.Stream+"."+durable+".>",
		)
	}
	publish = append(publish,
		jsAPI+"CONSUMER.INFO."+bus.Stream+"."+bus.DispatchCIDurable,
		jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+bus.DispatchCIDurable,
		jsAPI+"CONSUMER.MSG.NEXT."+bus.Stream+"."+bus.DispatchCIDurable,
		jsAck+bus.Stream+"."+bus.DispatchCIDurable+".>",
	)
	durable := bus.DispatchMergeBotRunnerDurable
	publish = append(publish,
		jsAPI+"CONSUMER.INFO."+bus.Stream+"."+durable,
		jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable+".>",
		jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+durable,
		jsAPI+"CONSUMER.MSG.NEXT."+bus.Stream+"."+durable,
		jsAck+bus.Stream+"."+durable+".>",
	)
	publish = append(publish, KVWrite(bus.WebhookRedeliveryBucket)...)
	publish = append(publish, jsAPI+"CONSUMER.INFO."+bus.Stream+"."+bus.ClickHouseDurable)
	publish = append(publish, contracts.AgentStreamControlSubject("*"), bus.RoomSubjectPrefix+">")
	return Permissions{
		Publish:     publish,
		Subscribe:   append(listener.Subscribe, contracts.AgentStreamFramesSubject("*"), bus.RoomSubjectPrefix+">"),
		PublishDeny: append(listener.PublishDeny, resumeLane),
	}
}

func session(sessionID, replies string) Permissions {
	return Permissions{
		Publish: []string{replies, contracts.AgentStreamFramesSubject(sessionID)},
		Subscribe: []string{
			bus.DeliverSubject(sessionID),
			contracts.AgentStreamControlSubject(sessionID),
		},
	}
}

func SessionPattern() Permissions {
	return session("*", inboxes)
}

func Session(sessionID string) (Permissions, error) {
	if !SessionToken(sessionID) {
		return Permissions{}, fmt.Errorf("session id %q is not one subject token", sessionID)
	}
	return session(sessionID, bus.SessionReplies(sessionID)), nil
}

func SessionToken(id string) bool {
	return native.ValidSubjectToken(id)
}

func MachineIDToken(id string) bool {
	return id != "" && !strings.ContainsFunc(id, func(r rune) bool {
		return r == '*' || r == '>' || unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

func ServiceMachineID(id string) bool {
	return MachineIDToken(id) && !strings.ContainsAny(id, "/=") && id != "-"
}

func Daemon() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "STREAM.INFO." + bus.Stream,
			jsAPI + "STREAM.MSG.GET." + bus.Stream,
			jsAPI + "CONSUMER.INFO." + bus.Stream + ".>",
			jsAPI + "CONSUMER.CREATE." + bus.Stream + ".>",
			jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + ".>",
			jsAck + bus.Stream + ".>",
			githubRateLane,
		},
		Subscribe: []string{
			bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + ">",
			inboxes,
		},
	}
}

const githubRateLane = contracts.GithubRateTopicPrefix + ">"

func Host(machineID string) Permissions {
	listener, agent := listenerGrant(machineID), SessionPattern()
	subscribe := union(listener.Subscribe, []string{bus.NotificationTopicPrefix + ">"})
	outside := slices.DeleteFunc(agent.Subscribe, func(entry string) bool {
		return strings.HasPrefix(entry, bus.NotificationTopicPrefix)
	})
	return Permissions{
		Publish:       slices.DeleteFunc(union(listener.Publish, agent.Publish), configuresStream),
		Subscribe:     union(subscribe, outside),
		PublishDeny:   union(listener.PublishDeny, agent.PublishDeny),
		SubscribeDeny: listener.SubscribeDeny,
	}
}

func configuresStream(entry string) bool {
	return strings.HasPrefix(entry, jsAPI+"STREAM.CREATE.") || strings.HasPrefix(entry, jsAPI+"STREAM.UPDATE.")
}

func Measure() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "INFO",
			jsAPI + "STREAM.NAMES",
			jsAPI + "STREAM.LIST",
			jsAPI + "STREAM.INFO.*",
			jsAPI + "CONSUMER.NAMES.*",
			jsAPI + "CONSUMER.LIST.*",
			jsAPI + "CONSUMER.INFO.*.*",
			jsAPI + "DIRECT.GET." + kvStream + bus.ListenerStateBucket + "." + kvSubjects + bus.ListenerStateBucket + ".lease.>",
			jsAPI + "STREAM.MSG.GET." + kvStream + consumernames.SessionBucket,
			legacyMeasureInbox + ".cutover.>",
			MeasureInbox + ".cutover.>",
		},
		Subscribe: []string{legacyMeasureInbox + ".>", MeasureInbox + ".>"},
	}
}

const JSReadInbox = "_INBOX_legion_jsread"

func JSRead() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "INFO",
			jsAPI + "STREAM.NAMES",
			jsAPI + "STREAM.LIST",
			jsAPI + "STREAM.INFO.*",
			jsAPI + "CONSUMER.NAMES.*",
			jsAPI + "CONSUMER.LIST.*",
			jsAPI + "CONSUMER.INFO.*.*",
		},
		Subscribe: []string{JSReadInbox + ".>"},
	}
}

const ProofFrontierInbox = "_INBOX_proof_frontier"

func ProofFrontier(projects []string) (Permissions, error) {
	if len(projects) == 0 {
		return Permissions{}, errors.New("natsgrant: proof-frontier requires at least one project key")
	}
	if err := oauthwire.ValidProjects(projects); err != nil {
		return Permissions{}, fmt.Errorf("natsgrant: the proof-frontier projects %q are no list of project keys: %w", projects, err)
	}

	const durablePrefix = bus.Stream + ".proof-frontier-dispatch-"
	publish := make([]string, 0, 3*len(projects))
	for _, project := range projects {
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+durablePrefix+project,
			jsAPI+"CONSUMER.MSG.NEXT."+durablePrefix+project,
			jsAck+durablePrefix+project+".>",
		)
	}
	return Permissions{Publish: publish, Subscribe: []string{ProofFrontierInbox + ".>"}}, nil
}

const StepDownInbox = "_INBOX_envoy_stepdown"

func StepDown() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "STREAM.LEADER.STEPDOWN." + bus.Stream,
			jsAPI + "CONSUMER.LEADER.STEPDOWN." + bus.Stream + ".>",
		},
		Subscribe: []string{StepDownInbox + ".>"},
	}
}

const OSSVFindInbox = "_INBOX_ossv_find"

const OSSVFindConsumersInbox = "_INBOX_ossv_find_consumers"

const OSSVFindDurable = "ossv-find-builder"

func OSSVFind() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "CONSUMER.INFO." + bus.Stream + "." + OSSVFindDurable,
			jsAPI + "CONSUMER.MSG.NEXT." + bus.Stream + "." + OSSVFindDurable,
			jsAck + bus.Stream + "." + OSSVFindDurable + ".>",
		},
		Subscribe: []string{OSSVFindInbox + ".>"},
	}
}

func OSSVFindConsumers() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "CONSUMER.CREATE." + bus.Stream + "." + OSSVFindDurable,
			jsAPI + "CONSUMER.INFO." + bus.Stream + "." + OSSVFindDurable,
		},
		Subscribe: []string{OSSVFindConsumersInbox + ".>"},
	}
}

const ClickHouseCIDurable = "clickhouse-ci"

type clickHouseDurable struct{ stream, durable string }

func clickHouseDurables() []clickHouseDurable {
	return []clickHouseDurable{{bus.Stream, bus.ClickHouseDurable}, {topology.CIEventsStream, ClickHouseCIDurable}}
}

func ClickHouse() Permissions {
	var publish []string
	for _, d := range clickHouseDurables() {
		durable := d.stream + "." + d.durable
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+durable,
			jsAPI+"CONSUMER.MSG.NEXT."+durable,
			jsAck+durable+".>",
		)
	}
	return Permissions{Publish: publish, Subscribe: []string{inboxes}}
}

const ConsumerAgeInbox = ReplyRoot + "._consumer_age"

func ConsumerAge() Permissions {
	var publish []string
	for _, d := range clickHouseDurables() {
		publish = append(publish,
			jsAPI+"CONSUMER.INFO."+d.stream+"."+d.durable,
			jsAPI+"STREAM.MSG.GET."+d.stream,
		)
	}
	return Permissions{Publish: publish, Subscribe: []string{ConsumerAgeInbox + ".>"}}
}

const ConsumerDrillInbox = ReplyRoot + "._consumer_drill"

func ConsumerDrill() Permissions {
	const durable = bus.Stream + ".clickhouse-drill"
	return Permissions{
		Publish: []string{
			jsAPI + "CONSUMER.CREATE." + durable,
			jsAPI + "CONSUMER.INFO." + durable,
			jsAPI + "CONSUMER.DELETE." + durable,
			jsAPI + "STREAM.INFO." + bus.Stream,
			jsAPI + "STREAM.MSG.GET." + bus.Stream,
		},
		Subscribe: []string{ConsumerDrillInbox + ".>"},
	}
}

const CaptureReadInbox = ReplyRoot + "._capture_read"

func CaptureRead() Permissions {
	return Permissions{
		Publish: []string{
			jsAPI + "STREAM.INFO." + bus.Stream,
			jsAPI + "STREAM.MSG.GET." + bus.Stream,
			jsAPI + "CONSUMER.INFO." + bus.Stream + "." + bus.ClickHouseDurable,
		},
		Subscribe: []string{CaptureReadInbox + ".>"},
	}
}

const TopologyInbox = ReplyRoot + "._topology"

func Topology() Permissions {
	publish := []string{jsAPI + "INFO"}
	for _, store := range topology.Declared() {
		stream := store.Name()
		publish = append(publish,
			jsAPI+"STREAM.INFO."+stream,
			jsAPI+"STREAM.CREATE."+stream,
			jsAPI+"STREAM.UPDATE."+stream,
		)
		publish = append(publish, declaredConsumerCalls(store)...)
	}
	return Permissions{Publish: publish, Subscribe: []string{TopologyInbox + ".>"}}
}

func declaredConsumerCalls(store topology.Store) []string {
	var calls []string
	for _, consumer := range store.Consumers {
		durable := store.Name() + "." + consumer.Config.Durable
		calls = append(calls,
			jsAPI+"CONSUMER.INFO."+durable,
			jsAPI+"CONSUMER.CREATE."+durable,
			jsAPI+"CONSUMER.CREATE."+durable+".>",
		)
	}
	return calls
}

const ReplyRoot = "_INBOX_envoy"

const MeasureInbox = ReplyRoot + "._measure"

const legacyMeasureInbox = "_INBOX_envoy_measure"

type OperatorPhase string

const (
	OperatorPhaseReleased OperatorPhase = "released"
	OperatorPhasePrepare  OperatorPhase = "prepare"
	OperatorPhaseHeld     OperatorPhase = "held"
)

const OperatorInbox = ReplyRoot + "._operator"

const HoldBarrierStream = "ENVOY_HOLD_BARRIER"

const measureStream = topology.MeasureStream

func copiedBuckets() []string {
	return []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.CIStateBucket}
}

func otherProtectedBuckets() []string {
	return []string{kvStream + bus.LegionAgentBucket, kvStream + bus.DPoPProofBucket, kvStream + bus.WebhookRedeliveryBucket}
}

func otherDeclaredStreams() []string {
	return append([]string{bus.Stream}, otherProtectedBuckets()...)
}

func operatorReleased() []string {
	publish := []string{
		jsAPI + "INFO",
		jsAPI + "STREAM.INFO." + bus.Stream,
		jsAPI + "STREAM.INFO." + kvStream + consumernames.SessionBucket,
	}
	for _, bucket := range copiedBuckets() {
		publish = append(publish, jsAPI+"STREAM.INFO."+kvStream+bucket)
	}
	return append(publish,
		jsAPI+"STREAM.MSG.GET."+kvStream+consumernames.SessionBucket,
		jsAPI+"CONSUMER.NAMES."+bus.Stream,
		jsAPI+"CONSUMER.INFO."+bus.Stream+".*",
		jsAPI+"STREAM.INFO."+measureStream,
	)
}

func operatorPrepare() []string {
	publish := append(operatorReleased(), jsAPI+"CONSUMER.CREATE."+bus.Stream+".*")
	for _, stream := range otherProtectedBuckets() {
		publish = append(publish, jsAPI+"STREAM.INFO."+stream)
	}
	return publish
}

func operatorHeld() []string {
	publish := append(operatorPrepare(),
		jsAPI+"STREAM.CREATE."+HoldBarrierStream,
		jsAPI+"STREAM.DELETE."+HoldBarrierStream,
		jsAPI+"STREAM.LIST",
		jsAPI+"STREAM.NAMES",
		jsAPI+"CONSUMER.LIST.*",
		jsAPI+"CONSUMER.DELETE."+bus.Stream+".*",
		jsAPI+"STREAM.CREATE."+measureStream,
		kvSubjects+consumernames.SessionBucket+".>",
		jsAPI+"STREAM.CREATE."+kvStream+consumernames.SessionBucket,
		jsAPI+"STREAM.SNAPSHOT."+kvStream+consumernames.SessionBucket,
		"$JS.SNAPSHOT.ACK."+kvStream+consumernames.SessionBucket+".>",
		jsAPI+"STREAM.RESTORE."+kvStream+consumernames.SessionBucket,
		"$JS.SNAPSHOT.RESTORE."+kvStream+consumernames.SessionBucket+".*",
	)
	for _, bucket := range copiedBuckets() {
		stream := kvStream + bucket
		publish = append(publish,
			jsAPI+"STREAM.CREATE."+stream,
			jsAPI+"STREAM.UPDATE."+stream,
			jsAPI+"STREAM.DELETE."+stream,
			jsAPI+"STREAM.SNAPSHOT."+stream,
			"$JS.SNAPSHOT.ACK."+stream+".>",
			jsAPI+"STREAM.RESTORE."+stream,
			"$JS.SNAPSHOT.RESTORE."+stream+".*",
			kvSubjects+bucket+".hold.barrier.*",
		)
	}
	for _, stream := range otherDeclaredStreams() {
		publish = append(publish, jsAPI+"STREAM.CREATE."+stream)
	}
	for _, stream := range otherDeclaredStreams() {
		publish = append(publish, jsAPI+"STREAM.UPDATE."+stream)
	}
	publish = append(publish, jsAPI+"STREAM.DELETE.*", jsAPI+"CONSUMER.DELETE.*.*")
	publish = append(publish, jsAPI+"STREAM.MSG.GET."+bus.Stream, jsAPI+"STREAM.PURGE."+bus.Stream)
	for _, stream := range otherDeclaredStreams() {
		publish = append(publish,
			jsAPI+"STREAM.SNAPSHOT."+stream,
			"$JS.SNAPSHOT.ACK."+stream+".>",
			jsAPI+"STREAM.RESTORE."+stream,
			"$JS.SNAPSHOT.RESTORE."+stream+".*",
		)
	}
	return publish
}

func Operator(phase OperatorPhase) Permissions {
	var publish []string
	switch phase {
	case OperatorPhasePrepare:
		publish = operatorPrepare()
	case OperatorPhaseHeld:
		publish = operatorHeld()
	default:
		publish = operatorReleased()
	}
	return Permissions{Publish: publish, Subscribe: []string{OperatorInbox + ".>"}}
}

const holdProbeSubject = "_ENVOY_HOLD_PROBE.none"

func HoldProbe() Permissions {
	return Permissions{Publish: []string{holdProbeSubject}, Subscribe: []string{holdProbeSubject}}
}

const systemAccountPrefix = "$SYS"

func NamesSystemSubject(p Permissions) (string, bool) {
	for _, entries := range [...][]string{p.Publish, p.Subscribe} {
		for _, entry := range entries {
			fields := strings.Fields(entry)
			if len(fields) == 0 {
				continue
			}
			first, _, _ := strings.Cut(fields[0], ".")
			if first == systemAccountPrefix || first == "*" || first == ">" {
				return entry, true
			}
		}
	}
	return "", false
}

func OpenDirection(p Permissions) (string, bool) {
	blank := func(entry string) bool { return strings.TrimSpace(entry) == "" }
	switch {
	case len(p.Publish) == 0 || slices.ContainsFunc(p.Publish, blank):
		return "publish", true
	case len(p.Subscribe) == 0 || slices.ContainsFunc(p.Subscribe, blank):
		return "subscribe", true
	}
	return "", false
}

func union(a, b []string) []string {
	for _, entry := range b {
		if !slices.Contains(a, entry) {
			a = append(a, entry)
		}
	}
	return a
}
