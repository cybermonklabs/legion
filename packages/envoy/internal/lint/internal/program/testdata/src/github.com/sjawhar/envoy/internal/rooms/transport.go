package rooms

import (
	"net/http"
	"syscall"
)

// shareTransport hands net/http a RoundTripper, which can be code of the module, so the summary
// keeps the change; clearTransport's nil and lockFork's locks hand net/http and syscall nothing of
// the module, so it keeps neither.
func shareTransport(rt http.RoundTripper) { http.DefaultTransport = rt }

func clearTransport() { http.DefaultTransport = nil }

func lockFork() {
	syscall.ForkLock.RLock()
	syscall.ForkLock.RUnlock()
}
