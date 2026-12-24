package docs

const (
	owedBeforeThePass      = "Owed before the pass."
	versionedBeforeThePass = "Versioned before the document was edited.\n"
)

func settlementUnderway(service *Service, room string) bool {
	state := service.lockExistingState(room)
	if state == nil {
		return false
	}
	defer service.unlockState(room, state)
	return state.failed != nil || state.settling > 0 || service.isSettleTimerArmed(state.settle)
}
