# What link_variant refuses, at analysis and at the link, and one change that it must link.
flags=(--config=ci --check_visibility=false --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
expect() { # <target> <0 or 1> <text its log must hold>
  local target=$1 want=$2 text=$3 code=0
  bz 3000 build "${flags[@]}" "//probes/seeded/variants:$target" > "$out/$target.log" 2>&1 || code=$?
  if (((code == 0) == (want == 0))) && grep -q "$text" "$out/$target.log"; then
    say "AS EXPECTED $target: exit $code; $(grep -m1 "$text" "$out/$target.log" | cut -c1-330)"
  else
    say "NOT AS EXPECTED $target: exit $code"
    tail -20 "$out/$target.log" | cut -c1-400
  fi
}
expect same 0 'Build completed successfully'
expect exported 1 'fingerprint mismatch: github.com/sjawhar/envoy/internal/dispatch/mergebot'
expect moved 1 'fingerprint mismatch: github.com/sjawhar/envoy/internal/dispatch/mergebot'
expect own_package 1 'link_variant changes only a package it imports'
