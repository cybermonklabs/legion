#!/usr/bin/env bash
# The stored texts of Dispatch's production database, as the inputs of a production parity run.
#
#   bash production.sh <out.jsonl>
#
# run.sh --production calls it with a path under the `mktemp -d` its trap removes. It writes one
# {id, source, md} line per stored text, each source one class, and prints the count of texts of
# each class, then the byte sizes of the ten largest stored document versions (the octet_length
# of artifact_versions.markdown of each document version, largest first, one number a line under
# a line of their own), and nothing else. The classes:
#
#   production:document-latest       each document's latest version (artifact_versions)
#   production:document-approved     each version of a document that a review approved
#                                    (artifact_reviews, state approved, any review kind)
#   production:comment               each comment that replies to nothing (comments)
#   production:reply                 each comment that replies to a comment, sits in an ask's
#                                    thread or answers a comment (reply_to, ask_id or answers)
#   production:message               each message, a reply or a broadcast's copy among them
#   production:ask                   each ask's question (asks.question)
#   production:priority-description  each priority's description (priority_nodes)
#
# Each class is one read-only query, run a page at a time in key order (ENGINE_PARITY_PAGE rows,
# 500 by default) so that no statement runs into the login's 30-second statement timeout. Each
# page is one psql run of the command of theorem-labs/agent-infra legion/references/reads.md,
# "Dispatch's database", unchanged but for the unaligned, tuples-only output and the two psql
# variables of the page: it takes a token of the read-only login, gives it to psql in a pgpass
# file a trap removes, and runs the query in one transaction opened read-only. Only an INFRA pod
# that runs as INFRA's pod account may take that login. Each row is the page key, a tab, and the
# input's JSON, which encodes every control character, so a row is one line; the key orders the
# pages and is never printed.
#
# ENGINE_PARITY_DATABASE_URL, where set, names a scratch database (a libpq connection string) to
# read in place of production, with the same queries in the same read-only transaction and no
# token: the test of this read against a database migrated and seeded for it.
set -euo pipefail

out=${1:?usage: production.sh <out.jsonl>}
page=${ENGINE_PARITY_PAGE:-500}
scratch=$(dirname "$out")
: > "$out"

# One page of one class's query: psql variables `last` (the page's lower key, exclusive) and
# `page` (its row bound).
read_page() { # <query> <last key> <page file>
  local query=$1 last=$2 result=$3 attempt
  if [ -n "${ENGINE_PARITY_DATABASE_URL:-}" ]; then
    psql -X -q -w -A -t -F "$(printf '\t')" -v ON_ERROR_STOP=1 -v last="$last" -v page="$page" \
      --single-transaction -c 'SET TRANSACTION READ ONLY' -f - "$ENGINE_PARITY_DATABASE_URL" \
      > "$result" 2> "$result.err" <<< "$query" ||
      { echo "production.sh: the read failed:" >&2; cat "$result.err" >&2; return 1; }
    rm -f "$result.err"
    return 0
  fi
  for attempt in 1 2 3 4 5 6; do
    if bash -s "$last" "$page" > "$result" 2> "$result.err" <<DISPATCH_READ; then
umask 077
unset PGPASSWORD
set -o pipefail
d=\$(mktemp -d) || exit 1
trap 'rm -rf "\$d"' EXIT
curl -sSf -H 'Metadata-Flavor: Google' "http://\${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" \\
  | jq -r '"Authorization: Bearer " + .access_token' \\
  | curl -sSf -X POST -H @- -H 'Content-Type: application/json' \\
      -d '{"scope":["https://www.googleapis.com/auth/sqlservice.login"]}' \\
      https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/legion-dispatch-read@theorem-agent-infra.iam.gserviceaccount.com:generateAccessToken \\
  | jq -r '"*:*:*:*:" + .accessToken' > "\$d/pgpass" || exit 1
PGPASSFILE=\$d/pgpass psql -X -q -w -A -t -F "\$(printf '\t')" -v ON_ERROR_STOP=1 -v last="\$1" -v page="\$2" --single-transaction -c 'SET TRANSACTION READ ONLY' -f - "host=10.54.0.3 port=5432 dbname=dispatch user=legion-dispatch-read@theorem-agent-infra.iam sslmode=require" <<'DISPATCH_QUERY_END'
$query
DISPATCH_QUERY_END
DISPATCH_READ
      rm -f "$result.err"
      return 0
    fi
    # Two pods' reads at once pass the login's connection limit: wait and read again.
    if grep -q 'too many connections for role' "$result.err"; then
      sleep 31
      continue
    fi
    echo "production.sh: the read failed:" >&2
    cat "$result.err" >&2
    return 1
  done
  echo "production.sh: the login's connections stayed taken" >&2
  return 1
}

declare -A queries first
first[document-latest]=00000000-0000-0000-0000-000000000000
queries[document-latest]="SELECT a.id::text, pg_catalog.json_build_object(
    'id', 'document-latest:' || a.id::text || '@' || v.number::text,
    'source', 'production:document-latest', 'md', v.markdown)::text
  FROM public.artifacts a
  CROSS JOIN LATERAL (SELECT number, markdown FROM public.artifact_versions
    WHERE artifact_id = a.id ORDER BY number DESC LIMIT 1) v
  WHERE a.kind = 'doc' AND a.id > :'last'::uuid AND v.markdown IS NOT NULL
  ORDER BY a.id LIMIT :page;"
first[document-approved]=""
queries[document-approved]="SELECT r.key, pg_catalog.json_build_object(
    'id', 'document-approved:' || r.key, 'source', 'production:document-approved',
    'md', v.markdown)::text
  FROM (SELECT DISTINCT artifact_id::text || '@' || pg_catalog.lpad(version::text, 10, '0') AS key,
      artifact_id, version
    FROM public.artifact_reviews WHERE state = 'approved') r
  JOIN public.artifact_versions v ON v.artifact_id = r.artifact_id AND v.number = r.version
  WHERE r.key > :'last' AND v.markdown IS NOT NULL
  ORDER BY r.key LIMIT :page;"
first[comment]=00000000-0000-0000-0000-000000000000
queries[comment]="SELECT c.id::text, pg_catalog.json_build_object(
    'id', 'comment:' || c.id::text, 'source', 'production:comment', 'md', c.body)::text
  FROM public.comments c
  WHERE c.reply_to IS NULL AND c.ask_id IS NULL AND c.answers IS NULL AND c.id > :'last'::uuid
  ORDER BY c.id LIMIT :page;"
first[reply]=00000000-0000-0000-0000-000000000000
queries[reply]="SELECT c.id::text, pg_catalog.json_build_object(
    'id', 'reply:' || c.id::text, 'source', 'production:reply', 'md', c.body)::text
  FROM public.comments c
  WHERE (c.reply_to IS NOT NULL OR c.ask_id IS NOT NULL OR c.answers IS NOT NULL)
    AND c.id > :'last'::uuid
  ORDER BY c.id LIMIT :page;"
first[message]=00000000-0000-0000-0000-000000000000
queries[message]="SELECT m.id::text, pg_catalog.json_build_object(
    'id', 'message:' || m.id::text, 'source', 'production:message', 'md', m.body)::text
  FROM public.messages m WHERE m.id > :'last'::uuid
  ORDER BY m.id LIMIT :page;"
first[ask]=00000000-0000-0000-0000-000000000000
queries[ask]="SELECT k.id::text, pg_catalog.json_build_object(
    'id', 'ask:' || k.id::text, 'source', 'production:ask', 'md', k.question)::text
  FROM public.asks k WHERE k.id > :'last'::uuid
  ORDER BY k.id LIMIT :page;"
first[priority-description]=""
queries[priority-description]="SELECT n.id, pg_catalog.json_build_object(
    'id', 'priority-description:' || pg_catalog.md5(n.id),
    'source', 'production:priority-description', 'md', n.attributes->>'description')::text
  FROM public.priority_nodes n
  WHERE n.kind = 'priority' AND COALESCE(n.attributes->>'description', '') <> ''
    AND n.id > :'last'
  ORDER BY n.id LIMIT :page;"

for class in document-latest document-approved comment reply message ask priority-description; do
  last=${first[$class]} count=0
  while true; do
    read_page "${queries[$class]}" "$last" "$scratch/page.tsv"
    rows=$(wc -l < "$scratch/page.tsv")
    cut -f2- "$scratch/page.tsv" >> "$out"
    count=$((count + rows))
    [ "$rows" -ge "$page" ] || break
    last=$(tail -n 1 "$scratch/page.tsv" | cut -f1)
  done
  rm -f "$scratch/page.tsv"
  echo "production: $class: $count texts" >&2
done

# The ten largest stored document versions, by their Markdown's bytes: the sizes alone, each
# checked to be a number before it is printed.
read_page "SELECT pg_catalog.octet_length(v.markdown)
  FROM public.artifact_versions v JOIN public.artifacts a ON a.id = v.artifact_id
  WHERE a.kind = 'doc' AND v.markdown IS NOT NULL
  ORDER BY 1 DESC LIMIT 10;" "" "$scratch/sizes.tsv"
if grep -qv '^[0-9][0-9]*$' "$scratch/sizes.tsv"; then
  echo "production.sh: the size read gave a row that is not a number" >&2
  exit 1
fi
echo "production: the ten largest stored document versions, bytes of Markdown, largest first:" >&2
cat "$scratch/sizes.tsv" >&2
rm -f "$scratch/sizes.tsv"
