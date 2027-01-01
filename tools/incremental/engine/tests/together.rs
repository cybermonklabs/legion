//! Outputs of many units that come back side by side, each as a file that gets its name only once it is whole. Whatever comes in between,
//! no unit is given out with another file than its own, nothing of somebody else is lost, and nobody finds a half.
//!
//! This program takes the place of the calls that open a file without a name, write into it and give it its name. So it can do at each of
//! these moments what somebody else does, or what a system does that refuses. A scene whose moment never came says UNKNOWN.
#![cfg(target_os = "linux")]
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::aside;
use incremental::drive::{End, drive};
use incremental::message::{PutAnswer, Ran};
use std::cell::Cell;
use std::collections::BTreeMap;
use std::ffi::{CStr, OsStr, c_char, c_int, c_void};
use std::fs::{self, FileTimes, Permissions};
use std::io::Write as _;
use std::os::unix::ffi::OsStrExt as _;
use std::os::unix::fs::{PermissionsExt as _, symlink};
use std::os::unix::process::ExitStatusExt as _;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Arc, Mutex, MutexGuard, PoisonError};
use std::time::Duration;

/// How many units make something in the same directories, so that several threads work.
const UNITS: usize = 60;
/// The unit that somebody disturbs, and what is in its first file.
const HIT: &str = "u07";
const ITS: &str = "one of u07";
/// As many bytes of somebody else.
const MINE: &str = "my words!!";

#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Call {
    /// A file without a name is opened in this directory.
    Opens,
    /// Bytes are written into this file, or into one without a name in this directory.
    Writes,
    /// A file gets this name next.
    Names,
    /// It has just got it.
    Named,
}

/// Does something at a call. A number is the error with which the system refuses it.
type Hook = Box<dyn FnMut(Call, &Path) -> Option<c_int> + Send>;

static HOOK: Mutex<Option<Hook>> = Mutex::new(None);
static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());
/// The scenes share these two.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

thread_local! {
    /// Whether this thread is in the hook already: what somebody does there is no call of the engine.
    static INSIDE: Cell<bool> = const { Cell::new(false) };
}

fn lock<T>(of: &'static Mutex<T>) -> MutexGuard<'static, T> {
    of.lock().unwrap_or_else(PoisonError::into_inner)
}

/// There is no panic in it, since a call can not unwind.
fn arrives(call: Call, at: impl FnOnce() -> Option<PathBuf>) -> Option<c_int> {
    if INSIDE.with(|inside| inside.replace(true)) {
        return None;
    }
    let mut hook = lock(&HOOK);
    let refused = hook.as_mut().zip(at()).and_then(|(hook, at)| hook(call, &at));
    drop(hook);
    INSIDE.with(|inside| inside.set(false));
    refused
}

fn refuse(error: c_int) -> c_int {
    // SAFETY: the errno of this thread.
    unsafe { *libc::__errno_location() = error };
    -1
}

/// Where this open file is, as the system says it. The engine has threads with open files of their own.
fn place_of(fd: c_int) -> Option<PathBuf> {
    fs::read_link(format!("/proc/thread-self/fd/{fd}")).ok()
}

/// # Safety
///
/// As `linkat`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn linkat(
    from_dir: c_int,
    from: *const c_char,
    dir: c_int,
    name: *const c_char,
    flags: c_int,
) -> c_int {
    // SAFETY: as `linkat`, these are strings that end with a zero.
    let (own, new) = unsafe { (CStr::from_ptr(from), CStr::from_ptr(name)) };
    let is_nameless = own.to_bytes().starts_with(b"/proc/thread-self/fd/");
    let at = || is_nameless.then(|| place_of(dir)).flatten().map(|dir| dir.join(OsStr::from_bytes(new.to_bytes())));
    if let Some(error) = arrives(Call::Names, at) {
        return refuse(error);
    }
    // SAFETY: the arguments of `linkat`, as given.
    let did = unsafe { libc::syscall(libc::SYS_linkat, from_dir, from, dir, name, flags) };
    if did == 0 {
        arrives(Call::Named, at);
    }
    c_int::try_from(did).unwrap_or(-1)
}

/// # Safety
///
/// As `openat`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn openat(dir: c_int, path: *const c_char, flags: c_int, mode: libc::mode_t) -> c_int {
    let is_nameless = flags & libc::O_TMPFILE == libc::O_TMPFILE;
    if let Some(error) = arrives(Call::Opens, || is_nameless.then(|| place_of(dir)).flatten()) {
        return refuse(error);
    }
    // SAFETY: the arguments of `openat`, as given.
    let fd = unsafe { libc::syscall(libc::SYS_openat, dir, path, flags, mode) };
    c_int::try_from(fd).unwrap_or(-1)
}

/// # Safety
///
/// As `write`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn write(fd: c_int, bytes: *const c_void, size: usize) -> isize {
    // The system shows a file without a name as `DIRECTORY/#NUMBER (deleted)`.
    let at = || {
        let at = place_of(fd)?;
        if at.as_os_str().as_bytes().ends_with(b" (deleted)") { at.parent().map(Path::to_owned) } else { Some(at) }
    };
    if let Some(error) = arrives(Call::Writes, at) {
        return refuse(error) as isize;
    }
    // SAFETY: the arguments of `write`, as given.
    unsafe { libc::syscall(libc::SYS_write, fd, bytes, size) as isize }
}

fn name(number: usize) -> String {
    format!("u{number:02}")
}

/// Where a unit has its files. Those of one directory are of many units.
fn places(unit: &str) -> [String; 3] {
    let number: usize = unit[1..].parse().unwrap();
    let dir = format!("made/{}/{}", number % 3, number % 5);
    [format!("{dir}/{unit}.one"), format!("{dir}/{unit}.two"), format!("made/programs/{unit}")]
}

fn makes(scratch: &Scratch, unit: &str) -> Ran {
    let [one, two, program] = places(unit);
    scratch.write(&one, &format!("one of {unit}"));
    // Many have the same content.
    scratch.write(&two, "two");
    scratch.write(&program, &unit.repeat(40_000));
    fs::set_permissions(scratch.path(&program), Permissions::from_mode(0o755)).unwrap();
    let ran = with_path(done(unit, Vec::new()), "one", &one);
    with_path(with_path(ran, "two", &two), "program", &program)
}

/// Each file below a directory, by its path, with its bytes and whether it can run.
type Files = BTreeMap<PathBuf, (Vec<u8>, bool)>;

fn all(dir: &Path) -> Files {
    let mut all = BTreeMap::new();
    let mut open = vec![dir.to_owned()];
    while let Some(dir) = open.pop() {
        for entry in fs::read_dir(dir).into_iter().flatten() {
            let at = entry.unwrap().path();
            if at.is_dir() {
                open.push(at);
            } else {
                let can_run = fs::metadata(&at).unwrap().permissions().mode() & 0o111 != 0;
                all.insert(at.clone(), (fs::read(&at).unwrap(), can_run));
            }
        }
    }
    all
}

/// The names in this tree that the engine gives only for a while.
fn halves(files: &Files) -> Vec<&PathBuf> {
    files.keys().filter(|at| at.to_string_lossy().contains(".incremental-")).collect()
}

struct Came {
    ends: BTreeMap<String, End>,
    /// What was below `made` before, and is there now.
    was: Files,
    is: Files,
    told: Vec<String>,
}

impl Came {
    /// The units that did not come back.
    fn others(&self) -> Vec<&str> {
        self.ends.iter().filter(|(_, end)| **end != RESTORED).map(|(unit, _)| unit.as_str()).collect()
    }

    /// Each unit whose result was given out has its files, whole, at their places.
    fn is_right(&self, scratch: &Scratch, what: &str) {
        assert_eq!(self.ends.len(), UNITS, "{what}");
        let given = self.ends.iter().filter(|(_, end)| matches!(end, End::Restored(_) | End::Kept(_)));
        for at in given.flat_map(|(unit, _)| places(unit)).map(|at| scratch.path(&at)) {
            let now = fs::read(&at).ok();
            assert!(now.as_ref() == Some(&self.was[&at].0), "{what}: {} was given out as {now:?}", at.display());
        }
        assert_eq!(halves(&self.is), Vec::<&PathBuf>::new(), "{what}");
        assert_eq!(names(&scratch.store_dir().join("halves")), Vec::<String>::new(), "{what}");
    }
}

/// All units ran, and their outputs went.
fn went(scratch: &Scratch) -> Files {
    let units = (0..UNITS).map(|number| unit(&name(number))).collect();
    runs_then_keeps(scratch, &mut Closures::new(units, |_, asked| yes(asked), |unit| makes(scratch, unit)));
    let was = all(&scratch.path("made"));
    assert_eq!(was.len(), 3 * UNITS);
    fs::remove_dir_all(scratch.path("made")).unwrap();
    was
}

/// All outputs went, and a run puts them back. `asked` is done as the plug-in is asked about the outputs of a unit, and `hook` at each
/// call for a file without a name.
fn comes_back(scratch: &Scratch, was: Files, asked: impl Fn(&str), hook: Hook) -> Came {
    let units = (0..UNITS).map(|number| unit(&name(number))).collect();
    let mut plugin = Closures::new(units, |_, asked| yes(asked), |unit| makes(scratch, unit));
    plugin.before_put = Some(Box::new(|unit, puts| {
        asked(unit);
        vec![PutAnswer::Put; puts.len()]
    }));
    aside::tell_by(|line| lock(&TOLD).push(line.to_owned()));
    lock(&TOLD).clear();
    *lock(&HOOK) = Some(hook);
    let ends = drive(&mut scratch.engine(&mut plugin), &[], 4);
    *lock(&HOOK) = None;
    let told = std::mem::take(&mut *lock(&TOLD));
    Came { ends: ends.unwrap(), was, is: all(&scratch.path("made")), told }
}

fn alone() -> MutexGuard<'static, ()> {
    lock(&ONE_AT_A_TIME)
}

/// Counts the calls of this kind.
fn counts(call: Call) -> (Arc<AtomicUsize>, Hook) {
    let count = Arc::new(AtomicUsize::new(0));
    let of_hook = count.clone();
    let hook = move |now, _: &Path| {
        of_hook.fetch_add(usize::from(now == call), Ordering::Relaxed);
        None
    };
    (count, Box::new(hook))
}

#[test]
fn what_comes_back_side_by_side_is_all_as_it_was() {
    let _alone = alone();
    let scratch = Scratch::new();
    let (count, hook) = counts(Call::Named);
    let was = went(&scratch);
    let came = comes_back(&scratch, was, |_| (), hook);
    came.is_right(&scratch, "nothing in the way");
    assert_eq!(came.others(), Vec::<&str>::new());
    assert!(came.was == came.is);
    assert_eq!(count.load(Ordering::Relaxed), 3 * UNITS, "--> UNKNOWN: not all came as files without a name");
}

/// Somebody saves a file at a place of the round: as the plug-in is asked about that unit, or about a later one, or right before the
/// file of the engine gets its name. All units come back, and his file lies beside, with a line that says where.
#[test]
fn what_somebody_saves_at_a_free_place_while_the_round_is_written_is_not_lost() {
    let _alone = alone();
    for moment in ["asked about it", "asked about a later one", "right before the name"] {
        let scratch = Scratch::new();
        let was = went(&scratch);
        let place = scratch.path(&places(HIT)[0]);
        let is_saved = Arc::new(AtomicUsize::new(0));
        let save = {
            let (place, is_saved) = (place.clone(), is_saved.clone());
            move || {
                let did = fs::create_dir_all(place.parent().unwrap()).and_then(|()| fs::write(&place, MINE));
                is_saved.fetch_add(usize::from(did.is_ok()), Ordering::Relaxed);
            }
        };
        let (at_name, hit) = (save.clone(), place.canonicalize().unwrap_or(place.clone()));
        let hook = move |call, at: &Path| {
            if moment == "right before the name" && call == Call::Names && at.file_name() == hit.file_name() {
                at_name();
            }
            None
        };
        let asked = |unit: &str| {
            if (moment, unit) == ("asked about it", HIT) || (moment, unit) == ("asked about a later one", "u30") {
                save();
            }
        };
        let came = comes_back(&scratch, was, asked, Box::new(hook));
        assert_eq!(is_saved.load(Ordering::Relaxed), 1, "--> UNKNOWN, {moment}: it was not saved once");
        came.is_right(&scratch, moment);
        assert_eq!(came.others(), Vec::<&str>::new(), "{moment}");
        let more: Vec<_> = came.is.iter().filter(|(at, _)| !came.was.contains_key(*at)).collect();
        let [(at, (text, _))] = more[..] else { panic!("{moment}: --> LOST: his file is nowhere: {more:?}") };
        assert_eq!(text, MINE.as_bytes(), "{moment}");
        let beside = at.file_name().unwrap().to_str().unwrap();
        let told = &came.told;
        assert!(told.iter().any(|line| line.contains(beside)), "{moment}: no line names {beside}: {told:?}");
    }
}

/// Somebody changes a file, or takes it away: right as it got its name, or while the next file comes. Its unit is not given out with that,
/// and runs.
#[test]
fn a_file_that_changes_right_after_it_got_its_name_is_not_given_out_as_restored() {
    fn writes(at: &Path, sets_back: bool) -> std::io::Result<()> {
        let before = fs::metadata(at)?;
        let mut file = fs::OpenOptions::new().write(true).open(at)?;
        file.write_all(MINE.as_bytes())?;
        if sets_back { file.set_times(FileTimes::new().set_modified(before.modified()?)) } else { Ok(()) }
    }
    type Does = fn(&Path) -> std::io::Result<()>;
    // In one tick of the clock with the name, nobody can tell a file with its old time from the one that was put there.
    let sets_back: Does = |at| {
        std::thread::sleep(Duration::from_millis(25));
        writes(at, true)
    };
    let cases: [(&str, bool, Does); 5] = [
        ("written in place at once", true, |at| writes(at, false)),
        ("taken away at once", true, |at| fs::remove_file(at)),
        ("written in place as the next file comes", false, |at| writes(at, false)),
        ("written in place as the next file comes, with the time of its content set back", false, sets_back),
        ("taken away as the next file comes", false, |at| fs::remove_file(at)),
    ];
    let _alone = alone();
    for (what, is_at_once, does) in cases {
        let scratch = Scratch::new();
        let was = went(&scratch);
        let place = PathBuf::from(&places(HIT)[0]);
        let did = Arc::new(AtomicUsize::new(0));
        let of_hook = did.clone();
        // The file, once it has its name, and the thread that gave it: the next call of that one is for the next file.
        let mut named = None;
        let hook = move |call, at: &Path| {
            let this = std::thread::current().id();
            if call == Call::Named && at.ends_with(&place) {
                named = Some((at.to_owned(), this));
                if !is_at_once {
                    return None;
                }
            }
            if let Some((at, _)) = named.take_if(|(_, thread)| *thread == this)
                && fs::read(&at).is_ok_and(|text| text == ITS.as_bytes())
            {
                of_hook.fetch_add(usize::from(does(&at).is_ok()), Ordering::Relaxed);
            }
            None
        };
        let came = comes_back(&scratch, was, |_| (), Box::new(hook));
        assert_eq!(did.load(Ordering::Relaxed), 1, "--> UNKNOWN, {what}: it did not happen once");
        came.is_right(&scratch, what);
        assert_eq!(came.others(), [HIT], "{what}");
        assert!(matches!(came.ends[HIT], End::Ran(..)), "{what}: {:?}", came.ends[HIT]);
        // It ran, and made its own again.
        assert!(came.was == came.is, "{what}");
    }
}

/// Somebody puts a link to somewhere else in the place of a directory: before the run, or right before a file in it gets its name. No
/// file of the engine goes through it, and no unit is given out whose files are not at their places.
#[test]
fn nothing_comes_through_a_link_that_is_put_on_the_way() {
    let _alone = alone();
    for is_before in [true, false] {
        let scratch = Scratch::new();
        let was = went(&scratch);
        let place = PathBuf::from(&places(HIT)[0]);
        let (dir, elsewhere) = (scratch.path(place.parent().unwrap().to_str().unwrap()), scratch.path("elsewhere"));
        fs::create_dir(&elsewhere).unwrap();
        let put = {
            let (dir, elsewhere) = (dir.clone(), elsewhere.clone());
            move || {
                if dir.exists() {
                    let _ = fs::rename(&dir, dir.with_file_name("moved"));
                } else {
                    let _ = fs::create_dir_all(dir.parent().unwrap());
                }
                symlink(&elsewhere, &dir).is_ok()
            }
        };
        let is_put = Arc::new(AtomicUsize::new(usize::from(is_before && put())));
        let through = Arc::new(Mutex::new(Vec::new()));
        let (of_hook, went_through, there) = (is_put.clone(), through.clone(), elsewhere.canonicalize().unwrap());
        let hook = move |call, at: &Path| {
            if !is_before && call == Call::Names && at.ends_with(&place) && of_hook.load(Ordering::Relaxed) == 0 {
                of_hook.fetch_add(usize::from(put()), Ordering::Relaxed);
            }
            if call == Call::Named && at.starts_with(&there) {
                went_through.lock().unwrap_or_else(PoisonError::into_inner).push(at.to_owned());
            }
            None
        };
        let came = comes_back(&scratch, was, |_| (), Box::new(hook));
        let what = format!("before the run {is_before}");
        assert_eq!(is_put.load(Ordering::Relaxed), 1, "--> UNKNOWN, {what}: the link was not put there");
        assert_eq!(*through.lock().unwrap(), Vec::<PathBuf>::new(), "{what}");
        came.is_right(&scratch, &what);
    }
}

/// The store lost the bytes of one output, or has others under its name: only its unit runs.
#[test]
fn a_unit_whose_file_the_store_lost_runs_alone() {
    let _alone = alone();
    for (what, other) in [("gone", None), ("other bytes", Some("other bytes"))] {
        let scratch = Scratch::new();
        let was = went(&scratch);
        let objects = fs::read_dir(scratch.store_dir().join("objects")).unwrap().map(|entry| entry.unwrap().path());
        let object = objects.into_iter().find(|at| fs::read(at).unwrap() == ITS.as_bytes()).expect("the store has it");
        fs::remove_file(&object).unwrap();
        if let Some(other) = other {
            fs::write(&object, other).unwrap();
        }
        let (count, hook) = counts(Call::Named);
        let came = comes_back(&scratch, was, |_| (), hook);
        // Once a unit has to run, those after it come back one after the other.
        assert!(count.load(Ordering::Relaxed) > 0, "--> UNKNOWN, {what}: none came side by side");
        came.is_right(&scratch, what);
        assert_eq!(came.others(), [HIT], "{what}");
        assert!(matches!(came.ends[HIT], End::Ran(..)), "{what}: {:?}", came.ends[HIT]);
        assert!(came.was == came.is, "{what}");
    }
}

/// The system knows no files without a name, or gives no more room for them: all comes back in the other way.
#[test]
fn where_no_file_without_a_name_can_be_written_all_comes_back_all_the_same() {
    let _alone = alone();
    let cases = [("no such files", Call::Opens, libc::EOPNOTSUPP), ("no room", Call::Writes, libc::ENOSPC)];
    for (what, at, error) in cases {
        let scratch = Scratch::new();
        let was = went(&scratch);
        let count = Arc::new(AtomicUsize::new(0));
        let (of_hook, named) = (count.clone(), Arc::new(AtomicUsize::new(0)));
        let of_name = named.clone();
        let hook = move |call, place: &Path| {
            of_name.fetch_add(usize::from(call == Call::Named), Ordering::Relaxed);
            // The place of one without a name is said as its directory.
            let is_it = call == at && place.is_dir();
            of_hook.fetch_add(usize::from(is_it), Ordering::Relaxed);
            is_it.then_some(error)
        };
        let came = comes_back(&scratch, was, |_| (), Box::new(hook));
        assert!(count.load(Ordering::Relaxed) >= 3 * UNITS, "--> UNKNOWN, {what}: refused {count:?} times");
        assert_eq!(named.load(Ordering::Relaxed), 0, "{what}");
        came.is_right(&scratch, what);
        assert_eq!(came.others(), Vec::<&str>::new(), "{what}");
        assert!(came.was == came.is, "{what}");
    }
}

/// The disk is full for all that is written into one directory: the units with a file there are not given out, with the words of the
/// system, no half stays, and all others come back.
#[test]
fn on_a_full_disk_no_half_stays_and_each_unit_says_why_it_did_not_come_back() {
    let _alone = alone();
    let scratch = Scratch::new();
    let was = went(&scratch);
    let dir = PathBuf::from(&places(HIT)[0]).parent().unwrap().to_owned();
    let is_in_it = |unit: &String| Path::new(&places(unit)[0]).starts_with(&dir);
    let in_it: Vec<String> = (0..UNITS).map(name).filter(is_in_it).collect();
    let refused = Arc::new(Mutex::new(Vec::new()));
    let of_hook = refused.clone();
    let of_dir = dir.clone();
    let hook = move |call, at: &Path| {
        let is_there = at.ends_with(&of_dir) || at.parent().is_some_and(|parent| parent.ends_with(&of_dir));
        if call != Call::Writes || !is_there {
            return None;
        }
        of_hook.lock().unwrap_or_else(PoisonError::into_inner).push(at.to_owned());
        Some(libc::ENOSPC)
    };
    let came = comes_back(&scratch, was, |_| (), Box::new(hook));
    let is_nameless = |at: &&PathBuf| at.ends_with(&dir);
    let refused = std::mem::take(&mut *refused.lock().unwrap());
    let nameless = refused.iter().filter(is_nameless).count();
    assert!(nameless > 0 && nameless < refused.len(), "--> UNKNOWN: refused in one way alone: {refused:?}");
    came.is_right(&scratch, "full");
    assert_eq!(came.others(), in_it);
    for unit in &in_it {
        let said = format!("{:?}", came.ends[unit]);
        assert!(matches!(came.ends[unit], End::Unplaced(_)) && said.contains("No space left"), "{unit}: {said}");
    }
}

/// The engine is killed by signal 9 in the middle of a round, right before a file gets its name or right after. Each file that is there
/// is whole, nothing else is there, and the next run puts back what is missing.
#[test]
fn an_engine_that_is_killed_in_the_middle_of_a_round_leaves_no_half() {
    const DIR: &str = "TOGETHER_DIR";
    const MOMENT: &str = "TOGETHER_MOMENT";
    let _alone = alone();
    if let Some(dir) = std::env::var_os(DIR) {
        // The child.
        let scratch = Scratch::of_parent(Path::new(&dir));
        let moment = if std::env::var(MOMENT).unwrap() == "Names" { Call::Names } else { Call::Named };
        let mut named = 0;
        let hook = move |call, _: &Path| {
            named += usize::from(call == moment);
            if named == 3 * UNITS / 2 {
                // SAFETY: a signal to this process itself.
                unsafe { libc::kill(libc::getpid(), libc::SIGKILL) };
            }
            None
        };
        comes_back(&scratch, Files::new(), |_| (), Box::new(hook));
        return;
    }
    for moment in ["Names", "Named"] {
        let scratch = Scratch::new();
        let was = went(&scratch);
        let mut child = program(std::env::current_exe().unwrap());
        child.args(["--exact", "an_engine_that_is_killed_in_the_middle_of_a_round_leaves_no_half"]);
        let ended = child.env(DIR, scratch.dir()).env(MOMENT, moment).output().unwrap();
        assert_eq!(ended.status.signal(), Some(libc::SIGKILL), "--> UNKNOWN, {moment}: {ended:?}");
        let left = all(&scratch.path("made"));
        assert!(left.len() >= UNITS && left.len() < 3 * UNITS, "--> UNKNOWN, {moment}: {} files", left.len());
        for (at, file) in &left {
            assert!(was.get(at) == Some(file), "{moment}: {} is a half or nobody's", at.display());
        }
        let (count, hook) = counts(Call::Named);
        let came = comes_back(&scratch, was, |_| (), hook);
        assert_eq!(count.load(Ordering::Relaxed), 3 * UNITS - left.len(), "{moment}");
        came.is_right(&scratch, moment);
        let is_given = |end: &End| [KEPT, RESTORED].contains(end);
        assert!(came.ends.values().all(is_given), "{moment}: {:?}", came.ends);
        assert!(came.was == came.is, "{moment}");
    }
}
