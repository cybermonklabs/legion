package topology

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// LackingServers is the ConfigMap that holds one entry, a LackingEntry as JSON, for each reason why
// no server of the hub may restart.
const LackingServers = "envoy-lacking-servers"

// The writers of an entry, as its field by names them.
const (
	ByPerson   = "person"
	ByBackup   = "backup"
	ByCompare  = "compare"
	ByHold     = "hold"
	ByNewDisk  = "new-disk"
	ByRecovery = "recovery"
)

// LackingEntry is one reason why no server of the hub may restart.
type LackingEntry struct {
	// By is the entry's writer. An entry that names none is a person's.
	By string `json:"by"`
	// Since is when the entry was written.
	Since time.Time `json:"since"`
	// Server is the one server that the entry is about, or empty.
	Server string `json:"server,omitempty"`
	// Stores are the streams that the entry is about. A person names none where the server's disk or
	// its crash is the reason.
	Stores []string `json:"stores,omitempty"`
	// Explained marks an entry that stops no restart: for each server, how many of the numbers that it
	// lacks in the entry's one stream a purge explains.
	Explained map[string]uint64 `json:"explained,omitempty"`
	// Note is for people. No program reads it.
	Note string `json:"note,omitempty"`
}

var lackingWriters = []string{ByPerson, ByBackup, ByCompare, ByHold, ByNewDisk, ByRecovery}

var hubServer = regexp.MustCompile(`^envoy-nats(-accounts)?-[0-2]$`)

var refuseNull = json.WithUnmarshalers(json.UnmarshalFromFunc(func(d *jsontext.Decoder, _ any) error {
	if d.PeekKind() == 'n' {
		return errors.New("null is no value")
	}
	return errors.ErrUnsupported
}))

func (e LackingEntry) check() error {
	if !slices.Contains(lackingWriters, e.By) {
		return fmt.Errorf("unknown writer %q", e.By)
	}
	if e.Since.IsZero() {
		return errors.New("no time in since")
	}
	servers := slices.Sorted(maps.Keys(e.Explained))
	if e.Server != "" {
		servers = append(servers, e.Server)
	}
	for _, server := range servers {
		if !hubServer.MatchString(server) {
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

// ReadLackingEntry reads an entry. It refuses whatever LackingEntry does not say, so that a slip in an
// entry written by hand stops restarts and frees none.
func ReadLackingEntry(value string) (LackingEntry, error) {
	var e LackingEntry
	if err := json.Unmarshal([]byte(value), &e, json.RejectUnknownMembers(true), refuseNull); err != nil {
		return LackingEntry{}, err
	}
	if e.By == "" {
		e.By = ByPerson
	}
	if err := e.check(); err != nil {
		return LackingEntry{}, err
	}
	return e, nil
}

// WriteLackingEntry gives the value that ReadLackingEntry reads as e. It refuses an entry that names no
// writer.
func WriteLackingEntry(e LackingEntry) (string, error) {
	if err := e.check(); err != nil {
		return "", err
	}
	value, err := json.Marshal(e, json.Deterministic(true))
	return string(value), err
}

// StopsRestarts gives one reason for each entry of data, the data of LackingServers, that is not marked as
// explained, in the order of the keys. While it gives a reason or an error, no server of the hub may
// restart. The error names each entry that it does not understand and hides no reason of another.
func StopsRestarts(data map[string]string) (reasons []string, err error) {
	var refused []error
	for _, key := range slices.Sorted(maps.Keys(data)) {
		e, err := ReadLackingEntry(data[key])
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

// ComparisonMayEnd says whether a comparison that finds the servers equal may take e out. Equal counts
// prove nothing about a disk or a crash, for which a person writes an entry, or about a recovery. An entry
// that names neither a server nor a store marks a run that is not over, and the next start of the same
// command ends it.
func ComparisonMayEnd(e LackingEntry) bool {
	return slices.Contains([]string{ByBackup, ByCompare, ByHold, ByNewDisk}, e.By) && (e.Server != "" || len(e.Stores) != 0)
}
