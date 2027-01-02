# shellcheck shell=bash
# shellcheck disable=SC2034,SC2154 # POLICY_* are the caller's to read; STACK_*, AIRLOCK_DIR, WORK_DIR and BROKER_BIN are its own

# Moves a dev-airlock.sh stack to its next profile generation as a deployment does, since no start
# of a broker raises the generation of a database that has one: policy_roll has the stack start its
# brokers again with the next profiles file as their candidate, and policy_activate publishes the
# activation request, then waits for its receipt and for every broker to serve that generation.
#
# A check sources it after lib/exec-env.sh, lib/rig-banner.sh and lib/await.sh, and defines
# broker_env. A function here that fails answers 1 with the cause in POLICY_WHY, and the check
# reports it as a failed property.

# A broker looks at its candidate every 5 seconds, and brings one that was prepared over a head that has
# moved since to the right one. A candidate of another secret store is listed again for that.
POLICY_ACTIVATION_SECONDS=300

# POLICY_WHY is why the last function here failed, empty before one has.
POLICY_WHY=""

# policy_await SECONDS WHAT TEST... runs TEST each second until it succeeds, for SECONDS at most.
# TEST leaves what it read in POLICY_SAID.
policy_await() {
	local seconds="$1" what="$2" deadline=$((SECONDS + $1))
	shift 2
	POLICY_SAID=""
	awaiting "$what"
	until "$@"; do
		if ! kill -0 "$STACK_PID" 2>/dev/null; then
			POLICY_WHY="the stack exited while the check waited for $what; see $STACK_LOG"
		elif [ "$SECONDS" -ge "$deadline" ]; then
			POLICY_WHY="timed out after $seconds seconds waiting for $what: ${POLICY_SAID:-nothing was read}"
		else
			sleep 1
			continue
		fi
		awaited
		return 1
	done
	awaited
}

# policy_read OUT SUBCOMMAND... runs a subcommand of the stack's broker on the stack's database.
policy_read() {
	local out="$1" status=0
	shift
	(broker_env && with_broker_env "$(command -v timeout)" 30 "$BROKER_BIN" "$@") >"$out" 2>"$POLICY_DIR/stderr" || status=$?
	POLICY_SAID="$1 exited $status: $(tr '\n' ' ' <"$POLICY_DIR/stderr")"
	return "$status"
}

# policy_descriptor DIR writes DIR/descriptor.json, the line `policy-config descriptor` prints for
# the settings in BROKER_ENV, and sets POLICY_CONFIGURATION to its digest.
policy_descriptor() {
	local d="$1" name entry value status=0 said
	POLICY_CONFIGURATION=""
	"$BROKER_BIN" policy-config settings >"$d/policy-settings.txt"
	while IFS= read -r name; do
		[ -n "$name" ] || continue
		value=""
		for entry in "${BROKER_ENV[@]}"; do
			[[ "$entry" == "$name="* ]] && value="${entry#"$name="}"
		done
		printf '%s\0%s\0' "$name" "$value"
	done <"$d/policy-settings.txt" |
		jq -Rs 'split("\u0000") | .[:-1] as $f | [range(0; $f | length; 2) | {key: $f[.], value: $f[. + 1]}] | from_entries' >"$d/policy-settings.json"
	said="$("$BROKER_BIN" policy-config descriptor --settings-json "$d/policy-settings.json" 2>&1 >"$d/descriptor.json")" || status=$?
	[ "$status" -ne 0 ] || POLICY_CONFIGURATION="$(jq -er '.digest | strings' "$d/descriptor.json" 2>/dev/null)" || POLICY_CONFIGURATION=""
	[ -z "$POLICY_CONFIGURATION" ] || return 0
	said="$(printf '%s' "$said" | tail -n 1)"
	POLICY_WHY="policy-config descriptor exited $status${said:+ saying '$said'}, and its descriptor holds no digest"
	return 1
}

policy_rolled() {
	POLICY_SAID="its last line was '$(grep '^dev-airlock: ' "$STACK_LOG" | tail -n 1)'; see $STACK_LOG"
	grep -q '^dev-airlock: rolled the brokers ' "$STACK_LOG"
}

# policy_candidate_pool FILE sets the policy of the candidate's pool to the hosts FILE binds. The ca
# stand issues each intermediate for the names of its pool's policy, whatever the request asks for,
# and a broker takes one for exactly its generation's hosts alone. The generation the brokers serve
# has the stack's own pool, which this leaves as it is.
policy_candidate_pool() {
	local policy
	if policy="$(jq -c -f "$SCRIPT_DIR/lib/ca-policy.jq" "$1" | jq -c --arg pool "$PROXY_CANDIDATE_CA_POOL" '{pool: $pool} + .')" &&
		curl -sS -f -o /dev/null -X POST -H 'Content-Type: application/json' --data "$policy" "$PROXY_CA_URL/policy"; then
		return 0
	fi
	POLICY_WHY="the ca stand at $PROXY_CA_URL refused the hosts of $1 as the policy of the candidate's pool $PROXY_CANDIDATE_CA_POOL"
	return 1
}

# policy_roll CANDIDATE has the stack replace its brokers with ones that hold CANDIDATE ready, and
# reads the new ones' addresses, processes and logs.
policy_roll() {
	if ! cp "$1" "$AIRLOCK_DIR/candidate-profiles.json" || ! kill -USR1 "$STACK_PID"; then
		POLICY_WHY="the stack (pid $STACK_PID) could not be told to roll its brokers onto $1"
		return 1
	fi
	policy_await 180 "dev-airlock.sh to roll the stack's brokers onto the candidate $1" policy_rolled || return 1
	rig_banner_brokers "$STACK_LOG"
}

# policy_all_serve GENERATION succeeds once every address the database records has a process, and
# every process serves GENERATION and is one the receipt counted, so none started since.
policy_all_serve() {
	policy_read "$POLICY_DIR/inventory.json" policy-addresses --json || return 1
	POLICY_SERVING="$(jq -r '[.addresses[] | .serves as $at |
		(.processes[] | "\($at) process \(.process) generation \(.active_generation) serving=\(.serving) live=\(.live)"),
		(select(.processes == []) | "\($at) has no process")] | join("; ")' "$POLICY_DIR/inventory.json")"
	POLICY_SAID="$POLICY_SERVING"
	jq -e --arg generation "$1" --slurpfile receipt "$POLICY_DIR/receipt.json" '[$receipt[0].processes[].process] as $held |
		.addresses | length > 0 and all(.[]; .processes | length > 0 and all(.[];
			.active_generation == $generation and .serving and .live and ([.process] - $held == [])))' \
		"$POLICY_DIR/inventory.json" >/dev/null
}

# policy_request CANDIDATE ADDRESS... writes POLICY_DIR/request.json, the request to activate the
# generation of CANDIDATE, and publishes it to no broker. The addresses are all the ones the
# database records, each the scheme and host of a BROKER_PUBLIC_URL as the broker was given it.
policy_request() {
	local candidate="$1"
	shift
	POLICY_DIR="$WORK_DIR/policy-activation"
	mkdir -p "$POLICY_DIR"
	broker_env
	policy_descriptor "$POLICY_DIR" || return 1
	POLICY_GENERATION="$(jq -r .generation "$candidate")"
	jq -n --arg id "${0##*/}-generation-$POLICY_GENERATION" --arg generation "$POLICY_GENERATION" \
		--arg file "$(sha256sum "$candidate" | cut -d' ' -f1)" --arg configuration "$POLICY_CONFIGURATION" \
		--args '{request_version: 1, request_id: $id, generation: $generation, profile_file_digest: $file,
			configuration_digest: $configuration, addresses: $ARGS.positional,
			apply: {repository: "local", commit: "local", workflow_run: "local", attempt: "1"}}' \
		"$@" >"$POLICY_DIR/request.json"
}

# policy_prepared answers 0 once every broker holds the candidate of the request, 1 while one does
# not, and another status where it could not tell. POLICY_DIR/prepared.json is what it read.
policy_prepared() { policy_read "$POLICY_DIR/prepared.json" policy-addresses --json --prepared-for "$POLICY_DIR/request.json"; }

# policy_activate publishes the request once every broker is prepared for it. It sets POLICY_RECEIPT
# to the receipt and POLICY_SERVING to what each process then serves.
policy_activate() {
	POLICY_RECEIPT="" POLICY_SERVING=""
	policy_await "$POLICY_ACTIVATION_SECONDS" "every broker at $(jq -r '.addresses | join(" and ")' "$POLICY_DIR/request.json") to hold profile generation $POLICY_GENERATION" \
		policy_prepared || return 1
	if ! cp "$POLICY_DIR/request.json" "$AIRLOCK_DIR/activation-request.json"; then
		POLICY_WHY="the activation request could not be written to $AIRLOCK_DIR/activation-request.json"
		return 1
	fi
	if ! policy_await "$POLICY_ACTIVATION_SECONDS" "the receipt of the activation of profile generation $POLICY_GENERATION" \
		policy_read "$POLICY_DIR/receipt.json" policy-activation --request-file "$POLICY_DIR/request.json"; then
		POLICY_WHY+="; the brokers log why in ${BROKER_LOGS[*]}"
		return 1
	fi
	POLICY_RECEIPT="$(<"$POLICY_DIR/receipt.json")"
	policy_await 60 "every broker to serve profile generation $POLICY_GENERATION" policy_all_serve "$POLICY_GENERATION"
}
