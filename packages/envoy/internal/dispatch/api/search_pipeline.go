package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// searchPipelineInputs is everything a search's answer rests on beside the data it reads: the
// build's commit, each setting search reads, and the keep-warm, which search never reads but which
// changes how long its query embeddings take. A search's record names the version of these
// (searchPipelineVersion), so a reader comparing two days of records can tell the searches one
// pipeline answered from another's, and each window of INFRA-8556's rollout (keep-warm off,
// warm-same, warm-other, the second call on either deployment) records a version of its own. Each
// field is fixed for the life of a process, so the server computes the version once, when it
// registers (register).
//
// A change that makes search read a new setting adds it here as a field, and a row for it to
// TestEachPipelineInputChangesTheVersion, which fails for a field with no row: a setting search
// reads that the version leaves out would let two pipelines record one version. The fields
// INFRA-8556 added are left out of the JSON while unset, so a server that sets none of them
// records the version it recorded before they existed.
type searchPipelineInputs struct {
	// BuildCommit is the commit the process was built from (Deps.BuildCommit), empty for a build
	// nothing stamped.
	BuildCommit string
	// EmbedderIdentity is the configured embedder's identity (embed.Embedder.Identity), empty
	// where none is configured.
	EmbedderIdentity string
	// EmbeddedTextVersion is the version of the text the vectors embed (refs.EmbeddedTextVersion).
	EmbeddedTextVersion int
	// HedgeIdentity is the identity of the embedder a query embedding's second call goes to
	// (Deps.HedgeEmbedder), empty where the second call goes to the embedder itself.
	HedgeIdentity string `json:",omitempty"`
	// KeepWarmInterval and KeepWarmIdentity are the keep-warm's interval and the identity of the
	// one deployment it calls (Deps.EmbedKeepWarmInterval, Deps.EmbedKeepWarmTarget), both zero
	// where it does not run (startEmbedKeepWarm).
	KeepWarmInterval time.Duration `json:",omitempty"`
	KeepWarmIdentity string        `json:",omitempty"`
}

// searchPipelineInputsOf is the inputs deps gives a server.
func searchPipelineInputsOf(deps Deps) searchPipelineInputs {
	inputs := searchPipelineInputs{BuildCommit: deps.BuildCommit, EmbeddedTextVersion: refs.EmbeddedTextVersion}
	if deps.Embedder != nil {
		inputs.EmbedderIdentity = deps.Embedder.Identity()
	}
	if deps.HedgeEmbedder != nil {
		inputs.HedgeIdentity = deps.HedgeEmbedder.Identity()
	}
	if deps.EmbedKeepWarmInterval > 0 && deps.EmbedKeepWarmTarget != nil {
		inputs.KeepWarmInterval, inputs.KeepWarmIdentity = deps.EmbedKeepWarmInterval, deps.EmbedKeepWarmTarget.Identity()
	}
	return inputs
}

// searchPipelineVersionHex is how many hex characters of the SHA-256 a version keeps: 16, 64
// bits, so two pipelines share a version by chance only once billions of them exist.
const searchPipelineVersionHex = 16

// searchPipelineVersion is the version of inputs a search's record names: the first
// searchPipelineVersionHex hex characters of the SHA-256 of their JSON. Equal inputs give one
// version, and a change of any one field gives another.
func searchPipelineVersion(inputs searchPipelineInputs) string {
	// Strings and integers, which json.Marshal always encodes.
	encoded, _ := json.Marshal(inputs)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])[:searchPipelineVersionHex]
}
