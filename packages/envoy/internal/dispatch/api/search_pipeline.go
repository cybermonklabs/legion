package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type searchPipelineInputs struct {
	BuildCommit         string
	EmbedderIdentity    string
	EmbeddedTextVersion int
	// The fields below are left out while unset, so a server that sets none of them records the
	// version it recorded before they existed.
	HedgeIdentity    string        `json:",omitempty"`
	KeepWarmInterval time.Duration `json:",omitempty"`
	KeepWarmIdentity string        `json:",omitempty"`
}

func searchPipelineInputsOf(deps Deps) searchPipelineInputs {
	inputs := searchPipelineInputs{BuildCommit: deps.BuildCommit, EmbeddedTextVersion: refs.EmbeddedTextVersion}
	if deps.Embedder != nil {
		inputs.EmbedderIdentity = deps.Embedder.Identity()
	}
	if deps.HedgeEmbedder != nil {
		inputs.HedgeIdentity = deps.HedgeEmbedder.Identity()
	}
	if deps.EmbedKeepWarmInterval > 0 && deps.EmbedKeepWarmIdentity != "" {
		inputs.KeepWarmInterval, inputs.KeepWarmIdentity = deps.EmbedKeepWarmInterval, deps.EmbedKeepWarmIdentity
	}
	return inputs
}

const searchPipelineVersionHex = 16

func searchPipelineVersion(inputs searchPipelineInputs) string {
	encoded, _ := json.Marshal(inputs)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])[:searchPipelineVersionHex]
}
