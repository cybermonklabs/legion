//go:build unix

package natscred_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natscred"
)

type failingReader struct{ err error }

func (r failingReader) Read() (string, error) { return "", r.err }

func TestAServiceLoginWhoseReadFailsSendsNoConnect(t *testing.T) {
	t.Parallel()
	unread := errors.New("the test's token cannot be read")
	option, _ := natscred.Service(failingReader{unread})
	opts := nats.GetDefaultOptions()
	require.NoError(t, option(&opts))
	require.NotNil(t, opts.UserJWT, "the option sets no check that ends a login whose read failed")
	user, password := opts.UserInfo()
	require.Equal(t, natscred.ServiceUser, user)
	require.Empty(t, password)
	_, err := opts.UserJWT()
	require.ErrorIs(t, err, unread, "the login would go on with an empty password")

	_, url := testnats.Start(t)
	_, err = nats.Connect(url, option, nats.Timeout(10*time.Second), nats.NoReconnect())
	require.ErrorIs(t, err, unread, "a hub that takes any password admitted a login whose read failed")

	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte("service-token\n"), 0o600))
	working, _ := natscred.Service(natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE"))
	conn, err := nats.Connect(url, working, nats.Timeout(10*time.Second), nats.NoReconnect())
	require.NoError(t, err, "control: a login whose read succeeds")
	conn.Close()
	wopts := nats.GetDefaultOptions()
	require.NoError(t, working(&wopts))
	_, password = wopts.UserInfo()
	require.Equal(t, "service-token", password)
	jwt, err := wopts.UserJWT()
	require.NoError(t, err, "control: a read that succeeds ends no login")
	require.Empty(t, jwt, "control: the check adds no JWT to the CONNECT")
}

type scriptedReader struct {
	mu    sync.Mutex
	reads []func() (string, error)
}

func (r *scriptedReader) Read() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	read := r.reads[0]
	r.reads = r.reads[1:]
	return read()
}

func TestAFailedReadOnOneConnectionIsNotClearedByAnotherConnectionsRead(t *testing.T) {
	t.Parallel()
	unread := errors.New("the first connection's token cannot be read")
	option, _ := natscred.Service(&scriptedReader{reads: []func() (string, error){
		func() (string, error) { return "", unread },
		func() (string, error) { return "second-connection-token", nil },
	}})
	first, second := nats.GetDefaultOptions(), nats.GetDefaultOptions()
	require.NoError(t, option(&first))
	require.NoError(t, option(&second))

	_, firstPassword := first.UserInfo()
	_, secondPassword := second.UserInfo()
	require.Empty(t, firstPassword)
	require.Equal(t, "second-connection-token", secondPassword)
	_, err := first.UserJWT()
	require.ErrorIs(t, err, unread, "the first connection would send an empty password once the second connection read its token")
	_, err = second.UserJWT()
	require.NoError(t, err, "control: the connection whose read succeeded goes on")
}

func TestAServiceTokenFileSwappedForANamedPipeIsRefusedWithoutAWait(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "token")
	require.NoError(t, os.WriteFile(file, []byte("service-token\n"), 0o600))
	reader := natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE")
	token, err := reader.Read()
	require.NoError(t, err)
	require.Equal(t, "service-token", token)

	pipe := filepath.Join(dir, "pipe")
	require.NoError(t, syscall.Mkfifo(pipe, 0o600))
	require.NoError(t, os.Rename(pipe, file))
	read := make(chan error, 1)
	go func() {
		_, err := reader.Read()
		read <- err
	}()
	select {
	case err := <-read:
		require.Error(t, err)
		require.True(t, strings.HasSuffix(err.Error(), "is no regular file, and a read of anything else, such as a named pipe, can wait without end"), "%v", err)
		require.Contains(t, err.Error(), "NATS_SERVICE_TOKEN_FILE")
	case <-time.After(5 * time.Second):
		t.Fatal("the read of a named pipe with no writer waited 5s")
	}

	link := filepath.Join(dir, "link")
	target := filepath.Join(dir, "target")
	require.NoError(t, os.WriteFile(target, []byte("linked-token\n"), 0o600))
	require.NoError(t, os.Symlink(target, link))
	token, err = natscred.ServiceFile(link, "NATS_SERVICE_TOKEN_FILE").Read()
	require.NoError(t, err, "control: a symbolic link to a regular file, as a projected token is")
	require.Equal(t, "linked-token", token)
}

func TestAServiceTokenFileOverSixtyFourKibibytesIsRefused(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(file, []byte(strings.Repeat("a", 64<<10+1)), 0o600))
	_, err := natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE").Read()
	require.Error(t, err)
	require.True(t, strings.HasSuffix(err.Error(), "holds more than 65536 bytes, more than any platform token"), "the error does not give the bound")
	require.NotContains(t, err.Error(), "aaaa")

	require.NoError(t, os.WriteFile(file, []byte(strings.Repeat("a", 64<<10)), 0o600))
	token, err := natscred.ServiceFile(file, "NATS_SERVICE_TOKEN_FILE").Read()
	require.NoError(t, err, "control: a token of exactly 64 KiB")
	require.Len(t, token, 64<<10)
}
