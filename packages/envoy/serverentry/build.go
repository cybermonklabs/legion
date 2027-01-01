package serverentry

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"runtime/debug"
	"strings"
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
// holds. One with only one of the two set, a VersionText with a line break, or Metadata that is not
// a JSON object, is an error. With no production identity, the identity comes from Go's build
// information: the main module's release version where Go recorded one, otherwise the recorded
// VCS revision and whether the tree was modified, otherwise DevelopmentVersion. It invents no
// release and runs no git.
func ResolveBuildIdentity(production BuildIdentity) (BuildIdentity, error) {
	return resolveBuildIdentity(production, debug.ReadBuildInfo)
}

var pseudoVersion = regexp.MustCompile(`(^|[-.])\d{14}-[0-9a-f]{12}(\+incompatible)?(\+dirty)?$`)

func resolveBuildIdentity(production BuildIdentity, read func() (*debug.BuildInfo, bool)) (BuildIdentity, error) {
	text, meta := strings.TrimSpace(production.VersionText), bytes.TrimSpace(production.Metadata)
	switch {
	case text != "" && len(meta) > 0:
		if strings.ContainsAny(production.VersionText, "\r\n") {
			return BuildIdentity{}, errors.New("the production build identity's version text holds a line break")
		}
		var record map[string]json.RawMessage
		if json.Unmarshal(meta, &record) != nil || record == nil {
			return BuildIdentity{}, errors.New("the production build identity's metadata is not a JSON object")
		}
		return production, nil
	case text != "" || len(meta) > 0:
		return BuildIdentity{}, errors.New("the production build identity is incomplete: it needs both the version text and the metadata")
	}
	info, ok := read()
	if ok && info != nil {
		if release(info.Main.Version) {
			return goIdentity(info.Main.Version, map[string]any{"source": "go-build-info", "module": info.Main.Path, "version": info.Main.Version}), nil
		}
		var revision string
		var modified bool
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				revision = setting.Value
			case "vcs.modified":
				modified = setting.Value == "true"
			}
		}
		if revision != "" {
			text := "revision " + revision
			if modified {
				text += " (modified)"
			}
			return goIdentity(text, map[string]any{"source": "go-build-info", "module": info.Main.Path, "revision": revision, "modified": modified}), nil
		}
	}
	return goIdentity(DevelopmentVersion, map[string]any{"source": "development"}), nil
}

func release(version string) bool {
	return version != "" && version != "(devel)" && !strings.HasSuffix(version, "+dirty") && !pseudoVersion.MatchString(version)
}

func goIdentity(text string, record map[string]any) BuildIdentity {
	meta, err := json.Marshal(record)
	if err != nil {
		panic("serverentry: " + err.Error())
	}
	return BuildIdentity{VersionText: text, Metadata: meta}
}
