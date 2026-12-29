"""Rebuild files/, files.txt, follow.patch and controls/ from a working copy: make_payload.py <workspace> <base commit>."""
import difflib
import pathlib
import shutil
import subprocess
import sys

workspace, base = pathlib.Path(sys.argv[1]), sys.argv[2]
here = pathlib.Path(__file__).resolve().parent
dispatch = "packages/envoy/internal/dispatch/"
excerpts, planning = dispatch + "refs/excerpts.go", dispatch + "docs/reference_excerpts.go"


def git(*args):
    return subprocess.run(["git", "-C", str(workspace), *args], check=True, capture_output=True, text=True).stdout


changed = git("diff", "--name-only", base).split()
(here / "follow.patch").write_text(git("diff", base))
(here / "files.txt").write_text("".join(path + "\n" for path in changed))
for path in changed:
    target = here / "files" / path
    target.parent.mkdir(parents=True, exist_ok=True)
    shutil.copyfile(workspace / path, target)

controls = {
    "a-an-owed-row-is-not-written": (excerpts, "(r.excerpt_version is null\n\t\t       or (", "(false\n\t\t       or ("),
    "b-the-record-raises-no-freshness": (
        excerpts,
        "from document where recorded and unchecked\n",
        "from document where recorded and unchecked and false\n",
    ),
    "c-a-cleared-excerpt-is-empty-strings": (
        excerpts,
        "\t\tif excerpt, found := r.excerpts[target]; found {\n"
        "\t\t\tblockIDs[index], texts[index] = &excerpt.BlockID, &excerpt.Text\n\t\t}\n",
        "\t\texcerpt := r.excerpts[target]\n\t\tblockIDs[index], texts[index] = &excerpt.BlockID, &excerpt.Text\n",
    ),
    "d-the-step-ignores-a-queued-version": (excerpts, "\trecord.whole = record.whole || queued\n", ""),
    "e-planning-reports-nothing-queued": (
        planning,
        "\treturn replacement, read && !queued, queued, nil\n",
        "\treturn replacement, read && !queued, false, nil\n",
    ),
    "f-whole-only-while-the-owed-row-is-above-the-freshness": (
        excerpts,
        "\t       exists (select 1 from reference_excerpt_owed o where o.artifact_id = $1::text::uuid)\n",
        "\t       ` + documentOwedWhole(\"$1::text::uuid\") + `\n",
    ),
    "g-the-step-always-records-whole": (excerpts, "record.whole = record.whole || queued", "record.whole = true"),
}
for name, (path, old, new) in controls.items():
    before = (workspace / path).read_text()
    if before.count(old) != 1:
        sys.exit(f"{name}: the text to replace occurs {before.count(old)} times in {path}")
    after = before.replace(old, new)
    patch = difflib.unified_diff(before.splitlines(True), after.splitlines(True), "a/" + path, "b/" + path)
    (here / "controls" / (name + ".patch")).write_text("".join(patch))
print("\n".join(changed))
