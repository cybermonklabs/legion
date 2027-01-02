# beside3.sh <artifacts dir with made.tar> <trial head> : the trial head with the new baseline (beside3), with the delete in it (delete3), and with the guard of #21983 (oldguard3)
set -euo pipefail
export GIT_AUTHOR_NAME=trial GIT_AUTHOR_EMAIL=trial@example.com GIT_COMMITTER_NAME=trial GIT_COMMITTER_EMAIL=trial@example.com
sed -e 's#tester-beside2#tester-beside3#; s#tester-delete2#tester-delete3#; s#tester-oldguard2#tester-oldguard3#; s#\$H/beside.commit#$H/beside3.commit#; s#\$H/delete.commit#$H/delete3.commit#; s#\$H/oldguard.commit#$H/oldguard3.commit#' $TMPDIR/tester10598/beside.sh > $TMPDIR/tester10598/.beside3.run
bash $TMPDIR/tester10598/.beside3.run "$@"
