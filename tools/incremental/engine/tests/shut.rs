//! A run with a store in which this user may not write, as a cache of somebody else. It keeps and puts back what is there, runs
//! the rest, records nothing and says so. Each scene is played twice from the same project and store: with a store that can be
//! written, and with this one. Every decision has to be the same.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive, rerun};
use incremental::engine::Engine;
use incremental::message::{Asked, Ended, Kept, Output, Question, Ran, Unit, Verdict};
use incremental::store::{Maker, Store, Withdrawal};
use incremental::world::World;
use serde_json::json;
use std::collections::BTreeMap;
use std::fmt::Debug;
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};

/// All below this directory, the directory itself first.
fn below(dir: &Path) -> Vec<PathBuf> {
    let mut all = vec![dir.to_owned()];
    if fs::symlink_metadata(dir).is_ok_and(|there| there.is_dir()) {
        fs::read_dir(dir).unwrap().for_each(|entry| all.extend(below(&entry.unwrap().path())));
    }
    all
}

/// Directories in which nothing can be written until this goes.
struct Shut(Vec<PathBuf>);

impl Shut {
    fn new(dirs: &[&Path]) -> Self {
        assert!(unsafe { libc::geteuid() } != 0, "UNKNOWN: root may write whatever the mode is");
        let all = dirs.iter().flat_map(|dir| below(dir)).collect();
        Self::allow(&all, 0o555, 0o444);
        Self(all)
    }

    fn allow(all: &Vec<PathBuf>, dir: u32, file: u32) {
        for path in all {
            let mode = if path.is_dir() { dir } else { file };
            fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
        }
    }
}

impl Drop for Shut {
    fn drop(&mut self) {
        Self::allow(&self.0, 0o755, 0o644);
    }
}

/// What is in this directory, with the times.
fn state(dir: &Path) -> BTreeMap<PathBuf, (i64, i64, u64)> {
    let of = |path: PathBuf| {
        let there = fs::metadata(&path).unwrap();
        (path, (there.mtime(), there.mtime_nsec(), there.ino()))
    };
    below(dir).into_iter().map(of).collect()
}

/// What a scene says with a store that can be written, once it said the same with one that can not. `lent` are stores whose
/// results serve too.
fn both<'s, T: PartialEq + Debug>(
    scratch: &'s Scratch,
    lent: &[&Path],
    plugin: &dyn Fn() -> Closures<'s>,
    scene: &dyn Fn(&mut Engine) -> T,
) -> (T, Vec<String>) {
    let (aside, store) = (Scratch::new(), scratch.store_dir());
    let project = store.with_file_name("project");
    let dirs = [(&project, aside.path("project")), (&store, aside.path("store"))];
    dirs.iter().for_each(|(dir, copy_of_it)| copy(dir, copy_of_it));
    let play = || {
        let mut store = Store::open_to_run(&store).unwrap();
        lent.iter().for_each(|dir| store.also_from(dir).unwrap());
        let why: Option<String> = store.records_nothing().map(str::to_owned);
        let mut plugin = plugin();
        plugin.root = Some(project.clone());
        let mut engine = Engine::new(World::new(&project), store, Some(&mut plugin), Maker::default()).unwrap();
        let said = scene(&mut engine);
        engine.close().unwrap();
        drop(engine);
        let started: Vec<String> = plugin.started.borrow().iter().flatten().map(|one| one.unit.clone()).collect();
        let files = below(&project).into_iter().filter(|path| path.is_file());
        let files: BTreeMap<PathBuf, String> =
            files.map(|path| (path.clone(), fs::read_to_string(path).unwrap())).collect();
        (why, said, started, files)
    };
    let written = play();
    assert_eq!(written.0, None);
    dirs.iter().for_each(|(dir, copy_of_it)| copy(copy_of_it, dir));
    let shut = Shut::new(&[&[&*store], lent].concat());
    let before = state(&store);
    let read = play();
    assert_eq!(state(&store), before, "something was written");
    drop(shut);
    assert_eq!(read.0, Some(format!("{}: Permission denied", store.display())));
    assert_eq!((&read.1, &read.2, &read.3), (&written.1, &written.2, &written.3), "with a store that is only read");
    (written.1, written.2)
}

/// Three units that each make a file of the one that they read, and `c` reads that of `a` too.
fn three(scratch: &Scratch) -> Closures<'_> {
    let run = |unit: &str| {
        let more = if unit == "c" { scratch.read("out/a") } else { String::new() };
        scratch.write(&format!("out/{unit}"), &format!("{more}{unit} {}", scratch.read(&format!("{unit}.in"))));
        let of_a = (unit == "c").then(|| Asked::Alone(Question::Output("a".to_owned(), "out".to_owned())));
        let asked = [Asked::Alone(file(&format!("{unit}.in")))].into_iter().chain(of_a).collect();
        with_path(done(unit, asked), "out", &format!("out/{unit}"))
    };
    Closures::new(vec![unit("a"), unit("b"), needs("c", &["a"])], |_, asked| yes(asked), run)
}

fn all(engine: &mut Engine) -> BTreeMap<String, End> {
    drive(engine, &[], 1).unwrap()
}

/// A name, what changes, which units run then, and how many are put back.
type Edit<'e> = (&'e str, &'e dyn Fn(&Scratch), &'e [&'e str], usize);

#[test]
fn it_keeps_and_puts_back_what_is_there_and_runs_the_rest() {
    let edits: [Edit; 7] = [
        ("nothing", &|_| (), &[], 0),
        ("the outputs are gone", &|scratch| fs::remove_dir_all(scratch.path("out")).unwrap(), &[], 3),
        ("somebody wrote into an output", &|scratch| scratch.write("out/b", "mine"), &[], 1),
        ("one file", &|scratch| scratch.write("b.in", "2"), &["b"], 0),
        ("one file that two rest on", &|scratch| scratch.write("a.in", "2"), &["a", "c"], 0),
        (
            "a result was withdrawn before",
            &|scratch| {
                let store = scratch.store();
                let id = store.records("b")[0].first().to_owned();
                store.withdraw(&Withdrawal::Record { id, why: "it is wrong".to_owned() }).unwrap();
            },
            &["b"],
            0,
        ),
        (
            "all reuse was switched off before",
            &|scratch| {
                scratch.store().withdraw(&Withdrawal::Off { why: "a doubt".to_owned() }).unwrap();
            },
            &["a", "b", "c"],
            0,
        ),
    ];
    for (name, edit, runs, put_back) in edits {
        let scratch = Scratch::new();
        ["a.in", "b.in", "c.in"].iter().for_each(|path| scratch.write(path, "1"));
        runs_then_keeps(&scratch, &mut three(&scratch));
        edit(&scratch);
        let (ends, mut started) = both(&scratch, &[], &|| three(&scratch), &all);
        started.sort();
        assert_eq!(started, runs, "{name}");
        assert_eq!(ends.values().filter(|end| **end == RESTORED).count(), put_back, "{name}: {ends:?}");
        assert!(ends.values().all(End::is_good), "{name}: {ends:?}");
    }
}

/// The results of a store that serves too are put back, though this one has none of them.
#[test]
fn a_store_that_is_lent_serves_too() {
    let scratch = Scratch::new();
    ["a.in", "b.in", "c.in"].iter().for_each(|path| scratch.write(path, "2"));
    scratch.drive(&mut three(&scratch));
    let lent = scratch.store_dir().with_file_name("lent");
    fs::rename(scratch.store_dir(), &lent).unwrap();
    ["a.in", "b.in", "c.in"].iter().for_each(|path| scratch.write(path, "1"));
    scratch.drive(&mut three(&scratch));
    ["a.in", "b.in", "c.in"].iter().for_each(|path| scratch.write(path, "2"));
    let (ends, started) = both(&scratch, &[&lent], &|| three(&scratch), &all);
    assert!(ends.values().all(|end| *end == RESTORED), "{ends:?}");
    assert_eq!(started, [""; 0]);
}

fn u(older: usize) -> Unit {
    serde_json::from_value(json!({"unit": "u", "older": older})).unwrap()
}

/// What becomes of `u` now, by an engine that is open since before the files changed.
fn now(engine: &mut Engine, older: usize) -> String {
    engine.look_again(&["u"]).unwrap();
    as_decided(engine, older)
}

/// The same, where nothing says that a file changed.
fn as_decided(engine: &mut Engine, older: usize) -> String {
    match engine.hold(&[u(older)]).unwrap().remove(0) {
        Verdict::Keep { outputs, .. } | Verdict::Restore { outputs, .. } => match &outputs["text"] {
            Kept::Text(text) => format!("holds: {text}"),
            Kept::Path(..) => unreachable!(),
        },
        Verdict::Run(why) => format!("runs: {why:?}"),
    }
}

/// It reads these files, and fails where `state` says so. Nothing tells the engine of that file.
fn reads(scratch: &Scratch, files: &[&str]) -> Ran {
    let mut ran = done("u", files.iter().map(|path| Asked::Alone(file(path))).collect());
    let text = files.iter().map(|path| scratch.read(path)).collect::<Vec<_>>().join(" ");
    ran.outputs.insert("text".to_owned(), Output::Text(text));
    if scratch.read("state") == "bad" {
        ran.ended = Ended::Failed;
    }
    ran
}

/// A check runs `u` again, and that fails. The engine withdraws the result that it had, and does not go by it again, although
/// no store says so: for the same files it held.
#[test]
fn what_a_run_withdraws_holds_no_more_in_that_run() {
    let scratch = Scratch::new();
    scratch.write("a", "1");
    scratch.write("state", "good");
    let plugin = || Closures::new(vec![u(0)], |_, asked| yes(asked), |_| reads(&scratch, &["a"]));
    runs_then_keeps(&scratch, &mut plugin());
    let scene = |engine: &mut Engine| {
        let first = now(engine, 0);
        scratch.write("state", "bad");
        let (count, differ) = rerun(engine, &[], 1, 1).unwrap();
        scratch.write("state", "good");
        let (at_once, after) = (as_decided(engine, 0), now(engine, 0));
        let number = engine.store().withdraw(&Withdrawal::Off { why: "a doubt".to_owned() }).unwrap();
        (first, count, differ.len(), at_once, after, number)
    };
    let ((first, count, differ, at_once, after, number), _) = both(&scratch, &[], &plugin, &scene);
    assert_eq!((&*first, count, differ, number), ("holds: 1", 1, 1, 2));
    for after in [at_once, after] {
        assert!(after.starts_with("runs: ") && after.contains("withdrawn"), "{after}");
    }
}

/// `u` rests on what its last run asked. It runs and asks more than before. Then the first file is as it was, and the other one
/// is not: the result from before lacks what the last run asked, also where no store has the record of that.
#[test]
fn what_a_run_asked_counts_later_in_that_run() {
    let scratch = Scratch::new();
    ["a", "b"].iter().for_each(|path| scratch.write(path, "1"));
    scratch.write("state", "good");
    let run = |_: &str| reads(&scratch, if scratch.read("a") == "2" { &["a", "b"] } else { &["a"] });
    let plugin = || Closures::new(vec![u(1)], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin());
    let scene = |engine: &mut Engine| {
        scratch.write("a", "2");
        engine.look_again(&["u"]).unwrap();
        let ran = all(engine);
        scratch.write("a", "1");
        scratch.write("b", "2");
        (ran, now(engine, 1))
    };
    let ((ran, after), started) = both(&scratch, &[], &plugin, &scene);
    assert!(matches!(&ran["u"], End::Ran(..)), "{ran:?}");
    assert_eq!(started, ["u"]);
    assert!(after.starts_with("runs: "), "{after}");
}

/// Where no store is there and none can be made, all units run. Where the store can not be opened for another reason, that is an
/// error as before.
#[test]
fn a_store_that_can_not_be_made_is_as_an_empty_one() {
    let scratch = Scratch::new();
    ["a.in", "b.in", "c.in"].iter().for_each(|path| scratch.write(path, "1"));
    let parent = scratch.store_dir().with_file_name("parent");
    fs::create_dir(&parent).unwrap();
    let shut = Shut::new(&[&parent]);
    let store = Store::open_to_run(&parent.join("cache/store")).unwrap();
    assert_eq!(store.records_nothing(), Some(&*format!("{}: Permission denied", parent.display())));
    let mut plugin = three(&scratch);
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
    let ends = all(&mut engine);
    engine.close().unwrap();
    assert!(ends.values().all(|end| matches!(end, End::Ran(..))), "{ends:?}");
    assert_eq!(names(&parent), [""; 0]);
    drop(shut);
    fs::write(parent.join("cache"), "a file").unwrap();
    for path in ["cache", "cache/store"] {
        assert!(Store::open_to_run(&parent.join(path)).is_err(), "{path}");
    }
}

/// An older engine had a file where there is a directory now. That is no want of a right, and the file goes as before.
#[test]
fn a_file_of_an_older_engine_shuts_no_store() {
    let scratch = Scratch::new();
    drop(scratch.store());
    let layers = scratch.store_dir().join("layers");
    fs::remove_dir_all(&layers).unwrap();
    fs::write(&layers, "").unwrap();
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    assert_eq!(store.records_nothing(), None);
    assert!(!layers.is_file());
}

/// Nobody else may read the key of a store, so a colleague has none. A value that is hidden with it is then not found to be the
/// same, and that ends no run.
#[test]
fn the_key_of_somebody_else_ends_no_run() {
    let scratch = Scratch::new();
    ["a.in", "b.in", "c.in"].iter().for_each(|path| scratch.write(path, "1"));
    runs_then_keeps(&scratch, &mut three(&scratch));
    let _shut = Shut::new(&[&scratch.store_dir()]);
    fs::set_permissions(scratch.store_dir().join("key"), fs::Permissions::from_mode(0o000)).unwrap();
    let mut plugin = three(&scratch);
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
    assert!(all(&mut engine).values().all(|end| *end == KEPT));
}
