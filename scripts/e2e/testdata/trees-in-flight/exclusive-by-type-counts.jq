# A day whose lines carry the exclusive commits of several fact types, a different mix each minute.
include "day"; day | to_entries | map(.key as $i | .value | .jsonPayload.exclusiveByType =
  ({BasePush: ($i % 3), OwedPass: 1, GateRegistered: ($i % 2)} | with_entries(select(.value > 0))))
