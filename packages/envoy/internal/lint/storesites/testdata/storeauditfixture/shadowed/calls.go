package shadowed

import "github.com/nats-io/nats.go"

var recoverCalls int

func recover() any {
	recoverCalls++
	return "shadowed"
}

// Deferred invokes an interface method value directly deferred into a non-nil panic.
func Deferred(target nats.JetStreamContext, raise func()) int {
	recoverCalls = 0
	func() {
		read := target.StreamInfo
		defer read("S")
		raise()
	}()
	return recoverCalls
}

// RecoverCalls reports calls to this package's ordinary function named recover.
func RecoverCalls() int { return recoverCalls }
