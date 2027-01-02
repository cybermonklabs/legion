package natsgrant

import (
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// BackupInbox is the inbox prefix of the job that copies the stores (Backup).
const BackupInbox = ReplyRoot + "._backup"

// Backup is the grant of the job that copies the stores, and it only reads. Of each store that it copies it
// reads the stream's info, the list of its consumers, and each stored message by its number, from the stream's
// leader (STREAM.MSG.GET). It holds no call that makes a consumer, and no direct get, which the log and the
// mailboxes do not answer. It is one grant for every server: where a store does not stand, its entries reach
// nothing.
func Backup() Permissions {
	streams := []string{bus.Stream, native.MailboxStream, topology.CIEventsStream}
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
	} {
		streams = append(streams, kvStream+bucket)
	}
	var publish []string
	for _, stream := range streams {
		publish = append(publish, jsAPI+"STREAM.INFO."+stream, jsAPI+"CONSUMER.LIST."+stream, jsAPI+"STREAM.MSG.GET."+stream)
	}
	return built(Permissions{Publish: publish, Subscribe: []string{BackupInbox + ".>"}})
}
