package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
)

// searchPipelineInputs is everything a search's answer rests on beside the data it reads: the
// build's commit and each setting search reads. A search's record names the version of these
// (searchPipelineVersion), so a reader comparing two days of records can tell the searches one
// pipeline answered from another's. Each field is fixed for the life of a process, so the server
// computes the version once, when it registers (register).
//
// The settings of both embedders are here, the current one's and the next one's: a build that
// fills a next set answers from it the moment search moves to it (vectorsets.Sets.Snapshot), with
// no setting changed and no restart, so two builds that differ in a next embedder's row answer
// differently and name two versions (RC5 of dispatch://INFRA-5538). The rows a next embedder has
// beside these - the tokens a minute its background pass is paced at - are no input: no search
// reads them, and a build that only paces its queue otherwise answers what the same build at
// another rate answers.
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
	// The next embedder's settings, the same five, each the zero value where none is configured.
	NextEmbedderIdentity        string
	NextEmbedderQueryDeployment string
	NextEmbedderSize            int
	NextEmbedderTextVersion     int
	NextEmbedderFloor           float64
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
