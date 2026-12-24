package search

import (
	"regexp"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var searchPipelineBase = PipelineInputs{
	BuildCommit:         "0123456789abcdef0123456789abcdef01234567",
	EmbedderIdentity:    embed.BedrockModel,
	EmbeddedTextVersion: refs.EmbeddedTextVersion,
}

var searchPipelineChanges = map[string]func(*PipelineInputs){
	"BuildCommit": func(inputs *PipelineInputs) { inputs.BuildCommit = "fedcba9876543210fedcba9876543210fedcba98" },
	"EmbedderIdentity": func(inputs *PipelineInputs) {
		inputs.EmbedderIdentity = "azure:example.openai.azure.com/text-embedding-3-large"
	},
	"EmbeddedTextVersion": func(inputs *PipelineInputs) { inputs.EmbeddedTextVersion = refs.EmbeddedTextVersion + 1 },
}

func TestEachPipelineInputChangesTheVersion(t *testing.T) {
	t.Parallel()
	for name, change := range searchPipelineChanges {
		changed := searchPipelineBase
		change(&changed)
		if PipelineVersion(changed) == PipelineVersion(searchPipelineBase) {
			t.Errorf("a change of %s alone leaves the pipeline version %s", name, PipelineVersion(searchPipelineBase))
		}
	}
}

func TestEqualPipelineInputsGiveOneVersion(t *testing.T) {
	t.Parallel()
	again := PipelineInputs{EmbeddedTextVersion: refs.EmbeddedTextVersion, EmbedderIdentity: embed.BedrockModel}
	again.BuildCommit = searchPipelineBase.BuildCommit
	if first, second := PipelineVersion(searchPipelineBase), PipelineVersion(again); first != second {
		t.Fatalf("two equal inputs give the versions %s and %s, want one", first, second)
	}
	for _, inputs := range []PipelineInputs{searchPipelineBase, {}} {
		if version := PipelineVersion(inputs); !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(version) {
			t.Fatalf("the version of %+v is %q, want 16 lower-case hex characters", inputs, version)
		}
	}
}
