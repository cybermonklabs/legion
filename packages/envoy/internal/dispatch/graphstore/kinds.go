package graphstore

import "fmt"

// LinkKind is the kind of a link of the graph. A new kind is a new declaration of this file: no
// other package can make one.
type LinkKind struct {
	name          string
	withdrawnOnly bool
}

// String is the text that the link's row holds as its kind.
func (k LinkKind) String() string { return k.name }

// NodeType is the kind of a node with its type, which the store calls its supertag. A new one is a
// new declaration of this file: no other package can make one.
type NodeType struct{ kind, supertag string }

// Kind is the text that the node's row holds as its kind.
func (t NodeType) Kind() string { return t.kind }

// Supertag is the text that the node's row holds as its type.
func (t NodeType) Supertag() string { return t.supertag }

const (
	TupleFromAsk = "from_ask"
	// TupleInDocument carries a block's membership of its document, dated its document_blocks row's own
	// created_at. The server reads the membership elsewhere: `graph_edges` and the backlink count take it from that
	// row, and the other reads from the block's address, so a block without this tuple answers as a block with it.
	// `census --store` reads the tuple: a block that stores its first live state and no join has lost the join.
	// Beside it TuplePartOf carries the block of the same document that holds this one, which
	// document_blocks's parent_block_id projects and which is the document's own artifact address for a block no
	// block holds.
	TupleInDocument = "in_document"
	TupleKeptBy     = "kept_by"
	TupleShaped     = "shaped"
)

var (
	declaredLinks = map[string]LinkKind{}
	declaredTypes = map[NodeType]bool{}
)

// The links that the graph holds. The fields of the block schema that make links are among them: those
// that name blocks (pmdoc.LinkKinds), and those of a decision that name an ask or a person
// (refs.TieFields).
var (
	LinkAdvances      = declareLink("advances")
	LinkAliasOf       = declareLink(TupleAliasOf)
	LinkAnchoredTo    = declareLink(TupleAnchoredTo)
	LinkAnsweredBy    = declareLink(TupleAnsweredBy)
	LinkAttests       = declareLink("attests")
	LinkAuthoredBy    = declareLink(TupleAuthoredBy)
	LinkChangedByRun  = declareLink(TupleChangedByRun)
	LinkConstrainedBy = declareLink(TupleConstrainedBy)
	LinkCopiedFrom    = declareLink(TupleCopiedFrom)
	LinkDecidedBy     = declareLink(TupleDecidedBy)
	LinkDeliveredTo   = declareLink(TupleDeliveredTo)
	LinkFollowedBy    = declareLink(TupleFollowedBy)
	LinkFromAsk       = declareLink(TupleFromAsk)
	LinkFiledIn       = declareLink(TupleFiledIn)
	LinkHasKind       = declareLink(TupleHasKind)
	LinkHeldBy        = declareLink(TupleHeldBy)
	LinkInDocument    = declareLink(TupleInDocument)
	LinkInformedBy    = declareLink(TupleInformedBy)
	LinkKeptBy        = declareLink(TupleKeptBy)
	LinkMentions      = declareLink("mentions")
	LinkMovedTo       = declareLink(TupleMovedTo)
	LinkNeeds         = declareLink("needs")
	LinkOfIssue       = declareLink(TupleOfIssue)
	LinkOwnedBy       = declareLink(TupleOwnedBy)
	LinkParent        = declareLink("parent")
	LinkPartOf        = declareLink(TuplePartOf)
	LinkPreventedBy   = declareLink(TuplePreventedBy)
	LinkRemovedBy     = declareLink(TupleRemovedBy)
	LinkReports       = declareLink("reports")
	LinkRespondsTo    = declareLink(TupleRespondsTo)
	LinkServes        = declareLink(TupleServes)
	LinkShaped        = declareLink(TupleShaped)
	LinkTriggeredBy   = declareLink(TupleTriggeredBy)
)

// The types of node that the graph holds.
var (
	TypeAsk                    = declareType(KindAsk, SupertagAsk)
	TypeAttestation            = declareType(KindAttestation, KindAttestation)
	TypeAttestationRun         = declareType(KindAttestationRun, KindAttestationRun)
	TypeBlock                  = declareType(blockKind, "block")
	TypeCheck                  = declareType(KindCheck, KindCheck)
	TypeComment                = declareType(KindComment, KindComment)
	TypeConstraint             = declareType(KindConstraint, KindConstraint)
	TypeDecision               = declareType(blockKind, "decision")
	TypeDocument               = declareType(KindArtifact, SupertagDocument)
	TypeFolder                 = declareType(KindFolder, KindFolder)
	TypeInteraction            = declareType(KindInteraction, KindInteraction)
	TypeIssue                  = declareType(KindIssue, SupertagIssue)
	TypeLens                   = declareType(KindLens, KindLens)
	TypeLensKind               = declareType(KindLensKind, KindLensKind)
	TypeMessage                = declareType(KindMessage, SupertagMessage)
	TypeMilestone              = declareType(KindMilestone, KindMilestone)
	TypePage                   = declareType(KindPage, KindPage)
	TypePerson                 = declareType(KindPerson, KindPerson)
	TypePlan                   = declareType(KindPlan, KindPlan)
	TypePriority               = declareType(KindPriority, KindPriority)
	TypePullRequestAttestation = declareType(KindPullRequestAttestation, KindPullRequestAttestation)
	TypeReading                = declareType(blockKind, "reading")
	TypeRequirement            = declareType(KindRequirement, KindRequirement)
	TypeRisk                   = declareType(KindRisk, KindRisk)
	TypeRole                   = declareType(KindRole, KindRole)
	TypeSession                = declareType(KindSession, KindSession)
	TypeStep                   = declareType(KindStep, KindStep)
	TypeSupersession           = declareType(KindSupersession, KindSupersession)
)

func declareLink(name string) LinkKind {
	if _, twice := declaredLinks[name]; twice || name == "" {
		panic(fmt.Sprintf("graphstore declares the link %q twice, or with no name", name))
	}
	link := LinkKind{name: name}
	declaredLinks[name] = link
	return link
}

func declareType(kind, supertag string) NodeType {
	declared := NodeType{kind: kind, supertag: supertag}
	if declaredTypes[declared] || kind == "" || supertag == "" {
		panic(fmt.Sprintf("graphstore declares the node type %q of kind %q twice, or with no name", supertag, kind))
	}
	declaredTypes[declared] = true
	return declared
}

// DeclaredLink finds the declaration of the link that the text of a stored row, of the block schema
// or of a request names.
func DeclaredLink(name string) (LinkKind, bool) {
	link, declared := declaredLinks[name]
	return link, declared
}

// DeclaredType finds the declaration of the node type that a stored row or a request names.
func DeclaredType(kind, supertag string) (NodeType, bool) {
	named := NodeType{kind: kind, supertag: supertag}
	if !declaredTypes[named] {
		return NodeType{}, false
	}
	return named, true
}

func storedType(kind, supertag string) NodeType {
	return NodeType{kind: kind, supertag: supertag}
}

// SchemaLink is the link that a field of the installed block schema makes. The store can hold the
// schema of a newer build, so this build may not declare the field's link, and a document that uses
// the field still has to be saved.
func SchemaLink(field string) LinkKind {
	if link, declared := declaredLinks[field]; declared {
		return link
	}
	return LinkKind{name: field}
}

// WithdrawnLink is the kind of a stored link that a write withdraws. A newer build can have stored
// the link, so this build may not declare its kind. A write that asserts such a link is refused.
func WithdrawnLink(kind string) LinkKind {
	if link, declared := declaredLinks[kind]; declared {
		return link
	}
	return LinkKind{name: kind, withdrawnOnly: true}
}

// Name is the text that the row of the fact holds as its kind: the kind of a link, or the
// attribute of a value.
func (t Tuple) Name() string {
	if t.ToKind == KindValue {
		return t.Attribute
	}
	return t.Kind.name
}

func (t *Tuple) checkName() error {
	switch {
	case !t.Asserted:
		return nil
	case t.ToKind != KindValue:
		return checkLink(t.Kind, t.FromKind, t.FromID, t.ToKind, t.ToID)
	case t.Attribute == "":
		return fmt.Errorf("the value of %s/%s names no attribute", t.FromKind, t.FromID)
	}
	return nil
}

func checkLink(kind LinkKind, fromKind, fromID, toKind, toID string) error {
	if kind == (LinkKind{}) || kind.withdrawnOnly {
		return fmt.Errorf("the link from %s/%s to %s/%s has no declared kind: %q", fromKind, fromID, toKind, toID, kind)
	}
	return nil
}
