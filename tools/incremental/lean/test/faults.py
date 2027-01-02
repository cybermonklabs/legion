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
    "state": (
        "what is below a module is the same whether that one has the `module` header or may be strict",
        [
            ("plug.rs", "let header = if node.is_module {", 'let header = if node.is_module && !crate::fault("state") {'),
            ("plug.rs", "let strict = if node.is_strict {", 'let strict = if node.is_strict && !crate::fault("state") {'),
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
    "heartbeats": (
        "a compile that ran out of heartbeats is kept by its record",
        [
            (
                "plug.rs",
                '                wrong::HEARTBEATS => (true, "it ran out of heartbeats"),\n',
                '                wrong::HEARTBEATS if crate::fault("heartbeats") => continue,\n                wrong::HEARTBEATS => (true, "it ran out of heartbeats"),\n',
            )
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
        [("plug.rs", "Question::Own(kind, path) if kind == opens::OPENS => {\n", 'Question::Own(kind, path) if kind == opens::OPENS => {\n                if crate::fault("rights-beside") {\n                    return resting(opens::answer(&shared.project.root.join(path)), Vec::new());\n                }\n')],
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
    "by-name": (
        "nobody notices that a file changed while a compile ran where the compile named it otherwise: by a hard link or by a link on the way",
        [
            (
                "engine/world.rs",
                "        let _span = Span::new(Class::Look);\n        // Each of these is the same for as long as this process runs.\n",
                '        let _span = Span::new(Class::Look);\n        if crate::fault("by-name") && path_of(question).is_some_and(|path| {\n            let (at, root) = (self.place(path), self.root());\n            let real = at.canonicalize().or_else(|_| at.parent().unwrap_or(&at).canonicalize());\n            let is_linked = real.is_ok_and(|real| !at.starts_with(&real));\n            at.starts_with(root) && (is_linked || fs::metadata(&at).is_ok_and(|there| there.is_file() && there.nlink() > 1))\n        }) {\n            return Since::Same;\n        }\n        // Each of these is the same for as long as this process runs.\n',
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
            ("compile.rs", "if matches!(as_read, Some(AsRead::Other)) {", 'if matches!(as_read, Some(AsRead::Other)) && !crate::fault("late") {'),
            ("engine/engine.rs", '        if !World::answers(question) || crate::fault("during") {\n', '        if !World::answers(question) || crate::fault("during") || crate::fault("late") {\n'),
        ],
    ),
    "own-writes": (
        "what a compile wrote counts as its own whatever another one did there, so nothing is said of the write and nobody notices the change",
        [
            ("compile.rs", '            "readdir" => (2, name),\n', '            "readdir" => (2, name),\n            "create" if crate::fault("own-writes") => continue,\n'),
            ("engine/engine.rs", '        if !World::answers(question) || crate::fault("during") || crate::fault("late") {\n', '        if !World::answers(question) || crate::fault("during") || crate::fault("late") || crate::fault("own-writes") {\n'),
        ],
    ),
    "unlooked": (
        "nobody looks once more, at the end of a build, at what the compiles looked at",
        [("main.rs", "    engine.look_back();\n", '    if !leanplug::fault("unlooked") {\n        engine.look_back();\n    }\n')],
    ),
    "meanwhile": (
        "nobody says that something which a module read changed while it compiled",
        [("engine/say.rs", "        News::Nothing => return None,\n", '        News::Nothing => return None,\n        News::Meanwhile { .. } if crate::fault("meanwhile") => return None,\n')],
    ),
    "not-opened": (
        "a run says that something changed at a path where a module could not open what is there",
        [
            ("engine/engine.rs", "        note.answer == Answer::Absent && now == Some(", '        note.answer == Answer::Absent && !crate::fault("not-opened") && now == Some('),
            ("engine/engine.rs", "        let is_known = note.answer != Answer::Absent;\n", '        let is_known = note.answer != Answer::Absent || crate::fault("not-opened");\n'),
        ],
    ),
    "failed-saw": (
        "a run says of a module that failed that all changed which it sees of what is below it",
        [("engine/engine.rs", "                    (Rc::new(Record { sees, ..", '                    let sees = sees.filter(|_| !crate::fault("failed-saw"));\n                    (Rc::new(Record { sees, ..')],
    ),
    "own-doing": (
        "nobody notices that a module may have written what it had read",
        [("compile.rs", "                wrote_unsaid = true;\n", '                wrote_unsaid = !crate::fault("own-doing");\n')],
    ),
    "all-again": (
        "a module that ran in a build is decided once more in it by its record alone, as one that did not",
        [("engine/engine.rs", "let own = self.ran_already(&unit.unit, withdrawn);", 'let own = if crate::fault("all-again") { None } else { self.ran_already(&unit.unit, withdrawn) };')],
    ),
    "answered": (
        "a module that ran in a build does not start again in it for what the plug-in answers, whatever that rests on",
        [("engine/engine.rs", "Question::Own(..) => grounds.have(number, |", 'Question::Own(..) => !crate::fault("answered") && grounds.have(number, |')],
    ),
    "leftover": (
        "what a second compile in one build made counts as what a build from nothing makes, whatever the first one left",
        [("engine/engine.rs", "self.wrote_first.as_ref().and_then(|wrote| wrote.get(&unit))\n", 'self.wrote_first.as_ref().and_then(|wrote| wrote.get(&unit)).filter(|_| !crate::fault("leftover"))\n')],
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
                "            let loads = || self.loads.get(&node).into_iter().flat_map(|loads| loads.iter());\n",
                '            let loads = || self.loads.get(&node).into_iter().flat_map(|loads| loads.iter()).filter(|_| !crate::fault("code"));\n',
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
    "nolook": (
        "a file at the place of an output that a result left counts as left by it without the look whether it is still as it was",
        [
            (
                "engine/engine.rs",
                "        let Some(at) = places.at(path).filter(|_| places.is_below(path)) else { return false };\n        let can_be_its",
                '        let Some(at) = places.at(path).filter(|_| places.is_below(path)) else { return false };\n        if crate::fault("nolook") && (at.exists() || at.is_symlink()) {\n            return true;\n        }\n        let can_be_its',
            )
        ],
    ),
    "allgone": (
        "every unit of the store counts as gone, also one that the project has",
        [("main.rs", "store.units().filter(|unit| !plugin.has(unit))", 'store.units().filter(|unit| leanplug::fault("allgone") || !plugin.has(unit))')],
    ),
    "copies": (
        "the old outputs stay until the new ones come, and each is copied over what is there, also through a link, in place of a rename",
        [
            ("compile.rs", "        files.clear()?;\n", '        if !crate::fault("copies") {\n            files.clear()?;\n        }\n'),
            (
                "compile.rs",
                "    if let Ok(after) = renamed(staged, file) {\n",
                '    if crate::fault("copies") {\n        std::fs::copy(staged, file).map_err(|error| on(file, error))?;\n        gone(staged)?;\n        return Ok(std::fs::symlink_metadata(file).ok());\n    }\n    if let Ok(after) = renamed(staged, file) {\n',
            )
        ],
    ),
    "lakefile-unsaid": (
        "a lakefile that changed while the run had it loaded is not said",
        [("main.rs", "    if !changed.is_empty() {\n", '    if !changed.is_empty() && !leanplug::fault("lakefile-unsaid") {\n')],
    ),
    "lakefile-said": (
        "each file that Lake loaded the project from is said to have changed",
        [("project.rs", "digest_of(path).1 != *then)", 'digest_of(path).1 != *then || crate::fault("lakefile-said"))')],
    ),
    "lakefile-made": (
        "a file of the root that was not there before the load, and that the load wrote, is said to have changed",
        [("project.rs", "at == path && then.is_some()", 'at == path && (then.is_some() || crate::fault("lakefile-made"))')],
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

# The faults that only `gone.py` finds: no edit of a project's sources puts a person's file at the place of an output, or
# takes away a file of a unit that the project has
OF_GONE = {"nolook", "allgone"}
# the one that only `links.py` finds, as no edit puts a link at the place of an output,
OF_LINKS = {"copies"}
# and those that only `midrun.py` finds: they change only what a run says of its lakefile, and no end of a build
OF_MIDRUN = {"lakefile-unsaid", "lakefile-said", "lakefile-made"}
OF_SURROUNDINGS = {"state", "by-name", "own-writes", "rights", "rights-beside", "denied", "programs", "before", "during", "late", "unlooked", "meanwhile", "own-doing", "not-opened", "failed-saw", "all-again", "answered", "leftover", "unread", "settled", "heartbeats"}


def names():
    """Each fault, and what it does."""
    return {name: what for name, (what, _) in FAULTS.items()} | {f"deaf-{kind.lower()}": f"nothing ever changes under a key of the kind {kind}" for kind in KINDS}


def controls(command):
    """The program that `main` made, once with each fault, as `run_edits.py` and `walks.py` take a control. No edit touches the
    toolchain, starts a program or changes an access right, and none gives a module that ran out of heartbeats other files: with
    those two faults of the toolchain `toolchain.py` has to fail, and with those in `OF_SURROUNDINGS` the cases of `surroundings.py`
    that name them. `gone.py`, `links.py` and `midrun.py` have faults of their own too."""
    return [(name, f"LEANPLUG_FAULT={name} {command}") for name in names() if "toolchain" not in name and name not in OF_SURROUNDINGS | OF_GONE | OF_LINKS | OF_MIDRUN] if command else []


def plant(root):
    """Plants all faults in the sources of the plug-in and of the engine below this directory."""
    files = {path.name: path for path in (root / "lean/src").glob("*.rs")} | {f"engine/{path.name}": path for path in (root / "engine/src").glob("*.rs")}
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
