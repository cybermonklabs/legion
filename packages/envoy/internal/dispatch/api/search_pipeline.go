package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// searchPipelineInputs is everything a search's answer rests on beside the data it reads: the
// build's commit, each setting search reads, and every row of the next embedder. A search's
// record names the version of these (searchPipelineVersion), so a reader comparing two days of
// records can tell the searches one pipeline answered from another's. Each field is fixed for
// the life of a process, so the server computes the version once, when it registers (register).
//
// The settings of both embedders are here, the current one's and the next one's: a build that
// fills a next set answers from it the moment search moves to it (vectorsets.Sets.Snapshot), with
// no setting changed and no restart, so two builds that differ in a next embedder's row answer
// differently and name two versions (RC5 of dispatch://INFRA-5538).
//
// The next embedder's tokens a minute is an input though no search reads it: RC5 adds "the next
// embedder's rows" whole, and its quota is always one of them (the decision of the issue's
// architect, dispatch://INFRA-5538/comment/0a0058bc-113b-4808-af01-93184da04c3d). The current
// embedder's tokens a minute is no input: RC5 does not name it, and INFRA-5536's rule is every
// setting search reads, which a row only the background pass reads is not. The value is the
// configured quota itself (vectorsets.Key.TokensPerMinute), never the two thirds the background
// pass is paced at, which rounds and so names no one quota.
//
// A change that makes search read a new setting adds it here as a field, and a row for it to
// TestEachPipelineInputChangesTheVersion, which fails for a field with no row: a setting search
// reads that the version leaves out would let two pipelines record one version. A setting of an
// embedder adds a row to TestEachEmbedderSettingChangesThePipelineVersion as well, which changes
// the configured embedders themselves, one setting at a time.
type searchPipelineInputs struct {
	// BuildCommit is the commit the process was built from (Deps.BuildCommit), empty for a build
	// nothing stamped.
	BuildCommit string
	// The current embedder's settings, as the process registered them (vectorsets.Key), each the
	// zero value where no embedder is configured: the identity its set's vectors are of, the
	// deployment its queries go to ("" where they go to the passages' own), the size of its
	// vectors, the version of the text they embed and the floor search reads its set at.
	EmbedderIdentity        string
	EmbedderQueryDeployment string
	EmbedderSize            int
	EmbedderTextVersion     int
	EmbedderFloor           float64
	// The next embedder's settings, the same five, each the zero value where none is configured,
	// and the tokens a minute its service is configured with, which the current embedder's
	// settings leave out.
	NextEmbedderIdentity        string
	NextEmbedderQueryDeployment string
	NextEmbedderSize            int
	NextEmbedderTextVersion     int
	NextEmbedderFloor           float64
	NextEmbedderTokensPerMinute int
}

// searchPipelineInputsOf is the inputs deps gives a server: its build's commit and the embedders
// its process registered (vectorsets.Sets.Keys).
func searchPipelineInputsOf(deps Deps) searchPipelineInputs {
	var keys vectorsets.Setup
	if deps.VectorSets != nil {
		keys = deps.VectorSets.Keys()
	}
	return searchPipelineInputsOfKeys(deps.BuildCommit, keys)
}

// searchPipelineInputsOfKeys is the inputs of a build at commit whose process registered keys.
func searchPipelineInputsOfKeys(commit string, keys vectorsets.Setup) searchPipelineInputs {
	inputs := searchPipelineInputs{BuildCommit: commit}
	if key := keys.Current; key != nil {
		inputs.EmbedderIdentity, inputs.EmbedderQueryDeployment = key.Identity, key.QueryDeployment
		inputs.EmbedderSize, inputs.EmbedderTextVersion, inputs.EmbedderFloor = key.Dimension, key.TextVersion.Number(), key.Floor
	}
	if key := keys.Next; key != nil {
		inputs.NextEmbedderIdentity, inputs.NextEmbedderQueryDeployment = key.Identity, key.QueryDeployment
		inputs.NextEmbedderSize, inputs.NextEmbedderTextVersion, inputs.NextEmbedderFloor = key.Dimension, key.TextVersion.Number(), key.Floor
		inputs.NextEmbedderTokensPerMinute = key.TokensPerMinute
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
	// Strings, integers and floors from 0 to 1 (cmd/dispatch refuses any other), which
	// json.Marshal always encodes.
	encoded, _ := json.Marshal(inputs)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])[:searchPipelineVersionHex]
}
