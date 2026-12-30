#!/usr/bin/env bash
# people-restore-red.sh: the compiled command's tests while the end of a restored database does nothing, on the runner's copy alone
set -uo pipefail
f=packages/envoy/internal/cipher/enroll/restored_rights.go
python3 - "$f" <<'EOF'
import re,sys
p=sys.argv[1]; s=open(p).read()
head="(ctx context.Context, tx pgx.Tx, revoked []RevokedKey) (RestoredRights, error) {\n"
assert s.count(head)==1
s=s.replace(head, head+"\tif len(revoked) < 1<<30 {\n\t\treturn RestoredRights{}, nil\n\t}\n")
open(p,"w").write(s)
EOF
bash wipcheck/people-ends-red.sh ./cmd/cipherd/ 'TestARestoredBackup|TestEndRestoredRights'
