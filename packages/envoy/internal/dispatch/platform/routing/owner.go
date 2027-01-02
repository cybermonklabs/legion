package routing

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// OwnerKeys are the keys of a request that name what an operation works on, where it can be one of
// several kinds of thing. A request names exactly one of them, or none where OrNone allows it, and the
// server refuses every other request before it reads anything. So one key alone is a required one. In is
// where the keys stand: PartQuery, or PartBody for the members of a JSON body. A key that is not listed
// here is an ordinary filter.
type OwnerKeys struct {
	In     RequestPart
	OrNone bool
	Keys   []OwnerKey
}

// OwnerKey is one key of OwnerKeys and what it means. Exactly one of Of and HandlerChecks is stated.
//
// Of is the kind of thing that the key names: an issue, a project, a document, an ask or an agent's
// session. Before the handler runs, the server finds the thing and its project, and refuses a caller who
// may not see it in the words for one that is not there. A session is never refused as missing, since
// Dispatch cannot tell one that never existed from one that has gone. A write refuses a value that no
// session id can be, since no reference could name such an owner.
//
// HandlerChecks is a key whose value the server reads nothing about: the handler judges each row that it
// gives. FullMembersOnly refuses a limited member who sends the key. NoneIsFilter is a query key whose
// value QueryNone is a filter and names no owner.
type OwnerKey struct {
	Name            string
	Of              ProjectPath
	HandlerChecks   bool
	FullMembersOnly bool
	NoneIsFilter    bool
}

// DecidedOwner is what a request works on, as the server decided it before the handler ran: the key
// that named it, its kind, its whole id, and the key of its project, which is empty for a session, for a
// thing of no project and for a key that the handler checks.
type DecidedOwner struct {
	Key     string
	Of      ProjectPath
	ID      string
	Project string
}

// None reports whether the request names no owner, which only an operation with OrNone gets.
func (owner DecidedOwner) None() bool { return owner.Key == "" }

type ownerKey struct{}

// WithOwner is ctx with the owner that the server decided, which the request value holds as its Owner.
func WithOwner(ctx context.Context, owner DecidedOwner) context.Context {
	return context.WithValue(ctx, ownerKey{}, owner)
}

// OwnerIn is the owner that WithOwner put on ctx, and nil where the operation states no owner keys.
func OwnerIn(ctx context.Context) *DecidedOwner {
	owner, decided := ctx.Value(ownerKey{}).(DecidedOwner)
	if !decided {
		return nil
	}
	return &owner
}

// SentOwner is a key of OwnerKeys and the value that a request sent for it.
type SentOwner struct {
	OwnerKey
	Value string
}

// Stated reports whether the operation states owner keys at all.
func (owner OwnerKeys) Stated() bool { return len(owner.Keys) > 0 }

// HoldsRows reports whether a key names a thing that the server holds the caller to before the handler
// runs.
func (owner OwnerKeys) HoldsRows() bool {
	return slices.ContainsFunc(owner.Keys, func(key OwnerKey) bool { return key.Of != ProjectPathNone })
}

func (owner OwnerKeys) names() []string {
	names := make([]string, len(owner.Keys))
	for index, key := range owner.Keys {
		names[index] = key.Name
	}
	return names
}

// Refusal is the refusal of a request that names no owner, or more than one.
func (owner OwnerKeys) Refusal() error {
	if len(owner.Keys) == 1 {
		name := owner.Keys[0].Name
		return apicode.RefuseInput(name, apicode.InvalidInput, "%s is missing: give it in the %s", name, owner.In)
	}
	names := strings.Join(owner.names(), ", ")
	if owner.OrNone {
		return apicode.Refuse(apicode.InvalidInput, "name at most one of %s in the %s", names, owner.In)
	}
	return apicode.Refuse(apicode.InvalidInput, "name exactly one of %s in the %s", names, owner.In)
}

// InQuery is the one owner that query names, and nil where it names none and the operation allows
// that. A key that was sent with no value is refused and never read as absent.
func (owner OwnerKeys) InQuery(query url.Values) (*SentOwner, error) {
	var sent []SentOwner
	for _, key := range owner.Keys {
		values, named := query[key.Name]
		switch {
		case !named, key.NoneIsFilter && slices.Equal(values, []string{QueryNone}):
			continue
		case len(values) > 1:
			return nil, repeatedOwner(key.Name)
		}
		sent = append(sent, SentOwner{OwnerKey: key, Value: values[0]})
	}
	return owner.one(sent)
}

// InMembers is InQuery for the members of a JSON body, each name with its value as it was sent, in the
// body's order and a name that stands there twice included. A member counts in any case of its letters,
// since encoding/json reads it into its field in any, and null names nothing.
func (owner OwnerKeys) InMembers(members iter.Seq2[string, json.RawMessage]) (*SentOwner, error) {
	var sent []SentOwner
	seen := map[string]bool{}
	for name, value := range members {
		at := slices.IndexFunc(owner.Keys, func(key OwnerKey) bool { return strings.EqualFold(key.Name, name) })
		if at < 0 {
			continue
		}
		key := owner.Keys[at]
		if seen[key.Name] {
			return nil, repeatedOwner(key.Name)
		}
		seen[key.Name] = true
		if string(value) == "null" {
			continue
		}
		var text string
		if json.Unmarshal(value, &text) != nil {
			return nil, apicode.RefuseInput(key.Name, apicode.InvalidInput, "%s is not a string", key.Name)
		}
		sent = append(sent, SentOwner{OwnerKey: key, Value: text})
	}
	return owner.one(sent)
}

func (owner OwnerKeys) one(sent []SentOwner) (*SentOwner, error) {
	switch {
	case len(sent) == 0 && owner.OrNone:
		return nil, nil
	case len(sent) != 1:
		return nil, owner.Refusal()
	case strings.TrimSpace(sent[0].Value) == "":
		name := sent[0].Name
		return nil, apicode.RefuseInput(name, apicode.InvalidInput, "%s is empty: give it a value, or leave it out", name)
	}
	return &sent[0], nil
}

func repeatedOwner(name string) error {
	return apicode.RefuseInput(name, apicode.InvalidInput, "%s is given more than once", name)
}

var ownerKinds = []ProjectPath{ProjectPathIssue, ProjectPathProject, ProjectPathArtifact, ProjectPathAsk, ProjectPathSession}

// Faults are the reasons that no server can serve what the keys state.
func (owner OwnerKeys) Faults() []string {
	if !owner.Stated() {
		if owner.In != "" || owner.OrNone {
			return []string{"it states an owner and names no key"}
		}
		return nil
	}
	var faults []string
	if owner.In != PartQuery && owner.In != PartBody {
		faults = append(faults, fmt.Sprintf("its owner keys stand in %q, not in the query or the body", owner.In))
	}
	seen := map[string]bool{}
	for _, key := range owner.Keys {
		folded := strings.ToLower(key.Name)
		switch {
		case key.Name == "":
			faults = append(faults, "an owner key has no name")
		case seen[folded]:
			faults = append(faults, "it names the owner key "+key.Name+" twice")
		case key.HandlerChecks == (key.Of != ProjectPathNone):
			faults = append(faults, "its owner key "+key.Name+" states neither or both of the kind that it names (Of) and HandlerChecks")
		case key.Of != ProjectPathNone && !slices.Contains(ownerKinds, key.Of):
			faults = append(faults, "its owner key "+key.Name+" names a kind of thing that the server finds by no owner key (Of)")
		case key.NoneIsFilter && owner.In != PartQuery:
			faults = append(faults, "its owner key "+key.Name+" states NoneIsFilter outside the query")
		}
		seen[folded] = true
	}
	return faults
}
