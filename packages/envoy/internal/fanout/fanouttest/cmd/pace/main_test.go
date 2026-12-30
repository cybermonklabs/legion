package main

import (
	"bytes"
	"slices"
	"strings"
	"testing"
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
		{"a figure without its name", with("-disk-writes=15800"), "disk-writes"},
		{"half of what a server may use", with("-server-cores=5"), "-server-cores-high"},
		{"a word that is no argument", with("burst"), "burst"},
	} {
		var stderr bytes.Buffer
		if code := run(t.Context(), c.args, &stderr, &stderr); code != 2 || !strings.Contains(stderr.String(), c.names) {
			t.Errorf("%s: exit %d with %q, want 2 and %q", c.name, code, stderr.String(), c.names)
		}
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
