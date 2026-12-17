# Input: --slurp of s2-samples.jsonl; $phases: [{name, start, end}] in Unix ms.
# Output: per phase, the listener's and each NATS server's CPU (mean and the busiest 5 s, in
# cores) and memory (largest RSS), and the CI events stream's bytes and messages at the phase's
# last sample, with its byte limit.
def windows(f): [range(1; length) as $i | {dt: ((.[$i].t - .[$i - 1].t) / 1000), dc: ((.[$i] | f) - (.[$i - 1] | f))} | select(.dt > 0) | .dc / .dt];
def cpu(f): (windows(f)) as $w | {mean_cores: ((((last | f) - (first | f)) / ((last.t - first.t) / 1000)) * 1000 | round / 1000), busiest_5s_cores: (($w | max // 0) * 1000 | round / 1000)};
. as $s
| [$phases[] as $p
   | ($s | map(select(.t >= $p.start and .t <= $p.end))) as $in
   | select(($in | length) > 1)
   | {
       phase: $p.name,
       samples: ($in | length),
       seconds: ((($in | last.t) - ($in | first.t)) / 1000),
       listener: ($in | cpu(.listener.cpu_s) + {rss_max_mib: ((map(.listener.rss) | max) / 1048576 * 10 | round / 10)}),
       nats: [range(0; 3) as $i | $in | cpu(.nats[$i].cpu_s) + {server: "hub-\($i)", rss_max_mib: ((map(.nats[$i].rss) | max) / 1048576 * 10 | round / 10), varz_mem_max_mib: ((map(.nats[$i].varz_mem) | max) / 1048576 * 10 | round / 10), slow_consumers: (map(.nats[$i].slow) | max)}],
       ci_events_end: ($in | last.ci_events | {msgs, bytes, max_bytes, share_of_limit_pct: (if .max_bytes > 0 then (.bytes / .max_bytes * 100 * 10000 | round / 10000) else null end)}),
       notifications_end: ($in | last.notifications | {msgs, bytes}),
       ci_state_end: ($in | last.ci_state | {msgs, bytes})
     }]
