# From minute 500 on, the lines lack the GitHub consumer that the earlier lines name.
include "day"; day | map(if .jsonPayload.minute >= "2026-01-01T08:20:00Z" then del(.jsonPayload.consumers["legion-go-ACME-github"]) else . end)
