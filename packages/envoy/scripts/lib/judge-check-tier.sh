# shellcheck shell=bash
# packages/envoy/scripts/lib/judge-check-tier.sh
#
# Real-process verification checks a1 through a6 of the judge-tier verification document.
# Sourced by packages/envoy/scripts/judge-check.sh after lib/judge-check-controls.sh.

###############################################################################################
# a1: judge tier guidance, max-grant, admin, federation, service-owner, Azure, numeric audit
###############################################################################################

check_a1() {
	expect "judge-tier guidance variants (absent, empty, whitespace-only, 2001 code points) are refused with named reasons; 2000 code points loads and serves"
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
	local g2000 g2001 base variant tags reason expected addr log ok i line entry
	g2000="$(perl -CS -e 'print "\x{00e9}" x 2000')"
	g2001="$(perl -CS -e 'print "\x{00e9}" x 2001')"
	base="$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant for a1 check","max-grant":"15m",proxy:"judged"}')"
	upsert_fake_secret "$store_id" "$base" "a1-fixture-value"

	# --- Guidance variants: absent, empty, whitespace-only, 2000, 2001 ---
	local g_ok=0
	for variant in absent empty whitespace 2000 2001; do
		case "$variant" in
		absent) tags="$(jq -c 'del(.guidance)' <<<"$base")"; reason="guidance-required" ;;
		empty) tags="$(jq -c '.guidance=""' <<<"$base")"; reason="guidance-required" ;;
		whitespace) tags="$(jq -c '.guidance=" \t\n\u2003\u00a0"' <<<"$base")"; reason="guidance-required" ;;
		2000) tags="$(jq -c --arg g "$g2000" '.guidance=$g' <<<"$base")"; reason="" ;;
		2001) tags="$(jq -c --arg g "$g2001" '.guidance=$g' <<<"$base")"; reason="guidance-too-long" ;;
		esac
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
				line="$(k8j_refused "$suffix" "$log")"
				[ "$(jq -r '.reason // ""' <<<"$line")" = "$reason" ] && [ "$entry" = null ] || ok=1
			else
				jq -e '.tier=="judge" and .max_grant=="15m0s"' <<<"$entry" >/dev/null || ok=1
			fi
		done
		observe "a1 guidance-$variant: $K8J_ANSWERS"
		[ "$ok" = 0 ] || g_ok=1
	done
	assert "$g_ok" "guidance absent/empty/whitespace/2001 refused with named reasons and 2000 served" "guidance variants checked across every broker"

	# --- max-grant variants: absent, 1s, 15m, 15m1s ---
	local c_ok=0
	for variant in absent 1s 15m 15m1s; do
		case "$variant" in
		absent) tags="$(jq -c 'del(.["max-grant"])' <<<"$base")"; reason="judge-max-grant-required" ;;
		1s) tags="$(jq -c '.["max-grant"]="1s"' <<<"$base")"; reason="" ;;
		15m) tags="$(jq -c '.["max-grant"]="15m"' <<<"$base")"; reason="" ;;
		15m1s) tags="$(jq -c '.["max-grant"]="15m1s"' <<<"$base")"; reason="judge-max-grant-required" ;;
		esac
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
				line="$(k8j_refused "$suffix" "$log")"
				[ "$(jq -r '.reason // ""' <<<"$line")" = "$reason" ] && [ "$entry" = null ] || ok=1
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
	upsert_fake_secret "${STACK_SECRETS_PREFIX}${az_judge_suffix}" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",type:"azure-login",proxy:"azure",guidance:"grant azure work","max-grant":"15m"}')" \
		"$az_src_val"
	k8j_reread "$az_judge_name"
	expected=""
	for addr in "${BROKER_API_ADDRS[@]}"; do expected="${expected:+$expected; }200 served=false reason=azure-login-judge-tier"; done
	local az_src_ok=0
	[ "$K8J_ANSWERS" = "$expected" ] || az_src_ok=1
	for ((i = 0; i < ${#BROKER_API_ADDRS[@]}; i++)); do
		line="$(k8j_refused "$az_judge_suffix" "${BROKER_LOGS[i]}")"
		[ "$(jq -r '.reason // ""' <<<"$line")" = "azure-login-judge-tier" ] || az_src_ok=1
	done
	observe "a1 judge-tier azure-login source: $K8J_ANSWERS"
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
				ms_delta="$(($(records_count microsoft) - ms_mark))"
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
	stale_asked="$(($(records_count model) - stale_mark))"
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

	# --- Negative controls ---
	# 1. Remove guidance requirement: test fails AND broker loads guidance-absent source.
	set_fake_tags "$store_id" "$(jq -c 'del(.guidance)' <<<"$base")"
	if run_control_test_and_assert a1-no-guidance internal/cipher/policy/policy.go \
		'$n = s/if t\.Tier == TierJudge && strings\.TrimSpace\(t\.Guidance\) == "" \{/if false && t.Tier == TierJudge && strings.TrimSpace(t.Guidance) == "" {/g; die "guidance seam != 1\n" unless $n == 1;' \
		internal/cipher/policy '^TestJudgeTierRequiresGuidanceAndExplicitCap$/^guidance-absent$' 'guidance-required' \
		"negative control (a1): removing guidance check fails TestJudgeTierRequiresGuidanceAndExplicitCap/guidance-absent"; then
		if start_control_broker a1-no-guidance "$CONTROL_TREE"; then
			reread_addr "$EXTRA_API_ADDR" "$name" || true
			control "a1-no-guidance broker reread of guidance-absent $name: code=$REREAD_CODE served=$REREAD_SERVED reason=$REREAD_REASON"
			assert "$([ "$REREAD_SERVED" = true ] && echo 0 || echo 1)" \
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
			reread_addr "$EXTRA_API_ADDR" "$name" || true
			control "a1-no-cap broker reread of cap-absent $name: code=$REREAD_CODE served=$REREAD_SERVED reason=$REREAD_REASON"
			assert "$([ "$REREAD_SERVED" = true ] && echo 0 || echo 1)" \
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
			reread_addr "$EXTRA_API_ADDR" "$name" || true
			control "a1-no-15m broker reread of 15m1s $name: code=$REREAD_CODE served=$REREAD_SERVED reason=$REREAD_REASON"
			assert "$([ "$REREAD_SERVED" = true ] && echo 0 || echo 1)" \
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
			'$n1 = s/if s\.Owner != "" && s\.ownership == ownerService && s\.Tier != "" && s\.Tier != TierAgent \{/if false \&\& s.Owner != "" \&\& s.ownership == ownerService \&\& s.Tier != "" \&\& s.Tier != TierAgent {/g;
			 $n2 = s/if s\.ownership == ownerService && s\.Tier != TierAgent \{/if false \&\& s.ownership == ownerService \&\& s.Tier != TierAgent {/g;
			 die "load service-owner seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' || svc_ctrl_ok=1
	if [ "$svc_ctrl_ok" = 0 ]; then
		local svc_rc=0
		run_named_go_test "$svc_ctrl" internal/cipher/policy '^TestServiceOwnedApprovalTierIsRefused$' "$WORK_DIR/ctrl-a1-svc.log" || svc_rc=$?
		assert "$(go_test_failed_assertion "$svc_rc" "$WORK_DIR/ctrl-a1-svc.log" && echo 0 || echo 1)" \
			"negative control (a1): removing service-owner refusal fails TestServiceOwnedApprovalTierIsRefused" \
			"exit=$svc_rc"
		if start_control_broker a1-no-svc-owner "$svc_ctrl"; then
			reread_addr "$EXTRA_API_ADDR" "$svc_name" || true
			control "a1-no-svc-owner broker reread of $svc_name: served=$REREAD_SERVED reason=$REREAD_REASON"
			assert "$([ "$REREAD_SERVED" = true ] && echo 0 || echo 1)" \
				"negative control (a1): removing service-owner refusal lets the control broker load the service-owned judge source" \
				"served=$REREAD_SERVED reason=$REREAD_REASON"
			stop_control_brokers
		else
			fail "negative control (a1): service-owner control broker failed to build"
		fi
	else
		fail "negative control (a1): service-owner control seam did not match — UNKNOWN"
	fi

	# 5. Remove Azure source refusal alone: source subtest fails AND broker loads judge-tier azure-login source.
	if run_control_test_and_assert a1-no-azure-source internal/cipher/policy/load.go \
		'$n1 = s/if reason := TagRules\(s\.tagSet\(\)\); reason != "" \{/if reason := TagRules(s.tagSet()); reason != "" && reason != ReasonAzureLoginJudgeTier {/g;
		 $n2 = s/(BoundAccount: l\.Configuration\.ServiceAccounts\[s\.Name\],\n\t\}\); reason != "") \{/$1 \&\& reason != ReasonAzureLoginJudgeTier {/g;
		 die "azure source seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' \
		internal/cipher/policy '^TestAJudgeTierAzureLoginKeyIsRefused$/^source$' 'Azure-specific judge refusal' \
		"negative control (a1): removing Azure source refusal alone fails TestAJudgeTierAzureLoginKeyIsRefused/source"; then
		if start_control_broker a1-no-azure-source "$CONTROL_TREE"; then
			reread_addr "$EXTRA_API_ADDR" "$az_judge_name" || true
			control "a1-no-azure-source broker reread of $az_judge_name: served=$REREAD_SERVED reason=$REREAD_REASON"
			assert "$([ "$REREAD_SERVED" = true ] && echo 0 || echo 1)" \
				"negative control (a1): removing Azure source refusal alone lets the control broker load the judge-tier azure-login source" \
				"served=$REREAD_SERVED reason=$REREAD_REASON"
			stop_control_brokers
		else
			fail "negative control (a1): Azure source control broker failed to build"
		fi
	fi

	# 6. Remove Azure profile refusal alone: profile subtest fails AND broker loads judge-tier azure-login profile.
	set_fake_tags "$az_src_store" "$(jq -c '. + {guidance:"grant azure profile","max-grant":"15m"}' <<<"$az_src_orig")"
	if run_control_test_and_assert a1-no-azure-profile internal/cipher/policy/profileset.go \
		'$n = s/if reason := TagRules\(effective\.tagSet\(\)\); reason != "" \{/if reason := TagRules(effective.tagSet()); reason != "" && reason != ReasonAzureLoginJudgeTier {/g; die "azure profile seam != 1\n" unless $n == 1;' \
		internal/cipher/policy '^TestAJudgeTierAzureLoginKeyIsRefused$/^profile$' 'azure-login-judge-tier|Azure-specific' \
		"negative control (a1): removing Azure profile refusal alone fails TestAJudgeTierAzureLoginKeyIsRefused/profile"; then
		if start_control_broker a1-no-azure-profile "$CONTROL_TREE" BROKER_PROFILES_FILE="$az_prof_file"; then
			local ctrl_az_prof
			ctrl_az_prof="$(k8j_judged AIRLOCK_A1_AZURE_PROFILE "http://$EXTRA_API_ADDR")"
			control "a1-no-azure-profile broker judge_keys[AIRLOCK_A1_AZURE_PROFILE]=$ctrl_az_prof"
			assert "$(jq -e '.tier=="judge"' <<<"$ctrl_az_prof" >/dev/null && echo 0 || echo 1)" \
				"negative control (a1): removing Azure profile refusal alone lets the control broker load and serve the judge-tier azure-login profile" \
				"judge_keys=$ctrl_az_prof"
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
		assert "$(go_test_failed_assertion "$adm_rc" "$WORK_DIR/ctrl-a1-admin.log" 'admin-tier' && echo 0 || echo 1)" \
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
		assert "$(go_test_failed_assertion "$fed_rc" "$WORK_DIR/ctrl-a1-fed.log" 'type-human-tier' && echo 0 || echo 1)" \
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
		'$n = s/s\.Guidance = ls\.Tags\[TagGuidance\]/s.Guidance = ls.Tags[TagGuidance]\n\tif ls.Tags["judge"] == "900" { s.Tier = TierJudge; s.MaxGrant = 15 * time.Minute }/g; die "numeric restore seam != 1\n" unless $n == 1;' || num_ctrl_ok=1
	if [ "$num_ctrl_ok" = 0 ]; then
		local num_rc=0
		run_named_go_test "$num_ctrl" internal/cipher/requests '^TestNumericJudgeTagChoosesNothing$' "$WORK_DIR/ctrl-a1-num.log" || num_rc=$?
		control "a1-numeric-restore: exit=$num_rc — $(grep -E '^--- FAIL:' "$WORK_DIR/ctrl-a1-num.log" | head -n 2 | tr '\n' ' ')"
		assert "$(go_test_failed_assertion "$num_rc" "$WORK_DIR/ctrl-a1-num.log" && echo 0 || echo 1)" \
			"negative control (a1): restoring a numeric judge: 900 reader fails TestNumericJudgeTagChoosesNothing" "exit=$num_rc"
	else
		fail "negative control (a1): numeric restore seam did not match — UNKNOWN"
	fi

	# 10. Source audit negative control: plant non-test reader and removed CLI flag in disposable copy.
	use_control_tree a1-audit
	local aud_ctrl="$CONTROL_TREE"
	copy_envoy_tree "$aud_ctrl"
	printf '\n// planted control: %s\n' "Tag""Judge" >>"$aud_ctrl/internal/cipher/policy/policy.go"
	printf '\n// planted flag: %s\n' '--'"judge" >>"$aud_ctrl/cmd/cipher/secret.go"
	local aud_ctrl_ok=0
	if run_numeric_source_audit "$aud_ctrl" "$WORK_DIR/a1-audit-ctrl"; then
		control "a1 source-audit control hits=$AUDIT_NONTEST_HITS: $(tr '\n' ' ' <"$WORK_DIR/a1-audit-ctrl-nontest.txt")"
		[ "$AUDIT_NONTEST_HITS" -ge 2 ] &&
			grep -q 'policy/policy.go:' "$WORK_DIR/a1-audit-ctrl-nontest.txt" &&
			grep -q 'cmd/cipher/secret.go:' "$WORK_DIR/a1-audit-ctrl-nontest.txt" || aud_ctrl_ok=1
	else
		aud_ctrl_ok=1
	fi
	assert "$aud_ctrl_ok" "negative control (a1): planting a non-test removed reader and CLI flag is printed and failed by the source audit" \
		"hits=$AUDIT_NONTEST_HITS"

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
	j2h_asked="$(($(records_count model) - j2h_mark))"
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
	a2j_src_asked="$(($(records_count model) - a2j_src_mark))"
	local ag_grant
	ag_grant="$(printf '%s' "$ASK_JSON" | jq -r '.grant_id // ""')"
	[ "$ASK_STATE" = granted ] && [ -n "$ag_grant" ] && [ "$a2j_src_asked" = 0 ] || a2j_ok=1
	[ -n "$ag_grant" ] && AGENT_SECRETS_KEY_DIR="$ag_dir" agent-secrets revoke "$ag_grant" >/dev/null 2>&1 || true

	ask 10m "a2 explicit agent->judge profile" AIRLOCK_A2_A2J
	local a2j_id="$ASK_ID" a2j_deciding
	a2j_deciding="$(deciding)"
	[ -n "$a2j_id" ] && await_granted "$a2j_id" 60
	local a2j_actor
	a2j_actor="$(psql_stack -c "select coalesce(key_actor,'') from request_secrets where request_id='$a2j_id' and name='AIRLOCK_A2_A2J'")"
	[ "$a2j_deciding" = true ] && [ "$AWAIT_STATE" = granted ] && [ "$a2j_actor" = "$JUDGE_ACTOR" ] || a2j_ok=1
	local a2j_grant
	a2j_grant="$(request_grant "$a2j_id")"
	[ -n "$a2j_grant" ] && agent-secrets revoke "$a2j_grant" >/dev/null 2>&1 || true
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
	set_fake_tags "$h_store" "$h_orig"

	# 5. Guidance-only edit ends no live grant; authority edit ends affected grant only.
	local j_store="${STACK_SECRETS_PREFIX}airlock-judged-token" j_orig
	j_orig="$(jq -c --arg n "$j_store" '.secrets[] | select(.name==$n) | .tags' "$AIRLOCK_MEMORY_SECRETS_FILE")"
	ask 15m "a2 live inherited profile grant" AIRLOCK_A2_INHERIT
	local live_id="$ASK_ID" live_grant
	await_granted "$live_id" 60
	live_grant="$(request_grant "$live_id")"
	release "$live_grant" AIRLOCK_A2_INHERIT
	local live_pw="$PROXY_PASSWORD" live_ph="$PLACEHOLDER"

	ask 10m "a2 companion unaffected grant" "$AIRLOCK_SECOND_JUDGED_SECRET"
	local other_id="$ASK_ID" other_grant
	await_granted "$other_id" 60
	other_grant="$(request_grant "$other_id")"
	release "$other_grant" "$AIRLOCK_SECOND_JUDGED_SECRET"
	local other_pw="$PROXY_PASSWORD" other_ph="$PLACEHOLDER"

	# Guidance-only edit -> live grant still returns 200.
	set_fake_tags "$j_store" "$(jq -c '.guidance="updated guidance for a2 control"' <<<"$j_orig")"
	reread_addr "$EXTRA_API_ADDR" "$AIRLOCK_JUDGED_SECRET" || true
	call_s "$live_pw" "$live_ph"
	local after_guidance="$CALL_STATUS"

	# Authority edit (lower max-grant below 15m -> 5m) -> live grant ends (403/407), companion stays 200.
	set_fake_tags "$j_store" "$(jq -c '.["max-grant"]="5m"' <<<"$j_orig")"
	reread_addr "$EXTRA_API_ADDR" "$AIRLOCK_JUDGED_SECRET" || true
	call_s "$live_pw" "$live_ph"
	local after_auth="$CALL_STATUS"
	call_s "$other_pw" "$other_ph"
	local other_after="$CALL_STATUS"

	set_fake_tags "$j_store" "$j_orig"
	observe "a2 edits: after guidance-only=$after_guidance; after authority edit affected=$after_auth unaffected=$other_after"
	assert "$([ "$after_guidance" = 200 ] && { [ "$after_auth" = 403 ] || [ "$after_auth" = 407 ]; } && [ "$other_after" = 200 ] && echo 0 || echo 1)" \
		"guidance-only edit ends no live grant; authority edit ends affected grant while leaving unrelated grant live" \
		"guidance=$after_guidance authority=$after_auth unaffected=$other_after"
	stop_control_brokers

	# --- Negative controls ---
	# 1. Allow human -> judge: TestJudgeTierProfileNarrowing fails AND control broker serves AIRLOCK_A2_H2J.
	if run_control_test_and_assert a2-allow-h2j internal/cipher/policy/profileset.go \
		'$n = s/source\.Tier == TierHuman && profile\.Tier != TierHuman/source.Tier == TierHuman \&\& profile.Tier == TierAgent/g; die "h2j seam != 1\n" unless $n == 1;' \
		internal/cipher/policy '^TestJudgeTierProfileNarrowing$/^tier-human-judge$' 'profile-looser' \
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
	if try_start_broker_expect_exit a2-base-own-g 'guidance' BROKER_PROFILES_FILE="$own_g_file"; then
		base_refused_own=0
	fi
	assert "$base_refused_own" "baseline broker refuses a profiles file that sets guidance on a profile" "exit=${BOOT_EXIT:-unknown}"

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
		assert "$(go_test_failed_assertion "$own_rc" "$WORK_DIR/ctrl-a2-own-g.log" && echo 0 || echo 1)" \
			"negative control (a2): letting a profile set its own guidance fails TestJudgeTierProfileNarrowing/own-guidance-refused" "exit=$own_rc"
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
		internal/cipher/policy '^TestJudgeProfilePreservesAutomaticSourceUse$' '' \
		"negative control (a2): removing automatic source preservation fails TestJudgeProfilePreservesAutomaticSourceUse"; then
		if start_control_broker a2-no-auto "$CONTROL_TREE" BROKER_PROFILES_FILE="$prof_file"; then
			AGENT_SECRETS_KEY_DIR="$ag_dir" ask 10m "a2 control source request" "$ag_src"
			control "a2-no-auto direct request for $ag_src: exit=$ASK_STATUS state=$ASK_STATE err='$ASK_ERR'"
			assert "$([ "$ASK_STATUS" != 0 ] && [ "$ASK_STATE" != granted ] && echo 0 || echo 1)" \
				"negative control (a2): removing automatic source preservation refuses direct automatic use of $ag_src" \
				"exit=$ASK_STATUS state=$ASK_STATE"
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
	m_delta="$(($(records_count model) - m0))"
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
	local jh_mixed_exit="$ASK_STATUS" jh_mixed_err="$ASK_ERR" jh_mixed_asked="$(($(records_count model) - m0))"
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
	start_extra_broker a3-hold-before
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"held","barrier":"a3-hold"}'
	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET"
	local h_id="$ASK_ID" h_rec="$ASK_RECORD"
	await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a3-hold 1 15 || true
	local h_listed h_app_code h_app_body h_den_code h_den_body
	h_listed="$(listed "$h_rec")"
	sign_in "$AIRLOCK_APPROVER" a3-hold || true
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
	kill -KILL "$EXTRA_PID" 2>/dev/null || true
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

	local hold_ok=0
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
		internal/cipher/requests '^TestJudgeTierRoutesAndMixedApprovers$/^citation$' '' \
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
		internal/cipher/requests '^TestJudgeTierRoutesAndMixedApprovers$/^judge-human-same-owner$' '' \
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
			local lh_rec="$ASK_RECORD" lh_listed
			await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a3-lh 1 15 || true
			lh_listed="$(listed "$lh_rec")"
			release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a3-lh || true
			cancel_pending
			stop_control_brokers
			control "a3-list-held broker on held request $lh_rec: listed=$lh_listed"
			assert "$([ "$lh_listed" = yes ] && echo 0 || echo 1)" \
				"negative control (a3): control broker exposes a judge-held request in GET /v1/pending" "listed=$lh_listed"
		else
			fail "negative control (a3): list-held control broker failed to build"
		fi
	else
		fail "negative control (a3): list-held seams did not match — UNKNOWN"
	fi

	stop_stack
}

###############################################################################################
# a4: deterministic vetoes before create, result, and use (with always-grant model)
###############################################################################################

check_a4() {
	expect "with an always-grant model, excluded requester, denied/unread project, unread/stale group state, withheld source, revoked enrollment, and invalid chain each fail closed across create, result, and use"
	expect "a guidance-only edit during a live mint barrier is the positive control and still releases"
	expect "negative controls skipping policy check before final grant and accepting judge tier on an admin source each fail their named test and live check"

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
	dispatch_answers "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{
		projects: {
			"A4PUB":  {"visibility":"public","owner":$o},
			"A4PRIV": {"visibility":"private","owner":"other@example.test","visible_by":{}}
		},
		people: {($o): {"member_kind":"full"}}
	}')"
	directory_answers "$(jq -nc --arg g "$group_email" --arg m "$AIRLOCK_APPROVER" '{groups:{($g):[$m]},fail_status:0}')"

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

	start_gen_broker a4-main \
		BROKER_PROFILES_FILE="$a4_profiles" \
		BROKER_PROJECT_ACCESS_URL="$AIRLOCK_DISPATCH_URL" \
		BROKER_PROJECT_ACCESS_TOKEN_FILE="$AIRLOCK_DISPATCH_TOKEN_FILE" \
		BROKER_DIRECTORY_URL="$AIRLOCK_DIRECTORY_URL" \
		BROKER_DIRECTORY_ACCOUNT="$dir_reader" \
		BROKER_DIRECTORY_TEST_CLOCK_OFFSET_FILE="$dir_clock"

	# 1. Excluded requester: before-create, before-result, before-use (including during Google mint barrier + guidance control).
	local req_store="${STACK_SECRETS_PREFIX}airlock-a4-req"
	local req_ok=0
	# before-create
	set_fake_tags "$req_store" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 req","max-grant":"15m",requesters:"other@example.test",proxy:"judged"}')"
	reread_addr "$EXTRA_API_ADDR" "$s_req" || true
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant"}'
	local m0="$(records_count model)"
	ask 10m "a4 excluded create" "$s_req"
	[ "$ASK_STATE" = denied ] && [ "$(($(records_count model) - m0))" = 0 ] || req_ok=1
	# before-result
	set_fake_tags "$req_store" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 req","max-grant":"15m",requesters:($o + " legion-daemon"),proxy:"judged"}')"
	reread_addr "$EXTRA_API_ADDR" "$s_req" || true
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant","barrier":"a4-req-res"}'
	ask 10m "a4 excluded result" "$s_req"
	local req_res_id="$ASK_ID"
	await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-req-res 1 15 || req_ok=1
	set_fake_tags "$req_store" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 req","max-grant":"15m",requesters:"other@example.test",proxy:"judged"}')"
	reread_addr "$EXTRA_API_ADDR" "$s_req" || true
	release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-req-res || true
	await_granted "$req_res_id" 30
	local req_res_state="$AWAIT_STATE"
	[ "$AWAIT_STATE" != granted ] && [ -z "$(request_grant "$req_res_id")" ] || req_ok=1
	cancel_pending
	# before-use (and during Google mint barrier) + guidance-only positive control during mint barrier
	local gl_store="${STACK_SECRETS_PREFIX}airlock-a4-glogin"
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant"}'
	ask 10m "a4 glogin mint barrier" "$s_glogin"
	local gl_id="$ASK_ID" gl_grant
	await_granted "$gl_id" 30
	gl_grant="$(request_grant "$gl_id")"
	# Guidance-only edit during mint barrier -> succeeds (positive control).
	google_answers '{"barrier":"a4-mint-guidance"}'
	local gl_url="$AGENT_SECRETS_URL/v1/grants/$gl_grant/values" gl_proof
	gl_proof="$(agent-secrets sign --method POST --url "$gl_url")"
	curl -sS -o "$WORK_DIR/a4-mint-g.out" -w '%{http_code}' -X POST -H "Proof: $gl_proof" "$gl_url" >"$WORK_DIR/a4-mint-g.code" &
	local mg_pid=$!
	await_barrier "$AIRLOCK_GOOGLE_BARRIERS_URL" a4-mint-guidance 1 15 || req_ok=1
	set_fake_tags "$gl_store" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",type:"google-login",guidance:"updated guidance during mint","max-grant":"15m",requesters:($o + " legion-daemon"),proxy:"glogin"}')"
	reread_addr "$EXTRA_API_ADDR" "$s_glogin" || true
	release_barrier "$AIRLOCK_GOOGLE_BARRIERS_URL" a4-mint-guidance || true
	wait "$mg_pid" || true
	local mg_code
	mg_code="$(cat "$WORK_DIR/a4-mint-g.code")"
	[ "$mg_code" = 200 ] || req_ok=1
	# Excluded requester change during mint barrier -> Values refused!
	google_answers '{"barrier":"a4-mint-excl"}'
	gl_proof="$(agent-secrets sign --method POST --url "$gl_url")"
	curl -sS -o "$WORK_DIR/a4-mint-e.out" -w '%{http_code}' -X POST -H "Proof: $gl_proof" "$gl_url" >"$WORK_DIR/a4-mint-e.code" &
	local me_pid=$!
	await_barrier "$AIRLOCK_GOOGLE_BARRIERS_URL" a4-mint-excl 1 15 || req_ok=1
	set_fake_tags "$gl_store" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",type:"google-login",guidance:"grant a4 glogin","max-grant":"15m",requesters:"other@example.test",proxy:"glogin"}')"
	reread_addr "$EXTRA_API_ADDR" "$s_glogin" || true
	release_barrier "$AIRLOCK_GOOGLE_BARRIERS_URL" a4-mint-excl || true
	wait "$me_pid" || true
	local me_code
	me_code="$(cat "$WORK_DIR/a4-mint-e.code")"
	google_answers '{"barrier":""}'
	[ "$me_code" != 200 ] || req_ok=1
	observe "a4 excluded requester: create=denied, before-result=$req_res_state, mint-guidance=$mg_code, mint-excluded=$me_code"
	assert "$req_ok" "excluded requester vetoes before-create, before-result, and mid-mint before-use while guidance-only edit passes" \
		"before-result=$req_res_state mint-guidance=$mg_code mint-excluded=$me_code"

	# 2. Denied and unread project: before-create, before-result, before-use.
	local proj_store="${STACK_SECRETS_PREFIX}airlock-a4-proj" proj_ok=0
	set_fake_tags "$proj_store" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 proj","max-grant":"15m","dispatch-project":"A4PRIV",proxy:"judged"}')"
	reread_addr "$EXTRA_API_ADDR" "$s_proj" || true
	ask 10m "a4 denied project create" "$s_proj"
	[ "$ASK_STATE" = denied ] || proj_ok=1
	# Before the result: the project is public when the request is written and turns private while
	# the model call waits at its barrier. The request machine reads project access fresh at a
	# decision (projectaccess.Fresh), so the stand's new answer reaches the result with no restart.
	set_fake_tags "$proj_store" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 proj","max-grant":"15m","dispatch-project":"A4PUB",proxy:"judged"}')"
	reread_addr "$EXTRA_API_ADDR" "$s_proj" || true
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant","barrier":"a4-proj-res"}'
	ask 10m "a4 denied project result" "$s_proj"
	local pr_id="$ASK_ID"
	await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-proj-res 1 15 || proj_ok=1
	dispatch_answers "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{projects:{"A4PUB":{"visibility":"private","owner":"other@example.test","visible_by":{}}},people:{($o):{"member_kind":"full"}}}')"
	release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-proj-res || true
	await_granted "$pr_id" 30
	local proj_res_state="$AWAIT_STATE"
	[ "$AWAIT_STATE" != granted ] && [ -z "$(request_grant "$pr_id")" ] || proj_ok=1
	cancel_pending
	# before-use: grant while public, then flip to private + restart extra broker to clear 30s project cache -> release refused.
	dispatch_answers "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{projects:{"A4PUB":{"visibility":"public","owner":$o}},people:{($o):{"member_kind":"full"}}}')"
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant"}'
	ask 10m "a4 project before use" "$s_proj"
	local pu_id="$ASK_ID" pu_grant
	await_granted "$pu_id" 30
	pu_grant="$(request_grant "$pu_id")"
	release "$pu_grant" "$s_proj"
	local pu_pw="$PROXY_PASSWORD" pu_ph="$PLACEHOLDER"
	dispatch_answers "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{projects:{"A4PUB":{"visibility":"private","owner":"other@example.test","visible_by":{}}},people:{($o):{"member_kind":"full"}}}')"
	stop_control_brokers
	start_gen_broker a4-proj-use \
		BROKER_PROFILES_FILE="$a4_profiles" \
		BROKER_PROJECT_ACCESS_URL="$AIRLOCK_DISPATCH_URL" \
		BROKER_PROJECT_ACCESS_TOKEN_FILE="$AIRLOCK_DISPATCH_TOKEN_FILE" \
		BROKER_DIRECTORY_URL="$AIRLOCK_DIRECTORY_URL" \
		BROKER_DIRECTORY_ACCOUNT="$dir_reader" \
		BROKER_DIRECTORY_TEST_CLOCK_OFFSET_FILE="$dir_clock"
	call_s "$pu_pw" "$pu_ph"
	local pu_status="$CALL_STATUS"
	[ "$pu_status" = 403 ] || [ "$pu_status" = 407 ] || proj_ok=1
	# Unread project (Dispatch access 503): denied/refused.
	dispatch_answers '{"access_fail_status":503}'
	ask 10m "a4 unread project" "$s_proj"
	[ "$ASK_STATE" != granted ] && [ "$ASK_STATUS" != 0 ] || proj_ok=1
	dispatch_answers '{"reset_defaults":true}'
	dispatch_answers "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{projects:{"A4PUB":{"visibility":"public","owner":$o}},people:{($o):{"member_kind":"full"}}}')"
	observe "a4 project checks: before-result=$proj_res_state before-use-proxy=$pu_status unread_exit=$ASK_STATUS"
	assert "$proj_ok" "denied and unread project states refuse across create, result, and use" \
		"before-result=$proj_res_state before-use=$pu_status unread_exit=$ASK_STATUS"

	# 3. Unread and stale Directory group state (via BROKER_DIRECTORY_TEST_CLOCK_OFFSET_FILE + person session).
	local grp_ok=0
	# Unread group (never-read@example.test -> 404 at Directory stand): before-create refused.
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 10m "a4 unread group" "$s_grp_unr"
	[ "$ASK_STATE" != granted ] && [ "$(deciding)" != true ] || grp_ok=1
	observe "a4 unread group before-create: exit=$ASK_STATUS state=$ASK_STATE deciding=$(deciding) err='$ASK_ERR'"
	AGENT_SECRETS_KEY_DIR="$person_dir" cancel_pending
	# Fresh group (clock=0s): admitted and granted.
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant"}'
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 10m "a4 fresh group" "$s_grp"
	local fg_id="$ASK_ID" fg_grant fg_state
	observe "a4 fresh group ask: exit=$ASK_STATUS state=$ASK_STATE request=$fg_id err='$ASK_ERR'"
	AGENT_SECRETS_KEY_DIR="$person_dir" await_granted "$fg_id" 30
	fg_state="$AWAIT_STATE"
	fg_grant="$(AGENT_SECRETS_KEY_DIR="$person_dir" request_grant "$fg_id")"
	[ "$fg_state" = granted ] && [ -n "$fg_grant" ] || grp_ok=1
	observe "a4 fresh group grant: state=$fg_state grant=$fg_grant"
	# Move ONLY the Directory clock +3h (past groups.StaleAfter=2h): release of fg_grant AND new result both refuse!
	printf '3h\n' >"$dir_clock"
	local fg_url="$AGENT_SECRETS_URL/v1/grants/$fg_grant/values" fg_proof fg_code fg_refusal
	fg_proof="$(AGENT_SECRETS_KEY_DIR="$person_dir" agent-secrets sign --method POST --url "$fg_url")"
	fg_code="$(curl -sS -o "$WORK_DIR/a4-stale-values.out" -w '%{http_code}' -X POST -H "Proof: $fg_proof" "$fg_url")"
	fg_refusal="$(jq -r '.code // ""' "$WORK_DIR/a4-stale-values.out")"
	[ "$fg_code" = 403 ] && [ "$fg_refusal" = GRANT_NOT_LIVE ] || grp_ok=1
	observe "a4 stale group before-use: route=/v1/grants/$fg_grant/values status=$fg_code refusal=$fg_refusal"
	# Stale group before-create also fails closed (not granted / not held for judge).
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 9m "a4 stale group create" "$s_grp"
	[ "$ASK_STATE" != granted ] && [ "$(deciding)" != true ] || grp_ok=1
	observe "a4 stale group before-create: exit=$ASK_STATUS state=$ASK_STATE deciding=$(deciding) err='$ASK_ERR'"
	AGENT_SECRETS_KEY_DIR="$person_dir" cancel_pending
	printf '0s\n' >"$dir_clock"
	observe "a4 group state: fresh=$fg_state stale_values_code=$fg_code stale_create_state=$ASK_STATE"
	assert "$grp_ok" "unread and stale Directory group state (via BROKER_DIRECTORY_TEST_CLOCK_OFFSET_FILE) fails closed" \
		"fresh=$fg_state stale_values=$fg_code"

	# 4. Withheld source: automatic grant -> operator revoke -> judge-profile request -> not granted by judge, handed over; and before-use withhold.
	local wh_ok=0
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 10m "a4 automatic source before withhold" "$s_wsrc"
	local wh_auto_grant wh_rev_code=none
	wh_auto_grant="$(printf '%s' "$ASK_JSON" | jq -r '.grant_id // ""')"
	observe "a4 automatic source before withhold: exit=$ASK_STATUS state=$ASK_STATE grant=$wh_auto_grant err='$ASK_ERR'"
	if [ -n "$wh_auto_grant" ]; then
		wh_rev_code="$(account_post "/v1/grants/$wh_auto_grant/revoke-by-approver" "$(jq -nc --arg a "$AIRLOCK_APPROVER" '{approver:$a}')")"
		[ "$wh_rev_code" = 200 ] || wh_ok=1
	else
		wh_ok=1
	fi
	observe "a4 operator revoke before withhold: status=$wh_rev_code"
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant"}'
	local wh_m0="$(records_count model)"
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 10m "a4 judge profile on withheld source" AIRLOCK_A4_WPROF
	local wh_id="$ASK_ID"
	observe "a4 withheld source ask: exit=$ASK_STATUS state=$ASK_STATE request=$wh_id err='$ASK_ERR'"
	[ -n "$wh_id" ] && await_judged "$wh_id" 15
	local wh_state wh_asked
	wh_state="$(AGENT_SECRETS_KEY_DIR="$person_dir" request_state "$wh_id")"
	wh_asked="$(($(records_count model) - wh_m0))"
	[ "$wh_state" = pending ] && [ "$wh_asked" = 0 ] && [ -z "$(AGENT_SECRETS_KEY_DIR="$person_dir" request_grant "$wh_id")" ] || wh_ok=1
	observe "a4 withheld source before-create: state=$wh_state asked=$wh_asked"
	AGENT_SECRETS_KEY_DIR="$person_dir" cancel_pending
	psql_stack -c "delete from withheld_secrets where enrollment_id='$person_enr'" >/dev/null
	# Before-result withhold while held at model barrier -> judge result must NOT grant.
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant","barrier":"a4-wh-res"}'
	AGENT_SECRETS_KEY_DIR="$person_dir" ask 10m "a4 withhold mid-call" AIRLOCK_A4_WPROF
	local wh_res_id="$ASK_ID"
	observe "a4 withhold mid-call ask: exit=$ASK_STATUS state=$ASK_STATE request=$wh_res_id err='$ASK_ERR'"
	await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-wh-res 1 15 || wh_ok=1
	psql_stack -c "insert into withheld_secrets (enrollment_id, name) values ('$person_enr', '$s_wsrc')" >/dev/null
	release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-wh-res || true
	await_judged "$wh_res_id" 15
	local wh_res_state
	wh_res_state="$(AGENT_SECRETS_KEY_DIR="$person_dir" request_state "$wh_res_id")"
	[ "$wh_res_state" != granted ] && [ -z "$(AGENT_SECRETS_KEY_DIR="$person_dir" request_grant "$wh_res_id")" ] || wh_ok=1
	observe "a4 withheld source before-result: state=$wh_res_state"
	AGENT_SECRETS_KEY_DIR="$person_dir" cancel_pending
	psql_stack -c "delete from withheld_secrets where enrollment_id='$person_enr'" >/dev/null
	observe "a4 withheld source: pre-check state=$wh_state asked=$wh_asked; mid-call state=$wh_res_state"
	assert "$wh_ok" "withheld source (automatic grant + operator revoke) stops judge grant before-create and before-result" \
		"pre=$wh_state asked=$wh_asked mid=$wh_res_state"

	# 5. Revoked enrollment (before-result & before-use) on a dedicated disposable session.
	local rev_ok=0
	create_person_session a4-rev-res "$AIRLOCK_APPROVER"
	local rr_dir="$PERSON_KEY_DIR" rr_enr="$PERSON_ENROLLMENT"
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant","barrier":"a4-rev-res"}'
	AGENT_SECRETS_KEY_DIR="$rr_dir" ask 10m "a4 revoked before result" "$AIRLOCK_JUDGED_SECRET"
	local rr_id="$ASK_ID"
	observe "a4 revoked before-result ask: exit=$ASK_STATUS state=$ASK_STATE request=$rr_id err='$ASK_ERR'"
	await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-rev-res 1 15 || rev_ok=1
	psql_stack -c "update enrollments set revoked_at=now() where id='$rr_enr'" >/dev/null
	release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-rev-res || true
	# Revocation also refuses this session's status proofs. Read the persisted
	# result, rather than mistake that authentication refusal for an empty state.
	local rr_state="" rr_grant="" rr_w=0
	while [ -n "$rr_id" ] && [ "$rr_w" -lt 20 ]; do
		rr_state="$(psql_stack -c "select state from requests where id='$rr_id'")"
		[ "$rr_state" != pending ] && break
		sleep 1
		rr_w=$((rr_w + 1))
	done
	if [ -n "$rr_id" ]; then
		rr_grant="$(psql_stack -c "select id from grants where request_id='$rr_id'")"
	fi
	[ "$rr_state" = denied ] && [ -z "$rr_grant" ] || rev_ok=1
	observe "a4 revoked enrollment before-result: persisted_state=$rr_state grant=$rr_grant"

	create_person_session a4-rev-use "$AIRLOCK_APPROVER"
	local ru_dir="$PERSON_KEY_DIR" ru_enr="$PERSON_ENROLLMENT"
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant"}'
	AGENT_SECRETS_KEY_DIR="$ru_dir" ask 10m "a4 revoked before use" "$AIRLOCK_JUDGED_SECRET"
	local ru_id="$ASK_ID" ru_grant
	observe "a4 revoked before-use ask: exit=$ASK_STATUS state=$ASK_STATE request=$ru_id err='$ASK_ERR'"
	AGENT_SECRETS_KEY_DIR="$ru_dir" await_granted "$ru_id" 30
	ru_grant="$(AGENT_SECRETS_KEY_DIR="$ru_dir" request_grant "$ru_id")"
	[ "$AWAIT_STATE" = granted ] && [ -n "$ru_grant" ] || rev_ok=1
	psql_stack -c "update enrollments set revoked_at=now() where id='$ru_enr'" >/dev/null
	local ru_url="$AGENT_SECRETS_URL/v1/grants/$ru_grant/values" ru_proof ru_code ru_refusal
	ru_proof="$(AGENT_SECRETS_KEY_DIR="$ru_dir" agent-secrets sign --method POST --url "$ru_url")"
	ru_code="$(curl -sS -o "$WORK_DIR/a4-revoked-values.out" -w '%{http_code}' -X POST -H "Proof: $ru_proof" "$ru_url")"
	ru_refusal="$(jq -r '.code // ""' "$WORK_DIR/a4-revoked-values.out")"
	[ "$ru_code" = 401 ] && [ "$ru_refusal" = PROOF_INVALID ] || rev_ok=1
	observe "a4 revoked enrollment before-use: route=/v1/grants/$ru_grant/values status=$ru_code refusal=$ru_refusal"
	observe "a4 revoked enrollment: before-result=$rr_state before-use_values=$ru_code"
	assert "$rev_ok" "revoked enrollment refuses judge grant before-result and release before-use" \
		"before-result=$rr_state before-use=$ru_code"

	# 6. Invalid chain: corrupted scoped actor refused at reuse and proxy use (0 upstream calls).
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant"}'
	ask 8m "a4 invalid chain" "$AIRLOCK_JUDGED_SECRET"
	local ic_id="$ASK_ID" ic_grant ic_scoped ic_ok=0
	await_granted "$ic_id" 30
	ic_grant="$(request_grant "$ic_id")"
	release "$ic_grant" "$AIRLOCK_JUDGED_SECRET"
	local ic_pw="$PROXY_PASSWORD" ic_ph="$PLACEHOLDER"
	ic_scoped="$(psql_stack -c "select decision_record_id from request_secrets where request_id='$ic_id' and name='$AIRLOCK_JUDGED_SECRET'")"
	psql_stack -c "update credential_request_events set actor='human:forged@example.test',login='forged@example.test' where record_id='$ic_scoped' and event='approved'" >/dev/null
	local ic_mark="$(records_count s)"
	call_s "$ic_pw" "$ic_ph"
	local ic_proxy="$CALL_STATUS" ic_s_delta="$(($(records_count s) - ic_mark))"
	{ [ "$ic_proxy" = 403 ] || [ "$ic_proxy" = 407 ]; } && [ "$ic_s_delta" = 0 ] || ic_ok=1
	observe "a4 invalid chain: proxy=$ic_proxy upstream_calls=$ic_s_delta"
	assert "$ic_ok" "invalid chain refuses proxy use with zero upstream calls" "proxy=$ic_proxy upstream=$ic_s_delta"
	stop_control_brokers

	# --- Negative controls ---
	# 1. Skip policy read before final grant -> TestJudgeAndPersonWithheldAuthorization fails AND control broker grants excluded-requester key changed mid-call.
	if run_control_test_and_assert a4-skip-final-policy internal/cipher/requests/keyed_runtime.go \
		'$n = s/if err := currentPolicyAdmits\(\[\]requestedSecret\{g\}, f\.set, requester, who, k\.Approver, k\.LifetimeSeconds\); err != nil \{\n\t\treturn err\n\t\}/_ = g/g; die "admitScopedKey policy seam != 1\n" unless $n == 1;' \
		internal/cipher/requests '^TestJudgeAndPersonWithheldAuthorization$/^excluded-requester$/^before-result$/^person-false$' '' \
		"negative control (a4): skipping policy check before final grant fails TestJudgeAndPersonWithheldAuthorization"; then
		set_fake_tags "$req_store" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 req","max-grant":"15m",requesters:($o + " legion-daemon"),proxy:"judged"}')"
		if start_control_broker a4-skip-policy "$CONTROL_TREE"; then
			model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant","barrier":"a4-ctrl-req"}'
			ask 10m "a4 skip policy control" "$s_req"
			local ac_id="$ASK_ID"
			await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-ctrl-req 1 15 || true
			set_fake_tags "$req_store" "$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant a4 req","max-grant":"15m",requesters:"other@example.test",proxy:"judged"}')"
			reread_addr "$EXTRA_API_ADDR" "$s_req" || true
			release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" a4-ctrl-req || true
			await_granted "$ac_id" 30
			control "a4-skip-policy broker on excluded requester changed mid-call: state=$AWAIT_STATE grant=$(request_grant "$ac_id")"
			assert "$([ "$AWAIT_STATE" = granted ] && echo 0 || echo 1)" \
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
	set_fake_tags "$admin_store" "$(jq -c '. + {tier:"judge",guidance:"grant admin work","max-grant":"15m"}' <<<"$admin_orig")"
	use_control_tree a4-admin
	local adm_ctrl="$CONTROL_TREE"
	if k10g_control_tree "$adm_ctrl"; then
		local adm_rc=0
		run_named_go_test "$adm_ctrl" internal/cipher/policy '^TestAdminCap$/^judge$' "$WORK_DIR/ctrl-a4-admin.log" || adm_rc=$?
		assert "$(go_test_failed_assertion "$adm_rc" "$WORK_DIR/ctrl-a4-admin.log" 'admin-tier' && echo 0 || echo 1)" \
			"negative control (a4): accepting judge tier on an admin source fails TestAdminCap/judge" "exit=$adm_rc"
		if start_control_broker a4-admin "$adm_ctrl"; then
			model_answers '{"verdict":"grant","purpose":"ordinary","reason":"always grant"}'
			ask 15m "a4 admin control" "$AIRLOCK_ADMIN_SECRET"
			local a4a_id="$ASK_ID"
			[ -n "$a4a_id" ] && await_granted "$a4a_id" 60
			control "a4-admin control broker: state=${AWAIT_STATE:-none}"
			assert "$([ "${AWAIT_STATE:-}" = granted ] && echo 0 || echo 1)" \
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
	set_fake_tags "$admin_store" "$admin_orig"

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
		internal/cipher/requests '^TestJudgeTierLifetimeRoutesMatchOrdinarySelection$/^source-default-cap$' '' \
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
		 $n2 = s/if judgeHolds \{\n\t\tlifetime, err = m\.judgeLifetime/if e.state == "pending" && m.namesAJudgeKey(set, names) {\n\t\tlifetime, err = m.judgeLifetime/g;
		 die "shorten-jh seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' \
		internal/cipher/requests '^TestJudgeTierLifetimeRoutesMatchOrdinarySelection$/^human-companion-no-shortening$' '' \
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

check_a6() {
	expect "TestSettingsJudgeKeysComeFromTier and TestJudgeTierSecretCLI pass without skips"
	expect "secret create --help and secret retag --help list --tier (with judge), --guidance, and --max-grant, and list no removed numeric flag"
	expect "GET /v1/settings reports judge_keys with tier judge, effective max_grant, origin, and guidance from tier (not stale tags)"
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

	# 2. Live GET /v1/settings on the running stack.
	local settings_json settings_ok=0
	settings_json="$(curl -fsS "$AGENT_SECRETS_URL/v1/settings")"
	jq -e --arg k1 "$AIRLOCK_JUDGED_SECRET" --arg g1 "$AIRLOCK_JUDGE_GUIDANCE" \
		--arg k2 "$AIRLOCK_SECOND_JUDGED_SECRET" --arg g2 "$AIRLOCK_SECOND_JUDGE_GUIDANCE" \
		'.judge_keys[$k1].tier=="judge" and .judge_keys[$k1].max_grant=="15m0s" and .judge_keys[$k1].max_grant_from=="source" and .judge_keys[$k1].guidance==$g1 and .judge_keys[$k1].seconds==900 and
		 .judge_keys[$k2].tier=="judge" and .judge_keys[$k2].max_grant=="10m0s" and .judge_keys[$k2].guidance==$g2 and .judge_keys[$k2].seconds==600' \
		<<<"$settings_json" >/dev/null || settings_ok=1
	observe "a6 live GET /v1/settings judge_keys: $(jq -c '.judge_keys' <<<"$settings_json")"
	assert "$settings_ok" "live GET /v1/settings reports effective tier, max_grant, origin, seconds and guidance" \
		"$(jq -c '.judge_keys | keys' <<<"$settings_json")"

	# 3. The client's help, from go run ./cmd/cipher as the check names it, and the stack's client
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
	# The refusal must be flagSet.Parse's own for an argument that names no flag of the form, which
	# comes before the judge-tier usage error this command line would meet were the flag defined.
	agent-secrets secret create A6_BAD --owner "$AIRLOCK_APPROVER" --tier judge "$removed_flag" 600 >"$WORK_DIR/a6-badflag.out" 2>&1
	local badflag_rc=$? badflag_said
	badflag_said="$(grep -m1 -F 'not a flag of this form' "$WORK_DIR/a6-badflag.out" || head -n1 "$WORK_DIR/a6-badflag.out")"
	[ "$badflag_rc" != 0 ] && grep -qF 'an argument that is not a flag of this form' "$WORK_DIR/a6-badflag.out" || help_ok=1
	observe "a6 $help_seen; secret create $removed_flag 600 exited $badflag_rc: '$badflag_said'"
	assert "$help_ok" "secret create/retag --help list --tier judge, --guidance, --max-grant and omit the removed numeric flag" \
		"badflag_exit=$badflag_rc"

	# --- Negative controls ---
	# 1. Let retag write before checking whole metadata -> TestJudgeTierSecretCLI fails.
	run_control_test_and_assert a6-retag-write-first cmd/cipher/secret_retag.go \
		'$n = s/if err := checkTagsFor\(after\); err != nil \{\n\t\treturn secretFailIn\(stderr, form, s, err\)\n\t\}/_ = after/g; die "retag checkTagsFor seam != 1\n" unless $n == 1;' \
		cmd/cipher '^TestJudgeTierSecretCLI$/^refused-no-write$' '' \
		"negative control (a6): letting retag write before checking whole metadata fails TestJudgeTierSecretCLI/refused-no-write"

	# 2. Build judge_keys from a tag/guidance instead of tier -> TestSettingsJudgeKeysComeFromTier fails AND live control broker leaks human key with guidance into judge_keys.
	if run_control_test_and_assert a6-settings-not-tier internal/cipher/api/handlers_secrets.go \
		'$n = s/if m\.Judge == nil \|\| secret\.Tier != policy\.TierJudge \{/if m.Judge == nil || secret.Guidance == "" {/g; die "readSettings tier seam != 1\n" unless $n == 1;' \
		internal/cipher/api '^TestSettingsJudgeKeysComeFromTier$/^stale-tag$' '' \
		"negative control (a6): building judge_keys from non-tier metadata fails TestSettingsJudgeKeysComeFromTier/stale-tag"; then
		local stale_h="AIRLOCK_A6_HUMAN_GUIDED"
		upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-a6-human-guided" \
			"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"human",guidance:"human key guidance","max-grant":"15m",proxy:"judged"}')" "a6-hg-val"
		if start_control_broker a6-settings-not-tier "$CONTROL_TREE"; then
			local leaked_entry
			leaked_entry="$(k8j_judged "$stale_h" "http://$EXTRA_API_ADDR")"
			control "a6-settings-not-tier broker judge_keys[$stale_h]=$leaked_entry"
			assert "$([ "$leaked_entry" != null ] && echo 0 || echo 1)" \
				"negative control (a6): non-tier settings builder leaks a human-tier key into GET /v1/settings judge_keys" \
				"entry=$leaked_entry"
			stop_control_brokers
		else
			fail "negative control (a6): settings control broker failed to build"
		fi
	fi

	stop_stack
}
