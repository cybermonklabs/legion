package recordfixture_test

import (
	"testing"

	"github.com/sjawhar/legion/tools/recordfixture/embedding"
)

func TestEmbeddedByAUser(t *testing.T) {
	if text, reached := embedding.Embedded(); text != "beside its user\n" || reached != 1 {
		t.Fatalf("Embedded() = %q, %d, want the text of embedding/embedded.txt and 1", text, reached)
	}
}
