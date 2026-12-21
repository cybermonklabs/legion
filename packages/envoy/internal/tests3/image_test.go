package tests3

import (
	"strings"
	"testing"
)

// A container start takes Image, or a loaded tag of it, and refuses a tag of another image, naming
// the start of Image's digest.
func TestImageForTakesImageOrATagOfIt(t *testing.T) {
	if image, err := imageFor(""); err != nil || image != Image {
		t.Errorf("imageFor(\"\") = %q, %v; want Image, %s", image, err, Image)
	}
	digest := Image[strings.LastIndex(Image, ":")+1:][:8]
	if image, err := imageFor("seaweedfs-3.97-" + digest); err != nil || image != "seaweedfs-3.97-"+digest {
		t.Errorf("imageFor of a tag ending in %s = %q, %v; want the tag", digest, image, err)
	}
	if _, err := imageFor("seaweedfs-3.97-00000000"); err == nil || !strings.Contains(err.Error(), digest) {
		t.Errorf("imageFor of a tag of another image answered %v; want a refusal naming %s", err, digest)
	}
}
