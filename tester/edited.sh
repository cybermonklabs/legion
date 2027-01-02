#!/bin/bash
# edited.sh <worktree>: the edited tests of docs, graphcensus, seed-issue-shape and cmd/dispatch, by name, and two shared helpers through a test that uses them
cd $TMPDIR/t2; W=$1; unset -f go; export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"; echo "## head $(git -C $W rev-parse HEAD)"
r(){ echo "## $1: $2"; (cd $W/packages/envoy && go test -count=1 -v -tags=testhooks -run "$2" ./$1/ 2>&1 | sed 's/^\x16//' | grep -aE "has no line|no tests to run|^(--- |ok|FAIL|PASS|panic)" | cut -c1-220); }
r internal/dispatch/docs '^(TestASaveKeepsTheLinksOfAFieldThatANewerBlockSchemaAdds)$'
r internal/dispatch/docs "$(python3 -I - $W/packages/envoy/internal/dispatch/docs/excerpt_writes_test.go <<'P'
import re,sys
t=open(sys.argv[1]).read(); print('^('+'|'.join(n for n,b in re.findall(r'^func (Test\w+)\(t \*testing\.T\) \{(.*?)(?=^func |\Z)',t,re.M|re.S) if 'checkComputedMentionInsertion' in b)+')$')
P
)"
r internal/dispatch/graphcensus "^($(grep -ohE '^func Test\w+' $W/packages/envoy/internal/dispatch/graphcensus/bounded_walk_test.go | sed 's/func //' | paste -sd'|'))$"
r internal/dispatch/cmd/seed-issue-shape '.'
r cmd/dispatch "^($(grep -ohE '^func Test\w+' $W/packages/envoy/cmd/dispatch/read_login_commands_test.go $W/packages/envoy/cmd/dispatch/supertag_nodes_hooks_test.go $W/packages/envoy/cmd/dispatch/supertag_nodes_test.go | sed 's/func //' | paste -sd'|'))$"
