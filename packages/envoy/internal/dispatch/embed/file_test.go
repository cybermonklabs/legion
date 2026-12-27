package embed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// listedVector is a vector of Dimension holding components first and zeros after them.
func listedVector(components ...float32) []float32 {
	vector := make([]float32, Dimension)
	copy(vector, components)
	return vector
}

// cosine is the dot product of a and b: for vectors of length 1, the similarity pgvector's cosine
// distance ranks by, 1 less the distance.
func cosine(a, b []float32) float64 {
	dot := 0.0
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot
}

// vectorFile is an embedder file listing vectors, as JSON.
func vectorFile(t *testing.T, vectors map[string][]float32) string {
	t.Helper()
	contents, err := json.Marshal(vectors)
	if err != nil {
		t.Fatal(err)
	}
	return string(contents)
}

// writeVectorFile writes contents to a file in a directory of its own and returns its path.
func writeVectorFile(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vectors.json")
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// newFileClient is NewFile(path), failing t where it refuses.
func newFileClient(t *testing.T, path string) *FileClient {
	t.Helper()
	file, err := NewFile(path)
	if err != nil {
		t.Fatalf("NewFile: %v", err)
	}
	return file
}

// A listed text is answered with the vector the file gives it, under either input type and
// wherever it stands in the batch, and the answer is a copy: a caller that changes it changes
// nothing a later call answers.
func TestTheFileEmbedderAnswersAListedTextWithItsVector(t *testing.T) {
	window, roster := listedVector(0.6, 0.8), listedVector(0, 0, -1)
	file := newFileClient(t, writeVectorFile(t, vectorFile(t, map[string][]float32{
		"the window holds neighbouring blocks": window,
		"the duty roster":                      roster,
	})))
	for _, inputType := range []InputType{InputDocument, InputQuery} {
		vectors, err := file.Embed(context.Background(), []string{"the duty roster", "a text the file does not list", "the window holds neighbouring blocks"}, inputType)
		if err != nil {
			t.Fatalf("Embed as %s: %v", inputType, err)
		}
		if len(vectors) != 3 {
			t.Fatalf("Embed as %s answered %d vectors for 3 texts", inputType, len(vectors))
		}
		if !slices.Equal(vectors[0], roster) || !slices.Equal(vectors[2], window) {
			t.Errorf("Embed as %s answered the listed texts with %v… and %v…, want the file's %v… and %v…", inputType, vectors[0][:3], vectors[2][:3], roster[:3], window[:3])
		}
		vectors[2][0] = 42
	}
	again, err := file.Embed(context.Background(), []string{"the window holds neighbouring blocks"}, InputQuery)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(again) != 1 || !slices.Equal(again[0], window) {
		t.Errorf("after a caller changed a vector it was answered, Embed answered %v, want the file's %v…", again, window[:3])
	}
}

// A text the file does not list is answered with a unit vector of Dimension that the text alone
// decides: the same from every call and every client of the file, whichever input type asks, and
// far from every other text's and from the listed vectors, so an unlisted text ranks near none of
// them by chance. A text one space from a listed one is not listed.
func TestTheFileEmbedderAnswersAnUnlistedTextWithAUnitVectorOfItsDigest(t *testing.T) {
	listed := listedVector(1)
	path := writeVectorFile(t, vectorFile(t, map[string][]float32{"listed": listed}))
	first, second := newFileClient(t, path), newFileClient(t, path)
	texts := []string{"a window of neighbouring blocks", "the duty roster names the person on call tonight", "", "listed "}
	stored, err := first.Embed(context.Background(), texts, InputDocument)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	queried, err := second.Embed(context.Background(), texts, InputQuery)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	again, err := first.Embed(context.Background(), texts[:1], InputQuery)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(stored) != len(texts) || len(queried) != len(texts) || len(again) != 1 {
		t.Fatalf("Embed answered %d, %d and %d vectors for %d, %d and 1 texts", len(stored), len(queried), len(again), len(texts), len(texts))
	}
	for i, vector := range stored {
		if len(vector) != Dimension {
			t.Fatalf("text %d: a vector %d wide, want %d", i, len(vector), Dimension)
		}
		if length := math.Sqrt(cosine(vector, vector)); math.Abs(length-1) > 1e-5 {
			t.Errorf("text %d: a vector of length %f, want 1", i, length)
		}
		if !slices.Equal(vector, queried[i]) {
			t.Errorf("text %d: two clients of one file answered it as a document and as a query with different vectors", i)
		}
		if alike := cosine(vector, listed); math.Abs(alike) > 0.2 {
			t.Errorf("text %d is %f alike to the listed vector, want an unlisted text's vector near orthogonal to it", i, alike)
		}
		for j := i + 1; j < len(stored); j++ {
			if alike := cosine(vector, stored[j]); math.Abs(alike) > 0.2 {
				t.Errorf("texts %d and %d are %f alike, want two unlisted texts' vectors near orthogonal", i, j, alike)
			}
		}
	}
	if !slices.Equal(again[0], stored[0]) {
		t.Error("one client answered one text with two different vectors in two calls")
	}
}

// The identity is "dev:file-" and the first 16 hex characters of the SHA-256 of the file's bytes:
// IdentityPlace reads it as the dev place, a file of other bytes has another, so a vector one file
// embedded is never ranked against another file's queries, and the same bytes have one identity
// wherever they are read from.
func TestTheFileEmbedderIdentityNamesTheBytesItRead(t *testing.T) {
	contents := vectorFile(t, map[string][]float32{"listed": listedVector(1)})
	digest := sha256.Sum256([]byte(contents))
	want := "dev:file-" + hex.EncodeToString(digest[:8])
	identity := newFileClient(t, writeVectorFile(t, contents)).Identity()
	if identity != want {
		t.Errorf("Identity() = %q, want %q", identity, want)
	}
	if place, _ := IdentityPlace(identity); place != PlaceDev {
		t.Errorf("IdentityPlace(%q) names the place %q, want %q", identity, place, PlaceDev)
	}
	if elsewhere := newFileClient(t, writeVectorFile(t, contents)).Identity(); elsewhere != identity {
		t.Errorf("the same bytes at another path: Identity() = %q, want %q", elsewhere, identity)
	}
	other := vectorFile(t, map[string][]float32{"listed": listedVector(0, 1)})
	if otherIdentity := newFileClient(t, writeVectorFile(t, other)).Identity(); otherIdentity == identity {
		t.Errorf("two files of different bytes share the identity %q", identity)
	}
}

// The file embedder bounds a batch exactly as the dev embedder does: the same limits, a batch past
// the limit refused, no texts answered with no vectors, and each text looked up by the head
// boundBatch keeps, so a text past MaxInputRunes is answered as its first MaxInputRunes runes are.
func TestTheFileEmbedderBoundsItsBatchAsTheDevEmbedderDoes(t *testing.T) {
	head, window := longText(), listedVector(0.6, 0.8)
	file := newFileClient(t, writeVectorFile(t, vectorFile(t, map[string][]float32{head: window})))
	if got, want := file.Limits(), NewDev().Limits(); got != want {
		t.Errorf("Limits() = %+v, want the dev embedder's %+v", got, want)
	}
	if _, err := file.Embed(context.Background(), make([]string, NewDev().Limits().MaxBatchTexts+1), InputDocument); err == nil {
		t.Error("a batch past the limit was accepted, want the refusal every client makes")
	}
	if vectors, err := file.Embed(context.Background(), nil, InputQuery); err != nil || len(vectors) != 0 {
		t.Errorf("Embed(no texts) = %v, %v, want no vectors and no error", vectors, err)
	}
	vectors, err := file.Embed(context.Background(), []string{head + " and a tail the bound cuts", "x" + head}, InputQuery)
	if err != nil {
		t.Fatalf("Embed: %v", err)
	}
	if len(vectors) != 2 {
		t.Fatalf("Embed answered %d vectors for 2 texts", len(vectors))
	}
	if !slices.Equal(vectors[0], window) {
		t.Errorf("a text whose first MaxInputRunes runes the file lists was answered with %v…, want the file's %v…", vectors[0][:3], window[:3])
	}
	if slices.Equal(vectors[1], window) {
		t.Error("a text whose head the file does not list was answered with a listed vector")
	}
}

// NewFile refuses a file it cannot answer from, naming the path and what is wrong with it and
// never what the file holds: a text a test lists can be anything, a model's answer among them.
func TestTheFileEmbedderRefusesAFileItCannotUse(t *testing.T) {
	const text = "a text the refusal must not name"
	vectorOf := func(components string) string { return `{"` + text + `": [` + components + `]}` }
	repeated := func(n int, component string) string { return strings.Repeat(component+",", n-1) + component }
	for _, refused := range []struct {
		name, contents, naming string
	}{
		{"a file that is not JSON", "not json", "JSON object"},
		{"a JSON array", "[]", "JSON object"},
		{"JSON null", "null", "JSON object"},
		{"two objects", "{} {}", "JSON object"},
		{"a vector that is a string", `{"` + text + `": "0.6, 0.8"}`, "JSON object"},
		{"a vector holding a string", vectorOf(`"0.6"`), "JSON object"},
		{"a vector of three numbers", vectorOf("0.6, 0.8, 0"), "3 numbers"},
		{"a vector one wider than Dimension", vectorOf(repeated(Dimension+1, "0.01")), "1537 numbers"},
		{"an empty vector", vectorOf(""), "0 numbers"},
		{"a vector with a component past float32's range", vectorOf("1e39," + repeated(Dimension-1, "0")), "finite"},
		{"a vector of zeros", vectorOf(repeated(Dimension, "0")), "zero"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			path := writeVectorFile(t, refused.contents)
			file, err := NewFile(path)
			if err == nil {
				t.Fatalf("NewFile accepted %s", refused.name)
			}
			if file != nil {
				t.Errorf("NewFile refused and still answered a client")
			}
			if message := err.Error(); !strings.Contains(message, path) || !strings.Contains(message, refused.naming) {
				t.Errorf("NewFile: %q, want a refusal naming %s and %q", message, path, refused.naming)
			}
			for _, content := range []string{text, "1e39", "1e+39"} {
				if strings.Contains(err.Error(), content) {
					t.Errorf("NewFile: %q, which carries the file's %q", err.Error(), content)
				}
			}
		})
	}
	missing := filepath.Join(t.TempDir(), "missing.json")
	if _, err := NewFile(missing); err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("NewFile(a file that is not there) = %v, want a refusal naming %s", err, missing)
	}
}
