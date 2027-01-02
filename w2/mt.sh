G=/legion/repos/github.com/cybermonklabs/legion; C=$(cat /legion/scratch/tmp/rq/mergehead); W2=$(cat /legion/scratch/tmp/w2/head)
git -C $G cat-file -e $W2 2>/dev/null || git -C $G fetch -q --no-tags origin +refs/heads/scratch/INFRA-10507-w2-refs:refs/rq/w2
git -C $G merge-tree --write-tree --name-only $W2 $C > /legion/scratch/tmp/w2/mt.txt 2>&1; echo "exit $?"; grep CONFLICT /legion/scratch/tmp/w2/mt.txt
T=$(head -1 /legion/scratch/tmp/w2/mt.txt)
git -C $G grep -nE 'refs_grammar_owed|block_grammar_owed|refs_(decisions|store|result)_forms_(seed_)?owed|refs_one_source_(seed_)?(owed|cursor)' $T -- packages ':!*/migrations/*' ':!*/.changes/*' ':!*.json' ':!*card*' ':!*refs_forms_owed_rule_migrations_test.go' | sed 's/^[^:]*://' | cut -c1-150
