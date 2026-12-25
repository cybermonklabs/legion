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
	RerankerIdentity    string        `json:",omitempty"`
	RerankerTimeout     time.Duration `json:",omitempty"`
	RerankerDepth       int           `json:",omitempty"`
	RerankerCharacters  int           `json:",omitempty"`
}

func searchPipelineInputsOf(deps Deps) searchPipelineInputs {
	inputs := searchPipelineInputs{BuildCommit: deps.BuildCommit, EmbeddedTextVersion: refs.EmbeddedTextVersion}
	if deps.Embedder != nil {
		inputs.EmbedderIdentity = deps.Embedder.Identity()
	}
	if deps.SearchReranking.Client != nil {
		inputs.RerankerIdentity = deps.SearchReranking.Client.Identity()
		inputs.RerankerTimeout = deps.SearchReranking.Timeout
		inputs.RerankerDepth = searchRerankDepth
		inputs.RerankerCharacters = searchRerankCharacters
	}
	return inputs
}

const searchPipelineVersionHex = 16

func searchPipelineVersion(inputs searchPipelineInputs) string {
	encoded, _ := json.Marshal(inputs)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])[:searchPipelineVersionHex]
}
