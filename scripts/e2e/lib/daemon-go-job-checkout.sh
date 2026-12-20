#!/usr/bin/env bash
# daemon-go-job-checkout.sh <dir> <ref> <main> <snapshot> <source>: makes <dir> the build Job's
# checkout of <ref> from two packs the client put in the bucket, and fetches nothing. <snapshot> holds
# an anchor commit of main with its whole tree; <source> holds the commit objects of <ref>'s and
# <main>'s history without their trees, as a clone filtered by tree:0 holds them, and every object
# <ref>'s tree adds to the anchor's. origin/main is <main>, so the history, the merge base and short
# commit ids read as in such a clone. Both packs are promisor packs of GitHub's origin, so the tree or
# file of another commit, which they do not hold, is fetched from GitHub when a test reads it, as a
# filtered clone fetches it. scripts/e2e/daemon-go-job.sh puts this file in the Job's tools.tar.
set -euo pipefail
dir=$1 ref=$2 main=$3 snapshot=$4 source=$5
git init -q "$dir"
cd "$dir"
git remote add origin https://github.com/cybermonklabs/legion
git config remote.origin.promisor true
git config remote.origin.partialclonefilter tree:0
git index-pack --stdin --promisor=snapshot < "$snapshot" >/dev/null
git index-pack --stdin --promisor=source < "$source" >/dev/null
git update-ref refs/remotes/origin/main "$main"
# The packs hold all of <ref>'s tree, so the checkout fetches nothing; a missing object fails it.
GIT_NO_LAZY_FETCH=1 git checkout -q --detach "$ref"
