"""crash.py DIR ROUNDS: what is left when a process is killed (SIGKILL) in the middle of a first run, and when two run at once.

After each kill the other form of the engine goes on from that store, and all outputs have to be those of a run that nobody
disturbed. At the end one output is changed on purpose, which the same comparison has to find.
"""
import os, pathlib, shutil, signal, subprocess, sys, time

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))
import lp


def alive(home):
    """The processes of this project's runs, by their HOME."""
    found = []
    for one in pathlib.Path("/proc").glob("[0-9]*"):
        try:
            if f"HOME={home}".encode() in (one / "environ").read_bytes().split(b"\0"):
                found.append((int(one.name), (one / "cmdline").read_bytes().replace(b"\0", b" ").decode()[:90]))
        except OSError:
            continue
    return found


def start(e, root):
    return subprocess.Popen(
        [str(lp.VENV / "pivot"), "repro", "--jsonl"], cwd=root, env=e, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)


def main():
    base, rounds = pathlib.Path(sys.argv[1]).resolve(), int(sys.argv[2])
    base.mkdir(parents=True)
    root, e = lp.make("program", base / "whole")
    lp.repro(e, root)
    whole = lp.outputs(root)
    assert len(whole) == 35, f"UNKNOWN: {len(whole)} outputs"
    wrong = 0
    for form, victim in (("program", "Pivot"), ("program", "engine"), ("library", "Pivot"), ("today", "Pivot")):
        for number in range(rounds):
            place = base / f"{form}-{victim}-{number}"
            root, e = lp.make(form, place)
            process = start(e, root)
            time.sleep(0.9 + 1.7 * number / max(rounds - 1, 1))
            pid = process.pid
            if victim == "engine":
                pid = next((pid for pid, line in alive(place / "home") if line.startswith(str(lp.ENGINE))), None)
            if pid is None or process.poll() is not None:
                print(f"UNKNOWN: {form}, {victim}, round {number}: it had not begun or had ended")
                process.communicate()
                continue
            os.kill(pid, signal.SIGKILL)
            until = time.monotonic() + 10
            while alive(place / "home") and time.monotonic() < until:
                time.sleep(0.05)
            left = alive(place / "home")
            for pid, _ in left:
                os.kill(pid, signal.SIGKILL)
            process.communicate()
            other = {"program": "library", "library": "program", "today": "today"}[form]
            before = lp.outputs(root)
            how, _, _ = lp.repro(lp.env(other, place / "home"), root)
            again = sum(status == "ran" for status, _ in lp.repro(lp.env(other, place / "home"), root)[0].values())
            ran = sum(status == "ran" for status, _ in how.values())
            same = lp.outputs(root) == whole
            wrong += not same
            now = lp.outputs(root)
            for path in sorted(now.keys() | whole.keys()):
                if now.get(path) != whole.get(path):
                    was = "there before that run" if path in before else "not there before that run"
                    text = (root / path).read_bytes()[:60] if path in now else b""
                    print(f"     {path}: {'too much' if path not in whole else 'missing' if path not in now else 'other bytes'}, {was}, {text!r}")
            print(f"{form}: {victim} killed after {0.9 + 1.7 * number / max(rounds - 1, 1):.2f} s; {len(left)} processes left after 10 s {[line for _, line in left][:2]}; "
                  f"then the {other}: {ran} of {len(how)} ran, then {again}, outputs {'as in a whole run' if same else 'DIFFER'}", flush=True)
    if "--kills" in sys.argv:
        print("outputs that differ from a whole run:", wrong)
        return wrong == 0
    # Two at once in one project.
    for first, second in (("program", "program"), ("library", "library"), ("library", "program"), ("program", "library")):
        place = base / f"both-{first}-{second}"
        root, e = lp.make(first, place)
        a = start(e, root)
        time.sleep(1.2)
        b = start(lp.env(second, place / "home"), root)
        (_, said_b), (_, said_a) = b.communicate(), a.communicate()
        same = lp.outputs(root) == whole
        wrong += not same
        word = [line for line in (said_a + said_b).splitlines() if "another engine" in line]
        print(f"one project, {first} and {second} at once: exits {a.returncode} and {b.returncode}, {word[:1]}, "
              f"outputs {'as in a whole run' if same else 'DIFFER'}", flush=True)
    # Two projects with one store, at once.
    for first, second in (("library", "library"), ("library", "program")):
        made = []
        for name, form in (("one", first), ("two", second)):
            root, e = lp.make(form, base / f"store-{first}-{second}" / name)
            lp.sh(e, root, lp.VENV / "pivot", "config", "set", "cache.dir", base / f"store-{first}-{second}" / "cache")
            made.append((root, e))
        both = [start(e, root) for root, e in made]
        ends = [one.communicate() and one.returncode for one in both]
        same = all(lp.outputs(root) == whole for root, _ in made)
        wrong += not same
        rested = [sum(status == "ran" for status, _ in lp.repro(e, root)[0].values()) for root, e in made]
        print(f"one store, two projects, {first} and {second} at once: exits {ends}, outputs {'as in a whole run' if same else 'DIFFER'}, "
              f"then {rested} ran", flush=True)
    # The engine is replaced by another file while it runs: written over, or put in its place by a rename.
    for form, how in (("library", "written over"), ("library", "renamed over"), ("program", "written over"), ("program", "renamed over")):
        place = base / f"upgrade-{form}-{how.replace(' ', '-')}"
        root, e = lp.make(form, place)
        name, source = ("LP_LIB", lp.D / "bin/incremental_python.so") if form == "library" else ("PIVOT_INCREMENTAL_ENGINE", lp.ENGINE)
        copy = place / source.name
        shutil.copy(source, copy)
        process = start(e | {name: str(copy)}, root)
        time.sleep(1.5)
        try:
            if how == "written over":
                shutil.copyfile(source, copy)
            else:
                shutil.copy(source, place / "new")
                os.replace(place / "new", copy)
            done = "done"
        except OSError as error:
            done = f"refused ({error.strerror})"
        process.communicate()
        for pid, _ in alive(place / "home"):
            os.kill(pid, signal.SIGKILL)
        print(f"{form}, {how} while it runs: {done}; Pivot's exit {process.returncode}", flush=True)
    root = made[1][0]
    next(path for path in sorted((root / "data/demo").rglob("*")) if path.is_file()).write_text("another")
    print("a changed output is found:", lp.outputs(root) != whole)
    print("outputs that differ from a whole run:", wrong)
    return wrong == 0 and lp.outputs(root) != whole


if __name__ == "__main__":
    sys.exit(0 if main() else 1)
