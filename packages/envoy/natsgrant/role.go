package natsgrant

import (
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

const (
	RoleRPCInbox     = ReplyRoot + ".role-rpc.service"
	RoleStorageInbox = ReplyRoot + ".role-storage.service"
	// RoleMarksReader is the role service's durable on the marks stream. The role service reads it
	// and never creates it: no ordinary identity creates a consumer in the account that holds the
	// marks, so provisioning makes it.
	RoleMarksReader = "envoy-roles-" + native.MarksBucket
	// RoleMarksFence is the only key of the marks bucket the role service writes.
	RoleMarksFence = kvSubjects + native.MarksBucket + ".roles-fence"
)

var roleReplyAccountWords = []string{
	"mailboxes",
	"notifications",
	"legacy",
	"roleclaims",
	"cistate",
	"roleleases",
	"rolesuccession",
	"presence",
	"redelivery",
	"store",
}

// RoleRPC permits static replies and the role service's request and SDK monitor subscriptions.
func RoleRPC() Permissions {
	deny := make([]string, 0, len(roleReplyAccountWords)+1)
	for _, account := range roleReplyAccountWords {
		deny = append(deny, ReplyRoot+".*.*."+account+".>")
	}
	deny = append(deny, RoleStorageInbox+".>")
	subscribe := []string{
		RoleRPCInbox + ".>",
		native.RoleServicePrefix + native.RoleReadVerb + ".>",
		native.RoleServicePrefix + native.RoleSendVerb + ".>",
		native.RoleServicePrefix + native.RoleCompleteVerb + ".listener.>",
		native.RoleServicePrefix + native.RoleClaimVerb + "." + native.RoleCallerListener + ".*.*",
		native.RoleServicePrefix + native.RoleReleaseVerb + "." + native.RoleCallerListener + ".*.*",
	}
	for _, verb := range []string{"PING", "INFO", "STATS"} {
		subscribe = append(subscribe,
			"$SRV."+verb,
			"$SRV."+verb+"."+native.RoleServiceName,
			"$SRV."+verb+"."+native.RoleServiceName+".*",
		)
	}
	return built(Permissions{
		Publish:     []string{"_R_.>", ReplyRoot + ".>"},
		Subscribe:   subscribe,
		PublishDeny: deny,
	})
}

func roleBucketStorageCalls(bucket string) []string {
	stream := kvStream + bucket
	return []string{
		jsAPI + "STREAM.INFO." + stream,
		jsAPI + "STREAM.MSG.GET." + stream,
		jsAPI + "STREAM.PURGE." + stream,
		kvSubjects + bucket + ".>",
		jsAPI + "CONSUMER.CREATE." + stream + ".*",
		jsAPI + "CONSUMER.INFO." + stream + ".*",
		jsAPI + "CONSUMER.MSG.NEXT." + stream + ".*",
		jsAPI + "CONSUMER.DELETE." + stream + ".*",
	}
}

// RoleStorage has no request subscription or reply publication authority.
func RoleStorage() Permissions {
	publish := []string{jsAPI + "INFO"}
	publish = append(publish, roleBucketStorageCalls(topology.RoleLeaseBucket)...)
	publish = append(publish, jsAPI+"DIRECT.GET."+kvStream+topology.RoleLeaseBucket)
	publish = append(publish, roleBucketStorageCalls(topology.RoleSuccessionBucket)...)
	publish = append(publish,
		jsAPI+"STREAM.INFO."+native.MailboxStream,
		jsAPI+"STREAM.MSG.GET."+native.MailboxStream,
		jsAPI+"STREAM.MSG.DELETE."+native.MailboxStream,
		native.RoleMailboxPrefix+">",
		jsAPI+"STREAM.INFO."+bus.Stream,
		jsAPI+"STREAM.MSG.GET."+bus.Stream,
		bus.KeptTopicPrefix+"session.>",
		bus.KeptTopicPrefix+"daemon.>",
		bus.KeptTopicPrefix+"expired.>",
		bus.KeptTopicPrefix+"fence.>",
		bus.RoleDeadLetterSubjects,
		bus.LegionWakeTopic,
		native.OwnerWakePrefix+"*",
		native.RoleExecuteSubject,
	)
	for _, bucket := range []string{bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.InterestBucket, bus.PrivateProjectsBucket, native.PresenceBucket, topology.SenderBudgetBucket, native.MarksBucket} {
		publish = append(publish, KVRead(bucket)...)
	}
	publish = append(publish, kvSubjects+topology.SenderBudgetBucket+".*")
	marks := kvStream + native.MarksBucket
	fanoutKeyGet := jsAPI + "DIRECT.GET." + kvStream + topology.FanoutStateBucket + "." + kvSubjects + topology.FanoutStateBucket + "."
	publish = append(publish,
		fanoutKeyGet+bus.FanoutReadinessKey,
		fanoutKeyGet+native.MarksReconciledKey,
		RoleMarksFence,
		jsAPI+"DIRECT.GET."+marks,
		jsAPI+"CONSUMER.INFO."+marks+"."+RoleMarksReader,
		jsAPI+"CONSUMER.MSG.NEXT."+marks+"."+RoleMarksReader,
	)
	return built(Permissions{
		Publish:     publish,
		Subscribe:   []string{RoleStorageInbox + ".>"},
		PublishDeny: []string{kvSubjects + topology.RoleLeaseBucket + ".dropped.>"},
	})
}

// RoleSession is the role-request delta for one authenticated session context.
func RoleSession(sessionID, contextID string) (Permissions, error) {
	read, err := native.RoleReadSubject("session", sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	send, err := native.RoleSendSubject("session", sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	reply, err := native.RoleServiceReplyPrefix("session", sessionID, contextID)
	if err != nil {
		return Permissions{}, err
	}
	return built(Permissions{
		Publish:   []string{read, send},
		Subscribe: []string{reply + ".>"},
	}), nil
}

func listenerRoleCaller(machineID string) (id, contextID string, err error) {
	if !ServiceMachineID(machineID) {
		return "", "", fmt.Errorf("machine id %q is not a valid service machine id", machineID)
	}
	if err := bus.CheckListenerMachineID(machineID); err != nil {
		return "", "", fmt.Errorf("machine id %q: %w", machineID, err)
	}
	id = bus.ListenerSpelling(machineID)
	contextID, err = native.ListenerContextID(id, native.CanonicalScope{Scope: native.RoleScopeAll})
	return id, contextID, err
}

// ListenerSend is composed only into the grant of a verified all-project identity that serves role
// sends over HTTP: its own send subject and its own reply prefix. It reads no lease, writes no
// turn and takes no execution.
func ListenerSend(machineID string) (Permissions, error) {
	id, contextID, err := listenerRoleCaller(machineID)
	if err != nil {
		return Permissions{}, err
	}
	send, err := native.RoleSendSubject(native.RoleCallerListener, id, contextID)
	if err != nil {
		return Permissions{}, err
	}
	reply, err := native.RoleServiceReplyPrefix(native.RoleCallerListener, id, contextID)
	if err != nil {
		return Permissions{}, err
	}
	return built(Permissions{Publish: []string{send}, Subscribe: []string{reply + ".>"}}), nil
}

// ListenerExecutor is composed only into a verified all-project listener's grant. It holds
// ListenerSend, since the executor's listener serves role sends too.
func ListenerExecutor(machineID string) (Permissions, error) {
	id, contextID, err := listenerRoleCaller(machineID)
	if err != nil {
		return Permissions{}, err
	}
	complete, err := native.RoleCompletionSubject(id, contextID)
	if err != nil {
		return Permissions{}, err
	}
	send, err := ListenerSend(machineID)
	if err != nil {
		return Permissions{}, err
	}
	return built(Permissions{
		Publish: append([]string{complete, RoleStorageInbox + ".>",
			jsAPI + "STREAM.INFO." + kvStream + topology.RoleLeaseBucket,
			jsAPI + "STREAM.MSG.GET." + kvStream + topology.RoleLeaseBucket,
		}, send.Publish...),
		Subscribe: append([]string{native.RoleExecuteSubject + " " + native.RoleExecuteQueue}, send.Subscribe...),
	}), nil
}

func listenerControlSubjects(machineID string) []string {
	id := bus.ListenerSpelling(machineID)
	return []string{
		native.RoleServicePrefix + native.RoleClaimVerb + "." + native.RoleCallerListener + "." + id + ".*",
		native.RoleServicePrefix + native.RoleReleaseVerb + "." + native.RoleCallerListener + "." + id + ".*",
	}
}
