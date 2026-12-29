//! A directory on the way to an input that only got an entry while a unit ran is the same one as before, and one that was away
//! for a while may have been another one.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::clock::TICK;
use incremental::drive::End;
use incremental::message::{Asked, Asks, Complete, Question};
use incremental::world::{Moment, Since, World};
use serde_json::json;
use std::ffi::CString;
use std::fs;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::symlink;
use std::path::Path;
use std::thread::sleep;
use std::time::SystemTime;

/// What someone does to the project while a unit runs.
type Does = fn(&Path);

fn moved(root: &Path, from: &str, to: &str) {
    fs::rename(root.join(from), root.join(to)).unwrap();
}

/// New entries in the root and in each directory on the way, as a unit makes them that writes its plots into the project.
fn entries(root: &Path) {
    for dir in ["plots", "data/made", "data/raw/made"] {
        fs::create_dir(root.join(dir)).unwrap();
    }
}

/// `data` is another directory for a while. The new entries give it the times that they would give it anyhow.
fn away_and_back(root: &Path) {
    moved(root, "data", "aside");
    moved(root, "other", "data");
    moved(root, "data", "other");
    moved(root, "aside", "data");
    entries(root);
}

fn deeper_away_and_back(root: &Path) {
    moved(root, "data/raw", "data/aside");
    moved(root, "other/raw", "data/raw");
    moved(root, "data/raw", "other/raw");
    moved(root, "data/aside", "data/raw");
    entries(root);
}

/// Both change places at once, so that no name is ever missing.
fn exchanged_and_back(root: &Path) {
    let name = |of: &str| CString::new(root.join(of).as_os_str().as_bytes()).unwrap();
    for _ in 0..2 {
        let (one, two) = (name("data"), name("other"));
        // SAFETY: both names end with a zero and live until the call returns.
        let done = unsafe {
            libc::renameat2(libc::AT_FDCWD, one.as_ptr(), libc::AT_FDCWD, two.as_ptr(), libc::RENAME_EXCHANGE)
        };
        assert_eq!(done, 0);
    }
    entries(root);
}

fn project() -> Scratch {
    let scratch = Scratch::new();
    scratch.write("data/raw/in", "1");
    scratch.write("other/raw/in", "2");
    symlink("data", scratch.path("link")).unwrap();
    sleep(2 * TICK);
    scratch
}

/// How the input is since a moment, where the way to it was looked after since then, or where nobody did.
fn since(path: &str, is_looked_after: bool, does: Does) -> Since {
    let scratch = project();
    let (world, question, at) = (World::new(scratch.path("")), file(path), Moment::now(SystemTime::now()));
    if is_looked_after {
        world.watch_way(&question, at);
    }
    sleep(2 * TICK);
    does(&scratch.path(""));
    world.since(&question, at, true)
}

#[test]
fn entries_on_the_way_are_no_doubt() {
    for path in ["data/raw/in", "link/raw/in"] {
        assert_eq!(since(path, true, entries), Since::Same, "{path}");
        assert_eq!(since(path, false, entries), Since::CannotTell, "{path}: the times alone tell this much");
    }
}

#[test]
fn a_directory_that_was_away_for_a_while_is_a_doubt() {
    let cases: [(&str, Does); 3] =
        [("away and back", away_and_back), ("deeper", deeper_away_and_back), ("exchanged", exchanged_and_back)];
    for path in ["data/raw/in", "link/raw/in"] {
        for (name, does) in cases {
            assert_eq!(since(path, true, does), Since::CannotTell, "{name}: {path}");
        }
    }
}

#[test]
fn what_happened_before_the_notices_began_is_a_doubt() {
    let scratch = project();
    let (world, question, at) = (World::new(scratch.path("")), file("data/raw/in"), Moment::now(SystemTime::now()));
    sleep(2 * TICK);
    away_and_back(&scratch.path(""));
    world.watch_way(&question, at);
    assert_eq!(world.since(&question, at, true), Since::CannotTell, "it moved before anybody looked after it");
    sleep(2 * TICK);
    let later = Moment::now(SystemTime::now());
    sleep(2 * TICK);
    fs::create_dir(scratch.path("more")).unwrap();
    fs::create_dir(scratch.path("data/more")).unwrap();
    world.watch_way(&question, later);
    assert_eq!(world.since(&question, later, true), Since::Same, "since then it only got entries");
}

#[test]
fn a_directory_that_moved_is_looked_after_anew() {
    let scratch = project();
    let (world, question) = (World::new(scratch.path("")), file("data/raw/in"));
    let now = || {
        sleep(2 * TICK);
        let at = Moment::now(SystemTime::now());
        world.watch_way(&question, at);
        sleep(2 * TICK);
        at
    };
    let first = now();
    away_and_back(&scratch.path(""));
    assert_eq!(world.since(&question, first, true), Since::CannotTell);
    let second = now();
    fs::create_dir(scratch.path("more")).unwrap();
    fs::create_dir(scratch.path("data/more")).unwrap();
    assert_eq!(world.since(&question, second, true), Since::Same);
    let third = now();
    moved(&scratch.path(""), "data", "aside");
    moved(&scratch.path(""), "aside", "data");
    fs::create_dir(scratch.path("data/again")).unwrap();
    assert_eq!(world.since(&question, third, true), Since::CannotTell);
}

/// The ends of two runs of a unit that reads its input, where `does` happens in the first one before it reads, and `after` it.
fn second_run(does: Does, after: Does) -> (End, String) {
    let scratch = project();
    let answer = |_: Option<&str>, asked: &Question| match asked {
        Question::Asks(_) => value(json!(Asks { asks: vec![file("data/raw/in")], complete: Complete::Yes })),
        _ => yes(asked),
    };
    let run = |name: &str| {
        if !scratch.path("plots").exists() {
            does(&scratch.path(""));
        }
        let text = scratch.read("data/raw/in");
        if !scratch.path("plots").exists() {
            after(&scratch.path(""));
        }
        scratch.write("out", &text);
        with_path(done(name, vec![Asked::Alone(file("data/raw/in"))]), "text", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], answer, run);
    scratch.drive(&mut plugin);
    sleep(2 * TICK);
    let end = scratch.drive(&mut plugin).remove("u").unwrap();
    (end, scratch.read("out"))
}

#[test]
fn a_unit_that_makes_entries_on_the_way_is_kept() {
    let (end, out) = second_run(|_| {}, entries);
    assert_eq!((end, out.as_str()), (KEPT, "1"));
}

#[test]
fn a_unit_that_read_from_another_directory_runs_again() {
    let another = |root: &Path| {
        moved(root, "data", "aside");
        moved(root, "other", "data");
    };
    let back = |root: &Path| {
        moved(root, "data", "other");
        moved(root, "aside", "data");
        entries(root);
    };
    let (end, out) = second_run(another, back);
    assert_eq!(out, "1", "the first run read 2: {end:?}");
    assert_ne!(end, KEPT);
}
