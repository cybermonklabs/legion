package serverentry

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"runtime/debug"
	"strings"
	"unicode/utf8"
)

// BuildIdentity is the version of a program's build. VersionText is the version that --version
// prints after the program's name. Metadata is the build's identity record, a JSON object that
// the catalogue of a program with commands carries as its build member and keeps out of its
// contract digest. The package keeps Metadata as opaque bytes and defines none of its fields
// except in the records that ResolveBuildIdentity makes when the product supplies none.
type BuildIdentity struct {
	VersionText string
	Metadata    json.RawMessage
}

// DevelopmentVersion is the version text of a build that neither the product nor Go's build
// information identifies.
const DevelopmentVersion = "development"

// ResolveBuildIdentity returns the identity of the running build. A production identity, one whose
// VersionText and Metadata are both set, is returned as it is, whatever Go's build information
// holds. A production identity with either field set is checked whole: a blank field, a field that
// is not UTF-8, a VersionText with a line break, or Metadata that is not a JSON object is an error.
// With neither field set, the identity comes from Go's build information: the main module's
// release version where Go recorded one, otherwise the recorded VCS revision and whether the tree
// was modified, otherwise DevelopmentVersion with the recorded modified state when Go recorded one.
// A pseudo-version or a version that Go marked dirty is not a release. It invents no release and
// runs no git.
func ResolveBuildIdentity(production BuildIdentity) (BuildIdentity, error) {
	return resolveBuildIdentity(production, debug.ReadBuildInfo)
}

var pseudoVersion = regexp.MustCompile(`^v[0-9]+\.(0\.0-|\d+\.\d+-([^+]*\.)?0\.)\d{14}-[A-Za-z0-9]+(\+[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

func resolveBuildIdentity(production BuildIdentity, read func() (*debug.BuildInfo, bool)) (BuildIdentity, error) {
	if production.VersionText != "" || len(production.Metadata) > 0 {
		if strings.TrimSpace(production.VersionText) == "" || len(bytes.TrimSpace(production.Metadata)) == 0 {
			return BuildIdentity{}, errors.New("the production build identity is incomplete: it needs both the version text and the metadata")
		}
		if !utf8.ValidString(production.VersionText) || !utf8.Valid(production.Metadata) {
			return BuildIdentity{}, errors.New("the production build identity is not UTF-8")
		}
		if strings.ContainsAny(production.VersionText, "\r\n") {
			return BuildIdentity{}, errors.New("the production build identity's version text holds a line break")
		}
		var record map[string]json.RawMessage
		if json.Unmarshal(production.Metadata, &record) != nil || record == nil {
			return BuildIdentity{}, errors.New("the production build identity's metadata is not a JSON object")
		}
		return production, nil
	}
	development := map[string]any{"source": "development"}
	text := DevelopmentVersion
	info, ok := read()
	if ok && info != nil {
		if release(info.Main.Version) {
			return goIdentity(info.Main.Version, map[string]any{"source": "go-build-info", "module": info.Main.Path, "version": info.Main.Version}), nil
		}
		var revision string
		var modified, recorded bool
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				modified, recorded = setting.Value == "true", true
			}
		}
		if revision != "" {
			text := "revision " + revision
			if modified {
				text += " (modified)"
			}
			return goIdentity(text, map[string]any{"source": "go-build-info", "module": info.Main.Path, "revision": revision, "modified": modified}), nil
		}
		if recorded {
			development["modified"] = modified
			if modified {
				text += " (modified)"
			}
		}
	}
	return goIdentity(text, development), nil
}

func release(version string) bool {
	if version == "" || version == "(devel)" || strings.Count(version, "-") >= 2 && pseudoVersion.MatchString(version) {
		return false
	}
	_, build, ok := strings.Cut(version, "+")
	return !ok || build != "dirty" && !strings.HasSuffix(build, ".dirty")
}

func goIdentity(text string, record map[string]any) BuildIdentity {
	meta, err := json.Marshal(record)
	if err != nil {
		panic("serverentry: " + err.Error())
	}
	return BuildIdentity{VersionText: text, Metadata: meta}
}
