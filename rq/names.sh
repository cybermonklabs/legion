#!/bin/bash
# names.sh <new main>: lines that main added since the last merge with a Go name or a queue that this change deletes
cd /legion/scratch/tmp/rq; P=$(paste -sd'|' gone.distinct)
git -C /legion/repos/github.com/cybermonklabs/legion diff -U0 $(cat main) $1 -- packages/envoy | grep -E '^\+' | grep -wE "$P|block_grammar_owed|refs_grammar_owed|refs_(decisions|store|result|one_source)[a-z_]*owed" | cut -c1-200; echo "(end of added uses)"
