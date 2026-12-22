package apirefusal

import (
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync"
)

// forwarders are the functions of other packages that write a refusal on behalf of their caller
// (Forwards), by the whole name the runtime gives each: its package's path, its receiver and its
// name, so a function of another package or receiver that shares a forwarder's short name is no
// forwarder.
var forwarders = struct {
	sync.RWMutex
	names map[string]bool
}{names: map[string]bool{}}

// Forwards registers fns, functions of the calling package that write a refusal on behalf of their
// caller (a method as its method expression, (*server).writeHandlerError), so the site a refusal's
// log names is their caller's (CallerSite). The package that holds them calls it from its init,
// beside them.
func Forwards(fns ...any) {
	forwarders.Lock()
	defer forwarders.Unlock()
	for _, fn := range fns {
		forwarders.names[runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()] = true
	}
}

// packagePrefix starts the name of each function of this package, as the runtime names it.
var packagePrefix = reflect.TypeFor[Form]().PkgPath() + "."

// CallerSite is the file and line of the first caller outside this package and the forwarders:
// the handler or helper that wrote the refusal, which a log line names so the refusal's source is
// found without the text of any error. It is "unknown" where the stack holds no such caller.
func CallerSite() string {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	forwarders.RLock()
	defer forwarders.RUnlock()
	for {
		frame, more := frames.Next()
		if frame.Function != "" && !strings.HasPrefix(frame.Function, packagePrefix) && !forwarders.names[frame.Function] {
			return frame.File + ":" + strconv.Itoa(frame.Line)
		}
		if !more {
			return "unknown"
		}
	}
}
