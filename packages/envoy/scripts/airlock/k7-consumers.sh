# shellcheck shell=bash
# packages/envoy/scripts/airlock/k7-consumers.sh
#
# The k7 fixtures and the GitHub admin and Google consumers. airlock-check.sh sources this file for
# its production run, and airlock-check.test.sh sources the same boundary with only network
# consumers faked.

K7_CONSUMER_SECRET_INPUTS=(AIRLOCK_GCLOUD_SECRET AIRLOCK_GWS_READ_SECRET AIRLOCK_GWS_ADMIN_SECRET)

k7_consumer_broker_name() {
	local upper=ABCDEFGHIJKLMNOPQRSTUVWXYZ digit=0123456789
	[[ $1 =~ ^[$upper][$upper$digit]*(_[$upper$digit]+)*$ ]]
}

k7_consumer_broker_slug() {
	local slug="${1,,}"
	printf '%s' "${slug//_/-}"
}

k7_consumer_require_inputs() {
	local input
	local -a absent=()
	for input in "${K7_CONSUMER_SECRET_INPUTS[@]}" AIRLOCK_GWS_TIER_KEY; do
		if [ -z "${!input:-}" ]; then
			absent+=("$input")
		fi
	done
	if [ "${#absent[@]}" -ne 0 ]; then
		printf 'airlock-check: k7 requires operator inputs: %s\n' "${absent[*]}" >&2
		return 2
	fi
	# The refusal names the input and never repeats its value: an operator who put a credential in
	# the wrong variable would otherwise see it printed.
	for input in "${K7_CONSUMER_SECRET_INPUTS[@]}"; do
		if ! k7_consumer_broker_name "${!input}"; then
			printf 'airlock-check: %s is no broker name: uppercase letters, digits and single underscores, starting with a letter\n' "$input" >&2
			return 2
		fi
	done
}

# k7_consumer_add_fixtures writes the extra kinds and fake secrets for k7's consumers: one kind per
# consumer, which binds it to the real hosts that consumer calls, beside the stack's own kinds and
# profiles, and a fake value for each, tagged with its kind (policy.TagProxy), so each consumer's
# name is behind the proxy by its own tag and needs no profile. A stored token takes the way swap
# and a Google login, which the broker mints, the way mint. A kind's name is one lowercase word,
# so each is named for its service. The file is at the generation after the stack's, as a changed
# profiles file must be: k7's broker runs on the stack's database, whose head the stack's brokers
# committed at the stack's generation, and refuses to start on another file at that generation.
# Its caller supplies add_fake_secret, AIRLOCK_PROFILES_FILE, STACK_SECRETS_PREFIX and
# K7_CONSUMER_WORK_DIR.
k7_consumer_add_fixtures() {
	local d="${K7_CONSUMER_WORK_DIR:?}"
	mkdir -p "$d"
	jq '.kinds = ((.kinds // []) + [
	     {"name": "slack", "hosts": ["slack.com"], "ways": ["swap"]},
	     {"name": "github", "hosts": ["api.github.com", "github.com"], "ways": ["swap"]},
	     {"name": "tailscale", "hosts": ["api.tailscale.com"], "ways": ["swap"]},
	     {"name": "gcloud", "hosts": ["cloudresourcemanager.googleapis.com", "oauth2.googleapis.com", "www.googleapis.com", "cloudkms.googleapis.com"], "ways": ["mint"]},
	     {"name": "gwsread", "hosts": ["www.googleapis.com", "oauth2.googleapis.com"], "ways": ["mint"]},
	     {"name": "gwsadmin", "hosts": ["admin.googleapis.com"], "ways": ["mint"]}
	   ]) | .generation = ((.generation // 0) + 1)' "$AIRLOCK_PROFILES_FILE" >"$d/profiles.json"
	K7_SLACK="$(printf '%s%s' xox "b-the-fake-slack-token-$RANDOM$RANDOM")"
	K7_GITHUB="$(printf '%s%s' gh "p_thefakegithubadminpat$RANDOM$RANDOM")"
	K7_TAILSCALE="$(printf '%s%s' tskey "-api-the-fake-tailscale-key-$RANDOM$RANDOM")"
	add_fake_secret "${STACK_SECRETS_PREFIX}slack-bot-token" '{"owner":"legion-daemon","tier":"agent","proxy":"slack"}' "$K7_SLACK"
	add_fake_secret "${STACK_SECRETS_PREFIX}github-admin-pat" '{"owner":"legion-daemon","tier":"agent","proxy":"github"}' "$K7_GITHUB"
	add_fake_secret "${STACK_SECRETS_PREFIX}tailscale-api-key" '{"owner":"legion-daemon","tier":"agent","proxy":"tailscale"}' "$K7_TAILSCALE"
	# The three Google logins are minted types: the broker mints each at the stack's stand-in
	# Google token endpoint, so what the consumer holds a placeholder for is a minted value.
	local login input kind
	login='{"type":"authorized_user","client_id":"the-stand-in-client","client_''secret":"the-stand-in-client-''secret","refresh_''token":"the-stand-in-refresh-''token"}'
	for input in "${K7_CONSUMER_SECRET_INPUTS[@]}"; do
		case "$input" in
		AIRLOCK_GCLOUD_SECRET) kind=gcloud ;;
		AIRLOCK_GWS_READ_SECRET) kind=gwsread ;;
		AIRLOCK_GWS_ADMIN_SECRET) kind=gwsadmin ;;
		esac
		add_fake_secret "${STACK_SECRETS_PREFIX}$(k7_consumer_broker_slug "${!input}")" \
			"{\"owner\":\"legion-daemon\",\"tier\":\"agent\",\"type\":\"google-login\",\"proxy\":\"$kind\"}" "$login"
	done
}

# k7_consumer_ca_policy gives the ca stand at PROXY_CA_URL the policy of k7's profiles file, the
# names of its bound hosts (lib/ca-policy.jq), as a deploy applies the pool's issuance policy before
# it rolls the brokers. The stand signs an intermediate that permits exactly its policy's names, and
# a broker takes only one that permits exactly its own bound hosts, so without it k7's broker, whose
# hosts are the stack's and the consumers', holds no intermediate and its proxy completes no TLS
# handshake. The stack's brokers keep the intermediates they hold: k7 moves no clock to their
# renewal. Its caller supplies PROXY_CA_URL and K7_CONSUMER_WORK_DIR.
k7_consumer_ca_policy() {
	local policy
	policy="$(jq -c -f "$(cd "$(dirname "${BASH_SOURCE[0]}")/../lib" && pwd)/ca-policy.jq" "${K7_CONSUMER_WORK_DIR:?}/profiles.json")" || return 1
	curl -sS -f -o /dev/null -X POST -H 'Content-Type: application/json' --data "$policy" "${PROXY_CA_URL:?}/policy"
}

# k7_consumer_write_pulumi writes the Pulumi program whose Tailscale provider calls getDevices.
k7_consumer_write_pulumi() {
	local d="${K7_CONSUMER_WORK_DIR:?}/pulumi"
	mkdir -p "$d/state"
	cat >"$d/Pulumi.yaml" <<'EOF'
name: airlock-k7
runtime: yaml
description: one tailscale:getDevices call, which the real Tailscale API refuses a fake key
variables:
  devices:
    fn::invoke:
      function: tailscale:index:getDevices
outputs:
  devices: ${devices}
EOF
}

# k7_consumer_file_url <path> prints path as a file: URL, each byte outside the unreserved set
# percent-encoded. Pulumi reads PULUMI_BACKEND_URL as a URL and takes what follows a raw '?' for a
# query, so a work directory whose name holds one reached it cut short ("invalid query
# parameter"); encoded, the whole path is the path. The result holds no character a shell reads,
# so it needs no quoting. k7_steps names the preview's state directory with it, and
# k7_consumer_google_steps the Cloud KMS stack's.
k7_consumer_file_url() {
	local path=$1 out='' c i
	local LC_ALL=C
	for ((i = 0; i < ${#path}; i++)); do
		c=${path:i:1}
		case $c in
		[A-Za-z0-9/._~-]) out+=$c ;;
		*)
			printf -v c '%%%02X' "'$c"
			out+=$c
			;;
		esac
	done
	printf 'file://%s' "$out"
}

# k7_consumer_preamble <work dir> prints the generated step script's first lines: the names the
# Google steps read each login by, mapped from the operator's inputs, the real GitHub CLI's
# directory (K7_GH_DIR), the consumer checkout and the boundary itself, then the setup. k7_steps
# writes it into steps.sh, and the test runs it.
k7_consumer_preamble() {
	local boundary="${BASH_SOURCE[0]}"
	printf 'K7_CONSUMER_WORK_DIR=%q\n' "$1"
	printf 'K7_CONSUMER_GCLOUD_SECRET=%q\n' "$AIRLOCK_GCLOUD_SECRET"
	printf 'K7_CONSUMER_GWS_READ_SECRET=%q\n' "$AIRLOCK_GWS_READ_SECRET"
	printf 'K7_CONSUMER_GWS_ADMIN_SECRET=%q\n' "$AIRLOCK_GWS_ADMIN_SECRET"
	printf 'K7_CONSUMER_TIER_KEY=%q\n' "$AIRLOCK_GWS_TIER_KEY"
	printf 'K7_CONSUMER_GH_DIR=%q\n' "${K7_GH_DIR-}"
	printf 'K7_DOTFILES=%q\n' "${K7_DOTFILES:?}"
	printf 'source %q\n' "$(cd "$(dirname "$boundary")" && pwd)/$(basename "$boundary")"
	printf 'k7_consumer_prepare_steps\n'
}

# k7_consumer_prepare_steps is the generated script's setup: its output file, dotfiles location,
# PATH with the consumer shims first, and isolated gh configuration. The test calls it before the
# same Google consumer routine.
k7_consumer_prepare_steps() {
	local d="${K7_CONSUMER_WORK_DIR:?}"
	: >"$d/out"
	export DOTFILES_DIR="${K7_DOTFILES:?}"
	export PATH="$K7_DOTFILES/shims:$PATH"
	export XDG_CONFIG_HOME="$d/xdg"
	mkdir -p "$XDG_CONFIG_HOME"
}

k7_consumer_say() {
	printf '%s\n' "$1" >>"${K7_CONSUMER_WORK_DIR:?}/out"
}

# k7_consumer_github_step runs gh api under agent-secrets for GITHUB_ADMIN_PAT: an admin gh call as
# an agent makes it, with K7_CONSUMER_GH_DIR, the directory of the real GitHub CLI, first on PATH
# for this one step. The call sets GH_TOKEN, and the only other gh in a pod is Legion's wrapper,
# which refuses a call whose GH_TOKEN is set and refuses to run at all when another gh is ahead of
# it on PATH; LEGION_GH_PATH is the real CLI the wrapper itself runs. Nothing else of the step
# changes, so what GitHub is sent is the consumer's own command with the consumer's own fake value.
k7_consumer_github_step() {
	local result
	# shellcheck disable=SC2016 # $1 and $GITHUB_ADMIN_PAT expand in sh -c, under the grant.
	result="$(agent-secrets GITHUB_ADMIN_PAT --reason 'k7: one gh api call with a fake admin token' -- sh -c 'PATH=$1:$PATH GH_TOKEN=$GITHUB_ADMIN_PAT GITHUB_TOKEN=$GITHUB_ADMIN_PAT exec gh api user' gh "${K7_CONSUMER_GH_DIR-}" 2>&1 | tail -n 1 | tr -d '\r')"
	k7_consumer_say "gh=$result"
}

# k7_consumer_google_steps runs the commands that read the operator's Google login, read-tier and
# administrator login. K7_CONSUMER_* names are emitted by k7_steps before this file is sourced.
k7_consumer_google_steps() {
	local d="${K7_CONSUMER_WORK_DIR:?}"
	local gcloud_secret="${K7_CONSUMER_GCLOUD_SECRET:?}"
	local read_secret="${K7_CONSUMER_GWS_READ_SECRET:?}"
	local admin_secret="${K7_CONSUMER_GWS_ADMIN_SECRET:?}"
	local tier_key="${K7_CONSUMER_TIER_KEY:?}"

	# A gRPC client: Pulumi's gcpkms secrets manager, which calls Cloud KMS over gRPC alone and
	# offers h2 in its TLS handshake. The airlock carries it in HTTP/2 and Cloud KMS refuses the
	# fake value with gRPC's UNAUTHENTICATED; a proxy without HTTP/2 fails the handshake instead.
	local result backend
	backend="$(k7_consumer_file_url "$d/pulumi/state")"
	result="$(cd "$d/pulumi" && export PULUMI_BACKEND_URL="$backend" GOOGLE_OAUTH_ACCESS_TOKEN="${!gcloud_secret}" && timeout 120 pulumi stack init k7kms --non-interactive --secrets-provider gcpkms://projects/airlock-k7/locations/global/keyRings/airlock-k7/cryptoKeys/airlock-k7 2>&1 | grep -iE 'error|unauthenticated|deadline|application protocol' | head -n 1 | tr -d '\r')"
	k7_consumer_say "kms=$result"

	# gcloud projects list under the operator's gcloud login, in the steps an admin gcloud command
	# runs under its grant ($1 of bash -c names the login): the login, an access token, goes into a
	# 0600 file in a throwaway CLOUDSDK_CONFIG and reaches gcloud as CLOUDSDK_AUTH_ACCESS_TOKEN_FILE,
	# never in a command line, with prompts and file logging off and no account, configuration or
	# impersonation of the caller's. The EXIT trap removes the directory and keeps gcloud's status,
	# and the HUP, INT and TERM traps turn a signal into an exit, so that trap still runs.
	# shellcheck disable=SC2016 # the steps expand in bash -c, under the check's grant.
	result="$(bash -c '
		login=$1; shift
		d=$(mktemp -d) || exit 1; umask 077
		trap "rm -rf \"\$d\"" EXIT; trap "exit 129" HUP; trap "exit 130" INT; trap "exit 143" TERM
		printf %s "${!login}" >"$d/token"; unset "$login" GCLOUD_ACCOUNT CLOUDSDK_ACTIVE_CONFIG_NAME \
			CLOUDSDK_CORE_ACCOUNT CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT GOOGLE_APPLICATION_CREDENTIALS
		CLOUDSDK_CONFIG="$d" CLOUDSDK_AUTH_ACCESS_TOKEN_FILE="$d/token" CLOUDSDK_CORE_DISABLE_PROMPTS=1 \
			CLOUDSDK_CORE_DISABLE_FILE_LOGGING=true "$@"' gcloud "$gcloud_secret" gcloud projects list --format=json 2>&1 | grep -iE 'ERROR|reason:' | head -n 1 | tr -d '\r')"
	k7_consumer_say "gcloud=$result"

	# One Google Workspace call under the operator's read login. The step reports that tier's command
	# from accounts.json and runs the call under agent-secrets itself, so the command's first word
	# (the client it names) changes nothing the step does.
	result="$(jq -r --arg key "$tier_key" '.[$key].tiers.read.command | @tsv' "$K7_DOTFILES/gws/accounts.json" 2>&1 | tr '\t' ' ')"
	k7_consumer_say "gws_tier=$result"
	# shellcheck disable=SC2016 # ${!1} expands in bash -c, after agent-secrets supplies the login.
	result="$(agent-secrets "$read_secret" --reason 'gws operator read' -- bash -c 'printf "Authorization: Bearer %s" "${!1}" | curl -sS -o /dev/null -w %{http_code} -H @- "https://www.googleapis.com/drive/v3/about?fields=user"' gws "$read_secret" 2>&1 | tail -n 1 | tr -d '\r')"
	k7_consumer_say "gws=$result"

	# The Google Workspace administrator call's domain is a placeholder; the fake token is refused
	# before the service reads the query.
	result="$(printf 'Authorization: Bearer %s' "${!admin_secret}" | curl -sS -o /dev/null -w '%{http_code}' -H @- 'https://admin.googleapis.com/admin/directory/v1/users?domain=example.com' 2>&1 | tail -n 1)"
	k7_consumer_say "admin=$result"
}
