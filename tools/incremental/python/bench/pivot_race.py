"""pivot_race.py: an edit of a source file right after Pivot has read the project, before anybody else looks at it.

As a command it is `pivot`, with that edit where LP_EDIT names a root. `pivot_race.py check TIMES` runs it in each form: runs
until nothing runs, one run with the edit in it, one run with nothing changed. Then all outputs have to be those of a new
project with the edited files. Two stages are of interest: demo/left (its code is a fingerprint) and demo/by_files (its code
is a list of files, `@no_fingerprint`).
"""
import importlib, os, pathlib, sys

EDITS = {"pipelib/helpers.py": ("BASE = 7", "BASE = 5"), "pipelib/filecode.py": ("K = 1", "K = 2")}


def edit(root):
    for name, (old, new) in EDITS.items():
        path = pathlib.Path(root) / name
        text = path.read_text()
        assert old in text
        path.write_text(text.replace(old, new, 1))


def command():
    from pivot.cli import _console_main

    discovery = importlib.import_module("pivot.discovery")
    found, done = discovery.discover_pipeline, []

    def discover_pipeline(*args, **kwargs):
        pipeline = found(*args, **kwargs)
        if "LP_EDIT" in os.environ and not done:
            done.append(1)
            edit(os.environ["LP_EDIT"])
        return pipeline

    discovery.discover_pipeline = discover_pipeline
    for module in list(sys.modules.values()):
        if getattr(module, "__name__", "").startswith("pivot") and vars(module).get("discover_pipeline") is found:
            module.discover_pipeline = discover_pipeline
    sys.argv[0] = "pivot"
    _console_main()


STAGE = '''
@stage
@no_fingerprint(code_deps=["pipelib/filecode.py"])
def by_files(rows: dict[str, float]) -> dict[str, float]:
    """Its code is a list of files."""
    return {key: value * filecode.K for key, value in rows.items()}


with Pipeline("demo") as pipeline:
'''


def check(times):
    import shutil, tempfile

    import lp

    def project(kind, base):
        root, e = lp.make(kind, base)
        text = (root / "pipeline.py").read_text()
        text = text.replace("from pipelib import helpers, late", "from pipelib import filecode, helpers, late")
        text = text.replace("from pivot import Pipeline,", "from pivot import Pipeline, no_fingerprint,")
        text = text.replace('with Pipeline("demo") as pipeline:\n', STAGE.lstrip("\n"), 1)
        text = text.replace("    planned = plan(", "    by_files(cleaned.rows)\n    planned = plan(", 1)
        (root / "pipeline.py").write_text(text)
        (root / "pipelib/filecode.py").write_text("K = 1\n")
        return root, e

    me = [lp.VENV / "python", pathlib.Path(__file__).resolve()]
    for kind in ("today", "program", "library"):
        for _ in range(times):
            with tempfile.TemporaryDirectory() as name:
                root, e = project(kind, pathlib.Path(name) / "old")
                for _ in range(5):
                    how, _, _ = lp.repro(e, root, command=me)
                    if all(status != "ran" for status, _ in how.values()):
                        break
                else:
                    raise SystemExit("UNKNOWN: it never came to rest")
                third, _, _ = lp.repro(e | {"LP_EDIT": str(root)}, root, command=me)
                assert (root / "pipelib/filecode.py").read_text() == "K = 2\n", "UNKNOWN: the edit was not made"
                fourth, _, _ = lp.repro(e, root, command=me)
                new, other = project(kind, pathlib.Path(name) / "new")
                edit(new)
                lp.repro(other, new, command=me)
                now, whole = lp.outputs(root), lp.outputs(new)
                differ = sorted(path for path in now.keys() | whole.keys() if now.get(path) != whole.get(path))
                count = [sum(status == "ran" for status, _ in one.values()) for one in (third, fourth)]
                of = {unit: (third[unit][0], *fourth[unit]) for unit in ("demo/left", "demo/by_files")}
                print(f"{kind:8} {'right' if not differ else 'WRONG'}: ran {count[0]}, then {count[1]}; {of}; differ: {differ[:4]}", flush=True)


if __name__ == "__main__":
    if sys.argv[1:2] == ["check"]:
        sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
        check(int(sys.argv[2]))
    else:
        command()
