package testport

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// recordState is what the file at a claimed address is before a row's call: nothing (absent), a
// directory, which no read of a record can read, or a file that holds record byte for byte. The
// zero value is an empty file.
type recordState struct {
	absent, directory bool
	record            string
}

// seed makes the file at path what s says.
func (s recordState) seed(t *testing.T, path string) {
	t.Helper()
	var err error
	switch {
	case s.absent:
		return
	case s.directory:
		err = os.Mkdir(path, 0o700)
	default:
		err = os.WriteFile(path, []byte(s.record), 0o600)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// String is what s says the file is, as claimFileAt names it.
func (s recordState) String() string {
	switch {
	case s.absent:
		return "nothing"
	case s.directory:
		return "a directory"
	default:
		return strconv.Quote(s.record)
	}
}

// claimFileAt is what the file at path is, as a failure names it: nothing, a directory, or the
// quoted bytes of a file.
func claimFileAt(path string) string {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "nothing"
	case err != nil:
		return "unreadable (" + err.Error() + ")"
	case info.IsDir():
		return "a directory"
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "unreadable (" + err.Error() + ")"
	}
	return strconv.Quote(string(raw))
}

// The record a claim writes is its owner's process id in canonical decimal, positive, and one
// newline. Claim, sweep and Release each read a record while they hold the claims directory's
// lock, which the writer holds while it writes, so a record of any other shape was left by a
// writer that stopped or failed, never by one still writing: a claim takes its address and
// writes its own record in its place, and a sweep removes it. A complete record of a live process
// is held: a claim for another owner takes the next address drawn, and only a release for that
// process removes it. A directory at the address is no record a read can read, so a claim leaves
// it as held, and a release returns the read's own error. Each row has claims directories of its
// own, and each failure names the row's state.
func TestClaimRecoversAbandonedRecords(t *testing.T) {
	t.Parallel()
	// host is the address each row claims or releases. A claim draws spare next when host is
	// held, and never draws undrawn, whose file only the sweep reads.
	const host, spare, undrawn = "127.71.72.73", "127.71.72.74", "127.71.72.75"
	// claimant is the owner each claim is for: an id no process has, since Linux's pid_max is at
	// most 1<<22, as in the other claim tests.
	const claimant = 1 << 22
	written := strconv.Quote(strconv.Itoa(claimant) + "\n")
	live := os.Getpid()
	pid := strconv.Itoa(live)
	dead := deadPid(t)

	type outcome int
	const (
		// A claim takes the address and writes its own record in place of the file.
		taken outcome = iota
		// A claim leaves the file as it was and takes the next address drawn.
		held
		// A release removes the record.
		released
		// A release leaves the file as it was and returns nil.
		kept
		// A release leaves the file as it was and returns the read's own error, EISDIR.
		readFails
	)
	rows := []struct {
		state    string
		file     recordState
		releaser int // the owner a release row releases for
		want     outcome
	}{
		{state: "absent", file: recordState{absent: true}, want: taken},
		{state: "complete live PID", file: recordState{record: pid + "\n"}, want: held},
		{state: "complete dead PID", file: recordState{record: strconv.Itoa(dead) + "\n"}, want: taken},
		{state: "empty", want: taken},
		{state: "whitespace", file: recordState{record: " \t\n"}, want: taken},
		{state: "malformed", file: recordState{record: "not a pid\n"}, want: taken},
		{state: "unterminated live PID", file: recordState{record: pid}, want: taken},
		{state: "live PID and a second newline", file: recordState{record: pid + "\n\n"}, want: taken},
		{state: "space-padded live PID", file: recordState{record: " " + pid + " \n"}, want: taken},
		{state: "zero", file: recordState{record: "0\n"}, want: taken},
		{state: "negative live PID", file: recordState{record: "-" + pid + "\n"}, want: taken},
		{state: "overflow", file: recordState{record: "99999999999999999999\n"}, want: taken},
		// kill(2) takes its pid as a 32-bit pid_t, which this id wraps to the live PID.
		{state: "overflow that wraps to the live PID", file: recordState{record: strconv.FormatInt(int64(live)+1<<32, 10) + "\n"}, want: taken},
		{state: "leading plus on the live PID", file: recordState{record: "+" + pid + "\n"}, want: taken},
		{state: "leading zero on the live PID", file: recordState{record: "0" + pid + "\n"}, want: taken},
		{state: "unreadable directory", file: recordState{directory: true}, want: held},

		{state: "absent, released", file: recordState{absent: true}, releaser: live, want: kept},
		{state: "complete live PID, released by its owner", file: recordState{record: pid + "\n"}, releaser: live, want: released},
		{state: "complete live PID, released by another owner", file: recordState{record: pid + "\n"}, releaser: claimant, want: kept},
		{state: "complete dead PID, released by its owner", file: recordState{record: strconv.Itoa(dead) + "\n"}, releaser: dead, want: released},
		{state: "complete dead PID, released by another owner", file: recordState{record: strconv.Itoa(dead) + "\n"}, releaser: live, want: kept},
		{state: "unterminated live PID, released by that PID", file: recordState{record: pid}, releaser: live, want: kept},
		{state: "unreadable directory, released", file: recordState{directory: true}, releaser: live, want: readFails},
	}
	for _, row := range rows {
		t.Run(row.state, func(t *testing.T) {
			t.Parallel()
			switch row.want {
			case taken, held:
				t.Run("ClaimFrom", func(t *testing.T) {
					// The sweep reads the files on host and undrawn, then the claim reads host's.
					dir := claimsDir(t)
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					row.file.seed(t, filepath.Join(dir, host))
					row.file.seed(t, filepath.Join(dir, undrawn))
					got, err := ClaimFrom(dir, claimant, draws(t, host, spare))
					onHost, onUndrawn := claimFileAt(filepath.Join(dir, host)), claimFileAt(filepath.Join(dir, undrawn))
					if row.want == taken {
						if err != nil || got != host || onHost != written {
							t.Fatalf("%s: record not reclaimed: ClaimFrom gave %q (error %v) and left %s on %s, which held %s; want %s, holding %s",
								row.state, got, err, onHost, host, row.file, host, written)
						}
						if onUndrawn != "nothing" {
							t.Fatalf("%s: record not swept: ClaimFrom left %s on %s, an address it never drew; want nothing", row.state, onUndrawn, undrawn)
						}
						return
					}
					onSpare := claimFileAt(filepath.Join(dir, spare))
					if err != nil || got != spare || onSpare != written {
						t.Fatalf("%s: record not held: ClaimFrom gave %q (error %v) and left %s on %s; want %s, the next address drawn, holding %s",
							row.state, got, err, onSpare, spare, spare, written)
					}
					if onHost != row.file.String() || onUndrawn != row.file.String() {
						t.Fatalf("%s: record not preserved: ClaimFrom left %s on %s and %s on %s; want %s on each, as it was",
							row.state, onHost, host, onUndrawn, undrawn, row.file)
					}
				})
				t.Run("claim", func(t *testing.T) {
					// The claim alone reads the record, as it reads one a writer left after the sweep.
					dir := claimsDir(t)
					if err := os.Mkdir(dir, 0o700); err != nil {
						t.Fatal(err)
					}
					path := filepath.Join(dir, host)
					row.file.seed(t, path)
					took, err := claim(path, claimant)
					now := claimFileAt(path)
					if row.want == taken && (err != nil || !took || now != written) {
						t.Fatalf("%s: record not reclaimed: claim gave %v (error %v) and left %s on %s, which held %s; want it taken, holding %s",
							row.state, took, err, now, host, row.file, written)
					}
					if row.want == held && (err != nil || took || now != row.file.String()) {
						t.Fatalf("%s: record not held: claim gave %v (error %v) and left %s on %s; want it refused, holding %s as it was",
							row.state, took, err, now, host, row.file)
					}
				})
			default:
				dir := claimsDir(t)
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(dir, host)
				row.file.seed(t, path)
				err := Release(dir, host, row.releaser)
				now := claimFileAt(path)
				switch row.want {
				case released:
					if err != nil || now != "nothing" {
						t.Fatalf("%s: record not released: Release for %d gave %v and left %s on %s; want nil and nothing",
							row.state, row.releaser, err, now, host)
					}
				case kept:
					if err != nil || now != row.file.String() {
						t.Fatalf("%s: record not kept: Release for %d gave %v and left %s on %s; want nil and %s as it was",
							row.state, row.releaser, err, now, host, row.file)
					}
				case readFails:
					if !errors.Is(err, syscall.EISDIR) || now != row.file.String() {
						t.Fatalf("%s: read error not returned: Release for %d gave %v and left %s on %s; want the read's own error, EISDIR, and %s as it was",
							row.state, row.releaser, err, now, host, row.file)
					}
				}
			}
		})
	}
}

// claimWriteFailsDirEnv, set in the copy of this test binary that
// TestClaimRemovesItsRecordWhenWritingFails starts, names the claims directory the copy claims
// in with no file size left to write.
const claimWriteFailsDirEnv = "TESTPORT_CLAIM_WRITE_FAILS_DIR"

// writeFailsHost is the address that copy claims.
const writeFailsHost = "127.61.62.63"

// claimWriteFailedLine is what the copy prints once its claim failed at the write of its record
// with EFBIG, which a write past RLIMIT_FSIZE gets where SIGXFSZ is ignored.
const claimWriteFailedLine = "the write of the claim's record failed with EFBIG"

// A claim whose write of its record fails removes the record it created before it returns the
// write's error, so the failure leaves the claims directory as the claim found it. The test runs
// itself again (-test.run of its own name alone) with claimWriteFailsDirEnv set. That copy
// ignores SIGXFSZ and lowers its own RLIMIT_FSIZE to 0, so a write fails with EFBIG in the copy
// and in no other process; it claims writeFailsHost and requires the claim to fail at that write.
// This process then reads the directory the copy claimed in. Without a TestMain the copy still
// runs this test alone, and the copy starts no copy of its own.
func TestClaimRemovesItsRecordWhenWritingFails(t *testing.T) {
	t.Parallel()
	if dir := os.Getenv(claimWriteFailsDirEnv); dir != "" {
		claimWithNoFileSize(t, dir)
		return
	}
	dir := claimsDir(t)
	// The copy waits on nothing, so it gets no -timeout of its own (0): RunChild runs it on this
	// test's Context, which kills it where this test's waits give up.
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], 0, "^TestClaimRemovesItsRecordWhenWritingFails$", claimWriteFailsDirEnv+"="+dir)
	if err != nil || !strings.Contains(stdout, claimWriteFailedLine) {
		t.Fatalf("the copy that claims under RLIMIT_FSIZE=0 did not report its record's write failing with EFBIG (%v):\n%s\nstderr:\n%s", err, stdout, stderr)
	}
	path := filepath.Join(dir, writeFailsHost)
	if now := claimFileAt(path); now != "nothing" {
		t.Fatalf("the claim whose write failed with EFBIG left its newly created record %s, holding %s; want it removed", path, now)
	}
}

// claimWithNoFileSize is the copy's body: with SIGXFSZ ignored and RLIMIT_FSIZE at 0, so that a
// write to a file fails with EFBIG rather than ending the process, it claims writeFailsHost in
// dir, requires the claim to fail at the write of that address's record, and prints
// claimWriteFailedLine. It puts the limit back as it returns, so nothing the copy writes after
// the claim meets it.
func claimWithNoFileSize(t *testing.T, dir string) {
	t.Helper()
	signal.Ignore(syscall.SIGXFSZ)
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatalf("read RLIMIT_FSIZE: %v", err)
	}
	noFileSize := limit
	noFileSize.Cur = 0
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &noFileSize); err != nil {
		t.Fatalf("lower RLIMIT_FSIZE to 0: %v", err)
	}
	defer func() {
		if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
			t.Errorf("put RLIMIT_FSIZE back: %v", err)
		}
	}()
	_, err := ClaimFrom(dir, os.Getpid(), draws(t, writeFailsHost))
	path := filepath.Join(dir, writeFailsHost)
	var failed *fs.PathError
	if !errors.Is(err, syscall.EFBIG) || !errors.As(err, &failed) || failed.Op != "write" || failed.Path != path {
		t.Fatalf("ClaimFrom under RLIMIT_FSIZE=0 gave %v; want the write of its record %s to fail with EFBIG", err, path)
	}
	fmt.Println(claimWriteFailedLine)
}
