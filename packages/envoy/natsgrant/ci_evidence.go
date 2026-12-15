package natsgrant

import "github.com/sjawhar/envoy/topology"

const ciEvidenceStream = kvStream + topology.CIEvidenceBucket

// Keeping the prefix and call set together prevents a reader's calls from being paired with the
// other reader's prefix. The bucket holds private repositories' evidence, so it belongs in neither
// listenerGrant nor bus.ListenerBuckets, which Host shares, nor KVWrite, which provisions a stream.
//
// A key write with a roll-up header purges every key, and the stored-message get reads every key,
// so key-layout permissions would imply isolation they do not provide.
//
// A consumer create carries the deliver subject in its body, which nats-server checks against no
// permission, so a watcher's deliveries stay apart from other clients only while its reader's
// client connects with its own prefix. Two routes stay open as they are for every bucket. A grant
// that creates or updates a stream outside topology.Declared(), as Host, Dispatch and the listener
// grants do through ENVOY_NOTIFICATIONS and their buckets' streams, can give that stream this
// bucket as a source and read the copies until the production cut that takes every stream create
// and update from the serving grants. Every client is in the account $G, so any grant's JetStream
// request can name a key of the bucket as its reply subject (operatorReleased's comment): relaying
// a direct get of its own bucket's key, Host writes a value it chose into any evidence key, or with
// a roll-up value empties the bucket, as it already writes and purges bus.CIStateBucket directly.
type ciEvidenceReader struct {
	inbox   string
	watches bool
}

var webhookCIEvidence = ciEvidenceReader{inbox: ListenerCIEvidenceInbox, watches: true}

// These entries last only until Dispatch's reconcile stops writing this bucket.
var dispatchCIEvidence = ciEvidenceReader{inbox: DispatchCIEvidenceInbox}

func (r ciEvidenceReader) grantedTo(grant Permissions) Permissions {
	grant.Publish = append(grant.Publish,
		jsAPI+"STREAM.INFO."+ciEvidenceStream,
		jsAPI+"STREAM.MSG.GET."+ciEvidenceStream,
		kvSubjects+topology.CIEvidenceBucket+".>",
	)
	if r.watches {
		grant.Publish = append(grant.Publish,
			jsAPI+"DIRECT.GET."+ciEvidenceStream+".>",
			jsAPI+"CONSUMER.CREATE."+ciEvidenceStream+".>",
			jsAPI+"CONSUMER.DELETE."+ciEvidenceStream+".*",
			jsFlow+ciEvidenceStream+".>",
		)
	}
	grant.Subscribe = append(grant.Subscribe, r.inbox+".>")
	return grant
}
