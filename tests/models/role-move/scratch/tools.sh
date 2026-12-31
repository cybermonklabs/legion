# where the pinned tools go: $w; the root of the tree: $root
row() { awk -v n="$1" -v k="$2" '$0=="  - name: "n{p=1} p&&/^$/{exit} p&&$1==k":"{print $2; exit}' "$root/.github/ci-tools.yaml"; }
get() { curl -fsSL --retry 5 -o "$w/$1" "$(row "$1" primary)" && echo "$(row "$1" digest)  $w/$1" | sha256sum -c - || exit 9; }
for t in quint quint-evaluator apalache temurin-jre; do get $t; done
h=$w/home; mkdir -p $w/bin "$h/rust-evaluator-v$(row quint evaluator_version)" "$h/apalache-dist-$(row quint apalache_version)" $w/jre
install -m755 $w/quint $w/bin/quint
tar xzf $w/quint-evaluator -C "$h/rust-evaluator-v$(row quint evaluator_version)"; tar xzf $w/apalache -C "$h/apalache-dist-$(row quint apalache_version)"; tar xzf $w/temurin-jre -C $w/jre --strip-components=1
export QUINT_HOME=$h JAVA_HOME=$w/jre PATH=$w/bin:$w/jre/bin:$PATH NO_COLOR=1; nproc
