//! A result that the user gave, which no run made: it holds as long as all that the unit names is as it was then.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asks, Complete, Observer, Question};
use serde_json::json;
use std::cell::Cell;
use std::fs;

#[test]
fn a_given_result_holds_until_an_input_changes_and_a_run_takes_its_place() {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    scratch.write("out", "made by hand");
    let (is_given, runs) = (Cell::new(true), Cell::new(0));
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(json!(Asks { asks: vec![file("in")], complete: Complete::Yes })),
        _ => yes(asked),
    };
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        if is_given.get() {
            ran.observed_by = Some(Observer::User);
        } else {
            runs.set(runs.get() + 1);
            scratch.write("out", &format!("made of {}", scratch.read("in")));
        }
        with_path(ran, "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    let of = |scratch: &Scratch| scratch.store().records("u").first().map(|one| (one.observed_by, one.at_ms));
    let (by, at) = of(&scratch).unwrap();
    assert_eq!(by, Some(Observer::User), "the file of the record says who gave it");
    is_given.set(false);
    assert_eq!(scratch.drive(&mut plugin)["u"], End::Kept(Observer::User));
    fs::remove_file(scratch.path("out")).unwrap();
    assert_eq!(scratch.drive(&mut plugin)["u"], End::Restored(Observer::User));
    assert_eq!((runs.get(), scratch.read("out").as_str()), (0, "made by hand"));
    assert_eq!(of(&scratch), Some((Some(Observer::User), at)), "a keep makes no record of a run out of it");

    scratch.write("in", "2");
    assert!(matches!(scratch.drive(&mut plugin)["u"], End::Ran(..)));
    assert_eq!((runs.get(), scratch.read("out").as_str()), (1, "made of 2"));
    assert_eq!(of(&scratch).unwrap().0, Some(Observer::PlugIn), "the first run takes its place");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
}
