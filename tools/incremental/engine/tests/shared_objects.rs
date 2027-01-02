//! A file of the store that has other names. A file that has several links and that nobody may write is not read again in a
//! later run where only another link of it went, and a collection takes the age of a file of the store with several names
//! from its newest name.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::store::LOOKED_AT;
use incremental::world::{digest, files_read};
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::sync::Mutex;
use std::thread::sleep;
use std::time::{Duration, Instant, SystemTime};

/// The files that this process read are one list, and asking empties it: the tests that count reads take this first.
static READS: Mutex<()> = Mutex::new(());

/// Where the store keeps the object of these bytes.
fn object(scratch: &Scratch, bytes: &[u8]) -> PathBuf {
    scratch.store_dir().join("objects").join(digest(bytes))
}

fn set_mode(path: &Path, mode: u32) {
    fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
}

/// A file of `scratch` or `objects` that has another name, as one that a host linked there, goes by the newest of its times: a
/// collection takes its age from its time of a change, which each new name moves. A file with one name goes by when it was
/// written.
#[test]
fn a_file_with_several_names_is_as_old_as_its_newest_name_in_the_store() {
    let scratch = Scratch::new();
    let run = |name: &str| {
        fs::write(scratch.path("out.txt"), b"made").unwrap();
        with_path(done(name, Vec::new()), "out", "out.txt")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    runs_then_keeps(&scratch, &mut plugin);
    let store = scratch.store_dir();
    let cache = store.with_file_name("cache");
    fs::create_dir_all(&cache).unwrap();
    let long_ago = SystemTime::now() - Duration::from_secs(2 * 24 * 60 * 60);
    for name in ["shared", "alone"] {
        fs::write(cache.join(name), name).unwrap();
        fs::File::options().write(true).open(cache.join(name)).unwrap().set_modified(long_ago).unwrap();
    }
    fs::hard_link(cache.join("shared"), store.join("scratch").join("shared")).unwrap();
    fs::hard_link(cache.join("shared"), object(&scratch, b"shared")).unwrap();
    // The control: a file of the store's own, as old, with one name.
    fs::rename(cache.join("alone"), object(&scratch, b"alone")).unwrap();
    scratch.store().collect(Duration::from_secs(30 * 24 * 60 * 60), LOOKED_AT).unwrap();
    assert!(store.join("scratch").join("shared").exists());
    assert!(object(&scratch, b"shared").exists());
    assert!(!object(&scratch, b"alone").exists(), "the control");
    assert!(object(&scratch, b"made").exists(), "a record names it");
}

/// What a host that checks its outputs out by hard links does: each output can't be written, and another name of it is in
/// the host's cache. Once that one goes, the file's time of a change moves, and nothing else of it. That is no name of the
/// store's: who makes the file writable, writes it, and puts its times and its rights back moves no more. So each file is
/// read once, nothing starts, and the run after reads none again. Gives how long the run that read took.
fn links_go(count: usize, size: usize) -> Duration {
    let _alone = READS.lock().unwrap_or_else(std::sync::PoisonError::into_inner);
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
    let project = |read: Vec<PathBuf>| read.into_iter().filter(|path| path.starts_with(scratch.path(""))).count();
    files_read();
    let began = Instant::now();
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    let took = began.elapsed();
    assert_eq!(project(files_read()), count, "each file is read once");
    assert_eq!(scratch.drive(&mut plugin)["u"], KEPT);
    assert_eq!(project(files_read()), 0, "and then not again");
    took
}

#[test]
fn a_file_is_read_once_where_another_link_of_it_went_and_then_not_again() {
    links_go(3, 1024);
}

/// The same with 300 files of 1 MiB. It says how long the run that read them took.
#[test]
#[ignore = "300 MiB: run it by name"]
fn three_hundred_files_of_a_mebibyte_are_read_once_where_another_link_of_each_went() {
    let took = links_go(300, 1 << 20);
    eprintln!("the run after the other links went took {} ms", took.as_millis());
}
