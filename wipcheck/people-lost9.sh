#!/usr/bin/env bash
# people-lost9.sh: #19859's last commit: the whole package cmd/listener, alone beside the database
echo "TREE-SEEN $(git log -1 --format='%H %T')"
bash wipcheck/people-gotest.sh ./cmd/listener -count=1 -timeout 40m; echo "GREEN-PART exit $?"
