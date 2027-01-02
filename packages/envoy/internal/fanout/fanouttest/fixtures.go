package fanouttest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/route"
	"github.com/cybermonklabs/legion/packages/envoy/internal/visible"
)

// FixtureListEntry is the body of a list entry the loader writes on a session's list subject. It
// stands in for the entry that the session side stores there, for whose body this repository has no
// form yet; FixtureLists reads it.
type FixtureListEntry struct {
	Session     string   `json:"session"`
	Kind        string   `json:"kind"`
	Topics      []string `json:"topics"`
	Context     string   `json:"context"`
	Change      uint64   `json:"change"`
	WriteBefore string   `json:"write_before,omitempty"`
}

// FixtureListWriteHeader names a fixture list entry's write, as Envoy-List-Write names a stored
// list entry's.
const FixtureListWriteHeader = "Envoy-List-Write"

// FixtureRecordsID is the identity of the session records under which the harness's slices take
// list entries: the harness reads no session records, so it is a fixed store identity.
const FixtureRecordsID = "fixture-records"

// FixtureContext is the context id of a session's mailbox in the fixtures: a fixed function of the
// session, 64 hex digits as a context id is.
func FixtureContext(session string) string {
	sum := sha256.Sum256([]byte("fanout-pace context " + session))
	return hex.EncodeToString(sum[:])
}

// FixtureRights are a fixture list entry's rights: its context alone.
type FixtureRights string

// Context is the mailbox's context id.
func (r FixtureRights) Context() string { return string(r) }

// Projects is empty because the replay has no private projects.
func (r FixtureRights) Projects() []string { return nil }

// FixtureLists is the route.ListDecoder of fixture list entries.
type FixtureLists struct{}

// DecodeList reads a FixtureListEntry and its write's name.
func (FixtureLists) DecodeList(subject string, header map[string][]string, body []byte) (route.ListEntry, error) {
	var e FixtureListEntry
	if err := json.Unmarshal(body, &e); err != nil {
		return route.ListEntry{}, fmt.Errorf("fixture list entry on %s: %w", subject, err)
	}
	writes := header[FixtureListWriteHeader]
	if len(writes) != 1 {
		return route.ListEntry{}, fmt.Errorf("fixture list entry on %s has %d %s headers", subject, len(writes), FixtureListWriteHeader)
	}
	return route.ListEntry{
		Session: e.Session, Kind: e.Kind, Topics: e.Topics, Rights: FixtureRights(e.Context), Change: e.Change,
		WriteID: writes[0], WriteBefore: e.WriteBefore,
	}, nil
}

// FixtureVisibility is the route.Visibility of 23 December 2026, when no project was private: each
// session may see the whole of each message it is named for.
type FixtureVisibility struct{}

// Judge answers Whole with the stored body.
func (FixtureVisibility) Judge(j route.Judgement) visible.Verdict {
	return visible.Verdict{Answer: visible.Whole, Data: j.Message.Data}
}
