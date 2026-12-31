package graphstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const (
	AttributeWords       = "words"
	AttributeStandard    = "standard"
	AttributeReference   = "reference"
	AttributeMeasurement = "measurement"
	AttributeValue       = "value"
	AttributeTakenWhere  = "taken_where"
)

type LensKind struct {
	ID, Words, Source, Reference string
}

var lensKindWriter = model.Actor{Kind: "system", ID: "lens-kind-add"}

var ErrLensKindHeld = errors.New("the catalogue holds that lens kind already")

type LensKindHeldError struct{ ID string }

func (e *LensKindHeldError) Error() string {
	return fmt.Sprintf("the catalogue holds the lens kind %s already (dispatch://%s/%s), so nothing was added", e.ID, KindLensKind, e.ID)
}

func (e *LensKindHeldError) Unwrap() error { return ErrLensKindHeld }

var ErrLensKindMalformed = errors.New("the lens kind is not one the catalogue can hold")

func AddLensKind(ctx context.Context, tx pgx.Tx, kind LensKind, at time.Time) (string, error) {
	if err := checkLensKind(kind); err != nil {
		return "", err
	}
	if err := lockLensKind(ctx, tx, kind.ID); err != nil {
		return "", err
	}
	if _, held, err := ReadNode[LensKindAttributes](ctx, tx, KindLensKind, kind.ID); err != nil {
		return "", fmt.Errorf("read whether the catalogue holds lens kind %s: %w", kind.ID, err)
	} else if held {
		return "", &LensKindHeldError{ID: kind.ID}
	}
	source := uuid.NewString()
	constraint := Node{
		Kind: KindConstraint, ID: source, Supertag: KindConstraint,
		Visibility: VisibilityProject, State: StateLive,
		Attributes: ConstraintAttributes{Standard: kind.Source, Reference: kind.Reference},
		MadeAt:     at, MadeBy: lensKindWriter, SourceEvent: NoEvent,
	}
	lensKind := Node{
		Kind: KindLensKind, ID: kind.ID, Supertag: KindLensKind,
		Visibility: VisibilityProject, State: StateLive,
		Attributes: LensKindAttributes{Words: kind.Words},
		MadeAt:     at, MadeBy: lensKindWriter, SourceEvent: NoEvent,
	}
	var tuples []Tuple
	for _, node := range [...]Node{constraint, lensKind} {
		stated, err := AttributeTuples(node)
		if err != nil {
			return "", err
		}
		tuples = append(tuples, stated...)
	}
	tuples = append(tuples, Tuple{
		FromKind: KindLensKind, FromID: kind.ID, Kind: TupleConstrainedBy, ToKind: KindConstraint, ToID: source,
		At: at, Who: lensKindWriter, SourceEvent: NoEvent, Asserted: true,
	})
	if err := Write(ctx, tx, []Node{constraint, lensKind}, tuples); err != nil {
		return "", err
	}
	return source, nil
}

func lockLensKind(ctx context.Context, tx pgx.Tx, id string) error {
	if _, err := advisorystore.LockLensKind(id).Exec(ctx, tx); err != nil {
		return fmt.Errorf("take the lock of lens kind %s: %w", id, err)
	}
	return nil
}

func checkLensKind(kind LensKind) error {
	var problems []string
	if ref, ok := text.ParseRef("dispatch://"+KindLensKind+"/"+kind.ID, text.Origins{}); !ok || ref.Kind != KindLensKind || ref.ID != kind.ID {
		problems = append(problems, fmt.Sprintf("the id %q is no lens kind's address: it is a lowercase slug, "+
			"letters and digits in words joined by single hyphens, as dispatch://lens_kind/<id> spells it", kind.ID))
	}
	for _, part := range []struct{ named, value string }{
		{"the words are", kind.Words}, {"the source is", kind.Source}, {"the reference is", kind.Reference},
	} {
		if strings.TrimSpace(part.value) == "" {
			problems = append(problems, part.named+" empty")
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrLensKindMalformed, strings.Join(problems, "; "))
	}
	return nil
}
