#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

if [ $# -ne 1 ] || [ -z "$1" ]; then
  echo "usage: ${BASH_SOURCE[0]##*/} <scratch-dir>" >&2
  exit 2
fi

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script=$script_dir/$(basename "${BASH_SOURCE[0]}")
tools=$(cd "$script_dir/../../.." && pwd)

source_goroot=$(realpath "$(cd "$tools" && go env GOROOT)")
go_version=$(cd "$tools" && go env GOVERSION)
patch_id=$(sha256sum "$script" | cut -d ' ' -f 1)

scratch=$(realpath -m "$1")
goroot=$scratch/goroot
binary=$scratch/testkeys-traced

if [[ $scratch/ == "$source_goroot"/* || $source_goroot/ == "$goroot"/* ]]; then
  echo "refusing to use $scratch: the Go toolchain in use is at $source_goroot" >&2
  exit 1
fi
mkdir -p "$scratch"

insert_after() {
  local file=$1 anchor=$2 line=$3
  if ! awk -v anchor="$anchor" -v line="$line" '
    { print }
    $0 == anchor { print line; hits++ }
    END {
      if (hits != 1) {
        printf "%d lines match, want 1: %s\n", hits, anchor > "/dev/stderr"
        exit 1
      }
    }
  ' "$file" > "$file.traced"; then
    echo "patching $file failed" >&2
    exit 1
  fi
  mv "$file.traced" "$file"
}

inserted() {
  awk -v line="$2" '$0 == line { n++ } END { print n + 0 }' "$1"
}

# patched <root>: fails unless the copy at <root> still holds each line the patch inserts, so a
# copy edited by hand is never built against.
patched() {
  local root=$1 lost=
  [ "$(inserted "$root/src/go/parser/interface.go" $'\ttestkeysTraceParse(filename, src)')" = 1 ] ||
    lost="$lost go/parser.ParseFile;"
  [ "$(inserted "$root/src/go/types/api.go" $'\ttestkeysTraceCheck(path, conf != nil && conf.IgnoreFuncBodies)')" = 1 ] ||
    lost="$lost go/types.(*Config).Check;"
  [ "$(inserted "$root/src/os/file_unix.go" $'\ttestkeysTraceOpen(name)')" = 2 ] ||
    lost="$lost os.openFileNolog and os.openDirNolog;"
  if [ -n "$lost" ]; then
    echo "the toolchain copy at $root holds no trace call of:$lost remove it and run this script again" >&2
    exit 1
  fi
}

patch_goroot() {
  local root=$1
  mkdir "$root/src/internal/testkeystrace"
  cat > "$root/src/internal/testkeystrace/trace.go" <<'GO'
// Package testkeystrace appends one line to the file TESTKEYS_TRACE names for each call of a
// function that tools/testkeys/check/trace/build-traced-testkeys.sh instruments, and does nothing
// when the variable is unset or empty. It opens and writes that file through package syscall,
// which is not instrumented, so a record never causes another.
package testkeystrace

import (
	"sync"
	"syscall"
)

const (
	unopened = iota
	writing
	silent
)

var (
	mu    sync.Mutex
	state int
	fd    int
)

// Parse records a call of go/parser.ParseFile: the name it was given and the SHA-256 of the source
// it was given, in hexadecimal, or an empty digest where the source was not bytes or text.
func Parse(filename, sum string) { record("parse\t" + filename + "\t" + sum) }

// Check records a call of go/types.(*Config).Check.
func Check(path string, ignoreFuncBodies bool) {
	mode := "bodies"
	if ignoreFuncBodies {
		mode = "decls"
	}
	record("check\t" + path + "\t" + mode)
}

// Open records a file or directory that package os opened.
func Open(name string) { record("open\t" + name) }

func record(line string) {
	mu.Lock()
	defer mu.Unlock()
	if state == unopened {
		start()
	}
	if state != writing {
		return
	}
	if err := write(fd, line+"\n"); err != nil {
		stop("write", err)
	}
}

func start() {
	path, _ := syscall.Getenv("TESTKEYS_TRACE")
	if path == "" {
		state = silent
		return
	}
	var err error
	fd, err = syscall.Open(path, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_APPEND|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		stop("open", err)
		return
	}
	state = writing
}

func stop(op string, err error) {
	state = silent
	_ = write(2, "testkeys trace: "+op+" TESTKEYS_TRACE: "+err.Error()+"; the trace is incomplete\n")
}

func write(fd int, s string) error {
	b := []byte(s)
	for len(b) > 0 {
		n, err := syscall.Write(fd, b)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}
GO
  cat > "$root/src/go/parser/testkeystrace.go" <<'GO'
package parser

import (
	"crypto/sha256"
	"fmt"
	"internal/testkeystrace"
)

// The tool parses every file by its base name (tools/testkeys/internal/keys/load.go builds each
// summary.File.Name with filepath.Base), so the name alone names no package. The digest of the
// bytes does: the judge looks the pair up among the files of the commit's own tree
// (check/storedfresh/compare.py, digest_index). The hashing is here, in go/parser, and not in
// internal/testkeystrace, which package os imports: a package of the standard library that os
// depends on must not pull crypto in.
func testkeysTraceParse(filename string, src any) {
	sum := ""
	switch s := src.(type) {
	case []byte:
		sum = fmt.Sprintf("%x", sha256.Sum256(s))
	case string:
		sum = fmt.Sprintf("%x", sha256.Sum256([]byte(s)))
	}
	testkeystrace.Parse(filename, sum)
}
GO
  cat > "$root/src/go/types/testkeystrace.go" <<'GO'
package types

import "internal/testkeystrace"

func testkeysTraceCheck(path string, ignoreFuncBodies bool) {
	testkeystrace.Check(path, ignoreFuncBodies)
}
GO
  cat > "$root/src/os/testkeystrace.go" <<'GO'
package os

import "internal/testkeystrace"

func testkeysTraceOpen(name string) { testkeystrace.Open(name) }
GO
  insert_after "$root/src/go/parser/interface.go" \
    'func ParseFile(fset *token.FileSet, filename string, src any, mode Mode) (f *ast.File, err error) {' \
    $'\ttestkeysTraceParse(filename, src)'
  insert_after "$root/src/go/types/api.go" \
    'func (conf *Config) Check(path string, fset *token.FileSet, files []*ast.File, info *Info) (*Package, error) {' \
    $'\ttestkeysTraceCheck(path, conf != nil && conf.IgnoreFuncBodies)'
  insert_after "$root/src/os/file_unix.go" \
    $'\tf := newFile(r, name, kindOpenFile, unix.HasNonblockFlag(flag))' \
    $'\ttestkeysTraceOpen(name)'
  insert_after "$root/src/os/file_unix.go" \
    $'\tf := newFile(r, name, kindNoPoll, false)' \
    $'\ttestkeysTraceOpen(name)'
}

stamp="$go_version $source_goroot $patch_id"
if [ ! -e "$goroot/testkeys-trace-stamp" ] || [ "$(< "$goroot/testkeys-trace-stamp")" != "$stamp" ]; then
  echo "copying $source_goroot to $goroot" >&2
  rm -rf "$goroot" "$goroot.partial"
  cp -a "$source_goroot" "$goroot.partial"
  chmod -R u+w "$goroot.partial"
  patch_goroot "$goroot.partial"
  echo "$stamp" > "$goroot.partial/testkeys-trace-stamp"
  mv "$goroot.partial" "$goroot"
fi
patched "$goroot"

echo "building $binary" >&2
(cd "$tools" && GOROOT=$goroot GOTOOLCHAIN=local "$goroot/bin/go" build -o "$binary" ./testkeys)

commit=$(git -C "$tools" rev-parse HEAD)
if [ -n "$(git -C "$tools" status --porcelain -- "$script")" ]; then
  commit="$commit, which does not hold this version of the script"
fi
cat > "$scratch/traced-build-note.txt" <<NOTE
go version: $go_version
toolchain copied from: $source_goroot
patch: $script
patch sha256: $patch_id
patch commit: $commit
built: $(date -u '+%Y-%m-%dT%H:%M:%SZ')
NOTE

echo "$binary"
