package docs

func settlementUnderway(service *Service, room string) bool {
	state := service.lockExistingState(room)
	if state == nil {
		return false
	}
	defer service.unlockState(room, state)
	return state.failed != nil || state.settling > 0 || service.isSettleTimerArmed(state.settle)
}
