package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestIntakeCheckComparesTheAcceptedDeliveriesWithTheList(t *testing.T) {
	t.Parallel()
	const accepted = `{"id":"a","event":"push","attempt":1}
{"id":"b","event":"push","attempt":2,"twice":true}
{"id":"b","event":"push","attempt":1,"twice":true}
{"id":"c","event":"push","attempt":2,"twice":true}
`
	var many strings.Builder
	for i := range 25 {
		fmt.Fprintf(&many, "{\"id\":\"m%02d\"}\n", i)
	}
	first := make([]string, 20)
	for i := range first {
		first[i] = fmt.Sprintf("m%02d", i)
	}
	for name, tc := range map[string]struct {
		accepted, ids string
		want          intakeCheckRecord
		fails         string
	}{
		"each id is listed, in another order, beside one without a 2xx": {accepted: accepted, ids: "c\nother\nb\na\n",
			want: intakeCheckRecord{Accepted: 3, Listed: 4}},
		"a delivery that only its second post got a 2xx for is owed": {accepted: accepted, ids: "a\nb\n",
			want: intakeCheckRecord{Accepted: 3, Listed: 2, Missing: 1, MissingFirst: []string{"c"}}, fails: "first c"},
		"repeats are told apart by the sender's second posts": {accepted: accepted, ids: "a\nb\nc\nb\na\na\n",
			want: intakeCheckRecord{Accepted: 3, Listed: 3, Repeated: intakeRepeats{Twice: 1, Others: 1, OthersFirst: []string{"a"}}}},
		"the first twenty of many are named": {accepted: many.String(), ids: "x\n",
			want: intakeCheckRecord{Accepted: 25, Listed: 1, Missing: 25, MissingFirst: first}, fails: "first m00"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			path, ids, out := filepath.Join(dir, "accepted.jsonl"), filepath.Join(dir, "ids"), filepath.Join(dir, "check.json")
			for file, text := range map[string]string{path: tc.accepted, ids: tc.ids} {
				if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, from := range []string{ids, "-"} {
				var stdout bytes.Buffer
				err := runIntakeCheck([]string{"-accepted", path, "-ids", from, "-out", out}, strings.NewReader(tc.ids), &stdout)
				if (err != nil) != (tc.fails != "") || (err != nil && !strings.Contains(err.Error(), tc.fails)) {
					t.Errorf("-ids %s returned %v, want an error that names %q", from, err, tc.fails)
				}
				var printed intakeCheckRecord
				if err := json.Unmarshal(stdout.Bytes(), &printed); err != nil {
					t.Fatal(err)
				}
				written := readTestJSON[intakeCheckRecord](t, out)
				if !reflect.DeepEqual(printed, written) {
					t.Errorf("-ids %s printed %+v and wrote %+v", from, printed, written)
				}
				if len(written.MissingFirst) == 0 {
					written.MissingFirst = nil
				}
				if len(written.Repeated.OthersFirst) == 0 {
					written.Repeated.OthersFirst = nil
				}
				if !reflect.DeepEqual(written, tc.want) {
					t.Errorf("-ids %s gave %+v, want %+v", from, written, tc.want)
				}
			}
		})
	}
}

func TestIntakeCheckRefusesASideItCannotRead(t *testing.T) {
	t.Parallel()
	const accepted, ids = "{\"id\":\"a\"}\n", "a\n"
	for name, tc := range map[string]struct{ accepted, ids, side string }{
		"no accepted delivery":        {"", ids, "-accepted"},
		"an accepted line cut short":  {accepted + `{"id":"b"`, ids, "-accepted"},
		"an accepted line with no id": {accepted + "{}\n", ids, "-accepted"},
		"no listed id":                {accepted, "", "-ids"},
		"a blank line in the list":    {accepted, "a\n\nb\n", "-ids"},
		"two ids on a line":           {accepted, "a b\n", "-ids"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := checkIntake(strings.NewReader(tc.accepted), strings.NewReader(tc.ids)); err == nil || !strings.Contains(err.Error(), tc.side) {
				t.Errorf("the check returned %v, want an error that names %s", err, tc.side)
			}
		})
	}
}
