//! Two runs of one unit with records of the same millisecond, which two engines at once can write. Nobody can say later which of
//! the two was the last one, and no order of names may decide it. Nothing here waits for luck: the files of records are made
//! with the times and in the order that a case says.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, drive, status};
use incremental::engine::Engine;
use incremental::facts::{NoteNo, Notes};
use incremental::file::write_records;
use incremental::message::{
    Answer, Asked, Claim, Complete, Ended, Kept, Output, Own, Question, Ran, Unit, Verdict, Why,
};
use incremental::store::{Maker, Record, Store};
use incremental::world::World;
use serde_json::json;
use std::cell::{Cell, RefCell};
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::os::unix::fs::{FileExt, MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::sync::Barrier;
use std::sync::mpsc::channel;
use std::thread;
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

const MONTH: Duration = Duration::from_secs(30 * 24 * 60 * 60);
/// So many names of files: which of two comes first is another one in about half of them.
const NAMES: u64 = 24;

fn u(older: usize) -> Unit {
    serde_json::from_value(json!({"unit": "u", "older": older})).unwrap()
}

/// It reads these files, and its output is what they hold.
fn reads(scratch: &Scratch, unit: &str, files: &[&str]) -> Ran {
    let text = files.iter().map(|path| format!("{path}={}", scratch.read(path))).collect::<Vec<_>>().join(" ");
    let mut ran = done(unit, files.iter().map(|path| Asked::Alone(file(path))).collect());
    ran.outputs.insert("text".to_owned(), Output::Text(text));
    ran
}

fn text(outputs: &BTreeMap<String, Kept>) -> &str {
    match &outputs["text"] {
        Kept::Text(text) => text,
        Kept::Path(..) => unreachable!(),
    }
}

/// A project with the files `a`, `b` and `c`, and the records of three runs of `u`, each by an engine that knew of no other:
/// one asked `b`, one `c`, and one `a` and `b`.
struct Runs {
    scratch: Scratch,
    made: RefCell<Store>,
}

impl Runs {
    fn new() -> Self {
        let scratch = Scratch::new();
        ["a", "b", "c"].iter().for_each(|path| scratch.write(path, "1"));
        let runs = [&["b"][..], &["c"], &["a", "b"]];
        let stores = runs.map(|_| scratch.store());
        for (files, store) in runs.into_iter().zip(stores) {
            let mut plugin = Closures::new(vec![u(1)], |_, asked| yes(asked), |unit| reads(&scratch, unit, files));
            plugin.root = Some(scratch.path(""));
            let world = World::new(scratch.path(""));
            let mut engine = Engine::new(world, store, Some(&mut plugin), Maker::default()).unwrap();
            engine.force(vec!["u".to_owned()]);
            assert!(matches!(drive(&mut engine, &[], 1).unwrap()["u"], End::Ran(..)));
        }
        let made = scratch.store();
        assert_eq!(made.records("u").len(), 3);
        Self { scratch, made: RefCell::new(made) }
    }

    /// The record of the run with this output, or one like it of another unit: the first two notes of a record name its unit.
    fn of(&self, unit: &str, output: &str) -> Record {
        let mut made = self.made.borrow_mut();
        let one = made.records("u").iter().find(|record| text(&record.outputs) == output).unwrap().clone();
        let answers = [0, 1].map(|place| made.facts.notes.get(one.notes[0][place]).answer.clone());
        let named = [Question::MayKeep(unit.to_owned()), Question::Asks(unit.to_owned())];
        let named = named.into_iter().zip(answers).map(|(question, answer)| made.facts.note(question, answer));
        let first = named.collect::<Vec<_>>().into_iter().chain(one.notes[0][2..].iter().copied()).collect();
        let notes = std::iter::once(first).chain(one.notes[1..].iter().cloned()).collect();
        Record { unit: unit.to_owned(), notes, ..Record::clone(&one) }
    }

    /// Lets this store write a record of these, as the engine that has it open does.
    fn write_by(&self, store: &mut Store, record: Record) {
        let made = self.made.borrow();
        let mut in_store = |note: &NoteNo| {
            let note = made.facts.notes.get(*note);
            store.facts.note(made.facts.questions.get(note.question).clone(), note.answer.clone())
        };
        let notes = record.notes.iter().map(|list| list.iter().map(&mut in_store).collect()).collect();
        let maker = record.maker.clone();
        store.write(&maker, vec![Record { notes, ..record }]).unwrap();
    }

    /// Writes a file of records, and gives its path.
    fn write(&self, store: &Path, at_ms: u64, records: &[Record]) -> PathBuf {
        let (name, bytes) = write_records(&self.made.borrow().facts, &records[0].maker, at_ms, records);
        let path = store.join("records").join(name);
        fs::write(&path, bytes).unwrap();
        path
    }

    /// A new store in which units rest on so many of their last runs.
    fn store(&self, older: usize) -> PathBuf {
        let dir = self.scratch.path("made");
        let _ = fs::remove_dir_all(&dir);
        let store = Store::open(&dir).unwrap();
        if older > 0 {
            store.rests_on_runs(older).unwrap();
        }
        dir
    }

    /// The output that holds for `u` when this file alone has changed since all runs.
    fn holds(&self, store: &Path, older: usize, changed: &str) -> Option<String> {
        self.scratch.write(changed, "2");
        let mut plugin = Closures::new(vec![u(older)], |_, asked| yes(asked), |unit| panic!("{unit} ran"));
        plugin.root = Some(self.scratch.path(""));
        let (world, store) = (World::new(self.scratch.path("")), Store::open(store).unwrap());
        let mut engine = Engine::new(world, store, Some(&mut plugin), Maker::default()).unwrap();
        let verdict = engine.hold(&[u(older)]).unwrap().remove(0);
        drop(engine);
        self.scratch.write(changed, "1");
        match verdict {
            Verdict::Keep { outputs, .. } | Verdict::Restore { outputs, .. } => Some(text(&outputs).to_owned()),
            Verdict::Run(_) => None,
        }
    }
}

/// The outputs of the records of a unit in the order of the store, the newest first.
fn order(store: &Store, unit: &str) -> Vec<String> {
    let all = store.records(unit).iter().chain(store.older(unit));
    all.map(|record| text(&record.outputs).to_owned()).collect()
}

fn now() -> u64 {
    u64::try_from(SystemTime::now().duration_since(UNIX_EPOCH).unwrap().as_millis()).unwrap() - 60_000
}

/// One run asked `b` and the other one `c`. With both among the last runs of the unit, neither holds: it lacks what the other
/// one asked, whichever of the two files changes and whichever name comes first. A collection that writes both files anew
/// changes nothing of that. One millisecond apart, the later one is the last run, and it alone counts where the unit rests on
/// one. A unit that rests on none is kept by each of the two alone.
#[test]
fn of_two_runs_of_one_millisecond_none_holds_without_what_the_other_asked() {
    let runs = Runs::new();
    for older in [0, 1, 2] {
        for apart in [0, 1] {
            let mut first = [0; 2];
            for number in 0..NAMES {
                let (store, at) = (runs.store(older), now());
                // The other unit has a newer record than these two, so each file loses that one and is written anew.
                let more = |of: u64| Record { took_ms: of, ..runs.of(&format!("v{number}"), "b=1") };
                runs.write(&store, at, &[runs.of("u", "b=1"), more(1)]);
                runs.write(&store, at + apart, &[runs.of("u", "c=1"), more(2)]);
                let of_u = if older == 2 { vec![runs.of("u", "a=1 b=1")] } else { Vec::new() };
                runs.write(&store, at + 5, &[vec![more(3)], of_u.clone()].concat());
                runs.write(&store, at + 6, &[more(4)]);
                for is_collected in [false, true] {
                    if is_collected {
                        let files = names(&store.join("records"));
                        Store::open(&store).unwrap().collect(MONTH, 2).unwrap();
                        let left = names(&store.join("records"));
                        assert_eq!(
                            files.iter().filter(|name| !left.contains(name)).count(),
                            2,
                            "both are written anew"
                        );
                    }
                    let now = Store::open(&store).unwrap();
                    let order = order(&now, "u").split_off(of_u.len());
                    // The collection keeps two runs for each unit, and here the earlier of the two is the third one.
                    let goes = is_collected && older == 2 && apart == 1;
                    assert_eq!(order.len(), if goes { 1 } else { 2 }, "one of the two went alone");
                    first[usize::from(order[0] == "c=1")] += 1;
                    let kept = ["b", "c"].map(|changed| runs.holds(&store, older, changed));
                    let expected = match (older, apart) {
                        (0, _) => [Some("c=1".to_owned()), Some("b=1".to_owned())],
                        // The last run did not ask `b`.
                        (1, 1) => [Some("c=1".to_owned()), None],
                        _ => [None, None],
                    };
                    assert_eq!(kept, expected, "older {older}, {apart} ms apart, collected {is_collected}: {order:?}");
                }
            }
            let is_mixed = first.iter().all(|count| *count > 0);
            assert_eq!(
                is_mixed,
                apart == 0,
                "older {older}, {apart} ms apart: {first:?} have the one and the other first"
            );
        }
    }
}

/// The unit runs once for that, and carries what both asked into its new record. Then it rests.
#[test]
fn after_two_runs_of_one_millisecond_one_more_is_enough() {
    let runs = Runs::new();
    for changed in ["b", "c"] {
        let (records, at) = (runs.scratch.store_dir().join("records"), now());
        fs::remove_dir_all(&records).unwrap();
        fs::create_dir(&records).unwrap();
        ["b=1", "c=1"].iter().for_each(|one| drop(runs.write(&runs.scratch.store_dir(), at, &[runs.of("u", one)])));
        let mut plugin = Closures::new(vec![u(1)], |_, asked| yes(asked), |unit| reads(&runs.scratch, unit, &["a"]));
        assert!(matches!(runs.scratch.drive(&mut plugin)["u"], End::Ran(..)));
        assert_eq!(runs.scratch.drive(&mut plugin)["u"], KEPT);
        runs.scratch.write(changed, "2");
        assert!(
            ran_for(&runs.scratch.drive(&mut plugin)["u"], &file(changed)),
            "{changed} was asked by one of the two"
        );
        assert_eq!(runs.scratch.drive(&mut plugin)["u"], KEPT);
        runs.scratch.write(changed, "1");
    }
}

/// A collection counts as a decision does: of two that are the last of those that stay, none goes alone.
#[test]
fn a_collection_takes_both_of_one_millisecond_or_none() {
    let runs = Runs::new();
    for number in 0..NAMES {
        for (later, stay) in [(0, 2), (1, 0)] {
            let (store, at) = (runs.store(1), now());
            for one in ["b=1", "c=1"] {
                let more = Record { took_ms: number, ..runs.of("v", "b=1") };
                runs.write(&store, at, &[runs.of("u", one), more]);
            }
            (0..later).for_each(|_| drop(runs.write(&store, at + 1, &[runs.of("u", "a=1 b=1")])));
            Store::open(&store).unwrap().collect(MONTH, 1).unwrap();
            assert_eq!(order(&Store::open(&store).unwrap(), "u").len(), stay + later, "{later} later");
        }
    }
}

/// An engine that has the store open takes in what comes in the same order as one that reads all at once, with either file read
/// first. So does one that read a part when a file was written anew.
#[test]
fn an_open_store_has_the_same_order_as_a_new_one() {
    let runs = Runs::new();
    for number in 0..NAMES {
        for begins_with in ["b=1", "c=1"] {
            let (store, at) = (runs.store(1), now());
            let more = |of: u64| Record { took_ms: NAMES * of + number, ..runs.of("v", "b=1") };
            let other = if begins_with == "b=1" { "c=1" } else { "b=1" };
            runs.write(&store, at, &[runs.of("u", begins_with), more(1)]);
            let mut open = Store::open(&store).unwrap();
            runs.write(&store, at, &[runs.of("u", other), more(2)]);
            open.refresh().unwrap();
            let before = order(&Store::open(&store).unwrap(), "u");
            assert_eq!(order(&open, "u"), before);
            runs.write(&store, at + 1, &[more(3)]);
            Store::open(&store).unwrap().collect(MONTH, 1).unwrap();
            assert_eq!(order(&Store::open(&store).unwrap(), "u"), before, "a file written anew took another place");
            open.refresh().unwrap();
            assert_eq!(order(&open, "u"), before);
        }
    }
}

/// An engine that stays open knows the files by their stamps from the store and has decided by one record. Then another engine
/// writes a record of the same millisecond, and a file is another one or none is. The open engine says then what one says that
/// opens all anew: it counts both as the last run, and it looks at a file that changed and does not go by the stamp it knew.
#[test]
fn an_engine_that_stays_open_says_what_a_new_one_says() {
    let runs = Runs::new();
    let all = ["a", "b", "c"];
    // What a store knows of the files as they are now.
    let known = || {
        // A digest is kept only of a file that did not change just now.
        std::thread::sleep(Duration::from_millis(60));
        let run = |unit: &str| reads(&runs.scratch, unit, &all);
        runs.scratch.drive(&mut Closures::new(vec![unit("w")], |_, asked| yes(asked), run));
        let known = runs.scratch.store().stamps().unwrap();
        for path in all {
            assert!(known.files[&runs.scratch.path(path)].content.is_some(), "the store does not know {path}");
        }
        known
    };
    let mut stamps = known();
    let said = |verdict: Verdict| match verdict {
        Verdict::Keep { outputs, .. } | Verdict::Restore { outputs, .. } => Some(text(&outputs).to_owned()),
        Verdict::Run(_) => None,
    };
    for older in [0, 1] {
        for (begins_with, other) in [("b=1", "c=1"), ("c=1", "b=1")] {
            for changed in [None, Some("b"), Some("c")] {
                for number in 0..NAMES / 2 {
                    let (store, at) = (runs.store(older), now());
                    let more = |of: u64| Record { took_ms: NAMES * of + number, ..runs.of("v", "b=1") };
                    runs.write(&store, at, &[runs.of("u", begins_with), more(1)]);
                    Store::open(&store).unwrap().keep_stamps(&stamps).unwrap();
                    let plugin = || {
                        let mut plugin =
                            Closures::new(vec![u(older)], |_, asked| yes(asked), |unit| panic!("{unit} ran"));
                        plugin.root = Some(runs.scratch.path(""));
                        plugin
                    };
                    let world = || World::new(runs.scratch.path(""));
                    let mut open_plugin = plugin();
                    let mut open =
                        Engine::new(world(), Store::open(&store).unwrap(), Some(&mut open_plugin), Maker::default())
                            .unwrap();
                    assert_eq!(said(open.hold(&[u(older)]).unwrap().remove(0)), Some(begins_with.to_owned()));
                    runs.write(&store, at, &[runs.of("u", other), more(2)]);
                    changed.iter().for_each(|path| runs.scratch.write(path, "2"));
                    open.look_again(&["u"]).unwrap();
                    let of_open = said(open.hold(&[u(older)]).unwrap().remove(0));
                    drop(open);
                    let mut new_plugin = plugin();
                    let mut new =
                        Engine::new(world(), Store::open(&store).unwrap(), Some(&mut new_plugin), Maker::default())
                            .unwrap();
                    let of_new = said(new.hold(&[u(older)]).unwrap().remove(0));
                    drop(new);
                    let case = format!("older {older}, began with {begins_with}, {changed:?} changed");
                    assert_eq!(of_open, of_new, "{case}: the open engine and the new one");
                    match (older, changed) {
                        (0, None) => assert!(of_open.is_some(), "{case}"),
                        (0, Some(path)) => {
                            assert_eq!(of_open.as_deref(), Some(if path == "b" { "c=1" } else { "b=1" }), "{case}")
                        }
                        _ => assert_eq!(of_open, None, "{case}: each lacks what the other one asked"),
                    }
                    if let Some(path) = changed {
                        runs.scratch.write(path, "1");
                        let (at, before) = (runs.scratch.path(path), std::mem::replace(&mut stamps, known()));
                        assert_ne!(
                            stamps.files[&at].stamp, before.files[&at].stamp,
                            "the store knows {path} as it was"
                        );
                    }
                }
            }
        }
    }
}

/// The place in a file is a number: the tenth comes after the ninth, and so on, before and after a collection moves both.
#[test]
fn a_place_in_a_file_is_a_number() {
    let runs = Runs::new();
    for place in [1, 8, 9, 10, 11, 98, 99, 100] {
        let (store, at) = (runs.store(1), now());
        let others = (0..place).map(|one| runs.of(&format!("v{one}"), "b=1"));
        let both = ["b=1", "c=1"].map(|one| runs.of("u", one));
        runs.write(&store, at, &others.chain(both).collect::<Vec<_>>());
        runs.write(&store, at + 1, &[runs.of("v0", "c=1")]);
        for is_collected in [false, true] {
            if is_collected {
                assert_eq!(Store::open(&store).unwrap().collect(MONTH, 1).unwrap().records, 0);
            }
            let now = Store::open(&store).unwrap();
            assert_eq!(now.records("v0").len(), if is_collected { 1 } else { 2 });
            assert_eq!(order(&now, "u"), ["c=1", "b=1"], "places {place} and {}, {is_collected}", place + 1);
            assert_eq!(["b", "c"].map(|changed| runs.holds(&store, 1, changed)), [None, None]);
        }
    }
}

/// A damaged file of the same millisecond as the last run that can be read can have a later one, too.
#[test]
fn a_damaged_file_of_the_same_millisecond_can_have_the_last_run() {
    let runs = Runs::new();
    for (apart, holds) in [(0, None), (1, Some("c=1".to_owned()))] {
        let (store, at) = (runs.store(1), now());
        let damaged = runs.write(&store, at, &[runs.of("u", "b=1")]);
        runs.write(&store, at + apart, &[runs.of("u", "c=1")]);
        fs::write(&damaged, &fs::read(&damaged).unwrap()[..40]).unwrap();
        fs::File::options()
            .write(true)
            .open(&damaged)
            .unwrap()
            .set_modified(UNIX_EPOCH + Duration::from_millis(at))
            .unwrap();
        assert_eq!(runs.holds(&store, 1, "a"), holds, "{apart} ms apart");
    }
}

/// All records of a file have one time. So two of one unit go into two files, and the later one is the newer one.
#[test]
fn no_file_that_an_engine_writes_has_two_records_of_one_unit() {
    let scratch = Scratch::new();
    ["b", "c"].iter().for_each(|path| scratch.write(path, "1"));
    let asks = RefCell::new(vec!["b", "c"].into_iter());
    let one = u(1);
    let mut plugin = Closures::new(
        vec![one.clone()],
        |_, asked| yes(asked),
        |unit| {
            let path = asks.borrow_mut().next().unwrap();
            reads(&scratch, unit, &[path])
        },
    );
    let mut engine = scratch.engine(&mut plugin);
    engine.force(vec!["u".to_owned()]);
    for _ in 0..2 {
        engine.hold(std::slice::from_ref(&one)).unwrap();
        engine.start(vec![("u".to_owned(), Why::NoRecord)]).unwrap();
        while engine.event(None).unwrap().is_some() {}
        assert!(scratch.store().records("u").is_empty(), "both wait until the records are written");
    }
    engine.flush().unwrap();
    drop(engine);
    let store = scratch.store();
    let [last, first] = store.records("u") else { panic!("{:?}", store.records("u")) };
    assert_eq!([text(&last.outputs), text(&first.outputs)], ["c=1", "b=1"]);
    assert!(last.at_ms > first.at_ms, "{} and {}", last.at_ms, first.at_ms);
}

/// Two engines have the store open. The first one writes its record, the clock is set back by an hour, and the second one writes.
/// Its run came last, whatever the clock says. The unit rests on its last run, so the store holds with what that one saw alone.
#[test]
fn who_writes_later_has_the_later_time_also_where_the_clock_went_back() {
    let runs = Runs::new();
    let hour_ahead =
        u64::try_from(SystemTime::now().duration_since(UNIX_EPOCH).unwrap().as_millis()).unwrap() + 3_600_000;
    let there = |store: &Path| -> Vec<(String, u64)> {
        let store = Store::open(store).unwrap();
        store.records("u").iter().map(|one| (text(&one.outputs).to_owned(), one.at_ms)).collect()
    };
    let said = |all: &[(&str, u64)]| -> Vec<_> { all.iter().map(|(text, at)| ((*text).to_owned(), *at)).collect() };
    // The first one wrote as an engine that leaves no time behind.
    let store = runs.store(1);
    let mut second = Store::open(&store).unwrap();
    runs.write(&store, hour_ahead, &[runs.of("u", "b=1")]);
    runs.write_by(&mut second, runs.of("u", "c=1"));
    assert_eq!(there(&store), said(&[("c=1", hour_ahead + 1), ("b=1", hour_ahead)]), "the newest first");
    // One that wrote before, and one that knew of an hour more when it did.
    let store = runs.store(2);
    let mut second = Store::open(&store).unwrap();
    runs.write_by(&mut second, runs.of("u", "c=1"));
    runs.write(&store, hour_ahead, &[runs.of("u", "b=1")]);
    runs.write_by(&mut Store::open(&store).unwrap(), runs.of("u", "b=1"));
    runs.write_by(&mut second, runs.of("u", "c=1"));
    let all = [("c=1", hour_ahead + 2), ("b=1", hour_ahead + 1), ("b=1", hour_ahead)];
    assert_eq!(there(&store)[..3], said(&all), "the newest first");
}

/// Each of these writes many records while the others do, as engines at once can, and knows of none of theirs.
#[test]
fn no_two_that_write_at_once_give_one_time() {
    let runs = Runs::new();
    let store = runs.store(1);
    let start = Barrier::new(4);
    thread::scope(|scope| {
        for number in 0..4 {
            let (store, start) = (&store, &start);
            scope.spawn(move || {
                let mut own = Store::open(store).unwrap();
                start.wait();
                for turn in 0..50 {
                    let unit = format!("{number} {turn}");
                    let named = [Question::MayKeep(unit.clone()), Question::Asks(unit.clone())];
                    let named = named.map(|question| own.facts.note(question, Answer::Found("yes".to_owned())));
                    let one = Record {
                        id: String::new(),
                        of: None,
                        unit,
                        maker: Rc::default(),
                        at_ms: 0,
                        standpoint: None,
                        under: 0,
                        took_ms: 0,
                        ended: Ended::Done,
                        complete: Complete::Yes,
                        observed_by: None,
                        outputs: BTreeMap::new(),
                        notes: vec![Notes::from(named)],
                        sees: None,
                        carried: Vec::new(),
                    };
                    own.write(&one.maker.clone(), vec![one]).unwrap();
                }
            });
        }
    });
    let there = Store::open(&store).unwrap();
    let times: BTreeSet<u64> = there.units().map(|unit| there.records(unit)[0].at_ms).collect();
    assert_eq!((there.units().count(), times.len()), (200, 200), "each has a time of its own");
}

/// One that was stopped while it wrote keeps what it had locked. The others wait for it for a short time, and that once. Then
/// they go by the time that it left, and leave theirs for who comes after them.
#[test]
fn one_that_stands_still_while_it_writes_holds_up_nobody() {
    let runs = Runs::new();
    let store = runs.store(1);
    let mut before = Store::open(&store).unwrap();
    runs.write_by(&mut before, runs.of("u", "b=1"));
    let last_time = fs::File::options().write(true).open(store.join("last-time")).unwrap();
    last_time.lock().unwrap();
    let hour_ahead = now() + 3_600_000;
    last_time.write_all_at(&hour_ahead.to_le_bytes(), 0).unwrap();
    let (through, ended) = channel();
    let one = thread::spawn(move || {
        let is_through = ended.recv_timeout(Duration::from_secs(15)).is_ok();
        drop(last_time);
        is_through
    });
    let mut own = Store::open(&store).unwrap();
    for _ in 0..20 {
        runs.write_by(&mut own, runs.of("u", "c=1"));
    }
    let _ = through.send(());
    assert!(one.join().unwrap(), "20 files took more than 15 seconds");
    assert_eq!(own.records("u")[0].at_ms, hour_ahead + 20);
    runs.write_by(&mut before, runs.of("u", "b=1"));
    assert_eq!(before.records("u")[0].at_ms, hour_ahead + 21);
}

/// Who wants to know whether a run wrote something can go by the names and times of what is in the store. So one that writes no
/// record leaves the last time as it is, and makes no file for it. A look needs no right to make one.
#[test]
fn a_run_that_changes_nothing_leaves_the_last_time_alone() {
    assert!(unsafe { libc::geteuid() } != 0, "UNKNOWN: root may write whatever the mode is");
    let scratch = Scratch::new();
    scratch.write("a", "1");
    let mut plugin = Closures::new(vec![u(1)], |_, asked| yes(asked), |unit| reads(&scratch, unit, &["a"]));
    plugin.root = Some(scratch.path(""));
    let store = scratch.store_dir();
    let there = || {
        let file = fs::metadata(store.join("last-time")).ok()?;
        Some((file.ino(), file.mtime(), file.mtime_nsec(), file.ctime(), file.ctime_nsec()))
    };
    assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)));
    let first = there();
    assert!(first.is_some());
    runs_nothing(&scratch, &mut plugin);
    assert_eq!(there(), first);
    scratch.store().write(&Rc::default(), Vec::new()).unwrap();
    assert_eq!(there(), first);
    fs::remove_file(store.join("last-time")).unwrap();
    runs_nothing(&scratch, &mut plugin);
    scratch.store().write(&Rc::default(), Vec::new()).unwrap();
    assert_eq!(there(), None);
    let may_write = |may: bool| {
        let dirs = fs::read_dir(&store).unwrap().map(|entry| entry.unwrap().path()).filter(|path| path.is_dir());
        for dir in dirs.chain([store.clone()]) {
            fs::set_permissions(dir, fs::Permissions::from_mode(if may { 0o755 } else { 0o555 })).unwrap();
        }
    };
    may_write(false);
    let is_this_one = Store::open_for_look(&store).map(|(_, apart)| apart.is_none());
    let said = status(&mut scratch.engine(&mut plugin), &[]);
    may_write(true);
    assert!(is_this_one.unwrap());
    assert!(matches!(said.unwrap()["u"], Now::Holds(_)));
    assert_eq!(there(), None);
    scratch.write("a", "2");
    assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)));
    assert!(there().is_some());
}

/// Puts a record of `u` by another engine into the store: a copy of the newest one with this output, made so many milliseconds
/// after it. Gives the name of the one that was there.
fn another_engine_writes(store: &Path, after_ms: u64, change: impl Fn(&Store, &mut Record)) -> String {
    let now = Store::open(store).unwrap();
    let own = &now.records("u")[0];
    let mut other = Record { of: None, ..Record::clone(own) };
    change(&now, &mut other);
    let (name, bytes) = write_records(&now.facts, &own.maker, own.at_ms + after_ms, &[other]);
    fs::write(store.join("records").join(name), bytes).unwrap();
    own.first().to_owned()
}

/// `u` looked where `v` changed something while both ran, and that shows only after the record of `u` is written. That record may
/// not hold. Another engine wrote one of `u` meanwhile, at the same time or later, and this engine read it: that one stays as
/// it is, and the gap goes to the record of the own run. This is so for a unit that rests on no earlier run too.
#[test]
fn what_a_run_missed_is_said_of_its_own_record() {
    for older in [0, 1] {
        for after_ms in [0, 1] {
            for number in 0..NAMES / 2 {
                let scratch = Scratch::new();
                scratch.write("r/x", "1");
                let places = |changed: &[&str], seen: &[&str]| {
                    let all = |paths: &[&str]| paths.iter().map(|path| (*path).to_owned()).collect();
                    Some(Box::new(Own { changed: all(changed), seen: all(seen), ..Own::default() }))
                };
                let run = |unit: &str| {
                    let own = if unit == "u" { places(&["r/x"], &["r/x"]) } else { places(&["r/x"], &[]) };
                    Ran { own, ..done(unit, Vec::new()) }
                };
                let units = [u(older), unit("v")];
                let mut plugin = Closures::new(units.to_vec(), |_, asked| yes(asked), run);
                plugin.takes = 2;
                plugin.slowest = Some("v".to_owned());
                let mut engine = scratch.engine(&mut plugin);
                engine.hold(&units).unwrap();
                for unit in ["u", "v"] {
                    engine.start(vec![(unit.to_owned(), Why::NoRecord)]).unwrap();
                }
                while engine.event(Some(Instant::now())).unwrap().is_some() {}
                engine.flush().unwrap();
                let own = another_engine_writes(&scratch.store_dir(), after_ms, |_, other| {
                    other.outputs.insert("text".to_owned(), Kept::Text(format!("of the other one, {number}")));
                });
                engine.look_again(&[]).unwrap();
                while engine.event(None).unwrap().is_some() {}
                engine.flush().unwrap();
                drop(engine);
                let store = scratch.store();
                let is_whole = |is_own: bool| {
                    let mut all = store.records("u").iter().filter(|record| (record.first() == own) == is_own);
                    let one = all.next().unwrap();
                    assert!(all.next().is_none());
                    one.complete == Complete::Yes
                };
                let case = format!("older {older}, {after_ms} ms after it");
                assert!(!is_whole(true), "{case}: the record of the own run says nothing of what it missed");
                assert!(is_whole(false), "{case}: the record of the other engine got it");
            }
        }
    }
}

/// Somebody edits what `u` read after it ran, so all is decided once more in the same run, and there `u` stands by the record of
/// its own run. Another engine wrote one meanwhile that may miss something. That one is not taken for the own one: `t`, which
/// has what `u` gave, would start once more for it.
#[test]
fn a_unit_that_is_decided_again_in_its_run_goes_by_its_own_record() {
    for after_ms in [0, 1] {
        for number in 0..NAMES / 2 {
            let scratch = Scratch::new();
            scratch.write("x", "1");
            let mut plugin = Closures::new(vec![unit("w")], |_, asked| yes(asked), |unit| done(unit, Vec::new()));
            scratch.drive(&mut plugin);
            drop(plugin);
            let units = vec![unit("w"), needs("u", &["w"]), needs("t", &["u"]), needs("v", &["t"])];
            let (ran, claims) = (RefCell::new(Vec::new()), Cell::new(0));
            let run = |unit: &str| {
                ran.borrow_mut().push(unit.to_owned());
                match unit {
                    "u" => reads(&scratch, unit, &["x"]),
                    "t" => done(unit, vec![Asked::Alone(Question::Output("u".to_owned(), "text".to_owned()))]),
                    _ => {
                        scratch.write("x", "2");
                        done(unit, Vec::new())
                    }
                }
            };
            let mut plugin = Closures::new(units, |_, asked| yes(asked), run);
            plugin.claim = Some(Box::new(|unit, _| {
                claims.set(claims.get() + usize::from(unit == "w"));
                // `w` is decided again first, since `u` needs it.
                if unit != "w" || claims.get() != 2 {
                    return Claim::Mine;
                }
                another_engine_writes(&scratch.store_dir(), after_ms, |_, other| {
                    other.outputs.insert("text".to_owned(), Kept::Text(format!("of the other one, {number}")));
                    other.complete = Complete::No("it skipped a part".into());
                });
                Claim::Again
            }));
            let mut engine = scratch.engine(&mut plugin);
            engine.look_back();
            let ends = drive(&mut engine, &[], 1).unwrap();
            drop(engine);
            drop(plugin);
            assert!(claims.get() >= 2, "nothing was decided again: {ends:?}");
            assert_eq!(ran.into_inner(), ["u", "t", "v"], "{after_ms} ms after it: {ends:?}");
        }
    }
}

/// `u` runs in an engine and asks this. Then another engine writes a record of `u` whose run did not ask it, in the same
/// millisecond or later, and the first engine reads that, as it does before it decides anything again under a claim. What
/// `then` finds after that goes by the own run of the engine, whichever name comes first.
fn after_a_run_that_asked_less(
    asked: &Asked,
    answer: impl Fn(&Question) -> incremental::message::Given,
    then: impl Fn(&Scratch, &mut Engine, &str),
) {
    let (Asked::Alone(question) | Asked::Got(question, _)) = asked else { unreachable!() };
    for after_ms in [0, 1] {
        for number in 0..NAMES / 2 {
            let scratch = Scratch::new();
            scratch.write("x", "1");
            let run = |name: &str| match name {
                "u" => done(name, vec![asked.clone()]),
                _ => {
                    scratch.write("x", "2");
                    with_path(done(name, Vec::new()), "x", "x")
                }
            };
            let units = [unit("u"), unit("v")];
            let mut plugin = Closures::new(units.to_vec(), |_, asked| answer(asked), run);
            let mut engine = scratch.engine(&mut plugin);
            engine.look_back();
            engine.hold(&units).unwrap();
            engine.start(vec![("u".to_owned(), Why::NoRecord)]).unwrap();
            while engine.event(None).unwrap().is_some() {}
            engine.flush().unwrap();
            another_engine_writes(&scratch.store_dir(), after_ms, |store, other| {
                let is_other = |note: &u32| store.facts.question(*note) != question;
                let lists = other.notes.iter().map(|list| list.iter().copied().filter(is_other).collect());
                other.notes = lists.collect();
                other.outputs.insert("text".to_owned(), Kept::Text(format!("of the other one, {number}")));
            });
            engine.look_again(&[]).unwrap();
            assert_eq!(engine.store().records("u").len() + engine.store().older("u").len(), 2, "it read the other one");
            then(&scratch, &mut engine, &format!("{after_ms} ms after it, {number}"));
        }
    }
}

/// Somebody changes a file after `u` read it and ended, and only the record of its run says that it was read.
#[test]
fn what_changed_since_a_run_is_seen_by_its_own_record() {
    after_a_run_that_asked_less(&Asked::Alone(file("x")), yes, |scratch, engine, case| {
        assert_eq!(engine.saw_another(), None, "{case}: nothing has changed");
        scratch.write("x", "2");
        assert_eq!(engine.saw_another(), Some(scratch.path("x")), "{case}");
    });
}

/// `v` makes the file that `u` read before that. So `u` saw something else than what is there now.
#[test]
fn what_another_unit_made_since_a_run_is_seen_by_its_own_record() {
    after_a_run_that_asked_less(&Asked::Alone(file("x")), yes, |_, engine, case| {
        let others = std::collections::BTreeSet::from(["v"]);
        assert!(engine.sees_another("u", &others).is_none(), "{case}: `v` made nothing yet");
        engine.start(vec![("v".to_owned(), Why::NoRecord)]).unwrap();
        while engine.event(None).unwrap().is_some() {}
        engine.flush().unwrap();
        assert!(engine.sees_another("u", &others).is_some(), "{case}");
    });
}

/// The run of `u` said itself what the plug-in answers to a question of its own, and now the plug-in says something else.
#[test]
fn what_the_plug_in_says_otherwise_since_a_run_is_seen_by_its_own_record() {
    let own = own("kind", "of it");
    for (says, is_another) in [("1", false), ("2", true)] {
        let answer = |asked: &Question| if *asked == own { steady(says) } else { yes(asked) };
        after_a_run_that_asked_less(&got(own.clone(), "1"), answer, |_, engine, case| {
            let otherwise = engine.answered_otherwise(&[(unit("u"), 0)], |_| None, false).unwrap();
            assert_eq!(otherwise.contains_key("u"), is_another, "{case}: it says {says}");
        });
    }
}

/// `u` read `x`, or got an answer of the plug-in that rests on it, and `v` makes `x` anew later in the same run. Another engine
/// wrote a record of `u` meanwhile, at the same time or later, whose run did not ask for `x`, and this engine read it. What the
/// own run stood on shows in its own record alone. So `u` is decided again as it is where nobody else was there. Then it has what
/// the other engine made, where that holds, and else it starts again; and `t`, which has what `u` gave, starts again for that. A
/// run that went by the record of the other one would end with a `t` that does not fit.
#[test]
fn a_unit_that_stood_on_what_changed_is_decided_again_beside_the_record_of_another_engine() {
    let others = [None, Some((0, true)), Some((1, true)), Some((0, false)), Some((1, false))];
    for (is_answer, other) in [false, true].into_iter().flat_map(|is_answer| others.map(|other| (is_answer, other))) {
        for number in 0..NAMES / 4 {
            let scratch = Scratch::new();
            scratch.write("x", "1");
            let units = vec![unit("w"), unit("z")];
            let mut plugin = Closures::new(units, |_, asked| yes(asked), |unit| done(unit, Vec::new()));
            scratch.drive(&mut plugin);
            drop(plugin);
            let (ran, claimed) = (RefCell::new(Vec::new()), RefCell::new(Vec::new()));
            let answer = |_: Option<&str>, asked: &Question| match asked {
                Question::Own(..) => layer(&scratch.read("x"), &[file("x")]),
                _ => yes(asked),
            };
            let run = |unit: &str| {
                ran.borrow_mut().push(format!("{unit} {}", scratch.read("x")));
                match unit {
                    "u" if is_answer => {
                        let mut ran = reads(&scratch, unit, &["x"]);
                        ran.asked = vec![got(own("value", ""), &scratch.read("x"))];
                        ran
                    }
                    "u" => reads(&scratch, unit, &["x"]),
                    "t" => done(unit, vec![Asked::Alone(Question::Output("u".to_owned(), "text".to_owned()))]),
                    // The record of `u` is written before the engine waits for this one.
                    "y" => done(unit, Vec::new()),
                    _ => {
                        scratch.write("x", "2");
                        with_path(done(unit, Vec::new()), "text", "x")
                    }
                }
            };
            let units =
                [("u", "z"), ("t", "u"), ("y", "t"), ("w", "y"), ("v", "w")].map(|(unit, need)| needs(unit, &[need]));
            let units = std::iter::once(unit("z")).chain(units).collect();
            let mut plugin = Closures::new(units, answer, run);
            plugin.claim = Some(Box::new(|unit, _| {
                if !["z", "w"].contains(&unit) || claimed.borrow().contains(&unit.to_owned()) {
                    return Claim::Mine;
                }
                claimed.borrow_mut().push(unit.to_owned());
                // From `z` on this engine knows that another one is at work, and writes each record at once.
                if let ("w", Some((after_ms, is_whole))) = (unit, other) {
                    another_engine_writes(&scratch.store_dir(), after_ms, |_, other| {
                        other.outputs.insert("text".to_owned(), Kept::Text(format!("of the other one, {number}")));
                        // What each record has: that the unit may be kept, and what it asks for.
                        other.notes = other.notes[..1].iter().map(|list| list[..2].iter().copied().collect()).collect();
                        if !is_whole {
                            other.complete = Complete::No("it skipped a part".into());
                        }
                    });
                }
                Claim::Again
            }));
            let ends = scratch.drive(&mut plugin);
            drop(plugin);
            let case = format!("an answer {is_answer}, {other:?}: {ends:?}");
            assert_eq!(claimed.into_inner(), ["z", "w"], "{case}");
            let has_others = other.is_some_and(|(_, is_whole)| is_whole);
            let again: &[&str] = if has_others { &["t 2"] } else { &["u 2", "t 2"] };
            assert_eq!(ran.into_inner(), [&["u 1", "t 1", "y 1", "v 1"], again].concat(), "{case}");
        }
    }
}
