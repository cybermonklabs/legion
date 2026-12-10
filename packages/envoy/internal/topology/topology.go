// Package topology reconciles a hub's JetStream stores and consumers with the declaration in
// github.com/sjawhar/envoy/topology: its streams, buckets and object stores. Apply makes missing
// stores and updates existing settings without deleting data, setting a byte limit below the
// stored bytes or lowering another limit, and refuses a table whose streams' subjects overlap
// before it sends anything; Check compares the hub with the declaration and changes nothing.
// Rows is the table at the copies the connected server takes (Copies): one on a server in no
// cluster, the table's three on a server in a cluster, which the rows' inputs digest carries.
// FileStore is the file store a hub member needs for a table's stores. Apply and Check take
// declaration rows and a consumer-name mode: in fresh mode Apply creates no durable of Dispatch's,
// and Check reports a missing one as owed to its creator.
package topology

import "github.com/sjawhar/envoy/topology"

// ConsumerNames is the consumer-name mode Apply and Check run in: how the consumer creators of the
// hub name the consumers they make, which the topology commands read from ENVOY_CONSUMER_NAMES as
// those creators do. Both modes update existing declared consumers only in place. It has exactly
// two values: FixedNames, its zero value and the mode while ENVOY_CONSUMER_NAMES is unset, and FreshNames.
type ConsumerNames bool

const (
	// FixedNames is the mode in which a consumer keeps one name for ever: Apply makes each
	// declared consumer the hub lacks under its declared name.
	FixedNames ConsumerNames = false
	// FreshNames is the mode in which Dispatch gives its durable a fresh name each time it makes
	// it, and never makes it again under its old name. Dispatch then makes its durable itself, as
	// topology.DispatchCIRevisionsDurable~<nuid> with its selection record, so Apply makes no
	// durable of Dispatch's (freshNamed). It only updates an existing one in place, never
	// recreating one that vanishes. Check owes a durable of Dispatch's the hub lacks to Dispatch
	// (Owed) rather than counting it a difference. Every other declared consumer, such as intake's
	// durables, keeps its declared name in this mode too, and Apply makes it as in FixedNames.
	FreshNames ConsumerNames = true
)

// String is the mode as ENVOY_CONSUMER_NAMES spells it: "fixed" or "fresh".
func (m ConsumerNames) String() string {
	if m == FreshNames {
		return "fresh"
	}
	return "fixed"
}

// freshNamed reports whether consumer, a declared consumer of the stream named stream, is one
// whose creator names it afresh in the fresh consumer-name mode: Dispatch's durable on the
// revisions stream, topology.DispatchCIRevisionsDurable on topology.CIRevisionsStream.
func freshNamed(stream string, consumer topology.Consumer) bool {
	return stream == topology.CIRevisionsStream && consumer.Config.Durable == topology.DispatchCIRevisionsDurable
}
