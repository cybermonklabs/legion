# The Gazelle check, and the variants' tests where the tree has them, at this head.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --jobs=8 --local_resources=cpu=4 --local_resources=memory=7992)
code=0
targets=(//:gazelle_test)
[[ ! -d $root/bazel/varianttest ]] || targets+=(//bazel/varianttest/...)
bz 3000 test "${flags[@]}" --keep_going --test_output=errors "${targets[@]}" > "$out/gazelle.log" 2>&1 || code=$?
say "gazelle: exit $code"
grep -E '^//|^ERROR|^[-+@]' "$out/gazelle.log" | tr -s ' ' | cut -c1-240 | sed -n '1,40p' | while IFS= read -r line; do say "$line"; done
