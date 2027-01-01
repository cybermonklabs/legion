//! The own code of a module reads a whole file while it compiles. After the compile read it, and before the plug-in compares it,
//! somebody appends to the file. The plug-in compares only as many bytes as the compile read, from the start, and takes the content
//! of the record from the same read: the record then says that the compile read what the file holds now, which it did not.
//! The second scene is the other side of it: the code reads only the first bytes of a longer file. The module is kept while
//! nobody touches the file, and compiles again once somebody changes it.
//! The compiler, Lake and the C compiler are a program that stands in for them (`programs/stand_in.rs`), as in `cost.rs`.
#![cfg(target_os = "linux")]
#![allow(missing_docs, dead_code, unused_imports)]

use incremental::ability::ABILITIES;
use incremental::message::Question;
use incremental::store::{Maker, Record, Store};
use leanplug::{opens, plug};
use serde_json::{Value, json};
use std::collections::{BTreeMap, BTreeSet};
use std::fmt::Write as _;
use std::fs;
use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _, symlink};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::rc::Rc;

/// A project with the module `Fast`, which is compiled to a shared library, and modules `Use.M<n>` that load it. Every four
/// of these import each other in a row, so that more modules are only more of the same.
struct Project(PathBuf);

/// What the program read and wrote, with what the programs that it started did.
#[derive(Clone, Copy, Debug)]
struct Cost {
    read: u64,
    written: u64,
}

impl Drop for Project {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

impl Project {
    fn new(name: &str, fast: &str, count: usize) -> Self {
        Self::of(name, fast, count, 1)
    }

    /// A project whose native library has `native` modules, so that the number of its native steps can be chosen.
    fn of(name: &str, fast: &str, count: usize, native: usize) -> Self {
        let dir = std::env::temp_dir().join(format!("leanplug-cost-{name}-{}", std::process::id()));
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir_all(dir.join("root/Use")).unwrap();
        fs::create_dir_all(dir.join("root/Fast")).unwrap();
        for part in ["headers", "toolchain/lib"] {
            fs::create_dir_all(dir.join(part)).unwrap();
        }
        fs::write(dir.join("toolchain/Init.olean"), "as it came").unwrap();
        let this = Self(dir.canonicalize().unwrap());
        for program in ["lakeside", "lean", "cc", "counted"] {
            symlink(env!("CARGO_BIN_EXE_stand-in"), this.0.join("toolchain").join(program)).unwrap();
        }
        let more: Vec<String> = (1..native).map(|at| format!("Fast.A{at}")).collect();
        // Only what the root of a native library imports is part of it, so the root imports them all.
        let imports: String = more.iter().map(|name| format!("import {name}\n")).collect();
        this.write_fast(&format!("{imports}{fast}"));
        for name in &more {
            fs::write(this.source(name), format!("-- {name}\n")).unwrap();
        }
        let names: Vec<String> = (0..count).map(|at| format!("Use.M{at}")).collect();
        for (at, name) in names.iter().enumerate() {
            let before = if at % 4 == 0 { String::new() } else { format!("import {}\n", names[at - 1]) };
            fs::write(this.source(name), format!("import Fast\n{before}")).unwrap();
        }
        fs::write(this.0.join("root/project.json"), this.json(&names, &more).to_string()).unwrap();
        this
    }

    fn source(&self, module: &str) -> PathBuf {
        self.0.join("root").join(module.replace('.', "/") + ".lean")
    }

    fn write_fast(&self, text: &str) {
        fs::write(self.source("Fast"), text).unwrap();
    }

    /// Writes the source of a module anew, as an edit between two builds does.
    fn write(&self, module: &str, text: &str) {
        fs::write(self.source(module), text).unwrap();
    }

    /// What this edit of the sources makes compile in the next build.
    fn run_after(&self, edit: impl FnOnce(&Self)) -> BTreeMap<String, String> {
        edit(self);
        self.run().0
    }

    /// Writes each result down once more as if this version of the program had made it, and it had found that the module opened
    /// this directory: with the answer of now, whatever the compile got.
    /// `abilities` are the names of those with which that version made it, or nothing for one that had none.
    fn say_made_by(&self, version: &str, abilities: &str, opened: &str) {
        let dir = self.0.join("store");
        let mut store = Store::open(&dir).unwrap();
        let answer = opens::answer(&self.0.join("root").join(opened));
        let note = store.facts.note(Question::Own(opens::OPENS.to_owned(), opened.to_owned()), answer);
        let with_note = |record: &Rc<Record>| {
            let mut record = Record::clone(record);
            record.notes.push(Rc::from([note]));
            record
        };
        let records: Vec<Record> = store.units().flat_map(|unit| store.records(unit)).map(with_note).collect();
        fs::remove_dir_all(dir.join("records")).unwrap();
        fs::create_dir(dir.join("records")).unwrap();
        let mut maker = Maker { plugin: "lean".to_owned(), version: version.to_owned(), ..Maker::default() };
        if !abilities.is_empty() {
            maker.by.insert(ABILITIES.to_owned(), abilities.to_owned());
        }
        store.write(&Rc::new(maker), records).unwrap();
    }

    /// What `lakeside` says of it: the modules `names` of the library that loads the native code, and the modules `more`
    /// of the native library beside its root.
    fn json(&self, names: &[String], more: &[String]) -> Value {
        let (root, toolchain) = (self.0.join("root"), self.0.join("toolchain"));
        let build = root.join(".lake/build");
        let lib = |name: &str, is_native: bool| {
            json!({
                "package": "p", "name": name, "project": true, "package_dir": root, "package_id": "p",
                "lib_dir": build.join("lib/lean"), "ir_dir": build.join("ir"), "stages": build.join("leanplug"),
                "lean_args": [], "options": {}, "in_server": false, "elab_in_server": false, "postpone_compile": false,
                "unsupported": null, "identity": {"package": "p"}, "identity_flags": [], "identity_flags_module": [],
                "native": {
                    "precompile_modules": is_native, "precompile_imports": is_native, "should_precompile": is_native,
                    "is_plugin": true, "lib_name": format!("p_{name}"), "roots": [name], "weak_leanc_args": [],
                    "shared_file": build.join(format!("lib/libp_{name}.so")), "leanc_args": [], "link_args": [],
                    "unsupported": null,
                },
            })
        };
        let module = |name: &str, lib: usize| {
            json!({
                "name": name, "lib": lib, "components": name.split('.').collect::<Vec<_>>(), "clash": null, "several": false,
                "path": name.replace('.', "/"), "source": self.source(name), "dynlib": format!("p_{name}"),
                "source_name": format!("./{}.lean", name.replace('.', "/")),
            })
        };
        let graph = toolchain.join("modules");
        let digest = leanplug::project::sha256(b"");
        fs::write(&graph, format!("lakeside toolchain 2 {digest}\n")).unwrap();
        let mut files = "lean-compiler-digest-verified 2\n".to_owned();
        for name in ["lean", "Init.olean"] {
            let is = fs::metadata(toolchain.join(name)).unwrap();
            let (changed, state) = ((is.mtime(), is.mtime_nsec()), (is.ctime(), is.ctime_nsec()));
            let _ = write!(files, "{}\t{}\t{}\t{}.{:09}", is.dev(), is.ino(), is.size(), changed.0, changed.1);
            let _ = writeln!(files, "\t{}.{:09}\t{name}", state.0, state.1);
        }
        let mut modules = vec![module("Fast", 0)];
        modules.extend(more.iter().map(|name| module(name, 0)));
        modules.extend(names.iter().map(|name| module(name, 1)));
        json!({
            "root": root, "lean": toolchain.join("lean"), "sysroot": toolchain, "githash": "", "lean_path": "",
            "env": [["LOG", self.0.join("log")]], "compiler_digest": "1", "core_contrib_digest": "1",
            "runtime_digest": "02".repeat(32), "runtime_stamps": null, "toolchain_digest": "1", "toolchain_files": files,
            "toolchain_graph": graph, "toolchain_graph_sha256": digest, "others": [], "programs": [],
            "targets": names.iter().chain(more).collect::<Vec<_>>(),
            "places": [["lib p.0", ".lake/build/lib/lean"], ["ir p.0", ".lake/build/ir"], ["native p.0", ".lake/build/lib"]],
            "claims": [
                {"dir": root, "roots": ["Fast"], "globs": [["below", "Fast"], ["one", "Fast"]]},
                {"dir": root, "roots": ["Use"], "globs": [["below", "Use"]]},
            ],
            "libs": [lib("Fast", true), lib("Use", false)],
            "modules": modules,
            "native": {
                "cc": toolchain.join("cc"), "cc_flags": [], "link_flags": [],
                "include_dir": self.0.join("headers"), "lean_lib_dir": toolchain.join("lib"), "env": [],
            },
        })
    }

    /// Makes what the native compiles use another thing, by its name (`lakeside`, `toolsOf`).
    fn uses(&self, values: &Value) {
        let file = self.0.join("root/project.json");
        let mut json: Value = serde_json::from_slice(&fs::read(&file).unwrap()).unwrap();
        for (name, value) in values.as_object().unwrap() {
            json["native"][name] = value.clone();
        }
        fs::write(file, json.to_string()).unwrap();
    }

    /// Two directories of headers, `one` and `two`, each with a file `it.h` of its own, and `other`, another program that stands
    /// in for a C compiler, or for one that it runs. The two headers have the same length and the same time of their bytes;
    /// which file it is and the time of its last change tell them apart.
    fn with_others(&self) {
        for name in ["one", "two"] {
            fs::create_dir(self.0.join(name)).unwrap();
            fs::write(self.0.join(name).join("it.h"), format!("int {name};\n")).unwrap();
        }
        let time = fs::metadata(self.0.join("one/it.h")).unwrap().modified().unwrap();
        fs::File::options().write(true).open(self.0.join("two/it.h")).unwrap().set_modified(time).unwrap();
        let other = self.0.join("other");
        fs::copy(env!("CARGO_BIN_EXE_stand-in"), &other).unwrap();
        fs::write(&other, [&fs::read(&other).unwrap()[..], b"another one"].concat()).unwrap();
    }

    /// Builds it. Gives the identity of each compile that ran, by its module, and what the run cost.
    fn run(&self) -> (BTreeMap<String, String>, Cost) {
        let (ran, cost, _) = self.run_said();
        (ran, cost)
    }

    /// Builds it, and says what it told of the build as well.
    fn run_said(&self) -> (BTreeMap<String, String>, Cost, String) {
        self.run_with(&[])
    }

    /// Builds it with these variables beside the short list.
    fn run_with(&self, more: &[(&str, &str)]) -> (BTreeMap<String, String>, Cost, String) {
        let (is_good, ran, cost, [_, said]) = self.try_with(more);
        assert!(is_good, "{said}");
        (ran, cost, said)
    }

    /// The same where the build can fail, and first whether it did not. At the end what it said on both of its outputs.
    fn try_with(&self, more: &[(&str, &str)]) -> (bool, BTreeMap<String, String>, Cost, [String; 2]) {
        self.try_of(&[], more)
    }

    /// The same for these modules alone.
    fn try_of(&self, of: &[&str], more: &[(&str, &str)]) -> (bool, BTreeMap<String, String>, Cost, [String; 2]) {
        let mut command = Command::new(self.0.join("toolchain/counted"));
        command.arg(self.0.join("io")).arg(env!("CARGO_BIN_EXE_leanplug"));
        let run = self.with(&mut command, of, more).output().unwrap();
        let said = [run.stdout, run.stderr].map(|said| String::from_utf8_lossy(&said).into_owned());
        let io = fs::read_to_string(self.0.join("io")).unwrap();
        let count = |name: &str| io.lines().find_map(|line| line.strip_prefix(name)?.trim().parse().ok()).unwrap();
        let log = fs::read_to_string(self.0.join("log")).unwrap_or_default();
        let ran: BTreeMap<_, _> = log.lines().filter_map(|line| line.split_once(' ')).map(owned).collect();
        assert_eq!(ran.len(), log.lines().count(), "each compiles once: {log}");
        (run.status.success(), ran, Cost { read: count("rchar:"), written: count("wchar:") }, said)
    }

    /// Gives this command what it takes to build these modules, with these variables beside the short list.
    fn with<'a>(&self, command: &'a mut Command, of: &[&str], more: &[(&str, &str)]) -> &'a mut Command {
        let _ = fs::remove_file(self.0.join("log"));
        command
            .args(["run", "--jobs", "4", "--store"])
            .arg(self.0.join("store"))
            .arg("--root")
            .arg(self.0.join("root"))
            .args(of);
        // A trial starts the program with a short list of variables, never with all of this one's.
        command.env_clear();
        for name in ["PATH", "HOME", "LANG", "TMPDIR"] {
            if let Some(value) = std::env::var_os(name) {
                command.env(name, value);
            }
        }
        command.env("LAKESIDE", self.0.join("toolchain/lakeside"));
        let path = std::env::var("PATH").unwrap_or_default();
        command.env("PATH", format!("{0}/early:{0}/toolchain:{path}", self.0.display()));
        command.envs(more.iter().copied())
    }
}

fn owned((name, identity): (&str, &str)) -> (String, String) {
    (name.to_owned(), identity.to_owned())
}

/// The modules that compiled, by name.
fn names(ran: &BTreeMap<String, String>) -> Vec<&str> {
    ran.keys().map(String::as_str).collect()
}

#[derive(Clone, Copy, Debug, PartialEq)]
enum Change {
    /// Other bytes of the same length: the first bytes differ, so the plug-in sees it. The control of this scene.
    Write,
    /// The bytes that the compile read stay first, and more come after them.
    Append,
}

/// Builds the project, and does `change` once a compile that reads by itself has read and waits at `gate`. Gives the modules that
/// compiled.
fn build(project: &Project, gate: &Path, change: &dyn Fn()) -> Vec<String> {
    std::thread::scope(|scope| {
        let run = scope.spawn(|| project.run().0);
        let mut is_changed = false;
        while !run.is_finished() {
            if gate.exists() {
                if !std::mem::replace(&mut is_changed, true) {
                    change();
                }
                fs::remove_file(gate).unwrap();
            }
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
        names(&run.join().unwrap()).into_iter().map(str::to_owned).collect::<Vec<_>>()
    })
}

/// `Use.M0` reads `item` whole while it compiles; once it read it, `change` comes. The next build must not keep `Use.M0` with what
/// `item` holds now, since it read something else.
fn once(change: Change) -> (Vec<String>, String, String) {
    let project = Project::new(&format!("appended-{change:?}"), "-- one\n", 1);
    let item = project.0.join("root/item");
    let gate = project.0.join("gate");
    let source = format!("import Fast\n-- reads item and waits for {}\n", gate.display());
    let build = |change: &dyn Fn()| crate::build(&project, &gate, change);
    fs::write(&item, "1").unwrap();
    project.write("Use.M0", &source);
    std::thread::sleep(std::time::Duration::from_millis(60));
    let first = build(&|| match change {
        Change::Write => fs::write(&item, "2").unwrap(),
        Change::Append => fs::write(&item, "12").unwrap(),
    });
    assert!(first.contains(&"Use.M0".to_owned()), "UNKNOWN, {change:?}: it did not compile: {first:?}");
    let read = fs::read_to_string(gate.with_extension("read")).unwrap();
    assert_eq!(read, "1", "UNKNOWN, {change:?}: the compile read something else");
    let next = build(&|| ());
    let read = fs::read_to_string(gate.with_extension("read")).unwrap();
    (next, read, fs::read_to_string(&item).unwrap())
}

#[test]
fn a_module_compiles_again_where_somebody_appended_to_a_file_after_its_compile_read_it() {
    let (next, read, now) = once(Change::Write);
    println!("test note: Write: next build {next:?}, read {read:?}, item {now:?}");
    assert_eq!(read, now, "UNKNOWN: the control is blind: other bytes of the same length were kept");
    let (next, read, now) = once(Change::Append);
    println!("test note: Append: next build {next:?}, read {read:?}, item {now:?}");
    assert_eq!(read, now, "WRONG KEEP: Use.M0 was kept with item at {now:?}, though its compile read {read:?}");
}

/// `Use.M0` reads only the first byte of `item`, which holds more. Nobody touches `item`: the next build keeps `Use.M0`. Then
/// somebody changes the bytes after the one that it read: the build after that compiles it again, since nobody can know from the
/// record what its code would do with them.
#[test]
fn a_module_that_read_the_start_of_a_longer_file_is_kept_until_somebody_changes_the_file() {
    let project = Project::new("part", "-- one\n", 1);
    let item = project.0.join("root/item");
    let gate = project.0.join("gate");
    let source = format!("import Fast\n-- reads 1 bytes of item and waits for {}\n", gate.display());
    fs::write(&item, "1234").unwrap();
    project.write("Use.M0", &source);
    std::thread::sleep(std::time::Duration::from_millis(60));
    let first = build(&project, &gate, &|| ());
    assert!(first.contains(&"Use.M0".to_owned()), "UNKNOWN: it did not compile: {first:?}");
    let read = fs::read_to_string(gate.with_extension("read")).unwrap();
    assert_eq!(read, "1", "UNKNOWN: the compile read something else");
    let next = build(&project, &gate, &|| ());
    println!("test note: part, nobody touched it: next build {next:?}");
    let is_kept = !next.contains(&"Use.M0".to_owned());
    assert!(is_kept, "NEEDLESS START: Use.M0 compiled again, though nobody touched item: {next:?}");
    std::thread::sleep(std::time::Duration::from_millis(60));
    fs::write(&item, "1999").unwrap();
    let last = build(&project, &gate, &|| ());
    println!("test note: part, the rest changed: next build {last:?}");
    assert!(
        last.contains(&"Use.M0".to_owned()),
        "WRONG KEEP: Use.M0 was kept, though item changed behind the byte that its compile read: {last:?}"
    );
}
