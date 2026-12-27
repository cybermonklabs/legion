//go:build natslive

package native_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type markRefusalBuilder struct {
	from   string
	encode func(t *testing.T, from markRow) ([]byte, error)
}

type markChange[T any] struct {
	from   string
	change func(*T)
}

func markRefusals[T any](decode func(markRow, []byte) (T, error), encode func(T) ([]byte, error), changes map[string]markChange[T]) map[string]markRefusalBuilder {
	builders := make(map[string]markRefusalBuilder, len(changes))
	for name, c := range changes {
		builders[name] = markRefusalBuilder{from: c.from, encode: func(t *testing.T, from markRow) ([]byte, error) {
			t.Helper()
			value, err := decode(from, from.body(t))
			if err != nil {
				t.Fatalf("the valid row %q: %v", from.Name, err)
			}
			c.change(&value)
			return encode(value)
		}}
	}
	return builders
}

func bodyOnly[T any](decode func([]byte) (T, error)) func(markRow, []byte) (T, error) {
	return func(_ markRow, body []byte) (T, error) {
		return decode(body)
	}
}

func decodeMarkSourceRow(r markRow, body []byte) (native.MarkSource, error) {
	return native.DecodeMarkSource(subjectOf(r), body)
}

const (
	plainMark         = "a mark with neither display field"
	standingRecord    = "a standing mark with no display field and no visibility"
	copyOverTombstone = "a create's copy over a tombstone, holding it as prior"
	tombstoneOfA      = "a tombstone of an end (a)"
	endOfA            = "an end (a)"
	ownerEndEnded     = "an owner's end answered ended with the record's case"
	ownerEndAbsent    = "an owner's end answered absent"
	keylessEndOfM     = "an end (m) answered ended, its echo holding no key"
	markStale         = "a mark answered stale"
	markRefusedOff    = "a mark refused off"
	markApplied       = "a mark answered applied"
	markedMail        = "a wake naming the session and the oldest waiting time"
	marksChanged      = "a change of envoy_session_marks alone"
	fanoutFound       = "a change of envoy_fanout alone, the record found"
	heldUnchanged     = "a hold under unchanged identities, which names no store"
	anIdentity        = "an identity"
	retireRequest     = "a retire request"
	retireDone        = "done"
	roleNoneWaits     = "a role nonewaits answer"
	roleWake          = "a role wake naming only the session and oldest waiting time"
)

var markRefusalBuilders = map[string]map[string]markRefusalBuilder{
	"MarkSource": markRefusals(decodeMarkSourceRow, native.EncodeMarkSource, map[string]markChange[native.MarkSource]{
		"a publication_id of 31 characters": {plainMark, func(m *native.MarkSource) {
			m.PublicationID, m.Host = m.PublicationID[1:], textOf("devbox-1")
		}},
		"a publication_id of 33 characters": {plainMark, func(m *native.MarkSource) {
			m.PublicationID, m.Host = m.PublicationID+"0", textOf("devbox-1")
		}},
		"a publication_id with an upper-case character": {plainMark, func(m *native.MarkSource) {
			m.PublicationID, m.Host = m.PublicationID[1:]+"A", textOf("devbox-1")
		}},
		"a publication_id with a non-hexadecimal character": {plainMark, func(m *native.MarkSource) {
			m.PublicationID, m.Host = m.PublicationID[1:]+"g", textOf("devbox-1")
		}},
		"a 257-byte title":          {plainMark, func(m *native.MarkSource) { m.Title = textOf(strings.Repeat("é", 128) + "x") }},
		"a 65-byte host":            {plainMark, func(m *native.MarkSource) { m.Host = textOf(strings.Repeat("h", 65)) }},
		"a title that is not UTF-8": {plainMark, func(m *native.MarkSource) { m.Title = textOf("ab\xffcd") }},
		"N of 0":                    {plainMark, func(m *native.MarkSource) { m.N = 0 }},
		"a subject with a token past the session": {plainMark, func(m *native.MarkSource) { m.Session += ".x" }},
	}),
	"MarkRecord": markRefusals(bodyOnly(native.DecodeMarkRecord), native.EncodeMarkRecord, map[string]markChange[native.MarkRecord]{
		"a publication_id of 31 characters":                 {standingRecord, func(r *native.MarkRecord) { r.PublicationID = r.PublicationID[1:] }},
		"a publication_id of 33 characters":                 {standingRecord, func(r *native.MarkRecord) { r.PublicationID += "0" }},
		"a publication_id with an upper-case character":     {standingRecord, func(r *native.MarkRecord) { r.PublicationID = r.PublicationID[1:] + "F" }},
		"a publication_id with a non-hexadecimal character": {standingRecord, func(r *native.MarkRecord) { r.PublicationID = r.PublicationID[1:] + "z" }},
		"a 257-byte title":                                  {standingRecord, func(r *native.MarkRecord) { r.Title = textOf(strings.Repeat("t", 257)) }},
		"a title that is not UTF-8":                         {standingRecord, func(r *native.MarkRecord) { r.Title = textOf("ab\xc3(cd") }},
		"a 65-byte host":                                    {standingRecord, func(r *native.MarkRecord) { r.Host = textOf(strings.Repeat("h", 65)) }},
		"both visibility forms": {standingRecord, func(r *native.MarkRecord) {
			r.StoredVisibility = &native.Visibility{Projects: []string{"LEGION"}}
		}},
		"65 project keys": {"64 project keys", func(r *native.MarkRecord) {
			r.StoredVisibility.Projects = append(r.StoredVisibility.Projects, "K064")
		}},
		"a key that fails PROJECT_KEY_PATTERN": {standingRecord, func(r *native.MarkRecord) {
			r.StoredVisibility = &native.Visibility{Known: true, Projects: []string{"AB", "legion"}}
		}},
		"keys out of order": {standingRecord, func(r *native.MarkRecord) {
			r.StoredVisibility = &native.Visibility{Known: true, Projects: []string{"LEGION", "DISPATCH"}}
		}},
		"a repeated key": {standingRecord, func(r *native.MarkRecord) {
			r.StoredVisibility = &native.Visibility{Known: true, Projects: []string{"LEGION", "LEGION"}}
		}},
		"a ninth prior_ends entry": {"a standing mark beside two earlier ends", func(r *native.MarkRecord) {
			r.PriorEnds = slices.Repeat(r.PriorEnds[:1], 9)
		}},
		"an ended state of an unknown case": {"an ended mark with its snapshot", func(r *native.MarkRecord) {
			r.StoredVisibility, r.Ended.Case = nil, "z"
		}},
		"an ended state whose N is below the record's": {"an ended mark with its snapshot", func(r *native.MarkRecord) { r.Ended.N = 2 }},
		"an ended state whose N is above the record's": {"an ended mark with its snapshot", func(r *native.MarkRecord) { r.Ended.N = 4 }},
		"a lane of another owner":                      {standingRecord, func(r *native.MarkRecord) { r.Lane = native.OwnerWakePrefix + "other" }},
		"version 0":                                    {standingRecord, func(r *native.MarkRecord) { r.Version = 0 }},
		"an owner of 65 bytes": {standingRecord, func(r *native.MarkRecord) {
			owner := strings.Repeat("o", 65)
			r.Owner, r.Lane = owner, native.OwnerWakePrefix+owner
		}},
		"an owner holding an upper-case character": {standingRecord, func(r *native.MarkRecord) {
			r.Owner, r.Lane = "Legion", native.OwnerWakePrefix+"Legion"
		}},
		"an empty owner": {standingRecord, func(r *native.MarkRecord) { r.Owner, r.Lane = "", native.OwnerWakePrefix }},
	}),
	"MarkCopy": markRefusals(bodyOnly(native.DecodeMarkCopy), native.EncodeMarkCopy, map[string]markChange[native.MarkCopy]{
		"a copy whose ended N is below the record's":      {"a copy of an ended mark of case (a)", func(c *native.MarkCopy) { c.Record.Ended.N = 2 }},
		"a copy whose ended N is above the record's":      {"a copy of an ended mark of case (a)", func(c *native.MarkCopy) { c.Record.Ended.N = 4 }},
		"a prior whose version is not below the record's": {copyOverTombstone, func(c *native.MarkCopy) { c.Record.Version = c.Prior.Version }},
		"a tombstone of case d":                           {tombstoneOfA, func(c *native.MarkCopy) { c.Tombstone.Case = "d" }},
		"a tombstone flagged restored":                    {tombstoneOfA, func(c *native.MarkCopy) { c.Restored = "MARKS8d4Zp" }},
		"both a record and a tombstone":                   {copyOverTombstone, func(c *native.MarkCopy) { c.Tombstone, c.Prior = c.Prior, nil }},
		"no form":                                         {"a key that holds only pending", func(c *native.MarkCopy) { c.Pending = nil }},
		"pending of another owner's lane":                 {"a tombstone holding pending", func(c *native.MarkCopy) { c.Pending.Lane += "x" }},
	}),
	"MarkEnd": markRefusals(bodyOnly(native.DecodeMarkEnd), native.EncodeMarkEnd, map[string]markChange[native.MarkEnd]{
		"kind c":                   {endOfA, func(e *native.MarkEnd) { e.Kind = native.MarkEndCaseC }},
		"kind m":                   {endOfA, func(e *native.MarkEnd) { e.Kind = native.MarkEndCaseM }},
		"N of 0":                   {endOfA, func(e *native.MarkEnd) { e.N = 0 }},
		"an actor of 129 bytes":    {endOfA, func(e *native.MarkEnd) { e.Actor = strings.Repeat("a", 129) }},
		"an actor holding a space": {endOfA, func(e *native.MarkEnd) { e.Actor = "actor 7" }},
		"an empty actor":           {endOfA, func(e *native.MarkEnd) { e.Actor = "" }},
		"an actor holding a quote": {endOfA, func(e *native.MarkEnd) { e.Actor = `actor"7` }},
	}),
	"EndAnswered": markRefusals(bodyOnly(native.DecodeEndAnswered), native.EncodeEndAnswered, map[string]markChange[native.EndAnswered]{
		"end_seq 0": {"an answered end key", func(a *native.EndAnswered) { a.EndSeq = 0 }},
	}),
	"LaneMessage": markRefusals(bodyOnly(native.DecodeLaneMessage), native.EncodeLaneMessage, map[string]markChange[native.LaneMessage]{
		"an end answer with two reports": {ownerEndEnded, func(m *native.LaneMessage) { m.EndAnswer.Standing = &native.EndStanding{N: 4} }},
		"an end answer with no report":   {ownerEndAbsent, func(m *native.LaneMessage) { m.EndAnswer.Absent = false }},
		"a keyless echo whose case is a": {ownerEndEnded, func(m *native.LaneMessage) { m.EndAnswer.Echo.Key = "" }},
		"a keyless echo whose case is b": {"an operator's end answered ended, its echo naming .op", func(m *native.LaneMessage) { m.EndAnswer.Echo.Key = "" }},
		"a keyed echo whose case is m":   {keylessEndOfM, func(m *native.LaneMessage) { m.EndAnswer.Echo.Key = "end.legion.ses_mark_a" }},
		"a keyless end answered standing": {keylessEndOfM, func(m *native.LaneMessage) {
			m.EndAnswer.Ended, m.EndAnswer.Standing = nil, &native.EndStanding{N: 3}
		}},
		"a keyless end answered ended by another case":         {keylessEndOfM, func(m *native.LaneMessage) { m.EndAnswer.Ended.Case = native.MarkEndCaseC }},
		"an end answer whose echo names another session's key": {ownerEndAbsent, func(m *native.LaneMessage) { m.EndAnswer.Echo.Key = "end.legion.ses_mark_b" }},
		"an end answer whose echo key is no end key":           {ownerEndAbsent, func(m *native.LaneMessage) { m.EndAnswer.Echo.Key = "mark.ses_mark_a" }},
		"a mark answer of two outcomes": {markStale, func(m *native.LaneMessage) {
			m.MarkAnswer.Ended = &native.MarkEndReport{Case: native.MarkEndCaseA, N: 3}
		}},
		"a mark refused for an unknown reason": {markRefusedOff, func(m *native.LaneMessage) { m.MarkAnswer.Refused.Reason = "busy" }},
		"a bad_publication_id refusal whose echo holds a publication id": {markRefusedOff, func(m *native.LaneMessage) {
			m.MarkAnswer.Refused.Reason = native.MarkRefusalBadPublicationID
		}},
		"an applied answer whose echo holds no publication id": {"a mark answered applied with no context", func(m *native.LaneMessage) {
			m.MarkAnswer.Echo.PublicationID = ""
		}},
		"an applied answer with contexts out of order": {markApplied, func(m *native.LaneMessage) {
			c := m.MarkAnswer.Applied.Contexts
			m.MarkAnswer.Applied.Contexts = []native.MarkAppliedContext{{Context: c[1].Context}, {Context: c[0].Context}}
		}},
		"an applied answer naming a context twice": {markApplied, func(m *native.LaneMessage) {
			c := m.MarkAnswer.Applied.Contexts
			m.MarkAnswer.Applied.Contexts = []native.MarkAppliedContext{{Context: c[0].Context}, {Context: c[0].Context}}
		}},
		"a mark answer whose echo names another session": {markStale, func(m *native.LaneMessage) {
			m.MarkAnswer.Echo.Key = native.MarkOwnerPrefix + "legion.ses_mark_b"
		}},
		"a mark answer whose echo key is a project-form subject": {markStale, func(m *native.LaneMessage) {
			m.MarkAnswer.Echo.Key = "notifications.envoy.mark.LEGION.ses_mark_a"
		}},
		"a message of two kinds": {markedMail, func(m *native.LaneMessage) {
			m.MarksRestored = &native.MarksRestored{Bucket: native.FanoutBucket, StreamID: "FANOUT5c2W"}
		}},
		"a message of no kind":                            {markedMail, func(m *native.LaneMessage) { m.MarkedMail = nil }},
		"a restore wake of another bucket":                {"a restore wake of envoy_session_marks", func(m *native.LaneMessage) { m.MarksRestored.Bucket = "envoy_presence" }},
		"a role nonewaits answer with N zero":             {roleNoneWaits, func(m *native.LaneMessage) { m.NoneWaits.N = 0 }},
		"a role nonewaits answer with order zero":         {roleNoneWaits, func(m *native.LaneMessage) { m.NoneWaits.Order = 0 }},
		"a role nonewaits answer with unsafe N":           {roleNoneWaits, func(m *native.LaneMessage) { m.NoneWaits.N = native.JSONSequenceMax + 1 }},
		"a role nonewaits answer with unsafe order":       {roleNoneWaits, func(m *native.LaneMessage) { m.NoneWaits.Order = native.JSONSequenceMax + 1 }},
		"a role nonewaits answer with an invalid session": {roleNoneWaits, func(m *native.LaneMessage) { m.NoneWaits.Session = "ses.invalid" }},
		"a role wake with the zero time":                  {roleWake, func(m *native.LaneMessage) { m.Wake.OldestWaitingAt = time.Time{} }},
		"a role answer mixed with a fan-out wake": {roleNoneWaits, func(m *native.LaneMessage) {
			m.MarkedMail = &native.MarkedMail{Session: m.NoneWaits.Session, OldestWaitingAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}
		}},
		"both role owner forms": {roleNoneWaits, func(m *native.LaneMessage) {
			m.Wake = &native.RoleWake{Session: m.NoneWaits.Session, OldestWaitingAt: time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)}
		}},
	}),
	"MarkHeld": markRefusals(bodyOnly(native.DecodeMarkHeld), native.EncodeMarkHeld, map[string]markChange[native.MarkHeld]{
		"a change of envoy_fanout alone without fanout_record":     {fanoutFound, func(h *native.MarkHeld) { h.FanoutRecord = "" }},
		"a change of envoy_session_marks alone with fanout_record": {marksChanged, func(h *native.MarkHeld) { h.FanoutRecord = native.MarkFanoutRecordFound }},
		"a change of no form": {marksChanged, func(h *native.MarkHeld) { h.Changed = "" }},
		"a change of envoy_session_marks alone whose envoy_fanout identity changed too": {marksChanged, func(h *native.MarkHeld) { h.Before.Fanout = "FANOUT4b1V" }},
		"a change of envoy_fanout alone whose identity did not change":                  {fanoutFound, func(h *native.MarkHeld) { h.Before.Fanout = h.After.Fanout }},
		"a change of envoy_session_marks alone whose identity did not change":           {marksChanged, func(h *native.MarkHeld) { h.Before.Marks = h.After.Marks }},
		"a change of both stores whose identities did not change":                       {"a change of both stores without fanout_record", func(h *native.MarkHeld) { h.Before = h.After }},
		"a hold that names no store whose envoy_session_marks identity changed":         {heldUnchanged, func(h *native.MarkHeld) { h.Before.Marks = "MARKS7c3Yo" }},
		"a hold that names no store whose envoy_fanout identity changed":                {heldUnchanged, func(h *native.MarkHeld) { h.Before.Fanout = "FANOUT4b1V" }},
		"a hold that names no store with no earlier marks identity":                     {heldUnchanged, func(h *native.MarkHeld) { h.Before.Marks = "" }},
		"a hold that names no store with fanout_record":                                 {heldUnchanged, func(h *native.MarkHeld) { h.FanoutRecord = native.MarkFanoutRecordFound }},
		"a fanout_record outside the closed list":                                       {fanoutFound, func(h *native.MarkHeld) { h.FanoutRecord = "maybe" }},
		"an after side with no envoy_fanout identity":                                   {marksChanged, func(h *native.MarkHeld) { h.After.Fanout = "" }},
	}),
	"IdentityRecord": markRefusals(bodyOnly(native.DecodeIdentityRecord), native.EncodeIdentityRecord, map[string]markChange[native.IdentityRecord]{
		"an identity of 65 characters": {anIdentity, func(r *native.IdentityRecord) { r.StreamID = strings.Repeat("x", 65) }},
		"an identity holding a space":  {anIdentity, func(r *native.IdentityRecord) { r.StreamID = "MARKS 8d4" }},
		"an empty identity":            {anIdentity, func(r *native.IdentityRecord) { r.StreamID = "" }},
	}),
	"FanoutIdentityRecord": markRefusals(bodyOnly(native.DecodeFanoutIdentityRecord), native.EncodeFanoutIdentityRecord, map[string]markChange[native.FanoutIdentityRecord]{
		"a marks_stream_id of 65 characters": {"with the envoy_session_marks identity that partition 0 wrote it under", func(r *native.FanoutIdentityRecord) {
			r.MarksStreamID = strings.Repeat("x", 65)
		}},
		"a marks_stream_id holding a space": {"with the envoy_session_marks identity that partition 0 wrote it under", func(r *native.FanoutIdentityRecord) {
			r.MarksStreamID = "MARKS 8d4"
		}},
	}),
	"MarksRepairPartition": markRefusals(bodyOnly(native.DecodeMarksRepairPartition), native.EncodeMarksRepairPartition, map[string]markChange[native.MarksRepairPartition]{
		"more untouched than restored": {"a closed window", func(p *native.MarksRepairPartition) { p.Restored, *p.Untouched = 1, 2 }},
	}),
	"MarksRepair": markRefusals(bodyOnly(native.DecodeMarksRepair), native.EncodeMarksRepair, map[string]markChange[native.MarksRepair]{
		"more untouched than restored": {"a summed repair", func(m *native.MarksRepair) { m.Restored, m.Untouched = 1, 2 }},
	}),
	"MoveBackRequest": markRefusals(bodyOnly(native.DecodeMoveBackRequest), native.EncodeMoveBackRequest, map[string]markChange[native.MoveBackRequest]{
		"an empty run_id":                          {retireRequest, func(r *native.MoveBackRequest) { r.RunID = "" }},
		"a run_id of 129 bytes":                    {retireRequest, func(r *native.MoveBackRequest) { r.RunID = strings.Repeat("r", 129) }},
		"a run_id holding a control character":     {retireRequest, func(r *native.MoveBackRequest) { r.RunID = "run\n42" }},
		"a session that is not of the native path": {retireRequest, func(r *native.MoveBackRequest) { r.Session = "ses.a" }},
	}),
	"MoveBackReply": markRefusals(bodyOnly(native.DecodeMoveBackReply), native.EncodeMoveBackReply, map[string]markChange[native.MoveBackReply]{
		"another result":             {retireDone, func(r *native.MoveBackReply) { r.Retire = "maybe" }},
		"both a result and an error": {retireDone, func(r *native.MoveBackReply) { r.Error = "x" }},
		"neither":                    {retireDone, func(r *native.MoveBackReply) { r.Retire = "" }},
		"an error of 257 bytes":      {"an error", func(r *native.MoveBackReply) { r.Error = strings.Repeat("e", 257) }},
	}),
}

const (
	wireSecondValue   = "a second JSON value after the record, which no encoder writes"
	wireUnknownField  = "a field no member of the Go type holds"
	wireAlwaysWritten = "a missing field, which the encoder always writes"
	wireJSONType      = "a JSON type the Go member cannot hold"
	wireNumber        = "a number a uint64 member cannot hold"
	wireVersion       = "a version other than MarkWireVersion, which the encoder always writes"
	wireTimeText      = "a time text the encoder never writes: it writes each time in UTC, canonically"
	wireHeld          = "bytes, where Held holds nothing and EncodeHeld writes zero bytes"
	wireWakeKey       = "a value other than 32 key bytes and a flag of 0 or 1, which a [32]byte Key and a bool always give"
)

var markWireOnlyRefusals = map[string]map[string]string{
	"MarkSource": {
		"a publication_id that is a number": wireJSONType,
		"no publication_id":                 wireAlwaysWritten,
		"the kind of an end":                "a kind other than mark, which the encoder always writes",
		"version 2":                         wireVersion,
		"an owner field":                    wireUnknownField,
		"a project-form subject":            "a subject of the project form, which MarkSubject never builds",
		"a planted second value":            wireSecondValue,
	},
	"MarkRecord": {
		"a state holding both standing and ended":  "both state forms, where Ended is one pointer and nil means standing",
		"a state of neither form":                  "a state of no form, where the encoder writes standing for a nil Ended",
		"a standing record with a snapshot":        wireUnknownField,
		"neither visibility form":                  "a visibility of no form, which the encoder writes for no Visibility",
		"an unknown visibility that holds a field": wireUnknownField,
		"a prior_ends entry with no at":            wireAlwaysWritten,
		"an empty prior_ends list":                 "an empty prior_ends, which the encoder leaves out",
		"an ended state with no snapshot":          wireAlwaysWritten,
		"a term with no identity":                  wireAlwaysWritten,
		"a marked_at that is not canonical":        wireTimeText,
		"an unknown field":                         wireUnknownField,
		"a planted second value":                   wireSecondValue,
		"a planted field inside an earlier end":    wireUnknownField,
	},
	"MarkCopy": {
		"a create copy whose prior lacks its version":  wireAlwaysWritten,
		"a pending-only copy with a record's field":    wireUnknownField,
		"a pending-only copy with no term":             wireAlwaysWritten,
		"a copy whose record's term has no identity":   wireAlwaysWritten,
		"a tombstone with a term that has no identity": wireAlwaysWritten,
		"a tombstone without case":                     wireAlwaysWritten,
		"a record's copy with a version beside it":     "a version with no term, where the encoder writes the two together",
		"a planted second value":                       wireSecondValue,
	},
	"MarkEnd": {
		"no actor":               wireAlwaysWritten,
		"version 2":              wireVersion,
		"a publication_id":       wireUnknownField,
		"a planted second value": wireSecondValue,
	},
	"EndAnswered": {
		"no ends_stream_id":      wireAlwaysWritten,
		"a time in another zone": wireTimeText,
		"version 0":              wireVersion,
		"a planted second value": wireSecondValue,
	},
	"LaneMessage": {
		"an end answer whose echo holds a publication id":                 wireUnknownField,
		"an absent report that holds a field":                             wireUnknownField,
		"a wake with a position field":                                    wireUnknownField,
		"a wake with a project field":                                     wireUnknownField,
		"a wake with a role field":                                        wireUnknownField,
		"a wake with another unknown field":                               wireUnknownField,
		"a wake with no time":                                             wireAlwaysWritten,
		"a message of kind marked_mail_rewake, the id word of a re-store": wireUnknownField,
		"version 2":              wireVersion,
		"a planted second value": wireSecondValue,
		"a role nonewaits answer with fractional order": wireNumber,
		"a role nonewaits answer without order":         wireAlwaysWritten,
		"a role nonewaits answer with a project field":  wireUnknownField,
		"a role nonewaits answer with a role field":     wireUnknownField,
		"the misspelled none_waits form":                wireUnknownField,
		"a role wake with a project field":              wireUnknownField,
		"a role wake with a role field":                 wireUnknownField,
		"a role wake without its time":                  wireAlwaysWritten,
		"a role wake with a noncanonical time":          wireTimeText,
		"a role answer with an envelope project field":  wireUnknownField,
	},
	"MarkHeld": {
		"a change of two forms":  "two change forms, where Changed is one word",
		"a planted second value": wireSecondValue,
	},
	"Held": {
		"an empty JSON object": wireHeld,
		"a held_at time":       wireHeld,
		"one space":            wireHeld,
	},
	"IdentityRecord": {
		"a generation field":     wireUnknownField,
		"a planted second value": wireSecondValue,
	},
	"FanoutIdentityRecord": {
		"an empty marks_stream_id":            "an empty marks_stream_id, which the encoder leaves out",
		"a marks_stream_id that is no string": wireJSONType,
		"no stream_id":                        wireAlwaysWritten,
		"a generation field":                  wireUnknownField,
		"a planted second value":              wireSecondValue,
	},
	"MarksReconciled": {
		"no envoy_fanout identity": wireAlwaysWritten,
		"no generation":            wireAlwaysWritten,
		"a negative generation":    wireNumber,
		"a planted second value":   wireSecondValue,
	},
	"ReconcileGen": {
		"ended as a word":         wireJSONType,
		"no ended":                wireAlwaysWritten,
		"a fractional generation": wireNumber,
		"a planted second value":  wireSecondValue,
	},
	"FanoutFence": {
		"no time":                wireAlwaysWritten,
		"a term field":           wireUnknownField,
		"a planted second value": wireSecondValue,
	},
	"WakeKeyValue": {
		"a key of 31 bytes and the flag": wireWakeKey,
		"no flag":                        wireWakeKey,
		"a flag of 2":                    wireWakeKey,
		"a planted byte past the flag":   wireWakeKey,
		"an empty value":                 wireWakeKey,
	},
	"MarksRepairPartition": {
		"no window_start":        wireAlwaysWritten,
		"a planted second value": wireSecondValue,
	},
	"MarksRepair": {
		"no closed_at":           wireAlwaysWritten,
		"a planted second value": wireSecondValue,
	},
	"MoveBackRequest": {
		"another op":             "an op other than retire, which the encoder always writes",
		"no op":                  wireAlwaysWritten,
		"no run_id":              wireAlwaysWritten,
		"an unknown field":       wireUnknownField,
		"a planted second value": wireSecondValue,
	},
	"MoveBackReply": {
		"an empty error":         "an empty error, which the encoder leaves out",
		"a planted second value": wireSecondValue,
	},
}

func markRowNamed(t *testing.T, rows []markRow, name string) markRow {
	t.Helper()
	for _, row := range rows {
		if row.Name == name {
			return row
		}
	}
	t.Fatalf("no valid row %q", name)
	return markRow{}
}

func refuseAtEncode(t *testing.T, name string, valid []markRow, row markRow) {
	t.Helper()
	builder, built := markRefusalBuilders[name][row.Name]
	why, wireOnly := markWireOnlyRefusals[name][row.Name]
	switch {
	case built && wireOnly:
		t.Errorf("%s %q has an encode builder and is also wire-only (%s)", name, row.Name, why)
	case !built && !wireOnly:
		t.Errorf("%s %q has no encode builder and is not wire-only", name, row.Name)
	case built:
		t.Run("refused at encode "+row.Name, func(t *testing.T) {
			encoded, err := builder.encode(t, markRowNamed(t, valid, builder.from))
			if err == nil {
				t.Fatalf("written as %s, want refused: %s", encoded, row.Reason)
			}
			requireMarkRefusal(t, row, err)
		})
	}
}

func requireEachRefusalEntryNamesARow(t *testing.T, v markVectors) {
	t.Helper()
	refused := map[string]map[string]bool{}
	for name, table := range v.Types {
		refused[name] = map[string]bool{}
		for _, row := range table.Refused {
			refused[name][row.Name] = true
		}
	}
	for name, builders := range markRefusalBuilders {
		for row := range builders {
			if !refused[name][row] {
				t.Errorf("the encode builder %s %q names no refused row", name, row)
			}
		}
	}
	for name, rows := range markWireOnlyRefusals {
		for row := range rows {
			if !refused[name][row] {
				t.Errorf("the wire-only entry %s %q names no refused row", name, row)
			}
		}
	}
}
