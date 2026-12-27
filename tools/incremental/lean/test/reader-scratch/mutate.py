"""Which faults in the engine's places do the engine's own tests find? Each is planted in a copy of the engine."""

import os
import pathlib
import re
import shutil
import subprocess

FROM = pathlib.Path("/work/tmp/lean-close/reader/tools/incremental")
HERE = pathlib.Path("/work/tmp/lean-close/reader-scratch2")
COPY = HERE / "mut"
MUTANTS = {
    "none": None,
    "a shared list tells no unit the place": ("engine.rs", "knows.extend(places.iter().cloned());", "let _ = places;"),
    "no place is looked for in an output that is a text": ("engine.rs", "search.whole(text.as_bytes());", ""),
    "no place is looked for in the names and links of a directory": ("store.rs", "search.whole(bytes);", ""),
    "a whole path tells nobody the root": ("place.rs", "(is_whole || *name != ROOT)", "*name != ROOT"),
    "an output keeps its whole path": ("engine.rs", "Kept::Path(places.relative(path), content)", "Kept::Path(path.clone(), content)"),
    "the end of one file and the begin of the next count as one": ("store.rs", "search.begin();", ""),
    "a watched output is looked for below the root": ("plugin.rs", 'self.places.get(&path.place).map_or("", String::as_str)', '""'),
    "who reads from whom forgets the places": ("engine.rs", "&& let Some(at) = self.world.places().at(path)\n                    {\n                        made.insert(at, unit.to_owned());", "{\n                        let at = self.world.place(&path.path);\n                        made.insert(at, unit.to_owned());"),
    "an output that is put back may be outside its place": ("engine.rs", ".filter(|_| self.world.places().is_below(path))", ""),
    "what a unit of this build made is looked for below the root": ("today.rs", "self.world.places().at(output).is_some_and(|at| path.starts_with(at))", "path.starts_with(self.world.place(&output.path))"),
    "a plug-in that starts again may name other places": ("plugin.rs", "if before == (self.name.clone(), self.version.clone(), self.places.clone()) {", "if (&before.0, &before.1) == (&self.name, &self.version) {"),
    "an earlier output is handed over where it is below the root": ("engine.rs", "Before::Path(self.world.places().at(path)?)", "Before::Path(self.world.place(&path.path))"),
    "who else makes a path forgets the places": ("engine.rs", "let place = self.world.places().at(path)?;", "let place = self.world.place(&path.path);"),
}

env = os.environ | {"CARGO_TARGET_DIR": str(HERE / "target"), "CARGO_INCREMENTAL": "0", "CARGO_PROFILE_DEV_DEBUG": "0", "CARGO_PROFILE_TEST_DEBUG": "0"}
shutil.rmtree(COPY, ignore_errors=True)
for part in ("engine", "observer"):
    shutil.copytree(FROM / part, COPY / part, ignore=shutil.ignore_patterns("target", "reader.rs"))
shutil.copy(FROM / "cases.json", COPY)
for name, change in MUTANTS.items():
    if change:
        file, old, new = change
        path = COPY / "engine/src" / file
        text = path.read_text()
        if text.count(old) != 1:
            print(f"{name}: the text is there {text.count(old)} times", flush=True)
            continue
        path.write_text(text.replace(old, new))
    done = subprocess.run(["cargo", "test", "-j", "4", "--no-fail-fast", "--", "--test-threads", "4"], cwd=COPY / "engine", env=env, capture_output=True, text=True, check=False)
    out = done.stdout + done.stderr
    failed = sorted(set(re.findall(r"^test (\S+) \.\.\. FAILED", out, re.M)) | set(re.findall(r"^    (\w+)$", out, re.M)))
    built = "error: could not compile" not in out
    passed = sum(int(n) for n in re.findall(r"(\d+) passed", out))
    print(f"{name}: {'' if built else 'DOES NOT BUILD '}exit {done.returncode}, {passed} passed, failed: {failed}", flush=True)
    if not built:
        print("\n".join(line for line in out.splitlines() if line.startswith("error"))[:600], flush=True)
    if change:
        path.write_text(text)
shutil.rmtree(COPY)
