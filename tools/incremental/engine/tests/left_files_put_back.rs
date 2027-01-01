//! Scenes that force a moment right after a look of the engine at a path, by the call that looks: `statx`. The standard library finds
//! `statx` by `dlsym`, so this binary takes the place of `dlsym` and gives its own `statx` for that name, and takes the place of
//! `statx` too, for a call that is linked to it. Each forwards every call that is not armed unchanged.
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
use std::cell::{Cell, RefCell};
use std::collections::BTreeMap;
use std::ffi::{CStr, c_char, c_int, c_uint, c_void};
use std::fs::{self, FileTimes};
use std::io::Write;
use std::path::Path;
use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
use std::sync::{Mutex, PoisonError};

thread_local! {
    static TOLD: RefCell<Vec<String>> = const { RefCell::new(Vec::new()) };
    /// Whether this thread is in the hook already: the stack of a call is read by its symbols, which looks at files too.
    static INSIDE: Cell<bool> = const { Cell::new(false) };
}

type Dlsym = unsafe extern "C" fn(*mut c_void, *const c_char) -> *mut c_void;

/// The `dlsym` of the system.
fn real_dlsym() -> Dlsym {
    let of = |version: &CStr| {
        // SAFETY: names that end with a zero.
        unsafe { libc::dlvsym(libc::RTLD_DEFAULT, c"dlsym".as_ptr(), version.as_ptr()) }
    };
    let found = [c"GLIBC_2.34", c"GLIBC_2.2.5"].into_iter().map(of).find(|found| !found.is_null());
    let found = found.expect("the system has a dlsym");
    // SAFETY: that is `dlsym`.
    unsafe { std::mem::transmute::<*mut c_void, Dlsym>(found) }
}

/// How often the standard library asked `dlsym` for `statx`.
static ASKED_FOR_STATX: AtomicUsize = AtomicUsize::new(0);
/// How many calls came through the hook of `statx`.
static STATX_CALLS: AtomicUsize = AtomicUsize::new(0);

/// # Safety
///
/// As `dlsym`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn dlsym(handle: *mut c_void, name: *const c_char) -> *mut c_void {
    // SAFETY: as `dlsym`, `name` is a string that ends with a zero.
    if unsafe { CStr::from_ptr(name) }.to_bytes() == b"statx" {
        ASKED_FOR_STATX.fetch_add(1, Ordering::Relaxed);
        return statx as *mut c_void;
    }
    // SAFETY: the arguments of `dlsym`, as given.
    unsafe { real_dlsym()(handle, name) }
}

/// A look at a path that ends with `name`, from a stack in which each of `from` is: after the real call, `then` is done, once.
struct Armed {
    name: &'static str,
    from: &'static [&'static str],
    then: fn(&Path),
}

static ARMED: Mutex<Option<Armed>> = Mutex::new(None);
/// Whether the scene wrote into `out/u1`.
static WROTE: AtomicBool = AtomicBool::new(false);
/// Each look at the armed name, in turn: where it came from, and whether `then` was done after it.
static CALLS: Mutex<Vec<String>> = Mutex::new(Vec::new());
/// The tests share `ARMED`: one at a time.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

/// The frames of this stack that are of the engine, one per line, nearest first.
fn engine_frames() -> Vec<String> {
    let all = std::backtrace::Backtrace::force_capture().to_string();
    // A method is shown as `<incremental::left::Left>::leads`: without the angle brackets it is `incremental::left::Left::leads`.
    let names = all.lines().map(str::trim).filter(|line| line.contains("incremental::") && !line.starts_with("at "));
    names.map(|line| line.split_once(": ").map_or(line, |(_, name)| name).replace(['<', '>'], "")).take(60).collect()
}

/// Every `statx` of this process comes here.
///
/// # Safety
///
/// As `statx`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn statx(
    dirfd: c_int,
    path: *const c_char,
    flags: c_int,
    mask: c_uint,
    buf: *mut libc::statx,
) -> c_int {
    STATX_CALLS.fetch_add(1, Ordering::Relaxed);
    // SAFETY: the arguments of `statx`, as given.
    let real = || unsafe { libc::syscall(libc::SYS_statx, dirfd, path, flags, mask, buf) as c_int };
    if path.is_null() || INSIDE.with(|inside| inside.replace(true)) {
        return real();
    }
    let found = real();
    // SAFETY: the errno of this thread.
    let errno = unsafe { *libc::__errno_location() };
    // SAFETY: as `statx`, `path` is a string that ends with a zero.
    let asked = unsafe { CStr::from_ptr(path) }.to_string_lossy().into_owned();
    let armed = ARMED.lock().unwrap_or_else(PoisonError::into_inner).as_ref().map(|one| (one.name, one.from, one.then));
    if let Some((name, from, then)) = armed
        && asked.ends_with(name)
    {
        let frames = engine_frames();
        let is_it = from.iter().all(|one| frames.iter().any(|frame| frame.contains(one)));
        let missing: Vec<&str> =
            from.iter().copied().filter(|one| !frames.iter().any(|frame| frame.contains(one))).collect();
        let short = |frame: &String| {
            frame.split("::").filter(|part| !part.contains(' ')).take(4).collect::<Vec<_>>().join("::")
        };
        let shown = frames.iter().map(short).collect::<Vec<_>>().join(" < ");
        let shown = format!("{shown} (no frame of {missing:?})");
        if is_it && ARMED.lock().unwrap_or_else(PoisonError::into_inner).take().is_some() {
            then(Path::new(&asked));
            CALLS.lock().unwrap_or_else(PoisonError::into_inner).push(format!("DONE after the look from {shown}"));
        } else {
            CALLS.lock().unwrap_or_else(PoisonError::into_inner).push(format!("look from {shown}"));
        }
    }
    // SAFETY: the errno of this thread, as the real call left it.
    unsafe { *libc::__errno_location() = errno };
    INSIDE.with(|inside| inside.set(false));
    found
}

fn arm(armed: Armed) {
    CALLS.lock().unwrap_or_else(PoisonError::into_inner).clear();
    *ARMED.lock().unwrap_or_else(PoisonError::into_inner) = Some(armed);
}

/// Whether the armed look came, and what each look at the name was.
fn fired() -> (bool, Vec<String>) {
    let unfired = ARMED.lock().unwrap_or_else(PoisonError::into_inner).take().is_some();
    (!unfired, CALLS.lock().unwrap_or_else(PoisonError::into_inner).clone())
}

/// Units that say what they make, in `says/<unit>`: `path` is a file with one text, `path = text` one with that text, and `a text` an
/// output that is a text. More than one are separated by `, `. Each unit reads its `says` file.
fn run_says(scratch: &Scratch, name: &str) -> Ran {
    let mut ran = done(name, vec![Asked::Alone(file(&format!("says/{name}")))]);
    for (number, one) in scratch.read(&format!("says/{name}")).split(", ").enumerate() {
        if one == "a text" {
            ran.outputs.insert(format!("output {number}"), Output::Text("the same".to_owned()));
            continue;
        }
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

/// The hook of `statx` sees the looks of the standard library, and so of the engine.
#[test]
fn the_hook_of_statx_sees_a_look_of_the_standard_library() {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    scratch.write("seen", "1");
    let before = STATX_CALLS.load(Ordering::Relaxed);
    assert!(fs::symlink_metadata(scratch.path("seen")).is_ok());
    assert!(fs::metadata(scratch.path("seen")).is_ok());
    let asked = ASKED_FOR_STATX.load(Ordering::Relaxed);
    assert!(
        STATX_CALLS.load(Ordering::Relaxed) >= before + 2,
        "--> UNKNOWN: the hook of statx never fired; dlsym was asked for statx {asked} times"
    );
}

/// `u` has two files and `v` one, and all are put back in one round, `u` first. While the engine puts back the file of `v`, after it
/// noted what it put back for `u`, somebody writes four other bytes into `out/u1` and puts its time of a write back. Then the engine
/// looks again at all that it put back in that round, and gives `u` out as restored only where each file is the one that it wrote.
#[test]
fn a_file_written_in_place_right_after_it_was_put_back_is_not_given_out_as_restored() {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    let says = [("u", "out/u1 = aaaa, out/u2 = bbbb"), ("v", "out/v1 = cccc")];
    assert_eq!(words(&drive_says(&scratch, &says)), "u ran, v ran");
    // Where nothing is at the places, all three come side by side: `together.rs` has the same for that.
    ["out/u1", "out/u2", "out/v1"].iter().for_each(|path| scratch.write(path, "else"));
    arm(Armed {
        name: "/out/v1",
        from: &["Store::restore", "Engine::place"],
        then: |at| {
            let at = &at.with_file_name("u1");
            // No panic here: this runs inside `statx`, which can not unwind.
            if fs::read_to_string(at).ok().as_deref() != Some("aaaa") {
                return;
            }
            WROTE.store(true, Ordering::SeqCst);
            let before = fs::metadata(at).unwrap();
            let mut file = fs::OpenOptions::new().write(true).open(at).unwrap();
            file.write_all(b"zzzz").unwrap();
            let times =
                FileTimes::new().set_accessed(before.accessed().unwrap()).set_modified(before.modified().unwrap());
            file.set_times(times).unwrap();
        },
    });
    WROTE.store(false, Ordering::SeqCst);
    let ends = drive_says(&scratch, &says);
    let (is_fired, calls) = fired();
    assert!(
        is_fired,
        "--> UNKNOWN: the hook never fired, no look at out/v1 from Store::restore in Engine::place: {calls:?}"
    );
    assert!(WROTE.load(Ordering::SeqCst), "--> UNKNOWN: out/u1 was not put back before out/v1: {calls:?}");
    let now = scratch.read("out/u1");
    let next = drive_says(&scratch, &says);
    let after_next = scratch.read("out/u1");
    assert!(
        !(matches!(ends["u"], End::Restored(_)) && now != "aaaa"),
        "--> RESTORED THOUGH CHANGED: u was given out as restored with out/u1 at {now:?}, and the engine put back aaaa; looks: \
         {calls:?}; the next run: {} with out/u1 at {after_next:?}",
        words(&next)
    );
}

/// `u` made `out/p` in one result and `out/q` in a later one. Now it says again what it said for the first one, which is put back: `out/q`,
/// which the later result left, is as it left it, and goes. After the engine found that, and before it takes `out/q` away, it looks at the
/// place of `out/p` to put that back. Right after that look somebody writes eight other bytes into `out/q` and puts its time of a change
/// of the content back. Then `out/q` is his, and it stays: the engine looks once more right before it takes a file away.
#[test]
fn a_left_file_written_in_place_after_it_was_found_to_go_stays() {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/p")])), "u ran");
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/q")])), "u ran");
    fs::remove_file(scratch.path("out/p")).unwrap();
    assert_eq!(scratch.read("out/q"), "the same");
    arm(Armed {
        name: "/out/p",
        from: &["placing", "what_is_left"],
        then: |at| {
            let other = at.with_file_name("q");
            let before = fs::metadata(&other).unwrap();
            let mut file = fs::OpenOptions::new().write(true).open(&other).unwrap();
            file.write_all(b"THE SAME").unwrap();
            let times =
                FileTimes::new().set_accessed(before.accessed().unwrap()).set_modified(before.modified().unwrap());
            file.set_times(times).unwrap();
        },
    });
    let ends = drive_says(&scratch, &[("u", "out/p")]);
    let (is_fired, calls) = fired();
    assert!(is_fired, "--> UNKNOWN: the hook never fired, no look at out/p from placing in what_is_left: {calls:?}");
    assert!(
        scratch.path("out/q").exists(),
        "--> LOST FILE: out/q, which somebody wrote after the engine found that it goes, was taken away; u: {}; looks: {calls:?}",
        words(&ends)
    );
    assert_eq!(
        scratch.read("out/q"),
        "THE SAME",
        "--> LOST FILE: what somebody wrote into out/q is gone; looks: {calls:?}"
    );
    assert_eq!(words(&ends), "u restored", "{calls:?}");
}

/// `u` has two files, which are put back one after the other. After the first, `out/u1`, is in its place, and while the engine puts back
/// the second, somebody writes five other bytes into `out/u1`. The engine notes what it put back only after all of them are in their
/// places, and looks at all of them again before it gives `u` out. A note taken after the write of somebody else says nothing of what the
/// engine wrote.
#[test]
fn a_file_written_after_it_was_put_back_and_before_the_engine_noted_it_is_not_given_out_as_restored() {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    let says = [("u", "out/u1 = aaaa, out/u2 = bbbb")];
    assert_eq!(words(&drive_says(&scratch, &says)), "u ran");
    // Where nothing is at the places, both come side by side: `together.rs` has the same for that.
    ["out/u1", "out/u2"].iter().for_each(|path| scratch.write(path, "else"));
    arm(Armed {
        name: "/out/u2",
        from: &["Store::restore", "Engine::place"],
        then: |at| {
            let other = at.with_file_name("u1");
            assert_eq!(
                fs::read_to_string(&other).unwrap(),
                "aaaa",
                "--> UNKNOWN: out/u1 was not put back before out/u2"
            );
            fs::write(&other, "zzzzz").unwrap();
        },
    });
    let ends = drive_says(&scratch, &says);
    let (is_fired, calls) = fired();
    assert!(
        is_fired,
        "--> UNKNOWN: the hook never fired, no look at out/u2 from Store::restore in Engine::place: {calls:?}"
    );
    let now = scratch.read("out/u1");
    let next = drive_says(&scratch, &says);
    let after_next = scratch.read("out/u1");
    assert!(
        !(matches!(ends["u"], End::Restored(_)) && now != "aaaa"),
        "--> RESTORED THOUGH CHANGED: u was given out as restored with out/u1 at {now:?}, and the engine put back aaaa; looks: \
         {calls:?}; the next run: {} with out/u1 at {after_next:?}",
        words(&next)
    );
}
