# run.sh NAME SHA TITLE ARGS...: one run on the build machines, its log in run-NAME.log
name=$1 sha=$2 title=$3; shift 3
d=/legion/scratch/tmp/impl/component
sizes=(); [[ " $* " == *" --bazel "* ]] && sizes=(--test-disk 12Gi --sandbox-mem 12Gi)
LEGION_REMOTE_TEST_OWN_ACCOUNT=1 "$LEGION_REMOTE_TEST" --ref "$sha" --class build-nosandbox-spot --cpus 16 --mem 64Gi --work-disk 80Gi "${sizes[@]}" --title "INFRA-9351 login component: $title" --out "$d/run-$name.log" "$@" >"$d/run-$name.console" 2>&1
echo "exit $?"
grep -nE "PASSED|FAILED|EXIT=|--- FAIL" "$d/run-$name.log" | cut -c1-200 | tail -60
