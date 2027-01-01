//! A unit that waits for one that runs only because its last record read where that one writes. The order saves it a start,
//! and is no promise: where nothing else in the run can start or end and that one runs longer than it may, the run lets the
//! reader go ([`incremental::hold`]).
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::hold::Times;
use incremental::message::{Asked, Question, Unit};
use std::collections::BTreeMap;
use std::fs;
use std::time::Duration;

/// The times of the rule for these tests: a writer may run twice its recorded time and at least 50 ms, 10 s where it has no
/// record.
fn times() -> Times {
    Times { least: Duration::from_millis(50), unknown: Duration::from_secs(10), said_after: Duration::from_millis(10) }
}

fn ms(ms: u64) -> Duration {
    Duration::from_millis(ms)
}

/// `g` copies `in` to `g.txt` as it ends, and `other` copies `in2` to `other.txt`. Each other unit, a reader, writes what
/// `g.txt` holds and what its own input `<reader>.in` holds to `<reader>.txt`, and its record asks about both: only that
/// record orders it after `g`. A reader whose own input changed runs, and so starts where the run lets it go.
fn scene<'s>(scratch: &'s Scratch, units: Vec<Unit>) -> Closures<'s> {
    let run = move |name: &str| match name {
        "g" => {
            scratch.write("g.txt", &scratch.read("in"));
            with_path(done(name, vec![Asked::Alone(file("in"))]), "text", "g.txt")
        }
        "other" => {
            scratch.write("other.txt", &scratch.read("in2"));
            with_path(done(name, vec![Asked::Alone(file("in2"))]), "text", "other.txt")
        }
        _ => {
            let (to, own) = (format!("{name}.txt"), format!("{name}.in"));
            let made = fs::read_to_string(scratch.path("g.txt")).unwrap_or_default();
            scratch.write(&to, &format!("{made}/{}", scratch.read(&own)));
            with_path(done(name, vec![Asked::Alone(file("g.txt")), Asked::Alone(file(&own))]), "text", &to)
        }
    };
    scratch.write("in", "0");
    scratch.write("in2", "0");
    for reader in units.iter().map(|unit| unit.unit.as_str()).filter(|name| !["g", "other"].contains(name)) {
        scratch.write(&format!("{reader}.in"), "0");
    }
    let mut plugin = Closures::new(units, |_: Option<&str>, asked: &Question| yes(asked), run);
    // A unit can start while another one runs, as with a host that runs several at a time.
    plugin.takes = 4;
    plugin
}

/// A run with the times of these tests.
fn run(scratch: &Scratch, plugin: &mut Closures) -> BTreeMap<String, End> {
    let mut engine = scratch.engine(plugin);
    engine.holds_for(times());
    drive(&mut engine, &[], 4).unwrap()
}

/// Runs until a run keeps every unit.
fn settle(scratch: &Scratch, plugin: &mut Closures) {
    let settled = (0..4).any(|_| run(scratch, plugin).values().all(|end| *end == KEPT));
    assert!(settled);
}

/// How many times each unit started so far.
fn starts(plugin: &Closures) -> BTreeMap<String, usize> {
    let mut starts = BTreeMap::new();
    for one in plugin.started.borrow().iter().flatten() {
        *starts.entry(one.unit.clone()).or_default() += 1;
    }
    starts
}

/// How many times each unit started since `before`.
fn starts_since(plugin: &Closures, before: &BTreeMap<String, usize>) -> BTreeMap<String, usize> {
    let mut now = starts(plugin);
    now.retain(|unit, count| {
        *count -= before.get(unit).copied().unwrap_or_default();
        *count > 0
    });
    now
}

/// Writes `value` to `in` and to the own input of each of these readers: `g` runs, and so does each of them.
fn change(scratch: &Scratch, readers: &[&str], value: &str) {
    scratch.write("in", value);
    for reader in readers {
        scratch.write(&format!("{reader}.in"), value);
    }
}

fn lasts(time: Duration, waits_for: &[&str]) -> Lasts {
    Lasts { time, waits_for: waits_for.iter().map(|one| (*one).to_owned()).collect() }
}

/// That no unit failed.
fn assert_ends_well(ends: &BTreeMap<String, End>) {
    assert!(ends.values().all(|end| matches!(end, End::Ran(..) | End::Kept(_))), "{ends:?}");
}

/// `g` waits in its own code until `r` started, and `r` waits for `g` only because its last record read `g.txt`. The run lets
/// `r` go, `g` ends, and the next runs settle with the right results.
#[test]
fn a_reader_held_by_its_last_record_is_let_go_where_the_writer_waits_for_it() {
    let scratch = Scratch::new();
    let mut plugin = scene(&scratch, vec![unit("g"), unit("r"), unit("other")]);
    settle(&scratch, &mut plugin);
    plugin.lasts.insert("g".to_owned(), lasts(Duration::from_secs(5), &["r"]));
    change(&scratch, &["r"], "1");
    assert_ends_well(&run(&scratch, &mut plugin));
    assert_eq!(*plugin.timed_out.borrow(), Vec::<String>::new(), "g waited for r until its time");
    settle(&scratch, &mut plugin);
    assert_eq!([scratch.read("g.txt"), scratch.read("r.txt")], ["1", "1/1"]);
}

/// Both readers that `g` holds so are let go: `g` ends only once both started.
#[test]
fn each_reader_that_a_writer_holds_is_let_go() {
    let scratch = Scratch::new();
    let mut plugin = scene(&scratch, vec![unit("g"), unit("r1"), unit("r2")]);
    plugin.lasts.insert("g".to_owned(), lasts(ms(100), &[]));
    settle(&scratch, &mut plugin);
    plugin.lasts.insert("g".to_owned(), lasts(Duration::from_secs(5), &["r1", "r2"]));
    change(&scratch, &["r1", "r2"], "1");
    assert_ends_well(&run(&scratch, &mut plugin));
    assert_eq!(*plugin.timed_out.borrow(), Vec::<String>::new(), "g waited for r1 and r2 until its time");
    settle(&scratch, &mut plugin);
    assert_eq!([scratch.read("r1.txt"), scratch.read("r2.txt")], ["1/1", "1/1"]);
}

/// `g` takes 150 ms in each of 20 runs, as its records say: `r` waits for it, and starts once in each run, after it.
#[test]
fn a_reader_of_a_writer_in_its_usual_time_never_starts_early() {
    let scratch = Scratch::new();
    let mut plugin = scene(&scratch, vec![unit("g"), unit("r")]);
    plugin.lasts.insert("g".to_owned(), lasts(ms(150), &[]));
    settle(&scratch, &mut plugin);
    for number in 1..=20 {
        let before = starts(&plugin);
        change(&scratch, &["r"], &number.to_string());
        assert_ends_well(&run(&scratch, &mut plugin));
        let started = starts_since(&plugin, &before);
        assert_eq!(started, BTreeMap::from([("g".to_owned(), 1), ("r".to_owned(), 1)]), "run {number}");
        assert_eq!(scratch.read("r.txt"), format!("{number}/{number}"), "run {number}");
    }
}

/// `g` took 100 ms and takes 300 ms now, longer than the 200 ms that it may: the run lets `r`, whose own input changed too,
/// go, and `r` starts once more than it would have, over this run and the next. Then nothing starts, and `r` has what `g` made.
#[test]
fn a_reader_of_a_writer_three_times_as_long_as_usual_starts_once_more() {
    let scratch = Scratch::new();
    let mut plugin = scene(&scratch, vec![unit("g"), unit("r")]);
    plugin.lasts.insert("g".to_owned(), lasts(ms(100), &[]));
    settle(&scratch, &mut plugin);
    plugin.lasts.insert("g".to_owned(), lasts(ms(300), &[]));
    let before = starts(&plugin);
    change(&scratch, &["r"], "1");
    assert_ends_well(&run(&scratch, &mut plugin));
    assert_ends_well(&run(&scratch, &mut plugin));
    let started = starts_since(&plugin, &before);
    assert_eq!(started, BTreeMap::from([("g".to_owned(), 1), ("r".to_owned(), 2)]));
    assert_eq!(scratch.read("r.txt"), "1/1");
    assert!(run(&scratch, &mut plugin).values().all(|end| *end == KEPT));
}

/// The same, where `r` needs `g`, comes after it, or reads where the plug-in says that `g` writes: that order is never let
/// go, and `r` starts once, after `g` ended.
#[test]
fn an_order_that_the_plug_in_said_or_that_a_unit_needs_is_never_let_go() {
    let after = Unit { after: vec!["g".to_owned()], ..unit("r") };
    let said = Unit { writes: vec!["g.txt".into()], ..unit("g") };
    for (shape, units) in [
        ("needs", vec![unit("g"), needs("r", &["g"])]),
        ("after", vec![unit("g"), after]),
        ("said", vec![said, unit("r")]),
    ] {
        let scratch = Scratch::new();
        let mut plugin = scene(&scratch, units);
        plugin.lasts.insert("g".to_owned(), lasts(ms(100), &[]));
        settle(&scratch, &mut plugin);
        plugin.lasts.insert("g".to_owned(), lasts(ms(300), &[]));
        let before = starts(&plugin);
        change(&scratch, &["r"], "1");
        assert_ends_well(&run(&scratch, &mut plugin));
        assert_eq!(scratch.read("r.txt"), "1/1", "{shape}");
        assert_ends_well(&run(&scratch, &mut plugin));
        let started = starts_since(&plugin, &before);
        assert_eq!(started, BTreeMap::from([("g".to_owned(), 1), ("r".to_owned(), 1)]), "{shape}");
    }
}

/// The same as `g` takes three times as long, while `other`, which holds no reader back, runs for a second: something else
/// can still end, so `r` waits for `g`, and starts once.
#[test]
fn a_reader_is_not_let_go_while_another_unit_runs() {
    let scratch = Scratch::new();
    let mut plugin = scene(&scratch, vec![unit("g"), unit("r"), unit("other")]);
    plugin.lasts.insert("g".to_owned(), lasts(ms(100), &[]));
    settle(&scratch, &mut plugin);
    plugin.lasts.insert("g".to_owned(), lasts(ms(300), &[]));
    plugin.lasts.insert("other".to_owned(), lasts(Duration::from_secs(1), &[]));
    let before = starts(&plugin);
    change(&scratch, &["r"], "1");
    scratch.write("in2", "1");
    assert_ends_well(&run(&scratch, &mut plugin));
    assert_eq!(scratch.read("r.txt"), "1/1");
    assert_ends_well(&run(&scratch, &mut plugin));
    let started = starts_since(&plugin, &before);
    let once = BTreeMap::from([("g".to_owned(), 1), ("other".to_owned(), 1), ("r".to_owned(), 1)]);
    assert_eq!(started, once);
}
