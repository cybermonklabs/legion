package delivery_test

import (
	"flag"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

const deliveryTestParallelism = 4

const lazyTemplatesEnv = "DISPATCH_TEST_LAZY_TEMPLATES"

var originTests = []string{
	"TestACutEditMadeBeforeAPushKeepsTheReadOfItsOwnHead",
	"TestAPeersEventOwesTheReadOfItsIssueOnlyWhereItCanChangeIt",
	"TestAReapprovalNoWritersOnlyReadReturnedLeavesItsHeadNotJudged",
	"TestARefreshOfADeletedForkStoresNoClaim",
	"TestAnUnsettledApprovalKeepsQueueAndStaleReadPrecedence",
	"TestTheSnapshotHoldsAPullRequestWithAPendingQueueMove",
	"TestWindowOnlyReadyPullRequestsHoldConflictingWork",
	"TestWindowReconcileFindsEveryOpenPullRequest",
	"TestWindowReconcileReadsAnUnreadPullRequestAgain",
	"TestWindowSnapshotCarriesPriorityAndRanksByTheBoardAlone",
	"TestWindowSnapshotCarriesTheForkFact",
	"TestWindowSnapshotCarriesTheQueueHead",
	"TestWindowSnapshotConsumesSelectedLayer",
	"TestWindowSnapshotReadsEachEffectiveRankAcrossProjects",
}

func TestMain(m *testing.M) {
	lazy, set := os.LookupEnv(lazyTemplatesEnv)
	if set && lazy != "1" {
		fmt.Fprintf(os.Stderr, "%s=%q is invalid; set 1 or leave it unset\n", lazyTemplatesEnv, lazy)
		os.Exit(1)
	}
	if err := flag.Set("test.parallel", strconv.Itoa(deliveryTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	var prepare []string
	if !set && shardMakesAnOrigin() {
		prepare = []string{"sha1"}
	}
	os.Exit(mergewindowtest.Run(func() int {
		return storetest.RunProcesses(0, 0, func(int) int { return testnats.Main(m) }, !set)
	}, prepare...))
}

func shardMakesAnOrigin() bool {
	if !flag.Parsed() {
		flag.Parse()
	}
	if flag.Lookup("test.list").Value.String() != "" || flag.Lookup("test.count").Value.String() == "0" {
		return false
	}
	path := os.Getenv("GO_TEST_SHARD_TESTS")
	if path == "" {
		return false
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		panic(fmt.Sprintf("read the tests of this shard from %s: %v", path, err))
	}
	shard := strings.Fields(string(contents))
	return slices.ContainsFunc(originTests, func(name string) bool { return slices.Contains(shard, name) })
}
