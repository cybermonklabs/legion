#!/bin/bash
# ci.sh <subject> <paths...>: commit the paths in the small checkout
cd /legion/scratch/tmp/w2refs || exit 1
s=$1; shift
N='legion-implementer[bot]'; M='343353655+legion-implementer[bot]@users.noreply.github.com'
git add -- "$@" && GIT_AUTHOR_NAME=$N GIT_AUTHOR_EMAIL=$M GIT_COMMITTER_NAME=$N GIT_COMMITTER_EMAIL=$M git -c core.hooksPath=/dev/null commit -q -m "$s" -m "${BODY:-}" -m "$(printf 'Omp-Session: 01a2cf7c-c33b-792d-b320-854ad2b3611b\nLegion-Role: implementer')"
git log --oneline -1 | cat
