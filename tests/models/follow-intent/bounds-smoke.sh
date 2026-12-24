set -u
# Every module of the bound options transpiles; the split step at budgets (0, 0) gives each configuration's
# budget-0 state count; TLC reaches each guided case; the depth counter runs.
s=tests/models/follow-intent/bounds-sweep.sh
CAP=900 INVARIANTS_ONLY=1 OUT=/work/fi-out/split-cross_host bash "$s" split cross_host 0 0
CAP=900 INVARIANTS_ONLY=1 OUT=/work/fi-out/split-cross_context bash "$s" split cross_context 0 0
CAP=900 CASE_ONLY=1 OUT=/work/fi-out/guided-cross_host bash "$s" guided cross_host 1 2 3 4 5 6 7 8
CAP=900 CASE_ONLY=1 OUT=/work/fi-out/guided-cross_context bash "$s" guided cross_context 1 2 3 4 5 6 7 8
CAP=900 OUT=/work/fi-out/depth-cross_host bash "$s" depth cross_host 5
exit 0
