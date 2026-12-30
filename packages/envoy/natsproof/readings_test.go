package natsproof

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natslayout"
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

type moments struct {
	declared declaration
	raw      map[string]json.RawMessage
	byState  map[string]reading
}

func (m *moments) reading(t *testing.T, states string) reading {
	if one, ok := m.byState[states]; ok {
		return one
	}
	if states == failed {
		m.byState[states] = reading{cause: fmt.Errorf("read the servers' accounts: %w", natscensus.ErrServerSilent)}
		return m.byState[states]
	}
	var servers []natscensus.ServerAccounts
	for i, state := range states {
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
	m.byState[states] = m.declared.judge(serverNames, servers)
	return m.byState[states]
}

var serverNames = []string{"n1", "n2"}

func complete(states string) bool {
	return states != failed && !strings.ContainsAny(states, string([]rune{otherFile, silent, newStart, tookTheFile}))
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
			if states == failed || states[i] == silent {
				continue
			}
			other := states[i] == otherFile
			same(other, saidOf(differs, label, "runs another file"), "it names another file where the server named one last", server)
			named = named || other
			break
		}
		if last == failed {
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

// What stands is held against the whole sequence of readings: every one of up to two readings of two
// servers in any state, and the longer ones over the states that can change what stands. A look at an
// account of a server is a complete reading in which that account of that server can be read. The two
// servers are alike, so the first reading has each pair of states in one order.
func TestLiveAccountsStandAfterEverySequenceOfReadings(t *testing.T) {
	t.Parallel()
	file, err := natslayout.WithFileEntry("example-config", []byte("accounts {\n  A {}\n  B {}\n  C {}\n}\n"))
	require.NoError(t, err)
	raw, err := loadedAccounts(file)
	require.NoError(t, err)
	declared, err := declarationOf(file)
	require.NoError(t, err)
	m := &moments{declared: declared, raw: raw, byState: map[string]reading{}}
	for longest, states := range map[int][]byte{
		2: {right, lacksA, lacksB, unreadA, lacksAUnreadC, otherFile, silent, newStart, tookTheFile},
		3: {right, lacksA, lacksB, unreadA, lacksAUnreadC, otherFile, silent, tookTheFile},
		4: {right, lacksA, unreadA, silent},
	} {
		one := []string{failed}
		for _, first := range states {
			for _, second := range states {
				one = append(one, string([]byte{first, second}))
			}
		}
		var after func(sequence []string)
		after = func(sequence []string) {
			for _, states := range one {
				if len(sequence) == 0 && states != failed && states[0] > states[1] {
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
