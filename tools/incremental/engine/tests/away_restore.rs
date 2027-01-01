//! Scenes that force a moment right before the engine takes what lies at a path from its place: an output comes back there, or
//! what a result left goes. Somebody writes there after the decision looked. Whatever takes the old thing from its place first,
//! an `unlink` of it or of a file in it, or a `renameat2` from it or to it, the write comes right before. This binary takes the
//! place of `unlink` and `renameat2`, and forwards each call unchanged.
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
use std::ffi::{CStr, c_char, c_int, c_uint};
use std::fs;
use std::io::Write;
use std::os::unix::fs::symlink;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, Ordering};
use std::sync::{Mutex, PoisonError};

thread_local! {
    static TOLD: RefCell<Vec<String>> = const { RefCell::new(Vec::new()) };
}

/// The first call that takes something from `at` or from below it, or that renames anything to `at` or `at` to anywhere: before it,
/// `then` is done with `at`, once. A `rename` from `at` counts only with `from`: that is the move by which the engine takes what goes
/// from its place, and a link at the place of an output goes so before the output comes.
struct Armed {
    at: &'static str,
    then: fn(&Path),
    from: bool,
}

static ARMED: Mutex<Option<Armed>> = Mutex::new(None);
static FIRED: AtomicBool = AtomicBool::new(false);
static CALLS: Mutex<Vec<String>> = Mutex::new(Vec::new());
static TURN: Mutex<()> = Mutex::new(());

fn text_of(path: *const c_char) -> String {
    // SAFETY: as the call, a string that ends with a zero.
    unsafe { CStr::from_ptr(path) }.to_string_lossy().into_owned()
}

/// Before a call that takes something from `old`, or that moves `old` to `to`: where it is the armed one, its `then` is done.
/// `from_old` says whether a move from the armed path counts, or only a move to it.
fn fire(old: &str, to: Option<&str>, from_old: bool, call: &str) {
    let is_it = |armed: &Armed| match to {
        None => old.ends_with(armed.at) || old.contains(&format!("{}/", armed.at)),
        Some(to) => to.ends_with(armed.at) || ((from_old || armed.from) && old.ends_with(armed.at)),
    };
    // Taken out first: what `then` does can come here again.
    let armed = ARMED.lock().unwrap_or_else(PoisonError::into_inner).take_if(|armed| is_it(armed));
    if let Some(armed) = armed {
        let named = [Some(old), to].into_iter().flatten().find(|path| path.contains(armed.at));
        if let Some(root) = named.and_then(|path| path.split(armed.at).next()) {
            (armed.then)(Path::new(&format!("{root}{}", armed.at)));
            FIRED.store(true, Ordering::SeqCst);
        }
    }
    if old.contains("/out/") {
        let shown = to.map_or(format!("{call} {old}"), |to| format!("{call} {old} -> {to}"));
        CALLS.lock().unwrap_or_else(PoisonError::into_inner).push(shown);
    }
}

/// Every `unlink` of this process comes here.
///
/// # Safety
///
/// As `unlink`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn unlink(path: *const c_char) -> c_int {
    if !path.is_null() {
        fire(&text_of(path), None, false, "unlink");
    }
    // SAFETY: the argument of `unlink`, as given.
    unsafe { libc::syscall(libc::SYS_unlinkat, libc::AT_FDCWD, path, 0) as c_int }
}

/// Every `renameat2` of this process comes here.
///
/// # Safety
///
/// As `renameat2`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn renameat2(
    old_dir: c_int,
    old: *const c_char,
    new_dir: c_int,
    new: *const c_char,
    flags: c_uint,
) -> c_int {
    if !old.is_null() && !new.is_null() {
        fire(&text_of(old), Some(&text_of(new)), true, &format!("renameat2 {flags}"));
    }
    // SAFETY: the arguments of `renameat2`, as given.
    unsafe { libc::syscall(libc::SYS_renameat2, old_dir, old, new_dir, new, flags) as c_int }
}

/// Every `rename` of this process comes here: a rename to the armed path, and one from it where that counts ([`Armed::from`]).
///
/// # Safety
///
/// As `rename`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn rename(from: *const c_char, to: *const c_char) -> c_int {
    if !from.is_null() && !to.is_null() {
        fire(&text_of(from), Some(&text_of(to)), false, "rename");
    }
    // SAFETY: the arguments of `rename`, as given.
    unsafe { libc::syscall(libc::SYS_renameat2, libc::AT_FDCWD, from, libc::AT_FDCWD, to, 0) as c_int }
}

fn arm(armed: Armed) {
    CALLS.lock().unwrap_or_else(PoisonError::into_inner).clear();
    FIRED.store(false, Ordering::SeqCst);
    *ARMED.lock().unwrap_or_else(PoisonError::into_inner) = Some(armed);
}

/// Units that say what they make, in `says/<unit>`, separated by `, `: `path = text` is a file with that text, `path/ = name:text;…`
/// a directory with these files, `path -> to` a link. Each run makes it anew, and each unit reads its `says` file.
fn run_says(scratch: &Scratch, name: &str) -> Ran {
    let mut ran = done(name, vec![Asked::Alone(file(&format!("says/{name}")))]);
    for (number, one) in scratch.read(&format!("says/{name}")).split(", ").enumerate() {
        let (path, made) = if let Some((path, files)) = one.split_once("/ = ") {
            (path, Made::Dir(files))
        } else if let Some((path, to)) = one.split_once(" -> ") {
            (path, Made::Link(to))
        } else {
            let (path, text) = one.split_once(" = ").unwrap_or((one, "the same"));
            (path, Made::File(text))
        };
        let at = scratch.path(path);
        match fs::symlink_metadata(&at) {
            Ok(there) if there.is_dir() => fs::remove_dir_all(&at).unwrap(),
            Ok(_) => fs::remove_file(&at).unwrap(),
            Err(_) => {}
        }
        match made {
            Made::Dir(files) => {
                fs::create_dir_all(&at).unwrap();
                for one in files.split(';') {
                    let (name, text) = one.split_once(':').unwrap();
                    scratch.write(&format!("{path}/{name}"), text);
                }
            }
            Made::Link(to) => {
                fs::create_dir_all(at.parent().unwrap()).unwrap();
                symlink(to, &at).unwrap();
            }
            Made::File(text) => scratch.write(path, text),
        }
        let path = Below { place: String::new(), path: path.to_owned() };
        ran.outputs.insert(format!("output {number}"), Output::Path(path));
    }
    ran
}

enum Made<'a> {
    Dir(&'a str),
    Link(&'a str),
    File(&'a str),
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

/// Each file below this directory, hidden ones too, with its text.
fn files_below(dir: &Path, all: &mut Vec<(PathBuf, String)>) {
    for entry in fs::read_dir(dir).into_iter().flatten().flatten() {
        let path = entry.path();
        match fs::symlink_metadata(&path) {
            Ok(there) if there.is_dir() => files_below(&path, all),
            Ok(there) if there.is_file() => all.push((path.clone(), fs::read_to_string(&path).unwrap_or_default())),
            _ => {}
        }
    }
}

/// Whether a line names this path, as the engine shows it, below the root of the project, or as it is. Only a path below `out/`
/// counts: the name of `out` or of the root is in many lines.
fn is_named(scratch: &Scratch, told: &[String], path: &Path) -> bool {
    let out = scratch.path("out");
    let Ok(shown) = path.strip_prefix(scratch.path("")) else { return false };
    let names = [shown.display().to_string(), path.display().to_string()];
    path.starts_with(&out)
        && path != out
        && told.iter().any(|line| names.iter().any(|name| line.contains(name.as_str())))
}

/// Runs the units once more with `says`, with `then` armed at `at`, and checks that what `then` wrote is still somewhere: at its
/// place, or at a path that a line names, or one below it. Gives the ends and where it is.
fn person_stays(scratch: &Scratch, says: &str, armed: Armed, person: &str) -> (BTreeMap<String, End>, PathBuf) {
    let (at, place) = (armed.at, scratch.path(armed.at.trim_start_matches('/')));
    arm(armed);
    TOLD.with_borrow_mut(Vec::clear);
    let ends = drive_says(scratch, &[("u", says)]);
    let calls = CALLS.lock().unwrap_or_else(PoisonError::into_inner).clone();
    let told = TOLD.with_borrow(Clone::clone);
    assert!(
        FIRED.load(Ordering::SeqCst),
        "--> UNKNOWN: the hook never fired, nothing took {at} from its place: u: {}; calls: {calls:?}; told: {told:?}",
        words(&ends)
    );
    let mut all = Vec::new();
    files_below(&scratch.path("out"), &mut all);
    let Some((found, _)) = all.into_iter().find(|(_, text)| text == person) else {
        panic!(
            "--> LOST FILE: what somebody wrote at {at} right before the output came back is gone; u: {}; calls: {calls:?}; told: \
             {told:?}",
            words(&ends)
        );
    };
    assert!(
        found.starts_with(&place) || found.ancestors().any(|path| is_named(scratch, &told, path)),
        "--> LOST FILE in silence: what somebody wrote at {at} lies at {}, and no line names it; calls: {calls:?}; told: {told:?}",
        found.display()
    );
    (ends, found)
}

fn writes(text: &'static str) -> impl Fn(&Path) {
    move |at: &Path| {
        // No panic here: this runs inside a call of the system, which can not unwind.
        if let Ok(mut file) = fs::OpenOptions::new().write(true).truncate(true).open(at) {
            let _ = file.write_all(text.as_bytes());
        }
    }
}

/// Place 6. `u` made the directory `out/d` with `a`, then with another `a`, and now says again what it said first: that result is
/// put back where the directory of the second one stands, which is its own. After the decision looked, somebody writes into `a`
/// in it. That stays: at its place, or beside it with a line.
#[test]
fn a_file_written_into_the_old_directory_right_before_the_output_comes_back_stays() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/d/ = a:ONE")])), "u ran");
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/d/ = a:TWO")])), "u ran");
    let armed = Armed {
        at: "/out/d",
        then: |at| {
            if let Ok(mut file) = fs::OpenOptions::new().write(true).truncate(true).open(at.join("a")) {
                let _ = file.write_all(b"PERSON");
            }
        },
        from: false,
    };
    let (ends, found) = person_stays(&scratch, "out/d/ = a:ONE", armed, "PERSON");
    assert_eq!(words(&ends), "u restored");
    assert_eq!(
        scratch.read("out/d/a"),
        "ONE",
        "the output is in its place; what somebody wrote is at {}",
        found.display()
    );
}

/// Place 7. `u` made the directory `out/d`, then a file `out/d`, and now says again what it said first: the directory is put back
/// where the file stands. After the decision looked, somebody writes into the file. That stays, beside the output with a line.
#[test]
fn a_file_written_right_before_a_directory_output_comes_back_in_its_place_stays() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/d/ = a:ONE")])), "u ran");
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/d = TWO")])), "u ran");
    let (ends, found) =
        person_stays(&scratch, "out/d/ = a:ONE", Armed { at: "/out/d", then: writes_person, from: false }, "PERSON");
    assert_eq!(words(&ends), "u restored");
    assert_eq!(
        scratch.read("out/d/a"),
        "ONE",
        "the output is in its place; what somebody wrote is at {}",
        found.display()
    );
}

/// Place 7, by a link: `u` made the directory `out/d`, then a link `out/d`, and now the directory comes back where the link
/// stands. Right before, somebody puts a link of his own there. That stays, beside the output with a line.
#[test]
fn a_link_put_right_before_a_directory_output_comes_back_in_its_place_stays() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/d/ = a:ONE")])), "u ran");
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/d -> ../says/u")])), "u ran");
    scratch.write("person.txt", "PERSON");
    let armed = Armed {
        at: "/out/d",
        then: |at| {
            let other = at.with_file_name("person-link");
            let _ = symlink("../person.txt", &other);
            let _ = fs::rename(&other, at);
        },
        from: false,
    };
    arm(armed);
    TOLD.with_borrow_mut(Vec::clear);
    let ends = drive_says(&scratch, &[("u", "out/d/ = a:ONE")]);
    let calls = CALLS.lock().unwrap_or_else(PoisonError::into_inner).clone();
    let told = TOLD.with_borrow(Clone::clone);
    assert!(FIRED.load(Ordering::SeqCst), "--> UNKNOWN: the hook never fired: {calls:?}");
    let mut links: Vec<_> = fs::read_dir(scratch.path("out"))
        .unwrap()
        .flatten()
        .map(|entry| entry.path())
        .filter(|path| fs::read_link(path).is_ok_and(|to| to == Path::new("../person.txt")))
        .collect();
    let Some(found) = links.pop() else {
        panic!(
            "--> LOST FILE: the link that somebody put at out/d is gone; u: {}; calls: {calls:?}; told: {told:?}",
            words(&ends)
        );
    };
    assert!(
        found == scratch.path("out/d") || is_named(&scratch, &told, &found),
        "--> LOST FILE in silence: the link lies at {}, and no line names it; told: {told:?}",
        found.display()
    );
    assert_eq!(words(&ends), "u restored");
}

fn writes_person(at: &Path) {
    writes("PERSON")(at);
}

/// Place 3. `u` made `out/p` in one result and the directory `out/d` in a later one. Now it says again what it said first: that
/// result is put back, and `out/d`, which the later one left, is as it left it and goes whole. After the engine looked at it, and
/// right before it takes it from its place, somebody writes into `a` in it. That stays: the directory goes back to its place, or
/// lies beside it with a line.
#[test]
fn a_file_written_into_a_left_directory_right_before_it_goes_stays() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/p")])), "u ran");
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/d/ = a:ONE")])), "u ran");
    // The engine can have taken it away already, as what the first result left.
    let _ = fs::remove_file(scratch.path("out/p"));
    let armed = Armed {
        at: "/out/d",
        then: |at| {
            if let Ok(mut file) = fs::OpenOptions::new().write(true).truncate(true).open(at.join("a")) {
                let _ = file.write_all(b"PERSON");
            }
        },
        from: true,
    };
    let (ends, found) = person_stays(&scratch, "out/p", armed, "PERSON");
    assert_eq!(words(&ends), "u restored", "what somebody wrote is at {}", found.display());
}

/// Place 5. `u` made the file `out/p`, then another `out/p`, and now says again what it said first: that file is put back where
/// the second one stands. After the decision looked, and right before the output comes to its place, somebody writes into the
/// file there. That stays, beside the output with a line.
#[test]
fn a_file_written_right_before_a_file_output_comes_back_in_its_place_stays() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/p = ONE")])), "u ran");
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/p = TWO")])), "u ran");
    let (ends, found) =
        person_stays(&scratch, "out/p = ONE", Armed { at: "/out/p", then: writes_person, from: false }, "PERSON");
    assert_eq!(words(&ends), "u restored");
    assert_eq!(
        scratch.read("out/p"),
        "ONE",
        "the output is in its place; what somebody wrote is at {}",
        found.display()
    );
}

/// Place 8. `u` made the file `out/p`, which is gone now, and says again what it said then: the file is put back where nothing
/// is. Right before it comes to its place, somebody makes a file of his own there. That stays, beside the output with a line.
/// A link comes back with it, so the unit comes back alone. Files that come back side by side have this scene in `together.rs`.
#[test]
fn a_file_made_right_before_a_file_output_comes_back_to_a_free_place_stays() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/p = ONE, out/l -> p")])), "u ran");
    assert_eq!(words(&drive_says(&scratch, &[("u", "out/q = TWO")])), "u ran");
    // The engine can have taken them away already, as what the first result left.
    let _ = fs::remove_file(scratch.path("out/p"));
    let _ = fs::remove_file(scratch.path("out/l"));
    let armed = Armed {
        at: "/out/p",
        then: |at| {
            let _ = fs::write(at, "PERSON");
        },
        from: false,
    };
    let (ends, found) = person_stays(&scratch, "out/p = ONE, out/l -> p", armed, "PERSON");
    assert_eq!(words(&ends), "u restored");
    assert_eq!(
        scratch.read("out/p"),
        "ONE",
        "the output is in its place; what somebody wrote is at {}",
        found.display()
    );
}

/// Place 2. The unit `gone` made the directory `out/g`, and the project does not have it any more: its language takes away what it
/// left ([`Engine::clear_gone`]). The directory is as `gone` left it and goes whole. After the engine looked at it, and right
/// before it takes it from its place, somebody writes into `a` in it. That stays: back at its place, or beside it with a line.
#[test]
fn a_file_written_into_the_directory_of_a_gone_unit_right_before_it_goes_stays() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(
        words(&drive_says(&scratch, &[("stays", "out/s = S"), ("gone", "out/g/ = a:ONE")])),
        "gone ran, stays ran"
    );
    let armed = Armed {
        at: "/out/g",
        then: |at| {
            if let Ok(mut file) = fs::OpenOptions::new().write(true).truncate(true).open(at.join("a")) {
                let _ = file.write_all(b"PERSON");
            }
        },
        from: true,
    };
    arm(armed);
    TOLD.with_borrow_mut(Vec::clear);
    aside::tell_by(|line| {
        eprintln!("told: {line}");
        TOLD.with_borrow_mut(|told| told.push(line.to_owned()));
    });
    let mut plugin = Closures::new(vec![unit("stays")], |_, asked| yes(asked), |name: &str| run_says(&scratch, name));
    plugin.root = Some(scratch.path(""));
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    let maker = Maker { by: [("project".to_owned(), "here".to_owned())].into(), ..Maker::default() };
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), maker).unwrap();
    let went = engine.clear_gone(&["gone".to_owned()].into()).unwrap();
    drop(engine);
    let calls = CALLS.lock().unwrap_or_else(PoisonError::into_inner).clone();
    let told = TOLD.with_borrow(Clone::clone);
    assert!(
        FIRED.load(Ordering::SeqCst),
        "--> UNKNOWN: the hook never fired, nothing took out/g from its place: {calls:?}"
    );
    let mut all = Vec::new();
    files_below(&scratch.path("out"), &mut all);
    let Some((found, _)) = all.into_iter().find(|(_, text)| text == "PERSON") else {
        panic!(
            "--> LOST FILE: what somebody wrote into out/g right before it went is gone; went: {went}; calls: {calls:?}"
        );
    };
    assert!(
        found.starts_with(scratch.path("out/g")) || found.ancestors().any(|path| is_named(&scratch, &told, path)),
        "--> LOST FILE in silence: it lies at {}, and no line names it; told: {told:?}",
        found.display()
    );
    assert_eq!(went, 0, "what somebody wrote into it is his: it did not go");
}
