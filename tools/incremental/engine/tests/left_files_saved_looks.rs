//! Scenes for the looks that the engine saves where it finds the files that other results of a unit left. Each forces the moment
//! between two uses of one look, or between a remembered comparison and its use. Its own binary, since it takes the place of
//! `readlink` for the whole process.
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
use std::cell::Cell;
use std::collections::BTreeMap;
use std::ffi::{CStr, c_char};
use std::fs;
use std::os::unix::fs::symlink;
use std::path::PathBuf;
use std::sync::{Mutex, PoisonError};

/// Units that say what they make, in `says/<unit>`: `path` is a file with one text, `path = text` one with that text, `path -> to` a
/// link to `to`, and `a text` an output that is a text. More than one are separated by `, `. Each unit reads its `says` file.
fn run_says(scratch: &Scratch, name: &str) -> Ran {
    RAN.lock().unwrap_or_else(PoisonError::into_inner).push(name.to_owned());
    let mut ran = done(name, vec![Asked::Alone(file(&format!("says/{name}")))]);
    for (number, one) in scratch.read(&format!("says/{name}")).split(", ").enumerate() {
        if one == "a text" {
            ran.outputs.insert(format!("output {number}"), Output::Text("the same".to_owned()));
            continue;
        }
        let path = if let Some((path, to)) = one.split_once(" -> ") {
            fs::create_dir_all(scratch.path(path).parent().unwrap()).unwrap();
            let _ = fs::remove_file(scratch.path(path));
            symlink(to, scratch.path(path)).unwrap();
            path
        } else {
            let (path, text) = one.split_once(" = ").unwrap_or((one, "the same"));
            scratch.write(path, text);
            path
        };
        let path = Below { place: String::new(), path: path.to_owned() };
        ran.outputs.insert(format!("output {number}"), Output::Path(path));
    }
    ran
}

/// The units that ran in the last run, in their order.
fn ran() -> Vec<String> {
    RAN.lock().unwrap_or_else(PoisonError::into_inner).clone()
}

/// One run of units that say this, which asks for these, or for all where it is none.
fn drive_says(scratch: &Scratch, says: &[(&str, &str)], wanted: &[&str]) -> BTreeMap<String, End> {
    RAN.lock().unwrap_or_else(PoisonError::into_inner).clear();
    aside::tell_by(|line| eprintln!("told: {line}"));
    says.iter().for_each(|(name, says)| scratch.write(&format!("says/{name}"), says));
    let units: Vec<Unit> = says.iter().map(|(name, _)| unit(name)).collect();
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name: &str| run_says(scratch, name));
    plugin.root = Some(scratch.path(""));
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), Maker::default()).unwrap();
    let wanted: Vec<String> = wanted.iter().map(|one| (*one).to_owned()).collect();
    drive::drive(&mut engine, &wanted, 1).unwrap()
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

/// A `readlink` of a path that ends with `name`, from a stack in which each of `from` is: after the real call, the link at that path is
/// made anew to lead to `to`, once.
struct Armed {
    name: &'static str,
    from: &'static [&'static str],
    to: &'static str,
}

static ARMED: Mutex<Option<Armed>> = Mutex::new(None);
/// Each `readlink` of the armed name, in turn: where it came from, and whether the link was made anew after it.
static CALLS: Mutex<Vec<String>> = Mutex::new(Vec::new());
/// The units that ran, in their order.
static RAN: Mutex<Vec<String>> = Mutex::new(Vec::new());
/// The tests share `ARMED`: one at a time.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

thread_local! {
    /// Whether this thread is in the hook already: the stack of a call is read by its symbols, which can read a link too.
    static INSIDE: Cell<bool> = const { Cell::new(false) };
}

/// The frames of this stack that are of the engine, one per line, nearest first.
fn engine_frames() -> Vec<String> {
    let all = std::backtrace::Backtrace::force_capture().to_string();
    // A method is shown as `<incremental::left::Left>::leads`: without the angle brackets it is `incremental::left::Left::leads`.
    let names = all.lines().map(str::trim).filter(|line| line.contains("incremental::") && !line.starts_with("at "));
    names.map(|line| line.split_once(": ").map_or(line, |(_, name)| name).replace(['<', '>'], "")).take(60).collect()
}

/// Every `fs::read_link` of this process comes here (the standard library calls `readlink`).
///
/// # Safety
///
/// As `readlink`: `path` is a string that ends with a zero, and `buf` has room for `size` bytes.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn readlink(path: *const c_char, buf: *mut c_char, size: usize) -> isize {
    // SAFETY: the arguments of `readlink`, as given.
    let real = || unsafe { libc::syscall(libc::SYS_readlinkat, libc::AT_FDCWD, path, buf, size) as isize };
    if INSIDE.with(|inside| inside.replace(true)) {
        return real();
    }
    let found = real();
    // SAFETY: the errno of this thread.
    let errno = unsafe { *libc::__errno_location() };
    // SAFETY: as `readlink`, `path` is a string that ends with a zero.
    let asked = unsafe { CStr::from_ptr(path) }.to_string_lossy().into_owned();
    let armed = ARMED.lock().unwrap_or_else(PoisonError::into_inner).as_ref().map(|one| (one.name, one.from, one.to));
    if let Some((name, from, to)) = armed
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
            let at = PathBuf::from(&asked);
            let _ = fs::remove_file(&at);
            symlink(to, &at).unwrap();
            CALLS
                .lock()
                .unwrap_or_else(PoisonError::into_inner)
                .push(format!("LINK MADE ANEW after the look from {shown}"));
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

/// `x` has two results with the same link `lnk_left_files`, which leads to `says/x`, and this run does not come to `x`. `one` is put back
/// to a result without `out/b`, which another result of it left in this run, as in the test above. As the engine finds whose `out/b`
/// is, it looks where the link of the first result of `x` leads. Right after that look somebody makes the link lead to `out/b`. The
/// link of the second result of `x` is the same output: one more look at it finds that it leads to `out/b`, which may then be `x`'s,
/// and `out/b` stays. Where that look is saved, `out/b` goes, and the link leads nowhere.
#[test]
fn a_link_made_to_a_left_file_between_the_looks_at_two_results_of_another_unit_keeps_the_file() {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    let link = "lnks/lnk_left_files";
    let x_one = format!("{link} -> ../says/x");
    let x_two = format!("{link} -> ../says/x, a text");
    let ends = drive_says(&scratch, &[("one", "out/a"), ("other", "out/o"), ("x", &x_one)], &[]);
    assert_eq!(words(&ends), "one ran, other ran, x ran");
    let ends = drive_says(&scratch, &[("one", "out/a"), ("other", "out/o"), ("x", &x_two)], &[]);
    assert_eq!(words(&ends), "one kept, other kept, x ran", "x has a second result with the same link");
    fs::remove_file(scratch.path("out/a")).unwrap();
    arm(Armed { name: "/lnk_left_files", from: &["Left::leads", "what_is_left"], to: "../out/b" });
    let says = [("one", "out/b"), ("other", "says/one = out/a"), ("x", x_two.as_str())];
    let ends = drive_says(&scratch, &says, &["one", "other"]);
    let calls = CALLS.lock().unwrap_or_else(PoisonError::into_inner).clone();
    assert_eq!(ran(), ["one", "other"], "--> UNKNOWN: one did not run before other, so no result of it made out/b");
    let unfired = ARMED.lock().unwrap_or_else(PoisonError::into_inner).take().is_some();
    eprintln!("readlink of the link in the run: {calls:#?}");
    assert!(
        !unfired,
        "--> UNKNOWN: the hook never fired, no look at the link from Left::leads in what_is_left: {calls:?}"
    );
    assert_eq!(words(&ends), "one restored, other ran", "{calls:?}");
    let to = fs::read_link(scratch.path(link)).unwrap();
    assert_eq!(to, PathBuf::from("../out/b"), "--> UNKNOWN: the link was not made anew");
    assert!(
        scratch.path("out/b").exists(),
        "--> LOST FILE: out/b went though the link {link}, at the place of an output of x, led to it when out/b was taken away; \
         looks at the link: {calls:?}; out has {:?}",
        names(&scratch.path("out"))
    );
}

/// `one` made `out/a`, so its only result has that. In the next run `one` runs, as what it reads changed, and makes `out/b`. Then
/// `other` writes what `one` reads, and the first result of `one` is the right one again: `out/a` is put back. What `one` left in this
/// run, `out/b`, goes, though the run began when no result of `one` had it, and all of them had the same places then.
#[test]
fn a_file_that_a_unit_left_earlier_in_the_same_run_goes() {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    drive_says(&scratch, &[("one", "out/a"), ("other", "out/o")], &[]);
    fs::remove_file(scratch.path("out/a")).unwrap();
    let ends = drive_says(&scratch, &[("one", "out/b"), ("other", "says/one = out/a")], &[]);
    assert_eq!(ran(), ["one", "other"], "--> UNKNOWN: one did not run before other, so no result of it made out/b");
    assert_eq!(words(&ends), "one restored, other ran");
    assert_eq!(
        names(&scratch.path("out")),
        ["a", "o"],
        "--> LEFT FILE STAYS: out/b, which a result of one made in this run and the result that was put back does not have, stayed; \
         from nothing it is not there, and nobody is doubted who lists out"
    );
}
