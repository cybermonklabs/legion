//! A collection takes files of records away one after the other. Another process can read the store between two of these steps,
//! and this one can be killed there. In no such state may a result hold that did not hold before.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::engine::Engine;
use incremental::file::write_records;
use incremental::message::{Asked, Complete, Kept, Output, Ran, Unit, Verdict, Why};
use incremental::store::{Maker, Record, Store};
use incremental::world::World;
use serde_json::json;
use std::ffi::{CString, c_int};
use std::fs;
use std::io::{self, Write as _};
use std::os::unix::ffi::OsStrExt as _;
use std::os::unix::process::CommandExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

const DAY: Duration = Duration::from_secs(24 * 60 * 60);
const FILES: [&str; 3] = ["a", "b", "c"];

fn units(older: usize) -> Vec<Unit> {
    let one = |unit: &str| serde_json::from_value(json!({"unit": unit, "older": older})).unwrap();
    vec![one("u"), one("v")]
}

fn reads(scratch: &Scratch, unit: &str, files: &[&str]) -> Ran {
    let text = files.iter().map(|path| format!("{path}={}", scratch.read(path))).collect::<Vec<_>>().join(" ");
    let mut ran = done(unit, files.iter().map(|path| Asked::Alone(file(path))).collect());
    ran.outputs.insert("text".to_owned(), Output::Text(text));
    ran
}

fn text(record: &Record) -> &str {
    match &record.outputs["text"] {
        Kept::Text(text) => text,
        Kept::Path(..) => unreachable!(),
    }
}

fn copy(from: &Path, to: &Path) {
    let _ = fs::remove_dir_all(to);
    assert!(Command::new("cp").arg("-a").args([from, to]).status().unwrap().success());
}

/// Runs a collection of what nobody used for a month, as a program of its own, and copies the store each time that another file
/// is in `records/` or one is not there any more. It is stopped before and after each of its system calls, so these are all
/// states that another process can find, and all in which this one can be killed. The last one is what it leaves.
fn states_of_a_collection(store: &Path, copies: &Path) -> Vec<PathBuf> {
    let _ = fs::remove_dir_all(copies);
    fs::create_dir_all(copies).unwrap();
    let mut collect = engine_program();
    collect.args(["collect", "--days", "30", "--store"]).arg(store).stdout(Stdio::null());
    let traced = || {
        // SAFETY: it takes no memory of this process.
        let is_traced = unsafe { libc::ptrace(libc::PTRACE_TRACEME, 0, 0, 0) } == 0;
        if is_traced { Ok(()) } else { Err(io::Error::last_os_error()) }
    };
    // SAFETY: between the fork and the start of the program it makes one system call.
    unsafe { collect.pre_exec(traced) };
    let child = c_int::try_from(collect.spawn().unwrap().id()).unwrap();
    let (mut states, mut before) = (Vec::new(), names(&store.join("records")));
    loop {
        let mut status = 0;
        // SAFETY: the status lives until the call returns. Only this thread waits for this child.
        assert_eq!(unsafe { libc::waitpid(child, &raw mut status, 0) }, child, "{}", io::Error::last_os_error());
        let now = names(&store.join("records"));
        if now != before {
            let state = copies.join(states.len().to_string());
            copy(store, &state);
            states.push(state);
            before = now;
        }
        if libc::WIFEXITED(status) || libc::WIFSIGNALED(status) {
            assert_eq!(status, 0, "the collection failed");
            return states;
        }
        // Its start and each system call say SIGTRAP. Any other signal is its own.
        let stopped_by = libc::WSTOPSIG(status);
        let signal = if stopped_by == libc::SIGTRAP { 0 } else { stopped_by };
        // SAFETY: the child is stopped, and this takes no memory of this process.
        assert_eq!(
            unsafe { libc::ptrace(libc::PTRACE_SYSCALL, child, 0, signal) },
            0,
            "{}",
            io::Error::last_os_error()
        );
    }
}

/// Three runs of `u` and of `v`, each by an engine that knew of no other: one asked `b`, one `c`, and one `a` and `b`. None has
/// what the others asked, so where a unit rests on two or three of its last runs, no record holds, whatever the files are.
struct Runs {
    scratch: Scratch,
    made: Store,
}

impl Runs {
    fn new() -> Self {
        let scratch = Scratch::new();
        FILES.iter().for_each(|path| scratch.write(path, "1"));
        let runs = [&["b"][..], &["c"], &["a", "b"]];
        let stores = runs.map(|_| scratch.store());
        for (files, store) in runs.into_iter().zip(stores) {
            let mut plugin = Closures::new(units(1), |_, asked| yes(asked), |unit| reads(&scratch, unit, files));
            plugin.root = Some(scratch.path(""));
            let world = World::new(scratch.path(""));
            let mut engine = Engine::new(world, store, Some(&mut plugin), Maker::default()).unwrap();
            engine.force(vec!["u".to_owned(), "v".to_owned()]);
            assert!(drive(&mut engine, &[], 1).unwrap().values().all(|end| matches!(end, End::Ran(..))));
        }
        let made = scratch.store();
        Self { scratch, made }
    }

    /// A new store with these files: when the records of each were written and used last, before now, and what they are.
    fn store(&self, older: usize, files: &[(Duration, &[(&str, &str)])]) -> PathBuf {
        let dir = self.scratch.path("made");
        let _ = fs::remove_dir_all(&dir);
        Store::open(&dir).unwrap().rests_on_runs(older).unwrap();
        for (ago, which) in files {
            let of = |(unit, output): &(&str, &str)| {
                let one = self.made.records(unit).iter().find(|record| text(record) == *output).unwrap();
                Record::clone(one)
            };
            let records: Vec<Record> = which.iter().map(of).collect();
            let at = SystemTime::now() - *ago;
            let at_ms = u64::try_from(at.duration_since(UNIX_EPOCH).unwrap().as_millis()).unwrap();
            let (name, bytes) = write_records(&self.made.facts, &records[0].maker, at_ms, &records);
            let mut to = fs::File::create(dir.join("records").join(name)).unwrap();
            to.write_all(&bytes).unwrap();
            to.set_modified(at).unwrap();
        }
        dir
    }

    /// What the engine says of each unit when this file has changed since all runs.
    fn verdicts(&self, store: &Path, older: usize, changed: &str) -> Vec<Verdict> {
        self.scratch.write(changed, "2");
        let mut plugin = Closures::new(units(older), |_, asked| yes(asked), |unit| panic!("{unit} ran"));
        plugin.root = Some(self.scratch.path(""));
        let (world, store) = (World::new(self.scratch.path("")), Store::open(store).unwrap());
        let mut engine = Engine::new(world, store, Some(&mut plugin), Maker::default()).unwrap();
        let verdicts = engine.hold(&units(older)).unwrap();
        drop(engine);
        self.scratch.write(changed, "1");
        verdicts
    }

    /// What holds for each unit then.
    fn holds(&self, store: &Path, older: usize, changed: &str) -> Vec<Option<String>> {
        let kept = |verdict| match verdict {
            Verdict::Keep { mut outputs, .. } | Verdict::Restore { mut outputs, .. } => match outputs.remove("text") {
                Some(Kept::Text(text)) => Some(text),
                _ => unreachable!(),
            },
            Verdict::Run(_) => None,
        };
        self.verdicts(store, older, changed).into_iter().map(kept).collect()
    }

    /// Asks this state with each file changed. Nothing may hold there that did not hold before.
    fn ask(&self, state: &Path, older: usize, before: &[Vec<Option<String>>; 3], case: &str) {
        for (changed, before) in FILES.iter().zip(before) {
            for (now, before) in self.holds(state, older, changed).iter().zip(before) {
                assert!(now.is_none() || now == before, "older {older}, {case}: {now:?} holds with another {changed}");
            }
        }
    }
}

/// How many records each unit has.
fn counts(store: &Path) -> [usize; 2] {
    let store = Store::open(store).unwrap();
    assert!(store.refused.is_empty(), "{:?}", store.refused);
    ["u", "v"].map(|unit| store.records(unit).len())
}

/// All records of `u` go, since nobody used it for a month. They are in files of their own, or in files that keep a record of
/// `v`, which are written anew. Each state on the way is asked, and so is each one that a collection comes to that goes on after
/// a kill in one of these. In the end nothing of `u` is there.
#[test]
fn nothing_holds_on_the_way_that_did_not_hold_before() {
    let runs = Runs::new();
    let old = 40 * DAY;
    let orders = [["b=1", "c=1", "a=1 b=1"], ["c=1", "a=1 b=1", "b=1"], ["a=1 b=1", "b=1", "c=1"]];
    let mut killed_in = 0;
    for older in [1, 2, 3] {
        for order in orders {
            for shares in [false, true] {
                let [one, two, three] = order.map(|run| [("u", run), ("v", run)]);
                let many = if shares { 2 } else { 1 };
                let step = |place: u32| old - place * Duration::from_secs(60);
                let used = [("v", "a=1 b=1")];
                let mut files = vec![(step(0), &one[..many]), (step(1), &two[..many]), (step(2), &three[..many])];
                files.push((Duration::from_secs(60), &used));
                let store = runs.store(older, &files);
                let (at_first, dir) = (runs.scratch.path("at-first"), runs.scratch.path("states"));
                copy(&store, &at_first);
                let before = FILES.map(|changed| runs.holds(&at_first, older, changed));
                let of_v = counts(&store)[1];
                let states = states_of_a_collection(&store, &dir);
                assert!(states.len() >= 3, "three files go one after the other: {states:?}");
                assert_eq!(counts(&store), [0, of_v]);
                for (place, state) in states.iter().enumerate() {
                    let case = format!("{order:?}, shared {shares}, state {place} of {}", states.len());
                    runs.ask(state, older, &before, &case);
                    let on = states_of_a_collection(state, &runs.scratch.path("states-after-a-kill"));
                    on.iter().for_each(|state| runs.ask(state, older, &before, &format!("{case}, after a kill there")));
                    assert_eq!(counts(state), [0, of_v], "{case}");
                    killed_in += 1;
                }
            }
        }
    }
    assert!(killed_in > 50, "{killed_in}");
}

/// The unit rests on its last two runs. The first one asked `b`. The second one began before that ended, and asked `c` alone, so
/// it lacks `b` and cannot hold. All go, since nobody used them for a month, and the first one goes first. With that one gone
/// nobody would know what the second one lacks.
#[test]
fn the_second_of_two_runs_never_holds_without_the_question_of_the_first() {
    let runs = Runs::new();
    let old = 40 * DAY;
    let second = [("u", "c=1")];
    let store = runs.store(2, &[(old, &[("u", "b=1")]), (old - Duration::from_millis(7), &second)]);
    let verdict = runs.verdicts(&store, 2, "b").remove(0);
    let Verdict::Run(Why::Excluded(excluded)) = verdict else { panic!("before any goes: {verdict:?}") };
    let lacks = serde_json::to_string(&file("b")).unwrap();
    assert_eq!(excluded.why, format!("another run asked {lacks}, and this one did not"));
    let states = states_of_a_collection(&store, &runs.scratch.path("states"));
    assert!(states.len() >= 2, "{states:?}");
    for (place, state) in states.iter().enumerate() {
        assert_eq!(runs.holds(state, 2, "b")[0], None, "state {place} of {}, with another `b`", states.len());
    }
}

/// The unit rests on its last three runs. The third of them asked `a`. The second, at once with it, has `a` from two runs before
/// that alone, which is too long ago to count once it is the second. The last one began before all of these, so it lacks `a`,
/// and it does not hold only because of the third. So it matters what each later run lacks, and not the next one alone.
#[test]
fn a_run_that_lacks_what_the_one_before_the_last_two_asked_never_holds_on_the_way() {
    let scratch = Scratch::new();
    FILES.iter().for_each(|path| scratch.write(path, "1"));
    let run = |store: Store, files: &[&str]| {
        let mut plugin = Closures::new(units(3), |_, asked| yes(asked), |unit| reads(&scratch, unit, files));
        plugin.root = Some(scratch.path(""));
        let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
        engine.force(vec!["u".to_owned(), "v".to_owned()]);
        assert!(drive(&mut engine, &[], 1).unwrap().values().all(|end| matches!(end, End::Ran(..))));
    };
    let last = scratch.store();
    run(scratch.store(), &["a"]);
    run(scratch.store(), &["b"]);
    let [third, second] = [(), ()].map(|()| scratch.store());
    run(third, &["a"]);
    run(second, &["b"]);
    run(last, &["b"]);
    let store = scratch.store_dir();
    for name in names(&store.join("records")) {
        let file = fs::File::options().append(true).open(store.join("records").join(name)).unwrap();
        file.set_modified(SystemTime::now() - 40 * DAY).unwrap();
    }
    let runs = Runs { made: scratch.store(), scratch };
    let at_first = runs.scratch.path("at-first");
    copy(&store, &at_first);
    let before = FILES.map(|changed| runs.holds(&at_first, 3, changed));
    assert_eq!(before[0], [None, None], "one of its last three runs asked `a`");
    let states = states_of_a_collection(&store, &runs.scratch.path("states"));
    assert!(states.len() >= 5, "{states:?}");
    for (place, state) in states.iter().enumerate() {
        runs.ask(state, 3, &before, &format!("state {place} of {}", states.len()));
    }
}

/// What a run missed can show after its record is written, and then a later file states that record as one that may miss
/// something. Both files go, whether the unit rests on earlier runs or not and whether it was used or not, and the record that
/// says it is whole goes first: on the way it never holds.
#[test]
fn a_record_that_was_struck_out_never_holds_on_the_way() {
    let runs = Runs::new();
    let minute = Duration::from_secs(60);
    let both = [("u", "b=1"), ("v", "b=1")];
    for older in [0, 2] {
        for ago in [DAY, 40 * DAY] {
            for shares in [false, true] {
                let case = format!("older {older}, {} days ago, shared {shares}", ago.as_secs() / DAY.as_secs());
                let whole = &both[..if shares { 2 } else { 1 }];
                let store = runs.store(older, &[(ago, whole), (minute, &[("v", "a=1 b=1")])]);
                assert_eq!(runs.holds(&store, older, "a")[0].as_deref(), Some("b=1"), "{case}: it holds until then");
                let now = Store::open(&store).unwrap();
                let record = &now.records("u")[0];
                let complete = Complete::No("another unit changed what it read".into());
                let of = Some(record.first().to_owned());
                let struck = Record { id: String::new(), of, complete, ..Record::clone(record) };
                let (name, bytes) = write_records(&now.facts, &record.maker, record.at_ms + 1, &[struck]);
                let path = store.join("records").join(name);
                fs::write(&path, bytes).unwrap();
                let file = fs::File::options().append(true).open(path).unwrap();
                file.set_modified(SystemTime::now() - ago).unwrap();
                let at_first = runs.scratch.path("at-first");
                copy(&store, &at_first);
                let before = FILES.map(|changed| runs.holds(&at_first, older, changed));
                assert!(before.iter().all(|all| all[0].is_none()), "{case}: {before:?}");
                let states = states_of_a_collection(&store, &runs.scratch.path("states"));
                assert!(states.len() >= 2, "{case}: {states:?}");
                states.iter().for_each(|state| runs.ask(state, older, &before, &case));
                assert_eq!(counts(&store)[0], 0, "{case}");
            }
        }
    }
}

/// A process that listed the store before files went, and reads them after that, finds some of them gone. It lists again, and
/// ends with what one finds that opens the store then. Here it waits in the middle, at a file that is a pipe.
#[test]
fn a_reader_that_listed_before_files_went_lists_again() {
    let runs = Runs::new();
    let minute = |of: u32| of * Duration::from_secs(60);
    for number in 1..=8 {
        let of_v = |of: u32| (minute(10 + 10 * number + of), [("v", "b=1")]);
        let more = [1, 2, 3].map(of_v);
        let mut files: Vec<(Duration, &[(&str, &str)])> = more.iter().map(|(ago, which)| (*ago, &which[..])).collect();
        files.extend([
            (minute(3), &[("u", "b=1")][..]),
            (minute(2), &[("u", "c=1")]),
            (minute(1), &[("u", "a=1 b=1")]),
        ]);
        let store = runs.store(3, &files);
        let of_unit = |unit: &str| {
            let of = |record: &std::rc::Rc<Record>| store.join("records").join(record.id.split(':').next().unwrap());
            Store::open(&store).unwrap().records(unit).iter().map(of).collect::<Vec<PathBuf>>()
        };
        let (pipe, goes) = (of_unit("v").remove(0), of_unit("u"));
        let bytes = fs::read(&pipe).unwrap();
        fs::remove_file(&pipe).unwrap();
        let path = CString::new(pipe.as_os_str().as_bytes()).unwrap();
        // SAFETY: the text ends with its zero and lives until the call returns.
        assert_eq!(unsafe { libc::mkfifo(path.as_ptr(), 0o600) }, 0);
        let order =
            |store: &Store| -> Vec<String> { store.records("u").iter().map(|one| text(one).to_owned()).collect() };
        let found = std::thread::scope(|scope| {
            let reader = scope.spawn(|| order(&Store::open(&store).unwrap()));
            // This returns once the reader is at the pipe, so it has its list by then.
            let mut to = fs::File::options().write(true).open(&pipe).unwrap();
            // The oldest first, as a collection takes them, and the last one is still there.
            goes.iter().skip(1).rev().for_each(|file| fs::remove_file(file).unwrap());
            let whole = runs.scratch.path("whole");
            fs::write(&whole, &bytes).unwrap();
            fs::rename(&whole, &pipe).unwrap();
            to.write_all(&bytes).unwrap();
            drop(to);
            reader.join().unwrap()
        });
        assert_eq!(found, ["a=1 b=1"], "it has a record of a file that is gone");
        assert_eq!(found, order(&Store::open(&store).unwrap()));
    }
}

/// A second collection waits until the first one is done, and then goes by what that one left.
#[test]
fn a_collection_waits_for_another_one() {
    let runs = Runs::new();
    let old = 40 * DAY;
    let store = runs.store(2, &[(old, &[("u", "b=1")]), (old - DAY, &[("u", "c=1")]), (DAY, &[("v", "b=1")])]);
    let records = store.join("records");
    let lock = fs::File::open(&records).unwrap();
    lock.lock().unwrap();
    std::thread::scope(|scope| {
        let second = scope.spawn(|| Store::open(&store).unwrap().collect(30 * DAY, 2).unwrap().records);
        std::thread::sleep(Duration::from_millis(300));
        assert_eq!(names(&records).len(), 3, "it took something out beside the first one");
        assert!(!second.is_finished());
        // The first one takes this file, and stops.
        let first = Store::open(&store).unwrap().records("u")[1].id.split(':').next().unwrap().to_owned();
        fs::remove_file(records.join(first)).unwrap();
        lock.unlock().unwrap();
        assert_eq!(second.join().unwrap(), 1, "the file that was left");
    });
    assert_eq!(counts(&store), [0, 1]);
}
