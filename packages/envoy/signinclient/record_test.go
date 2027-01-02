package signinclient_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/signinclient"
)

func TestRecordIDText(t *testing.T) {
	for _, test := range []struct {
		kind  signinclient.Kind
		parts []string
		want  string
	}{
		{signinclient.KindToken, []string{"t-1"}, "t-1"},
		{signinclient.KindCredential, []string{"c-1"}, "c-1"},
		{signinclient.KindSignIn, []string{"<s&1>"}, "<s&1>"},
		{signinclient.KindPerson, []string{"person é"}, "person é"},
		{signinclient.KindService, []string{"svc-1"}, "svc-1"},
		{
			signinclient.KindRegistration, []string{"pod", "uid-1", "session-1", "row-1"},
			`["pod","uid-1","session-1","row-1"]`,
		},
		{
			signinclient.KindRegistration, []string{"pane", "machine-1", "<a&b>", `row "2" \ é`},
			`["pane","machine-1","<a&b>","row \"2\" \\ é"]`,
		},
		{signinclient.KindBinding, []string{"session-a", "0"}, `["session-a","0"]`},
		{signinclient.KindBinding, []string{"session-a", "12"}, `["session-a","12"]`},
	} {
		if got, err := signinclient.RecordID(test.kind, test.parts...); err != nil || got != test.want {
			t.Errorf("RecordID(%q, %q) = %q, %v; want %q", test.kind, test.parts, got, err, test.want)
		}
	}
}

func TestRecordIDRefusesPartsWithoutOneText(t *testing.T) {
	for _, test := range []struct {
		name  string
		kind  signinclient.Kind
		parts []string
	}{
		{"empty part", signinclient.KindToken, []string{""}},
		{"invalid UTF-8", signinclient.KindToken, []string{"t\xff1"}},
		{"replacement character", signinclient.KindToken, []string{"t\uFFFD1"}},
		{"control character", signinclient.KindToken, []string{"t\n1"}},
		{"delete character", signinclient.KindToken, []string{"t\x7f1"}},
		{"line separator", signinclient.KindRegistration, []string{"pod", "uid-1", "session\u20281", "row-1"}},
		{"paragraph separator", signinclient.KindBinding, []string{"session\u2029a", "1"}},
		{"no parts", signinclient.KindToken, nil},
		{"two parts for a token", signinclient.KindToken, []string{"t-1", "t-2"}},
		{"three registration parts", signinclient.KindRegistration, []string{"pod", "uid-1", "session-1"}},
		{"one binding part", signinclient.KindBinding, []string{"session-a"}},
		{"registration on a host", signinclient.KindRegistration, []string{"host", "uid-1", "session-1", "row-1"}},
		{"generation with a leading zero", signinclient.KindBinding, []string{"session-a", "07"}},
		{"generation with a sign", signinclient.KindBinding, []string{"session-a", "+1"}},
		{"negative generation", signinclient.KindBinding, []string{"session-a", "-1"}},
		{"generation with a space", signinclient.KindBinding, []string{"session-a", " 1"}},
		{"generation with a fraction", signinclient.KindBinding, []string{"session-a", "1.0"}},
		{"generation in other digits", signinclient.KindBinding, []string{"session-a", "\u0663"}},
		{"unknown kind", "later", []string{"x"}},
		{"empty kind", "", []string{"x"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, err := signinclient.RecordID(test.kind, test.parts...); err == nil || got != "" {
				t.Errorf("RecordID(%q, %q) = %q, %v; want a refusal", test.kind, test.parts, got, err)
			}
		})
	}
}

func TestRecordIDKeepsPartsApart(t *testing.T) {
	seen := map[string][]string{}
	for _, parts := range [][]string{
		{"pod", "uid,1", "session", "row-1"},
		{"pod", "uid", "1,session", "row-1"},
		{"pod", `a","b`, "c", "d"},
		{"pod", "a", `b","c`, "d"},
		{"pod", "uid", "1,session", "row-2"},
		{"pane", "uid", "1,session", "row-2"},
	} {
		id, err := signinclient.RecordID(signinclient.KindRegistration, parts...)
		if err != nil {
			t.Fatalf("RecordID(%q): %v", parts, err)
		}
		if other, taken := seen[id]; taken {
			t.Errorf("RecordID gives %q for both %q and %q", id, other, parts)
		}
		seen[id] = parts
	}
}

func TestRecordIDIsAtMost2048Bytes(t *testing.T) {
	const most = 2048
	// A registration's ID is the JSON text of its row with these 18 bytes around it.
	registration := func(row string) []string { return []string{"pod", "m", "s", row} }
	registrationID := func(rowJSON string) string { return `["pod","m","s","` + rowJSON + `"]` }
	const clef = "\U0001D11E"
	for _, test := range []struct {
		name  string
		kind  signinclient.Kind
		parts []string
		// want is empty for an ID that is refused.
		want string
	}{
		{"ASCII at the limit", signinclient.KindToken, []string{strings.Repeat("t", most)}, strings.Repeat("t", most)},
		{"ASCII one byte over", signinclient.KindToken, []string{strings.Repeat("t", most+1)}, ""},
		{
			"quotes in a direct ID take one byte each", signinclient.KindCredential, []string{strings.Repeat(`"`, most)},
			strings.Repeat(`"`, most),
		},
		{
			"two-byte characters at the limit", signinclient.KindPerson, []string{strings.Repeat("é", most/2)},
			strings.Repeat("é", most/2),
		},
		{"two-byte characters one byte over", signinclient.KindPerson, []string{strings.Repeat("é", most/2) + "p"}, ""},
		{
			"four-byte characters at the limit", signinclient.KindService, []string{strings.Repeat(clef, most/4)},
			strings.Repeat(clef, most/4),
		},
		{"four-byte characters one byte over", signinclient.KindService, []string{strings.Repeat(clef, most/4) + "s"}, ""},
		{
			"a registration at the limit", signinclient.KindRegistration, registration(strings.Repeat("r", most-18)),
			registrationID(strings.Repeat("r", most-18)),
		},
		{"a registration one byte over", signinclient.KindRegistration, registration(strings.Repeat("r", most-17)), ""},
		{
			"escaped backslashes at the limit", signinclient.KindRegistration, registration(strings.Repeat(`\`, (most-18)/2)),
			registrationID(strings.Repeat(`\\`, (most-18)/2)),
		},
		// The parts have about half the bytes of their JSON text.
		{
			"escaped quotes one byte over", signinclient.KindRegistration,
			registration(strings.Repeat(`"`, (most-18)/2) + "r"), "",
		},
		{
			"HTML characters that stay unescaped at the limit", signinclient.KindRegistration,
			registration(strings.Repeat("<", most-18)), registrationID(strings.Repeat("<", most-18)),
		},
		{
			"a binding of two-byte characters at the limit", signinclient.KindBinding,
			[]string{strings.Repeat("é", (most-8)/2), "3"}, `["` + strings.Repeat("é", (most-8)/2) + `","3"]`,
		},
		{
			"a binding one byte over", signinclient.KindBinding,
			[]string{strings.Repeat("é", (most-8)/2) + "b", "3"}, "",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := signinclient.RecordID(test.kind, test.parts...)
			if test.want == "" {
				if err == nil || got != "" {
					t.Errorf("RecordID gives %d bytes, %v; want a refusal", len(got), err)
				}
				return
			}
			if len(test.want) != most {
				t.Fatalf("the case wants %d bytes and not the limit, so it proves nothing", len(test.want))
			}
			if err != nil || got != test.want {
				t.Errorf("RecordID gives %d other bytes, %v; want the case's %d bytes", len(got), err, most)
			}
		})
	}
}
