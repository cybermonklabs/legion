package docs

func appendWaiters(service *Service, room string) int {
	state := service.lockExistingState(room)
	if state == nil {
		return 0
	}
	defer service.unlockState(room, state)
	return state.appendWaiters
}
