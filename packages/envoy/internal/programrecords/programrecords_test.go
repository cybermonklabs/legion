package programrecords

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/program"
)

const (
	issuer  = "https://cluster.example"
	account = "system:serviceaccount:billing:watch"
	first   = "notifications.team.program.first"
	second  = "notifications.team.program.second"
)

func publishing(topic string) string {
	return `{"everyone":{"follow":["notifications.>"]},"programs":[{"issuer":"` + issuer + `","account":"` + account + `","publish":["` + topic + `"]}]}`
}

func write(t *testing.T, path, text string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
}

func topicsOf(t *testing.T, s *Source) ([]string, error) {
	t.Helper()
	name, err := program.Name(issuer, account)
	require.NoError(t, err)
	records, fault := s.Current()
	return records.Program(name).Publish, fault
}

func TestNoServiceStartsWithAFileThatItMayNotUse(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "records.json")
	settings := Settings{Path: path, Parse: natsgrant.ParseRecordsOfPrograms}
	_, err := Open(settings)
	require.ErrorIs(t, err, os.ErrNotExist)

	write(t, path, publishing("notifications.agent.ses_a"))
	_, err = Open(settings)
	require.ErrorContains(t, err, path+`: programs[0] (`+account+`): publish "notifications.agent.ses_a"`)

	write(t, path, publishing(first))
	_, err = Open(Settings{Path: path, Parse: func([]byte) (*natsgrant.ProgramRecords, error) { return nil, errors.New("too long") }})
	require.ErrorContains(t, err, path+": too long")
	_, err = Open(settings)
	require.NoError(t, err)
}

func TestARunningServiceGoesByTheLastFileThatItCouldUse(t *testing.T) {
	t.Parallel()
	path, log := filepath.Join(t.TempDir(), "records.json"), &logtest.Buffer{}
	write(t, path, publishing(first))
	s, err := Open(Settings{Path: path, Parse: natsgrant.ParseRecordsOfPrograms, Clock: clock.Real(), Log: slog.New(slog.NewTextHandler(log, nil))})
	require.NoError(t, err)
	for _, step := range []struct {
		name   string
		change func()
		topic  string
		fault  string
		errors int
	}{
		{"nothing changed", func() {}, first, "", 0},
		{"another file", func() { write(t, path, publishing(second)) }, second, "", 0},
		{"a file that is refused", func() { write(t, path, publishing("notifications.github.x")) }, second, `publish "notifications.github.x"`, 1},
		{"the same one again", func() {}, second, `publish "notifications.github.x"`, 1},
		{"no file", func() { require.NoError(t, os.Remove(path)) }, second, "no such file", 2},
		{"still none", func() {}, second, "no such file", 2},
		{"the refused one again", func() { write(t, path, publishing("notifications.github.x")) }, second, `publish "notifications.github.x"`, 3},
		{"the last good one again", func() { write(t, path, publishing(second)) }, second, "", 3},
		{"the first one again", func() { write(t, path, publishing(first)) }, first, "", 3},
	} {
		step.change()
		s.Reread()
		topics, fault := topicsOf(t, s)
		require.Equal(t, []string{step.topic}, topics, step.name)
		if step.fault == "" {
			require.NoError(t, fault, step.name)
		} else {
			require.ErrorContains(t, fault, step.fault, step.name)
		}
		require.Equal(t, step.errors, strings.Count(log.String(), "level=ERROR"), "%s: a fault is logged once as long as it lasts", step.name)
	}
}
