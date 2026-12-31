//! A scene that forces a moment right before a file that a result left goes, by the call that takes it away: `rename`, where the
//! engine sets it aside, or `unlink`, where it removes it at once. This binary takes the place of `rename`, `unlink` and `unlinkat`,
//! and forwards each call that is not armed unchanged.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::aside;
use incremental::drive::{self, End};
use incremental::engine::Engine;
use incremental::message::{Asked, Output, Ran, Unit};
use incremental::place::Below;
use incremental::store::{Maker, Store};
use incremental::world::World;
use std::cell::RefCell;
use std::collections::BTreeMap;
use std::ffi::{CStr, c_char, c_int};
use std::fs;
use std::io::Write;
use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Mutex, PoisonError};

thread_local! {
    static TOLD: RefCell<Vec<String>> = const { RefCell::new(Vec::new()) };
}

/// A rename of a path that ends with `from` to one that has `to` in it, or an unlink of such a path: before the real call, `then`
/// is done with that path, once.
struct Armed {
    from: &'static str,
    to: &'static str,
    then: fn(&Path),
}

static ARMED: Mutex<Option<Armed>> = Mutex::new(None);
/// Whether `then` was done.
static FIRED: AtomicBool = AtomicBool::new(false);
/// Each rename and unlink of this process in the directory of the outputs, in turn.
static CALLS: Mutex<Vec<String>> = Mutex::new(Vec::new());

/// Does `then` of what is armed where this call is the one, once. `to` is where a rename goes, or nothing for an unlink.
fn fire(path: *const c_char, to: Option<*const c_char>, call: &str) {
    if path.is_null() || to.is_some_and(<*const c_char>::is_null) {
        return;
    }
    // SAFETY: as the call, these are strings that end with a zero.
    let old = unsafe { CStr::from_ptr(path) }.to_string_lossy().into_owned();
    // SAFETY: as above.
    let new = to.map(|to| unsafe { CStr::from_ptr(to) }.to_string_lossy().into_owned());
    let armed = ARMED
        .lock()
        .unwrap_or_else(PoisonError::into_inner)
        .take_if(|armed| old.ends_with(armed.from) && new.as_ref().is_none_or(|new| new.contains(armed.to)));
    if let Some(armed) = armed {
        (armed.then)(Path::new(&old));
        FIRED.store(true, Ordering::SeqCst);
    }
    // Only those in the directory of the outputs: the store renames and removes much of its own.
    if old.contains("/out/") {
        let shown = new.map_or(format!("{call} {old}"), |new| format!("{call} {old} -> {new}"));
        CALLS.lock().unwrap_or_else(PoisonError::into_inner).push(shown);
    }
}

/// Every `rename` of this process comes here.
///
/// # Safety
///
/// As `rename`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn rename(from: *const c_char, to: *const c_char) -> c_int {
    fire(from, Some(to), "rename");
    // SAFETY: the arguments of `rename`, as given.
    unsafe { libc::syscall(libc::SYS_rename, from, to) as c_int }
}

/// Every `unlink` of this process comes here.
///
/// # Safety
///
/// As `unlink`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn unlink(path: *const c_char) -> c_int {
    fire(path, None, "unlink");
    // SAFETY: the argument of `unlink`, as given.
    unsafe { libc::syscall(libc::SYS_unlink, path) as c_int }
}

/// Every `unlinkat` of this process comes here.
///
/// # Safety
///
/// As `unlinkat`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn unlinkat(dirfd: c_int, path: *const c_char, flags: c_int) -> c_int {
    fire(path, None, "unlinkat");
    // SAFETY: the arguments of `unlinkat`, as given.
    unsafe { libc::syscall(libc::SYS_unlinkat, dirfd, path, flags) as c_int }
}

fn arm(armed: Armed) {
    CALLS.lock().unwrap_or_else(PoisonError::into_inner).clear();
    FIRED.store(false, Ordering::SeqCst);
    *ARMED.lock().unwrap_or_else(PoisonError::into_inner) = Some(armed);
}

/// Units that say what they make, in `says/<unit>`: `path` is a file with one text, `path = text` one with that text. More than
/// one are separated by `, `. Each unit reads its `says` file.
fn run_says(scratch: &Scratch, name: &str) -> Ran {
    let mut ran = done(name, vec![Asked::Alone(file(&format!("says/{name}")))]);
    for (number, one) in scratch.read(&format!("says/{name}")).split(", ").enumerate() {
        let (path, text) = one.split_once(" = ").unwrap_or((one, "the same"));
        scratch.write(path, text);
        let path = Below { place: String::new(), path: path.to_owned() };
        ran.outputs.insert(format!("output {number}"), Output::Path(path));
    }
    ran
}

/// One run of units that say this, in the project `here`, which asks for all of them.
fn drive_says(scratch: &Scratch, says: &[(&str, &str)]) -> BTreeMap<String, End> {
    aside::tell_by(|line| {
        eprintln!("told: {line}");
        TOLD.with_borrow_mut(|told| told.push(line.to_owned()));
    });
    says.iter().for_each(|(name, says)| scratch.write(&format!("says/{name}"), says));
    let units: Vec<Unit> = says.iter().map(|(name, _)| unit(name)).collect();
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name: &str| run_says(scratch, name));
    plugin.root = Some(scratch.path(""));
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    let maker = Maker { by: [("project".to_owned(), "here".to_owned())].into(), ..Maker::default() };
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), maker).unwrap();
    drive::drive(&mut engine, &[], 1).unwrap()
}

fn words(ends: &BTreeMap<String, End>) -> String {
    let word = |end: &End| match end {
        End::Kept(_) => "kept".to_owned(),
        End::Restored(_) => "restored".to_owned(),
        End::Ran(..) => "ran".to_owned(),
        other => format!("failed ({other:?})"),
    };
    ends.iter().map(|(unit, end)| format!("{unit} {}", word(end))).collect::<Vec<_>>().join(", ")
}

/// `u` made `out/p` in one result and `out/q` in a later one. Now it says again what it said for the first one, which is put back:
/// `out/q`, which the later result left, is as it left it, and goes. After the engine looked at it for the last time, and right
/// before it takes it away from its place, somebody writes eight other bytes into it. Then `out/q` is his, and it stays with what he
/// wrote: nothing that nobody has goes before one more look at it, where nobody else can name it.
#[test]
fn a_left_file_written_in_place_right_before_it_goes_stays() {
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/p")])), "u ran");
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/q")])), "u ran");
    fs::remove_file(scratch.path("out/p")).unwrap();
    assert_eq!(scratch.read("out/q"), "the same");
    arm(Armed {
        from: "/out/q",
        to: ".incremental-goes-",
        then: |at| {
            // No panic here: this runs inside `rename`, which can not unwind.
            if let Ok(mut file) = fs::OpenOptions::new().write(true).open(at) {
                let _ = file.write_all(b"THE SAME");
            }
        },
    });
    TOLD.with_borrow_mut(Vec::clear);
    let ends = drive_says(&scratch, &[("u", "out/p")]);
    let calls = CALLS.lock().unwrap_or_else(PoisonError::into_inner).clone();
    assert!(
        FIRED.load(Ordering::SeqCst),
        "--> UNKNOWN: the hook never fired, no rename of out/q to a name beside it and no unlink of it: {calls:?}"
    );
    let told = TOLD.with_borrow(Clone::clone);
    assert!(
        scratch.path("out/q").exists(),
        "--> LOST FILE: out/q, which somebody wrote right before the engine took it away, was taken away; u: {}; calls: \
         {calls:?}; told: {told:?}",
        words(&ends)
    );
    assert_eq!(
        scratch.read("out/q"),
        "THE SAME",
        "--> LOST FILE: what somebody wrote into out/q is gone; calls: {calls:?}; told: {told:?}"
    );
    assert_eq!(words(&ends), "u restored", "{calls:?}");
    assert!(told.iter().any(|line| line.starts_with("out/q, which a result of u left, stays: ")), "{told:?}");
}
