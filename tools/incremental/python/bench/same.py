"""Whether both forms of the engine decide the same on the same records.

    same.py DIR [--plant]

One project is run until nothing runs. Then, for each edit below: the project with its store is put back as it was, the edit
is made, and one form runs; the same for the other form. What became of each stage, with the reason, and the bytes of all
outputs have to be the same. With --plant the library is told a wrong answer to one question, as it was before the edit, so
that it keeps old results; the comparison has to find that. Exit 0: all the same (without --plant), or found (with it).
"""
import json, os, pathlib, shutil, subprocess, sys

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import lp


def swap(path, old, new):
    text = path.read_text()
    assert text.count(old) >= 1, f"{old!r} is not in {path}"
    path.write_text(text.replace(old, new, 1))


def store_files(base, part):
    return sorted(path for path in (base / "cache").rglob("*") if path.is_file() and path.parent.name == part)


def lose_objects(root, base):
    for path in store_files(base, "objects"):
        path.unlink()


def cut_records(root, base):
    for path in store_files(base, "records")[:1]:
        path.write_bytes(path.read_bytes()[:-7])


EDITS = {
    "nothing": lambda root, base: None,
    "a helper's constant": lambda root, base: swap(root / "pipelib/helpers.py", "BASE = 7", "BASE = 5"),
    "a comment in the helpers": lambda root, base: swap(root / "pipelib/helpers.py", "BASE = 7", "BASE = 7  # seven"),
    "a stage's code": lambda root, base: swap(root / "pipeline.py", "float(value) * params.scale", "float(value) * params.scale + 1"),
    "a parameter's default": lambda root, base: swap(root / "pipeline.py", "factor: int = 2", "factor: int = 4"),
    "the number of mapped files": lambda root, base: swap(root / "pipeline.py", "groups: int = 4", "groups: int = 3"),
    "params.yaml": lambda root, base: (root / "params.yaml").write_text("demo/clean:\n  min_score: 0.5\n"),
    "an input file": lambda root, base: (root / "data/raw/scores.json").write_text('{"a": 1.0, "b": 2.0, "c": 5.0}'),
    "a new file in an input directory": lambda root, base: (root / "data/raw/parts/d.json").write_text("{}"),
    "a file that nothing declares": lambda root, base: (root / "config/extra.txt").write_text("other"),
    "an output is gone": lambda root, base: sorted((root / "data/demo").rglob("*merge*"))[0].unlink(),
    "an output was edited": lambda root, base: [p for p in sorted((root / "data/demo").rglob("*")) if p.is_file()][3].write_text("x"),
    "an output is gone, and the store lost its copies": lambda root, base: (
        lose_objects(root, base), sorted(p for p in (root / "data/demo").rglob("*") if p.is_file())[2].unlink()),
    "a file of records is cut": cut_records,
    "a variable that nothing declares": None,  # DEMO_LEVEL
}


def shape(ends):
    # The name of a damaged file and the like do not differ between the forms, so nothing is left out.
    return {unit: tuple(end) for unit, end in ends.items()}


def one(kind, base, saved, name, edit, more):
    shutil.rmtree(base)
    subprocess.run(["cp", "-a", str(saved), str(base)], check=True)
    root, ends = base / "a/project", base / "ends.json"
    if edit:
        edit(root, base)
    e = lp.env(kind, base / "home", {"LP_ENDS": str(ends), **more})
    if name.startswith("a variable"):
        e["DEMO_LEVEL"] = "2"
    how, _, done = lp.repro(e, root)
    return shape(json.loads(ends.read_text())), how, lp.outputs(root)


def main():
    base, plant = pathlib.Path(sys.argv[1]).resolve(), "--plant" in sys.argv
    names = list(EDITS) if not plant else ["a helper's constant", "nothing"]
    base.mkdir()
    base, saved = base / "run", base / "saved"
    root, e = lp.make("program", base)
    for _ in range(6):
        how, _, _ = lp.repro(e, root)
        if all(status != "ran" for status, _ in how.values()):
            break
    else:
        raise SystemExit("UNKNOWN: the project never came to rest")
    if plant:  # so that the library knows the answers from before the edit
        lp.repro(lp.env("library", base / "home", {"LP_PLANT": "1"}), root)
        assert (base / "cache/planted.json").exists(), "UNKNOWN: no fault was planted"
    subprocess.run(["cp", "-a", str(base), str(saved)], check=True)
    differ = 0
    for name in names:
        more = {}
        if plant:
            more["LP_PLANT"] = "1"
        a = one("program", base, saved, name, EDITS[name], {})
        b = one("library", base, saved, name, EDITS[name], more)
        assert a[1] and a[2] and set(a[1]) == set(b[1]), "UNKNOWN: nothing to compare"
        ran = sum(status == "ran" for status, _ in a[1].values()), sum(status == "ran" for status, _ in b[1].values())
        same = a == b
        differ += not same
        print(f"{'same  ' if same else 'DIFFER'} {name}: {ran[0]} and {ran[1]} of {len(a[1])} ran, {len(a[2])} files", flush=True)
        if not same:
            for unit in sorted(a[0].keys() | b[0].keys()):
                if a[0].get(unit) != b[0].get(unit):
                    print("    ", unit, a[0].get(unit), "|", b[0].get(unit))
                    break
            wrong = [path for path in a[2] if a[2][path] != b[2].get(path)]
            print("     outputs that differ:", len(wrong))
    print(f"{len(names)} edits, {differ} differ")
    return differ == 0 if not plant else differ == 1


if __name__ == "__main__":
    sys.exit(0 if main() else 1)
