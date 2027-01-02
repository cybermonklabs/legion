package store

import (
	"errors"
	"strings"
	"testing"
)

func TestOneBuildNamesEachServerInTheWay(t *testing.T) {
	t.Parallel()
	const (
		first  = "00000000-0000-4000-8000-0000000000a1"
		second = "00000000-0000-4000-8000-0000000000b2"
		third  = "00000000-0000-4000-8000-0000000000c3"
	)
	database := openTestStore(t)
	inTheWay := new(*ServersInTheWay)
	if err := RequireOneBuild(t.Context(), database.Pool, "asked"); !errors.Is(err, ErrNoServer) || errors.As(err, inTheWay) {
		t.Errorf("without a server the answer is %v, want a refusal that no roll-out ends", err)
	}
	if err := RequireOneBuild(t.Context(), database.Pool, ""); err == nil || errors.As(err, inTheWay) || !strings.Contains(err.Error(), "does not know its own commit") {
		t.Errorf("for a program without a commit the answer is %v, want a refusal that no roll-out ends", err)
	}
	for index, instance := range []string{first, second, third} {
		changeRow(t, database, `insert into server_processes (instance, commit, signing_keys, owner_lock_protocol, started_at)
			values ($1, 'asked', '{fingerprint}', $2, '2026-12-30'::timestamptz + make_interval(mins => $3::int))`, instance, OwnerLockProtocol, index)
		changeRow(t, database, `insert into server_process_session_recording (instance, session_recording) values ($1, 1)`, instance)
	}
	for _, c := range []struct{ name, change, says string }{
		{"every server runs the build", "", ""},
		{"one runs another", `update server_processes set commit = 'newer' where instance = '` + second + `'`,
			"the server " + second + " runs commit newer, and this program is commit asked: use the program of the build that every server runs"},
		{"two run others", `update server_processes set commit = '' where instance = '` + first + `'`,
			"the server " + first + " runs commit unstamped, the server " + second + " runs commit newer, and this program is commit asked: use the program of the build that every server runs"},
		{"one records nothing too", `delete from server_process_session_recording where instance in ('` + first + `', '` + third + `')`,
			"a server that records no use of agent sessions can write beside the fill: instance " + first + ", commit unstamped; instance " + third + ", commit asked; " +
				"the server " + second + " runs commit newer, and this program is commit asked: use the program of the build that every server runs"},
	} {
		if c.change != "" {
			changeRow(t, database, c.change)
		}
		if err := RequireOneBuild(t.Context(), database.Pool, "asked"); c.says == "" && err != nil || c.says != "" && (!errors.As(err, inTheWay) || err.Error() != c.says) {
			t.Errorf("%s: the answer is %v, want %q", c.name, err, c.says)
		}
	}
}
