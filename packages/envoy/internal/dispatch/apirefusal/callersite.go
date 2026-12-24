package apirefusal

import (
	"reflect"
	"runtime"
	"strconv"
	"strings"
)

// forwarders are the functions of other packages that write a refusal, or answer or log an error,
// on behalf of their caller (Forwards), by the whole name the runtime gives each: its package's
// path, its receiver and its name, so a function of another package or receiver that shares a
// forwarder's short name is no forwarder.
var forwarders = map[string]bool{}

// Forwards registers fns, functions of the calling package that write a refusal, or answer or log
// an error, on behalf of their caller (a method as its method expression,
// (*server).writeHandlerError), so the walk passes them and the site a log line names is their
// caller's (CallerFrame). Call it only from an init function, beside them: the registry is read
// without a lock, which is safe because every init function returns before main starts.
func Forwards(fns ...any) {
	for _, fn := range fns {
		forwarders[runtime.FuncForPC(reflect.ValueOf(fn).Pointer()).Name()] = true
	}
}

// packagePrefix starts the name of each function of this package, as the runtime names it.
var packagePrefix = reflect.TypeFor[Form]().PkgPath() + "."

// CallerFrame is the frame of the first caller outside this package and the forwarders: the
// handler or helper that wrote a refusal or handed an error to the writers, which a log line names
// so its source is found without the text of any error. A function that asks is itself one of this
// package's or a forwarder, so the frame is never its own. It reports false where the stack holds
// no such caller.
func CallerFrame() (runtime.Frame, bool) {
	var pcs [32]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	for {
		frame, more := frames.Next()
		if frame.Function != "" && !strings.HasPrefix(frame.Function, packagePrefix) && !forwarders[frame.Function] {
			return frame, true
		}
		if !more {
			return runtime.Frame{}, false
		}
	}
}

// CallerSite is the file and line of the caller CallerFrame answers, which a refusal's log line
// names, or "unknown" where the stack holds no such caller.
func CallerSite() string {
	frame, ok := CallerFrame()
	if !ok {
		return "unknown"
	}
	return frame.File + ":" + strconv.Itoa(frame.Line)
}
