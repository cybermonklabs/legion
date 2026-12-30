//! What `leanplug` itself does for each module that compiles, counted in the bytes that it reads and writes. The compiler, Lake
//! and the C compiler are a program that stands in for them (`programs/stand_in.rs`).
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

use incremental::message::Question;
use incremental::store::{Maker, Record, Store};
use leanplug::{opens, plug};
use serde_json::{Value, json};
use std::collections::{BTreeMap, BTreeSet};
use std::fmt::Write as _;
use std::fs;
use std::os::unix::fs::{MetadataExt as _, symlink};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::rc::Rc;
use std::sync::atomic::{AtomicBool, Ordering};

/// The size of the shared library that each module of `Use` loads.
const LIBRARY: u64 = 1 << 20;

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
    fn say_made_by(&self, version: &str, opened: &str) {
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
        let maker = Maker { plugin: "lean".to_owned(), version: version.to_owned(), ..Maker::default() };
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
    /// in for a C compiler, or for one that it runs.
    fn with_others(&self) {
        for name in ["one", "two"] {
            fs::create_dir(self.0.join(name)).unwrap();
            fs::write(self.0.join(name).join("it.h"), format!("int {name};\n")).unwrap();
        }
        let other = self.0.join("other");
        fs::copy(env!("CARGO_BIN_EXE_stand-in"), &other).unwrap();
        fs::write(&other, [&fs::read(&other).unwrap()[..], b"another one"].concat()).unwrap();
    }

    /// Builds it. Gives the identity of each compile that ran, by its module, and what the run cost.
    fn run(&self) -> (BTreeMap<String, String>, Cost) {
        let (ran, cost, _) = self.run_said();
        (ran, cost)
    }

    /// How many tools the run read the start of, how often it found the tools once more before it recorded what steps made, and
    /// how often it asked whether a step runs a script (`INCREMENTAL_PROFILE`).
    fn looks_at_tools(&self) -> [u64; 3] {
        let (_, _, said) = self.run_with(&[("INCREMENTAL_PROFILE", "1")]);
        let profile: Value = said
            .lines()
            .find_map(|line| serde_json::from_str(line).ok())
            .unwrap_or_else(|| panic!("no profile among what it said: {said}"));
        let count = |name: &str| {
            let count = profile["profile"]["counts"][name].as_u64();
            count.unwrap_or_else(|| panic!("the profile says nothing of {name}: {profile}"))
        };
        ["tools_looked_at", "tools_found_again", "steps_asked_for_scripts"].map(count)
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
        // A trial starts the program with a short list of variables, never with all of this one's. The last one is for a program
        // with faults planted in it (`test/gate.py`).
        command.env_clear();
        for name in ["PATH", "HOME", "LANG", "TMPDIR", "LEANPLUG_FAULT"] {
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

/// What a build from nothing costs with so many modules that load the library.
fn cost_of(count: usize) -> Cost {
    let project = Project::new(&format!("of-{count}"), "-- one\n", count);
    let (ran, cost) = project.run();
    assert_eq!(ran.len(), count + 1);
    cost
}

/// The cost of a module does not grow with how many compiled before it, and it is far below the size of the library that all of
/// them load.
#[test]
fn a_module_costs_the_same_however_many_there_are() {
    let [few, more, most] = [16, 32, 64].map(cost_of);
    println!("{few:?}\n{more:?}\n{most:?}");
    for (what, of) in [("read", (|cost| cost.read) as fn(Cost) -> u64), ("written", |cost| cost.written)] {
        let (early, late) = ((of(more) - of(few)) / 16, (of(most) - of(more)) / 32);
        println!("{what} for each module: {early}, {late}");
        assert!(late < LIBRARY / 16, "{late} bytes are {what} for each module");
        assert!(
            late < early * 5 / 4,
            "{early} bytes are {what} for each of the first modules, and {late} for each later one"
        );
    }
}

/// A library that is built again, with other bytes of the same size, is another one for each module that loads it in that run.
#[test]
fn a_library_that_is_built_again_is_another_one_in_the_same_run() {
    let project = Project::new("again", "-- one\n", 12);
    let (first, _) = project.run();
    let library = |project: &Project| fs::metadata(project.0.join("root/.lake/build/lib/libp_Fast.so")).unwrap().len();
    assert_eq!((first.len(), library(&project)), (13, LIBRARY));
    assert_eq!(project.run().0, BTreeMap::new(), "nothing changed");
    project.write_fast("-- two\n");
    let (second, _) = project.run();
    let (fresh, _) = Project::new("fresh", "-- two\n", 12).run();
    assert_eq!((&second, library(&project)), (&fresh, LIBRARY));
    let same: Vec<_> = first.iter().filter(|(name, identity)| second.get(*name) == Some(identity)).collect();
    assert!(same.is_empty(), "the library is another one for each: {same:?}");
}

/// Version 4 wrote down of a directory how it could be opened after the compile, also where that was another answer than the
/// compile got. Such a record looks as if it held, so nothing of that version is used. The same records under the version of
/// now are used: it is the version that says no.
#[test]
fn what_an_older_version_said_of_a_directory_is_not_believed() {
    let project = Project::new("older", "-- one\n", 4);
    let (first, _) = project.run();
    assert_eq!(first.len(), 5);
    project.say_made_by(plug::VERSION, "Use");
    assert_eq!(project.run().0, BTreeMap::new(), "nothing changed, and this version made it");
    project.say_made_by("4", "Use");
    assert_eq!(project.run().0, first, "another version made it");
    assert_eq!(project.run().0, BTreeMap::new(), "it is made anew");
}

/// The files of a module that left the project go, because Lean would find them. Here only a record of another version of the
/// program names them, and each module of the project has one of this version, so nothing else asks for that record.
#[test]
fn what_a_module_left_goes_where_only_another_version_made_it() {
    let project = Project::new("left", "-- one\n", 4);
    let has = |count: usize| {
        let names: Vec<String> = (0..count).map(|at| format!("Use.M{at}")).collect();
        fs::write(project.0.join("root/project.json"), project.json(&names, &[]).to_string()).unwrap();
    };
    let records = || -> BTreeSet<PathBuf> {
        fs::read_dir(project.0.join("store/records")).unwrap().map(|file| file.unwrap().path()).collect()
    };
    project.run();
    let of_four = records();
    project.write("Use.M4", "import Fast\n");
    has(5);
    assert_eq!(project.run().0.into_keys().collect::<Vec<_>>(), ["Use.M4"]);
    let mut store = Store::open(&project.0.join("store")).unwrap();
    let record = Record { id: String::new(), of: None, ..Record::clone(&store.records("Use.M4")[0]) };
    records().difference(&of_four).for_each(|file| fs::remove_file(file).unwrap());
    let maker = Maker { plugin: "lean".to_owned(), version: "4".to_owned(), ..Maker::default() };
    store.write(&Rc::new(maker), vec![record]).unwrap();
    let olean = |name: &str| project.0.join("root/.lake/build/lib/lean/Use").join(format!("{name}.olean"));
    assert!(olean("M3").exists() && olean("M4").exists());
    fs::remove_file(project.source("Use.M4")).unwrap();
    has(4);
    assert_eq!(project.run().0, BTreeMap::new(), "each module that is left has its own result");
    assert!(olean("M3").exists() && !olean("M4").exists());
}

/// A record that does not say all that its compile read, and a module that only a later build imports it from.
const NOT_ALL: &str = "import Fast\n-- not all\n";

/// Four modules of their own: the first leaves a record that does not say all, and the last imports what the test says.
fn apart(name: &str, imports_of_last: &str) -> Project {
    let project = Project::new(name, "-- one\n", 4);
    project.write("Use.M0", NOT_ALL);
    for module in ["Use.M1", "Use.M2"] {
        project.write(module, "import Fast\n");
    }
    project.write("Use.M3", imports_of_last);
    project
}

/// What the program says of a module that cannot be kept on its keys because a record below it does not say all.
const BELOW_CHANGES: &str = "compile again whenever something below them changes: a record below it does not say all";

/// The modules that compiled, by name.
fn names(ran: &BTreeMap<String, String>) -> Vec<&str> {
    ran.keys().map(String::as_str).collect()
}

/// A compile that adds an import is told of the modules below the new one: what is below each module is of the graph, and
/// the next build reads the graph anew. The module below does not say all that its compile read, so the one that imports it
/// compiles again as soon as that one gives something else, as it does in a build from nothing. What the module below gives
/// is its record, whose digest of the olean is of the bytes that the compile wrote.
#[test]
fn a_module_that_imports_one_more_is_told_what_is_below_the_new_one() {
    let project = apart("more-imports", "import Fast\n");
    let (mut all, _, said) = project.run_said();
    assert_eq!(all.len(), 5, "all of them compile from nothing");
    assert!(!said.contains(BELOW_CHANGES), "none of them has such a module below it yet: {said}");
    assert_eq!(project.run().0, BTreeMap::new(), "nothing changed");
    // Its source gains an import of the module that does not say all. The next build reads the graph anew, so what is
    // below it holds that module, and it can no longer be kept on its keys.
    project.write("Use.M3", "import Fast\nimport Use.M0\n");
    let (ran, _, said) = project.run_said();
    assert_eq!(names(&ran), ["Use.M3"], "only the one whose source changed");
    assert!(said.contains(&format!("leanplug: 1 modules {BELOW_CHANGES}")), "{said}");
    all.extend(ran);
    assert_eq!(project.run().0, BTreeMap::new(), "nothing changed");
    // A change below it can be of anything, so it cannot be kept on its keys any more: the record of the module below
    // gives another digest for its olean, and that is all that this one knows of it.
    let ran = project.run_after(|project| project.write("Use.M0", &format!("{NOT_ALL}-- two\n")));
    assert_eq!(names(&ran), ["Use.M0", "Use.M3"], "the changed module and the one that imports it");
    all.extend(ran);
    // Every module has the identity that a build from nothing of the same sources gives it.
    let fresh = apart("more-imports-fresh", "import Fast\nimport Use.M0\n");
    fresh.write("Use.M0", &format!("{NOT_ALL}-- two\n"));
    assert_eq!(all, fresh.run().0, "the same identity for each module as a build from nothing");
}

/// The same change where the record below says all: then the module that imports it is kept, though that record gives
/// another digest for its olean. So the test before it holds for the record that does not say all, and not for the change
/// itself.
#[test]
fn a_module_is_kept_where_the_record_below_says_all() {
    let project = apart("says-all", "import Fast\nimport Use.M0\n");
    project.write("Use.M0", "import Fast\n");
    let (ran, _, said) = project.run_said();
    assert_eq!(ran.len(), 5, "all of them compile from nothing");
    assert!(!said.contains(BELOW_CHANGES), "every record says all: {said}");
    let ran = project.run_after(|project| project.write("Use.M0", "import Fast\n-- two\n"));
    assert_eq!(names(&ran), ["Use.M0"], "the one that imports it is kept");
}

/// A compile looks for a path that leads through a file, which is another answer of the engine than where nothing is. The module
/// is kept while that stays so, and compiles once the path leads to a file, and again once nothing at all is on the way.
#[test]
fn a_module_that_looks_for_a_path_through_a_file_is_kept_while_that_is_one() {
    let project = Project::new("through", "-- one\n", 1);
    let item = project.0.join("root/item");
    fs::write(&item, "a file").unwrap();
    project.write("Use.M0", "import Fast\n-- looks for item/child\n");
    assert_eq!(names(&project.run().0), ["Fast", "Use.M0"], "all of them compile from nothing");
    let kept = |project: &Project| assert_eq!(project.run().0, BTreeMap::new(), "nothing changed");
    kept(&project);
    let ran = project.run_after(|_| {
        fs::remove_file(&item).unwrap();
        fs::create_dir(&item).unwrap();
        fs::write(item.join("child"), "a file").unwrap();
    });
    assert_eq!(names(&ran), ["Use.M0"], "the path leads to a file now");
    kept(&project);
    let ran = project.run_after(|_| fs::remove_dir_all(&item).unwrap());
    assert_eq!(names(&ran), ["Use.M0"], "nothing is on the way now");
    kept(&project);
}

/// A file comes while the project is built, and nobody says so. The run finds it when it looks once more at the end, and then a
/// module that looked for it compiles, or its files of an earlier build come back. By then the run had decided the module that
/// imports that one, and had read for it what each module below declares. That counts no more: now two of them declare the same
/// name, which Lean refuses to import.
#[test]
fn what_a_module_declares_is_read_again_where_another_result_comes_later_in_the_run() {
    let project = Project::new("declares", "-- one\n", 4);
    let item = project.0.join("root/item");
    project.write("Use.M0", "import Fast\n-- looks for item\n-- declares name where item\n");
    for (round, again) in
        [("one", &["Use.M0", "Use.M1", "Use.M2", "Use.M3"][..]), ("two", &["Use.M1", "Use.M2", "Use.M3"])]
    {
        let _ = fs::remove_file(&item);
        project.write("Use.M1", &format!("import Fast\n-- declares name\n-- {round}\n"));
        project.write("Use.M2", &format!("import Fast\nimport Use.M0\nimport Use.M1\n-- {round}\n"));
        project.write("Use.M3", &format!("import Fast\nimport Use.M2\n-- {round}\n"));
        project.run();
        assert_eq!(project.run().0, BTreeMap::new(), "nothing changed");
        // With another record below it, the run asks what is below `Use.M2` before the file comes.
        project.write("Use.M1", &format!("import Fast\n-- declares name\n-- {round}, and more\n"));
        project.write("Use.M3", &format!("import Fast\nimport Use.M2\n-- makes item\n-- {round}\n"));
        let ran = project.run().0;
        assert!(item.exists(), "the last module made it, which compiles after `Use.M2` was decided");
        assert_eq!(names(&ran), again, "nobody can import both any more, round {round}");
        assert_eq!(project.run().0, BTreeMap::new(), "nothing changed after round {round}");
    }
}

/// Every compile that loads native code asks whether the steps that made it run a script. That answer is found once for each
/// step and each tool, never for each compile. With ten times the modules in the native library, and so ten times the steps,
/// the run reads the start of the same tool; with four times the compiles, it asks the same steps as often as before.
///
/// The tool is read once more each time before what steps made is recorded. How often that is hangs on how long the run takes,
/// so it is counted, and the rest is exact: this project has one tool.
#[test]
fn the_tools_are_read_once_however_many_steps_and_compiles_there_are() {
    let [few, many, wide] = [("tools-few", 4, 2), ("tools-many", 4, 20), ("tools-wide", 16, 2)]
        .map(|(name, count, native)| Project::of(name, "-- one\n", count, native).looks_at_tools());
    println!("tools read, found once more, steps asked: {few:?}, {many:?} and {wide:?}");
    for [tools, again, _] in [few, many, wide] {
        assert_eq!(tools, 1 + again, "the tool is read once each time that it is found");
    }
    let [few, many, wide] = [few, many, wide].map(|[_, _, asked]| asked);
    assert!(many > 5 * few, "there are not many more steps, so this test could not fail");
    assert_eq!(wide, few, "steps asked by 16 compiles and by 4");
}

/// What came of a run that can begin with a guess.
struct Came {
    is_good: bool,
    ran: BTreeMap<String, String>,
    /// What became of each unit, and all that is in the build directory after it, with `@` for the directory of the project.
    ends: String,
    built: BTreeMap<PathBuf, String>,
    /// Whether it began with the project as the run before kept it, and whether that was another one.
    began: bool,
    started_over: bool,
    cost: Cost,
}

/// Each file below these directories of the project, with its text and `@` for the directory of the project.
fn left(project: &Project, dirs: &[&str]) -> BTreeMap<PathBuf, String> {
    fn walk(project: &Project, dir: &Path, into: &mut BTreeMap<PathBuf, String>) {
        for path in fs::read_dir(dir).into_iter().flatten().map(|entry| entry.unwrap().path()) {
            if path.is_dir() {
                walk(project, &path, into);
                continue;
            }
            let text = project.apart(&String::from_utf8_lossy(&fs::read(&path).unwrap()));
            into.insert(path.strip_prefix(&project.0).unwrap().to_owned(), text);
        }
    }
    let mut all = BTreeMap::new();
    dirs.iter().for_each(|dir| walk(project, &project.0.join(dir), &mut all));
    all
}

/// The paths of which the two do not say the same.
fn others<'a>(one: &'a BTreeMap<PathBuf, String>, two: &'a BTreeMap<PathBuf, String>) -> BTreeSet<&'a PathBuf> {
    one.keys().chain(two.keys()).filter(|path| one.get(*path) != two.get(*path)).collect()
}

/// What was written right before a look can change again and nothing would show it, so a run starts over there.
fn settle() {
    std::thread::sleep(std::time::Duration::from_millis(100));
}

/// The start of a text for a path that becomes a link (`tests/programs/stand_in.rs`).
const LINK: &str = "a link to ";

/// What happens to a project while Lake loads it: each of these files gets this text.
type Writes = Vec<(PathBuf, String)>;

/// Where a run is when that happens: it has made its guess and decided nothing yet, or it has decided all that it can.
const GUESSED: &str = "guessed";
const DECIDED: &str = "decided";

/// Where the thread is then that loads the project: it has it, or knows that there is none, and ends.
const LOADED: &str = "loaded";

fn names_of_threads(dir: &str) -> BTreeSet<String> {
    let names = fs::read_dir(dir).into_iter().flatten().flatten();
    names
        .filter_map(|thread| fs::read_to_string(thread.path().join("comm")).ok())
        .map(|name| name.trim().to_owned())
        .collect()
}

impl Project {
    fn apart(&self, text: &str) -> String {
        text.replace(self.0.to_str().unwrap(), "@")
    }

    /// What Lake says of it with the modules `Use.M<n>` for each `n` below this.
    fn of_count(&self, count: usize) -> Value {
        self.json(&(0..count).map(|at| format!("Use.M{at}")).collect::<Vec<_>>(), &[])
    }

    fn has(&self, count: usize) {
        self.says(&self.of_count(count));
    }

    /// Where it stands what Lake says of it.
    fn file_of_lake(&self) -> PathBuf {
        self.0.join("root/project.json")
    }

    fn says(&self, json: &Value) {
        fs::write(self.file_of_lake(), json.to_string()).unwrap();
    }

    /// What Lake says of it now, with another option for the library that loads the native code.
    fn with_option(&self) -> Value {
        let mut json: Value = serde_json::from_slice(&fs::read(self.file_of_lake()).unwrap()).unwrap();
        json["libs"][1]["lean_args"] = json!(["-DmaxRecDepth=1000"]);
        json["libs"][1]["identity"] = json!({"package": "p", "lean_args": ["-DmaxRecDepth=1000"]});
        json
    }

    /// The directory by which a test holds a run at these places (`src/hold.rs`).
    fn holds(&self, at: &[&str]) -> PathBuf {
        let dir = self.0.join("holds");
        let _ = fs::remove_dir_all(&dir);
        fs::create_dir(&dir).unwrap();
        at.iter().for_each(|at| fs::write(dir.join(format!("{at}.hold")), "").unwrap());
        dir
    }

    /// Builds it, and Lake loads it like this. With a place, Lake waits until the run is there, and the run waits there until
    /// Lake wrote these files.
    fn run_while(&self, at: Option<&str>, writes: &Writes, fails: bool) -> (Came, String) {
        settle();
        self.run_held(&self.holds(at.as_slice()), &json!({"after": at, "write": writes, "fails": fails}))
    }

    /// Builds it, and has Lake load it before the run decides anything: the run waits with its guess until the thread that loads
    /// the project has ended. Gives also whether the run came to where it has decided all that it can with its guess.
    fn run_after_the_load(&self, fails: bool) -> (Came, String, bool) {
        settle();
        let holds = self.holds(&[LOADED, GUESSED, DECIDED]);
        let at = |place: &str, what: &str| holds.join(format!("{place}.{what}"));
        let (hold, reached) = (|place: &str| at(place, "hold"), |place: &str| at(place, "reached"));
        let has_ended = AtomicBool::new(false);
        let end = std::time::Instant::now() + std::time::Duration::from_secs(60);
        let until = |what: &dyn Fn() -> bool| {
            while !what() && !has_ended.load(Ordering::Relaxed) && std::time::Instant::now() < end {
                std::thread::sleep(std::time::Duration::from_millis(1));
            }
        };
        std::thread::scope(|scope| {
            let lets_go = scope.spawn(|| {
                until(&|| reached(LOADED).exists());
                let threads = format!("/proc/{}/task", fs::read_to_string(reached(LOADED)).unwrap_or_default());
                fs::remove_file(hold(LOADED)).unwrap();
                until(&|| !names_of_threads(&threads).contains("load"));
                fs::remove_file(hold(GUESSED)).unwrap();
                until(&|| reached(DECIDED).exists());
                fs::remove_file(hold(DECIDED)).unwrap();
                reached(DECIDED).exists()
            });
            let (came, said) = self.run_held(&holds, &json!({"after": null, "write": [], "fails": fails}));
            has_ended.store(true, Ordering::Relaxed);
            (came, said, lets_go.join().unwrap())
        })
    }

    fn run_held(&self, holds: &Path, loading: &Value) -> (Came, String) {
        let loading = loading.to_string();
        let more = [("INCREMENTAL_PROFILE", "1"), ("LOADING", &*loading), ("LEANPLUG_HOLDS", holds.to_str().unwrap())];
        let (is_good, ran, cost, [ends, said]) = self.try_with(&more);
        let profile = said.lines().find_map(|line| serde_json::from_str::<Value>(line).ok()).unwrap_or_default();
        let count = |name: &str| profile["profile"]["counts"][name].as_u64().unwrap_or(0) == 1;
        let came = Came {
            is_good,
            ran,
            ends: self.apart(&ends),
            built: left(self, &["root/.lake"]),
            began: count("runs_that_began_with_a_guess"),
            started_over: count("runs_that_started_over"),
            cost,
        };
        (came, said)
    }

    /// Begins to build it and kills that run once it has come to this place.
    fn run_killed_at(&self, place: &str) {
        settle();
        let holds = self.holds(&[place]);
        let mut command = Command::new(env!("CARGO_BIN_EXE_leanplug"));
        let mut run = self.with(&mut command, &[], &[("LEANPLUG_HOLDS", holds.to_str().unwrap())]).spawn().unwrap();
        let until = std::time::Instant::now() + std::time::Duration::from_secs(20);
        while !holds.join(format!("{place}.reached")).exists() {
            assert!(
                std::time::Instant::now() < until && run.try_wait().unwrap().is_none(),
                "it does not come to: {place}"
            );
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
        run.kill().unwrap();
        run.wait().unwrap();
    }

    /// The file in which a run keeps the project for the next one, and its text.
    fn kept(&self) -> PathBuf {
        self.0.join("store/cache/kept")
    }

    fn text_of_kept(&self) -> String {
        fs::read_to_string(self.kept()).unwrap()
    }
}

/// Two projects that are the same, were built once and then went through `before`. One run begins with what is kept, and the
/// other one has nothing to begin with and waits for Lake. While Lake loads them this is written, in the first one at this
/// place. Both have to come to the same. Gives what came of the first.
fn both(name: &str, before: impl Fn(&Project), at: &str, writes: impl Fn(&Project) -> Writes) -> (Came, Project) {
    let [ahead, behind] = ["ahead", "behind"].map(|which| {
        let project = Project::new(&format!("{name}-{which}"), "-- one\n", 4);
        project.run();
        before(&project);
        project
    });
    fs::remove_file(behind.kept()).unwrap();
    let (of_ahead, said) = ahead.run_while(Some(at), &writes(&ahead), false);
    let (of_behind, _) = behind.run_while(None, &writes(&behind), false);
    assert!(of_ahead.began && !of_behind.began, "{name}: only one of them had something to begin with: {said}");
    assert_eq!((&of_ahead.ends, &of_ahead.ran), (&of_behind.ends, &of_behind.ran), "{name}");
    assert_eq!(others(&of_ahead.built, &of_behind.built), BTreeSet::new(), "{name}: what was built");
    assert_eq!(of_ahead.is_good, of_behind.is_good, "{name}");
    (of_ahead, ahead)
}

/// The same, where the run after it finds all made, and begins with what the first one kept.
fn both_once(name: &str, before: impl Fn(&Project), at: &str, writes: impl Fn(&Project) -> Writes) -> Came {
    let (first, project) = both(name, before, at, writes);
    let (again, said) = project.run_while(Some(DECIDED), &Vec::new(), false);
    assert_eq!(
        (again.ran.len(), again.began, again.started_over),
        (0, true, false),
        "{name}: the run after it: {said}"
    );
    first
}

fn nothing(_: &Project) -> Writes {
    Vec::new()
}

/// The last module with another text and the same imports, and with one import less.
const TEXT: &str = "import Fast\nimport Use.M2\n-- two\n";
const IMPORTS: &str = "import Fast\n-- two\n";

/// And with a text of which this program and the stand-in for Lean do not read the same imports: that one knows no comments.
const MISREAD: &str = "import Fast\n/-\nimport Use.M2\n-/\n-- two\n";

/// Lake answers only once the run has decided all that it can with the project as the last run kept it.
#[test]
fn a_run_decides_while_the_project_is_loaded() {
    let same = both_once("same", |_| (), DECIDED, nothing);
    assert_eq!((same.started_over, same.ran.len()), (false, 0));
    let one = both_once("one", |project| project.write("Use.M3", TEXT), DECIDED, nothing);
    assert_eq!((one.started_over, names(&one.ran)), (false, vec!["Use.M3"]));
}

/// Lake has the project before the run has decided anything. Where it is another one than the run began with, the run starts over
/// there: it does not decide all first with a project that nobody has any more.
#[test]
fn a_run_starts_over_as_soon_as_lake_has_another_project() {
    type Before = fn(&Project);
    let cases: [(&str, Before, bool, &[&str]); 6] = [
        ("nothing", |_| (), false, &[]),
        ("a text", |project| project.write("Use.M3", TEXT), false, &["Use.M3"]),
        ("an import", |project| project.write("Use.M3", IMPORTS), false, &["Use.M3"]),
        ("an import that is misread", |project| project.write("Use.M3", MISREAD), true, &["Use.M3"]),
        (
            "a new module",
            |project| {
                project.write("Use.M4", "import Fast\n");
                project.has(5);
            },
            true,
            &["Use.M4"],
        ),
        ("an option", |project| project.says(&project.with_option()), true, &["Use.M0", "Use.M1", "Use.M2", "Use.M3"]),
    ];
    for (name, before, is_another, ran) in cases {
        let project = Project::new(&format!("soon-{}", name.replace(' ', "-")), "-- one\n", 4);
        project.run();
        before(&project);
        let (came, said, has_decided) = project.run_after_the_load(false);
        assert_eq!((came.is_good, came.began, came.started_over), (true, true, is_another), "{name}: {said}");
        assert_eq!(names(&came.ran), ran, "{name}");
        assert_eq!(has_decided, !is_another, "{name}: whether it decided all with what it began with");
        let (again, said) = project.run_while(Some(DECIDED), &Vec::new(), false);
        assert_eq!(
            (again.ran.len(), again.began, again.started_over),
            (0, true, false),
            "{name}: the run after it: {said}"
        );
    }
}

/// That Lake can not load the project is told as it is then too, and nobody takes it for another project.
#[test]
fn an_error_of_a_load_that_ends_early_is_told() {
    let project = Project::new("soon-fails", "-- one\n", 4);
    project.run();
    project.write("Use.M3", TEXT);
    let (failed, said, _) = project.run_after_the_load(true);
    assert_eq!((failed.is_good, failed.ran.len(), &*failed.ends), (false, 0, ""), "{said}");
    assert!(said.contains("lakeside ended before it answered"), "{said}");
}

/// What the last run kept is only a guess, and the project is another one when this run begins.
mod a_project_that_changed_before_the_run {
    use super::*;

    #[test]
    fn by_an_import() {
        let imports = both_once("imports", |project| project.write("Use.M3", IMPORTS), DECIDED, nothing);
        assert_eq!((imports.started_over, names(&imports.ran)), (false, vec!["Use.M3"]), "the run reads that itself");
        // Lean read this text before, in another module, so what it imports is known.
        let known = both_once("known", |project| project.write("Use.M3", "import Fast\n"), DECIDED, nothing);
        assert_eq!((known.started_over, names(&known.ran)), (false, vec!["Use.M3"]));
    }

    /// What the run reads in a source is a guess too, and what Lean reads there counts.
    #[test]
    fn by_an_import_that_the_run_misreads() {
        let misread = both_once("misread", |project| project.write("Use.M3", MISREAD), DECIDED, nothing);
        assert_eq!((misread.started_over, names(&misread.ran)), (true, vec!["Use.M3"]));
    }

    /// Where the run does not know how Lean reads the start of a source, it waits for Lake as a run does that has no guess.
    #[test]
    fn by_an_import_that_only_lean_can_read() {
        let project = Project::new("unread", "-- one\n", 4);
        project.run();
        project.write("Use.M3", "import Fast\n\t-- two\n");
        let (came, said) = project.run_while(None, &Vec::new(), false);
        assert_eq!((came.is_good, came.began, names(&came.ran)), (true, false, vec!["Use.M3"]), "{said}");
        let (again, said) = project.run_while(Some(DECIDED), &Vec::new(), false);
        assert_eq!(
            (again.ran.len(), again.began, again.started_over),
            (0, true, false),
            "Lean has read it now: {said}"
        );
    }

    #[test]
    fn by_a_new_module() {
        let new = |project: &Project| {
            project.write("Use.M4", "import Fast\n");
            project.has(5);
        };
        let new = both_once("new", new, DECIDED, nothing);
        assert_eq!((new.started_over, names(&new.ran)), (true, vec!["Use.M4"]));
    }

    #[test]
    fn by_an_option_of_a_library() {
        let option = both_once("option", |project| project.says(&project.with_option()), DECIDED, nothing);
        assert_eq!((option.started_over, option.ran.len()), (true, 4), "each module of that library compiles again");
    }

    /// Two comparisons see it, and each is enough: Lake says another stamp for the file, and the file has another one than the
    /// run began with.
    #[test]
    fn by_the_toolchain() {
        let written = |project: &Project| {
            fs::write(project.0.join("toolchain/Init.olean"), "as it came").unwrap();
            project.has(4);
        };
        let toolchain = both_once("toolchain", written, DECIDED, nothing);
        assert_eq!((toolchain.started_over, toolchain.ran.len()), (true, 0), "it has the same bytes");
    }
}

/// The project becomes another one while Lake loads it, at a moment that the test forces: before the run has decided anything,
/// or after it has decided all. A lakefile can do that, and so can anybody else.
mod a_project_that_changes_while_lake_loads_it {
    use super::*;

    fn source(name: &str, at: &str, text: &str) {
        let source = both_once(name, |_| (), at, |project| vec![(project.source("Use.M3"), text.to_owned())]);
        assert_eq!((source.started_over, names(&source.ran)), (true, vec!["Use.M3"]));
    }

    #[test]
    fn by_a_source_before_it_decides() {
        source("text-guessed", GUESSED, TEXT);
    }

    #[test]
    fn by_a_source_after_it_decided() {
        source("text-decided", DECIDED, TEXT);
    }

    #[test]
    fn by_an_import_before_it_decides() {
        source("import-guessed", GUESSED, IMPORTS);
    }

    #[test]
    fn by_an_import_after_it_decided() {
        source("import-decided", DECIDED, IMPORTS);
    }

    fn lakefile(name: &str, at: &str) {
        let writes = |project: &Project| vec![(project.file_of_lake(), project.with_option().to_string())];
        let option = both_once(name, |_| (), at, writes);
        assert_eq!((option.started_over, option.ran.len()), (true, 4), "each module of that library compiles again");
    }

    #[test]
    fn by_the_lakefile_before_it_decides() {
        lakefile("lakefile-guessed", GUESSED);
    }

    #[test]
    fn by_the_lakefile_after_it_decided() {
        lakefile("lakefile-decided", DECIDED);
    }

    fn module(name: &str, at: &str) {
        let writes = |project: &Project| {
            let of_lake = (project.file_of_lake(), project.of_count(5).to_string());
            vec![(project.source("Use.M4"), "import Fast\n".to_owned()), of_lake]
        };
        let new = both_once(name, |_| (), at, writes);
        assert_eq!((new.started_over, names(&new.ran)), (true, vec!["Use.M4"]));
    }

    #[test]
    fn by_a_new_module_before_it_decides() {
        module("module-guessed", GUESSED);
    }

    #[test]
    fn by_a_new_module_after_it_decided() {
        module("module-decided", DECIDED);
    }

    /// Nobody can say then which toolchain made what compiled in that run, so it is not kept.
    fn toolchain(name: &str, at: &str) {
        let writes = |project: &Project| vec![(project.0.join("toolchain/Init.olean"), "as it was!".to_owned())];
        let (toolchain, _) = both(name, |project| project.write("Use.M3", TEXT), at, writes);
        assert_eq!((toolchain.started_over, names(&toolchain.ran)), (true, vec!["Use.M3"]));
    }

    #[test]
    fn by_the_toolchain_before_it_decides() {
        toolchain("toolchain-guessed", GUESSED);
    }

    #[test]
    fn by_the_toolchain_after_it_decided() {
        toolchain("toolchain-decided", DECIDED);
    }

    /// The toolchain changes after the guess, a module compiles, and then the old bytes of the toolchain are there again. By its
    /// digest it is the one of before, and what the other one made is not to be taken for a result of it.
    #[test]
    fn by_the_toolchain_that_comes_back_later() {
        for at in [GUESSED, DECIDED] {
            let file = |project: &Project| project.0.join("toolchain/Init.olean");
            let writes = |project: &Project| vec![(file(project), "as it was!".to_owned())];
            let (first, project) = both("comes-back", |project| project.write("Use.M3", TEXT), at, writes);
            assert_eq!(names(&first.ran), ["Use.M3"]);
            fs::write(file(&project), "as it came").unwrap();
            // Lake says the same digest, with the times of now.
            project.has(4);
            let (next, said) = project.run_while(None, &Vec::new(), false);
            assert_eq!(names(&next.ran), ["Use.M3"], "another toolchain made what it has: {said}");
        }
    }

    /// A file in a directory in which the C compiler looks for headers.
    #[test]
    fn by_a_header() {
        let writes = |project: &Project| vec![(project.0.join("headers/new.h"), "int one;\n".to_owned())];
        let header = both_once("header", |_| (), DECIDED, writes);
        let has_run = header.ends.lines().any(|line| line.starts_with("ran "));
        assert!(header.started_over && has_run, "the C code compiles again: {}", header.ends);
    }

    /// What the C compiler is rests on what is not there too, and on where a path leads. `before` makes what is around the
    /// project, `native` says what its native compiles use, and `now` is what comes while Lake loads the project, after the run
    /// has decided all.
    fn compiler(
        name: &str,
        before: impl Fn(&Project),
        native: impl Fn(&Path) -> Value,
        now: impl Fn(&Path) -> (PathBuf, String),
    ) {
        let built = |project: &Project| {
            project.with_others();
            before(project);
            project.uses(&native(&project.0));
            project.write_fast("-- two\n");
            let (is_good, _, _, [ends, said]) = project.try_with(&[]);
            assert!(is_good && ends.contains("ran "), "{name}: the C code of this one compiles: {ends}{said}");
        };
        let came = both_once(name, built, DECIDED, |project| vec![now(&project.0)]);
        let has_run = came.ends.lines().any(|line| line.starts_with("ran "));
        assert!(came.started_over && has_run, "{name}: the C code compiles again: {}", came.ends);
    }

    fn header(dir: PathBuf) -> (PathBuf, String) {
        (dir.join("new.h"), "int new;\n".to_owned())
    }

    fn link(from: PathBuf, to: &str) -> (PathBuf, String) {
        (from, format!("{LINK}{to}"))
    }

    fn as_it_is(_: &Path) -> Value {
        json!({})
    }

    /// A directory in which the C compiler would look for headers is not there, and comes.
    #[test]
    fn by_headers_that_come() {
        let native = |dir: &Path| json!({"cc_flags": ["-I", dir.join("gone")]});
        compiler("headers-come", |_| (), native, |dir| header(dir.join("gone")));
    }

    /// The same where a variable names the directory.
    #[test]
    fn by_headers_that_come_where_a_variable_says() {
        let native = |dir: &Path| json!({"env": [["CPATH", dir.join("gone")]]});
        compiler("headers-variable", |_| (), native, |dir| header(dir.join("gone")));
    }

    /// A directory of headers is one that the C compiler has by another path, so it skips it, and becomes another one.
    #[test]
    fn by_headers_that_were_there_twice() {
        let before = |project: &Project| symlink("one", project.0.join("now")).unwrap();
        let native = |dir: &Path| json!({"cc_flags": ["-I", dir.join("one"), "-I", dir.join("now")]});
        compiler("headers-twice", before, native, |dir| link(dir.join("now"), "two"));
    }

    /// The directory of headers is a link, which leads to another one.
    #[test]
    fn by_a_link_to_headers() {
        let before = |project: &Project| {
            fs::remove_dir(project.0.join("headers")).unwrap();
            symlink("one", project.0.join("headers")).unwrap();
        };
        compiler("headers-link", before, as_it_is, |dir| link(dir.join("headers"), "two"));
    }

    /// The same where it led to a directory of the project, which is no part of what the C compiler is.
    #[test]
    fn by_a_link_that_led_into_the_project() {
        let before = |project: &Project| {
            fs::create_dir(project.0.join("root/headers")).unwrap();
            symlink("root/headers", project.0.join("now")).unwrap();
        };
        let native = |dir: &Path| json!({"cc_flags": ["-I", dir.join("now")]});
        compiler("headers-inside", before, native, |dir| link(dir.join("now"), "two"));
    }

    /// A header is a link through a link outside its directory, and that one leads elsewhere.
    #[test]
    fn by_a_link_behind_a_header() {
        let before = |project: &Project| {
            symlink("one", project.0.join("now")).unwrap();
            symlink("../now/it.h", project.0.join("headers/it.h")).unwrap();
        };
        compiler("header-link", before, as_it_is, |dir| link(dir.join("now"), "two"));
    }

    /// Another C compiler of the same name comes into a directory that is earlier on `PATH`.
    #[test]
    fn by_an_earlier_c_compiler() {
        compiler("cc-comes", |_| (), |_| json!({"cc": "cc"}), |dir| link(dir.join("early/cc"), "../other"));
    }

    /// An assembler comes where the C compiler looks for one first.
    #[test]
    fn by_an_assembler_that_comes() {
        let native = |dir: &Path| json!({"cc_flags": [format!("-B{}", dir.join("tools").display())]});
        compiler("as-comes", |_| (), native, |dir| link(dir.join("tools/as"), "../other"));
    }

    /// A library comes in a directory that the C compiler names to the linker only where it is there.
    #[test]
    fn by_a_library_that_comes() {
        let before = |project: &Project| fs::write(project.0.join("one/libfoo.a"), "one").unwrap();
        let native = |dir: &Path| {
            let dirs = format!("{0}/gone:{0}/one", dir.display());
            json!({"link_flags": ["-lfoo"], "env": [["LIBRARY_PATH", dirs]]})
        };
        compiler("library-comes", before, native, |dir| (dir.join("gone/libfoo.a"), "two".to_owned()));
    }

    /// The project has the tools of the run before the last one again, and there a library came. The run begins with the tools
    /// of the last run, and asks what they are until the load is over: its C compiler answers only then. What it finds with
    /// them is what the others were, too, so it is not to count once the run has started over.
    #[test]
    fn by_other_tools_while_it_asks_what_they_are() {
        let [ahead, behind] = ["ahead", "behind"].map(|which| {
            let project = Project::new(&format!("other-tools-{which}"), "-- one\n", 4);
            project.with_others();
            let [gone, one, loaded] = ["gone", "one", "loaded"].map(|name| project.0.join(name));
            fs::write(one.join("libfoo.a"), "one").unwrap();
            let tools = |env: Value| project.uses(&json!({"link_flags": ["-lfoo"], "env": env}));
            let these = || tools(json!([["LIBRARY_PATH", format!("{}:{}", gone.display(), one.display())]]));
            these();
            project.run();
            fs::write(&loaded, "").unwrap();
            tools(json!([["LIBRARY_PATH", one], ["WAITS_FOR", loaded]]));
            project.run();
            fs::remove_file(&loaded).unwrap();
            these();
            fs::create_dir(&gone).unwrap();
            fs::write(gone.join("libfoo.a"), "two").unwrap();
            // Nobody knows yet what this source imports, so Lean is asked for that once the project is there.
            project.write("Use.M3", TEXT);
            project
        });
        fs::remove_file(behind.kept()).unwrap();
        let [ahead, behind] = [ahead, behind].map(|project| {
            let loaded = project.0.join("loaded");
            let (is_good, _, _, [ends, said]) =
                project.try_with(&[("INCREMENTAL_PROFILE", "1"), ("LOADED", loaded.to_str().unwrap())]);
            assert!(is_good && loaded.exists(), "{said}");
            let started_over = |times: u8| said.contains(&format!("\"runs_that_started_over\":{times}"));
            (project.apart(&ends), started_over(1))
        });
        assert!(ahead.1 && !behind.1, "only the first one begins with a guess, which is wrong");
        assert!(behind.0.lines().any(|line| line.starts_with("ran ") && line.contains(":shared")), "{}", behind.0);
        assert_eq!(ahead.0, behind.0);
    }

    /// The files of a module that left the project go, but not those of one whose source is there, though Lake does not name it.
    #[test]
    fn by_a_source_that_lake_does_not_name() {
        let before = |project: &Project| {
            project.write("Use.M4", "import Fast\n");
            project.has(5);
            project.run();
            fs::remove_file(project.source("Use.M4")).unwrap();
            project.has(4);
            // What is kept has no such module, and its files are still there: another run of the same store made them.
            let (text, said) = (project.text_of_kept(), fs::read_to_string(project.file_of_lake()).unwrap());
            let mut lines: Vec<&str> = text.lines().collect();
            lines[1] = &said;
            fs::write(project.kept(), lines.join("\n") + "\n").unwrap();
        };
        let writes = |project: &Project| vec![(project.source("Use.M4"), "import Fast\n".to_owned())];
        let back = both_once("back", before, DECIDED, writes);
        assert_eq!((back.started_over, back.ran.len()), (true, 0));
        assert!(back.built.keys().any(|path| path.ends_with("Use/M4.olean")), "its files stay");
    }
}

/// What is kept is of the last run that came to its end, and says nothing of what became of a module. So a run that was broken
/// off leaves what an older one kept.
mod a_run_that_was_broken_off {
    use super::*;

    /// It is killed while it writes this file of the cache, with the project as it is now. The one from before stays whole, and
    /// so it is another project with which the next run begins.
    fn while_it_writes(name: &str, file: &str) {
        let before = |project: &Project| {
            let then = project.text_of_kept();
            // A text that Lean has not read yet, so that both files are written.
            project.write("Use.M4", "import Fast\n-- new\n");
            project.has(5);
            project.run_killed_at(&format!("{file} is written"));
            assert_eq!(project.text_of_kept(), then, "what an older run kept stays as it was");
            let has_new = |entry: fs::DirEntry| entry.file_name().to_str().unwrap().ends_with(".new");
            let cache = fs::read_dir(project.0.join("store/cache")).unwrap();
            assert!(cache.map(Result::unwrap).any(has_new), "it was killed before the new one was in its place");
        };
        let next = both_once(name, before, DECIDED, nothing);
        assert_eq!((next.started_over, next.ran.len()), (true, 0), "it had built all");
    }

    #[test]
    fn while_it_kept_the_project() {
        while_it_writes("killed-kept", "kept");
    }

    #[test]
    fn while_it_kept_the_headers() {
        while_it_writes("killed-headers", "headers-1");
    }

    /// The outputs of a module are in their places, and no record says so. What is kept is of the run before, in which the
    /// module had other imports.
    #[test]
    fn between_a_compile_and_its_record() {
        let killed = |text: &'static str| {
            move |project: &Project| {
                let then = project.text_of_kept();
                project.write("Use.M3", text);
                project.run_killed_at("ran");
                let olean = project.0.join("root/.lake/build/lib/lean/Use/M3.olean");
                assert_eq!(fs::read_to_string(olean).unwrap(), text, "the outputs are in their places");
                assert_eq!(project.text_of_kept(), then, "nothing was kept");
            }
        };
        let imports = both_once("killed-imports", killed(IMPORTS), DECIDED, nothing);
        assert_eq!((imports.started_over, names(&imports.ran)), (true, vec!["Use.M3"]));
        // With the same imports the guess holds, and the module compiles again all the same.
        let text = both_once("killed-text", killed(TEXT), DECIDED, nothing);
        assert_eq!((text.started_over, names(&text.ran)), (false, vec!["Use.M3"]));
    }

    /// A module has an error. The run came to its end and keeps the project, which is right: that the module has no result
    /// stands in the store. The next run begins with it, and where the module was repaired with another import, starts over.
    #[test]
    fn by_an_error_in_a_module() {
        let fails = |project: &Project| {
            let then = project.text_of_kept();
            project.write("Use.M3", "import Fast\nimport Use.M2\n-- fails\n");
            let (is_good, ran, _, _) = project.try_with(&[]);
            assert_eq!((is_good, names(&ran)), (false, vec!["Use.M3"]));
            assert_ne!(project.text_of_kept(), then, "it has the source as it is now");
        };
        let (again, _) = both("fails-again", fails, DECIDED, nothing);
        assert_eq!((again.is_good, again.started_over, names(&again.ran)), (false, false, vec!["Use.M3"]));
        let repaired = |project: &Project| {
            fails(project);
            project.write("Use.M3", IMPORTS);
        };
        let repaired = both_once("fails-repaired", repaired, DECIDED, nothing);
        assert_eq!((repaired.is_good, repaired.started_over, names(&repaired.ran)), (true, true, vec!["Use.M3"]));
    }

    /// Lake can not load the project. Nothing is kept or written at all, although the run had decided what has to compile.
    #[test]
    fn by_an_error_in_the_load() {
        let all = ["store", "root/.lake"];
        let before = |project: &Project| {
            project.write("Use.M3", TEXT);
            let then = left(project, &all);
            let (failed, said) = project.run_while(Some(DECIDED), &Vec::new(), true);
            assert_eq!((failed.is_good, failed.ran.len(), &*failed.ends), (false, 0, ""), "{said}");
            assert!(said.contains("lakeside ended before it answered"), "{said}");
            assert_eq!(others(&then, &left(project, &all)), BTreeSet::new());
        };
        let next = both_once("load-same", before, DECIDED, nothing);
        assert_eq!((next.started_over, names(&next.ran)), (false, vec!["Use.M3"]), "the next one does it");
        let repaired = |project: &Project| {
            before(project);
            project.says(&project.with_option());
        };
        let repaired = both_once("load-repaired", repaired, DECIDED, nothing);
        assert_eq!(
            (repaired.started_over, repaired.ran.len()),
            (true, 4),
            "the lakefile was repaired with another option"
        );
    }
}

/// The guess and what Lake loads rest on the same sources, and a run reads each of them once for both. What else a run reads,
/// such as the programs that stand in for a C compiler, is the same with a small source and with a large one. Lake waits here
/// until the run has decided, so that each run does the same.
#[test]
fn a_run_that_begins_with_a_guess_reads_each_source_once() {
    let size: usize = 8 << 20;
    let [small, large] = [1, size].map(|size| {
        let project = Project::new(&format!("reads-{size}"), "-- one\n", 4);
        project.write("Use.M3", &format!("import Fast\n--{}\n", "x".repeat(size)));
        settle();
        assert_eq!(project.run().0.len(), 5);
        // The first run after a compile reads its outputs, which here are copies of the source, and the next one knows them.
        [0, 1].map(|_| {
            let (came, said) = project.run_while(Some(DECIDED), &Vec::new(), false);
            assert!(came.is_good && came.began && !came.started_over && came.ran.is_empty(), "{said}");
            came.cost.read
        })
    });
    let ([after, more], size) = ([0, 1].map(|at| large[at] - small[at]), size as u64);
    println!("for a source of {size} bytes: {after} more are read right after the compile, and then {more}");
    assert!((size * 9 / 10..size * 3 / 2).contains(&more), "{more} bytes more are read for a source of {size}");
}

/// Such a run finds twice what the C compiler is, and reads the bytes of its files once for both.
#[test]
fn a_run_that_begins_with_a_guess_reads_the_c_compiler_once() {
    let project = Project::new("reads-compiler", "-- one\n", 4);
    project.run();
    // The first run after a compile reads its outputs too.
    let [_, read] = [0, 1].map(|_| {
        let (came, said) = project.run_while(Some(DECIDED), &Vec::new(), false);
        assert!(came.is_good && came.began && !came.started_over && came.ran.is_empty(), "{said}");
        came.cost.read
    });
    let size = fs::metadata(env!("CARGO_BIN_EXE_stand-in")).unwrap().len();
    println!("{read} bytes are read, and the C compiler has {size}");
    assert!((size..size * 3 / 2).contains(&read), "{read} bytes are read, and the C compiler has {size}");
}

/// What else Lake makes is said once, whether the run begins with a guess, starts over, or fails.
#[test]
fn what_else_lake_makes_is_said_once() {
    let project = Project::new("others", "-- one\n", 4);
    let mut json = project.of_count(4);
    json["others"] = json!(["the program p"]);
    project.says(&json);
    let times = || project.run_said().2.matches("`lake build` makes the program p too").count();
    assert_eq!(times(), 1, "the first run");
    settle();
    assert_eq!(times(), 1, "a run that begins with a guess");
    project.write("Use.M3", TEXT);
    assert_eq!(times(), 1, "a source was written right before");
    for is_kept in [true, false] {
        if !is_kept {
            fs::remove_file(project.kept()).unwrap();
        }
        settle();
        let (is_good, _, _, [_, said]) = project.try_of(&["Use.None"], &[]);
        assert!(!is_good && said.matches("`lake build` makes the program p too").count() == 1, "{said}");
    }
}

/// Nothing of what is kept is believed, so whatever stands in that file, the run comes to the same.
#[test]
fn a_kept_project_that_is_damaged_costs_time_alone() {
    let project = Project::new("damaged", "-- one\n", 4);
    project.run();
    let good = project.text_of_kept();
    let (first, said) = good.split_once('\n').unwrap();
    let other_root = good.replace("\"root\":\"", "\"root\":\"/");
    let cut = good[..good.len() / 2].to_owned();
    let twice = format!("{good}{said}");
    for damaged in
        [String::new(), said.to_owned(), format!("{first}\n"), format!("{first} \n{said}"), twice, other_root, cut]
    {
        fs::write(project.kept(), &damaged).unwrap();
        settle();
        assert_eq!(project.run().0, BTreeMap::new(), "{damaged}");
        assert_eq!(project.text_of_kept(), good, "it is written anew");
    }
}

/// The C compiler, or a place where it looks, becomes another one while a build runs, and then a step runs. What that step made
/// is not of the compiler that the run had asked about before. So it is in no record: with all as before, it would be kept.
///
/// The run has asked before the change, for the steps of another module: the compile that makes the change waits for what they
/// make. So this is no matter of which is faster.
mod a_c_compiler_that_changes_while_a_build_runs {
    use super::*;

    /// `native` says what the native compiles use. `path` is a link to `was`, or not there, and the compile of a module lets it
    /// lead to `to`. After that build it is as before.
    fn changes(name: &str, native: &Value, path: &str, was: Option<&str>, to: &str) {
        let is_kept = ["guess", "plain"].map(|begins| {
            let project = Project::of(&format!("{name}-{begins}"), "-- one\n", 4, 2);
            project.with_others();
            let link = project.0.join(path);
            let as_before = || {
                let _ = fs::remove_file(&link);
                if let Some(was) = was {
                    symlink(was, &link).unwrap();
                }
            };
            as_before();
            let native = native.to_string().replace('@', project.0.to_str().unwrap());
            project.uses(&serde_json::from_str(&native).unwrap());
            let build = || {
                let (is_good, _, _, [ends, said]) = project.try_with(&[]);
                assert!(is_good, "{name}, {begins}: {said}");
                (ends.lines().any(|line| line.starts_with("ran ") && line.contains("Fast:c.o")), ends)
            };
            build();
            if begins == "plain" {
                fs::remove_file(project.0.join("store/cache/kept")).unwrap();
            }
            let other = project.0.join("root/.lake/build/ir/Fast/A1.c.o.export");
            assert!(other.exists(), "{}", other.display());
            project.write("Fast.A1", "-- another text\n");
            let waits = format!("-- waits until {} has another text", other.display());
            project.write_fast(&format!("import Fast.A1\n{waits}\n-- links {} to {to}\n", link.display()));
            let (has_run, ends) = build();
            assert!(has_run && link.is_symlink(), "{name}, {begins}: the step runs after the change: {ends}");
            as_before();
            !build().0
        });
        assert_eq!(
            is_kept, [false; 2],
            "{name}: what another compiler made is kept after a run with a guess, and after a plain one"
        );
    }

    #[test]
    fn by_a_header() {
        changes("late-header", &json!({}), "headers/it.h", Some("../one/it.h"), "../two/it.h");
    }

    #[test]
    fn by_a_header_that_comes() {
        changes("late-header-comes", &json!({}), "headers/it.h", None, "../two/it.h");
    }

    #[test]
    fn by_a_link_to_headers() {
        changes("late-link", &json!({"cc_flags": ["-I", "@/now"]}), "now", Some("one"), "two");
    }

    #[test]
    fn by_headers_that_come() {
        changes("late-headers", &json!({"cc_flags": ["-I", "@/gone"]}), "gone", None, "two");
    }

    #[test]
    fn by_an_earlier_c_compiler() {
        changes("late-cc", &json!({"cc": "cc"}), "early/cc", None, "../other");
    }

    #[test]
    fn by_an_assembler_that_comes() {
        changes("late-as", &json!({"cc_flags": ["-B@/tools"]}), "tools/as", None, "../other");
    }
}
