# shellcheck shell=bash
# packages/envoy/scripts/lib/judged.sh
#
# The readers of the model judge's own audit row, request.judged, that a shell check reads it
# through: the SQL read of a request's last row (judged_detail), how many it has (judged_rows), its
# actor (judged_actor), and the jq reads of its detail (judged_summary, judged_failed_check and
# judged_field). judge-check.sh reads its stack's rows through them. audit-check.sh's judged
# scenario holds judged_rows, judged_summary, judged_failed_check and judged_field, and through
# them judged_detail, unchanged, to the rows a broker it runs writes (the driver
# cmd/cipherd/audit_runtime_judged_test.go sources this file), so a change to the shape of the row
# that one of these reads stops reading shows up in that scenario, not in a person's run of a
# check. judged_actor is judge-check.sh's alone.
#
# Sourced, never run. The caller defines psql_stack, which runs psql -Atq -v ON_ERROR_STOP=1 with
# the arguments it is given against the database that holds the rows: judge-check.sh's runs it on
# its stack's database through lib/pg-url.sh's pg_url_run, and the driver's on its scenario's own.
# Needs jq.

# judged_rows is how many request.judged rows one request has, and judged_detail the detail of
# its last one: the checks the run made, the model, the verdict and the reason.
judged_rows() { psql_stack -c "select count(*) from audit where kind='request.judged' and request_id='$1'"; }
judged_detail() { psql_stack -c "select detail::text from audit where kind='request.judged' and request_id='$1' order by id desc limit 1"; }
judged_actor() { psql_stack -c "select actor from audit where kind='request.judged' and request_id='$1' order by id desc limit 1"; }

# judged_summary is one judged row read back as a line a result block can carry: the checks in
# order with the one the run ended at named (the first that failed for good, else the first that
# failed, as the judge's decidingFailure reads them), the model, whether it was asked, the
# verdict - what became of the request: granted, refused, handed to the person or not pending -
# with the reason, and each key's call as key:what-it-did (granted, denied, person, or failed). not_pending
# is the run's own last gate rather than one of the checks: the request's state, read again
# immediately before the model call, showed it no longer pending, so the run asked nothing
# (judge's Runner.stillPending).
judged_summary() { # <request id>
	local detail
	detail="$(judged_detail "$1")"
	if [ -z "$detail" ]; then
		echo "no request.judged row"
		return
	fi
	printf '%s' "$detail" | jq -r '
		"checks=" + ([.checks[] | .check + "=" + (.passed|tostring)] | join(",")) +
		" failed=" + (([.checks[] | select((.passed | not) and (.final // false)) | .check] + [.checks[] | select(.passed | not) | .check] | first) // "none") +
		" detail=" + (([.checks[] | select((.passed | not) and (.final // false)) | .detail] + [.checks[] | select(.passed | not) | .detail] | first) // "") +
		" model=" + (.model // "") + " asked=" + ((.asked // false)|tostring) +
		" verdict=" + (.verdict // "") + " reason=" + (.reason // "") +
		(if has("calls") then " calls=" + ([.calls[] | .key + ":" + .verdict] | join(",")) else "" end) +
		(if has("not_pending") then " not_pending=" + .not_pending else "" end) +
		(if has("applied") then " applied=" + (.applied|tostring) else "" end) +
		(if has("not_applied") then " not_applied=" + .not_applied else "" end) +
		(if has("applied_unknown") then " applied_unknown=" + .applied_unknown else "" end) +
		(if has("error") then " error=" + .error else "" end) +
		(if has("raw_answer") then " raw_answer=" + .raw_answer else "" end)'
}

# judged_failed_check is the name of the check a judged row's run ended at: the first it recorded
# as failed for good, else the first it recorded as failed, and "none" for a row whose checks all
# passed.
judged_failed_check() { # <request id>
	local detail
	detail="$(judged_detail "$1")"
	[ -n "$detail" ] || { echo "no-row"; return; }
	printf '%s' "$detail" | jq -r '([.checks[] | select((.passed | not) and (.final // false)) | .check] + [.checks[] | select(.passed | not) | .check] | first) // "none"'
}

judged_field() { # <request id> <jq path>
	local detail
	detail="$(judged_detail "$1")"
	[ -n "$detail" ] || { echo ""; return; }
	printf '%s' "$detail" | jq -r "$2 // \"\""
}
