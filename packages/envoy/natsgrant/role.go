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
	for _, bucket := range []string{bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.InterestBucket, bus.PrivateProjectsBucket, native.PresenceBucket, topology.SenderBudgetBucket} {
		publish = append(publish, KVRead(bucket)...)
	}
	publish = append(publish, kvSubjects+topology.SenderBudgetBucket+".*")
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

// ListenerExecutor is composed only into a verified all-project listener's grant.
func ListenerExecutor(machineID string) (Permissions, error) {
	if !ServiceMachineID(machineID) {
		return Permissions{}, fmt.Errorf("machine id %q is not a valid service machine id", machineID)
	}
	if err := bus.CheckListenerMachineID(machineID); err != nil {
		return Permissions{}, fmt.Errorf("machine id %q: %w", machineID, err)
	}
	id := bus.ListenerSpelling(machineID)
	contextID, err := native.ListenerContextID(id, native.CanonicalScope{Scope: "all"})
	if err != nil {
		return Permissions{}, err
	}
	complete, err := native.RoleCompletionSubject(id, contextID)
	if err != nil {
		return Permissions{}, err
	}
	reply, err := native.RoleServiceReplyPrefix("listener", id, contextID)
	if err != nil {
		return Permissions{}, err
	}
	return built(Permissions{
		Publish: []string{complete, RoleStorageInbox + ".>",
			jsAPI + "STREAM.INFO." + kvStream + topology.RoleLeaseBucket,
			jsAPI + "STREAM.MSG.GET." + kvStream + topology.RoleLeaseBucket,
		},
		Subscribe: []string{
			native.RoleExecuteSubject + " " + native.RoleExecuteQueue,
			reply + ".>",
		},
	}), nil
}
