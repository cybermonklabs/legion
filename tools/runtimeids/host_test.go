package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestResolveWalksExecutableNonemptyPATHEntriesInOrder(t *testing.T) {
	dir := t.TempDir()
	fixtureFile(t, filepath.Join(dir, "tool"), "not on an empty PATH entry", 0o755)
	fixtureFile(t, filepath.Join(dir, "first", "tool"), "not executable", 0o644)
	fixtureFile(t, filepath.Join(dir, "second", "tool"), "selected bytes", 0o755)
	fixtureFile(t, filepath.Join(dir, "third", "tool"), "later bytes", 0o755)
	m := fixtureMeasurement(t, dir)
	m.env = []string{"PATH=:first:second:third:"}
	got, err := m.resolve(context.Background(), "tool")
	if want := filepath.Join(dir, "second", "tool"); err != nil || got != want {
		t.Fatalf("resolve = %q, %v; want %q", got, err, want)
	}
	explicit, err := m.resolve(context.Background(), "third/tool")
	if err != nil || explicit != filepath.Join(dir, "third", "tool") {
		t.Fatalf("explicit relative executable used PATH: %q, %v", explicit, err)
	}
	if err := os.Mkdir(filepath.Join(dir, "second", "directory"), 0o755); err != nil {
		t.Fatal(err)
	}
	if directory, err := m.resolve(context.Background(), "second/directory"); err != nil || directory != "" {
		t.Fatalf("selected a directory: %q, %v", directory, err)
	}
}

func TestResolveUsesActualMiseAndContinuesAfterUnusableAnswer(t *testing.T) {
	for _, answer := range []string{"selected", "missing", "nonexecutable", "failure"} {
		t.Run(answer, func(t *testing.T) {
			dir := t.TempDir()
			fixtureFile(t, filepath.Join(dir, "selected"), "selected program", 0o755)
			fixtureFile(t, filepath.Join(dir, "nonexecutable"), "not executable", 0o644)
			fixtureFile(t, filepath.Join(dir, "fallback", "tool"), "fallback program", 0o755)
			// Synthetic mise fixture: it accepts only this lookup and returns
			// a relative configured path. A different mise on PATH must not run.
			script := "#!/bin/sh\n[ \"$1\" = which ] && [ \"$2\" = tool ] || exit 8\n"
			if answer == "failure" {
				script += "exit 1\n"
			} else {
				script += "printf '%s\\n' '" + answer + "'\n"
			}
			mise := filepath.Join(dir, "actual", "mise")
			fixtureFile(t, mise, script, 0o755)
			fixtureFile(t, filepath.Join(dir, "shims", "mise"), "#!/bin/sh\nexit 99\n", 0o755)
			shim := filepath.Join(dir, "shims", "tool")
			if err := os.Symlink(mise, shim); err != nil {
				t.Fatal(err)
			}
			m := fixtureMeasurement(t, dir)
			m.env = []string{"PATH=shims:fallback"}
			got, err := m.resolve(context.Background(), "tool")
			want := filepath.Join(dir, "fallback", "tool")
			if answer == "selected" {
				want = filepath.Join(dir, "selected")
			}
			if err != nil || got != want {
				t.Fatalf("mise resolution = %q, %v; want %q", got, err, want)
			}
			if answer != "selected" {
				got, err := m.resolve(context.Background(), shim)
				if err != nil || got != "" {
					t.Fatalf("explicit shim incorrectly fell back to PATH: %q, %v", got, err)
				}
			}
		})
	}
}

func TestParseLoaderListSyntheticArchitectures(t *testing.T) {
	// Synthetic parser examples. Native --list captures on both architectures
	// are a separate CI acceptance input, not claimed by these examples.
	for _, test := range []struct {
		name, output string
		want         map[string]string
	}{
		{"amd64", "\tlinux-vdso.so.1 (0x00007fffabcd0000)\n\tlibc.so.6 => /lib/x86_64-linux-gnu/libc.so.6 (0x00007fabcd000000)\n\t/lib64/ld-linux-x86-64.so.2 (0x00007fabcd100000)\n", map[string]string{"libc.so.6": "/lib/x86_64-linux-gnu/libc.so.6", "ld-linux-x86-64.so.2": "/lib64/ld-linux-x86-64.so.2"}},
		{"arm64", "\tlinux-vdso.so.1 (0x0000ffffabcd0000)\n\tlibc.so.6 => /lib/aarch64-linux-gnu/libc.so.6 (0x0000ffffab000000)\n\t/lib/ld-linux-aarch64.so.1 (0x0000ffffac000000)\n", map[string]string{"libc.so.6": "/lib/aarch64-linux-gnu/libc.so.6", "ld-linux-aarch64.so.1": "/lib/ld-linux-aarch64.so.1"}},
		// An unnamed entry names no file, whether or not a named vDSO is also listed.
		{"arm64 unnamed entry", "\t(0x0000ffcfa1480000)\n\tlibc.so.6 => /lib/aarch64-linux-gnu/libc.so.6 (0x0000ffffab000000)\n\t/lib/ld-linux-aarch64.so.1 (0x0000ffffac000000)\n", map[string]string{"libc.so.6": "/lib/aarch64-linux-gnu/libc.so.6", "ld-linux-aarch64.so.1": "/lib/ld-linux-aarch64.so.1"}},
		{"arm64 unnamed entry and vDSO", "\t(0x0000ffcfa1480000)\n\tlinux-vdso.so.1 (0x0000ff757a3df000)\n\tlibc.so.6 => /lib/aarch64-linux-gnu/libc.so.6 (0x0000ffffab000000)\n\t/lib/ld-linux-aarch64.so.1 (0x0000ffffac000000)\n", map[string]string{"libc.so.6": "/lib/aarch64-linux-gnu/libc.so.6", "ld-linux-aarch64.so.1": "/lib/ld-linux-aarch64.so.1"}},
		{"spaces", "libfixture.so => /a path/libfixture.so (0x1234)\n", map[string]string{"libfixture.so": "/a path/libfixture.so"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseLoaderList(test.output)
			if err != nil || !reflect.DeepEqual(got, test.want) {
				t.Fatalf("dependencies = %#v, %v; want %#v", got, err, test.want)
			}
		})
	}
}

func TestParseLoaderListRefusesIncompleteDynamicResponses(t *testing.T) {
	for _, output := range []string{
		"", "\n", "linux-vdso.so.1 (0x1234)\n", "statically linked\n",
		"libmissing.so => not found\n", "libc.so.6 => relative/libc.so.6 (0x1234)\n",
		"libc.so.6 => /lib/libc.so.6 (0xgarbage)\n",
		"libc.so.6 => /lib/libc.so.6 (0x1234)\nunrecognized warning\n",
		"libc.so.6 => /one/libc.so.6 (0x1234)\nlibc.so.6 => /two/libc.so.6 (0x4321)\n",
		"(0x1234)\n",
		"(0xgarbage)\nlibc.so.6 => /lib/libc.so.6 (0x9abc)\n", "(0x)\nlibc.so.6 => /lib/libc.so.6 (0x9abc)\n",
	} {
		if _, err := parseLoaderList(output); err == nil {
			t.Fatalf("accepted incomplete dynamic-loader response %q", output)
		}
	}
}

func TestParseLoaderListNativeArchitectures(t *testing.T) {
	for _, test := range []struct {
		arch, loader, libraryDir string
	}{
		{"amd64", "/lib64/ld-linux-x86-64.so.2", "/lib/x86_64-linux-gnu"},
		{"arm64", "/lib/ld-linux-aarch64.so.1", "/lib/aarch64-linux-gnu"},
	} {
		t.Run(test.arch, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("testdata", "loader-list-"+test.arch+".txt"))
			if err != nil {
				t.Fatal(err)
			}
			header, payload, ok := bytes.Cut(data, []byte("\n"))
			if want := "# command: '" + test.loader + "' '--list' '/usr/bin/bash'"; !ok || string(header) != want {
				t.Fatalf("capture has no original loader command: %q", header)
			}
			paths, err := parseLoaderList(string(payload))
			want := map[string]string{
				"libc.so.6":                filepath.Join(test.libraryDir, "libc.so.6"),
				"libtinfo.so.6":            filepath.Join(test.libraryDir, "libtinfo.so.6"),
				filepath.Base(test.loader): test.loader,
			}
			if err != nil || !reflect.DeepEqual(paths, want) {
				t.Fatalf("native loader dependencies = %#v, %v; want %#v", paths, err, want)
			}
		})
	}
}
