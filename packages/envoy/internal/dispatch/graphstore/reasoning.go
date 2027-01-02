package graphstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	KindInteraction = "interaction"
	KindLens        = "lens"
	KindLensKind    = "lens_kind"
	KindConstraint  = "constraint"
	KindRisk        = "risk"
	KindLensBlock   = "lens_block"
)

const (
	TupleChangedByRun  = "changed_by_run"
	TupleHasKind       = "has_kind"
	TupleTriggeredBy   = "triggered_by"
	TupleConstrainedBy = "constrained_by"
	TuplePreventedBy   = "prevented_by"
)

const LensKindPreMortem = "pre-mortem"

const (
	AttributeVerdict      = "verdict"
	AttributeHeading      = "heading"
	AttributeEarlyWarning = "early_warning"
	AttributePrevention   = "prevention"
	AttributeText         = "text"
)

const (
	blockKind            = "block"
	blockTypeRequirement = "requirement"
	BlockTypeCheck       = "check"
)

func AddressKind(kind, id string) string {
	if kind != blockKind {
		return kind
	}
	if _, _, finding := ParseFindingID(id); finding {
		return KindLensBlock
	}
	return kind
}

func AddressKindSQL(kindExpr, idExpr string) string {
	return `(case when ` + kindExpr + ` = '` + blockKind + `' and ` + FindingIDSQL(idExpr) + ` then '` +
		KindLensBlock + `' else ` + kindExpr + ` end)`
}

// partKinds is, for each item whose parts text_links calls blocks, the kind that the old tables of links and the facts
// have for such a part. Its address begins with the item's kind.
var partKinds = [][2]string{{KindLens, KindLensBlock}, {KindAsk, KindAsk + "_" + blockKind}, {KindComment, KindComment + "_" + blockKind}}

// FactKindSQL is the kind that the old tables of links and the facts have for a target that text_links holds with the
// kind kindExpr and the id idExpr. It is the inverse of StoredLinkKindSQL.
func FactKindSQL(kindExpr, idExpr string) string {
	parts := ""
	for _, part := range partKinds {
		parts += ` when ` + idExpr + ` like '` + part[0] + `/%' then '` + part[1] + `'`
	}
	return `(case when ` + kindExpr + ` <> '` + blockKind + `' then ` + kindExpr + parts + ` else ` + kindExpr + ` end)`
}

// StoredLinkKind is the kind that text_links and the answers of the API have for a node whose kind in the facts is
// kind.
func StoredLinkKind(kind string) string {
	for _, part := range partKinds {
		if kind == part[1] {
			return blockKind
		}
	}
	return kind
}

// StoredLinkKindSQL is StoredLinkKind over the kind kindExpr of a row.
func StoredLinkKindSQL(kindExpr string) string {
	return `(case when ` + kindExpr + ` in ('` + strings.Join(PartFactKinds(), `', '`) + `') then '` + blockKind + `' else ` + kindExpr + ` end)`
}

// PartFactKinds are the kinds that the facts have for a node whose kind is a block in text_links.
func PartFactKinds() []string {
	kinds := make([]string, len(partKinds))
	for index, part := range partKinds {
		kinds[index] = part[1]
	}
	return kinds
}

func FindingID(lens, blockID string) string { return KindLens + "/" + lens + "#" + blockID }

func ParseFindingID(id string) (lens, blockID string, ok bool) {
	named, ok := strings.CutPrefix(id, KindLens+"/")
	if !ok {
		return "", "", false
	}
	lens, blockID, _ = strings.Cut(named, "#")
	return lens, blockID, true
}

func FindingIDSQL(idExpr string) string {
	return `(` + idExpr + ` like '` + KindLens + `/%')`
}

type pointerEnd struct{ kind, blockType string }

func (e pointerEnd) word() string {
	if e.blockType != "" {
		return e.blockType + " block"
	}
	return e.kind
}

type pointerRule struct {
	link       LinkKind
	from, to   []pointerEnd
	placement  bool
	earlier    bool
	single     bool
	underKind  string
	ownProject bool
	unretired  bool
}

var pointerRules = [...]pointerRule{
	{link: LinkHasKind, from: []pointerEnd{{kind: KindLens}}, to: []pointerEnd{{kind: KindLensKind}}, single: true},
	{link: LinkTriggeredBy, from: []pointerEnd{{kind: KindLens}}, to: []pointerEnd{{kind: KindLens}}, earlier: true},
	{link: LinkConstrainedBy,
		from: []pointerEnd{{kind: blockKind, blockType: blockTypeRequirement}, {kind: KindLensKind}},
		to:   []pointerEnd{{kind: KindConstraint}}},
	{link: LinkPreventedBy, from: []pointerEnd{{kind: KindRisk}}, to: []pointerEnd{{kind: blockKind, blockType: BlockTypeCheck}},
		ownProject: true, unretired: true},
	{link: LinkPartOf, from: []pointerEnd{{kind: KindRisk}}, to: []pointerEnd{{kind: KindLens}},
		placement: true, underKind: LensKindPreMortem},
}

func PointerKinds() []string {
	kinds := make([]string, 0, len(pointerRules))
	for _, rule := range pointerRules {
		if !rule.placement {
			kinds = append(kinds, rule.link.String())
		}
	}
	return kinds
}

func InvokedSeqSQL(idExpr string) string {
	return `(select min(invoked.seq) from graph_tuples invoked
		where invoked.from_kind = '` + KindLens + `' and invoked.from_id = ` + idExpr + `
			and invoked.kind = '` + TuplePartOf + `' and invoked.to_kind <> '` + KindValue + `')`
}

func pointerRuleOf(kind, fromKind string) *pointerRule {
	for index := range pointerRules {
		rule := &pointerRules[index]
		if rule.link.String() != kind {
			continue
		}
		if !rule.placement || slices.ContainsFunc(rule.from, func(end pointerEnd) bool { return end.kind == fromKind }) {
			return rule
		}
	}
	return nil
}

func (r *pointerRule) allowed() string {
	if r.underKind != "" {
		return fmt.Sprintf("%s belongs under %s of kind %s", namedEnds(r.from), namedEnds(r.to), r.underKind)
	}
	far := namedEnds(r.to)
	if r.earlier {
		far = WithArticle(r.to[0].word()) + " invoked before it"
	}
	return fmt.Sprintf("%s points from %s at %s", r.link.String(), namedEnds(r.from), far)
}

func namedEnds(ends []pointerEnd) string {
	words := make([]string, len(ends))
	for index, end := range ends {
		words[index] = WithArticle(end.word())
	}
	return strings.Join(words, " or ")
}

func WithArticle(word string) string {
	if word != "" && strings.ContainsRune("aeiou", rune(word[0])) {
		return "an " + word
	}
	return "a " + word
}

var ErrInvalidPointer = errors.New("a pointer tuple is at a node its type rule does not allow")

type InvalidPointerError struct {
	Kind, From, To, Rule string
	Retracted            bool
	keyed                []keyedEnd
}

type keyedEnd struct {
	kind, id      string
	far           bool
	before, after string
}

func (end keyedEnd) named(name string) string { return end.before + name + end.after }

func (e *InvalidPointerError) Error() string {
	if e.Retracted {
		return fmt.Sprintf("the %s tuple from %s is retracted with none asserted in its place, which breaks its type rule: %s",
			e.Kind, e.From, e.Rule)
	}
	return fmt.Sprintf("the %s tuple from %s at %s breaks its type rule: %s", e.Kind, e.From, e.To, e.Rule)
}

func (e *InvalidPointerError) Unwrap() error { return ErrInvalidPointer }

func (e *InvalidPointerError) NamedAt(kind, id, address string) (refusal *InvalidPointerError, named bool) {
	if address == "" {
		return nil, false
	}
	at := *e
	for _, end := range e.keyed {
		if end.kind != kind || end.id != id {
			continue
		}
		if end.far {
			at.To = end.named(address)
		} else {
			at.From = end.named(address)
		}
		named = true
	}
	if !named {
		return nil, false
	}
	return &at, true
}

var ErrPointerAlreadyAsserted = errors.New("the node holds that pointer already, and its type rule keeps it")

type PointerAlreadyAssertedError struct{ Reason string }

func (e *PointerAlreadyAssertedError) Error() string { return e.Reason }

func (e *PointerAlreadyAssertedError) Unwrap() error { return ErrPointerAlreadyAsserted }

var (
	ErrLensKindAsserted = &PointerAlreadyAssertedError{Reason: "this lens holds a has_kind tuple already, and a lens " +
		"holds exactly one kind: retarget that tuple rather than assert a second"}
	ErrLensKindKept = &PointerAlreadyAssertedError{Reason: "a lens of kind pre-mortem keeps that kind: its has_kind " +
		"tuple is never retargeted away from pre-mortem"}
)

var ErrPointerNotHeld = errors.New("the node holds no such pointer to retarget")

var errPointerInArms = errors.New("a pointer tuple, a part_of at a kind that takes a node reserved for its author, " +
	"and a lens's part_of are checked against their rule in the write's own transaction, by the store's Write or Caused, " +
	"and never in the arms of a caller's statement")

func refusePointersInArms(tuples []Tuple, claims []Claim) error {
	for index := range tuples {
		if tuple := &tuples[index]; readInWritePhase(tuple.Name(), tuple.FromKind, tuple.ToKind, tuple.ToID) {
			return fmt.Errorf("%w: %s out of %s", errPointerInArms, tuple.Name(), tuple.FromKind)
		}
	}
	for index := range claims {
		if claim := &claims[index]; readInWritePhase(claim.Kind.String(), claim.FromKind, claim.ToKind, claim.ToID) {
			return fmt.Errorf("%w: %s out of %s", errPointerInArms, claim.Kind.String(), claim.FromKind)
		}
	}
	return nil
}

var ErrVisibilityWiderThanParent = errors.New("a node every reader may see never stands under or on a node reserved for its author")

type VisibilityWiderThanParentError struct {
	ChildKind, ChildID, ParentKind, ParentID string
}

func (e *VisibilityWiderThanParentError) Error() string {
	return e.Named("the "+e.ChildKind+" "+e.ChildID, "the "+e.ParentKind+" "+e.ParentID)
}

func (e *VisibilityWiderThanParentError) Unwrap() error { return ErrVisibilityWiderThanParent }

func (e *VisibilityWiderThanParentError) Named(child, parent string) string {
	return child + " is visible to every reader of its project and cannot stand under or on " + parent +
		", which is reserved for its author: write it with visibility author, or with none, which takes its parent's"
}

func placesUnderAuthorOnly(kind, toKind, toID string) bool {
	if kind != TuplePartOf {
		return false
	}
	_, admitted := authorOnlyKinds[AddressKind(toKind, toID)]
	return admitted
}

func Retarget(ctx context.Context, tx pgx.Tx, pointer Tuple, toKind, toID string) error {
	moved, err := planRetarget(ctx, tx, pointer, toKind, toID)
	if err != nil || len(moved) == 0 {
		return err
	}
	return Write(ctx, tx, nil, moved)
}

func planRetarget(ctx context.Context, tx pgx.Tx, pointer Tuple, toKind, toID string) ([]Tuple, error) {
	if pointer.Name() == TuplePartOf {
		return nil, errors.New("a part_of tuple is the node's place, which its parent route moves: it is never retargeted")
	}
	if err := store.ExecLockWait(ctx, tx, NodeRowLockSQL, pointer.FromKind, pointer.FromID); err != nil {
		return nil, fmt.Errorf("lock the node whose %s tuple moves: %w", pointer.Name(), err)
	}
	held, err := CurrentOut(ctx, tx, pointer.FromKind, pointer.FromID, []string{pointer.Name()})
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(held, func(tuple Tuple) bool { return tuple.ToKind == pointer.ToKind && tuple.ToID == pointer.ToID }) {
		return nil, ErrPointerNotHeld
	}
	if pointer.ToKind == toKind && pointer.ToID == toID {
		return nil, nil
	}
	retraction := pointer
	retraction.Seq, retraction.LegacySourceSeq, retraction.Asserted = 0, nil, false
	assertion := retraction
	assertion.ToKind, assertion.ToID, assertion.Asserted = toKind, toID, true
	return []Tuple{retraction, assertion}, nil
}
