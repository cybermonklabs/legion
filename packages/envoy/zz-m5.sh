set -u
swap() {
  python3 -I - "$1" "$2" "$3" <<'EOF'
import sys
path, old, new = sys.argv[1:]
text = open(path).read()
assert text.count(old) == 1, (path, old)
open(path, "w").write(text.replace(old, new))
EOF
}
echo "== green"
go vet ./going/question/ && echo vet ok
go test -count=3 ./going/question/ 2>&1 | grep -E -A4 -- '--- FAIL|_test.go:[0-9]+|^(ok|FAIL)|panic' | cut -c1-300 | sed -n 1,60p
