package marks_test

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	session = "ses_mark_a"
	owner   = "legion"
	other   = "theorem"
)

var (
	lane      = native.OwnerWakePrefix + owner
	t0        = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	thisTerm  = native.MarkTerm{Counter: 7, StreamID: "FANOUTnow"}
	earlier   = native.MarkTerm{Counter: 6, StreamID: "FANOUTnow"}
	headsAt   = native.MarkPosition{StreamID: "CONTEXTS1", Seq: 500}
	sourceAt  = native.MarkPosition{StreamID: "NOTIFY1", Seq: 1200}
	endAt     = native.MarkPosition{StreamID: "ENDS1", Seq: 41}
	endedTime = t0.Add(time.Hour)
)

func publication(i int) string {
	return fmt.Sprintf("%032x", i)
}

func source(o string, binding, n uint64) native.MarkSource {
	return native.MarkSource{Owner: o, Session: session, PublicationID: publication(int(n)), Actor: "actor-" + o, N: n, BindingGeneration: binding, Host: new("host-a"), Title: new("a title")}
}

func projects(keys ...string) *native.Visibility {
	return &native.Visibility{Known: true, Projects: append([]string{}, keys...)}
}

func unknown() *native.Visibility {
	return &native.Visibility{}
}

func standing(o string, binding, n, version uint64) native.MarkRecord {
	src := source(o, binding, n)
	return native.MarkRecord{
		Owner: o, Actor: src.Actor, BindingGeneration: binding, N: n, PublicationID: src.PublicationID,
		Lane: native.OwnerWakePrefix + o, Source: native.MarkPosition{StreamID: "NOTIFY1", Seq: 100 + n},
		MarkedAt: t0.Add(time.Duration(n) * time.Minute), Host: src.Host, Title: src.Title,
		StoredVisibility: projects("INFRA"), Version: version, Term: earlier,
	}
}

func endedBy(rec native.MarkRecord, endCase string, n uint64, at time.Time) native.MarkRecord {
	rec.N = n
	rec.Ended = &native.MarkEnded{Case: endCase, N: n, Applied: native.MarkPosition{StreamID: "ENDS1", Seq: 10 + n}, At: at, Snapshot: native.MarkPosition{StreamID: "CONTEXTS1", Seq: 300 + n}}
	return rec
}

func priorEnd(o string, binding uint64, endCase string, n uint64, at time.Time) native.MarkPriorEnd {
	return native.MarkPriorEnd{Owner: o, BindingGeneration: binding, Case: endCase, N: n, Snapshot: native.MarkPosition{StreamID: "CONTEXTS1", Seq: 300 + n}, At: at}
}

func decoded(o string, binding uint64, keys ...string) marks.Decoded {
	return marks.Decoded{ContextAuthority: native.NewContextAuthority("projects", false, keys, o, binding)}
}

func authorities(live ...marks.Authority) marks.Authorities {
	return marks.Authorities{Live: live}
}

func mustEncode(t *testing.T, what string, rec native.MarkRecord) {
	t.Helper()
	if _, err := native.EncodeMarkRecord(rec); err != nil {
		t.Errorf("%s: the record does not encode: %v", what, err)
	}
}

func same(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s:\n got  %#v\n want %#v", what, got, want)
	}
}
