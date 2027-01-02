//! What a unit sees in part is in no question of its record. Each test here does the same to a file that a unit knows before it
//! runs, once as a question that it asks and once as one that it sees in part, and the engine has to do the same for both.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, status};
use incremental::message::{Answer, Given, Question, Seen, Unit};
use incremental::world::World;
use serde_json::json;
use std::cell::{Cell, RefCell};
use std::fs;
use std::thread::sleep;
use std::time::Duration;

fn later() {
    sleep(Duration::from_millis(70));
}

/// How a unit knows a question before it runs.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Way {
    Asks,
    SeesInPart,
}

const BOTH: [Way; 2] = [Way::Asks, Way::SeesInPart];

impl Way {
    /// The unit, where it sees the question in part, or as it is.
    fn unit(self, question: &Question, unit: Unit) -> Unit {
        let sees = (self == Self::SeesInPart).then(|| vec![Seen::Asked(question.clone())]);
        Unit { sees, ..unit }
    }

    /// What a plug-in says of this unit that it asks.
    fn asks(self, question: &Question) -> Given {
        let asks: &[&Question] = if self == Self::Asks { &[question] } else { &[] };
        value(json!({"asks": asks, "complete": "no"}))
    }
}

/// Each directory on the way to the file that the unit knows gets an entry, or the file gets one more name elsewhere, while the
/// unit runs. Neither is a change of what it knew, and the next run keeps it. An entry in one directory alone is no doubt anyhow:
/// only where the one above has a new time too can a directory have been another one for a while.
#[test]
fn what_is_no_change_of_a_file_that_a_unit_knows_costs_no_run() {
    for way in BOTH {
        for what in ["entries on the way", "one more name of it"] {
            let scratch = Scratch::new();
            let known = file("dir/known");
            scratch.write("dir/known", "1");
            scratch.write("far/file", "1");
            later();
            let answer = |_: Option<&str>, asked: &Question| match asked {
                Question::Asks(_) => way.asks(&known),
                _ => yes(asked),
            };
            let run = |name: &str| {
                later();
                match what {
                    "entries on the way" => ["new", "dir/new"].iter().for_each(|path| scratch.write(path, "1")),
                    // One that starts once more finds it there, and its end says so.
                    _ if scratch.path("far/name").exists() => {}
                    _ => fs::hard_link(scratch.path("dir/known"), scratch.path("far/name")).unwrap(),
                }
                later();
                done(name, Vec::new())
            };
            let mut plugin = Closures::new(vec![way.unit(&known, unit("knows"))], answer, run);
            assert!(matches!(scratch.drive(&mut plugin)["knows"], End::Ran(..)));
            later();
            let ends = scratch.drive(&mut plugin);
            assert_eq!(ends["knows"], KEPT, "{way:?}, {what}");
        }
    }
}

/// Two units know what the other one writes, and write something else each time. The run says which path has to be declared.
#[test]
fn a_unit_that_knows_what_another_one_wrote_anew_is_told_with_the_path() {
    for way in BOTH {
        let (scratch, heard, count) = (Scratch::new(), RefCell::new(Vec::new()), Cell::new(0));
        let of = |name: &str| if name == "one" { ("b", "a") } else { ("a", "b") };
        ["a", "b"].iter().for_each(|path| scratch.write(path, "before"));
        later();
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(unit) => way.asks(&file(of(unit).0)),
            _ => yes(asked),
        };
        let run = |name: &str| {
            count.set(count.get() + 1);
            scratch.write(of(name).1, &format!("{name}, start {}", count.get()));
            with_path(done(name, Vec::new()), "text", of(name).1)
        };
        let units = ["one", "two"].map(|name| way.unit(&file(of(name).0), unit(name)));
        let mut plugin = Closures::new(units.into(), answer, run);
        plugin.takes = 4;
        plugin.hears_out_of_date = Some(Box::new(|units| {
            heard.borrow_mut().extend(units.iter().map(|one| (one.unit.clone(), one.path.clone(), one.by.clone())));
            Ok(true)
        }));
        scratch.drive(&mut plugin);
        drop(plugin);
        let all =
            [("one", "b", "two"), ("two", "a", "one")].map(|(unit, path, by)| (unit.into(), path.into(), by.into()));
        assert_eq!(heard.into_inner(), all, "{way:?}, {} starts", count.get());
    }
}

/// The plug-in gives one question with its answer, which stays, and beside it one without. Nobody asks it for the first one, so
/// nobody has to say how that is after the run, and the unit is kept.
#[test]
fn an_answer_that_a_list_has_is_not_asked_for_beside_a_question_without_one() {
    for is_below in [false, true] {
        let (scratch, count) = (Scratch::new(), Cell::new(0));
        scratch.write("known", "1");
        let answer = |_: Option<&str>, asked: &Question| {
            count.set(count.get() + u32::from(matches!(asked, Question::Own(..))));
            yes(asked)
        };
        let with_answer = Seen::Got(own("part", "it"), Answer::Found("the same".to_owned()));
        let without = if is_below { Question::View("below".to_owned()) } else { file("known") };
        let sees = Some(vec![with_answer, Seen::Asked(without)]);
        let views = [("below".to_owned(), vec![Seen::Asked(file("known"))])].into();
        let mut plugin = Closures::new(vec![Unit { sees, views, ..unit("u") }], answer, |name| done(name, Vec::new()));
        runs_then_keeps(&scratch, &mut plugin);
        assert_eq!(count.get(), 0, "below {is_below}");
        scratch.write("known", "2");
        assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)), "below {is_below}");
    }
}

/// Who checks the plug-in asks it all questions of its own again on which a unit rests that is kept.
#[test]
fn the_questions_of_the_plug_in_on_which_a_kept_unit_rests_are_given() {
    for way in BOTH {
        let (scratch, known) = (Scratch::new(), own("names of", "it"));
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) => way.asks(&known),
            Question::Own(..) => layer("the same", &[]),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(vec![way.unit(&known, unit("knows"))], answer, |name| done(name, Vec::new()));
        runs_then_keeps(&scratch, &mut plugin);
        let mut engine = scratch.engine(&mut plugin);
        status(&mut engine, &[]).unwrap();
        assert_eq!(engine.asked().into_iter().collect::<Vec<_>>(), [(None, known.clone())], "{way:?}");
    }
}

/// `make` had `out/b` once and has `out/a` now. From nothing `out/b` would not be there, so whoever knows it runs each time, from
/// the run on that leaves it. So it is too where the plug-in gives the answer with the question.
#[test]
fn nothing_is_kept_that_knows_what_another_result_left() {
    for (way, has_answer) in [(Way::Asks, false), (Way::SeesInPart, false), (Way::SeesInPart, true)] {
        let (scratch, known) = (Scratch::new(), file("out/b"));
        scratch.write("out/own", "somebody's");
        scratch.write("makes", "out/b");
        later();
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Units(None) => {
                let mut reads = way.unit(&known, unit("read"));
                if has_answer {
                    let answer = World::new(scratch.path("")).answer(&known).unwrap();
                    reads.sees = Some(vec![Seen::Got(known.clone(), answer)]);
                }
                value(json!([unit("make"), reads]))
            }
            Question::Asks(unit) if unit == "read" => way.asks(&known),
            Question::Asks(_) => value(json!({"asks": [file("makes")], "complete": "no"})),
            _ => yes(asked),
        };
        let run = |name: &str| {
            if name == "read" {
                return done(name, Vec::new());
            }
            let path = scratch.read("makes");
            scratch.write(&path, "the same");
            with_path(done(name, Vec::new()), "out", &path)
        };
        let mut plugin = Closures::new(Vec::new(), answer, run);
        let what = format!("{way:?}, with its answer: {has_answer}");
        (0..3).for_each(|_| drop(scratch.drive(&mut plugin)));
        assert_eq!(scratch.drive(&mut plugin)["read"], KEPT, "{what}");
        scratch.write("makes", "out/a");
        later();
        let ends: Vec<_> = (0..3).map(|_| scratch.drive(&mut plugin).remove("read").unwrap()).collect();
        assert!(scratch.path("out/b").exists(), "{what}: it is left, so this shows something");
        let is_for_it = |end: &End| ran_without(end, "left_behind", "which a result of make left");
        assert!(ends.iter().all(is_for_it), "{what}: {ends:?}");
        fs::remove_file(scratch.path("out/b")).unwrap();
        (0..2).for_each(|_| drop(scratch.drive(&mut plugin)));
        assert_eq!(scratch.drive(&mut plugin)["read"], KEPT, "{what}: it is gone");
    }
}
