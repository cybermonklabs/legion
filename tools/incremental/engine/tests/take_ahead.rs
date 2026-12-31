//! Where several units ended by the time the engine hears the first of them, it reads their large output files at the same
//! time, ahead of their keeps. Each keep takes what its own read found, at its own point and in its own order: a unit's error
//! is its own, a file is read once, and a file that changed after its unit's line leaves a record that is not complete.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::engine::Heard;
use incremental::message::{Complete, Ended, Why};
use incremental::world::files_read;
use std::collections::BTreeMap;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::sync::Mutex;

/// The list of files read is one for the process: the tests of this file take turns.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

/// So large that the engine reads it ahead.
const LARGE: usize = 2 << 20;

fn bytes(first: u8) -> Vec<u8> {
    let mut bytes = vec![b'x'; LARGE];
    bytes[0] = first;
    bytes
}

/// Three units that each write a large file; `b`'s can't be read where `locked`.
fn three(scratch: &Scratch, locked: bool) -> Closures<'_> {
    let run = move |name: &str| {
        let path = scratch.path(&format!("{name}.bin"));
        let _ = fs::remove_file(&path);
        fs::write(&path, bytes(name.as_bytes()[0])).unwrap();
        if locked && name == "b" {
            fs::set_permissions(&path, fs::Permissions::from_mode(0o000)).unwrap();
        }
        with_path(done(name, Vec::new()), "out", &format!("{name}.bin"))
    };
    Closures::new(vec![unit("a"), unit("b"), unit("c")], |_, asked| yes(asked), run)
}

fn scratch_files(scratch: &Scratch) -> Vec<String> {
    let dir = scratch.store_dir().join("scratch");
    let names = fs::read_dir(dir).into_iter().flatten().flatten();
    names.map(|entry| entry.file_name().to_string_lossy().into_owned()).collect()
}

/// The words of a failure, with the scratch directory's path left out.
fn words(scratch: &Scratch, word: &str) -> String {
    word.replace(&scratch.path("").display().to_string(), "<root>/")
}

/// How each unit ended, with its words.
type Ends = BTreeMap<String, (Ended, Option<String>)>;

/// Starts the three at once, so that all of them ended by the time the engine hears the first, and hears them to the end:
/// how each ended, with its words, and how often each of the three files was read by the time the first end was heard.
fn at_once(scratch: &Scratch, plugin: &mut Closures) -> (Ends, Vec<usize>) {
    let mut engine = scratch.engine(plugin);
    engine.hold(&[unit("a"), unit("b"), unit("c")]).unwrap();
    let all = ["a", "b", "c"].map(|name| (name.to_owned(), Why::NoRecord));
    engine.start(all.into()).unwrap();
    let mut ends = BTreeMap::new();
    let mut first = None;
    while let Some(heard) = engine.event(None).unwrap() {
        first.get_or_insert_with(|| of_these(scratch, &["a.bin", "b.bin", "c.bin"]));
        if let Heard::Ended { unit, ended, word } = heard {
            ends.insert(unit, (ended, word));
        }
    }
    engine.close().unwrap();
    (ends, first.unwrap_or_default())
}

#[test]
fn a_file_that_can_not_be_read_fails_its_own_unit_alone_in_todays_words() {
    let _turn = ONE_AT_A_TIME.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = Scratch::new();
    let mut plugin = three(&scratch, true);
    of_these(&scratch, &["a.bin", "b.bin", "c.bin"]);
    let (ends, first) = at_once(&scratch, &mut plugin);
    assert_eq!(first.get(2), Some(&1), "the control: c.bin was not read ahead, with a's file, when a's end was heard");
    assert!(fs::read(scratch.path("b.bin")).is_err(), "the control: b.bin can be read, so nothing here can fail");
    let after = of_these(&scratch, &["a.bin", "b.bin", "c.bin"]);
    let reads: Vec<usize> = first.iter().zip(&after).map(|(first, after)| first + after).collect();
    assert_eq!((&ends["a"].0, &ends["c"].0), (&Ended::Done, &Ended::Done), "{ends:?}");
    assert_eq!(ends["b"].0, Ended::Failed, "{ends:?}");
    assert_eq!(scratch_files(&scratch), Vec::<String>::new(), "a copy was left in scratch/");
    // Today's words: the same unit alone, whose file is read at its keep.
    let alone = Scratch::new();
    let run = |name: &str| {
        let path = alone.path("b.bin");
        fs::write(&path, bytes(b'b')).unwrap();
        fs::set_permissions(&path, fs::Permissions::from_mode(0o000)).unwrap();
        with_path(done(name, Vec::new()), "out", "b.bin")
    };
    let mut one = Closures::new(vec![unit("b")], |_, asked| yes(asked), run);
    of_these(&alone, &["b.bin"]);
    let today = alone.drive(&mut one);
    let End::Failed(_, today_word) = &today["b"] else { panic!("it did not fail alone: {today:?}") };
    assert_eq!(words(&scratch, ends["b"].1.as_deref().unwrap_or_default()), words(&alone, today_word));
    // b.bin's second look is that of the failure's words, which name the part that can't be read.
    assert_eq!(reads, [1, of_these(&alone, &["b.bin"])[0], 1], "a file was read more often than at its keep alone");
    let again = scratch.drive(&mut plugin);
    assert_eq!((&again["a"], &again["c"]), (&KEPT, &KEPT), "{again:?}");
}

/// How often each of these files was read since the last call.
fn of_these(scratch: &Scratch, names: &[&str]) -> Vec<usize> {
    let read = files_read();
    names.iter().map(|name| read.iter().filter(|path| **path == scratch.path(name)).count()).collect()
}

#[test]
fn a_file_that_changed_after_its_line_and_its_read_ahead_leaves_a_record_that_is_not_complete() {
    let _turn = ONE_AT_A_TIME.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
    let scratch = Scratch::new();
    let mut plugin = three(&scratch, false);
    of_these(&scratch, &["c.bin"]);
    {
        let mut engine = scratch.engine(&mut plugin);
        engine.hold(&[unit("a"), unit("b"), unit("c")]).unwrap();
        let all = ["a", "b", "c"].map(|name| (name.to_owned(), Why::NoRecord));
        engine.start(all.into()).unwrap();
        // The first end: all three were said by then, and their files are read now.
        engine.event(None).unwrap();
        assert_eq!(of_these(&scratch, &["c.bin"]), [1], "the control: c.bin was not read ahead");
        fs::write(scratch.path("c.bin"), bytes(b'C')).unwrap();
        while engine.event(None).unwrap().is_some() {}
        engine.close().unwrap();
    }
    assert_eq!(of_these(&scratch, &["c.bin"]), [0], "c.bin was read again at its keep");
    assert!(matches!(scratch.store().records("c")[0].complete, Complete::No(_)), "c's record is complete");
    assert_eq!(scratch.store().records("a")[0].complete, Complete::Yes, "the control: a's record is not complete");
    let again = scratch.drive(&mut plugin);
    assert_ne!(again["c"], KEPT, "{again:?}");
    assert!(of_these(&scratch, &["c.bin"])[0] > 0, "the next run did not read c.bin");
}
