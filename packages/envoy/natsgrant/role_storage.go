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

// RoleStorage is the grant of the role service's storage identity, on which its engine keeps the
// leases, the succession, the outcomes and the role mailboxes, reads what other programs record, and
// stores its notices and wakes. It writes the groups' records in both of their buckets, but it may delete
// any key there, since the right to purge a stream names no key. The identity takes no call: those come on
// the role service's other sign-in.
//
// It names every stream, and every read is one that the stream's leader answers. It names nothing of
// fan-out's state bucket: a stored-message get there would also read every session's projects.
//
// The one consumer is the watch on the leases. Role mail is the prefix without the hold's barrier
// in each of its streams, which the held operator alone stores. The last entry, LoginSubject,
// reaches no stream: the role service serves nothing on a login whose end it does not know.
// nats-server answers it in every account, so no crossing carries it. A login that writes to a store
// sends nothing to a session, so the push that says that mail waits is RoleService's.
func RoleStorage() Permissions {
	var publish []string
	for _, bucket := range []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket, bus.RoleOutcomesBucket,
		native.PresenceBucket, native.MarksBucket, bus.PrivateProjectsBucket,
	} {
		publish = append(publish, KVRead(bucket)...)
	}
	for n := range topology.RoleMailStreams {
		publish = append(publish, jsAPI+"STREAM.INFO."+n.Name(), jsAPI+"STREAM.MSG.GET."+n.Name(), jsAPI+"STREAM.PURGE."+n.Name())
	}
	for _, bucket := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
		publish = append(publish, jsAPI+"STREAM.PURGE."+kvStream+bucket)
	}
	for _, bucket := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket} {
		publish = append(publish, jsAPI+"STREAM.MSG.DELETE."+kvStream+bucket)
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
		bus.PrivateLegionWakeSubjects(),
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
