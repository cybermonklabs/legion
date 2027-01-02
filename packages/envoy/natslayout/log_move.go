package natslayout

import (
	"slices"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

var logMoveAccounts = []string{JetStreamAccount, CIStateAccount, StoreAccount}

// LogMoveStores are the stores that move to other servers together with the message log, by the account that
// holds them on the servers of StepNative.
func LogMoveStores() map[string][]string {
	return map[string][]string{
		JetStreamAccount: {bus.Stream},
		CIStateAccount: {
			kvStream + bus.CIStateBucket, kvStream + bus.PrivateProjectsBucket, kvStream + bus.DPoPProofBucket, kvStream + bus.LegionAgentBucket,
		},
		StoreAccount: {
			topology.CIReceiptsStream, topology.CICopiesStream, kvStream + native.PresenceBucket, kvStream + native.TransfersBucket,
		},
	}
}

// LogMoveUsers are the CONNECT users of the two logins of the move (natsgrant.KindLogMove and natsgrant.KindLogStores):
// the service user on the servers that the stores leave, and the operator user of each of their accounts on the servers
// of StepNative.
func LogMoveUsers() []string {
	users := []string{natscred.ServiceUser}
	for _, account := range logMoveAccounts {
		users = append(users, OperatorUser(account))
	}
	return users
}

// LogMove is the grant of the command that moves the stores, as user on the servers of l, and false where it has none:
// servers with no layout step are those that the stores leave, those of StepNative are the ones they go to, and no
// other step takes part in a move.
func (l Layout) LogMove(user string) (grant natsgrant.Permissions, admitted bool) {
	return l.ofTheMove(user, natsgrant.LogMoveSource, natsgrant.LogMoveTarget)
}

// LogStores is the grant of the service that changes the stores for that command, as user on the servers of l, and
// false where LogMove is.
func (l Layout) LogStores(user string) (grant natsgrant.Permissions, admitted bool) {
	return l.ofTheMove(user, natsgrant.LogStoresSource, natsgrant.LogStoresTarget)
}

func (l Layout) ofTheMove(user string, source, target func(streams []string) natsgrant.Permissions) (grant natsgrant.Permissions, admitted bool) {
	stores := LogMoveStores()
	switch l.Step {
	case StepNone:
		if user != natscred.ServiceUser {
			return natsgrant.Permissions{}, false
		}
		var all []string
		for _, account := range logMoveAccounts {
			all = append(all, stores[account]...)
		}
		return source(all), true
	case StepNative:
		at := slices.IndexFunc(logMoveAccounts, func(account string) bool { return OperatorUser(account) == user })
		if at < 0 {
			return natsgrant.Permissions{}, false
		}
		return target(stores[logMoveAccounts[at]]), true
	}
	return natsgrant.Permissions{}, false
}
