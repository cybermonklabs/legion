package natsgrant

import (
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// BackupInbox is the inbox prefix of the job that copies the stores (Backup).
const BackupInbox = ReplyRoot + "._backup"

// Backup is the grant of the job that copies the stores, and it only reads. Of each store that it copies it reads
// the stream's info, the list of its consumers, and each stored message by its number, from the stream's leader
// (STREAM.MSG.GET). It holds no call that makes a consumer, and no direct get, which the log and the mailboxes do
// not answer. The job signs in at servers of the native layout alone, so the entries of the stores that stand
// elsewhere reach nothing. Of the role service's stores the leases and the outcomes are left out: a lease from a
// copy could name a holder that no longer is one, so these two come back empty.
func Backup() Permissions {
	streams := []string{bus.Stream, native.MailboxStream, topology.CIEventsStream}
	for n := range topology.RoleMailStreams {
		streams = append(streams, n.Name())
	}
	for _, bucket := range []string{
		bus.RoleClaimBucket,
		bus.InterestBucket,
		bus.SessionBucket,
		bus.KnownSessionBucket,
		bus.CIStateBucket,
		bus.WebhookRedeliveryBucket,
		cievidence.EvidenceBucketName,
		native.TransfersBucket,
		native.FanoutBucket,
		topology.SessionRecordsBucket,
		bus.RoleSuccessionBucket,
	} {
		streams = append(streams, kvStream+bucket)
	}
	var publish []string
	for _, stream := range streams {
		publish = append(publish, jsAPI+"STREAM.INFO."+stream, jsAPI+"CONSUMER.LIST."+stream, jsAPI+"STREAM.MSG.GET."+stream)
	}
	return built(Permissions{Publish: publish, Subscribe: []string{BackupInbox + ".>"}})
}
