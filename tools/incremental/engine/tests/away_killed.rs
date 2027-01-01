//! Kill tests: the engine runs in a child process of this test. A hook stops it right where it moved a thing from its place:
//! to a name of its own, or by the exchange with an output that comes back; as a result is put back, or as the files of a unit
//! that the project does not have any more go. There the test kills it by signal 9, or by signal 2 as Ctrl-C does. Right before
//! that move, somebody wrote into the thing, so the killed engine had moved a thing that may be somebody's. The next engine must
//! find what the killed one left: back at its place where that is free, else beside it as `NAME.saved-N` with a line, never
//! gone; and only our own half-built output goes. A start after that one finds nothing and says nothing.
//!
//! This binary takes the place of `renameat2` and `rename`, and forwards each call unchanged where nothing is armed.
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
use std::collections::{BTreeMap, BTreeSet};
use std::ffi::{CStr, c_char, c_int, c_uint};
use std::fs;
use std::io::Write;
use std::os::unix::process::ExitStatusExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::{Mutex, PoisonError};
use std::time::{Duration, Instant};

thread_local! {
    static TOLD: RefCell<Vec<String>> = const { RefCell::new(Vec::new()) };
}

/// The move where the child stops: of what lies at `at`, to a name of its own (`exchange` false), or the exchange of an output
/// with what lies at `at`. Right before it, `person` is done with `at`; with `before`, the child stops there instead, and the
/// move is never made.
#[derive(Clone, Copy)]
struct Kill {
    at: &'static str,
    exchange: bool,
    before: bool,
    person: fn(&Path),
}

static KILL: Mutex<Option<Kill>> = Mutex::new(None);
static TURN: Mutex<()> = Mutex::new(());

fn text_of(path: *const c_char) -> String {
    // SAFETY: as the call, a string that ends with a zero.
    unsafe { CStr::from_ptr(path) }.to_string_lossy().into_owned()
}

/// A name that the engine gives a thing beside its place, which nobody else knows.
fn is_private(path: &str) -> bool {
    Path::new(path).file_name().is_some_and(|name| {
        let name = name.to_string_lossy();
        name.starts_with('.') && name.contains(".incremental-")
    })
}

/// The armed move, where this call is it: it is taken, so that it is the only one.
fn moment(old: *const c_char, new: *const c_char, flags: c_uint) -> Option<(Kill, PathBuf)> {
    if old.is_null() || new.is_null() {
        return None;
    }
    let (old, new) = (text_of(old), text_of(new));
    let is_it = |kill: &Kill| match kill.exchange {
        true => flags & libc::RENAME_EXCHANGE != 0 && new.ends_with(kill.at),
        false => flags & libc::RENAME_EXCHANGE == 0 && old.ends_with(kill.at) && is_private(&new),
    };
    let kill = KILL.lock().unwrap_or_else(PoisonError::into_inner).take_if(|kill| is_it(kill))?;
    let place = if kill.exchange { new } else { old };
    Some((kill, PathBuf::from(place)))
}

/// Says that this process got to the moment, and waits there to be killed.
fn stop() -> ! {
    if let Some(mark) = std::env::var_os("KILLED_MARK") {
        let _ = fs::write(mark, b"stopped");
    }
    loop {
        std::thread::sleep(Duration::from_secs(1));
    }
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
    let kill = moment(old, new, flags);
    if let Some((kill, place)) = &kill {
        if kill.before {
            stop();
        }
        (kill.person)(place);
    }
    // SAFETY: the arguments of `renameat2`, as given.
    let done = unsafe { libc::syscall(libc::SYS_renameat2, old_dir, old, new_dir, new, flags) as c_int };
    if done == 0 && kill.is_some() {
        stop();
    }
    done
}

/// Every `rename` of this process comes here.
///
/// # Safety
///
/// As `rename`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn rename(from: *const c_char, to: *const c_char) -> c_int {
    let kill = moment(from, to, 0);
    if let Some((kill, place)) = &kill {
        if kill.before {
            stop();
        }
        (kill.person)(place);
    }
    // SAFETY: the arguments of `rename`, as given.
    let done = unsafe { libc::syscall(libc::SYS_renameat2, libc::AT_FDCWD, from, libc::AT_FDCWD, to, 0) as c_int };
    if done == 0 && kill.is_some() {
        stop();
    }
    done
}

/// Units that say what they make, in `says/<unit>`, separated by `, `: `path = text` is a file with that text, `path/ = name:text;…`
/// a directory with these files. Each run makes it anew, and each unit reads its `says` file.
fn run_says(scratch: &Scratch, name: &str) -> Ran {
    let mut ran = done(name, vec![Asked::Alone(file(&format!("says/{name}")))]);
    for (number, one) in scratch.read(&format!("says/{name}")).split(", ").enumerate() {
        let at = |path: &str| scratch.path(path);
        let path = match one.split_once("/ = ") {
            Some((path, files)) => {
                let _ = fs::remove_dir_all(at(path));
                let _ = fs::remove_file(at(path));
                fs::create_dir_all(at(path)).unwrap();
                for one in files.split(';') {
                    let (name, text) = one.split_once(':').unwrap();
                    scratch.write(&format!("{path}/{name}"), text);
                }
                path
            }
            None => {
                let (path, text) = one.split_once(" = ").unwrap_or((one, "the same"));
                let _ = fs::remove_dir_all(at(path));
                scratch.write(path, text);
                path
            }
        };
        let path = Below { place: String::new(), path: path.to_owned() };
        ran.outputs.insert(format!("output {number}"), Output::Path(path));
    }
    ran
}

/// One run of `u`, which says this, in the project `here`.
fn drive_says(scratch: &Scratch, says: &str) -> BTreeMap<String, End> {
    aside::tell_by(|line| {
        eprintln!("told: {line}");
        TOLD.with_borrow_mut(|told| told.push(line.to_owned()));
    });
    scratch.write("says/u", says);
    let units: Vec<Unit> = vec![unit("u")];
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |name: &str| run_says(scratch, name));
    plugin.root = Some(scratch.path(""));
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    let maker = Maker { by: [("project".to_owned(), "here".to_owned())].into(), ..Maker::default() };
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), maker).unwrap();
    drive::drive(&mut engine, &[], 1).unwrap()
}

/// A status of the project in which `u` says this (`drive::status`): nothing runs, and nothing is put back.
fn status_says(scratch: &Scratch, says: &str) {
    aside::tell_by(|line| {
        eprintln!("told: {line}");
        TOLD.with_borrow_mut(|told| told.push(line.to_owned()));
    });
    scratch.write("says/u", says);
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), |name: &str| run_says(scratch, name));
    plugin.root = Some(scratch.path(""));
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    let maker = Maker { by: [("project".to_owned(), "here".to_owned())].into(), ..Maker::default() };
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), maker).unwrap();
    drive::status(&mut engine, &[]).unwrap();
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

/// Each file and link below this directory, hidden ones too, with the text of each file.
fn files_below(dir: &Path, all: &mut Vec<(PathBuf, String)>) {
    for entry in fs::read_dir(dir).into_iter().flatten().flatten() {
        let path = entry.path();
        match fs::symlink_metadata(&path) {
            Ok(there) if there.is_dir() => files_below(&path, all),
            Ok(_) => all.push((path.clone(), fs::read_to_string(&path).unwrap_or_default())),
            Err(_) => {}
        }
    }
}

/// Writes `PERSON` into the file at this path.
fn into_file(at: &Path) {
    // No panic here: this runs inside a call of the system, which can not unwind.
    if let Ok(mut file) = fs::OpenOptions::new().write(true).truncate(true).open(at) {
        let _ = file.write_all(b"PERSON");
    }
}

/// Writes `PERSON` into the file `a` in the directory at this path.
fn into_dir(at: &Path) {
    into_file(&at.join("a"));
}

fn nobody(_: &Path) {}

/// The step that [`killed`] runs in another process: one run that says `says`, with the move armed.
#[test]
fn child() {
    let Some(step) = std::env::var_os("KILLED_STEP") else { return };
    // A shell starts what runs in the background with this signal ignored, and then it would end no child.
    // SAFETY: it sets what the kernel does with a signal, and no handler.
    unsafe { libc::signal(libc::SIGINT, libc::SIG_DFL) };
    let dir = PathBuf::from(std::env::var_os("KILLED_DIR").expect("the scratch directory"));
    let scratch = Scratch::of_parent(&dir);
    let (says, kill) = match step.to_str() {
        Some("take-file") => ("out/p", Kill { at: "/out/q", exchange: false, before: false, person: into_file }),
        Some("take-dir") => ("out/p", Kill { at: "/out/d", exchange: false, before: false, person: into_dir }),
        Some("exchange-file") => {
            ("out/p = ONE", Kill { at: "/out/p", exchange: true, before: false, person: into_file })
        }
        Some("exchange-dir") => {
            ("out/d/ = a:ONE", Kill { at: "/out/d", exchange: true, before: false, person: into_dir })
        }
        Some("half") => ("out/d/ = a:ONE", Kill { at: "/out/d", exchange: true, before: true, person: nobody }),
        Some("gone-file") => ("", Kill { at: "/out/g1", exchange: false, before: false, person: into_file }),
        Some("gone-dir") => ("", Kill { at: "/out/d", exchange: false, before: false, person: into_dir }),
        _ => panic!("no such step: {step:?}"),
    };
    *KILL.lock().unwrap_or_else(PoisonError::into_inner) = Some(kill);
    if says.is_empty() {
        let went = clear_gone_of_u(&scratch);
        let _ = fs::write(dir.join("returned"), format!("{went:?}"));
        return;
    }
    let ends = drive_says(&scratch, says);
    // Here only where the hook never stopped it.
    let _ = fs::write(dir.join("returned"), words(&ends));
}

/// An engine of the project now, which has no unit `u` any more, takes the files of `u` away.
fn clear_gone_of_u(scratch: &Scratch) -> incremental::Result<usize> {
    aside::tell_by(|line| eprintln!("told: {line}"));
    let mut plugin = Closures::new(Vec::new(), |_, asked| yes(asked), |name: &str| run_says(scratch, name));
    plugin.root = Some(scratch.path(""));
    let store = Store::open_to_run(&scratch.store_dir()).unwrap();
    let maker = Maker { by: [("project".to_owned(), "here".to_owned())].into(), ..Maker::default() };
    let mut engine = Engine::new(World::new(scratch.path("")), store, Some(&mut plugin), maker).unwrap();
    engine.clear_gone(&BTreeSet::from(["u".to_owned()]))
}

/// Runs the step in another process of this program, and kills that by signal 9 where the hook stopped it.
fn killed(scratch: &Scratch, step: &str) {
    killed_by(scratch, step, libc::SIGKILL);
}

/// Runs the step in another process of this program, and ends that by this signal where the hook stopped it.
fn killed_by(scratch: &Scratch, step: &str, signal: c_int) {
    let mark = scratch.dir().join("stopped");
    let mut child = Command::new(std::env::current_exe().expect("this program"))
        .args(["child", "--exact", "--nocapture", "--test-threads=1"])
        .env("KILLED_STEP", step)
        .env("KILLED_DIR", scratch.dir())
        .env("KILLED_MARK", &mark)
        .spawn()
        .expect("the child");
    let start = Instant::now();
    while !mark.exists() {
        if let Ok(Some(status)) = child.try_wait() {
            let returned = fs::read_to_string(scratch.dir().join("returned")).unwrap_or_default();
            panic!(
                "--> UNKNOWN: the child ended ({status}, {returned}) before it got to the moment: the hook never fired"
            );
        }
        if start.elapsed() > Duration::from_secs(120) {
            let _ = child.kill();
            panic!("--> UNKNOWN: the child did not get to the moment in 120 s: the hook never fired");
        }
        std::thread::sleep(Duration::from_millis(10));
    }
    let id = libc::pid_t::try_from(child.id()).expect("the id of the child");
    // SAFETY: kill(2) of the child, which has not been waited for.
    assert_eq!(unsafe { libc::kill(id, signal) }, 0, "UNKNOWN: signal {signal} could not be sent");
    let status = child.wait().expect("wait");
    assert_eq!(status.signal(), Some(signal), "the child was not ended by signal {signal}: {status}");
}

/// The next start after the kill, and the one after that. What somebody wrote is at `place`, or at a path that a line of the
/// next start names; nothing is left under a name of the engine's own; the start after finds nothing and says nothing. Gives
/// where it is.
fn next_starts(scratch: &Scratch, says: &str, place: &str) -> PathBuf {
    TOLD.with_borrow_mut(Vec::clear);
    let ends = drive_says(scratch, says);
    let told = TOLD.with_borrow(Clone::clone);
    let mut all = Vec::new();
    files_below(&scratch.path("out"), &mut all);
    let Some((found, _)) = all.iter().find(|(_, text)| text == "PERSON").cloned() else {
        panic!(
            "--> LOST FILE: what somebody wrote at {place} right before the killed engine moved it is gone; u: {}; files: {all:?}; \
             told: {told:?}",
            words(&ends)
        );
    };
    // A line names a path as the engine shows it, below the root of the project. Only a path below out/ counts: the name of
    // out/ or of the root is in many lines.
    let shown = |path: &Path| path.strip_prefix(scratch.path("")).unwrap_or(path).display().to_string();
    let is_named = |path: &Path| told.iter().any(|line| line.contains(&shown(path)));
    let out = scratch.path("out");
    assert!(
        found.starts_with(scratch.path(place))
            || found.ancestors().filter(|at| at.starts_with(&out) && *at != out).any(is_named),
        "--> LOST FILE in silence: what somebody wrote at {place} lies at {} after the kill, and no line names it; files: \
         {all:?}; told: {told:?}",
        found.display()
    );
    let private: Vec<_> =
        all.iter().filter(|(path, _)| path.ancestors().any(|at| is_private(&at.to_string_lossy()))).collect();
    assert!(
        private.is_empty(),
        "the killed engine's step is left under a name of its own: {private:?}; told: {told:?}"
    );
    TOLD.with_borrow_mut(Vec::clear);
    drive_says(scratch, says);
    // Any line at all: one that is looked for by its words is missed once they change.
    let again = TOLD.with_borrow(Clone::clone);
    assert!(again.is_empty(), "the start after the next one found the killed engine's step again: {again:?}");
    found
}

/// `u` made `out/p`, then `out/q`, and now says again what it said first: that result is put back, and `out/q`, which the later
/// one left, goes. The engine moves it to a name of its own, and is killed before it deletes it there. Somebody had written into
/// it right before the move.
#[test]
fn killed_by_signal_9_between_the_move_to_the_private_name_and_the_delete_a_file_is_not_lost() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/p")), "u ran");
    assert_eq!(words(&drive_says(&scratch, "out/q = TWO")), "u ran");
    // So that the first result comes back, and does not stay as it is.
    let _ = fs::remove_file(scratch.path("out/p"));
    killed(&scratch, "take-file");
    let found = next_starts(&scratch, "out/p", "out/q");
    assert_eq!(found, scratch.path("out/q"), "its place was free: it is back there");
}

/// As above, with a whole directory `out/d` that the later result left.
#[test]
fn killed_by_signal_9_between_the_move_to_the_private_name_and_the_delete_a_whole_directory_is_not_lost() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/p")), "u ran");
    assert_eq!(words(&drive_says(&scratch, "out/d/ = a:TWO")), "u ran");
    // So that the first result comes back, and does not stay as it is.
    let _ = fs::remove_file(scratch.path("out/p"));
    killed(&scratch, "take-dir");
    let found = next_starts(&scratch, "out/p", "out/d");
    assert_eq!(found, scratch.path("out/d/a"), "its place was free: it is back there");
}

/// `u` made the file `out/p`, then another one, and now says again what it said first: that file comes back by the exchange with
/// the one that stands there, and the engine is killed before it deletes the old one, with the new output already in place.
/// Somebody had written into the old one right before the exchange.
#[test]
fn killed_by_signal_9_between_the_exchange_and_the_delete_with_the_new_output_in_place_a_file_is_not_lost() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/p = ONE")), "u ran");
    assert_eq!(words(&drive_says(&scratch, "out/p = TWO")), "u ran");
    killed(&scratch, "exchange-file");
    assert_eq!(scratch.read("out/p"), "ONE", "UNKNOWN: the new output is not in place after the exchange");
    let found = next_starts(&scratch, "out/p = ONE", "out/p");
    assert_ne!(found, scratch.path("out/p"));
    assert_eq!(scratch.read("out/p"), "ONE", "the new output stays in its place");
}

/// As above, with a whole directory `out/d`.
#[test]
fn killed_by_signal_9_between_the_exchange_and_the_delete_with_the_new_output_in_place_a_whole_directory_is_not_lost() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/d/ = a:ONE")), "u ran");
    assert_eq!(words(&drive_says(&scratch, "out/d/ = a:TWO")), "u ran");
    killed(&scratch, "exchange-dir");
    assert_eq!(scratch.read("out/d/a"), "ONE", "UNKNOWN: the new output is not in place after the exchange");
    let found = next_starts(&scratch, "out/d/ = a:ONE", "out/d");
    assert!(!found.starts_with(scratch.path("out/d")));
    assert_eq!(scratch.read("out/d/a"), "ONE", "the new output stays in its place");
}

/// Killed right before the exchange, with the output built beside its place: only that half goes, and no line speaks of it.
/// What stands at the place is the unit's own, and the next start puts the output back over it as it would have.
#[test]
fn killed_by_signal_9_before_the_exchange_only_the_half_built_output_goes() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/d/ = a:ONE")), "u ran");
    assert_eq!(words(&drive_says(&scratch, "out/d/ = a:TWO")), "u ran");
    killed(&scratch, "half");
    assert_eq!(scratch.read("out/d/a"), "TWO", "UNKNOWN: the child was not stopped before the exchange");
    TOLD.with_borrow_mut(Vec::clear);
    let ends = drive_says(&scratch, "out/d/ = a:ONE");
    let told = TOLD.with_borrow(Clone::clone);
    let mut all = Vec::new();
    files_below(&scratch.path("out"), &mut all);
    let names: Vec<_> =
        all.iter().map(|(path, text)| (path.strip_prefix(scratch.path("out")).unwrap(), text.as_str())).collect();
    assert_eq!(names, [(Path::new("d/a"), "ONE")], "only the output is there; u: {}; told: {told:?}", words(&ends));
    assert!(told.is_empty(), "a line speaks of our own half: {told:?}");
}

/// `u` made `out/g0` to `out/g2`, and the project does not have `u` any more, so its files go (`Engine::clear_gone`). The engine
/// moves `out/g1` to a name of its own, and is killed before it asks whose that is. Somebody had written into it right before
/// the move.
#[test]
fn killed_by_signal_9_between_the_move_to_the_private_name_and_the_question_a_file_of_a_unit_that_is_gone_is_not_lost()
{
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/g0, out/g1, out/g2")), "u ran");
    killed(&scratch, "gone-file");
    let found = next_starts(&scratch, "out/p", "out/g1");
    assert_eq!(found, scratch.path("out/g1"), "its place was free: it is back there");
}

/// As above, with a whole directory `out/d` of the unit that is gone.
#[test]
fn killed_by_signal_9_between_the_move_to_the_private_name_and_the_delete_a_whole_directory_of_a_unit_that_is_gone_is_not_lost()
 {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/d/ = a:ONE")), "u ran");
    killed(&scratch, "gone-dir");
    let found = next_starts(&scratch, "out/p", "out/d");
    assert_eq!(found, scratch.path("out/d/a"), "its place was free: it is back there");
}

/// As the first scene, ended by signal 2, as Ctrl-C ends a program that does not catch it.
#[test]
fn ended_by_signal_2_between_the_move_to_the_private_name_and_the_delete_a_file_is_not_lost() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/p")), "u ran");
    assert_eq!(words(&drive_says(&scratch, "out/q = TWO")), "u ran");
    let _ = fs::remove_file(scratch.path("out/p"));
    killed_by(&scratch, "take-file", libc::SIGINT);
    let found = next_starts(&scratch, "out/p", "out/q");
    assert_eq!(found, scratch.path("out/q"), "its place was free: it is back there");
}

/// As the whole directory scene, ended by signal 2.
#[test]
fn ended_by_signal_2_between_the_move_to_the_private_name_and_the_delete_a_whole_directory_is_not_lost() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/p")), "u ran");
    assert_eq!(words(&drive_says(&scratch, "out/d/ = a:TWO")), "u ran");
    let _ = fs::remove_file(scratch.path("out/p"));
    killed_by(&scratch, "take-dir", libc::SIGINT);
    let found = next_starts(&scratch, "out/p", "out/d");
    assert_eq!(found, scratch.path("out/d/a"), "its place was free: it is back there");
}

/// As the scene of the file of a unit that is gone, ended by signal 2.
#[test]
fn ended_by_signal_2_between_the_move_to_the_private_name_and_the_question_a_file_of_a_unit_that_is_gone_is_not_lost() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/g0, out/g1, out/g2")), "u ran");
    killed_by(&scratch, "gone-file", libc::SIGINT);
    let found = next_starts(&scratch, "out/p", "out/g1");
    assert_eq!(found, scratch.path("out/g1"), "its place was free: it is back there");
}

/// As the first scene, and before the next start somebody makes a new file at `out/q`: the new one stays, and what the killed
/// engine moved lies beside it, where a line names it.
#[test]
fn killed_by_signal_9_after_the_move_a_new_file_under_the_old_name_stays_and_the_moved_one_lies_beside_it_named() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/p")), "u ran");
    assert_eq!(words(&drive_says(&scratch, "out/q = TWO")), "u ran");
    let _ = fs::remove_file(scratch.path("out/p"));
    killed(&scratch, "take-file");
    scratch.write("out/q", "NEW");
    let found = next_starts(&scratch, "out/p", "out/q");
    assert_eq!(scratch.read("out/q"), "NEW", "--> LOST FILE: the new file at out/q did not stay");
    assert_ne!(found, scratch.path("out/q"), "the new file stays at its place");
}

/// As the scene of the file of a unit that is gone, and before the next start somebody makes a new file at `out/g1`.
#[test]
fn killed_by_signal_9_after_the_move_of_a_file_of_a_unit_that_is_gone_a_new_file_under_the_old_name_stays() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/g0, out/g1, out/g2")), "u ran");
    killed(&scratch, "gone-file");
    scratch.write("out/g1", "NEW");
    let found = next_starts(&scratch, "out/p", "out/g1");
    assert_eq!(scratch.read("out/g1"), "NEW", "--> LOST FILE: the new file at out/g1 did not stay");
    assert_ne!(found, scratch.path("out/g1"), "the new file stays at its place");
}

/// As the first scene, and the next start is only a status of the project, which runs nothing and puts nothing back: it puts
/// back what the killed engine moved all the same, and a line names it.
#[test]
fn killed_by_signal_9_after_the_move_a_status_of_the_project_puts_the_file_back() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    assert_eq!(words(&drive_says(&scratch, "out/p")), "u ran");
    assert_eq!(words(&drive_says(&scratch, "out/q = TWO")), "u ran");
    let _ = fs::remove_file(scratch.path("out/p"));
    killed(&scratch, "take-file");
    TOLD.with_borrow_mut(Vec::clear);
    status_says(&scratch, "out/p");
    let told = TOLD.with_borrow(Clone::clone);
    let mut all = Vec::new();
    files_below(&scratch.path("out"), &mut all);
    assert_eq!(
        fs::read_to_string(scratch.path("out/q")).ok().as_deref(),
        Some("PERSON"),
        "--> LOST FILE: a status after the kill did not put back what somebody wrote at out/q; files: {all:?}; told: {told:?}"
    );
    assert!(told.iter().any(|line| line.starts_with("out/q: ")), "no line names out/q: {told:?}");
}
