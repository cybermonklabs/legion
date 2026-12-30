//! What a plug-in read whole for a unit, which the engine then need not read again (`read` in a `ran` line).
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{End, drive};
use incremental::message::{self, Asked, Ran, Stamped};
use incremental::world::{digest, files_read};
use serde_json::json;
use std::cell::Cell;
use std::fs::{self, File, Metadata};
use std::io::Read as _;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::{Duration, SystemTime};

/// A change of what a plug-in says that it read.
type Change = dyn Fn(&mut message::Read);

/// The files that this process read are one list, and asking empties it: one test at a time.
static READS: Mutex<()> = Mutex::new(());

fn stamped(there: &Metadata) -> Stamped {
    Stamped {
        device: there.dev(),
        inode: there.ino(),
        size: there.size(),
        mode: there.mode(),
        changed: (there.ctime(), there.ctime_nsec()),
        modified: (there.mtime(), there.mtime_nsec()),
    }
}

/// What a plug-in says that it read of this file, as a worker does it: the moment, a look at the open file, the read, and a
/// second look at it.
fn read_whole(scratch: &Scratch, path: &str) -> message::Read {
    let at = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap().as_nanos();
    let mut file = File::open(scratch.path(path)).unwrap();
    let before = file.metadata().unwrap();
    let mut bytes = Vec::new();
    file.read_to_end(&mut bytes).unwrap();
    let after = file.metadata().unwrap();
    let runs = if before.mode() & 0o100 != 0 { " x" } else { "" };
    message::Read {
        path: path.to_owned(),
        before: stamped(&before),
        after: stamped(&after),
        at: u64::try_from(at).unwrap(),
        written_to: false,
        content: digest(&bytes) + runs,
    }
}

/// A unit that reads `in` whole, and whose plug-in gives that read as `change` makes it.
fn reads_in(scratch: &Scratch, change: impl Fn(&mut message::Read)) -> impl FnMut(&str) -> Ran {
    move |name| {
        let mut read = read_whole(scratch, "in");
        change(&mut read);
        Ran { read: vec![read], ..done(name, vec![Asked::Alone(file("in"))]) }
    }
}

/// How often the engine read `in` in a first run of a unit that reads it, where the plug-in gives its read as `change` makes it.
/// `None` gives none.
fn reads_of_in(change: Option<&Change>) -> usize {
    let scratch = Scratch::new();
    scratch.write("in", "1");
    // Old enough that a write from now on gives it another time.
    sleep(Duration::from_millis(100));
    let run = |name: &str| match change {
        Some(change) => reads_in(&scratch, change)(name),
        None => done(name, vec![Asked::Alone(file("in"))]),
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    files_read();
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    files_read().into_iter().filter(|path| *path == scratch.path("in")).count()
}

/// The engine reads each file at most once for its stamp, and does not read a file again that the plug-in read for it already.
/// Whatever the plug-in can't vouch for, the engine reads itself: so it does where the file changed while it was read, where
/// somebody had it open for writing, where it changed so shortly before the read that a write after it can keep the stamp, and
/// where the stamp is not the one that the engine finds.
#[test]
fn a_file_that_the_plugin_read_whole_at_the_stamp_that_the_engine_finds_is_not_read_again() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    assert_eq!(reads_of_in(None), 1, "without a read of the plug-in");
    assert_eq!(reads_of_in(Some(&|_| {})), 0, "the plug-in read it at the stamp that the engine finds");
    let changed_while_read: &Change = &|read| read.after.size += 1;
    let written_to: &Change = &|read| read.written_to = true;
    let young: &Change = &|read| {
        let (seconds, nanos) = read.before.changed;
        read.at = u64::try_from(seconds).unwrap() * 1_000_000_000 + u64::try_from(nanos).unwrap();
    };
    let other_stamp: &Change = &|read| {
        read.before.modified.1 = (read.before.modified.1 + 1) % 1_000_000_000;
        read.after = read.before;
    };
    let cases = [
        ("it changed while it was read", changed_while_read),
        ("somebody had it open for writing", written_to),
        ("it changed right before the read", young),
        ("the engine finds another stamp", other_stamp),
    ];
    for (case, change) in cases {
        assert_eq!(reads_of_in(Some(change)), 1, "{case}");
    }
}

/// What the plug-in read is kept with the stamp, for the next run, and an edit after it moves the stamp: the unit then runs.
#[test]
fn what_the_plugin_read_serves_the_next_run_until_the_file_changes() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    scratch.write("in", "1");
    sleep(Duration::from_millis(100));
    let run = |name: &str| {
        scratch.write("out/u", &scratch.read("in"));
        with_path(reads_in(&scratch, |_| {})(name), "text", "out/u")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let of_in = || files_read().into_iter().filter(|path| *path == scratch.path("in")).count();
    of_in();
    scratch.drive(&mut plugin);
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(of_in(), 0, "nothing changed");
    scratch.write("in", "2");
    let end = scratch.drive(&mut plugin).remove("u").unwrap();
    assert!(matches!(end, End::Ran(..)), "{end:?}");
    assert_eq!(scratch.read("out/u"), "2");
}

/// The unit read `in` with one content, then somebody wrote another one, and the plug-in read that second one for the `ran`
/// line, at a stamp that is old enough. The record must not say that the unit read the second content: the file changed after
/// the unit began, and the engine counts that as before, whoever read the file.
#[test]
fn a_file_that_changed_after_the_unit_began_keeps_no_record_though_the_plugin_read_it_at_its_new_stamp() {
    let scratch = Scratch::new();
    scratch.write("in", "A");
    sleep(Duration::from_millis(100));
    let first = Cell::new(true);
    let run = |name: &str| {
        scratch.write("out/u", &scratch.read("in"));
        if first.replace(false) {
            scratch.write("in", "B");
            sleep(Duration::from_millis(100));
        }
        with_path(reads_in(&scratch, |_| {})(name), "text", "out/u")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    for _ in 0..3 {
        let end = scratch.drive(&mut plugin).remove("u").unwrap();
        // A kept unit has the output that it made of what `in` holds now.
        if end == KEPT {
            assert_eq!(scratch.read("out/u"), scratch.read("in"), "kept with what it made of A");
        }
    }
    assert_eq!(scratch.read("out/u"), "B");
}

/// A `read` with a part that is missing or not as the engine writes it is an error of the plug-in, which names the part or the
/// file: it is never left out in silence.
#[test]
fn a_read_with_a_missing_or_wrong_part_is_an_error_that_says_so() {
    let stamp = json!({"device": 1, "inode": 2, "size": 3, "mode": 0o100_644, "changed": [4, 5], "modified": [4, 5]});
    let read = json!({"path": "in", "before": stamp, "after": stamp, "at": 6, "written_to": false, "content": "x"});
    let ran = |read: serde_json::Value| {
        let line = json!({"unit": "u", "ended": "done", "read": [read]});
        serde_json::from_value::<Ran>(line).map(|_| ()).map_err(|error| error.to_string())
    };
    assert_eq!(ran(read.clone()), Ok(()));
    let without = |name: &str| {
        let mut read = read.clone();
        read.as_object_mut().unwrap().remove(name);
        read
    };
    let mut no_inode = read.clone();
    no_inode["before"].as_object_mut().unwrap().remove("inode");
    let mut short_time = read.clone();
    short_time["after"]["changed"] = json!([4]);
    let mut more = read.clone();
    more["seen"] = json!(true);
    let cases = [
        (no_inode, "missing field `inode`"),
        (short_time, "invalid length 1"),
        (without("written_to"), "missing field `written_to`"),
        (without("at"), "missing field `at`"),
        (without("content"), "missing field `content`"),
        (more, "unknown field `seen`"),
    ];
    for (read, words) in cases {
        let error = ran(read).unwrap_err();
        assert!(error.contains(words), "{error}");
    }

    let scratch = Scratch::new();
    scratch.write("in", "1");
    let wrong: [(&str, &Change); 4] = [
        ("is no content of a file as the engine writes it", &|read| read.content.truncate(63)),
        ("is no content of a file as the engine writes it", &|read| read.content = read.content.to_uppercase()),
        ("says otherwise than its mode whether it may be executed", &|read| read.content += " x"),
        ("its stamp is of no file", &|read| read.before.mode = 0o040_755),
    ];
    for (words, change) in wrong {
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), reads_in(&scratch, change));
        let error = drive(&mut scratch.engine(&mut plugin), &[], 4).unwrap_err().to_string();
        assert!(error.contains(words) && error.contains("in:"), "{error}");
    }
    fs::set_permissions(scratch.path("in"), fs::Permissions::from_mode(0o755)).unwrap();
    let mut plugin =
        Closures::new(vec![unit("u")], |_, asked| yes(asked), reads_in(&scratch, |read| read.content.truncate(64)));
    let error = drive(&mut scratch.engine(&mut plugin), &[], 4).unwrap_err().to_string();
    assert!(error.contains("says otherwise than its mode whether it may be executed"), "{error}");
}
