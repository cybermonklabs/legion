cd "$LEGION_WORKSPACE"; D=$TMPDIR/impl10507; C=$(cat $D/c8); H=$(cat $D/c5); R=refs/heads/legion/INFRA-10507.step-values
for i in 1 2 3; do
  O=$(git ls-remote origin $R | cut -f1); [ "$O" = $C ] && break; [ -n "$O" ] && [ "$O" != $H ] && { echo "origin moved to $O"; exit 1; }
  git push origin $C:$R 2>&1 | tail -3
done
echo "origin: $(git ls-remote origin $R | cut -f1)"; date -u +%H:%M:%SZ
