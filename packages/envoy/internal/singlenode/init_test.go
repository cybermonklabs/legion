package singlenode_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/singlenode"
	"github.com/sjawhar/envoy/internal/testnats"
)

type firstStart struct {
	seed, logins string
	number       int
}

func newFirstStart(t *testing.T) firstStart {
	t.Helper()
	number := os.Getuid()
	if number == 0 {
		number = 61102
	}
	return firstStart{seed: t.TempDir(), logins: t.TempDir(), number: number}
}

func (f firstStart) run(args ...string) (int, string) {
	var out bytes.Buffer
	all := append([]string{
		"init", fmt.Sprintf("--user=stores:%d", f.number), "--passwd=/dev/null", "--image-tag=105.0.0", "--stores-seed=" + f.seed, "--hub-logins=" + f.logins,
	}, args...)
	return singlenode.Command(all, &out, &out), out.String()
}

func (f firstStart) files(t *testing.T) (seed, logins string) {
	t.Helper()
	for path, held := range map[string]*string{filepath.Join(f.seed, "stores.seed"): &seed, filepath.Join(f.logins, "logins.conf"): &logins} {
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		*held = string(data)
	}
	return seed, logins
}

func startHub(t *testing.T, settings string) *natsserver.Server {
	t.Helper()
	opts, err := natsserver.ProcessConfigFile(settings)
	require.NoError(t, err)
	opts.Host, opts.Port, opts.NoSigs = "127.0.0.1", -1, true
	server, _ := testnats.StartOptions(t, opts)
	return server
}

func connect(t *testing.T, server *natsserver.Server, options ...nats.Option) error {
	t.Helper()
	conn, err := nats.Connect(server.ClientURL(), options...)
	if err != nil {
		return err
	}
	defer conn.Close()
	sub, err := conn.SubscribeSync("any.subject")
	require.NoError(t, err)
	require.NoError(t, conn.Publish("any.subject", []byte("hello")))
	_, err = sub.NextMsg(10 * time.Second)
	return err
}

func seedOption(t *testing.T, seed []byte) nats.Option {
	t.Helper()
	path := filepath.Join(t.TempDir(), "seed")
	require.NoError(t, os.WriteFile(path, seed, 0o600))
	option, err := nats.NkeyOptionFromSeed(path)
	require.NoError(t, err)
	return option
}

func TestTheHubKnowsTheLoginThatInitMade(t *testing.T) {
	t.Parallel()
	first := newFirstStart(t)
	code, out := first.run()
	require.Zero(t, code, out)
	seed, _ := first.files(t)
	hub := startHub(t, filepath.Join(first.logins, "logins.conf"))

	require.NoError(t, connect(t, hub, seedOption(t, []byte(seed))), "the login that init made")
	require.NoError(t, connect(t, hub), "a connection with no credential")
	stranger, err := nkeys.CreateUser()
	require.NoError(t, err)
	other, err := stranger.Seed()
	require.NoError(t, err)
	require.ErrorIs(t, connect(t, hub, seedOption(t, other)), nats.ErrAuthorization, "a login that the hub does not know")
}

func TestALaterInitKeepsTheLogin(t *testing.T) {
	t.Parallel()
	first := newFirstStart(t)
	code, out := first.run()
	require.Zero(t, code, out)
	seed, logins := first.files(t)

	code, out = first.run()
	require.Zero(t, code, out)
	laterSeed, laterLogins := first.files(t)
	require.Equal(t, seed, laterSeed)
	require.Equal(t, logins, laterLogins)

	require.NoError(t, os.Remove(filepath.Join(first.logins, "logins.conf")))
	code, out = first.run()
	require.Zero(t, code, out)
	laterSeed, laterLogins = first.files(t)
	require.Equal(t, seed, laterSeed, "a lost logins file made a new login")
	require.Equal(t, logins, laterLogins)
}

func TestInitReplacesNoFileThatItCannotRead(t *testing.T) {
	t.Parallel()
	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	accountSeed, err := account.Seed()
	require.NoError(t, err)
	for name, held := range map[string]string{"cut-off": "SU", "another-kind": string(accountSeed)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := newFirstStart(t)
			path := filepath.Join(first.seed, "stores.seed")
			require.NoError(t, os.WriteFile(path, []byte(held), 0o600))
			code, out := first.run()
			require.Equal(t, 1, code, out)
			require.Contains(t, out, path)
			require.NotContains(t, out, string(accountSeed))
			kept, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, held, string(kept))
			require.NoFileExists(t, filepath.Join(first.logins, "logins.conf"))
		})
	}
}

func TestInitGivesTheSeedToTheOwnerThatItsCallerNames(t *testing.T) {
	t.Parallel()
	first := newFirstStart(t)
	code, out := first.run()
	require.Zero(t, code, out)
	first.number++
	code, out = first.run()
	if os.Geteuid() != 0 {
		require.Equal(t, 1, code, "init kept to itself what it may not give away: %s", out)
		require.Contains(t, out, "chown "+first.seed)
		return
	}
	require.Zero(t, code, out)
	for _, path := range []string{first.seed, filepath.Join(first.seed, "stores.seed")} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.EqualValues(t, first.number, info.Sys().(*syscall.Stat_t).Uid, path)
	}
}

func TestInitGivesAServiceItsDirectory(t *testing.T) {
	t.Parallel()
	first, data := newFirstStart(t), t.TempDir()
	kept := filepath.Join(data, "kept")
	require.NoError(t, os.WriteFile(kept, nil, 0o600))
	code, out := first.run("--user=postgres:61104", "--directory=postgres:"+data)
	if os.Geteuid() != 0 {
		require.Equal(t, 1, code, out)
		require.Contains(t, out, "chown "+data)
		return
	}
	require.Zero(t, code, out)
	for path, number := range map[string]int{data: 61104, kept: 0} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.EqualValues(t, number, info.Sys().(*syscall.Stat_t).Uid, path)
	}
}

func TestTheSeedIsItsOwnersAlone(t *testing.T) {
	t.Parallel()
	first := newFirstStart(t)
	code, out := first.run()
	require.Zero(t, code, out)
	for path, mode := range map[string]os.FileMode{
		first.seed: os.ModeDir | 0o700, filepath.Join(first.seed, "stores.seed"): 0o600, filepath.Join(first.logins, "logins.conf"): 0o644,
	} {
		info, err := os.Stat(path)
		require.NoError(t, err)
		require.Equal(t, mode, info.Mode(), path)
	}
	seed, _ := first.files(t)
	require.NotContains(t, out, seed, "init printed the seed")
}

func TestInitMakesNothingOnAMachineThatItRefuses(t *testing.T) {
	t.Parallel()
	passwd := filepath.Join(t.TempDir(), "passwd")
	require.NoError(t, os.WriteFile(passwd, []byte("root:x:0:0:root:/root:/bin/bash\nalice:x:61103:1000::/home/alice:/bin/bash\n"), 0o600))
	for name, refused := range map[string]struct {
		args []string
		says string
	}{
		"a-number-that-a-user-has": {[]string{"--user=listener:61103", "--passwd=" + passwd}, "alice of this machine has the number 61103, which the service listener"},
		"no-list-of-users":         {[]string{"--passwd=" + passwd + "-gone"}, passwd + "-gone"},
		"the-tag-latest":           {[]string{"--image-tag=latest"}, "ENVOY_IMAGE_TAG=105.0.0"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			first := newFirstStart(t)
			code, out := first.run(refused.args...)
			require.Equal(t, 1, code, out)
			require.Contains(t, out, refused.says)
			require.NoFileExists(t, filepath.Join(first.seed, "stores.seed"))
			require.NoFileExists(t, filepath.Join(first.logins, "logins.conf"))
		})
	}
	first := newFirstStart(t)
	code, out := first.run("--user=listener:61104", "--passwd="+passwd)
	require.Zero(t, code, out)
}

func TestInitRefusesACommandThatItCannotServe(t *testing.T) {
	t.Parallel()
	whole := func(more ...string) []string {
		return append([]string{"init", "--passwd=a", "--image-tag=105.0.0", "--stores-seed=b", "--hub-logins=c"}, more...)
	}
	for name, args := range map[string][]string{
		"no-command": nil, "another-command": {"start"},
		"no-number-for-the-stores": whole("--user=listener:61103"), "a-user-by-name": whole("--user=stores:envoy"), "root": whole("--user=stores:0"),
		"one-number-for-two": whole("--user=stores:61102", "--user=listener:61102"), "two-numbers-for-one": whole("--user=stores:61102", "--user=stores:61103"),
		"no-seed-directory": whole("--user=stores:61102", "--stores-seed="), "no-logins-directory": whole("--user=stores:61102", "--hub-logins="),
		"no-list-of-users": whole("--user=stores:61102", "--passwd="), "no-tag": whole("--user=stores:61102", "--image-tag="),
		"another-argument": whole("--user=stores:61102", "c"), "a-directory-of-nobody": whole("--user=stores:61102", "--directory=/data"),
		"a-directory-of-a-stranger": whole("--user=stores:61102", "--directory=postgres:/data"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out, errs bytes.Buffer
			require.Equal(t, 2, singlenode.Command(args, &out, &errs))
			require.Contains(t, errs.String(), "usage: envoy-infra single-node init")
			require.Empty(t, out.String())
		})
	}
}
