# The measured normal day: one give-up on the Dispatch consumer, its open count 0 and then 1 (INFRA's
# daemon logged one give-up between 2026-12-05 and 2026-12-12).
include "samples"; day | to_entries | map(.key as $n | .value | if $n >= 137 then .intakeGiveUps = [{name: "legion-go-ACME-dispatch", open: 1}] else . end)
