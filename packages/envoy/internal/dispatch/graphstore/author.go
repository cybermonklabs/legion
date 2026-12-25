package graphstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// ProvesAuthor reports whether a credential proves an author: the person a cookie, a personal
// token or a session the broker verified for its owner proves, a session the broker proved
// (model.Actor's Proven), or the workload a service-account token proved, a session a pod's body
// named beside it included (provedAuthor). A credential that names none of them - the
// deployment's shared agent bearer, which resolves as {}, and a session id only a request's body
// named, not proven and with no workload - proves nobody: every holder of the bearer presents the
// same value, so model.Actor.SameCredential reports two such credentials as one, any caller can
// name any session id, and a node reserved for the author of such a write would be readable by
// every such caller rather than by its writer.
//
// This is the one rule, and every reader and every writer asks it rather than keeping a copy:
// the going POST, of the asker it records (api.createGoingRequest), the visibility a write may
// ask for (VisibilityFor, and graphstoretest.VisibilityFor, which a test's write is handed this
// answer for) and the SQL every author-private read binds (AuthorIsSQL, which states the same
// test over a stored author). A run's owner is no question of it: the stream and a write made for
// a run hold the run to the credential that asked it, through NamesCredential and
// model.Actor.SameCredential (api's goingRunIsTheCallers).
func ProvesAuthor(actor model.Actor) bool {
	_, proved := provedAuthor(actor)
	return proved
}

// SameAuthor is the one rule stated in Go over two actors, as AuthorIsSQL states it in SQL: true
// when the author writer's record proved (provedAuthor) and the author reader's credential proves
// are one author, and false where either proves none.
func SameAuthor(writer, reader model.Actor) bool {
	written, proved := provedAuthor(writer)
	read, reads := provedAuthor(reader)
	return proved && reads && written == read
}

type author struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

const (
	authorPerson  = "person"
	authorService = "service"
)

func provedAuthor(actor model.Actor) (author, bool) {
	switch {
	case actor.Owner != nil && *actor.Owner != "":
		return author{Kind: authorPerson, ID: model.CanonicalLogin(*actor.Owner)}, true
	case actor.Kind == "user" && actor.ID != "":
		return author{Kind: authorPerson, ID: model.CanonicalLogin(actor.ID)}, true
	case actor.ID != "" && (actor.Kind != "session" || actor.Proven):
		return author{Kind: actor.Kind, ID: actor.ID}, true
	case actor.Service != nil && *actor.Service != "":
		return author{Kind: authorService, ID: *actor.Service}, true
	}
	return author{}, false
}

// ErrAuthorNamesNobody refuses a node reserved for its author written on a credential that
// proves none. It is a sentinel so a route can answer it as a refusal of the caller's rather
// than as a failure of the server's, and its words are the reason itself: they say what is
// wrong with the credential and what would be wrong with the node.
var ErrAuthorNamesNobody = errors.New(
	"this credential names nobody, so a node reserved for its author would be nobody's to read: " +
		"every holder of the deployment's shared bearer presents the same value, and two such " +
		"credentials compare as one credential, so write it project-visible or write it under a " +
		"credential that names a session, a person or a workload")

// VisibilityFor is the visibility a write gets for what it asked for. A write that asks for
// nothing is project-visible, which is what every node Dispatch writes today is; a write that
// asks to reserve a node for its author gets that only on a credential that proves one, and is
// refused with ErrAuthorNamesNobody otherwise. A word that is neither is refused by name with the
// InvalidAttributeValueError every write of this store refuses it with, so a misspelling is a
// failed write rather than a node nobody can read.
func VisibilityFor(requested string, actor model.Actor) (string, error) {
	switch requested {
	case "", VisibilityProject:
		return VisibilityProject, nil
	case VisibilityAuthor:
		if !ProvesAuthor(actor) {
			return "", ErrAuthorNamesNobody
		}
		return VisibilityAuthor, nil
	}
	return "", &InvalidAttributeValueError{Attribute: AttributeVisibility, Value: requested}
}

type authorCredential struct {
	Kind        string  `json:"kind"`
	ID          string  `json:"id"`
	Owner       *string `json:"owner"`
	Service     *string `json:"service"`
	Author      author  `json:"author"`
	PersonScope bool    `json:"person_scope,omitempty"`
}

// ActingCredential is the one value an author-private read binds beside its own arguments: the
// acting credential as AuthorCredentialIsSQL compares it, and beside it the author it proved
// (provedAuthor), as AuthorIsSQL compares that, in ActingCredentialBytes's encoding. A credential
// that proves no author binds nil, which is SQL null, which both comparisons answer false for - so
// a reader the store cannot name reads no author-private node at all, rather than every node
// written on the shared bearer.
// The JSON is a json.RawMessage so an undescribed parameter is encoded as JSON, not bytea.
func ActingCredential(actor model.Actor) any {
	encoded, proved := ActingCredentialBytes(actor)
	if !proved {
		return nil
	}
	return json.RawMessage(encoded)
}

// ActingCredentialBytes is the JSON ActingCredential binds, as bytes, and whether the credential
// proved an author: nil and false for a credential that proves none. AuthorIsSQL and
// AuthorCredentialIsSQL read only these bytes, so two actors that answer the same bytes are
// answered alike by every predicate, and a kept value is keyed by them (api's readerCredential)
// rather than by ActingCredential's interface type.
func ActingCredentialBytes(actor model.Actor) ([]byte, bool) {
	proved, ok := provedAuthor(actor)
	if !ok {
		return nil, false
	}
	encoded, err := json.Marshal(authorCredential{
		Kind: actor.Kind, ID: actor.ID, Owner: actor.Owner, Service: actor.Service, Author: proved,
		PersonScope: actor.Credential.Holds(model.ScopePerson),
	})
	if err != nil {
		return nil, false
	}
	return encoded, true
}

// AuthorKeySQL is the stored side of AuthorIsSQL alone: the author a node's `made_by` column
// records, as the rule compares it, and null for one that names nobody. BoundAuthorKeySQL is the
// bound side, so AuthorIsSQL is true exactly where the two are equal. A count kept for every
// reader stores what a node reserved for its author adds under this key (refs' kept counts).
func AuthorKeySQL(column string) string { return authorSQL(column) }

// BoundAuthorKeySQL is the author the credential bound at param proved, as AuthorIsSQL compares
// it. It is an object of two nulls, never null, for a credential that proves none, which equals
// no stored author.
func BoundAuthorKeySQL(param string) string {
	bound := `(` + param + `::jsonb -> 'author')`
	return authorKeySQL(bound+`->>'kind'`, bound+`->>'id'`)
}

// CredentialKeySQL is the stored side of AuthorCredentialIsSQL alone: the credential a node's
// `made_by` column records, and null where it names none. BoundCredentialKeySQL is the bound
// side, so AuthorCredentialIsSQL is true exactly where the two are equal.
func CredentialKeySQL(column string) string {
	return `case when (` + namesCredentialSQL(column) + `) then ` + authorNameSQL(column) + ` end`
}

// BoundCredentialKeySQL is the credential bound at param as AuthorCredentialIsSQL compares it.
func BoundCredentialKeySQL(param string) string { return actingCredentialSQL(param) }

// AuthorIsSQL is the SQL half of the one rule: true when the author a node's `made_by` column
// records proved somebody, and that somebody is the author bound at param (ActingCredential). It
// states in SQL exactly what provedAuthor states of a credential, so a read and a route cannot
// answer differently. A login is compared in the form user_threads_login gives it on both sides,
// the stored one and the bound one, so one function canonicalizes both.
// Every node kind refs registers uses this rule but an interaction: each kind resolvedKind or
// unresolvedKind registers, and lenses, findings, risks and constraints (spec R19). A background
// turn uses it with a person-scope check in refs; a short-answer interaction compares whole
// credentials.
//
// The whole test is wrapped in coalesce so it is false rather than unknown for an acting
// credential that binds null, and for a stored author that names nobody: a reader that proves no
// author reads no author-private node, and a node no author wrote is nobody's.
func AuthorIsSQL(column, param string) string {
	return `coalesce(` + AuthorKeySQL(column) + ` = ` + BoundAuthorKeySQL(param) + `, false)`
}

// AuthorCredentialIsSQL compares the whole acting credential rather than its proved author.
// Refs uses it for short-answer interactions. The stored author must name a credential
// (namesCredentialSQL) and match the bound one. It states model.Actor.SameCredential in SQL:
// a run is read by the credential that
// asked it and by no other, as the going stream reads it, and a run whose author is nobody - the
// shared bearer's empty author - by nobody. It compares the credential's four fields and nothing
// else: the argument's proved-author and person-scope metadata are removed before comparison,
// since the stored author this compares it with is those four fields alone.
//
// It does not ask the one rule of the stored author, and need not: a run's made_by is the
// credential its POST proved, and the bound credential is nil unless the reader proves an author
// (ActingCredential), so the four-field equality already holds the run to the one credential
// that asked it. Asking the rule instead would hide from its own session a run recorded before
// model.Actor's Proven existed, by a broker session that names no owner and no workload: the rule
// counts such a record as nobody, while the session that asked it, proved by the broker now,
// presents the same four fields.
//
// It is wrapped in coalesce as AuthorIsSQL is, and for the same reason.
func AuthorCredentialIsSQL(column, param string) string {
	return `coalesce((` + namesCredentialSQL(column) + `) and ` + authorNameSQL(column) + ` = ` + actingCredentialSQL(param) + `, false)`
}

// NamesCredential reports whether a recorded actor names a credential at all: an id, an owner or
// a workload. It is the test a run's owner is held to beside model.Actor.SameCredential (api's
// goingRunIsTheCallers), as AuthorCredentialIsSQL holds it in SQL (namesCredentialSQL): the
// shared bearer's empty author names none, so SameCredential's reading of two such authors as one
// credential reaches nobody's run. It is no test of the one rule (ProvesAuthor): a run is read by
// the credential that asked it, whatever that credential's record proves.
func NamesCredential(actor model.Actor) bool {
	return actor.ID != "" || (actor.Owner != nil && *actor.Owner != "") || (actor.Service != nil && *actor.Service != "")
}

func actingCredentialSQL(param string) string {
	return `(` + param + `::jsonb - 'author'::text - 'person_scope'::text)`
}

func namesCredentialSQL(column string) string {
	return `coalesce(` + column + `->>'id', '') <> '' or coalesce(` + column + `->>'owner', '') <> ''` +
		` or coalesce(` + column + `->>'service', '') <> ''`
}

func authorNameSQL(column string) string {
	return `jsonb_build_object(` +
		`'kind', coalesce(` + column + `->>'kind', ''), ` +
		`'id', coalesce(` + column + `->>'id', ''), ` +
		`'owner', ` + column + `->'owner', ` +
		`'service', ` + column + `->'service')`
}

func authorSQL(column string) string {
	return `case
		when coalesce(` + column + `->>'owner', '') <> ''
			then ` + authorKeySQL(`'`+authorPerson+`'`, column+`->>'owner'`) + `
		when ` + column + `->>'kind' = 'user' and coalesce(` + column + `->>'id', '') <> ''
			then ` + authorKeySQL(`'`+authorPerson+`'`, column+`->>'id'`) + `
		when coalesce(` + column + `->>'id', '') <> ''
		     and (coalesce(` + column + `->>'kind', '') <> 'session' or ` + column + `->>'proven' = 'true')
			then ` + authorKeySQL(`coalesce(`+column+`->>'kind', '')`, column+`->>'id'`) + `
		when coalesce(` + column + `->>'service', '') <> ''
			then ` + authorKeySQL(`'`+authorService+`'`, column+`->>'service'`) + `
	end`
}

func authorKeySQL(kind, id string) string {
	return `jsonb_build_object('kind', ` + kind + `, 'id', case when ` + kind + ` = '` + authorPerson +
		`' then user_threads_login(` + id + `) else ` + id + ` end)`
}

// ErrVisibilityNotAdmitted refuses a node reserved for its author whose kind takes no such node.
// A kind takes one only where every read of it binds the visibility predicate, which the read
// registry states of each kind it flags and hands the store at start (AdmitAuthorOnly): a node of
// any other kind reserved for its author would be answered to everybody by whichever read of it
// binds none. It is a sentinel so a route can answer it as a refusal of the caller's, 400
// VISIBILITY_NOT_ADMITTED; what a write is refused with is a VisibilityNotAdmittedError, which
// wraps it and names the kind.
var ErrVisibilityNotAdmitted = errors.New("a node of this kind is never reserved for its author")

// VisibilityNotAdmittedError is ErrVisibilityNotAdmitted for one kind: the kind of the node a
// write reserved for its author, as the graph addresses it (AddressKind).
type VisibilityNotAdmittedError struct{ Kind string }

func (e *VisibilityNotAdmittedError) Error() string {
	return fmt.Sprintf("the node kind %s takes no node reserved for its author, because not every read of %s binds "+
		"the visibility predicate: write it project-visible", e.Kind, WithArticle(e.Kind))
}

func (e *VisibilityNotAdmittedError) Unwrap() error { return ErrVisibilityNotAdmitted }

var authorOnlyKinds = map[string]struct{}{}

// AdmitAuthorOnly is the hand-off of the kinds that may hold a node reserved for its author: the
// read registry's init (refs) hands it, once, every kind its registry flags as one whose every
// read binds the predicate. It runs at init and at no other time. A kind handed twice stops the
// program, naming the kind: each is handed by the one registry entry that flags it, so a second
// hand-off is a second place that thinks it decides the kind, and the two can drift.
func AdmitAuthorOnly(kinds ...string) {
	for _, kind := range kinds {
		if _, admitted := authorOnlyKinds[kind]; admitted {
			panic("graphstore: the node kind " + kind + " is admitted as one that takes a node reserved for its author twice: " +
				"the read registry's flag is the one place that admits it")
		}
		authorOnlyKinds[kind] = struct{}{}
	}
}

// AuthorOnlyKinds is every kind the store takes a node reserved for its author of, sorted.
func AuthorOnlyKinds() []string {
	return slices.Sorted(maps.Keys(authorOnlyKinds))
}

// CheckVisibilityAdmitted is the rule every node write of this store holds a node to before its
// first statement (checkBaseValues): a node of kind and id at visibility author is refused with a
// VisibilityNotAdmittedError naming the kind the graph addresses it by (AddressKind), unless the
// read registry admitted that kind (AdmitAuthorOnly). Any other visibility passes, the values the
// attribute takes being CheckAttributeValue's to hold. A writer that keeps a thing out of the
// store and so reaches no node write - a comment past the address bound (api's commentStored) -
// asks it itself, so the thing is refused as its node would have been.
func CheckVisibilityAdmitted(kind, id, visibility string) error {
	if visibility != VisibilityAuthor {
		return nil
	}
	addressed := AddressKind(kind, id)
	if _, admitted := authorOnlyKinds[addressed]; admitted {
		return nil
	}
	return &VisibilityNotAdmittedError{Kind: addressed}
}
