//! Two units of one plug-in at work at the same time, under the recorder. The one looks at something, the other one changes that and takes
//! it back, so that at the end everything is as it was. What the first one saw it would not see again, so nobody may keep it. The
//! controls: the same looks with nobody beside them, which are kept.
#![cfg(all(target_os = "linux", target_arch = "x86_64"))]
#![allow(missing_docs)]

mod common;

use common::{Scratch, engine_program};
use serde_json::Value;
use std::collections::BTreeMap;
use std::os::unix::fs::symlink;
use std::sync::atomic::{AtomicBool, Ordering::SeqCst};
use std::time::Duration;

/// What became of `a` and `b` in a run with these orders: `ran`, `kept` or `restored`.
fn run(scratch: &Scratch, orders: &str) -> BTreeMap<String, String> {
    let mut engine = engine_program();
    engine.args(["run", "--watch", "--jobs", "2", "--store"]).arg(scratch.store_dir());
    let ran =
        engine.arg("--root").arg(scratch.path("")).args(["--", env!("CARGO_BIN_EXE_pair-plugin"), orders]).output();
    let ran = ran.unwrap();
    assert!(ran.status.success(), "{orders}: {}", String::from_utf8_lossy(&ran.stderr));
    let lines = String::from_utf8(ran.stdout).unwrap();
    let word_of = |line: &str| {
        let (word, rest) = line.split_once(' ')?;
        Some((rest.trim_start().split_once(": ")?.0.to_owned(), word.to_owned()))
    };
    lines.lines().map(|line| word_of(line).unwrap_or_else(|| panic!("{line}"))).collect()
}

/// What each order of `a` gave in its last run.
fn saw(scratch: &Scratch) -> Vec<String> {
    let shown = engine_program().args(["show", "a", "--store"]).arg(scratch.store_dir()).output().unwrap();
    let shown = String::from_utf8(shown.stdout).unwrap();
    let record: Value = serde_json::from_str(shown.lines().next().expect("a record")).unwrap();
    let text = record.pointer("/outputs/found/text").and_then(Value::as_str);
    serde_json::from_str(text.unwrap_or_else(|| panic!("no output of it: {record}"))).unwrap()
}

/// Files of which two names are one, a directory with one below it, another directory, and links to the first one.
fn project() -> Scratch {
    let scratch = Scratch::new();
    for (path, text) in [("r/d1/f", "f"), ("r/d1/x", "0"), ("r/d1/s/n", "n"), ("r/d2/f", "other"), ("r/k", "k")] {
        scratch.write(path, text);
    }
    std::fs::hard_link(scratch.path("r/d1/x"), scratch.path("r/d1/y")).unwrap();
    symlink("d1", scratch.path("r/l")).unwrap();
    symlink("l", scratch.path("r/ll")).unwrap();
    scratch
}

/// Runs both with these orders. Where `a` saw this, the next run starts it again, and gives whether it saw it.
fn is_not_kept(orders: &str, seen: &[&str]) -> bool {
    let scratch = project();
    assert_eq!(run(&scratch, orders).values().collect::<Vec<_>>(), ["ran", "ran"], "{orders}");
    let had = saw(&scratch);
    if had != seen {
        println!("not what this is about: {orders}: {had:?}");
        return false;
    }
    let again = run(&scratch, orders);
    assert_eq!(again["a"], "ran", "it is kept with what it does not see again: {orders}: {had:?}");
    true
}

/// The orders of `a` alone, each at its moment, while `b` looks at a file that nobody changes.
fn alone(orders: &str) -> String {
    let of_a = |order: &str| {
        let is_both = order.strip_prefix("both ").and_then(|both| both.split_once('|'));
        let order = is_both.map_or_else(|| order.to_owned(), |(a, _)| format!("a {a}"));
        if order.starts_with("a ") { order } else { "b stat r/k".to_owned() }
    };
    orders.split("; ").map(of_a).collect::<Vec<_>>().join("; ")
}

/// Each of these cases, and its control. A process that comes too late to its order on a busy machine shows nothing, and begins again.
fn none_is_kept(cases: &[(&str, &[&str])], tries: usize) {
    std::thread::scope(|scope| {
        for &(orders, seen) in cases {
            scope.spawn(move || {
                let (scratch, alone) = (project(), alone(orders));
                run(&scratch, &alone);
                assert_eq!(run(&scratch, &alone)["a"], "kept", "the control: {alone}");
                assert!(
                    (0..tries).any(|_| is_not_kept(orders, seen)),
                    "it never saw {seen:?}, so this shows nothing: {orders}"
                );
            });
        }
    });
}

#[test]
fn a_unit_is_not_kept_over_what_the_other_one_did_under_another_name() {
    none_is_kept(
        &[
            ("a stat r/l/z; b write r/d1/z new; a stat r/l/z; b remove r/d1/z", &["entity not found", "3 bytes"]),
            ("a read r/l/z; b rename r/d1/f r/d1/z; a read r/l/z; b rename r/d1/z r/d1/f", &["entity not found", "f"]),
            (
                "a stat r/ll/s/n; b rename r/d1/s r/d1/t; a stat r/ll/s/n; b rename r/d1/t r/d1/s",
                &["1 bytes", "entity not found"],
            ),
            (
                "a stat r/l/../d1/z; b write r/d1/z new; a stat r/l/../d1/z; b remove r/d1/z",
                &["entity not found", "3 bytes"],
            ),
        ],
        20,
    );
}

/// The removal is let go while nothing is there, and the kernel makes it when the other unit has made the file.
#[test]
fn a_unit_is_not_kept_where_a_removal_of_the_other_one_took_its_file() {
    let orders = "b goes r/d2; both write r/l/z 0|remove ../d1/z; a mkdir r/l/../d1/z; a clear r/d1/z; b stat r/k";
    none_is_kept(&[(orders, &["", "", ""])], 60);
}

#[test]
fn a_unit_is_not_kept_over_what_the_other_one_did_after_its_look() {
    none_is_kept(
        &[
            ("a open r/d1/y; b write r/d1/y 1; a get; b write r/d1/y 0; b end; a stat r/d1/y", &["", "1", "1 bytes"]),
            (
                "a goes r/d1/s; a write ../z mine; a stat ../z; b remove r/d1/z; b end; a stat ../z; nobody works; nobody works; nobody works; nobody works; a write ../z mine; a clear ../z; b stat r/k",
                &["", "", "4 bytes", "entity not found", "", ""],
            ),
        ],
        20,
    );
}

/// What the process of a unit does after its end is of no unit.
#[test]
fn a_unit_is_not_kept_over_what_no_unit_did_beside_it() {
    none_is_kept(
        &[
            ("b end; a open r/d1/y; b write r/d1/y 1; a get; b write r/d1/y 0", &["", "1"]),
            ("b end; b write r/d1/z n; a stat r/d1/z; b remove r/d1/z", &["1 bytes"]),
        ],
        20,
    );
}

#[test]
fn a_unit_is_not_kept_where_a_link_on_its_way_was_turned_and_turned_back() {
    none_is_kept(
        &[
            (
                "b end; a read r/l/f; b remove r/l; b symlink d2 r/l; a read r/l/f; b remove r/l; b symlink d1 r/l",
                &["f", "other"],
            ),
            ("b end; b remove r/ll; b symlink d2 r/ll; a stat r/ll/f; b remove r/ll; b symlink l r/ll", &["5 bytes"]),
        ],
        20,
    );
}

/// Takes away what is at this path, once anything is.
fn takes(at: &std::path::Path) -> bool {
    std::fs::remove_file(at).or_else(|_| std::fs::remove_dir_all(at)).is_ok()
}

/// Somebody outside the run takes away what `a` made, and `a` finds nothing there. From nothing it would find it. The control: with
/// nobody who takes it away, `a` is kept.
#[test]
fn a_unit_that_misses_what_it_made_itself_is_not_kept() {
    let cases = [
        ("a write r/n mine", "a stat r/n", "r/n"),
        ("a write r/m mine; a rename r/m r/n", "a stat r/n", "r/n"),
        ("a symlink k r/n", "a stat r/n", "r/n"),
        ("a mkdir r/n; a write r/n/f mine", "a stat r/n/f", "r/n"),
        ("a mkdir r/m; a write r/m/f mine; a rename r/m r/n", "a stat r/n/f", "r/n/f"),
    ];
    let is_ran = |(makes, looks, gone): (&str, &str, &str)| {
        let orders = format!("{makes}; nobody works; nobody works; {looks}; b stat r/k");
        let scratch = project();
        run(&scratch, &orders);
        assert!(takes(&scratch.path("r/n")), "{orders}");
        assert_eq!(run(&scratch, &orders)["a"], "kept", "the control: {orders}");
        let (scratch, is_over) = (project(), AtomicBool::new(false));
        let at = scratch.path(gone);
        std::thread::scope(|scope| {
            scope.spawn(|| {
                while !is_over.load(SeqCst) && !takes(&at) {
                    std::thread::sleep(Duration::from_millis(5));
                }
            });
            run(&scratch, &orders);
            is_over.store(true, SeqCst);
        });
        let had = saw(&scratch);
        if had.last().is_none_or(|last| last != "entity not found") {
            println!("not what this is about: {orders}: {had:?}");
            return false;
        }
        takes(&scratch.path("r/n")); // all as before the run, so that only the gap can start it
        assert_eq!(run(&scratch, &orders)["a"], "ran", "it is kept with what it does not see again: {orders}: {had:?}");
        true
    };
    for case in cases {
        assert!((0..20).any(|_| is_ran(case)), "it always found what it had made, so this shows nothing: {case:?}");
    }
}

/// Both make a file and take it away while the other one is there. Side by side again they would race again, in each run. So the next run
/// lets each of them run alone, and the one after it keeps them.
#[test]
fn two_units_that_raced_run_apart_in_the_next_run_and_are_kept_in_the_one_after_it() {
    let looks = "both stat r/n|stat r/n";
    let orders = format!("{looks}; a write r/n 1; a remove r/n; b write r/n 1; b remove r/n; both stat r/k|stat r/k");
    let words = |runs: &BTreeMap<String, String>| runs.values().cloned().collect::<Vec<_>>();
    let rests = |_| {
        let scratch = project();
        assert_eq!(words(&run(&scratch, &orders)), ["ran", "ran"]);
        if words(&run(&scratch, &orders)) != ["ran", "ran"] {
            println!("one of them came too late to race");
            return false;
        }
        assert_eq!(words(&run(&scratch, &orders)), ["kept", "kept"], "they ran side by side again");
        true
    };
    assert!((0..20).any(rests), "the two never raced, so this shows nothing");
}

/// The link leads elsewhere after the run, to where the unit makes its file behind its look.
#[test]
fn a_unit_is_not_kept_where_a_link_leads_now_to_what_it_makes_after_its_look() {
    let orders = "a read r/l/m; a write r/d2/m 1; a read r/l/m; a remove r/d2/m; b stat r/k";
    let scratch = project();
    run(&scratch, orders);
    assert_eq!(saw(&scratch)[2], "entity not found");
    assert_eq!(run(&scratch, orders)["a"], "kept", "the control: the link leads where it led");
    std::fs::remove_file(scratch.path("r/l")).unwrap();
    symlink("d2", scratch.path("r/l")).unwrap();
    assert_eq!(run(&scratch, orders)["a"], "ran");
}
