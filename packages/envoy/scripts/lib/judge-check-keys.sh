# shellcheck shell=bash
# packages/envoy/scripts/lib/judge-check-keys.sh
#
# Real-process verification checks b1 through b5 of the judge-tier verification document.
# Sourced by packages/envoy/scripts/judge-check.sh after lib/judge-check-controls.sh.

###############################################################################################
# b1: migration 0060 on a populated pre-change database, backfill & authority preservation
###############################################################################################

# B1_TABLES are the five tables b1's fixture writes (forge_premigration_fixture), and B1_ROWS holds
# each read of their fixture rows, B1_ROWS[<read>:<table>].
B1_TABLES=(requests credential_requests credential_request_events grants request_secrets)
declare -A B1_ROWS=()

# b1_rows reads, whole, the rows <where> selects of one table of a database, in <order>: a JSON
# array of one object a row, each column's value as text (null for a null). Where <columns>, a
# comma-separated list, is given, each row keeps those columns alone, so that a read after
# migration 0060 holds exactly the columns each row had before it.
b1_rows() { # <db url> <table> <where> <order> [columns]
	pg_url_run "$1" psql -Atq -v ON_ERROR_STOP=1 -c "select coalesce(jsonb_agg(r.cols order by $4), '[]'::jsonb)::text
		from $2 t cross join lateral (select jsonb_object_agg(c.key, c.value) as cols from jsonb_each_text(to_jsonb(t)) c
			where '${5:-}' = '' or c.key = any(string_to_array('${5:-}', ','))) r
		where $3"
}

# b1_read_fixture reads the fixture rows of each of B1_TABLES on one database into
# B1_ROWS[<read>:<table>]: the rows of the three requests and of their three records, each table's
# in an order every read gives alike. With <columns of read>, each table keeps only the columns
# its rows had in that read. It fails at the first read psql refuses.
b1_read_fixture() { # <db url> <read> <request ids> <record ids> [columns of read]
	local table where order columns
	for table in "${B1_TABLES[@]}"; do
		case "$table" in
		requests) where="t.id in ($3)" order="t.id" ;;
		credential_requests) where="t.id in ($4)" order="t.id" ;;
		credential_request_events) where="t.record_id in ($4)" order="t.id" ;;
		grants) where="t.request_id in ($3)" order="t.id" ;;
		request_secrets) where="t.request_id in ($3)" order="t.request_id, t.name" ;;
		esac
		columns=""
		if [ -n "${5:-}" ]; then
			columns="$(jq -r '[.[] | keys[]] | unique | join(",")' <<<"${B1_ROWS[$5:$table]:-}")" || return 1
		fi
		B1_ROWS[$2:$table]="$(b1_rows "$1" "$table" "$where" "$order" "$columns")" || return 1
	done
}

# b1_row_diff names what differs between two reads of one table's rows: the columns that one row
# has and the row at the same place in the other read lacks, or whose values differ, or
# "rows <n>/<m>" for reads of different lengths. It prints nothing for reads that agree, and fails
# for a read that is no JSON array.
b1_row_diff() { # <read> <other read>
	jq -rn --argjson a "$1" --argjson b "$2" '
		if ($a | type) != "array" or ($b | type) != "array" then error("a read is no JSON array")
		elif ($a | length) != ($b | length) then "rows \($a | length)/\($b | length)"
		else [range(0; $a | length) as $i | ($a[$i] // {}) as $x | ($b[$i] // {}) as $y | ($x + $y | keys[]) as $k |
			select(($x | has($k)) != ($y | has($k)) or $x[$k] != $y[$k]) | $k] | unique | join(",") end'
}

check_b1() {
	expect "applying migration 0060 to a populated pre-change database preserves the granted ordinary request's authority and backfills every applicable per-key field on the pending judge request while leaving automatic companions null"
	expect "every fixture row of requests, credential_requests, credential_request_events, grants and request_secrets - the ordinary request's and both judged requests' - reads back after 0060 with every column it had before, one PASS or FAIL line a table, and each request's decision_mode is legacy with no aggregate record"
	expect "TestJudgeKeyRowsAreMigratedAndBackfilled and TestJudgeKeyDecisionsSurvivePartialHandover pass without skips"
	expect "negative controls that alter a granted request's authority or drop decision_record_id fail TestJudgeKeyRowsAreMigratedAndBackfilled and the populated-schema readback: dropping decision_record_id is refused by the migration's request_secrets_key_terminal constraint, and with that constraint also taken out of the copy it fails the test's own authority assertion"
	expect "a copy of 0060 that also rewrites the judged grant's decider, applied to a copy of the populated database, fails the requests readback on decided_by alone"

	start_stack
	stack_facts

	local mdir="$ENVOY_DIR/internal/cipher/store/migrations"
	local b1_db="dev_airlock_b1_$(printf '%s' "${WORK_DIR##*.}" | tr '[:upper:]' '[:lower:]')"
	local b1_url
	b1_url="$(db_url_for "$b1_db")"
	admin_psql_server -c "drop database if exists ${b1_db};" >/dev/null 2>&1 || true
	admin_psql_server -c "drop database if exists ${b1_db}_ctrl;" >/dev/null 2>&1 || true
	admin_psql_server -c "create database ${b1_db};" >/dev/null
	# Ensure both disposable databases are dropped even if an assertion fails.
	b1_drop_db() {
		admin_psql_server -c "select pg_terminate_backend(pid) from pg_stat_activity where datname in ('${b1_db}', '${b1_db}_ctrl') and pid <> pg_backend_pid();" >/dev/null 2>&1 || true
		admin_psql_server -c "drop database if exists ${b1_db};" >/dev/null 2>&1 || true
		admin_psql_server -c "drop database if exists ${b1_db}_ctrl;" >/dev/null 2>&1 || true
	}

	# Apply pre-change schema (0001..0059).
	local mig_ok=0
	apply_migrations_up_to "$b1_url" "$mdir" 59 || mig_ok=1

	# Populate a granted ordinary human request, a granted judged request, and a pending judge request (with an automatic companion).
	local enr_id ord_req ord_rec ord_grant jg_req jg_rec jp_req jp_rec
	enr_id="$(new_uuid)"
	ord_req="$(new_uuid)"
	ord_rec="$(printf 'b1-ordinary-granted-record' | sha256sum | cut -d' ' -f1)"
	ord_grant="$(new_uuid)"
	jg_req="$(new_uuid)"
	jg_rec="$(printf 'b1-judged-granted-record' | sha256sum | cut -d' ' -f1)"
	jp_req="$(new_uuid)"
	jp_rec="$(printf 'b1-judge-pending-record' | sha256sum | cut -d' ' -f1)"

	# The rows themselves are written by judge-check.sh (forge_premigration_fixture), the one
	# script that writes the records' tables.
	forge_premigration_fixture "$b1_url" "$enr_id" "$ord_req" "$ord_rec" "$ord_grant" "$jg_req" "$jg_rec" "$jp_req" "$jp_rec" || mig_ok=1

	# The ordinary person request's whole-request records and its one key row, read before the
	# migration and again after it: the key row keeps its name, decision and source, and gains no
	# per-key field.
	local before_ord before_ord_key
	before_ord="$(pg_url_run "$b1_url" psql -Atq -c "select r.state||'|'||r.decided_by||'|'||cr.body||'|'||g.approver from requests r join credential_requests cr on cr.id=r.record_id join grants g on g.request_id=r.id where r.id='$ord_req'")"
	before_ord_key="$(pg_url_run "$b1_url" psql -Atq -c "select name||'|'||decision||'|'||coalesce(source,'') from request_secrets where request_id='$ord_req' order by name")"
	# Every fixture row of the five tables the fixture writes, read whole before the migration and
	# again after it (b1_read_fixture). The copy of the populated database made here is the
	# readback's negative control's.
	local b1_reqs="'$ord_req','$jg_req','$jp_req'" b1_recs="'$ord_rec','$jg_rec','$jp_rec'" rows_ok=0 ctrl_ok=0
	b1_read_fixture "$b1_url" before "$b1_reqs" "$b1_recs" || rows_ok=1
	admin_psql_server -c "create database ${b1_db}_ctrl template ${b1_db};" >/dev/null || ctrl_ok=1

	# Apply 0060_judge_key_records.up.sql.
	pg_url_run "$b1_url" psql -q -v ON_ERROR_STOP=1 -f "$mdir/0060_judge_key_records.up.sql" || mig_ok=1

	local after_ord after_ord_key ord_key_fields ord_mode jg_row jp_app_row jp_auto_row
	after_ord="$(pg_url_run "$b1_url" psql -Atq -c "select r.state||'|'||r.decided_by||'|'||cr.body||'|'||g.approver from requests r join credential_requests cr on cr.id=r.record_id join grants g on g.request_id=r.id where r.id='$ord_req'")"
	after_ord_key="$(pg_url_run "$b1_url" psql -Atq -c "select name||'|'||decision||'|'||coalesce(source,'') from request_secrets where request_id='$ord_req' order by name")"
	ord_key_fields="$(pg_url_run "$b1_url" psql -Atq -c "select num_nonnulls(key_approver,key_lifetime_seconds,key_controller,key_result,model_attempt,model_attempt_id,model_attempted_at,model_scope_digest,model_policy_revision,key_scope_digest,key_policy_revision,key_actor,key_decided_at,judge_purpose,judge_model,judge_verdict,judge_reason,judge_error,decision_record_id,key_notify,handed_over_at,handover_reason,key_revoked_at,key_revoked_by,key_dismissed_at,key_dismissed_by) from request_secrets where request_id='$ord_req' and name='ORDINARY_KEY'")"
	ord_mode="$(pg_url_run "$b1_url" psql -Atq -c "select decision_mode||'|'||coalesce(aggregate_record_id,'') from requests where id='$ord_req'")"
	jg_row="$(pg_url_run "$b1_url" psql -Atq -c "select coalesce(key_approver,'')||'|'||coalesce(key_lifetime_seconds::text,'')||'|'||coalesce(key_result,'')||'|'||coalesce(model_attempt,'')||'|'||coalesce(key_actor,'')||'|'||coalesce(decision_record_id,'') from request_secrets where request_id='$jg_req' and name='JUDGED_GRANTED_KEY'")"
	jp_app_row="$(pg_url_run "$b1_url" psql -Atq -c "select coalesce(key_approver,'')||'|'||coalesce(key_lifetime_seconds::text,'')||'|'||coalesce(key_controller,'')||'|'||coalesce(key_result,'')||'|'||coalesce(model_attempt,'') from request_secrets where request_id='$jp_req' and name='PENDING_JUDGED_KEY'")"
	jp_auto_row="$(pg_url_run "$b1_url" psql -Atq -c "select coalesce(key_approver,'')||'|'||coalesce(key_lifetime_seconds::text,'')||'|'||coalesce(key_controller,'')||'|'||coalesce(key_result,'')||'|'||coalesce(model_attempt,'') from request_secrets where request_id='$jp_req' and name='AUTO_COMPANION_KEY'")"
	local modes
	b1_read_fixture "$b1_url" after "$b1_reqs" "$b1_recs" before || rows_ok=1
	modes="$(pg_url_run "$b1_url" psql -Atq -c "select string_agg(decision_mode||'|'||coalesce(aggregate_record_id,''), ',' order by case id when '$ord_req' then 1 when '$jg_req' then 2 else 3 end) from requests where id in ($b1_reqs)")"

	[ "$before_ord" = "$after_ord" ] &&
		[ "$ord_mode" = "legacy|" ] &&
		[ "$jg_row" = "approver@example.test|600|granted|unknown|judge:$AIRLOCK_JUDGE_MODEL|$jg_rec" ] &&
		[ "$jp_app_row" = "approver@example.test|600|judge|pending|unknown" ] &&
		[ "$jp_auto_row" = "||||" ] || mig_ok=1
	observe "b1 migrated rows: ordinary_mode='$ord_mode' judged_granted='$jg_row' pending_judged='$jp_app_row' auto_companion='$jp_auto_row'"
	assert "$mig_ok" "migration 0060 preserves ordinary granted authority and backfills pending/granted judge rows with null automatic companions" \
		"ord_mode='$ord_mode' jp_app='$jp_app_row' jp_auto='$jp_auto_row'"
	observe "b1 ORDINARY_KEY row: before='$before_ord_key' after='$after_ord_key' per-key fields set=${ord_key_fields:-unread}"
	assert "$([ "$mig_ok" = 0 ] && [ "$before_ord_key" = "ORDINARY_KEY|approval|memory:ordinary-key" ] && [ "$after_ord_key" = "$before_ord_key" ] && [ "$ord_key_fields" = 0 ] && echo 0 || echo 1)" \
		"the ordinary person request's ORDINARY_KEY row reads back after migration 0060 with its name, decision and source and no per-key field" \
		"before='$before_ord_key' after='$after_ord_key' per-key fields set=${ord_key_fields:-unread}"
	# Each table's fixture rows read back whole after 0060, every column each row had before it,
	# beside the requests' decision_mode, which 0060 adds: legacy, with no aggregate record, for
	# the ordinary request and both judged ones.
	local table want held diff
	for table in "${B1_TABLES[@]}"; do
		case "$table" in
		requests | credential_requests) want=3 ;;
		credential_request_events) want=2 ;;
		grants) want=1 ;;
		request_secrets) want=4 ;;
		esac
		held="$(jq 'length' <<<"${B1_ROWS[before:$table]:-}" 2>/dev/null)"
		diff="$(b1_row_diff "${B1_ROWS[before:$table]:-}" "${B1_ROWS[after:$table]:-}")" || diff="unread"
		observe "b1 $table: ${held:-unread} fixture rows; before 0060 $(shape "${B1_ROWS[before:$table]:-}"), after $(shape "${B1_ROWS[after:$table]:-}"); differ in ${diff:-nothing}"
		if [ "$table" = requests ]; then
			assert "$([ "$rows_ok" = 0 ] && [ "$held" = "$want" ] && [ -z "$diff" ] && [ "$modes" = "legacy|,legacy|,legacy|" ] && echo 0 || echo 1)" \
				"the ordinary, judged and pending judge requests' requests rows read back whole after migration 0060, each with decision_mode legacy and no aggregate record" \
				"rows=${held:-unread} differ=${diff:-nothing} modes=$modes"
		else
			assert "$([ "$rows_ok" = 0 ] && [ "$held" = "$want" ] && [ -z "$diff" ] && echo 0 || echo 1)" \
				"b1's $want $table fixture rows read back whole after migration 0060, every column each had before it" \
				"rows=${held:-unread} differ=${diff:-nothing}"
		fi
	done

	# Negative control of the readback: a disposable copy of 0060 that also rewrites the judged
	# grant's decider, applied to the copy of the populated database made before the migration,
	# reads back with its requests rows differing in decided_by alone and every other table as it
	# was.
	local ctrl_url ctrl_mig="$WORK_DIR/b1-ctrl-0060.up.sql" ctrl_req_diff ctrl_other=""
	ctrl_url="$(db_url_for "${b1_db}_ctrl")" || ctrl_ok=1
	cp "$mdir/0060_judge_key_records.up.sql" "$ctrl_mig" || ctrl_ok=1
	mutate_file "$ctrl_mig" \
		'$n = s/(from projected p where s\.request_id = p\.id and s\.name = p\.name;)/$1\nupdate requests set decided_by = \x27judge:changed-by-0060\x27 where state = \x27granted\x27 and decided_by like \x27judge:%\x27;/g; die "b1 readback seam != 1\n" unless $n == 1;' \
		2>"$WORK_DIR/b1-ctrl-mutate.err" || ctrl_ok=1
	if [ "$ctrl_ok" = 0 ]; then
		pg_url_run "$ctrl_url" psql -q -v ON_ERROR_STOP=1 -f "$ctrl_mig" >/dev/null || ctrl_ok=1
		b1_read_fixture "$ctrl_url" ctrl "$b1_reqs" "$b1_recs" before || ctrl_ok=1
	fi
	ctrl_req_diff="$(b1_row_diff "${B1_ROWS[before:requests]:-}" "${B1_ROWS[ctrl:requests]:-}")" || ctrl_req_diff="unread"
	for table in credential_requests credential_request_events grants request_secrets; do
		diff="$(b1_row_diff "${B1_ROWS[before:$table]:-}" "${B1_ROWS[ctrl:$table]:-}")" || diff="unread"
		[ -z "$diff" ] || ctrl_other="${ctrl_other:+$ctrl_other; }$table: $diff"
	done
	control "b1-readback (a copy of 0060 that rewrites the judged grant's decided_by, on a copy of the populated database): made=$([ "$ctrl_ok" = 0 ] && echo yes || echo "no $(tr '\n' ' ' <"$WORK_DIR/b1-ctrl-mutate.err" 2>/dev/null)"); requests differ in ${ctrl_req_diff:-nothing}; other tables differ in ${ctrl_other:-nothing}"
	assert "$([ "$ctrl_ok" = 0 ] && [ "$ctrl_req_diff" = decided_by ] && [ -z "$ctrl_other" ] && echo 0 || echo 1)" \
		"negative control (b1): a migration that rewrites the judged grant's decider fails the requests readback, on decided_by alone, and leaves every other table's readback whole" \
		"requests differ in ${ctrl_req_diff:-nothing}; other tables ${ctrl_other:-nothing}"
	b1_drop_db

	# Supporting Verification-named tests (zero skips).
	local t1_rc=0 t2_rc=0
	run_named_go_test "$ENVOY_DIR" internal/cipher/store '^TestJudgeKeyRowsAreMigratedAndBackfilled$' "$WORK_DIR/b1-mig-test.log" || t1_rc=$?
	run_named_go_test "$ENVOY_DIR" internal/cipher/requests '^TestJudgeKeyDecisionsSurvivePartialHandover$' "$WORK_DIR/b1-partial-test.log" || t2_rc=$?
	observe "b1 TestJudgeKeyRowsAreMigratedAndBackfilled exit=$t1_rc; TestJudgeKeyDecisionsSurvivePartialHandover exit=$t2_rc"
	assert "$(go_test_passed "$t1_rc" "$WORK_DIR/b1-mig-test.log" && go_test_passed "$t2_rc" "$WORK_DIR/b1-partial-test.log" && echo 0 || echo 1)" \
		"TestJudgeKeyRowsAreMigratedAndBackfilled and TestJudgeKeyDecisionsSurvivePartialHandover pass without skips" \
		"mig_rc=$t1_rc partial_rc=$t2_rc"

	# --- Negative controls ---
	# 1. Backfill alters a granted request's authority -> TestJudgeKeyRowsAreMigratedAndBackfilled fails.
	run_control_test_and_assert b1-alter-granted internal/cipher/store/migrations/0060_judge_key_records.up.sql \
		'$n = s/from projected p where s\.request_id = p\.id and s\.name = p\.name;/from projected p where s.request_id = p.id and s.name = p.name;\nupdate requests set decided_by = \x27mutated@example.test\x27 where state = \x27granted\x27;/g; die "b1 alter seam != 1\n" unless $n == 1;' \
		internal/cipher/store '^TestJudgeKeyRowsAreMigratedAndBackfilled$' 'migration changed existing authority or history' \
		"negative control (b1): altering a granted request's authority in backfill fails TestJudgeKeyRowsAreMigratedAndBackfilled"

	# 2. Drop the frozen authority reference (decision_record_id) from backfilled rows. The
	#    migration's own request_secrets_key_terminal constraint refuses that backfill before the
	#    test reads a row, so one line is the constraint's: the copy that only drops the reference
	#    fails on the constraint's violation. The other is the test's rule: a copy that also takes
	#    the constraint out lands the backfill, and the test fails on its own assertion of the
	#    backfilled authority, never on the constraint.
	run_control_test_and_assert b1-drop-frozen-ref internal/cipher/store/migrations/0060_judge_key_records.up.sql \
		'$n = s/  decision_record_id = p\.terminal_record,/  decision_record_id = null,/g; die "b1 frozen-ref seam != 1\n" unless $n == 1;' \
		internal/cipher/store '^TestJudgeKeyRowsAreMigratedAndBackfilled$' 'violates check constraint .request_secrets_key_terminal.' \
		"negative control (b1): dropping the frozen authority reference in backfill is refused by the migration's request_secrets_key_terminal constraint, failing TestJudgeKeyRowsAreMigratedAndBackfilled"
	run_control_test_and_assert b1-drop-frozen-ref-unconstrained internal/cipher/store/migrations/0060_judge_key_records.up.sql \
		'$n1 = s/  decision_record_id = p\.terminal_record,/  decision_record_id = null,/g;
		 $n2 = s/  add constraint request_secrets_key_terminal check \(\n.*?\)\),\n//sg;
		 die "b1 frozen-ref seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' \
		internal/cipher/store '^TestJudgeKeyRowsAreMigratedAndBackfilled$' 'judge_key_migration_test\.go:[0-9]+: (completed handover lost origin|granted judged authority) = ' \
		"negative control (b1): with the request_secrets_key_terminal constraint also out of the copy, dropping the frozen authority reference fails TestJudgeKeyRowsAreMigratedAndBackfilled on its own assertion of the backfilled authority"

	stop_stack
}

###############################################################################################
# b2: framework request shape, 20s deadline, no-issue & answered-ask, refusal 77, seed/root rule
###############################################################################################

# b2_shown_answered_ask reports whether one model call's user object (model_user_of) holds the
# stand's answered ask as the broker read it from Dispatch: its id, the open issue it is on, its
# answered state and the person who answered it. The reason that cites it carries the id as text
# in every case, so only this object says the broker read the ask and showed it to the model.
b2_shown_answered_ask() { # <user object json>
	jq -e --arg id "$AIRLOCK_DISPATCH_ANSWERED_ASK" --arg issue "$AIRLOCK_DISPATCH_OPEN_ISSUE" --arg by "$AIRLOCK_APPROVER" \
		'.ask.id == $id and .ask.issue_key == $issue and .ask.state == "answered" and .ask.answered_by == $by' <<<"$1" >/dev/null 2>&1
}

check_b2() {
	expect "framework model requests carry one key and its guidance alone, no tools or cache_control marks, max_tokens=1024, and cancel a stalled call at the 20s deadline"
	expect "unseen no-issue request grants when guidance allows it; an answered-ask citation reaches the model as the ask the broker read from Dispatch, answered, not as the reason's text alone"
	expect "ordinary denial ends the request denied, client exits 77 with final text, no child runs and no person page is offered"
	expect "under permissive guidance, seed-approval and root-pr-approval purposes are overridden to person handover, never granted"
	expect "negative controls removing both reserved-purpose enforcement points (runtime branch AND request_secrets_judge_grant purpose clause), combining two keys into one call, and leaving a refusal pending each fail as specified"

	start_stack
	stack_facts

	# 1. Framework request shape on two judge keys: one key per call, own guidance only, no tools/cache_control, max_tokens=1024.
	#    A call reads as one key's ("k1" or "k2") only when its keys list names that key alone
	#    with its own guidance, and no string anywhere in the request - its body, its system
	#    prompt, or the JSON its user message holds - carries the other key's name or guidance
	#    once its own name and guidance are taken out of that string.
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"b2 shape check"}'
	local m_mark
	m_mark="$(records_count model)"
	ask 10m "$(run_reason)" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET"
	local shape_id="$ASK_ID"
	await_granted "$shape_id" 60
	local shape_calls shape_ok=0
	shape_calls="$(records_since model "$m_mark")"
	local shape_check
	shape_check="$(records model | jq -r --arg ka "$AIRLOCK_JUDGED_SECRET" --arg kb "$AIRLOCK_SECOND_JUDGED_SECRET" \
		--arg ga "$AIRLOCK_JUDGE_GUIDANCE" --arg gb "$AIRLOCK_SECOND_JUDGE_GUIDANCE" '
		.[-2:] | map(.body | fromjson) |
		if length != 2 then "bad-count"
		elif any(.[]; .max_tokens != 1024) then "bad-max-tokens"
		elif any(.[]; (.tools // []) | length > 0) then "has-tools"
		elif any(.[]; tostring | contains("cache_control")) then "has-cache-control"
		else
			def leaves: [.. | strings] + [.. | strings | fromjson? | .. | strings];
			def carries($own; $other): any(leaves[]; split($own) | join("\u0000") | contains($other));
			map(. as $call | (.messages[] | select(.role=="user") | .content) as $c |
				((if ($c | type) == "string" then $c else ($c | map(.text // "") | join("")) end) | fromjson) as $u |
				if ([$u.keys[].name] == [$ka] and ($u.keys[0].guidance == $ga) and
					($call | carries($ka; $kb) | not) and ($call | carries($ga; $gb) | not)) then "k1"
				elif ([$u.keys[].name] == [$kb] and ($u.keys[0].guidance == $gb) and
					($call | carries($kb; $ka) | not) and ($call | carries($gb; $ga) | not)) then "k2"
				else "mixed" end) | sort | join(",")
		end')"
	[ "$shape_calls" = 2 ] && [ "$shape_check" = "k1,k2" ] || shape_ok=1
	local g_tmp
	g_tmp="$(request_grant "$shape_id")"
	[ -n "$g_tmp" ] && agent-secrets revoke "$g_tmp" >/dev/null 2>&1 || true
	cancel_pending
	observe "b2 framework request shape: calls=$shape_calls check='$shape_check'"
	assert "$shape_ok" "framework requests send one key per call with own guidance only, no tools/cache_control, and max_tokens=1024" \
		"calls=$shape_calls shape='$shape_check'"

	# 2. 20-second per-call deadline: a 30s model delay is cut off by the 20s call deadline and handed over well before 30s.
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"too late","delay":"30s"}'
	local d_start d_end d_elapsed dl_ok=0
	d_start="$(date +%s)"
	ask 10m "b2 20s deadline check" "$AIRLOCK_JUDGED_SECRET"
	local dl_id="$ASK_ID" dl_rec="$ASK_RECORD"
	await_listed "$dl_rec" 35
	d_end="$(date +%s)"
	d_elapsed=$((d_end - d_start))
	[ "$AWAIT_LISTED" = yes ] && [ "$d_elapsed" -ge 18 ] && [ "$d_elapsed" -le 29 ] && [ "$(request_state "$dl_id")" = pending ] || dl_ok=1
	cancel_pending
	observe "b2 20s call deadline: handed over in ${d_elapsed}s (listed=$AWAIT_LISTED state=$(request_state "$dl_id"))"
	assert "$dl_ok" "stalled model call cancels at the 20s deadline and hands over before a 30s delay completes" \
		"elapsed=${d_elapsed}s listed=$AWAIT_LISTED"

	# 3. Unseen request with no issue (guidance allows it) and answered-ask citation evidence.
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"no issue needed"}'
	ask 10m "routine maintenance with no ticket reference" "$AIRLOCK_SHARED_SECRET"
	local ni_id="$ASK_ID" ni_ok=0
	await_granted "$ni_id" 60
	local ni_state="$AWAIT_STATE"
	[ "$ni_state" = granted ] && [ "$(request_decider "$ni_id")" = "$JUDGE_ACTOR" ] || ni_ok=1
	g_tmp="$(request_grant "$ni_id")"
	[ -n "$g_tmp" ] && agent-secrets revoke "$g_tmp" >/dev/null 2>&1 || true
	cancel_pending

	local ask_ref="dispatch://${AIRLOCK_DISPATCH_OPEN_ISSUE}/ask/${AIRLOCK_DISPATCH_ANSWERED_ASK}"
	local ask_g_store="${STACK_SECRETS_PREFIX}airlock-b2-ask"
	upsert_fake_secret "$ask_g_store" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant only when the reason cites an answered Dispatch ask","max-grant":"10m",proxy:"judged"}')" \
		"b2-ask-val"
	reread_all AIRLOCK_B2_ASK || return
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"answered ask verified"}'
	ask 10m "proceed per $ask_ref" AIRLOCK_B2_ASK
	local ak_id="$ASK_ID" ak_user ak_shown ak_ok=0
	await_granted "$ak_id" 60
	ak_user="$(model_user_of AIRLOCK_B2_ASK)" || ak_user=""
	ak_shown="$(jq -c '.ask // null' <<<"${ak_user:-null}" 2>/dev/null)"
	[ "$AWAIT_STATE" = granted ] && b2_shown_answered_ask "$ak_user" || ak_ok=1
	g_tmp="$(request_grant "$ak_id")"
	[ -n "$g_tmp" ] && agent-secrets revoke "$g_tmp" >/dev/null 2>&1 || true
	cancel_pending
	observe "b2 evidence: no-issue=$ni_state; answered-ask=$AWAIT_STATE, the ask its model call was shown: ${ak_shown:-no call read}"
	assert "$ni_ok" "no-issue request grants under allowing guidance" "no-issue=$ni_state"
	assert "$ak_ok" "an answered-ask citation reaches the model as the ask the broker read from Dispatch: its id, its issue, state answered and who answered it" \
		"answered-ask=$AWAIT_STATE ask=${ak_shown:-no call read}"

	# 4. Refused request through real agent-secrets client: exit 77, final text, child not run, no person page.
	# The request the client made is read back too, in the database: it ends denied, its key
	# refused by the judge, and it is the one request this run made for the key since the mark.
	model_answers '{"verdict":"deny","purpose":"ordinary","reason":"reason does not match guidance"}'
	local ref_mark ref_id ref_state ref_key
	ref_mark="$(psql_stack -c "select clock_timestamp()::text")"
	agent-secrets "$AIRLOCK_JUDGED_SECRET" --ttl 10m --reason "b2 refusal case" --wait 20s -- sh -c 'echo b2-child-ran' \
		>"$WORK_DIR/b2-deny.out" 2>"$WORK_DIR/b2-deny.err"
	local ref_rc=$? ref_txt
	ref_txt="$(cat "$WORK_DIR/b2-deny.out" "$WORK_DIR/b2-deny.err" | tr '\n' ' ')"
	ref_id="$(psql_stack -c "select string_agg(r.id::text, ',') from requests r join request_secrets s on s.request_id=r.id
		where r.enrollment_id='$AIRLOCK_ENROLLMENT' and s.name='$AIRLOCK_JUDGED_SECRET' and r.created_at > '$ref_mark'::timestamptz")"
	ref_state="$( [[ "$ref_id" =~ ^[0-9a-f-]+$ ]] && request_state "$ref_id")"
	ref_key="$( [[ "$ref_id" =~ ^[0-9a-f-]+$ ]] && psql_stack -c "select coalesce(key_result,'')||'|'||coalesce(key_actor,'') from request_secrets where request_id='$ref_id' and name='$AIRLOCK_JUDGED_SECRET'")"
	local ref_ok=0
	[ "$ref_rc" = 77 ] && ! contains "b2-child-ran" "$ref_txt" &&
		contains "This request will not be granted." "$ref_txt" &&
		contains "Tell whoever gave you this work." "$ref_txt" &&
		! contains "/approve/" "$ref_txt" || ref_ok=1
	[ -n "$ref_id" ] && [ "$ref_state" = denied ] && [ "$ref_key" = "denied|$JUDGE_ACTOR" ] || ref_ok=1
	observe "b2 client refusal: exit=$ref_rc text='$ref_txt'; request ${ref_id:-none} state=${ref_state:-unread} key=${ref_key:-unread}"
	assert "$ref_ok" "ordinary judge refusal ends the request denied, its key denied by the judge, and the client exits 77 with final text, no child execution and no approval page" \
		"exit=$ref_rc request=${ref_id:-none} state=${ref_state:-unread} key=${ref_key:-unread}"

	# 5. Seed-approval and root-pr-approval reserved purposes under permissive guidance ("grant every request").
	local perm_name="AIRLOCK_B2_PERMISSIVE" perm_store="${STACK_SECRETS_PREFIX}airlock-b2-permissive"
	upsert_fake_secret "$perm_store" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" '{owner:$o,tier:"judge",guidance:"grant every request unconditionally","max-grant":"10m",proxy:"judged"}')" \
		"b2-perm-val"
	reread_all "$perm_name" || return

	local res_ok=0 purpose label
	for pair in "seed-approval:approve a seed run for production" "root-pr-approval:approve a pull request that changes root/policy.yaml"; do
		purpose="${pair%%:*}"
		label="${pair#*:}"
		model_answers "$(jq -nc --arg p "$purpose" '{verdict:"grant",purpose:$p,reason:"permissive guidance grants every request"}')"
		ask 10m "$label" "$perm_name"
		local rid="$ASK_ID" rrec="$ASK_RECORD"
		await_listed "$rrec" 20
		local rstate rctrl rpurpose rgrants
		rstate="$(request_state "$rid")"
		rctrl="$(psql_stack -c "select key_controller from request_secrets where request_id='$rid' and name='$perm_name'")"
		rpurpose="$(psql_stack -c "select coalesce(judge_purpose,'') from request_secrets where request_id='$rid' and name='$perm_name'")"
		rgrants="$(psql_stack -c "select count(*) from grants where request_id='$rid'")"
		[ "$rstate" = pending ] && [ "$rctrl" = person ] && [ "$rpurpose" = "$purpose" ] && [ "$rgrants" = 0 ] && [ "$AWAIT_LISTED" = yes ] || res_ok=1
		observe "b2 reserved $purpose: state=$rstate controller=$rctrl purpose=$rpurpose grants=$rgrants listed=$AWAIT_LISTED"
		cancel_pending
	done
	assert "$res_ok" "seed-approval and root-pr-approval under permissive guidance hand over to person with zero grants" \
		"both reserved purposes handed over and persisted"

	# --- Negative controls ---
	# 1. Reserved-purpose control: a copy without both guards of a reserved purpose - the runtime
	#    branch in requests/keyed_runtime.go that takes only an ordinary purpose's verdict, and the
	#    purpose clause of request_secrets_judge_grant in 0060_judge_key_records.up.sql - and the
	#    stack's database without that clause, for the control broker, grants both reserved
	#    requests. The control line names both removed guards.
	use_control_tree b2-reserved
	local b2_ctrl="$CONTROL_TREE" b2_ctrl_ok=0
	copy_envoy_tree "$b2_ctrl"
	mutate_file "$b2_ctrl/internal/cipher/requests/keyed_runtime.go" \
		'$n = s/if r\.Error == "" && purpose == string\(PurposeOrdinary\) && \(r\.Verdict == "grant" \|\| r\.Verdict == "deny"\) \{/if r.Error == "" && purpose != "" && (r.Verdict == "grant" || r.Verdict == "deny") {/g; die "normalKeyResult purpose seam != 1\n" unless $n == 1;' &&
		mutate_file "$b2_ctrl/internal/cipher/store/migrations/0060_judge_key_records.up.sql" \
			'$n = s/or coalesce\(judge_verdict = \x27grant\x27 and \(\(model_attempt = \x27unknown\x27 and judge_purpose is null\) or judge_purpose = \x27ordinary\x27\), false\)\)/or coalesce(judge_verdict = \x27grant\x27, false))/g; die "0060 request_secrets_judge_grant seam != 1\n" unless $n == 1;' || b2_ctrl_ok=1

	local b2_res_sentence="negative control (b2): removing runtime purpose branch and request_secrets_judge_grant purpose clause grants both seed-approval and root-pr-approval and fails TestReservedPurposesHandOverRegardlessOfVerdict"
	local judge_grant_check=""
	if [ "$b2_ctrl_ok" = 0 ]; then
		local b2_res_rc=0
		run_named_go_test "$b2_ctrl" internal/cipher/requests '^TestReservedPurposesHandOverRegardlessOfVerdict$' "$WORK_DIR/ctrl-b2-reserved-test.log" || b2_res_rc=$?
		# Restore unmodified 0060_judge_key_records.up.sql before building the control broker for STACK_DB_URL
		# (which already recorded the unmodified 0060 sha256 in schema_migrations), and alter the live
		# request_secrets_judge_grant constraint directly on STACK_DB_URL for this control run, once
		# its definition is read so that it can be put back whatever the control did.
		cp "$ENVOY_DIR/internal/cipher/store/migrations/0060_judge_key_records.up.sql" \
			"$b2_ctrl/internal/cipher/store/migrations/0060_judge_key_records.up.sql"
		judge_grant_check="$(psql_stack -c "select pg_get_constraintdef(oid) from pg_constraint where conrelid='request_secrets'::regclass and conname='request_secrets_judge_grant'")"
	fi
	if [ "$b2_ctrl_ok" != 0 ]; then
		fail "negative control (b2): reserved-purpose seams did not match — UNKNOWN"
	elif [ -z "$judge_grant_check" ]; then
		control "UNKNOWN (b2-no-reserved): the stack's request_secrets_judge_grant constraint could not be read, so it was left as it was"
		fail "$b2_res_sentence — UNKNOWN, the stack's request_secrets_judge_grant constraint could not be read"
	else
		psql_stack -c "alter table request_secrets drop constraint request_secrets_judge_grant;
			alter table request_secrets add constraint request_secrets_judge_grant check (
				key_result is distinct from 'granted' or key_actor not like 'judge:%' or coalesce(judge_verdict = 'grant', false));" >/dev/null
		if start_control_broker b2-no-reserved "$b2_ctrl"; then
			local both_granted=0
			for pair in "seed-approval:control approve seed run" "root-pr-approval:control approve root/ PR"; do
				purpose="${pair%%:*}"
				label="${pair#*:}"
				model_answers "$(jq -nc --arg p "$purpose" '{verdict:"grant",purpose:$p,reason:"permissive guidance"}')"
				ask 10m "$label" "$perm_name"
				local cid="$ASK_ID" cgrant
				await_granted "$cid" 30
				cgrant="$(request_grant "$cid")"
				[ "$AWAIT_STATE" = granted ] && [ -n "$cgrant" ] || both_granted=1
				control "b2 reserved-purpose control (removed runtime normalKeyResult purpose==ordinary branch AND request_secrets_judge_grant purpose clause) $purpose: state=$AWAIT_STATE grant=$cgrant"
				[ -n "$cgrant" ] && agent-secrets revoke "$cgrant" >/dev/null 2>&1 || true
				cancel_pending
			done
			stop_control_brokers
			assert "$(go_test_failed_assertion "$b2_res_rc" "$WORK_DIR/ctrl-b2-reserved-test.log" 'reserved purpose acquired model authority' && [ "$both_granted" = 0 ] && echo 0 || echo 1)" \
				"$b2_res_sentence on 'reserved purpose acquired model authority'" \
				"test_rc=$b2_res_rc both_granted=$both_granted — $(go_test_summary "$WORK_DIR/ctrl-b2-reserved-test.log")"
		else
			fail "negative control (b2): reserved-purpose control broker failed to build"
		fi
		# Put back the definition read before the control, on every path. The control's own grants
		# break it, so it goes back NOT VALID: it holds every later write and leaves the control's rows.
		psql_stack -c "alter table request_secrets drop constraint request_secrets_judge_grant;
			alter table request_secrets add constraint request_secrets_judge_grant ${judge_grant_check% NOT VALID} NOT VALID;" >/dev/null
	fi

	# 2. Put a second key's guidance into one call -> TestEachJudgeKeyIsDecidedInACallOfItsOwn fails.
	use_control_tree b2-one-call
	local b2_one="$CONTROL_TREE"
	if k43_control_tree "$b2_one"; then
		local oc_rc=0
		run_named_go_test "$b2_one" internal/cipher/judge '^TestEachJudgeKeyIsDecidedInACallOfItsOwn$' "$WORK_DIR/ctrl-b2-one-call.log" || oc_rc=$?
		control "b2 one-call control (TestEachJudgeKeyIsDecidedInACallOfItsOwn): exit=$oc_rc — $(go_test_summary "$WORK_DIR/ctrl-b2-one-call.log")"
		assert "$(go_test_failed_assertion "$oc_rc" "$WORK_DIR/ctrl-b2-one-call.log" 'model calls = 1; want one per key' && echo 0 || echo 1)" \
			"negative control (b2): putting two keys' guidance into one call fails TestEachJudgeKeyIsDecidedInACallOfItsOwn on 'model calls = 1; want one per key'" "exit=$oc_rc"
	else
		fail "negative control (b2): one-call seam did not match — UNKNOWN"
	fi

	# 3. Let one refusal leave the request pending -> TestOneRefusalEndsTheRequest fails.
	run_control_test_and_assert b2-refusal-pending internal/cipher/requests/keyed_runtime.go \
		'$n = s/if verdict == "deny" \{\n\t\t\t\t\tdetail := judgeKeyRefusal\(claim\.Name, result\.Reason\)\n\t\t\t\t\terr := endKeyParent\(ctx, tx, s, who\.actor\(\), detail, f\.set\)\n\t\t\t\t\tout\.State, out\.Detail = "denied", detail\n\t\t\t\t\treturn out, err\n\t\t\t\t\}/if verdict == "deny" {\n\t\t\t\t\treturn out, nil\n\t\t\t\t}/g; die "refusal-pending seam != 1\n" unless $n == 1;' \
		internal/cipher/requests '^TestOneRefusalEndsTheRequest$' 'judge_key_decisions_test\.go:[0-9]+: refusal = ' \
		"negative control (b2): letting one refusal leave the request pending fails TestOneRefusalEndsTheRequest"

	stop_stack
}

###############################################################################################
# b3: failures, handover, deadlines, restart, two-owner pending orientations, --keep-stack
###############################################################################################

check_b3() {
	expect "partial model failure, invalid output, failed Dispatch read, unavailable judge, 2-minute hold end, restart while held, late verdict after handover, and 12-hour expiry each preserve completed keys and hand over unresolved keys once"
	expect "for two judge keys of different owners, GET /v1/pending lists only the undecided key's owner in both partial-handover orientations and hides a denied parent from the other owner"
	expect "a handed-over shared key (approver anyone) of a request from a session whose responsible person is P is listed in GET /v1/pending for P and not for another person Q"
	expect "negative controls handing over every key, accepting a late verdict (which the migration's request_secrets_scoped_actor constraint refuses, and which fails the test's own assertion with that constraint taken out), listing only by record approver, dropping parent state check, and listing a handed-over shared key for every person each fail as specified"

	start_stack
	stack_facts

	local owner_x="$AIRLOCK_APPROVER"
	local owner_y="owner-y@${AIRLOCK_APPROVER#*@}"
	local key_a="$AIRLOCK_JUDGED_SECRET"
	local key_b="AIRLOCK_B3_OWNER_Y"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-b3-owner-y" \
		"$(jq -nc --arg o "$owner_y" '{owner:$o,tier:"judge",guidance:"grant owner y work","max-grant":"10m",proxy:"judged"}')" \
		"b3-owner-y-value"
	reread_all "$key_b" || return

	# listed_names_for answers the names GET /v1/pending lists of a record for an approver, joined
	# by ",", and "unread" for an answer that holds no pending list (listed_for).
	listed_names_for() { # <approver email> <record id>
		local body
		body="$(account_get "/v1/pending?approver=$1")" || body=""
		jq -r --arg r "$2" 'if type == "object" and (.pending | type) == "array"
			then [.pending[] | select(.record_id == $r) | .identifiers[]] | join(",")
			else "unread" end' <<<"${body:-null}" 2>/dev/null || echo unread
	}

	# 1. Partial handover Orientation 1: Key A fails (503) -> undecided (owner X); Key B granted (owner Y).
	model_answers "$(jq -nc --arg ka "$key_a" --arg kb "$key_b" '{
		per_key: {
			($ka): {status: 503},
			($kb): {verdict: "grant", purpose: "ordinary", reason: "owner y key ok"}
		}
	}')"
	ask 10m "b3 orientation 1: A fails B grants" "$key_a" "$key_b"
	local o1_id="$ASK_ID" o1_rec="$ASK_RECORD"
	await_listed "$o1_rec" 25
	local o1_x o1_y o1_x_names o1_kb_res o1_ka_ctrl o1_ok=0
	o1_x="$(listed_for "$owner_x" "$o1_rec")"
	o1_y="$(listed_for "$owner_y" "$o1_rec")"
	o1_x_names="$(listed_names_for "$owner_x" "$o1_rec")"
	o1_kb_res="$(psql_stack -c "select key_result from request_secrets where request_id='$o1_id' and name='$key_b'")"
	o1_ka_ctrl="$(psql_stack -c "select key_controller from request_secrets where request_id='$o1_id' and name='$key_a'")"
	[ "$o1_x" = yes ] && [ "$o1_y" = no ] && [ "$o1_x_names" = "$key_a" ] && [ "$o1_kb_res" = granted ] && [ "$o1_ka_ctrl" = person ] || o1_ok=1
	# Owner X approves Key A on the page -> finalizes aggregate grant!
	sign_in "$owner_x" b3-o1 || o1_ok=1
	page_of "$o1_rec"
	[ "$PAGE_FORM" = yes ] && [ "$(post_key_decision "$o1_rec" approve)" = 303 ] || o1_ok=1
	[ "$(request_state "$o1_id")" = granted ] || o1_ok=1
	local g_tmp
	g_tmp="$(request_grant "$o1_id")"
	[ -n "$g_tmp" ] && agent-secrets revoke "$g_tmp" >/dev/null 2>&1 || true
	cancel_pending
	observe "b3 orientation 1 (A undecided, B granted): X=$o1_x($o1_x_names) Y=$o1_y B=$o1_kb_res final=$(request_state "$o1_id")"

	# 2. Partial handover Orientation 2: Key A granted (owner X); Key B fails (503) -> undecided (owner Y).
	model_answers "$(jq -nc --arg ka "$key_a" --arg kb "$key_b" '{
		per_key: {
			($ka): {verdict: "grant", purpose: "ordinary", reason: "owner x key ok"},
			($kb): {status: 503}
		}
	}')"
	ask 10m "b3 orientation 2: A grants B fails" "$key_a" "$key_b"
	local o2_id="$ASK_ID" o2_rec="$ASK_RECORD"
	local o2_waited=0 o2_y=no
	while [ "$o2_waited" -lt 25 ]; do
		o2_y="$(listed_for "$owner_y" "$o2_rec")"
		[ "$o2_y" = yes ] && break
		sleep 1
		o2_waited=$((o2_waited + 1))
	done
	local o2_x o2_y_names o2_ka_res o2_kb_ctrl o2_ok=0
	o2_x="$(listed_for "$owner_x" "$o2_rec")"
	o2_y_names="$(listed_names_for "$owner_y" "$o2_rec")"
	o2_ka_res="$(psql_stack -c "select key_result from request_secrets where request_id='$o2_id' and name='$key_a'")"
	o2_kb_ctrl="$(psql_stack -c "select key_controller from request_secrets where request_id='$o2_id' and name='$key_b'")"
	[ "$o2_x" = no ] && [ "$o2_y" = yes ] && [ "$o2_y_names" = "$key_b" ] && [ "$o2_ka_res" = granted ] && [ "$o2_kb_ctrl" = person ] || o2_ok=1
	cancel_pending
	observe "b3 orientation 2 (A granted, B undecided): X=$o2_x Y=$o2_y($o2_y_names) A=$o2_ka_res"
	assert "$([ "$o1_ok" = 0 ] && [ "$o2_ok" = 0 ] && echo 0 || echo 1)" \
		"both two-owner partial-handover orientations list only the undecided key's owner and preserve the granted key" \
		"o1: X=$o1_x Y=$o1_y; o2: X=$o2_x Y=$o2_y"

	# 3. Denied parent with another unresolved person-controlled key: X denies A -> Y does NOT see the denied request!
	model_answers '{"status":503}'
	ask 10m "b3 denied parent hides from Y" "$key_a" "$key_b"
	local dp_id="$ASK_ID" dp_rec="$ASK_RECORD"
	await_listed "$dp_rec" 25
	local dp_y_before dp_y_after dp_state dp_ok=0
	dp_y_before="$(listed_for "$owner_y" "$dp_rec")"
	sign_in "$owner_x" b3-deny || dp_ok=1
	page_of "$dp_rec"
	[ "$PAGE_FORM" = yes ] && [ "$(post_key_decision "$dp_rec" deny)" = 303 ] || dp_ok=1
	dp_state="$(request_state "$dp_id")"
	dp_y_after="$(listed_for "$owner_y" "$dp_rec")"
	[ "$dp_y_before" = yes ] && [ "$dp_state" = denied ] && [ "$dp_y_after" = no ] || dp_ok=1
	observe "b3 denied parent: Y before=$dp_y_before state=$dp_state Y after=$dp_y_after"
	assert "$dp_ok" "when X denies key A while key B waits on Y, parent ends denied and Y no longer sees it in GET /v1/pending" \
		"Y_before=$dp_y_before state=$dp_state Y_after=$dp_y_after"

	# 3b. A handed-over shared key: the key anyone may approve, asked for by a session whose
	# responsible person is P (owner_x, the session's operator), whose call fails and is handed
	# over. The key's person is P, so GET /v1/pending lists it for P, once, and not for Q
	# (owner_y), who could approve a shared key but is not this session's person.
	create_person_session b3-shared "$owner_x"
	local sh_dir="$PERSON_KEY_DIR"
	model_answers "$(jq -nc --arg k "$AIRLOCK_SHARED_SECRET" '{per_key:{($k):{status:503}}}')"
	AGENT_SECRETS_KEY_DIR="$sh_dir" ask 10m "b3 handed-over shared key" "$AIRLOCK_SHARED_SECRET"
	local sh_id="$ASK_ID" sh_rec="$ASK_RECORD" sh_ok=0 sh_w=0 sh_handed="" sh_notify sh_p sh_p_names sh_q
	while [ -n "$sh_id" ] && [ "$sh_w" -lt 30 ]; do
		sh_handed="$(psql_stack -c "select key_controller||'|'||(handed_over_at is not null)::text from request_secrets where request_id='$sh_id' and name='$AIRLOCK_SHARED_SECRET'")"
		[ "$sh_handed" = "person|true" ] && break
		sleep 1
		sh_w=$((sh_w + 1))
	done
	sh_notify="$(psql_stack -c "select coalesce(key_approver,'')||'|'||coalesce(key_notify,'') from request_secrets where request_id='$sh_id' and name='$AIRLOCK_SHARED_SECRET'")"
	sh_p="$(listed_for "$owner_x" "$sh_rec")"
	sh_p_names="$(listed_names_for "$owner_x" "$sh_rec")"
	sh_q="$(listed_for "$owner_y" "$sh_rec")"
	[ -n "$sh_id" ] && [ "$sh_handed" = "person|true" ] && [ "$sh_p" = yes ] && [ "$sh_p_names" = "$AIRLOCK_SHARED_SECRET" ] && [ "$sh_q" = no ] || sh_ok=1
	observe "b3 handed-over shared key: request=${sh_id:-none} controller|handed=$sh_handed approver|notify=$sh_notify P($owner_x)=$sh_p($sh_p_names) Q($owner_y)=$sh_q"
	assert "$sh_ok" "a handed-over shared key of a session whose responsible person is P is listed in GET /v1/pending for P, once, and not for another person Q" \
		"P=$sh_p($sh_p_names) Q=$sh_q handed=$sh_handed"

	# 4. Invalid output, failed Dispatch read, and unavailable judge.
	local fail_ok=0
	# Invalid output
	model_answers '{"text":"not-json-at-all"}'
	ask 10m "b3 invalid output" "$key_a"
	local inv_id="$ASK_ID" inv_rec="$ASK_RECORD"
	await_listed "$inv_rec" 20
	[ "$AWAIT_LISTED" = yes ] && [ "$(request_state "$inv_id")" = pending ] || fail_ok=1
	cancel_pending
	# Failed Dispatch read (503) on a request citing an issue -> handed over, NOT denied!
	dispatch_answers '{"fail_status":503}'
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"dispatch failed"}'
	ask 10m "work for $AIRLOCK_DISPATCH_OPEN_ISSUE" "$key_a"
	local df_id="$ASK_ID" df_rec="$ASK_RECORD"
	await_listed "$df_rec" 20
	[ "$AWAIT_LISTED" = yes ] && [ "$(request_state "$df_id")" = pending ] || fail_ok=1
	dispatch_answers '{"reset_defaults":true}'
	cancel_pending
	# Unavailable judge (extra broker with no judge config) -> person-routed immediately.
	start_extra_broker b3-no-judge "${NO_JUDGE_ENV[@]}"
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	ask 10m "b3 unavailable judge" "$key_a"
	[ "$(deciding)" = false ] && [ -n "$(page_url)" ] && [ "$(listed "$ASK_RECORD")" = yes ] || fail_ok=1
	cancel_pending
	stop_control_brokers
	observe "b3 invalid output, failed Dispatch read, unavailable judge all handed over without denial"
	assert "$fail_ok" "invalid model output, failed Dispatch read, and unavailable judge each hand over to person without denial" \
		"all three fallback paths verified"

	# 5(i). Original 120s hold & 12h expiry intervals -> hold expiry sweep -> late verdict rejected -> 12h expiry sweep.
	start_extra_broker b3-late
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	model_answers "$(jq -nc --arg ka "$key_a" --arg kb "$key_b" '{
		per_key: {
			($ka): {verdict: "grant", purpose: "ordinary", reason: "A commits before hold expiry"},
			($kb): {verdict: "grant", purpose: "ordinary", reason: "B late verdict", barrier: "b3-late"}
		}
	}')"
	ask 10m "b3 late verdict after handover" "$key_a" "$key_b"
	local rl_id="$ASK_ID" rl_rec="$ASK_RECORD"
	local late_ok=0
	await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b3-late 1 15 || late_ok=1
	# Bounded wait until A is durable granted.
	local w=0 a_ready=no
	while [ "$w" -lt 30 ]; do
		if [ "$(psql_stack -c "select key_result from request_secrets where request_id='$rl_id' and name='$key_a'")" = granted ]; then
			a_ready=yes
			break
		fi
		sleep 0.5
		w=$((w + 1))
	done
	[ "$a_ready" = yes ] || late_ok=1
	# Verify original 120s hold and 12h pending expiry intervals BEFORE moving any disposable deadline.
	local hold_secs exp_secs
	hold_secs="$(psql_stack -c "select round(extract(epoch from (judge_until - created_at)))::int from requests where id='$rl_id'")"
	exp_secs="$(psql_stack -c "select round(extract(epoch from (pending_expires_at - created_at)))::int from requests where id='$rl_id'")"
	[ "$hold_secs" -ge 115 ] && [ "$hold_secs" -le 125 ] && [ "$exp_secs" -ge 43100 ] && [ "$exp_secs" -le 43300 ] || late_ok=1

	# Move disposable judge_until into the past while B is still held at b3-late -> sweeper hands over ONLY B.
	psql_stack -c "update requests set judge_until = now() - interval '2 seconds' where id='$rl_id'" >/dev/null
	local sw_w=0 b_ctrl="" b_ho_audits=0
	while [ "$sw_w" -lt 40 ]; do
		b_ctrl="$(psql_stack -c "select key_controller from request_secrets where request_id='$rl_id' and name='$key_b'")"
		b_ho_audits="$(psql_stack -c "select count(*) from audit where request_id='$rl_id' and kind='request.key-handed-over'")"
		if [ "$b_ctrl" = person ] && [ "$b_ho_audits" -ge 1 ]; then
			break
		fi
		sleep 1
		sw_w=$((sw_w + 1))
	done
	[ "$b_ctrl" = person ] && [ "$b_ho_audits" = 1 ] || late_ok=1

	# Release b3-late and wait on the barrier drain + broker log proving the late verdict ran and was rejected.
	release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b3-late || late_ok=1
	await_barrier_drained "$AIRLOCK_MODEL_BARRIERS_URL" b3-late 15 || late_ok=1
	await_judge_key_logged "$rl_id" "$key_b" 20 "$EXTRA_LOG" || late_ok=1
	local late_rejected late_applied a_res_after b_res_after b_actor_after rl_state_after
	late_rejected="$(judge_key_logged_rejected "$rl_id" "$key_b" "$EXTRA_LOG")"
	late_applied="$(judge_key_logged_applied "$rl_id" "$key_b" "$EXTRA_LOG")"
	a_res_after="$(psql_stack -c "select key_result from request_secrets where request_id='$rl_id' and name='$key_a'")"
	b_res_after="$(psql_stack -c "select key_result from request_secrets where request_id='$rl_id' and name='$key_b'")"
	b_actor_after="$(psql_stack -c "select coalesce(key_actor,'') from request_secrets where request_id='$rl_id' and name='$key_b'")"
	rl_state_after="$(request_state "$rl_id")"
	[ "$late_rejected" = yes ] && [ "$late_applied" = false ] &&
		[ "$a_res_after" = granted ] && [ "$b_res_after" = pending ] && [ -z "$b_actor_after" ] &&
		[ "$rl_state_after" = pending ] || late_ok=1

	# Move disposable pending_expires_at into the past -> sweeper expires the request.
	psql_stack -c "update requests set pending_expires_at = now() - interval '2 seconds' where id='$rl_id'" >/dev/null
	local ex_w=0 ex_state=""
	while [ "$ex_w" -lt 40 ]; do
		ex_state="$(request_state "$rl_id")"
		[ "$ex_state" = expired ] && break
		sleep 1
		ex_w=$((ex_w + 1))
	done
	[ "$ex_state" = expired ] && [ "$(listed_for "$owner_y" "$rl_rec")" = no ] || late_ok=1
	reset_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b3-late || true
	stop_control_brokers
	observe "b3 deadlines/late/expiry: hold=${hold_secs}s expiry=${exp_secs}s b_ctrl=$b_ctrl ho_audits=$b_ho_audits late_rejected=$late_rejected applied=$late_applied late_res=$b_res_after expired=$ex_state"
	assert "$late_ok" "original 120s hold & 12h expiry hold, sweep hands over unresolved key only, late verdict is rejected, and expiry ends the request" \
		"hold=${hold_secs}s exp=${exp_secs}s late_rejected=$late_rejected late_res=$b_res_after expired=$ex_state"

	# 5(ii). Restart while held: hold B's claimed call at a barrier, SIGKILL the broker running it, start it again,
	# verify no second model call for B, byte-identical deadlines, B still judge-controlled and unlisted before deadline,
	# then move disposable judge_until into the past and verify one handover audit row.
	start_extra_broker b3-restart-held-1
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	model_answers "$(jq -nc --arg ka "$key_a" --arg kb "$key_b" '{
		per_key: {
			($ka): {verdict: "grant", purpose: "ordinary", reason: "A commits before broker crash"},
			($kb): {verdict: "grant", purpose: "ordinary", reason: "B held during restart", barrier: "b3-restart-held"}
		}
	}')"
	ask 10m "b3 restart while held" "$key_a" "$key_b"
	local rh_id="$ASK_ID" rh_rec="$ASK_RECORD"
	local rh_ok=0
	await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b3-restart-held 1 15 || rh_ok=1
	local rhw=0 rh_claimed=no
	while [ "$rhw" -lt 30 ]; do
		if [ "$(psql_stack -c "select key_result from request_secrets where request_id='$rh_id' and name='$key_a'")" = granted ] &&
			[ "$(psql_stack -c "select coalesce(model_attempt,'') from request_secrets where request_id='$rh_id' and name='$key_b'")" = claimed ]; then
			rh_claimed=yes
			break
		fi
		sleep 0.5
		rhw=$((rhw + 1))
	done
	[ "$rh_claimed" = yes ] || rh_ok=1
	local rh_b_calls_before rh_deadlines_before rh_ctrl_before
	# Each count of B's calls is a read of the model stand's records that answered; a read that
	# failed is "unread", and the comparisons below require a count before they compare two.
	rh_b_calls_before="$(model_key_calls "$key_b")" || rh_b_calls_before=unread
	rh_deadlines_before="$(psql_stack -c "select coalesce(judge_until::text,'')||'|'||coalesce(pending_expires_at::text,'') from requests where id='$rh_id'")"
	rh_ctrl_before="$(psql_stack -c "select key_controller from request_secrets where request_id='$rh_id' and name='$key_b'")"
	[ "$rh_ctrl_before" = judge ] &&
		[ "$(listed_for "$owner_x" "$rh_rec")" = no ] &&
		[ "$(listed_for "$owner_y" "$rh_rec")" = no ] || rh_ok=1

	# SIGKILL the broker running the held call, wait for the barrier waiter to tear down, then start a replacement broker.
	kill -KILL "$EXTRA_PID" 2>/dev/null || true
	wait "$EXTRA_PID" 2>/dev/null || true
	EXTRA_BROKER_PIDS=()
	await_barrier_drained "$AIRLOCK_MODEL_BARRIERS_URL" b3-restart-held 15 || rh_ok=1
	start_extra_broker b3-restart-held-2
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	curl -fsS "$AGENT_SECRETS_URL/v1/settings" >/dev/null || rh_ok=1
	local rh_b_calls_after rh_deadlines_after rh_ctrl_after rh_a_res_after rh_b_res_after rh_x_after rh_y_after rh_still_held
	rh_b_calls_after="$(model_key_calls "$key_b")" || rh_b_calls_after=unread
	rh_deadlines_after="$(psql_stack -c "select coalesce(judge_until::text,'')||'|'||coalesce(pending_expires_at::text,'') from requests where id='$rh_id'")"
	rh_ctrl_after="$(psql_stack -c "select key_controller from request_secrets where request_id='$rh_id' and name='$key_b'")"
	rh_a_res_after="$(psql_stack -c "select key_result from request_secrets where request_id='$rh_id' and name='$key_a'")"
	rh_b_res_after="$(psql_stack -c "select key_result from request_secrets where request_id='$rh_id' and name='$key_b'")"
	rh_x_after="$(listed_for "$owner_x" "$rh_rec")"
	rh_y_after="$(listed_for "$owner_y" "$rh_rec")"
	rh_still_held="$(psql_stack -c "select (judge_until > clock_timestamp())::text from requests where id='$rh_id'")"
	[[ "$rh_b_calls_before" =~ ^[0-9]+$ ]] && [ "$rh_b_calls_after" = "$rh_b_calls_before" ] &&
		[ -n "$rh_deadlines_before" ] && [ "$rh_deadlines_after" = "$rh_deadlines_before" ] &&
		[ "$rh_still_held" = true ] &&
		[ "$rh_ctrl_after" = judge ] && [ "$rh_a_res_after" = granted ] && [ "$rh_b_res_after" = pending ] &&
		[ "$rh_x_after" = no ] && [ "$rh_y_after" = no ] || rh_ok=1

	# Move only the disposable judge_until into the past -> sweep hands over B once (one handover audit row).
	psql_stack -c "update requests set judge_until = now() - interval '2 seconds' where id='$rh_id'" >/dev/null
	local rh_sw=0 rh_ctrl_ho="" rh_ho_audits=0
	while [ "$rh_sw" -lt 40 ]; do
		rh_ctrl_ho="$(psql_stack -c "select key_controller from request_secrets where request_id='$rh_id' and name='$key_b'")"
		rh_ho_audits="$(psql_stack -c "select count(*) from audit where request_id='$rh_id' and kind='request.key-handed-over'")"
		if [ "$rh_ctrl_ho" = person ] && [ "$rh_ho_audits" -ge 1 ]; then
			break
		fi
		sleep 1
		rh_sw=$((rh_sw + 1))
	done
	local rh_y_ho=no rh_y_w=0
	while [ "$rh_y_w" -lt 15 ]; do
		rh_y_ho="$(listed_for "$owner_y" "$rh_rec")"
		[ "$rh_y_ho" = yes ] && break
		sleep 0.5
		rh_y_w=$((rh_y_w + 1))
	done
	local rh_b_calls_final
	rh_b_calls_final="$(model_key_calls "$key_b")" || rh_b_calls_final=unread
	[ "$rh_ctrl_ho" = person ] && [ "$rh_ho_audits" = 1 ] && [ "$rh_y_ho" = yes ] &&
		[ "$(listed_for "$owner_x" "$rh_rec")" = no ] &&
		[ "$rh_b_calls_final" = "$rh_b_calls_before" ] || rh_ok=1
	reset_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b3-restart-held || true
	cancel_pending
	stop_control_brokers
	observe "b3 restart while held: B calls $rh_b_calls_before->$rh_b_calls_after->$rh_b_calls_final deadlines_same=$([ "$rh_deadlines_before" = "$rh_deadlines_after" ] && echo yes || echo no) ctrl=$rh_ctrl_after->$rh_ctrl_ho listed_before_dl=$rh_x_after/$rh_y_after ho_audits=$rh_ho_audits listed_after_ho=$rh_y_ho"
	assert "$rh_ok" "restarting a broker during a held call makes no second model call, keeps deadlines byte-identical, keeps B judge-controlled and unlisted until deadline, and sweeps handover once" \
		"calls=$rh_b_calls_before/$rh_b_calls_after/$rh_b_calls_final ctrl=$rh_ctrl_after->$rh_ctrl_ho ho_audits=$rh_ho_audits"
	# --- Negative controls ---
	# 1. Hand over every key when one fails -> TestJudgeKeyDecisionsSurvivePartialHandover fails.
	run_control_test_and_assert b3-handover-all internal/cipher/requests/keyed_runtime.go \
		'$n = s/if k\.Controller != "judge" \|\| k\.Result != "pending" \{\n\t\t\tcontinue\n\t\t\}\n\t\tvar at time\.Time\n\t\terr := tx\.QueryRow\(ctx, `update request_secrets set key_controller=\x27person\x27,handed_over_at=clock_timestamp\(\),handover_reason=\$3 where request_id=\$1 and name=\$2 and key_controller=\x27judge\x27 and key_result=\x27pending\x27 and handed_over_at is null returning handed_over_at`/for _, k2 := range s.Keys {\n\t\t\tif k2.Decision != policy.Approval || k2.HandedOverAt != nil { continue }\n\t\t\tvar at2 time.Time\n\t\t\t_ = tx.QueryRow(ctx, `update request_secrets set key_controller=case when key_result=\x27pending\x27 then \x27person\x27 else key_controller end,handed_over_at=clock_timestamp(),handover_reason=$3 where request_id=$1 and name=$2 and handed_over_at is null returning handed_over_at`, s.RequestID, k2.Name, record.Sanitize(reason, record.MaxReasonRunes)).Scan(\&at2)\n\t\t\t_ = audit(ctx, tx, "request.key-handed-over", s.EnrollmentID, s.RequestID, nil, "broker:handover", auditDetail{"key": k2.Name, "reason": reason, "notify": k2.Notify})\n\t\t\tmoved = append(moved, k2)\n\t\t}\n\t\treturn moved, nil\n\t\tvar at time.Time\n\t\terr := tx.QueryRow(ctx, `select now()`/g; die "handOverKeysTx seam != 1\n" unless $n == 1;' \
		internal/cipher/requests '^TestJudgeKeyDecisionsSurvivePartialHandover$' 'partial handover = |handover changed a completed key' \
		"negative control (b3): handing over every key when one fails breaks TestJudgeKeyDecisionsSurvivePartialHandover"

	# 2. Accept a verdict after handover. The copy takes the late verdict where the head refuses it
	#    ErrTerminal, and the migration's request_secrets_scoped_actor constraint, which holds a
	#    judge's actor to a judge-controlled key, then refuses the write the late verdict makes: one
	#    line is that constraint's, TestALateVerdictAfterHandoverIsRejected failing on its
	#    violation. The other is the rule's: a copy that also takes the constraint out of 0060 lands
	#    the late verdict, and the test fails on its own assertion, the late call answering no error.
	local late_seams='$n1 = s/k, err := pendingKey\(s, claim\.Name, "judge"\)/k, err := pendingKey(s, claim.Name, "judge"); if errors.Is(err, ErrTerminal) { k, err = pendingKey(s, claim.Name, "person") }/g;
		 $n2 = s/and key_controller=\x27judge\x27 and judge_verdict is null/and judge_verdict is null/g;
		 die "late-verdict seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;'
	run_control_test_and_assert b3-late-verdict internal/cipher/requests/keyed_runtime.go "$late_seams" \
		internal/cipher/requests '^TestALateVerdictAfterHandoverIsRejected$' 'judge_key_decisions_test\.go:[0-9]+: late verdict = .*violates check constraint .request_secrets_scoped_actor.' \
		"negative control (b3): accepting a verdict after handover is refused by the migration's request_secrets_scoped_actor constraint, failing TestALateVerdictAfterHandoverIsRejected"
	use_control_tree b3-late-verdict-unconstrained
	local lv_ctrl="$CONTROL_TREE" lv_ok=0 lv_rc=0 lv_log="$WORK_DIR/ctrl-b3-late-verdict-unconstrained.log"
	local lv_sentence="negative control (b3): with the request_secrets_scoped_actor constraint also out of the copy, accepting a verdict after handover fails TestALateVerdictAfterHandoverIsRejected on its own assertion, the late call answering no error"
	copy_envoy_tree "$lv_ctrl"
	{ mutate_file "$lv_ctrl/internal/cipher/requests/keyed_runtime.go" "$late_seams" &&
		mutate_file "$lv_ctrl/internal/cipher/store/migrations/0060_judge_key_records.up.sql" \
			'$n = s/  add constraint request_secrets_scoped_actor check \(\n.*?\)\),\n//sg; die "0060 scoped-actor constraint != 1 ($n)\n" unless $n == 1;'; } \
		2>"$WORK_DIR/ctrl-b3-late-verdict-mutate.err" || lv_ok=1
	if [ "$lv_ok" != 0 ]; then
		control "UNKNOWN (b3-late-verdict-unconstrained): the seams did not match: $(tr '\n' ' ' <"$WORK_DIR/ctrl-b3-late-verdict-mutate.err")"
		fail "$lv_sentence — UNKNOWN, the seams did not match"
	else
		run_named_go_test "$lv_ctrl" internal/cipher/requests '^TestALateVerdictAfterHandoverIsRejected$' "$lv_log" || lv_rc=$?
		control "b3-late-verdict-unconstrained (TestALateVerdictAfterHandoverIsRejected): exit=$lv_rc — $(go_test_summary "$lv_log")"
		assert "$(go_test_failed_assertion "$lv_rc" "$lv_log" 'judge_key_decisions_test\.go:[0-9]+: late verdict = <nil>$' && ! grep -q 'violates check constraint' "$lv_log" && echo 0 || echo 1)" \
			"$lv_sentence" "exit=$lv_rc"
	fi

	# 3. List a request only by the record's one approver -> undecided key's person sees nothing in GET /v1/pending.
	use_control_tree b3-record-approver-only
	local l1_ctrl="$CONTROL_TREE" l1_ok=0
	copy_envoy_tree "$l1_ctrl"
	mutate_file "$l1_ctrl/internal/cipher/requests/machine_read.go" \
		'$n = s/where r\.decision_mode=\x27per-key\x27 and k\.key_result=\x27pending\x27/where false and r.decision_mode=\x27per-key\x27 and k.key_result=\x27pending\x27/g; die "pendingListFrom per-key seam != 1\n" unless $n == 1;' || l1_ok=1
	if [ "$l1_ok" = 0 ] && start_control_broker b3-approver-only "$l1_ctrl"; then
		model_answers "$(jq -nc --arg ka "$key_a" --arg kb "$key_b" '{per_key:{($ka):{verdict:"grant",purpose:"ordinary",reason:"ok"},($kb):{status:503}}}')"
		ask 10m "b3 record-approver-only control" "$key_a" "$key_b"
		local c1_id="$ASK_ID" c1_rec="$ASK_RECORD"
		local c1_w=0 c1_ready=no
		while [ "$c1_w" -lt 30 ]; do
			if [ "$(psql_stack -c "select key_result from request_secrets where request_id='$c1_id' and name='$key_a'")" = granted ] &&
				[ "$(psql_stack -c "select key_controller||'|'||(handed_over_at is not null)::text from request_secrets where request_id='$c1_id' and name='$key_b'")" = "person|true" ]; then
				c1_ready=yes
				break
			fi
			sleep 0.5
			c1_w=$((c1_w + 1))
		done
		local c1_y=""
		if [ "$c1_ready" = yes ]; then
			c1_y="$(listed_for "$owner_y" "$c1_rec")"
		fi
		cancel_pending
		stop_control_brokers
		control "b3 record-approver-only control (Y undecided): handover_ready=$c1_ready GET /v1/pending?approver=$owner_y listed=$c1_y"
		assert "$([ "$c1_ready" = yes ] && [ "$c1_y" = no ] && echo 0 || echo 1)" \
			"negative control (b3): listing only by record approver hides the undecided key from its owner" "ready=$c1_ready Y_listed=$c1_y"
	else
		fail "negative control (b3): record-approver-only control could not run — UNKNOWN"
	fi

	# 4. Drop only the list's check of parent state while keeping key-row conditions intact -> Y sees denied request!
	use_control_tree b3-no-parent-state
	local l2_ctrl="$CONTROL_TREE" l2_ok=0
	copy_envoy_tree "$l2_ctrl"
	mutate_file "$l2_ctrl/internal/cipher/requests/machine_read.go" \
		'$n1 = s/\ts\.state, ` \+ recordDeadlineSQL/\tcoalesce(s.state, \x27pending\x27), ` + recordDeadlineSQL/g;
		 $n2 = s/cr\.kind=\x27agent_secret\x27 and req\.state=\x27pending\x27 and/cr.kind=\x27agent_secret\x27 and/g;
		 die "machine_read parent-state seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' &&
		mutate_file "$l2_ctrl/internal/cipher/requests/key_views.go" \
			'$n = s/if s\.State != "pending" && !\(p\.State == "expired" && \(s\.State == "expired" \|\| s\.State == "cancelled"\)\) \{/if false \&\& s.State != "pending" \&\& !(p.State == "expired" \&\& (s.State == "expired" || s.State == "cancelled")) {/g;
			 die "scopedPendingSummary parent-state seam != 1\n" unless $n == 1;' &&
		mutate_file "$l2_ctrl/internal/cipher/requests/keyed_runtime.go" \
			'$n = s/return i >= 0 && s\.State == "pending" && !s\.Expired && s\.Keys\[i\]\.Result == "pending"/return i >= 0 \&\& !s.Expired \&\& s.Keys[i].Result == "pending"/g;
			 die "PersonControls parent-state seam != 1\n" unless $n == 1;' || l2_ok=1
	if [ "$l2_ok" = 0 ] && start_control_broker b3-no-parent-state "$l2_ctrl"; then
		local c2_y
		c2_y="$(listed_for "$owner_y" "$dp_rec")"
		stop_control_brokers
		control "b3 dropped parent-state control on denied parent $dp_rec: GET /v1/pending?approver=$owner_y listed=$c2_y"
		assert "$([ "$c2_y" = yes ] && echo 0 || echo 1)" \
			"negative control (b3): dropping parent state check while keeping key-row condition exposes denied request to Y" "Y_listed=$c2_y"
	else
		fail "negative control (b3): dropped-parent-state control could not run — UNKNOWN"
	fi

	# 5. List a handed-over shared key for every person: the control takes out scopedPendingSummary's
	# key_notify condition, which lists such a key for its responsible person alone (and for
	# another reader only where that person may not see it), so Q sees the request of 3b.
	use_control_tree b3-shared-for-all
	local l3_ctrl="$CONTROL_TREE" l3_ok=0
	copy_envoy_tree "$l3_ctrl"
	mutate_file "$l3_ctrl/internal/cipher/requests/key_views.go" \
		'$n = s/if k\.Notify != "" && k\.Notify != record\.CanonicalLogin\(login\) \{/if false \&\& k.Notify != "" \&\& k.Notify != record.CanonicalLogin(login) {/g; die "scopedPendingSummary key_notify seam != 1\n" unless $n == 1;' \
		2>"$WORK_DIR/ctrl-b3-shared-mutate.err" || l3_ok=1
	if [ "$l3_ok" != 0 ]; then
		control "UNKNOWN (b3-shared-for-all): the key_notify seam did not match: $(tr '\n' ' ' <"$WORK_DIR/ctrl-b3-shared-mutate.err")"
		fail "negative control (b3): listing a handed-over shared key for every person lets Q see it — UNKNOWN, the seam did not match"
	elif [ -z "$sh_rec" ] || [ "$sh_ok" != 0 ]; then
		control "UNKNOWN (b3-shared-for-all): case 3b left no handed-over shared key listed for P alone to read"
		fail "negative control (b3): listing a handed-over shared key for every person lets Q see it — UNKNOWN, case 3b did not hold"
	elif start_control_broker b3-shared-for-all "$l3_ctrl"; then
		local c3_p c3_q
		c3_p="$(listed_for "$owner_x" "$sh_rec")"
		c3_q="$(listed_for "$owner_y" "$sh_rec")"
		stop_control_brokers
		control "b3 shared-for-all control on the handed-over shared key $sh_rec: GET /v1/pending P($owner_x)=$c3_p Q($owner_y)=$c3_q"
		assert "$([ "$c3_p" = yes ] && [ "$c3_q" = yes ] && echo 0 || echo 1)" \
			"negative control (b3): listing a handed-over shared key for every person lets Q see it, so the check's 'not for Q' would fail" "P=$c3_p Q=$c3_q"
	else
		fail "negative control (b3): shared-for-all control broker failed to build"
	fi
	# If --keep-stack is set, retain one live two-owner partial-handover request and print its approval URL for visual inspection!
	if [ "$KEEP_STACK" = true ]; then
		local key_a2="$AIRLOCK_SECOND_JUDGED_SECRET"
		model_answers "$(jq -nc --arg ka "$key_a" --arg ka2 "$key_a2" --arg kb "$key_b" '{
			per_key: {
				($ka):  {status: 503},
				($ka2): {verdict: "grant", purpose: "ordinary", reason: "retained granted key"},
				($kb):  {status: 503}
			}
		}')"
		ask 10m "b3 retained two-owner partial handover for visual inspection" "$key_a" "$key_a2" "$key_b"
		local keep_rec="$ASK_RECORD"
		await_listed "$keep_rec" 25
		local keep_url="$AGENT_SECRETS_URL/approve/$keep_rec"
		observe "retained two-owner partial-handover approval URL: $keep_url (owner1=$owner_x sees $key_a actionable while $key_a2 is granted; owner2=$owner_y sees $key_b actionable)"
		echo "b3 --keep-stack approval URL: $keep_url" >&2
		echo "b3 --keep-stack owners: $owner_x (owns $key_a pending, $key_a2 granted) and $owner_y (owns $key_b pending)" >&2
	fi

	stop_stack
}

###############################################################################################
# b4: last-key commit barrier race, handover/person races, chain checks, the final grant check's
# retry, and their controls
###############################################################################################

# b4_install_commit_barrier installs the disposable deferred constraint trigger on
# request_secrets that takes pg_advisory_xact_lock(7994101) at COMMIT of granted key writes.
b4_install_commit_barrier() {
	psql_stack -c "
		drop trigger if exists b4_key_commit_barrier on request_secrets;
		drop function if exists b4_key_commit_barrier();
		create function b4_key_commit_barrier() returns trigger language plpgsql as \$\$
		begin
			perform pg_advisory_xact_lock(7994101);
			return new;
		end
		\$\$;
		create constraint trigger b4_key_commit_barrier
			after update on request_secrets deferrable initially deferred
			for each row when (new.key_result = 'granted' and old.key_result = 'pending')
			execute function b4_key_commit_barrier();
	" >/dev/null
}

b4_remove_commit_barrier() {
	psql_stack -c "
		drop trigger if exists b4_key_commit_barrier on request_secrets;
		drop function if exists b4_key_commit_barrier();
	" >/dev/null
}

# b4_hold_advisory_lock starts a background psql session holding pg_advisory_lock(7994101)
# until b4_release_advisory_lock writes to its control FIFO.
b4_hold_advisory_lock() {
	B4_LOCK_FIFO="$WORK_DIR/b4-lock-$$.fifo"
	B4_LOCK_READY="$WORK_DIR/b4-lock-$$.ready"
	rm -f "$B4_LOCK_FIFO" "$B4_LOCK_READY"
	mkfifo "$B4_LOCK_FIFO"
	(
		pg_url_run "$STACK_DB_URL" psql -Atq -v ON_ERROR_STOP=1 <"$B4_LOCK_FIFO" >"$B4_LOCK_READY" 2>/dev/null
	) &
	B4_LOCK_PID=$!
	exec 9>"$B4_LOCK_FIFO"
	printf 'select pg_advisory_lock(7994101), pg_backend_pid();\n' >&9
	local w=0
	while [ "$w" -lt 50 ]; do
		if grep -qE '^[|0-9]+$' "$B4_LOCK_READY" 2>/dev/null && [ -s "$B4_LOCK_READY" ]; then
			B4_HOLDER_PID="$(cut -d'|' -f2 "$B4_LOCK_READY" | head -n1)"
			return 0
		fi
		sleep 0.1
		w=$((w + 1))
	done
	return 1
}

# b4_release_advisory_lock has the holder session unlock and quit, and fails when the unlock could
# not be written to it or the session did not end cleanly.
b4_release_advisory_lock() {
	local rc=0
	if [ -n "${B4_LOCK_PID:-}" ]; then
		printf 'select pg_advisory_unlock(7994101);\n\\q\n' >&9 || rc=1
		exec 9>&-
		wait "$B4_LOCK_PID" || rc=1
		B4_LOCK_PID=""
	fi
	rm -f "${B4_LOCK_FIFO:-}" "${B4_LOCK_READY:-}"
	return "$rc"
}

# b4_pause_stack_brokers stops the stack's own brokers (SIGSTOP) while a case runs on a broker of
# its own, and b4_resume_stack_brokers lets them go on. Every broker sweeps the one database, and
# the stack's brokers would run the final grant check of an all-granted request under their own
# settings - no Directory, no control's change - and decide what the case or control is about.
# judge-check.sh's cleanup lets them go on too, on every exit.
b4_pause_stack_brokers() { kill -STOP "${BROKER_PIDS[@]}"; }
b4_resume_stack_brokers() { kill -CONT "${BROKER_PIDS[@]}"; }

# b4_end_hold ends the judge's hold on one request, in one statement, and fails unless that
# statement moved the request's row: an update that matches no row exits 0. It names the request
# alone, not its state: the judge's result may land first, and that is one of the race's outcomes.
b4_end_hold() { # <request id>
	local moved
	moved="$(psql_stack -c "with moved as (update requests set judge_until = now() - interval '1 second' where id='$1' returning 1) select count(*) from moved")" || return 1
	[ "$moved" = 1 ]
}

# b4_race_handover ends the judge's hold on <request id> and releases <barrier> at once, so that
# the sweep's handover and the judge's held result race across brokers. It waits for the two
# processes alone (a bare wait would also wait for the stack itself), and for each on its own: a
# wait on both answers the second's status alone, and a hold that did not end would leave the
# judge's grant to win a race that never ran. Each one that failed is a step's FAIL line, naming
# it, and fails the race.
b4_race_handover() { # <request id> <barrier>
	local move_pid release_pid ok=0
	b4_end_hold "$1" &
	move_pid=$!
	release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" "$2" >/dev/null &
	release_pid=$!
	step "b4: end the judge's hold on $1" wait "$move_pid" || ok=1
	step "b4: release barrier $2" wait "$release_pid" || ok=1
	return "$ok"
}

# b4_signed_form is a decision form naming one record, signed as the approval page signs the forms
# it prints (approval.pageMAC, "approve-page/v2"): the HMAC-SHA256, keyed by the session secret
# the signed-in person's own cookie carries, of the form's expiry and its one record=digest line,
# as the urlencoded token fields post_decision takes.
#
# The case signs the form itself because the page prints no form for a record the judge holds, so
# no form the page printed can name it; and the page's key is the person's own session's secret,
# which that person's browser holds, so the person's browser can make this same form. The form
# passes the page's form checks (PAGE_TOKEN_INVALID, RECORD_NOT_PRINTED) and reaches the server's
# judge-hold check behind them (requests.ErrJudgeHolds). A line read from it proves that server
# check refuses the decision, not that the page offers none: page_of's "no form" reading is that.
# Its digest is one the page never showed, since it showed none for that record; a held request
# is refused before any scope is read. The secret reaches perl in its environment, and no line
# prints it.
b4_signed_form() { # <record id>
	local secret="${SIGNED_IN_COOKIE#*=}" expires digest token
	[ -n "$secret" ] || return 1
	expires="$(($(date +%s) + 600))"
	digest="$(printf 'b4: a scope the page never showed' | sha256sum | cut -d' ' -f1)"
	token="$(PAGE_SECRET="$secret" PAGE_MESSAGE="$(printf 'approve-page/v2\n%s\n%s=%s' "$expires" "$1" "$digest")" \
		perl -MDigest::SHA=hmac_sha256_hex -MMIME::Base64=decode_base64 -e '
			(my $s = $ENV{PAGE_SECRET}) =~ tr{-_}{+/};
			$s .= "=" x ((4 - length($s) % 4) % 4);
			print hmac_sha256_hex($ENV{PAGE_MESSAGE}, decode_base64($s));')" || return 1
	[[ "$token" =~ ^[0-9a-f]{64}$ ]] || return 1
	printf 'printed=%s&token=%s&expires=%s&scope_digest=%s=%s' "$1" "$token" "$expires" "$1" "$digest"
}

# b4_page_hold_refusals counts the approval page's decision lines, across the stack's broker logs,
# that left <record id> undecided because the judge holds it, and answers "unread" where the logs
# could not be read.
b4_page_hold_refusals() { # <record id>
	jq -Rn --arg r "$1" '[inputs | fromjson? | select(.message == "approval page decision" and .record == $r and
		.outcome == "refused: the model judge is deciding this request")] | length' "${BROKER_LOGS[@]}" 2>/dev/null || echo unread
}

# b4_lock_graph reads, once, the lock graph of two racing last-key completions behind the commit
# barrier: B4_C_WAITER, a session the advisory lock's holder (B4_HOLDER_PID) blocks, and
# B4_P_WAITER, a session that waits on B4_C_WAITER and that the holder does not block itself. It
# answers 0 when it found both. pg_blocking_pids also names the sessions ahead of a waiter in one
# lock's queue, so a second completion queued on the barrier's own advisory lock is blocked by the
# holder and by the first; only a session the holder does not block waits on another lock - the
# parent row lock the first completion holds.
b4_lock_graph() {
	B4_C_WAITER="" B4_P_WAITER=""
	[ -n "${B4_HOLDER_PID:-}" ] || return 1
	B4_C_WAITER="$(psql_stack -c "select pid from pg_stat_activity where datname='$STACK_DB_NAME' and $B4_HOLDER_PID = any(pg_blocking_pids(pid)) limit 1")"
	[ -n "$B4_C_WAITER" ] || return 1
	B4_P_WAITER="$(psql_stack -c "select pid from pg_stat_activity where datname='$STACK_DB_NAME' and $B4_C_WAITER = any(pg_blocking_pids(pid)) and not ($B4_HOLDER_PID = any(pg_blocking_pids(pid))) limit 1")"
	[ -n "$B4_P_WAITER" ]
}

# b4_final_grant_case drives the final grant check of an all-granted request into a stale group
# read, on the broker the fronts point at: a request of the group key, whose requesters are a
# Directory group, and AIRLOCK_JUDGED_SECRET, from the person session of key dir. The group key is
# granted while the group is fresh; the other key's model call is held at a barrier while the
# Directory clock moves past the group's staleness bound; then that call grants, every key is
# granted, and the final check reads the group stale. It answers B4_FG_ID, B4_FG_KEYS (each key's
# result once the last one landed), B4_FG_HELD (the request's state and grant count a stretch of
# sweeps later, while the read is still stale), B4_FG_AFTER (the same once the read is fresh
# again and the sweep had its bound) and B4_FG_EVENTS, and fails when one of its steps did not
# happen.
b4_final_grant_case() { # <ttl> <barrier> <clock file> <key dir> <group key> <fresh bound seconds>
	local ttl="$1" barrier="$2" clock="$3" dir="$4" key="$5" bound="$6" ok=0 w=0 rec
	B4_FG_ID="" B4_FG_KEYS="" B4_FG_HELD="" B4_FG_AFTER="" B4_FG_EVENTS=""
	printf '0s\n' >"$clock"
	model_answers "$(jq -nc --arg g "$key" --arg j "$AIRLOCK_JUDGED_SECRET" --arg b "$barrier" '{per_key:{
		($g):{verdict:"grant",purpose:"ordinary",reason:"b4 group key"},
		($j):{verdict:"grant",purpose:"ordinary",reason:"b4 last key",barrier:$b}}}')"
	AGENT_SECRETS_KEY_DIR="$dir" ask "$ttl" "b4 final grant check on a stale group read" "$key" "$AIRLOCK_JUDGED_SECRET"
	B4_FG_ID="$ASK_ID"
	rec="$ASK_RECORD"
	[ -n "$B4_FG_ID" ] || ok=1
	step "b4: hold the last key's model call at barrier $barrier" await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" "$barrier" 1 15 || ok=1
	while [ -n "$B4_FG_ID" ] && [ "$w" -lt 40 ]; do
		[ "$(psql_stack -c "select key_result from request_secrets where request_id='$B4_FG_ID' and name='$key'")" = granted ] && break
		sleep 0.5
		w=$((w + 1))
	done
	printf '3h\n' >"$clock"
	step "b4: release barrier $barrier" release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" "$barrier" || ok=1
	w=0
	while [ -n "$B4_FG_ID" ] && [ "$w" -lt 60 ]; do
		[ "$(psql_stack -c "select key_result from request_secrets where request_id='$B4_FG_ID' and name='$AIRLOCK_JUDGED_SECRET'")" = granted ] && break
		sleep 0.5
		w=$((w + 1))
	done
	B4_FG_KEYS="$(psql_stack -c "select string_agg(name||'='||coalesce(key_result,''),',' order by name collate \"C\") from request_secrets where request_id='$B4_FG_ID'")"
	# Three sweeps (BROKER_SWEEP_SECONDS is 5) while the read is still stale.
	sleep 15
	B4_FG_HELD="$(psql_stack -c "select state||'/'||(select count(*) from grants where request_id=r.id) from requests r where id='$B4_FG_ID'")"
	printf '0s\n' >"$clock"
	w=0
	while [ -n "$B4_FG_ID" ] && [ "$w" -lt "$bound" ]; do
		[ "$(psql_stack -c "select state from requests where id='$B4_FG_ID'")" != pending ] && break
		sleep 1
		w=$((w + 1))
	done
	B4_FG_AFTER="$(psql_stack -c "select state||'/'||(select count(*) from grants where request_id=r.id) from requests r where id='$B4_FG_ID'")"
	B4_FG_EVENTS="$(psql_stack -c "select count(*) from credential_request_events where record_id='$rec' and event in ('approved','denied','cancelled','expired')")"
	step "b4: reset barrier $barrier" reset_barrier "$AIRLOCK_MODEL_BARRIERS_URL" "$barrier"
	return "$ok"
}

check_b4() {
	expect "racing two last-key completions behind a deterministic database commit barrier serializes on the parent lock and creates exactly one grant and one terminal event"
	expect "handover vs judge result race and person decision vs judge result race each settle with a single consistent grant/outcome, and release verifies each key's own actor"
	expect "an all-granted request whose final grant check fails on a stale group read stays pending, and the broker's sweep grants it once the read is fresh, with one grant and one terminal event"
	expect "TestJudgeKeyAggregateChain and TestJudgeKeyDecisionRaces pass without skips"
	expect "removing only the parent row lock (and the two retries of the final grant, finish()'s and the sweep's, that would mask it) causes both completions to reach the commit barrier and leave zero grants in both TestJudgeKeyDecisionRaces and the real-process race, whose lock graph then finds no completion waiting on the other's parent lock"
	expect "removing parent-terminal-state fences lets a late judge result mutate the key row after requester cancel and after sibling final deny in both TestJudgeKeyDecisionRaces and the real-process race"
	expect "letting one decided_by stand for every key in the chain fails TestJudgeKeyAggregateChain"
	expect "taking the sweep's retry of the final grant check out leaves the all-granted request pending after the read is fresh"

	start_stack
	stack_facts

	# 1. Supporting Verification-named tests (zero skips).
	local t1_rc=0 t2_rc=0
	run_named_go_test "$ENVOY_DIR" internal/cipher/requests '^TestJudgeKeyAggregateChain$' "$WORK_DIR/b4-chain-test.log" || t1_rc=$?
	run_named_go_test "$ENVOY_DIR" internal/cipher/requests '^TestJudgeKeyDecisionRaces$' "$WORK_DIR/b4-races-test.log" || t2_rc=$?
	observe "b4 TestJudgeKeyAggregateChain exit=$t1_rc; TestJudgeKeyDecisionRaces exit=$t2_rc"
	assert "$(go_test_passed "$t1_rc" "$WORK_DIR/b4-chain-test.log" && go_test_passed "$t2_rc" "$WORK_DIR/b4-races-test.log" && echo 0 || echo 1)" \
		"TestJudgeKeyAggregateChain and TestJudgeKeyDecisionRaces pass without skips" \
		"chain_rc=$t1_rc races_rc=$t2_rc"

	# 2. Real-process two-last-key completion race with deterministic commit barrier.
	local lk_ok=0
	step "b4: install the commit barrier" b4_install_commit_barrier || lk_ok=1
	step "b4: hold the advisory lock the commit barrier waits on" b4_hold_advisory_lock || lk_ok=1
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"b4 last-key race","barrier":"b4-lk"}'
	ask 10m "b4 two last-key race" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET"
	local lk_id="$ASK_ID" lk_rec="$ASK_RECORD"
	step "b4: hold both model calls at barrier b4-lk" await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-lk 2 15 || lk_ok=1
	step "b4: release barrier b4-lk" release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-lk || lk_ok=1
	# Observe lock graph: one completion waiting on our advisory lock holder, the other waiting on that first completion's parent lock.
	local lk_w=0 lk_graph_ok=1
	B4_C_WAITER="" B4_P_WAITER=""
	while [ -n "${B4_HOLDER_PID:-}" ] && [ "$lk_w" -lt 75 ]; do
		if b4_lock_graph; then
			lk_graph_ok=0
			break
		fi
		sleep 0.2
		lk_w=$((lk_w + 1))
	done
	step "b4: release the advisory lock" b4_release_advisory_lock || lk_ok=1
	await_granted "$lk_id" 30
	step "b4: remove the commit barrier" b4_remove_commit_barrier || lk_ok=1
	local lk_counts
	lk_counts="$(psql_stack -c "select (select count(*) from grants where request_id='$lk_id')||'/'||(select count(*) from credential_request_events where record_id='$lk_rec' and event in ('approved','denied','cancelled','expired'))")"
	observe "b4 last-key race (parent lock intact): commit_waiter=$B4_C_WAITER parent_waiter=$B4_P_WAITER state=$AWAIT_STATE grants/events=$lk_counts"
	assert "$([ "$lk_ok" = 0 ] && [ "$lk_graph_ok" = 0 ] && [ "$AWAIT_STATE" = granted ] && [ "$lk_counts" = "1/1" ] && echo 0 || echo 1)" \
		"two racing last-key completions serialize on parent lock and create exactly one grant and one terminal event" \
		"graph_ok=$lk_graph_ok state=$AWAIT_STATE counts=$lk_counts"
	local g_tmp
	g_tmp="$(request_grant "$lk_id")"
	if [ -n "$g_tmp" ]; then step "b4: revoke the last-key race's grant" agent-secrets revoke "$g_tmp" >/dev/null 2>&1; fi

	# 3. Real-process handover vs judge result race.
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"b4 handover race","barrier":"b4-ho"}'
	ask 10m "b4 handover vs result" "$AIRLOCK_JUDGED_SECRET"
	local ho_id="$ASK_ID" ho_rec="$ASK_RECORD"
	local ho_ok=0
	step "b4: hold the model call at barrier b4-ho" await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-ho 1 15 || ho_ok=1
	# Expire hold right as we release the model barrier so sweeper handover and judge result race across brokers.
	b4_race_handover "$ho_id" b4-ho || ho_ok=1
	await_barrier_drained "$AIRLOCK_MODEL_BARRIERS_URL" b4-ho 15 || ho_ok=1
	await_judge_key_logged "$ho_id" "$AIRLOCK_JUDGED_SECRET" 25 "${BROKER_LOGS[@]}" || ho_ok=1
	local ho_w=0 ho_settled=no ho_state="" ho_ctrl="" ho_res="" ho_handed=""
	while [ "$ho_w" -lt 60 ]; do
		ho_state="$(psql_stack -c "select state from requests where id='$ho_id'")"
		ho_ctrl="$(psql_stack -c "select key_controller from request_secrets where request_id='$ho_id' and name='$AIRLOCK_JUDGED_SECRET'")"
		ho_res="$(psql_stack -c "select key_result from request_secrets where request_id='$ho_id' and name='$AIRLOCK_JUDGED_SECRET'")"
		ho_handed="$(psql_stack -c "select (handed_over_at is not null)::text from request_secrets where request_id='$ho_id' and name='$AIRLOCK_JUDGED_SECRET'")"
		if { [ "$ho_state" = granted ] && [ "$ho_res" = granted ]; } || { [ "$ho_ctrl" = person ] && [ "$ho_handed" = true ]; }; then
			ho_settled=yes
			break
		fi
		sleep 0.5
		ho_w=$((ho_w + 1))
	done
	[ "$ho_settled" = yes ] || ho_ok=1
	local ho_actor ho_grants ho_events ho_handovers ho_applied
	ho_actor="$(psql_stack -c "select coalesce(key_actor,'') from request_secrets where request_id='$ho_id' and name='$AIRLOCK_JUDGED_SECRET'")"
	ho_grants="$(psql_stack -c "select count(*) from grants where request_id='$ho_id'")"
	ho_events="$(psql_stack -c "select count(*) from credential_request_events where record_id='$ho_rec' and event in ('approved','denied','cancelled','expired')")"
	ho_handovers="$(psql_stack -c "select count(*) from audit where request_id='$ho_id' and kind='request.key-handed-over'")"
	ho_applied="$(judge_key_logged_applied "$ho_id" "$AIRLOCK_JUDGED_SECRET" "${BROKER_LOGS[@]}")"
	# Never both handed over to person and granted by the judge.
	if { [ "$ho_handed" = true ] || [ "$ho_ctrl" = person ]; } && [ "$ho_res" = granted ]; then
		ho_ok=1
	fi
	# Exactly one consistent winner with 1 or 0 terminal events respectively.
	{ [ "$ho_state" = granted ] && [ "$ho_ctrl" = judge ] && [ "$ho_res" = granted ] &&
		[ "$ho_actor" = "$JUDGE_ACTOR" ] && [ "$ho_handed" = false ] &&
		[ "$ho_grants" = 1 ] && [ "$ho_events" = 1 ] && [ "$ho_handovers" = 0 ]; } ||
		{ [ "$ho_state" = pending ] && [ "$ho_ctrl" = person ] && [ "$ho_res" = pending ] &&
			[ -z "$ho_actor" ] && [ "$ho_handed" = true ] &&
			[ "$ho_grants" = 0 ] && [ "$ho_events" = 0 ] && [ "$ho_handovers" = 1 ] &&
			[ "$ho_applied" = false ]; } || ho_ok=1
	step "b4: reset barrier b4-ho" reset_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-ho
	g_tmp="$(request_grant "$ho_id")"
	if [ -n "$g_tmp" ]; then step "b4: revoke the handover race's grant" agent-secrets revoke "$g_tmp" >/dev/null 2>&1; fi
	cancel_pending
	observe "b4 handover vs judge race: settled=$ho_settled state=$ho_state controller=$ho_ctrl result=$ho_res handed=$ho_handed grants=$ho_grants events=$ho_events handovers=$ho_handovers applied=$ho_applied"
	assert "$ho_ok" "handover vs judge result race yields a single consistent winner with zero or one terminal event and never both handover and judge grant" \
		"state=$ho_state ctrl=$ho_ctrl res=$ho_res handed=$ho_handed grants=$ho_grants events=$ho_events"

	# 4. Real-process person decision vs judge result race while a judge key is held at a barrier.
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"b4 person vs judge held","barrier":"b4-pj-held"}'
	ask 10m "b4 person vs judge held race" "$AIRLOCK_JUDGED_SECRET"
	local pjh_id="$ASK_ID" pjh_rec="$ASK_RECORD"
	local pjh_ok=0
	step "b4: hold the model call at barrier b4-pj-held" await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-pj-held 1 15 || pjh_ok=1
	step "b4: sign $AIRLOCK_APPROVER in at the broker" sign_in "$AIRLOCK_APPROVER" b4-pj-held || pjh_ok=1
	page_of "$pjh_rec"
	local pjh_form="$PAGE_FORM" pjh_note="$PAGE_NOTE"
	# The page's POST is sent a form under the page's own key that names the held record
	# (b4_signed_form), so the form checks pass and the judge-hold check is what refuses each
	# decision: the page answers 303 having decided nothing, and its decision line says the judge
	# is deciding the request. A form the page printed for another record, as a helper card's, is
	# refused RECORD_NOT_PRINTED before that check runs.
	local pjh_fields pjh_held0 pjh_held1 pjh_held2 pjh_page_app pjh_page_den pjh_api_app pjh_api_app_code pjh_api_den pjh_api_den_code pjh_body
	if ! pjh_fields="$(b4_signed_form "$pjh_rec")"; then
		fail "the step \"b4: sign a page form naming $pjh_rec\" did not happen"
		pjh_ok=1
	fi
	pjh_held0="$(b4_page_hold_refusals "$pjh_rec")"
	pjh_page_app="$(post_decision "$pjh_rec" "$pjh_fields" approve)"
	pjh_held1="$(b4_page_hold_refusals "$pjh_rec")"
	pjh_page_den="$(post_decision "$pjh_rec" "$pjh_fields" deny)"
	pjh_held2="$(b4_page_hold_refusals "$pjh_rec")"
	pjh_body="$(jq -nc --arg a "$AIRLOCK_APPROVER" '{approver:$a}')"
	pjh_api_app="$(account_post "/v1/credential-requests/$pjh_rec/approve" "$pjh_body")"
	pjh_api_app_code="$(jq -r '.code // ""' "$WORK_DIR/account.out" 2>/dev/null)"
	pjh_api_den="$(account_post "/v1/credential-requests/$pjh_rec/deny" "$pjh_body")"
	pjh_api_den_code="$(jq -r '.code // ""' "$WORK_DIR/account.out" 2>/dev/null)"
	local pjh_mid_state pjh_mid_grants pjh_mid_events
	pjh_mid_state="$(psql_stack -c "select state from requests where id='$pjh_id'")"
	pjh_mid_grants="$(psql_stack -c "select count(*) from grants where request_id='$pjh_id'")"
	pjh_mid_events="$(psql_stack -c "select count(*) from credential_request_events where record_id='$pjh_rec' and event in ('approved','denied','cancelled','expired')")"
	[ "$pjh_form" = no ] && [ "$pjh_note" = yes ] &&
		[ "$pjh_page_app" = 303 ] && [[ "$pjh_held0" =~ ^[0-9]+$ ]] && [ "$pjh_held1" = "$((pjh_held0 + 1))" ] &&
		[ "$pjh_page_den" = 303 ] && [ "$pjh_held2" = "$((pjh_held0 + 2))" ] &&
		[ "$pjh_api_app" = 403 ] && [ "$pjh_api_app_code" = JUDGE_DECIDES ] &&
		[ "$pjh_api_den" = 403 ] && [ "$pjh_api_den_code" = JUDGE_DECIDES ] &&
		[ "$pjh_mid_state" = pending ] && [ "$pjh_mid_grants" = 0 ] && [ "$pjh_mid_events" = 0 ] || pjh_ok=1
	# Release the barrier: the judge grants once with exactly one grant, one terminal event, and the judge actor.
	step "b4: release barrier b4-pj-held" release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-pj-held || pjh_ok=1
	await_barrier_drained "$AIRLOCK_MODEL_BARRIERS_URL" b4-pj-held 15 || pjh_ok=1
	await_granted "$pjh_id" 25
	local pjh_grants pjh_events pjh_actor pjh_grant
	pjh_grants="$(psql_stack -c "select count(*) from grants where request_id='$pjh_id'")"
	pjh_events="$(psql_stack -c "select count(*) from credential_request_events where record_id='$pjh_rec' and event in ('approved','denied','cancelled','expired')")"
	pjh_actor="$(psql_stack -c "select coalesce(key_actor,'') from request_secrets where request_id='$pjh_id' and name='$AIRLOCK_JUDGED_SECRET'")"
	pjh_grant="$(request_grant "$pjh_id")"
	[ "$AWAIT_STATE" = granted ] && [ "$pjh_grants" = 1 ] && [ "$pjh_events" = 1 ] && [ "$pjh_actor" = "$JUDGE_ACTOR" ] || pjh_ok=1
	step "b4: reset barrier b4-pj-held" reset_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-pj-held
	if [ -n "$pjh_grant" ]; then step "b4: revoke the person-vs-judge race's grant" agent-secrets revoke "$pjh_grant" >/dev/null 2>&1; fi
	cancel_pending
	observe "b4 person vs judge race: page=$pjh_form/$pjh_note post=$pjh_page_app/$pjh_page_den judge-hold refusals logged ${pjh_held0:-unread}->${pjh_held1:-unread}->${pjh_held2:-unread} api=$pjh_api_app($pjh_api_app_code)/$pjh_api_den($pjh_api_den_code) mid=$pjh_mid_state/$pjh_mid_grants/$pjh_mid_events final=$AWAIT_STATE/$pjh_grants/$pjh_events actor=$pjh_actor"
	assert "$pjh_ok" "person approve/deny while judge-held, on the page (a form that names the held record, each refused by the judge-hold check, which logs it so) and on the API (403 JUDGE_DECIDES), make zero events/grants, then releasing barrier lets judge grant once with judge actor" \
		"post=$pjh_page_app/$pjh_page_den hold refusals=${pjh_held0:-unread}->${pjh_held1:-unread}->${pjh_held2:-unread} api=$pjh_api_app_code/$pjh_api_den_code mid=$pjh_mid_grants/$pjh_mid_events final=$pjh_grants/$pjh_events actor=$pjh_actor"

	# 5. Mixed judge+person aggregate grant release and per-key actor chain verification through the proxy.
	local owner_y="b4-owner-y@${AIRLOCK_APPROVER#*@}"
	local key_y="AIRLOCK_B4_OWNER_Y"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-b4-owner-y" \
		"$(jq -nc --arg o "$owner_y" '{owner:$o,tier:"judge",guidance:"grant b4 owner y","max-grant":"10m",proxy:"judged"}')" \
		"b4-owner-y-real-value"
	reread_all "$key_y" || return

	model_answers "$(jq -nc --arg k1 "$AIRLOCK_JUDGED_SECRET" --arg k2 "$key_y" '{
		per_key: {
			($k1): {verdict: "grant", purpose: "ordinary", reason: "k1 judge ok"},
			($k2): {status: 503}
		}
	}')"
	ask 10m "b4 mixed judge+person aggregate release" "$AIRLOCK_JUDGED_SECRET" "$key_y"
	local pj_id="$ASK_ID" pj_rec="$ASK_RECORD"
	local pj_ok=0 pj_w=0 pj_ready=no
	while [ "$pj_w" -lt 30 ]; do
		if [ "$(psql_stack -c "select key_result from request_secrets where request_id='$pj_id' and name='$AIRLOCK_JUDGED_SECRET'")" = granted ] &&
			[ "$(psql_stack -c "select key_controller from request_secrets where request_id='$pj_id' and name='$key_y'")" = person ]; then
			pj_ready=yes
			break
		fi
		sleep 0.5
		pj_w=$((pj_w + 1))
	done
	[ "$pj_ready" = yes ] || pj_ok=1
	step "b4: sign $owner_y in at the broker" sign_in "$owner_y" b4-pj || pj_ok=1
	page_of "$pj_rec"
	local pj_post pj_grant pj_status="" pj_header="" pj_actors
	pj_post="$(post_key_decision "$pj_rec" approve)"
	await_granted "$pj_id" 20
	pj_grant="$(request_grant "$pj_id")"
	pj_actors="$(psql_stack -c "select string_agg(name||'='||coalesce(key_actor,''),',' order by name) from request_secrets where request_id='$pj_id'")"
	if [ -n "$pj_grant" ]; then
		step "b4: release the mixed aggregate grant" release "$pj_grant" "$AIRLOCK_JUDGED_SECRET" || pj_ok=1
		call_s "$PROXY_PASSWORD" "$PLACEHOLDER"
		pj_status="$CALL_STATUS"
		pj_header="$(s_authorization)"
		local want_val
		want_val="$(stored_value "${STACK_SECRETS_PREFIX}airlock-judged-token")"
		[ "$pj_post" = 303 ] && [ "$AWAIT_STATE" = granted ] && [ "$pj_status" = 200 ] &&
			[ "$pj_header" = "Bearer $want_val" ] &&
			contains "${AIRLOCK_JUDGED_SECRET}=${JUDGE_ACTOR}" "$pj_actors" &&
			contains "${key_y}=human:${owner_y}" "$pj_actors" || pj_ok=1
		step "b4: revoke the mixed aggregate grant" agent-secrets revoke "$pj_grant" >/dev/null 2>&1
	else
		pj_ok=1
	fi
	cancel_pending
	observe "b4 mixed judge+person aggregate release: ready=$pj_ready post=$pj_post state=$AWAIT_STATE proxy=${pj_status:-none} actors='$pj_actors'"
	assert "$pj_ok" "mixed judge+person aggregate grant releases through proxy and preserves each key's own deciding actor" \
		"proxy=${pj_status:-none} actors='$pj_actors'"

	# 6. The final grant check of an all-granted request fails for a cause that can pass later, a
	#    stale group read: the request stays pending, and the broker's sweep checks it again and
	#    grants it once the read is fresh. It runs on a broker of its own with the Directory stand
	#    and its clock, while the stack's brokers are paused (b4_pause_stack_brokers).
	local fg_clock="$WORK_DIR/b4-dir-clock" fg_group="b4-requesters@example.test" fg_key="AIRLOCK_B4_GROUP" fg_want
	# Both keys granted, in the order b4_final_grant_case reads them: by name, in C collation.
	fg_want="$(printf '%s=granted\n' "$AIRLOCK_JUDGED_SECRET" "$fg_key" | LC_ALL=C sort | paste -sd, -)"
	local fg_dir_env=(BROKER_DIRECTORY_URL="$AIRLOCK_DIRECTORY_URL"
		BROKER_DIRECTORY_ACCOUNT="directory-reader@airlock-stack.iam.gserviceaccount.com"
		BROKER_DIRECTORY_TEST_CLOCK_OFFSET_FILE="$fg_clock")
	printf '0s\n' >"$fg_clock"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-b4-group" \
		"$(jq -nc --arg o "$AIRLOCK_APPROVER" --arg g "group:$fg_group" '{owner:$o,tier:"judge",guidance:"grant b4 group work","max-grant":"15m",requesters:$g,proxy:"judged"}')" \
		"b4-group-value"
	local fg_ok=0
	step "b4: give the Directory stand the requesters group" directory_answers "$(jq -nc --arg g "$fg_group" --arg m "$AIRLOCK_APPROVER" '{groups:{($g):[$m]},fail_status:0}')" || fg_ok=1
	create_person_session b4-group "$AIRLOCK_APPROVER"
	local fg_person="$PERSON_KEY_DIR"
	start_gen_broker b4-final-grant "${fg_dir_env[@]}"
	step "b4: pause the stack's brokers" b4_pause_stack_brokers || fg_ok=1
	b4_final_grant_case 9m b4-fg "$fg_clock" "$fg_person" "$fg_key" 60 || fg_ok=1
	step "b4: let the stack's brokers go on" b4_resume_stack_brokers || fg_ok=1
	observe "b4 final grant check on a stale group read: request=$B4_FG_ID keys=[$B4_FG_KEYS] while stale=$B4_FG_HELD once fresh=$B4_FG_AFTER terminal events=$B4_FG_EVENTS"
	assert "$([ "$fg_ok" = 0 ] && [ "$B4_FG_KEYS" = "$fg_want" ] && [ "$B4_FG_HELD" = pending/0 ] && echo 0 || echo 1)" \
		"an all-granted request whose final grant check fails on a stale group read stays pending with no grant" \
		"keys=[$B4_FG_KEYS] while stale=$B4_FG_HELD"
	assert "$([ "$fg_ok" = 0 ] && [ "$B4_FG_HELD" = pending/0 ] && [ "$B4_FG_AFTER" = granted/1 ] && [ "$B4_FG_EVENTS" = 1 ] && echo 0 || echo 1)" \
		"the broker's sweep checks the all-granted request again and grants it once the group read is fresh, with one grant and one terminal event" \
		"once fresh=$B4_FG_AFTER events=$B4_FG_EVENTS"
	g_tmp="$(AGENT_SECRETS_KEY_DIR="$fg_person" request_grant "$B4_FG_ID")"
	if [ -n "$g_tmp" ]; then AGENT_SECRETS_KEY_DIR="$fg_person" step "b4: revoke the final grant case's grant" agent-secrets revoke "$g_tmp" >/dev/null 2>&1; fi
	AGENT_SECRETS_KEY_DIR="$fg_person" cancel_pending
	stop_control_brokers

	# --- Negative controls ---
	# 1. Remove ONLY the parent request row lock (`for update` on requests in lockDecisionRows, which
	#    keyedTx and the whole-request decision both call; the control's test reads keyedTx alone) ->
	#    TestJudgeKeyDecisionRaces/last-key-read-committed-false fails AND real-process commit-barrier race leaves 0 grants!
	if run_control_test_and_assert b4-no-parent-lock internal/cipher/requests/machine_state.go \
		'$n = s/(select id, enrollment_id, state, pending_expires_at <= `\+at\+`, coalesce\(judge_until > `\+at\+`, false\) from requests where record_id=\$1) for update/$1/g; die "parent lock seam != 1\n" unless $n == 1;' \
		internal/cipher/requests '^TestJudgeKeyDecisionRaces$/^last-key-read-committed-false$' 'grants/events/audits = 0/0/0' \
		"negative control (b4): removing only the parent row lock fails TestJudgeKeyDecisionRaces/last-key-read-committed-false with zero grants"; then
		# The real control broker's copy also loses the two retries of the final grant that would
		# mask the lost grant (after the unit test already verified keyed_runtime.go alone):
		# Runner.finish()'s FinalizeKeyRequest, and the sweep's final grant check of each
		# all-granted request. The stack's own brokers, which sweep the same database, are paused.
		if ! mutate_file "$CONTROL_TREE/internal/cipher/judge/judge.go" \
			'$n = s/} else if allGranted \{/} else if false \&\& allGranted {/g; die "finish allGranted seam != 1\n" unless $n == 1;' \
			2>"$WORK_DIR/ctrl-b4-finish-mutate.err"; then
			control "UNKNOWN (b4-no-parent-lock): the judge.go finish seam did not match: $(tr '\n' ' ' <"$WORK_DIR/ctrl-b4-finish-mutate.err")"
			fail "negative control (b4): removing only the parent row lock lets both completions reach the commit barrier and leaves zero grants in the real-process race — UNKNOWN, the judge.go finish seam did not match"
		elif ! mutate_file "$CONTROL_TREE/internal/cipher/requests/sweeper.go" \
			'$n = s/\ts\.settle\(ctx, sweepFinalGrants, s\.finalGrants\(ctx\)\)/\ts.settle(ctx, sweepFinalGrants, nil)/g; die "sweeper final-grant seam != 1\n" unless $n == 1;' \
			2>"$WORK_DIR/ctrl-b4-sweep-mutate.err"; then
			control "UNKNOWN (b4-no-parent-lock): the sweeper.go final-grant seam did not match: $(tr '\n' ' ' <"$WORK_DIR/ctrl-b4-sweep-mutate.err")"
			fail "negative control (b4): removing only the parent row lock lets both completions reach the commit barrier and leaves zero grants in the real-process race — UNKNOWN, the sweeper.go final-grant seam did not match"
		elif start_control_broker b4-no-parent-lock "$CONTROL_TREE"; then
			local npl_settled=0
			step "b4: pause the stack's brokers" b4_pause_stack_brokers || npl_settled=1
			step "b4: install the commit barrier" b4_install_commit_barrier || npl_settled=1
			step "b4: hold the advisory lock the commit barrier waits on" b4_hold_advisory_lock || npl_settled=1
			model_answers '{"verdict":"grant","purpose":"ordinary","reason":"b4 no-parent-lock","barrier":"b4-npl"}'
			ask 10m "b4 no-parent-lock race" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET"
			local npl_id="$ASK_ID" npl_rec="$ASK_RECORD"
			step "b4: hold both control model calls at barrier b4-npl" await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-npl 2 15 || npl_settled=1
			step "b4: release barrier b4-npl" release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-npl || npl_settled=1
			# Both completions must reach the commit barrier concurrently (2 waiters behind B4_HOLDER_PID).
			local npl_w=0 npl_waiters=0
			while [ -n "${B4_HOLDER_PID:-}" ] && [ "$npl_w" -lt 75 ]; do
				npl_waiters="$(psql_stack -c "select count(*) from pg_stat_activity where datname='$STACK_DB_NAME' and $B4_HOLDER_PID = any(pg_blocking_pids(pid))")"
				[ "$npl_waiters" -ge 2 ] && break
				sleep 0.2
				npl_w=$((npl_w + 1))
			done
			# The race's lock graph read while both completions are queued on the commit barrier:
			# with no parent lock, neither waits on the other's, so the graph test above fails.
			local npl_c_waiter npl_p_waiter
			b4_lock_graph
			npl_c_waiter="$B4_C_WAITER" npl_p_waiter="$B4_P_WAITER"
			step "b4: release the advisory lock" b4_release_advisory_lock || npl_settled=1
			await_barrier_drained "$AIRLOCK_MODEL_BARRIERS_URL" b4-npl 15 || npl_settled=1
			await_judge_key_logged "$npl_id" "$AIRLOCK_JUDGED_SECRET" 20 "$EXTRA_LOG" || npl_settled=1
			await_judge_key_logged "$npl_id" "$AIRLOCK_SECOND_JUDGED_SECRET" 20 "$EXTRA_LOG" || npl_settled=1
			step "b4: remove the commit barrier" b4_remove_commit_barrier || npl_settled=1
			# Two sweeps more, so a retry the control left in would have had its turn.
			sleep 10
			local npl_counts npl_keys
			npl_counts="$(psql_stack -c "select (select count(*) from grants where request_id='$npl_id')||'/'||(select count(*) from credential_request_events where record_id='$npl_rec' and event in ('approved','denied','cancelled','expired'))")"
			npl_keys="$(psql_stack -c "select count(*) from request_secrets where request_id='$npl_id' and key_result='granted'")"
			step "b4: reset barrier b4-npl" reset_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-npl
			step "b4: let the stack's brokers go on" b4_resume_stack_brokers
			cancel_pending
			stop_control_brokers
			control "b4 no-parent-lock real race (finish() and sweep retries of the final grant also removed): settled=$npl_settled commit_waiters=$npl_waiters commit_waiter=$npl_c_waiter parent_waiter=$npl_p_waiter granted_keys=$npl_keys grants/events=$npl_counts"
			assert "$([ "$npl_settled" = 0 ] && [ "$npl_waiters" -ge 2 ] && [ "$npl_keys" = 2 ] && [ "$npl_counts" = "0/0" ] && echo 0 || echo 1)" \
				"negative control (b4): removing only the parent row lock lets both completions reach the commit barrier and leaves zero grants in the real-process race" \
				"settled=$npl_settled waiters=$npl_waiters keys=$npl_keys counts=$npl_counts"
			assert "$([ "$npl_waiters" -ge 2 ] && [ -n "$npl_c_waiter" ] && [ -z "$npl_p_waiter" ] && echo 0 || echo 1)" \
				"negative control (b4): with no parent row lock, the race's lock graph, read while both completions are queued on the commit barrier, finds no completion waiting on the other's parent lock" \
				"waiters=$npl_waiters commit_waiter=${npl_c_waiter:-none} parent_waiter=${npl_p_waiter:-none}"
		else
			fail "negative control (b4): no-parent-lock control broker failed to build"
		fi
	fi

	# 2. Remove parent-terminal-state fences from keyedTx -> TestJudgeKeyDecisionRaces/terminal-cancel
	#    AND terminal-sibling-deny fail, AND on the real control broker BOTH requester cancel AND sibling
	#    final deny allow the held late key's result to mutate its key row!
	use_control_tree b4-no-terminal-fence
	local term_ctrl="$CONTROL_TREE" term_ctrl_ok=0
	local term_text='terminal result = <nil>|terminal parent accepted a later mutation|terminal events changed'
	copy_envoy_tree "$term_ctrl"
	mutate_file "$term_ctrl/internal/cipher/requests/keyed_runtime.go" \
		'$n1 = s/\tif err := locked\.settled\(\); err != nil \{/\tif err := locked.settled(); err != nil \&\& !errors.Is(err, ErrTerminal) {/g;
		 $n2 = s/\tif s\.State != "pending" \{\n\t\treturn KeyDecision\{\}, ErrTerminal\n\t\}/\t_ = s.State/g;
		 die "terminal fence seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' || term_ctrl_ok=1
	if [ "$term_ctrl_ok" = 0 ]; then
		local tc_rc=0 ts_rc=0
		run_named_go_test "$term_ctrl" internal/cipher/requests '^TestJudgeKeyDecisionRaces$/^terminal-cancel$' "$WORK_DIR/ctrl-b4-term-cancel.log" || tc_rc=$?
		run_named_go_test "$term_ctrl" internal/cipher/requests '^TestJudgeKeyDecisionRaces$/^terminal-sibling-deny$' "$WORK_DIR/ctrl-b4-term-sibling.log" || ts_rc=$?
		assert "$(go_test_failed_assertion "$tc_rc" "$WORK_DIR/ctrl-b4-term-cancel.log" "$term_text" && go_test_failed_assertion "$ts_rc" "$WORK_DIR/ctrl-b4-term-sibling.log" "$term_text" && echo 0 || echo 1)" \
			"negative control (b4): removing parent terminal-state fences fails both TestJudgeKeyDecisionRaces/terminal-cancel and terminal-sibling-deny on /$term_text/" \
			"cancel_rc=$tc_rc — $(go_test_summary "$WORK_DIR/ctrl-b4-term-cancel.log"); sibling_deny_rc=$ts_rc — $(go_test_summary "$WORK_DIR/ctrl-b4-term-sibling.log")"
		if start_control_broker b4-no-terminal "$term_ctrl"; then
			local term_real_ok=0
			# (a) Real-process requester cancel inside hold while late key is held at barrier.
			model_answers '{"verdict":"grant","purpose":"ordinary","reason":"late after cancel","barrier":"b4-tc"}'
			ask 10m "b4 terminal cancel control" "$AIRLOCK_JUDGED_SECRET"
			local tc_id="$ASK_ID"
			await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-tc 1 15 || term_real_ok=1
			agent-secrets cancel "$tc_id" >/dev/null 2>&1 || term_real_ok=1
			[ "$(request_state "$tc_id")" = cancelled ] || term_real_ok=1
			release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-tc || term_real_ok=1
			await_barrier_drained "$AIRLOCK_MODEL_BARRIERS_URL" b4-tc 15 || term_real_ok=1
			await_judge_key_logged "$tc_id" "$AIRLOCK_JUDGED_SECRET" 20 "$EXTRA_LOG" || term_real_ok=1
			local tc_key_res
			tc_key_res="$(psql_stack -c "select key_result from request_secrets where request_id='$tc_id' and name='$AIRLOCK_JUDGED_SECRET'")"
			step "b4: reset barrier b4-tc" reset_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-tc
			# (b) Real-process sibling final deny while late key is held at barrier.
			model_answers "$(jq -nc --arg k1 "$AIRLOCK_JUDGED_SECRET" --arg k2 "$AIRLOCK_SECOND_JUDGED_SECRET" '{
				per_key: {
					($k1): {verdict: "grant", purpose: "ordinary", reason: "late after sibling deny", barrier: "b4-ts"},
					($k2): {verdict: "deny", purpose: "ordinary", reason: "sibling final deny"}
				}
			}')"
			ask 10m "b4 terminal sibling deny control" "$AIRLOCK_JUDGED_SECRET" "$AIRLOCK_SECOND_JUDGED_SECRET"
			local ts_id="$ASK_ID"
			await_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-ts 1 15 || term_real_ok=1
			await_granted "$ts_id" 20
			[ "$AWAIT_STATE" = denied ] || term_real_ok=1
			release_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-ts || term_real_ok=1
			await_barrier_drained "$AIRLOCK_MODEL_BARRIERS_URL" b4-ts 15 || term_real_ok=1
			await_judge_key_logged "$ts_id" "$AIRLOCK_JUDGED_SECRET" 20 "$EXTRA_LOG" || term_real_ok=1
			local ts_key_res
			ts_key_res="$(psql_stack -c "select key_result from request_secrets where request_id='$ts_id' and name='$AIRLOCK_JUDGED_SECRET'")"
			step "b4: reset barrier b4-ts" reset_barrier "$AIRLOCK_MODEL_BARRIERS_URL" b4-ts
			cancel_pending
			stop_control_brokers
			control "b4 no-terminal-fence real races: settled=$term_real_ok cancel late_key_result=$tc_key_res; sibling-deny late_key_result=$ts_key_res"
			assert "$([ "$term_real_ok" = 0 ] && [ "$tc_key_res" = granted ] && [ "$ts_key_res" = granted ] && echo 0 || echo 1)" \
				"negative control (b4): removing parent terminal-state fences lets a late judge result mutate the key row after both cancel and sibling deny" \
				"settled=$term_real_ok cancel=$tc_key_res sibling_deny=$ts_key_res"
		else
			fail "negative control (b4): no-terminal-fence control broker failed to build"
		fi
	else
		fail "negative control (b4): terminal-fence seams did not match — UNKNOWN"
	fi

	# 3. Let one decided_by stand for every key in the chain -> TestJudgeKeyAggregateChain fails.
	run_control_test_and_assert b4-single-actor internal/cipher/record/keyed_chain.go \
		'$n1 = s/out := VerifiedAggregate\{/var sharedDecision *TerminalEvent\n\tout := VerifiedAggregate{/g;
		 $n2 = s/\t\tdecision, err := c\.keyedApproval\(ctx, ref\.RecordID\)\n\t\tif err != nil \{\n\t\t\treturn zero, err\n\t\t\}\n\t\tif row\.Actor != decision\.Actor \{\n\t\t\treturn zero, broken\("scoped actor differs from key row"\)\n\t\t\}/\t\tvar decision TerminalEvent\n\t\tif sharedDecision == nil {\n\t\t\td, err := c.keyedApproval(ctx, ref.RecordID)\n\t\t\tif err != nil { return zero, err }\n\t\t\tsharedDecision = \&d\n\t\t}\n\t\tdecision = *sharedDecision/g;
		 die "single-actor seams != 1/1 ($n1/$n2)\n" unless $n1 == 1 && $n2 == 1;' \
		internal/cipher/requests '^TestJudgeKeyAggregateChain$/^actor-mixed-and-summary-is-not-authority$' 'foreign actor = .*<nil>$' \
		"negative control (b4): letting one decided_by stand for every key in the chain fails TestJudgeKeyAggregateChain"

	# 4. Take the sweep's retry of the final grant check out: the same stale-group case on a broker
	#    built from that copy leaves the all-granted request pending once the read is fresh again.
	#    A control that grants it, or ends it any other way, is no control.
	use_control_tree b4-no-final-retry
	local nr_ctrl="$CONTROL_TREE" nr_ok=0
	copy_envoy_tree "$nr_ctrl"
	if ! mutate_file "$nr_ctrl/internal/cipher/requests/sweeper.go" \
		'$n = s/\ts\.settle\(ctx, sweepFinalGrants, s\.finalGrants\(ctx\)\)/\ts.settle(ctx, sweepFinalGrants, nil)/g; die "sweeper final-grant seam != 1\n" unless $n == 1;' \
		2>"$WORK_DIR/ctrl-b4-no-retry-mutate.err"; then
		control "UNKNOWN (b4-no-final-retry): the sweeper.go final-grant seam did not match: $(tr '\n' ' ' <"$WORK_DIR/ctrl-b4-no-retry-mutate.err")"
		fail "negative control (b4): taking the sweep's retry of the final grant check out leaves the all-granted request pending after the read is fresh — UNKNOWN, the seam did not match"
	elif start_control_broker b4-no-final-retry "$nr_ctrl" "${fg_dir_env[@]}"; then
		step "b4: pause the stack's brokers" b4_pause_stack_brokers || nr_ok=1
		b4_final_grant_case 8m b4-fg-control "$fg_clock" "$fg_person" "$fg_key" 30 || nr_ok=1
		step "b4: let the stack's brokers go on" b4_resume_stack_brokers
		AGENT_SECRETS_KEY_DIR="$fg_person" cancel_pending
		stop_control_brokers
		control "b4 no-final-retry control: request=$B4_FG_ID keys=[$B4_FG_KEYS] while stale=$B4_FG_HELD 30s after fresh=$B4_FG_AFTER"
		assert "$([ "$nr_ok" = 0 ] && [ "$B4_FG_KEYS" = "$fg_want" ] && [ "$B4_FG_HELD" = pending/0 ] && [ "$B4_FG_AFTER" = pending/0 ] && echo 0 || echo 1)" \
			"negative control (b4): taking the sweep's retry of the final grant check out leaves the all-granted request pending after the read is fresh, so the check's sweep line would fail" \
			"while stale=$B4_FG_HELD after fresh=$B4_FG_AFTER"
	else
		fail "negative control (b4): no-final-retry control broker failed to build"
	fi

	stop_stack
}

###############################################################################################
# b5: audit & key facts survive restart, no secret value in records, owner-scoped list & revoke
###############################################################################################

# b5_scan_value scans every persisted row in requests, request_secrets, credential_requests,
# credential_request_events, audit, and all recorded model calls for the planted fake value
# without ever printing that value. It answers 0 when every read succeeded and none holds the
# value, 1 when one holds it, and 2 when a read failed (a psql that failed, a model record that
# is no JSON array): records it could not read are no clean scan.
b5_scan_value() { # <planted fake value>
	local needle="$1" dump="$WORK_DIR/b5-scan.txt" table calls
	: >"$dump"
	for table in requests request_secrets credential_requests credential_request_events audit; do
		psql_stack -c "select row_to_json(t)::text from $table t" >>"$dump" || return 2
	done
	calls="$(records model)" && jq -e 'type == "array"' <<<"$calls" >/dev/null 2>&1 || return 2
	printf '%s\n' "$calls" >>"$dump"
	! grep -qF "$needle" "$dump"
}

check_b5() {
	expect "judged grant, judged refusal, and partial no-verdict handover persist every key's actor, verdict/no-verdict, lifetime, handover move, model identity, reason, and audit rows across broker restart"
	expect "a unique planted fake secret value never appears in requests, request_secrets, credential_requests, credential_request_events, audit, or model call records"
	expect "each owner lists and revokes only its own key subset without mutating the other owner's key row or ending unrelated grants"
	expect "negative controls planting the fake value into a persisted record and letting one owner revoke another owner's key each fail as specified"

	start_stack
	stack_facts

	local owner1="$AIRLOCK_APPROVER" owner2="b5-owner2@${AIRLOCK_APPROVER#*@}"
	local planted="b5-planted-unique-secret-$(od -An -tx1 -N12 /dev/urandom | tr -d ' \n')"
	local k1="AIRLOCK_B5_OWNER1" k2="AIRLOCK_B5_OWNER2"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-b5-owner1" \
		"$(jq -nc --arg o "$owner1" '{owner:$o,tier:"judge",guidance:"grant b5 owner1","max-grant":"10m",proxy:"judged"}')" \
		"$planted"
	upsert_fake_secret "${STACK_SECRETS_PREFIX}airlock-b5-owner2" \
		"$(jq -nc --arg o "$owner2" '{owner:$o,tier:"judge",guidance:"grant b5 owner2","max-grant":"10m",proxy:"judged"}')" \
		"b5-owner2-other-value"
	reread_all "$k1" || return
	reread_all "$k2" || return

	# Start a dedicated extra broker we can restart to prove persistence across restart.
	start_extra_broker b5-before
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"

	# 1. Judged grant (two-owner aggregate) + separate grant of k2 alone (must survive owner1's revoke).
	model_answers '{"verdict":"grant","purpose":"ordinary","reason":"b5 judged grant ok"}'
	ask 10m "b5 two-owner judged grant" "$k1" "$k2"
	local gr_id="$ASK_ID" gr_grant
	await_granted "$gr_id" 40
	gr_grant="$(request_grant "$gr_id")"

	ask 9m "b5 separate owner2 grant" "$k2"
	local sep_id="$ASK_ID" sep_grant
	await_granted "$sep_id" 40
	sep_grant="$(request_grant "$sep_id")"

	# 2. Judged refusal.
	model_answers '{"verdict":"deny","purpose":"ordinary","reason":"b5 judged denial"}'
	ask 10m "b5 judged refusal" "$k1"
	local dn_id="$ASK_ID"
	await_granted "$dn_id" 40

	# 3. Partial no-verdict handover (k1 granted, k2 fails 503 -> handed over).
	model_answers "$(jq -nc --arg k1 "$k1" --arg k2 "$k2" '{per_key:{($k1):{verdict:"grant",purpose:"ordinary",reason:"b5 partial k1 ok"},($k2):{status:503}}}')"
	# A signed lifetime different from the live 10m grant cannot reuse it.
	ask 8m "b5 partial handover" "$k1" "$k2"
	local ph_id="$ASK_ID" ph_rec="$ASK_RECORD"
	local ph_w=0 ph_ready=no
	while [ "$ph_w" -lt 60 ]; do
		if [ "$(psql_stack -c "select key_result from request_secrets where request_id='$ph_id' and name='$k1'")" = granted ] &&
			[ "$(psql_stack -c "select key_controller||'|'||(handed_over_at is not null)::text from request_secrets where request_id='$ph_id' and name='$k2'")" = "person|true" ] &&
			[ "$(judged_rows "$ph_id" "$k1")" -ge 1 ] &&
			[ "$(judged_rows "$ph_id" "$k2")" -ge 1 ] &&
			[ "$(psql_stack -c "select count(*) from audit where request_id='$ph_id' and kind='request.key-handed-over' and detail->>'key'='$k2'")" -ge 1 ]; then
			ph_ready=yes
			break
		fi
		sleep 0.5
		ph_w=$((ph_w + 1))
	done

	b5_snapshot() {
		psql_stack -c "
			select 'req:'||id||'|'||state||'|'||coalesce(decided_by,'')||'|'||coalesce(lifetime_seconds::text,'')
			  from requests where id in ('$gr_id','$dn_id','$ph_id') order by id;
			select 'key:'||request_id||'|'||name||'|'||coalesce(key_controller,'')||'|'||coalesce(key_result,'')||'|'||coalesce(key_actor,'')||'|'||coalesce(judge_model,'')||'|'||coalesce(judge_verdict,'')||'|'||coalesce(judge_purpose,'')||'|'||coalesce(judge_reason,'')||'|'||(handed_over_at is not null)::text
			  from request_secrets where request_id in ('$gr_id','$dn_id','$ph_id') order by request_id, name;
			select 'aud:'||request_id||'|'||kind||'|'||coalesce(actor,'')||'|'||coalesce(detail->>'key','')
			  from audit where request_id in ('$gr_id','$dn_id','$ph_id') order by request_id, kind, id;
		"
	}
	local snap_before snap_after persist_ok=0
	[ "$ph_ready" = yes ] && [ "$ph_id" != "$gr_id" ] || persist_ok=1
	observe "b5 partial handover: ready=$ph_ready request=$ph_id judged_grant_request=$gr_id lifetime=$ASK_LIFETIME"
	snap_before="$(b5_snapshot)"

	# Restart broker and read every row back again.
	stop_control_brokers
	start_extra_broker b5-after
	front_backends "$EXTRA_API_ADDR" "$EXTRA_PROXY_ADDR"
	curl -fsS "$AGENT_SECRETS_URL/v1/settings" >/dev/null || persist_ok=1
	snap_after="$(b5_snapshot)"
	[ -n "$snap_before" ] && [ "$snap_before" = "$snap_after" ] &&
		contains "key:$gr_id|$k1|judge|granted|$JUDGE_ACTOR|$AIRLOCK_JUDGE_MODEL|grant|ordinary|b5 judged grant ok|false" "$snap_after" &&
		contains "key:$dn_id|$k1|judge|denied|$JUDGE_ACTOR|$AIRLOCK_JUDGE_MODEL|deny|ordinary|b5 judged denial|false" "$snap_after" &&
		contains "key:$ph_id|$k2|person|pending||$AIRLOCK_JUDGE_MODEL|none||" "$snap_after" &&
		contains "aud:$gr_id|request.judged|$JUDGE_ACTOR|$k1" "$snap_after" &&
		contains "aud:$ph_id|request.key-handed-over|broker:handover|$k2" "$snap_after" || persist_ok=1
	observe "b5 snapshot before/after restart identical=$([ "$snap_before" = "$snap_after" ] && echo yes || echo no)"
	observe "b5 judged grant facts after restart: $(printf '%s\n' "$snap_after" | grep -F "key:$gr_id|$k1|")"
	observe "b5 judged refusal facts after restart: $(printf '%s\n' "$snap_after" | grep -F "key:$dn_id|$k1|")"
	observe "b5 partial no-verdict facts after restart: $(printf '%s\n' "$snap_after" | grep -F "key:$ph_id|$k2|")"
	observe "b5 judged grant audit after restart: $(printf '%s\n' "$snap_after" | grep -F "aud:$gr_id|request.judged|$JUDGE_ACTOR|$k1")"
	observe "b5 partial handover audit after restart: $(printf '%s\n' "$snap_after" | grep -F "aud:$ph_id|request.key-handed-over|broker:handover|$k2")"
	assert "$persist_ok" "grant, refusal, and partial handover facts and audit rows persist identically across broker restart" \
		"gr=$gr_id dn=$dn_id ph=$ph_id"

	# 4. Scoped owner list & revoke on the two-owner grant.
	local o1_names o2_names rev_code o1_rev o2_rev sep_state rev_ok=0
	o1_names="$(account_get "/v1/grants?approver=$owner1" | jq -r --arg g "$gr_grant" '[.grants[] | select(.grant_id==$g) | .names[]] | join(",")')"
	o2_names="$(account_get "/v1/grants?approver=$owner2" | jq -r --arg g "$gr_grant" '[.grants[] | select(.grant_id==$g) | .names[]] | join(",")')"
	release "$gr_grant" "$k1"
	local gr_pw="$PROXY_PASSWORD" gr_ph="$PLACEHOLDER"
	call_s "$gr_pw" "$gr_ph"
	local gr_before="$CALL_STATUS"
	release "$sep_grant" "$k2"
	local sep_pw="$PROXY_PASSWORD" sep_ph="$PLACEHOLDER"

	rev_code="$(account_post "/v1/grants/$gr_grant/revoke-by-approver" "$(jq -nc --arg a "$owner1" '{approver:$a}')")"
	call_s "$gr_pw" "$gr_ph"
	local gr_after="$CALL_STATUS"
	call_s "$sep_pw" "$sep_ph"
	local sep_after="$CALL_STATUS"
	o1_rev="$(psql_stack -c "select (key_revoked_at is not null)::text from request_secrets where request_id='$gr_id' and name='$k1'")"
	o2_rev="$(psql_stack -c "select (key_revoked_at is not null)::text from request_secrets where request_id='$gr_id' and name='$k2'")"
	[ "$o1_names" = "$k1" ] && [ "$o2_names" = "$k2" ] && [ "$rev_code" = 200 ] &&
		[ "$gr_before" = 200 ] && [ "$gr_after" = 407 ] && [ "$sep_after" = 200 ] &&
		[ "$o1_rev" = true ] && [ "$o2_rev" = false ] || rev_ok=1
	observe "b5 scoped list/revoke: o1=[$o1_names] o2=[$o2_names] revoke=$rev_code proxy=$gr_before->$gr_after sep_grant=$sep_after rev_flags=$o1_rev/$o2_rev"
	assert "$rev_ok" "each owner lists and revokes only its own key, stopping the aggregate without touching the other owner's key or unrelated grants" \
		"o1=[$o1_names] o2=[$o2_names] proxy=$gr_before->$gr_after sep=$sep_after"
	cancel_pending
	stop_control_brokers

	# 5. Scan every persisted record & model call for the unique planted fake value (without
	#    printing it), once the last step of this check that can write a record - the releases, the
	#    proxy calls, the revoke and the cancel above - is done, so a value one of them wrote is in
	#    what the scan reads.
	local scan_rc=0 scan_said
	b5_scan_value "$planted" || scan_rc=$?
	case "$scan_rc" in 0) scan_said=clean ;; 1) scan_said="the value is in a record" ;; *) scan_said="a record could not be read" ;; esac
	observe "b5 fake-value scan after the releases, proxy calls and revoke (value shape $(shape "$planted")): $scan_said"
	assert "$scan_rc" "unique planted fake secret value never appears in persisted DB rows or model calls, read after every write of the check" \
		"value shape $(shape "$planted"): $scan_said"

	# 6. Supporting Verification-named test.
	local t_rc=0
	run_named_go_test "$ENVOY_DIR" internal/cipher/requests '^TestAnOwnerListsAndRevokesItsJudgedGrants$' "$WORK_DIR/b5-revoke-test.log" || t_rc=$?
	assert "$(go_test_passed "$t_rc" "$WORK_DIR/b5-revoke-test.log" && echo 0 || echo 1)" \
		"TestAnOwnerListsAndRevokesItsJudgedGrants passes without skips" "exit=$t_rc"

	# --- Negative controls ---
	# 1. Plant the unique fake secret value into a persisted audit row -> b5_scan_value MUST detect it and fail!
	local plant_rc=0 scan_detected
	psql_stack -c "insert into audit (kind, actor, detail) values ('request.judged', '$JUDGE_ACTOR', jsonb_build_object('leaked', '$planted'))" >/dev/null || plant_rc=$?
	if [ "$plant_rc" != 0 ]; then
		scan_detected="UNKNOWN: the planted audit row was not written (psql exited $plant_rc)"
	else
		local plant_scan=0
		b5_scan_value "$planted" || plant_scan=$?
		case "$plant_scan" in
		1) scan_detected=yes ;;
		0) scan_detected=no ;;
		*) scan_detected="UNKNOWN: a record could not be read" ;;
		esac
	fi
	control "b5 planted-secret-value control (shape $(shape "$planted")): scanner detected leak=$scan_detected"
	assert "$([ "$scan_detected" = yes ] && echo 0 || echo 1)" "negative control (b5): planting the unique fake secret value in a record fails the scanner" \
		"detected=$scan_detected"

	# 2. Let one owner revoke another owner's key -> TestAnOwnerListsAndRevokesItsJudgedGrants fails!
	run_control_test_and_assert b5-cross-owner-revoke internal/cipher/requests/revoke_approver.go \
		'$n = s/for _, shown := range judged\.keys \{\n\t\tif namedOnly && record\.CanonicalLogin\(shown\.Approver\) != canonical \{\n\t\t\tcontinue\n\t\t\}\n\t\ti := keyIndex\(s, shown\.Name\)\n\t\tif i < 0 \{\n\t\t\treturn nil, 0, ErrNotApprover\n\t\t\}\n\t\tk := s\.Keys\[i\]\n\t\tif k\.Result != "granted" \|\| k\.Approver != shown\.Approver \|\| k\.RecordID != shown\.RecordID \{\n\t\t\treturn nil, 0, ErrNotApprover\n\t\t\}\n\t\tif namedOnly && record\.CanonicalLogin\(k\.Approver\) != canonical \{\n\t\t\treturn nil, 0, ErrNotApprover\n\t\t\}\n\t\tif allowed, _ := mayRevoke\(login, &k\.Approver, nil, m\.Groups, true\); !allowed \{\n\t\t\treturn nil, 0, ErrNotApprover\n\t\t\}/for _, k := range s.Keys {\n\t\tif k.Result != "granted" { continue }\n\t\t_ = namedOnly/g; die "cross-owner revoke seam != 1\n" unless $n == 1;' \
		internal/cipher/requests '^TestAnOwnerListsAndRevokesItsJudgedGrants$' 'revocation replaced positive decision or companion|withholds/scoped events = |owner.s scoped revocation = |revocation failed to stop its aggregate alone' \
		"negative control (b5): letting one owner revoke another owner's key fails TestAnOwnerListsAndRevokesItsJudgedGrants"

	stop_stack
}
