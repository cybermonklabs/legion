# shellcheck shell=bash
# packages/envoy/scripts/lib/broker-reread.sh
#
# The signed reread of one stored secret's name on one broker, which judge-check.sh's checks and
# airlock-check.sh's k8 make: POST /v1/secrets/<name>/reread with a proof the stack's session signs
# for AGENT_SECRETS_URL. A broker refuses a reread past its rate limit 429 RATE_LIMITED, with a
# Retry-After, before it reads the store, so reread_addr asks again a bounded number of times
# rather than take that 429 for the broker's answer about the name.
#
# Sourced, never run, by lib/judge-check-controls.sh and airlock-check.sh. The caller sets
# WORK_DIR, where each answer and its headers are written, and AGENT_SECRETS_URL, and has
# agent-secrets, curl, awk and jq on PATH.

# _reread_retry_delay parses Retry-After (whole seconds, default 1, capped at 5)
# from a curl -D header file so reread helpers back off on HTTP 429 without
# weakening production rate limits.
_reread_retry_delay() { # <header file>
	local raw
	raw="$(awk 'tolower($0) ~ /^retry-after:/ { gsub(/\r/, "", $2); print $2; exit }' "$1" 2>/dev/null || true)"
	case "$raw" in
	'' | *[!0-9]*) printf '1' ;;
	*)
		if [ "$raw" -lt 1 ]; then
			printf '1'
		elif [ "$raw" -gt 5 ]; then
			printf '5'
		else
			printf '%s' "$raw"
		fi
		;;
	esac
}

# reread_addr asks one broker address to reread a secret with a signed proof,
# retrying up to 5 times on HTTP 429 while honoring Retry-After (capped at 5s).
# Sets REREAD_CODE, REREAD_SERVED, REREAD_REASON, REREAD_BODY. REREAD_CODE is "" only where the
# session could not sign the reread, a retry's included: curl answers a code to every call it
# makes, 000 where no broker answered. The body file is emptied before each call, since curl
# writes none where no broker answered, and the previous call's answer must not stand in for it.
reread_addr() { # <host:port> <secret name>
	local addr="$1" name="$2" proof attempt=0 hdr="$WORK_DIR/reread-one.hdr"
	REREAD_CODE="" REREAD_SERVED="" REREAD_REASON="" REREAD_BODY=""
	while :; do
		proof="$(agent-secrets sign --method POST --url "$AGENT_SECRETS_URL/v1/secrets/$name/reread")" || {
			REREAD_CODE=""
			return 1
		}
		: >"$WORK_DIR/reread-one.json"
		REREAD_CODE="$(curl -sS -D "$hdr" -o "$WORK_DIR/reread-one.json" -w '%{http_code}' -X POST -H "Proof: $proof" "http://$addr/v1/secrets/$name/reread" 2>/dev/null)"
		if [ "$REREAD_CODE" = 429 ] && [ "$attempt" -lt 5 ]; then
			sleep "$(_reread_retry_delay "$hdr")"
			attempt=$((attempt + 1))
			continue
		fi
		break
	done
	REREAD_BODY="$(cat "$WORK_DIR/reread-one.json" 2>/dev/null || true)"
	REREAD_SERVED="$(jq -r 'if .served == null then "" else (.served | tostring) end' <<<"$REREAD_BODY" 2>/dev/null)"
	REREAD_REASON="$(jq -r '.reason // ""' <<<"$REREAD_BODY" 2>/dev/null)"
	[ "$REREAD_CODE" = 200 ]
}
