# Runs tenfold/run.sh of each new commit of a branch, until the branch holds tenfold/stop or the time is over.
echo "LISTEN|$LISTEN_BRANCH for $LISTEN_SECONDS s"; seen=; export GIT_TERMINAL_PROMPT=0
until (( SECONDS > LISTEN_SECONDS )); do
  sha=$(git ls-remote https://github.com/cybermonklabs/legion.git "refs/heads/$LISTEN_BRANCH" 2>/dev/null | cut -f1)
  if [[ -n $sha && $sha != "$seen" ]]; then
    seen=$sha; w=/work/tmp/at-$sha; rm -rf "$w"
    if git init -q "$w" && git -C "$w" fetch -q --depth=1 https://github.com/cybermonklabs/legion.git "$sha" && git -C "$w" checkout -q FETCH_HEAD; then
      [[ -e $w/tenfold/stop ]] && { echo "LISTEN|stopped by $sha"; break; }
      echo "COMMAND|$sha|$(date -u +%H:%M:%SZ)"; (cd "$w" && bash tenfold/run.sh); echo "COMMAND|$sha|ended $?|$(date -u +%H:%M:%SZ)"; df -h /pgdata | tail -1
    else echo "COMMAND|$sha|not fetched"; seen=; fi
  fi
  sleep 30
done
