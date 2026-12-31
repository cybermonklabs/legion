//! Results of one unit can have their outputs at different places. Where one of them is put back, what another one left goes, as
//! a run of the unit leaves only its own. The engine knows that from the records alone, so a collection may not take the last
//! one that says it, and it does not matter how many later results there are.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{self, End};
use incremental::engine::Engine;
use incremental::message::{Asked, Complete, Question, Ran};
use incremental::store::{LOOKED_AT, Maker, Store};
use incremental::world::World;
use std::fs;
use std::path::Path;
use std::time::{Duration, SystemTime};

const DAY: Duration = Duration::from_secs(24 * 60 * 60);

/// `make` reads `which`, a name and a text such as `a 1`, and writes that text to `out/` with that name. After its run nothing
/// else is in `out`. A name with a slash at its end is that of a directory, with the text in a file of it. Where a third word is
/// `part`, the run says that it may miss something. `count` says what is there.
fn drive(scratch: &Scratch, store: &Path, which: &str) -> [End; 2] {
    drive_as("1", scratch, store, which)
}

/// The same with this version of the plug-in.
fn drive_as(version: &'static str, scratch: &Scratch, store: &Path, which: &str) -> [End; 2] {
    let run = |name: &str| {
        if name == "count" {
            scratch.write("said", &there(scratch).join(" "));
            return with_path(done(name, vec![Asked::Alone(Question::Dir("out".to_owned()))]), "said", "said");
        }
        let text = scratch.read("which");
        let file_name = text.split(' ').next().unwrap();
        let own = own_of(&text);
        fs::remove_dir_all(scratch.path("out")).unwrap();
        scratch.write(&format!("out/{file_name}{}", if own == file_name { "" } else { "one" }), &text);
        let ran = with_path(done(name, vec![Asked::Alone(file("which"))]), own, &format!("out/{own}"));
        if text.ends_with(" part") { Ran { complete: Complete::No("it skipped a part".into()), ..ran } } else { ran }
    };
    fs::create_dir_all(scratch.path("out")).unwrap();
    scratch.write("which", which);
    let mut plugin = Closures::new(vec![unit("make"), needs("count", &["make"])], |_, asked| yes(asked), run);
    plugin.root = Some(scratch.path(""));
    plugin.version = version;
    let (world, store) = (World::new(scratch.path("")), Store::open_to_run(store).unwrap());
    let mut engine = Engine::new(world, store, Some(&mut plugin), Maker::default()).unwrap();
    let mut ends = drive::drive(&mut engine, &[], 1).unwrap();
    ["make", "count"].map(|unit| ends.remove(unit).unwrap())
}

/// The name of what this result leaves in `out`, which is also that of its output.
fn own_of(which: &str) -> &str {
    which.split(' ').next().unwrap().trim_end_matches('/')
}

fn there(scratch: &Scratch) -> Vec<String> {
    names(&scratch.path("out"))
}

/// Only the own file of this result is there once it is wanted, as after a run. Says how `make` ended.
fn comes_alone(scratch: &Scratch, store: &Path, which: &str, case: &str) -> End {
    let [make, count] = drive(scratch, store, which);
    let own = own_of(which);
    assert_eq!(there(scratch), [own], "{case}: what is there beside {own}, {make:?}");
    assert_eq!(scratch.path("out").join(own).is_dir(), which.contains("/ "), "{case}: {make:?}");
    assert_eq!(scratch.read("said"), own, "{case}: {count:?}");
    make
}

/// These results in turn, the last of which lies in its place then.
fn after(results: &[&str], case: &str) -> Scratch {
    let scratch = Scratch::new();
    for which in results {
        drive(&scratch, &scratch.store_dir(), which);
        assert_eq!(there(&scratch), [own_of(which)], "{case}: after {which}");
    }
    scratch
}

/// Says that all files of records were used last so long ago.
fn used(store: &Path, ago: Duration) {
    for name in names(&store.join("records")) {
        let file = fs::File::options().append(true).open(store.join("records").join(name)).unwrap();
        file.set_modified(SystemTime::now() - ago).unwrap();
    }
}

/// Each case: the results in turn, the last of which lies in its place when the collection comes, how many newest ones that
/// leaves, and which one is wanted then.
const CASES: [(&[&str], usize, &str); 7] = [
    // The only one with `b` would go.
    (&["b 1", "a 1", "b 1"], 1, "a 1"),
    // Another one with `b` stays, but it had another text, and only a file as a result had it is taken away.
    (&["b 1", "b 2", "a 1", "b 1"], 2, "a 1"),
    // `a 2` is needed only because `b 1` stays, which is older.
    (&["b 1", "a 2", "a 1", "a 2"], 1, "b 1"),
    // One that may miss something goes always, and it wrote its file all the same.
    (&["a 1", "b 1 part"], 100, "a 1"),
    // The only one with a directory where the other one has a file. The engine takes only a directory away that the unit made.
    (&["a/ 1", "a 1", "a/ 1"], 1, "a 1"),
    // Another one with a directory there stays, but it had another text.
    (&["a/ 1", "a/ 2", "a 1", "a/ 1"], 2, "a 1"),
    (&["a 1", "a/ 1 part"], 100, "a 1"),
];

#[test]
fn a_collection_leaves_who_knows_what_another_result_left() {
    for (results, newest, wanted) in CASES {
        let case = format!("{results:?}, then a collection that leaves {newest}, then {wanted}");
        let scratch = after(results, &case);
        scratch.store().collect(30 * DAY, newest).unwrap();
        let make = comes_alone(&scratch, &scratch.store_dir(), wanted, &case);
        assert!(matches!(make, End::Restored(_)), "{case}: {make:?}");
    }
}

/// All go, since nobody used the unit for so long, one file after the other. Another process can read the store between two of
/// these steps, and the collection can be killed there.
#[cfg(target_os = "linux")]
#[test]
fn nothing_is_put_back_beside_a_file_of_a_result_that_just_went() {
    for (results, _, wanted) in CASES {
        let case = format!("{results:?}, all of which go, then {wanted}");
        let scratch = after(results, &case);
        used(&scratch.store_dir(), 40 * DAY);
        let (out, before) = (scratch.path("out"), scratch.path("before"));
        copy(&out, &before);
        let states = states_of_a_collection(&scratch.store_dir(), &scratch.path("states"));
        assert!(states.len() >= 2, "{case}: {states:?}");
        for (place, state) in states.iter().enumerate() {
            copy(&before, &out);
            comes_alone(&scratch, state, wanted, &format!("{case}, after step {place} of {}", states.len()));
        }
        assert!(scratch.store().records("make").is_empty(), "{case}");
    }
}

/// Such a directory is not taken away, so whoever lists the one above it finds it beside the file. He is not kept, however often
/// it runs, until somebody deletes it. For that a collection has to leave the record that says that a result left it.
#[test]
fn a_collection_leaves_who_knows_of_a_directory_that_was_left() {
    let scratch = after(&["b/ 1", "a 1", "b/ 1"], "a directory");
    scratch.store().collect(30 * DAY, 1).unwrap();
    let ends = [(); 3].map(|()| drive(&scratch, &scratch.store_dir(), "a 1"));
    assert!(matches!(ends[0][0], End::Restored(_)), "{ends:?}");
    assert!(ends.iter().all(|[_, count]| matches!(count, End::Ran(..))), "{ends:?}");
    assert_eq!(scratch.read("said"), "a b");
    fs::remove_dir_all(scratch.path("out/b")).unwrap();
    let ends = [(); 2].map(|()| drive(&scratch, &scratch.store_dir(), "a 1"));
    assert!(matches!(ends[1], [End::Kept(_), End::Kept(_)]), "{ends:?}");
    assert_eq!(scratch.read("said"), "a");
}

/// The same while all of them go. At each step either `make` runs, after which nothing else is there, or the directory is known.
#[cfg(target_os = "linux")]
#[test]
fn nothing_is_put_back_beside_a_directory_of_a_result_that_just_went() {
    let scratch = after(&["b/ 1", "a 1", "b/ 1"], "a directory");
    used(&scratch.store_dir(), 40 * DAY);
    let (out, before) = (scratch.path("out"), scratch.path("before"));
    copy(&out, &before);
    let states = states_of_a_collection(&scratch.store_dir(), &scratch.path("states"));
    assert!(states.len() >= 2, "{states:?}");
    for (place, state) in states.iter().enumerate() {
        copy(&before, &out);
        let ends = [(); 3].map(|()| drive(&scratch, state, "a 1"));
        let is_known = ends.iter().all(|[_, count]| matches!(count, End::Ran(..)));
        assert!(there(&scratch) == ["a"] || is_known, "after step {place} of {}: {ends:?}", states.len());
    }
}

/// Another directory with the same store made many results since this one had `b 1`.
#[test]
fn what_a_result_left_is_known_however_many_came_later() {
    let scratch = after(&["b 1"], "one");
    let (out, before) = (scratch.path("out"), scratch.path("before"));
    copy(&out, &before);
    for number in 0..=LOOKED_AT {
        drive(&scratch, &scratch.store_dir(), &format!("a {number}"));
    }
    copy(&before, &out);
    let make = comes_alone(&scratch, &scratch.store_dir(), &format!("a {LOOKED_AT}"), "many came later");
    assert!(matches!(make, End::Restored(_)), "{make:?}");
}

/// The same with a directory where all that came later have a file.
#[test]
fn a_directory_of_the_unit_is_known_however_many_came_later() {
    let scratch = after(&["a/ 1"], "one");
    let (out, before) = (scratch.path("out"), scratch.path("before"));
    copy(&out, &before);
    for number in 0..2 * LOOKED_AT {
        drive(&scratch, &scratch.store_dir(), &format!("a {number}"));
    }
    copy(&before, &out);
    let make = comes_alone(&scratch, &scratch.store_dir(), "a 31", "many came later");
    assert!(matches!(make, End::Restored(_)), "{make:?}");
}

/// Another version of the plug-in made what lies there. An engine takes in the records of its own version alone, and still knows
/// from the others what is the unit's own.
#[test]
fn what_another_version_left_is_known() {
    for left in ["b 1", "a/ 1"] {
        let scratch = after(&["a 1"], left);
        drive_as("2", &scratch, &scratch.store_dir(), left);
        assert_eq!(there(&scratch), [own_of(left)]);
        let make = comes_alone(&scratch, &scratch.store_dir(), "a 1", left);
        assert!(matches!(make, End::Restored(_)), "{left}: {make:?}");
    }
}

/// Where all results have the same places, each that is put back writes over the other one, and no more stay than the caller
/// says. Where one has a place of its own, each text at the places that it has not counts, and here all of them stay.
#[test]
fn a_collection_leaves_no_more_than_it_has_to() {
    let same = after(&["a 0", "a 1", "a 2", "a 3", "a 4"], "one place");
    same.store().collect(30 * DAY, 2).unwrap();
    assert_eq!(same.store().records("make").len(), 2);

    let two = after(&["a 0", "a 1", "a 2", "a 3", "a 4", "b 1", "a 4"], "two places");
    two.store().collect(30 * DAY, 1).unwrap();
    assert_eq!(two.store().records("make").len(), 6);
    used(&two.store_dir(), 40 * DAY);
    two.store().collect(30 * DAY, 1).unwrap();
    assert!(two.store().records("make").is_empty(), "nobody used any of them");

    // A directory is put over whatever is there, so nobody has to know of a file or of another directory at its place.
    let dirs = after(&["a 0", "a/ 1", "a/ 2", "a/ 3"], "directories");
    dirs.store().collect(30 * DAY, 1).unwrap();
    assert_eq!(dirs.store().records("make").len(), 1);

    // None of these would stay, and the next run can have a file there.
    let part = after(&["a/ 1 part"], "a directory alone");
    part.store().collect(30 * DAY, 1).unwrap();
    assert_eq!(part.store().records("make").len(), 1);
}
