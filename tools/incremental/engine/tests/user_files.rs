//! What the engine may remove where it puts an output back. A directory at the place of an output that is a file or a
//! link is only ever one that somebody wrote there without the engine: `build` makes the tree of a content beside the
//! output and renames it in, never at the place itself. Such a directory stays, with everything in it, and the unit has
//! no result. The one directory that goes is the unit's own: a record of it has that directory for that output, and
//! what stands there is that directory, each entry and its bytes, as after a run that made the output a directory and a
//! later one that made it a file.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, Ran};
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::symlink;
use std::thread::sleep;
use std::time::Duration;

/// Settles all units again, with the time that a change needs to be seen.
fn again(scratch: &Scratch, plugin: &mut Closures) -> BTreeMap<String, End> {
    sleep(Duration::from_millis(60));
    scratch.drive(plugin)
}

/// A unit that is done, asked these questions and made these outputs, each at its own name.
fn made(name: &str, asked: &[&str], outputs: &[&str]) -> Ran {
    let ran = done(name, asked.iter().map(|path| Asked::Alone(file(path))).collect());
    outputs.iter().fold(ran, |ran, path| with_path(ran, path, path))
}

/// Takes away whatever stands at `path`: a file, a link or a directory.
fn clear(scratch: &Scratch, path: &str) {
    let at = scratch.path(path);
    match fs::symlink_metadata(&at) {
        Ok(there) if there.is_dir() => fs::remove_dir_all(&at).unwrap(),
        Ok(_) => fs::remove_file(&at).unwrap(),
        Err(_) => {}
    }
}

/// Whether the unit has no result because an output of it could not be put in its place, for a reason with these words.
fn unplaced_with(end: &End, words: &str) -> bool {
    matches!(end, End::Unplaced(unplaced) if unplaced.to_string().contains(words))
}

/// The files of the user's that a directory holds: one at its top, one below a directory, and a link.
fn the_users_files(scratch: &Scratch, at: &str) {
    clear(scratch, at);
    scratch.write(&format!("{at}/keep.txt"), "a file of the user's\n");
    scratch.write(&format!("{at}/below/deeper.txt"), "a file of the user's, one directory down\n");
    symlink("../a.txt", scratch.path(&format!("{at}/to"))).unwrap();
}

/// Each of those files, as it is now, with the link by where it leads.
fn what_is_left(scratch: &Scratch, at: &str) -> Vec<String> {
    let read = |path: &str| fs::read_to_string(scratch.path(path)).unwrap_or_else(|error| format!("{error}"));
    let link = fs::read_link(scratch.path(&format!("{at}/to")));
    vec![
        read(&format!("{at}/keep.txt")),
        read(&format!("{at}/below/deeper.txt")),
        link.map_or_else(|error| format!("{error}"), |to| to.display().to_string()),
        read("a.txt"),
    ]
}

/// `f` makes the file `f.txt`. Where a directory with files of the user's stands in its place, the run puts nothing
/// there: `f` has no result, says that its output can not be put back because its place is a directory, and every file
/// of the user's is still there, the one below a directory and the link with it.
#[test]
fn a_directory_that_the_unit_did_not_write_stays_and_the_unit_has_no_result() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        clear(&scratch, "f.txt");
        scratch.write("f.txt", &scratch.read("a.txt"));
        made(name, &["a.txt"], &["f.txt"])
    };
    let mut plugin = Closures::new(vec![unit("f")], |_, asked| yes(asked), run);
    scratch.write("a.txt", "one");
    runs_then_keeps(&scratch, &mut plugin);

    the_users_files(&scratch, "f.txt");
    let held = what_is_left(&scratch, "f.txt");
    let ends = again(&scratch, &mut plugin);
    assert!(unplaced_with(&ends["f"], "Is a directory"), "{ends:?}");
    assert!(unplaced_with(&ends["f"], &scratch.path("f.txt").display().to_string()), "{ends:?}");
    assert!(scratch.path("f.txt").is_dir(), "the directory of the user's is gone");
    assert_eq!(what_is_left(&scratch, "f.txt"), held);

    // It says the same as often as it is asked, and still nothing is removed.
    let ends = again(&scratch, &mut plugin);
    assert!(unplaced_with(&ends["f"], "Is a directory"), "{ends:?}");
    assert_eq!(what_is_left(&scratch, "f.txt"), held);
}

/// `d` makes `out`: a directory while `a.txt` says so, and a file after. Where the directory of its first run stands
/// there again, the file of its last one comes back over it: that directory is the unit's own, and a record of it has
/// it with each entry and its bytes.
#[test]
fn the_unit_s_own_directory_goes_when_a_file_of_a_later_run_of_it_comes_back() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        clear(&scratch, "out");
        if scratch.read("a.txt") == "a directory" {
            scratch.write("out/x", "what the first run wrote\n");
        } else {
            scratch.write("out", "what the second run wrote\n");
        }
        made(name, &["a.txt"], &["out"])
    };
    let mut plugin = Closures::new(vec![unit("d")], |_, asked| yes(asked), run);
    scratch.write("a.txt", "a directory");
    runs_then_keeps(&scratch, &mut plugin);
    assert!(scratch.path("out").is_dir());

    before_a_load();
    scratch.write("a.txt", "a file");
    let ends = again(&scratch, &mut plugin);
    assert!(matches!(ends["d"], End::Ran(..)), "{ends:?}");
    assert_eq!(scratch.read("out"), "what the second run wrote\n");

    // The directory of the first run, as that run wrote it, by hand in the place of the file of the second one.
    clear(&scratch, "out");
    scratch.write("out/x", "what the first run wrote\n");
    let ends = again(&scratch, &mut plugin);
    assert_eq!(ends["d"], RESTORED, "{ends:?}");
    assert_eq!(scratch.read("out"), "what the second run wrote\n");
    assert!(!scratch.path("out/x").exists());
}

/// The directory of the first run with one file of the user's in it is no longer the unit's own: it stays whole, and
/// the unit has no result.
#[test]
fn one_file_of_the_users_in_the_unit_s_own_directory_keeps_it_all() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        clear(&scratch, "out");
        if scratch.read("a.txt") == "a directory" {
            scratch.write("out/x", "what the first run wrote\n");
        } else {
            scratch.write("out", "what the second run wrote\n");
        }
        made(name, &["a.txt"], &["out"])
    };
    let mut plugin = Closures::new(vec![unit("d")], |_, asked| yes(asked), run);
    scratch.write("a.txt", "a directory");
    runs_then_keeps(&scratch, &mut plugin);

    before_a_load();
    scratch.write("a.txt", "a file");
    let ends = again(&scratch, &mut plugin);
    assert!(matches!(ends["d"], End::Ran(..)), "{ends:?}");

    clear(&scratch, "out");
    scratch.write("out/x", "what the first run wrote\n");
    scratch.write("out/mine.txt", "a file of the user's in it\n");
    let ends = again(&scratch, &mut plugin);
    assert!(unplaced_with(&ends["d"], "Is a directory"), "{ends:?}");
    assert_eq!(scratch.read("out/mine.txt"), "a file of the user's in it\n");
    assert_eq!(scratch.read("out/x"), "what the first run wrote\n");
}

/// A link of the user's that leads to a directory stands at the place of a file output: the engine writes nothing
/// through it. What the link leads to keeps every file.
#[test]
fn a_link_to_a_directory_at_the_place_of_a_file_output_leaves_that_directory_whole() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        clear(&scratch, "f.txt");
        scratch.write("f.txt", &scratch.read("a.txt"));
        made(name, &["a.txt"], &["f.txt"])
    };
    let mut plugin = Closures::new(vec![unit("f")], |_, asked| yes(asked), run);
    scratch.write("a.txt", "one");
    runs_then_keeps(&scratch, &mut plugin);

    scratch.write("mine/keep.txt", "a file of the user's\n");
    clear(&scratch, "f.txt");
    symlink("mine", scratch.path("f.txt")).unwrap();
    let ends = again(&scratch, &mut plugin);
    assert!(matches!(&ends["f"], End::Ran(..)) || unplaced_with(&ends["f"], "Is a directory"), "{ends:?}");
    assert_eq!(scratch.read("mine/keep.txt"), "a file of the user's\n");
    assert!(fs::symlink_metadata(scratch.path("mine")).unwrap().is_dir());
}

/// Nothing of this is about a file: a file of somebody's at the place of a file output is replaced, as it always was.
#[test]
fn a_file_at_the_place_of_a_file_output_is_still_replaced() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        clear(&scratch, "f.txt");
        scratch.write("f.txt", &scratch.read("a.txt"));
        made(name, &["a.txt"], &["f.txt"])
    };
    let mut plugin = Closures::new(vec![unit("f")], |_, asked| yes(asked), run);
    scratch.write("a.txt", "one");
    runs_then_keeps(&scratch, &mut plugin);

    scratch.write("f.txt", "junk");
    let ends = again(&scratch, &mut plugin);
    assert_eq!(ends["f"], RESTORED, "{ends:?}");
    assert_eq!(scratch.read("f.txt"), "one");
    assert!(scratch.path("f.txt").is_file());
}
