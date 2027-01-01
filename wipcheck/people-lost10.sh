#!/usr/bin/env bash
# people-lost10.sh: #19859 on main with #19839: the packages that its rule reaches, and its planted fault
echo "TREE-SEEN $(git log -1 --format='%H %T')"
bash wipcheck/people-gotest.sh ./internal/dispatch/access ./internal/dispatch/api/issues/issuekit ./internal/dispatch/api/tests/going -count=1 -timeout 30m; g=$?; echo "GREEN-PART exit $g"
bash wipcheck/people-again.sh nats-loss-question-reads-the-short-list; f=$?; echo "FAULTS exit $f"
[ $g = 0 ] && [ $f = 0 ]
