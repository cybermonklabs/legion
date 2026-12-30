//! What a run says where nothing runs any more and the engine computes for long.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::aside::tell_by;
use incremental::drive::drive;
use incremental::message::Question;
use std::cell::Cell;
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::{Duration, Instant};

/// What this process said, which is one list: one test at a time.
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());
static ONE: Mutex<()> = Mutex::new(());

const SHORT: Duration = Duration::from_millis(10);

fn told() -> Vec<String> {
    TOLD.lock().unwrap().clone()
}

/// Waits until something was said, as a plug-in does that takes long to answer.
fn until_told() {
    let began = Instant::now();
    while told().is_empty() && began.elapsed() < Duration::from_secs(60) {
        sleep(Duration::from_millis(5));
    }
}

/// What is said in a run of `last`, which needs `first`. The plug-in takes its time (`between`) to say whether `last` may be
/// kept, when `first` has ended, and (`after`) to name the units again, when both have.
fn says(long: Option<Duration>, between: impl Fn(), after: impl Fn()) -> Vec<String> {
    let _one = ONE.lock().unwrap_or_else(PoisonError::into_inner);
    tell_by(|text| TOLD.lock().unwrap().push(text.to_owned()));
    TOLD.lock().unwrap().clear();
    let (scratch, ended) = (Scratch::new(), Cell::new(0));
    let answer = |_: Option<&str>, asked: &Question| {
        match (asked, ended.get()) {
            (Question::MayKeep(unit), 1) if unit == "last" => between(),
            (Question::Units(None), 2) => after(),
            _ => {}
        }
        yes(asked)
    };
    let run = |unit: &str| {
        ended.set(ended.get() + 1);
        done(unit, Vec::new())
    };
    let mut plugin = Closures::new(vec![unit("first"), needs("last", &["first"])], answer, run);
    let mut engine = scratch.engine(&mut plugin);
    if let Some(long) = long {
        engine.says_alone_after(long);
    }
    drive(&mut engine, &[], 1).unwrap();
    drop(engine);
    assert_eq!(ended.get(), 2);
    told()
}

/// It says so while it computes and not after that, and a second time without a unit that runs has no word of its own.
#[test]
fn a_run_that_computes_alone_for_long_says_once_how_many_units_ended_and_what_it_does() {
    let is_between = "nothing has run for 0 s: 1 unit has ended, and the engine decides about the units that are left";
    assert_eq!(says(Some(SHORT), until_told, || sleep(SHORT * 20)), [is_between]);
    let is_after =
        "nothing has run for 1 s: 2 units have ended, and the engine works out which unit reads what another one made";
    assert_eq!(says(Some(Duration::from_secs(1)), || {}, until_told), [is_after]);
}

#[test]
fn a_run_that_computes_alone_for_less_than_ten_seconds_says_nothing() {
    assert_eq!(says(None, || sleep(SHORT * 20), || sleep(SHORT * 20)), [""; 0]);
}
