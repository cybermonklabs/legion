set -euo pipefail
# start-trials.sh: join both parts to main, push each scratch commit below one holder branch, and start their runs
cd "$TMPDIR/impl/compare"
export GIT_AUTHOR_NAME='legion-implementer[bot]' GIT_COMMITTER_NAME='legion-implementer[bot]' GIT_AUTHOR_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com' GIT_COMMITTER_EMAIL='343353655+legion-implementer[bot]@users.noreply.github.com'
TR=$'\n\nOmp-Session: 01a2d45a-0a32-7215-bdf4-25dbba53660d\nLegion-Role: implementer'
L=$(cut -d' ' -f1 ../joined-commits); MB=$(git merge-base "$L" origin/main)
C3=$(git commit-tree "$(bash ../third-commit.sh "$L" pr3)" -p "$L" -m "Scratch: the third part on main$TR")
C4=$(git commit-tree "$(bash ../third-commit.sh "$L" pr4)" -p "$C3" -m "Scratch: part four on main$TR")
echo "$L $C3 $C4" > ../joined-commits
M=$(cat ../main-trial); mapfile -t rows < <(cat ../trials ../trials-proof)
parents=(-p "$C4" -p "$M"); for row in "${rows[@]}"; do read -r _ _ c _ <<< "$row"; parents+=(-p "$c"); done
if git rev-parse -q --verify refs/heads/holder > /dev/null; then parents=(-p holder "${parents[@]}"); fi
H=$(git commit-tree "$C4^{tree}" "${parents[@]}" -m "Scratch: holds the trial commits$TR"); git update-ref refs/heads/holder "$H"
git push origin "$(git rev-parse pr3):refs/heads/legion/INFRA-10563.compare-third" "$(git rev-parse pr4):refs/heads/legion/INFRA-10563.compare-wip" "$H:refs/heads/legion/INFRA-10563.trials" 2>&1 | tail -5
B=e8d4217372be56af2f4f9db4009d54ca1cb20999; P=//packages/envoy/internal/dispatch/pmdoc/gen; U=//packages/envoy/internal/dispatch/pmdoc:pmdoc_test_shard_1
bash ../run-labels.sh third-main-2 "$C3" "$MB" $P:differential_rules $P:differential_against_base $P:differential $P:bun_test $P:typecheck $P:check //:gazelle_test $U
bash ../run-labels.sh fourth-main-2 "$C4" "$MB" $P:differential_rules $P:differential_against_base $P:differential $P:bun_test $P:typecheck $P:check //:gazelle_test //packages/proof-editor:typecheck $U
bash ../run-labels.sh trial-main-2 "$M" "$B" $P:differential
for row in "${rows[@]}"; do read -r n _ c b <<< "$row"; bash ../run-labels.sh "trial-$n-2" "$c" "$b" $P:differential_against_base; done
