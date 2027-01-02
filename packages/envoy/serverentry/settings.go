package serverentry

import (
	"os"
	"sync/atomic"
)

// MarkerName is the relative path of the marker system call that ends parsing in a build with the
// testhooks tag on Linux: openat(-1, MarkerName, O_RDONLY) fails with EBADF and reads no file.
const MarkerName = "serverentry-parsing-ended"

var parsingEnded atomic.Bool

// EndParsing records that the program has parsed and validated its arguments, so settings may be
// read from now on. Server.Run calls it before start, and clikit before a command's first hook.
// In a build with the testhooks tag, the first call on Linux makes the one marker system call of
// MarkerName, which a system call trace uses to tell parsing from the command.
func EndParsing() {
	if parsingEnded.CompareAndSwap(false, true) {
		markParsingEnded()
	}
}

// ParsingEnded reports whether EndParsing has been called.
func ParsingEnded() bool { return parsingEnded.Load() }

// CheckRead guards a settings read from a source of the product's own, such as an environment the
// caller holds. In a build with the testhooks tag it panics, naming the setting, when parsing has
// not ended. In any other build it does nothing.
func CheckRead(name string) { checkRead(parsingEnded.Load(), name) }

// Lookup reads an environment setting after parsing has ended, as os.LookupEnv does.
func Lookup(name string) (string, bool) {
	CheckRead(name)
	return os.LookupEnv(name)
}

// Getenv reads an environment setting after parsing has ended, as os.Getenv does.
func Getenv(name string) string {
	value, _ := Lookup(name)
	return value
}

// Environ lists the environment after parsing has ended, as os.Environ does.
func Environ() []string {
	CheckRead("the environment")
	return os.Environ()
}
