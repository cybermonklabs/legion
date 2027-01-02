# The second pull request over the pushed head of #17019. Argument: the checkout root.
import pathlib, sys
root = pathlib.Path(sys.argv[1]) / "packages/envoy"
p = root / "internal/dispatch/docs/page_update_size.go"; s = p.read_text()
old = "const recordNewMessageFacts = false\n"
new = "const recordNewMessageFacts = true\n"
assert s.count(old) == 1; p.write_text(s.replace(old, new))
(root / ".changes/unreleased/waiting-edit-size-Changed-20261231-120000.yaml").write_text("""kind: Changed
body: |-
  Dispatch holds a browser's edit that waited for an earlier one to the size limit of a document too.
  When such an edit lands, each of its messages is judged alone: the one that takes the text past
  1 MiB is refused with 4413 `DOC_TOO_LARGE`, and the others are saved. The page is told, also when it
  connects again later, and keeps the edit in the browser. Deploy this build only when no server of a
  build older than the previous one is left, and roll back to the previous build at most.
time: 2026-12-31T12:00:00Z
custom:
  Issue: waiting-edit-size
""")
