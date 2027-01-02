set -uo pipefail
B=http://127.0.0.1:24230
c() { curl -s -m 15 -w ' [%{http_code}]\n' -H "X-Dispatch-User: $1" -H "Origin: $B" -H 'Content-Type: application/json' "${@:2}" | cut -c1-220; }
for p in olga mia ada; do c $p@example.com "$B/api/v1/whoami"; done
for k in ACME CORE BETA; do c olga@example.com -X POST "$B/api/v1/projects" --data "{\"key\":\"$k\",\"name\":\"$k\"}"; c olga@example.com "$B/api/v2/projects/$k/access"; done
