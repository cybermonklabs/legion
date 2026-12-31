package natsgrant

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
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
// stores its notices and wakes. It writes the groups' records only to put back a spoiled value, but it
// may delete any key of their bucket, since the right to purge a stream names no key. The identity
// takes no call: those come on the role service's other sign-in.
//
// It names every stream, and every read is one that the stream's leader answers. It names nothing of
// fan-out's state bucket: a stored-message get there would also read the key of the wakes.
//
// The one consumer is the watch on the leases. Role mail is the prefix without the hold's barrier,
// which the held operator alone stores. The last two entries reach no stream: the push to a session,
// and LoginSubject, since the role service serves nothing on a login whose end it does not know.
// nats-server answers LoginSubject in every account, so no crossing carries it.
func RoleStorage() Permissions {
	var publish []string
	for _, bucket := range []string{
		bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket, bus.RoleOutcomesBucket,
		native.PresenceBucket, bus.PrivateProjectsBucket,
	} {
		publish = append(publish, KVRead(bucket)...)
	}
	for _, bucket := range []string{bus.RoleLeasesBucket, bus.RoleSuccessionBucket, bus.RoleGroupsBucket} {
		publish = append(publish, jsAPI+"STREAM.PURGE."+kvStream+bucket)
	}
	const leases = kvStream + bus.RoleLeasesBucket
	publish = append(publish,
		jsAPI+"STREAM.INFO."+native.RoleMailboxStream,
		jsAPI+"STREAM.MSG.GET."+native.RoleMailboxStream,
		jsAPI+"STREAM.PURGE."+native.RoleMailboxStream,
		jsAPI+"STREAM.INFO."+bus.Stream,
		jsAPI+"CONSUMER.CREATE."+leases+".>",
		jsAPI+"CONSUMER.DELETE."+leases+".>",
		jsFlow+leases+".>",
		kvSubjects+bus.RoleLeasesBucket+".>",
		kvSubjects+bus.RoleSuccessionBucket+".>",
		kvSubjects+bus.RoleGroupsBucket+"."+bus.RoleGroupKeys,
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
		native.SessionLivePrefix+"*.*",
		LoginSubject,
	)
	return built(Permissions{
		Publish:     publish,
		Subscribe:   []string{RoleStorageInbox + ".>"},
		PublishDeny: []string{bus.RoleMailboxHoldBarrier},
	})
}

func asksAboutItsLogin(p Permissions) bool {
	return slices.ContainsFunc([]Permissions{RoleStorage(), RoleService()}, func(grant Permissions) bool {
		return slices.Equal(p.Publish, grant.Publish) && slices.Equal(p.Subscribe, grant.Subscribe) &&
			holdsEach(p.PublishDeny, grant.PublishDeny) && holdsEach(p.SubscribeDeny, grant.SubscribeDeny)
	})
}

func holdsEach(entries, wanted []string) bool {
	return !slices.ContainsFunc(wanted, func(entry string) bool { return !slices.Contains(entries, entry) })
}

func roleCall(subject string, err error) []string {
	if err != nil {
		return nil
	}
	return []string{subject}
}
