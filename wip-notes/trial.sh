set -euo pipefail
C=$1; M=$2; S=packages/envoy/internal/dispatch/store
T=$(git merge-tree --write-tree $C $M | sed -n 1p || true)
D=$(mktemp -d $TMPDIR/og/trial.XXXX); export GIT_INDEX_FILE=$D/index; git read-tree $T
python3 -I - "$T" "$D" <<'PY'
import re,subprocess,sys
T,D=sys.argv[1:3]; S="packages/envoy/internal/dispatch/store/"
def show(p): return subprocess.run(["git","show",f"{T}:{p}"],check=True,capture_output=True,text=True).stdout
def put(p,s):
    assert "<<<<<<< " not in s and ">>>>>>> " not in s,p
    h=subprocess.run(["git","hash-object","-w","--stdin"],input=s,check=True,capture_output=True,text=True).stdout.strip()
    subprocess.run(["git","update-index","--cacheinfo",f"100644,{h},{p}"],check=True)
R=re.compile(r"<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n",re.S)
def solve(name,f):
    s=show(S+name); n=len(R.findall(s)); print(name,n); put(S+name,R.sub(lambda m:f(m.group(1),m.group(2)),s))
solve("row_security_agreements.go",lambda a,b:b)
solve("row_security_reply_previews_migrations.go",lambda a,b:"\tclasses := beforeAgreements(beforeEventTypes(beforeCommentActs(source), milestoneRecordType))\n")
solve("row_security_content.go",lambda a,b:b.replace('"decision_keeps", ',''))
solve("testdata/lock_form_migrations.txt",lambda a,b:b+a)
solve("content_surface_test.go",lambda a,b:"".join(l for l in b.splitlines(True) if '"decision_keeps":' not in l))
solve("migration_locks_test.go",lambda a,b:a+b)
PY
git grep -l "^<<<<<<< " $(git write-tree) -- packages docs .github bazel tools && { echo "conflict left"; exit 1; } || true
K=$(git commit-tree $(git write-tree) -p $M -p $C -m "scratch: trial merge of the deletion of INFRA-10514 with main, not for a pull request")
echo $K > $TMPDIR/og/trial.commit; echo "trial $K"; rm -rf "$D"
