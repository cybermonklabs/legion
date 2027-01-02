package natsgrant

import (
	"slices"
	"strconv"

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

// RoleStorageMarkInbox is the prefix under which the role service's storage identity reads a role's
// last holder marker: it sets the deliver subject of each consumer that reads one here. Its last
// token is the word of the account that holds the notification stream (natslayout.AccountWord of
// JETSTREAM), and only that account exports the prefix to the role service's.
const RoleStorageMarkInbox = ReplyRoot + ".role-storage.service.notifications"

const roleStorageMarkReaders = 8

// RoleStorageMarkReaders are the names of the consumers through which the role service's storage
// identity reads a holder marker, role-storage-mark-0 to role-storage-mark-7. The grant admits the
// create of each on a marker's subject and of no other name, so a create reaches no other consumer of
// the notification stream.
func RoleStorageMarkReaders() []string {
	names := make([]string, roleStorageMarkReaders)
	for k := range names {
		names[k] = "role-storage-mark-" + strconv.Itoa(k)
	}
	return names
}

// RoleStorage is the grant of the role service's storage identity, on which its engine keeps the
// leases, the succession, the outcomes and the role mailboxes, reads what other programs record, and
// stores its notices, its wakes and the holder markers of the roles it moves. It writes the groups'
// records only to put back a spoiled value and to bring one of their two buckets up to the other, but it
// may delete any key there, since the right to purge a stream names no key. The identity takes no call:
// those come on the role service's other sign-in.
//
// It names every stream, and every read is one that the stream's leader answers. It names nothing of
// fan-out's state bucket: a stored-message get there would also read the key of the wakes. It reads no
// stored message of the notification stream.
//
// It makes consumers of two kinds. The watch on the leases delivers under RoleStorageInbox. On the
// notification stream it may create only a consumer of RoleStorageMarkReaders whose create subject
// names a holder marker's subject, $JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.<name>.notifications.envoy.holder.<role>:
// nats-server refuses a create on that subject whose request names another filter or a second one, so
// the consumer reads the role's markers alone. It reads the last marker, delivers it under
// RoleStorageMarkInbox and ends once nobody listens. Role mail is the prefix without the hold's barrier
// in each of its streams, which the held operator alone stores. LoginSubject reaches no stream: the
// role service serves nothing on a login whose end it does not know. nats-server answers it in every
// account, so no crossing carries it. The push that tells a session of its mail is RoleService's, since
// a login that writes to a store has no right on a session's live subject.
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
		bus.HolderFenceSubjectPrefix+">",
		bus.LegionWakeTopic,
		contracts.LegionWakeSubject("*"),
		bus.PrivateLegionWakeSubjects(),
		LoginSubject,
	)
	for _, name := range RoleStorageMarkReaders() {
		publish = append(publish, jsAPI+"CONSUMER.CREATE."+bus.Stream+"."+name+"."+bus.HolderFenceSubjectPrefix+">")
	}
	return built(Permissions{
		Publish:     publish,
		Subscribe:   []string{RoleStorageInbox + ".>", RoleStorageMarkInbox + ".>"},
		PublishDeny: RoleMailBarriers(),
	})
}

func asksAboutItsLogin(p Permissions) bool {
	return slices.ContainsFunc([]Permissions{RoleStorage(), RoleService(), CatchupAnswer(), Fanout()}, func(grant Permissions) bool {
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
