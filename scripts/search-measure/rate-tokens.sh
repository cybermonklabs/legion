#!/usr/bin/env bash
# DO NOT MERGE (INFRA-5535). A copy run's build script: print the embedder's own token estimate
# for every embedding unit of the database DATABASE_URL names, after its coverage is whole.
# The texts are those the embed queue sends: an issue's issue_embedding_text, and each block's
# stored text_snapshot (RESTORED_COVERAGE_SQL in copy_run_job.py reads the same two). The
# estimate is embed.EstimateTokens: runes, each text cut at 32,000 runes (embed.MaxInputRunes),
# divided by 4.
set -euo pipefail
psql=$(command -v psql || echo /usr/lib/postgresql/18/bin/psql)
"$psql" "$DATABASE_URL" -X -A -t -v ON_ERROR_STOP=1 -c "
WITH texts AS (
  SELECT issue_embedding_text(i.title, issue_embedding_spec(i.key)) AS body FROM public.issues i
  UNION ALL
  SELECT e.text_snapshot FROM public.embeddings e
   WHERE e.kind IN ('document_block', 'comment_block', 'message_block', 'ask_part')
)
SELECT json_build_object(
  'units', count(*),
  'runes', sum(least(char_length(body), 32000)),
  'estimated_tokens_per_unit', round(sum(least(char_length(body), 32000))::numeric / 4 / count(*), 2))
FROM texts WHERE body ~ '[^[:space:]]';"
