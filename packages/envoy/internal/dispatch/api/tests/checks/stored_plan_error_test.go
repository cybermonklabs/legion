//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type unansweredReads struct{ core.QueryerForTest }

type unansweredRow struct{}

func (unansweredRow) Scan(...any) error { return errors.New("the connection is gone") }

func (unansweredReads) QueryRow(context.Context, string, ...any) pgx.Row { return unansweredRow{} }

// TestAStoredPlansErrorIsWholeForAWorkerAlone: a request whose caller's projects nobody has read, and
// cannot read now, is no worker. It gets the class of the cause, and no way to the cause itself.
func TestAStoredPlansErrorIsWholeForAWorkerAlone(t *testing.T) {
	t.Parallel()
	request := core.WithRequestViewerForTest(t.Context(), model.Actor{Kind: "user", ID: "alice"})
	outside := &docs.OutsideSchemaError{Cause: fmt.Errorf("the document's own words: %w", pmdoc.ErrBlockPointer)}
	cause := fmt.Errorf("read the plan: %w", &refs.UnreadableVersionError{ArtifactID: "a2c1", Version: 4, Cause: outside})
	if got := checkkit.StoredPlanErrorToldForTest(t.Context(), unansweredReads{}, "HIDE-1", 4, cause); got != cause {
		t.Errorf("a worker gets %v, want the error as it is", got)
	}
	got := checkkit.StoredPlanErrorToldForTest(request, unansweredReads{}, "HIDE-1", 4, cause)
	if want := "A stored plan could not be read."; got.Error() != want {
		t.Errorf("a request gets %q, want %q", got, want)
	}
	if !errors.Is(got, pmdoc.ErrBlockPointer) {
		t.Errorf("the error of a request is no longer of the class of its cause: %v", got)
	}
	if fault, ok := errors.AsType[*docs.OutsideSchemaError](got); ok {
		t.Errorf("the error of a request leads to the parser's: %v", fault)
	}
	if fault, ok := errors.AsType[*refs.UnreadableVersionError](got); ok {
		t.Errorf("the error of a request leads to the version's: %v", fault)
	}
	refused := fmt.Errorf("read the plan: %w", &pgconn.PgError{Code: pgerrcode.SerializationFailure})
	if got := checkkit.StoredPlanErrorToldForTest(request, unansweredReads{}, "HIDE-1", 4, refused); got != refused {
		t.Errorf("a statement that the database refused is told as %v, want the error as it is, so that the write is taken up again", got)
	}
	unconnected := fmt.Errorf("read the plan: %w", connwait.Refuse(request))
	if got := checkkit.StoredPlanErrorToldForTest(request, unansweredReads{}, "HIDE-1", 4, unconnected); got != unconnected {
		t.Errorf("a refused wait for a connection is told as %v, want the error as it is, so that the request is told to try again", got)
	}
}
