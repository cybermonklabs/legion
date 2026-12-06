package pins

import (
	"fmt"
	"regexp"
	"strings"
)

// The files of the tree this package reads, from the repository's root.
const (
	CIToolsPath    = ".github/ci-tools.yaml"
	DockerfilePath = "packages/daemon/docker/worker.Dockerfile"
	GoWorkPath     = "go.work"
	ModulePath     = "MODULE.bazel"
	ModuleLockPath = "MODULE.bazel.lock"
	BunVersionPath = ".bun-version"
)

// OutsideReadArgs are the ARGs of the worker image's Dockerfile that readers outside this
// repository parse out of its `ARG NAME=value` lines at a Legion commit. Each keeps a default that
// repeats the value `bazel-pins build-args` passes for it from its row, for those readers until
// they read the rows; every build still passes each value, so no build takes one of these
// defaults. TestNoWorkerArgHoldsAPinOfARow allows these defaults and no other, and
// TestOutsideReadDefaultsAreTheirBuildArgs holds each to its row's value.
var OutsideReadArgs = []string{"JJ_TOOL", "OMP_SHA256", "NODE_VERSION", "NODE_SHA256"}

// Arg is one `ARG` line of a Dockerfile.
type Arg struct {
	Name string
	// Default is the text after `=`, and HasDefault says whether the line has one.
	Default    string
	HasDefault bool
	// Line is the line's number, from 1.
	Line int
	// Global is true for an ARG above the first FROM: a stage that declares the name again
	// takes its value, so a build argument of that name reaches every such stage.
	Global bool
}

var (
	argLine  = regexp.MustCompile(`^\s*ARG\s+([A-Za-z_][A-Za-z0-9_]*)(=(.*?))?\s*$`)
	fromLine = regexp.MustCompile(`^\s*FROM\s`)
)

// DockerfileArgs returns every ARG line of a Dockerfile's text, in order.
func DockerfileArgs(text string) []Arg {
	var args []Arg
	global := true
	for number, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if fromLine.MatchString(line) {
			global = false
			continue
		}
		match := argLine.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		args = append(args, Arg{
			Name:       match[1],
			Default:    match[3],
			HasDefault: match[2] != "",
			Line:       number + 1,
			Global:     global,
		})
	}
	return args
}

// Finding is an ARG default of the worker image's Dockerfile that holds a pin of a tool whose pin
// lives in a pin source: a row of .github/ci-tools.yaml, or MODULE.bazel for Go.
type Finding struct {
	Arg Arg
	// Tool is the tool the ARG's name names.
	Tool string
	// Source says which pin source holds that tool's pin.
	Source string
}

func (f Finding) String() string {
	return fmt.Sprintf("%s:%d: ARG %s=%s holds a pin of %s, whose pin is %s",
		DockerfilePath, f.Arg.Line, f.Arg.Name, f.Arg.Default, f.Tool, f.Source)
}

// goSDK is the text by which MODULE.bazel takes the Go SDK from go.work's `go` line: Bazel's
// Go is the image's Go, so an ARG of Go's pin holds a pin MODULE.bazel names.
const goSDK = "go_sdk.from_file("

// Inventory lists each ARG default of the Dockerfile's text whose tool a row of ciTools or
// module (the text of MODULE.bazel) names, in the Dockerfile's order.
//
// An ARG's tool is read from its name: the words of the name before its last one, or fewer,
// joined by `-` and in lower case, the longest first (GH_STACK_SHA256 is gh-stack, then gh;
// TAR_ORIG_SHA256 is tar-orig, then tar). A row names a tool when the row's name is the tool or
// starts with the tool and `-` (bun-linux-x64 names bun, jj-aarch64 names jj), and MODULE.bazel
// names Go when it takes the Go SDK from go.work.
func Inventory(dockerfile, ciTools, module string) []Finding {
	rows := ParseRows(ciTools)
	var findings []Finding
	for _, arg := range DockerfileArgs(dockerfile) {
		if !arg.HasDefault {
			continue
		}
		if tool, source, ok := pinSource(arg.Name, rows, module); ok {
			findings = append(findings, Finding{Arg: arg, Tool: tool, Source: source})
		}
	}
	return findings
}

// pinSource names the tool an ARG of that name pins and the pin source that holds its pin.
func pinSource(name string, rows []Row, module string) (tool, source string, ok bool) {
	words := strings.Split(strings.ToLower(name), "_")
	for n := len(words) - 1; n >= 1; n-- {
		tool = strings.Join(words[:n], "-")
		for _, row := range rows {
			if row.Name == tool || strings.HasPrefix(row.Name, tool+"-") {
				return tool, fmt.Sprintf("the %s row of %s", row.Name, CIToolsPath), true
			}
		}
		if tool == "go" && strings.Contains(module, goSDK) {
			return tool, fmt.Sprintf("go.work's go line, which %s's go_sdk takes the SDK of (%s)", ModulePath, ModuleLockPath), true
		}
	}
	return "", "", false
}
