package recordfixture_test

import (
	_ "embed"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/recordfixture/embedding"
)

//go:embed embedded.txt
var embedded string

//go:embed fixture.go
var source string

func TestEmbeddedByAUser(t *testing.T) {
	if text, reached := embedding.Embedded(); text != "beside its user\n" || reached != 1 {
		t.Fatalf("Embedded() = %q, %d, want the text of embedding/embedded.txt and 1", text, reached)
	}
}

func TestEmbeddedByTheTestItself(t *testing.T) {
	if embedded != "embedded\n" {
		t.Fatalf("the test embeds %q, want the text of embedded.txt", embedded)
	}
	if !strings.Contains(source, "\nfunc Reached() int { return 1 }\n") {
		t.Fatalf("the test embeds a fixture.go that is not the one in the tree:\n%s", source)
	}
}
