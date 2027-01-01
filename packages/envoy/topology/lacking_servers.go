package topology

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// LackingServers is the ConfigMap that holds one entry, a LackingEntry as JSON, for each reason why
// no server of the hub may restart.
const LackingServers = "envoy-lacking-servers"

// LackingPresenceKey is the ConfigMap data key proving that its optional projection exists.
const LackingPresenceKey = "envoy-lacking-servers-present"

// LackingPresenceValue is the only value recognized for LackingPresenceKey.
const LackingPresenceValue = "v1"

// The writers of an entry, as its field by names them.
const (
	ByPerson   = "person"
	ByBackup   = "backup"
	ByCompare  = "compare"
	ByHold     = "hold"
	ByNewDisk  = "new-disk"
	ByRecovery = "recovery"
)

// LackingEntry is one reason why no server of the hub may restart. By is its writer; one that names none
// is a person's. Server is the one server that it is about, and Stores are its streams; a person names no
// store where the server's disk or its crash is the reason. Explained marks an entry that stops no restart:
// for each server, how many of the numbers that it lacks in the entry's one stream a purge explains. No
// program reads Note.
type LackingEntry struct {
	By        string            `json:"by"`
	Since     time.Time         `json:"since"`
	Server    string            `json:"server,omitempty"`
	Stores    []string          `json:"stores,omitempty"`
	Explained map[string]uint64 `json:"explained,omitempty"`
	Note      string            `json:"note,omitempty"`
}

// lackingWriters says of each writer whether a comparison may end its entries. Equal counts prove nothing
// about a disk or a crash, for which a person writes an entry, or about a recovery.
var lackingWriters = map[string]bool{
	ByPerson:   false,
	ByBackup:   true,
	ByCompare:  true,
	ByHold:     true,
	ByNewDisk:  true,
	ByRecovery: false,
}

var refuseNull = json.WithUnmarshalers(json.UnmarshalFromFunc(func(d *jsontext.Decoder, _ any) error {
	if d.PeekKind() == 'n' {
		return errors.New("null is no value")
	}
	return errors.ErrUnsupported
}))

func (e LackingEntry) check(servers []string) error {
	if _, known := lackingWriters[e.By]; !known {
		return fmt.Errorf("unknown writer %q", e.By)
	}
	if e.Since.IsZero() {
		return errors.New("no time in since")
	}
	named := slices.Sorted(maps.Keys(e.Explained))
	if e.Server != "" {
		named = append(named, e.Server)
	}
	for _, server := range named {
		if !slices.Contains(servers, server) {
			return fmt.Errorf("%q is no server of the hub", server)
		}
	}
	if slices.Contains(e.Stores, "") {
		return errors.New("a store without a name")
	}
	if e.Explained != nil && (len(e.Explained) == 0 || len(e.Stores) != 1 || e.Server != "") {
		return errors.New("explained takes one store, no server beside it, and at least one server of its own")
	}
	return nil
}

// ReadLackingEntry reads an entry of a hub with these servers. It refuses whatever LackingEntry does not
// say, so that a slip in an entry written by hand stops restarts and frees none.
func ReadLackingEntry(value string, servers []string) (LackingEntry, error) {
	var e LackingEntry
	if err := json.Unmarshal([]byte(value), &e, json.RejectUnknownMembers(true), refuseNull); err != nil {
		return LackingEntry{}, err
	}
	if e.By == "" {
		e.By = ByPerson
	}
	if err := e.check(servers); err != nil {
		return LackingEntry{}, err
	}
	return e, nil
}

// WriteLackingEntry gives the value that ReadLackingEntry reads as e. It refuses an entry that names no
// writer.
func WriteLackingEntry(e LackingEntry, servers []string) (string, error) {
	if err := e.check(servers); err != nil {
		return "", err
	}
	value, err := json.Marshal(e, json.Deterministic(true))
	return string(value), err
}

// StopsRestarts gives one reason for each entry of data, the data of LackingServers, that is not marked as
// explained, in the order of the keys. While it gives a reason or an error, no server of the hub may
// restart. The error names each entry that it does not understand and hides no reason of another. servers
// are those that an entry may name: the hub's, and those of both hubs while it moves from one to the other.
// The exact presence marker is not an entry; another value at its key is an error.
func StopsRestarts(data map[string]string, servers []string) (reasons []string, err error) {
	var refused []error
	for _, key := range slices.Sorted(maps.Keys(data)) {
		if key == LackingPresenceKey {
			if data[key] != LackingPresenceValue {
				refused = append(refused, fmt.Errorf("the presence marker %q of %s is invalid", key, LackingServers))
			}
			continue
		}
		e, err := ReadLackingEntry(data[key], servers)
		if err != nil {
			refused = append(refused, fmt.Errorf("the entry %q of %s: %w", key, LackingServers, err))
			continue
		}
		if e.Explained != nil {
			continue
		}
		reason := key + ": " + e.By + " since " + e.Since.UTC().Format(time.RFC3339)
		if e.Server != "" {
			reason += ", server " + e.Server
		}
		if len(e.Stores) != 0 {
			reason += ", stores " + strings.Join(e.Stores, ", ")
		}
		reasons = append(reasons, reason)
	}
	return reasons, errors.Join(refused...)
}

// ComparisonMayEnd says whether a comparison that finds the servers equal may take e out. A purge takes the
// same numbers from every server, so equal counts say nothing about a marked entry. An entry that names
// neither a server nor a store marks a run that is not over, and the next start of the same command ends it.
func ComparisonMayEnd(e LackingEntry) bool {
	return lackingWriters[e.By] && e.Explained == nil && (e.Server != "" || len(e.Stores) != 0)
}
