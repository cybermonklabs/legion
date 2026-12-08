package api

import (
	"reflect"
	"regexp"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

// searchPipelineBase is the fixed inputs the version tests change one field of at a time.
var searchPipelineBase = searchPipelineInputs{
	BuildCommit:         "0123456789abcdef0123456789abcdef01234567",
	EmbedderIdentity:    embed.BedrockModel,
	EmbeddedTextVersion: refs.EmbeddedTextVersion,
}

// searchPipelineChanges is one change of each input of the pipeline version, by the field it
// changes: the build's commit and each setting search reads. A field added to
// searchPipelineInputs for a new setting search reads adds its row here.
var searchPipelineChanges = map[string]func(*searchPipelineInputs){
	"BuildCommit": func(inputs *searchPipelineInputs) { inputs.BuildCommit = "fedcba9876543210fedcba9876543210fedcba98" },
	"EmbedderIdentity": func(inputs *searchPipelineInputs) {
		inputs.EmbedderIdentity = "azure:example.openai.azure.com/text-embedding-3-large"
	},
	"EmbeddedTextVersion": func(inputs *searchPipelineInputs) { inputs.EmbeddedTextVersion = refs.EmbeddedTextVersion + 1 },
}

// The pipeline version reads every input: walked by reflect, each field of searchPipelineInputs
// has a row of searchPipelineChanges, and the base with that one field changed, and no other, has
// another version than the base. A field with no row fails, and so does a row naming no field.
func TestEachPipelineInputChangesTheVersion(t *testing.T) {
	t.Parallel()
	fields := reflect.TypeFor[searchPipelineInputs]()
	base := reflect.ValueOf(searchPipelineBase)
	for index := range fields.NumField() {
		name := fields.Field(index).Name
		change, held := searchPipelineChanges[name]
		if !held {
			t.Errorf("the pipeline input %s has no row of searchPipelineChanges: a change of it alone is not shown to change the version", name)
			continue
		}
		changed := searchPipelineBase
		change(&changed)
		for other := range fields.NumField() {
			same := reflect.DeepEqual(base.Field(other).Interface(), reflect.ValueOf(changed).Field(other).Interface())
			if (other == index) == same {
				t.Errorf("the row of %s changes %s: want it to change its own field and no other", name, fields.Field(other).Name)
			}
		}
		if searchPipelineVersion(changed) == searchPipelineVersion(searchPipelineBase) {
			t.Errorf("a change of %s alone leaves the pipeline version %s", name, searchPipelineVersion(searchPipelineBase))
		}
	}
	for name := range searchPipelineChanges {
		if _, field := fields.FieldByName(name); !field {
			t.Errorf("searchPipelineChanges holds a row of %s, which is no field of searchPipelineInputs", name)
		}
	}
}

// Equal inputs give one version, however they were built, and a version is 16 lower-case hex
// characters.
func TestEqualPipelineInputsGiveOneVersion(t *testing.T) {
	t.Parallel()
	again := searchPipelineInputs{EmbeddedTextVersion: refs.EmbeddedTextVersion, EmbedderIdentity: embed.BedrockModel}
	again.BuildCommit = searchPipelineBase.BuildCommit
	if first, second := searchPipelineVersion(searchPipelineBase), searchPipelineVersion(again); first != second {
		t.Fatalf("two equal inputs give the versions %s and %s, want one", first, second)
	}
	for _, inputs := range []searchPipelineInputs{searchPipelineBase, {}} {
		if version := searchPipelineVersion(inputs); !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(version) {
			t.Errorf("the version of %+v is %q, want 16 lower-case hex characters", inputs, version)
		}
	}
}

// A search's record names the pipeline version of the server that ran it: on a server stamped
// with a commit and running fakeEmbedder, the version of that commit, fakeEmbedder's identity and
// refs.EmbeddedTextVersion.
func TestASearchRecordsThePipelineVersionOfItsServer(t *testing.T) {
	t.Parallel()
	const commit = "89abcdef0123456789abcdef0123456789abcdef"
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{buildCommit: commit, embedder: &fakeEmbedder{}})
	createInteractionIssue(t, handler, "PIPE", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	id := searchIDOf(t, "a search on a stamped server", serveSearch(handler, searchAs("/api/v1/search?q=lighthouse", "alice", "")))
	served.detached.wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	want := searchPipelineVersion(searchPipelineInputs{BuildCommit: commit, EmbedderIdentity: embed.BedrockModel, EmbeddedTextVersion: refs.EmbeddedTextVersion})
	if record.PipelineVersion != want {
		t.Fatalf("the record names the pipeline version %q, want %q, the version of the server's commit, embedder and text", record.PipelineVersion, want)
	}
	if other := searchPipelineVersion(searchPipelineInputs{EmbeddedTextVersion: refs.EmbeddedTextVersion}); record.PipelineVersion == other {
		t.Fatalf("the record names %q, the version of an unstamped server with no embedder", other)
	}
}
