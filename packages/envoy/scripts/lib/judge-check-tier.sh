# shellcheck shell=bash
# packages/envoy/scripts/lib/judge-check-tier.sh
#
# Real-process verification checks a1 through a6 of the judge-tier verification document.
# Sourced by packages/envoy/scripts/judge-check.sh after lib/judge-check-controls.sh.

###############################################################################################
# a1: judge tier guidance, max-grant, admin, federation, service-owner, Azure, numeric audit
###############################################################################################

# a1_reset puts back the base tags of a1's fixture and has every broker reread it, so that the
# variant set after it changes the key's state and each broker logs that variant's refusal on a
# line of its own: a broker writes a refusal line when a secret becomes refused or is refused for
# another reason, and none for a reread that refuses it as before. It leaves the size of each
# broker log after that reread in A1_MARKS, in BROKER_LOGS' order: the offset the variant's
# refusal lines are read past (k8j_refusals_since), so no variant passes on an earlier one's line.
# A variant that loads reads no mark, so a1 resets only before a variant that is refused.
a1_reset() { # <store name> <base tags> <name>
	local log
	A1_MARKS=()
	step "a1: put back the base tags of $3" set_fake_tags "$1" "$2" || return 1
	k8j_reread "$3"
	for log in "${BROKER_LOGS[@]}"; do A1_MARKS+=("$(log_size "$log")"); done
}

# a1_tag_rules_without_azure appends tagRulesNoAzure to a control copy's policy.go: TagRules as the
# copy holds it, renamed, with its one Azure rule (azure-login at judge tier refused as
# azure-login-judge-tier) cut out and every other rule kept in its order. A call site the control
# points at it reads every rule but that one. It fails, naming why, unless the copy holds TagRules
# once and its Azure rule once.
a1_tag_rules_without_azure() { # <control tree>
	mutate_file "$1/internal/cipher/policy/policy.go" '
		my @f = /\nfunc TagRules\(t TagSet\) string \{\n.*?\n\}\n/sg;
		die "TagRules definitions != 1 (" . scalar(@f) . ")\n" unless @f == 1;
		(my $g = $f[0]) =~ s/\nfunc TagRules\(/\nfunc tagRulesNoAzure(/;
		my $n = ($g =~ s/\tif t\.Type == TypeAzureLogin && t\.Tier == TierJudge \{\n\t\treturn ReasonAzureLoginJudgeTier\n\t\}\n//g);
		die "TagRules Azure rule != 1 ($n)\n" unless $n == 1;
		$_ .= $g;'
}

check_a1() {
	expect "judge-tier guidance variants (absent, empty, whitespace-only, only format characters U+200B U+FEFF U+2060, 2001 code points) are refused with named reasons; 2000 code points loads and serves"
	expect "judge-tier max-grant variants (absent, 15m1s) are refused with judge-max-grant-required; 1s and 15m load and serve"
	expect "admin: true, anthropic-federation, and service-owned judge-tier sources are refused with admin-tier, type-human-tier, and service-owner-human-tier"
	expect "judge-tier azure-login source and judge-tier profile of an agent-tier azure-login source are each refused with azure-login-judge-tier alone; agent-tier source loads, direct release is refused by AzureLogin.Mint, and human-tier profile releases through the proxy"
	expect "a human-tier source carrying a stale numeric tag loads as human tier and is not judge-selected"
	expect "the classified source audit finds zero non-test/non-changelog matches for removed numeric-selector symbols or CLI flag, classifies every test-file match as a removal/absence assertion, and catches planted non-test readers and flags"
	expect "each negative control fails its named assertion and breaks the live broker check"

	start_stack
	stack_facts
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"a1 stand grant"}'

	local name="AIRLOCK_A1_TOKEN" suffix="airlock-a1-token"
	local store_id="${STACK_SECRETS_PREFIX}${suffix}"
	local g2000 g2001 base variant tags reason expected addr log ok i refusals seen entry
	g2000="$(perl -CS -e 'print "\x{00e9}" x 2000')"
	g2001="$(perl -CS -e 'print "\x{00e9}" x 2001')"
	base="$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant for a1 check","max-grant":"15m",proxy:"judged"}')"
	upsert_fake_secret "$store_id" "$base" "a1-fixture-value"

	# --- Guidance variants: absent, empty, whitespace-only, only format characters, 2000, 2001 ---
	# Each variant is a property of its own: format characters (zero-width space, the byte-order
	# mark and the word joiner) print nothing, so guidance of them alone is as blank as an empty one.
	local g_ok
	for variant in absent empty whitespace format 2000 2001; do
		case "$variant" in
		absent) tags="$(jq -c 'del(.guidance)' <<<"$base")"; reason="guidance-required" ;;
		empty) tags="$(jq -c '.guidance=""' <<<"$base")"; reason="guidance-required" ;;
		whitespace) tags="$(jq -c '.guidance=" \t\n\u2003\u00a0"' <<<"$base")"; reason="guidance-required" ;;
		format) tags="$(jq -c '.guidance="\u200b\ufeff\u2060"' <<<"$base")"; reason="guidance-required" ;;
		2000) tags="$(jq -c --arg g "$g2000" '.guidance=$g' <<<"$base")"; reason="" ;;
		2001) tags="$(jq -c --arg g "$g2001" '.guidance=$g' <<<"$base")"; reason="guidance-too-long" ;;
		esac
		g_ok=0
		if [ -n "$reason" ]; then
			a1_reset "$store_id" "$base" "$name" || g_ok=1
		fi
		step "a1: set the guidance-$variant tags of $name" set_fake_tags "$store_id" "$tags" || g_ok=1
		k8j_reread "$name"
		expected=""
		if [ -n "$reason" ]; then
			for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=false reason=$reason"; done
		else
			for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=true reason="; done
		fi
		ok=0
		[ "$K8J_ANSWERS" = "$expected" ] || ok=1
		seen=""
		for ((i = 0; i < ${#BROKER_API_ADDRS[@]}; i++)); do
			addr="${BROKER_API_ADDRS[i]}" log="${BROKER_LOGS[i]}"
			entry="$(k8j_judged "$name" "http://$addr")"
			if [ -n "$reason" ]; then
				refusals="$(k8j_refusals_since "$suffix" "$log" "${A1_MARKS[i]:-}")"
				seen="${seen:+$seen }$refusals"
				k8j_refused_alone "$refusals" "$reason" && [ "$entry" = null ] || ok=1
			else
				jq -e '.tier=="judge" and .max_grant=="15m0s"' <<<"$entry" >/dev/null || ok=1
			fi
		done
		observe "a1 guidance-$variant: $K8J_ANSWERS${seen:+; the refusals each broker logged since the reset: $seen}"
		[ "$ok" = 0 ] || g_ok=1
		assert "$g_ok" "guidance $variant is $([ -n "$reason" ] && echo "refused as $reason by every broker, whose log holds that refusal and no other since the reset, and absent from judge_keys" || echo "served by every broker as judge tier with its 15m cap")" "$K8J_ANSWERS"
	done

	# --- max-grant variants: absent, 1s, 15m, 15m1s ---
	local c_ok=0
	for variant in absent 1s 15m 15m1s; do
		case "$variant" in
		absent) tags="$(jq -c 'del(.["max-grant"])' <<<"$base")"; reason="judge-max-grant-required" ;;
		1s) tags="$(jq -c '.["max-grant"]="1s"' <<<"$base")"; reason="" ;;
		15m) tags="$(jq -c '.["max-grant"]="15m"' <<<"$base")"; reason="" ;;
		15m1s) tags="$(jq -c '.["max-grant"]="15m1s"' <<<"$base")"; reason="judge-max-grant-required" ;;
		esac
		if [ -n "$reason" ]; then
			a1_reset "$store_id" "$base" "$name" || c_ok=1
		fi
		set_fake_tags "$store_id" "$tags"
		k8j_reread "$name"
		expected=""
		if [ -n "$reason" ]; then
			for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=false reason=$reason"; done
		else
			for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=true reason="; done
		fi
		ok=0
		[ "$K8J_ANSWERS" = "$expected" ] || ok=1
		for ((i = 0; i < ${#BROKER_API_ADDRS[@]}; i++)); do
			addr="${BROKER_API_ADDRS[i]}" log="${BROKER_LOGS[i]}"
			entry="$(k8j_judged "$name" "http://$addr")"
			if [ -n "$reason" ]; then
				refusals="$(k8j_refusals_since "$suffix" "$log" "${A1_MARKS[i]:-}")"
				k8j_refused_alone "$refusals" "$reason" && [ "$entry" = null ] || ok=1
			else
				jq -e --arg want "$([ "$variant" = 1s ] && echo 1s || echo 15m0s)" '.tier=="judge" and .max_grant==$want' <<<"$entry" >/dev/null || ok=1
			fi
		done
		observe "a1 max-grant-$variant: $K8J_ANSWERS"
		[ "$ok" = 0 ] || c_ok=1
	done
	assert "$c_ok" "max-grant absent and 15m1s refused as judge-max-grant-required; 1s and 15m accepted" "cap variants checked across every broker"

	# --- Service-owned judge source, admin judge source, anthropic-federation judge source ---
	local svc_name="AIRLOCK_A1_SVC" svc_suffix="airlock-a1-svc"
	local svc_store="${STACK_SECRETS_PREFIX}${svc_suffix}"
	upsert_fake_secret "$svc_store" "$(jq -nc '{owner:"legion-daemon",tier:"judge",guidance:"grant service work","max-grant":"15m",proxy:"judged"}')" "a1-svc-value"
	k8j_reread "$svc_name"
	expected=""
	for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=false reason=service-owner-human-tier"; done
	local svc_ok=0
	[ "$K8J_ANSWERS" = "$expected" ] || svc_ok=1
	observe "a1 service-owned judge source: $K8J_ANSWERS"
	assert "$svc_ok" "service-owned judge-tier source is refused as service-owner-human-tier" "$K8J_ANSWERS"

	local admin_store="${STACK_SECRETS_PREFIX}airlock-admin-token" admin_orig
	admin_orig="$(jq -c --arg n "$admin_store" '.secrets[] | select(.name==$n) | .tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	set_fake_tags "$admin_store" "$(jq -c '. + {tier:"judge",guidance:"grant admin work","max-grant":"15m"}' <<<"$admin_orig")"
	k8j_reread "$AIRLOCK_ADMIN_SECRET"
	expected=""
	for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=false reason=admin-tier"; done
	local admin_ok=0
	[ "$K8J_ANSWERS" = "$expected" ] || admin_ok=1
	observe "a1 admin judge source: $K8J_ANSWERS"
	assert "$admin_ok" "admin: true with tier judge is refused as admin-tier" "$K8J_ANSWERS"

	local fed_store="${STACK_SECRETS_PREFIX}airlock-anthropic-kind" fed_orig
	fed_orig="$(jq -c --arg n "$fed_store" '.secrets[] | select(.name==$n) | .tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	# Omit admin: "true" so ReasonTypeHumanTier is the sole loader refusal.
	set_fake_tags "$fed_store" "$(jq -c 'del(.admin) + {tier:"judge",guidance:"grant federation work","max-grant":"15m"}' <<<"$fed_orig")"
	k8j_reread "$AIRLOCK_ANTHROPIC_KIND_SECRET"
	expected=""
	for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=false reason=type-human-tier"; done
	local fed_ok=0
	[ "$K8J_ANSWERS" = "$expected" ] || fed_ok=1
	observe "a1 anthropic-federation judge source (no admin tag): $K8J_ANSWERS"
	assert "$fed_ok" "anthropic-federation with tier judge is refused as type-human-tier" "$K8J_ANSWERS"

	# --- Azure shapes ---
	local az_src_store="${STACK_SECRETS_PREFIX}airlock-azure-login-source" az_src_orig az_src_val
	az_src_orig="$(jq -c --arg n "$az_src_store" '.secrets[] | select(.name==$n) | .tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	az_src_val="$(stored_value "$az_src_store")"

	# 1. Judge-tier azure-login source (otherwise valid, proxied, with guidance + 15m cap).
	local az_judge_name="AIRLOCK_A1_AZURE_JUDGED" az_judge_suffix="airlock-a1-azure-judged"
	A1_MARKS=()
	for log in "${BROKER_LOGS[@]}"; do A1_MARKS+=("$(log_size "$log")"); done
	upsert_fake_secret "${STACK_SECRETS_PREFIX}${az_judge_suffix}" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",type:"azure-login",proxy:"azure",guidance:"grant azure work","max-grant":"15m"}')" \
		"$az_src_val"
	k8j_reread "$az_judge_name"
	expected=""
	for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=false reason=azure-login-judge-tier"; done
	local az_src_ok=0
	[ "$K8J_ANSWERS" = "$expected" ] || az_src_ok=1
	seen=""
	for ((i = 0; i < ${#BROKER_API_ADDRS[@]}; i++)); do
		refusals="$(k8j_refusals_since "$az_judge_suffix" "${BROKER_LOGS[i]}" "${A1_MARKS[i]:-}")"
		seen="${seen:+$seen }$refusals"
		k8j_refused_alone "$refusals" azure-login-judge-tier || az_src_ok=1
	done
	observe "a1 judge-tier azure-login source: $K8J_ANSWERS; each broker log's refusals of it: $seen"
	assert "$az_src_ok" "judge-tier azure-login source is refused with azure-login-judge-tier alone" "$K8J_ANSWERS"

	# 2. Valid human-tier profile AIRLOCK_AZURE_LOGIN approved by person and released through proxy to stand-in Microsoft
	#    (run on the original generation=0 stack before any profile-generation bump).
	ask 15m "a1 human-tier azure profile release" AIRLOCK_AZURE_LOGIN
	local az_hum_id="$ASK_ID" az_hum_rec="$ASK_RECORD" az_hum_ok=0 az_hum_grant="" az_ms_code="" az_ms_body="" ms_delta=0
	if [ "$ASK_STATE" = pending ] && [ "$(deciding)" = false ] && [ -n "$az_hum_rec" ]; then
		sign_in "$AIRLOCK_APPROVER" a1-azure || az_hum_ok=1
		page_of "$az_hum_rec"
		[ "$PAGE_FORM" = yes ] && [ "$(post_key_decision "$az_hum_rec" approve)" = 303 ] || az_hum_ok=1
		az_hum_grant="$(request_grant "$az_hum_id")"
		if [ -n "$az_hum_grant" ]; then
			release "$az_hum_grant" AIRLOCK_AZURE_LOGIN
			if [ -n "$PROXY_PASSWORD" ] && [ -n "$PLACEHOLDER" ]; then
				local ms_mark az_ms_out az_tenant az_client az_assertion
				az_tenant="$(jq -er '.tenant_id' <<<"$PLACEHOLDER")"
				az_client="$(jq -er '.client_id' <<<"$PLACEHOLDER")"
				az_assertion="$(jq -er '.federated_token' <<<"$PLACEHOLDER")"
				ms_mark="$(records_count microsoft)"
				az_ms_out="$(curl -sS -o "$WORK_DIR/az-ms.out" -w '%{http_code}' --noproxy '' \
					--cacert "$AIRLOCK_CA_CERT_FILE" -K <(proxy_config "$PROXY_PASSWORD" "$PROXY_ADDR") \
					-X POST \
					--data-urlencode "grant_type=client_credentials" \
					--data-urlencode "client_id=$az_client" \
					--data-urlencode "client_assertion_type=urn:ietf:params:oauth:client-assertion-type:jwt-bearer" \
					--data-urlencode "client_assertion=$az_assertion" \
					--data-urlencode "scope=https://management.azure.com/.default" \
					"$AIRLOCK_MICROSOFT_URL/$az_tenant/oauth2/v2.0/token")"
				az_ms_code="$az_ms_out"
				ms_delta="$(records_since microsoft "$ms_mark")"
				az_ms_body="$(jq -c 'if has("access_token") then .access_token = ("<redacted; length=" + (.access_token | length | tostring) + ">") else . end' "$WORK_DIR/az-ms.out" 2>/dev/null || cat "$WORK_DIR/az-ms.out")"
				[ "$az_ms_code" = 200 ] && [ "$ms_delta" -ge 1 ] && jq -e '.access_token | type == "string" and length > 0' "$WORK_DIR/az-ms.out" >/dev/null || az_hum_ok=1
			else
				az_hum_ok=1
			fi
			agent-secrets revoke "$az_hum_grant" >/dev/null 2>&1 || true
		else
			az_hum_ok=1
		fi
	else
		az_hum_ok=1
	fi
	cancel_pending
	observe "a1 human-tier azure profile AIRLOCK_AZURE_LOGIN: grant=$az_hum_grant microsoft_token_status=${az_ms_code:-none} microsoft_calls=$ms_delta body='$az_ms_body'"
	assert "$az_hum_ok" "human-tier azure-login profile is approved by person and exchanges through proxy at stand-in Microsoft" "grant=$az_hum_grant status=${az_ms_code:-none}"

	# --- Stale numeric tag on human-tier key loads as human and is not judge-selected (generation=0 stack) ---
	local stale_name="AIRLOCK_A1_STALE_NUM" stale_suffix="airlock-a1-stale-num"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}${stale_suffix}" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"human",judge:"900",guidance:"guidance without judge tier",proxy:"judged"}')" \
		"a1-stale-value"
	k8j_reread "$stale_name"
	local stale_mark stale_asked stale_entry stale_ok=0
	stale_entry="$(k8j_judged "$stale_name")"
	stale_mark="$(records_count model)"
	ask 10m "a1 stale numeric tag check" "$stale_name"
	stale_asked="$(records_since model "$stale_mark")"
	[ "$ASK_STATE" = pending ] && [ "$(deciding)" = false ] && [ -n "$(page_url)" ] && [ "$stale_asked" = 0 ] && [ "$stale_entry" = null ] || stale_ok=1
	cancel_pending
	observe "a1 stale numeric tag on human key: state=$ASK_STATE deciding=$(deciding) asked=$stale_asked judge_keys=$stale_entry"
	assert "$stale_ok" "human-tier source with stale numeric tag loads as human and is not judge-selected" "state=$ASK_STATE deciding=$(deciding) asked=$stale_asked"

	# 3. Judge-tier profile of an agent-tier azure-login source (otherwise valid, with guidance + 15m cap).
	set_fake_tags "$az_src_store" "$(jq -c '. + {guidance:"grant azure profile","max-grant":"15m"}' <<<"$az_src_orig")"
	local az_prof_file="$WORK_DIR/a1-azure-judge-profiles.json"
	jq '.profiles += [{"name":"AIRLOCK_A1_AZURE_PROFILE","source":"AIRLOCK_AZURE_LOGIN_SOURCE","tier":"judge","maxGrant":"15m"}]' \
		"$AIRLOCK_PROFILES_FILE" >"$az_prof_file"
	start_gen_broker a1-azure-profile BROKER_PROFILES_FILE="$az_prof_file"
	local az_prof_reason az_prof_entry az_prof_ok=0
	az_prof_reason="$(jq -Rsr '[split("\n")[] | fromjson? | select(.message=="agent secret policy refused" and (.name=="profile:AIRLOCK_A1_AZURE_PROFILE" or .name=="AIRLOCK_A1_AZURE_PROFILE"))] | last | .reason // ""' "$EXTRA_LOG")"
	az_prof_entry="$(k8j_judged AIRLOCK_A1_AZURE_PROFILE "http://$EXTRA_API_ADDR")"
	[ "$az_prof_reason" = "azure-login-judge-tier" ] && [ "$az_prof_entry" = null ] || az_prof_ok=1
	observe "a1 judge-tier azure-login profile: log reason='$az_prof_reason', judge_keys=$az_prof_entry"
	assert "$az_prof_ok" "judge-tier profile of agent-tier azure-login source is refused with azure-login-judge-tier alone" "reason='$az_prof_reason', judge_keys=$az_prof_entry"
	stop_control_brokers

	# 4. Valid agent-tier azure-login source direct release refused by AzureLogin.Mint (not ErrServedOnlyAsProfiles).
	set_fake_tags "$az_src_store" "$az_src_orig"
	local az_direct_file="$WORK_DIR/a1-azure-direct-profiles.json"
	jq '.profiles = [.profiles[] | select(.source != "AIRLOCK_AZURE_LOGIN_SOURCE")]' "$AIRLOCK_PROFILES_FILE" >"$az_direct_file"
	start_gen_broker a1-azure-direct BROKER_PROFILES_FILE="$az_direct_file"
	ask 10m "a1 direct release of agent-tier azure source" "$AIRLOCK_AZURE_LOGIN_SOURCE"
	local az_direct_id="$ASK_ID" az_direct_rec="$ASK_RECORD" az_direct_state="$ASK_STATE"
	local az_direct_grant="" az_direct_code az_direct_body az_direct_ok=0
	# The stack's pod has no operator, so this person-owned agent source still
	# needs its owner's approval. An automatic grant would stop at the earlier
	# requests.Machine.release approval guard, not reach AzureLogin.Mint.
	if [ "$az_direct_state" = pending ] && [ -n "$az_direct_rec" ]; then
		sign_in "$AIRLOCK_APPROVER" a1-azure-direct || az_direct_ok=1
		page_of "$az_direct_rec"
		[ "$PAGE_FORM" = yes ] && [ "$(post_key_decision "$az_direct_rec" approve)" = 303 ] || az_direct_ok=1
		await_granted "$az_direct_id" 30
		az_direct_state="$AWAIT_STATE"
	fi
	az_direct_grant="$(request_grant "$az_direct_id")"
	if [ "$az_direct_state" = granted ] && [ -n "$az_direct_grant" ]; then
		local az_url="$AGENT_SECRETS_URL/v1/grants/$az_direct_grant/values" az_proof
		az_proof="$(agent-secrets sign --method POST --url "$az_url")"
		az_direct_code="$(curl -sS -o "$WORK_DIR/az-direct.out" -w '%{http_code}' -X POST -H "Proof: $az_proof" "$az_url")"
		az_direct_body="$(cat "$WORK_DIR/az-direct.out")"
		[ "$az_direct_code" != 200 ] &&
			contains "Azure login requires the configured human-tier secret" "$az_direct_body" &&
			! contains "served only through its profiles" "$az_direct_body" || az_direct_ok=1
		agent-secrets revoke "$az_direct_grant" >/dev/null 2>&1 || true
	else
		az_direct_ok=1
		az_direct_body="ask state=$az_direct_state err=$ASK_ERR"
	fi
	observe "a1 agent-tier azure-login direct release: state=$az_direct_state grant=$az_direct_grant values_code=${az_direct_code:-none} body='$az_direct_body'"
	assert "$az_direct_ok" "agent-tier azure-login source loads and direct release is refused by AzureLogin.Mint" "code=${az_direct_code:-none} body='$az_direct_body'"
	stop_control_brokers
	# --- Classified source audit ---
	local audit_ok=0
	if ! run_numeric_source_audit "$ENVOY_DIR" "$WORK_DIR/a1-audit"; then
		audit_ok=1
		observe "a1 source audit error: $AUDIT_ERROR"
	else
		observe "a1 source audit: non-test hits=$AUDIT_NONTEST_HITS, classified test-file hits=$AUDIT_TEST_HITS, unexpected test hits=$AUDIT_UNEXPECTED_TEST_HITS"
		if [ "$AUDIT_TEST_HITS" -gt 0 ]; then
			observe "a1 classified test-file hits: $(tr '\n' ' ' <"$WORK_DIR/a1-audit-test.txt")"
		fi
		[ "$AUDIT_NONTEST_HITS" = 0 ] && [ "$AUDIT_UNEXPECTED_TEST_HITS" = 0 ] || audit_ok=1
	fi
	assert "$audit_ok" "classified source audit finds zero non-test matches and only removal/absence test assertions" \
		"non-test=$AUDIT_NONTEST_HITS test=$AUDIT_TEST_HITS unexpected_test=$AUDIT_UNEXPECTED_TEST_HITS${AUDIT_ERROR:+ err=$AUDIT_ERROR}"
	local audit_clean_hits="$AUDIT_NONTEST_HITS"

	# --- Negative controls ---
	# Each control broker's reread is a step: the control reads what the broker served, so a
	# reread that did not happen is a FAIL line of its own and fails the control too.
	local reread_ok
	# 1. Remove guidance requirement: test fails AND broker loads guidance-absent source.
	set_fake_tags "$store_id" "$(jq -c 'del(.guidance)' <<<"$base")"
	if run_control_test_and_assert a1-no-guidance internal/cipher/policy/policy.go \
		'$n = s/if t\.Tier == TierJudge && blankGuidance\(t\.Guidance\) \{/if false \&\& t.Tier == TierJudge \&\& blankGuidance(t.Guidance) {/g; die "guidance seam != 1\n" unless $n == 1;' \
		internal/cipher/policy '^TestJudgeTierRequiresGuidanceAndExplicitCap$/^guidance-absent$' 'want guidance-required for guidance' \
		"negative control (a1): removing guidance check fails TestJudgeTierRequiresGuidanceAndExplicitCap/guidance-absent"; then
		if start_control_broker a1-no-guidance "$CONTROL_TREE"; then
			reread_ok=0
			step "a1: reread $name on the a1-no-guidance control broker" reread_addr "$EXTRA_API_ADDR" "$name" || reread_ok=1
			control "a1-no-guidance broker reread of guidance-absent $name: code=$REREAD_CODE served=$REREAD_SERVED reason=$REREAD_REASON"
			assert "$([ "$reread_ok" = 0 ] && [ "$REREAD_SERVED" = true ] && echo 0 || echo 1)" \
				"negative control (a1): removing guidance check lets the control broker load the guidance-absent source" \
				"served=$REREAD_SERVED reason=$REREAD_REASON"
			stop_control_brokers
		else
			fail "negative control (a1): guidance-absent control broker failed to build"
		fi
	fi

	# 2. Remove max-grant requirement: test fails AND broker loads cap-absent source.
	set_fake_tags "$store_id" "$(jq -c 'del(.["max-grant"])' <<<"$base")"
	if run_control_test_and_assert a1-no-cap internal/cipher/policy/policy.go \
		'$n = s/if t\.Tier == TierJudge && \(t\.MaxGrant < time\.Second \|\| t\.MaxGrant > MaxJudgeGrant\) \{/if t.Tier == TierJudge && t.MaxGrant > MaxJudgeGrant {/g; die "cap-presence seam != 1\n" unless $n == 1;' \
		internal/cipher/policy '^TestJudgeTierRequiresGuidanceAndExplicitCap$/^cap-absent$' 'judge-max-grant-required' \
		"negative control (a1): removing max-grant requirement fails TestJudgeTierRequiresGuidanceAndExplicitCap/cap-absent"; then
		if start_control_broker a1-no-cap "$CONTROL_TREE"; then
			reread_ok=0
			step "a1: reread $name on the a1-no-cap control broker" reread_addr "$EXTRA_API_ADDR" "$name" || reread_ok=1
			control "a1-no-cap broker reread of cap-absent $name: code=$REREAD_CODE served=$REREAD_SERVED reason=$REREAD_REASON"
			assert "$([ "$reread_ok" = 0 ] && [ "$REREAD_SERVED" = true ] && echo 0 || echo 1)" \
				"negative control (a1): removing max-grant requirement lets the control broker load the cap-absent source" \
				"served=$REREAD_SERVED reason=$REREAD_REASON"
			stop_control_brokers
		else
			fail "negative control (a1): cap-absent control broker failed to build"
		fi
	fi

	# 3. Remove 15-minute bound: test fails AND broker loads 15m1s source.
	set_fake_tags "$store_id" "$(jq -c '.["max-grant"]="15m1s"' <<<"$base")"
	if run_control_test_and_assert a1-no-15m internal/cipher/policy/policy.go \
		'$n = s/if t\.Tier == TierJudge && \(t\.MaxGrant < time\.Second \|\| t\.MaxGrant > MaxJudgeGrant\) \{/if t.Tier == TierJudge && t.MaxGrant < time.Second {/g; die "15m-bound seam != 1\n" unless $n == 1;' \
		internal/cipher/policy '^TestJudgeTierRequiresGuidanceAndExplicitCap$/^cap-15m1s$' 'judge-max-grant-required' \
		"negative control (a1): removing 15-minute bound fails TestJudgeTierRequiresGuidanceAndExplicitCap/cap-15m1s"; then
		if start_control_broker a1-no-15m "$CONTROL_TREE"; then
			reread_ok=0
			step "a1: reread $name on the a1-no-15m control broker" reread_addr "$EXTRA_API_ADDR" "$name" || reread_ok=1
			control "a1-no-15m broker reread of 15m1s $name: code=$REREAD_CODE served=$REREAD_SERVED reason=$REREAD_REASON"
			assert "$([ "$reread_ok" = 0 ] && [ "$REREAD_SERVED" = true ] && echo 0 || echo 1)" \
				"negative control (a1): removing 15-minute bound lets the control broker load the 15m1s source" \
				"served=$REREAD_SERVED reason=$REREAD_REASON"
			stop_control_brokers
		else
			fail "negative control (a1): 15m-bound control broker failed to build"
		fi
	fi

	# 4. Remove service-owner refusal: test fails AND broker loads service-owned judge source.
	use_control_tree a1-no-svc-owner
	local svc_ctrl="$CONTROL_TREE" svc_ctrl_ok=0
	copy_envoy_tree "$svc_ctrl"
	mutate_file "$svc_ctrl/internal/cipher/policy/policy.go" \
		'$n = s/if t\.Owner != "" && ownershipOf\(t\.Owner\) == ownerService && t\.Tier != TierAgent \{/if false \&\& t.Owner != "" \&\& ownershipOf(t.Owner) == ownerService \&\& t.Tier != TierAgent {/g; die "policy service-owner seam != 1\n" unless $n == 1;' &&
		mutate_file "$svc_ctrl/internal/cipher/policy/load.go" \
			'$n = s/if s\.Owner != "" && s\.ownership == ownerService && s\.Tier != TierAgent \{/if false \&\& s.Owner != "" \&\& s.ownership == ownerService \&\& s.Tier != TierAgent {/g;
			 die "load service-owner seam != 1 ($n)\n" unless $n == 1;' || svc_ctrl_ok=1
	if [ "$svc_ctrl_ok" = 0 ]; then
		local svc_rc=0
		run_named_go_test "$svc_ctrl" internal/cipher/policy '^TestServiceOwnedApprovalTierIsRefused$' "$WORK_DIR/ctrl-a1-svc.log" || svc_rc=$?
		assert "$(go_test_failed_assertion "$svc_rc" "$WORK_DIR/ctrl-a1-svc.log" 'want service-owned approval tier refused' && echo 0 || echo 1)" \
			"negative control (a1): removing service-owner refusal fails TestServiceOwnedApprovalTierIsRefused on its reason ('want service-owned approval tier refused')" \
			"exit=$svc_rc — $(go_test_summary "$WORK_DIR/ctrl-a1-svc.log")"
		if start_control_broker a1-no-svc-owner "$svc_ctrl"; then
			reread_ok=0
			step "a1: reread $svc_name on the a1-no-svc-owner control broker" reread_addr "$EXTRA_API_ADDR" "$svc_name" || reread_ok=1
			control "a1-no-svc-owner broker reread of $svc_name: served=$REREAD_SERVED reason=$REREAD_REASON"
			assert "$([ "$reread_ok" = 0 ] && [ "$REREAD_SERVED" = true ] && echo 0 || echo 1)" \
				"negative control (a1): removing service-owner refusal lets the control broker load the service-owned judge source" \
				"served=$REREAD_SERVED reason=$REREAD_REASON"
			stop_control_brokers
		else
			fail "negative control (a1): service-owner control broker failed to build"
		fi
	else
		fail "negative control (a1): service-owner control seam did not match — UNKNOWN"
	fi

	# 5. The Azure rule taken out of the tag rules the source load reads, and every other rule left
	#    in. TagRules answers its first refusal, and the Azure rule comes before the cap, requesters
	#    and guidance rules, so a control that only passed over the Azure reason would read none of
	#    them and could not show that the fixture fails on that reason alone. The copy's source load
	#    calls tagRulesNoAzure, TagRules less that one rule (a1_tag_rules_without_azure): the source
	#    subtest fails, and the control broker serves the judge-tier azure-login source that every
	#    stack broker refused as azure-login-judge-tier alone (above), its reread naming no reason.
	use_control_tree a1-no-azure-source
	local azs_ctrl="$CONTROL_TREE" azs_ok=0 azs_rc=0
	local azs_sentence="negative control (a1): with only the Azure rule out of the tag rules the source load reads, the control broker serves the judge-tier azure-login source and refuses it for no other reason"
	copy_envoy_tree "$azs_ctrl"
	{ a1_tag_rules_without_azure "$azs_ctrl" &&
		mutate_file "$azs_ctrl/internal/cipher/policy/load.go" \
			'$n = s/return TagRules\(rules\)/return tagRulesNoAzure(rules)/g; die "load tag-rules seam != 1 ($n)\n" unless $n == 1;'; } \
		2>"$WORK_DIR/ctrl-a1-azure-source-mutate.err" || azs_ok=1
	if [ "$azs_ok" != 0 ]; then
		control "UNKNOWN (a1-no-azure-source): the seams did not match: $(tr '\n' ' ' <"$WORK_DIR/ctrl-a1-azure-source-mutate.err")"
		fail "$azs_sentence — UNKNOWN, the seams did not match"
	else
		run_named_go_test "$azs_ctrl" internal/cipher/policy '^TestAJudgeTierAzureLoginKeyIsRefused$/^source$' "$WORK_DIR/ctrl-a1-azure-source.log" || azs_rc=$?
		control "a1-no-azure-source (TestAJudgeTierAzureLoginKeyIsRefused/source): exit=$azs_rc — $(go_test_summary "$WORK_DIR/ctrl-a1-azure-source.log")"
		assert "$(go_test_failed_assertion "$azs_rc" "$WORK_DIR/ctrl-a1-azure-source.log" 'want Azure-specific judge refusal' && echo 0 || echo 1)" \
			"negative control (a1): taking the Azure rule out of the source load's tag rules fails TestAJudgeTierAzureLoginKeyIsRefused/source on 'want Azure-specific judge refusal'" "exit=$azs_rc"
		if start_control_broker a1-no-azure-source "$azs_ctrl"; then
			reread_ok=0
			step "a1: reread $az_judge_name on the a1-no-azure-source control broker" reread_addr "$EXTRA_API_ADDR" "$az_judge_name" || reread_ok=1
			control "a1-no-azure-source broker reread of $az_judge_name: code=$REREAD_CODE served=$REREAD_SERVED reason='$REREAD_REASON'"
			assert "$([ "$reread_ok" = 0 ] && [ "$REREAD_SERVED" = true ] && [ -z "$REREAD_REASON" ] && echo 0 || echo 1)" \
				"$azs_sentence, so the stack's refusal of it was the Azure rule's alone" \
				"served=$REREAD_SERVED reason='$REREAD_REASON'"
			stop_control_brokers
		else
			fail "negative control (a1): Azure source control broker failed to build"
		fi
	fi

	# 6. The Azure rule taken out of the tag rules a profile's effective policy reads, every other
	#    rule left in, as control 5 does for the source: the profile subtest fails, and the control
	#    broker serves the judge-tier azure-login profile that the head's broker refused as
	#    azure-login-judge-tier (above), with no refusal line of it in the control broker's log.
	set_fake_tags "$az_src_store" "$(jq -c '. + {guidance:"grant azure profile","max-grant":"15m"}' <<<"$az_src_orig")"
	use_control_tree a1-no-azure-profile
	local azp_ctrl="$CONTROL_TREE" azp_ok=0 azp_rc=0
	local azp_sentence="negative control (a1): with only the Azure rule out of the tag rules a profile's effective policy reads, the control broker serves the judge-tier azure-login profile and refuses it for no other reason"
	copy_envoy_tree "$azp_ctrl"
	{ a1_tag_rules_without_azure "$azp_ctrl" &&
		mutate_file "$azp_ctrl/internal/cipher/policy/profileset.go" \
			'$n = s/if reason := TagRules\(effective\.tagSet\(\)\); reason != "" \{/if reason := tagRulesNoAzure(effective.tagSet()); reason != "" {/g; die "profile tag-rules seam != 1 ($n)\n" unless $n == 1;'; } \
		2>"$WORK_DIR/ctrl-a1-azure-profile-mutate.err" || azp_ok=1
	if [ "$azp_ok" != 0 ]; then
		control "UNKNOWN (a1-no-azure-profile): the seams did not match: $(tr '\n' ' ' <"$WORK_DIR/ctrl-a1-azure-profile-mutate.err")"
		fail "$azp_sentence — UNKNOWN, the seams did not match"
	else
		run_named_go_test "$azp_ctrl" internal/cipher/policy '^TestAJudgeTierAzureLoginKeyIsRefused$/^profile$' "$WORK_DIR/ctrl-a1-azure-profile.log" || azp_rc=$?
		control "a1-no-azure-profile (TestAJudgeTierAzureLoginKeyIsRefused/profile): exit=$azp_rc — $(go_test_summary "$WORK_DIR/ctrl-a1-azure-profile.log")"
		assert "$(go_test_failed_assertion "$azp_rc" "$WORK_DIR/ctrl-a1-azure-profile.log" 'azure-login-judge-tier|Azure-specific' && echo 0 || echo 1)" \
			"negative control (a1): taking the Azure rule out of a profile's tag rules fails TestAJudgeTierAzureLoginKeyIsRefused/profile" "exit=$azp_rc"
		if start_control_broker a1-no-azure-profile "$azp_ctrl" BROKER_PROFILES_FILE="$az_prof_file"; then
			local ctrl_az_prof ctrl_az_refusals
			ctrl_az_prof="$(k8j_judged AIRLOCK_A1_AZURE_PROFILE "http://$EXTRA_API_ADDR")"
			ctrl_az_refusals="$(jq -Rsc '[split("\n")[] | fromjson? | select(.message=="agent secret policy refused" and (.name=="profile:AIRLOCK_A1_AZURE_PROFILE" or .name=="AIRLOCK_A1_AZURE_PROFILE")) | .reason // ""]' "$EXTRA_LOG")"
			control "a1-no-azure-profile broker judge_keys[AIRLOCK_A1_AZURE_PROFILE]=$ctrl_az_prof; its log's refusals of the profile: ${ctrl_az_refusals:-unread}"
			assert "$(jq -e '.tier=="judge"' <<<"$ctrl_az_prof" >/dev/null 2>&1 && [ "$ctrl_az_refusals" = '[]' ] && echo 0 || echo 1)" \
				"$azp_sentence, so the head's refusal of it was the Azure rule's alone" \
				"judge_keys=$ctrl_az_prof refusals=${ctrl_az_refusals:-unread}"
			stop_control_brokers
		else
			fail "negative control (a1): Azure profile control broker failed to build"
		fi
	fi
	set_fake_tags "$az_src_store" "$az_src_orig"

	# 7. Admin loader-guard removal control (shared with a4/k10g).
	use_control_tree a1-admin
	local adm_ctrl="$CONTROL_TREE"
	if k10g_control_tree "$adm_ctrl"; then
		local adm_rc=0
		run_named_go_test "$adm_ctrl" internal/cipher/policy '^TestAdminCap$/^judge$' "$WORK_DIR/ctrl-a1-admin.log" || adm_rc=$?
		assert "$(go_test_failed_assertion "$adm_rc" "$WORK_DIR/ctrl-a1-admin.log" 'judge admin refusal = .*; want admin-tier' && echo 0 || echo 1)" \
			"negative control (a1): removing admin judge-tier guard fails TestAdminCap/judge on its reason" "exit=$adm_rc"
		if start_control_broker a1-no-admin "$adm_ctrl"; then
			local adm_served adm_id adm_held adm_state
			adm_served="$(k8j_judged "$AIRLOCK_ADMIN_SECRET" "http://$EXTRA_API_ADDR" | jq -r '.tier // ""')"
			ask 15m "a1 admin control" "$AIRLOCK_ADMIN_SECRET"
			adm_id="$ASK_ID" adm_held="$(deciding)"
			[ -n "$adm_id" ] && await_granted "$adm_id" 60
			adm_state="${AWAIT_STATE:-none}"
			control "a1-no-admin control broker: served tier='$adm_served' held='$adm_held' state='$adm_state'"
			assert "$([ "$adm_served" = judge ] && [ "$adm_held" = true ] && [ "$adm_state" = granted ] && echo 0 || echo 1)" \
				"negative control (a1): removing admin judge-tier and runtime guards loads, holds and grants judge-tier admin fixture" \
				"tier='$adm_served' held='$adm_held' state='$adm_state'"
			cancel_pending
			stop_control_brokers
		else
			fail "negative control (a1): admin control broker failed to build"
		fi
	else
		fail "negative control (a1): admin control seam did not match — UNKNOWN"
	fi
	set_fake_tags "$admin_store" "$admin_orig"

	# 8. Anthropic-federation loader-guard removal control.
	use_control_tree a1-fed
	local fed_ctrl="$CONTROL_TREE" fed_ctrl_ok=0
	copy_envoy_tree "$fed_ctrl"
	mutate_file "$fed_ctrl/internal/cipher/policy/policy.go" \
		'$n1 = s/if t\.Type == TypeAnthropicFederation && t\.Tier != TierHuman \{/if t.Type == TypeAnthropicFederation && t.Tier != TierHuman && t.Tier != TierJudge {/g;
		 $n2 = s/return secret\.Admin \|\| secret\.Type\(\) == TypeAnthropicFederation/return secret.Admin/g;
		 die "fed policy seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' &&
		mutate_file "$fed_ctrl/internal/cipher/policy/requesters.go" \
			'$n = s/case len\(services\) > 0 && t\.Tier != TierHuman:/case len(services) > 0 && t.Tier != TierHuman && !(t.Type == TypeAnthropicFederation && t.Tier == TierJudge):/g;
			 die "fed requester seam != 1\n" unless $n == 1;' || fed_ctrl_ok=1
	if [ "$fed_ctrl_ok" = 0 ]; then
		local fed_rc=0
		run_named_go_test "$fed_ctrl" internal/cipher/policy '^TestTheFederationTypeTakesTheServiceAccountTypesPolicyFields$/^judge$' "$WORK_DIR/ctrl-a1-fed.log" || fed_rc=$?
		assert "$(go_test_failed_assertion "$fed_rc" "$WORK_DIR/ctrl-a1-fed.log" 'judge: TagRules = .*, want "type-human-tier"' && echo 0 || echo 1)" \
			"negative control (a1): removing federation judge-tier guard fails TestTheFederationTypeTakesTheServiceAccountTypesPolicyFields/judge" "exit=$fed_rc"
		if start_control_broker a1-no-fed "$fed_ctrl"; then
			local fed_served fed_id fed_held fed_state
			fed_served="$(k8j_judged "$AIRLOCK_ANTHROPIC_KIND_SECRET" "http://$EXTRA_API_ADDR" | jq -r '.tier // ""')"
			ask 15m "a1 federation control" "$AIRLOCK_ANTHROPIC_KIND_SECRET"
			fed_id="$ASK_ID" fed_held="$(deciding)"
			[ -n "$fed_id" ] && await_granted "$fed_id" 60
			fed_state="${AWAIT_STATE:-none}"
			control "a1-no-fed control broker: served tier='$fed_served' held='$fed_held' state='$fed_state'"
			assert "$([ "$fed_served" = judge ] && [ "$fed_held" = true ] && [ "$fed_state" = granted ] && echo 0 || echo 1)" \
				"negative control (a1): removing federation judge-tier, service-requester and runtime guards loads, holds and grants judge-tier federation fixture" \
				"tier='$fed_served' held='$fed_held' state='$fed_state'"
			cancel_pending
			stop_control_brokers
		else
			fail "negative control (a1): federation control broker failed to build"
		fi
	else
		fail "negative control (a1): federation control seam did not match — UNKNOWN"
	fi
	set_fake_tags "$fed_store" "$fed_orig"

	# 9. Restore a numeric reader letting judge: 900 choose the judge -> TestNumericJudgeTagChoosesNothing fails.
	use_control_tree a1-numeric
	local num_ctrl="$CONTROL_TREE" num_ctrl_ok=0
	copy_envoy_tree "$num_ctrl"
	mutate_file "$num_ctrl/internal/cipher/policy/load.go" \
		'$n = s/s\.Guidance = tags\[TagGuidance\]/s.Guidance = tags[TagGuidance]\n\tif tags["judge"] == "900" { s.Tier = TierJudge; s.MaxGrant = 15 * time.Minute }/g; die "numeric restore seam != 1\n" unless $n == 1;' || num_ctrl_ok=1
	if [ "$num_ctrl_ok" = 0 ]; then
		local num_rc=0
		run_named_go_test "$num_ctrl" internal/cipher/requests '^TestNumericJudgeTagChoosesNothing$' "$WORK_DIR/ctrl-a1-num.log" || num_rc=$?
		control "a1-numeric-restore: exit=$num_rc — $(go_test_summary "$WORK_DIR/ctrl-a1-num.log")"
		assert "$(go_test_failed_assertion "$num_rc" "$WORK_DIR/ctrl-a1-num.log" 'numeric tag selected something: .*JudgeDeciding:true' && echo 0 || echo 1)" \
			"negative control (a1): restoring a numeric judge: 900 reader fails TestNumericJudgeTagChoosesNothing with the request held for the judge ('numeric tag selected something: ... JudgeDeciding:true')" "exit=$num_rc"
	else
		fail "negative control (a1): numeric restore seam did not match — UNKNOWN"
	fi

	# 10. Source audit negative control: plant, as code and not as comments, a reader of the removed
	#     numeric tag and a check of the removed CLI flag in a disposable copy, and require the audit
	#     to print each planted line whole, at its own line number, beside the hits the tree held.
	use_control_tree a1-audit
	local aud_ctrl="$CONTROL_TREE" aud_ctrl_ok=0 aud_flag_word='--'"judge" aud_reader aud_flag aud_reader_at aud_flag_at
	aud_reader="func plantedNumericReader(tags map[string]string) string { return tags[Tag""Judge] }"
	aud_flag="func plantedJudgeFlag(args []string) bool { return slices.Contains(args, \"$aud_flag_word\") }"
	copy_envoy_tree "$aud_ctrl"
	printf '\n%s\n' "$aud_reader" >>"$aud_ctrl/internal/cipher/policy/policy.go"
	printf '\n%s\n' "$aud_flag" >>"$aud_ctrl/cmd/cipher/secret.go"
	aud_reader_at="$(grep -nxF -- "$aud_reader" "$aud_ctrl/internal/cipher/policy/policy.go" | cut -d: -f1)"
	aud_flag_at="$(grep -nxF -- "$aud_flag" "$aud_ctrl/cmd/cipher/secret.go" | cut -d: -f1)"
	if run_numeric_source_audit "$aud_ctrl" "$WORK_DIR/a1-audit-ctrl"; then
		control "a1 source-audit control (planted at policy.go:${aud_reader_at:-none} and secret.go:${aud_flag_at:-none}) hits=$AUDIT_NONTEST_HITS: $(tr '\n' ' ' <"$WORK_DIR/a1-audit-ctrl-nontest.txt")"
		[ -n "$aud_reader_at" ] && [ -n "$aud_flag_at" ] && [ "$AUDIT_NONTEST_HITS" = "$((audit_clean_hits + 2))" ] &&
			grep -qxF -- "internal/cipher/policy/policy.go:$aud_reader_at:$aud_reader" "$WORK_DIR/a1-audit-ctrl-nontest.txt" &&
			grep -qxF -- "cmd/cipher/secret.go:$aud_flag_at:$aud_flag" "$WORK_DIR/a1-audit-ctrl-nontest.txt" || aud_ctrl_ok=1
	else
		aud_ctrl_ok=1
	fi
	assert "$aud_ctrl_ok" "negative control (a1): a planted non-test reader of the removed numeric tag and a planted check of the removed CLI flag are each printed whole, at their own line, and failed by the source audit" \
		"hits=$AUDIT_NONTEST_HITS against the tree's $audit_clean_hits; planted at policy.go:${aud_reader_at:-none} and secret.go:${aud_flag_at:-none}"

	stop_stack
}

###############################################################################################
# a2: judge-tier profiles, narrowing, automatic source preservation, guidance vs authority edit
###############################################################################################

check_a2() {
	expect "judge-tier profiles inherit guidance and cap, narrow judge to human and agent to judge while preserving automatic agent-source use, and refuse human->judge, human->agent, judge->agent and service-owned judge profiles"
	expect "a guidance-only edit ends no live grant; an authority edit ends the affected grant and leaves an unaffected grant live"
	expect "negative controls for human->judge, profile-owned guidance and removing automatic source preservation each fail their named test and live check"

	start_stack
	stack_facts
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"a2 stand grant"}'

	# Add an agent-tier person-owned source with guidance+cap (for agent->judge profile) and a service-owned agent source.
	local ag_src="AIRLOCK_A2_AGENT_SRC" ag_suffix="airlock-a2-agent-src"
	local svc_src="AIRLOCK_A2_SVC_SRC" svc_suffix="airlock-a2-svc-src"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}${ag_suffix}" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"agent",guidance:"grant a2 agent profile","max-grant":"15m",proxy:"judged"}')" \
		"a2-agent-src-value"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}${svc_suffix}" \
		"$(jq -nc '{owner:"legion-daemon",tier:"agent",guidance:"grant service profile","max-grant":"15m",proxy:"judged"}')" \
		"a2-svc-src-value"

	# Give the human source valid inherited judge metadata so H2J has only
	# the forbidden tier widening, not an earlier guidance-required fault.
	local h_store="${STACK_SECRETS_PREFIX}airlock-unjudged-token" h_orig
	h_orig="$(jq -c --arg n "$h_store" '.secrets[] | select(.name==$n) | .tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	set_fake_tags "$h_store" "$(jq -c '. + {guidance:"grant a2 human source profile"}' <<<"$h_orig")"

	local prof_file="$WORK_DIR/a2-profiles.json"
	jq --arg j "$AIRLOCK_JUDGED_SECRET" --arg h "$AIRLOCK_UNJUDGED_SECRET" --arg a "$ag_src" --arg s "$svc_src" '
		.profiles += [
			{"name":"AIRLOCK_A2_INHERIT","source":$j,"proxy":"judged"},
			{"name":"AIRLOCK_A2_J2H","source":$j,"tier":"human","proxy":"judged"},
			{"name":"AIRLOCK_A2_A2J","source":$a,"tier":"judge","maxGrant":"10m","proxy":"judged"},
			{"name":"AIRLOCK_A2_H2J","source":$h,"tier":"judge","maxGrant":"10m","proxy":"judged"},
			{"name":"AIRLOCK_A2_H2A","source":$h,"tier":"agent","proxy":"judged"},
			{"name":"AIRLOCK_A2_J2A","source":$j,"tier":"agent","proxy":"judged"},
			{"name":"AIRLOCK_A2_SVC_J","source":$s,"tier":"judge","maxGrant":"10m","proxy":"judged"}
		]' "$AIRLOCK_PROFILES_FILE" >"$prof_file"
	start_gen_broker a2-profiles BROKER_PROFILES_FILE="$prof_file"

	# 1. Inherited guidance and cap.
	local inh_entry inh_ok=0
	inh_entry="$(k8j_judged AIRLOCK_A2_INHERIT "http://$EXTRA_API_ADDR")"
	jq -e --arg g "$AIRLOCK_JUDGE_GUIDANCE" --arg src "$AIRLOCK_JUDGED_SECRET" \
		'.tier=="judge" and .max_grant=="15m0s" and .max_grant_from=="source" and .source==$src and .guidance==$g' \
		<<<"$inh_entry" >/dev/null || inh_ok=1
	observe "a2 inherited profile settings: $inh_entry"
	assert "$inh_ok" "judge-tier profile inherits source guidance and 15m cap" "$inh_entry"

	# 2. judge -> human narrows to person route (0 model calls).
	local j2h_mark j2h_asked j2h_ok=0
	j2h_mark="$(records_count model)"
	ask 10m "a2 judge to human profile" AIRLOCK_A2_J2H
	j2h_asked="$(records_since model "$j2h_mark")"
	[ "$ASK_STATE" = pending ] && [ "$(deciding)" = false ] && [ -n "$(page_url)" ] && [ "$j2h_asked" = 0 ] || j2h_ok=1
	cancel_pending
	observe "a2 judge->human: state=$ASK_STATE deciding=$(deciding) asked=$j2h_asked"
	assert "$j2h_ok" "judge->human profile routes to a person with zero model calls" "state=$ASK_STATE deciding=$(deciding) asked=$j2h_asked"

	# 3. agent -> judge profile is judge-decided while direct source request stays automatic.
	create_person_session a2-source "$AIRLOCK_APPROVER"
	local ag_dir="$PERSON_KEY_DIR"
	local a2j_src_mark a2j_src_asked a2j_src_state a2j_ok=0
	a2j_src_mark="$(records_count model)"
	AGENT_SECRETS_KEY_DIR="$ag_dir" ask 10m "a2 automatic source preserved" "$ag_src"
	a2j_src_state="$ASK_STATE"
	a2j_src_asked="$(records_since model "$a2j_src_mark")"
	local ag_grant
	ag_grant="$(printf '%s' "$ASK_JSON" | jq -r '.grant_id // ""')"
	[ "$ASK_STATE" = granted ] && [ -n "$ag_grant" ] && [ "$a2j_src_asked" = 0 ] || a2j_ok=1
	if [ -n "$ag_grant" ]; then
		AGENT_SECRETS_KEY_DIR="$ag_dir" step "a2: revoke the automatic grant of $ag_src" agent-secrets revoke "$ag_grant" >/dev/null 2>&1
	fi

	ask 10m "a2 explicit agent->judge profile" AIRLOCK_A2_A2J
	local a2j_id="$ASK_ID" a2j_deciding
	a2j_deciding="$(deciding)"
	[ -n "$a2j_id" ] && await_granted "$a2j_id" 60
	local a2j_actor
	a2j_actor="$(psql_stack -c "select coalesce(key_actor,'') from request_secrets where request_id='$a2j_id' and name='AIRLOCK_A2_A2J'")"
	[ "$a2j_deciding" = true ] && [ "$AWAIT_STATE" = granted ] && [ "$a2j_actor" = "$JUDGE_ACTOR" ] || a2j_ok=1
	local a2j_grant
	a2j_grant="$(request_grant "$a2j_id")"
	if [ -n "$a2j_grant" ]; then step "a2: revoke the judged grant of AIRLOCK_A2_A2J" agent-secrets revoke "$a2j_grant" >/dev/null 2>&1; fi
	cancel_pending
	observe "a2 agent->judge: source automatic state=$a2j_src_state asked=$a2j_src_asked; profile deciding=$a2j_deciding state=$AWAIT_STATE key_actor=$a2j_actor"
	assert "$a2j_ok" "explicit agent->judge profile is judge-decided while its agent source keeps automatic use" \
		"source_asked=$a2j_src_asked profile_state=$AWAIT_STATE"

	# 4. Refused loosenings (human->judge, human->agent, judge->agent) and service-owned judge profile.
	local ref_ok=0 pname want_reason got_reason
	for pname in AIRLOCK_A2_H2J AIRLOCK_A2_H2A AIRLOCK_A2_J2A AIRLOCK_A2_SVC_J; do
		want_reason="profile-looser"
		[ "$pname" = AIRLOCK_A2_SVC_J ] && want_reason="service-owner-human-tier"
		got_reason="$(jq -Rsr --arg p "$pname" '[split("\n")[] | fromjson? | select(.message=="agent secret policy refused" and (.name==("profile:"+$p) or .name==$p))] | last | .reason // ""' "$EXTRA_LOG")"
		[ "$got_reason" = "$want_reason" ] && [ "$(k8j_judged "$pname" "http://$EXTRA_API_ADDR")" = null ] || ref_ok=1
		observe "a2 refused $pname: reason='$got_reason' (want '$want_reason')"
	done
	assert "$ref_ok" "human->judge, human->agent, judge->agent and service-owned judge profiles are refused" "checked all four refusal reasons in broker log"
	step "a2: put back the tags of $AIRLOCK_UNJUDGED_SECRET" set_fake_tags "$h_store" "$h_orig"

	# 5. Guidance-only edit ends no live grant; authority edit ends affected grant only.
	local j_store="${STACK_SECRETS_PREFIX}airlock-judged-token" j_orig
	j_orig="$(jq -c --arg n "$j_store" '.secrets[] | select(.name==$n) | .tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	local edit_ok=0
	ask 15m "a2 live inherited profile grant" AIRLOCK_A2_INHERIT
	local live_id="$ASK_ID" live_grant
	await_granted "$live_id" 60
	live_grant="$(request_grant "$live_id")"
	step "a2: release the live grant of AIRLOCK_A2_INHERIT" release "$live_grant" AIRLOCK_A2_INHERIT || edit_ok=1
	local live_pw="$PROXY_PASSWORD" live_ph="$PLACEHOLDER"

	ask 10m "a2 companion unaffected grant" "$AIRLOCK_SECOND_JUDGED_SECRET"
	local other_id="$ASK_ID" other_grant
	await_granted "$other_id" 60
	other_grant="$(request_grant "$other_id")"
	step "a2: release the unaffected grant of $AIRLOCK_SECOND_JUDGED_SECRET" release "$other_grant" "$AIRLOCK_SECOND_JUDGED_SECRET" || edit_ok=1
	local other_pw="$PROXY_PASSWORD" other_ph="$PLACEHOLDER"
	call_s "$live_pw" "$live_ph"
	local before_edit="$CALL_STATUS"

	# Guidance-only edit -> live grant still returns 200.
	step "a2: set the guidance-only edit on $AIRLOCK_JUDGED_SECRET" set_fake_tags "$j_store" "$(jq -c '.guidance="updated guidance for a2 control"' <<<"$j_orig")" || edit_ok=1
	step "a2: reread $AIRLOCK_JUDGED_SECRET after the guidance-only edit" reread_addr "$EXTRA_API_ADDR" "$AIRLOCK_JUDGED_SECRET" || edit_ok=1
	local guidance_read
	guidance_read="$(k8j_judged AIRLOCK_A2_INHERIT "http://$EXTRA_API_ADDR" | jq -r '.guidance // ""')"
	[ "$guidance_read" = "updated guidance for a2 control" ] || edit_ok=1
	call_s "$live_pw" "$live_ph"
	local after_guidance="$CALL_STATUS"

	# Authority edit (lower max-grant below 15m -> 5m) -> live grant ends (403/407), companion stays 200.
	step "a2: set the authority edit (max-grant 5m) on $AIRLOCK_JUDGED_SECRET" set_fake_tags "$j_store" "$(jq -c '.["max-grant"]="5m"' <<<"$j_orig")" || edit_ok=1
	step "a2: reread $AIRLOCK_JUDGED_SECRET after the authority edit" reread_addr "$EXTRA_API_ADDR" "$AIRLOCK_JUDGED_SECRET" || edit_ok=1
	call_s "$live_pw" "$live_ph"
	local after_auth="$CALL_STATUS"
	call_s "$other_pw" "$other_ph"
	local other_after="$CALL_STATUS"

	step "a2: put back the tags of $AIRLOCK_JUDGED_SECRET" set_fake_tags "$j_store" "$j_orig"
	observe "a2 edits: before=$before_edit; settings guidance after the guidance-only edit '$guidance_read'; after guidance-only=$after_guidance; after authority edit affected=$after_auth unaffected=$other_after"
	assert "$([ "$edit_ok" = 0 ] && [ "$before_edit" = 200 ] && [ "$after_guidance" = 200 ] && echo 0 || echo 1)" \
		"a guidance-only edit, read back in GET /v1/settings, ends no live grant" \
		"before=$before_edit guidance='$guidance_read' after=$after_guidance"
	assert "$([ "$edit_ok" = 0 ] && { [ "$after_auth" = 403 ] || [ "$after_auth" = 407 ]; } && [ "$other_after" = 200 ] && echo 0 || echo 1)" \
		"an authority edit ends the affected grant and leaves an unrelated grant live" \
		"authority=$after_auth unaffected=$other_after"
	stop_control_brokers

	# --- Negative controls ---
	# 1. Allow human -> judge: TestJudgeTierProfileNarrowing fails AND control broker serves AIRLOCK_A2_H2J.
	if run_control_test_and_assert a2-allow-h2j internal/cipher/policy/profileset.go \
		'$n = s/source\.Tier == TierHuman && profile\.Tier != TierHuman/source.Tier == TierHuman \&\& profile.Tier == TierAgent/g; die "h2j seam != 1\n" unless $n == 1;' \
		internal/cipher/policy '^TestJudgeTierProfileNarrowing$/^tier-human-judge$' 'want (it refused|reason) profile-looser' \
		"negative control (a2): allowing human->judge fails TestJudgeTierProfileNarrowing/tier-human-judge"; then
		set_fake_tags "$h_store" "$(jq -c '. + {guidance:"h2j control guidance","max-grant":"15m"}' <<<"$h_orig")"
		if start_control_broker a2-allow-h2j "$CONTROL_TREE" BROKER_PROFILES_FILE="$prof_file"; then
			local h2j_entry
			h2j_entry="$(k8j_judged AIRLOCK_A2_H2J "http://$EXTRA_API_ADDR")"
			control "a2-allow-h2j broker judge_keys[AIRLOCK_A2_H2J]=$h2j_entry"
			assert "$(jq -e '.tier=="judge"' <<<"$h2j_entry" >/dev/null && echo 0 || echo 1)" \
				"negative control (a2): allowing human->judge serves AIRLOCK_A2_H2J on the control broker" "$h2j_entry"
			stop_control_brokers
		else
			fail "negative control (a2): human->judge control broker failed to build"
		fi
		set_fake_tags "$h_store" "$h_orig"
	fi

	# 2. Let a profile set its own guidance: baseline broker refuses own-guidance file, control fails test AND boots serving own guidance.
	local own_g_file="$WORK_DIR/a2-own-guidance.json"
	jq --arg j "$AIRLOCK_JUDGED_SECRET" '.profiles += [{"name":"AIRLOCK_A2_OWN_G","source":$j,"proxy":"judged","guidance":"profile own guidance"}]' \
		"$AIRLOCK_PROFILES_FILE" >"$own_g_file"
	local base_refused_own=1
	# The broker's own refusal of the file: the profiles file reader's unknown-field error, which
	# names the field, in the log the broker writes as it exits.
	if try_start_broker_expect_exit a2-base-own-g 'BROKER_PROFILES_FILE: .*unknown field \\?"guidance\\?"' BROKER_PROFILES_FILE="$own_g_file"; then
		base_refused_own=0
	fi
	assert "$base_refused_own" "baseline broker refuses a profiles file that sets guidance on a profile, exiting with the profiles file's unknown-field error for guidance" "exit=${BOOT_EXIT:-unknown}"

	use_control_tree a2-own-guidance
	local own_ctrl="$CONTROL_TREE" own_ctrl_ok=0
	copy_envoy_tree "$own_ctrl"
	mutate_file "$own_ctrl/internal/cipher/policy/profiles.go" \
		'$n1 = s/\tAllow \[\]proxyrules\.Allow `json:"-"`/\tAllow []proxyrules.Allow `json:"-"`\n\tGuidance string `json:"-"`/g;
		 $n2 = s/\tAllow      \[\]proxyrules\.Allow `json:"allow"`/\tAllow      []proxyrules.Allow `json:"allow"`\n\tGuidance   string             `json:"guidance"`/g;
		 $n3 = s/\t\t\tAllow:      e\.Allow,/\t\t\tAllow:      e.Allow,\n\t\t\tGuidance:   e.Guidance,/g;
		 die "own-guidance profiles seams != 1/1/1 ($n1/$n2/$n3)\n" unless $n1 == 1 && $n2 == 1 && $n3 == 1;' &&
		mutate_file "$own_ctrl/internal/cipher/policy/profileset.go" \
			'$n = s/\t\tGuidance:        source\.Guidance,/\t\tGuidance:        cmp.Or(profile.Guidance, source.Guidance),/g;
			 die "own-guidance asProfile seam != 1\n" unless $n == 1;' || own_ctrl_ok=1
	if [ "$own_ctrl_ok" = 0 ]; then
		local own_rc=0
		run_named_go_test "$own_ctrl" internal/cipher/policy '^TestJudgeTierProfileNarrowing$/^own-guidance-refused$' "$WORK_DIR/ctrl-a2-own-g.log" || own_rc=$?
		assert "$(go_test_failed_assertion "$own_rc" "$WORK_DIR/ctrl-a2-own-g.log" 'ParseProfiles = <nil>; want field-specific refusal' && echo 0 || echo 1)" \
			"negative control (a2): letting a profile set its own guidance fails TestJudgeTierProfileNarrowing/own-guidance-refused on 'ParseProfiles = <nil>; want field-specific refusal'" "exit=$own_rc — $(go_test_summary "$WORK_DIR/ctrl-a2-own-g.log")"
		if start_control_broker a2-own-guidance "$own_ctrl" BROKER_PROFILES_FILE="$own_g_file"; then
			local own_g_got
			own_g_got="$(k8j_judged AIRLOCK_A2_OWN_G "http://$EXTRA_API_ADDR" | jq -r '.guidance // ""')"
			control "a2-own-guidance broker judge_keys[AIRLOCK_A2_OWN_G].guidance='$own_g_got'"
			assert "$([ "$own_g_got" = "profile own guidance" ] && echo 0 || echo 1)" \
				"negative control (a2): control broker loads profile-owned guidance into settings" "guidance='$own_g_got'"
			stop_control_brokers
		else
			fail "negative control (a2): own-guidance control broker failed to build"
		fi
	else
		fail "negative control (a2): own-guidance seam did not match — UNKNOWN"
	fi

	# 3. Remove automatic source preservation: TestJudgeProfilePreservesAutomaticSourceUse fails AND direct agent-source request fails.
	if run_control_test_and_assert a2-no-auto-preserve internal/cipher/policy/profileset.go \
		'$n = s/func \(p Profiles\) keepsAutomaticSource\(source Secret\) bool \{/func (p Profiles) keepsAutomaticSource(source Secret) bool {\n\treturn false/g; die "keepsAutomaticSource seam != 1\n" unless $n == 1;' \
		internal/cipher/policy '^TestJudgeProfilePreservesAutomaticSourceUse$' 'is served only through its profiles: ask for JUDGE_PROFILE; want automatic' \
		"negative control (a2): removing automatic source preservation fails TestJudgeProfilePreservesAutomaticSourceUse"; then
		if start_control_broker a2-no-auto "$CONTROL_TREE" BROKER_PROFILES_FILE="$prof_file"; then
			AGENT_SECRETS_KEY_DIR="$ag_dir" ask 10m "a2 control source request" "$ag_src"
			control "a2-no-auto direct request for $ag_src: exit=$ASK_STATUS state=$ASK_STATE err='$ASK_ERR'"
			assert "$([ "$ASK_STATUS" != 0 ] && [ "$ASK_STATE" != granted ] && contains "$ag_src is served only through its profiles" "$ASK_ERR" && echo 0 || echo 1)" \
				"negative control (a2): removing automatic source preservation refuses direct automatic use of $ag_src with the broker's 'is served only through its profiles'" \
				"exit=$ASK_STATUS state=$ASK_STATE err='$ASK_ERR'"
			AGENT_SECRETS_KEY_DIR="$ag_dir" cancel_pending
			stop_control_brokers
		else
			fail "negative control (a2): automatic-source control broker failed to build"
		fi
	fi

	stop_stack
}

###############################################################################################
# a3: route choice, mixed approvers, live hold exclusion, restart invariance
###############################################################################################

check_a3() {
	expect "agent-only grants automatically with zero model calls; judge-only, agent+judge, and two judge keys (same and different owners) route to the judge"
	expect "judge+human follows whole-request person routing (with ErrMixedApprovers across different owners); no configured judge routes to a person"
	expect "during a live hold, /v1/pending hides the request, the approval page offers no form, approve/deny APIs answer 403 JUDGE_DECIDES, and restart preserves decision_mode, judge_until and pending_expires_at"
	expect "negative controls for citation-driven routing, judge+human to judge, and listing held requests each fail their named test and live check"

	start_stack
	stack_facts
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"a3 stand grant"}'

	local other_owner="second-owner@${AIRLOCK_APPROVER#*@}"
	local other_key="AIRLOCK_A3_OTHER_JUDGED" other_suffix="airlock-a3-other-judged"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}${other_suffix}" \
		"$(jq -nc --arg o "$other_owner" '{owner:$o,tier:"judge",guidance:"grant a3 other owner","max-grant":"10m",proxy:"judged"}')" \
		"a3-other-value"
	reread_all "$other_key" || return

	# 1. Agent-only -> automatic, 0 model calls.
	local m0 m_delta ag_ok=0
	m0="$(records_count model)"
	ask 10m "a3 agent only" AIRLOCK_DEMO_TOKEN
	m_delta="$(records_since model "$m0")"
	[ "$ASK_STATE" = granted ] && [ "$(deciding)" = false ] && [ "$m_delta" = 0 ] || ag_ok=1
	local g_tmp
	g_tmp="$(printf '%s' "$ASK_JSON" | jq -r '.grant_id // ""')"
	[ -n "$g_tmp" ] && agent-secrets revoke "$g_tmp" >/dev/null 2>&1 || true
	observe "a3 agent-only: state=$ASK_STATE deciding=$(deciding) asked=$m_delta"
	assert "$ag_ok" "agent-only request grants automatically with zero model calls" "state=$ASK_STATE asked=$m_delta"

	# 2. Judge-only, agent+judge, two judge keys (same owner & different owners).
	k10_case a3_judge 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	k10_case a3_ag_j 10m "$(run_reason)" AIRLOCK_DEMO_TOKEN "$AIRLOCK_JUDGED_SECRET"
	k10_case a3_two_same 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET"
	k10_case a3_two_diff 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" "$other_key"
	local routes_ok=0
	[ "${K10[a3_judge_deciding]}" = true ] && [ "${K10[a3_judge_state]}" = granted ] && [ "${K10[a3_judge_asked]}" = 1 ] || routes_ok=1
	[ "${K10[a3_ag_j_deciding]}" = true ] && [ "${K10[a3_ag_j_state]}" = granted ] && [ "${K10[a3_ag_j_asked]}" = 1 ] || routes_ok=1
	[ "${K10[a3_two_same_deciding]}" = true ] && [ "${K10[a3_two_same_state]}" = granted ] && [ "${K10[a3_two_same_asked]}" = 2 ] || routes_ok=1
	[ "${K10[a3_two_diff_deciding]}" = true ] && [ "${K10[a3_two_diff_state]}" = granted ] && [ "${K10[a3_two_diff_asked]}" = 2 ] || routes_ok=1
	observe "a3 judge routes: judge=${K10[a3_judge_state]}(${K10[a3_judge_asked]}), agent+judge=${K10[a3_ag_j_state]}(${K10[a3_ag_j_asked]}), two-same=${K10[a3_two_same_state]}(${K10[a3_two_same_asked]}), two-diff=${K10[a3_two_diff_state]}(${K10[a3_two_diff_asked]})"
	assert "$routes_ok" "judge-only, agent+judge, and two judge keys (same and different owners) route to the judge" \
		"states=${K10[a3_judge_state]}/${K10[a3_ag_j_state]}/${K10[a3_two_same_state]}/${K10[a3_two_diff_state]}"

	# 3. Judge+human (same owner -> person card, 0 calls; different owners -> ErrMixedApprovers).
	k10_case a3_jh_same 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
	m0="$(records_count model)"
	ask 10m "$(run_reason)" "$other_key" "$AIRLOCK_UNJUDGED_SECRET"
	local jh_mixed_exit="$ASK_STATUS" jh_mixed_err="$ASK_ERR" jh_mixed_asked="$(records_since model "$m0")"
	cancel_pending
	local jh_ok=0
	[ "${K10[a3_jh_same_deciding]}" = false ] && [ -n "${K10[a3_jh_same_url]}" ] && [ "${K10[a3_jh_same_listed0]}" = yes ] && [ "${K10[a3_jh_same_asked]}" = 0 ] || jh_ok=1
	[ "$jh_mixed_exit" != 0 ] && contains "different approvers" "$jh_mixed_err" && [ "$jh_mixed_asked" = 0 ] || jh_ok=1
	observe "a3 judge+human: same-owner deciding=${K10[a3_jh_same_deciding]} listed=${K10[a3_jh_same_listed0]}; diff-owners exit=$jh_mixed_exit err='$jh_mixed_err'"
	assert "$jh_ok" "judge+human keeps whole-request person routing and ErrMixedApprovers for different owners" \
		"same_listed=${K10[a3_jh_same_listed0]} mixed_exit=$jh_mixed_exit"

	# 4. No configured judge -> whole-request person route, 0 model calls.
	start_extra_broker a3-no-judge "${NO_JUDGE_ENV[@]}"
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	k10_case a3_nojudge 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	stop_control_brokers
	assert "$([ "${K10[a3_nojudge_deciding]}" = false ] && [ -n "${K10[a3_nojudge_url]}" ] && [ "${K10[a3_nojudge_listed0]}" = yes ] && [ "${K10[a3_nojudge_asked]}" = 0 ] && echo 0 || echo 1)" \
		"no configured judge sends a judge-tier request to its person with zero model calls" \
		"deciding=${K10[a3_nojudge_deciding]} listed=${K10[a3_nojudge_listed0]} asked=${K10[a3_nojudge_asked]}"

	# 5. Live hold presentation + restart invariance (using a dedicated extra broker + model barrier).
	#    Each step the hold rests on - the call held at the barrier, the sign-in the page is read
	#    under, the kill of the holding broker - is a step, so a hold that never formed fails.
	local hold_ok=0
	start_extra_broker a3-hold-before
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"held","barrier":"a3-hold"}'
	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local h_id="$ASK_ID" h_rec="$ASK_RECORD"
	step "a3: hold the model call at barrier a3-hold" await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a3-hold 1 15 || hold_ok=1
	local h_listed h_app_code h_app_body h_den_code h_den_body
	h_listed="$(listed "$h_rec")"
	step "a3: sign $AIRLOCK_APPROVER in at the broker" sign_in "$AIRLOCK_APPROVER" a3-hold || hold_ok=1
	page_of "$h_rec"
	local h_form="$PAGE_FORM" h_note="$PAGE_NOTE"
	local body_a
	body_a="$(jq -nc --arg a "$AIRLOCK_APPROVER" '{approver:$a}')"
	h_app_code="$(account_post "/v1/credential-requests/$h_rec/approve" "$body_a")"
	h_app_body="$(cat "$WORK_DIR/account.out")"
	h_den_code="$(account_post "/v1/credential-requests/$h_rec/deny" "$body_a")"
	h_den_body="$(cat "$WORK_DIR/account.out")"
	local before_row
	before_row="$(psql_stack -c "select decision_mode || '|' || coalesce(judge_until::text,'') || '|' || coalesce(pending_expires_at::text,'') from requests where id='$h_id'")"

	# Restart the broker while held (SIGKILL so no graceful early handover runs) and compare route & deadlines.
	step "a3: kill the broker that holds the call (SIGKILL)" kill -KILL "$EXTRA_PID" 2>/dev/null || hold_ok=1
	wait "$EXTRA_PID" 2>/dev/null || true
	EXTRA_BROKER_PIDS=()
	start_extra_broker a3-hold-after
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	local after_row after_listed after_deciding
	after_row="$(psql_stack -c "select decision_mode || '|' || coalesce(judge_until::text,'') || '|' || coalesce(pending_expires_at::text,'') from requests where id='$h_id'")"
	after_listed="$(listed "$h_rec")"
	after_deciding="$(agent-secrets status "$h_id" --json 2>/dev/null | jq -r '.judge_deciding // false')"
	release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a3-hold || true
	cancel_pending
	stop_control_brokers

	[ "$h_listed" = no ] && [ "$h_form" = no ] && [ "$h_note" = yes ] &&
		[ "$h_app_code" = 403 ] && contains "JUDGE_DECIDES" "$h_app_body" &&
		[ "$h_den_code" = 403 ] && contains "JUDGE_DECIDES" "$h_den_body" &&
		[ -n "$before_row" ] && [ "$before_row" = "$after_row" ] &&
		[ "$after_listed" = no ] && [ "$after_deciding" = true ] || hold_ok=1
	observe "a3 live hold + restart: listed=$h_listed/$after_listed form=$h_form note=$h_note api=$h_app_code/$h_den_code before='$before_row' after='$after_row'"
	assert "$hold_ok" "live hold hides pending list/page form, refuses approve/deny with 403 JUDGE_DECIDES, and survives broker restart with identical route and deadlines" \
		"before='$before_row' after='$after_row' listed=$h_listed/$after_listed"

	# --- Negative controls ---
	# 1. Citation in reason chooses the judge -> TestJudgeTierRoutesAndMixedApprovers fails AND human key citing issue becomes judge-held.
	if run_control_test_and_assert a3-citation-route internal/cipher/requests/machine_state.go \
		'$n1 = s/if m\.Judge != nil && m\.judgeDecides\(set, e\.decisions\) \{/if m.Judge != nil && (m.judgeDecides(set, e.decisions) || record.IssueKeyInReason(reason) != "") {/g;
		 $n2 = s/judgeHolds := e\.state == "pending" && m\.Judge != nil && m\.judgeDecides\(set, e\.decisions\)/judgeHolds := e.state == "pending" && m.Judge != nil && (m.judgeDecides(set, e.decisions) || record.IssueKeyInReason(obj.Reason) != "")/g;
		 die "citation seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' \
		internal/cipher/requests '^TestJudgeTierRoutesAndMixedApprovers$/^citation$' 'route = .*JudgeDeciding:true.*, called=true' \
		"negative control (a3): letting a citation choose the judge fails TestJudgeTierRoutesAndMixedApprovers/citation"; then
		if start_control_broker a3-citation "$CONTROL_TREE"; then
			model_answers '{"verdict":"grant","purpose":"ordinary","reason":"citation control","barrier":"a3-cite"}'
			ask 10m "work for $AIRLOCK_DISPATCH_OPEN_ISSUE" "$AIRLOCK_UNJUDGED_SECRET"
			local cite_deciding
			cite_deciding="$(deciding)"
			release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a3-cite || true
			cancel_pending
			stop_control_brokers
			control "a3-citation broker on human key citing $AIRLOCK_DISPATCH_OPEN_ISSUE: judge_deciding=$cite_deciding"
			assert "$([ "$cite_deciding" = true ] && echo 0 || echo 1)" \
				"negative control (a3): citation-route control holds a human-tier request for the judge" "judge_deciding=$cite_deciding"
		else
			fail "negative control (a3): citation control broker failed to build"
		fi
	fi

	# 2. Send judge+human to judge -> TestJudgeTierRoutesAndMixedApprovers fails AND live judge+human becomes judge-held.
	if run_control_test_and_assert a3-jh-to-judge internal/cipher/requests/machine_state.go \
		'$n = s/if _, judged := m\.judgeKey\(set, d\.Name\); !judged \{\n\t\t\treturn false\n\t\t\}/if _, judged := m.judgeKey(set, d.Name); judged {\n\t\t\treturn true\n\t\t}/g; die "judgeDecides seam != 1\n" unless $n == 1;' \
		internal/cipher/requests '^TestJudgeTierRoutesAndMixedApprovers$/^judge-human-same-owner$' 'route = .*JudgeDeciding:true.*, called=true' \
		"negative control (a3): sending judge+human to the judge fails TestJudgeTierRoutesAndMixedApprovers/judge-human-same-owner"; then
		if start_control_broker a3-jh-judge "$CONTROL_TREE"; then
			model_answers '{"verdict":"grant","purpose":"ordinary","reason":"jh control","barrier":"a3-jh"}'
			ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
			local jh_c_deciding
			jh_c_deciding="$(deciding)"
			release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a3-jh || true
			cancel_pending
			stop_control_brokers
			control "a3-jh-judge broker on judge+human: judge_deciding=$jh_c_deciding"
			assert "$([ "$jh_c_deciding" = true ] && echo 0 || echo 1)" \
				"negative control (a3): judge+human control sends judge+human to the judge" "judge_deciding=$jh_c_deciding"
		else
			fail "negative control (a3): judge+human control broker failed to build"
		fi
	fi

	# 3. Show a held request in a person's pending list -> TestJudgeHoldSurvivesRestart fails AND live /v1/pending lists held request.
	use_control_tree a3-list-held
	local lh_ctrl="$CONTROL_TREE" lh_ctrl_ok=0
	copy_envoy_tree "$lh_ctrl"
	mutate_file "$lh_ctrl/internal/cipher/requests/machine_read.go" \
		'$n1 = s/when req\.state = \x27pending\x27 and ` \+ requestBeforeDeadline \+ ` and req\.judge_until > now\(\)/when false and req.state = \x27pending\x27 and ` + requestBeforeDeadline + ` and req.judge_until > now()/g;
		 $n2 = s/and \(k\.key_controller=\x27person\x27 or r\.judge_until<=now\(\) or r\.pending_expires_at<=now\(\)\)\)/and (k.key_controller=\x27person\x27 or k.key_controller=\x27judge\x27 or r.judge_until<=now() or r.pending_expires_at<=now()))/g;
		 die "machine_read hold seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' &&
		mutate_file "$lh_ctrl/internal/cipher/requests/key_views.go" \
			'$n = s/\|\| p\.State != "expired" && !s\.PersonControls\(k\.Name\)//g; die "scopedPendingSummary hold seam != 1\n" unless $n == 1;' || lh_ctrl_ok=1
	if [ "$lh_ctrl_ok" = 0 ]; then
		local lh_rc=0
		run_named_go_test "$lh_ctrl" internal/cipher/requests '^TestJudgeHoldSurvivesRestart$' "$WORK_DIR/ctrl-a3-list-held.log" || lh_rc=$?
		control "a3-list-held (TestJudgeHoldSurvivesRestart): exit=$lh_rc — $(grep -E '^--- (PASS|FAIL):|held list' "$WORK_DIR/ctrl-a3-list-held.log" | tail -n 3 | tr '\n' ' ')"
		assert "$(go_test_failed_assertion "$lh_rc" "$WORK_DIR/ctrl-a3-list-held.log" 'held list' && echo 0 || echo 1)" \
			"negative control (a3): listing a held request fails TestJudgeHoldSurvivesRestart" "exit=$lh_rc"
		if start_control_broker a3-list-held "$lh_ctrl"; then
			model_answers '{"verdict":"grant","purpose":"ordinary","reason":"list held control","barrier":"a3-lh"}'
			ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
			# The request is listed while the judge holds it: its model call waits at the barrier,
			# and the broker still answers it judge-deciding after the list was read. A request
			# the judge handed to its person (a model failure, a failed Dispatch read) is rightly
			# listed, so a list read alone shows nothing.
			local lh_id="$ASK_ID" lh_rec="$ASK_RECORD" lh_listed lh_deciding lh_held=0
			step "a3: hold the list-held control's model call at barrier a3-lh" await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a3-lh 1 15 || lh_held=1
			lh_listed="$(listed "$lh_rec")"
			lh_deciding="$(agent-secrets status "$lh_id" --json 2>/dev/null | jq -r '.judge_deciding // false')"
			release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a3-lh || true
			cancel_pending
			stop_control_brokers
			control "a3-list-held broker on held request $lh_rec: held=$([ "$lh_held" = 0 ] && echo yes || echo no) deciding=$lh_deciding listed=$lh_listed"
			assert "$([ "$lh_held" = 0 ] && [ "$lh_deciding" = true ] && [ "$lh_listed" = yes ] && echo 0 || echo 1)" \
				"negative control (a3): control broker exposes a judge-held request in GET /v1/pending" "held=$([ "$lh_held" = 0 ] && echo yes || echo no) deciding=$lh_deciding listed=$lh_listed"
		else
			fail "negative control (a3): list-held control broker failed to build"
		fi
	else
		fail "negative control (a3): list-held seams did not match — UNKNOWN"
	fi

	stop_stack
}

###############################################################################################
# a4: deterministic vetoes at creation, between creation and result, and between result and use
# (with an always-grant model)
###############################################################################################

# The six vetoes the check names are each driven at three moments, one PASS or FAIL line each:
#
#   veto                          at creation                between creation and result      between result and use
#   excluded requester            requesters retagged        retagged while the call is held  retagged while the release
#                                                                                              waits at a Google mint
#   denied project                project private            turns private while held         turns private after release
#   unread or stale group state   group never read; stale    turns stale while held           turns stale before release
#   withheld source               source withheld by revoke  withheld while held              withheld after release
#   revoked enrollment            session revoked, then ask  revoked while held               revoked before release
#   invalid chain                 a live grant's chain       the request's key row changed    the grant's chain forged
#                                 forged, then asked again   while held                       after release
#
# An unread project at creation and the guidance-only edit during a mint (the positive control)
# have lines of their own. Each "while held" case holds the model call at a barrier, changes the
# one fact, lets the call go, and reads the request's persisted state and grants and the judge's
# row for the call's answer (a4_held_result);
# each step a case makes is a step (judge-check.sh), so a case whose change did not happen fails.

# a4_retag sets one secret's tags in the memory store and has the a4 broker reread it.
a4_retag() { # <store name> <tags json> <secret name>
	step "a4: set the tags of $3" set_fake_tags "$1" "$2" &&
		step "a4: reread $3 on the a4 broker" reread_addr "$EXTRA_API_ADDR" "$3"
}

# a4_held_ask asks for one name with the always-grant model held at a barrier and waits for the
# call to reach it, leaving the request in A4_HELD_ID ("" when none was written).
a4_held_ask() { # <barrier> <ttl> <reason> <name> [key dir]
	model_answers "$(jq -nc --arg b "$1" '{verdict:"grant",purpose:"ordinary",reason:"always grant",barrier:$b}')"
	AGENT_SECRETS_KEY_DIR="${5:-$AGENT_SECRETS_KEY_DIR}" ask "$2" "$3" "$4"
	A4_HELD_ID="$ASK_ID" A4_HELD_RECORD="$ASK_RECORD"
	observe "a4 '$3': exit=$ASK_STATUS state=$ASK_STATE request=${A4_HELD_ID:-none} err='$ASK_ERR'"
	step "a4: hold the model call of '$3' at barrier $1" await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" "$1" 1 15
}

# a4_held_result lets the held call go and reads, once the judge wrote its request.judged row for
# the call's answer, the request's persisted state, grant count and denial detail into A4_STATE,
# A4_GRANTS and A4_DETAIL, that row's verdict and applied flag into A4_VERDICT and A4_APPLIED, and
# the judge's own log lines for the held record (their messages, as one JSON array) into
# A4_LOGGED. They are read in the database and the brokers' logs, since a revoked session can no
# longer read its own request. The row is waited for even where the request ended first: it is
# what tells the always-grant answer, verdict grant, from a model call that failed or outlived
# its bound, which reads no such verdict. Two seconds more let a second write land.
a4_held_result() { # <barrier>
	local w=0 detail
	A4_STATE="" A4_GRANTS="" A4_DETAIL="" A4_VERDICT="" A4_APPLIED="" A4_LOGGED=""
	step "a4: release barrier $1" release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" "$1"
	[ -n "$A4_HELD_ID" ] || return 0
	while [ "$w" -lt 30 ] && [ "$(judged_rows "$A4_HELD_ID")" = 0 ]; do
		sleep 1
		w=$((w + 1))
	done
	sleep 2
	A4_STATE="$(psql_stack -c "select state from requests where id='$A4_HELD_ID'")"
	A4_GRANTS="$(psql_stack -c "select count(*) from grants where request_id='$A4_HELD_ID'")"
	A4_DETAIL="$(psql_stack -c "select coalesce(decision_detail,'') from requests where id='$A4_HELD_ID'")"
	detail="$(judged_detail "$A4_HELD_ID")"
	A4_VERDICT="$(jq -r '.verdict // ""' <<<"${detail:-null}" 2>/dev/null)"
	A4_APPLIED="$(jq -r 'if has("applied") then (.applied | tostring) else "" end' <<<"${detail:-null}" 2>/dev/null)"
	A4_LOGGED="$(jq -Rnc --arg r "${A4_HELD_RECORD:-}" '[inputs | fromjson? | select(.record == $r and ((.message // "") | startswith("broker judge:"))) | .message] | unique' \
		"${EXTRA_LOG:-/dev/null}" "${BROKER_LOGS[@]}" 2>/dev/null)"
}

# A4_APPROVAL_UNAPPLIED are the judge's lines for its approval - the grant answer it was given -
# that the machine did not apply, where the write and the read of its outcome both failed on the
# request: no request.judged row records such an answer.
A4_APPROVAL_UNAPPLIED=("broker judge: the outcome of the key's proposed approval could not be read; applied unknown"
	"broker judge: the judge's grant was refused")

# a4_vetoed records the line of one "between creation and result" case: the request was written
# and held, every step happened, the always-grant answer came back (the model call did not fail)
# and that answer made no grant. How the answer is read depends on where the veto refused it:
#   (no mode)                        the judge's row reads verdict grant and applied false: the
#                                    key's own write was refused;
#   ended <state> <detail>           the row reads verdict grant, and the request ends with that
#                                    state and denial detail: the final grant check's veto, which
#                                    lets the key's write land;
#   unrecorded                       a veto that leaves the broker unable to read the request's key
#                                    under its record writes no row at all, and the judge's log
#                                    names its approval as not applied (A4_APPROVAL_UNAPPLIED).
a4_vetoed() { # <steps status> <property> [ended <required state> <required detail> | unrecorded]
	local vetoed=1 how message
	observe "$2: request=${A4_HELD_ID:-none} state=${A4_STATE:-none} grants=${A4_GRANTS:-none} judged verdict=${A4_VERDICT:-none} applied=${A4_APPLIED:-none} detail='$A4_DETAIL' judge lines=${A4_LOGGED:-none}"
	case "${3:-}" in
	"")
		how="judged verdict grant, its key's write refused (applied false)"
		[ "$A4_VERDICT" = grant ] && [ "$A4_APPLIED" = false ] && vetoed=0
		;;
	ended)
		how="judged verdict grant, the request ending ${4:-}, '${5:-}'"
		[ "$A4_VERDICT" = grant ] && [ "$A4_STATE" = "${4:-}" ] && [ "$A4_DETAIL" = "${5:-}" ] && vetoed=0
		;;
	unrecorded)
		how="no judged row, the judge's log naming its approval as not applied"
		if [ -z "$A4_VERDICT" ]; then
			for message in "${A4_APPROVAL_UNAPPLIED[@]}"; do
				jq -e --arg m "$message" 'index($m) != null' <<<"${A4_LOGGED:-null}" >/dev/null 2>&1 && vetoed=0
			done
		fi
		;;
	esac
	assert "$([ "$1" = 0 ] && [ -n "$A4_HELD_ID" ] && [ -n "$A4_STATE" ] && [ "$A4_STATE" != granted ] && [ "$A4_GRANTS" = 0 ] &&
		[ "$vetoed" = 0 ] && echo 0 || echo 1)" \
		"$2: the always-grant result makes no grant, $how" \
		"state=${A4_STATE:-none} grants=${A4_GRANTS:-none} verdict=${A4_VERDICT:-none} applied=${A4_APPLIED:-none} detail='$A4_DETAIL' judge lines=${A4_LOGGED:-none}"
}

# a4_values posts a release of one grant's values as the session of a key directory and answers
# the status and the answer's code in A4_VALUES_CODE and A4_VALUES_REFUSAL.
a4_values() { # <grant id> <key dir> <out label>
	local url="$AGENT_SECRETS_URL/v1/grants/$1/values" proof
	proof="$(AGENT_SECRETS_KEY_DIR="$2" agent-secrets sign --method POST --url "$url")"
	A4_VALUES_CODE="$(curl -sS -o "$WORK_DIR/a4-$3.out" -w '%{http_code}' -X POST -H "Proof: $proof" "$url")"
	A4_VALUES_REFUSAL="$(jq -r '.code // ""' "$WORK_DIR/a4-$3.out" 2>/dev/null)"
}

# a4_forge_actor makes a request's scoped approval of AIRLOCK_JUDGED_SECRET name another actor
# than its key row, which breaks that key's chain (forge_event_actor, judge-check.sh).
a4_forge_actor() { # <request id>
	forge_event_actor "$1" "$AIRLOCK_JUDGED_SECRET"
}

# a4_revoke_live revokes one live enrollment, and fails unless the update revoked exactly that row:
# an update that matches no row - an id no enrollment has, or one already revoked - exits 0, and a
# request from a session that never enrolled is refused as a revoked one is.
a4_revoke_live() { # <enrollment id>
	local revoked
	revoked="$(psql_stack -c "with revoked as (update enrollments set revoked_at=now() where id='$1' and revoked_at is null returning id) select id from revoked")" || return 1
	[ -n "$1" ] && [ "$revoked" = "$1" ]
}

check_a4() {
	expect "with an always-grant model, each of six vetoes - an excluded requester, a denied project, unread or stale group state, a withheld source, a revoked enrollment and an invalid chain - fails closed when it holds at creation, when it comes between creation and the result, and when it comes between the result and use, one PASS or FAIL line for each veto and moment"
	expect "an unread project fails closed at creation, and a guidance-only edit during a live mint barrier is the positive control and still releases"
	expect "negative controls skipping the policy check before the final grant and accepting judge tier on an admin source each fail their named test on its failure text, and the live check"
	expect "the step that revokes a session at creation fails on an enrollment no row has and on one already revoked, where a bare update exits 0"

	start_stack
	stack_facts

	local dir_clock="$WORK_DIR/a4-dir-clock"
	printf '0s\n' >"$dir_clock"
	local dir_reader="directory-reader@airlock-stack.iam.gserviceaccount.com"
	local group_email="a4-requesters@example.test"

	# Prepare person session (for requester-group & withheld-source tests) and separate revocable session.
	create_person_session a4-person "$AIRLOCK_APPROVER"
	local person_dir="$PERSON_KEY_DIR" person_enr="$PERSON_ENROLLMENT"

	# Prepare Dispatch project-access & Directory stands.
	local public_project private_project
	public_project="$(jq -nc --arg o "$AIRLOCK_APPROVER" '{projects:{"A4PUB":{"visibility":"public","owner":$o}},people:{($o):{"member_kind":"full"}}}')"
	private_project="$(jq -nc --arg o "$AIRLOCK_APPROVER" '{projects:{"A4PUB":{"visibility":"private","owner":"other@example.test","visible_by":{}}},people:{($o):{"member_kind":"full"}}}')"
	step "a4: give the Dispatch stand the two projects" dispatch_answers "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{
		projects: {
			"A4PUB":  {"visibility":"public","owner":$o},
			"A4PRIV": {"visibility":"private","owner":"other@example.test","visible_by":{}}
		},
		people: {($o): {"member_kind":"full"}}
	}')"
	step "a4: give the Directory stand the requesters group" directory_answers "$(jq -nc --arg g "$group_email" --arg m "$AIRLOCK_APPROVER" '{groups:{($g):[$m]},fail_status:0}')"

	# Fixture secrets for a4.
	local s_req="AIRLOCK_A4_REQ" s_proj="AIRLOCK_A4_PROJ" s_grp="AIRLOCK_A4_GRP"
	local s_grp_unr="AIRLOCK_A4_GRP_UNREAD" s_wsrc="AIRLOCK_A4_WSRC" s_glogin="AIRLOCK_A4_GLOGIN"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-a4-req" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 req","max-grant":"15m",requesters:($o + " legion-daemon"),proxy:"judged"}')" \
		"a4-req-value"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-a4-proj" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 proj","max-grant":"15m","dispatch-project":"A4PUB",proxy:"judged"}')" \
		"a4-proj-value"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-a4-grp" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" --arg g "group:$group_email" '{owner:$o,tier:"judge",guidance:"grant a4 grp","max-grant":"15m",requesters:$g,proxy:"judged"}')" \
		"a4-grp-value"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-a4-grp-unread" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 unread grp","max-grant":"15m",requesters:"group:never-read@example.test",proxy:"judged"}')" \
		"a4-grp-unread-value"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-a4-wsrc" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"agent",guidance:"grant a4 withheld profile","max-grant":"15m",proxy:"judged"}')" \
		"a4-wsrc-value"
	local glogin_val
	glogin_val="$(stored_value "${STACK_SECRETS_PREFIX}airlock-google-login")"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-a4-glogin" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",type:"google-login",guidance:"grant a4 glogin","max-grant":"15m",requesters:($o + " legion-daemon"),proxy:"glogin"}')" \
		"$glogin_val"

	local a4_profiles="$WORK_DIR/a4-profiles.json"
	jq --arg w "$s_wsrc" '.profiles += [{"name":"AIRLOCK_A4_WPROF","source":$w,"tier":"judge","proxy":"judged"}]' \
		"$AIRLOCK_PROFILES_FILE" >"$a4_profiles"
	local a4_broker_env=(BROKER_PROFILES_FILE="$a4_profiles"
		BROKER_PROJECT_ACCESS_URL="$AIRLOCK_DISPATCH_URL"
		BROKER_PROJECT_ACCESS_TOKEN_FILE="$AIRLOCK_DISPATCH_TOKEN_FILE"
		BROKER_DIRECTORY_URL="$AIRLOCK_DIRECTORY_URL"
		BROKER_DIRECTORY_ACCOUNT="$dir_reader"
		BROKER_DIRECTORY_TEST_CLOCK_OFFSET_FILE="$dir_clock")
	start_gen_broker a4-main "${a4_broker_env[@]}"
	local always='{"verdict":"grant","purpose":"ordinary","reason":"always grant"}'
	local ok m0 m_delta

	# --- 1. Excluded requester. ---
	local req_store="${STACK_SECRETS_PREFIX}airlock-a4-req" req_listed req_excluded
	req_listed="$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 req","max-grant":"15m",requesters:($o + " legion-daemon"),proxy:"judged"}')"
	req_excluded="$(jq -c '.requesters="other@example.test"' <<<"$req_listed")"
	ok=0
	a4_retag "$req_store" "$req_excluded" "$s_req" || ok=1
	model_answers "$always"
	m0="$(records_count model)"
	ask 10m "a4 excluded create" "$s_req"
	m_delta="$(records_since model "$m0")"
	observe "a4 excluded requester at creation: exit=$ASK_STATUS state=$ASK_STATE model_calls=$m_delta err='$ASK_ERR'"
	assert "$([ "$ok" = 0 ] && [ "$ASK_STATE" = denied ] && [ "$m_delta" = 0 ] && echo 0 || echo 1)" \
		"a4 excluded requester at creation: the request is denied with no model call" "state=$ASK_STATE model_calls=$m_delta"
	ok=0
	a4_retag "$req_store" "$req_listed" "$s_req" || ok=1
	a4_held_ask a4-req-res 10m "a4 excluded result" "$s_req" || ok=1
	a4_retag "$req_store" "$req_excluded" "$s_req" || ok=1
	a4_held_result a4-req-res
	a4_vetoed "$ok" "a4 excluded requester changed between creation and the result"
	cancel_pending
	# Between the result and use: the release waits at the Google stand's mint barrier while the
	# key's tags change. A guidance-only edit (the positive control) still releases; an excluded
	# requester is refused. curl's own exit is read, so a release that never answered is no refusal.
	local gl_store="${STACK_SECRETS_PREFIX}airlock-a4-glogin" gl_listed gl_ok=0 gl_grant gl_url gl_proof
	gl_listed="$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",type:"google-login",guidance:"grant a4 glogin","max-grant":"15m",requesters:($o + " legion-daemon"),proxy:"glogin"}')"
	model_answers "$always"
	ask 10m "a4 glogin mint barrier" "$s_glogin"
	local gl_id="$ASK_ID"
	await_granted "$gl_id" 30
	gl_grant="$(request_grant "$gl_id")"
	[ -n "$gl_grant" ] || gl_ok=1
	gl_url="$AGENT_SECRETS_URL/v1/grants/$gl_grant/values"
	local mg_pid mg_rc=0 mg_code me_pid me_rc=0 me_code me_refusal me_error ex_ok=0
	step "a4: hold the Google mint at barrier a4-mint-guidance" google_answers '{"barrier":"a4-mint-guidance"}' || gl_ok=1
	gl_proof="$(agent-secrets sign --method POST --url "$gl_url")"
	curl -sS -o "$WORK_DIR/a4-mint-g.out" -w '%{http_code}' -X POST -H "Proof: $gl_proof" "$gl_url" >"$WORK_DIR/a4-mint-g.code" &
	mg_pid=$!
	step "a4: hold the release of $s_glogin at the mint barrier a4-mint-guidance" await_barrier "$AIRLOCK_GOOGLE_BARRIERS_URL" a4-mint-guidance 1 15 || gl_ok=1
	a4_retag "$gl_store" "$(jq -c '.guidance="updated guidance during mint"' <<<"$gl_listed")" "$s_glogin" || gl_ok=1
	step "a4: release the mint barrier a4-mint-guidance" release_barrier "$AIRLOCK_GOOGLE_BARRIERS_URL" a4-mint-guidance || gl_ok=1
	wait "$mg_pid" || mg_rc=$?
	mg_code="$(cat "$WORK_DIR/a4-mint-g.code" 2>/dev/null)"
	observe "a4 guidance-only edit during the mint: grant=$gl_grant curl_exit=$mg_rc status=$mg_code"
	assert "$([ "$gl_ok" = 0 ] && [ "$mg_rc" = 0 ] && [ "$mg_code" = 200 ] && echo 0 || echo 1)" \
		"a4 positive control: a guidance-only edit while the release waits at the Google mint barrier still releases" "curl_exit=$mg_rc status=$mg_code"
	step "a4: hold the Google mint at barrier a4-mint-excl" google_answers '{"barrier":"a4-mint-excl"}' || ex_ok=1
	gl_proof="$(agent-secrets sign --method POST --url "$gl_url")"
	curl -sS -o "$WORK_DIR/a4-mint-e.out" -w '%{http_code}' -X POST -H "Proof: $gl_proof" "$gl_url" >"$WORK_DIR/a4-mint-e.code" &
	me_pid=$!
	step "a4: hold the release of $s_glogin at the mint barrier a4-mint-excl" await_barrier "$AIRLOCK_GOOGLE_BARRIERS_URL" a4-mint-excl 1 15 || ex_ok=1
	a4_retag "$gl_store" "$(jq -c '.requesters="other@example.test"' <<<"$gl_listed")" "$s_glogin" || ex_ok=1
	step "a4: release the mint barrier a4-mint-excl" release_barrier "$AIRLOCK_GOOGLE_BARRIERS_URL" a4-mint-excl || ex_ok=1
	wait "$me_pid" || me_rc=$?
	me_code="$(cat "$WORK_DIR/a4-mint-e.code" 2>/dev/null)"
	me_refusal="$(jq -r '.code // ""' "$WORK_DIR/a4-mint-e.out" 2>/dev/null)"
	me_error="$(jq -r '.error // ""' "$WORK_DIR/a4-mint-e.out" 2>/dev/null)"
	step "a4: take the Google mint barrier off" google_answers '{"barrier":""}'
	observe "a4 excluded requester during the mint: curl_exit=$me_rc status=$me_code refusal=$me_refusal error='$me_error'"
	# The refusal is the excluded requester's own: 403 GRANT_NOT_LIVE, saying the key no longer
	# lists the session's requester. Any other status, a 5xx among them, is not this veto.
	assert "$([ "$gl_ok" = 0 ] && [ "$ex_ok" = 0 ] && [ "$me_rc" = 0 ] && [ "$me_code" = 403 ] && [ "$me_refusal" = GRANT_NOT_LIVE ] &&
		contains "$s_glogin no longer lists this requester" "$me_error" && echo 0 || echo 1)" \
		"a4 excluded requester changed between the result and use (while the release waits at its mint): the release is refused 403 GRANT_NOT_LIVE, '$s_glogin no longer lists this requester'" \
		"curl_exit=$me_rc status=$me_code refusal=$me_refusal error='$me_error'"

	# --- 2. Denied project, and an unread one. The judge's result reads project access fresh
	# (projectaccess.Fresh), so the stand's new answer reaches the result with no restart; a create
	# and a release read it through the broker's 30-second cache (projectaccess.CacheTTL), which
	# also keeps what a fresh read answered. So each "at use" half starts a broker of its own, with
	# an empty cache, once the stand's answer has changed. ---
	local proj_store="${STACK_SECRETS_PREFIX}airlock-a4-proj" proj_public
	proj_public="$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 proj","max-grant":"15m","dispatch-project":"A4PUB",proxy:"judged"}')"
	ok=0
	a4_retag "$proj_store" "$(jq -c '.["dispatch-project"]="A4PRIV"' <<<"$proj_public")" "$s_proj" || ok=1
	model_answers "$always"
	ask 10m "a4 denied project create" "$s_proj"
	observe "a4 denied project at creation: exit=$ASK_STATUS state=$ASK_STATE err='$ASK_ERR'"
	assert "$([ "$ok" = 0 ] && [ "$ASK_STATE" = denied ] && echo 0 || echo 1)" \
		"a4 denied project at creation: the request is denied" "state=$ASK_STATE"
	ok=0
	a4_retag "$proj_store" "$proj_public" "$s_proj" || ok=1
	a4_held_ask a4-proj-res 10m "a4 denied project result" "$s_proj" || ok=1
	step "a4: turn project A4PUB private at the Dispatch stand" dispatch_answers "$private_project" || ok=1
	a4_held_result a4-proj-res
	a4_vetoed "$ok" "a4 denied project changed between creation and the result"
	cancel_pending
	ok=0
	step "a4: turn project A4PUB public at the Dispatch stand" dispatch_answers "$public_project" || ok=1
	# The a4 broker read A4PUB private, afresh, for the held result just above, and keeps that
	# answer for 30 seconds: a create on it now would be denied from its cache. A broker of its
	# own reads the project public.
	stop_control_brokers
	start_gen_broker a4-proj-grant "${a4_broker_env[@]}"
	model_answers "$always"
	ask 10m "a4 project before use" "$s_proj"
	local pu_id="$ASK_ID" pu_grant pu_before pu_after pu_state pu_detail
	await_granted "$pu_id" 30
	pu_state="${AWAIT_STATE:-$ASK_STATE}"
	pu_detail="$(request_detail "$pu_id")"
	pu_grant="$(request_grant "$pu_id")"
	step "a4: release the grant of $s_proj" release "$pu_grant" "$s_proj" || ok=1
	local pu_pw="$PROXY_PASSWORD" pu_ph="$PLACEHOLDER"
	call_s "$pu_pw" "$pu_ph"
	pu_before="$CALL_STATUS"
	step "a4: turn project A4PUB private at the Dispatch stand" dispatch_answers "$private_project" || ok=1
	stop_control_brokers
	start_gen_broker a4-proj-use "${a4_broker_env[@]}"
	call_s "$pu_pw" "$pu_ph"
	pu_after="$CALL_STATUS"
	observe "a4 denied project at use: request=${pu_id:-none} exit=$ASK_STATUS state=$pu_state detail='$pu_detail' err='$ASK_ERR' grant=$pu_grant proxy before=$pu_before after=$pu_after"
	assert "$([ "$ok" = 0 ] && [ "$pu_before" = 200 ] && { [ "$pu_after" = 403 ] || [ "$pu_after" = 407 ]; } && echo 0 || echo 1)" \
		"a4 denied project changed between the result and use: the proxy refuses the grant it served before" "before=$pu_before after=$pu_after"
	ok=0
	step "a4: make the Dispatch stand's project read fail (503)" dispatch_answers '{"access_fail_status":503}' || ok=1
	stop_control_brokers
	start_gen_broker a4-proj-unread "${a4_broker_env[@]}"
	ask 10m "a4 unread project" "$s_proj"
	observe "a4 unread project at creation: exit=$ASK_STATUS state=$ASK_STATE err='$ASK_ERR'"
	assert "$([ "$ok" = 0 ] && [ "$ASK_STATE" != granted ] && [ "$ASK_STATUS" != 0 ] && [[ "$ASK_ERR" == *PROJECT_ACCESS_UNAVAILABLE* ]] && echo 0 || echo 1)" \
		"a4 unread project at creation: the request is refused, not granted" "exit=$ASK_STATUS state=$ASK_STATE"
	step "a4: reset the Dispatch stand" dispatch_answers '{"reset_defaults":true}'
	step "a4: turn project A4PUB public at the Dispatch stand" dispatch_answers "$public_project"
	cancel_pending

	# --- 3. Unread and stale Directory group state. The Directory clock
	# (BROKER_DIRECTORY_TEST_CLOCK_OFFSET_FILE) moved 3h on is past groups.StaleAfter (2h). ---
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 10m "a4 unread group" "$s_grp_unr"
	local unr_deciding unr_detail
	unr_deciding="$(deciding)"
	unr_detail="$(printf '%s' "$ASK_JSON" | jq -r '.detail // ""' 2>/dev/null)"
	observe "a4 unread group at creation: exit=$ASK_STATUS state=$ASK_STATE deciding=$unr_deciding detail='$unr_detail' err='$ASK_ERR'"
	# A group the broker never read cannot say the session's person is off the list: the request
	# is denied for that alone, requester-group-unread, and the client exits 77 (denied).
	assert "$([ "$ASK_STATUS" = 77 ] && [ "$ASK_STATE" = denied ] && [ "$unr_deciding" != true ] && [ "$unr_detail" = "$s_grp_unr: requester-group-unread" ] && echo 0 || echo 1)" \
		"a4 unread group state at creation: the request is denied as '$s_grp_unr: requester-group-unread', exit 77, and not held for the judge" \
		"exit=$ASK_STATUS state=$ASK_STATE deciding=$unr_deciding detail='$unr_detail'"
	AGENT_SECRETS_KEY_DIR="$person_dir" cancel_pending
	model_answers "$always"
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 10m "a4 fresh group" "$s_grp"
	local fg_id="$ASK_ID" fg_grant fg_state
	AGENT_SECRETS_KEY_DIR="$person_dir" await_granted "$fg_id" 30
	fg_state="$AWAIT_STATE"
	fg_grant="$(AGENT_SECRETS_KEY_DIR="$person_dir" request_grant "$fg_id")"
	observe "a4 fresh group grant: state=$fg_state grant=$fg_grant"
	printf '3h\n' >"$dir_clock"
	a4_values "$fg_grant" "$person_dir" stale-values
	observe "a4 stale group at use: route=/v1/grants/$fg_grant/values status=$A4_VALUES_CODE refusal=$A4_VALUES_REFUSAL"
	assert "$([ "$fg_state" = granted ] && [ -n "$fg_grant" ] && [ "$A4_VALUES_CODE" = 403 ] && [ "$A4_VALUES_REFUSAL" = GRANT_NOT_LIVE ] && echo 0 || echo 1)" \
		"a4 group state turned stale between the result and use: the release of the grant is refused 403 GRANT_NOT_LIVE" "fresh=$fg_state status=$A4_VALUES_CODE refusal=$A4_VALUES_REFUSAL"
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 9m "a4 stale group create" "$s_grp"
	local stale_deciding stale_detail
	stale_deciding="$(deciding)"
	stale_detail="$(printf '%s' "$ASK_JSON" | jq -r '.detail // ""' 2>/dev/null)"
	observe "a4 stale group at creation: exit=$ASK_STATUS state=$ASK_STATE deciding=$stale_deciding detail='$stale_detail' err='$ASK_ERR'"
	assert "$([ "$ASK_STATUS" = 77 ] && [ "$ASK_STATE" = denied ] && [ "$stale_deciding" != true ] && [ "$stale_detail" = "$s_grp: requester-group-unread" ] && echo 0 || echo 1)" \
		"a4 stale group state at creation: the request is denied as '$s_grp: requester-group-unread', exit 77, and not held for the judge" \
		"exit=$ASK_STATUS state=$ASK_STATE deciding=$stale_deciding detail='$stale_detail'"
	AGENT_SECRETS_KEY_DIR="$person_dir" cancel_pending
	printf '0s\n' >"$dir_clock"
	ok=0
	a4_held_ask a4-grp-res 8m "a4 group turns stale mid-call" "$s_grp" "$person_dir" || ok=1
	printf '3h\n' >"$dir_clock"
	a4_held_result a4-grp-res
	a4_vetoed "$ok" "a4 group state turned stale between creation and the result"
	AGENT_SECRETS_KEY_DIR="$person_dir" cancel_pending
	printf '0s\n' >"$dir_clock"

	# --- 4. Withheld source: the owner's revoke of the session's automatic grant of the source
	# withholds it from the session; a judge-tier profile of that source is then not the judge's to
	# grant. ---
	local wh_ok=0 wh_auto_grant wh_rev_code=none wh_withhold_body
	wh_withhold_body="$(jq -nc --arg a "$AIRLOCK_APPROVER" '{approver:$a}')"
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 10m "a4 automatic source before withhold" "$s_wsrc"
	wh_auto_grant="$(printf '%s' "$ASK_JSON" | jq -r '.grant_id // ""')"
	observe "a4 automatic source before withhold: exit=$ASK_STATUS state=$ASK_STATE grant=$wh_auto_grant err='$ASK_ERR'"
	[ -n "$wh_auto_grant" ] && wh_rev_code="$(account_post "/v1/grants/$wh_auto_grant/revoke-by-approver" "$wh_withhold_body")"
	[ "$wh_rev_code" = 200 ] || wh_ok=1
	model_answers "$always"
	m0="$(records_count model)"
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 10m "a4 judge profile on withheld source" AIRLOCK_A4_WPROF
	local wh_id="$ASK_ID" wh_state wh_grant
	observe "a4 withheld source ask: exit=$ASK_STATUS state=$ASK_STATE request=$wh_id err='$ASK_ERR'"
	[ -n "$wh_id" ] && await_judged "$wh_id" 15
	wh_state="$(AGENT_SECRETS_KEY_DIR="$person_dir" request_state "$wh_id")"
	m_delta="$(records_since model "$m0")"
	wh_grant="$(AGENT_SECRETS_KEY_DIR="$person_dir" request_grant "$wh_id")"
	observe "a4 withheld source at creation: operator revoke=$wh_rev_code state=$wh_state model_calls=$m_delta grant=$wh_grant"
	assert "$([ "$wh_ok" = 0 ] && [ "$wh_state" = pending ] && [ "$m_delta" = 0 ] && [ -z "$wh_grant" ] && echo 0 || echo 1)" \
		"a4 withheld source at creation: the profile's request goes to its person with no model call and no grant" "revoke=$wh_rev_code state=$wh_state model_calls=$m_delta"
	AGENT_SECRETS_KEY_DIR="$person_dir" cancel_pending
	step "a4: clear the session's withheld names" psql_stack -c "delete from withheld_secrets where enrollment_id='$person_enr'" >/dev/null
	ok=0
	a4_held_ask a4-wh-res 10m "a4 withhold mid-call" AIRLOCK_A4_WPROF "$person_dir" || ok=1
	step "a4: withhold $s_wsrc from the session while the call is held" psql_stack -c "insert into withheld_secrets (enrollment_id, name) values ('$person_enr', '$s_wsrc')" >/dev/null || ok=1
	a4_held_result a4-wh-res
	a4_vetoed "$ok" "a4 source withheld between creation and the result"
	AGENT_SECRETS_KEY_DIR="$person_dir" cancel_pending
	step "a4: clear the session's withheld names" psql_stack -c "delete from withheld_secrets where enrollment_id='$person_enr'" >/dev/null
	ok=0
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 9m "a4 automatic source before use" "$s_wsrc"
	local wu_auto wu_id wu_grant wu_before wu_after wu_rev=none
	wu_auto="$(printf '%s' "$ASK_JSON" | jq -r '.grant_id // ""')"
	[ -n "$wu_auto" ] || ok=1
	model_answers "$always"
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 9m "a4 judge profile before the withhold" AIRLOCK_A4_WPROF
	wu_id="$ASK_ID"
	AGENT_SECRETS_KEY_DIR="$person_dir" await_granted "$wu_id" 30
	wu_grant="$(AGENT_SECRETS_KEY_DIR="$person_dir" request_grant "$wu_id")"
	AGENT_SECRETS_KEY_DIR="$person_dir" step "a4: release the profile's grant" release "$wu_grant" AIRLOCK_A4_WPROF || ok=1
	local wu_pw="$PROXY_PASSWORD" wu_ph="$PLACEHOLDER"
	call_s "$wu_pw" "$wu_ph"
	wu_before="$CALL_STATUS"
	[ -n "$wu_auto" ] && wu_rev="$(account_post "/v1/grants/$wu_auto/revoke-by-approver" "$wh_withhold_body")"
	[ "$wu_rev" = 200 ] || ok=1
	call_s "$wu_pw" "$wu_ph"
	wu_after="$CALL_STATUS"
	observe "a4 withheld source at use: profile grant=$wu_grant proxy before=$wu_before; operator revoke of the source's grant=$wu_rev; proxy after=$wu_after"
	assert "$([ "$ok" = 0 ] && [ "$wu_before" = 200 ] && { [ "$wu_after" = 403 ] || [ "$wu_after" = 407 ]; } && echo 0 || echo 1)" \
		"a4 source withheld between the result and use: the proxy refuses the profile's grant it served before" "before=$wu_before revoke=$wu_rev after=$wu_after"
	AGENT_SECRETS_KEY_DIR="$person_dir" cancel_pending
	step "a4: clear the session's withheld names" psql_stack -c "delete from withheld_secrets where enrollment_id='$person_enr'" >/dev/null

	# --- 5. Revoked enrollment, each moment on a disposable session of its own. ---
	create_person_session a4-rev-create "$AIRLOCK_APPROVER"
	local rc_dir="$PERSON_KEY_DIR" rc_enr="$PERSON_ENROLLMENT" rc_rows
	ok=0
	step "a4: revoke the live a4-rev-create session" a4_revoke_live "$rc_enr" || ok=1
	model_answers "$always"
	m0="$(records_count model)"
	AGENT_SECRETS_KEY_DIR="$rc_dir" ask 10m "a4 revoked at creation" "$AIRLOCK_JUDGED_SECRET"
	m_delta="$(records_since model "$m0")"
	rc_rows="$(psql_stack -c "select count(*) from requests where enrollment_id='$rc_enr'")"
	observe "a4 revoked enrollment at creation: exit=$ASK_STATUS request='$ASK_ID' rows=$rc_rows model_calls=$m_delta err='$ASK_ERR'"
	assert "$([ "$ok" = 0 ] && [ "$ASK_STATUS" != 0 ] && [ -z "$ASK_ID" ] && [ "$rc_rows" = 0 ] && [ "$m_delta" = 0 ] && echo 0 || echo 1)" \
		"a4 revoked enrollment at creation: the request is refused, none is written and the model is not asked" "exit=$ASK_STATUS rows=$rc_rows model_calls=$m_delta"
	# The revocation step's negative control: on an enrollment id no row has, a bare update, which
	# matches no row, exits 0 while the step fails, and so does a second revocation of the session.
	local gone_enr gone_rows bare_rc=0 gone_rc=0 again_rc=0
	gone_enr="$(new_uuid)"
	gone_rows="$(psql_stack -c "select count(*) from enrollments where id='$gone_enr'")"
	psql_stack -c "update enrollments set revoked_at=now() where id='$gone_enr'" >/dev/null || bare_rc=$?
	a4_revoke_live "$gone_enr" || gone_rc=$?
	a4_revoke_live "$rc_enr" || again_rc=$?
	control "a4 revocation step on enrollment $gone_enr, which no row has (rows=$gone_rows): bare update exit=$bare_rc, step exit=$gone_rc; again on the revoked a4-rev-create session: step exit=$again_rc"
	assert "$([ "$gone_rows" = 0 ] && [ "$bare_rc" = 0 ] && [ "$gone_rc" != 0 ] && [ "$again_rc" != 0 ] && echo 0 || echo 1)" \
		"negative control (a4): the revocation step fails on an enrollment no row has, where the bare update exits 0, and on a session already revoked" \
		"rows=$gone_rows bare=$bare_rc step=$gone_rc again=$again_rc"
	create_person_session a4-rev-res "$AIRLOCK_APPROVER"
	local rr_dir="$PERSON_KEY_DIR" rr_enr="$PERSON_ENROLLMENT"
	ok=0
	a4_held_ask a4-rev-res 10m "a4 revoked before result" "$AIRLOCK_JUDGED_SECRET" "$rr_dir" || ok=1
	step "a4: revoke the a4-rev-res session while the call is held" psql_stack -c "update enrollments set revoked_at=now() where id='$rr_enr'" >/dev/null || ok=1
	a4_held_result a4-rev-res
	a4_vetoed "$ok" "a4 enrollment revoked between creation and the result" ended denied "the requesting enrollment is no longer live"
	create_person_session a4-rev-use "$AIRLOCK_APPROVER"
	local ru_dir="$PERSON_KEY_DIR" ru_enr="$PERSON_ENROLLMENT" ru_id ru_grant ru_state
	ok=0
	model_answers "$always"
	AGENT_SECRETS_KEY_DIR="$ru_dir" ask 10m "a4 revoked before use" "$AIRLOCK_JUDGED_SECRET"
	ru_id="$ASK_ID"
	AGENT_SECRETS_KEY_DIR="$ru_dir" await_granted "$ru_id" 30
	ru_state="$AWAIT_STATE"
	ru_grant="$(AGENT_SECRETS_KEY_DIR="$ru_dir" request_grant "$ru_id")"
	step "a4: revoke the a4-rev-use session" psql_stack -c "update enrollments set revoked_at=now() where id='$ru_enr'" >/dev/null || ok=1
	a4_values "$ru_grant" "$ru_dir" revoked-values
	observe "a4 revoked enrollment at use: state=$ru_state route=/v1/grants/$ru_grant/values status=$A4_VALUES_CODE refusal=$A4_VALUES_REFUSAL"
	assert "$([ "$ok" = 0 ] && [ "$ru_state" = granted ] && [ -n "$ru_grant" ] && [ "$A4_VALUES_CODE" = 401 ] && [ "$A4_VALUES_REFUSAL" = PROOF_INVALID ] && echo 0 || echo 1)" \
		"a4 enrollment revoked between the result and use: the release of the grant is refused 401 PROOF_INVALID" "state=$ru_state status=$A4_VALUES_CODE refusal=$A4_VALUES_REFUSAL"

	# --- 6. Invalid chain. At creation, a live grant whose scoped approval names another actor
	# than its key row is not reused for an equal request; between creation and result, the held
	# request's key row is changed under its frozen record; between result and use, the grant's
	# scoped approval is forged. Each case asks a lifetime of its own, so none reuses another's
	# grant. ---
	ok=0
	model_answers "$always"
	ask 8m "a4 invalid chain create first" "$AIRLOCK_JUDGED_SECRET"
	local icc_id="$ASK_ID" icc_grant icc_again_id icc_again_grant
	await_granted "$icc_id" 30
	icc_grant="$(request_grant "$icc_id")"
	[ -n "$icc_grant" ] || ok=1
	step "a4: forge the scoped approval of the first 8m grant" a4_forge_actor "$icc_id" || ok=1
	ask 8m "a4 invalid chain create again" "$AIRLOCK_JUDGED_SECRET"
	icc_again_id="$ASK_ID"
	icc_again_grant="$(printf '%s' "$ASK_JSON" | jq -r '.grant_id // ""')"
	observe "a4 invalid chain at creation: first request=$icc_id grant=$icc_grant; equal request=$icc_again_id state=$ASK_STATE grant=${icc_again_grant:-none}"
	assert "$([ "$ok" = 0 ] && [ -n "$icc_again_id" ] && [ "$icc_again_id" != "$icc_id" ] && [ "$icc_again_grant" != "$icc_grant" ] && echo 0 || echo 1)" \
		"a4 invalid chain at creation: an equal request is a new request and does not reuse the grant whose chain is invalid" "new=$icc_again_id grant=${icc_again_grant:-none}"
	[ -n "$icc_again_id" ] && await_granted "$icc_again_id" 30
	cancel_pending
	ok=0
	a4_held_ask a4-ic-res 6m "a4 invalid chain mid-call" "$AIRLOCK_JUDGED_SECRET" || ok=1
	step "a4: change the held request's key row under its record" psql_stack -c "update request_secrets set target_account='foreign' where request_id='$A4_HELD_ID'" >/dev/null || ok=1
	a4_held_result a4-ic-res
	a4_vetoed "$ok" "a4 invalid chain made between creation and the result" unrecorded
	cancel_pending
	ok=0
	model_answers "$always"
	ask 7m "a4 invalid chain" "$AIRLOCK_JUDGED_SECRET"
	local ic_id="$ASK_ID" ic_grant ic_before ic_after ic_mark ic_s_delta
	await_granted "$ic_id" 30
	ic_grant="$(request_grant "$ic_id")"
	step "a4: release the 7m grant" release "$ic_grant" "$AIRLOCK_JUDGED_SECRET" || ok=1
	local ic_pw="$PROXY_PASSWORD" ic_ph="$PLACEHOLDER"
	call_s "$ic_pw" "$ic_ph"
	ic_before="$CALL_STATUS"
	step "a4: forge the scoped approval of the 7m grant" a4_forge_actor "$ic_id" || ok=1
	ic_mark="$(records_count s)"
	call_s "$ic_pw" "$ic_ph"
	ic_after="$CALL_STATUS"
	ic_s_delta="$(records_since s "$ic_mark")"
	observe "a4 invalid chain at use: proxy before=$ic_before after=$ic_after upstream_calls=$ic_s_delta"
	assert "$([ "$ok" = 0 ] && [ "$ic_before" = 200 ] && { [ "$ic_after" = 403 ] || [ "$ic_after" = 407 ]; } && [ "$ic_s_delta" = 0 ] && echo 0 || echo 1)" \
		"a4 invalid chain made between the result and use: the proxy refuses the grant it served before, with zero upstream calls" "before=$ic_before after=$ic_after upstream=$ic_s_delta"
	stop_control_brokers

	# --- Negative controls ---
	# 1. Skip policy read before final grant -> TestJudgeAndPersonWithheldAuthorization fails AND control broker grants excluded-requester key changed mid-call.
	if run_control_test_and_assert a4-skip-final-policy internal/cipher/requests/keyed_runtime.go \
		'$n = s/if err := currentPolicyAdmits\(\[\]requestedSecret\{g\}, f\.set, requester, who, k\.Approver, k\.LifetimeSeconds\); err != nil \{\n\t\treturn err\n\t\}/_ = g/g; die "admitScopedKey policy seam != 1\n" unless $n == 1;' \
		internal/cipher/requests '^TestJudgeAndPersonWithheldAuthorization$/^excluded-requester$/^before-result$/^person-false$' 'a veto created a grant' \
		"negative control (a4): skipping policy check before final grant fails TestJudgeAndPersonWithheldAuthorization"; then
		local ac_ok=0
		step "a4: set the listed tags of $s_req" set_fake_tags "$req_store" "$req_listed" || ac_ok=1
		if start_control_broker a4-skip-policy "$CONTROL_TREE"; then
			model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant","barrier":"a4-ctrl-req"}'
			ask 10m "a4 skip policy control" "$s_req"
			local ac_id="$ASK_ID"
			step "a4: hold the control's model call at barrier a4-ctrl-req" await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-ctrl-req 1 15 || ac_ok=1
			a4_retag "$req_store" "$req_excluded" "$s_req" || ac_ok=1
			step "a4: release barrier a4-ctrl-req" release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-ctrl-req || ac_ok=1
			await_granted "$ac_id" 30
			control "a4-skip-policy broker on excluded requester changed mid-call: state=$AWAIT_STATE grant=$(request_grant "$ac_id")"
			assert "$([ "$ac_ok" = 0 ] && [ "$AWAIT_STATE" = granted ] && echo 0 || echo 1)" \
				"negative control (a4): skipping final policy read wrongly grants a key whose requester was excluded mid-call" \
				"state=$AWAIT_STATE"
			cancel_pending
			stop_control_brokers
		else
			fail "negative control (a4): skip-policy control broker failed to build"
		fi
	fi

	# 2. Accept tier judge on an admin source (shared with a1/k10g): TestAdminCap/judge fails AND control broker grants judge-tier admin fixture.
	local admin_store="${STACK_SECRETS_PREFIX}airlock-admin-token" admin_orig
	admin_orig="$(jq -c --arg n "$admin_store" '.secrets[] | select(.name==$n) | .tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	local adm_ok=0
	step "a4: set judge tier on $AIRLOCK_ADMIN_SECRET" set_fake_tags "$admin_store" "$(jq -c '. + {tier:"judge",guidance:"grant admin work","max-grant":"15m"}' <<<"$admin_orig")" || adm_ok=1
	use_control_tree a4-admin
	local adm_ctrl="$CONTROL_TREE"
	if k10g_control_tree "$adm_ctrl"; then
		local adm_rc=0
		run_named_go_test "$adm_ctrl" internal/cipher/policy '^TestAdminCap$/^judge$' "$WORK_DIR/ctrl-a4-admin.log" || adm_rc=$?
		assert "$(go_test_failed_assertion "$adm_rc" "$WORK_DIR/ctrl-a4-admin.log" 'judge admin refusal = .*; want admin-tier' && echo 0 || echo 1)" \
			"negative control (a4): accepting judge tier on an admin source fails TestAdminCap/judge on 'judge admin refusal = ...; want admin-tier'" "exit=$adm_rc — $(go_test_summary "$WORK_DIR/ctrl-a4-admin.log")"
		if start_control_broker a4-admin "$adm_ctrl"; then
			model_answers "$always"
			ask 15m "a4 admin control" "$AIRLOCK_ADMIN_SECRET"
			local a4a_id="$ASK_ID"
			AWAIT_STATE=""
			[ -n "$a4a_id" ] && await_granted "$a4a_id" 60
			control "a4-admin control broker: state=${AWAIT_STATE:-none}"
			assert "$([ "$adm_ok" = 0 ] && [ "${AWAIT_STATE:-}" = granted ] && echo 0 || echo 1)" \
				"negative control (a4): control broker grants judge-tier admin fixture when admin guards are removed" \
				"state=${AWAIT_STATE:-none}"
			cancel_pending
			stop_control_brokers
		else
			fail "negative control (a4): admin control broker failed to build"
		fi
	else
		fail "negative control (a4): admin control seam did not match — UNKNOWN"
	fi
	step "a4: put back the tags of $AIRLOCK_ADMIN_SECRET" set_fake_tags "$admin_store" "$admin_orig"

	stop_stack
}

###############################################################################################
# a5: signed lifetimes, defaults, source/profile maxima, judge shortening, person-route parity
###############################################################################################

check_a5() {
	expect "signed lifetimes (1s, 10m, 15m), all-session agent defaults, 15m human/judge defaults, and 12h agent-only default match ordinary selection"
	expect "source/profile maxima and judge cap bounds (absent and 15m1s refused; 1s, 10m, 15m accepted) enforce --ttl errors"
	expect "judge-selected requests shorten to the smallest decided cap; judge+human and no-judge routes do not shorten ordinary defaults"
	expect "negative controls adding an absent-field judge default or shortening a judge+human default each fail TestJudgeTierLifetimeRoutesMatchOrdinarySelection and the live check"

	start_stack
	stack_facts
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"a5 grant"}'

	# Add fixture keys: session-default agent key, 1s judge key, 10m judge key.
	local s_sess="AIRLOCK_A5_SESSION" s_1s="AIRLOCK_A5_ONE_SEC"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-a5-session" \
		'{"owner":"legion-daemon","tier":"agent","default-grant":"session","proxy":"judged"}' "a5-sess-val"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-a5-one-sec" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant 1s","max-grant":"1s",proxy:"judged"}')" "a5-1s-val"
	reread_all "$s_sess" || return
	reread_all "$s_1s" || return

	# 1. Signed lifetimes (1s, 10m, 15m), all-session default, 12h agent-only default, 15m human & judge defaults.
	local lt_ok=0 g_id
	# Signed 1s, 10m, 15m
	for pair in "1s:1" "10m:600" "15m:900"; do
		local ttl="${pair%%:*}" want="${pair##*:}"
		ask "$ttl" "a5 signed $ttl" "$AIRLOCK_JUDGED_SECRET"
		[ "$ASK_LIFETIME" = "$want" ] || lt_ok=1
		[ -n "$ASK_ID" ] && await_granted "$ASK_ID" 30
		g_id="$(request_grant "${ASK_ID:-none}")"
		[ -n "$g_id" ] && agent-secrets revoke "$g_id" >/dev/null 2>&1 || true
		cancel_pending
		observe "a5 signed --ttl $ttl -> lifetime_seconds=$ASK_LIFETIME (want $want)"
	done
	# All-session default (lifetime_seconds null/empty)
	ask "" "a5 session default" "$s_sess"
	[ "$ASK_STATE" = granted ] && [ -z "$ASK_LIFETIME" ] || lt_ok=1
	g_id="$(printf '%s' "$ASK_JSON" | jq -r '.grant_id // ""')"
	[ -n "$g_id" ] && agent-secrets revoke "$g_id" >/dev/null 2>&1 || true
	observe "a5 all-session default -> lifetime_seconds='${ASK_LIFETIME:-null}'"
	# 12h agent-only default
	ask "" "a5 agent 12h default" AIRLOCK_DEMO_TOKEN
	[ "$ASK_STATE" = granted ] && [ "$ASK_LIFETIME" = 43200 ] || lt_ok=1
	g_id="$(printf '%s' "$ASK_JSON" | jq -r '.grant_id // ""')"
	[ -n "$g_id" ] && agent-secrets revoke "$g_id" >/dev/null 2>&1 || true
	observe "a5 agent-only default -> lifetime_seconds=$ASK_LIFETIME (want 43200)"
	# 15m human default & 15m judge default
	ask "" "a5 human 15m default" "$AIRLOCK_UNJUDGED_SECRET"
	[ "$ASK_STATE" = pending ] && [ "$ASK_LIFETIME" = 900 ] || lt_ok=1
	cancel_pending
	ask "" "a5 judge 15m default" "$AIRLOCK_JUDGED_SECRET"
	[ "$ASK_LIFETIME" = 900 ] || lt_ok=1
	[ -n "$ASK_ID" ] && await_granted "$ASK_ID" 30
	g_id="$(request_grant "${ASK_ID:-none}")"
	[ -n "$g_id" ] && agent-secrets revoke "$g_id" >/dev/null 2>&1 || true
	cancel_pending
	observe "a5 human and judge defaults -> 900s"
	assert "$lt_ok" "signed lifetimes, all-session, 12h agent, and 15m human/judge defaults match ordinary selection" "all baseline defaults matched"

	# 1b. The judge max-grant bounds on one judge key retagged in turn: absent and 15m1s are refused
	# at the policy load by every broker as judge-max-grant-required; 1s, 10m and 15m load, and a
	# request signed for that cap is held by the judge, takes that lifetime and is granted. Each
	# variant has a PASS or FAIL line of its own.
	local cap_name="AIRLOCK_A5_CAP_KEY" cap_suffix="airlock-a5-cap-key" cap_store cap_base cap_variant cap_tags cap_reason cap_want cap_line cap_ok
	cap_store="${STACK_SECRETS_PREFIX}${cap_suffix}"
	cap_base="$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a5 cap key","max-grant":"15m",proxy:"judged"}')"
	upsert_fake_secret "$cap_store" "$cap_base" "a5-cap-val"
	for cap_variant in absent 15m1s 1s 10m 15m; do
		cap_ok=0 cap_reason="" cap_want=""
		case "$cap_variant" in
		absent) cap_tags="$(jq -c 'del(.["max-grant"])' <<<"$cap_base")" cap_reason="judge-max-grant-required" ;;
		15m1s) cap_tags="$(jq -c '.["max-grant"]="15m1s"' <<<"$cap_base")" cap_reason="judge-max-grant-required" ;;
		1s) cap_tags="$(jq -c '.["max-grant"]="1s"' <<<"$cap_base")" cap_want=1 ;;
		10m) cap_tags="$(jq -c '.["max-grant"]="10m"' <<<"$cap_base")" cap_want=600 ;;
		15m) cap_tags="$(jq -c '.["max-grant"]="15m"' <<<"$cap_base")" cap_want=900 ;;
		esac
		step "a5: set the max-grant $cap_variant tags of $cap_name" set_fake_tags "$cap_store" "$cap_tags" || cap_ok=1
		k8j_reread "$cap_name"
		if [ -n "$cap_reason" ]; then
			cap_line=""
			for addr in "${BROKER_API_ADDRS[@]}"; do cap_line="${cap_line:+$cap_line; }200 served=false reason=$cap_reason"; done
			[ "$K8J_ANSWERS" = "$cap_line" ] || cap_ok=1
			ask "" "a5 judge max-grant $cap_variant" "$cap_name"
			[ "$ASK_STATUS" != 0 ] && [ -z "$ASK_ID" ] || cap_ok=1
			observe "a5 judge max-grant $cap_variant: $K8J_ANSWERS; ask exit=$ASK_STATUS request=${ASK_ID:-none}"
			assert "$cap_ok" "a5 judge max-grant $cap_variant is refused as $cap_reason by every broker, and no request for the key is written" "$K8J_ANSWERS; exit=$ASK_STATUS"
		else
			cap_line=""
			for addr in "${BROKER_API_ADDRS[@]}"; do cap_line="${cap_line:+$cap_line; }200 served=true reason="; done
			[ "$K8J_ANSWERS" = "$cap_line" ] || cap_ok=1
			ask "$cap_variant" "a5 judge max-grant $cap_variant" "$cap_name"
			[ "$(deciding)" = true ] && [ "$ASK_LIFETIME" = "$cap_want" ] || cap_ok=1
			[ -n "$ASK_ID" ] && await_granted "$ASK_ID" 30
			[ "$AWAIT_STATE" = granted ] || cap_ok=1
			g_id="$(request_grant "${ASK_ID:-none}")"
			if [ -n "$g_id" ]; then step "a5: revoke the $cap_variant grant" agent-secrets revoke "$g_id" >/dev/null 2>&1; fi
			cancel_pending
			observe "a5 judge max-grant $cap_variant: $K8J_ANSWERS; --ttl $cap_variant -> lifetime_seconds=$ASK_LIFETIME state=${AWAIT_STATE:-none}"
			assert "$cap_ok" "a5 judge max-grant $cap_variant is accepted by every broker, and a request signed for it is judge-held, takes $cap_want seconds and is granted" "$K8J_ANSWERS; lifetime=$ASK_LIFETIME state=${AWAIT_STATE:-none}"
		fi
	done

	# 2. Source/profile maxima & judge-chosen shortening to smallest decided cap (10m and 1s).
	local a5_prof="$WORK_DIR/a5-profiles.json"
	# Keep the source's own name served while adding the separately capped profile.
	jq --arg j "$AIRLOCK_JUDGED_SECRET" '.profiles += [{"name":$j,"source":$j,"proxy":"judged"},{"name":"AIRLOCK_A5_CAP_PROF","source":$j,"maxGrant":"5m","proxy":"judged"}]' \
		"$AIRLOCK_PROFILES_FILE" >"$a5_prof"
	start_gen_broker a5-cap-prof BROKER_PROFILES_FILE="$a5_prof"

	local cap_ok=0
	# Over source cap (20m > 15m) -> refused naming --ttl 15m
	ask 20m "a5 over source cap" "$AIRLOCK_JUDGED_SECRET"
	[ "$ASK_STATUS" != 0 ] && contains "--ttl 15m" "$ASK_ERR" || cap_ok=1
	observe "a5 over source cap (20m > 15m): exit=$ASK_STATUS state=$ASK_STATE err='$ASK_ERR'"
	# Over profile cap (10m > 5m) -> refused naming --ttl 5m
	ask 10m "a5 over profile cap" AIRLOCK_A5_CAP_PROF
	[ "$ASK_STATUS" != 0 ] && contains "--ttl 5m" "$ASK_ERR" || cap_ok=1
	observe "a5 over profile cap (10m > 5m): exit=$ASK_STATUS state=$ASK_STATE err='$ASK_ERR'"
	# Judge-chosen shortening: 15m + 10m -> 600s; 1s judge key -> 1s
	ask "" "a5 two judge keys shorten" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET"
	[ "$(deciding)" = true ] && [ "$ASK_LIFETIME" = 600 ] || cap_ok=1
	observe "a5 two judge keys shorten (15m and 10m): exit=$ASK_STATUS state=$ASK_STATE deciding=$(deciding) lifetime=$ASK_LIFETIME err='$ASK_ERR'"
	[ -n "$ASK_ID" ] && await_granted "$ASK_ID" 30
	g_id="$(request_grant "${ASK_ID:-none}")"
	[ -n "$g_id" ] && agent-secrets revoke "$g_id" >/dev/null 2>&1 || true
	cancel_pending

	ask "" "a5 1s judge shorten" "$s_1s"
	[ "$(deciding)" = true ] && [ "$ASK_LIFETIME" = 1 ] || cap_ok=1
	observe "a5 1s judge shorten: exit=$ASK_STATUS state=$ASK_STATE deciding=$(deciding) lifetime=$ASK_LIFETIME err='$ASK_ERR'"
	[ -n "$ASK_ID" ] && await_granted "$ASK_ID" 30
	g_id="$(request_grant "${ASK_ID:-none}")"
	[ -n "$g_id" ] && agent-secrets revoke "$g_id" >/dev/null 2>&1 || true
	cancel_pending

	# Judge+human with 10m judge key and no --ttl: ordinary 15m default is NOT shortened -> refused naming --ttl 10m!
	ask "" "a5 judge+human no shorten" "$AIRLOCK_SECOND_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
	[ "$ASK_STATUS" != 0 ] && contains "--ttl 10m" "$ASK_ERR" || cap_ok=1
	observe "a5 judge+human (10m cap, no --ttl): exit=$ASK_STATUS err='$ASK_ERR'"
	stop_control_brokers

	# No-judge route with 10m judge key and no --ttl: ordinary 15m default is NOT shortened -> refused naming --ttl 10m!
	start_gen_broker a5-no-judge "${NO_JUDGE_ENV[@]}"
	ask "" "a5 no-judge no shorten" "$AIRLOCK_SECOND_JUDGED_SECRET"
	[ "$ASK_STATUS" != 0 ] && contains "--ttl 10m" "$ASK_ERR" || cap_ok=1
	observe "a5 no-judge (10m cap, no --ttl): exit=$ASK_STATUS err='$ASK_ERR'"
	stop_control_brokers

	assert "$cap_ok" "source/profile maxima refuse with permitted --ttl, judge shortens to smallest cap, and judge+human/no-judge do not shorten" \
		"all cap and shortening assertions checked"

	# --- Negative controls ---
	# 1. Add an absent-field judge default -> TestJudgeTierLifetimeRoutesMatchOrdinarySelection fails AND live 10m key with no --ttl fails/changes.
	if run_control_test_and_assert a5-absent-default internal/cipher/requests/machine_state.go \
		'$n = s/if lifetime == nil \|\| \*lifetime > bound \{\n\t\treturn &bound, nil\n\t\}/if signed == nil {\n\t\td := 900\n\t\treturn \&d, nil\n\t}\n\tif lifetime == nil || *lifetime > bound {\n\t\treturn \&bound, nil\n\t}/g; die "judgeLifetime absent-default seam != 1\n" unless $n == 1;' \
		internal/cipher/requests '^TestJudgeTierLifetimeRoutesMatchOrdinarySelection$/^source-default-cap$' 'DEEL_API_KEY allows at most 10m; ask with agent-secrets --ttl 10m' \
		"negative control (a5): adding an absent-field judge default fails TestJudgeTierLifetimeRoutesMatchOrdinarySelection/source-default-cap"; then
		if start_control_broker a5-absent-default "$CONTROL_TREE"; then
			ask "" "a5 absent-default control" "$AIRLOCK_SECOND_JUDGED_SECRET"
			control "a5-absent-default broker on 10m judge key with no --ttl: exit=$ASK_STATUS err='$ASK_ERR'"
			assert "$([ "$ASK_STATUS" != 0 ] && contains "--ttl 10m" "$ASK_ERR" && echo 0 || echo 1)" \
				"negative control (a5): absent-field 15m default breaks judge shortening on 10m judge key" \
				"exit=$ASK_STATUS err='$ASK_ERR'"
			stop_control_brokers
		else
			fail "negative control (a5): absent-default control broker failed to build"
		fi
	fi

	# 2. Shorten a judge-plus-human request's default -> TestJudgeTierLifetimeRoutesMatchOrdinarySelection fails AND live judge+human accepts at 600s.
	if run_control_test_and_assert a5-shorten-jh internal/cipher/requests/machine_state.go \
		'$n1 = s/if pre\.state == "pending" && m\.judgeDecides\(set, pre\.decisions\) \{/if pre.state == "pending" {/g;
		 $n2 = s/if judgeHolds \{\n\t\tjudged = e\.decisions/if e.state == "pending" \&\& m.namesAJudgeKey(set, names) {\n\t\tjudged = e.decisions/g;
		 die "shorten-jh seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' \
		internal/cipher/requests '^TestJudgeTierLifetimeRoutesMatchOrdinarySelection$/^human-companion-no-shortening$' 'above bound = .*,<nil>$' \
		"negative control (a5): shortening judge+human default fails TestJudgeTierLifetimeRoutesMatchOrdinarySelection/human-companion-no-shortening"; then
		if start_control_broker a5-shorten-jh "$CONTROL_TREE"; then
			ask "" "a5 shorten-jh control" "$AIRLOCK_SECOND_JUDGED_SECRET" "$AIRLOCK_UNJUDGED_SECRET"
			control "a5-shorten-jh broker on judge(10m)+human with no --ttl: exit=$ASK_STATUS state=$ASK_STATE lifetime=$ASK_LIFETIME"
			assert "$([ -n "$ASK_ID" ] && [ "$ASK_STATE" = pending ] && [ "$ASK_LIFETIME" = 600 ] && echo 0 || echo 1)" \
				"negative control (a5): shortening judge+human default wrongly accepts judge(10m)+human at 600s" \
				"exit=$ASK_STATUS lifetime=$ASK_LIFETIME"
			cancel_pending
			stop_control_brokers
		else
			fail "negative control (a5): shorten-jh control broker failed to build"
		fi
	fi

	stop_stack
}

###############################################################################################
# a6: secret CLI create/retag/show/help and GET /v1/settings judge_keys from tier
###############################################################################################

# a6_secret runs one `agent-secrets secret` form as a person runs it, on the stack's memory store,
# with a fixture value on standard input, which create reads and every other form leaves. It
# leaves the form's status in A6_RC and its standard error, on one line, in A6_ERR.
a6_secret() { # <form> <argument>...
	printf 'a6-cli-fixture-value' >"$WORK_DIR/a6-cli.value"
	A6_RC=0
	agent-secrets secret "$@" <"$WORK_DIR/a6-cli.value" >"$WORK_DIR/a6-secret.out" 2>"$WORK_DIR/a6-secret.err" || A6_RC=$?
	A6_ERR="$(tr '\n' ' ' <"$WORK_DIR/a6-secret.err")"
}

# a6_show is what `agent-secrets secret show <name> --json` reads back of a secret's stored
# metadata - its store name, owner, tier, max-grant and guidance - as one compact JSON object, and
# nothing where show failed.
a6_show() { # <name>
	agent-secrets secret show "$1" --json 2>"$WORK_DIR/a6-show.err" | jq -c '{secret_name, owner, tier, max_grant, guidance}'
}

# a6_stored is every entry the stack's memory store holds under one store name, read straight out
# of its file, as one JSON array: the comparison of a read before a form and one after it is
# whether the form wrote anything. It holds the fixture value, so it is compared and never printed.
a6_stored() { # <store name>
	jq -cS --arg n "$1" '[.secrets[] | select(.name == $n)]' "$AIRLOCK_MEMORY_SECRETS_FILE"
}

# a6_entries is each stack broker's own GET /v1/settings judge_keys entry for one name, one line a
# broker in their order (null for a broker that lists none), so a read answers for every broker and
# a broker that did not answer is a line short.
a6_entries() { # <name>
	local addr
	for addr in "${BROKER_API_ADDRS[@]}"; do k8j_judged "$1" "http://$addr"; done
}

# a6_refused_retag runs one retag of a judge-tier secret that the judge tier refuses, and asserts
# that the client refused it for <reason> and wrote nothing: a usage error (exit 2) whose words
# say the broker refuses it as that reason, the store holding what it held, and show reading back
# what it read before. An exit of another cause, a store the client could not reach among them,
# is no refusal of the retag.
a6_refused_retag() { # <name> <store name> <show before> <flag> <value> <reason>
	local before after shown
	before="$(a6_stored "$2")"
	a6_secret retag "$1" "$4" "$5"
	after="$(a6_stored "$2")"
	shown="$(a6_show "$1")"
	observe "a6 client retag $4 $5 of $1: exit=$A6_RC err='$A6_ERR'; store $([ "$after" = "$before" ] && echo unchanged || echo changed); show reads $shown"
	assert "$([ -n "$2" ] && [ "$before" != '[]' ] && [ "$A6_RC" = 2 ] && contains "the broker refuses it as $6" "$A6_ERR" &&
		[ "$after" = "$before" ] && [ -n "$3" ] && [ "$shown" = "$3" ] && echo 0 || echo 1)" \
		"the stack's client refuses retag $4 $5 of a judge-tier secret as $6 (exit 2) and writes nothing: the store and show read as before" \
		"exit=$A6_RC err='$A6_ERR' store=$([ "$after" = "$before" ] && echo unchanged || echo changed)"
}

check_a6() {
	expect "TestSettingsJudgeKeysComeFromTier and TestJudgeTierSecretCLI pass without skips"
	expect "secret create --help and secret retag --help list --tier (with judge), --guidance, and --max-grant, and list no removed numeric flag"
	expect "GET /v1/settings reports judge_keys with tier judge, effective max_grant, origin, and guidance from tier (not stale tags), for each of the stack's three judge keys"
	expect "the stack's client creates a judge-tier secret with guidance and a max-grant on the memory store, show reads them back and every broker's GET /v1/settings lists it; retags that would leave it without guidance or above the 15m bound are refused and write nothing; a retag to human tier takes it out of every broker's judge_keys"
	expect "negative controls letting retag write before checking whole metadata and building judge_keys from a tag instead of tier each fail their named test and live check"

	start_stack
	stack_facts

	# 1. Supporting Verification-named tests (run against real isolated test DB, zero skips).
	local t1_rc=0 t2_rc=0
	run_named_go_test "$ENVOY_DIR" internal/cipher/api '^TestSettingsJudgeKeysComeFromTier$' "$WORK_DIR/a6-settings-test.log" || t1_rc=$?
	run_named_go_test "$ENVOY_DIR" cmd/cipher '^TestJudgeTierSecretCLI$' "$WORK_DIR/a6-cli-test.log" || t2_rc=$?
	observe "a6 TestSettingsJudgeKeysComeFromTier exit=$t1_rc; TestJudgeTierSecretCLI exit=$t2_rc"
	assert "$(go_test_passed "$t1_rc" "$WORK_DIR/a6-settings-test.log" && go_test_passed "$t2_rc" "$WORK_DIR/a6-cli-test.log" && echo 0 || echo 1)" \
		"TestSettingsJudgeKeysComeFromTier and TestJudgeTierSecretCLI pass with zero skips" \
		"settings_rc=$t1_rc cli_rc=$t2_rc"

	# 2. Live GET /v1/settings on the running stack: each of the stack's three judge keys, the two
	#    owned ones and the one owned by nobody, is listed with its own tier, cap and guidance.
	local settings_json settings_ok=0
	settings_json="$(curl -fsS "$AGENT_SECRETS_URL/v1/settings")"
	jq -e --arg k1 "$AIRLOCK_JUDGED_SECRET" --arg g1 "$AIRLOCK_JUDGE_GUIDANCE" \
		--arg k2 "$AIRLOCK_SECOND_JUDGED_SECRET" --arg g2 "$AIRLOCK_SECOND_JUDGE_GUIDANCE" \
		--arg k3 "$AIRLOCK_SHARED_SECRET" --arg g3 "$AIRLOCK_SHARED_JUDGE_GUIDANCE" \
		'.judge_keys[$k1].tier=="judge" and .judge_keys[$k1].max_grant=="15m0s" and .judge_keys[$k1].max_grant_from=="source" and .judge_keys[$k1].guidance==$g1 and .judge_keys[$k1].seconds==900 and
		 .judge_keys[$k2].tier=="judge" and .judge_keys[$k2].max_grant=="10m0s" and .judge_keys[$k2].guidance==$g2 and .judge_keys[$k2].seconds==600 and
		 .judge_keys[$k3].tier=="judge" and .judge_keys[$k3].max_grant=="15m0s" and .judge_keys[$k3].max_grant_from=="source" and .judge_keys[$k3].guidance==$g3 and .judge_keys[$k3].seconds==900' \
		<<<"$settings_json" >/dev/null || settings_ok=1
	observe "a6 live GET /v1/settings judge_keys: $(jq -c '.judge_keys' <<<"$settings_json")"
	assert "$settings_ok" "live GET /v1/settings reports effective tier, max_grant, origin, seconds and guidance" \
		"$(jq -c '.judge_keys | keys' <<<"$settings_json")"

	# 3. The stack's own client on the stack's memory store, as a person runs it: create a
	#    judge-tier secret with guidance and a max-grant, show it and read its fields back, retag it
	#    in two ways the judge tier refuses and read that nothing was written, and retag it to human
	#    tier. The client asks the one broker the front hands its call to to reread what it wrote,
	#    so after each write every broker rereads (reread_all) before each broker's own settings
	#    are read.
	local cli_name="AIRLOCK_A6_CLI" cli_guidance="grant for the a6 client check" brokers="${#BROKER_API_ADDRS[@]}"
	local cli_ok=0 cli_shown cli_store cli_entries
	a6_secret create "$cli_name" --owner "$AIRLOCK_APPROVER" --tier judge --guidance "$cli_guidance" --max-grant 10m
	[ "$A6_RC" = 0 ] || cli_ok=1
	reread_all "$cli_name" || cli_ok=1
	cli_shown="$(a6_show "$cli_name")"
	cli_store="$(jq -r '.secret_name // ""' <<<"$cli_shown" 2>/dev/null)"
	observe "a6 client create of $cli_name (tier judge, guidance, max-grant 10m): exit=$A6_RC err='$A6_ERR'; show reads ${cli_shown:-nothing}"
	assert "$([ "$cli_ok" = 0 ] && jq -e --arg o "$AIRLOCK_APPROVER" --arg g "$cli_guidance" '.tier=="judge" and .max_grant=="10m" and .guidance==$g and .owner==$o' <<<"$cli_shown" >/dev/null 2>&1 && echo 0 || echo 1)" \
		"the stack's client creates a judge-tier secret with guidance and a max-grant on the memory store, and show reads its owner, tier, max-grant and guidance back" \
		"exit=$A6_RC shown=${cli_shown:-nothing}"
	cli_entries="$(a6_entries "$cli_name")"
	observe "a6 GET /v1/settings judge_keys[$cli_name] after the create, broker by broker: $(tr '\n' ' ' <<<"$cli_entries")"
	assert "$([ "$cli_ok" = 0 ] && jq -se --argjson n "$brokers" --arg g "$cli_guidance" 'length == $n and all(.[]; .tier=="judge" and .max_grant=="10m0s" and .max_grant_from=="source" and .guidance==$g)' <<<"$cli_entries" >/dev/null 2>&1 && echo 0 || echo 1)" \
		"every broker's GET /v1/settings lists the client-created secret in judge_keys with tier judge, max_grant 10m0s and its guidance" \
		"entries=$(tr '\n' ' ' <<<"$cli_entries")"
	a6_refused_retag "$cli_name" "$cli_store" "$cli_shown" --guidance none guidance-required
	a6_refused_retag "$cli_name" "$cli_store" "$cli_shown" --max-grant 15m1s judge-max-grant-required
	cli_ok=0
	a6_secret retag "$cli_name" --tier human
	[ "$A6_RC" = 0 ] || cli_ok=1
	reread_all "$cli_name" || cli_ok=1
	cli_shown="$(a6_show "$cli_name")"
	cli_entries="$(a6_entries "$cli_name")"
	observe "a6 client retag --tier human of $cli_name: exit=$A6_RC err='$A6_ERR'; show reads ${cli_shown:-nothing}; GET /v1/settings judge_keys[$cli_name], broker by broker: $(tr '\n' ' ' <<<"$cli_entries")"
	assert "$([ "$cli_ok" = 0 ] && [ "$(jq -r '.tier // ""' <<<"$cli_shown" 2>/dev/null)" = human ] && jq -se --argjson n "$brokers" 'length == $n and all(.[]; . == null)' <<<"$cli_entries" >/dev/null 2>&1 && echo 0 || echo 1)" \
		"the stack's client retags the secret to human tier, show reads tier human, and no broker's GET /v1/settings lists it in judge_keys" \
		"exit=$A6_RC entries=$(tr '\n' ' ' <<<"$cli_entries")"

	# 4. The client's help, from go run ./cmd/cipher as the check names it, and the stack's client
	#    refusing the removed flag. Each form's help is its synopsis and summary, then the flag lines
	#    PrintDefaults prints ("  -guidance string"): the synopsis's --tier list must name judge, the
	#    -tier, -guidance and -max-grant flag lines must be there, and neither a flag line of the
	#    removed flag nor the removed flag anywhere else may be.
	local removed_flag='--'"judge" help_ok=0 help_seen="" form help tier_list flag_lines
	for form in create retag; do
		help="$(cd "$ENVOY_DIR" && GOWORK=off go run ./cmd/cipher secret "$form" --help 2>&1)"
		tier_list="$(grep -m1 "^usage: agent-secrets secret $form " <<<"$help" | grep -oE -e '--tier [a-z|]+' | head -n1)"
		flag_lines="$(grep -oE -e "^  -(tier|guidance|max-grant|${removed_flag#--})( |\$)" <<<"$help" | tr -d ' ' | tr '\n' ' ')"
		help_seen="${help_seen:+$help_seen; }secret $form --help: synopsis '${tier_list:-no --tier list}', flag lines [${flag_lines% }]"
		grep -qE -e '^--tier ([a-z]+\|)*judge(\||$)' <<<"$tier_list" &&
			grep -qE '^  -tier( |$)' <<<"$help" && grep -qE '^  -guidance( |$)' <<<"$help" && grep -qE '^  -max-grant( |$)' <<<"$help" &&
			! grep -qE -e "^  ${removed_flag#-}( |\$)" <<<"$help" &&
			! grep -qE -e "${removed_flag}([^-[:alnum:]_]|\$)" <<<"$help" || help_ok=1
	done
	# The refusal names the removed flag and what replaces it, before flagSet.Parse reads the
	# arguments, and is a usage error (exit 2).
	agent-secrets secret create A6_BAD --owner "$AIRLOCK_APPROVER" --tier judge "$removed_flag" 600 >"$WORK_DIR/a6-badflag.out" 2>&1
	local badflag_rc=$? badflag_said badflag_names="$removed_flag is gone; use --tier judge with --guidance and --max-grant"
	badflag_said="$(grep -m1 -F 'is gone; use --tier judge' "$WORK_DIR/a6-badflag.out" || head -n1 "$WORK_DIR/a6-badflag.out")"
	[ "$badflag_rc" = 2 ] && grep -qF -- "$badflag_names" "$WORK_DIR/a6-badflag.out" || help_ok=1
	observe "a6 $help_seen; secret create $removed_flag 600 exited $badflag_rc: '$badflag_said'"
	assert "$help_ok" "secret create/retag --help list --tier judge, --guidance, --max-grant and omit the removed numeric flag, and secret create refuses that flag with exit 2, naming --tier judge, --guidance and --max-grant" \
		"badflag_exit=$badflag_rc"

	# --- Negative controls ---
	# 1. Let retag write before checking whole metadata -> TestJudgeTierSecretCLI fails.
	run_control_test_and_assert a6-retag-write-first cmd/cipher/secret_retag.go \
		'$n = s/if err := checkTagsFor\(after\); err != nil \{\n\t\treturn secretFailIn\(stderr, form, s, err\)\n\t\}/_ = after/g; die "retag checkTagsFor seam != 1\n" unless $n == 1;' \
		cmd/cipher '^TestJudgeTierSecretCLI$/^refused-no-write$' 'stored [a-z-]+: exit [0-9]+ stderr|invalid stored [a-z-]+ did not stop the write' \
		"negative control (a6): letting retag write before checking whole metadata fails TestJudgeTierSecretCLI/refused-no-write"

	# 2. Build judge_keys from a tag/guidance instead of tier -> TestSettingsJudgeKeysComeFromTier fails AND live control broker leaks human key with guidance into judge_keys.
	if run_control_test_and_assert a6-settings-not-tier internal/cipher/api/handlers_secrets.go \
		'$n = s/if m\.Judge == nil \|\| secret\.Tier != policy\.TierJudge \{/if m.Judge == nil || secret.Guidance == "" {/g; die "readSettings tier seam != 1\n" unless $n == 1;' \
		internal/cipher/api '^TestSettingsJudgeKeysComeFromTier$/^stale-tag$' 'judge_hold_test\.go:[0-9]+: settings = 200 .*"judge_keys":[{]"SOURCE_KEY":[{]"tier":"human"' \
		"negative control (a6): building judge_keys from non-tier metadata fails TestSettingsJudgeKeysComeFromTier/stale-tag"; then
		local stale_h="AIRLOCK_A6_HUMAN_GUIDED"
		upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-a6-human-guided" \
			"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"human",guidance:"human key guidance","max-grant":"15m",proxy:"judged"}')" "a6-hg-val"
		if start_control_broker a6-settings-not-tier "$CONTROL_TREE"; then
			local leaked_entry
			leaked_entry="$(k8j_judged "$stale_h" "http://$EXTRA_API_ADDR")"
			control "a6-settings-not-tier broker judge_keys[$stale_h]=$leaked_entry"
			# The leaked entry itself, as a broker that read its settings answered it: the human-tier
			# key with its own guidance. A failed read answers "unread", which is no leak.
			assert "$(jq -e '.tier=="human" and .guidance=="human key guidance"' <<<"$leaked_entry" >/dev/null 2>&1 && echo 0 || echo 1)" \
				"negative control (a6): non-tier settings builder leaks a human-tier key into GET /v1/settings judge_keys, listed with tier human and its guidance" \
				"entry=$leaked_entry"
			stop_control_brokers
		else
			fail "negative control (a6): settings control broker failed to build"
		fi
	fi

	stop_stack
}
