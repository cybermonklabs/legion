package testpg

import (
	"strings"
	"testing"
)

// A start takes Image, or a loaded tag of it, and refuses a tag of another image, naming the start
// of Image's digest.
func TestImageForTakesImageOrATagOfIt(t *testing.T) {
	if image, err := ImageFor(""); err != nil || image != Image {
		t.Errorf("ImageFor(\"\") = %q, %v; want Image, %s", image, err, Image)
	}
	digest := Image[strings.LastIndex(Image, ":")+1:][:8]
	if image, err := ImageFor("pgvector-textsearch-" + digest); err != nil || image != "pgvector-textsearch-"+digest {
		t.Errorf("ImageFor of a tag ending in %s = %q, %v; want the tag", digest, image, err)
	}
	if _, err := ImageFor("pgvector-textsearch-00000000"); err == nil || !strings.Contains(err.Error(), digest) {
		t.Errorf("ImageFor of a tag of another image answered %v; want a refusal naming %s", err, digest)
	}
}
