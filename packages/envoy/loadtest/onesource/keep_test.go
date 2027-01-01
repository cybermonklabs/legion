package onesource_test

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

func TestARunJudgesTheTwoSetsAndTheirControl(t *testing.T) {
	t.Parallel()
	const (
		another = "a row is another one after the migration"
		none    = "the server showed no row of a kind"
		apart   = "a fact by the server is another one than by the graph"
		broken  = "the server failed to show a row, so nobody compared what it shows"
	)
	for _, c := range []struct {
		name  string
		spoil func(m *onesource.Marks, first, second map[onesource.Word]*onesource.Saving)
		want  []string
		named string
	}{
		{"both sets are the same", func(*onesource.Marks, map[onesource.Word]*onesource.Saving, map[onesource.Word]*onesource.Saving) {}, nil, ""},
		{"a row that the control does not touch", func(m *onesource.Marks, _, second map[onesource.Word]*onesource.Saving) {
			second["comment"].Rows[otherComment] = onesource.MarksOf(m, `{"comment": {"author": {"id": "u"}, "body": "a-planted-word"}}`)
		}, []string{another}, otherComment},
		{"the row that the control changes", func(m *onesource.Marks, _, second map[onesource.Word]*onesource.Saving) {
			second["question"].Rows[keptAsk] = onesource.MarksOf(m, `{"ask": {"state": "resolved"}}`)
		}, []string{another, "no row is left for the control"}, keptAsk},
		{"a lost row", func(_ *onesource.Marks, _, second map[onesource.Word]*onesource.Saving) {
			delete(second["queued run"].Rows, keptRun)
		}, []string{another}, keptRun},
		{"no row that anybody sees", func(_ *onesource.Marks, first, _ map[onesource.Word]*onesource.Saving) {
			first["queued run"].Read = 0
		}, []string{none}, ""},
		{"a fact that the graph has otherwise", func(_ *onesource.Marks, _, second map[onesource.Word]*onesource.Saving) {
			second["question"].Differ = []onesource.Difference{{Kind: "question", ID: keptAsk, Fields: []string{"state"}}}
		}, []string{apart}, ""},
		{"a row that the server of the older build failed to show", func(_ *onesource.Marks, first, _ map[onesource.Word]*onesource.Saving) {
			first["comment"].Failed = []onesource.Difference{{Kind: "comment", ID: keptComment}}
		}, []string{broken}, ""},
		{"a row that the server of the head failed to show", func(_ *onesource.Marks, _, second map[onesource.Word]*onesource.Saving) {
			second["comment"].Failed = []onesource.Difference{{Kind: "comment", ID: keptComment}}
		}, []string{broken}, ""},
	} {
		m := onesource.NewMarks()
		m.Names = map[string]bool{"comment": true, "ask": true, "author": true, "id": true, "state": true}
		set := func() map[onesource.Word]*onesource.Saving {
			return map[onesource.Word]*onesource.Saving{
				"comment": {Read: 2, Rows: onesource.Rows{
					keptComment: onesource.MarksOf(m, `{"comment": {"author": {"id": "u"}, "body": ""}}`), otherComment: onesource.MarksOf(m, `{"comment": {"author": {"id": "u"}, "body": ""}}`)}},
				"question":   {Read: 1, Rows: onesource.Rows{keptAsk: onesource.MarksOf(m, `{"ask": {"state": "open"}}`)}},
				"queued run": {Read: 1, Rows: onesource.Rows{keptRun: onesource.MarksOf(m, `{"id": "r1"}`)}},
			}
		}
		first, second := set(), set()
		c.spoil(m, first, second)
		var log bytes.Buffer
		k := &onesource.Keep{Station: &onesource.Station{Log: onesource.NewLog(&log, time.Now)}, Saver: onesource.Saver{Marks: m}, Builds: []onesource.Build{"older", "head"}}
		wrong, err := onesource.WrongOf(k, first, second)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, one := range wrong {
			got = append(got, string(one))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: wrong are %q; want %q", c.name, got, c.want)
		}
		if named := strings.Contains(log.String(), `"a row that differs"`); named != (c.named != "") || c.named != "" && !strings.Contains(log.String(), `"id":"`+c.named) {
			t.Errorf("%s: the log names no row %q: %s", c.name, c.named, log.String())
		}
		if strings.Contains(log.String(), "a-planted-word") {
			t.Errorf("%s: the log holds a text of a row", c.name)
		}
	}
}
