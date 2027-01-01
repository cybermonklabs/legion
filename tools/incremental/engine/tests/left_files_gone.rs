//! The files of a unit that the project does not have any more (`Engine::clear_gone`), where one of them can't be taken from
//! its place: it stays with a line, and the others go.
#![allow(missing_docs)]

mod common;

use common::*;
use std::collections::BTreeSet;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::sync::Mutex;

static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());

/// `gone` made `a/f0` to `a/f4` and `b/f`, and `b` can't be changed now. The files in `a` go, and a line names `b/f`.
#[test]
fn a_file_of_a_unit_that_is_gone_that_can_not_be_taken_away_keeps_none_of_the_others_from_going() {
    incremental::aside::tell_by(|line| TOLD.lock().unwrap().push(line.to_owned()));
    let scratch = Scratch::new();
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        let paths: Vec<String> = match name {
            "gone" => (0..5).map(|n| format!("a/f{n}")).chain(["b/f".to_owned()]).collect(),
            _ => vec!["stays".to_owned()],
        };
        for path in paths {
            scratch.write(&path, &format!("{name} {path}"));
            ran = with_path(ran, &path, &path);
        }
        ran
    };
    for name in ["stays", "gone"] {
        scratch.drive(&mut Closures::new(vec![unit(name)], |_, asked| yes(asked), run));
    }
    let mut plugin = Closures::new(vec![unit("stays")], |_, asked| yes(asked), run);
    let mut engine = scratch.engine(&mut plugin);
    fs::set_permissions(scratch.path("b"), fs::Permissions::from_mode(0o555)).unwrap();
    let can_write = fs::write(scratch.path("b/probe"), "").is_ok();
    TOLD.lock().unwrap().clear();
    let went = if can_write { None } else { Some(engine.clear_gone(&BTreeSet::from(["gone".to_owned()]))) };
    fs::set_permissions(scratch.path("b"), fs::Permissions::from_mode(0o755)).unwrap();
    assert!(!can_write, "UNKNOWN: this user can write in a directory that nobody may write in");
    let went = went.unwrap();
    let told = TOLD.lock().unwrap().clone();
    let (in_a, in_b) = (names(&scratch.path("a")), names(&scratch.path("b")));
    assert!(
        matches!(went, Ok(5)) && in_a.is_empty(),
        "--> the files in a did not go though only b/f can't be taken away: it says {went:?}; in a: {in_a:?}; in b: {in_b:?}; \
         lines: {told:?}"
    );
    assert_eq!(in_b, ["f"], "b/f stays where it is");
    assert!(
        told.iter().any(|line| line.starts_with("b/f, which a result of gone left, stays: ")),
        "--> b/f stays and no line names it: {told:?}"
    );
}
