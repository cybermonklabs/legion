#!/usr/bin/env bash
# people-kept.sh: the tests of the two changes, each with its change taken out, and what a real broker logs and shows while its database is away
set -uo pipefail; cd packages/envoy || exit 90; ALL=0
t() { go test -tags testhooks -count="$1" -run "$2" "$3" >/tmp/kept.log 2>&1; }
shown() { grep -aE '^(ok|FAIL|panic)|^ *--- FAIL|_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+:|Error:|Messages:|does not contain' /tmp/kept.log | cut -c1-420 | head -"$1"; }
green() { if t 20 "$1" "$2"; then echo "KEPT_GREEN 20 times: $1"; else ALL=1; echo "KEPT_NOT_GREEN $1"; shown 12; fi; }
red() { # FILE SED PACKAGE TEST WORDS: with the change taken out TEST has to fail, and with WORDS
  cp "$1" /tmp/kept.orig; sed -i "$2" "$1"
  if cmp -s "$1" /tmp/kept.orig; then ALL=1; echo "KEPT_UNCHANGED $4"; return; fi
  echo "KEPT_WITHOUT $4"; diff /tmp/kept.orig "$1"
  if ! go vet -tags testhooks "$3" >/tmp/kept.log 2>&1; then ALL=1; echo "KEPT_NO_BUILD"; shown 8
  elif t 1 "$4" "$3"; then ALL=1; echo "KEPT_STILL_GREEN $4"
  elif grep -aqF "$5" /tmp/kept.log; then echo "KEPT_RED as expected"; shown 8
  else ALL=1; echo "KEPT_RED for another reason"; shown 20; fi
  cp /tmp/kept.orig "$1"
}
A=TestABurstOfQuestionsReusesTheConnectionsOfTheOneBefore; B=TestAPoolWithNoFreeConnectionShowsInEachFailedReadAndInTheMetrics
C=TestATokenRequestWithoutAPathLogsItsTimeAndItsPool; D=TestTheFirstRefusalForAPathHasTheNumbersOfItsRead; F=TestTheTimeOfEachCallCountsForItsRequest
G=TestAReadThatFailsSaysHowMuchTimeItHadAndWhatItsPoolDid; H=TestABrokerWithoutAHubCountsThePathsThatItReadsForTokens
green "^$A\$" ./internal/ciphertoken; green "^$B\$" ./cmd/cipherd; green "^$C\$" ./internal/cipher/oauth; green "^($D|TestARefusalForAPathIsLoggedWithItsSessionOnceAMinute)\$" ./internal/cipher/natscallout
green "^$F\$" ./internal/cipher/podperson; green "^$G\$" ./internal/cipher/sessionpath
red internal/ciphertoken/brokertoken.go 's/Transport: NewTransport(), //' ./internal/ciphertoken "^$A\$" 'connections were opened by the end of burst 1, want the 32'
red cmd/cipherd/session_paths_boot.go 's/^\t\treturn ended(err)$/\t\t_ = ended(err)\n\t\treturn err/' ./cmd/cipherd "^$B\$" 'want a read that ran out of time as an Unread'
red cmd/cipherd/session_paths_boot.go 's/^\tregistry\.NewGaugeGroupFunc(/\tmetrics.New().NewGaugeGroupFunc(/' ./cmd/cipherd "^$B\$" 'the metrics of the pool paths lack'
red cmd/cipherd/main.go '/^\twatchPathPool(registry, pathPool, login.Pool)$/d' ./cmd/cipherd "^$H\$" 'the metrics show the connections [], want'
red internal/cipher/oauth/session_path.go 's/unreadFields(ctx, err)\.\.\./unreadFields(ctx, nil).../' ./internal/cipher/oauth "^$C\$" "the line's pool_busy is <nil>, want 4"
red internal/cipher/natscallout/report.go 's/if errors\.As(r\.Cause, \&unread) {/if errors.As(nil, \&unread) {/' ./internal/cipher/natscallout "^$D\$" 'connection refused'
red internal/cipher/podperson/apiserver.go 's/NotePodClusterCall(time\.Since(began))/NotePodClusterCall(0 * time.Since(began))/' ./internal/cipher/podperson "^$F\$" 'count 0s for their request'
L=cmd/cipherd/login_reads_live_test.go; cp $L /tmp/kept.orig
sed -i '/^\t\t\ts := newPathStandOn(t, storetest\.URL(t), pathBuild("7s"))$/a\
\t\t\tt.Cleanup(func() {\
\t\t\t\tfor line := range strings.Lines(s.brokers[0].Log()) {\
\t\t\t\t\tif strings.Contains(line, "pool_busy") {\
\t\t\t\t\t\tt.Log("USED", line)\
\t\t\t\t\t}\
\t\t\t\t}\
\t\t\t})
/^\t\t\tp\.requireTokenWithoutAPath(t, 2\*time\.Second)$/a\
\t\t\tt.Log("USED", scrapeMetric(t, s.brokers[0].MetricsAddr(t), "broker_nats_path_pool_connections"), scrapeMetric(t, s.brokers[0].MetricsAddr(t), "broker_nats_path_pool_waits_total"))' $L
cmp -s $L /tmp/kept.orig && { ALL=1; echo KEPT_LIVE_UNCHANGED; }
go test -v -tags testhooks -count=1 -run '^TestAnOutageOfTheLoginsDatabaseShowsInTheCountOfItsReads$/^(refuses|hangs)$' ./cmd/cipherd >/tmp/kept.log 2>&1 || { ALL=1; echo KEPT_LIVE_FAILED; shown 12; }
grep -aE 'USED|^ *--- ' /tmp/kept.log | cut -c1-900; cp /tmp/kept.orig $L
cd ../..; F="nats-session-list-refuses-the-token-request nats-session-path-token-of-an-unread-path-as-legacy nats-session-list-stored-with-the-token-request nats-session-list-stored-without-a-count ${FAULTS:-}"
git status --short | head -5; bash wipcheck/why.sh $F 2>&1 | tail -40 | cut -c1-700; f=${PIPESTATUS[0]}; echo "KEPT_FAULTS_EXIT $f"; [ "$f" = 0 ] || ALL=1
echo "KEPT_EXIT $ALL"; exit $ALL
