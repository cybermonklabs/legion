package main

// loggedOS names every exported function of the os package that reaches a call of
// internal/testlog, directly or through another os function, so that Go's test logger reports what
// it read. logged_os_test.go rebuilds this list from the Go release in use and fails where it
// differs, so a release that hooks one function more, or stops hooking one, is caught.
//
// Derived, not written by hand: the generator is TestTheLoggedOSFunctionsAreTheReleasesOwn.
var loggedOS = []string{
	"Chdir",
	"CopyFS",
	"Create",
	"CreateTemp",
	"Exit",
	"Getenv",
	"Info",
	"IsDir",
	"LookupEnv",
	"Lstat",
	"MkdirTemp",
	"Open",
	"OpenFile",
	"OpenInRoot",
	"OpenRoot",
	"ReadDir",
	"ReadFile",
	"StartProcess",
	"Stat",
	"Type",
	"UserCacheDir",
	"UserConfigDir",
	"UserHomeDir",
	"WriteFile",
}
