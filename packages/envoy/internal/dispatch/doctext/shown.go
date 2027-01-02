package doctext

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// WriteShown writes one run for a caller that shows or compares the text and stores none of it. So a
// text that would read back otherwise is an answer too. The error is another refusal of the run, or the
// error of codec where it gives no answer.
func WriteShown(ctx context.Context, codec Codec, run Run) (Writing, error) {
	writings, err := codec.Write(ctx, []Run{run})
	if err != nil {
		return Writing{}, err
	}
	err = writings[0].Refused
	if errors.Is(err, pmdoc.ErrMisreadRendering) || errors.Is(err, pmdoc.ErrRenderingRefused) {
		err = nil
	}
	return writings[0], err
}
