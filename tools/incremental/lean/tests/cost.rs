//! What `leanplug` itself does for each module that compiles, counted in the bytes that it reads and writes. The compiler, Lake
//! and the C compiler are a program that stands in for them (`programs/stand_in.rs`).
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

use incremental::ability::ABILITIES;
use incremental::message::{Answer, Question};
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

/// The size of the shared library that each module of `Use` loads.
const LIBRARY: u64 = 1 << 20;

/// The ability that each record of this version has.
const COMPARES: &str = "compares-the-bytes-read";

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

/// The kernel refuses the program each thread, and no process. It loads the project all the same, and says why nothing compiles.
#[cfg(target_arch = "x86_64")]
#[test]
fn a_build_that_gets_no_thread_says_so() {
    use libc::{BPF_ABS, BPF_JEQ, BPF_JMP, BPF_JSET, BPF_K, BPF_LD, BPF_RET, BPF_W, SECCOMP_RET_ERRNO, sock_filter};
    use std::os::unix::process::CommandExt as _;
    let refuse = || {
        let one = |code: u32, jt, jf, k| sock_filter { code: code as u16, jt, jf, k };
        let mut lines = [
            one(BPF_LD | BPF_W | BPF_ABS, 0, 0, 0),
            // The C library takes the older call then.
            one(BPF_JMP | BPF_JEQ | BPF_K, 3, 0, libc::SYS_clone3 as u32),
            one(BPF_JMP | BPF_JEQ | BPF_K, 0, 4, libc::SYS_clone as u32),
            one(BPF_LD | BPF_W | BPF_ABS, 0, 0, 16),
            one(BPF_JMP | BPF_JSET | BPF_K, 1, 2, libc::CLONE_THREAD as u32),
            one(BPF_RET | BPF_K, 0, 0, SECCOMP_RET_ERRNO | libc::ENOSYS as u32),
            one(BPF_RET | BPF_K, 0, 0, SECCOMP_RET_ERRNO | libc::EAGAIN as u32),
            one(BPF_RET | BPF_K, 0, 0, libc::SECCOMP_RET_ALLOW),
        ];
        let program = libc::sock_fprog { len: lines.len() as u16, filter: lines.as_mut_ptr() };
        // SAFETY: system calls with numbers, and with what lives until they return.
        let is_set = unsafe {
            libc::prctl(libc::PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0) == 0
                && libc::prctl(libc::PR_SET_SECCOMP, libc::SECCOMP_MODE_FILTER, &raw const program) == 0
        };
        if is_set { Ok(()) } else { Err(std::io::Error::last_os_error()) }
    };
    let project = Project::new("no-thread", "-- one\n", 40);
    let mut command = Command::new(env!("CARGO_BIN_EXE_leanplug"));
    // SAFETY: it makes system calls alone.
    let command = unsafe { project.with(&mut command, &[], &[]).pre_exec(refuse) };
    let ran = command.output().unwrap();
    let said = String::from_utf8_lossy(&ran.stderr);
    assert_eq!(ran.status.code(), Some(2), "{said}");
    assert!(said.contains("a thread that compiles: "), "{said}");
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
    // Right after a build of the programs that stand in, they are young, and the recorder reads each again at its look.
    settle();
    let [few, more, most] = [16, 32, 64].map(cost_of);
    println!("{few:?}\n{more:?}\n{most:?}");
    for (what, of) in [("read", (|cost| cost.read) as fn(Cost) -> u64), ("written", |cost| cost.written)] {
        let [few, more, most] = [few, more, most].map(|cost| i64::try_from(of(cost)).unwrap());
        let (early, late) = ((more - few) / 16, (most - more) / 32);
        println!("{what} for each module: {early}, {late}");
        let totals = format!("{few}, {more} and {most} bytes are {what} for 16, 32 and 64 modules");
        assert!(early >= 0 && late >= 0, "{totals}: a build of more modules is {what} less");
        assert!(late < i64::try_from(LIBRARY / 16).unwrap(), "{late} bytes are {what} for each module: {totals}");
        assert!(
            late < early * 5 / 4,
            "{early} bytes are {what} for each of the first modules, and {late} for each later one: {totals}"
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
    project.say_made_by(plug::VERSION, COMPARES, "Use");
    assert_eq!(project.run().0, BTreeMap::new(), "nothing changed, and this version made it");
    project.say_made_by("4", COMPARES, "Use");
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

/// At the end of a run in which a module compiled, what the project said as it was loaded is asked for no second time. So such a run
/// asks as many questions more than one in which nothing compiled, however many modules there are.
#[test]
fn a_run_asks_no_more_at_its_end_the_more_modules_there_are() {
    let more_of = |count: usize| {
        let project = Project::new(&format!("asked-once-{count}"), "-- one\n", count);
        project.run();
        let asked = |compiles: &[&str]| {
            let (ran, _, said) = project.run_with(&[("INCREMENTAL_PROFILE", "1")]);
            assert_eq!(names(&ran), compiles, "{said}");
            let line =
                said.lines().find(|line| line.contains("\"profile\"")).unwrap_or_else(|| panic!("no line: {said}"));
            let profile: Value = serde_json::from_str(line).unwrap();
            profile["profile"]["counts"]["questions_to_the_plug_in"].as_u64().unwrap()
        };
        let nothing_ran = asked(&[]);
        project.write("Use.M3", "import Fast\n-- two\n");
        let one_ran = asked(&["Use.M3"]);
        println!("{count} modules: {nothing_ran} questions, and {one_ran} where one compiled");
        assert!(nothing_ran > count as u64, "it asks something for each module: {nothing_ran}");
        one_ran - nothing_ran
    };
    // Of only four all are in the row of the one that compiled.
    assert_eq!(more_of(32), more_of(8));
}

/// What a module asks, whether it can be kept, and what its compile gets come from the project as the program loaded it. A compile
/// of the run writes what Lake loads the project from, so that one of the three is another one from then on, and neither of the
/// other two. The run goes on with the project that it has, and says that it changed. The next run keeps no module.
mod a_project_that_a_compile_of_the_run_changes {
    use super::*;

    /// The project, built once more after a compile gave the library of its modules this `value` for `part`.
    fn after(part: &str, value: impl Fn(&Path) -> Value) -> (Project, [String; 2]) {
        let project = Project::new(&format!("loaded-{part}"), "-- one\n", 4);
        let (file, needed) = (project.file_of_lake(), project.0.join("root/needed"));
        fs::write(&needed, "1").unwrap();
        let mut json = project.of_count(4);
        json["loaded"] = json!([file]);
        project.says(&json);
        project.run();
        assert_eq!(project.compiled(), [""; 0], "nothing changed");
        json["libs"][1][part] = value(&needed);
        project.write("Use.M3", &format!("import Fast\n-- writes {} with {json}\n", file.display()));
        let (ran, _, said) = project.run_said();
        assert_eq!(names(&ran), ["Use.M3"], "{said}");
        assert!(said.contains("project.json changed while this run had it loaded"), "{said}");
        let said = project.try_with(&[]).3;
        (project, said)
    }

    fn compiles_all_once((project, [ends, said]): (Project, [String; 2])) {
        let compiled = (0..4).filter(|at| ends.contains(&format!("ran       Use.M{at}:"))).count();
        assert_eq!(compiled, 4, "{ends}{said}");
        assert_eq!(project.compiled(), [""; 0], "nothing changed since");
    }

    #[test]
    fn so_that_each_module_asks_for_one_file_more() {
        compiles_all_once(after("needs", |needed| json!([[needed, false]])));
    }

    #[test]
    fn so_that_no_module_can_be_kept() {
        let (_project, [ends, _]) = after("unsupported", |_| json!("this program can not compile it"));
        let refused = |at: &i32| ends.contains(&format!("failed    Use.M{at}: this program can not compile it"));
        // The others need the first one.
        assert_eq!((0..4).filter(refused).collect::<Vec<_>>(), [0, 3], "{ends}");
        assert!(!ends.lines().any(|line| line.starts_with("kept ") && line.contains(" Use.M")), "{ends}");
    }

    #[test]
    fn so_that_each_compile_gets_something_else() {
        compiles_all_once(after("identity", |_| json!({"package": "p", "more": 1})));
    }

    /// The source of a module that was kept by then, with other imports. What the module asks and what its compile gets are of the source
    /// as the program read it, and stay so. But the module asks for its source too, so it does not stay kept: its compile finds
    /// that the source changed.
    #[test]
    fn so_that_a_kept_module_has_another_source() {
        let project = Project::new("loaded-source", "-- one\n", 4);
        project.run();
        let source = project.source("Use.M0");
        project.write("Use.M3", &format!("import Fast\n-- writes {} with -- another\n", source.display()));
        let (is_good, ran, _, [ends, _]) = project.try_with(&[]);
        assert_eq!((is_good, names(&ran)), (false, vec!["Use.M3"]), "{ends}");
        assert!(ends.contains("failed    Use.M0: its source changed since its header was read"), "{ends}");
        assert_eq!(project.compiled(), ["Use.M0"]);
        assert_eq!(project.compiled(), [""; 0], "nothing changed since");
    }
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

/// An earlier version did not compare the bytes that a compile read, and its records say nothing of that. Such a record of a module
/// whose own code read a file is not used, and the module compiles once more. One whose code found nothing there is kept, and so is
/// one that looked for nothing.
#[test]
fn a_module_whose_own_code_read_a_file_compiles_once_more_where_nobody_compared_the_bytes() {
    let project = Project::new("compares", "-- one\n", 3);
    fs::write(project.0.join("root/item"), "a file").unwrap();
    project.write("Use.M0", "import Fast\n-- looks for item\n");
    project.write("Use.M1", "import Fast\n-- looks for nothing\n");
    assert_eq!(names(&project.run().0), ["Fast", "Use.M0", "Use.M1", "Use.M2"], "all of them compile from nothing");
    assert_eq!(project.run().0, BTreeMap::new(), "nothing changed");
    let dir = project.0.join("store");
    let mut store = Store::open(&dir).unwrap();
    let records: Vec<Record> =
        store.units().flat_map(|unit| store.records(unit)).map(|record| Record::clone(record)).collect();
    assert!(records.iter().all(|record| record.maker.by[ABILITIES] == COMPARES), "each record says it");
    fs::remove_dir_all(dir.join("records")).unwrap();
    fs::create_dir(dir.join("records")).unwrap();
    let maker = Maker { plugin: "lean".to_owned(), version: plug::VERSION.to_owned(), ..Maker::default() };
    store.write(&Rc::new(maker), records).unwrap();
    let (is_good, ran, _, [ends, said]) = project.try_with(&[]);
    assert!(is_good, "{said}");
    assert_eq!(names(&ran), ["Use.M0"]);
    let lacks = "an earlier version could miss that somebody changed a file after the own code of a module had read it";
    let why = |line: &&str| line.contains("Use.M0") && line.contains(lacks);
    assert_eq!((ends.lines().filter(why).count(), ends.matches(lacks).count()), (1, 1), "{ends}");
    assert_eq!(said.matches(&format!("1 unit started once more: {lacks}")).count(), 1, "{said}");
    let (_, ran, _, said) = project.try_with(&[]);
    assert!(ran.is_empty() && !said.concat().contains(lacks), "{said:?}");
}

/// Somebody has a file mapped for writing, and closed it. After the first change no later one moves the time of the file, until the kernel
/// wrote it out to the disk.
struct Map(*mut u8);

impl Map {
    fn new(path: &Path) -> Self {
        let file = fs::File::options().read(true).write(true).open(path).unwrap();
        let (rights, how) = (libc::PROT_READ | libc::PROT_WRITE, libc::MAP_SHARED);
        let at = unsafe { libc::mmap(std::ptr::null_mut(), 1, rights, how, std::os::fd::AsRawFd::as_raw_fd(&file), 0) };
        assert_ne!(at, libc::MAP_FAILED);
        Self(at.cast())
    }

    fn put(&self, letter: u8) {
        unsafe { self.0.write_volatile(letter) };
    }
}

impl Drop for Map {
    fn drop(&mut self) {
        unsafe { libc::munmap(self.0.cast(), 1) };
    }
}

/// The own code of a module opens a file, and that is known only once its compile ended. Somebody changes the file while the compile
/// runs and after it read it, in one of these ways. The module compiles again, and it is kept where nothing changed.
#[test]
fn a_module_compiles_again_where_a_file_changed_after_its_compile_read_it() {
    #[derive(Clone, Copy, Debug, PartialEq)]
    enum Change {
        No,
        Write,
        AnotherFile,
        /// The time of its bytes is the one from before.
        TimeSetBack,
        /// All of its times are the ones from before.
        ThroughMap,
    }
    let once = |change: Change, is_known: bool| {
        let project = Project::new(&format!("read-{change:?}-{is_known}"), "-- one\n", 1);
        let [item, other] = ["item", "other"].map(|name| project.0.join("root").join(name));
        let gate = project.0.join("gate");
        let source = format!("import Fast\n-- reads item and waits for {}\n", gate.display());
        // Builds it. The change comes once the compile has read the file.
        let build = |change: &dyn Fn()| {
            std::thread::scope(|scope| {
                let run = scope.spawn(|| project.run().0);
                let mut is_changed = false;
                while !run.is_finished() {
                    if gate.exists() {
                        if !std::mem::replace(&mut is_changed, true) {
                            change();
                        }
                        fs::remove_file(&gate).unwrap();
                    }
                    std::thread::sleep(std::time::Duration::from_millis(1));
                }
                names(&run.join().unwrap()).into_iter().map(str::to_owned).collect::<Vec<_>>()
            })
        };
        let nothing = || ();
        fs::write(&item, "1").unwrap();
        project.write("Use.M0", &source);
        if is_known {
            build(&nothing);
            project.write("Use.M0", &format!("{source}-- once more\n"));
        }
        let map = Map::new(&item);
        map.put(b'1');
        let map = std::cell::Cell::new((change == Change::ThroughMap).then_some(map));
        std::thread::sleep(std::time::Duration::from_millis(60));
        let stamp = || fs::metadata(&item).map(|is| (is.ctime(), is.ctime_nsec(), is.ino())).unwrap();
        let is_unmoved = std::cell::Cell::new(false);
        let ran = build(&|| {
            let before = stamp();
            match change {
                Change::No => {}
                Change::Write => fs::write(&item, "2").unwrap(),
                Change::AnotherFile => {
                    fs::write(&other, "2").unwrap();
                    fs::rename(&other, &item).unwrap();
                }
                Change::TimeSetBack => {
                    let was = fs::metadata(&item).unwrap().modified().unwrap();
                    fs::write(&item, "2").unwrap();
                    fs::File::options().write(true).open(&item).unwrap().set_modified(was).unwrap();
                }
                Change::ThroughMap => map.take().unwrap().put(b'2'),
            }
            is_unmoved.set(stamp() == before);
        });
        assert!(ran.contains(&"Use.M0".to_owned()), "{change:?}: {ran:?}");
        if change == Change::ThroughMap && !is_unmoved.get() {
            return false;
        }
        let next = build(&nothing);
        let read = fs::read_to_string(gate.with_extension("read")).unwrap();
        assert_eq!(
            read,
            fs::read_to_string(&item).unwrap(),
            "{change:?}, known {is_known}: kept with what it read before"
        );
        assert!(change != Change::No || next.is_empty(), "nothing changed, and {next:?} compiled");
        assert_eq!(build(&nothing), Vec::<String>::new(), "{change:?}: nothing changed since");
        true
    };
    for change in [Change::No, Change::Write, Change::AnotherFile, Change::TimeSetBack, Change::ThroughMap] {
        for is_known in [false, true] {
            let is_shown = (0..10).any(|_| once(change, is_known));
            assert!(is_shown, "the write moved the time in each of ten scenes, so this shows nothing");
        }
    }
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

/// A project in which no library makes native code starts no C compiler. Where a library does, the C compiler starts, so the
/// mark that it leaves can be seen.
#[test]
fn a_project_without_native_code_starts_no_c_compiler() {
    for is_native in [true, false] {
        let project = Project::new(&format!("no-native-{is_native}"), "-- one\n", 4);
        let (marks, cc) = (project.0.join("cc-ran"), project.0.join("cc-that-marks"));
        let driver = project.0.join("toolchain/cc");
        fs::write(&cc, format!("#!/bin/sh\necho >> '{}'\nexec '{}' \"$@\"\n", marks.display(), driver.display()))
            .unwrap();
        fs::set_permissions(&cc, fs::Permissions::from_mode(0o755)).unwrap();
        project.uses(&json!({"cc": cc}));
        if !is_native {
            let file = project.0.join("root/project.json");
            let mut json: Value = serde_json::from_slice(&fs::read(&file).unwrap()).unwrap();
            for flag in ["precompile_modules", "precompile_imports", "should_precompile", "is_plugin"] {
                json["libs"][0]["native"][flag] = json!(false);
            }
            fs::write(file, json.to_string()).unwrap();
        }
        project.run();
        assert_eq!(marks.exists(), is_native, "a library makes native code: {is_native}");
    }
}

/// What came of a run.
struct Came {
    is_good: bool,
    ran: BTreeMap<String, String>,
    /// What became of each unit, and all that is in the build directory after it, with `@` for the directory of the project.
    ends: String,
    built: BTreeMap<PathBuf, String>,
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

/// What was written right before a look can change again and nothing would show it, so it is read once more later in that run.
fn settle() {
    std::thread::sleep(std::time::Duration::from_millis(100));
}

/// The start of a text for a path that becomes a link (`tests/programs/stand_in.rs`).
const LINK: &str = "a link to ";

/// What happens to a project while Lake loads it: each of these files gets this text.
type Writes = Vec<(PathBuf, String)>;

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

    /// Builds it. While Lake loads it, these files are written, and at the end the load can fail.
    fn run_while(&self, writes: &Writes, fails: bool) -> (Came, String) {
        let loading = json!({"write": writes, "fails": fails}).to_string();
        let (is_good, ran, _, [ends, said]) = self.try_with(&[("LOADING", &*loading)]);
        (Came { is_good, ran, ends: self.apart(&ends), built: left(self, &["root/.lake"]) }, said)
    }

    /// Builds it, and gives which modules compiled. Where none did, no step ran either.
    fn compiled(&self) -> Vec<String> {
        let (came, said) = self.run_while(&Vec::new(), false);
        assert!(came.is_good, "{said}");
        assert!(!came.ran.is_empty() || !came.has_run(), "{}", came.ends);
        came.ran.into_keys().collect()
    }

    /// Begins to build it and kills that run once it has come to this place (`src/hold.rs`).
    fn run_killed_at(&self, place: &str) {
        let holds = self.0.join("holds");
        let _ = fs::remove_dir_all(&holds);
        fs::create_dir(&holds).unwrap();
        fs::write(holds.join(format!("{place}.hold")), "").unwrap();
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
}

impl Came {
    /// Whether a unit ran, a module or a step.
    fn has_run(&self) -> bool {
        self.ends.lines().any(|line| line.starts_with("ran "))
    }
}

/// The last module with another text and the same imports, and with one import less.
const TEXT: &str = "import Fast\nimport Use.M2\n-- two\n";
const IMPORTS: &str = "import Fast\n-- two\n";

/// The project becomes another one while Lake loads it. A lakefile can do that, and so can anybody else. The run has looked at
/// nothing of the project by then, so it comes to the same as where all was so before it began.
mod a_project_that_changes_while_lake_loads_it {
    use super::*;

    /// Two projects that are the same, were built once and then went through `before`. In one this is written while Lake loads
    /// it, and in the other one before the run. The run after it finds all made. Gives what came of the first.
    fn changes(name: &str, before: impl Fn(&Project), writes: impl Fn(&Project) -> Writes) -> Came {
        let [during, earlier] = ["during", "earlier"].map(|which| {
            let project = Project::new(&format!("{name}-{which}"), "-- one\n", 4);
            project.run();
            before(&project);
            project
        });
        let (came, said) = during.run_while(&writes(&during), false);
        assert!(came.is_good, "{name}: {said}");
        for (path, text) in writes(&earlier) {
            fs::create_dir_all(path.parent().unwrap()).unwrap();
            if let Some(to) = text.strip_prefix(LINK) {
                let _ = fs::remove_file(&path);
                symlink(to, path).unwrap();
            } else {
                fs::write(path, text).unwrap();
            }
        }
        let (same, said) = earlier.run_while(&Vec::new(), false);
        assert_eq!((&came.ends, &came.ran), (&same.ends, &same.ran), "{name}: {said}");
        assert_eq!(others(&came.built, &same.built), BTreeSet::new(), "{name}: what was built");
        assert_eq!(during.compiled(), [""; 0], "{name}: the run after it");
        came
    }

    fn source(name: &str, text: &str) {
        let source = changes(name, |_| (), |project| vec![(project.source("Use.M3"), text.to_owned())]);
        assert_eq!(names(&source.ran), ["Use.M3"]);
    }

    #[test]
    fn by_a_source() {
        source("text", TEXT);
    }

    #[test]
    fn by_an_import() {
        source("import", IMPORTS);
    }

    #[test]
    fn by_the_lakefile() {
        let writes = |project: &Project| vec![(project.file_of_lake(), project.with_option().to_string())];
        assert_eq!(changes("lakefile", |_| (), writes).ran.len(), 4, "each module of that library compiles again");
    }

    #[test]
    fn by_a_new_module() {
        let writes = |project: &Project| {
            let of_lake = (project.file_of_lake(), project.of_count(5).to_string());
            vec![(project.source("Use.M4"), "import Fast\n".to_owned()), of_lake]
        };
        assert_eq!(names(&changes("module", |_| (), writes).ran), ["Use.M4"]);
    }

    /// The toolchain changes after Lake has looked at it, a module compiles, and then the old bytes of the toolchain are there
    /// again. By its digest it is the one of before, and what the other one made is not to be taken for a result of it.
    #[test]
    fn by_the_toolchain() {
        let project = Project::new("comes-back", "-- one\n", 4);
        project.run();
        project.write("Use.M3", TEXT);
        let file = project.0.join("toolchain/Init.olean");
        let (first, said) = project.run_while(&vec![(file.clone(), "as it was!".to_owned())], false);
        assert_eq!((first.is_good, names(&first.ran)), (true, vec!["Use.M3"]), "{said}");
        fs::write(file, "as it came").unwrap();
        // Lake says the same digest, with the times of now.
        project.has(4);
        assert_eq!(project.compiled(), ["Use.M3"], "another toolchain made what it has");
        assert_eq!(project.compiled(), [""; 0]);
    }

    /// A file in a directory in which the C compiler looks for headers.
    #[test]
    fn by_a_header() {
        let writes = |project: &Project| vec![(project.0.join("headers/new.h"), "int one;\n".to_owned())];
        let header = changes("header", |_| (), writes);
        assert!(header.has_run(), "the C code compiles again: {}", header.ends);
    }

    /// What the C compiler is rests on what is not there too, and on where a path leads. `before` makes what is around the
    /// project, `native` says what its native compiles use, and `now` is what comes while Lake loads the project.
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
        let came = changes(name, built, |project| vec![now(&project.0)]);
        assert!(came.has_run(), "{name}: the C code compiles again: {}", came.ends);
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
        // A native action has `PATH` first in its environment, as `lakeside` says (`toolsOf`).
        let native =
            |dir: &Path| json!({"cc": "cc", "env": [["PATH", format!("{0}/early:{0}/toolchain", dir.display())]]});
        compiler("cc-comes", |_| (), native, |dir| link(dir.join("early/cc"), "../other"));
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
}

/// A run that ends before its time leaves nothing that the next one takes for more than it is.
mod a_run_that_was_broken_off {
    use super::*;

    /// It is killed while it writes what the starts of the sources say. The file from before stays whole.
    #[test]
    fn while_it_kept_the_headers() {
        let project = Project::new("killed-headers", "-- one\n", 4);
        project.run();
        let headers = |ends: &str| {
            let mut all = left(&project, &["store/cache"]);
            all.retain(|path, _| path.to_str().unwrap().contains("headers-") && path.to_str().unwrap().ends_with(ends));
            all
        };
        let then = headers("-1");
        assert_eq!(then.len(), 1, "{then:?}");
        // A text that Lean has not read yet, so that the file is written.
        project.write("Use.M4", "import Fast\n-- new\n");
        project.has(5);
        project.run_killed_at("headers are written");
        assert_eq!(headers("-1"), then, "the file from before stays as it was");
        assert_eq!(headers(".new").len(), 1, "it was killed before the new one was in its place");
        assert_eq!(project.compiled(), [""; 0], "it had built all");
        assert_ne!(headers("-1"), then);
    }

    /// The outputs of a module are in their places, and no record says so.
    #[test]
    fn between_a_compile_and_its_record() {
        for (name, text) in [("killed-imports", IMPORTS), ("killed-text", TEXT)] {
            let [killed, whole] = ["killed", "whole"].map(|which| {
                let project = Project::new(&format!("{name}-{which}"), "-- one\n", 4);
                project.run();
                project.write("Use.M3", text);
                project
            });
            killed.run_killed_at("ran");
            let olean = killed.0.join("root/.lake/build/lib/lean/Use/M3.olean");
            assert_eq!(fs::read_to_string(olean).unwrap(), text, "the outputs are in their places");
            assert_eq!((killed.compiled(), whole.compiled()), (vec!["Use.M3".to_owned()], vec!["Use.M3".to_owned()]));
            let made = ["root/.lake/build/lib", "root/.lake/build/ir"];
            assert_eq!(others(&left(&killed, &made), &left(&whole, &made)), BTreeSet::new(), "{name}: what was built");
            assert_eq!(killed.compiled(), [""; 0], "{name}");
        }
    }

    /// A module has an error, and compiles again until it is repaired.
    #[test]
    fn by_an_error_in_a_module() {
        let project = Project::new("fails", "-- one\n", 4);
        project.run();
        project.write("Use.M3", "import Fast\nimport Use.M2\n-- fails\n");
        for _ in 0..2 {
            let (is_good, ran, _, _) = project.try_with(&[]);
            assert_eq!((is_good, names(&ran)), (false, vec!["Use.M3"]));
        }
        project.write("Use.M3", IMPORTS);
        assert_eq!(project.compiled(), ["Use.M3"]);
        assert_eq!(project.compiled(), [""; 0]);
    }

    /// Lake can not load the project. Then nothing at all is written.
    #[test]
    fn by_an_error_in_the_load() {
        let project = Project::new("load", "-- one\n", 4);
        project.run();
        project.write("Use.M3", TEXT);
        let all = ["store", "root/.lake"];
        let then = left(&project, &all);
        let (failed, said) = project.run_while(&Vec::new(), true);
        assert_eq!((failed.is_good, failed.ran.len(), &*failed.ends), (false, 0, ""), "{said}");
        assert!(said.contains("lakeside ended before it answered"), "{said}");
        assert_eq!(others(&then, &left(&project, &all)), BTreeSet::new());
        assert_eq!(project.compiled(), ["Use.M3"], "the next one does it");
    }
}

/// The files of a module that left the project stay while its source is there, though Lake does not name it, and go with it.
#[test]
fn what_a_module_left_stays_while_its_source_is_there() {
    let project = Project::new("stays", "-- one\n", 4);
    project.write("Use.M4", "import Fast\n");
    project.has(5);
    project.run();
    project.has(4);
    let olean = project.0.join("root/.lake/build/lib/lean/Use/M4.olean");
    assert_eq!((project.compiled().len(), olean.exists()), (0, true));
    fs::remove_file(project.source("Use.M4")).unwrap();
    assert_eq!((project.compiled().len(), olean.exists()), (0, false));
}

/// What else a run reads, such as the programs that stand in for a C compiler, is the same with a small source and with a large
/// one.
#[test]
fn a_run_reads_each_source_once() {
    let size: usize = 8 << 20;
    let [small, large] = [1, size].map(|size| {
        let project = Project::new(&format!("reads-{size}"), "-- one\n", 4);
        project.write("Use.M3", &format!("import Fast\n--{}\n", "x".repeat(size)));
        settle();
        assert_eq!(project.run().0.len(), 5);
        // The first run after a compile reads its outputs, which here are copies of the source, and the next one knows them.
        [0, 1].map(|_| {
            settle();
            let (ran, cost) = project.run();
            assert_eq!(ran, BTreeMap::new());
            cost.read
        })
    });
    let ([after, more], size) = ([0, 1].map(|at| large[at] - small[at]), size as u64);
    println!("for a source of {size} bytes: {after} more are read right after the compile, and then {more}");
    assert!((size * 9 / 10..size * 3 / 2).contains(&more), "{more} bytes more are read for a source of {size}");
}

/// The recorder sees a step run its assembler, and the record of the step has the digest of that file. A run reads the bytes of that
/// program once, whether one step runs or many: the engine hands the digests that recorders read in the run to the plug-in, and the
/// recorder of a later step reads a file again only where its stamp moved.
///
/// One job at a time: steps that begin before the record of the first one came each read all programs that they run, and how many
/// those are is a matter of time.
#[test]
fn a_run_reads_the_c_compiler_once() {
    let (size, steps): (usize, usize) = (8 << 20, 16);
    let imports: String = (1..steps).map(|at| format!("import Fast.A{at}\n")).collect();
    let [small, large] = [1, size].map(|size| {
        let project = Project::of(&format!("reads-compiler-{size}"), "-- one\n", 4, steps);
        // An assembler of that size, which the C compiler runs. What stands behind a program does not change what it does.
        let tools = project.0.join("tools");
        fs::create_dir(&tools).unwrap();
        fs::copy(env!("CARGO_BIN_EXE_stand-in"), tools.join("as")).unwrap();
        fs::write(tools.join("as"), [fs::read(tools.join("as")).unwrap(), vec![0; size]].concat()).unwrap();
        project.uses(&json!({"cc_flags": [format!("-B{}", tools.display())]}));
        settle();
        let run = || {
            let (is_good, ran, cost, [_, said]) = project.try_of(&["--jobs", "1"], &[]);
            assert!(is_good, "{said}");
            (ran, cost.read)
        };
        let (ran, first) = run();
        assert!(ran.len() > steps, "each module compiles, so each of the {steps} steps runs: {ran:?}");
        project.write_fast(&format!("{imports}-- two\n"));
        settle();
        [first, run().1]
    });
    let ([first, again], size) = ([0, 1].map(|at| large[at] - small[at]), size as u64);
    println!(
        "for an assembler of {size} bytes {first} more are read where {steps} steps run, and {again} where one does"
    );
    for (more, steps) in [(first, steps), (again, 1)] {
        assert!((size * 9 / 10..size * 3 / 2).contains(&more), "{more} bytes more are read for {steps} steps");
    }
}

/// Somebody builds with another mask of rights, and then with another limit. A native step whose C compiler is known counts neither. The
/// control is the same program under a name that nobody knows: its steps count both, as each record does that an earlier version made.
#[test]
fn a_native_step_of_a_known_c_compiler_does_not_run_again_for_who_starts_it() {
    for (name, is_known) in [("gcc", true), ("own-gcc-wrapper", false)] {
        let project = Project::of(&format!("who-{name}"), "-- one\n", 4, 2);
        let tools = project.0.join("tools/bin");
        fs::create_dir_all(&tools).unwrap();
        fs::copy(env!("CARGO_BIN_EXE_stand-in"), tools.join(name)).unwrap();
        project.uses(&json!({"cc": tools.join(name)}));
        let native = |before: &str| -> Vec<String> {
            let mut command = Command::new("sh");
            command.args(["-c", &format!("{before}; exec \"$@\""), "sh", env!("CARGO_BIN_EXE_leanplug")]);
            let run = project.with(&mut command, &[], &[]).output().unwrap();
            let [ends, said] = [run.stdout, run.stderr].map(|said| String::from_utf8_lossy(&said).into_owned());
            assert!(run.status.success(), "{name}, {before}: {ends}{said}");
            let steps = ends.lines().filter(|line| line.starts_with("ran ") && line.contains(':'));
            steps.map(str::to_owned).collect()
        };
        assert!(native("umask 022").len() > 2, "{name}: its first build makes all");
        assert_eq!(native("umask 022"), [""; 0], "{name}");
        assert_eq!(native("umask 027").is_empty(), is_known, "{name}: another mask of rights");
        assert_eq!(native("umask 027"), [""; 0], "{name}");
        assert_eq!(native("umask 027; ulimit -St 100000").is_empty(), is_known, "{name}: another limit");
    }
}

/// A store comes to a machine with another processor. Each step with `-march=native` runs there, and its reason names the processor. The
/// control: where no argument asks for it, no record has that question, and nothing runs.
#[test]
fn a_step_with_code_for_this_processor_runs_on_another_one_and_says_why() {
    let asked = Question::Own("processor".to_owned(), "of this machine".to_owned());
    for (flags, steps) in [(json!(["-march=native"]), 2), (json!([]), 0)] {
        let project = Project::of(&format!("processor-{steps}"), "-- one\n", 4, 2);
        project.uses(&json!({"cc_flags": flags}));
        let ran = || -> BTreeMap<String, String> {
            let (is_good, _, _, [ends, said]) = project.try_of(&[], &[]);
            assert!(is_good, "{said}");
            let ran = ends.lines().filter_map(|line| line.strip_prefix("ran ")?.trim_start().split_once(": "));
            ran.map(owned).collect()
        };
        assert!(ran().len() > 2, "the first build makes all");
        assert_eq!(ran(), BTreeMap::new());

        let dir = project.0.join("store");
        let mut store = Store::open(&dir).unwrap();
        let other = store.facts.note(asked.clone(), Answer::Found("of another machine".to_owned()));
        let (mut records, mut asking) = (Vec::new(), BTreeSet::new());
        for unit in store.units() {
            for record in store.records(unit) {
                let mut record = Record::clone(record);
                for list in &mut record.notes {
                    let is_asked = |note: &u32| *store.facts.question(*note) == asked;
                    if list.iter().any(is_asked) {
                        asking.insert(unit.clone());
                    }
                    *list = list.iter().map(|note| if is_asked(note) { other } else { *note }).collect();
                }
                records.push(record);
            }
        }
        assert_eq!(asking.len(), steps, "{asking:?}");
        let maker = records[0].maker.clone();
        fs::remove_dir_all(dir.join("records")).unwrap();
        fs::create_dir(dir.join("records")).unwrap();
        store.write(&maker, records).unwrap();
        let why = r#"{"own":["processor","of this machine"]} changed"#;
        assert_eq!(ran(), asking.into_iter().map(|unit| (unit, why.to_owned())).collect());
        assert_eq!(ran(), BTreeMap::new(), "their records are of this machine now");
    }
}

/// What else Lake makes is said once, also where the run fails.
#[test]
fn what_else_lake_makes_is_said_once() {
    let project = Project::new("others", "-- one\n", 4);
    let mut json = project.of_count(4);
    json["others"] = json!(["the program p"]);
    project.says(&json);
    let times = |said: &str| said.matches("`lake build` makes the program p too").count();
    assert_eq!(times(&project.run_said().2), 1, "the first run");
    assert_eq!(times(&project.run_said().2), 1, "a run that finds all made");
    let (is_good, _, _, [_, said]) = project.try_of(&["Use.None"], &[]);
    assert!(!is_good && times(&said) == 1, "{said}");
}

/// The C compiler, or a place where it looks, becomes another one while a build runs, and then a step runs. What that step made
/// is not of the compiler that the run had asked about before. So it is in no record: with all as before, it would be kept.
///
/// The run has asked before the change, for the steps of another module: the compile that makes the change waits for what they
/// make. So this is no matter of which is faster. It then waits a while more, so that the record of those steps, with the
/// digests of what they read, has come to the engine before the change: the later step has them.
mod a_c_compiler_that_changes_while_a_build_runs {
    use super::*;

    /// `native` says what the native compiles use. `path` is a link to `was`, or not there, and the compile of a module lets it
    /// lead to `to`. After that build it is as before.
    fn changes(name: &str, native: &Value, path: &str, was: Option<&str>, to: &str) {
        let project = Project::of(name, "-- one\n", 4, 2);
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
            assert!(is_good, "{name}: {said}");
            (ends.lines().any(|line| line.starts_with("ran ") && line.contains("Fast:c.o")), ends)
        };
        build();
        let other = project.0.join("root/.lake/build/ir/Fast/A1.c.o.export");
        assert!(other.exists(), "{}", other.display());
        project.write("Fast.A1", "-- another text\n");
        let waits = format!("-- waits until {} has another text\n-- pauses {PAUSE}", other.display());
        project.write_fast(&format!("import Fast.A1\n{waits}\n-- links {} to {to}\n", link.display()));
        let (has_run, ends) = build();
        assert!(has_run && link.is_symlink(), "{name}: the step runs after the change: {ends}");
        as_before();
        assert!(build().0, "{name}: what another compiler made is kept");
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
        changes(
            "late-cc",
            &json!({"cc": "cc", "env": [["PATH", "@/early:@/toolchain"]]}),
            "early/cc",
            None,
            "../other",
        );
    }

    #[test]
    fn by_an_assembler_that_comes() {
        changes("late-as", &json!({"cc_flags": ["-B@/tools"]}), "tools/as", None, "../other");
    }

    /// How long the compile that makes the change waits for the record of the steps before it, in milliseconds.
    const PAUSE: u64 = 2000;

    /// The header `header`, which the steps of two modules read, is changed between the two by the line `change` of the source
    /// of the later module, so that it holds `int two;` where it held `int one;`. The later step was given the digest that the
    /// earlier one read of the header as it was. Its record says what it read, and once `undo` has made the header as it was
    /// before the run, that step runs again.
    fn between_the_steps(name: &str, project: &Project, header: &Path, change: &str, undo: impl FnOnce()) {
        // Where the plug-in tells which files each step was given a digest of (`src/hold.rs`).
        let holds = project.0.join("holds");
        let build = || {
            let _ = fs::remove_dir_all(&holds);
            fs::create_dir(&holds).unwrap();
            let (is_good, _, _, [ends, said]) = project.try_with(&[("LEANPLUG_HOLDS", holds.to_str().unwrap())]);
            assert!(is_good, "{name}: {said}");
            let ran = |step: &str| ends.lines().any(|line| line.starts_with("ran ") && line.contains(step));
            (ran("Fast.A1:c.o"), ran("Fast:c.o"), ends)
        };
        build();
        let other = project.0.join("root/.lake/build/ir/Fast/A1.c.o.export");
        project.write("Fast.A1", "-- another text\n");
        let waits = format!("-- waits until {} has another text\n-- pauses {PAUSE}", other.display());
        project.write_fast(&format!("import Fast.A1\n{waits}\n{change}\n"));
        let (first, then, ends) = build();
        assert!(first && then, "{name}: both steps run: {ends}");
        assert_eq!(fs::read_to_string(header).unwrap(), "int two;\n");
        // Else this would show nothing of how a given digest is taken.
        let given = fs::read_to_string(holds.join("given to Fast:c.o.told")).unwrap_or_default();
        let is_given =
            given.lines().any(|line| Path::new(line) == header || Path::new(line) == header.canonicalize().unwrap());
        assert!(is_given, "{name}: the step of Fast was given no digest of {}: {given}", header.display());
        undo();
        settle();
        let (first, then, ends) = build();
        assert!(
            then,
            "{name}: what the step of Fast made of the header as it was changed is kept (Fast.A1:c.o ran: {first}): {ends}"
        );
    }

    /// The header is changed between the steps by `how`: `writes` it in place, or `replaces` it with another file. Its text
    /// has the same length, and it gets back the time of its bytes. The later step has the digest that the earlier one read of
    /// it as it was, and only the time of its state, and where it is another file which file it is, say that it moved: so its
    /// recorder reads it again.
    fn rewritten(name: &str, how: &str) {
        let project = Project::of(name, "-- one\n", 4, 2);
        let header = project.0.join("headers/it.h");
        fs::write(&header, "int one;\n").unwrap();
        let change = format!("-- {how} {} with int two;", header.display());
        between_the_steps(name, &project, &header, &change, || fs::write(&header, "int one;\n").unwrap());
    }

    #[test]
    fn by_a_header_that_is_written_in_place() {
        rewritten("written-header", "writes");
    }

    #[test]
    fn by_a_header_that_another_file_replaces() {
        rewritten("replaced-header", "replaces");
    }

    /// The directory of headers trades places with another one between the steps, and so `it.h` becomes another file of the
    /// same length and the same times, also of its last change, as two files get that are made within one tick of the clock:
    /// only which file it is tells them apart. So the later step does not take the digest that it was given of the one file
    /// for the other.
    #[test]
    fn by_headers_that_trade_places() {
        let name = "traded-headers";
        let project = Project::of(name, "-- one\n", 4, 2);
        let [headers, spare] = ["headers", "spare"].map(|dir| project.0.join(dir));
        fs::create_dir(&spare).unwrap();
        let stamp = |dir: &Path| {
            let is = fs::metadata(dir.join("it.h")).unwrap();
            (is.size(), is.mtime(), is.mtime_nsec(), is.ctime(), is.ctime_nsec())
        };
        // Else their times tell the two apart, and this shows nothing of which file it is.
        let is_tied = (0..1000).any(|_| {
            for (dir, text) in [(&headers, "int one;\n"), (&spare, "int two;\n")] {
                let _ = fs::remove_file(dir.join("it.h"));
                fs::write(dir.join("it.h"), text).unwrap();
            }
            stamp(&headers) == stamp(&spare)
        });
        assert!(is_tied, "{name}: no two new files got the same times in 1000 tries");
        let change = format!("-- trades {} with {}", headers.display(), spare.display());
        let undo = || {
            // A directory that is renamed leaves the times of the files in it as they were.
            let between = project.0.join("between");
            for (from, to) in [(&headers, &between), (&spare, &headers), (&between, &spare)] {
                fs::rename(from, to).unwrap();
            }
            assert_eq!(stamp(&headers), stamp(&spare), "{name}: the times moved, so this shows nothing");
        };
        between_the_steps(name, &project, &headers.join("it.h"), &change, undo);
    }
}
