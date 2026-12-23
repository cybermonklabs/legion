package apirefusal

import (
	"reflect"
	"runtime"
	"strconv"
	"strings"
)

// forwarders are the functions of other packages that write a refusal, or answer an error, on
// behalf of their caller (Forwards), by the whole name the runtime gives each: its package's path,
// its receiver and its name, so a function of another package or receiver that shares a
// forwarder's short name is no forwarder.
var forwarders = map[string]bool{}

// Forwards registers fns, functions of the calling package that write a refusal or answer an error
// on behalf of their caller (a method as its method expression, (*server).writeHandlerError), so
// the site a log line names is their caller's (CallerSite, IsForwarder). Call it only from an init
// function, beside them: the registry is read without a lock, which is safe because every init
// function returns before main starts.
func Forwards(fns ...any) {
	for _, fn := range fns {
		forwarders[runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()] = true
	}
}

// IsForwarder reports whether function, a function's whole name as the runtime gives it
// (runtime.Frame.Function), is one Forwards registered.
func IsForwarder(function string) bool {
	return forwarders[function]
}

// packagePrefix starts the name of each function of this package, as the runtime names it.
var packagePrefix = reflect.TypeFor[Form]().PkgPath() + "."

// CallerSite is the file and line of the first caller outside this package and the forwarders:
// the handler or helper that wrote the refusal, which a log line names so the refusal's source is
// found without the text of any error. It is "unknown" where the stack holds no such caller.
func CallerSite() string {
	pcs := make([]uintptr, 16)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if frame.Function != "" && !strings.HasPrefix(frame.Function, packagePrefix) && !forwarders[frame.Function] {
			return frame.File + ":" + strconv.Itoa(frame.Line)
		}
		if !more {
			return "unknown"
		}
	}
}
