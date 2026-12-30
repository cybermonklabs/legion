//! A host that keeps a copy of each output of its own, in its cache say, names that copy with the output
//! ([`incremental::message::Ran::copies`]). The store keeps that file itself as its object, in place of a copy of its own,
//! where it is no link, nobody may write it, it is this user's on the file system of the store, and the engine finds the same
//! bytes in it. Else the store copies the output, as it does where the host names nothing. An object that somebody wrote to
//! through another name is never put back: its unit runs, and one line names the object. And a file that has several links
//! and that nobody may write is not read again in a later run where only another link of it went.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::Why;
use incremental::world::{digest, files_read};
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::thread::sleep;
use std::time::{Duration, Instant, SystemTime};

/// The notes that the engine said, in all tests of this file.
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());

fn told(text: &str) {
    TOLD.lock().unwrap().push(text.to_owned());
}

/// The device and inode of the file at this path.
fn number(path: &Path) -> (u64, u64) {
    let there = fs::metadata(path).unwrap();
    (there.dev(), there.ino())
}

/// Where the store keeps the object of these bytes.
fn object(scratch: &Scratch, bytes: &[u8]) -> PathBuf {
    scratch.store_dir().join("objects").join(digest(bytes))
}

/// The host's copy, beside the project and the store.
fn copy_of(scratch: &Scratch) -> PathBuf {
    scratch.store_dir().with_file_name("cache").join("out")
}

fn set_mode(path: &Path, mode: u32) {
    fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
}

/// `u` makes `out.txt` with `bytes`, and the host names `copy` as its copy of it, which it makes anew with `copy_has`, as
/// `mode` says.
fn maker<'a>(scratch: &'a Scratch, bytes: &'a [u8], copy_has: &'a [u8], mode: u32) -> Closures<'a> {
    let run = move |name: &str| {
        fs::write(scratch.path("out.txt"), bytes).unwrap();
        let copy = copy_of(scratch);
        fs::create_dir_all(copy.parent().unwrap()).unwrap();
        let _ = fs::remove_file(&copy);
        fs::write(&copy, copy_has).unwrap();
        set_mode(&copy, mode);
        let mut ran = with_path(done(name, Vec::new()), "out", "out.txt");
        ran.copies.insert(scratch.path("out.txt"), copy);
        ran
    };
    Closures::new(vec![unit("u")], |_, asked| yes(asked), run)
}

#[test]
fn the_copy_of_the_host_is_the_object() {
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"made", 0o444);
    runs_then_keeps(&scratch, &mut plugin);
    assert_eq!(number(&object(&scratch, b"made")), number(&copy_of(&scratch)));
    assert_eq!(fs::read(copy_of(&scratch)).unwrap(), b"made");
}

/// The control for the test before: a copy with other bytes of the same size is not taken, and stays as it is.
#[test]
fn a_copy_with_other_bytes_is_not_the_object() {
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"mad3", 0o444);
    runs_then_keeps(&scratch, &mut plugin);
    let object = object(&scratch, b"made");
    assert_ne!(number(&object), number(&copy_of(&scratch)));
    assert_eq!(fs::read(object).unwrap(), b"made");
    assert_eq!(fs::read(copy_of(&scratch)).unwrap(), b"mad3");
}

/// Its owner could write the object through that name in place, with no time that the engine can see moving later.
#[test]
fn a_copy_that_may_be_written_is_not_the_object() {
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"made", 0o644);
    runs_then_keeps(&scratch, &mut plugin);
    assert_ne!(number(&object(&scratch, b"made")), number(&copy_of(&scratch)));
}

/// A collection removes an object that no record names once it was written a day ago, and a run names its objects only after
/// it kept them: a copy that was written two days ago would go meanwhile. The store makes its own then.
#[test]
fn a_copy_that_was_written_long_ago_is_not_the_object() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        fs::write(scratch.path("out.txt"), b"made").unwrap();
        let copy = copy_of(&scratch);
        fs::create_dir_all(copy.parent().unwrap()).unwrap();
        let _ = fs::remove_file(&copy);
        fs::write(&copy, b"made").unwrap();
        set_mode(&copy, 0o444);
        let long_ago = SystemTime::now() - Duration::from_secs(2 * 24 * 60 * 60);
        fs::File::open(&copy).unwrap().set_modified(long_ago).unwrap();
        let mut ran = with_path(done(name, Vec::new()), "out", "out.txt");
        ran.copies.insert(scratch.path("out.txt"), copy);
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let object = object(&scratch, b"made");
    assert_ne!(number(&object), number(&copy_of(&scratch)));
    assert_eq!(fs::read(object).unwrap(), b"made");
}

/// `u` makes `a.txt`, and its copy may be written; `v` makes `b.txt` with the same bytes after it, and its copy can be the
/// object. The object that `u` left, another file, goes for that one, as it would for one that the store makes.
#[test]
fn an_object_that_is_another_file_goes_for_the_copy() {
    let scratch = Scratch::new();
    let cache = scratch.store_dir().with_file_name("cache");
    let run = |name: &str| {
        let (path, mode) = if name == "u" { ("a.txt", 0o644) } else { ("b.txt", 0o444) };
        fs::write(scratch.path(path), b"made").unwrap();
        fs::create_dir_all(&cache).unwrap();
        fs::write(cache.join(name), b"made").unwrap();
        set_mode(&cache.join(name), mode);
        let mut ran = with_path(done(name, Vec::new()), "out", path);
        ran.copies.insert(scratch.path(path), cache.join(name));
        ran
    };
    let mut plugin = Closures::new(vec![unit("u"), needs("v", &["u"])], |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    assert!(ends.values().all(|end| *end == End::Ran(Why::NoRecord, None)), "{ends:?}");
    assert_eq!(number(&object(&scratch, b"made")), number(&cache.join("v")));
    assert_ne!(number(&cache.join("u")), number(&cache.join("v")));
}

/// Somebody writes to the copy, which is the object: that is not put back where the output is gone. The unit runs, one line
/// says why, and its run makes a good object again.
#[test]
fn an_object_that_was_written_through_the_copy_is_not_put_back() {
    incremental::aside::tell_by(told);
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"made", 0o444);
    scratch.drive(&mut plugin);
    let copy = copy_of(&scratch);
    set_mode(&copy, 0o644);
    fs::write(&copy, b"mad3").unwrap();
    set_mode(&copy, 0o444);
    fs::remove_file(scratch.path("out.txt")).unwrap();
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(&ends["u"], End::Ran(Why::OutputLost(name), _) if name == "out"), "{ends:?}");
    let object = object(&scratch, b"made");
    let line =
        format!("u: its output out is not put back: the store's file {} has other bytes than it had", object.display());
    assert_eq!(TOLD.lock().unwrap().iter().filter(|one| **one == line).count(), 1, "{line}");
    assert_eq!(scratch.read("out.txt"), "made");
    assert_eq!(fs::read(&object).unwrap(), b"made");
}

/// A host that keeps its cache by the store's records asks the store for their files ([`incremental::store::Store::file`]).
/// One that this process checked and that was written since through the copy is checked again, and is not given.
#[test]
fn an_object_that_was_written_after_its_check_is_checked_again() {
    let scratch = Scratch::new();
    let mut plugin = maker(&scratch, b"made", b"made", 0o444);
    scratch.drive(&mut plugin);
    let store = scratch.store();
    let named = || store.outputs_named("out").unwrap().into_iter().map(|(_, file)| file).collect::<Vec<_>>();
    assert_eq!(named(), [object(&scratch, b"made")]);
    let copy = copy_of(&scratch);
    set_mode(&copy, 0o644);
    fs::write(&copy, b"mad3").unwrap();
    set_mode(&copy, 0o444);
    assert_eq!(named(), Vec::<PathBuf>::new());
}

/// What a host that checks its outputs out by hard links does: each output can't be written, and another name of it is in
/// the host's cache. Once that one goes, the file's time of a change moves, and nothing else of it.
fn links_go(count: usize, size: usize) -> Duration {
    let scratch = Scratch::new();
    let names: Vec<String> = (0..count).map(|number| format!("out{number}.bin")).collect();
    let run = |name: &str| {
        let mut ran = done(name, Vec::new());
        for (number, one) in names.iter().enumerate() {
            let mut bytes = vec![b'x'; size];
            bytes[..8].copy_from_slice(&(number as u64).to_le_bytes());
            fs::write(scratch.path(one), bytes).unwrap();
            ran = with_path(ran, one, one);
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    scratch.drive(&mut plugin);
    let cache = scratch.store_dir().with_file_name("cache");
    fs::create_dir_all(&cache).unwrap();
    for one in &names {
        set_mode(&scratch.path(one), 0o444);
        fs::hard_link(scratch.path(one), cache.join(one)).unwrap();
    }
    // A read is kept only of a file that changed a while before.
    sleep(Duration::from_millis(60));
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    for one in &names {
        fs::remove_file(cache.join(one)).unwrap();
    }
    sleep(Duration::from_millis(60));
    files_read();
    let began = Instant::now();
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    let took = began.elapsed();
    let read: Vec<PathBuf> = files_read().into_iter().filter(|path| path.starts_with(scratch.path(""))).collect();
    assert!(read.is_empty(), "{} of {count} files were read again, as {}", read.len(), read[0].display());
    took
}

#[test]
fn a_file_is_not_read_again_where_only_another_link_of_it_went() {
    links_go(3, 1024);
}

/// The same with 300 files of 1 MiB. It says how long the run took.
#[test]
#[ignore = "300 MiB: run it by name"]
fn three_hundred_files_of_a_mebibyte_are_not_read_again_where_another_link_of_each_went() {
    let took = links_go(300, 1 << 20);
    eprintln!("the run after the other links went took {} ms", took.as_millis());
}
