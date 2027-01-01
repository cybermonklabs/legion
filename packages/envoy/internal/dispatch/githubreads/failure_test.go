package githubreads

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

// TestAFailureTellsItsKindAndTheLogItsWords: an attempt fails with words that name an issue of a private
// project, once for each kind and once with a kind that the error does not tell. The sentence for
// everyone holds none of the words, has a text of its own for each kind and fits its column. The log's
// line holds the read, the kind and the words. A held try passes the same on.
func TestAFailureTellsItsKindAndTheLogItsWords(t *testing.T) {
	const words = "read the Legion state of VAULT-1"
	_, unreached := pgconn.Connect(t.Context(), "postgres://127.0.0.1:1/none?connect_timeout=5")
	if unreached == nil {
		t.Fatal("a database answers on port 1")
	}
	if err := OfKind(Refused, errors.Join()); err != nil {
		t.Fatalf("no error is a failure of a kind: %T", err)
	}
	sentences := map[string]Kind{}
	for _, failed := range []struct {
		err  error
		kind Kind
	}{
		{errors.New(words), ""},
		{OfKind(NotFound, errors.New(words)), NotFound},
		{fmt.Errorf("%s: %w", words, OfKind(Refused, errors.New("status 403"))), Refused},
		{errors.Join(errors.New(words), OfKind(RateLimited, errors.New("status 429"))), RateLimited},
		{OfKind(NoAnswer, fmt.Errorf("%s: %w", words, &pgconn.PgError{Code: pgerrcode.QueryCanceled})), NoAnswer},
		{fmt.Errorf("%s: %w", words, &pgconn.PgError{Code: pgerrcode.QueryCanceled}), Database},
		{fmt.Errorf("%s: %w", words, unreached), Database},
	} {
		for _, hold := range []bool{false, true} {
			ctx, attempt := Begin(context.Background(), DeliveryReconcile)
			NoteSent(ctx)
			if hold {
				try, held := Hold(ctx)
				NoteFailure(try, failed.err)
				held.Keep()
			} else {
				NoteFailure(ctx, failed.err)
			}
			logs := &logtest.Recorder{}
			var met Failure
			Finish(context.Background(), attempt, func(_ context.Context, _ Read, _ bool, failure Failure) error {
				met = failure
				return nil
			}, slog.New(logs))
			if met.Kind != failed.kind || !strings.Contains(met.Cause, words) {
				t.Errorf("%v, held %t, is recorded as %+v, want the kind %q", failed.err, hold, met, failed.kind)
			}
			said := met.Public()
			if said == "" || strings.Contains(said, "VAULT") || len(said) > CauseLimit || PublicCause(said) != said {
				t.Errorf("%v is told to everyone as %q", failed.err, said)
			}
			if kind, taken := sentences[said]; taken && kind != failed.kind {
				t.Errorf("the kinds %q and %q are told in the same sentence: %s", kind, failed.kind, said)
			}
			sentences[said] = failed.kind
			records := logs.Records()
			if len(records) != 1 || records[0].Message != failedLine {
				t.Fatalf("%v logged %v, want the one line of a failed read", failed.err, records)
			}
			attributes := map[string]string{}
			records[0].Attrs(func(attribute slog.Attr) bool {
				attributes[attribute.Key] = attribute.Value.String()
				return true
			})
			if attributes["read"] != string(DeliveryReconcile) || attributes["kind"] != string(failed.kind) || attributes["cause"] != met.Cause {
				t.Errorf("the log's line of %v holds %v", failed.err, attributes)
			}
		}
	}
	if len(sentences) != len(publicCauses) {
		t.Errorf("the cases reach %d of %d sentences", len(sentences), len(publicCauses))
	}
	if said := PublicCause(words); said != "The read failed." {
		t.Errorf("the stored words of a server of an earlier release are told to everyone as %q", said)
	}
}
