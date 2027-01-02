PARTS="hole" bash tchecks-cmd.sh; echo "with a wrong part: exit $?"; PARTS="refusal" bash tchecks-cmd.sh; echo "with one part: exit $?"
