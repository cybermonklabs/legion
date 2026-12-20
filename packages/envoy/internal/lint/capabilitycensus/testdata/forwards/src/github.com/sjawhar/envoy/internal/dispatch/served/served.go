// Package served is linked by the server and not by package api: what it does to the forms that
// carry no mapped error the server's pass reads.
package served

import (
	"context"
	"errors"
	"net/http"
	"syscall"
)

// ErrServed is a package-level error of the module.
var ErrServed = errors.New("served")

// installTransport hands net/http a RoundTripper, which can be code of the module.
func installTransport(rt http.RoundTripper) { http.DefaultTransport = rt }

// lockFork changes syscall.ForkLock only through its lock, which hands it nothing.
func lockFork() {
	syscall.ForkLock.RLock()
	syscall.ForkLock.RUnlock()
}

// resetServed assigns ErrServed after its declaration.
func resetServed() { ErrServed = errors.New("served again") }

// servedContext implements context.Context by the context it embeds, whose Err answers only
// context's own errors.
type servedContext struct{ context.Context }

// erringContext implements context.Context with an Err of its own, and no type of package api's
// program does.
type erringContext struct{ context.Context }

func (erringContext) Err() error { return ErrServed }
