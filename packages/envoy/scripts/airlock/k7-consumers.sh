# shellcheck shell=bash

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
	for input in "${K7_CONSUMER_SECRET_INPUTS[@]}"; do
		if ! k7_consumer_broker_name "${!input}"; then
			printf 'airlock-check: %s is no broker name: uppercase letters, digits and single underscores, starting with a letter\n' "$input" >&2
			return 2
		fi
	done
}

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

k7_consumer_ca_policy() {
	local policy
	policy="$(jq -c -f "$(cd "$(dirname "${BASH_SOURCE[0]}")/../lib" && pwd)/ca-policy.jq" "${K7_CONSUMER_WORK_DIR:?}/profiles.json")" || return 1
	curl -sS -f -o /dev/null -X POST -H 'Content-Type: application/json' --data "$policy" "${PROXY_CA_URL:?}/policy"
}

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

k7_consumer_github_step() {
	local result
	# shellcheck disable=SC2016 # $1 and $GITHUB_ADMIN_PAT expand in sh -c, under the grant.
	result="$(agent-secrets GITHUB_ADMIN_PAT --reason 'k7: one gh api call with a fake admin token' -- sh -c 'PATH=$1:$PATH GH_TOKEN=$GITHUB_ADMIN_PAT GITHUB_TOKEN=$GITHUB_ADMIN_PAT exec gh api user' gh "${K7_CONSUMER_GH_DIR-}" 2>&1 | tail -n 1 | tr -d '\r')"
	k7_consumer_say "gh=$result"
}

k7_consumer_google_steps() {
	local d="${K7_CONSUMER_WORK_DIR:?}"
	local gcloud_secret="${K7_CONSUMER_GCLOUD_SECRET:?}"
	local read_secret="${K7_CONSUMER_GWS_READ_SECRET:?}"
	local admin_secret="${K7_CONSUMER_GWS_ADMIN_SECRET:?}"
	local tier_key="${K7_CONSUMER_TIER_KEY:?}"

	local result backend
	backend="$(k7_consumer_file_url "$d/pulumi/state")"
	result="$(cd "$d/pulumi" && export PULUMI_BACKEND_URL="$backend" GOOGLE_OAUTH_ACCESS_TOKEN="${!gcloud_secret}" && timeout 120 pulumi stack init k7kms --non-interactive --secrets-provider gcpkms://projects/airlock-k7/locations/global/keyRings/airlock-k7/cryptoKeys/airlock-k7 2>&1 | grep -iE 'error|unauthenticated|deadline|application protocol' | head -n 1 | tr -d '\r')"
	k7_consumer_say "kms=$result"

	# shellcheck disable=SC2016 # the steps expand in bash -c, under the check's grant.
	result="$(bash -c '
		login=$1; shift
		d=$(mktemp -d -p /dev/shm) || exit 1; umask 077
		trap "rm -rf \"\$d\"" EXIT; trap "exit 129" HUP; trap "exit 130" INT; trap "exit 143" TERM
		printf %s "${!login}" >"$d/token"; unset "$login" GCLOUD_ACCOUNT CLOUDSDK_ACTIVE_CONFIG_NAME \
			CLOUDSDK_CORE_ACCOUNT CLOUDSDK_AUTH_IMPERSONATE_SERVICE_ACCOUNT GOOGLE_APPLICATION_CREDENTIALS
		CLOUDSDK_CONFIG="$d" CLOUDSDK_AUTH_ACCESS_TOKEN_FILE="$d/token" CLOUDSDK_CORE_DISABLE_PROMPTS=1 \
			CLOUDSDK_CORE_DISABLE_FILE_LOGGING=true "$@"' gcloud "$gcloud_secret" gcloud projects list --format=json 2>&1 | grep -iE 'ERROR|reason:' | head -n 1 | tr -d '\r')"
	k7_consumer_say "gcloud=$result"

	result="$(jq -r --arg key "$tier_key" '.[$key].tiers.read.command | @tsv' "$K7_DOTFILES/gws/accounts.json" 2>&1 | tr '\t' ' ')"
	k7_consumer_say "gws_tier=$result"
	# shellcheck disable=SC2016 # ${!1} expands in bash -c, after agent-secrets supplies the login.
	result="$(agent-secrets "$read_secret" --reason 'gws operator read' -- bash -c 'printf "Authorization: Bearer %s" "${!1}" | curl -sS -o /dev/null -w %{http_code} -H @- "https://www.googleapis.com/drive/v3/about?fields=user"' gws "$read_secret" 2>&1 | tail -n 1 | tr -d '\r')"
	k7_consumer_say "gws=$result"

	result="$(printf 'Authorization: Bearer %s' "${!admin_secret}" | curl -sS -o /dev/null -w '%{http_code}' -H @- 'https://admin.googleapis.com/admin/directory/v1/users?domain=example.com' 2>&1 | tail -n 1)"
	k7_consumer_say "admin=$result"
}
