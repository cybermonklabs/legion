//! Units that make others, one over the other: `cut` makes `cut@a` for each word in `keys`, and `build`, which needs `cut`,
//! makes `build@a`, which needs `cut@a`. Each case is also told with `needed_alone` off, where `build` waits for all that
//! `cut` made: the two must differ, or the case shows nothing.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, status};
use incremental::foreseen::Entry;
use incremental::message::{Asked, Ended, Question, Ran, Unit, Why};
use serde_json::json;
use std::cell::RefCell;
use std::collections::{BTreeMap, BTreeSet};
use std::path::PathBuf;

/// `fails` has the units that fail.
fn chain<'a>(scratch: &'a Scratch, needed_alone: bool, fails: &'a RefCell<Vec<String>>) -> Closures<'a> {
    let maker = |name: &str, over: &str| Unit { makes: true, needed_alone, ..needs(name, &[over]) };
    let units = vec![unit("plan"), maker("cut", "plan"), maker("build", "cut")];
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(Some(maker)) => {
            let one = |key: &str| match maker.as_str() {
                "cut" => needs(&format!("cut@{key}"), &["plan"]),
                _ => needs(&format!("build@{key}"), &[&format!("cut@{key}")]),
            };
            value(json!(scratch.read("keys").split(' ').map(one).collect::<Vec<_>>()))
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        if fails.borrow().iter().any(|one| one == name) {
            return Ran { ended: Ended::Failed, ..done(name, Vec::new()) };
        }
        let reads = match name.split_once('@') {
            Some(("cut", key)) => format!("in/{key}"),
            Some((_, key)) => format!("out/cut@{key}"),
            None => return done(name, vec![Asked::Alone(file("keys"))]),
        };
        scratch.write(&format!("out/{name}"), &format!("{name} of {}", scratch.read(&reads)));
        with_path(done(name, vec![Asked::Alone(file(&reads))]), "text", &format!("out/{name}"))
    };
    Closures::new(units, answer, run)
}

fn project() -> Scratch {
    let scratch = Scratch::new();
    scratch.write("keys", "a b c");
    for key in ["a", "b", "c"] {
        scratch.write(&format!("in/{key}"), "1");
    }
    scratch
}

fn names_of<T>(ends: &BTreeMap<String, T>) -> String {
    ends.keys().map(String::as_str).collect::<Vec<_>>().join(" ")
}

const ALL: &str = "build build@a build@b build@c cut cut@a cut@b cut@c plan";

#[test]
fn what_is_over_one_that_failed_does_not_run_and_the_others_do() {
    for needed_alone in [true, false] {
        let (scratch, fails) = (project(), RefCell::new(vec!["cut@a".to_owned()]));
        let ends = scratch.drive(&mut chain(&scratch, needed_alone, &fails));
        assert!(matches!(ends["cut@a"], End::Failed(..)), "{ends:?}");
        let over_it = End::CannotRun("it needs cut@a, which has no result".to_owned());
        if !needed_alone {
            assert_eq!((names_of(&ends).as_str(), &ends["build"]), ("build cut cut@a cut@b cut@c plan", &over_it));
            continue;
        }
        assert_eq!((names_of(&ends).as_str(), &ends["build@a"]), (ALL, &over_it));
        for one in ["build", "build@b", "build@c"] {
            assert_eq!(ends[one], End::Ran(Why::NoRecord, None), "{one}");
        }
        // The next run has what this one lacked, and nothing else.
        fails.borrow_mut().clear();
        let ends = scratch.drive(&mut chain(&scratch, needed_alone, &fails));
        let ran: Vec<&str> = ends.iter().filter(|(_, end)| **end != KEPT).map(|(name, _)| name.as_str()).collect();
        assert_eq!(ran, ["build@a", "cut@a"], "{ends:?}");
    }
}

#[test]
fn what_is_over_one_that_is_done_starts_before_the_slowest_is_done() {
    for needed_alone in [true, false] {
        let (scratch, fails) = (project(), RefCell::default());
        let mut plugin = chain(&scratch, needed_alone, &fails);
        (plugin.takes, plugin.slowest) = (4, Some("cut@a".to_owned()));
        let ends = scratch.drive(&mut plugin);
        assert_eq!(names_of(&ends), ALL);
        let started: Vec<String> = plugin.started.borrow().iter().flatten().map(|one| one.unit.clone()).collect();
        let builds: Vec<&str> = started.iter().map(String::as_str).filter(|one| one.starts_with("build@")).collect();
        let order = if needed_alone { ["build@b", "build@c", "build@a"] } else { ["build@a", "build@b", "build@c"] };
        assert_eq!(builds, order, "{started:?}");
    }
}

#[test]
fn a_prediction_tells_of_each_that_is_over_one_that_was_made() {
    for needed_alone in [true, false] {
        let (scratch, fails) = (project(), RefCell::default());
        let mut plugin = chain(&scratch, needed_alone, &fails);
        runs_then_keeps(&scratch, &mut plugin);
        scratch.write("in/a", "2");
        let now = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
        assert!(matches!(&now["cut@a"], Now::Runs(Why::Changed { .. })), "{now:?}");
        assert!(matches!(now["cut@b"], Now::Holds(_)), "{now:?}");
        if !needed_alone {
            assert_eq!(names_of(&now), "build cut cut@a cut@b cut@c plan");
            assert!(matches!(&now["build"], Now::Waits(_)), "{now:?}");
            continue;
        }
        assert_eq!(names_of(&now), ALL);
        assert!(matches!(&now["build@a"], Now::Waits(on) if on == "cut@a"), "{now:?}");
        assert!(["build", "build@b", "build@c"].iter().all(|one| matches!(now[*one], Now::Holds(_))), "{now:?}");
        // And so does the run.
        let ends = scratch.drive(&mut plugin);
        let ran: Vec<&str> = ends.iter().filter(|(_, end)| **end != KEPT).map(|(name, _)| name.as_str()).collect();
        assert_eq!(ran, ["build@a", "cut@a"], "{ends:?}");
    }
}

#[test]
fn one_that_is_not_made_any_more_is_gone_with_what_is_over_it() {
    for needed_alone in [true, false] {
        let (scratch, fails) = (project(), RefCell::default());
        let mut plugin = chain(&scratch, needed_alone, &fails);
        runs_then_keeps(&scratch, &mut plugin);
        scratch.write("keys", "a c");
        let ends = scratch.drive(&mut plugin);
        assert_eq!(names_of(&ends), "build build@a build@c cut cut@a cut@c plan");
        assert!(["build@a", "build@c", "cut@a", "cut@c"].iter().all(|one| ends[*one] == KEPT), "{ends:?}");
        scratch.write("keys", "a b c");
        let ends = scratch.drive(&mut plugin);
        assert_eq!((names_of(&ends).as_str(), &ends["build@b"], &ends["cut@b"]), (ALL, &KEPT, &KEPT));
    }
}

#[test]
fn nothing_is_made_over_a_maker_that_has_no_result() {
    for needed_alone in [true, false] {
        for fails in ["cut", "plan"] {
            let (scratch, list) = (project(), RefCell::new(vec![fails.to_owned()]));
            let ends = scratch.drive(&mut chain(&scratch, needed_alone, &list));
            assert_eq!(names_of(&ends), "build cut plan", "{fails}: {ends:?}");
            assert!(matches!(ends["build"], End::CannotRun(_)), "{fails}: {ends:?}");
        }
    }
}

/// How long a unit waits is no part of what it read: a record from before the word was said serves on, and the other way.
#[test]
fn a_record_serves_whether_the_maker_is_needed_alone_or_not() {
    for needed_alone in [true, false] {
        let (scratch, fails) = (project(), RefCell::default());
        runs_then_keeps(&scratch, &mut chain(&scratch, needed_alone, &fails));
        let ends = scratch.drive(&mut chain(&scratch, !needed_alone, &fails));
        assert_eq!(names_of(&ends), ALL);
        assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    }
}

/// `plan` writes a file in `made` for each word in `keys`, and `cut` makes a unit for each file that lies there. The result
/// for the words of before is put back, so a status says what is in it: what lies in `made` until then is another list. It
/// comes before `cut` is asked what it makes, and in a run never.
#[test]
fn a_status_says_what_a_directory_holds_that_a_run_puts_back_before_it_asks_what_is_made_over_it() {
    let scratch = Scratch::new();
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(Some(_)) => {
            let one = |key: String| needs(&format!("cut@{key}"), &["plan"]);
            value(json!(names(&scratch.path("made")).into_iter().map(one).collect::<Vec<_>>()))
        }
        _ => yes(asked),
    };
    let run = |name: &str| {
        if name != "plan" {
            return done(name, vec![Asked::Alone(Question::Tree("made".to_owned()))]);
        }
        let _ = std::fs::remove_dir_all(scratch.path("made"));
        for key in scratch.read("keys").split(' ') {
            scratch.write(&format!("made/{key}/word"), key);
        }
        scratch.write("note", &format!("made for {}", scratch.read("keys")));
        with_path(with_path(done(name, vec![Asked::Alone(file("keys"))]), "list", "made"), "note", "note")
    };
    let cut = Unit { makes: true, ..needs("cut", &["plan"]) };
    let mut plugin = Closures::new(vec![unit("plan"), cut], answer, run);
    for keys in ["a b", "c"] {
        scratch.write("keys", keys);
        scratch.drive(&mut plugin);
    }
    scratch.write("keys", "a b");
    assert_eq!(plugin.foreseen, [], "a run says nothing");
    plugin.asked.borrow_mut().clear();
    let now = status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert!(
        matches!(&now["plan"], Now::Restores(_, outputs, elsewhere) if elsewhere.is_empty() && outputs == &["list", "note"]),
        "{now:?}"
    );
    let [(unit, output, entries, None, before), note] = &plugin.foreseen[..] else { panic!("{:?}", plugin.foreseen) };
    assert_eq!((unit.as_str(), output.as_str()), ("plan", "list"));
    assert_eq!((note.0.as_str(), note.1.as_str(), note.3.as_deref()), ("plan", "note", Some("made for a b")));
    let (trees, files): (Vec<_>, Vec<_>) = entries.iter().partition(|(_, entry)| matches!(entry, Entry::Tree(..)));
    let paths = |of: Vec<&(PathBuf, Entry)>| of.iter().map(|(at, _)| at.clone()).collect::<BTreeSet<_>>();
    assert_eq!(paths(trees), ["", "a", "b"].map(PathBuf::from).into());
    assert_eq!(paths(files), ["a/word", "b/word"].map(PathBuf::from).into());
    let made = Question::Units(Some("cut".to_owned()));
    let at = plugin.asked.borrow().iter().position(|(_, asked)| *asked == made);
    assert!(at.is_some_and(|at| *before <= at), "it came after {before} questions, and `cut` was asked at {at:?}");
    assert_eq!(names(&scratch.path("made")), ["c"], "a status puts nothing back");

    // Nothing is said of a result that is in its place, nor in the run that puts the other one back.
    plugin.foreseen.clear();
    scratch.drive(&mut plugin);
    assert_eq!(names(&scratch.path("made")), ["a", "b"]);
    status(&mut scratch.engine(&mut plugin), &[]).unwrap();
    assert_eq!(plugin.foreseen, []);
}
