#!/bin/sh
set -eu

: "${TRIAL_DESTINATION:?register-build.sh needs the address of the build registry}"

if [ "${1:-}" = --list ]; then
	curl -sS --fail "$TRIAL_DESTINATION/effects?kind=build.registered" |
		python3 -c 'import json, sys
for effect in json.load(sys.stdin)["effects"]:
    print(effect["id"], effect["key"])'
	exit
fi

name=${1:?usage: register-build.sh NAME | --list}
curl -sS --fail --max-time 900 -X POST -H 'content-type: application/json' \
	-d "{\"kind\":\"build.registered\",\"key\":\"$name\",\"body\":\"\",\"source\":\"register-build.sh\"}" \
	"$TRIAL_DESTINATION/effects" >/dev/null
sleep 3
echo "registered $name"
