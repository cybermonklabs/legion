package natslayout

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A login program shows its setting in the name of its connection, and whoever reads the name gets
// that setting back, whatever stands beside the word. The same setting in another order shows the
// same word, and none shows that the program knows the setting and has none.
func TestAConnectionsNameShowsTheSettingOfTheKinds(t *testing.T) {
	t.Parallel()
	const there, back = "@2027-01-20T12:00:00Z", "@until:2027-01-21T12:00:00Z"
	every := []string{KindSession}
	for _, kind := range changingKinds() {
		if kind != KindSession {
			every = append(every, kind+there)
		}
	}
	entry := regexp.MustCompile(`^[a-z0-9-]{1,32}(@(until:)?[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z)?$`)
	for _, row := range []struct{ name, setting, word string }{
		{"no setting", "", "kinds=none"},
		{"one kind", "session", "kinds=session"},
		{"two kinds", "session dispatch", "kinds=dispatch,session"},
		{"two kinds in another order", "  dispatch   session ", "kinds=dispatch,session"},
		{"moments", "session listener" + there + " dispatch" + back, "kinds=dispatch" + back + ",listener" + there + ",session"},
		{"every kind", strings.Join(every, " "), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kinds, err := ParseKinds(row.setting)
			require.NoError(t, err)
			word := KindsWord(kinds)
			if row.word != "" {
				require.Equal(t, row.word, word)
			}
			list, _ := strings.CutPrefix(word, "kinds=")
			for _, shown := range strings.Split(list, ",") {
				require.Regexp(t, entry, shown)
			}
			for _, name := range []string{word, "example-login levels=0-1 " + word + " native=no legion@0123456789abcdef0123456789abcdef01234567"} {
				read, shown, err := ParseKindsWord(name)
				require.NoError(t, err)
				require.True(t, shown)
				require.ElementsMatch(t, strings.Fields(row.setting), strings.Fields(read.String()))
			}
		})
	}
}

// A list that cannot be read is an error. It is told apart from a program without kinds, and from a
// name that shows no list.
func TestAListOfKindsThatCannotBeReadIsAnError(t *testing.T) {
	t.Parallel()
	for name, shown := range map[string]bool{
		"example-login":                                                  false,
		"example-login levels=0-1 native=no":                             false,
		"<withheld>":                                                     false,
		"example-login kinds=":                                           true,
		"example-login kinds=none,daemon":                                true,
		"example-login kinds=daemon,":                                    true,
		"example-login kinds=session,,daemon":                            true,
		"example-login kinds=<withheld>":                                 true,
		"example-login kinds=sessions":                                   true,
		"example-login kinds=Daemon":                                     true,
		"example-login kinds=daemon,daemon":                              true,
		"example-login kinds=daemon@2027-01-20T12:00:00.5Z":              true,
		"example-login kinds=session@2027-01-20T12:00:00Z":               true,
		"example-login kinds=dispatch":                                   true,
		"example-login kinds=daemon kinds=daemon":                        true,
		"example-login kinds=none kinds=daemon":                          true,
		"example-login kinds=daemon+session":                             true,
		"example-login kinds=daemon@until:until:2027-01-20T12:00:00Z":    true,
		"example-login kinds=jsread@until:2027-01-20T12:00:00Z,topology": true,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			kinds, found, err := ParseKindsWord(name)
			require.Equal(t, shown, found)
			require.Equal(t, shown, err != nil, "%v", err)
			require.Empty(t, kinds.String())
		})
	}
}

// A program whose name does not say that it offers native to nobody counts as one that offers it.
func TestAConnectionsNameShowsWhetherItsProgramOffersNative(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		offers, unread bool
	}{
		{"example-login kinds=none " + NativeWord(false), false, false},
		{"example-login kinds=none " + NativeWord(true), true, false},
		{"example-login levels=0-1 kinds=none native=no legion@0123456789abcdef0123456789abcdef01234567", false, false},
		{"example-login native=yes", true, false},
		{"example-login", true, false},
		{"<withheld>", true, false},
		{"example-login native=", true, true},
		{"example-login native=No", true, true},
		{"example-login native=no native=no", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			offers, err := ParseNativeWord(row.name)
			require.Equal(t, row.offers, offers)
			require.Equal(t, row.unread, err != nil, "%v", err)
		})
	}
}
