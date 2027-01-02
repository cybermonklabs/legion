package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest/pace"
	"github.com/sjawhar/envoy/internal/testnats"
)

func TestRunRefusesArgumentsThatNameNoWholeRun(t *testing.T) {
	t.Setenv(wordVariable, "")
	needed := []string{"-replay=r", "-work=w", "-out=o"}
	with := func(more ...string) []string { return slices.Concat(needed, []string{"-nats-server=s"}, more) }
	for _, c := range []struct {
		name  string
		args  []string
		names string
	}{
		{"nowhere to write", []string{"-replay=r", "-work=w", "-nats-server=s"}, "-out"},
		{"no place for its servers", []string{"-replay=r", "-out=o", "-nats-server=s"}, "-work"},
		{"servers of its own beside three members", with("-members=a,b,c"), "-nats-server"},
		{"members without their word", []string{"-replay=r", "-out=o", "-members=a,b,c"}, wordVariable},
		{"no server", needed, "-nats-server"},
		{"two servers", with("-server-archive=a", "-server-sha256=0"), "-server-archive"},
		{"an archive without its checksum", slices.Concat(needed, []string{"-server-archive=a"}), "-server-sha256"},
		{"a measured load without its end", with("-arrangement=burst"), "-job-ends"},
		{"an end that is no time", with("-arrangement=burst", "-job-ends=soon"), "soon"},
		{"no such load", with("-arrangement=bursts", "-job-ends=2026-12-30T12:00:00Z"), "bursts"},
		{"a short play of the smoke", with("-short-play=5s"), "short play"},
		{"a wait for steady disks shorter than one window", with("-steady-p99=5ms", "-steady-within=10s"), "-steady-window"},
		{"a rate that no number of writers makes", with("-steady-p99=5ms", "-steady-rate=301"), "-steady-rate"},
		{"a median without the p99", with("-steady-median=2ms"), "-steady-median"},
		{"servers to slow by no time", with("-slow=n1", "-steady-p99=5ms"), "-slow-by"},
		{"a time to slow no server by", with("-slow-by=3ms", "-steady-p99=5ms"), "-slow-by"},
		{"servers to slow whose disks nobody times first", with("-slow=n1", "-slow-by=3ms"), "-steady-p99"},
		{"a server to slow that is none", with("-slow=n1,log-n1", "-slow-by=3ms", "-steady-p99=5ms"), "-slow names"},
		{"a server to slow twice", with("-slow=n1,n1", "-slow-by=3ms", "-steady-p99=5ms"), "-slow names"},
		{"no time by which the clocks can differ", with("-steady-clocks=0s"), "-steady-clocks is 0s"},
		{"a figure without its name", with("-disk-writes=15800"), "disk-writes"},
		{"half of what a server may use", with("-server-cores=5"), "-server-cores-high"},
		{"a lead for a server that is none", with("-lead=n4"), "-lead"},
		{"a limit that the mailboxes and the bucket do not fit in", with("-store-limit=33GiB"), "want at least 34GiB"},
		{"a limit without its unit", with("-store-limit=300"), "-store-limit: want a whole number of GiB"},
		{"no quiet copy at a time", with("-quiet-open=0"), "-quiet-open"},
		{"a replica without time to start", with("-standing-within=0s"), "-standing-within"},
		{"a control run on empty stores", with("-control", "-arrangement=busiest-2m", "-judge-quiet", "-job-ends=2026-12-30T12:00:00Z"), "-mailboxes=filled"},
		{"a control run of another load", with("-control", "-mailboxes=filled", "-arrangement=burst", "-judge-quiet", "-job-ends=2026-12-30T12:00:00Z"), "-arrangement=busiest-2m"},
		{"a control run that leaves out its quiet copies", with("-control", "-mailboxes=filled", "-arrangement=busiest-2m", "-job-ends=2026-12-30T12:00:00Z"), "-judge-quiet"},
		{"a control run as a second time", with("-control", "-mailboxes=filled", "-arrangement=busiest-2m", "-judge-quiet", "-repeated", "-job-ends=2026-12-30T12:00:00Z"), "-repeated"},
		{"a word that is no argument", with("burst"), "burst"},
		{"members of the log beside servers of this process", with("-log-members=d,e,f"), "-members and -log-members go together"},
		{"two programs for the log's servers", with("-log-nats-server=s", "-log-server-archive=a", "-log-server-sha256=0"), "only one of -log-nats-server"},
		{"an archive of the log's servers without its checksum", with("-log-server-archive=a"), "-log-server-sha256"},
		{"a commit of the log's servers, of which there are none", with("-log-server-commit=abc"), "-log-server-commit"},
	} {
		var stderr bytes.Buffer
		if code := run(t.Context(), c.args, &stderr, &stderr); code != 2 || !strings.Contains(stderr.String(), c.names) {
			t.Errorf("%s: exit %d with %q, want 2 and %q", c.name, code, stderr.String(), c.names)
		}
	}
}

func TestRunRefusesMembersThatMakeNoTwoSets(t *testing.T) {
	t.Setenv(wordVariable, "the word")
	with := func(more ...string) []string {
		return append([]string{"-replay=r", "-out=o", "-members=a,b,c"}, more...)
	}
	for _, c := range []struct {
		name  string
		args  []string
		names string
	}{
		{"servers of this process for the log beside members", with("-log-nats-server=s"), "-members and -log-members go together"},
		{"members of the log beside a program for them", with("-log-members=d,e,f", "-log-nats-server=s"), "-log-nats-server"},
		{"two members for the log", with("-log-members=d,e"), "-log-members names 2"},
		{"one member in both sets", with("-log-members=d,c,f"), "c is in both"},
	} {
		var stderr bytes.Buffer
		if code := run(t.Context(), c.args, &stderr, &stderr); code != 2 || !strings.Contains(stderr.String(), c.names) {
			t.Errorf("%s: exit %d with %q, want 2 and %q", c.name, code, stderr.String(), c.names)
		}
	}
}

func TestPlayRefusesArgumentsThatNameNoWholePlay(t *testing.T) {
	needed := []string{"-servers=127.0.0.1:1", "-replay=r", "-out=" + filepath.Join(t.TempDir(), "out"), "-job-ends=2027-01-02T12:00:00Z"}
	with := func(more ...string) []string { return slices.Concat(needed, more) }
	for _, c := range []struct {
		name  string
		args  []string
		names string
	}{
		{"no load", needed, "-arrangement"},
		{"no servers", append(slices.Clone(needed[1:]), "-arrangement=busiest-1h"), "-servers"},
		{"no such load", with("-arrangement=busiest-5h"), "busiest-5h"},
		{"a load that does not keep the day's pace", with("-arrangement=day"), "-arrangement=day does not keep the day's pace"},
		{"a load that is judged by what fan-out read", with("-arrangement=busiest-15m"), "only the harness's replica tells"},
		{"a load that is judged by what fan-out read within 2 s", with("-arrangement=burst"), "only the harness's replica tells"},
		{"a load that is judged by old blocks", with("-arrangement=busiest-15m-one-set"), "only the harness's own servers tell"},
		{"an end that is no time", with("-arrangement=busiest-1h", "-job-ends=soon"), "soon"},
		{"a login in an address", with("-arrangement=busiest-1h", "-servers=nats://me:secret@127.0.0.1:1"), "holds a login"},
		{"a login in an address that another follows", with("-arrangement=busiest-1h", "-servers=nats://me:secret@127.0.0.1:1", "-servers=127.0.0.1:1"), "holds a login"},
		{"a login in an address of the log", with("-arrangement=busiest-1h", "-log-servers=secret@127.0.0.1:1"), "holds a login"},
		{"a word that is no argument", with("-arrangement=busiest-1h", "burst"), "burst"},
	} {
		var stderr bytes.Buffer
		if code := play(t.Context(), c.args, &stderr, &stderr); code != 2 || !strings.Contains(stderr.String(), c.names) || strings.Contains(stderr.String(), "secret") {
			t.Errorf("%s: exit %d with %q, want 2 and %q, and no secret", c.name, code, stderr.String(), c.names)
		}
	}
}

func TestPlaySignsInByTheSeedFileThatTheEnvironmentNames(t *testing.T) {
	seed, public := testnats.User(t)
	stranger, _ := testnats.User(t)
	server, _ := testnats.StartOptions(t, &natsserver.Options{Host: "127.0.0.1", Port: natsserver.RANDOM_PORT, NoSigs: true, Nkeys: []*natsserver.NkeyUser{{Nkey: public}}})
	for _, c := range []struct {
		name, seed string
		within     time.Duration
		code       int
		says       string
	}{
		{"the seed of a user", seed, time.Minute, notPlayed, "no-such-replay"},
		{"the seed of nobody there", stranger, 2 * time.Second, 1, "sign in at the servers"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path, out := filepath.Join(t.TempDir(), "seed"), t.TempDir()
			if err := os.WriteFile(path, []byte(c.seed), 0o600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("NATS_NKEY_SEED_FILE", path)
			var said bytes.Buffer
			code := play(t.Context(), []string{"-servers=" + server.ClientURL(), "-replay=no-such-replay", "-out=" + out, "-arrangement=busiest-1h", "-job-ends=" + time.Now().Add(c.within).Format(time.RFC3339)}, &said, &said)
			if code != c.code || !strings.Contains(said.String(), c.says) {
				t.Errorf("exit %d with %q, want %d and %q", code, said.String(), c.code, c.says)
			}
			files, err := filepath.Glob(filepath.Join(out, "*.json"))
			if err != nil || (len(files) > 0) != (c.code == notPlayed) {
				t.Fatalf("the play left %q, %v", files, err)
			}
			for _, file := range files {
				if data, err := os.ReadFile(file); err != nil || bytes.Contains(data, []byte(c.seed)) {
					t.Errorf("%s: %v, or it holds the seed", file, err)
				}
			}
			if strings.Contains(said.String(), c.seed) {
				t.Error("the play says the seed")
			}
		})
	}
}

func TestASignalIsTheCauseOfTheRunsEnd(t *testing.T) {
	ctx, stop := untilSignal(t.Context())
	defer stop()
	before := time.Now()
	if err := syscall.Kill(os.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	<-ctx.Done()
	var signal pace.Signal
	if cause := context.Cause(ctx); !errors.As(cause, &signal) || signal.Name != "terminated" || signal.At.Before(before) || signal.At.After(time.Now()) {
		t.Fatalf("a run that got SIGTERM ended for %v, want the signal and when it came", cause)
	}
	ctx, stop = untilSignal(t.Context())
	stop()
	if cause := context.Cause(ctx); !errors.Is(cause, context.Canceled) {
		t.Fatalf("a run that nothing stopped ended for %v", cause)
	}
}

func TestServerWantsAnAddressADirectoryAWordAndOneProgram(t *testing.T) {
	whole := []string{"-listen=127.0.0.1:0", "-dir=d", "-nats-server=s"}
	for _, c := range []struct {
		name, word string
		args       []string
	}{
		{"no word", "", whole},
		{"no directory", "w", []string{"-listen=127.0.0.1:0", "-nats-server=s"}},
		{"every address of the machine", "w", []string{"-listen=:7070", "-dir=d", "-nats-server=s"}},
		{"no program", "w", []string{"-listen=127.0.0.1:0", "-dir=d"}},
		{"an archive without its checksum", "w", []string{"-listen=127.0.0.1:0", "-dir=d", "-server-archive=a"}},
		{"no end", "w", append(slices.Clone(whole), "-idle=0")},
	} {
		t.Setenv(wordVariable, c.word)
		var stderr bytes.Buffer
		if code := server(t.Context(), c.args, &stderr); code != 2 {
			t.Errorf("%s: exit %d with %q, want 2", c.name, code, stderr.String())
		}
	}
}

func TestReplicaTakesASharedDirectoryOrThreeFiles(t *testing.T) {
	for _, args := range [][]string{nil, {"-plan=p", "-out=o"}, {"-shared=s", "-plan=p"}, {"-shared=s", "-plan=p", "-out=o", "-limits=l"}} {
		var stderr bytes.Buffer
		if code := replica(t.Context(), args, &stderr); code != 2 {
			t.Errorf("pace replica %q: exit %d with %q, want 2", args, code, stderr.String())
		}
	}
}
