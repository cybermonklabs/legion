# run.sh [PATTERN]: the core's cases, then what fails and how.
P=${1:-'Test(Follows|MailCore|Coverage|Inbox|Box|Mailbox|MailJudge|Judge)'}; L=/legion/scratch/tmp/core62/topics/t.log; rm -f $L
bash /legion/scratch/tmp/core62/topics/play.sh "$P" 70 | cut -c1-420
grep -A4 '_test.go:[0-9]*: ' $L 2>/dev/null | grep -v '^=== \|^--$\|orders played\|states$' | grep -A4 'now comes' | cut -c1-300 | head -${2:-90}
