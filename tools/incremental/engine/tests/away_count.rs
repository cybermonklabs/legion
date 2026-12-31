//! Counts the calls of the system that one restore makes: 1,000 single files that come back over 1,000 files of the unit's own,
//! and one directory of 1,000 files that comes back over the unit's own directory. A count, not a test: run it with `--ignored`,
//! on two commits, and compare.
//!
//! This binary takes the place of the calls that look at, open, make, rename and remove a path, counts each by the call and by
//! where its path is, and forwards each unchanged.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::{self, End};
use incremental::engine::Engine;
use incremental::message::{Asked, Output, Ran, Unit};
use incremental::place::Below;
use incremental::store::{Maker, Store};
use incremental::world::World;
use std::collections::BTreeMap;
use std::ffi::{CStr, c_char, c_int, c_uint};
use std::fs;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Mutex, PoisonError};

const CALLS: [&str; 12] =
    ["statx", "lstat", "stat", "fstatat", "open", "openat", "unlink", "unlinkat", "rmdir", "rename", "link", "mkdir"];
const WHERE: [&str; 4] = ["project", "store", "by a directory", "other"];

static COUNTS: [[AtomicU64; 4]; 12] = [const { [const { AtomicU64::new(0) }; 4] }; 12];
static COUNTING: AtomicBool = AtomicBool::new(false);
static TURN: Mutex<()> = Mutex::new(());

fn count(call: usize, dirfd: c_int, path: *const c_char) {
    if !COUNTING.load(Ordering::Relaxed) || path.is_null() {
        return;
    }
    // SAFETY: as the call, a string that ends with a zero.
    let path = unsafe { CStr::from_ptr(path) }.to_bytes();
    let has = |part: &[u8]| path.windows(part.len()).any(|window| window == part);
    let place = if !path.starts_with(b"/") && dirfd != libc::AT_FDCWD {
        2
    } else if has(b"/project/") {
        0
    } else if has(b"/store/") || has(b"/store") {
        1
    } else {
        3
    };
    COUNTS[call][place].fetch_add(1, Ordering::Relaxed);
}

/// # Safety
/// As `statx`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn statx(
    dirfd: c_int,
    path: *const c_char,
    flags: c_int,
    mask: c_uint,
    buf: *mut libc::statx,
) -> c_int {
    count(0, dirfd, path);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_statx, dirfd, path, flags, mask, buf) as c_int }
}

/// # Safety
/// As `lstat64`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn lstat64(path: *const c_char, buf: *mut libc::stat64) -> c_int {
    count(1, libc::AT_FDCWD, path);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_newfstatat, libc::AT_FDCWD, path, buf, libc::AT_SYMLINK_NOFOLLOW) as c_int }
}

/// # Safety
/// As `stat64`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn stat64(path: *const c_char, buf: *mut libc::stat64) -> c_int {
    count(2, libc::AT_FDCWD, path);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_newfstatat, libc::AT_FDCWD, path, buf, 0) as c_int }
}

/// # Safety
/// As `fstatat64`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn fstatat64(dirfd: c_int, path: *const c_char, buf: *mut libc::stat64, flags: c_int) -> c_int {
    count(3, dirfd, path);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_newfstatat, dirfd, path, buf, flags) as c_int }
}

/// # Safety
/// As `open64`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn open64(path: *const c_char, flags: c_int, mode: c_uint) -> c_int {
    count(4, libc::AT_FDCWD, path);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_openat, libc::AT_FDCWD, path, flags, mode) as c_int }
}

/// # Safety
/// As `openat64`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn openat64(dirfd: c_int, path: *const c_char, flags: c_int, mode: c_uint) -> c_int {
    count(5, dirfd, path);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_openat, dirfd, path, flags, mode) as c_int }
}

/// # Safety
/// As `unlink`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn unlink(path: *const c_char) -> c_int {
    count(6, libc::AT_FDCWD, path);
    // SAFETY: the argument, as given.
    unsafe { libc::syscall(libc::SYS_unlinkat, libc::AT_FDCWD, path, 0) as c_int }
}

/// # Safety
/// As `unlinkat`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn unlinkat(dirfd: c_int, path: *const c_char, flags: c_int) -> c_int {
    count(7, dirfd, path);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_unlinkat, dirfd, path, flags) as c_int }
}

/// # Safety
/// As `rmdir`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn rmdir(path: *const c_char) -> c_int {
    count(8, libc::AT_FDCWD, path);
    // SAFETY: the argument, as given.
    unsafe { libc::syscall(libc::SYS_unlinkat, libc::AT_FDCWD, path, libc::AT_REMOVEDIR) as c_int }
}

/// # Safety
/// As `rename`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn rename(from: *const c_char, to: *const c_char) -> c_int {
    count(9, libc::AT_FDCWD, from);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_renameat2, libc::AT_FDCWD, from, libc::AT_FDCWD, to, 0) as c_int }
}

/// # Safety
/// As `renameat2`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn renameat2(
    old_dir: c_int,
    old: *const c_char,
    new_dir: c_int,
    new: *const c_char,
    flags: c_uint,
) -> c_int {
    count(9, old_dir, old);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_renameat2, old_dir, old, new_dir, new, flags) as c_int }
}

/// # Safety
/// As `linkat`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn linkat(
    old_dir: c_int,
    old: *const c_char,
    new_dir: c_int,
    new: *const c_char,
    flags: c_int,
) -> c_int {
    count(10, new_dir, new);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_linkat, old_dir, old, new_dir, new, flags) as c_int }
}

/// # Safety
/// As `mkdir`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn mkdir(path: *const c_char, mode: libc::mode_t) -> c_int {
    count(11, libc::AT_FDCWD, path);
    // SAFETY: the arguments, as given.
    unsafe { libc::syscall(libc::SYS_mkdirat, libc::AT_FDCWD, path, mode) as c_int }
}

/// Units that say what they make, in `says/<unit>`, separated by `, `: `path = text` is a file with that text, `path/ = name:text;…`
/// a directory with these files. Each run makes it anew.
fn run_says(scratch: &Scratch, name: &str) -> Ran {
    let mut ran = done(name, vec![Asked::Alone(file(&format!("says/{name}")))]);
    for (number, one) in scratch.read(&format!("says/{name}")).split(", ").enumerate() {
        let at = |path: &str| scratch.path(path);
        let path = match one.split_once("/ = ") {
            Some((path, files)) => {
                let _ = fs::remove_dir_all(at(path));
                fs::create_dir_all(at(path)).unwrap();
                for one in files.split(';') {
                    let (name, text) = one.split_once(':').unwrap();
                    fs::write(at(&format!("{path}/{name}")), text).unwrap();
                }
                path
            }
            None => {
                let (path, text) = one.split_once(" = ").unwrap();
                scratch.write(path, text);
                path
            }
        };
        let path = Below { place: String::new(), path: path.to_owned() };
        ran.outputs.insert(format!("output {number}"), Output::Path(path));
    }
    ran
}

fn drive_says(scratch: &Scratch, says: &str) -> BTreeMap<String, End> {
    scratch.write("says/u", says);
    let units: Vec<Unit> = vec![unit("u")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name: &str| run_says(scratch, name));
    plugin.root = Some(scratch.path(""));
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    let maker = Maker { by: [("project".to_owned(), "here".to_owned())].into(), ..Maker::default() };
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), maker).unwrap();
    drive::drive(&mut engine, &[], 1).unwrap()
}

fn is_restored(ends: &BTreeMap<String, End>) -> bool {
    matches!(ends.get("u"), Some(End::Restored(_)))
}

/// Runs `first`, then `second`, then counts the run that says `first` again, which puts the first result back.
fn counted(first: &str, second: &str, files: u64) {
    let scratch = Scratch::new();
    drive_says(&scratch, first);
    drive_says(&scratch, second);
    COUNTS.iter().flatten().for_each(|one| one.store(0, Ordering::Relaxed));
    COUNTING.store(true, Ordering::SeqCst);
    let ends = drive_says(&scratch, first);
    COUNTING.store(false, Ordering::SeqCst);
    assert!(is_restored(&ends), "UNKNOWN: u was not put back: {ends:?}");
    let mut all = 0;
    println!("{:<10} {:>16} {:>10} {:>10}", "call", "where", "count", "per file");
    for (call, name) in CALLS.iter().enumerate() {
        for (place, label) in WHERE.iter().enumerate() {
            let n = COUNTS[call][place].load(Ordering::Relaxed);
            all += n;
            if n > 0 {
                println!("{name:<10} {label:>16} {n:>10} {:>10.3}", n as f64 / files as f64);
            }
        }
    }
    println!("{:<10} {:>16} {all:>10} {:>10.3}", "all", "", all as f64 / files as f64);
    let project: u64 = COUNTS.iter().map(|places| places[0].load(Ordering::Relaxed)).sum();
    assert!(project > 0, "UNKNOWN: no call in the project was counted: the hooks never fired");
}

#[test]
#[ignore = "a count, not a test: run it with --ignored"]
fn count_of_a_restore_of_1000_single_files_over_1000() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let says = |text: &str| (0..1000).map(|n| format!("out/f{n} = {text}{n}")).collect::<Vec<_>>().join(", ");
    counted(&says("ONE"), &says("TWO"), 1000);
}

#[test]
#[ignore = "a count, not a test: run it with --ignored"]
fn count_of_a_restore_of_one_directory_of_1000_files_over_one() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let says =
        |text: &str| format!("out/d/ = {}", (0..1000).map(|n| format!("f{n}:{text}{n}")).collect::<Vec<_>>().join(";"));
    counted(&says("ONE"), &says("TWO"), 1000);
}
