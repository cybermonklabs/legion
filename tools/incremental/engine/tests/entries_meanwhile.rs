//! An entry that comes into a directory on the way to an input gives that directory one time as both, and the kernel writes the two one
//! after the other. A look between them is no change of the input, and what is a change is still found while entries come.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::clock::TICK;
use incremental::message::Question;
use incremental::world::{Moment, Since, World};
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering::Relaxed};
use std::thread::{scope, sleep};
use std::time::{Duration, Instant, SystemTime};

/// How many looks between the two times have to come before the test says something: about as many questions meet one.
const ENOUGH: usize = 12;

/// A project with an input in `lib`, and what `then` gives while four others put files into that directory, as compiles do.
fn while_entries_come<T>(then: impl FnOnce(&Scratch) -> T) -> T {
    let scratch = Scratch::new();
    scratch.write("lib/in", "1");
    fs::create_dir(scratch.path("stage")).unwrap();
    sleep(6 * TICK);
    let ends = AtomicBool::new(false);
    scope(|threads| {
        for writer in 0..4 {
            let (from, scratch, ends) = (scratch.path(&format!("stage/{writer}")), &scratch, &ends);
            threads.spawn(move || {
                for number in (0..50).cycle().take_while(|_| !ends.load(Relaxed)) {
                    fs::write(&from, "").unwrap();
                    // The directory can be away right now.
                    let _ = fs::rename(&from, scratch.path(&format!("lib/{writer}.{number}")));
                }
            });
        }
        let given = std::panic::catch_unwind(std::panic::AssertUnwindSafe(|| then(&scratch)));
        ends.store(true, Relaxed);
        given.unwrap_or_else(|why| std::panic::resume_unwind(why))
    })
}

/// A plain look beside each question counts how often the kernel shows the two times apart. Where it does not within the time, as
/// with a clock that moves in longer ticks, this says nothing; the last test here does.
#[test]
fn a_look_between_the_two_times_of_an_entry_is_no_change() {
    let (between, asked, wrong) = (AtomicUsize::new(0), AtomicUsize::new(0), AtomicUsize::new(0));
    while_entries_come(|scratch| {
        let until = Instant::now() + Duration::from_secs(10);
        let asks = || {
            while between.load(Relaxed) < ENOUGH && Instant::now() < until {
                let world = World::new(scratch.path(""));
                let at = Moment::now(SystemTime::now());
                for _ in 0..100 {
                    asked.fetch_add(1, Relaxed);
                    wrong.fetch_add(usize::from(world.since(&file("lib/in"), at, true) != Since::Same), Relaxed);
                    let there = fs::symlink_metadata(scratch.path("lib")).unwrap();
                    let is_apart = (there.ctime(), there.ctime_nsec()) != (there.mtime(), there.mtime_nsec());
                    between.fetch_add(usize::from(is_apart), Relaxed);
                }
            }
        };
        scope(|threads| (0..4).for_each(|_| drop(threads.spawn(asks))));
    });
    let [between, asked, wrong] = [between, asked, wrong].map(AtomicUsize::into_inner);
    println!("{wrong} of {asked} said that it changed; {between} plain looks came between the two times");
    assert_eq!(wrong, 0, "of {asked}, while {between} plain looks came between the two times");
}

#[test]
fn a_change_is_found_while_entries_come() {
    type Does = fn(&Scratch);
    let moved = |scratch: &Scratch| {
        fs::rename(scratch.path("lib"), scratch.path("aside")).unwrap();
        fs::rename(scratch.path("aside"), scratch.path("lib")).unwrap();
    };
    let table: [(&str, Does, &[Since]); 3] = [
        ("nothing", |_| {}, &[Since::Same]),
        ("somebody writes the same bytes anew", |scratch| scratch.write("lib/in", "1"), &[Since::Changed]),
        ("the directory was away", moved, &[Since::Changed, Since::CannotTell]),
    ];
    for (what, does, says) in table {
        while_entries_come(|scratch| {
            for _ in 0..20 {
                let (world, at) = (World::new(scratch.path("")), Moment::now(SystemTime::now()));
                sleep(2 * TICK);
                does(scratch);
                let is = world.since(&file("lib/in"), at, true);
                assert!(says.contains(&is), "{what}: {is:?}");
                sleep(2 * TICK);
            }
        });
    }
}

/// Nobody can place a look between the two writes of the kernel. So the first look here comes after another mode or another name, which
/// leave the two times apart too, and the second question goes by that look, which the world keeps.
#[test]
fn the_next_look_says_what_gave_a_directory_two_times() {
    type Does = fn(&Scratch);
    let new_mode: Does = |scratch| fs::set_permissions(scratch.path("lib"), PermissionsExt::from_mode(0o750)).unwrap();
    let times: Does = |scratch| {
        let times = fs::FileTimes::new().set_modified(SystemTime::now() + Duration::from_secs(3600));
        fs::File::open(scratch.path("lib")).unwrap().set_times(times).unwrap();
    };
    // Who asks for the time of a file while it is away gives it a finer one when it comes back.
    let moved: Does = |scratch| {
        fs::rename(scratch.path("lib"), scratch.path("aside")).unwrap();
        fs::metadata(scratch.path("aside")).unwrap();
        fs::rename(scratch.path("aside"), scratch.path("lib")).unwrap();
    };
    let (nothing, enters): (Does, Does) = (|_| {}, |scratch| scratch.write("lib/new", ""));
    // What comes before the first look, what comes after it, and what the second question says.
    let table: [(&str, Does, Does, Since); 5] = [
        ("as between the two times of an entry", new_mode, enters, Since::Same),
        ("another mode", new_mode, nothing, Since::Changed),
        ("a time of the content to come", times, nothing, Since::Changed),
        ("another name for a while", moved, nothing, Since::Changed),
        ("another name for a while, and then an entry", moved, enters, Since::CannotTell),
    ];
    let mut wrong = Vec::new();
    for (place, new) in [("on a disk", Scratch::new as fn() -> Scratch), ("in memory", Scratch::in_memory)] {
        for (what, before, after, says) in table {
            for question in [file("lib/in"), Question::May("lib".to_owned(), "read".to_owned())] {
                let scratch = new();
                scratch.write("lib/in", "1");
                fs::set_permissions(scratch.path("lib"), PermissionsExt::from_mode(0o700)).unwrap();
                sleep(6 * TICK);
                let world = World::new(scratch.path(""));
                world.share_looks();
                let at = world.begin_looks(Moment::now(SystemTime::now()));
                sleep(2 * TICK);
                before(&scratch);
                let first = world.since(&question, at, true);
                assert_eq!(first, Since::Changed, "UNKNOWN: {what}, {place}, {question:?}: the first look");
                sleep(2 * TICK);
                after(&scratch);
                let is = world.since(&question, at, true);
                if is != says {
                    wrong.push(format!("{what}, {place}, {question:?}: {is:?} and not {says:?}"));
                }
            }
        }
    }
    assert!(wrong.is_empty(), "{wrong:#?}");
}
