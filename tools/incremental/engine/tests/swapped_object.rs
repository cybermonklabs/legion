//! A cache that links its objects into several places, and a checkout of another version from it while a unit runs: the object of
//! that version takes the place of the file that the unit read.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Question};
use serde_json::json;
use std::cell::Cell;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::thread::sleep;
use std::time::Duration;

/// Long enough that what was written before has an older time than what comes now.
fn later() {
    sleep(Duration::from_millis(60));
}

/// Puts this object of the cache at the path, as a checkout does: a link beside it, and then in its place.
fn checks_out(scratch: &Scratch, object: &str, path: &str) {
    fs::hard_link(scratch.path(&format!("cache/{object}")), scratch.path("next")).unwrap();
    fs::rename(scratch.path("next"), scratch.path(path)).unwrap();
}

/// `a` reads `one` and then `b` reads `two`, which are links to objects of a cache. While `b` runs, somebody checks out the version
/// in which `two` has the content that `one` has here. The engine read that object already, for the record of `a`. What `b` made
/// rests on `2`, so the next run starts it. Where the object of `two` only gets a link elsewhere, `b` is kept. The engine has to
/// know before that run what `b` reads, since nothing else tells what the file was then.
#[test]
fn an_object_that_takes_the_place_of_a_file_while_its_unit_runs_keeps_no_unit() {
    for is_swapped in [true, false] {
        let scratch = Scratch::new();
        for (object, path) in [("1", "one"), ("2", "two")] {
            let at = format!("cache/{object}");
            scratch.write(&at, object);
            fs::set_permissions(scratch.path(&at), fs::Permissions::from_mode(0o444)).unwrap();
            fs::hard_link(scratch.path(&at), scratch.path(path)).unwrap();
        }
        later();
        let is_first = Cell::new(true);
        let run = |name: &str| {
            let path = if name == "a" { "one" } else { "two" };
            let read = scratch.read(path);
            later();
            if name == "b" && is_first.replace(false) {
                let to = if is_swapped { "two" } else { "elsewhere" };
                checks_out(&scratch, if is_swapped { "1" } else { "2" }, to);
            }
            later();
            let out = format!("out/{name}");
            scratch.write(&out, &read);
            with_path(done(name, vec![Asked::Alone(file(path))]), "text", &out)
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(name) if name == "b" && !is_swapped => value(json!({"asks": [file("two")]})),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(vec![unit("a"), needs("b", &["a"])], answer, run);
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["b"], End::Ran(..)), "UNKNOWN: {ends:?}");
        assert_eq!(scratch.read("out/b"), "2", "UNKNOWN: the checkout came before the unit read the file");
        later();
        let ends = scratch.drive(&mut plugin);
        let now = scratch.read("two");
        assert_eq!(
            scratch.read("out/b"),
            now,
            "a run from nothing makes this of `two`; swapped: {is_swapped}: {ends:?}"
        );
        assert_eq!(ends["b"] == KEPT, !is_swapped, "swapped: {is_swapped}: {ends:?}");
        assert_eq!(ends["a"], KEPT, "swapped: {is_swapped}: {ends:?}");
    }
}

/// `b` reads `two`, a link to an object of a cache, and the engine knows that before the run. While `b` runs, somebody puts another
/// file at `two`, `b` reads that, and then somebody checks out the object of `two` again. The other file is the object of another
/// version, or a file that anybody may write, put in place by a rename. So `two` is the file of before, with as many names, and only
/// the time of its last change moved. What `b` made rests on the other file, so the next run starts it.
#[test]
fn another_file_at_the_place_of_an_object_while_its_unit_runs_keeps_no_unit() {
    for other in ["writable", "object"] {
        let scratch = Scratch::new();
        for (object, path) in [("1", "one"), ("2", "two")] {
            let at = format!("cache/{object}");
            scratch.write(&at, object);
            fs::set_permissions(scratch.path(&at), fs::Permissions::from_mode(0o444)).unwrap();
            fs::hard_link(scratch.path(&at), scratch.path(path)).unwrap();
        }
        later();
        let is_first = Cell::new(true);
        let run = |name: &str| {
            let is_first = is_first.replace(false);
            if is_first {
                later();
                if other == "object" {
                    checks_out(&scratch, "1", "two");
                } else {
                    scratch.write("next", "mine");
                    fs::rename(scratch.path("next"), scratch.path("two")).unwrap();
                }
            }
            let read = scratch.read("two");
            if is_first {
                later();
                checks_out(&scratch, "2", "two");
                later();
            }
            scratch.write("out/b", &read);
            with_path(done(name, vec![Asked::Alone(file("two"))]), "text", "out/b")
        };
        let answer = |_: Option<&str>, asked: &Question| match asked {
            Question::Asks(_) => value(json!({"asks": [file("two")]})),
            _ => yes(asked),
        };
        let mut plugin = Closures::new(vec![unit("b")], answer, run);
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["b"], End::Ran(..)), "UNKNOWN: {ends:?}");
        assert_ne!(scratch.read("out/b"), "2", "UNKNOWN: the unit did not read the other file");
        later();
        let ends = scratch.drive(&mut plugin);
        assert_eq!(
            scratch.read("out/b"),
            scratch.read("two"),
            "a run from nothing makes this of `two`; {other}: {ends:?}"
        );
    }
}
