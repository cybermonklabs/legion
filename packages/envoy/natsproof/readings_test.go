package natsproof

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/natscensus"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

const (
	right         = 'r'
	lacksA        = 'a'
	lacksB        = 'b'
	unreadA       = 'u'
	lacksAUnreadC = 'c'
	otherFile     = 'f'
	silent        = 's'
	newStart      = 'n'
	tookTheFile   = 't'
	failed        = "!"
)

func failedReading(states string) (said string, failure bool) {
	return strings.CutPrefix(states, failed)
}

type moments struct {
	declared declaration
	raw      map[string]json.RawMessage
	byState  map[string]reading
}

func (m *moments) reading(t *testing.T, states string) reading {
	if one, ok := m.byState[states]; ok {
		return one
	}
	said, failing := failedReading(states)
	var failure error
	if failing {
		failure = natscensus.ErrServerSilent
	}
	var servers []natscensus.ServerAccounts
	for i, state := range said {
		if state == silent {
			continue
		}
		name := serverNames[i]
		naming := func(id, entry string) natscensus.ServerIdentity {
			return natscensus.ServerIdentity{ID: id, Version: "1.2.3", Metadata: map[string]string{natslayout.FileEntryKey: entry}}
		}
		server := natscensus.ServerAccounts{Name: name, Before: naming("ID-"+name, m.declared.entry), After: naming("ID-"+name, m.declared.entry), Accounts: maps.Clone(m.raw)}
		switch state {
		case lacksA, lacksAUnreadC:
			delete(server.Accounts, "A")
		case lacksB:
			delete(server.Accounts, "B")
		case otherFile:
			server.Before, server.After = naming("ID-"+name, ""), naming("ID-"+name, "")
		case newStart:
			server.Before = naming("ID-before", m.declared.entry)
		case tookTheFile:
			server.Before = naming("ID-"+name, "")
		}
		for account, inState := range map[string]rune{"A": unreadA, "C": lacksAUnreadC} {
			if state == inState {
				server.Accounts[account] = json.RawMessage(strings.Replace(string(m.raw[account]), "{", `{"example_field":1,`, 1))
			}
		}
		servers = append(servers, server)
	}
	judged := m.declared.judge(serverNames, servers, failure)
	judged.looked = !failing
	m.byState[states] = judged
	return judged
}

var serverNames = []string{"n1", "n2"}

func newMoments(t *testing.T) *moments {
	t.Helper()
	file, err := natslayout.WithFileEntry("example-config", []byte("accounts {\n  A {}\n  B {}\n  C {}\n}\n"))
	require.NoError(t, err)
	raw, err := loadedAccounts(file)
	require.NoError(t, err)
	declared, err := declarationOf(file)
	require.NoError(t, err)
	return &moments{declared: declared, raw: raw, byState: map[string]reading{}}
}

func complete(states string) bool {
	return !strings.ContainsAny(states, failed+string([]rune{otherFile, silent, newStart, tookTheFile}))
}

func (m *moments) requireStanding(t *testing.T, sequence []string) {
	readings := make([]reading, len(sequence))
	for i, states := range sequence {
		readings[i] = m.reading(t, states)
	}
	now, last := standingAfter(readings), sequence[len(sequence)-1]
	says := ""
	if now.err != nil {
		says = now.err.Error()
	}
	same := func(want, got bool, rule, about string) {
		if want != got {
			t.Fatalf("%q: %s: %s: want %v: %s", sequence, rule, about, want, says)
		}
	}
	same(last == string([]rune{right, right}), now.err == nil, "it passes exactly when the last reading is complete and right", "")
	named, waits := false, false
	differs, uncompared, _ := strings.Cut(says, "could not compare: ")
	uncompared, once, _ := strings.Cut(uncompared, "no second reading shows again that ")
	for i, server := range serverNames {
		label := strconv.Quote(server) + " (nats-server 1.2.3) "
		for _, account := range []struct{ name, shown, unread string }{
			{"A", string([]rune{lacksA, lacksAUnreadC}), string(unreadA)}, {"B", string(lacksB), ""},
		} {
			before, shown := false, false
			for _, states := range sequence {
				if complete(states) && !strings.Contains(account.unread, states[i:i+1]) {
					before, shown = shown, strings.Contains(account.shown, states[i:i+1])
				}
			}
			difference := `lacks the account "` + account.name + `"`
			same(before && shown, saidOf(differs, label, difference), "it names what the last two looks show", label+difference)
			same(shown && !before, saidOf(once, label, difference), "it names apart what the last look alone shows", label+difference)
			named, waits = named || before && shown, waits || shown && !before
		}
		for _, states := range slices.Backward(sequence) {
			said, _ := failedReading(states)
			if said[i] == silent {
				continue
			}
			other := said[i] == otherFile
			same(other, saidOf(differs, label, "runs another file"), "it names another file where the server named one last", server)
			named = named || other
			break
		}
		if _, failing := failedReading(last); failing {
			same(true, strings.Contains(uncompared, "read the servers' accounts"), "it names the error of the last reading", "")
			continue
		}
		for state, cause := range map[byte]string{
			silent: strconv.Quote(server) + " did not answer", newStart: strconv.Quote(server) + " started anew", tookTheFile: strconv.Quote(server) + " took the hub's file while it was read",
			unreadA: label + `account "A": its answer holds the field`, lacksAUnreadC: label + `account "C": its answer holds the field`,
		} {
			told := last[i] == state && (complete(last) || state == silent || state == newStart || state == tookTheFile)
			same(told, strings.Contains(uncompared, cause), "it names why the last reading alone cannot be compared", cause)
		}
	}
	same(named, errors.Is(now.err, ErrDiffers), "it is an ErrDiffers where it names a difference", "")
	same(complete(last) && !waits, now.settled, "it ends at the first complete reading after which nothing waits", "")
}

func saidOf(text, label, what string) bool {
	for part := range strings.SplitSeq(text, "; ") {
		if strings.Contains(part, label) && strings.Contains(part, what) {
			return true
		}
	}
	return false
}

// What stands is held against the whole sequence of readings: every one of up to three readings of two
// servers in any state, also where the reader failed, and those of four over the states that can change
// what stands. A look at an account of a server is a complete reading in which that account of that
// server can be read. The two servers are alike, so the first reading has each pair of states in one order.
func TestLiveAccountsStandAfterEverySequenceOfReadings(t *testing.T) {
	t.Parallel()
	m := newMoments(t)
	pairs := func(before string, states []byte) (pairs []string) {
		for _, first := range states {
			for _, second := range states {
				pairs = append(pairs, before+string([]byte{first, second}))
			}
		}
		return pairs
	}
	for longest, one := range map[int][]string{
		3: append(pairs("", []byte{right, lacksA, lacksB, unreadA, lacksAUnreadC, otherFile, silent, newStart, tookTheFile}),
			pairs(failed, []byte{right, otherFile, silent})...),
		4: append(pairs("", []byte{right, lacksA, unreadA, silent}), failed+string([]byte{silent, silent})),
	} {
		var after func(sequence []string)
		after = func(sequence []string) {
			for _, states := range one {
				if said, _ := failedReading(states); len(sequence) == 0 && said[0] > said[1] {
					continue
				}
				next := append(slices.Clone(sequence), states)
				m.requireStanding(t, next)
				if len(next) < longest {
					after(next)
				}
			}
		}
		after(nil)
	}
}

type lookState int

const (
	foundNone lookState = iota
	foundReader
	uncountedLook
	noLook
)

// What a look found stands beside what the accounts show, and changes nothing of it: held against every
// sequence of up to three readings, each with a look that found no reader, one that found one, and one that
// does not count. The last look that counts says whether a store takes what a reader delivers.
func TestLiveReadersStandAfterEverySequenceOfLooks(t *testing.T) {
	t.Parallel()
	m, uncounted := newMoments(t), errors.New("an example of a look that does not count")
	type moment struct {
		states string
		look   lookState
	}
	moments := []moment{{failed + string([]rune{silent, right}), noLook}}
	for _, first := range []rune{right, lacksA, unreadA, silent, otherFile} {
		for _, look := range []lookState{foundNone, foundReader, uncountedLook} {
			moments = append(moments, moment{string([]rune{first, right}), look})
		}
	}
	var after func(sequence []moment)
	after = func(sequence []moment) {
		for _, one := range moments {
			next := append(slices.Clone(sequence), one)
			accounts, readings, last := make([]reading, len(next)), make([]reading, len(next)), noLook
			for i, at := range next {
				accounts[i] = m.reading(t, at.states)
				readings[i] = accounts[i]
				switch at.look {
				case foundReader:
					readings[i].stored = natscensus.ErrStoredReader
				case uncountedLook:
					readings[i].looked, readings[i].cause = false, beside(readings[i].cause, uncounted)
				}
				if at.look == foundNone || at.look == foundReader {
					last = at.look
				}
			}
			now, without := standingAfter(readings), standingAfter(accounts)
			require.Equal(t, last == foundReader, errors.Is(now.err, natscensus.ErrStoredReader), "%v: %v", next, now.err)
			require.Equal(t, errors.Is(without.err, ErrDiffers), errors.Is(now.err, ErrDiffers), "%v: %v", next, now.err)
			require.Equal(t, one.look == uncountedLook, errors.Is(now.err, uncounted), "%v: %v", next, now.err)
			require.Equal(t, without.err == nil && one.look == foundNone, now.err == nil, "%v: %v", next, now.err)
			require.Equal(t, without.settled && (one.look != uncountedLook || errors.Is(without.err, ErrDiffers)), now.settled, "%v: %v", next, now.err)
			if len(next) < 3 {
				after(next)
			}
		}
	}
	after(nil)
}
