//! What a unit keeps beside its results that no result need name ([`Unit::leaves`]), such as a lock that a run which keeps
//! nothing leaves as it is. The engine never takes it away only because the result that it puts back has none there: not as it
//! puts a result back, nor in a collection of what a unit that the project still has left. An output of another result goes as
//! before, a result that has the path as its output puts it back, and a unit that the project no longer has keeps nothing.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{self, End};
use incremental::message::{Asked, Question, Ran, Unit};
use serde_json::json;
use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::Path;

/// `make` reads `which`, words such as `a lock`. Its run takes away each file in `out` but those named `lock`, and each
/// directory that is empty then. It writes the text to `out/<first word>`, or, where that word ends with a slash, to
/// `out/<name>/x` and `out/<name>/lock`, a directory that is its output. With the word `lock` it also writes `out/lock` and
/// names it as an output: the lock of a result that keeps one. Without it, `out/lock` stays as it lies.
fn run(scratch: &Scratch, name: &str) -> Ran {
    if name != "make" {
        return done(name, Vec::new());
    }
    let text = scratch.read("which");
    take_away_all_but_locks(&scratch.path("out"));
    let first = text.split(' ').next().unwrap();
    let mut ran = done(name, vec![Asked::Alone(file("which"))]);
    if let Some(dir) = first.strip_suffix('/') {
        scratch.write(&format!("out/{dir}/x"), &text);
        scratch.write(&format!("out/{dir}/lock"), &text);
        ran = with_path(ran, dir, &format!("out/{dir}"));
    } else {
        scratch.write(&format!("out/{first}"), &text);
        ran = with_path(ran, first, &format!("out/{first}"));
    }
    if text.split(' ').any(|word| word == "lock") {
        scratch.write("out/lock", &text);
        ran = with_path(ran, "lock", "out/lock");
    }
    ran
}

fn take_away_all_but_locks(dir: &Path) {
    for entry in fs::read_dir(dir).unwrap() {
        let path = entry.unwrap().path();
        if path.is_dir() {
            take_away_all_but_locks(&path);
            if fs::read_dir(&path).unwrap().next().is_none() {
                fs::remove_dir(&path).unwrap();
            }
        } else if path.file_name().unwrap() != "lock" {
            fs::remove_file(&path).unwrap();
        }
    }
}

fn make(leaves: &[&str]) -> Unit {
    Unit { leaves: leaves.iter().map(|path| (*path).into()).collect(), ..unit("make") }
}

/// `make` once with this `which`, and how it ended.
fn drive(scratch: &Scratch, which: &str, leaves: &[&str]) -> End {
    fs::create_dir_all(scratch.path("out")).unwrap();
    scratch.write("which", which);
    let mut plugin = Closures::new(vec![make(leaves)], |_, asked| yes(asked), |name| run(scratch, name));
    let mut ends: BTreeMap<String, End> = scratch.drive(&mut plugin);
    ends.remove("make").unwrap()
}

/// These in turn, each with what `out` holds after it: a run, a run without a lock, and the two results put back in turn.
fn scene(leaves: &[&str], whiches: &[&str]) -> (Scratch, Vec<(End, Vec<String>)>) {
    let scratch = Scratch::new();
    let mut seen = Vec::new();
    for which in whiches {
        let end = drive(&scratch, which, leaves);
        seen.push((end, names(&scratch.path("out"))));
    }
    (scratch, seen)
}

/// `a lock` runs, `b` runs beside its lock, `a lock` comes back, and then `b` comes back. That one has no `out/lock`, which `a
/// lock` had: without `leaves` the engine takes it away as left by `a lock`. With it the lock stays, and `out/a`, which `leaves`
/// does not name, still goes.
#[test]
fn a_file_that_the_unit_leaves_stays_where_the_result_put_back_has_none() {
    let whiches = ["a lock", "b", "a lock", "b"];
    let (scratch, seen) = scene(&["out/lock"], &whiches);
    let ends: Vec<&End> = seen.iter().map(|(end, _)| end).collect();
    assert!(matches!(ends[2], End::Restored(_)) && matches!(ends[3], End::Restored(_)), "{seen:?}");
    assert_eq!(seen[3].1, ["b", "lock"], "{seen:?}");
    assert_eq!(scratch.read("out/lock"), "a lock");

    // The control: the same without `leaves`.
    let (scratch, seen) = scene(&[], &whiches);
    assert!(matches!(seen[3].0, End::Restored(_)), "{seen:?}");
    assert_eq!(seen[3].1, ["b"], "{seen:?}");
    assert!(!scratch.path("out/lock").exists());
}

/// A result that has the path as its output puts it back: `a lock` comes back over the lock of `c lock`.
#[test]
fn a_result_that_has_the_path_as_its_output_puts_it_back() {
    let (scratch, seen) = scene(&["out/lock"], &["a lock", "c lock", "a lock"]);
    assert!(matches!(seen[2].0, End::Restored(_)), "{seen:?}");
    assert_eq!(seen[2].1, ["a", "lock"], "{seen:?}");
    assert_eq!(scratch.read("out/lock"), "a lock");
}

/// `d/` has the directory `out/d` as its output, with `out/d/lock` in it. Where `b` comes back, the directory that `d/` left
/// goes as a whole without `leaves`. With `out/d/lock` in them, that file is no leftover, and a directory goes only together with
/// all that is in it: all of it stays.
#[test]
fn a_file_that_the_unit_leaves_in_a_directory_of_another_result_stays() {
    let whiches = ["d/", "b", "d/", "b"];
    let (scratch, seen) = scene(&["out/d/lock"], &whiches);
    assert!(matches!(seen[3].0, End::Restored(_)), "{seen:?}");
    assert_eq!(seen[3].1, ["b", "d"], "{seen:?}");
    assert_eq!(names(&scratch.path("out/d")), ["lock", "x"]);
    assert_eq!(scratch.read("out/d/lock"), "d/");

    let (scratch, seen) = scene(&[], &whiches);
    assert_eq!(seen[3].1, ["b"], "{seen:?}");
    assert!(!scratch.path("out/d").exists());
}

/// A collection of what units that the project no longer has left (`clear_gone`) takes nothing away that a unit the project
/// lists names in `leaves`; of a unit that it no longer lists, `out/lock` goes as left like any output.
#[test]
fn a_unit_that_the_project_no_longer_has_keeps_nothing() {
    for listed in [true, false] {
        let (scratch, _) = scene(&["out/lock"], &["a lock", "b"]);
        scratch.write("which", "b");
        let units = if listed { vec![make(&["out/lock"])] } else { vec![unit("other")] };
        let mut plugin = Closures::new(units, |_, asked| yes(asked), |name| run(&scratch, name));
        let mut engine = scratch.engine(&mut plugin);
        drive::drive(&mut engine, &[], 1).unwrap();
        engine.clear_gone(&BTreeSet::from(["make".to_owned()])).unwrap();
        drop(engine);
        let lock = scratch.path("out/lock");
        assert_eq!(lock.exists(), listed, "listed: {listed}, out holds {:?}", names(&scratch.path("out")));
    }
}

/// As the first case, where `maker` makes `make` and each of `first` and `last`, which come before and after it, makes a unit
/// of its own: what `make` leaves holds whichever listing comes after it, and a listing again of `maker`.
#[test]
fn a_file_that_a_made_unit_leaves_stays_beside_the_listings_of_other_makers() {
    for leaves in [&["out/lock"][..], &[]] {
        let scratch = Scratch::new();
        fs::create_dir_all(scratch.path("out")).unwrap();
        let maker = |name: &str| Unit { makes: true, ..unit(name) };
        for which in ["a lock", "b", "a lock", "b"] {
            scratch.write("which", which);
            let units = vec![maker("first"), maker("maker"), maker("last")];
            let answer = |_: Option<&str>, asked: &Question| match asked {
                Question::Units(Some(of)) if of == "maker" => value(json!([make(leaves)])),
                Question::Units(Some(of)) => value(json!([unit(&format!("{of}@x"))])),
                _ => yes(asked),
            };
            let mut plugin = Closures::new(units, answer, |name| run(&scratch, name));
            let ends: BTreeMap<String, End> = scratch.drive(&mut plugin);
            assert!(ends.contains_key("make") && ends.contains_key("last@x"), "{which}: {ends:?}");
        }
        assert_eq!(
            scratch.path("out/lock").exists(),
            !leaves.is_empty(),
            "leaves {leaves:?}: {:?}",
            names(&scratch.path("out"))
        );
    }
}
