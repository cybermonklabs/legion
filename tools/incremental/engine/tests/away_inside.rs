//! Scenes inside a directory that the engine moved to a name of its own, to take it away or to put an output in its place. A
//! program whose working directory is in that directory saves a file there by a rename, as an editor does, after the engine looked
//! at what is in it and before it removes that file. The save comes as the engine removes the file before it, `a`, and replaces
//! `b`. This binary takes the place of `unlink`, and forwards each call unchanged.
#![allow(missing_docs)]

use incremental::away::{self, Expect, Look, Note, Other, Outcome};
use std::ffi::{CStr, CString, OsStr, c_char, c_int};
use std::fs;
use std::os::unix::ffi::OsStrExt;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Mutex, PoisonError};

static ARMED: AtomicBool = AtomicBool::new(false);
static FIRED: AtomicBool = AtomicBool::new(false);
static TURN: Mutex<()> = Mutex::new(());

/// Saves `PERSON` as `b` beside this file by a rename, where it is `a` in a directory under a name of the engine's own, once.
fn fire(path: &Path) {
    let Some(dir) = path.parent() else { return };
    let is_private = dir.file_name().is_some_and(|name| name.as_bytes().starts_with(b".incremental-"));
    if !is_private || path.file_name() != Some(OsStr::new("a")) || !ARMED.swap(false, Ordering::SeqCst) {
        return;
    }
    let new = dir.join(".b.new");
    let (Ok(from), Ok(to)) =
        (CString::new(new.as_os_str().as_bytes()), CString::new(dir.join("b").as_os_str().as_bytes()))
    else {
        return;
    };
    // No panic here: this runs inside `unlink`, which can not unwind.
    if fs::write(&new, "PERSON").is_ok() {
        // SAFETY: both are paths that end with a NUL byte and live for the whole call.
        let renamed = unsafe {
            libc::syscall(libc::SYS_renameat2, libc::AT_FDCWD, from.as_ptr(), libc::AT_FDCWD, to.as_ptr(), 0)
        };
        FIRED.store(renamed == 0, Ordering::SeqCst);
    }
}

/// Every `unlink` of this process comes here.
///
/// # Safety
///
/// As `unlink`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn unlink(path: *const c_char) -> c_int {
    if !path.is_null() && ARMED.load(Ordering::SeqCst) {
        // SAFETY: as the call, a string that ends with a zero.
        let text = unsafe { CStr::from_ptr(path) }.to_bytes().to_vec();
        fire(Path::new(OsStr::from_bytes(&text)));
    }
    // SAFETY: the argument of `unlink`, as given.
    unsafe { libc::syscall(libc::SYS_unlinkat, libc::AT_FDCWD, path, 0) as c_int }
}

struct Scratch(PathBuf);

impl Scratch {
    fn new() -> Self {
        static NUMBER: AtomicUsize = AtomicUsize::new(0);
        let name = format!("away-inside-{}-{}", std::process::id(), NUMBER.fetch_add(1, Ordering::Relaxed));
        let root = std::env::temp_dir().join(name);
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(root.join("out")).expect("scratch");
        fs::create_dir_all(root.join("notes")).expect("scratch");
        Self(root)
    }

    fn at(&self, name: &str) -> PathBuf {
        self.0.join("out").join(name)
    }

    fn notes(&self) -> PathBuf {
        self.0.join("notes")
    }

    /// The directory `d` with `a` and `b`, as the engine found it.
    fn dir(&self) -> Expect {
        let at = self.at("d");
        fs::create_dir_all(&at).expect("d");
        fs::write(at.join("a"), "A").expect("a");
        fs::write(at.join("b"), "B").expect("b");
        Expect { look: Look::at(&at).expect("look"), content: None }
    }

    /// Where `PERSON` is below `out`.
    fn person(&self) -> Option<PathBuf> {
        fn below(dir: &Path) -> Option<PathBuf> {
            for entry in fs::read_dir(dir).ok()?.flatten() {
                let path = entry.path();
                let found = match fs::symlink_metadata(&path) {
                    Ok(there) if there.is_dir() => below(&path),
                    Ok(_) => fs::read(&path).is_ok_and(|bytes| bytes == b"PERSON").then_some(path),
                    Err(_) => None,
                };
                if found.is_some() {
                    return found;
                }
            }
            None
        }
        below(&self.at(""))
    }
}

impl Drop for Scratch {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

fn arm() {
    FIRED.store(false, Ordering::SeqCst);
    ARMED.store(true, Ordering::SeqCst);
}

/// What was saved is at its place, or below where the outcome says that the directory lies now.
fn person_stays(scratch: &Scratch, outcome: &Result<Outcome, std::io::Error>) {
    ARMED.store(false, Ordering::SeqCst);
    assert!(
        FIRED.load(Ordering::SeqCst),
        "UNKNOWN: the hook never fired, nothing removed d/a under a name of its own: {outcome:?}"
    );
    let Some(found) = scratch.person() else {
        panic!("--> LOST FILE: the file that somebody saved by a rename into d as it went is gone: {outcome:?}");
    };
    let beside = outcome.as_ref().ok().and_then(|outcome| outcome.beside.clone());
    assert!(
        found == scratch.at("d/b") || beside.is_some_and(|beside| found.starts_with(beside)),
        "--> LOST FILE in silence: what somebody saved lies at {}, and the outcome does not name it: {outcome:?}",
        found.display()
    );
}

/// A directory goes: it was moved to a name of its own and found as it was. Somebody saves `b` in it by a rename as `a` goes.
#[test]
fn a_file_saved_by_a_rename_into_a_directory_as_it_goes_stays() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    let there = scratch.dir();
    arm();
    let outcome = away::take_away(&scratch.at("d"), &scratch.notes(), &there);
    person_stays(&scratch, &outcome);
}

/// An output comes in where the directory stands, which may go: the two change places, and the directory is found as it was.
/// Somebody saves `b` in it by a rename as `a` goes.
#[test]
fn a_file_saved_by_a_rename_into_a_directory_that_an_output_replaces_stays() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    let there = scratch.dir();
    let at = scratch.at("d");
    let private = away::private_name(&at);
    let note = Note::of(&scratch.notes(), &private).expect("note");
    fs::write(&private, "OURS").expect("ours");
    arm();
    let outcome = note.put_in(&at, &there, Other::Beside);
    person_stays(&scratch, &outcome);
    assert_eq!(fs::read(&at).ok(), Some(b"OURS".to_vec()), "ours is in: {outcome:?}");
}
