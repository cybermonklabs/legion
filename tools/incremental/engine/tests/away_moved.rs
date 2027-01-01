//! What the engine set aside under a name of its own ([`incremental::away`]), where somebody moves the directory in which it lies,
//! or points a link on the way to it elsewhere, before the engine decides about it: in the same engine, or after a kill and
//! before the next engine. What was at `out/f` lies in the moved directory then, under a name that begins with a dot and that no
//! person knows. It has to come back to a name that the person sees, or a line has to name the path where it lies, or a line has
//! to tell the person to look for a file named `.incremental-…`: else it is lost for the person. Each scene has a control in
//! which nothing moves, and there it comes back to its place.
//!
//! The lines are those that the engine says: where it decides itself ([`tell_beside`]), and at the start of the next engine
//! ([`Store::clean`](incremental::store::Store::clean)).
#![allow(missing_docs)]

mod common;

use common::Scratch;
use incremental::aside;
use incremental::away::{self, Expect, Outcome};
use incremental::store::tell_beside;
use std::cell::RefCell;
use std::fs;
use std::os::unix::fs::symlink;
use std::path::{Path, PathBuf};

thread_local! {
    static TOLD: RefCell<Vec<String>> = const { RefCell::new(Vec::new()) };
}

const PERSONS: &str = "what the person saved\n";

/// A scratch project, and from now on each line that the engine says of it is kept.
fn scratch() -> Scratch {
    aside::tell_by(|line| TOLD.with_borrow_mut(|told| told.push(line.to_owned())));
    TOLD.with_borrow_mut(Vec::clear);
    Scratch::new()
}

/// Each file below `dir` that holds the person's text.
fn where_it_lies(dir: &Path) -> Vec<PathBuf> {
    let mut lies = Vec::new();
    let mut dirs = vec![dir.to_owned()];
    while let Some(dir) = dirs.pop() {
        for entry in fs::read_dir(&dir).unwrap() {
            let path = entry.unwrap().path();
            let there = fs::symlink_metadata(&path).unwrap();
            if there.is_dir() {
                dirs.push(path);
            } else if there.is_file() && fs::read_to_string(&path).is_ok_and(|text| text == PERSONS) {
                lies.push(path);
            }
        }
    }
    lies.sort();
    lies
}

/// Fails where the person's file lies only under a name of the engine's own, and no line names the path where it lies or tells
/// the person to look for that name.
fn is_found_by_the_person(scratch: &Scratch, what: &str) {
    let lies = where_it_lies(scratch.dir());
    let told = TOLD.with_borrow(Clone::clone);
    let project = scratch.path("");
    let is_told = |path: &PathBuf| {
        let shown = path.strip_prefix(&project).unwrap_or(path).to_string_lossy().into_owned();
        let name = path.file_name().unwrap_or_default().to_string_lossy();
        told.iter().any(|line| line.contains(&shown) || (line.contains("look for") && line.contains(&*name)))
    };
    let is_seen = |path: &PathBuf| !path.to_string_lossy().contains(".incremental-") || is_told(path);
    println!("test note: {what}: the person's file lies at {lies:?}; the lines say {told:?}");
    assert!(lies.iter().any(is_seen), "{what}: the person's file lies at {lies:?}, and the lines say only {told:?}");
}

/// The directory of the notes of the scratch project's store.
fn notes(scratch: &Scratch) -> PathBuf {
    let notes = scratch.store().halves();
    fs::create_dir_all(&notes).unwrap();
    notes
}

/// The start of the next engine, which sees to what a killed one left.
fn next_engine(scratch: &Scratch) {
    scratch.store().clean(&scratch.path("")).unwrap();
}

/// Set aside, and then the engine is killed: the note stays, and so does what lies under the name of its own.
fn killed_after_set_aside(scratch: &Scratch, at: &str) {
    let aside = away::set_aside(&scratch.path(at), &notes(scratch), Expect::default()).unwrap();
    drop(aside);
}

/// Set aside and decided in one engine, which says a line where it lies beside its place, as the engine does. `meanwhile` comes
/// between the two.
fn set_aside_and_decided(scratch: &Scratch, meanwhile: impl FnOnce()) -> std::io::Result<Outcome> {
    let aside = away::set_aside(&scratch.path("out/f"), &notes(scratch), Expect::default()).unwrap();
    meanwhile();
    let outcome = aside.take_away();
    if let Ok(Outcome { beside: Some(beside), .. }) = &outcome {
        tell_beside(&scratch.path(""), &scratch.path("out/f"), beside);
    }
    outcome
}

#[test]
fn what_a_killed_engine_set_aside_comes_back_where_nothing_moved() {
    let scratch = scratch();
    scratch.write("out/f", PERSONS);
    killed_after_set_aside(&scratch, "out/f");
    next_engine(&scratch);
    is_found_by_the_person(&scratch, "nothing moved");
    assert_eq!(scratch.read("out/f"), PERSONS);
}

#[test]
fn what_a_killed_engine_set_aside_in_a_directory_that_moved_since_is_named() {
    let scratch = scratch();
    scratch.write("out/f", PERSONS);
    killed_after_set_aside(&scratch, "out/f");
    // The person moves the directory before the next engine.
    fs::rename(scratch.path("out"), scratch.path("out.old")).unwrap();
    next_engine(&scratch);
    is_found_by_the_person(&scratch, "out moved to out.old after a kill");
}

#[test]
fn what_a_killed_engine_set_aside_through_a_link_comes_back_where_the_link_stayed() {
    let scratch = scratch();
    scratch.write("a/f", PERSONS);
    symlink("a", scratch.path("way")).unwrap();
    killed_after_set_aside(&scratch, "way/f");
    next_engine(&scratch);
    is_found_by_the_person(&scratch, "the link stayed");
    assert_eq!(scratch.read("a/f"), PERSONS);
}

#[test]
fn what_a_killed_engine_set_aside_through_a_link_that_leads_elsewhere_since_is_named() {
    let scratch = scratch();
    scratch.write("a/f", PERSONS);
    fs::create_dir(scratch.path("b")).unwrap();
    symlink("a", scratch.path("way")).unwrap();
    killed_after_set_aside(&scratch, "way/f");
    // The person points the link to another directory before the next engine.
    fs::remove_file(scratch.path("way")).unwrap();
    symlink("b", scratch.path("way")).unwrap();
    next_engine(&scratch);
    is_found_by_the_person(&scratch, "way leads to b after a kill");
}

#[test]
fn what_is_set_aside_comes_back_where_its_directory_stays() {
    let scratch = scratch();
    scratch.write("out/f", PERSONS);
    let outcome = set_aside_and_decided(&scratch, || {});
    next_engine(&scratch);
    is_found_by_the_person(&scratch, &format!("nothing moved, outcome {outcome:?}"));
    assert_eq!(scratch.read("out/f"), PERSONS);
}

#[test]
fn what_is_set_aside_while_its_directory_moves_is_named() {
    let scratch = scratch();
    scratch.write("out/f", PERSONS);
    // The person moves the directory between the move to the name of its own and the decision.
    let outcome = set_aside_and_decided(&scratch, || fs::rename(scratch.path("out"), scratch.path("out.old")).unwrap());
    next_engine(&scratch);
    is_found_by_the_person(&scratch, &format!("out moved to out.old in the same engine, outcome {outcome:?}"));
}

/// The directory around it gets another name between the move to the name of its own and the decision. The run says which name to
/// look for, and the next engine says it once more; the one after that says nothing, as the note is gone.
#[test]
fn what_moved_on_with_its_directory_is_told_by_the_name_it_has_there() {
    let scratch = scratch();
    scratch.write("out/f", PERSONS);
    let outcome = set_aside_and_decided(&scratch, || fs::rename(scratch.path("out"), scratch.path("out.old")).unwrap());
    next_engine(&scratch);
    next_engine(&scratch);
    let told = TOLD.with_borrow(Clone::clone);
    let name = |entry: std::io::Result<fs::DirEntry>| entry.unwrap().file_name().to_string_lossy().into_owned();
    let there: Vec<String> = fs::read_dir(scratch.path("out.old")).unwrap().map(name).collect();
    assert_eq!(there.len(), 1, "{there:?}");
    assert_eq!(fs::read_to_string(scratch.path("out.old").join(&there[0])).unwrap(), PERSONS);
    assert_eq!(told.len(), 2, "{told:?}; {outcome:?}");
    let is_said = |line: &String| line.starts_with("out/f: ") && line.contains(&there[0]) && line.contains("renamed");
    assert!(
        told.iter().all(is_said),
        "LOST FILE in silence: {there:?} has a name that no line says: {told:?}; {outcome:?}"
    );
}
