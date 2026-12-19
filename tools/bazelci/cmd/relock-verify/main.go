// Command relock-verify moves the snapshot date of the relock entries it is given, relocks, and
// keeps the new lock only once every package index the lock was written from, and every package
// it locks, is bound to a release file signed by a key the repository pins. rules_distroless,
// which writes the lock, checks no signature itself.
//
// Usage:
//
//	relock-verify --snapshot next|committed|<YYYYMMDDTHHMMSSZ> [--record-dir <dir>] <entry>...
//
// Each <entry> is a relock entry, bazel/image/relock/<name>.json, as a path relative to the
// workspace: the directory `bazel run` names in BUILD_WORKSPACE_DIRECTORY, else the working
// directory. entry.go says what an entry holds.
//
// `next` writes one date into every line of MODULE.bazel that an entry's marker names: the newest
// import of snapshot.debian.org that every archive those lines name has finished, and never one
// older than a date the lines already hold. It moves each PGDG row an entry names to the newest
// build its bound admits (rows.go). A <date> writes that date and moves no row. Either relocks
// (`bazel mod deps --lockfile_mode=update`) and then checks the new lock. `committed` writes
// nothing: it checks the committed lock and the committed rows, relocks, and fails unless every
// lock file comes back byte for byte.
//
// The checks: each InRelease the lock's indexes come from is signed by a key of
// bazel/image/keys/debian, each index digest MODULE.bazel.lock keeps is the SHA256 line of that
// verified InRelease, and each package the lock fetches from those sources is listed in a verified
// index with the same SHA-256. For an entry that names PGDG rows, each suite's InRelease is signed
// by a key of the entry's own key directory, and each row's file is in the verified archive index
// with the row's SHA-256. A key file is named by its fingerprint, which is checked: the Debian keys
// are the archive and release keys https://ftp-master.debian.org/keys.html publishes for Debian
// 12 and 13, and the PGDG key is https://www.postgresql.org/media/keys/ACCC4CF8.asc.
//
// With --record-dir, each entry that names rows gets <dir>/<entry>.rows.json, every moved row's
// name, URL and sha256, empty when no row moves (record.go): an entry that names rows needs it.
// On exit 0, stdout holds `snapshot=<date>`, the date the marked lines hold, except under
// `committed`, which prints nothing. Any refusal restores MODULE.bazel, the rows files and the lock
// files to the bytes they held, prints the reason on stderr and exits 1; a wrong usage exits 2.
package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"time"
)

const usage = "usage: relock-verify --snapshot next|committed|<YYYYMMDDTHHMMSSZ> [--record-dir <dir>] <entry>..."

func main() {
	root := os.Getenv("BUILD_WORKSPACE_DIRECTORY")
	if root == "" {
		wd, err := os.Getwd()
		if err != nil {
			fmt.Fprintf(os.Stderr, "relock-verify: %v\n", err)
			os.Exit(1)
		}
		root = wd
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, deps{
		root:   root,
		fetch:  httpFetch,
		relock: bazelRelock,
	}))
}

// deps are what a run reaches outside its own files: the network and Bazel.
type deps struct {
	root   string
	fetch  func(url string) ([]byte, error)
	relock func(root string, log io.Writer) error
}

type options struct {
	snapshot  string
	recordDir string
	entries   []string
}

func parseArgs(args []string) (options, error) {
	var o options
	snapshotSet := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		value := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s needs a value", arg)
			}
			i++
			return args[i], nil
		}
		var err error
		switch arg {
		case "--snapshot":
			if snapshotSet {
				return o, fmt.Errorf("--snapshot is given twice")
			}
			snapshotSet = true
			o.snapshot, err = value()
		case "--record-dir":
			if o.recordDir != "" {
				return o, fmt.Errorf("--record-dir is given twice")
			}
			o.recordDir, err = value()
		default:
			if len(arg) > 0 && arg[0] == '-' {
				return o, fmt.Errorf("unknown flag %s", arg)
			}
			o.entries = append(o.entries, arg)
		}
		if err != nil {
			return o, err
		}
	}
	if !snapshotSet {
		return o, fmt.Errorf("--snapshot is required")
	}
	if o.snapshot != "next" && o.snapshot != "committed" && !datePattern.MatchString(o.snapshot) {
		return o, fmt.Errorf("--snapshot %q is not next, committed or a date YYYYMMDDTHHMMSSZ", o.snapshot)
	}
	if len(o.entries) == 0 {
		return o, fmt.Errorf("no entry given")
	}
	return o, nil
}

func run(args []string, stdout, stderr io.Writer, d deps) int {
	o, err := parseArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "relock-verify: %v\n%s\n", err, usage)
		return 2
	}
	date, err := relock(o, d, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "relock-verify: %v\n", err)
		return 1
	}
	if date != "" {
		fmt.Fprintf(stdout, "snapshot=%s\n", date)
	}
	return 0
}

func httpFetch(url string) ([]byte, error) {
	client := &http.Client{Timeout: 10 * time.Minute}
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}

func bazelRelock(root string, log io.Writer) error {
	cmd := exec.Command("bazel", "mod", "deps", "--lockfile_mode=update")
	cmd.Dir = root
	cmd.Stdout = log
	cmd.Stderr = log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("bazel mod deps --lockfile_mode=update: %w", err)
	}
	return nil
}
