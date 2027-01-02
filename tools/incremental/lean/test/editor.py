#!/usr/bin/env python3
"""Opens files of a small project as an editor does, after `leanplug` built it, with `editor/lake` in the place of `lake`.

    editor.py --work DIR --toolchain DIR --program LEANPLUG [--with NAME=VALUE]...

`lakeside` has to lie where the README builds it. The server of Lean gets the messages that an editor sends for an opened file,
once without leave to build the imports (`never`, as an editor does first) and once with it (`once`, "Restart File"). Each case says
what the editor shows and which modules were compiled meanwhile. This is no real editor. The control does the first case with the
`lake` of the toolchain: there the editor has to say that the imports are out of date. The variables `LAKE_REMOTE_EXEC...` of this
script, and those that --with gives, are in each build: then the modules compile on a build service. Exit status 0: every case holds,
and the control fails.
"""

import argparse
import json
import os
import pathlib
import re
import select
import shutil
import subprocess
import sys
import time

HERE = pathlib.Path(__file__).resolve().parent.parent
OUT_OF_DATE = "Imports are out of date"
FILES = {
    "lakefile.toml": 'name = "look"\ndefaultTargets = ["Look"]\n\n[[lean_lib]]\nname = "Look"\n\n[[lean_lib]]\nname = "Fast"\n'
    'precompileModules = true\nsrcDir = "quick"\n',
    "quick/Fast.lean": "def fast (n : Nat) : Nat := n + 1\n",
    "Look.lean": "import Look.A\nimport Look.B\nimport Look.C\n",
    "Look/A.lean": "def a : Nat := 1\n",
    "Look/B.lean": "import Look.A\ndef b : Nat := a + 1\n",
    "Look/C.lean": "import Init.Data.List.Basic\nimport Look.B\nimport Fast\ntheorem c : b = 2 := rfl\n#eval fast b\n",
}


class Editor:
    def __init__(self, options, name, lake):
        self.tree, self.store, home = (options.work / name / part for part in ("tree", "store", "home"))
        home.mkdir(parents=True)
        self.lake, self.program = lake, options.program
        self.env = {
            "HOME": str(home),
            "PATH": f"{lake.parent}:{options.toolchain}/bin:/usr/bin:/bin",
            "TOOLCHAIN": str(options.toolchain),
            "STORE": str(self.store),
            "LEANPLUG": str(options.program),
            "LAKESIDE": str(HERE / ".lake/build/bin/lakeside"),
            "FARSIDE": str(HERE / ".lake/build/bin/farside"),
        } | options.service
        for file, text in FILES.items():
            self.write(file, text)

    def write(self, name, text):
        (self.tree / name).parent.mkdir(parents=True, exist_ok=True)
        (self.tree / name).write_text(text)

    def build(self):
        """What `leanplug` compiles."""
        command = [str(self.program), "run", "--store", str(self.store), "--root", str(self.tree)]
        done = subprocess.run(command, env=self.env, text=True, capture_output=True, timeout=300)
        return sorted(re.findall(r"^ran +([^: ]+): ", done.stdout, re.M)) if done.returncode == 0 else done.stdout + done.stderr

    def oleans(self):
        """Each `.olean` with its place on disk and its time, which a compile changes."""
        lib = self.tree / ".lake/build/lib/lean"
        found = {file.relative_to(lib).with_suffix("").as_posix().replace("/", "."): file.stat() for file in lib.rglob("*.olean")}
        return {name: (stat.st_ino, stat.st_mtime_ns) for name, stat in found.items()}

    def open(self, file, mode):
        """What the editor shows for this file, and the modules that were compiled for it."""
        before, held = self.oleans(), b""
        server = subprocess.Popen([str(self.lake), "serve", "--", str(self.tree)], cwd=self.tree, env=self.env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)

        def send(**message):
            body = json.dumps({"jsonrpc": "2.0"} | message).encode()
            server.stdin.write(b"Content-Length: %d\r\n\r\n" % len(body) + body)
            server.stdin.flush()

        def read(until):
            nonlocal held
            while True:
                head, sep, rest = held.partition(b"\r\n\r\n")
                size = int(re.search(rb"Content-Length: (\d+)", head)[1]) if sep else 0
                if sep and len(rest) >= size:
                    held = rest[size:]
                    return json.loads(rest[:size])
                left = until - time.monotonic()
                more = os.read(server.stdout.fileno(), 65536) if left > 0 and select.select([server.stdout], [], [], left)[0] else b""
                if not more:
                    return None
                held += more

        shown, was_busy, until = [], False, time.monotonic() + 120
        send(id=1, method="initialize", params={"processId": os.getpid(), "rootUri": self.tree.as_uri(), "capabilities": {}})
        while (got := read(until)) is not None and got.get("id") != 1:
            pass
        send(method="initialized", params={})
        document = {"uri": (self.tree / file).as_uri(), "languageId": "lean4", "version": 1, "text": (self.tree / file).read_text()}
        send(method="textDocument/didOpen", params={"textDocument": document, "dependencyBuildMode": mode})
        while (got := read(until)) is not None:
            if got.get("method") == "textDocument/publishDiagnostics":
                shown = [one["message"] for one in got["params"]["diagnostics"]]
            if got.get("method") == "$/lean/fileProgress":
                busy = got["params"]["processing"]
                if was_busy and not busy or any(one.get("kind") == 2 for one in busy):
                    # what is still on its way for this file
                    until = time.monotonic() + 1
                was_busy = was_busy or bool(busy)
        server.kill()
        server.wait()
        after = self.oleans()
        return ("\n".join(shown) if was_busy else "UNKNOWN: the server never began with the file"), sorted(name for name in after if before.get(name) != after[name])


def main():
    options = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ("--work", "--toolchain", "--program"):
        options.add_argument(name, type=lambda path: pathlib.Path(path).resolve(), required=True)
    options.add_argument("--with", action="append", default=[], dest="more")
    options = options.parse_args()
    options.service = {name: value for name, value in os.environ.items() if name.startswith("LAKE_REMOTE_EXEC")}
    options.service |= dict(pair.split("=", 1) for pair in options.more)
    shutil.rmtree(options.work, ignore_errors=True)
    failed = []

    def case(what, is_right, got):
        print(f"{'holds ' if is_right else 'FAILED'} {what}" + ("" if is_right else f": {got}"))
        failed.extend([] if is_right else [what])

    one = Editor(options, "stand-in", HERE / "editor/lake")
    got = one.build()
    case("leanplug builds the project", got == ["Fast", "Look", "Look.A", "Look.B", "Look.C"], got)
    if options.service.get("LAKE_REMOTE_EXEC_LAZY") == "1":
        got = one.open("Look/C.lean", "never")
        case("the files of the build stayed on the service, so the editor says that the imports are out of date", OUT_OF_DATE in got[0] and not got[1], got)
        got = one.open("Look/C.lean", "once")
        case("with leave to build, those come that the file needs", got == ("3", ["Fast", "Look.A", "Look.B"]), got)
    got = one.open("Look/C.lean", "never")
    case("after a build the file shows its own result and nothing compiles", got == ("3", []), got)

    one.write("Look/A.lean", "def a : Nat := 1\ndef more : Nat := 5\n")
    got = one.open("Look/C.lean", "never")
    case("after an edit below it that nobody built, the editor says so and nothing compiles", OUT_OF_DATE in got[0] and not got[1], got)
    got = one.open("Look/C.lean", "once")
    case("with leave to build, only the edited module compiles, by leanplug", got == ("3", ["Look.A"]), got)
    got = one.build()
    case("leanplug has nothing left to compile", got == [], got)

    one.write("Look/A.lean", "def a : Nat := 2\n")
    got = one.open("Look/C.lean", "once")
    case("an edit that changes what the file gets shows in it", "3" not in got[0].split("\n") and "4" in got[0].split("\n") and got[1] == ["Look.A", "Look.B"], got)
    one.write("Look/A.lean", "def a : Nat := true\n")
    got = one.open("Look/C.lean", "once")
    case("an import that fails is shown with its error", "Look.A" in got[0] and "ype mismatch" in got[0], got)

    other = Editor(options, "control", options.toolchain / "bin/lake")
    other.build()
    got = other.open("Look/C.lean", "never")
    case("the control, Lake itself: the imports are out of date", OUT_OF_DATE in got[0], got)
    print(f"{len(failed)} failed")
    return bool(failed)


if __name__ == "__main__":
    sys.exit(main())
