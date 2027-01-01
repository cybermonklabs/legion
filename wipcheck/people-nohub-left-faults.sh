#!/usr/bin/env bash
# people-nohub-left-faults.sh: the ten faults of a copy without a hub, and two that stand in this script alone, each with the line that caught it; then the whole file's tests of such a copy with the fault that stores at the token
set -uo pipefail
M=packages/envoy/internal/cipher/sessionpath/testdata/mutants
cat > $M/nats-session-path-once-legacy-told-in-a-restore.patch <<'ONCE'
# nats-session-path-once-legacy-told-in-a-restore: during a restore a session that is stored on legacy is told its path.
# package: ./cmd/cipherd/
# must fail: TestDuringARestoreACopyWithoutAHubAnswersAsACopyAtTheHub/with-a-stored-path
--- a/packages/envoy/internal/cipher/sessionpath/store.go
+++ b/packages/envoy/internal/cipher/sessionpath/store.go
@@ -167,7 +167,7 @@
 	if r.Programs == nil && !r.Actor {
 		return Told{}, nil
 	}
-	if rules.Offer == Restoring {
+	if rules.Offer == Restoring && path != Legacy {
 		return Told{Problem: TryAgain}, nil
 	}
 	if path == "" {
ONCE
cat > $M/nats-session-path-once-refusal-without-a-name.patch <<'ONCE'
# nats-session-path-once-refusal-without-a-name: a start that is refused for want of the hub's address does not name the audience that needs it.
# package: ./internal/cipher/config/
# must fail: TestTheSessionPathsStandInForNoSettingOfTheHub/BROKER_NATS_K8S_AUDIENCE
# must fail: TestTheSessionPathsStandInForNoSettingOfTheHub/BROKER_NATS_GOOGLE_AUDIENCE
# package: ./cmd/cipherd/
# must fail: TestACopyWithoutAHubRefusesToStart/with-the-paths-and-a-key-of-the-hubs-logins
--- a/packages/envoy/internal/cipher/config/nats.go
+++ b/packages/envoy/internal/cipher/config/nats.go
@@ -102,8 +102,8 @@
 	}
 	if settings.URLs == nil {
 		needsTheHub := slices.DeleteFunc([]string{
-			"BROKER_NATS_SEED_FILE", "BROKER_NATS_ISSUER_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE",
-			"BROKER_NATS_K8S_AUDIENCE", "BROKER_NATS_GOOGLE_AUDIENCE", NATSAccountVariable, NATSClickHouseIssuerVariable,
+			"BROKER_NATS_SEED_FILE", "BROKER_NATS_XKEY_SEED_FILE",
+			NATSAccountVariable, NATSClickHouseIssuerVariable,
 		}, func(name string) bool { return strings.TrimSpace(getenv(name)) == "" })
 		return NATSCallout{}, fmt.Errorf("BROKER_NATS_URLS is not set, and these settings need the hub that it names: %s", strings.Join(needsTheHub, ", "))
 	}
ONCE
faults=(); for f in packages/envoy/internal/cipher/session{path,list}/testdata/mutants/*-no-hub-*.patch; do f=${f##*/}; faults+=("${f%.patch}"); done
printf 'LEFT_FAULT %s\n' "${faults[@]}"
bash wipcheck/people-nohub-faults.sh "${faults[@]}" nats-session-path-once-legacy-told-in-a-restore nats-session-path-once-refusal-without-a-name; rc=$?
for f in stored-at-the-token own-database; do
  patch -p1 --batch --forward -i "$M/nats-session-path-no-hub-$f.patch" || exit 1
  go -C packages/envoy test -tags testhooks -count=1 -v -timeout 20m -run 'TestACopyWithoutAHub|TestDuringARestoreACopy|TestACopyOpensThePools|TestASignInAtTheHubTakes' ./cmd/cipherd > /tmp/left.log 2>&1; printf 'LEFT_WHOLE_%s_EXIT %d\n' "$f" $?
  grep -E '^\s*--- |login_database_live_test\.go:[0-9]+: |^(ok|FAIL)' /tmp/left.log | cut -c1-400
  patch -R -p1 --batch -i "$M/nats-session-path-no-hub-$f.patch" || exit 1
done
printf 'LEFT_FAULTS_EXIT %d\n' "$rc"; exit "$rc"
