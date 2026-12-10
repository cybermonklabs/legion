// Command refillrig is the Go half of scripts/e2e-refill.sh, the rig that proves on a real listener
// and a real NATS server that the listener keeps its copy of a bucket while it reads the bucket
// again, refuses its two list routes while it cannot stand behind that copy, and publishes no
// active-sessions sample while it refuses (INFRA-261). The script builds, starts and signals the
// processes; this command does what a shell cannot do quickly or exactly:
//
//   - seed writes session, interest and known-session records straight into their buckets, and
//     register writes session and interest records through the listener's own registration route
//     (POST /v1/interests/subscribe);
//   - recreate deletes a bucket and creates it again with the same stream config, then fills it,
//     and can write when each record of the fill was acknowledged, so a judge knows what the new
//     bucket held at any moment of a fill that a read overlapped;
//   - poll asks one list route, or /metrics, as fast as it answers until it is signalled, and writes
//     one line per answer saying which seeded records it held;
//   - await waits for a listener log line, and can signal a process the moment it appears (and
//     continue a stopped one a fixed time later);
//   - judge reads what the other commands wrote beside the listener's own log lines and prints the
//     scenario's verdict: PASS, FAIL <reason>, or INVALID <reason> when the run missed the window
//     it was meant to observe, which is never a pass;
//   - state writes the stream info of each bucket it names, as JSON;
//   - change makes the writes a resumed read replays after an outage (-phase outage), or writes two
//     session records and purges the session stream below the last of them (-phase gap), and
//     records each write's acknowledged revision;
//   - claims claims roles through the listener's claim route and, with -release, releases each
//     through the unsubscribe route, reading each claim and its marker back by a direct get;
//   - surface asks the listener's session and interest lists until they hold exactly what a resume
//     or restore phase expects, or its wait ends, and writes every answer;
//   - await-role-pass waits in the listener's log for a role marker collection that ended after a
//     cutoff or, from a listener build with no collector, two role reaper cycles after it;
//   - read-roles writes every message of the role bucket's stream, markers included;
//   - snapshot writes a stream's snapshot to a directory with its SHA-256, and restore restores it
//     from there after checking that hash;
//   - delete-stream deletes one of the two restored fixture streams, and account-keeper adds a
//     stream that prevents the last-stream directory cleanup while those two are replaced.
//
// Every record belongs to a named set: session id ses_refill_<set>_<index>, title
// "refill <set> <index> v<variant>" and directory /refill/<set>/v<variant>, in the session record
// and the interest row alike, so a poll tells which set a row is from and which version of it the
// listener answered: a session row by its title, an interest row by its directory, which the
// listener keeps from a registration. A set is written on the command line as
// name=count[:variant] (variant 1 by default), several separated by commas.
//
// Each file holds one of those roles: main.go dispatches the commands; records.go names a set's
// records and builds them; seed.go writes them straight into a bucket (seed, and recreate's fill),
// register.go through the listener's route (register), and recreate.go recreates a bucket and
// writes its fill log; poll.go polls a route and reads the polls back; await.go reads the
// listener's log and waits on it. live.go holds state, change, delete-stream and account-keeper,
// and the stream reads the other live commands share; live_claims.go holds claims;
// live_surface.go holds surface; live_observe.go holds await-role-pass and read-roles; snapshot.go
// holds snapshot and restore. judge.go holds what every judge shares: the expectation a list is
// held to, the verdict and the log lines the judges look for. judge_reread.go,
// judge_interrupt.go, judge_boot_outage.go, judge_recreate_live.go, judge_resume.go,
// judge_role_markers.go and judge_restore_restart.go hold one judge each, boot and outage together
// because they share their gauge checks.
//
// It is a test fixture, not a product, and lives under internal/testnats beside natsd, the server
// the script runs.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	commands := map[string]func([]string) error{
		"seed":            runSeed,
		"register":        runRegister,
		"recreate":        runRecreate,
		"poll":            runPoll,
		"await":           runAwait,
		"judge":           runJudge,
		"state":           runLiveState,
		"change":          runChange,
		"claims":          runClaims,
		"surface":         runSurface,
		"await-role-pass": runAwaitRolePass,
		"read-roles":      runReadRoles,
		"snapshot":        runSnapshot,
		"restore":         runRestore,
		"delete-stream":   runDeleteStream,
		"account-keeper":  runAccountKeeper,
	}
	run, ok := commands[os.Args[1]]
	if !ok {
		usage()
		os.Exit(2)
	}
	if err := run(os.Args[2:]); err != nil {
		fmt.Fprintf(os.Stderr, "refillrig %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: refillrig seed|register|recreate|poll|await|judge|state|change|claims|surface|await-role-pass|read-roles|snapshot|restore|delete-stream|account-keeper [flags]; refillrig <command> -h lists a command's flags")
}
