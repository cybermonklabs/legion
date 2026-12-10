// Package topology reconciles a hub's JetStream stores and consumers with the declaration in
// github.com/sjawhar/envoy/topology. Apply makes missing stores and updates existing settings
// without deleting data or lowering limits; Check compares the hub with the declaration and
// changes nothing. Both take declaration rows and a consumer-name mode: in fresh mode Apply
// creates no declared consumer, and Check reports a missing consumer as owed to its creator.
package topology

// ConsumerNames is the consumer-name mode Apply and Check run in: how the consumer creators of the
// hub name the consumers they make, which the topology commands read from ENVOY_CONSUMER_NAMES as
// those creators do. Both modes update existing declared consumers only in place. It has exactly
// two values: FixedNames, its zero value and the mode while ENVOY_CONSUMER_NAMES is unset, and FreshNames.
type ConsumerNames bool

const (
	// FixedNames is the mode in which a consumer keeps one name for ever: Apply makes each
	// declared consumer the hub lacks under its declared name.
	FixedNames ConsumerNames = false
	// FreshNames is the mode in which a creator gives a consumer a fresh name each time it makes
	// it, and never makes a consumer again under its old name. Dispatch then makes its durable
	// itself, as topology.DispatchCIRevisionsDurable~<nuid> with its selection record, so Apply
	// makes no declared consumer. It only updates an existing one in place, never recreating one
	// that vanishes. Check owes a declared consumer the hub lacks to Dispatch (Owed) rather than
	// counting it a difference.
	FreshNames ConsumerNames = true
)

// String is the mode as ENVOY_CONSUMER_NAMES spells it: "fixed" or "fresh".
func (m ConsumerNames) String() string {
	if m == FreshNames {
		return "fresh"
	}
	return "fixed"
}
