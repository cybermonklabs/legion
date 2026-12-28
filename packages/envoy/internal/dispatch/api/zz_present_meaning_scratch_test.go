package api

// SCRATCH for INFRA-9347; never committed to the delivery branch.

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// scratchBackendTicks reads utime+stime (clock ticks) of every backend of the test's database.
// A pid whose /proc entry cannot be read is reported, not counted as zero.
func scratchBackendTicks(t *testing.T, database *store.Store) (map[int]int64, []string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), "select pid from pg_stat_activity where datname = current_database()")
	if err != nil {
		t.Fatalf("SCRATCH list the database's backends: %v", err)
	}
	var pids []int
	for rows.Next() {
		var pid int
		if err := rows.Scan(&pid); err != nil {
			t.Fatalf("SCRATCH scan a backend pid: %v", err)
		}
		pids = append(pids, pid)
	}
	rows.Close()
	ticks, unread := map[int]int64{}, []string(nil)
	for _, pid := range pids {
		command, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if err != nil || !bytes.HasPrefix(command, []byte("postgres")) {
			unread = append(unread, fmt.Sprintf("%d: not this process's postgres backend (%q, %v)", pid, command, err))
			continue
		}
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			unread = append(unread, fmt.Sprintf("%d: %v", pid, err))
			continue
		}
		fields := strings.Fields(string(raw[bytes.LastIndexByte(raw, ')')+1:]))
		user, _ := strconv.ParseInt(fields[11], 10, 64)
		system, _ := strconv.ParseInt(fields[12], 10, 64)
		ticks[pid] = user + system
	}
	if len(ticks) == 0 {
		unread = append(unread, "no backend's CPU could be read: UNKNOWN")
	}
	return ticks, unread
}

func scratchBackendSeconds(before, after map[int]int64) float64 {
	var ticks int64
	for pid, now := range after {
		ticks += now - before[pid] // a backend that started in between counts from zero
	}
	return float64(ticks) / 100
}

func scratchProcessSeconds() float64 {
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	return time.Duration(usage.Utime.Nano() + usage.Stime.Nano()).Seconds()
}

// scratchPresentMeaning plans every read both ways in this one process: main's way (one
// connection, searchStatementPlans: three parses, two plans, in turn) and the head's way
// (presentMeaningPlans' readers, one PREPARE each), compares each plan's JSON byte for byte, and
// logs each way's wall time, this process's CPU and the database's backends' CPU.
func scratchPresentMeaning(t *testing.T, database *store.Store, reads []presentMeaningPlanRead) {
	t.Helper()
	ctx := context.Background()
	arguments := make([][]any, len(reads))
	for index, read := range reads {
		arguments[index] = read.arguments(t)
	}

	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("SCRATCH acquire main's connection: %v", err)
	}
	mainPlans := make([][]searchStatementPlan, len(reads))
	backendsBefore, unreadBefore := scratchBackendTicks(t, database)
	processBefore, began := scratchProcessSeconds(), time.Now()
	for index, read := range reads {
		mainPlans[index] = searchStatementPlans(t, connection, "scratch_main_"+strconv.Itoa(index), read.text, arguments[index])
	}
	mainWall, mainProcess := time.Since(began).Seconds(), scratchProcessSeconds()-processBefore
	backendsAfter, unreadAfter := scratchBackendTicks(t, database)
	mainBackends := scratchBackendSeconds(backendsBefore, backendsAfter)
	connection.Release()

	headReads := make([]presentMeaningPlanRead, len(reads))
	for index, read := range reads {
		headReads[index] = presentMeaningPlanRead{"scratch_head_" + strconv.Itoa(index), read.text, func(testing.TB) []any { return arguments[index] }}
	}
	backendsBefore, unreadHeadBefore := scratchBackendTicks(t, database)
	processBefore, began = scratchProcessSeconds(), time.Now()
	head := readPresentMeaningPlans(t, ctx, database, headReads)
	head.want(0, len(headReads))
	headPlans := make([][]searchStatementPlan, len(reads))
	for index := range headReads {
		headPlans[index] = head.take(t, index).plans
	}
	headWall, headProcess := time.Since(began).Seconds(), scratchProcessSeconds()-processBefore
	backendsAfter, unreadHeadAfter := scratchBackendTicks(t, database)
	headBackends := scratchBackendSeconds(backendsBefore, backendsAfter)

	compared, generic, custom, differ := 0, 0, 0, 0
	for index := range reads {
		if len(mainPlans[index]) != 2 || len(headPlans[index]) != 2 {
			t.Errorf("SCRATCH read %d: main read %d plans, head %d", index, len(mainPlans[index]), len(headPlans[index]))
			continue
		}
		for at := range 2 {
			want, got := mainPlans[index][at], headPlans[index][at]
			compared++
			if want.mode != got.mode || !bytes.Equal(want.plan, got.plan) {
				first := 0
				for first < len(want.plan) && first < len(got.plan) && want.plan[first] == got.plan[first] {
					first++
				}
				lo := max(0, first-160)
				t.Errorf("SCRATCH read %d (%s), %s/%s plan: JSON differs at byte %d (%d vs %d bytes):\nmain: %s\nhead: %s", index, reads[index].name,
					want.mode, got.mode, first, len(want.plan), len(got.plan), want.plan[lo:min(len(want.plan), first+160)], got.plan[lo:min(len(got.plan), first+160)])
				continue
			}
			if at == 0 {
				generic++
			} else {
				custom++
			}
		}
		if !bytes.Equal(mainPlans[index][0].plan, mainPlans[index][1].plan) {
			differ++
		}
	}
	if want := 2 * len(reads); compared != want || generic+custom != want {
		t.Errorf("SCRATCH compared %d plans and %d were equal, want all %d of %d reads", compared, generic+custom, want, len(reads))
	}
	t.Logf("SCRATCH JSON compare: %d reads, %d plans compared, %d generic and %d with-values plans byte-equal to main's; %d reads whose generic and with-values plans differ from each other",
		len(reads), compared, generic, custom, differ)
	t.Logf("SCRATCH main's way: wall %.2fs, this process's CPU %.2fs (every case of the binary), backends' CPU %.2fs", mainWall, mainProcess, mainBackends)
	t.Logf("SCRATCH head's way: wall %.2fs, this process's CPU %.2fs (every case of the binary), backends' CPU %.2fs, readers %d",
		headWall, headProcess, headBackends, min(runtime.GOMAXPROCS(0), presentMeaningPlanReaders))
	t.Logf("SCRATCH unread backends: %v %v %v %v", unreadBefore, unreadAfter, unreadHeadBefore, unreadHeadAfter)
}
