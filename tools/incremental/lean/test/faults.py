#!/usr/bin/env python3
"""Builds `leanplug` with faults planted in it, which `run_edits.py --faults` turns on one at a time.

    faults.py --work DIR --out DIR [--jobs N]     the program as OUT/leanplug-faulty, from a copy of these sources in WORK
    faults.py --list                              the names of the faults, and what each does

The environment variable LEANPLUG_FAULT names the fault. Without it the program has none, and a test shows that too. A place that
is not in the sources any more makes this fail: a fault that is not planted would look like one that no test finds.
"""

import argparse
import os
import pathlib
import re
import shutil
import subprocess
import sys

CRATE = pathlib.Path(__file__).resolve().parent.parent

# The faults that are not one kind of keys: what each does, and where, as the file (of the plug-in, or of the engine), the text
# there, and what comes in its place
FAULTS = {
    "order": (
        "imports that change places change nothing",
        [("engine/used.rs", "        for (pair, passed) in moved() {\n", '        for (pair, passed) in moved().filter(|_| !crate::fault("order")) {\n')],
    ),
    "list": (
        "that a compile asked for the list of all modules counts for nothing",
        [("rule.rs", "Ok(Uses::Keys(Used { keys: groups, list }))", 'Ok(Uses::Keys(Used { keys: groups, list: list && !crate::fault("list") }))')],
    ),
    "member": (
        "a module that comes or goes counts only by what it gives",
        [
            ("rule.rs", "    } else {\n        let beginnings = prefixes(one.head.module)?;", '    } else if !crate::fault("member") {\n        let beginnings = prefixes(one.head.module)?;'),
            ("rule.rs", "list: list && ", 'list: list && !crate::fault("member") && '),
        ],
    ),
    "flags": ("an import line that gets `meta` or loses it changes nothing", [("rule.rs", "if then_meta != now_meta {", 'if then_meta != now_meta && !crate::fault("flags") {')]),
    "below": (
        "what is said of all that is below a module is always the same",
        [
            (
                "plug.rs",
                "fn below_text(below: &Below) -> Answer {\n",
                'fn below_text(below: &Below) -> Answer {\n        if crate::fault("below") {\n            return Answer::Found("the same".to_owned());\n        }\n',
            )
        ],
    ),
    "clash": (
        "the import takes any two declarations of one name together",
        [("heads.rs", 'refused.map(|all| names(all).join(", "))', 'refused.filter(|_| !crate::fault("clash")).map(|all| names(all).join(", "))')],
    ),
    "stale": (
        "what is below a module is what was there before the build",
        [
            (
                "heads.rs",
                "        self.settle(project, graph, nodes)?;\n        let is_simple",
                '        if crate::fault("stale") {\n            let all: Vec<usize> = (0..graph.nodes.len()).collect();\n            if self.settle(project, graph, &all).is_err() {\n                self.is_settled.fill(false);\n            }\n        }\n        self.settle(project, graph, nodes)?;\n        let is_simple',
            ),
            ("heads.rs", "        if self.is_settled[node] {\n", '        if self.is_settled[node] && !crate::fault("stale") {\n'),
        ],
    ),
    "settled": (
        "what is below a module is what was there when it was first looked at, though a module there compiled after that",
        [("heads.rs", 'if self.is_settled[node] && !crate::fault("stale") {', 'if self.is_settled[node] && !crate::fault("stale") && !crate::fault("settled") {')],
    ),
    "toolchain": (
        "a file of the toolchain that is written during a build is none",
        [("plug.rs", "self.shared.project.toolchain_files.written()?.display();", 'self.shared.project.toolchain_files.written().filter(|_| !crate::fault("toolchain"))?.display();')],
    ),
    "other-toolchain": (
        "a file of the toolchain with other bytes counts as the one that the manifest lists",
        [("toolchain.rs", "        (!self.changed.is_empty()).then(", '        (!self.changed.is_empty() && !crate::fault("other-toolchain")).then(')],
    ),
    "unsaid": (
        "a compile that read what its record does not say is kept by the record",
        [
            ("plug.rs", "            if is_of_imports {\n                all = Some(what);", '            if is_of_imports {\n                all = Some(what).filter(|_| !crate::fault("unsaid"));'),
            (
                "plug.rs",
                "if below.is_doubtful || locked(&self.heads).opens_a_sealed_one(&self.graph, node) {",
                'if !crate::fault("unsaid") && (below.is_doubtful || locked(&self.heads).opens_a_sealed_one(&self.graph, node)) {',
            ),
        ],
    ),
    "header": (
        "a file with the `module` header used nothing of its imports",
        [
            (
                "plug.rs",
                "        if self.graph.nodes[node].is_module {\n",
                '        if self.graph.nodes[node].is_module && crate::fault("header") {\n            return Ok(Uses::Keys(Used { keys: Vec::new(), list: false }));\n        }\n        if self.graph.nodes[node].is_module {\n',
            )
        ],
    ),
    "unvouched": (
        "what an import gives and nothing vouches for counts as the same",
        [
            (
                "plug.rs",
                "        let nodes = locked(&self.heads).unvouched(&self.graph, node, searched);\n",
                '        let mut nodes = locked(&self.heads).unvouched(&self.graph, node, searched);\n        if crate::fault("unvouched") {\n            nodes.clear();\n        }\n',
            ),
            ("rule.rs", "if before != Some(item.digest) || item.digest == UNVOUCHED {", 'if before != Some(item.digest) || (item.digest == UNVOUCHED && !crate::fault("unvouched")) {'),
        ],
    ),
    "inputs": (
        "the settings of a compile never change",
        [("plug.rs", "        Some(sha256(of.to_string().as_bytes()))\n", '        Some(if crate::fault("inputs") { "the same".to_owned() } else { sha256(of.to_string().as_bytes()) })\n')],
    ),
    "files": (
        "nothing is said of the files that a compile read by itself",
        [
            (
                "plug.rs",
                "        ran.asked = compiled.asked;\n",
                '        ran.asked = compiled.asked;\n        if crate::fault("files") {\n            ran.asked.retain(|one| !format!("{one:?}").contains("File("));\n        }\n',
            )
        ],
    ),
    "listings": (
        "nothing is said of the directories that a compile listed",
        [
            (
                "plug.rs",
                "        ran.asked = compiled.asked;\n",
                '        ran.asked = compiled.asked;\n        if crate::fault("listings") {\n            ran.asked.retain(|one| !format!("{one:?}").contains("Dir("));\n        }\n',
            )
        ],
    ),
    "rights": (
        "how a file can be opened never changes",
        [
            (
                "opens.rs",
                '    Answer::Found(format!("to read: {}, to write: {}", can(libc::R_OK), can(libc::W_OK)))\n',
                '    Answer::Found(if crate::fault("rights") { "the same".to_owned() } else { format!("to read: {}, to write: {}", can(libc::R_OK), can(libc::W_OK)) })\n',
            )
        ],
    ),
    "rights-beside": (
        "nobody notices that another module of the same build changed how a file can be opened, once it is decided who opened it",
        [("plug.rs", "Question::Own(kind, path) if kind == opens::OPENS => {\n", 'Question::Own(kind, path) if kind == opens::OPENS => {\n                if crate::fault("rights-beside") {\n                    return Given::Answer(opens::answer(&shared.project.root.join(path)));\n                }\n')],
    ),
    "denied": (
        "nothing is said of the files that a compile read by itself, nor of how they can be opened",
        [
            (
                "plug.rs",
                "        ran.asked = compiled.asked;\n",
                '        ran.asked = compiled.asked;\n        if crate::fault("denied") {\n            ran.asked.retain(|one| !["File(", "\\"opens\\""].iter().any(|what| format!("{one:?}").contains(what)));\n        }\n',
            )
        ],
    ),
    "programs": (
        "nothing is said of the programs that a compile started",
        [
            (
                "compile.rs",
                "            _ => {\n                missing.push(format!(\"no question stands for `{op}` of {path}\"));\n",
                '            "exec" if crate::fault("programs") => continue,\n            _ => {\n                missing.push(format!("no question stands for `{op}` of {path}"));\n',
            )
        ],
    ),
    "before": (
        "nobody notices that the rights to a directory changed while a compile ran",
        [("opens.rs", "        there.uid() == 0 || !self.changed(there)\n", '        there.uid() == 0 || !self.changed(there) || crate::fault("before")\n')],
    ),
    "during": (
        "nobody notices that a file changed while a compile ran",
        [
            (
                "engine/engine.rs",
                "        if !World::answers(question) {\n            return None;\n        }\n        let seen = held.seen.get(&note.question);\n",
                '        if !World::answers(question) || crate::fault("during") {\n            return None;\n        }\n        let seen = held.seen.get(&note.question);\n',
            )
        ],
    ),
    "late": (
        "nobody notices that anything a compile looked at changed while it ran, nor the rights to it, and what it did not find is asked for once it has ended",
        [
            (
                "compile.rs",
                "                    Asked::Got(Question::File(name), nothing)\n",
                '                    if crate::fault("late") { Asked::Alone(Question::File(name)) } else { Asked::Got(Question::File(name), nothing) }\n',
            ),
            ("compile.rs", "if is_absent && !began.is_missing_as_before(&name) {", 'if is_absent && !began.is_missing_as_before(&name) && !crate::fault("late") {'),
            ("compile.rs", "if !is_absent && !began.opens_as_before(&name) {", 'if !is_absent && !began.opens_as_before(&name) && !crate::fault("late") {'),
            ("engine/engine.rs", '        if !World::answers(question) || crate::fault("during") {\n', '        if !World::answers(question) || crate::fault("during") || crate::fault("late") {\n'),
        ],
    ),
    "unlooked": (
        "nobody looks once more, at the end of a build, at what the compiles looked at",
        [("main.rs", "    engine.look_back();\n", '    if !leanplug::fault("unlooked") {\n        engine.look_back();\n    }\n')],
    ),
    "all-again": (
        "a module that ran in a build is decided once more in it by its record alone, as one that did not",
        [("engine/engine.rs", "let own = self.ran_already(&unit.unit, withdrawn);", 'let own = if crate::fault("all-again") { None } else { self.ran_already(&unit.unit, withdrawn) };')],
    ),
    "answered": (
        "a module that ran in a build does not start again in it for what the plug-in answers, whatever that rests on",
        [("engine/engine.rs", "                    && below(unit, number).into_iter().any(&mut others_make)\n", '                    && !crate::fault("answered")\n                    && below(unit, number).into_iter().any(&mut others_make)\n')],
    ),
    "leftover": (
        "what a second compile in one build made counts as what a build from nothing makes, whatever the first one left",
        [("engine/engine.rs", "self.left.as_ref().and_then(|left| left.get(&unit))\n", 'self.left.as_ref().and_then(|left| left.get(&unit)).filter(|_| !crate::fault("leftover"))\n')],
    ),
    "unread": (
        "a file of the build directory that nobody can read counts as whole",
        [("engine/world.rs", "            Err(unread) => Err(unread),\n", '            Err(_) if crate::fault("unread") => Ok(true),\n            Err(unread) => Err(unread),\n')],
    ),
    "code": (
        "nothing is said of the native code that a compile loads",
        [
            (
                "plug.rs",
                "            let loads = self.loads.get(&node).into_iter().flat_map(|loads| loads.iter());\n",
                '            let loads = self.loads.get(&node).into_iter().flat_map(|loads| loads.iter()).filter(|_| !crate::fault("code"));\n',
            )
        ],
    ),
    "native": (
        "what a step of native code does never changes",
        [
            (
                "plug.rs",
                "        native::identity(&self.project, &self.steps[step]).map_or(",
                '        if crate::fault("native") {\n            return Answer::Found("the same".to_owned());\n        }\n        native::identity(&self.project, &self.steps[step]).map_or(',
            )
        ],
    ),
    "gone": (
        "the files of a module that left the project stay where Lean finds them",
        [("main.rs", "    engine.clear_gone(&gone)?;\n", '    if !leanplug::fault("gone") {\n        engine.clear_gone(&gone)?;\n    }\n')],
    ),
    "early": (
        "a unit goes out as soon as what it needs is settled, though a unit that makes what it reads is not decided",
        [
            (
                "engine/plan.rs",
                "            let reads = reads.get(&self.all[no].unit.unit).into_iter().flatten();\n",
                '            let reads = reads.get(&self.all[no].unit.unit).into_iter().flatten().filter(|_| !crate::fault("early"));\n',
            )
        ],
    ),
    "guessed-project": (
        "a run that began with another project than the one that Lake loads goes on",
        [("plug.rs", "if self.0.project.said() != project.said() {", 'if self.0.project.said() != project.said() && !crate::fault("guessed-project") {')],
    ),
    "guessed-sources": (
        "a run that began with other sources or other imports goes on",
        [("plug.rs", "if !self.0.graph.is_same(graph) {", 'if !self.0.graph.is_same(graph) && !crate::fault("guessed-sources") {')],
    ),
    "guessed-long": (
        "a run goes on to the gate with a project of which it is known that Lake loads another one",
        [("plug.rs", "        if let Some(first) = &mut self.first\n", '        if let Some(first) = self.first.as_mut().filter(|_| !crate::fault("guessed-long"))\n')],
    ),
    "guessed-names": (
        "a run that began with other modules than those that Lake loads goes on",
        [
            ("plug.rs", '&& !crate::fault("guessed-project") {', '&& !crate::fault("guessed-project") && !crate::fault("guessed-names") {'),
            ("plug.rs", '&& !crate::fault("guessed-sources") {', '&& !crate::fault("guessed-sources") && !crate::fault("guessed-names") {'),
        ],
    ),
    "guessed-toolchain": (
        "a run goes on where a file of the toolchain was written while Lake loaded the project",
        [("plug.rs", "self.0.project.toolchain_files.found_another() {", 'self.0.project.toolchain_files.found_another().filter(|_| !crate::fault("guessed-toolchain")) {')],
    ),
    "guessed-toolchain-unseen": (
        "the same, and at the end of the run nobody sees that either, so what compiled is taken for a result of the old toolchain",
        [
            ("plug.rs", '!crate::fault("guessed-toolchain")) {', '!crate::fault("guessed-toolchain") && !crate::fault("guessed-toolchain-unseen")) {'),
            ("plug.rs", '.filter(|_| !crate::fault("toolchain"))?', '.filter(|_| !crate::fault("toolchain") && !crate::fault("guessed-toolchain-unseen"))?'),
        ],
    ),
    "guessed-toolchain-before": (
        "a run goes on where a file of the toolchain was written since the run before, though Lake says so and the file does",
        [
            ("plug.rs", '&& !crate::fault("guessed-project") && !crate::fault("guessed-names") {', '&& !crate::fault("guessed-project") && !crate::fault("guessed-names") && !crate::fault("guessed-toolchain-before") {'),
            ("plug.rs", '&& !crate::fault("guessed-toolchain-unseen")) {', '&& !crate::fault("guessed-toolchain-unseen") && !crate::fault("guessed-toolchain-before")) {'),
        ],
    ),
    "late-tools": (
        "before what a step made is recorded nobody finds once more what its C compiler is",
        [("native.rs", "let is_another = project.native", 'let is_another = !crate::fault("late-tools") && project.native')],
    ),
    "guessed-tools": (
        "what the C compiler is is not found once more after Lake has loaded the project",
        [("plug.rs", "if native::was_another(project) {", 'if !crate::fault("guessed-tools") && native::was_another(project) {')],
    ),
    "guessed-asked": (
        "what a run found with the tools of its guess after the load counts once it has started over",
        [("native/cc.rs", "is_none_or(|(of, at)| of == tools", 'is_none_or(|(of, at)| crate::fault("guessed-asked") || of == tools')],
    ),
    "guessed-has": (
        "a run goes on where the source of a module came that Lake does not name",
        [("plug.rs", "(project.has(module) != *has).then(", '(project.has(module) != *has && !crate::fault("guessed-has")).then(')],
    ),
    "guessed-looks": (
        "a run goes on whatever was written while Lake loaded the project",
        [
            ("plug.rs", '&& !crate::fault("guessed-sources") &&', '&& !crate::fault("guessed-sources") && !crate::fault("guessed-looks") &&'),
            ("engine/engine.rs", "self.world.found_another(true, |_, _| false) {", 'self.world.found_another(true, |_, _| false).filter(|_| !crate::fault("guessed-looks")) {'),
        ],
    ),
}

# The kinds of keys of which each can be deaf: it says that nothing changed under the keys of one kind. The numbers are those
# of `contrib::kind`. The others are no kinds of items, or no edit can show them, and only `tests/rule.rs` holds them:
# - no compile of this Lean asks for CODE, and none finds an array that it can't search, for which there is the key SEARCH;
# - what a scope brings (SCOPE), what a module gives beside its declarations (EXTRA), and a name that Lean derives from a constant
#   are always asked for in another way too: by who reads the scope's entries, and with the constant itself.
KINDS = ("CONST", "RESOLVE", "NAMESPACE", "ENTRY", "MODULE_ENTRIES", "HEADER", "INSTANCES", "SPEC", "WHOLE", "TABLES")

IN_ITEM = "    fn item(&mut self, view: u8, key: &Key, then: Option<Digest>, now: Option<Digest>) -> Result<()> {\n"
DEAF = """        if crate::deaf() == Some(key.kind) {
            return Ok(());
        }
"""
ENGINE_LIB = """
/// The fault that a test turns on, or none.
pub static FAULT: std::sync::LazyLock<String> =
    std::sync::LazyLock::new(|| std::env::var("LEANPLUG_FAULT").unwrap_or_default());

/// Whether a test turned this fault on.
pub fn fault(name: &str) -> bool {
    *FAULT == name
}
"""
LIB = """
pub use incremental::fault;

/// The kind of keys of which nothing ever changes, or none.
pub fn deaf() -> Option<u8> {
    use contrib::kind;
    match incremental::FAULT.strip_prefix("deaf-")? {
ARMS        other => panic!("there is no kind {other}"),
    }
}
"""

OF_SURROUNDINGS = {"rights", "rights-beside", "denied", "programs", "before", "during", "late", "unlooked", "all-again", "answered", "leftover", "unread", "settled"}

# What is compared before anything that stays is done, and the order of the decisions. `gate.py` shows that a test finds each.
OF_GATE = {name for name in FAULTS if name.startswith("guessed-")} | {"early", "late-tools"}


def names():
    """Each fault, and what it does."""
    return {name: what for name, (what, _) in FAULTS.items()} | {f"deaf-{kind.lower()}": f"nothing ever changes under a key of the kind {kind}" for kind in KINDS}


def controls(command):
    """The program that `main` made, once with each fault, as `run_edits.py` and `walks.py` take a control. No edit touches the
    toolchain, starts a program or changes an access right: with those two faults of the toolchain `toolchain.py` has to fail,
    and with those in `OF_SURROUNDINGS` the cases of `surroundings.py` that name them. Those in `OF_GATE` are for `gate.py`."""
    return [(name, f"LEANPLUG_FAULT={name} {command}") for name in names() if "toolchain" not in name and name not in OF_SURROUNDINGS | OF_GATE] if command else []


def plant(root):
    """Plants all faults in the sources of the plug-in and of the engine below this directory."""
    files = {path.name: path for path in (root / "lean/src").glob("*.rs")} | {f"engine/{path.name}": path for path in (root / "engine/src").glob("*.rs")}
    files |= {f"native/{path.name}": path for path in (root / "lean/src/native").glob("*.rs")}
    texts = {name: path.read_text() for name, path in files.items()}
    places = [(file, old, new) for _, all_of in FAULTS.values() for file, old, new in all_of] + [("rule.rs", IN_ITEM, IN_ITEM + DEAF)]
    for file, old, new in places:
        if texts[file].count(old) != 1:
            sys.exit(f"{file} has this {texts[file].count(old)} times, so no fault can be planted there:\n{old}")
        texts[file] = texts[file].replace(old, new)
    arms = "".join(f'        "{kind.lower()}" => Some(kind::{kind}),\n' for kind in KINDS)
    texts["lib.rs"] += LIB.replace("ARMS", arms)
    texts["engine/lib.rs"] += ENGINE_LIB
    known = {name for name in re.findall(r'(?:crate|leanplug)::fault\("([\w-]+)"\)', "".join(texts.values()))}
    if known != FAULTS.keys():
        sys.exit(f"these faults have no place, or no name: {sorted(known ^ FAULTS.keys())}")
    for name, text in texts.items():
        if files[name].read_text() != text:
            files[name].write_text(text)


def copied(work):
    """A copy of these sources below this directory with all faults planted, and where its programs go."""
    copy = work / "incremental"
    shutil.rmtree(copy, ignore_errors=True)
    # the crate needs the engine and what that is built from
    shutil.copytree(CRATE.parent, copy, ignore=shutil.ignore_patterns("target", ".lake", ".codegraph", "test"))
    plant(copy)
    return copy, work / "target"


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--list", action="store_true")
    parser.add_argument("--work")
    parser.add_argument("--out")
    parser.add_argument("--jobs", default="2")
    options = parser.parse_args()
    if options.list:
        print("\n".join(f"{name}: {what}" for name, what in names().items()))
        return
    if not options.work or not options.out:
        parser.error("--work and --out are needed")
    work, out = pathlib.Path(options.work).resolve(), pathlib.Path(options.out).resolve()
    copy, target = copied(work)
    subprocess.run(["cargo", "build", "--release", f"-j{options.jobs}"], cwd=copy / "lean", env=os.environ | {"CARGO_TARGET_DIR": str(target)}, check=True)
    out.mkdir(parents=True, exist_ok=True)
    shutil.copy2(target / "release/leanplug", out / "leanplug-faulty.new")
    (out / "leanplug-faulty.new").rename(out / "leanplug-faulty")
    print(f"{out}/leanplug-faulty, with {len(names())} faults")


if __name__ == "__main__":
    main()
