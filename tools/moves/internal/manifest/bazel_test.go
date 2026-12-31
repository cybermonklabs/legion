package manifest_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/tools/moves/internal/manifest"
)

func TestManifestBazelFields(t *testing.T) {
	for _, tc := range []struct {
		name, label, newName, want string
		kind                       manifest.Kind
		format                     bool
	}{
		{name: "valid", label: "//cmd/stream:listener_test", newName: "stream_test", format: true},
		{name: "subpackage", label: "//cmd/stream/sub:old", newName: "new", format: true},
		{name: "no renames"},
		{name: "requires format", label: "//cmd/stream:old", newName: "new", want: "bazel_format"},
		{name: "relative", label: ":old", newName: "new", format: true, want: "no label"},
		{name: "external", label: "@repo//cmd/stream:old", newName: "new", format: true, want: "no label"},
		{name: "implicit", label: "//cmd/stream", newName: "new", format: true, want: "no label"},
		{name: "unclean", label: "//cmd/stream/../other:old", newName: "new", format: true, want: "no label"},
		{name: "source", label: "//cmd/listener:old", newName: "new", format: true, want: "no package"},
		{name: "other package", label: "//cmd/streamer:old", newName: "new", format: true, want: "no package"},
		{name: "empty name", label: "//cmd/stream:old", format: true, want: "target name"},
		{name: "label not name", label: "//cmd/stream:old", newName: "//other:new", format: true, want: "target name"},
		{name: "newline", label: "//cmd/stream:old", newName: "new\n", format: true, want: "target name"},
		{name: "no rename", label: "//cmd/stream:old", newName: "old", format: true, want: "no rename"},
		{name: "extraction", kind: manifest.GoDeclExtract, label: "//cmd/stream:old", newName: "new", format: true, want: "moves no package"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := manifest.Manifest{ID: "20261208120000-bazel", Kind: manifest.FileRename,
				Sources: []string{"cmd/listener"}, Destinations: []string{"cmd/stream"}, Writes: []string{"cmd"}, BazelFormat: tc.format}
			if tc.kind != "" {
				m.Kind = tc.kind
			}
			if tc.label != "" {
				m.BazelRenames = map[string]string{tc.label: tc.newName}
			}
			data, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			got, err := manifest.Parse(data)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Parse = %+v, %v; want %q", got, err, tc.want)
				}
			} else if err != nil || got.BazelFormat != tc.format || got.BazelRenames[tc.label] != tc.newName {
				t.Fatalf("Parse = %+v, %v", got, err)
			}
		})
	}
	for _, fields := range []string{`"bazel_renames":{}`, `"bazel_renames":null`, `"Bazel_format":true`} {
		_, err := manifest.Parse([]byte(`{"id":"20261208120000-bazel","kind":"file_rename","sources":["old"],"destinations":["new"],"writes":["old","new"],` + fields + `}`))
		if err == nil {
			t.Fatalf("Parse accepted %s", fields)
		}
	}
}
