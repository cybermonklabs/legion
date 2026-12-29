package deleteflag

import (
	"bytes"
	"os"
	"regexp"

	"github.com/sjawhar/envoy/internal/contracts"
)

type Flag struct {
	mode    string
	project string
}

var projectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

func Read(path string) Flag {
	if path == "" {
		return Flag{}
	}
	value, err := os.ReadFile(path)
	if err != nil {
		return Flag{mode: "invalid"}
	}
	return Parse(value)
}

func Parse(value []byte) Flag {
	value = bytes.TrimSpace(value)
	switch string(value) {
	case "off":
		return Flag{}
	case "on":
		return Flag{mode: "on"}
	}
	if project, ok := bytes.CutPrefix(value, []byte("project:")); ok && projectKey.Match(project) {
		return Flag{mode: "project", project: string(project)}
	}
	return Flag{mode: "invalid"}
}

func (f Flag) Allows(project string) bool {
	return f.mode == "on" || f.mode == "project" && f.project == project
}

// Mode returns off, on, project, or invalid.
func (f Flag) Mode() string {
	if f.mode == "" {
		return "off"
	}
	return f.mode
}

func (f Flag) String() string {
	if f.mode == "project" {
		return "project:" + f.project
	}
	return f.Mode()
}
