package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lastseqfault/window"
)

const cut = "v2.0.0-20261224093000-abc1234def56"

// planted writes a head whose Envoy go.mod replaces nats-server with the fork's cut abc1234,
// whose record is record, and the cut's source, whose const.go declares 2.15.4; it answers the
// root and the source's directory.
func planted(t *testing.T, record string) (root, source string) {
	t.Helper()
	root, source = t.TempDir(), t.TempDir()
	for path, text := range map[string]string{
		filepath.Join(root, "go.work"):                    "go 1.27.3\n\nuse ./packages/envoy\n",
		filepath.Join(root, "packages/envoy/go.mod"):      "module github.com/sjawhar/envoy\n\ngo 1.27.3\n\nrequire github.com/nats-io/nats-server/v2 v2.15.4\n\nreplace github.com/nats-io/nats-server/v2 => github.com/sjawhar/nats-server/v2 " + cut + "\n",
		filepath.Join(root, window.CutRecords, "abc1234"): record,
		filepath.Join(source, "server/const.go"):          "package server\n\nconst (\n\tVERSION = \"2.15.4\"\n)\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root, source
}

// plan prints the plan of the head at -root, reading the cut's VERSION in -source, and with
// -without-fix answers whether the plan takes that module as its build (2); it exits 1 where the
// head's files decide no plan or the plan refuses the module, and 2 on a usage error.
func TestPlanPrintsThePlanAndRefusesOtherBuildsWithoutTheFix(t *testing.T) {
	t.Parallel()
	root, source := planted(t, "member: yes\nbase: no\n")
	unrecorded, unrecordedSource := planted(t, "member: yes\nbase: no\n")
	if err := os.Remove(filepath.Join(unrecorded, window.CutRecords, "abc1234")); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name         string
		args         []string
		code         int
		stdout, errs string
	}{
		{"the plan of a cut whose record says that it carries the member", []string{"-root", root, "-source", source}, 0,
			"window: open\n", ""},
		{"the linked cut as build (2)", []string{"-root", root, "-source", source, "-without-fix", "github.com/sjawhar/nats-server/v2@" + cut}, 0,
			"", ""},
		{"stock 2.15.4 as that cut's build (2)", []string{"-root", root, "-source", source, "-without-fix", "github.com/nats-io/nats-server/v2@v2.15.4"}, 1,
			"", "not the plan's"},
		{"a candidate that names no version", []string{"-root", root, "-source", source, "-without-fix", "github.com/nats-io/nats-server/v2"}, 2,
			"", "path@version"},
		{"a replace with no source named", []string{"-root", root}, 1,
			"", "-source"},
		{"a cut with no record", []string{"-root", unrecorded, "-source", unrecordedSource}, 1,
			"", "no record of the cut abc1234"},
		{"no root", []string{"-source", source}, 2,
			"", "-root"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(row.args, &stdout, &stderr)
			if code != row.code {
				t.Errorf("exit %d, want %d; stderr: %s", code, row.code, stderr.String())
			}
			if !strings.Contains(stdout.String(), row.stdout) || (row.stdout == "" && stdout.Len() > 0) {
				t.Errorf("stdout %q, want it to hold %q", stdout.String(), row.stdout)
			}
			if !strings.Contains(stderr.String(), row.errs) || (row.errs == "" && stderr.Len() > 0) {
				t.Errorf("stderr %q, want it to hold %q", stderr.String(), row.errs)
			}
		})
	}
}
