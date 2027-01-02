# push.sh N: pushes refs/keep/component-N to its wip branch
cd /legion/scratch/tmp/impl
git -C w-lossj -c pack.threads=1 push -q origin "$(git -C w-lossj rev-parse refs/keep/component-$1):refs/heads/legion/INFRA-9351.wip-component-$1" 2>&1 | grep -v '^remote:'
echo "push $1 ${PIPESTATUS[0]}"
