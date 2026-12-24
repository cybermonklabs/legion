package graphstore

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func ProvesAuthor(actor model.Actor) bool {
	_, proved := provedAuthor(actor)
	return proved
}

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

var ErrAuthorNamesNobody = errors.New(
	"this credential names nobody, so a node reserved for its author would be nobody's to read: " +
		"every holder of the deployment's shared bearer presents the same value, and two such " +
		"credentials compare as one credential, so write it project-visible or write it under a " +
		"credential that names a session, a person or a workload")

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

func ActingCredential(actor model.Actor) any {
	proved, ok := provedAuthor(actor)
	if !ok {
		return nil
	}
	encoded, err := json.Marshal(authorCredential{
		Kind: actor.Kind, ID: actor.ID, Owner: actor.Owner, Service: actor.Service, Author: proved,
		PersonScope: actor.Credential.Holds(model.ScopePerson),
	})
	if err != nil {
		return nil
	}
	return encoded
}

func AuthorKeySQL(column string) string { return authorSQL(column) }

func BoundAuthorKeySQL(param string) string {
	bound := `(` + param + `::jsonb -> 'author')`
	return authorKeySQL(bound+`->>'kind'`, bound+`->>'id'`)
}

func CredentialKeySQL(column string) string {
	return `case when (` + namesCredentialSQL(column) + `) then ` + authorNameSQL(column) + ` end`
}

func BoundCredentialKeySQL(param string) string { return actingCredentialSQL(param) }

func AuthorIsSQL(column, param string) string {
	return `coalesce(` + AuthorKeySQL(column) + ` = ` + BoundAuthorKeySQL(param) + `, false)`
}

func AuthorCredentialIsSQL(column, param string) string {
	return `coalesce((` + namesCredentialSQL(column) + `) and ` + authorNameSQL(column) + ` = ` + actingCredentialSQL(param) + `, false)`
}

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

var ErrVisibilityNotAdmitted = errors.New("a node of this kind is never reserved for its author")

type VisibilityNotAdmittedError struct{ Kind string }

func (e *VisibilityNotAdmittedError) Error() string {
	return fmt.Sprintf("the node kind %s takes no node reserved for its author, because not every read of %s binds "+
		"the visibility predicate: write it project-visible", e.Kind, WithArticle(e.Kind))
}

func (e *VisibilityNotAdmittedError) Unwrap() error { return ErrVisibilityNotAdmitted }

var authorOnlyKinds = map[string]struct{}{}

func AdmitAuthorOnly(kinds ...string) {
	for _, kind := range kinds {
		if _, admitted := authorOnlyKinds[kind]; admitted {
			panic("graphstore: the node kind " + kind + " is admitted as one that takes a node reserved for its author twice: " +
				"the read registry's flag is the one place that admits it")
		}
		authorOnlyKinds[kind] = struct{}{}
	}
}

func AuthorOnlyKinds() []string {
	return slices.Sorted(maps.Keys(authorOnlyKinds))
}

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
