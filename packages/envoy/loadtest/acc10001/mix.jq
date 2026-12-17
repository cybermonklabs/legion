($sup | split("\n") | map(select(length > 0))) as $ok
| (split("\n") | map(select(length > 0) | split("\t") | {event: .[0], action: .[1], n: (.[2] | tonumber)})) as $all
| ($all | map(select((.event + "/" + .action) as $k | $ok | index($k) != null))) as $kept
| ($all | map(select((.event + "/" + .action) as $k | $ok | index($k) == null))) as $dropped
| ($all | map(.n) | add) as $total
| ($kept | map(.n) | add) as $keptTotal
| {
    provisional: false,
    reading: "INFRA-3663 acc10001: distinct delivery GUIDs of the production listener's `github delivery identity` lines (Cloud Logging, project theorem-agent-infra, cluster dispatch, namespace envoy, container envoy-listener, pod envoy-listener-79b4dbddd9-zpxvg) in 2026-12-16T17:00Z-18:00Z, the busiest hour of those lines (they start 2026-12-16T10:33:55Z): \($total) deliveries of \($all | length) pairs",
    about: ["Shares are each kept pair's count over the \($keptTotal) deliveries of the pairs a recorded or derived payload exists for. The GitHub body-size histogram is the provisional mix's (relay reading of 2026-11-30)."],
    excluded_pairs: ($dropped | map({route: "github", event, action, share: (.n / $total), reason: "no recorded payload or derivation in webhook-corpus; \(.n) of \($total) deliveries"})),
    routes: [$prov[0].routes[] | select(.route == "github")],
    pairs: ($kept | map({route: "github", event, action, share: (.n / $keptTotal), basis: {identity_lines: .n}}))
  }
