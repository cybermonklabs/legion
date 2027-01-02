//! A file of stamps that an older engine wrote. Two older layouts had one name, "incremental stamps 3": one held the files
//! read once, the other the links of each file. So the store reads no file of stamps of an older version, and each file is
//! read once more after the update.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Answer, Asked, Why};
use incremental::world::{Known, ReadOnce, Stamp, Stamps, digest, files_read, user};
use std::collections::BTreeMap;
use std::fs::{self, Metadata};
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::Duration;

/// The files that this process read are one list, and asking empties it: one test at a time.
static READS: Mutex<()> = Mutex::new(());

/// A layout of the file of stamps: its first line, whether it has the files read once, and whether it has the links of each
/// file.
type Layout = (&'static str, bool, bool);

/// The layout of this version, which the store reads. It begins with the user who found them.
const THIS: Layout = ("incremental stamps 5", true, true);

/// The older layouts.
const OLDER: [Layout; 4] = [
    ("incremental stamps 4", true, true),
    ("incremental stamps 2", false, false),
    ("incremental stamps 3", true, false),
    ("incremental stamps 3", false, true),
];

/// The bytes of a file of the engine, written as the engine writes them.
#[derive(Default)]
struct Bytes(Vec<u8>);

impl Bytes {
    fn number(&mut self, mut number: u64) {
        while number >= 0x80 {
            self.0.push(number as u8 | 0x80);
            number >>= 7;
        }
        self.0.push(number as u8);
    }

    fn bytes(&mut self, bytes: &[u8]) {
        self.number(bytes.len() as u64);
        self.0.extend_from_slice(bytes);
    }

    fn stamp(&mut self, path: &Path, stamp: &Stamp) {
        self.bytes(path.as_os_str().as_bytes());
        for number in [stamp.file.0, stamp.file.1, stamp.size, u64::from(stamp.mode)] {
            self.number(number);
        }
        for number in [stamp.changed.0, stamp.changed.1, stamp.modified.0, stamp.modified.1] {
            self.number(number.cast_unsigned());
        }
    }
}

/// These stamps as a file in this layout.
fn written(stamps: &Stamps, (first, with_once, with_links): Layout) -> Vec<u8> {
    let mut to = Bytes::default();
    if first == THIS.0 {
        to.bytes(user().as_bytes());
    }
    to.bytes(stamps.whose.as_bytes());
    to.number(stamps.files.len() as u64);
    for (path, Known { stamp, content, may, links }) in &stamps.files {
        to.stamp(path, stamp);
        to.0.push(u8::from(content.is_some()));
        if let Some(content) = content {
            to.bytes(content.as_bytes());
        }
        to.0.push(*may);
        if with_links {
            to.number(*links);
        }
    }
    if with_once {
        to.number(stamps.once.len() as u64);
        for (path, ReadOnce { stamp, content, at }) in &stamps.once {
            to.stamp(path, stamp);
            to.bytes(content.as_bytes());
            to.number(*at);
        }
    }
    [format!("{first} {}\n", digest(&to.0)).into_bytes(), to.0].concat()
}

/// The stamp of a file, as the engine takes it.
fn stamp(there: &Metadata) -> Stamp {
    Stamp {
        file: (there.dev(), there.ino()),
        size: there.size(),
        mode: there.mode(),
        changed: (there.ctime(), there.ctime_nsec()),
        modified: (there.mtime(), there.mtime_nsec()),
    }
}

/// An older engine's file of stamps says that `in` was read at the stamp that it has now, but `in` changed after that read.
/// The store reads no file of an older version, so the unit sees the change and runs. The control: the same stamps in this
/// version's layout are taken, and the unit is kept with what `in` held before. So would it be by a reader that took the
/// older file.
#[test]
fn a_file_of_stamps_of_an_older_version_hides_no_change() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    for layout in [THIS].into_iter().chain(OLDER) {
        let case = format!("{layout:?}");
        let scratch = Scratch::new();
        scratch.write("in", "1");
        // Old enough that a write from now on gives it another time, and that a read of it is kept.
        sleep(Duration::from_millis(100));
        let run = |name: &str| done(name, vec![Asked::Alone(file("in"))]);
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        runs_then_keeps(&scratch, &mut plugin);
        let mut stamps = scratch.store().stamps().unwrap();
        scratch.write("in", "2");
        sleep(Duration::from_millis(100));
        let known = stamps.files.get_mut(&scratch.path("in")).expect("the file is among the stamps");
        assert_eq!(known.content, Some(digest(b"1")), "{case}");
        known.stamp = stamp(&fs::metadata(scratch.path("in")).unwrap());
        fs::write(scratch.store_dir().join("stamps"), written(&stamps, layout)).unwrap();
        if layout == THIS {
            assert_eq!(scratch.store().stamps().unwrap(), stamps, "the store reads what this writes");
            assert_eq!(scratch.drive(&mut plugin)["u"], KEPT, "the planted stamp is taken");
            continue;
        }
        let ends = scratch.drive(&mut plugin);
        let now = Answer::Found(digest(b"2"));
        assert!(
            matches!(&ends["u"], End::Ran(Why::Changed { now: found, .. }, _) if *found == now),
            "{case}: {ends:?}"
        );
    }
}

/// How often the engine read each file of the project in a run of these units, which are all kept.
fn reads(scratch: &Scratch, plugin: &mut Closures) -> BTreeMap<PathBuf, usize> {
    files_read();
    let ends = scratch.drive(plugin);
    assert!(ends.values().all(|end| *end == KEPT), "{ends:?}");
    let mut counts = BTreeMap::new();
    for path in files_read().into_iter().filter(|path| path.starts_with(scratch.path(""))) {
        *counts.entry(path).or_insert(0) += 1;
    }
    counts
}

/// After the update the store has no stamps that it reads, so each file is read once more, as where there were none, and in
/// the run after that none is read again. The control: with this version's file of stamps, no file is read.
#[test]
fn after_the_update_each_file_is_read_once_more_and_then_not_again() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let names = ["in/a", "in/b", "in/c"];
    for layout in [None].into_iter().chain(OLDER.map(Some)) {
        let case = format!("{layout:?}");
        let scratch = Scratch::new();
        names.iter().for_each(|name| scratch.write(name, name));
        sleep(Duration::from_millis(100));
        let run = |name: &str| done(name, names.iter().map(|one| Asked::Alone(file(one))).collect());
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        runs_then_keeps(&scratch, &mut plugin);
        assert_eq!(reads(&scratch, &mut plugin), BTreeMap::new(), "{case}: this version's stamps hold");
        let path = scratch.store_dir().join("stamps");
        match layout {
            None => fs::remove_file(&path).unwrap(),
            Some(layout) => {
                let stamps = scratch.store().stamps().unwrap();
                assert_eq!(names.map(|name| stamps.files.contains_key(&scratch.path(name))), [true; 3], "{case}");
                fs::write(&path, written(&stamps, layout)).unwrap();
            }
        }
        let each_once: BTreeMap<PathBuf, usize> = names.iter().map(|name| (scratch.path(name), 1)).collect();
        assert_eq!(reads(&scratch, &mut plugin), each_once, "{case}: each file once more");
        assert_eq!(reads(&scratch, &mut plugin), BTreeMap::new(), "{case}: and not again");
    }
}
