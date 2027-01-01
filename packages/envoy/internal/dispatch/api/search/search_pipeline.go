package search

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type searchPipelineInputs struct {
	BuildCommit         string
	EmbedderIdentity    string
	EmbeddedTextVersion int
	HedgeIdentity       string        `json:",omitempty"`
	KeepWarmInterval    time.Duration `json:",omitempty"`
	KeepWarmIdentity    string        `json:",omitempty"`
	RerankerIdentity    string        `json:",omitempty"`
	RerankerTimeout     time.Duration `json:",omitempty"`
	RerankEverySearch   bool          `json:",omitempty"`
	OneKeywordList      bool          `json:",omitempty"`
	OneListRestricted   bool          `json:",omitempty"`
	MeaningDeep         bool          `json:",omitempty"`
	LiveMean            bool          `json:",omitempty"`
}

func SearchPipelineInputsOf(deps core.Deps) searchPipelineInputs {
	inputs := searchPipelineInputs{BuildCommit: deps.BuildCommit, EmbeddedTextVersion: refs.EmbeddedTextVersion,
		OneKeywordList: deps.SearchOneKeywordList, OneListRestricted: deps.SearchOneListRestricted, MeaningDeep: deps.SearchMeaningDeep, LiveMean: deps.SearchLiveMean}
	if deps.Embedder != nil {
		inputs.EmbedderIdentity = deps.Embedder.Identity()
	}
	if deps.HedgeEmbedder != nil {
		inputs.HedgeIdentity = deps.HedgeEmbedder.Identity()
	}
	if deps.EmbedKeepWarmInterval > 0 && deps.EmbedKeepWarmIdentity != "" {
		inputs.KeepWarmInterval, inputs.KeepWarmIdentity = deps.EmbedKeepWarmInterval, deps.EmbedKeepWarmIdentity
	}
	if deps.SearchReranking.Client != nil {
		inputs.RerankerIdentity = deps.SearchReranking.Client.Identity()
		inputs.RerankerTimeout = deps.SearchReranking.Timeout
		inputs.RerankEverySearch = deps.SearchReranking.EverySearch
	}
	return inputs
}

const searchPipelineVersionHex = 16

func SearchPipelineVersion(inputs searchPipelineInputs) string {
	encoded, _ := json.Marshal(inputs)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])[:searchPipelineVersionHex]
}
