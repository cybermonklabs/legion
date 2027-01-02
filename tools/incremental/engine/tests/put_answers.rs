//! What the plug-in says before the run puts an output back ([`incremental::plugin::Plugin::before_put`]): the run and the
//! status do the same with it.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, Now, status};
use incremental::message::{Claim, PutAnswer, Step, ToPut, Unplaced, Use};
use std::cell::Cell;
use std::collections::BTreeMap;
use std::sync::Mutex;

/// The notes that the engine said, in all tests of this file.
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());

fn told(text: &str) {
    TOLD.lock().unwrap().push(text.to_owned());
}

fn times_told(text: &str) -> usize {
    incremental::aside::tell_by(told);
    TOLD.lock().unwrap().iter().filter(|one| *one == text).count()
}

/// What the status says of each unit, as `unit: Now`.
fn now(scratch: &Scratch, plugin: &mut Closures) -> BTreeMap<String, Now> {
    status(&mut scratch.engine(plugin), &[]).unwrap()
}

/// `make` writes `a.txt`, `b.txt` and `c.txt`, its outputs `a`, `b` and `c`.
fn three(scratch: &Scratch) -> Closures<'_> {
    let run = |name: &str| {
        for one in ["a", "b", "c"] {
            scratch.write(&format!("{one}.txt"), &format!("{one} made"));
        }
        let ran = with_path(with_path(done(name, Vec::new()), "a", "a.txt"), "b", "b.txt");
        with_path(ran, "c", "c.txt")
    };
    Closures::new(vec![unit("make")], |_, asked| yes(asked), run)
}

fn mine(scratch: &Scratch, names: &[&str]) {
    for one in names {
        scratch.write(&format!("{one}.txt"), &format!("{one} mine"));
    }
}

fn is_refused(unplaced: &Unplaced) -> bool {
    unplaced.output == "b"
        && unplaced.step == Step::Refused
        && unplaced.error == "b.txt holds my work"
        && unplaced.path.ends_with("b.txt")
}

#[test]
fn a_unit_whose_outputs_are_all_in_place_asks_nothing() {
    let scratch = Scratch::new();
    let mut plugin = three(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    let said = now(&scratch, &mut plugin);
    assert!(matches!(said["make"], Now::Holds(_)), "{said:?}");
    assert_eq!(scratch.drive(&mut plugin)["make"], KEPT);
    assert!(plugin.puts_asked.borrow().is_empty(), "{:?}", plugin.puts_asked.borrow());
}

/// One output that the plug-in refuses puts none back: the first, which comes before it, stays as it is too.
#[test]
fn a_refused_output_puts_nothing_of_the_unit_back_and_the_status_says_the_same() {
    let scratch = Scratch::new();
    let mut plugin = three(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    mine(&scratch, &["a", "b", "c"]);
    plugin.before_put = Some(Box::new(|_: &str, puts: &[ToPut]| {
        assert_eq!(scratch.read("a.txt"), "a mine", "nothing is written before the plug-in answers");
        for put in puts {
            let file = put.file.as_ref().expect("the store's file of each");
            assert_eq!(std::fs::read_to_string(file).unwrap(), format!("{} made", put.name));
        }
        let answer = |name: &str| match name {
            "b" => PutAnswer::Refuse("b.txt holds my work".to_owned()),
            _ => PutAnswer::Put,
        };
        puts.iter().map(|put| answer(&put.name)).collect()
    }));
    let said = now(&scratch, &mut plugin);
    assert!(matches!(&said["make"], Now::Unplaced(unplaced) if is_refused(unplaced)), "{said:?}");
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(&ends["make"], End::Unplaced(unplaced) if is_refused(unplaced)), "{ends:?}");
    for one in ["a", "b", "c"] {
        assert_eq!(scratch.read(&format!("{one}.txt")), format!("{one} mine"));
    }
    let asked = plugin.puts_asked.borrow();
    assert!(asked.iter().all(|(unit, names)| unit == "make" && names == &["a", "b", "c"]), "{asked:?}");
    assert_eq!(asked.len(), 2, "once by the status and once by the run: {asked:?}");
}

/// Where the plug-in leaves each output that is not in its place, the unit is kept, and its note is said once in each run.
/// The next run asks again.
#[test]
fn a_unit_whose_every_output_to_put_back_is_left_is_kept_in_the_status_and_the_run() {
    let scratch = Scratch::new();
    let mut plugin = three(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    mine(&scratch, &["a"]);
    let note = "a.txt is left as it is, as the first test of left notes";
    plugin.before_put =
        Some(Box::new(move |_: &str, puts: &[ToPut]| puts.iter().map(|_| PutAnswer::Leave(note.to_owned())).collect()));
    let before = times_told(note);
    let said = now(&scratch, &mut plugin);
    assert!(matches!(said["make"], Now::Holds(_)), "{said:?}");
    for _ in 0..2 {
        assert_eq!(scratch.drive(&mut plugin)["make"], KEPT);
        assert_eq!(scratch.read("a.txt"), "a mine");
    }
    let asked = plugin.puts_asked.borrow();
    assert!(asked.iter().all(|(_, names)| names == &["a"]), "{asked:?}");
    assert_eq!(asked.len(), 3, "the status and each run ask: {asked:?}");
    assert_eq!(times_told(note) - before, 3, "once by the status and once by each run");
}

/// One output is left and another is put back: the unit is restored, and the left one is asked about again.
#[test]
fn a_unit_with_one_output_left_and_one_put_back_is_restored_and_asks_again_of_the_left_one() {
    let scratch = Scratch::new();
    let mut plugin = three(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    mine(&scratch, &["a", "b"]);
    let answer = |name: &str| match name {
        "a" => PutAnswer::Leave("a.txt is left as it is, beside b".to_owned()),
        _ => PutAnswer::Put,
    };
    plugin.before_put =
        Some(Box::new(move |_: &str, puts: &[ToPut]| puts.iter().map(|put| answer(&put.name)).collect()));
    let said = now(&scratch, &mut plugin);
    assert!(
        matches!(&said["make"], Now::Restores(_, names, elsewhere) if elsewhere.is_empty() && names == &["b"]),
        "{said:?}"
    );
    assert_eq!(scratch.drive(&mut plugin)["make"], RESTORED);
    assert_eq!((scratch.read("a.txt"), scratch.read("b.txt")), ("a mine".to_owned(), "b made".to_owned()));
    assert_eq!(scratch.drive(&mut plugin)["make"], KEPT);
    let asked = plugin.puts_asked.borrow();
    let names: Vec<&Vec<String>> = asked.iter().map(|(_, names)| names).collect();
    assert_eq!(names, [&vec!["a", "b"], &vec!["a", "b"], &vec!["a"]]);
}

/// Two units that leave an output with the same note: it is said once in the run.
#[test]
fn the_same_note_of_two_units_is_said_once_in_a_run() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        scratch.write(&format!("{name}.txt"), "made");
        with_path(done(name, Vec::new()), "out", &format!("{name}.txt"))
    };
    let mut plugin = Closures::new(vec![unit("one"), unit("two")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    mine(&scratch, &["one", "two"]);
    let note = "left as it is, as the note that two units share";
    plugin.before_put =
        Some(Box::new(move |_: &str, puts: &[ToPut]| puts.iter().map(|_| PutAnswer::Leave(note.to_owned())).collect()));
    let before = times_told(note);
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["one"], &ends["two"]), (&KEPT, &KEPT));
    assert_eq!(plugin.puts_asked.borrow().len(), 2);
    assert_eq!(times_told(note) - before, 1);
}

/// Nothing that the engine notes of a unit says that an output that it left is in its place: where another run works beside
/// this one and a unit is decided again, what this run settled is still so, and nothing is decided once more.
#[test]
fn a_left_output_is_no_change_when_a_unit_is_decided_again() {
    let scratch = Scratch::new();
    let again = Cell::new(true);
    let run = |name: &str| {
        scratch.write(&format!("{name}.txt"), "made");
        with_path(done(name, Vec::new()), "out", &format!("{name}.txt"))
    };
    let mut plugin = Closures::new(vec![unit("make"), unit("later")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    mine(&scratch, &["make"]);
    let note = "make.txt is left as it is, while another run works";
    plugin.before_put =
        Some(Box::new(move |_: &str, puts: &[ToPut]| puts.iter().map(|_| PutAnswer::Leave(note.to_owned())).collect()));
    let claim = |unit: &str, _: Use| match unit == "later" && again.replace(false) {
        true => Claim::Again,
        false => Claim::Mine,
    };
    plugin.claim = Some(Box::new(claim));
    let ends = scratch.drive(&mut plugin);
    assert_eq!((&ends["make"], &ends["later"]), (&KEPT, &KEPT));
    assert!(!again.get(), "later was decided again");
    assert_eq!(plugin.puts_asked.borrow().len(), 1, "{:?}", plugin.puts_asked.borrow());
}
