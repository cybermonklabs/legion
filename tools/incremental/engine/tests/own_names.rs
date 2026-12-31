//! The store's own names of a file move its time of a change, and nothing else: the store notes each, and only those spare a
//! read. Any other move of that time, also a link that somebody else makes, costs one read and starts nothing. A file that
//! somebody writes in place, with its times and its rights put back, is never kept or handed out for what it was.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::{Asked, PutAnswer};
use incremental::plugin::OwnName;
use incremental::world::{Stamp, digest, files_read};
use std::fs;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::Duration;

/// The files that this process read are one list, and asking empties it: one test at a time.
static READS: Mutex<()> = Mutex::new(());

fn set_mode(path: &Path, mode: u32) {
    fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
}

/// Writes other bytes of the same size into the file at `path` in place, as somebody who gives it the right to write first,
/// and puts its time of a content change and its rights back: only its time of a change moves.
fn write_in_place(path: &Path, bytes: &[u8]) {
    let there = fs::metadata(path).unwrap();
    let (modified, mode) = (there.modified().unwrap(), there.permissions().mode());
    set_mode(path, 0o644);
    let mut file = fs::OpenOptions::new().write(true).truncate(true).open(path).unwrap();
    std::io::Write::write_all(&mut file, bytes).unwrap();
    file.set_modified(modified).unwrap();
    drop(file);
    set_mode(path, mode);
}

/// `u` reads `in` and writes what it read to `out`.
fn reader(scratch: &Scratch) -> Closures<'_> {
    let run = move |name: &str| {
        fs::write(scratch.path("out"), fs::read(scratch.path("in")).unwrap()).unwrap();
        with_path(done(name, vec![Asked::Alone(file("in"))]), "out", "out")
    };
    Closures::new(vec![unit("u")], |_, asked| yes(asked), run)
}

/// `in`, which nobody may write, with a second name beside the project where `names`, as a cache's entry is.
fn input(scratch: &Scratch, names: bool) {
    scratch.write("in", "one");
    set_mode(&scratch.path("in"), 0o444);
    if names {
        let cache = scratch.store_dir().with_file_name("cache");
        fs::create_dir_all(&cache).unwrap();
        fs::hard_link(scratch.path("in"), cache.join("in")).unwrap();
    }
    // A read is kept only of a file that changed a while before.
    sleep(Duration::from_millis(60));
}

/// How often the engine read files of the project and of the store in one run.
fn reads(scratch: &Scratch, run: impl FnOnce()) -> usize {
    files_read();
    run();
    let store = scratch.store_dir();
    files_read().into_iter().filter(|path| path.starts_with(scratch.path("")) || path.starts_with(&store)).count()
}

/// An input that nobody may write, with a second name that is a cache's entry, kept once, then written in place with its
/// times put back: the next run runs the unit, and its output has the new bytes. So with one name.
#[test]
fn an_input_written_in_place_with_its_times_put_back_is_no_input_of_what_was_kept() {
    for names in [true, false] {
        let scratch = Scratch::new();
        input(&scratch, names);
        let mut plugin = reader(&scratch);
        runs_then_keeps(&scratch, &mut plugin);
        write_in_place(&scratch.path("in"), b"TWO");
        let ends = scratch.drive(&mut plugin);
        assert!(matches!(ends["u"], End::Ran(..)), "two names {names}: {ends:?}");
        assert_eq!(scratch.read("out"), "TWO", "two names {names}");
    }
}

/// A name that somebody else makes of an input between two runs moves its time of a change alone: the input is read once,
/// the unit is kept, and the run after reads it no more.
#[test]
fn a_name_made_elsewhere_costs_one_read_and_no_start() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    input(&scratch, true);
    let mut plugin = reader(&scratch);
    runs_then_keeps(&scratch, &mut plugin);
    let elsewhere = scratch.store_dir().with_file_name("elsewhere");
    fs::hard_link(scratch.path("in"), &elsewhere).unwrap();
    sleep(Duration::from_millis(60));
    let mut ends = None;
    let first = reads(&scratch, || ends = Some(scratch.drive(&mut plugin)));
    assert_eq!(ends.unwrap()["u"], KEPT);
    assert_eq!(first, 1, "the input is read once");
    let mut ends = None;
    let second = reads(&scratch, || ends = Some(scratch.drive(&mut plugin)));
    assert_eq!(ends.unwrap()["u"], KEPT);
    assert_eq!(second, 0, "and then no more");
}

/// While `u` runs, its output becomes one more name of its own input, as where the output has the input's bytes and the host
/// links a cache entry of them in its place, and the input's rights are set as they were: its time of a change moves after its
/// read, by nobody but the host. The next run reads it against its digest and keeps the unit, and the one after reads no more.
#[test]
fn an_output_that_its_run_links_to_its_own_input_costs_a_read_and_no_start() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    input(&scratch, true);
    let run = |name: &str| {
        fs::read(scratch.path("in")).unwrap();
        // Of a run before, if there was one.
        fs::remove_file(scratch.path("out")).ok();
        fs::hard_link(scratch.path("in"), scratch.path("out")).unwrap();
        set_mode(&scratch.path("in"), 0o444);
        with_path(done(name, vec![Asked::Alone(file("in"))]), "out", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let first = scratch.drive(&mut plugin);
    assert!(matches!(first["u"], End::Ran(..)), "{first:?}");
    sleep(Duration::from_millis(60));
    let mut ends = None;
    let second = reads(&scratch, || ends = Some(scratch.drive(&mut plugin)));
    assert_eq!(ends.unwrap()["u"], KEPT, "the run after the link");
    assert!(second >= 1, "the input's time of a change moved by a name that the store did not make: it is read");
    let mut ends = None;
    let third = reads(&scratch, || ends = Some(scratch.drive(&mut plugin)));
    assert_eq!(ends.unwrap()["u"], KEPT, "the run after that");
    assert_eq!(third, 0, "and then no more");
}

/// `u` makes `a`, `b` and `c`, and the plug-in has each put back as a name of the store's object.
fn three_by_link(scratch: &Scratch) -> Closures<'_> {
    let run = move |name: &str| {
        let mut ran = done(name, Vec::new());
        for one in ["a", "b", "c"] {
            fs::write(scratch.path(one), one.repeat(1024)).unwrap();
            ran = with_path(ran, one, one);
        }
        ran
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    plugin.before_put = Some(Box::new(|_, puts| vec![PutAnswer::Link; puts.len()]));
    plugin
}

/// Takes the right to write from each object of the store, as a host's copy that the store keeps as its object is: only
/// such an object is put back as one more name of it.
fn objects_read_only(scratch: &Scratch) {
    for entry in fs::read_dir(scratch.store_dir().join("objects")).unwrap() {
        set_mode(&entry.unwrap().path(), 0o444);
    }
}

/// Over four commands: the run; the outputs removed and put back by names of the objects, which the store wrote itself;
/// the outputs removed again, which moves the time of a change of each object, so each is read once before its new name;
/// and a command after it, which reads no object at all.
#[test]
fn a_removal_of_outputs_costs_one_read_of_each_object_and_the_next_command_none() {
    let _alone = READS.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    let mut plugin = three_by_link(&scratch);
    let objects =
        |read: &[PathBuf]| read.iter().filter(|path| path.starts_with(scratch.store_dir().join("objects"))).count();
    let command = |plugin: &mut Closures, remove: bool| {
        if remove {
            ["a", "b", "c"].iter().for_each(|one| fs::remove_file(scratch.path(one)).unwrap());
        }
        files_read();
        let ends = scratch.drive(plugin);
        (ends, files_read())
    };
    let (ends, _) = command(&mut plugin, false);
    objects_read_only(&scratch);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    sleep(Duration::from_millis(60));
    let (ends, second) = command(&mut plugin, true);
    assert!(matches!(ends["u"], End::Restored(_)), "{ends:?}");
    let object = scratch.store_dir().join("objects").join(digest("a".repeat(1024).as_bytes()));
    let inode = |path: &Path| fs::metadata(path).unwrap().ino();
    assert_eq!(inode(&scratch.path("a")), inode(&object), "put back as a name of the object");
    assert!(objects(&second) <= 3, "at most one read of each object: {second:?}");
    sleep(Duration::from_millis(60));
    let (ends, third) = command(&mut plugin, true);
    assert!(matches!(ends["u"], End::Restored(_)), "{ends:?}");
    assert_eq!(objects(&third), 3, "the removal moved each object's time of a change: one read of each: {third:?}");
    let (ends, fourth) = command(&mut plugin, false);
    assert_eq!(ends["u"], KEPT);
    assert_eq!(objects(&fourth), 0, "nothing touched them since: {fourth:?}");
}

/// An output that was put back as a name of the store's object is written in place, with its times and its rights put back:
/// that writes the object too. Nothing is put back from it again: it goes to `damaged/` with what was written, the unit
/// runs, and its output has its own bytes again. The store hands out no file with those bytes.
#[test]
fn an_object_written_through_the_output_it_became_is_never_given_out() {
    let scratch = Scratch::new();
    let mut plugin = three_by_link(&scratch);
    scratch.drive(&mut plugin);
    objects_read_only(&scratch);
    sleep(Duration::from_millis(60));
    fs::remove_file(scratch.path("a")).unwrap();
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Restored(_)), "{ends:?}");
    let a = "a".repeat(1024);
    let object = scratch.store_dir().join("objects").join(digest(a.as_bytes()));
    write_in_place(&scratch.path("a"), "A".repeat(1024).as_bytes());
    fs::remove_file(scratch.path("a")).unwrap();
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    assert_eq!(scratch.read("a"), a);
    let damaged: Vec<PathBuf> =
        fs::read_dir(scratch.store_dir().join("damaged")).unwrap().map(|entry| entry.unwrap().path()).collect();
    assert_eq!(damaged.len(), 1, "{damaged:?}");
    assert_eq!(fs::read(&damaged[0]).unwrap(), "A".repeat(1024).as_bytes());
    assert_eq!(fs::read(&object).unwrap(), a.as_bytes(), "the run made a good object again");
}

/// The plug-in hears each name that the store made itself of an output as it puts it back: the path, and the stamps right
/// before the step and right after it, which differ in the time of a change alone. The last one of each output is its stamp
/// now, so whatever the plug-in found out about the file before holds with it.
#[test]
fn the_plug_in_hears_each_name_that_the_store_made_itself() {
    let scratch = Scratch::new();
    let mut plugin = three_by_link(&scratch);
    scratch.drive(&mut plugin);
    objects_read_only(&scratch);
    sleep(Duration::from_millis(60));
    plugin.named.borrow_mut().clear();
    ["a", "b", "c"].iter().for_each(|one| fs::remove_file(scratch.path(one)).unwrap());
    let ends = scratch.drive(&mut plugin);
    assert!(matches!(ends["u"], End::Restored(_)), "{ends:?}");
    let heard: Vec<OwnName> = plugin.named.take().into_iter().flatten().collect();
    for named in &heard {
        assert_eq!(Stamp { changed: named.before.changed, ..named.after }, named.before, "{named:?}");
    }
    for one in ["a", "b", "c"] {
        let last = heard.iter().rev().find(|named| named.path == scratch.path(one));
        let there = fs::symlink_metadata(scratch.path(one)).unwrap();
        let now = Stamp {
            file: (there.dev(), there.ino()),
            size: there.size(),
            mode: there.mode(),
            changed: (there.ctime(), there.ctime_nsec()),
            modified: (there.mtime(), there.mtime_nsec()),
        };
        assert_eq!(last.map(|named| named.after), Some(now), "{one}: {heard:?}");
    }
}
