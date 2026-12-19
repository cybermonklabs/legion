package pgmigratetest

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// SupersedeDriverBinary is the file a migration-only variant's directory (SupersedeOldDriver,
// SupersedeHeadDriver) holds its program in: Build names its output so, VerifyBuild requires it,
// and the supersede-fixture command and the two-build suite run it from there. It is a name in
// that directory, not a path, and no server variant holds it: landed and plain hold envoy-dispatch.
const SupersedeDriverBinary = "supersede-migrate"

// supersedeDriverTimeout bounds one run of a migration-only program.
const supersedeDriverTimeout = 10 * time.Minute

// DriverSteps are the steps (SupersedeSteps) that prepare the database url names, reached through
// db, with f's migration-only programs: old, the base's, and head, the candidate's, each the
// absolute path of a variant's SupersedeDriverBinary. Through runs old through the version it is
// given, or head where candidatePrefix is set, so the prefix is migrated with the candidate's own
// reader and real migrations; Head runs head over every migration it holds; Exec runs SQL on db.
// old may be empty where the history migrates no prefix. Each program runs in its own directory,
// with DATABASE_URL alone in its environment, for no more than 10 minutes. log takes one line for
// each run that succeeds, naming the side and commit whose program ran, its arguments, the line it
// printed and how long it took; a run that fails answers an error carrying what it printed.
// It verifies no build (SupersedeFixture.VerifyBuild is the caller's), chooses no history
// (PrepareSupersedeWitness takes the steps), opens no connection and starts no server.
func (f SupersedeFixture) DriverSteps(old, head string, candidatePrefix bool, url string, db Database, log func(line string)) SupersedeSteps {
	prefix, prefixSource := old, "the base "+f.Base.Commit
	if candidatePrefix {
		prefix, prefixSource = head, "the candidate "+f.Candidate.Commit
	}
	return SupersedeSteps{
		Through: func(ctx context.Context, version int) error {
			return runSupersedeDriver(ctx, log, prefixSource+"'s migration-only program", prefix, url, strconv.Itoa(version))
		},
		Head: func(ctx context.Context) error {
			return runSupersedeDriver(ctx, log, "the candidate "+f.Candidate.Commit+"'s migration-only program", head, url)
		},
		Exec: func(ctx context.Context, statement string) error {
			_, err := db.Exec(ctx, statement)
			return err
		},
	}
}

// runSupersedeDriver runs binary, the migration-only program what names, over url with arguments,
// in binary's own directory with DATABASE_URL alone in its environment, and hands log the line it
// printed.
func runSupersedeDriver(ctx context.Context, log func(string), what, binary, url string, arguments ...string) error {
	if !filepath.IsAbs(binary) {
		return fmt.Errorf("%s %q is no absolute path: it runs in its own directory", what, binary)
	}
	ctx, cancel := context.WithTimeout(ctx, supersedeDriverTimeout)
	defer cancel()
	command := exec.CommandContext(ctx, binary, arguments...)
	command.Dir, command.Env = filepath.Dir(binary), []string{"DATABASE_URL=" + url}
	started := time.Now()
	output, err := command.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %v: %w: %s", what, arguments, err, strings.TrimSpace(string(output)))
	}
	log(fmt.Sprintf("%s %v: %s (%s)", what, arguments, strings.TrimSpace(string(output)), time.Since(started).Round(time.Millisecond)))
	return nil
}
