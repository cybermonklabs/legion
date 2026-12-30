//! How a run says which results may be out of date as it ends ([`Plugin::out_of_date`]): a unit read what another one writes, and
//! nobody declared that.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Asked, Complete, Ended, Own, Question, Ran};
use incremental::plugin::OutOfDate;
use incremental::world::World;
use serde_json::json;
use std::cell::{Cell, RefCell};
use std::sync::Mutex;

/// The notes that the engine said, in all tests of this file. The names of the units tell them apart.
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());

/// The lines that say something of results that may be out of date, among them this unit.
fn lines_of(unit: &str) -> Vec<String> {
    let told = TOLD.lock().unwrap();
    let is_of = |line: &&String| line.contains(" out of date ") && line.contains(&format!("{unit} read "));
    told.iter().filter(is_of).cloned().collect()
}

/// A unit of these tests: its name, the files for which it asks, and the one that it writes.
type Does<'a> = (&'a str, &'a [&'a str], Option<&'a str>);

/// One run of these units. Each writes another text each time that it runs, one whose name ends with `same` leaves what is
/// there, and one whose name ends with `fails` fails after it wrote. `declares` says whether each says what it needs. Gives what the plug-in heard, which says of itself that it tells its
/// user, or not, and how often a unit started.
fn heard(
    all: &[Does],
    declares: bool,
    own: impl Fn(&str) -> Option<Box<Own>>,
    tells: bool,
) -> (Vec<Vec<OutOfDate>>, usize) {
    incremental::aside::tell_by(|text| TOLD.lock().unwrap().push(text.to_owned()));
    let (scratch, heard, count) = (Scratch::new(), RefCell::new(Vec::new()), Cell::new(0));
    all.iter().filter_map(|(_, _, writes)| *writes).for_each(|path| scratch.write(path, "before"));
    let of = |name: &str| all.iter().find(|(one, ..)| *one == name).unwrap();
    let run = |name: &str| {
        count.set(count.get() + 1);
        let ended = if name.ends_with("fails") { Ended::Failed } else { Ended::Done };
        let ran = Ran { own: own(name), ended, ..done(name, Vec::new()) };
        let Some(path) = of(name).2 else { return ran };
        if !name.ends_with("same") {
            scratch.write(path, &format!("{name}, start {}", count.get()));
        }
        with_path(ran, "text", path)
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(unit) => value(json!({"asks": of(unit).1.iter().map(|path| file(path)).collect::<Vec<_>>()})),
        _ => yes(asked),
    };
    let writers = |reads: &[&str]| {
        let is_read = |one: &&Does| one.2.is_some_and(|path| reads.contains(&path));
        all.iter().filter(is_read).map(|(name, ..)| *name).collect::<Vec<_>>()
    };
    let to_unit = |(name, reads, _): &Does| if declares { needs(name, &writers(reads)) } else { unit(name) };
    let mut plugin = Closures::new(all.iter().map(to_unit).collect(), answer, run);
    plugin.takes = 4;
    plugin.hears_out_of_date = Some(Box::new(|units: &[OutOfDate]| {
        heard.borrow_mut().push(units.to_vec());
        Ok(tells)
    }));
    let mut engine = scratch.engine(&mut plugin);
    let ends = drive(&mut engine, &[], 4).unwrap();
    assert!(ends.iter().all(|(name, end)| end.is_good() != name.ends_with("fails")), "{ends:?}");
    drop(engine);
    drop(plugin);
    (heard.into_inner(), count.get())
}

/// Two units read what the other one writes, and write something else each time. Both start once more in the run for what the
/// other one wrote, at the same time, and none a third time. So each holds what is no longer there, and the run says which path
/// has to be declared.
#[test]
fn a_unit_that_read_what_another_one_wrote_anew_is_told_with_the_path_and_who_writes_there() {
    for (one, other, tells) in [("reads-told1", "reads-told2", true), ("reads-untold1", "reads-untold2", false)] {
        let all: [Does; 2] = [(one, &["b"], Some("a")), (other, &["a"], Some("b"))];
        let (heard, starts) = heard(&all, false, |_| None, tells);
        assert_eq!(starts, 4);
        let old = |unit: &str, path: &str, by: &str| OutOfDate {
            unit: unit.to_owned(),
            path: path.to_owned(),
            by: by.to_owned(),
            more: 0,
        };
        assert_eq!(heard, [[old(one, "b", other), old(other, "a", one)]]);
        let line = format!(
            "2 results may be out of date until what they read is declared: {one} read b, which {other} changed in the same run; \
             {other} read a, which {one} changed in the same run. Declare such a path as an input of the one that reads it, and \
             it runs after the one that writes it"
        );
        assert_eq!(lines_of(one), if tells { vec![] } else { vec![line] });
    }
}

/// The reader raced: another unit changed at the same time a place at which it looked. What it read of that one's output is there
/// in the end all the same, so its record is not used, and its result is not out of date.
#[test]
fn a_unit_that_raced_and_read_what_is_there_in_the_end_is_not_told() {
    let own = |name: &str| {
        let seen = if name == "reads-right" { vec!["r/x".to_owned()] } else { Vec::new() };
        Some(Box::new(Own { changed: vec!["r/x".to_owned()], seen, ..Own::default() }))
    };
    let all: [Does; 2] = [("reads-right", &["a"], None), ("writes-same", &[], Some("a"))];
    let (heard, _) = heard(&all, false, own, false);
    let raced =
        |line: &String| line.starts_with("reads-right: ") && line.contains("writes-same changed r/x while it ran");
    assert!(TOLD.lock().unwrap().iter().any(raced), "they did not race, so this shows nothing");
    assert!(heard.is_empty() && lines_of("reads-right").is_empty(), "{heard:?}");
}

/// The same where the place at which they raced is one that the unit read: nobody knows whether it read before or after that. One
/// that failed has no result that could be out of date, and the next run starts it in any case.
#[test]
fn a_unit_that_raced_where_it_read_is_told_and_one_that_failed_is_not() {
    for (reads, is_told) in [("reads-and-ends", true), ("reads-and-fails", false)] {
        let own = |name: &str| {
            let seen = if name == reads { vec!["r/x".to_owned()] } else { Vec::new() };
            Some(Box::new(Own { changed: vec!["r/x".to_owned()], seen, ..Own::default() }))
        };
        let all: [Does; 2] = [(reads, &["r/x"], None), ("changes-same", &[], Some("a"))];
        let (heard, starts) = heard(&all, false, own, true);
        let old = OutOfDate { unit: reads.into(), path: "r/x".into(), by: "changes-same".into(), more: 0 };
        assert_eq!(heard, if is_told { vec![vec![old]] } else { vec![] }, "{reads}");
        assert_eq!(starts, 2, "{reads} starts once, so nothing else takes the race back");
    }
}

/// The reader says what it needs, so it runs after the one that writes, and once.
#[test]
fn a_unit_that_declares_what_it_reads_is_not_told() {
    let all: [Does; 2] = [("reads-declared", &["b"], Some("a")), ("other", &[], Some("b"))];
    let (heard, starts) = heard(&all, true, |_| None, false);
    assert_eq!(starts, 2);
    assert!(heard.is_empty() && lines_of("reads-declared").is_empty(), "{heard:?}");
}

/// Six units of which each reads what all others write. The line names three of them, with one path each, and gives the number of
/// all. The plug-in gets each of them.
#[test]
fn the_line_names_the_first_three_and_the_plug_in_gets_all() {
    const FILES: [&str; 6] = ["1", "2", "3", "4", "5", "6"];
    let names = FILES.map(|no| format!("reads-many{no}"));
    let others = FILES.map(|no| FILES.iter().copied().filter(|one| *one != no).collect::<Vec<_>>());
    let all: Vec<Does> = (0..6).map(|no| (names[no].as_str(), &others[no][..], Some(FILES[no]))).collect();
    let (heard, starts) = heard(&all, false, |_| None, false);
    let [units] = &heard[..] else { panic!("{starts} starts: {heard:?}") };
    assert!(units.len() == 6 && units.iter().all(|one| one.more == 4), "{units:?}");
    let [line] = &lines_of(&units[0].unit)[..] else { panic!("{units:?}") };
    assert!(line.starts_with("6 results may be out of date "), "{line}");
    let is_named =
        |one: &OutOfDate| line.contains(&format!("{} read {}, which {} changed", one.unit, one.path, one.by));
    assert_eq!(units.iter().map(is_named).collect::<Vec<_>>(), [true, true, true, false, false, false]);
    assert!(line.contains(", and 4 more such paths; and 3 more. "), "{line}");
}

/// What the unit read is another one now because the unit wrote there itself. Nothing that it could declare changes that.
#[test]
fn a_unit_that_wrote_itself_where_it_read_is_not_told() {
    let all: [Does; 2] = [("reads-its-own", &["a", "b"], Some("a")), ("reads-theirs", &["a"], Some("b"))];
    let (heard, _) = heard(&all, false, |_| None, false);
    let [units] = &heard[..] else { panic!("nobody was told, so this shows nothing: {heard:?}") };
    let own = units.iter().find(|one| one.unit == "reads-its-own").expect("it read b, which the other one writes");
    assert_eq!((own.path.as_str(), own.by.as_str(), own.more), ("b", "reads-theirs", 0));
}

/// A unit rests on what its last runs asked too ([`Unit::carry_runs`]). Its result is out of date only by what this run read.
///
/// [`Unit::carry_runs`]: incremental::message::Unit::carry_runs
#[test]
fn a_unit_is_not_told_for_what_only_an_earlier_run_of_it_read() {
    let (scratch, heard, count) = (Scratch::new(), RefCell::new(Vec::new()), Cell::new(0));
    ["a", "b", "c"].iter().for_each(|path| scratch.write(path, "before"));
    let first = Cell::new(true);
    let told = |first_run: bool| {
        first.set(first_run);
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(unit) if unit == "carries" && first.get() => value(json!({"asks": [file("a"), file("b")]})),
            Question::Asks(unit) if unit == "carries" => value(json!({"asks": [file("b")]})),
            Question::Asks(_) => value(json!({"asks": [file("c")]})),
            _ => yes(asked),
        };
        // In the first run nobody writes what the other one reads.
        let run = |name: &str| {
            count.set(count.get() + 1);
            let path = if name == "carries" { "c" } else { "a" };
            if !first.get() {
                scratch.write(path, &format!("{name}, start {}", count.get()));
            }
            with_path(done(name, Vec::new()), "text", path)
        };
        let carries = serde_json::from_value(json!({"unit": "carries", "older": 2})).unwrap();
        let mut plugin = Closures::new(vec![carries, unit("writes")], answer, run);
        plugin.takes = 4;
        plugin.hears_out_of_date = Some(Box::new(|units: &[OutOfDate]| {
            heard.borrow_mut().extend(units.iter().map(|one| (one.unit.clone(), one.path.clone(), one.more)));
            Ok(true)
        }));
        let mut engine = scratch.engine(&mut plugin);
        let ends = drive(&mut engine, &[], 4).unwrap();
        assert!(ends.values().all(End::is_good), "{ends:?}");
    };
    told(true);
    assert!(heard.borrow().is_empty(), "{heard:?}");
    // An edit has both start at the same time.
    scratch.write("b", "edited");
    scratch.write("c", "edited");
    told(false);
    assert_eq!(*heard.borrow(), [("writes".to_owned(), "c".to_owned(), 0)]);
}

/// Two units read what the other one writes, and say so only once they ended: then the engine looks at that itself, and the other
/// one can have written before. So it finds what is there in the end, and cannot say whether the unit read that or what was there
/// before. The next run starts both, and each is told.
#[test]
fn a_unit_of_which_nobody_knows_which_of_the_two_it_read_is_told() {
    let (scratch, heard, count) = (Scratch::new(), RefCell::new(Vec::new()), Cell::new(0));
    ["a", "b"].iter().for_each(|path| scratch.write(path, "before"));
    let run = |name: &str| {
        count.set(count.get() + 1);
        let (reads, writes) = if name == "one" { ("b", "a") } else { ("a", "b") };
        scratch.write(writes, &format!("{name}, start {}", count.get()));
        with_path(done(name, vec![Asked::Alone(file(reads))]), "text", writes)
    };
    let mut plugin = Closures::new(vec![unit("one"), unit("two")], |_, asked| yes(asked), run);
    plugin.takes = 4;
    plugin.hears_out_of_date = Some(Box::new(|units: &[OutOfDate]| {
        heard.borrow_mut().extend(units.iter().cloned());
        Ok(true)
    }));
    let mut engine = scratch.engine(&mut plugin);
    drive(&mut engine, &[], 4).unwrap();
    let starts: Vec<&String> = engine.later().iter().filter(|(_, one)| one.starts).map(|(unit, _)| unit).collect();
    assert_eq!(starts, ["one", "two"], "{} starts", count.get());
    drop(engine);
    // The records say what is there, so this shows nothing else.
    for (unit, reads) in [("one", "b"), ("two", "a")] {
        let store = scratch.store();
        let record = &store.records(unit)[0];
        let is_unknown = matches!(&record.complete, Complete::No(missing) if kind_of(&*missing.gap) == "changed");
        assert!(is_unknown, "{unit}: {:?}", record.complete);
        let noted = record.notes.iter().flat_map(|list| list.iter()).map(|note| store.facts.notes.get(*note));
        let answers: Vec<_> = noted.filter(|note| *store.facts.questions.get(note.question) == file(reads)).collect();
        assert_eq!(Some(&answers[0].answer), World::new(scratch.path("")).answer(&file(reads)).as_ref(), "{unit}");
    }
    let told = |unit: &str, path: &str, by: &str| OutOfDate {
        unit: unit.to_owned(),
        path: path.to_owned(),
        by: by.to_owned(),
        more: 0,
    };
    assert_eq!(*heard.borrow(), [told("one", "b", "two"), told("two", "a", "one")]);
}
