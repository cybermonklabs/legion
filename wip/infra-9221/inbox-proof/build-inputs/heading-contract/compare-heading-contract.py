import json
from pathlib import Path
import re
import sys

baseline, heading = (Path(directory) for directory in sys.argv[1:])
expected = {
    "read-inbox.json": "status",
    "read-inbox-trees.json": "status",
    "read-my-replies.json": "issue_status",
    "read-my-replies-trees.json": "issue_status",
}
old_files = {file.name for file in baseline.iterdir() if file.is_file()}
new_files = {file.name for file in heading.iterdir() if file.is_file()}
assert old_files == new_files and "MANIFEST" in old_files and len(old_files) >= 67
changed = sorted(name for name in old_files if (baseline / name).read_bytes() != (heading / name).read_bytes())
assert set(changed) == expected.keys(), changed


def values_with_key(node, key):
    if isinstance(node, dict):
        if key in node:
            yield node[key]
        for value in node.values():
            yield from values_with_key(value, key)
    elif isinstance(node, list):
        for item in node:
            yield from values_with_key(item, key)


for filename in changed:
    before = (baseline / filename).read_bytes()
    after = (heading / filename).read_bytes()
    field = expected[filename]
    member = rb'"' + field.encode() + rb'":"[a-z_]+",'
    retained, count = re.subn(member, b"", after)
    assert count > 0 and retained == before, filename
    answer = json.loads(after)
    if field == "status":
        issues = list(values_with_key(answer, "issue"))
        assert count == len(issues) and all(issue[field] for issue in issues), filename
    else:
        assert count == len(list(values_with_key(answer, "issue"))), filename
        assert count == len(list(values_with_key(answer, field))), filename
    print(f"{filename}: {count} {field} additions, all other bytes match")

for directory in (baseline, heading):
    plain = json.loads((directory / "read-my-replies.json").read_bytes())
    trees = json.loads((directory / "read-my-replies-trees.json").read_bytes())
    assert not list(values_with_key(plain, "first_line_tree")), directory.name
    tree_count = len(list(values_with_key(trees, "first_line_tree")))
    assert tree_count > 0, directory.name
    print(f"{directory.name}: {tree_count} first-line trees with Dispatch-Trees; zero without")

print(f"W19_HEADING_CONTRACT {len(old_files)} captures, {len(changed)} changed")
