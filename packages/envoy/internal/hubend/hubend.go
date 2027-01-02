// Package hubend ends a pod or an account at each program that stores a half of the end, and says which halves
// stand.
package hubend

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/natscred"
)

// The halves of an end.
const (
	Broker = "broker"
	Hub    = "hub"
)

// The exit codes of the command.
const (
	ExitOut     = 0
	ExitRefused = 1
	ExitUsage   = 2
	ExitNotYet  = 75
)

// End names the pod or the account that ends, and why.
type End struct{ PodUID, Account, Reason string }

// Programs are the addresses that take the end. An empty one is not asked.
type Programs struct{ Cipher, Login string }

// Heard is what one program answered.
type Heard struct {
	Halves        []string
	At            time.Time
	Ended         []string
	GoOn          []string
	Code, Message string
	Elsewhere     string
	Again         bool
}

// Report is what each program answered.
type Report struct {
	Cipher, Login *Heard
	Missing       []string
}

// CheckAddress says why base may not get the operator's token.
func CheckAddress(string) error { return nil }

// Run sends the end.
func Run(context.Context, End, Programs, natscred.TokenReader) Report {
	return Report{Cipher: &Heard{}, Login: &Heard{}}
}

// Told is what the command says.
func (Report) Told(End, Programs) (text string, code int) { return "", 0 }
