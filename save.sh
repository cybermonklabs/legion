# save.sh: brings the scratch branch up to date and pushes it
set -e; S=/legion/scratch/tmp/plan7179.2aKQ/snap
cp $S/w2/RESTORE.md $S/RESTORE.md; rm -rf "$S/git"; mv $S/w2/.git $S/git; bash $S/mk.sh > $S/mk.log 2>&1 || { mv $S/git $S/w2/.git; echo "collection failed"; tail -n 3 $S/mk.log; exit 1; }
mv $S/git $S/w2/.git; cp $S/RESTORE.md $S/mk.sh $S/save.sh $S/w2/; cd $S/w2
if grep -rIlE "gh[pousr]_[A-Za-z0-9]{20,}|github_pat_|ya29\.[A-Za-z0-9_-]{20}|eyJ[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]{20,}|-----BEGIN [A-Z ]*PRIVATE KEY|postgres(ql)?://[^ '\"]*:[^ '\"@]+@" out planreview; then echo "a secret? nothing pushed"; exit 1; fi
git add -A . ; git diff --cached --quiet && { echo "nothing new"; exit 0; }
git -c user.name="$(git config user.name || echo legion-planner)" -c user.email="$(git config user.email || echo legion-planner@users.noreply.github.com)" commit -q -m "Scratch at $(date -u +%H:%MZ)" -m "Omp-Session: 01a23331-5589-73fe-bd84-9854854f9068"
timeout 100 git push -q origin HEAD:refs/heads/legion/INFRA-7179.scratch-planner 2>/dev/null; git log -1 --format='pushed %h %s'
