#!/usr/bin/env bash
# make-copies.sh: writes control 119's two copies of packages/envoy/internal/testnats/nats.go from
# their trees, each the tree's file with its one `go srv.Start()` line replaced by the forcing's call.
# The copies are not committed: the push's leak check reads the tree's own test URL format in them as
# a credential. job.sh checks each copy against the sha256 that inputs.tsv records. Run it from the
# repository root of the control commit before job.sh; it exits 2 when a tree cannot be read.
set -u
here=${RT_CONTROLS:-$PWD/tester8446-controls}
path=packages/envoy/internal/testnats/nats.go
for spec in base:aef6a73545f31e7eff66f3e8c411dc4bf36cfbf9:aef6a73545f31e7eff66f3e8c411dc4bf36cfbf9 \
	head:35f44c4766a090641a239d60bd8046b333a65af2:refs/pull/4719/head; do
	IFS=: read -r arm commit ref <<<"$spec"
	git cat-file -e "$commit^{commit}" 2>/dev/null || git fetch -q --depth 1 origin "$ref" || { echo "make-copies: the fetch of $ref failed" >&2; exit 2; }
	git cat-file -e "$commit:$path" || { echo "make-copies: $commit has no $path" >&2; exit 2; }
	dst=$here/files/119/$arm/$path
	mkdir -p "$(dirname "$dst")"
	git show "$commit:$path" | sed '0,/^\tgo srv\.Start()$/s//\tforced119Start(t, srv) \/\/ INFRA-8446 forcing 119: was `go srv.Start()` (forced119.go)/' >"$dst"
	echo "make-copies: $arm $(sha256sum <"$dst" | cut -d' ' -f1) $dst"
done
