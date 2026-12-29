package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type searchPipelineInputs struct {
	BuildCommit         string
	EmbedderIdentity    string
	EmbeddedTextVersion int
}

func searchPipelineInputsOf(deps core.Deps) searchPipelineInputs {
	inputs := searchPipelineInputs{BuildCommit: deps.BuildCommit, EmbeddedTextVersion: refs.EmbeddedTextVersion}
	if deps.Embedder != nil {
		inputs.EmbedderIdentity = deps.Embedder.Identity()
	}
	return inputs
}

const searchPipelineVersionHex = 16

func searchPipelineVersion(inputs searchPipelineInputs) string {
	encoded, _ := json.Marshal(inputs)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])[:searchPipelineVersionHex]
}
