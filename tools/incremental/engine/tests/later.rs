//! How a run says which units the next one starts ([`Plugin::starts_next_run`]): to the plug-in, where it takes that, or as a line.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{Own, Question, Ran, Why};
use incremental::plugin::StartsLater;
use serde_json::json;
use std::cell::{Cell, RefCell};
use std::sync::Mutex;

/// The notes that the engine said, in all tests of this file. The names of the units tell them apart.
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());

/// What was said of this unit.
fn told_of(unit: &str) -> Vec<String> {
    let told = TOLD.lock().unwrap();
    told.iter().filter(|line| line.starts_with(&format!("{unit}: "))).cloned().collect()
}

/// Runs a unit of this name and one beside it that changes what it looks at, where `is_raced` says so. Gives each call of the
/// plug-in, which says of itself that it tells its user, or not.
fn calls(scratch: &Scratch, name: &str, is_raced: bool, tells: bool, forced: bool) -> Vec<Vec<StartsLater>> {
    incremental::aside::tell_by(|text| TOLD.lock().unwrap().push(text.to_owned()));
    let calls = RefCell::new(Vec::new());
    let does = |unit: &str| {
        let path = || vec!["r/x".to_owned()];
        let seen = if unit == name { path() } else { Vec::new() };
        let own = is_raced.then(|| Box::new(Own { changed: path(), seen, ..Own::default() }));
        Ran { own, ..done(unit, Vec::new()) }
    };
    let mut plugin = Closures::new(vec![unit(name), unit("other")], |_, asked| yes(asked), does);
    plugin.takes = 2;
    plugin.hears_later = Some(Box::new(|units: &[StartsLater]| {
        calls.borrow_mut().push(units.to_vec());
        Ok(tells)
    }));
    let mut engine = scratch.engine(&mut plugin);
    if forced {
        engine.force([name.to_owned(), "other".to_owned()]);
    }
    drive(&mut engine, &[], 4).unwrap();
    drop(engine);
    drop(plugin);
    calls.into_inner()
}

#[test]
fn the_plug_in_hears_once_which_units_the_next_run_starts_and_the_engine_says_no_line_where_it_tells_them() {
    for (name, tells) in [("told", true), ("untold", false)] {
        let scratch = Scratch::new();
        let calls = calls(&scratch, name, true, tells, false);
        let [units] = &calls[..] else { panic!("{calls:?}") };
        let [one] = &units[..] else { panic!("{calls:?}") };
        let why = "its record may miss something: other changed r/x while it ran, where it looked once more after it had changed \
                   that itself";
        assert_eq!(
            serde_json::to_value(one).unwrap(),
            json!({"unit": name, "why": {
                "excluded": {"kind": "incomplete", "gap": "raced", "path": "r/x", "unit": "other", "why": why}
            }, "news": {"kind": "why"}})
        );
        let line = format!(
            "{name}: its record is not used: {why}, and nothing starts twice in one run for that: the next run starts it"
        );
        assert_eq!(told_of(name), if tells { vec![] } else { vec![line] });
        // The next run gives the unit out with the same reason.
        let mut plugin =
            Closures::new(vec![unit(name), unit("other")], |_, asked| yes(asked), |unit| done(unit, Vec::new()));
        scratch.drive(&mut plugin);
        let started: Vec<Why> = plugin.started.borrow().iter().flatten().map(|one| one.why.clone()).collect();
        assert_eq!(started, std::slice::from_ref(&one.why));
    }
}

#[test]
fn the_plug_in_hears_nothing_where_the_next_run_starts_none() {
    let calls = calls(&Scratch::new(), "alone", false, true, false);
    assert!(calls.is_empty() && told_of("alone").is_empty(), "{calls:?}");
}

/// An earlier result of the unit holds, so the next run starts nothing. That is no word for the plug-in, and the engine says it.
#[test]
fn a_unit_of_which_an_earlier_result_holds_is_told_by_the_engine_alone() {
    let scratch = Scratch::new();
    calls(&scratch, "again", false, true, false);
    let calls = calls(&scratch, "again", true, true, true);
    assert!(calls.is_empty(), "{calls:?}");
    let told = told_of("again");
    assert!(told.len() == 1 && told[0].ends_with(": the next run puts back what an earlier run made"), "{told:?}");
    let mut plugin =
        Closures::new(vec![unit("again"), unit("other")], |_, asked| yes(asked), |unit| done(unit, Vec::new()));
    scratch.drive(&mut plugin);
    assert_eq!(plugin.started.borrow().len(), 0);
}

/// The same where more results came after that one than a decision looks at first, which nothing but the plug-in tells apart.
#[test]
fn a_unit_of_which_a_result_far_back_holds_is_told_so() {
    incremental::aside::tell_by(|text| TOLD.lock().unwrap().push(text.to_owned()));
    let (scratch, mode, is_raced) = (Scratch::new(), Cell::new(0), Cell::new(false));
    let does = |unit: &str| {
        let path = || vec!["r/x".to_owned()];
        let (asked, seen) = if unit == "far" {
            (vec![got(own("mode", ""), &mode.get().to_string())], path())
        } else {
            (Vec::new(), Vec::new())
        };
        let own = is_raced.get().then(|| Box::new(Own { changed: path(), seen, ..Own::default() }));
        Ran { own, ..done(unit, asked) }
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Own(kind, _) if kind == "mode" => found(&mode.get().to_string()),
        _ => yes(asked),
    };
    let mut plugin = Closures::new(vec![unit("far"), unit("beside")], answer, does);
    plugin.takes = 2;
    for one in 0..30 {
        std::thread::sleep(std::time::Duration::from_millis(30));
        mode.set(one);
        assert!(matches!(scratch.drive(&mut plugin)["far"], End::Ran(..)), "{one}");
    }
    std::thread::sleep(std::time::Duration::from_millis(30));
    mode.set(0);
    is_raced.set(true);
    let mut engine = scratch.engine(&mut plugin);
    engine.force(["far".to_owned(), "beside".to_owned()]);
    drive(&mut engine, &[], 4).unwrap();
    drop(engine);
    let told = told_of("far");
    assert!(told.len() == 1 && told[0].ends_with(": the next run puts back what an earlier run made"), "{told:?}");
    is_raced.set(false);
    let ends = scratch.drive(&mut plugin);
    assert!(!matches!(ends["far"], End::Ran(..)), "{ends:?}");
}

/// One run can have both: a unit that the next run starts, which the plug-in tells its user, and one of which an earlier result
/// holds. The plug-in never hears of that one, so the engine says the line, whatever the plug-in tells.
#[test]
fn a_unit_of_which_the_plug_in_does_not_hear_has_its_line_beside_one_that_the_plug_in_tells() {
    incremental::aside::tell_by(|text| TOLD.lock().unwrap().push(text.to_owned()));
    let (scratch, is_raced, heard) = (Scratch::new(), Cell::new(false), RefCell::new(Vec::new()));
    let does = |unit: &str| {
        let path = || vec!["r/x".to_owned()];
        let seen = if unit == "by" { Vec::new() } else { path() };
        let own = is_raced.get().then(|| Box::new(Own { changed: path(), seen, ..Own::default() }));
        Ran { own, ..done(unit, Vec::new()) }
    };
    let mut plugin = Closures::new(vec![unit("held"), unit("by")], |_, asked| yes(asked), does);
    plugin.takes = 3;
    scratch.drive(&mut plugin);
    is_raced.set(true);
    plugin.units.push(unit("anew"));
    plugin.hears_later = Some(Box::new(|units: &[StartsLater]| {
        heard.borrow_mut().extend(units.iter().map(|one| one.unit.clone()));
        Ok(true)
    }));
    let mut engine = scratch.engine(&mut plugin);
    engine.force(["held".to_owned(), "by".to_owned()]);
    drive(&mut engine, &[], 4).unwrap();
    drop(engine);
    assert_eq!(*heard.borrow(), ["anew"]);
    assert_eq!(told_of("anew"), Vec::<String>::new(), "the plug-in tells it");
    let told = told_of("held");
    assert!(told.len() == 1 && told[0].ends_with(": the next run puts back what an earlier run made"), "{told:?}");
}
