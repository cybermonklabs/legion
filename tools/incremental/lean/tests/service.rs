//! Builds on a build service. `farside` and the service behind it are a program that stands in for both
//! (`programs/stand_in_farside.rs`): it keeps the files of the service in a directory, and runs there the program that stands in
//! for Lean and the C compiler (`programs/stand_in.rs`). Each test names the script and the case with a real service whose
//! behaviour it stands in for.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

use incremental::message::Kept;
use incremental::store::Store;
use leanplug::compile::THERE;
use sha2::{Digest as _, Sha256};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::os::unix::fs::symlink;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::time::{Duration, Instant};

mod project;

use project::{Project, built, others};

/// The image of the service, named by its digest: what it gives holds in later builds too.
const IMAGE: &str = "sha256:5e1f0c0d5e1f0c0d5e1f0c0d5e1f0c0d5e1f0c0d5e1f0c0d5e1f0c0d5e1f0c0d";

/// The modules of each project: `Fast`, whose native code the others load, and `Use.M0` to `Use.M3`, each of which imports the
/// one before it. `Fast` has the `module` header, so it has the parts of such a module too; no file with the header imports one
/// without it, as Lean refuses that.
const MODULES: [&str; 5] = ["Fast", "Use.M0", "Use.M1", "Use.M2", "Use.M3"];

/// A project with these modules, each with a source of its own, so that no two files have the same bytes. Its libraries name
/// their package among the files of a compile there, as `lakeside` does (`package_there`).
fn project(name: &str) -> Project {
    let project = Project::new(name, "module\n-- Fast\n", 4);
    for module in &MODULES[1..] {
        let source = fs::read_to_string(project.source(module)).unwrap();
        project.write(module, &format!("{source}-- {module}\n"));
    }
    let file = project.0.join("root/project.json");
    let mut json: serde_json::Value = serde_json::from_slice(&fs::read(&file).unwrap()).unwrap();
    for lib in json["libs"].as_array_mut().unwrap() {
        lib["package_there"] = lib["package"].clone();
    }
    fs::write(&file, json.to_string()).unwrap();
    project
}

/// Edits a module, so that it compiles again.
fn edit(project: &Project, module: &str) {
    project.write(module, &format!("{}-- once more\n", fs::read_to_string(project.source(module)).unwrap()));
}

/// Lets these modules hold the bytes of a file, which it gives: each compiles to other files once that changes, as a compile
/// does that rests on more than its inputs.
fn noisy(project: &Project, modules: &[&str]) -> PathBuf {
    let noise = project.0.join("noise");
    fs::write(&noise, "1\n").unwrap();
    for module in modules {
        let source = fs::read_to_string(project.source(module)).unwrap();
        project.write(module, &format!("{source}-- holds {}\n", noise.display()));
    }
    noise
}

/// A file of the package that `needs` lets the modules of `Use` read ([`needing`]).
const DATA: &str = "root/data.txt";

/// Lets the library `Use` need the file [`DATA`], and `Use.M1` read it and hold its bytes.
fn needing(project: &Project) {
    let data = project.0.join(DATA);
    fs::write(&data, "1\n").unwrap();
    let file = project.0.join("root/project.json");
    let mut json: serde_json::Value = serde_json::from_slice(&fs::read(&file).unwrap()).unwrap();
    for lib in json["libs"].as_array_mut().unwrap().iter_mut().filter(|lib| lib["name"] == "Use") {
        lib["needs"] = serde_json::json!([[data, false]]);
    }
    fs::write(&file, json.to_string()).unwrap();
    let source = fs::read_to_string(project.source("Use.M1")).unwrap();
    project.write("Use.M1", &format!("{source}-- looks for data.txt\n-- holds data.txt\n"));
}

fn sha256(bytes: &[u8]) -> String {
    Sha256::digest(bytes).iter().map(|byte| format!("{byte:02x}")).collect()
}

/// The digest of a file as the service names it: its SHA-256 and its size.
fn digest(bytes: &[u8]) -> String {
    format!("{}/{}", sha256(bytes), bytes.len())
}

/// A build service: the directory in which the stand-in keeps its files, and the toolchain there.
struct Service {
    dir: PathBuf,
    sysroot: PathBuf,
}

impl Service {
    /// A service of its own, in the directory of this project.
    fn of(project: &Project) -> Self {
        let (dir, sysroot) = (project.0.join("service"), project.0.join("there"));
        fs::create_dir_all(sysroot.join("bin")).unwrap();
        for program in ["lean", "cc"] {
            symlink(env!("CARGO_BIN_EXE_stand-in"), sysroot.join("bin").join(program)).unwrap();
        }
        fs::write(sysroot.join("lake-launch"), "Lake's launcher\n").unwrap();
        fs::create_dir(&dir).unwrap();
        Self { dir, sysroot }
    }

    /// The variables of a build of this project on it, with the files left there where `lazy`.
    fn vars(&self, project: &Project, lazy: bool) -> Vec<(String, String)> {
        let path = |path: &Path| path.display().to_string();
        [
            ("FARSIDE", env!("CARGO_BIN_EXE_stand-in-farside").to_owned()),
            ("LAKE_REMOTE_EXEC", path(&self.dir)),
            ("LAKE_REMOTE_EXEC_TOOLCHAIN", IMAGE.to_owned()),
            ("LAKE_REMOTE_EXEC_SYSROOT", path(&self.sysroot)),
            ("LAKE_REMOTE_EXEC_LAUNCHER", path(&self.sysroot.join("lake-launch"))),
            ("LAKE_REMOTE_EXEC_LAZY", if lazy { "1" } else { "0" }.to_owned()),
            ("FARSIDE_LOG", path(&project.0.join("log"))),
        ]
        .map(|(name, value)| (name.to_owned(), value))
        .into()
    }

    /// Where it keeps the file with these bytes.
    fn blob(&self, bytes: &[u8]) -> PathBuf {
        self.dir.join("blobs").join(sha256(bytes))
    }
}

/// These variables with this one set to this value.
fn with(vars: &[(String, String)], name: &str, value: &str) -> Vec<(String, String)> {
    let mut vars: Vec<(String, String)> = vars.iter().filter(|(one, _)| one != name).cloned().collect();
    vars.push((name.to_owned(), value.to_owned()));
    vars
}

/// How a build ended: its exit status, each module that compiled here or on the service, as often as it did, and what it said
/// on both of its outputs.
struct Built {
    code: Option<i32>,
    compiled: Vec<String>,
    said: String,
}

impl Built {
    /// The number that the build says right after this text, or 0 where it does not say it.
    fn after(&self, text: &str) -> u64 {
        let Some((_, rest)) = self.said.split_once(text) else { return 0 };
        rest.chars().take_while(char::is_ascii_digit).collect::<String>().parse().unwrap()
    }

    /// How many modules the service compiled in this build, and of how many more it had the results.
    fn modules(&self) -> (u64, u64) {
        (self.after("the build service compiled "), self.after(" modules, and had the results of "))
    }

    /// The same of the files of native code.
    fn native(&self) -> (u64, u64) {
        (self.after("; it made "), self.after(" files of native code, and had "))
    }

    /// Of how many units the service had lost files, which it made again.
    fn again(&self) -> u64 {
        self.after("; it had lost files of ")
    }

    /// How many files came from the service at the end.
    fn came(&self) -> u64 {
        let Some((before, _)) = self.said.split_once(" files came from the build service") else { return 0 };
        let digits: String = before.chars().rev().take_while(char::is_ascii_digit).collect();
        digits.chars().rev().collect::<String>().parse().unwrap()
    }

    /// Asserts that it ended well, and gives it.
    fn good(self, what: &str) -> Self {
        assert_eq!(self.code, Some(0), "{what}: {}", self.said);
        self
    }
}

/// Starts a build of it with these variables beside the short list and these arguments.
fn start(project: &Project, vars: &[(String, String)], args: &[&str]) -> Child {
    let vars: Vec<(&str, &str)> = vars.iter().map(|(name, value)| (name.as_str(), value.as_str())).collect();
    let mut command = Command::new(env!("CARGO_BIN_EXE_leanplug"));
    let command = project.with(&mut command, &[], &vars).args(args);
    command.stdout(Stdio::piped()).stderr(Stdio::piped()).spawn().unwrap()
}

/// Reads all that a program says on one of its outputs.
fn reads(from: Option<impl std::io::Read + Send + 'static>) -> std::thread::JoinHandle<String> {
    std::thread::spawn(move || {
        let mut text = String::new();
        if let Some(mut from) = from {
            let _ = from.read_to_string(&mut text);
        }
        text
    })
}

/// Waits for the end of a build, for a minute at most.
fn ended(project: &Project, mut build: Child) -> Built {
    let (out, errors) = (reads(build.stdout.take()), reads(build.stderr.take()));
    let until = Instant::now() + Duration::from_secs(60);
    let status = loop {
        if let Some(status) = build.try_wait().unwrap() {
            break status;
        }
        if Instant::now() > until {
            let _ = build.kill();
            panic!("the build did not end in a minute: {}", errors.join().unwrap());
        }
        std::thread::sleep(Duration::from_millis(2));
    };
    let said = out.join().unwrap() + &errors.join().unwrap();
    Built { code: status.code(), compiled: compiled(project), said }
}

/// Builds it with these variables beside the short list and these arguments.
fn build(project: &Project, vars: &[(String, String)], args: &[&str]) -> Built {
    ended(project, start(project, vars, args))
}

/// Each module that compiled since the build began, here or on the service, as often as it did, in that order.
fn compiled(project: &Project) -> Vec<String> {
    let log = fs::read_to_string(project.0.join("log")).unwrap_or_default();
    log.lines().filter_map(|line| Some(line.split_once(' ')?.0.to_owned())).collect()
}

/// These modules, sorted, as a build from nothing compiles them.
fn all() -> Vec<String> {
    MODULES.map(str::to_owned).into()
}

/// The files that a compile here or there leaves below the build directory, by their path from there: all but those that hold
/// the identity or the times of the compile, which are of another compiler there.
fn files(project: &Project) -> BTreeMap<PathBuf, Vec<u8>> {
    let mut files = built(project);
    files.retain(|path, _| !["qkeys", "qtimes"].iter().any(|ending| path.extension().is_some_and(|of| of == *ending)));
    files
}

/// What a build of it here leaves, from nothing.
fn from_nothing(project: &Project, name: &str) -> BTreeMap<PathBuf, Vec<u8>> {
    let fresh = Project::new(name, "", 4);
    for module in MODULES {
        fs::copy(project.source(module), fresh.source(module)).unwrap();
    }
    if let Ok(data) = fs::read(project.0.join(DATA)) {
        fs::write(fresh.0.join(DATA), data).unwrap();
    }
    build(&fresh, &[], &[]).good("a build from nothing here");
    files(&fresh)
}

/// The files of the one that have other bytes in the other one.
fn other_bytes<'a>(one: &'a BTreeMap<PathBuf, Vec<u8>>, other: &BTreeMap<PathBuf, Vec<u8>>) -> Vec<&'a PathBuf> {
    one.iter()
        .filter(|(path, bytes)| other.get(*path).is_some_and(|other| other != *bytes))
        .map(|(path, _)| path)
        .collect()
}

/// What the records of the store say of each file that stayed on the service: its digest there, by the unit and the part.
fn stayed(project: &Project) -> BTreeMap<(String, String), String> {
    let store = Store::open(&project.0.join("store")).unwrap();
    let mut stayed = BTreeMap::new();
    let units: BTreeSet<&String> = store.units().collect();
    for unit in units {
        let Some(record) = store.records(unit).first() else { continue };
        let Some(Kept::Text(text)) = record.outputs.get(THERE) else { continue };
        for (part, digest) in text.lines().filter_map(|line| line.split_once('\t')) {
            stayed.insert((unit.clone(), part.to_owned()), digest.to_owned());
        }
    }
    stayed
}

/// A compile on the service leaves the files of a compile here, and so does a step that makes native code. The next build
/// compiles nothing, and says nothing of the service. Another checkout with a store of its own finds every result on the
/// service, and compiles nothing either: the requests are the same.
///
/// Real: `test/service.py`, "a build from nothing on the service: every module", "a build from nothing here leaves the same
/// files", "nothing changed: nothing compiles", and "Lake had made them there, so the service had the results".
#[test]
fn a_compile_on_the_service_leaves_the_files_of_a_compile_here() {
    let there = project("service-same");
    let service = Service::of(&there);
    let vars = service.vars(&there, false);
    let done = build(&there, &vars, &[]).good("a build from nothing on the service");
    assert_eq!(done.compiled, all(), "each module compiles once, there: {}", done.said);
    assert_eq!((done.modules(), done.native()), ((5, 0), (2, 0)), "what the service did: {}", done.said);
    let here = from_nothing(&there, "service-same-here");
    let ours = files(&there);
    assert_eq!(others(&ours, &here), [""; 0], "the files of the service are those of a build here");
    let endings: BTreeSet<&str> = ours.keys().filter_map(|path| path.extension()?.to_str()).collect();
    for ending in ["olean", "ilean", "c", "qcontrib", "server", "private", "ir", "sig", "export", "so"] {
        assert!(endings.contains(ending), "a file that ends in .{ending} is among them: {endings:?}");
    }
    let done = build(&there, &vars, &[]).good("nothing changed");
    assert_eq!(done.compiled, [""; 0], "nothing compiles: {}", done.said);
    assert!(!done.said.contains("build service"), "it says nothing of the service: {}", done.said);
    let other = project("service-same-other");
    let done = build(&other, &service.vars(&other, false), &[]).good("another checkout");
    assert_eq!(done.compiled, [""; 0], "the service has every result: {}", done.said);
    assert_eq!((done.modules(), done.native()), ((0, 5), (0, 2)), "it says so: {}", done.said);
    assert_eq!(others(&files(&other), &here), [""; 0], "and its files are those of a build here");
}

/// Where the service keeps the files (`LAKE_REMOTE_EXEC_LAZY=1`), only those come that the next build reads: the messages and
/// the contribution records, and no native code. The record of each result says which files stayed there, each by the digest of the file that a
/// build here makes. The next build compiles nothing, and nothing comes.
///
/// Real: `test/service.py`, "the same with the files left there: every module", "here are only the records that the next build
/// reads, and no native code" and "nothing changed: nothing compiles and nothing comes".
#[test]
fn with_lazy_files_only_what_the_next_build_reads_comes_and_the_record_says_what_stayed_there() {
    let there = project("service-lazy");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    let done = build(&there, &vars, &[]).good("a build from nothing on the service");
    assert_eq!(done.compiled, all(), "each module compiles once, there: {}", done.said);
    let ours = files(&there);
    let names: Vec<String> = ours.keys().map(|path| path.display().to_string()).collect();
    let read: Vec<String> = MODULES
        .iter()
        .flat_map(|name| ["log.json", "qcontrib"].map(|part| format!("lib/lean/{}.{part}", name.replace('.', "/"))))
        .collect();
    assert_eq!(names, read, "only the messages and the contribution records are here");
    let here = from_nothing(&there, "service-lazy-here");
    let away: BTreeSet<String> =
        here.iter().filter(|(path, _)| !ours.contains_key(*path)).map(|(_, bytes)| digest(bytes)).collect();
    let stayed = stayed(&there);
    let named: BTreeSet<String> = stayed.values().cloned().collect();
    assert_eq!(named, away, "the records name each file that stayed there, by its digest: {stayed:?}");
    let units: BTreeSet<&str> = stayed.keys().map(|(unit, _)| unit.as_str()).collect();
    assert_eq!(units.len(), MODULES.len() + 2, "each module and each native step has such a record: {units:?}");
    let done = build(&there, &vars, &[]).good("nothing changed");
    assert_eq!((done.compiled.len(), done.came()), (0, 0), "nothing compiles, and nothing comes: {}", done.said);
    assert_eq!(files(&there), ours, "and nothing else is here");
}

/// `--files` brings the files that stayed on the service: of the modules that it names and all that they import, and where it
/// names none, of all. They are those of a build here. After that it brings nothing.
///
/// Real: `test/service.py`, "--files brings them, and they are those of Lake" and "and once more brings nothing".
#[test]
fn files_brings_what_stayed_on_the_service_and_then_nothing() {
    let there = project("service-files");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    let done = build(&there, &vars, &["--files", "Use.M1"]).good("--files for Use.M1");
    assert_eq!(done.compiled, [""; 0], "nothing compiles: {}", done.said);
    let lib = Path::new("lib/lean");
    let ours = files(&there);
    for (module, is_here) in [("Fast", true), ("Use/M0", true), ("Use/M1", true), ("Use/M2", false), ("Use/M3", false)]
    {
        assert_eq!(ours.contains_key(&lib.join(format!("{module}.olean"))), is_here, "the .olean of {module}");
    }
    assert!(ours.contains_key(Path::new("lib/libp_Fast.so")), "the library that they load came: {:?}", ours.keys());
    let here = from_nothing(&there, "service-files-here");
    assert_eq!(other_bytes(&ours, &here), Vec::<&PathBuf>::new(), "each file that came is that of a build here");
    let done = build(&there, &vars, &["--files"]).good("--files");
    assert!(done.came() > 0, "more came: {}", done.said);
    assert_eq!(others(&files(&there), &here), [""; 0], "all files are those of a build here");
    let done = build(&there, &vars, &["--files"]).good("--files once more");
    assert_eq!((done.compiled.len(), done.came()), (0, 0), "nothing compiles, and nothing comes: {}", done.said);
}

/// With the files left there, an edit takes the files of the old result away here, where `--files` had brought them. Another file
/// at the place of one that stayed there is not used: a compile that imports it compiles alone, and its bytes never go to the
/// service. `--files` puts the right one there.
///
/// Real: `test/service.py`, "after an edit no file of the old result is here", "another file at the place of one that stayed
/// there is not used" and "and --files puts the right one there".
#[test]
fn an_edit_takes_the_old_files_away_and_another_file_in_the_place_of_one_that_stayed_there_is_not_used() {
    let there = project("service-places");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    build(&there, &vars, &["--files"]).good("--files");
    edit(&there, "Use.M1");
    build(&there, &vars, &[]).good("an edit");
    let of_m1 = |files: BTreeMap<PathBuf, Vec<u8>>| -> Vec<PathBuf> {
        let is_m1 = |path: &&PathBuf| path.file_name().is_some_and(|name| name.to_string_lossy().starts_with("M1."));
        files.keys().filter(is_m1).cloned().collect()
    };
    let records = ["lib/lean/Use/M1.log.json", "lib/lean/Use/M1.qcontrib"].map(PathBuf::from);
    assert_eq!(of_m1(files(&there)), records, "only the records of the new result are here");
    let wrong = b"no file of Lean";
    fs::write(there.0.join("root/.lake/build/lib/lean/Use/M1.olean"), wrong).unwrap();
    edit(&there, "Use.M2");
    let done = build(&there, &vars, &[]).good("an edit of the module that imports it");
    assert_eq!(done.compiled, ["Use.M2"], "it compiles alone: {}", done.said);
    assert!(!service.blob(wrong).exists(), "the other file did not go there");
    build(&there, &vars, &["--files"]).good("--files");
    let here = from_nothing(&there, "service-places-here");
    assert_eq!(others(&files(&there), &here), [""; 0], "all files are those of a build here");
}

/// The service lost the files of a module that another one imports, and the store has no copy of them, as they stayed there.
/// Once the other one compiles, the module that made them compiles there once more first, past the results that the service
/// has. The end of the build says so, and `--files` brings the files of a build here.
///
/// Real: `test/service.py`, "the service lost files of a module that nobody needs now: nothing is said" and "one that imports it
/// compiles: that module compiles there again first".
#[test]
fn a_file_that_the_service_lost_is_made_there_again_by_the_module_that_made_it() {
    let there = project("service-lost");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    let here = from_nothing(&there, "service-lost-here");
    let blob = service.blob(&here[Path::new("lib/lean/Use/M0.olean")]);
    fs::remove_file(&blob).unwrap();
    let done = build(&there, &vars, &[]).good("nothing changed");
    assert_eq!(
        (done.compiled.len(), done.again()),
        (0, 0),
        "nobody needs the file now, and nothing is said: {}",
        done.said
    );
    edit(&there, "Use.M1");
    let done = build(&there, &vars, &[]).good("an edit of a module that imports it");
    assert_eq!(done.compiled, ["Use.M0", "Use.M1"], "the module that made it first: {}", done.said);
    assert_eq!((done.modules(), done.again()), ((1, 0), 1), "and the end of the build says so: {}", done.said);
    assert!(blob.exists(), "the service has the file again");
    build(&there, &vars, &["--files"]).good("--files");
    let here = from_nothing(&there, "service-lost-here-after");
    assert_eq!(others(&files(&there), &here), [""; 0], "all files are those of a build here");
}

/// Where the service lost the file of an import that the store has, as it came here, the import goes there by its file from the
/// store, and nothing else compiles.
///
/// Real: `test/service.py`, "the service lost an import: it goes there again".
#[test]
fn an_import_that_the_service_lost_goes_there_from_the_store() {
    let there = project("service-sent");
    let service = Service::of(&there);
    let vars = service.vars(&there, false);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    fs::remove_file(service.blob(&files(&there)[Path::new("lib/lean/Use/M0.olean")])).unwrap();
    edit(&there, "Use.M1");
    let done = build(&there, &vars, &[]).good("an edit of a module that imports it");
    assert_eq!(done.compiled, ["Use.M1"], "only the module that changed: {}", done.said);
    assert_eq!((done.modules(), done.again()), ((1, 0), 0), "and nothing was made again: {}", done.said);
    let here = from_nothing(&there, "service-sent-here");
    assert_eq!(others(&files(&there), &here), [""; 0], "all files are those of a build here");
}

/// The service lost the files of a module, which compiles to other ones now. The build that needs them forbids that result and
/// begins once more without it: it ends well, fails nothing, and leaves the files of a build here. The next build has nothing to
/// do. The module that needs it compiles in both runs: the request of the first one goes on without the lost file, for the
/// names of what else is lost, and nobody takes what it gives.
///
/// Real: `test/service.py`, "two modules that compile to other ones then: the same build begins once more" and "and the next one
/// has nothing to do".
#[test]
fn a_lost_module_that_compiles_to_other_files_now_lets_the_build_begin_once_more() {
    let there = project("service-unlike");
    let noise = noisy(&there, &["Use.M0"]);
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    let before = from_nothing(&there, "service-unlike-before");
    fs::remove_file(service.blob(&before[Path::new("lib/lean/Use/M0.olean")])).unwrap();
    fs::write(&noise, "2\n").unwrap();
    edit(&there, "Use.M1");
    let done = build(&there, &vars, &[]).good("an edit of a module that imports it");
    let told = "the build service lost files of Use.M0, which compiles to other ones now; the build begins once more";
    assert!(done.said.contains(told), "it says so: {}", done.said);
    let failed = done.said.lines().filter(|line| line.starts_with("failed") || line.starts_with("cannot"));
    assert_eq!(failed.collect::<Vec<_>>(), [""; 0], "nothing fails: {}", done.said);
    assert_eq!(done.compiled, ["Use.M0", "Use.M1", "Use.M1"], "it once, and what changed in each run: {}", done.said);
    let done = build(&there, &vars, &[]).good("the next build");
    assert_eq!(done.compiled, [""; 0], "the next build has nothing to do: {}", done.said);
    build(&there, &vars, &["--files"]).good("--files");
    let here = from_nothing(&there, "service-unlike-here");
    assert_eq!(others(&files(&there), &here), [""; 0], "all files are those of a build here");
}

/// The same, where the service lost the files of another module too, which the first run did not need. Before the build
/// begins once more it asks the service which files of all results it still has, so the second run makes that one again too.
///
/// Real: `test/service.py`, "one that the first run did not meet: it asks for the files of all before it begins once more".
#[test]
fn before_the_build_begins_once_more_it_asks_for_the_files_of_all_results() {
    let there = project("service-unlike-all");
    let noise = noisy(&there, &["Use.M0"]);
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    let before = from_nothing(&there, "service-unlike-all-before");
    for file in ["lib/lean/Use/M0.olean", "lib/lean/Use/M2.olean"] {
        fs::remove_file(service.blob(&before[Path::new(file)])).unwrap();
    }
    fs::write(&noise, "2\n").unwrap();
    edit(&there, "Use.M1");
    let done = build(&there, &vars, &[]).good("an edit of a module that imports the one");
    assert!(done.said.contains("the build begins once more"), "it begins once more: {}", done.said);
    assert_eq!(done.compiled, ["Use.M0", "Use.M1", "Use.M1", "Use.M2"], "the other one compiles too: {}", done.said);
    build(&there, &vars, &["--files"]).good("--files");
    let here = from_nothing(&there, "service-unlike-all-here");
    assert_eq!(others(&files(&there), &here), [""; 0], "all files are those of a build here");
}

/// A module comes back from the store, with its files on the service, and one that imports it compiles in the same build: that
/// one is handed the files of the result that came back. The next build compiles nothing, and `--files` brings the files of a
/// build here.
///
/// Real: `test/at_once.py`, case `back-kept`.
#[test]
fn a_module_that_comes_back_from_the_store_is_handed_to_one_that_imports_it_in_the_same_build() {
    let there = project("service-back");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    let first = fs::read_to_string(there.source("Use.M1")).unwrap();
    edit(&there, "Use.M1");
    build(&there, &vars, &[]).good("another version of Use.M1");
    there.write("Use.M1", &first);
    edit(&there, "Use.M2");
    let done = build(&there, &vars, &[]).good("the first version again, and an edit of the module that imports it");
    assert_eq!(done.compiled, ["Use.M2"], "Use.M1 comes back, and only Use.M2 compiles: {}", done.said);
    let done = build(&there, &vars, &[]).good("nothing changed");
    assert_eq!(done.compiled, [""; 0], "the next build compiles nothing: {}", done.said);
    build(&there, &vars, &["--files"]).good("--files");
    let here = from_nothing(&there, "service-back-here");
    assert_eq!(others(&files(&there), &here), [""; 0], "all files are those of a build here");
}

/// The service lost the files of all modules and of the native code at once. An edit of the module at the top makes each one
/// there again, once, in one build, which ends well; the next build compiles nothing, and `--files` brings the files of a build
/// here.
///
/// Real: `test/service.py`, "the same where the files of all are lost".
#[test]
fn the_files_of_all_modules_lost_at_once_are_made_there_again_in_one_build() {
    let there = project("service-all-lost");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    for blob in fs::read_dir(service.dir.join("blobs")).unwrap() {
        fs::remove_file(blob.unwrap().path()).unwrap();
    }
    edit(&there, "Use.M3");
    let done = build(&there, &vars, &[]).good("an edit of the module at the top");
    let mut compiled = done.compiled.clone();
    compiled.sort();
    assert_eq!(compiled, all(), "each module compiles once: {}", done.said);
    assert!(done.again() >= 4, "the end of the build says that it made them again: {}", done.said);
    let done = build(&there, &vars, &[]).good("nothing changed");
    assert_eq!(done.compiled, [""; 0], "the next build compiles nothing: {}", done.said);
    build(&there, &vars, &["--files"]).good("--files");
    let here = from_nothing(&there, "service-all-lost-here");
    assert_eq!(others(&files(&there), &here), [""; 0], "all files are those of a build here");
}

/// The runtime of the service changes while a build runs, as it does where its image gets another build. What compiles there
/// after that fails, and says why; nothing of it is kept. The next build takes the new runtime: each module compiles again, and
/// the build after it compiles nothing.
///
/// Real: none; `programs/farside.lean` answers so where a compile ends with `otherRuntime`.
#[test]
fn a_runtime_that_changes_in_the_middle_of_a_build_fails_what_compiles_after_it_and_the_next_build_takes_it() {
    let there = project("service-runtime");
    let service = Service::of(&there);
    let runtime = service.dir.join("runtime");
    fs::write(&runtime, "01".repeat(32)).unwrap();
    let source = fs::read_to_string(there.source("Use.M1")).unwrap();
    there.write("Use.M1", &format!("{source}-- writes {} with {}\n", runtime.display(), "02".repeat(32)));
    let vars = service.vars(&there, true);
    let done = build(&there, &vars, &[]);
    assert_eq!(done.code, Some(1), "the build fails: {}", done.said);
    let why = done.said.lines().find(|line| line.starts_with("failed") && line.contains("Use.M2")).unwrap_or_default();
    assert!(why.contains("another Lean runtime now"), "the module after the change says why: {}", done.said);
    let done = build(&there, &vars, &[]).good("the next build");
    assert_eq!(done.compiled, all(), "each module compiles again: {}", done.said);
    let done = build(&there, &vars, &[]).good("nothing changed");
    assert_eq!(done.compiled, [""; 0], "the build after it compiles nothing: {}", done.said);
}

/// A file that a library needs goes to the service with each compile of its modules. An edit of it compiles the module that
/// read it there again, and the compile there sees the new bytes: the files are those of a build here.
///
/// Real: `test/service.py`, "an edit of a file that a module reads: it, and the two that load native code" and "and the same
/// files".
#[test]
fn an_edit_of_a_file_that_a_module_needs_compiles_it_there_again_with_the_new_file() {
    let there = project("service-needs");
    needing(&there);
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    let done = build(&there, &vars, &[]).good("nothing changed");
    assert_eq!(done.compiled, [""; 0], "nothing compiles: {}", done.said);
    fs::write(there.0.join(DATA), "2\n").unwrap();
    let done = build(&there, &vars, &[]).good("an edit of the file");
    assert!(done.compiled.contains(&"Use.M1".to_owned()), "the module that read it compiles: {}", done.said);
    build(&there, &vars, &["--files"]).good("--files");
    let here = from_nothing(&there, "service-needs-here");
    assert_eq!(others(&files(&there), &here), [""; 0], "all files are those of a build here");
}

/// The service lost the library that the modules load. Once one of them compiles, the step that made it runs there once more,
/// and the library is the one of a build here.
///
/// Real: `test/service.py`, "the same with the library that it loads".
#[test]
fn a_native_file_that_the_service_lost_is_made_there_again_by_its_step() {
    let there = project("service-lost-native");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    edit(&there, "Use.M1");
    let here = from_nothing(&there, "service-lost-native-here");
    fs::remove_file(service.blob(&here[Path::new("lib/libp_Fast.so")])).unwrap();
    let done = build(&there, &vars, &[]).good("an edit of a module that loads it");
    assert_eq!(done.compiled, ["Use.M1"], "the module that changed: {}", done.said);
    assert_eq!(done.again(), 1, "the library was made once more: {}", done.said);
    build(&there, &vars, &["--files"]).good("--files");
    assert_eq!(others(&files(&there), &here), [""; 0], "all files are those of a build here");
}

/// A file on the service gets other bytes, or loses its last half. It does not come here: `--files` fails and names it, and no
/// file here has other bytes than those of a build here. The next build with `--files` makes it once more, and then all files
/// are those of a build here.
///
/// Real: `test/service.py`, "files of the service have other bytes: none of them comes here", the same with "half of its bytes",
/// and "and once it has lost them they are made again".
#[test]
fn a_file_of_the_service_with_other_bytes_or_cut_does_not_come_here() {
    let there = project("service-spoilt");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    let here = from_nothing(&there, "service-spoilt-here");
    for (what, is_cut) in [("other bytes", false), ("half of its bytes", true)] {
        let blob = service.blob(&here[Path::new("lib/lean/Use/M0.olean")]);
        let bytes = fs::read(&blob).unwrap();
        let spoilt =
            if is_cut { bytes[..bytes.len() / 2].to_vec() } else { [&[bytes[0] ^ 1][..], &bytes[1..]].concat() };
        fs::write(&blob, spoilt).unwrap();
        let done = build(&there, &vars, &["--files"]);
        assert_eq!(done.code, Some(1), "{what}: --files fails: {}", done.said);
        assert!(
            done.said.contains("Use/M0.olean did not come from the build service"),
            "{what}: it names it: {}",
            done.said
        );
        let ours = files(&there);
        assert_eq!(other_bytes(&ours, &here), Vec::<&PathBuf>::new(), "{what}: no file here has other bytes");
        assert!(!ours.contains_key(Path::new("lib/lean/Use/M0.olean")), "{what}: that file is not here");
        let done = build(&there, &vars, &["--files"]).good(what);
        assert_eq!(
            (done.compiled.clone(), done.again()),
            (vec!["Use.M0".to_owned()], 1),
            "{what}: made again: {}",
            done.said
        );
        assert_eq!(others(&files(&there), &here), [""; 0], "{what}: all files are those of a build here");
        assert!(blob.exists(), "{what}: the service has the file again");
        // Without the build directory, the results come from the store, and their files stay on the service.
        fs::remove_dir_all(there.0.join("root/.lake")).unwrap();
    }
}

/// The steps that make native code run on the service, and their files stay there: the records say which, by the digests of
/// the files of a build here, and the compiles there are handed them. `--files` brings them, and without the laziness they
/// come at the end of the build.
///
/// Real: `test/service.py`, "the native files are those of Lake", "here are only the records that the next build reads, and no
/// native code", and "a module that loads the code of several others: the service had Lake's result".
#[test]
fn native_code_is_made_on_the_service_and_its_files_stay_there() {
    let there = project("service-native");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    let done = build(&there, &vars, &[]).good("a build from nothing on the service");
    assert_eq!(done.native(), (2, 0), "the service made the object and the library: {}", done.said);
    let here = from_nothing(&there, "service-native-here");
    let native: BTreeMap<&PathBuf, &Vec<u8>> = here
        .iter()
        .filter(|(path, _)| path.extension().is_some_and(|ending| ending == "so" || ending == "export"))
        .collect();
    assert_eq!(native.len(), 2, "a build here makes an object and a library: {:?}", here.keys());
    let ours = files(&there);
    assert!(native.keys().all(|path| !ours.contains_key(*path)), "none of them is here: {:?}", ours.keys());
    let stayed = stayed(&there);
    let steps: BTreeSet<String> =
        stayed.iter().filter(|((unit, _), _)| unit.contains(':')).map(|(_, digest)| digest.clone()).collect();
    let made: BTreeSet<String> = native.values().map(|bytes| digest(bytes)).collect();
    assert_eq!(steps, made, "the records of the steps name them: {stayed:?}");
    build(&there, &vars, &["--files"]).good("--files");
    assert_eq!(others(&files(&there), &here), [""; 0], "then all files are those of a build here");
    let eager = project("service-native-eager");
    let done = build(&eager, &service.vars(&eager, false), &[]).good("without the laziness");
    assert_eq!((done.compiled.len(), done.native()), (0, (0, 2)), "the service had all: {}", done.said);
    assert_eq!(others(&files(&eager), &here), [""; 0], "the files came at the end of the build");
}

/// A build here after one on the service compiles each module here, as the compiler there is another one, and leaves the files
/// of a build here. The next one on the service takes all from the store and asks the service nothing, and one without the
/// laziness brings the files and compiles nothing.
///
/// Real: `test/service.py`, "then a build without the service compiles here, with the same files", "and with it again all comes
/// from the store" and "without the laziness all files come, and none compiles".
#[test]
fn a_build_here_after_one_on_the_service_and_back() {
    let there = project("service-moves");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    let done = build(&there, &[], &[]).good("a build here");
    assert_eq!(done.compiled, all(), "each module compiles here: {}", done.said);
    assert!(!done.said.contains("build service"), "it says nothing of the service: {}", done.said);
    let here = from_nothing(&there, "service-moves-here");
    assert_eq!(others(&files(&there), &here), [""; 0], "the files are those of a build here");
    let done = build(&there, &vars, &[]).good("on the service once more");
    assert_eq!((done.compiled.len(), done.modules()), (0, (0, 0)), "all comes from the store: {}", done.said);
    let done = build(&there, &service.vars(&there, false), &[]).good("without the laziness");
    assert_eq!(done.compiled, [""; 0], "nothing compiles: {}", done.said);
    assert_eq!(others(&files(&there), &here), [""; 0], "the files are those of a build here");
    fs::remove_dir_all(there.0.join("root/.lake")).unwrap();
    let done = build(&there, &vars, &["--files"]).good("without the build directory, with --files");
    assert_eq!(done.compiled, [""; 0], "nothing compiles: {}", done.said);
    assert_eq!(others(&files(&there), &here), [""; 0], "the files are those of a build here");
}

/// A request that the service fails fails its module, names the service and why, and compiles nothing that imports it. The
/// next build compiles it and those, and keeps the others.
///
/// Real: `test/service.py`, "an error of the compiler is told" and "without it: what stood before comes back", with an error of
/// the service in place of one of the compiler.
#[test]
fn a_request_that_the_service_fails_fails_its_module_and_keeps_nothing_of_it() {
    let there = project("service-fails");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    let done = build(&there, &with(&vars, "FARSIDE_FAILS", "Use.M1"), &[]);
    assert_eq!(done.code, Some(1), "the build fails: {}", done.said);
    assert_eq!(done.compiled, ["Fast", "Use.M0"], "what it imports compiles, and nothing above it: {}", done.said);
    let why = done.said.lines().find(|line| line.starts_with("failed") && line.contains("Use.M1")).unwrap_or_default();
    assert!(why.contains("the build service did not compile it"), "it says why: {}", done.said);
    assert!(why.contains("the test makes the request for Use.M1 fail"), "with what the service said: {why}");
    let done = build(&there, &vars, &[]).good("the build after it");
    assert_eq!(done.compiled, ["Use.M1", "Use.M2", "Use.M3"], "it and what imports it: {}", done.said);
    build(&there, &vars, &["--files"]).good("--files");
    let here = from_nothing(&there, "service-fails-here");
    assert_eq!(others(&files(&there), &here), [""; 0], "the files are those of a build here");
}

/// An error of the compiler there is told, with what the compiler said, and fails the build. Without it, the result from before
/// comes back from the store, and the service compiles nothing.
///
/// Real: `test/service.py`, "an error of the compiler is told" and "without it: what stood before comes back".
#[test]
fn an_error_of_the_compiler_there_is_told_and_without_it_the_result_before_comes_back() {
    let there = project("service-error");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    build(&there, &vars, &[]).good("a build from nothing on the service");
    let source = fs::read_to_string(there.source("Use.M1")).unwrap();
    there.write("Use.M1", &format!("{source}-- fails\n"));
    let done = build(&there, &vars, &[]);
    assert_eq!(done.code, Some(1), "the build fails: {}", done.said);
    let why = done.said.lines().find(|line| line.starts_with("failed") && line.contains("Use.M1")).unwrap_or_default();
    assert!(why.contains("this source has a fault"), "the module fails with what the compiler said: {}", done.said);
    there.write("Use.M1", &source);
    let done = build(&there, &vars, &[]).good("without the error");
    assert_eq!((done.compiled.len(), done.modules().0), (0, 0), "nothing compiles: {}", done.said);
}

/// `farside` ends while a build waits for its answer. What waits for it fails, the build says why, and no result of it is kept:
/// the next build compiles it and all above it, and leaves the files of a build here.
///
/// Real: none; a `farside` that ends is what a killed or crashed client does, and the scripts never end it.
#[test]
fn a_farside_that_ends_in_the_middle_of_a_build_fails_what_it_did_not_answer() {
    let there = project("service-ends");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    let done = build(&there, &with(&vars, "FARSIDE_ENDS", "Use.M1"), &[]);
    assert_eq!(done.code, Some(1), "the build fails: {}", done.said);
    assert!(done.said.contains("farside ended before it answered"), "it says why: {}", done.said);
    assert_eq!(done.compiled, ["Fast", "Use.M0"], "nothing above it compiles: {}", done.said);
    let done = build(&there, &vars, &[]).good("the build after it");
    assert_eq!(done.compiled, ["Use.M1", "Use.M2", "Use.M3"], "it and what imports it: {}", done.said);
    build(&there, &vars, &["--files"]).good("--files");
    let here = from_nothing(&there, "service-ends-here");
    assert_eq!(others(&files(&there), &here), [""; 0], "the files are those of a build here");
}

/// A service that can not be used is told, and nothing is done: no module compiles, here or there.
///
/// Real: `test/service.py`, "a service that can not be reached is told, and nothing is done".
#[test]
fn a_service_that_can_not_be_used_is_told_and_nothing_is_done() {
    let there = project("service-none");
    let service = Service::of(&there);
    let nowhere = there.0.join("nowhere").display().to_string();
    let done = build(&there, &with(&service.vars(&there, true), "LAKE_REMOTE_EXEC", &nowhere), &[]);
    assert_eq!(done.code, Some(2), "it could not do its work: {}", done.said);
    assert!(
        done.said.contains(&format!("the build service at {nowhere} can not be used")),
        "it says why: {}",
        done.said
    );
    assert_eq!(done.compiled, [""; 0], "nothing compiles: {}", done.said);
    assert!(!there.0.join("root/.lake/build/lib").exists(), "and nothing is built");
}

/// A module that looks at a file that its library does not name compiles in every build, as the service has no such file, and
/// the second build says which file that was.
///
/// Real: `test/service.py`, "a module that looks at a file that nobody declares compiles in every build, the first" and "the
/// second".
#[test]
fn a_module_that_looks_at_a_file_that_nobody_handed_over_compiles_in_every_build() {
    let there = project("service-asks");
    let service = Service::of(&there);
    let vars = service.vars(&there, true);
    let source = fs::read_to_string(there.source("Use.M1")).unwrap();
    there.write("Use.M1", &format!("{source}-- looks for secret.txt\n"));
    build(&there, &vars, &[]).good("a build from nothing on the service");
    for which in ["second", "third"] {
        let done = build(&there, &vars, &[]).good(which);
        assert_eq!(done.compiled, ["Use.M1"], "the {which} compiles it once more: {}", done.said);
        assert_eq!(done.modules(), (1, 0), "on the service, past its results: {}", done.said);
        assert!(done.said.contains("secret.txt on the build service"), "it names the file: {}", done.said);
    }
}

/// Where the image is not named by its digest, every module compiles in every build: another image can have that name
/// tomorrow.
///
/// Real: none; the README says it of a service (`On a build service`).
#[test]
fn an_image_that_is_not_named_by_its_digest_compiles_every_module_in_every_build() {
    let there = project("service-named");
    let service = Service::of(&there);
    let vars = with(&service.vars(&there, true), "LAKE_REMOTE_EXEC_TOOLCHAIN", "lean-image:latest");
    build(&there, &vars, &[]).good("a build from nothing on the service");
    let done = build(&there, &vars, &[]).good("nothing changed");
    assert_eq!(done.compiled, all(), "each module compiles once more: {}", done.said);
    assert_eq!(done.modules(), (5, 0), "past the results that the service has: {}", done.said);
}
