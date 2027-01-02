# usage: keep.sh   pushes the directory /tmp/rw11/keep to ${KEEP:-infra-8402/words-scripts}
K=/tmp/rw11/keep; P=$(git ls-remote https://github.com/cybermonklabs/legion refs/heads/infra-8402/pm-try | cut -f1)
gitleaks dir --no-banner --redact=100 -c "$PRIVATE_NAMES_GITLEAKS_CONFIG" $K > /tmp/rw11/leak.log 2>&1 || { echo "a private name: not pushed"; exit 1; }
printf 'chore: keep the scripts of implementer-11 for the next pod\n\nOmp-Session: 01a2d4b9-dc82-7a70-a8c9-4751ed15681b\nLegion-Role: implementer\n' > /tmp/rw11/keep.msg
FORCE=1 bash $TMPDIR/gitcommit.sh $K $P /tmp/rw11/keep.msg ${KEEP:-infra-8402/words-scripts} $(cd $K && find scratch -type f)
