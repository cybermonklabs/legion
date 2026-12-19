package natsgrant

import "github.com/sjawhar/envoy/topology"

// dispatchCILaneCalls are the calls Dispatch's grant (Dispatch) holds on the CI lane's stream
// topology.CIEventsStream for its durable topology.DispatchCIDurable, beside its publish of the
// lane, on which it publishes its repair and backfill answers
// (notifications.ci.<owner>.<repo>.repair, contracts.GithubCIRepair;
// dispatch://INFRA-3663/artifact/plan-ci-from-events-md, D19): the stream's info (a repair's
// boundary, the CI-lane intake's gap watch), the durable's info (its lag), the pulls of its next
// messages and their acknowledgements. The webhook listener creates the durable from its topology
// row, so the grant holds neither its create nor its delete, and Dispatch can neither make it nor
// change its filters. Each call returns a fresh slice.
func dispatchCILaneCalls() []string {
	return []string{
		jsAPI + "STREAM.INFO." + topology.CIEventsStream,
		jsAPI + "CONSUMER.INFO." + topology.CIEventsStream + "." + topology.DispatchCIDurable,
		jsAPI + "CONSUMER.MSG.NEXT." + topology.CIEventsStream + "." + topology.DispatchCIDurable,
		jsAck + topology.CIEventsStream + "." + topology.DispatchCIDurable + ".>",
	}
}
