# abr-compare.sh <old base> <old join> <new base> <new join>: how the change itself differs between two joins. Each side is the join's diff against its main parent, without the index lines and the hunks' positions.
cd /legion/scratch/tmp/clones/presence-write || exit 1
W=$(mktemp -d /legion/scratch/tmp/abr-compare.XXXXXX)
N=/legion/scratch/tmp/impl-9354/n15
own() { /opt/legion/bin/git -c core.attributesFile=$N/abr-api.attributes -c diff.apijson.textconv=$N/abr-api-cut.sh diff --textconv --no-color --no-ext-diff -U0 "$1" "$2" | sed -E '/^index /d; s/^@@ [^@]* @@.*/@@/'; }
own "${1:?}" "${2:?}" > "$W/old"; own "${3:?}" "${4:?}" > "$W/new"
echo "files: $(grep -c '^diff --git' "$W/old") before, $(grep -c '^diff --git' "$W/new") now; changed lines: $(grep -cE '^[+-]' "$W/old") before, $(grep -cE '^[+-]' "$W/new") now"
diff -U2 "$W/old" "$W/new"; rm -r "$W"
