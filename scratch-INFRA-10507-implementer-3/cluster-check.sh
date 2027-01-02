set -u
K=$(git rev-parse HEAD); echo "commit $K"
if [ "$(git rev-parse --is-shallow-repository)" = true ]; then git fetch -q --filter=blob:none --unshallow origin "$K"; echo "history exit $?"; fi
read -r NEWEST TAG <<< "$(git ls-remote --tags origin 'legion-v*' | grep -v '\^{}' | sed 's#refs/tags/legion-v##' | sort -k2 -V | tail -1)"; echo "newest release $TAG $NEWEST"
for r in 1d79fcb85b0988bfa0a3a69488c5960b57178dd3 "$NEWEST" 4f379cece97a052efffb896fd667cc54f8d84016 4553b94076a95b6cdf9bf1a5d194f825c9711490; do
  git cat-file -e "$r^{commit}" 2>/dev/null || git fetch -q origin "$r"; git merge-base --is-ancestor "$r" "$K"; echo "ancestor $r exit $?"
done
(cd packages/daemon && go build -buildvcs=false -o /tmp/mrc2 ./cmd/migration-rollback-check); echo "build exit $?"
run() { /tmp/mrc2 --static "$2" "$3" > "/tmp/run-$1.out" 2>&1; echo "== $1 $2 exit $?"; grep -E '^record |^only in|does not accept|cannot classify|refuse' "/tmp/run-$1.out" | cut -c1-500; echo "statements accepted by the record: $(grep -c 'accepted by record: SET LOCAL' "/tmp/run-$1.out")"; }
run 60.0.1 1d79fcb85b0988bfa0a3a69488c5960b57178dd3 "$K"
run base 4553b94076a95b6cdf9bf1a5d194f825c9711490 "$K"
run "$TAG" "$NEWEST" "$K"
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.invalid GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.invalid
export GIT_INDEX_FILE=/tmp/nofilters.index
git read-tree 4553b94076a95b6cdf9bf1a5d194f825c9711490
for f in internal/daemon/workflow_root_tasks.go internal/record/design_news_store.go internal/record/outbox.go internal/record/store_design_gates.go internal/record/store_kept_decisions.go; do
  git update-index --cacheinfo "100644,$(git rev-parse "$K:packages/daemon/$f"),packages/daemon/$f"
done
N=$(git commit-tree "$(git write-tree)" -p 4553b94076a95b6cdf9bf1a5d194f825c9711490 -m "control: the base without the filters")
C=$(git commit-tree "$K^{tree}" -p "$N" -m "control: the change after it")
unset GIT_INDEX_FILE
run no-filters "$N" "$C"
cd packages/daemon
P="./cmd/legion-store-check ./cmd/migration-rollback-check ./internal/platform/pg ./internal/store ./internal/record ./internal/workflow ./internal/api ./internal/daemon"
go vet -tags e2e $P; echo "vet exit $?"
echo "gofmt: [$(gofmt -l $P)]"
