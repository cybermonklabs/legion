Merge of main (#17319 and later) into #17019's head e615a313, 13:00 to 13:30Z, 2 January 2027.
- in/: the 18 conflicted files of the half-merged tree. resolve.py, resolve2.py: the solved files, written to out/. commit.sh [main] [half-merged tree]: the merge commit, in merge.sha.
- second.sh <new head of #17019>: merges that head into the second part; commit in second.sha.
- job.sh <commit> <log name> <command.in> <deadline> [mem]: a Job at a commit on origin. command-merge-quick.in, command-merge-api.in; the document set is join48/command-finaldocs.in.
