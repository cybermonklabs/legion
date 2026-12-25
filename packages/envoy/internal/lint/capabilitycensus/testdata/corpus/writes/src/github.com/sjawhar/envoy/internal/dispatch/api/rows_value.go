package api

import (
	"context"
	"io"
	"os"
)

// stepSink takes a step's frames.
type stepSink interface {
	Deliver(frame []byte) error
}

// The values a start makes, each converted to an interface by a package-level declaration, so a
// call of the standard library or of an interface's method the check makes may run their methods
// as far as the census reads.
var (
	stepSocketOut io.Writer = &stepSocket{}
	stepRelayOut  io.Writer = &stepRelay{}
	stepEchoOut   io.Writer = &stepEcho{}
	stepTapOut    stepSink  = &stepTap{}
)

// stepSocket is a step's socket, which only its own connection writes.
type stepSocket struct{ key string }

// A writer Census.ValueMethods names, whose write and call outside the module its pins hold.
// corpus: writes/admitted-value-method
func (socket *stepSocket) Write(frame []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_socket_frames (key) values ($1)`, socket.key); err != nil {
		return 0, err
	}
	return os.Stdout.Write(frame)
}

// stepRelay is a step's relay, which only its own connection writes.
type stepRelay struct{ key string }

// A writer Census.ValueMethods names, with a write beneath it that its pins do not hold.
// corpus: writes/value-method-unpinned-write
func (relay *stepRelay) Write(frame []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_relay_frames (key) values ($1)`, relay.key); err != nil {
		return 0, err
	}
	if _, err := sharedPool.Exec(context.Background(), `insert into step_relay_audits (key) values ($1)`, relay.key); err != nil {
		return 0, err
	}
	return len(frame), nil
}

// stepEcho is a step's echo, which a judge writes by name.
type stepEcho struct{ key string }

// A writer Census.ValueMethods names, which a judge calls by name, so the walk enters it.
// corpus: writes/value-method-called-directly
func (echo *stepEcho) Write(frame []byte) (int, error) {
	if _, err := sharedPool.Exec(context.Background(), `insert into step_echoes (key) values ($1)`, echo.key); err != nil {
		return 0, err
	}
	return len(frame), nil
}

// echoStep writes the step's key to its echo by name.
// corpus+: writes/value-method-called-directly
func (s *server) echoStep(step ruleStep) error {
	_, err := (&stepEcho{key: step.key}).Write([]byte(step.key))
	return err
}

// stepTap is a step's tap, which only its own feed reads.
type stepTap struct{ key string }

// A sink Census.ValueMethods names, which a judge reaches only through a stepSink value.
// corpus: writes/admitted-value-method-through-interface
func (tap *stepTap) Deliver(frame []byte) error {
	_, err := sharedPool.Exec(context.Background(), `insert into step_taps (key, frame) values ($1, $2)`, tap.key, frame)
	return err
}

// tapStep hands the step's key to the tap the start made, through its stepSink.
func (s *server) tapStep(step ruleStep) error {
	return stepTapOut.Deliver([]byte(step.key))
}
