rm -f zz-loop.sh
B=$(go env GOPATH)/bin/bazelisk
if [ ! -x "$B" ]; then go install github.com/bazelbuild/bazelisk@v1.26.0; fi
"$B" test --config=ci --jobs=4 --local_test_jobs=2 --local_resources=memory=12288 --test_output=errors //:gazelle_test //packages/envoy/internal/dispatch/api/tests/issues:pg_stat_test
result=$?
echo "extra bazel exit $result"
"$B" shutdown
exit "$result"
