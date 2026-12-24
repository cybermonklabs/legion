package search

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type PipelineInputs struct {
	BuildCommit         string
	EmbedderIdentity    string
	EmbeddedTextVersion int
}

func PipelineInputsOf(buildCommit string, embedder interface{ Identity() string }) PipelineInputs {
	inputs := PipelineInputs{BuildCommit: buildCommit, EmbeddedTextVersion: refs.EmbeddedTextVersion}
	if embedder != nil {
		inputs.EmbedderIdentity = embedder.Identity()
	}
	return inputs
}

const searchPipelineVersionHex = 16

func PipelineVersion(inputs PipelineInputs) string {
	encoded, _ := json.Marshal(inputs)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])[:searchPipelineVersionHex]
}
