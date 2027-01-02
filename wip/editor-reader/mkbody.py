# mkbody.py <sha> : body7.src.md -> body7.md
import sys
sha=sys.argv[1]
s=open('body7.src.md').read()
def r(a,b):
    global s
    assert s.count(a)==1,(s.count(a),a[:60]); s=s.replace(a,b)
r("holds 50 texts with","holds 69 texts with")
r("With the sources of 3e0f77b897b1, 8 of its 10 tests fail. The 2 that pass there cover definitions that something uses, which must not change.",
  "With the sources of 3e0f77b897b1, 10 of its 13 tests fail. The 3 that pass there hold what must not change: definitions that something uses, and an item that holds no definition itself.")
r("in the page, at 606f5a8b34998c27eeebcc911cc7c023b9386478 against 3e0f77b897b1. Dispatch stores 4,640",f"in the page, at {sha} against 3e0f77b897b1. Dispatch stores 4,640")
r(" The commit after 606f5a8b34 changes only tests and test data.","")
r("The same comparison over all 113,587 texts of 2 January. Dispatch","The same comparison over all 113,587 texts of 2 January, at the earlier head 606f5a8b34998c27eeebcc911cc7c023b9386478. Dispatch")
r("has each row.",f"has each row. The run at {sha[:10]} is under way, and its counts go into that comment.")
a=s.index("At 3d03112d5f893f8e7f8f96d9990e1c31d08e3676:\n"); b=s.index("Changed tests, and why:")
s=s[:a]+f"""At {sha}, in the pod:
- `packages/proof-editor`: `bun test --timeout 47000 --preload @legion/test-fixtures/row-deadline <file>` passes for `tests/` `reads-as-the-server` (13), `read-only-directives` (33), `live-headless-parity` (74), `markdown-round-trip-corpus` (3), `hard-break-before-html` (158), `html-flow` (60), `task-check-outside-item` (110), `leaf-marks` (6), `empty-list-paragraph` (101), `directive-like-text` (5) and `headless-schemas` (1), and for `src/tests/` `reference-links-import` (5) and `block-schema` (31).
- `git apply --check` takes the three patches of `packages/dispatch/e2e/planted-faults` that touch `packages/proof-editor`, and `e2e/task-drawing/hiding-off.patch`.

Not run in the pod, which is too small for them: the browser tests, and the whole of `//packages/proof-editor:bun_test` and `//packages/proof-editor:typecheck`. Those two targets run on the build cluster at this head.

At 606f5a8b34998c27eeebcc911cc7c023b9386478:
- `bazel test` of `//packages/dispatch:bun_test`, `:bundle_budget_test`, `:typecheck_app` and `//packages/envoy/internal/dispatch/pmdoc/gen:differential`: 143 of 143 targets passed.

"""+s[b:]
r("at 3d03112d5f893f8e7f8f96d9990e1c31d08e3676. No check",f"at {sha}. No check")
open('body7.md','w').write(s)
