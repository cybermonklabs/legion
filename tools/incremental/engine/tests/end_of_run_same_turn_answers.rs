//! Where the result that a decision picks first fails for what it saw in part of a list, the older results are compared in the
//! same turn. The plug-in is asked then only what it was not asked for the picked one. Somebody can edit between those two
//! requests: an answer from before the edit and one from after it were never there together.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::message::{Answer, Question, Ran, Seen, Unit, Used};
use serde_json::json;
use std::cell::{Cell, RefCell};

fn later() {
    std::thread::sleep(std::time::Duration::from_millis(60));
}

/// `u` sees a list with the answer to `seen` in it. It asks the plug-in for `a`, and for `c` where `seen` is `s0`. The plug-in
/// names no ground for its answers.
///
/// - A run with `seen` s0, `a` 1 and `c` 1 leaves the result R0, which asked `a` and `c`.
/// - A run with `seen` s1 and `a` 1 leaves R1, which asked `a` alone.
/// - Then `seen` is s0 again, `a` 1 and `c` 0. The newest result R1 is picked: `a` holds for it, and it saw another list. So the
///   older ones count, in the same turn. Right before the request that asks for `c`, somebody writes 2 into `a` and 1 into `c`.
///   R0 holds by `a` 1 and `c` 1, which were never there together: before the edit `c` was 0, after it `a` is 2. `u` must run.
#[test]
fn no_older_result_holds_by_answers_from_before_and_after_an_edit_where_the_picked_one_saw_another_list() {
    let scratch = Scratch::new();
    let armed = Cell::new(false);
    let a_asked = Cell::new(false);
    let edited = Cell::new(false);
    let asked_after_edit = RefCell::new(Vec::<String>::new());
    let runs = Cell::new(0);
    let names = |seen: &str| if seen == "s0" { vec!["a", "c"] } else { vec!["a"] };
    let run = |name: &str| -> Ran {
        let run = runs.replace(runs.get() + 1);
        scratch.write("out", &format!("made by run {run}"));
        let seen = scratch.read("seen");
        let asked = names(&seen).into_iter().map(|one| got(own("value", one), &scratch.read(one))).collect();
        let used = Some(Used { keys: vec![(vec![1], vec![1])], list: false });
        Ran { used, ..with_path(done(name, asked), "text", "out") }
    };
    let sees = || {
        let seen = Seen::Got(own("seen", ""), Answer::Found(scratch.read("seen")));
        Unit { sees: Some(vec![seen]), ..unit("u") }
    };
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Units(None) => value(json!([sees()])),
        Question::Own(_, one) => {
            if armed.get() {
                a_asked.set(a_asked.get() || one == "a");
                if edited.get() {
                    asked_after_edit.borrow_mut().push(one.clone());
                }
            }
            found(&scratch.read(one))
        }
        _ => yes(asked),
    };
    let mut plugin = Closures::new(Vec::new(), answer, run);
    plugin.differs = Box::new(|_| Some(vec![(vec![1], vec![1])]));
    plugin.begin = Some(Box::new(|| {
        // Right before the first request after the one that asked for `a`.
        if armed.get() && a_asked.get() && !edited.get() {
            scratch.write("a", "2");
            scratch.write("c", "1");
            edited.set(true);
        }
    }));
    let mut go = |writes: &[(&str, &str)]| {
        later();
        writes.iter().for_each(|(path, text)| scratch.write(path, text));
        scratch.drive(&mut plugin).remove("u").unwrap()
    };
    assert!(matches!(go(&[("seen", "s0"), ("a", "1"), ("c", "1")]), incremental::drive::End::Ran(..)));
    assert!(matches!(go(&[("seen", "s1")]), incremental::drive::End::Ran(..)));
    assert_eq!(runs.get(), 2);
    armed.set(true);
    let end = go(&[("seen", "s0"), ("c", "0")]);
    armed.set(false);
    let after = asked_after_edit.borrow().clone();
    assert!(edited.get(), "UNKNOWN: no request came after the one that asked for `a`: {end:?}");
    assert!(after.contains(&"c".to_owned()), "UNKNOWN: `c` was not asked after the edit: {after:?}, {end:?}");
    println!("scene run: {end:?}; asked after the edit: {after:?}; out: {}", scratch.read("out"));
    assert!(
        matches!(end, incremental::drive::End::Ran(..)),
        "WRONG KEEP: `u` ended as {end:?} by R0 (out: {}), with `a` 1 from the request before the edit and `c` 1 from the one \
         after it; asked after the edit: {after:?}",
        scratch.read("out")
    );
    // The next run sees `a` 2 and runs it, whatever this one did.
    let next = go(&[]);
    println!("next run: {next:?}");
}
