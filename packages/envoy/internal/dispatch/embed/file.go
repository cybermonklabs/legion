package embed

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
)

const (
	// fileIdentityPrefix begins every FileClient identity, "dev:file-<digest>": the dev place, so
	// IdentityPlace reads it as the dev place, under a model of its own, so a file's vectors are
	// never ranked against DevClient's queries either.
	fileIdentityPrefix = devIdentityPrefix + "file-"
	// fileComponentsPerBlock is how many components of an unlisted text's vector one SHA-256 block
	// gives, four bytes each.
	fileComponentsPerBlock = sha256.Size / 4
)

// FileClient embeds text by looking it up in a file of vectors a test wrote: a text the file lists
// is answered with the file's vector for it, and every other text with a unit vector its SHA-256
// decides (fileUnlistedVector). So an end-to-end test decides which texts meaning search finds
// near which queries, and calls no model service.
//
// It is never a deployment's embedder: cmd/dispatch builds it only under
// DISPATCH_TEST_EMBEDDER_FILE, which it refuses without DISPATCH_TEST_HOOKS=1, and its identity
// names the dev place and the file's bytes, so a database a test filled is never searched with a
// model's query vectors, nor with another file's.
type FileClient struct {
	vectors  map[string][]float32
	identity string
}

// NewFile reads the JSON object at path, each of whose members names a text and gives its vector:
// {"<text>": [<number>, ...], ...}. It refuses a file it cannot read, one that is not such an
// object, and a vector that is not Dimension finite float32 numbers, not all zero: a vector of
// zeros has no direction, and pgvector's cosine distance to it is not a number. A refusal names
// the path and what is wrong, never a text or a number the file holds, which can be anything a
// test wrote.
func NewFile(path string) (*FileClient, error) {
	contents, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("embed: read the embedder file: %w", err)
	}
	var listed map[string][]float64
	// json's own error is not wrapped, since it quotes the text or the number it stopped at.
	if err := json.Unmarshal(contents, &listed); err != nil || listed == nil {
		return nil, fmt.Errorf("embed: the embedder file %s is not a JSON object of texts and their vectors of numbers", path)
	}
	vectors := make(map[string][]float32, len(listed))
	for text, numbers := range listed {
		vector, err := fileVector(numbers)
		if err != nil {
			return nil, fmt.Errorf("embed: the embedder file %s holds %w", path, err)
		}
		vectors[text] = vector
	}
	digest := sha256.Sum256(contents)
	return &FileClient{vectors: vectors, identity: fileIdentityPrefix + hex.EncodeToString(digest[:8])}, nil
}

// fileVector is numbers as a vector, or what keeps them from being one. A number JSON holds is
// finite, but one past float32's range is an infinite component.
func fileVector(numbers []float64) ([]float32, error) {
	if len(numbers) != Dimension {
		return nil, fmt.Errorf("a vector of %d numbers, want %d", len(numbers), Dimension)
	}
	vector := make([]float32, Dimension)
	length := 0.0
	for i, number := range numbers {
		component := float32(number)
		if math.IsInf(float64(component), 0) {
			return nil, fmt.Errorf("a vector whose component %d is not a finite float32", i)
		}
		vector[i] = component
		length += float64(component) * float64(component)
	}
	if length == 0 {
		return nil, errors.New("a vector of zeros, which has no direction")
	}
	return vector, nil
}

// Identity is "dev:file-" and the first 16 hex characters of the SHA-256 of the file's bytes, which
// names this embedder and the file it read, and no model service.
func (c *FileClient) Identity() string { return c.identity }

// Limits are the dev embedder's: a batch limit Cohere's own and a token budget nothing spends.
func (*FileClient) Limits() Limits { return NewDev().Limits() }

// Embed answers one vector per text, in order. The texts are bounded exactly as a real client
// bounds them (boundBatch) and looked up as bounded, so a harness meets the same batch limit and
// the same truncation, and a listed text longer than MaxInputRunes runes is never found. A listed
// text is answered with a copy of its vector, so a caller that changes it changes nothing a later
// call answers. Both input types are answered alike: the file gives a text one vector.
func (c *FileClient) Embed(_ context.Context, texts []string, _ InputType) ([][]float32, error) {
	bounded, err := boundBatch(texts, devMaxBatchTexts)
	if err != nil {
		return nil, err
	}
	vectors := make([][]float32, len(bounded))
	for i, t := range bounded {
		if vector, ok := c.vectors[t]; ok {
			vectors[i] = slices.Clone(vector)
		} else {
			vectors[i] = fileUnlistedVector(t)
		}
	}
	return vectors, nil
}

// fileUnlistedVector is the vector of a text the file does not list. Its components come from the
// SHA-256 of the text's own SHA-256 followed by a 4-byte big-endian counter, eight to a block, each
// block's big-endian uint32 words mapped to [-1, 1), and the vector is then scaled to length 1. So
// one text has one vector in every process, and two texts' vectors are as unrelated as two random
// directions, near orthogonal at this width: an unlisted text ranks near no other text by chance.
// The length is zero only where every word is 2^31, one chance in 2^(32·Dimension).
func fileUnlistedVector(t string) []float32 {
	var seed [sha256.Size + 4]byte
	digest := sha256.Sum256([]byte(t))
	copy(seed[:], digest[:])
	var block [sha256.Size]byte
	vector := make([]float32, Dimension)
	length := 0.0
	for i := range vector {
		if i%fileComponentsPerBlock == 0 {
			binary.BigEndian.PutUint32(seed[sha256.Size:], uint32(i/fileComponentsPerBlock))
			block = sha256.Sum256(seed[:])
		}
		word := binary.BigEndian.Uint32(block[4*(i%fileComponentsPerBlock):])
		component := float32(float64(word)/(1<<31) - 1)
		vector[i] = component
		length += float64(component) * float64(component)
	}
	length = math.Sqrt(length)
	for i, component := range vector {
		vector[i] = float32(float64(component) / length)
	}
	return vector
}
