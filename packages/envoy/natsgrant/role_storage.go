package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// RoleStorageInbox is the inbox prefix (nats.CustomInboxPrefix) of the role service's storage
// identity. Its last token is the word of the account that holds the leases
// (natslayout.AccountWord): the watch on the leases delivers there, and only that account exports
// the prefix to the role service's.
const RoleStorageInbox = ReplyRoot + ".role-storage.service.roleleases"

// PrivateRoleWakes are the subjects on which the role service wakes the daemon of a private project: each
// that listenerwire.ProjectWakeSubject gives for one.
const PrivateRoleWakes = "private.*." + bus.LegionWakeTopic

// RoleStorage is the grant of the role service's storage identity, on which its engine keeps the
// leases, the succession, the outcomes and the role mailboxes, reads what other programs record, and
// stores its notices and wakes. It writes the groups' records only to put back a spoiled value and to
// bring one of their two buckets up to the other, but it may delete any key there, since the right to
// purge a stream names no key. The identity takes no call: those come on the role service's other sign-in.
//
// It names every stream, and every read is one that the stream's leader answers. It names nothing of
// fan-out's state bucket: a stored-message get there would also read the key of the wakes.
//
// The one consumer is the watch on the leases. Role mail is the prefix without the hold's barrier
// in each of its streams, which the held operator alone stores. The last entry, LoginSubject, reaches
// no stream: the role service serves nothing on a login whose end it does not know. nats-server
// answers it in every account, so no crossing carries it. The push that tells a session of its mail is
// RoleService's, since a login that writes to a store has no right on a session's live subject.
func RoleStorage() Permissions {
	var publish []string
	for _, bucket := range []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket, bus.RoleOutcomesBucket,
		native.PresenceBucket, bus.PrivateProjectsBucket,
	} {
		publish = append(publish, KVRead(bucket)...)
	}
	for _, bucket := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
		publish = append(publish, jsAPI+"STREAM.PURGE."+kvStream+bucket)
	}
	for n := range topology.RoleMailStreams {
		publish = append(publish, jsAPI+"STREAM.INFO."+n.Name(), jsAPI+"STREAM.MSG.GET."+n.Name(), jsAPI+"STREAM.PURGE."+n.Name())
	}
	const leases = kvStream + bus.RoleLeasesBucket
	publish = append(publish,
		jsAPI+"STREAM.INFO."+bus.Stream,
		jsAPI+"CONSUMER.CREATE."+leases+".>",
		jsAPI+"CONSUMER.DELETE."+leases+".>",
		jsFlow+leases+".>",
		kvSubjects+bus.RoleLeasesBucket+".>",
		kvSubjects+bus.RoleSuccessionBucket+".>",
		kvSubjects+bus.RoleGroupsBucket+"."+bus.RoleGroupKeys,
		kvSubjects+bus.RoleGroupsCopyBucket+"."+bus.RoleGroupKeys,
		kvSubjects+bus.RoleOutcomesBucket+".>",
		native.RoleMailboxPrefix+">",
		bus.RoleNoticeSubjects,
		bus.KeptExpiredSubjectPrefix+"*",
		bus.KeptExpiredSubjectPrefix+"*.*",
		bus.KeptDaemonPrefix+"*.*",
		bus.KeptDaemonPrefix+"*.*.*",
		bus.LegionWakeTopic,
		contracts.LegionWakeSubject("*"),
		PrivateRoleWakes,
		LoginSubject,
	)
	return built(Permissions{
		Publish:     publish,
		Subscribe:   []string{RoleStorageInbox + ".>"},
		PublishDeny: RoleMailBarriers(),
	})
}

func asksAboutItsLogin(p Permissions) bool {
	return slices.ContainsFunc([]Permissions{RoleStorage(), RoleService()}, func(grant Permissions) bool {
		return slices.Equal(p.Publish, grant.Publish) && slices.Equal(p.Subscribe, grant.Subscribe) &&
			slices.Equal(p.PublishDeny, grant.PublishDeny) && slices.Equal(p.SubscribeDeny, grant.SubscribeDeny)
	})
}

func roleCall(subject string, err error) []string {
	if err != nil {
		return nil
	}
	return []string{subject}
}
