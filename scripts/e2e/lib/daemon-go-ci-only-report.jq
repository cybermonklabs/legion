(.ci_only // [])[] |
([
  (.targets[].requires.tags[] |
    if . == "requires-docker" then "Docker"
    elif . == "requires-userns" then "an unprivileged user namespace"
    else "the Bazel tag \(.)" end),
  (.targets[].requires.services[] | "the Bazel service \(.)")
] | unique | join(" and ")) as $need |
([.targets[].requires.capabilities[]? |
  "This worker's sandbox lacks \(.operation)\(if .worker != "" then " (node: \(.worker))" else "" end)."
] | unique) as $capabilities |
(if $with_step then "Step \(.step): " else "" end) +
([
  "CI only, not run here: \(.test) in \(.package).",
  (if $need != "" then "This Job lacks \($need)." else empty end),
  $capabilities[]
] | join(" "))
