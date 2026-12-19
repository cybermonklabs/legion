package docs

// settlementUnderway is whether a settlement of room is armed or running on service, or its room
// has failed and its eviction has not handed the room's record over yet (evictFailed).
func settlementUnderway(service *Service, room string) bool {
	state := service.lockExistingState(room)
	if state == nil {
		return false
	}
	defer service.unlockState(room, state)
	return state.failed != nil || state.settling > 0 || service.isSettleTimerArmed(state.settle)
}
