SELECT program, deployment, process, process_started_at, scope_kind, scope_id, arraySort(groupArray(seq)) AS seqs, count()
FROM events.github_rate FINAL
GROUP BY program, deployment, process, process_started_at, scope_kind, scope_id
ORDER BY program, process, process_started_at, scope_kind
