#!/usr/bin/env bash
# people-moment-words.sh: what a program that reads the setting says of right and wrong words, at its start
cd packages/envoy && go build -o /tmp/calloutd ./internal/testnats/cmd/calloutd || exit 1
while read -r words; do printf '%s\n    ' "$words"; /tmp/calloutd -own-account-kinds "$words" 2>&1 | head -n 2; done <<'W'
session dispatch@2027-01-20T12:00:00Z listener@until:2027-01-20T12:00:00Z
session dispatch@2027-01-20T12:00:00.5Z
session dispatch@2027-01-20T13:00:00+01:00
session@2027-01-20T12:00:00Z
session dispatch dispatch@2027-01-20T12:00:00Z
session dispach@2027-01-20T12:00:00Z
dispatch@2027-01-20T12:00:00Z
dispatch@until:2027-01-20T12:00:00Z
jsread@2027-01-20T12:00:05Z topology@2027-01-20T12:00:00Z
W
