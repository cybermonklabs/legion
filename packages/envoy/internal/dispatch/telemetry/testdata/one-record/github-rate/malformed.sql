SELECT program, deployment, field, sum(messages)
FROM events.github_rate_malformed
GROUP BY program, deployment, field
ORDER BY program, deployment, field
