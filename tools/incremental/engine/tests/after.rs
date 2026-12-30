//! Units that come after others without needing them (`after`): such a unit is decided once the other one is settled,
//! after whatever end and what that end removed, but a failure of the other keeps nothing from it, a status does not say
//! that it waits, an order that would close a circle is dropped with a note, and no record holds the order.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, drive, status};
use incremental::message::{Answer, Asked, Ended, Question, Ran, Unit};
use serde_json::json;
use sha2::{Digest, Sha256};
use std::cell::RefCell;
use std::fs;
use std::sync::Mutex;

/// What the engine said beside its answers, in this test program.
static SAID: Mutex<Vec<String>> = Mutex::new(Vec::new());

fn said(text: &str) {
    SAID.lock().unwrap().push(text.to_owned());
}

fn after(name: &str, others: &[&str]) -> Unit {
    Unit { after: others.iter().map(|other| (*other).to_owned()).collect(), ..unit(name) }
}

/// Whether the engine told the plug-in that `unit` ended without a run since the list was emptied: it was given out kept.
fn given_out(plugin: &Closures, unit: &str) -> bool {
    plugin.without_run.borrow().iter().any(|(_, one)| one.unit == unit)
}

/// `maker` makes `maker@k` for each word in `keys`. Its list removes `seen/maker@k` of each word that is gone, as a host
/// removes the outputs of a unit that it no longer makes: no record says that `maker` writes there. `reader` reads
/// `seen/maker@b`, and needs nothing. A unit in `fails` fails.
fn removals<'a>(
    scratch: &'a Scratch,
    needed_alone: bool,
    reader: Unit,
    fails: &'a RefCell<Vec<String>>,
) -> Closures<'a> {
    let units = vec![Unit { makes: true, needed_alone, ..unit("maker") }, reader];
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(Some(_)) => {
            let keys = scratch.read("keys");
            for key in ["a", "b"].into_iter().filter(|key| !keys.split(' ').any(|one| one == *key)) {
                let _ = fs::remove_file(scratch.path(&format!("seen/maker@{key}")));
            }
            value(json!(keys.split(' ').map(|key| unit(&format!("maker@{key}"))).collect::<Vec<_>>()))
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        let ran = match name {
            "maker" => done(name, vec![Asked::Alone(file("keys"))]),
            "reader" => {
                let seen = fs::read_to_string(scratch.path("seen/maker@b")).unwrap_or_default();
                scratch.write("out/reader", &seen);
                with_path(done(name, vec![Asked::Alone(file("seen/maker@b"))]), "text", "out/reader")
            }
            made => done(made, Vec::new()),
        };
        if fails.borrow().iter().any(|one| one == name) { Ran { ended: Ended::Failed, ..ran } } else { ran }
    };
    Closures::new(units, answer, run)
}

fn removals_project() -> Scratch {
    let scratch = Scratch::new();
    scratch.write("keys", "a b");
    scratch.write("seen/maker@a", "a");
    scratch.write("seen/maker@b", "b");
    scratch
}

/// The order itself, and the test that fails where the engine leaves it out: once `b` is gone from `keys`, `reader` is
/// decided after the list of `maker` removed `seen/maker@b`, so it runs and is never given out kept on a file that the run
/// takes away. The run of `maker` ends only once the engine has nothing else to do, and the plug-in takes more than one
/// request: without the order, `reader` is decided while `maker` runs.
#[test]
fn a_unit_is_decided_after_what_it_comes_after_has_ended_and_removed() {
    for needed_alone in [true, false] {
        let (scratch, fails) = (removals_project(), RefCell::default());
        let mut plugin = removals(&scratch, needed_alone, after("reader", &["maker"]), &fails);
        runs_then_keeps(&scratch, &mut plugin);
        scratch.write("keys", "a");
        plugin.without_run.borrow_mut().clear();
        (plugin.takes, plugin.slowest) = (4, Some("maker".to_owned()));
        let ends = scratch.drive(&mut plugin);
        assert!(ran_for(&ends["reader"], &file("seen/maker@b")), "{needed_alone}: {ends:?}");
        assert!(!given_out(&plugin, "reader"), "{needed_alone}: reader was kept first: {ends:?}");
        assert_eq!(scratch.read("out/reader"), "", "{needed_alone}");
    }
}

/// `first` writes `seen/first`, which is none of its outputs, and then ends or fails; or it can not run, as `plan`, which
/// it needs, fails. `reader` reads `seen/first` and comes after `first`.
fn writes_then_ends<'a>(scratch: &'a Scratch, reader: Unit, fails: &'a RefCell<Vec<String>>) -> Closures<'a> {
    let units = vec![unit("plan"), needs("first", &["plan"]), reader];
    let run = |name: &str| {
        let ran = match name {
            "plan" => done(name, vec![Asked::Alone(file("in/plan"))]),
            "first" => {
                scratch.write("seen/first", &scratch.read("in/first"));
                done(name, vec![Asked::Alone(file("in/first"))])
            }
            _ => {
                let seen = fs::read_to_string(scratch.path("seen/first")).unwrap_or_default();
                scratch.write("out/reader", &seen);
                with_path(done(name, vec![Asked::Alone(file("seen/first"))]), "text", "out/reader")
            }
        };
        if fails.borrow().iter().any(|one| one == name) { Ran { ended: Ended::Failed, ..ran } } else { ran }
    };
    Closures::new(units, |_: Option<&str>, asked: &Question| yes(asked), run)
}

fn writes_project() -> Scratch {
    let scratch = Scratch::new();
    scratch.write("in/plan", "1");
    scratch.write("in/first", "1");
    scratch
}

/// Whatever the end of the other one is, the unit is decided after it, and that end does not block it: after a run, after
/// a failure, after one that can not run, and after a maker that fails and so lists nothing. With `needs` in place of
/// `after` the unit could not run after the three last ones. The run of the other one ends only once the engine has nothing
/// else to do, and the plug-in takes more than one request, so only the order keeps the unit from being decided before it.
#[test]
fn a_unit_is_decided_after_any_end_of_what_it_comes_after_and_no_failure_blocks_it() {
    let (scratch, fails) = (writes_project(), RefCell::new(Vec::new()));
    let mut plugin = writes_then_ends(&scratch, after("reader", &["first"]), &fails);
    runs_then_keeps(&scratch, &mut plugin);
    (plugin.takes, plugin.slowest) = (4, Some("first".to_owned()));
    for (text, failing) in [("2", None), ("3", Some("first"))] {
        scratch.write("in/first", text);
        *fails.borrow_mut() = failing.into_iter().map(str::to_owned).collect();
        plugin.without_run.borrow_mut().clear();
        let ends = scratch.drive(&mut plugin);
        assert_eq!(matches!(ends["first"], End::Failed(..)), failing.is_some(), "{ends:?}");
        assert!(ran_for(&ends["reader"], &file("seen/first")), "{failing:?}: {ends:?}");
        assert!(!given_out(&plugin, "reader") && scratch.read("out/reader") == text, "{failing:?}: {ends:?}");
    }
    // `plan` fails, so `first` can not run; `reader` stands on its own record.
    fails.borrow_mut().clear();
    assert!(scratch.drive(&mut plugin).values().all(|end| end.is_good()));
    scratch.write("in/plan", "2");
    *fails.borrow_mut() = vec!["plan".to_owned()];
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["first"], End::CannotRun(_)), "{ends:?}");
    assert_eq!(ends["reader"], KEPT, "{ends:?}");
    // A maker that fails lists nothing, removes nothing, and holds back nothing.
    for needed_alone in [true, false] {
        let (scratch, fails) = (removals_project(), RefCell::default());
        let mut plugin = removals(&scratch, needed_alone, after("reader", &["maker"]), &fails);
        runs_then_keeps(&scratch, &mut plugin);
        (plugin.takes, plugin.slowest) = (4, Some("maker".to_owned()));
        scratch.write("keys", "a");
        *fails.borrow_mut() = vec!["maker".to_owned()];
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["maker"], End::Failed(..)), "{needed_alone}: {ends:?}");
        assert_eq!(ends["reader"], KEPT, "{needed_alone}: {ends:?}");
        assert_eq!(scratch.read("seen/maker@b"), "b", "{needed_alone}");
    }
}

/// A status decides each unit from what lies there now: it does not say that a unit waits for what it comes after, where
/// it would say so of a need.
#[test]
fn a_status_does_not_say_that_a_unit_waits_for_what_it_comes_after() {
    for (reader, waits) in [(after("reader", &["first"]), false), (needs("reader", &["first"]), true)] {
        let (scratch, fails) = (writes_project(), RefCell::new(Vec::new()));
        let mut plugin = writes_then_ends(&scratch, reader, &fails);
        runs_then_keeps(&scratch, &mut plugin);
        scratch.write("in/first", "2");
        let now = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
        assert!(matches!(now["first"], Now::Runs(_)), "{now:?}");
        let is_waiting = matches!(&now["reader"], Now::Waits(on) if on == "first");
        assert_eq!(is_waiting, waits, "{now:?}");
        assert!(waits || matches!(now["reader"], Now::Holds(_)), "{now:?}");
    }
}

/// Orders alone, or with needs, that would close a circle: none is refused, the order that closes it is dropped, and a
/// note says which, once. A circle of needs alone is refused as before.
#[test]
fn an_order_that_would_close_a_circle_is_dropped_with_a_note_and_refuses_nothing() {
    incremental::aside::tell_by(said);
    let two = vec![after("two-a", &["two-b"]), after("two-b", &["two-a"])];
    let three = vec![after("three-a", &["three-c"]), after("three-b", &["three-a"]), after("three-c", &["three-b"])];
    let with_needs = vec![needs("mixed-x", &["mixed-y"]), after("mixed-y", &["mixed-x"])];
    let alone = vec![after("alone", &["alone"])];
    for (units, dropped) in [
        (two, "two-b is decided without waiting for two-a"),
        (three, "three-c is decided without waiting for three-b"),
        (with_needs, "mixed-y is decided without waiting for mixed-x"),
        (alone, "alone is decided without waiting for alone"),
    ] {
        let scratch = Scratch::new();
        let count = units.len();
        let mut plugin =
            Closures::new(units, |_: Option<&str>, asked: &Question| yes(asked), |name| done(name, vec![]));
        let ends = scratch.drive(&mut plugin);
        assert!(ends.len() == count && ends.values().all(End::is_good), "{dropped}: {ends:?}");
        let notes: Vec<String> = SAID.lock().unwrap().clone();
        assert_eq!(notes.iter().filter(|note| note.starts_with(dropped)).count(), 1, "{dropped}: {notes:?}");
    }
    let scratch = Scratch::new();
    let units = vec![needs("needs-p", &["needs-q"]), needs("needs-q", &["needs-p"])];
    let mut plugin = Closures::new(units, |_: Option<&str>, asked: &Question| yes(asked), |name| done(name, vec![]));
    let refused = drive(&mut scratch.engine(&mut plugin), &[], 4).unwrap_err();
    assert!(refused.to_string().contains("some units need each other"), "{refused}");
}

/// The order is no part of what a unit read: a record from before the order was said serves on, and the other way.
#[test]
fn a_record_serves_whether_the_unit_comes_after_another_or_not() {
    let (scratch, fails) = (writes_project(), RefCell::new(Vec::new()));
    runs_then_keeps(&scratch, &mut writes_then_ends(&scratch, after("reader", &["first"]), &fails));
    for reader in [unit("reader"), after("reader", &["first"])] {
        let ends = scratch.drive(&mut writes_then_ends(&scratch, reader, &fails));
        assert!(ends.len() == 3 && ends.values().all(|end| *end == KEPT), "{ends:?}");
    }
}

/// `first` needs `reader`, and writes its output `seen/first` from `in/first`; `reader` reads `seen/first`. An order of
/// `reader` after `first` closes a circle and is dropped, but `reader` still reads from `first`: where `first` writes another
/// `seen/first` after `reader` was decided, `reader` is decided again in that run, as it is without the order.
#[test]
fn a_unit_whose_order_is_dropped_is_decided_again_where_the_other_wrote_what_it_reads() {
    for reader in [unit("reader"), after("reader", &["first"])] {
        let scratch = Scratch::new();
        scratch.write("in/first", "1");
        let units = vec![needs("first", &["reader"]), reader.clone()];
        let run = |name: &str| match name {
            "first" => {
                scratch.write("seen/first", &scratch.read("in/first"));
                with_path(done(name, vec![Asked::Alone(file("in/first"))]), "text", "seen/first")
            }
            _ => {
                let seen = fs::read_to_string(scratch.path("seen/first")).unwrap_or_default();
                scratch.write("out/reader", &seen);
                with_path(done(name, vec![Asked::Alone(file("seen/first"))]), "text", "out/reader")
            }
        };
        let mut plugin = Closures::new(units, |_: Option<&str>, asked: &Question| yes(asked), run);
        let settled = (0..4).map(|_| scratch.drive(&mut plugin)).last().unwrap();
        assert!(settled.values().all(|end| *end == KEPT), "{:?}: {settled:?}", reader.after);
        assert_eq!(scratch.read("out/reader"), "1", "{:?}", reader.after);
        scratch.write("in/first", "2");
        let ends = scratch.drive(&mut plugin);
        assert_eq!(scratch.read("seen/first"), "2", "{:?}: {ends:?}", reader.after);
        assert_eq!(scratch.read("out/reader"), "2", "{:?}: reader kept what it read before: {ends:?}", reader.after);
    }
}

/// `maker` needs `reader`, and lists `maker@k` for each word in `keys`; `maker@k` writes its output `seen/maker@k` from
/// `in/k`, and the list removes `seen/maker@k` of each word that is gone. `reader` reads `seen/maker@b`, and may come after
/// `maker`: an order that closes a circle with the need, so it is dropped. While `listed` holds words, each list takes the
/// last of them in place of `keys`.
fn made_and_read<'a>(scratch: &'a Scratch, reader: Unit, listed: &'a RefCell<Vec<&'static str>>) -> Closures<'a> {
    made_and_seen(scratch, reader, listed, false)
}

/// As [`made_and_read`], where `reader` lists `seen` with `names`, and reads nothing in it.
fn made_and_seen<'a>(
    scratch: &'a Scratch,
    reader: Unit,
    listed: &'a RefCell<Vec<&'static str>>,
    names: bool,
) -> Closures<'a> {
    let units = vec![Unit { makes: true, ..needs("maker", &["reader"]) }, reader];
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(Some(_)) => {
            let keys = listed.borrow_mut().pop().map_or_else(|| scratch.read("keys"), str::to_owned);
            eprintln!("DIAG plugin lists {keys:?}");
            for key in ["a", "b"].into_iter().filter(|key| !keys.split(' ').any(|one| one == *key)) {
                let _ = fs::remove_file(scratch.path(&format!("seen/maker@{key}")));
            }
            value(json!(keys.split(' ').map(|key| unit(&format!("maker@{key}"))).collect::<Vec<_>>()))
        }
        _ => yes(asked),
    };
    let run = move |name: &str| match name {
        "maker" => done(name, vec![Asked::Alone(file("keys"))]),
        "reader" if names => {
            let entries = fs::read_dir(scratch.path("seen")).into_iter().flatten().flatten();
            let mut seen: Vec<String> = entries.map(|entry| entry.file_name().to_string_lossy().into_owned()).collect();
            seen.sort();
            scratch.write("out/reader", &seen.join(" "));
            with_path(done(name, vec![Asked::Alone(Question::Dir("seen".to_owned()))]), "text", "out/reader")
        }
        "reader" => {
            // It says what it found, so its record can always be compared with what is there.
            let seen = fs::read_to_string(scratch.path("seen/maker@b")).ok();
            scratch.write("out/reader", seen.as_deref().unwrap_or_default());
            let found =
                seen.map_or(Answer::Absent, |text| Answer::Found(format!("{:x}", Sha256::digest(text.as_bytes()))));
            with_path(done(name, vec![Asked::Got(file("seen/maker@b"), found)]), "text", "out/reader")
        }
        made => {
            // The first line alone: another second line makes it run, and write the same.
            let (from, to) = (format!("in/{}", made.trim_start_matches("maker@")), format!("seen/{made}"));
            scratch.write(&to, scratch.read(&from).lines().next().unwrap_or_default());
            with_path(done(made, vec![Asked::Alone(file(&from))]), "text", &to)
        }
    };
    Closures::new(units, answer, run)
}

/// What `reader` read is removed by the list of `maker`, which runs after it in the same run, or `maker@b` writes it anew:
/// `reader` is decided again in that run, or the run says that the next run starts it. It is never kept on what it read
/// before, whether the order of `reader` after `maker` is said and dropped or not said. Where `maker@b` runs and writes the
/// same again, `reader` stays kept and does not run.
#[test]
fn a_unit_that_read_what_a_maker_removes_or_makes_anew_later_in_the_run_is_not_kept_on_it() {
    let mut wrong = Vec::new();
    let scenes =
        [("b is gone", ("keys", "a")), ("b is made anew", ("in/b", "b2")), ("b is made the same", ("in/b", "b\n2"))];
    for (scene, edit) in scenes {
        for reader in [unit("reader"), after("reader", &["maker"])] {
            let scratch = Scratch::new();
            for (path, text) in [("keys", "a b"), ("in/a", "a"), ("in/b", "b")] {
                scratch.write(path, text);
            }
            let listed = RefCell::new(Vec::new());
            let mut plugin = made_and_read(&scratch, reader.clone(), &listed);
            let settled = (0..4).map(|_| scratch.drive(&mut plugin)).last().unwrap();
            assert!(settled.values().all(|end| *end == KEPT), "{scene}, {:?}: {settled:?}", reader.after);
            assert_eq!(scratch.read("out/reader"), "b", "{scene}, {:?}", reader.after);
            scratch.write(edit.0, edit.1);
            plugin.started.borrow_mut().clear();
            let (ends, later) = drive_and_later(&scratch, &mut plugin);
            let now = fs::read_to_string(scratch.path("seen/maker@b")).unwrap_or_default();
            let read = scratch.read("out/reader");
            let what = format!("{scene}, after {:?}: reader holds {read:?}, there is {now:?}: {ends:?}", reader.after);
            if read != now && !later.contains_key("reader") {
                wrong.push(format!("kept on what it read before: {what}"));
            }
            let started = plugin.started.borrow().iter().flatten().filter(|one| one.unit == "reader").count();
            if scene == "b is made the same" && (ends["reader"] != KEPT || started > 0 || !later.is_empty()) {
                wrong.push(format!("needless: started {started}, later {later:?}: {what}"));
            }
            if scene == "b is made the same" && !matches!(ends.get("maker@b"), Some(End::Ran(..))) {
                wrong.push(format!("shows nothing, maker@b did not run: {what}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// The list of `maker` changes more than once in a run: `b` is made anew and then gone, or gone, back and gone again. Each
/// time `reader` is decided again after it, or the run says that the next run starts it: it is never kept on a state between.
/// Where the run names `reader` for the next run, and `reader` then finds all as it read it, the next run keeps it; and the
/// run after that keeps all.
#[test]
fn a_unit_that_read_what_a_maker_lists_and_then_removes_in_the_same_run_is_not_kept_on_it() {
    let mut wrong = Vec::new();
    // `in/b`, and the words of each list of `maker` in the run, the first first; after them `keys`, which says `a`.
    let scenes: [(&str, &str, &[&'static str]); 2] = [
        ("b is made anew and then gone", "b2", &["a b", "a"]),
        ("b is gone, back and gone again", "b", &["a", "a b", "a"]),
    ];
    for (scene, b, lists) in scenes {
        for reader in [unit("reader"), after("reader", &["maker"])] {
            let scratch = Scratch::new();
            for (path, text) in [("keys", "a b"), ("in/a", "a"), ("in/b", "b")] {
                scratch.write(path, text);
            }
            let listed = RefCell::new(Vec::new());
            let mut plugin = made_and_read(&scratch, reader.clone(), &listed);
            let settled = (0..4).map(|_| scratch.drive(&mut plugin)).last().unwrap();
            assert!(settled.values().all(|end| *end == KEPT), "{scene}, {:?}: {settled:?}", reader.after);
            // `maker` reads `keys`, so it runs, and lists as `lists` says.
            scratch.write("keys", "a");
            scratch.write("in/b", b);
            *listed.borrow_mut() = lists.iter().rev().copied().collect();
            let result = {
                let mut engine = scratch.engine(&mut plugin);
                drive(&mut engine, &[], 4).map(|ends| {
                    let starts = engine.later().iter().filter(|(_, later)| later.starts);
                    (ends, starts.map(|(unit, _)| unit.clone()).collect::<Vec<String>>())
                })
            };
            let what = format!("{scene}, after {:?}", reader.after);
            eprintln!("DIAG ==== {what}");
            let (ends, later) = match result {
                Ok(both) => both,
                Err(error) => {
                    wrong.push(format!("the run ended with an error: {what}: {error:?}"));
                    continue;
                }
            };
            // The control that the scene is what it says: each list was asked for.
            let left = listed.borrow().len();
            if left > 0 {
                wrong.push(format!("{left} of the lists were not asked for: {what}: {ends:?}"));
            }
            let now = fs::read_to_string(scratch.path("seen/maker@b")).unwrap_or_default();
            let read = scratch.read("out/reader");
            if read != now && !later.iter().any(|unit| unit == "reader") {
                wrong.push(format!(
                    "kept on a state between: {what}: reader holds {read:?}, there is {now:?}: {ends:?}"
                ));
            }
            let is_named = later.iter().any(|unit| unit == "reader");
            plugin.started.borrow_mut().clear();
            let next = scratch.drive(&mut plugin);
            let started = plugin.started.borrow().iter().flatten().filter(|one| one.unit == "reader").count();
            if is_named && read == now && (next["reader"] != KEPT || started > 0) {
                wrong
                    .push(format!("named, found all as it read it, and not kept: {what}: started {started}: {next:?}"));
            }
            let rest = scratch.drive(&mut plugin);
            if !rest.values().all(|end| *end == KEPT) {
                wrong.push(format!("not at rest after the next run: {what}: {rest:?}"));
            }
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}

/// `reader` lists `seen`, where each unit that `maker` lists writes, and later in the run `maker` lists `b` no more, so that
/// name goes: names that came or went in a directory start no unit a second time in a run. The next run starts `reader`
/// where it listed other names, and the run after that keeps all.
#[test]
fn a_unit_that_listed_where_a_maker_takes_a_unit_away_later_in_the_run_starts_in_the_next_run() {
    let mut wrong = Vec::new();
    for reader in [unit("reader"), after("reader", &["maker"])] {
        let scratch = Scratch::new();
        for (path, text) in [("keys", "a b"), ("in/a", "a"), ("in/b", "b")] {
            scratch.write(path, text);
        }
        let listed = RefCell::new(Vec::new());
        let mut plugin = made_and_seen(&scratch, reader.clone(), &listed, true);
        let settled = (0..4).map(|_| scratch.drive(&mut plugin)).last().unwrap();
        assert!(settled.values().all(|end| *end == KEPT), "{:?}: {settled:?}", reader.after);
        // `maker` reads `keys`, so it runs, and lists `a b` and then `a`.
        scratch.write("keys", "a");
        *listed.borrow_mut() = vec!["a", "a b"];
        plugin.started.borrow_mut().clear();
        let ends = scratch.drive(&mut plugin);
        let what = format!("after {:?}", reader.after);
        let starts =
            |plugin: &Closures| plugin.started.borrow().iter().flatten().filter(|one| one.unit == "reader").count();
        if starts(&plugin) > 1 {
            wrong.push(format!("started {} times in one run: {what}: {ends:?}", starts(&plugin)));
        }
        if !listed.borrow().is_empty() {
            wrong.push(format!("not each list was asked for: {what}: {ends:?}"));
        }
        let read = scratch.read("out/reader");
        let next = scratch.drive(&mut plugin);
        if read != "maker@a" && next["reader"] == KEPT {
            wrong.push(format!("kept on the names {read:?} in the next run: {what}: {next:?}"));
        }
        let rest = scratch.drive(&mut plugin);
        if !rest.values().all(|end| *end == KEPT) {
            wrong.push(format!("not at rest after the next run: {what}: {rest:?}"));
        }
    }
    assert!(wrong.is_empty(), "{}", wrong.join("\n"));
}
