package api

type legionTestOptions struct {
	afterFenceCheck, afterFenceGate, afterRaiseGate func()
}

func legionTestServed(options legionTestOptions, served *server) {
	served.afterFenceCheck, served.afterFenceGate, served.afterRaiseGate = options.afterFenceCheck, options.afterFenceGate, options.afterRaiseGate
}
