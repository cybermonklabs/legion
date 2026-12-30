package main

import (
	"encoding/json"
	"go/build"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var loggedOSFunc = regexp.MustCompile(`(?m)^func (?:\([^)]*\) )?(\w+)\(`)

// osBodies is each function of the Go release's os package and its text, a method joined to the
// function of its own name: the reading is by name, as a call site names it.
func osBodies(t *testing.T) map[string]string {
	t.Helper()
	dir := filepath.Join(build.Default.GOROOT, "src", "os")
	entries, err := os.ReadDir(dir)
	if err != nil {
		// Never a skip: a run that reads nothing would report this derivation as checked.
		t.Fatalf("the os sources of the Go release at %s cannot be read (%v), so loggedOS is checked against nothing", dir, err)
	}
	bodies := map[string]string{}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		for _, at := range loggedOSFunc.FindAllStringSubmatchIndex(text, -1) {
			end := strings.Index(text[at[0]:], "\n}\n")
			if end < 0 {
				end = len(text) - at[0]
			}
			function := text[at[2]:at[3]]
			bodies[function] += text[at[0] : at[0]+end]
		}
	}
	if len(bodies) == 0 {
		t.Fatal("the os package of this Go release holds no function, so the reading saw nothing")
	}
	return bodies
}

// TestTheLoggedOSFunctionsAreTheReleasesOwn rebuilds loggedOS from the Go release in use: the
// exported os functions that reach a call of internal/testlog, directly or through another os
// function. A release that hooks one function more, or stops hooking one, fails here, and the
// message gives the list to write.
func TestTheLoggedOSFunctionsAreTheReleasesOwn(t *testing.T) {
	bodies := osBodies(t)
	reached := map[string]bool{}
	for name, body := range bodies {
		if strings.Contains(body, "testlog.") {
			reached[name] = true
		}
	}
	if len(reached) == 0 {
		t.Fatal("no function of the os package calls internal/testlog, so the reading is blind")
	}
	// A function that calls a logged one reports that read too, unless it also reaches the kernel
	// itself: os.ReadFile goes through Open and is reported, and os.Readlink makes its own
	// syscall.Readlink and is not. A body that names testlog is reported whatever else it calls,
	// as os.Getenv does beside syscall.Getenv.
	own := regexp.MustCompile(`\b(syscall|unix)\.[A-Z]`)
	for grown := true; grown; {
		grown = false
		for name, body := range bodies {
			if reached[name] || own.MatchString(body) {
				continue
			}
			for called := range reached {
				if regexp.MustCompile(`\b` + called + `\(`).MatchString(body) {
					reached[name], grown = true, true
					break
				}
			}
		}
	}
	var want []string
	for name := range reached {
		if name[0] >= 'A' && name[0] <= 'Z' {
			want = append(want, name)
		}
	}
	slices.Sort(want)
	if !slices.Equal(want, loggedOS) {
		encoded, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		t.Errorf("logged_os.go names\n%v\nand this Go release's os package reaches testlog from\n%v\nWrite the second into logged_os.go: %s",
			loggedOS, want, encoded)
	}
}

// TestAnOSFunctionOutsideTheLoggedSetIsUnseen drives the classifier over the two kinds: a read the
// logger reports and one it does not.
func TestAnOSFunctionOutsideTheLoggedSetIsUnseen(t *testing.T) {
	for _, row := range []struct {
		pkg, name, want string
	}{
		{"os", "Open", ""},
		{"os", "Getenv", ""},
		{"os", "Environ", UnseenOS},
		{"os", "Readlink", UnseenOS},
		{"os", "ReadDir", ""},
		{"os", "Getwd", UnseenOS},
		{"os", "StartProcess", UnseenProgram},
		{"exec", "Command", UnseenProgram},
		{"syscall", "Flock", UnseenSyscall},
		{"unix", "Flock", UnseenSyscall},
		{"net", "Dial", UnseenDial},
		// On purpose: a call on a value of a network package names no package, so a declaration
		// that names one at all is read as dialling. The over-count leaves a record incomplete,
		// which is safe; the under-count would let an incomplete record pass as whole.
		{"net", "JoinHostPort", UnseenDial},
		{"pgxpool", "New", UnseenDial},
		{"gws", "Dialer", UnseenDial},
		{"fmt", "Println", ""},
	} {
		if got := unseenCall(row.pkg, row.name); got != row.want {
			t.Errorf("%s.%s is %q, want %q", row.pkg, row.name, got, row.want)
		}
	}
	if slices.Contains(loggedOS, "Environ") {
		t.Error("loggedOS names Environ, which reads the environment below the logger")
	}
	if !slices.Contains(loggedOS, "Open") {
		t.Error("loggedOS does not name Open, which the logger reports")
	}
}
