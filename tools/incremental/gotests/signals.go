package main

import (
	"os"
	"strings"
	"syscall"
)

// godebugGiven tells the second start of this program which GODEBUG the first one was given: "=" and its value, or nothing.
const godebugGiven = "GOTESTS_GODEBUG"

// withoutSignals starts this program again in the same process, with a Go runtime that stops no thread by a signal. Go reads this
// setting when a program starts and at no other time, and takes it in no //go:debug line.
//
// The recorder of the engine answers each system call of this program before it runs. A signal takes back a call that still
// waits for its answer. The kernel then makes the call again, and it stands behind those of all the tests that run. The collector
// sends a thread that has not stopped yet such a signal thousands of times a second. So where the recorder had much to do, a
// thread never got its answer, and this program stood still. Without the signals a thread stops when it next calls a function.
//
// A test can ask for GODEBUG, so what this program starts gets it as this program was given it.
func withoutSignals() error {
	const name = "GODEBUG"
	if given, again := os.LookupEnv(godebugGiven); again {
		if err := os.Unsetenv(godebugGiven); err != nil {
			return err
		}
		if value, was := strings.CutPrefix(given, "="); was {
			return os.Setenv(name, value)
		}
		return os.Unsetenv(name)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	own, given := "asyncpreemptoff=1", ""
	if value, was := os.LookupEnv(name); was {
		// Of two values for one setting Go takes the last.
		own, given = value+","+own, "="+value
	}
	if err := os.Setenv(name, own); err != nil {
		return err
	}
	return syscall.Exec(self, os.Args, append(os.Environ(), godebugGiven+"="+given))
}
