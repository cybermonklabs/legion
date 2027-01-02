#!/usr/bin/env bash
# run.sh <name>: starts one remote run of the part 2 fix and prints its verdict lines
set -uo pipefail
cd /legion/scratch/tmp/impl || exit 1
out=$PWD/alone/p2
env=//packages/envoy
new='^(TestAnUnarmedIntrospectionEndsAtFiveSecondsBeforeALateBrokerAnswers|TestTheLoginAsksWithWhatIsLeft|TestALoginsRefusalKeepsItsCause|TestGoogleAPIAccountsAndVMServicesAreIndependent|TestTheHubsLoginReadsWhyItIsRefused|TestTheHubsLoginsTimeBoundsTheQuestion|TestAGoogleAudienceWithNoGoogleCallerIsRefusedAtBoot)$'
shards=()
for n in $(seq 12); do shards+=("$env/cmd/cipherd:cipherd_test_shard_$n"); done
case $1 in
fix)
	ref=alone2-p2fix title="INFRA-9351 part 2 fixes"
	args=("$env/internal/ciphertoken:ciphertoken_test" "$env/internal/cipher/api:api_test" "$env/internal/cipher/config:config_test"
		"$env/internal/cipher/identity/google:google_test" "$env/cmd/cipher-refgen:cipher-refgen_test" //docs/site:broker_reference_test
		"$env/checks/dead-code:deadcode_test" "$env/checks/dead-code:unused_test" "$env/scripts:airlock_mutants_apply_test" //:gazelle_test)
	;;
cipherd) ref=alone2-p2fix title="INFRA-9351 part 2 fixes, cipherd" args=("${shards[@]}") ;;
redA)
	ref=alone2-p2redA title="INFRA-9351 part 2 fixes, new tests over the old code"
	args=("$env/internal/ciphertoken:ciphertoken_test" "$env/internal/cipher/api:api_test" "$env/internal/cipher/config:config_test" "${shards[@]}" --test-arg "-test.run=$new")
	;;
redB)
	ref=alone2-p2redB title="INFRA-9351 part 2 fixes, two faults in the login client"
	args=("$env/internal/ciphertoken:ciphertoken_test" "$env/internal/cipher/api:api_test" --test-arg "-test.run=$new")
	;;
next)
	ref=alone2-p2next title="INFRA-9351 part 2, the login refusal names its setting"
	args=("$env/internal/ciphertoken:ciphertoken_test" "$env/internal/cipher/api:api_test" "$env/cmd/cipher-refgen:cipher-refgen_test" //docs/site:broker_reference_test //docs/site:broker_refusals_test
		"$env/checks/dead-code:deadcode_test" "$env/checks/dead-code:unused_test" "$env/scripts:airlock_mutants_apply_test" //:gazelle_test "${shards[@]}")
	;;
next2)
	ref=alone2-p2next2 title="INFRA-9351 part 2, what waits for the next join"
	args=("$env/internal/ciphertoken:ciphertoken_test" "$env/internal/cipher/api:api_test" "$env/internal/cipher/oauth:oauth_test_shard_1" "$env/internal/cipher/oauth:oauth_test_shard_2" "$env/internal/cipher/oauth:oauth_test_shard_3" "$env/internal/cipher/oauthwire:oauthwire_test"
		"$env/cmd/cipher-refgen:cipher-refgen_test" //docs/site:broker_reference_test //docs/site:broker_refusals_test
		"$env/checks/dead-code:deadcode_test" "$env/checks/dead-code:unused_test" "$env/scripts:airlock_mutants_apply_test" //:gazelle_test "${shards[@]}")
	;;
redC)
	ref=alone2-p2redC title="INFRA-9351 part 2, the login refusal as it was"
	args=("$env/internal/cipher/api:api_test" --test-arg "-test.run=^TestTheHubsLoginReadsWhyItIsRefused$")
	;;
p13)
	ref=alone2-p13a title="INFRA-9351 part 13 A, envoy-login without the broker"
	args=("$env/internal/envoylogin:envoylogin_test" "$env/cmd/envoy-login:envoy-login_test" "$env/internal/cipher/natslogin:natslogin_test" "$env/cmd/cipherd:cipherd_envoy_login_test"
		"$env/cmd/cipher-refgen:cipher-refgen_test" //docs/site:broker_reference_test //docs/site:broker_refusals_test "$env/checks/dead-code:deadcode_test" "$env/checks/dead-code:unused_test" //:gazelle_test //:changelog_fragments_test)
	;;
p13k)
	ref=alone2-p13n title="INFRA-9351 part 13 A on part 6 of 13:00Z"
	args=("$env/internal/envoylogin:envoylogin_test" "$env/cmd/envoy-login:envoy-login_test" "$env/internal/cipher/natslogin:natslogin_test" "$env/cmd/cipherd:cipherd_envoy_login_test"
		"$env/cmd/cipher-refgen:cipher-refgen_test" //docs/site:broker_reference_test //docs/site:broker_refusals_test "$env/checks/dead-code:deadcode_test" "$env/checks/dead-code:unused_test" //:gazelle_test //:changelog_fragments_test "$env:go_vet_linux" "$env:go_vet_darwin")
	;;
p13r1)
	ref=alone2-p13r1 title="INFRA-9351 part 13 A, the setting does nothing"
	args=("$env/internal/envoylogin:envoylogin_test" "$env/cmd/cipherd:cipherd_envoy_login_test")
	;;
p13r2)
	ref=alone2-p13r2k title="INFRA-9351 part 13 A, the look lets everything pass"
	args=("$env/internal/envoylogin:envoylogin_test")
	;;
vetk)
	ref=alone2-p13k title="INFRA-9351 part 13 A, vet"
	args=("$env:go_vet_linux" "$env:go_vet_darwin")
	;;
p4a)
	ref=alone2-p4fix title="INFRA-9351 part 4, the repaired comparison"
	args=("$env/internal/cipher/signinlog:signinlog_test" "$env/cmd/envoy-admin:envoy-admin_test")
	;;
p4)
	ref=alone2-p4fix title="INFRA-9351 part 4, the repaired comparison, all labels"
	args=(//:changelog_fragments_test //:gazelle_test //docs/site:broker_reference_test //docs/site:broker_refusals_test //packages/envoy-client:typecheck //packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test //packages/envoy/cmd/cipherd:cipherd_nats_sets_both_cut_test //packages/envoy/cmd/cipherd:cipherd_nats_sets_cut_test //packages/envoy/cmd/cipherd:cipherd_nats_sets_test //packages/envoy/cmd/cipherd:cipherd_test_shard_1 //packages/envoy/cmd/cipherd:cipherd_test_shard_10 //packages/envoy/cmd/cipherd:cipherd_test_shard_11 //packages/envoy/cmd/cipherd:cipherd_test_shard_12 //packages/envoy/cmd/cipherd:cipherd_test_shard_2 //packages/envoy/cmd/cipherd:cipherd_test_shard_3 //packages/envoy/cmd/cipherd:cipherd_test_shard_4 //packages/envoy/cmd/cipherd:cipherd_test_shard_5 //packages/envoy/cmd/cipherd:cipherd_test_shard_6 //packages/envoy/cmd/cipherd:cipherd_test_shard_7 //packages/envoy/cmd/cipherd:cipherd_test_shard_8 //packages/envoy/cmd/cipherd:cipherd_test_shard_9 //packages/envoy/cmd/dispatch:dispatch_openapi_document_test //packages/envoy/cmd/dispatch:openapi_check //packages/envoy/cmd/dispatch:openapi_hooks_check //packages/envoy/cmd/envoy-admin:envoy-admin_test //packages/envoy/infra:go_vet_darwin //packages/envoy/internal/cipher/natscallout:natscallout_drops_test //packages/envoy/internal/cipher/natscallout:natscallout_test //packages/envoy/internal/cipher/signinlog:signinlog_test //packages/envoy/internal/dispatch/api/tests/routes:no_database_test //packages/envoy/scripts:airlock_mutants_apply_part_1_test //packages/envoy/scripts:airlock_mutants_apply_part_2_test //packages/envoy/scripts:airlock_mutants_apply_part_3_test //packages/envoy/scripts:airlock_mutants_apply_part_4_test //packages/envoy/scripts:airlock_mutants_apply_part_5_test //packages/envoy/scripts:airlock_mutants_apply_part_6_test //packages/envoy/scripts:airlock_mutants_apply_part_7_test //packages/envoy/scripts:airlock_mutants_apply_part_8_test //packages/envoy:go_vet_cipher_no_github //packages/envoy:go_vet_cipher_no_google //packages/envoy:go_vet_cipher_no_kubernetes //packages/envoy:go_vet_darwin //packages/envoy:go_vet_darwin_tag_sets //packages/envoy:go_vet_linux //packages/envoy:go_vet_linux_tag_sets //packages/envoy:go_vet_moto_cipher)
	;;
p4red)
	ref=alone2-p4red title="INFRA-9351 part 4, the new tests over the old comparison"
	args=("$env/internal/cipher/signinlog:signinlog_test" "$env/cmd/envoy-admin:envoy-admin_test" "$env/internal/cipher/natscallout:natscallout_test" --test-arg "-test.run=^(TestTheComparisonFindsEachDifference|TestSessionsThatWereNeverComparedAreNamed|TestEachExitCode|TestBothFormsOfALogRead|TestTheLogsOfTwoLoginsAreCompared|TestAnUnreadHoldStaysTheCauseOfTheRefusal|TestTheComparisonReadsTheCountOfSignInsWithoutALine)\$")
	;;
s4)
	ref=alone2-s4E6 title="INFRA-9351 small repairs 4"
	args=("$env/internal/cipher/natscallout:natscallout_test" "$env/internal/cipher/ends:ends_test" "$env/internal/cipher/enroll:enroll_test_shard_1" "$env/internal/cipher/enroll:enroll_test_shard_2" "$env/internal/cipher/enroll:enroll_test_shard_3"
		"$env/internal/cipher/api:api_test" "$env/internal/cipher/oauthstore:oauthstore_test" "${shards[@]}" "$env/cmd/cipherd:cipherd_connection_cut_test" "$env/cmd/cipherd:cipherd_ended_rights_test"
		"$env/cmd/cipherd:cipherd_nats_sets_cut_test" "$env/cmd/cipherd:cipherd_nats_sets_both_cut_test" "$env/cmd/cipherd:cipherd_loss_away_test" "$env/cmd/cipherd:cipherd_loss_notes_test" "$env/cmd/cipherd:cipherd_list_look_test"
		//:ci_required_guards_test //:ci_selector_documents_test //:ci_selector_dropped_tests_test //:ci_selector_names_test //:gazelle_test //:changelog_fragments_test
		//docs/site:broker_reference_test //docs/site:broker_refusals_test "$env/cmd/cipher-refgen:cipher-refgen_test" "$env/checks/dead-code:deadcode_test" "$env/checks/dead-code:unused_test"
		"$env:go_vet_linux" "$env:go_vet_darwin" "$env/scripts:airlock_mutants_apply_part_1_test" "$env/scripts:airlock_mutants_apply_part_2_test" "$env/scripts:airlock_mutants_apply_part_3_test" "$env/scripts:airlock_mutants_apply_part_4_test" "$env/scripts:airlock_mutants_apply_part_5_test" "$env/scripts:airlock_mutants_apply_part_6_test" "$env/scripts:airlock_mutants_apply_part_7_test" "$env/scripts:airlock_mutants_apply_part_8_test")
	;;
s4r1)
	ref=alone2-s4red1 title="INFRA-9351 small repairs 4, four faults"
	args=("$env/internal/cipher/natscallout:natscallout_test" "$env/internal/cipher/enroll:enroll_test_shard_1" "$env/internal/cipher/enroll:enroll_test_shard_2" "$env/internal/cipher/enroll:enroll_test_shard_3" "$env/internal/cipher/api:api_test" "${shards[@]}"
		--test-arg "-test.run=^(TestAnEndedPodHandsNothingOn.*|TestALookSaysHowManyEndsNoneHasFound|TestAnEndWhereNothingIsCutStandsAtTheRoutesAlone|TestLoginLengthDrawsFromTimeLeft)$")
	;;
s4r2)
	ref=alone2-s4red2 title="INFRA-9351 small repairs 4, the hand-over as it was"
	args=("$env/internal/cipher/enroll:enroll_test_shard_1" "$env/internal/cipher/enroll:enroll_test_shard_2" "$env/internal/cipher/enroll:enroll_test_shard_3")
	;;
ediag)
	ref=alone2-s4ediag title="INFRA-9351 small repairs 4, rounds of the hung read over the planted fault"
	args=("$env/cmd/cipherd:cipherd_ended_rights_test" --test-arg "-test.run=^TestAReadThatHangsHoldsUpNoOtherService$" --test-arg -test.v)
	;;
sel)
	ref=alone2-s4E6 title="INFRA-9351 small repairs 4, one label again"
	args=(//:ci_selector_dropped_tests_test)
	;;
selmain)
	ref=alone2-s4t3 title="INFRA-9351 small repairs 4, one label on its base"
	args=(//:ci_selector_dropped_tests_test)
	;;
last)
	ref=alone2-s4E6 title="INFRA-9351 small repairs 4, the stricter test"
	args=("$env/cmd/cipherd:cipherd_ended_rights_test" "$env:go_vet_linux" "$env/checks/dead-code:unused_test" "$env/cmd/cipherd:cipherd_nats_sets_cut_test" "${shards[@]}")
	;;
*) exit 2 ;;
esac
flags=()
for arg in "${args[@]}"; do case $arg in -*) flags+=("$arg") ;; *) flags+=(--bazel "$arg") ;; esac; done
cd w-lossj || exit 1
sha=$(git -C . rev-parse "refs/keep/$ref") || exit 1
LEGION_REMOTE_TEST_OWN_ACCOUNT=1 "$LEGION_REMOTE_TEST" --ref "$sha" --class build-nosandbox-spot --cpus 16 --mem 64Gi --work-disk 80Gi \
	--test-disk 12Gi --sandbox-mem 12Gi --title "$title" --out "$out/run-$1.log" "${flags[@]}" >"$out/run-$1.console" 2>&1
echo "exit $? of $1 at $sha"
grep -hoE '2027[0-9TZ]+-[0-9a-f]{12}-[0-9a-f]{4}' "$out/run-$1.console" | sort -u | sed -n 1,3p
grep -E '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|LEGION_REMOTE_TEST_EXIT|^ERROR|--- FAIL' "$out/run-$1.log" | sort -u | sed -n 1,80p
