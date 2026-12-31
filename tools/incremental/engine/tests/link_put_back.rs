//! A host may say that an output is put back as one more name of the store's file of each file in it
//! ([`incremental::message::PutAnswer::Link`]), as a cache that links its objects into the project does. Where the system
//! refuses the name, or the object's rights do not fit what is put there, it is put back as a copy. An object that somebody
//! wrote through another name is never given out by a name: also not where the times were set back.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::away::Expect;
use incremental::place::Places;
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::path::Path;

/// The device and inode of the file at this path.
fn number(path: &Path) -> (u64, u64) {
    let there = fs::metadata(path).unwrap();
    (there.dev(), there.ino())
}

fn set_mode(path: &Path, mode: u32) {
    fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
}

/// The store's content of the file or directory at `name`, with its objects in the store, which nobody may write, as a
/// host's copy that the store keeps as its object is.
fn stored(scratch: &Scratch, name: &str) -> String {
    let mut search = Places::new(scratch.path("")).search();
    let content = scratch.store().put(&scratch.path(name), &mut search).unwrap().unwrap();
    for entry in fs::read_dir(scratch.store_dir().join("objects")).unwrap() {
        set_mode(&entry.unwrap().path(), 0o444);
    }
    content
}

/// Writes one byte of the file through this name, with the right to write given and taken away again, and the time of
/// its modification set back, as a person who edits it and hides that can.
fn write_through(path: &Path) {
    let before = fs::metadata(path).unwrap();
    set_mode(path, before.mode() | 0o200);
    let mut bytes = fs::read(path).unwrap();
    bytes[0] ^= 1;
    fs::OpenOptions::new()
        .write(true)
        .open(path)
        .and_then(|mut file| std::io::Write::write_all(&mut file, &bytes))
        .unwrap();
    set_mode(path, before.mode() & 0o7777);
    let times = fs::FileTimes::new().set_modified(before.modified().unwrap()).set_accessed(before.accessed().unwrap());
    // The owner sets the times through a file that is open to read, as `touch -r` can.
    fs::File::open(path).unwrap().set_times(times).unwrap();
    let after = fs::metadata(path).unwrap();
    assert_eq!(
        (after.size(), after.mode(), after.mtime()),
        (before.size(), before.mode(), before.mtime()),
        "precondition"
    );
}

#[test]
fn a_file_put_back_by_link_is_one_more_name_of_the_object() {
    let scratch = Scratch::new();
    scratch.write("made.txt", "made");
    let content = stored(&scratch, "made.txt");
    let store = scratch.store();
    let object = store.file(&content).unwrap();
    assert!(
        store.restore(&content, &scratch.path("back.txt"), true, true, &Expect::default()).unwrap().unwrap().is_some()
    );
    assert_eq!(number(&scratch.path("back.txt")), number(&object), "the output is a name of the object");
    assert_eq!(fs::read(scratch.path("back.txt")).unwrap(), b"made");
    assert_eq!(fs::metadata(scratch.path("back.txt")).unwrap().mode() & 0o222, 0, "nobody may write it");
}

/// An object that this user can not read is named where its put by link is refused, as where a copy of it is: the place
/// of the output, which this user can write, keeps nothing out.
#[test]
fn a_file_whose_object_can_not_be_read_is_refused_by_link_and_by_copy_and_both_name_the_object() {
    if unsafe { libc::geteuid() } == 0 {
        return; // root reads any file
    }
    let scratch = Scratch::new();
    scratch.write("made.txt", "made");
    let content = stored(&scratch, "made.txt");
    let store = scratch.store();
    let object = store.file(&content).unwrap();
    set_mode(&object, 0o000);
    let refused = [true, false]
        .map(|by_link| store.restore(&content, &scratch.path("back.txt"), true, by_link, &Expect::default()).unwrap());
    set_mode(&object, 0o444);
    for (by_link, refused) in [true, false].into_iter().zip(refused) {
        let refused = refused.expect_err("an object that can not be read is not put back");
        assert_eq!(
            (refused.path.as_path(), refused.error.raw_os_error()),
            (object.as_path(), Some(libc::EACCES)),
            "by link: {by_link}"
        );
    }
    assert!(!scratch.path("back.txt").exists(), "nothing is at the place");
}

/// The control for the test before: without the word, the output is a copy.
#[test]
fn a_file_put_back_without_the_word_is_a_copy() {
    let scratch = Scratch::new();
    scratch.write("made.txt", "made");
    let content = stored(&scratch, "made.txt");
    let store = scratch.store();
    let object = store.file(&content).unwrap();
    assert!(
        store.restore(&content, &scratch.path("back.txt"), true, false, &Expect::default()).unwrap().unwrap().is_some()
    );
    assert_ne!(number(&scratch.path("back.txt")), number(&object));
    assert_eq!(fs::read(scratch.path("back.txt")).unwrap(), b"made");
}

#[test]
fn each_file_of_a_directory_put_back_by_link_is_a_name_of_its_object() {
    let scratch = Scratch::new();
    scratch.write("dir/a.txt", "a");
    scratch.write("dir/b/c.txt", "c");
    let content = stored(&scratch, "dir");
    let store = scratch.store();
    assert!(store.restore(&content, &scratch.path("back"), true, true, &Expect::default()).unwrap().unwrap().is_some());
    for (name, bytes) in [("a.txt", "a"), ("b/c.txt", "c")] {
        let at = scratch.path("back").join(name);
        assert_eq!(fs::read(&at).unwrap(), bytes.as_bytes());
        assert!(fs::metadata(&at).unwrap().nlink() > 1, "{name} is a name of its object");
    }
}

/// An object that somebody may write, as one the store copied itself, is put back as a copy: a name of it in the project
/// would be a way to change it.
#[test]
fn an_object_that_somebody_may_write_is_put_back_as_a_copy() {
    let scratch = Scratch::new();
    scratch.write("made.txt", "made");
    let content = stored(&scratch, "made.txt");
    let store = scratch.store();
    let object = store.file(&content).unwrap();
    set_mode(&object, 0o644);
    assert!(
        store.restore(&content, &scratch.path("back.txt"), true, true, &Expect::default()).unwrap().unwrap().is_some()
    );
    assert_ne!(number(&scratch.path("back.txt")), number(&object));
}

/// A file whose object may be run, where the output is no program, is put back as a copy, without the right to run.
#[test]
fn an_object_whose_right_to_run_does_not_fit_is_put_back_as_a_copy() {
    let scratch = Scratch::new();
    scratch.write("made.txt", "made");
    let content = stored(&scratch, "made.txt");
    let store = scratch.store();
    let object = store.file(&content).unwrap();
    set_mode(&object, 0o555);
    assert!(
        store.restore(&content, &scratch.path("back.txt"), true, true, &Expect::default()).unwrap().unwrap().is_some()
    );
    let back = fs::metadata(scratch.path("back.txt")).unwrap();
    assert_ne!((back.dev(), back.ino()), number(&object));
    assert_eq!(back.mode() & 0o111, 0);
}

/// An object written through another name, its times set back, is never given out: in a later process, which reads it. It
/// goes to `damaged/` in the store, and the other name stays.
#[test]
fn an_object_written_through_another_name_is_not_put_back_by_a_later_store() {
    let scratch = Scratch::new();
    scratch.write("made.txt", "made");
    let content = stored(&scratch, "made.txt");
    let object = scratch.store().file(&content).unwrap();
    write_through(&object);
    let store = scratch.store();
    assert!(
        store.restore(&content, &scratch.path("back.txt"), true, true, &Expect::default()).unwrap().unwrap().is_none()
    );
    let (was, now) = store.damaged_object().expect("the object is named");
    assert_eq!(was, object);
    assert!(now.starts_with(scratch.store_dir().join("damaged")) && now.exists() && !object.exists(), "{now:?}");
    assert!(!scratch.path("back.txt").exists());
    assert_eq!(store.file(&content), None, "nothing hands it out");
}

/// The same in the process that read the object before and put it back once by a name: the name of the project is the
/// way in. Only the time of a change moved, and that is not let by. The name that it gave out stays, with what was written.
#[test]
fn an_object_written_through_the_name_it_gave_out_is_not_put_back_again() {
    let scratch = Scratch::new();
    scratch.write("made.txt", "made");
    let content = stored(&scratch, "made.txt");
    let store = scratch.store();
    let object = store.file(&content).unwrap();
    assert!(
        store.restore(&content, &scratch.path("first.txt"), true, true, &Expect::default()).unwrap().unwrap().is_some()
    );
    write_through(&scratch.path("first.txt"));
    assert!(
        store
            .restore(&content, &scratch.path("second.txt"), true, true, &Expect::default())
            .unwrap()
            .unwrap()
            .is_none()
    );
    let (was, now) = store.damaged_object().expect("the object is named");
    assert_eq!(was, object);
    assert!(now.starts_with(scratch.store_dir().join("damaged")) && !object.exists(), "{now:?}");
    assert!(!scratch.path("second.txt").exists());
    assert!(scratch.path("first.txt").exists(), "the name in the project stays");
}

/// A name that the store makes of its object, and the rename of it into the output's place, are its own moves of the
/// object's time of a change: the next put back by a name reads nothing. A name that somebody else makes is no such move:
/// the next one reads the object once more, and then nothing again.
#[test]
fn only_the_store_s_own_names_spare_a_read() {
    let scratch = Scratch::new();
    scratch.write("made.txt", "made");
    let content = stored(&scratch, "made.txt");
    let store = scratch.store();
    let object = store.file(&content).unwrap();
    let reads = |put: &dyn Fn()| {
        incremental::world::files_read();
        put();
        incremental::world::files_read().iter().filter(|path| **path == object).count()
    };
    let back = |name: &str| {
        assert!(
            store.restore(&content, &scratch.path(name), true, true, &Expect::default()).unwrap().unwrap().is_some()
        )
    };
    assert_eq!(reads(&|| back("one.txt")), 0, "found sound by this process before");
    assert_eq!(reads(&|| back("two.txt")), 0, "after the store's own name and rename");
    fs::hard_link(&object, scratch.path("elsewhere.txt")).unwrap();
    assert_eq!(reads(&|| back("three.txt")), 1, "the control: a name made elsewhere");
    assert_eq!(reads(&|| back("four.txt")), 0, "read once, then nothing again");
}
