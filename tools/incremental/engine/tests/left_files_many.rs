//! Many single files that results left go, though the process may have only few files open: each one that is set aside keeps
//! its note open until it is decided, so the engine must not set aside more of them at a time than it can open. Each scene
//! lowers the soft limit of open files of this process below the number of files that go and what the engine holds besides,
//! and puts it back after the step.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{self, End};
use incremental::engine::Engine;
use incremental::message::{Asked, Output, Ran, Unit};
use incremental::place::Below;
use incremental::store::{Maker, Store};
use incremental::world::World;
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::sync::Mutex;

/// The lines that the engine tells.
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());
/// The limit is the process's: one scene at a time.
static ALONE: Mutex<()> = Mutex::new(());

const FILES: usize = 200;
/// Below `FILES` notes and what the engine holds besides, and far above what it holds besides.
const LIMIT: u64 = 128;

/// Sets the soft limit of open files of this process, and gives the one before.
fn limit_open_files(to: u64) -> u64 {
    let mut limit = libc::rlimit { rlim_cur: 0, rlim_max: 0 };
    // SAFETY: getrlimit(2) and setrlimit(2) only read and write the limit they are given.
    unsafe {
        assert_eq!(libc::getrlimit(libc::RLIMIT_NOFILE, &raw mut limit), 0, "UNKNOWN: no limit of open files");
        let before = limit.rlim_cur;
        limit.rlim_cur = to;
        assert_eq!(libc::setrlimit(libc::RLIMIT_NOFILE, &raw const limit), 0, "UNKNOWN: the limit can't be {to}");
        before
    }
}

fn open_now() -> usize {
    fs::read_dir("/proc/self/fd").unwrap().count()
}

/// Lowers the limit, says so, and checks that it holds back the files that go but not what the engine holds besides.
fn lowered() -> u64 {
    let open = open_now();
    assert!(
        open + FILES > LIMIT as usize && open < LIMIT as usize / 2,
        "UNKNOWN: {open} files are open: the limit proves nothing"
    );
    let before = limit_open_files(LIMIT);
    println!(
        "NOTE: open files limited to {LIMIT} (it was {before}); {open} are open before the step; {FILES} files go; the engine \
         sets at most {} aside at once",
        incremental::away::at_once()
    );
    before
}

fn told() -> Vec<String> {
    TOLD.lock().unwrap().clone()
}

/// The names in `out` that are not `keep`, and how many of them a line names.
fn stay_and_named(scratch: &Scratch, keep: &[&str], told: &[String]) -> (Vec<String>, usize) {
    let stay: Vec<String> =
        names(&scratch.path("out")).into_iter().filter(|name| !keep.contains(&name.as_str())).collect();
    let named = stay.iter().filter(|name| told.iter().any(|line| line.starts_with(&format!("out/{name},")))).count();
    (stay, named)
}

fn lines_name(named: usize, stay: usize) -> String {
    match named {
        0 => "no line names any of them".to_owned(),
        _ if named == stay => format!("a line names each of them ({named})"),
        _ => format!("a line names {named} of them"),
    }
}

/// A unit that says what it makes, in `says/<unit>`, separated by `, `: `path = text` is a file with that text.
fn run_says(scratch: &Scratch, name: &str) -> Ran {
    let mut ran = done(name, vec![Asked::Alone(file(&format!("says/{name}")))]);
    for (number, one) in scratch.read(&format!("says/{name}")).split(", ").enumerate() {
        let (path, text) = one.split_once(" = ").unwrap();
        scratch.write(path, text);
        let path = Below { place: String::new(), path: path.to_owned() };
        ran.outputs.insert(format!("output {number}"), Output::Path(path));
    }
    ran
}

fn drive_says(scratch: &Scratch, says: &str) -> BTreeMap<String, End> {
    scratch.write("says/u", says);
    let units: Vec<Unit> = vec![unit("u")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name: &str| run_says(scratch, name));
    plugin.root = Some(scratch.path(""));
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    let maker = Maker { by: [("project".to_owned(), "here".to_owned())].into(), ..Maker::default() };
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), maker).unwrap();
    drive::drive(&mut engine, &[], 1).unwrap()
}

/// `u` makes `out/z`, then 200 single files, then those with other text, and the 200 files come back. Then `out/z` comes back
/// under the lower limit: the 200 files are what another result left, and all go.
#[test]
fn many_single_files_that_a_result_left_go_though_few_files_can_be_open() {
    let _alone = ALONE.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
    incremental::aside::tell_by(|line| TOLD.lock().unwrap().push(line.to_owned()));
    let says = |text: &str| (0..FILES).map(|n| format!("out/f{n} = {text}{n}")).collect::<Vec<_>>().join(", ");
    let scratch = Scratch::new();
    for one in ["out/z = Z".to_owned(), says("ONE"), says("TWO")] {
        let ends = drive_says(&scratch, &one);
        assert!(matches!(ends.get("u"), Some(End::Ran(..))), "UNKNOWN: u did not run: {ends:?}");
    }
    let ends = drive_says(&scratch, &says("ONE"));
    assert!(matches!(ends.get("u"), Some(End::Restored(_))), "UNKNOWN: the 200 files did not come back: {ends:?}");
    let there = names(&scratch.path("out")).into_iter().filter(|name| name.starts_with('f')).count();
    assert_eq!(there, FILES, "UNKNOWN: the 200 files are not all there before the step");
    TOLD.lock().unwrap().clear();
    let before = lowered();
    let ends = drive_says(&scratch, "out/z = Z");
    limit_open_files(before);
    let told = told();
    let (stay, named) = stay_and_named(&scratch, &["z"], &told);
    assert!(matches!(ends.get("u"), Some(End::Restored(_))), "UNKNOWN: out/z did not come back: {ends:?}");
    assert!(
        stay.is_empty(),
        "--> LEFTOVERS STAY: {} of the {FILES} single files that another result of u left stay after u was put back, with at \
         most {LIMIT} files open; {}; first lines: {:?}",
        stay.len(),
        lines_name(named, stay.len()),
        told.iter().take(3).collect::<Vec<_>>()
    );
    assert!(told.is_empty(), "all went, and yet lines are told: {:?}", told.iter().take(3).collect::<Vec<_>>());
}

/// `gone` made 200 single files, and the project does not have it any more. Its files go under the lower limit
/// ([`Engine::clear_gone`]), and all go.
#[test]
fn many_single_files_of_a_unit_that_is_gone_go_though_few_files_can_be_open() {
    let _alone = ALONE.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
    incremental::aside::tell_by(|line| TOLD.lock().unwrap().push(line.to_owned()));
    let scratch = Scratch::new();
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        let paths: Vec<String> = match name {
            "gone" => (0..FILES).map(|n| format!("out/f{n}")).collect(),
            _ => vec!["out/stays".to_owned()],
        };
        for path in paths {
            scratch.write(&path, &format!("{name} {path}"));
            ran = with_path(ran, &path, &path);
        }
        ran
    };
    for name in ["stays", "gone"] {
        scratch.drive(&mut Closures::new(vec![unit(name)], |_, asked| yes(asked), run));
    }
    assert_eq!(names(&scratch.path("out")).len(), FILES + 1, "UNKNOWN: the files are not all there before the step");
    let mut plugin = Closures::new(vec![unit("stays")], |_, asked| yes(asked), run);
    let mut engine = scratch.engine(&mut plugin);
    TOLD.lock().unwrap().clear();
    let before = lowered();
    let went = engine.clear_gone(&BTreeSet::from(["gone".to_owned()]));
    limit_open_files(before);
    let told = told();
    let (stay, named) = stay_and_named(&scratch, &["stays"], &told);
    assert!(
        stay.is_empty() && matches!(went, Ok(FILES)),
        "--> LEFTOVERS STAY: {} of the {FILES} single files of the unit that is gone stay, with at most {LIMIT} files open; \
         {}; it says {went:?}; first of them: {:?}; first lines: {:?}",
        stay.len(),
        lines_name(named, stay.len()),
        stay.iter().take(3).collect::<Vec<_>>(),
        told.iter().take(3).collect::<Vec<_>>()
    );
    assert!(told.is_empty(), "all went, and yet lines are told: {:?}", told.iter().take(3).collect::<Vec<_>>());
}
