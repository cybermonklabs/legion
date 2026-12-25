// Package mutant switches one control on in a scratch build.
package mutant

import "os"

// On reports whether the run is mutant name's.
func On(name string) bool { return os.Getenv("HELD_MUTANT") == name }
