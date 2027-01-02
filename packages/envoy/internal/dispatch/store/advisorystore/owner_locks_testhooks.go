//go:build testhooks

package advisorystore

import "strings"

// OwnerLocks takes the owner locks of keys (store.Owner.LockKey), of one or several kinds, in one
// statement in mode: each key is timed, held and recorded as its own kind's row.
func OwnerLocks(mode Mode, keys []string) Take {
	t := take(&OwnerIssue, mode, Transaction, "", OwnerLockNamespace, keys)
	t.keys, t.owners.several = keys, true
	if t.keys == nil {
		t.keys = []string{}
	}
	return t
}

func ownerOf(key string) *Row {
	kind, _, _ := strings.Cut(key, ":")
	switch kind {
	case "issue":
		return &OwnerIssue
	case "artifact":
		return &OwnerArtifact
	case "project":
		return &OwnerProject
	default:
		panic("advisorystore: unknown owner kind: " + kind)
	}
}

type ownerKeys struct {
	several bool
	first   string
	granted map[string]struct{}
}

func (o *ownerKeys) rowOf(idx int, row *Row, key string) (int, *Row) {
	if !o.several {
		return idx, row
	}
	row = ownerOf(key)
	switch row {
	case &OwnerArtifact:
		idx = 1
	case &OwnerProject:
		idx = 2
	}
	return idx, row
}

func (o *ownerKeys) note(key []byte) {
	switch {
	case !o.several:
	case o.first == "":
		o.first = string(key)
	default:
		if o.granted == nil {
			o.granted = map[string]struct{}{o.first: {}}
		}
		o.granted[string(key)] = struct{}{}
	}
}

func (o *ownerKeys) grants(key string, granted bool) bool {
	if !o.several {
		return granted
	}
	if o.granted == nil {
		return o.first == key
	}
	_, ok := o.granted[key]
	return ok
}
