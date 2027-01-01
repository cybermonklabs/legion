cd packages/envoy
F=internal/dispatch/api/search/related_terms.go
t() { go test -tags testhooks ./internal/dispatch/api/tests/search -run 'TestTheTermStatisticsRefreshReadsAndWritesNothingOnceAnInputIsGone' -count 1 2>&1 | grep -vE ' (INFO|WARN) ' | cut -c1-400 | tail -25; }
echo "== with the entry"; t
sed -i "s/('asks', 'search'), ('messages', 'search'), ('search_term_queue'/('asks', 'search'), ('search_term_queue'/" $F; git diff --stat -- internal/dispatch/api/search | cat; gofmt -l $F
echo "== without it"; t
