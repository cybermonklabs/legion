package api

import "github.com/sjawhar/envoy/internal/dispatch/duty"

type serverReadWorkersState struct {
	readWork    duty.Work
	readWorkers *duty.Work
}
