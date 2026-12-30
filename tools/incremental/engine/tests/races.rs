//! Two units that change one place that is no output of the unit that looks there. A look at what a unit changed itself is in no
//! question of its record, so the engine has to find out whether another unit was there in between ([`Own`]).
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Complete, Ended, Own, Ran, Why};
use incremental::races::nanos;
use incremental::reason::{Excluded, Gap, NotUsed};
use serde_json::json;
use std::cell::Cell;
use std::collections::BTreeMap;
use std::os::unix::fs::symlink;
use std::time::SystemTime;

/// What a unit says of its own places. A path of `outputs` is one of its outputs.
#[derive(Clone, Copy, Default)]
struct Says {
    changed: &'static [&'static str],
    seen: &'static [&'static str],
    listed: &'static [&'static str],
    outputs: &'static [&'static str],
    /// When it ran, where it says so, in milliseconds after `since`.
    time: Option<(u64, u64)>,
}

/// `since` is a moment before the unit was given out, in nanoseconds.
fn own(says: Says, since: u64) -> Option<Box<Own>> {
    let all = |paths: &[&str]| paths.iter().map(|path| (*path).to_owned()).collect();
    let at = |ms: u64| since + ms * 1_000_000;
    Some(Box::new(Own {
        changed: all(says.changed),
        seen: all(says.seen),
        listed: all(says.listed),
        began: says.time.map(|(began, _)| at(began)),
        ended: says.time.map(|(_, ended)| at(ended)),
    }))
}

/// The run of a unit that says this.
fn run(scratch: &Scratch, name: &str, says: Says, since: u64) -> Ran {
    let mut ran = Ran { own: own(says, since), ..done(name, Vec::new()) };
    for path in says.outputs {
        scratch.write(path, name);
        ran = with_path(ran, path, path);
    }
    ran
}

fn why(other: &str, path: &str) -> Why {
    let what =
        format!("{other} changed {path} while it ran, where it looked once more after it had changed that itself");
    let gap = Gap::Raced { path: path.to_owned(), unit: other.to_owned() };
    Why::Excluded(Excluded::new(NotUsed::Incomplete(gap), format!("its record may miss something: {what}")))
}

/// Runs `a` and `b`, which nothing orders, from nothing, and gives of which of them the run says that the next one starts it, and
/// why. That run then starts them and no other, for that reason, and the one after it keeps both.
fn raced(a: Says, b: Says, order: [&str; 2], slowest: Option<&str>) -> BTreeMap<String, Why> {
    let scratch = Scratch::new();
    std::fs::create_dir_all(scratch.path("r")).unwrap();
    symlink("r", scratch.path("l")).unwrap();
    // Long after both are given out, as the engine reads no unit's end before that.
    let since = nanos(SystemTime::now()) + 1_000_000_000;
    let does = |name: &str| run(&scratch, name, if name == "a" { a } else { b }, since);
    let mut plugin = Closures::new(order.map(unit).into(), |_, asked| yes(asked), does);
    plugin.takes = 2;
    plugin.slowest = slowest.map(str::to_owned);
    let (ends, later) = drive_and_later(&scratch, &mut plugin);
    assert!(ends.values().all(|end| matches!(end, End::Ran(Why::NoRecord, _))), "{ends:?}");
    let started = plugin.started.borrow().iter().flatten().count();
    assert_eq!(started, 2, "a unit started twice in one run");
    // Alone, so that nothing runs beside it, whatever it says.
    for (name, why) in &later {
        plugin.units = vec![unit(name)];
        the_next_run_starts(&scratch, &mut plugin, name, why);
    }
    plugin.units = order.map(unit).into();
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{later:?}: {ends:?}");
    later
}

/// Each case in both orders of the two units, and with either one's end heard long after the other's record was written.
#[test]
fn a_unit_that_looked_where_another_one_changed_its_own_place_is_for_the_next_run() {
    const MINE: Says = Says { changed: &["r/x"], seen: &["r/x"], listed: &[], outputs: &[], time: None };
    const LISTS: Says = Says { changed: &["r/", "r/x"], seen: &[], listed: &["r"], outputs: &[], time: None };
    const NOTHING: Says = Says { changed: &[], seen: &[], listed: &[], outputs: &[], time: None };
    let changes = |changed| Says { changed, ..NOTHING };
    let gives = |outputs| Says { outputs, ..NOTHING };
    // What the case is, what both say, what `b` changed of `a`, and what `a` changed of `b`.
    type Case = (&'static str, Says, Says, Option<&'static str>, Option<&'static str>);
    let cases: Vec<Case> = vec![
        ("the same path", MINE, changes(&["r/x"]), Some("r/x"), None),
        ("both looked", MINE, MINE, Some("r/x"), Some("r/x")),
        ("nobody looked", changes(&["r/x"]), changes(&["r/x"]), None, None),
        ("nobody else says anything", MINE, NOTHING, None, None),
        ("its neighbour", MINE, changes(&["r/y"]), None, None),
        ("one whose name begins the same", MINE, changes(&["r/x2"]), None, None),
        ("what is below it", MINE, changes(&["r/x/y"]), None, None),
        ("the directory is another one", MINE, changes(&["r"]), Some("r"), None),
        ("the directory was only made", MINE, changes(&["r/"]), None, None),
        ("a new entry", LISTS, changes(&["r/new"]), Some("r/new"), None),
        ("a new directory", LISTS, changes(&["r/new/"]), Some("r/new"), None),
        ("an entry further below", LISTS, changes(&["r/new/one"]), None, None),
        ("the listed directory is another one", LISTS, changes(&["r"]), Some("r"), None),
        ("an output", MINE, gives(&["r/x"]), Some("r/x"), None),
        ("an output through a link", MINE, gives(&["l/x"]), Some("r/x"), None),
        ("an output beside it", MINE, gives(&["r/y"]), None, None),
    ];
    for (what, a, b, of_a, of_b) in cases {
        for order in [["a", "b"], ["b", "a"]] {
            for slowest in [None, Some("a"), Some("b")] {
                let of = |unit: &str, other, path: Option<&str>| path.map(|path| (unit.to_owned(), why(other, path)));
                let wanted: BTreeMap<String, Why> = of("a", "b", of_a).into_iter().chain(of("b", "a", of_b)).collect();
                assert_eq!(raced(a, b, order, slowest), wanted, "{what}, {order:?}, {slowest:?} ends last");
            }
        }
    }
}

/// One process runs two units one after the other, and the engine hears of the end of the first when the second has begun. Where
/// the units say when they ran, that counts. The control says nothing of it.
#[test]
fn units_that_say_that_one_ran_after_the_other_do_not_disturb_each_other() {
    let says = |time| Says { changed: &["r/x"], seen: &["r/x"], time, ..Says::default() };
    let both = |a, b| raced(says(a), says(b), ["a", "b"], None).into_keys().collect::<Vec<_>>();
    assert_eq!(both(Some((10, 20)), Some((20, 30))), [""; 0]);
    assert_eq!(both(Some((20, 30)), Some((10, 20))), [""; 0]);
    assert_eq!(both(Some((10, 21)), Some((20, 30))), ["a", "b"]);
    assert_eq!(both(Some((10, 40)), Some((20, 30))), ["a", "b"]);
    assert_eq!(both(None, None), ["a", "b"]);
}

/// `b` fails after it changed `r/x`. It changed the place all the same, so `a` is for the next run. `b` has nothing to lose.
#[test]
fn a_unit_that_failed_changed_the_place_all_the_same() {
    for (path, wanted) in [("r/x", vec!["a"]), ("r/y", vec![])] {
        let scratch = Scratch::new();
        let does = |name: &str| {
            let says = if name == "a" {
                Says { changed: &["r/x"], seen: &["r/x"], ..Says::default() }
            } else {
                Says { changed: if path == "r/x" { &["r/x"] } else { &["r/y"] }, ..Says::default() }
            };
            let ran = run(&scratch, name, says, 0);
            if name == "a" { ran } else { Ran { ended: Ended::Failed, word: Some("it broke".to_owned()), ..ran } }
        };
        for order in [["a", "b"], ["b", "a"]] {
            let mut plugin = Closures::new(order.map(unit).into(), |_, asked| yes(asked), does);
            plugin.takes = 2;
            let scratch = Scratch::new();
            let (ends, later) = drive_and_later(&scratch, &mut plugin);
            assert!(matches!(&ends["b"], End::Failed(..)), "{ends:?}");
            assert_eq!(later.keys().collect::<Vec<_>>(), wanted, "{path}, {order:?}: {later:?}");
        }
    }
}

/// `b` is kept, and its output `r/x` is put back once `c` ended, while `a` runs, which made `r/x` and looks there.
#[test]
fn an_output_that_is_put_back_while_a_unit_runs_counts_as_changed() {
    for looks in [true, false] {
        let scratch = Scratch::new();
        let races = Cell::new(false);
        for name in ["a", "b", "c"] {
            scratch.write(&format!("{name}.in"), "one");
        }
        let does = |name: &str| {
            let input = file(&format!("{name}.in"));
            let asked = vec![got(input, &incremental::world::digest(scratch.read(&format!("{name}.in")).as_bytes()))];
            let ran = done(name, asked);
            if name == "b" {
                scratch.write("r/x", &scratch.read("b.in"));
                return with_path(ran, "x", "r/x");
            }
            let seen: &[&str] = if looks { &["r/x"] } else { &[] };
            let says = Says { changed: &["r/x"], seen, ..Says::default() };
            Ran { own: if races.get() && name == "a" { own(says, 0) } else { None }, ..ran }
        };
        let units = vec![unit("a"), needs("b", &["c"]), unit("c")];
        let mut plugin = Closures::new(units, |_, asked| yes(asked), does);
        plugin.takes = 2;
        let kept_after = |plugin: &mut Closures| {
            scratch.drive(plugin);
            std::thread::sleep(std::time::Duration::from_millis(70));
        };
        kept_after(&mut plugin);
        scratch.write("b.in", "two");
        kept_after(&mut plugin);
        for (name, text) in [("a", "two"), ("b", "one"), ("c", "two")] {
            scratch.write(&format!("{name}.in"), text);
        }
        races.set(true);
        plugin.slowest = Some("a".to_owned());
        let (ends, later) = drive_and_later(&scratch, &mut plugin);
        assert_eq!(ends["b"], RESTORED, "{ends:?}");
        let wanted: BTreeMap<String, Why> = looks.then(|| ("a".to_owned(), why("b", "r/x"))).into_iter().collect();
        assert_eq!(later, wanted, "{ends:?}");
        for (name, why) in &later {
            the_next_run_starts(&scratch, &mut plugin, name, why);
        }
    }
}

/// What the plug-in itself said of its record stays, and a line without the field is as one before there was one.
#[test]
fn the_word_of_the_plug_in_comes_first_and_the_field_can_be_left_out() {
    let scratch = Scratch::new();
    let says = Says { changed: &["r/x"], seen: &["r/x"], ..Says::default() };
    let does = |name: &str| {
        let complete = if name == "a" { Complete::No("it left a process".into()) } else { Complete::Yes };
        Ran { complete, ..run(&scratch, name, says, 0) }
    };
    let mut plugin = Closures::new(vec![unit("a"), unit("b")], |_, asked| yes(asked), does);
    plugin.takes = 2;
    let (_, later) = drive_and_later(&scratch, &mut plugin);
    let why = "its record may miss something: it left a process";
    assert_eq!(later["a"], Why::Excluded(Excluded::new(NotUsed::Incomplete(Gap::Said), why)));
    assert_eq!(later["b"], self::why("a", "r/x"));

    let line = |more: serde_json::Value| {
        let mut line = json!({"unit": "a", "ended": "done"});
        line.as_object_mut().unwrap().extend(more.as_object().unwrap().clone());
        serde_json::from_value::<Ran>(line)
    };
    assert_eq!(line(json!({})).unwrap().own, None);
    let full = json!({"changed": ["r/", "r/x"], "seen": ["r/x"], "listed": ["r"], "began": 1, "ended": 2});
    let ran = line(json!({"own": full})).unwrap();
    assert_eq!(serde_json::to_value(&ran).unwrap()["own"], full);
    assert!(line(json!({"own": {"looked": []}})).is_err());
}
