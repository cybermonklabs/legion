//! A unit that adds to its last result is kept only while that result is the last one.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::clock::settle;
use incremental::drive::{End, drive};
use incremental::message::{Answer, Asked, Given, Part, Question, Why};
use incremental::plugin::Event;
use serde_json::json;

fn last() -> Question {
    Question::Own("last".to_owned(), "u".to_owned())
}

/// Runs `u`, which adds what `in` says to its output and writes the lock anew, and gives its end.
fn run(scratch: &Scratch, says_that_it_sets: bool) -> End {
    let lock = || std::fs::read_to_string(scratch.path("lock")).map_or(Answer::Absent, Answer::Found);
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(json!({"asks": [file("in"), {"own": ["last", "u"]}]})),
        Question::Own(..) => Given::Answer(lock()),
        _ => yes(asked),
    };
    let add = |_: &str| {
        let before = match lock() {
            Answer::Found(_) => std::fs::read_to_string(scratch.path("out")).unwrap_or_default(),
            _ => String::new(),
        };
        let now = before + &scratch.read("in");
        scratch.write("out", &now);
        scratch.write("lock", &format!("after {now}"));
        let mut ran = with_path(done("u", vec![Asked::Alone(file("in")), Asked::Got(last(), lock())]), "out", "out");
        ran.parts = vec![Part {
            files: vec!["out".to_owned()],
            asked: Vec::new(),
            start: false,
            after: Vec::new(),
            by: Vec::new(),
            unless: Vec::new(),
        }];
        if says_that_it_sets {
            ran.sets = vec![last()];
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, add);
    let mut ends = drive(&mut scratch.engine(&mut plugin), &[], 1).unwrap();
    ends.remove("u").unwrap()
}

#[test]
fn a_unit_that_adds_to_its_last_result_is_kept_on_the_newest_one_alone() {
    let scratch = Scratch::new();
    let ran = |end: End| matches!(end, End::Ran(..));
    scratch.write("in", "a");
    assert!(ran(run(&scratch, true)));
    assert_eq!(run(&scratch, true), KEPT);
    scratch.write("in", "b");
    assert!(ran(run(&scratch, true)));
    assert_eq!((run(&scratch, true), scratch.read("out")), (KEPT, "ab".to_owned()));
    scratch.write("in", "a");
    assert!(ran(run(&scratch, true)), "the result of the first run is not the last one");
    assert_eq!(scratch.read("out"), "aba");
    std::fs::remove_file(scratch.path("out")).unwrap();
    assert!(matches!(run(&scratch, true), End::Restored(_)));
    assert_eq!(scratch.read("out"), "aba");
    std::fs::remove_file(scratch.path("lock")).unwrap();
    assert!(ran(run(&scratch, true)));
    assert_eq!(scratch.read("out"), "a", "without its lock it begins from nothing");
}

/// The control: a question of the plug-in that changed while a unit ran, and of which nobody says that the run did that.
#[test]
fn a_question_that_changed_while_a_unit_ran_leaves_no_result_to_keep() {
    let scratch = Scratch::new();
    scratch.write("in", "a");
    run(&scratch, false);
    let End::Ran(Why::Excluded(why), _) = run(&scratch, false) else { panic!("it was kept") };
    assert!(kind_of(&why) == "incomplete/changed" && why.why.contains("changed while it ran"), "{why:?}");
}

/// A unit reads a counter and writes it, and does not name it as an output. What it left there counts.
#[test]
fn a_file_that_a_unit_reads_and_writes_counts_as_the_unit_left_it() {
    let (scratch, other) = (Scratch::new(), Scratch::new());
    scratch.write("counter", "1");
    let run_in = |scratch: &Scratch, sets: bool| {
        let add = |_: &str| {
            let next = scratch.read("counter").parse::<u32>().unwrap() + 1;
            scratch.write("counter", &next.to_string());
            let mut ran = done("u", if sets { Vec::new() } else { vec![Asked::Alone(file("counter"))] });
            ran.sets = if sets { vec![file("counter")] } else { Vec::new() };
            ran
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), add);
        let mut ends = drive(&mut scratch.engine(&mut plugin), &[], 1).unwrap();
        ends.remove("u").unwrap()
    };
    let run = || run_in(&scratch, true);
    assert!(matches!(run(), End::Ran(..)));
    assert_eq!((run(), scratch.read("counter")), (KEPT, "2".to_owned()));
    scratch.write("counter", "7");
    assert!(matches!(run(), End::Ran(..)), "somebody else changed it");
    assert_eq!((run(), scratch.read("counter")), (KEPT, "8".to_owned()));
    // The control: a file that changed while the unit ran, of which nobody says that the unit did that.
    other.write("counter", "1");
    run_in(&other, false);
    let End::Ran(Why::Excluded(why), _) = run_in(&other, false) else { panic!("it was kept") };
    assert!(kind_of(&why) == "incomplete/changed" && why.why.contains("changed while it ran"), "{why:?}");
}

/// Somebody else changes the counter after the line of the unit came, and before the engine looks there.
#[test]
fn a_file_that_changed_right_after_its_unit_set_it_leaves_no_result_to_keep() {
    for is_edited in [true, false] {
        let scratch = Scratch::new();
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name| done(name, Vec::new()));
        {
            let mut engine = scratch.engine(&mut plugin);
            engine.hold(&[unit("u")]).unwrap();
            scratch.write("counter", "1");
            settle(&[scratch.path("counter")]);
            let mut ran = done("u", Vec::new());
            ran.sets = vec![file("counter")];
            ran.said_at = Some(engine.clock().take(&ran.wrote()));
            if is_edited {
                std::thread::sleep(std::time::Duration::from_millis(60));
                scratch.write("counter", "7");
            }
            engine.hear(Event::Ran(ran)).unwrap();
            engine.finish_all().unwrap();
        }
        let ends = drive(&mut scratch.engine(&mut plugin), &[], 1).unwrap();
        assert_eq!(ends["u"] == KEPT, !is_edited, "{:?}", ends["u"]);
    }
}
