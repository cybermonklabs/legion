#!/usr/bin/env python3
import pathlib
import re
import subprocess
import tempfile


def main():
    private = pathlib.Path(__file__).resolve().parent
    root = pathlib.Path(tempfile.mkdtemp(prefix="common-tree-control.", dir=private))
    producer = root / "producer"
    consumer = root / "consumer"
    data = root / "data"
    out = root / "out"
    for directory in (producer, consumer, data, out):
        directory.mkdir()

    def git(place, *args, **kwargs):
        return subprocess.run(
            ["git", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", *args],
            cwd=place, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, **kwargs
        )

    def checked(place, *args):
        return git(place, *args, check=True).stdout.strip()

    checked(producer, "init", "-q")
    test_file = producer / "sample"
    test_file.write_text("old\n")
    checked(producer, "add", "sample")
    checked(producer, "commit", "-qm", "base")
    base = checked(producer, "rev-parse", "HEAD")
    checked(producer, "branch", "export-base", base)
    test_file.write_text("new\n")
    checked(producer, "add", "sample")
    checked(producer, "commit", "-qm", "candidate")
    candidate = checked(producer, "rev-parse", "HEAD")
    tree = checked(producer, "rev-parse", "HEAD^{tree}")
    (data / "candidate.commit").write_text(git(producer, "cat-file", "commit", candidate, check=True).stdout)
    patch = data / "candidate.patch"
    patch.write_text(git(producer, "diff", "--binary", "--full-index", base, candidate, check=True).stdout)
    checked(producer, "bundle", "create", str(data / "base.bundle"), "export-base")
    checked(consumer, "init", "-q")
    checked(consumer, "fetch", str(data / "base.bundle"), "export-base")
    checked(consumer, "switch", "--detach", base)
    assert checked(consumer, "hash-object", "-t", "commit", "-w", str(data / "candidate.commit")) == candidate
    assert git(consumer, "cat-file", "-e", tree).returncode != 0, "candidate tree was already visible"
    failed = git(consumer, "show", "-s", "--format=%P", candidate)
    print(f"old command exit={failed.returncode}: {failed.stderr.strip()}")
    assert failed.returncode != 0 and "unable to read tree" in failed.stderr
    driver = (private / "run-common-repair.sh").read_text()
    stage = re.search(r"(?ms)^use_stage\(\) \{\n.*?^\}$", driver)
    assert stage is not None
    parent_check = next(line for line in driver.splitlines() if "== \"$original\" ]]" in line)
    recovery = subprocess.run(
        ["bash", "-ec", "\n".join((
            'data=$1; out=$2; expected_head=$3; expected_tree=$4; original=$5',
            stage.group(), parent_check,
            'use_stage "$data/candidate.patch" "$expected_head" "$expected_tree"',
            '[[ $(cat sample) == new ]]',
        )), "control", str(data), str(out), candidate, tree, base],
        cwd=consumer, check=False,
    )
    print(f"corrected source stage exit={recovery.returncode} workspace={root}")
    assert recovery.returncode == 0


if __name__ == "__main__":
    main()
