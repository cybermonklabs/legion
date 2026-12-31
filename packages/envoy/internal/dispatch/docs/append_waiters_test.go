package docs

import "time"

func endAppendLinger(service *Service, room string) {
	state := service.lockExistingState(room)
	if state == nil {
		return
	}
	defer service.unlockState(room, state)
	state.appendsFlushed = time.Now().Add(time.Hour)
	state.appendLinger.wake()
}

func appendWaiters(service *Service, room string) int {
	state := service.lockExistingState(room)
	if state == nil {
		return 0
	}
	defer service.unlockState(room, state)
	return state.appendWaiters
}
