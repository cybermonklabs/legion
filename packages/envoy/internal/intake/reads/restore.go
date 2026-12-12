package reads

import (
	"context"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
)

// Restore clears the stop of head's record that carriage read before the caller's whole read of
// head (cistore.Writer.CarriesHead), in that same stream, once head is its pull request's head
// again (R10 rule 4): it reads the pull request afresh, by its own number, through the reads'
// caller, and only where that read shows it open at head's commit clears exactly that stop with one
// cistore.Writer.ClearVerifyStop, pinned to the stop's revision, generation and three fields and to
// the stream, with no claim or settlement since. It never clears a newer stop than the one taken.
// Each clear logs one RestoredLine. It answers refused for a clear the record's guard or a changed
// stream refused, which the caller reads again at its next pass; an inconclusive or obsolete read
// and a clear that failed with any other write error answer false, and the caller keeps the
// ordinary wait of an unrecorded head. A limit or the caller's end answers its error, and no clear.
// No clear answers a verify request: the listener claims, asks and is answered again.
func (r *Reads) Restore(ctx context.Context, writer Writer, head contracts.CIHead, carriage cistore.Carriage) (refused bool, err error) {
	client, _, err := r.config.GitHub.Client(head.Owner, head.Repo)
	if err != nil {
		return false, err
	}
	evidence, held, err := r.readPull(ctx, client, head)
	if held != nil {
		return false, held
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	lineFields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA,
		"generation", carriage.Stop.Generation, "stream", carriage.Stream}
	if err != nil {
		r.config.Logger.Warn("intake reads kept a verify stop: its pull request's read was inconclusive",
			append(append(lineFields, evidence.fields()...), "error", err.Error())...)
		return false, nil
	}
	if evidence.state != "open" || evidence.sha != head.SHA {
		return false, nil
	}
	cleared, err := writer.ClearVerifyStop(ctx, head, carriage.Stop, carriage.Stream)
	if err != nil {
		r.config.Logger.Warn("intake reads did not restore a stopped head", append(lineFields, "error", err.Error())...)
		return cistore.IsStreamChanged(err), nil
	}
	if cleared {
		r.config.Logger.Info(RestoredLine, append(lineFields, evidence.fields()...)...)
	}
	return !cleared, nil
}
