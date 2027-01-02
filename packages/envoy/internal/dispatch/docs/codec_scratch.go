package docs

import (
	"context"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/doctext/doctexttest"
)

func scratchCodec(given doctext.Codec) doctext.Codec {
	if os.Getenv("DOCS_AS_EDITOR") == "" {
		return given
	}
	return doctexttest.Codec{WriterNumber: doctext.EditorWriter, EditFunc: func(context.Context, []byte) ([]byte, error) {
		return []byte(`{"paragraphs": [null]}`), nil
	}}
}
