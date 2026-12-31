//! A stamp that is noted for bytes has to be one that the file had while those bytes were read: one taken before the read
//! says nothing of what was read. Two places where the engine notes such a stamp, each with somebody who writes the file at
//! the moment between the look and the read, or between the step and the look after it. Its own binary, since it takes the
//! place of `open64` and of `rename` for the whole process.
#![allow(missing_docs)]

mod common;

use common::*;
use incremental::drive::End;
use incremental::message::Kept;
use incremental::world::{Stamp, Stamps, digest};
use std::cell::Cell;
use std::collections::BTreeMap;
use std::ffi::{CStr, CString, OsStr, c_char, c_int, c_uint};
use std::fs;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::{MetadataExt, PermissionsExt};
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};
use std::thread::sleep;
use std::time::Duration;

/// Long enough that what was written before has an older time than what comes now, on a clock of 10 ms too.
const MADE: &[u8] = b"made by u";

fn later() {
    sleep(Duration::from_millis(60));
}

/// What a hook does at its moment.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Act {
    /// Nothing: it only notes the call.
    Count,
    /// Makes one more name of the file outside the project, as somebody else: only its time of a change moves.
    Name,
    /// Writes the same bytes into it in place, with its times and its rights put back: only its time of a change moves.
    Same,
    /// Writes other bytes of the same size into it, after a pause, and leaves its times as the write makes them.
    Other,
    /// Writes other bytes of the same size into it, after a pause, and puts its times and rights back.
    OtherTimesBack,
    /// Writes the bytes that the unit made into it in place, with its times and its rights put back.
    Made,
}

/// When a hook acts: at the nth call of its path (the first is 1), or at the first call that comes from within a function
/// whose name has this text.
#[derive(Clone, Copy, Debug)]
enum When {
    Call(usize),
    Within(&'static str),
}

/// One call of the watched path: the stamp of the file right before it, what the hook did, and whether it came from within
/// `Said::is_kept`.
type Seen = (Option<Stamp>, Act, bool);

/// The path that a hook watches, and what it does when.
struct Armed {
    path: CString,
    acts: Vec<(When, Act)>,
    calls: usize,
    seen: Vec<Seen>,
}

static OPEN: Mutex<Option<Armed>> = Mutex::new(None);
static RENAME: Mutex<Option<Armed>> = Mutex::new(None);
/// The tests share the hooks: one at a time.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());
/// The thread of somebody who writes after a rename, until the hook is taken away.
static WRITER: Mutex<Option<std::thread::JoinHandle<()>>> = Mutex::new(None);

thread_local! {
    /// Whether this thread is in a hook: its own calls go on unwatched.
    static IN_HOOK: Cell<bool> = const { Cell::new(false) };
}

fn stamp_of(path: &Path) -> Option<Stamp> {
    let there = fs::symlink_metadata(path).ok()?;
    Some(Stamp {
        file: (there.dev(), there.ino()),
        size: there.size(),
        mode: there.mode(),
        changed: (there.ctime(), there.ctime_nsec()),
        modified: (there.mtime(), there.mtime_nsec()),
    })
}

fn set_mode(path: &Path, mode: u32) {
    fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
}

/// Writes `bytes` into the file at `path` in place, as somebody who gives it the right to write first and its rights back
/// after; with `times_back` he puts its time of a content change back too, so that only its time of a change moves.
fn write_in_place(path: &Path, bytes: &[u8], times_back: bool) {
    let there = fs::metadata(path).unwrap();
    let (modified, mode) = (there.modified().unwrap(), there.permissions().mode());
    set_mode(path, 0o644);
    let mut file = fs::OpenOptions::new().write(true).truncate(true).open(path).unwrap();
    std::io::Write::write_all(&mut file, bytes).unwrap();
    if times_back {
        file.set_modified(modified).unwrap();
    }
    drop(file);
    set_mode(path, mode);
}

/// Does at this call of the watched path what `hook` says, and notes the call.
fn path_text(asked: &CStr) -> String {
    String::from_utf8_lossy(asked.to_bytes()).into_owned()
}

fn at_call(hook: &Mutex<Option<Armed>>, asked: &CStr) {
    if IN_HOOK.get() {
        return;
    }
    let is_watched = hook.lock().unwrap_or_else(PoisonError::into_inner).as_ref().is_some_and(|one| one.path.as_c_str() == asked);
    if !is_watched {
        return;
    }
    IN_HOOK.set(true);
    let path = PathBuf::from(OsStr::from_bytes(asked.to_bytes()));
    // The frames say who called: a test build keeps the names of the functions.
    // The engine reads a file whole in a thread of its own (`world::reading`), so the frames of that read name
    // `world::check` and not who asked for it.
    let frames = std::backtrace::Backtrace::force_capture().to_string();
    let in_check = frames.contains("world::check");
    let names: Vec<&str> = frames
        .lines()
        .filter_map(|line| line.trim().split_once(": ").map(|(_, name)| name))
        .filter(|name| name.starts_with("incremental::"))
        .take(8)
        .collect();
    eprintln!("open of {}: {}", path_text(asked), names.join(" < "));
    let act = {
        let mut hook = hook.lock().unwrap_or_else(PoisonError::into_inner);
        let one = hook.as_mut().expect("watched");
        one.calls += 1;
        let call = one.calls;
        let now = |when: &When| match when {
            When::Call(at) => *at == call,
            When::Within(name) => frames.contains(name),
        };
        let act = one.acts.iter().position(|(when, _)| now(when)).map_or(Act::Count, |at| one.acts.remove(at).1);
        one.seen.push((stamp_of(&path), act, in_check));
        act
    };
    if std::ptr::eq(hook, &RENAME) && act != Act::Count {
        // Somebody else writes, from a thread of his own: where the store holds the file so that nobody may open it for
        // writing, he waits, and the store goes on. Else he is done long before this wait ends.
        let (done, ended) = std::sync::mpsc::channel();
        let writer = std::thread::spawn(move || {
            IN_HOOK.set(true);
            act_on(&path, act);
            let _ = done.send(());
        });
        let _ = ended.recv_timeout(Duration::from_millis(500));
        *WRITER.lock().unwrap_or_else(PoisonError::into_inner) = Some(writer);
    } else {
        act_on(&path, act);
    }
    IN_HOOK.set(false);
}

/// Every `File::open` of this process comes here (the standard library calls `open64`). At the watched path the hook acts
/// first, then the open goes on.
///
/// # Safety
///
/// As `open64`: `path` is a string that ends with a zero.
fn act_on(path: &Path, act: Act) {
    match act {
        Act::Count => {}
        Act::Name => {
            let outside = path.parent().and_then(Path::parent).unwrap_or(Path::new("/tmp"));
            let elsewhere = outside.join(format!("named-elsewhere-{}", std::process::id()));
            let _ = fs::remove_file(&elsewhere);
            fs::hard_link(path, &elsewhere).unwrap();
        }
        Act::Same => {
            let bytes = fs::read(path).unwrap();
            write_in_place(path, &bytes, true);
        }
        Act::Made => write_in_place(path, MADE, true),
        Act::Other | Act::OtherTimesBack => {
            later();
            let size = fs::metadata(path).unwrap().len();
            let other = vec![b'A'; usize::try_from(size).unwrap()];
            write_in_place(path, &other, act == Act::OtherTimesBack);
        }
    }
}

#[unsafe(no_mangle)]
pub unsafe extern "C" fn open64(path: *const c_char, flags: c_int, mode: c_uint) -> c_int {
    // SAFETY: as `open64`, `path` is a string that ends with a zero.
    at_call(&OPEN, unsafe { CStr::from_ptr(path) });
    // SAFETY: the arguments of `open64`, as given.
    let fd = unsafe { libc::syscall(libc::SYS_openat, libc::AT_FDCWD, path, flags, mode) };
    c_int::try_from(fd).unwrap_or(-1)
}

/// Every `fs::rename` of this process comes here. Where the new name is the watched path, the hook acts right after the
/// rename, before the call returns.
///
/// # Safety
///
/// As `rename`: both are strings that end with a zero.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn rename(old: *const c_char, new: *const c_char) -> c_int {
    // SAFETY: the arguments of `rename`, as given.
    let done = unsafe { libc::syscall(libc::SYS_renameat2, libc::AT_FDCWD, old, libc::AT_FDCWD, new, 0) };
    let done = c_int::try_from(done).unwrap_or(-1);
    if done == 0 {
        // SAFETY: as `rename`, `new` is a string that ends with a zero.
        at_call(&RENAME, unsafe { CStr::from_ptr(new) });
    }
    done
}

fn arm(hook: &Mutex<Option<Armed>>, path: &Path, acts: Vec<(When, Act)>) {
    let path = CString::new(path.as_os_str().as_bytes()).unwrap();
    *hook.lock().unwrap_or_else(PoisonError::into_inner) = Some(Armed { path, acts, calls: 0, seen: Vec::new() });
}

/// Ends the watch, and gives each call that the hook saw.
fn disarm(hook: &Mutex<Option<Armed>>) -> Vec<Seen> {
    if let Some(writer) = WRITER.lock().unwrap_or_else(PoisonError::into_inner).take() {
        writer.join().unwrap();
    }
    hook.lock().unwrap_or_else(PoisonError::into_inner).take().map(|one| one.seen).unwrap_or_default()
}

/// Whether what the store keeps for later runs notes anything of a file with this stamp.
fn notes(stamps: &Stamps, stamp: &Stamp) -> bool {
    stamps.files.values().any(|known| known.stamp == *stamp) || stamps.once.values().any(|once| once.stamp == *stamp)
}

/// `u` writes `out`, takes the right to write from it, and gives it a second name outside the project, as a cache's entry
/// has: so the look before its line notes its stamp. The hook watches each open of `out` after the run, and acts.
fn named_output(scratch: &Scratch, acts: Vec<(When, Act)>) -> (BTreeMap<String, End>, Vec<Seen>, Stamps) {
    let out = scratch.path("out");
    let cache = scratch.store_dir().with_file_name("cache");
    let acts = Cell::new(Some(acts));
    let run = |name: &str| {
        fs::create_dir_all(&cache).unwrap();
        fs::write(&out, MADE).unwrap();
        set_mode(&out, 0o444);
        fs::hard_link(&out, cache.join("out")).unwrap();
        // The line of the unit comes later than each time that `out` has now.
        later();
        if let Some(acts) = acts.take() {
            arm(&OPEN, &out, acts);
        }
        with_path(done(name, Vec::new()), "out", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    let seen = disarm(&OPEN);
    (ends, seen, scratch.store().stamps().unwrap())
}

/// (a) At the end of a unit `out` has a time of a change after the unit's line that is not the store's own: somebody made
/// one more name of it. The engine reads `out` whole once more against the digest that the store kept (`world::check` in
/// `Engine::holds_kept`, from `Said::is_kept`), with the look `there` that it took before. Somebody writes the file between
/// that look and the read: the read finds another stamp than `there`, and nothing may be noted for `there`, as nothing was
/// read with it.
///
/// The probe, with no write, shows that the engine notes the stamp that `out` had at that read: a note is kept here at all.
/// After the store's own read of `out` (the first open, where the name is made), the engine reads it twice through
/// `world::check`: first for `Said::changed_holding`, then for `Said::is_kept`, each in a thread of its own.
///
/// The scene: at the first of those reads somebody writes other bytes of the same size with the times and the rights put
/// back, so the look of `Said::is_kept` finds a stamp of a file that holds other bytes than the unit made. Right before the
/// second read he writes the unit's bytes back, the same way. That read finds the digest, with another stamp than the
/// look. Nothing may be noted for the look's stamp: the bytes that it had were never read.
#[test]
fn an_output_written_between_its_look_and_its_read_at_the_end_of_its_unit_is_noted_for_no_stamp_of_before() {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let probe = Scratch::new();
    let (ends, seen, stamps) = named_output(&probe, vec![(When::Call(1), Act::Name)]);
    assert!(matches!(ends["u"], End::Ran(..)), "the probe: {ends:?}");
    let reads: Vec<&Seen> = seen.iter().filter(|(_, _, in_check)| *in_check).collect();
    assert!(
        matches!(reads[..], [_, (Some(stamp), ..), ..] if notes(&stamps, stamp)),
        "UNKNOWN: in the probe the engine did not read `out` twice through `world::check` after the run, or noted no stamp \
         that `out` had at the second read; opens after the run: {seen:?}"
    );
    let scratch = Scratch::new();
    let acts = vec![(When::Call(1), Act::Name), (When::Call(2), Act::OtherTimesBack), (When::Call(3), Act::Made)];
    let (ends, seen, stamps) = named_output(&scratch, acts);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    let [_, (_, Act::OtherTimesBack, true), (Some(looked), Act::Made, true), ..] = seen[..] else {
        panic!("UNKNOWN: the second and third opens of `out` were not the two reads of `world::check`: {seen:?}");
    };
    let after = stamp_of(&scratch.path("out")).unwrap();
    assert_ne!(looked, after, "UNKNOWN: the write before the read moved no stamp: {seen:?}");
    assert_eq!(fs::read(scratch.path("out")).unwrap(), MADE, "UNKNOWN");
    assert!(
        !notes(&stamps, &looked),
        "NOTED FOR A STAMP OF BEFORE THE READ: the engine noted `out` with the unit's bytes for the stamp of its look, when \
         it held other bytes, before somebody wrote the unit's bytes back and the read came: {looked:?}, now {after:?}; \
         opens {seen:?}"
    );
}

/// `u` writes `out`, which its owner may write, so the store copies it into its object and names that `objects/<digest>`.
/// The hook acts right after that rename, in the first run. The output is removed, and a second run puts it back or runs
/// `u`. Gives how the second run ended, what the hook saw, and whether the first run kept the stamp that the object had then.
fn copied_output(scratch: &Scratch, act: Option<Act>) -> (BTreeMap<String, End>, Vec<Seen>, bool) {
    let bytes = "a".repeat(1024);
    let object = scratch.store_dir().join("objects").join(digest(bytes.as_bytes()));
    let armed = Cell::new(act);
    let run = |name: &str| {
        scratch.write("out", &bytes);
        if let Some(act) = armed.take() {
            arm(&RENAME, &object, vec![(When::Call(1), act)]);
        }
        with_path(done(name, Vec::new()), "out", "out")
    };
    let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
    let ends = scratch.drive(&mut plugin);
    let seen = disarm(&RENAME);
    assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
    let stamps = scratch.store().stamps().unwrap();
    let is_noted = stamp_of(&object).is_some_and(|stamp| notes(&stamps, &stamp));
    later();
    fs::remove_file(scratch.path("out")).unwrap();
    (scratch.drive(&mut plugin), seen, is_noted)
}

/// (b) The store writes a file of an output into `scratch/`, renames it to its object, and notes the object as one with the
/// bytes of its digest where nothing but the time of a change moved between the look before the rename and the look after
/// it, within the two clocks around it. Somebody writes other bytes into the object right after the rename and before that
/// look. The object may not be handed out unread then: the next run, in which the output is gone, reads it, finds other
/// bytes, and runs the unit.
///
/// The control: with nothing written, the first run keeps the object's stamp for the next run: a note is kept at all here.
fn object_written_after_its_rename(act: Act) {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let control = Scratch::new();
    let (ends, _, is_noted) = copied_output(&control, None);
    assert!(matches!(ends["u"], End::Restored(_)), "the control: {ends:?}");
    assert!(is_noted, "UNKNOWN: with nothing written, the first run kept no stamp of the new object for the next run here");
    let scratch = Scratch::new();
    let (ends, seen, _) = copied_output(&scratch, Some(act));
    assert!(matches!(seen[..], [(_, done, _)] if done == act), "UNKNOWN: the rename to the object was not seen: {seen:?}");
    let out = scratch.read("out");
    assert!(
        !matches!(ends["u"], End::Restored(_)) && !out.starts_with('A'),
        "WRONG KEEP: the store handed out its object unread with the bytes written right after its rename ({act:?}): `out` \
         begins {:?}, ends {ends:?}",
        &out[..8]
    );
    assert!(matches!(ends["u"], End::Ran(..)), "{act:?}: {ends:?}");
    assert_eq!(out, "a".repeat(1024), "{act:?}");
}

/// The write moves the time of the content: the look after the rename tells it from the store's own move.
#[test]
fn an_object_written_right_after_the_store_renamed_it_is_read_before_it_goes_out() {
    object_written_after_its_rename(Act::Other);
}

/// The write puts the time of the content back, and comes between the two clocks around the rename: only the time of a
/// change moved, within them, as the rename moves it. Only a read tells this one.
#[test]
fn an_object_written_with_its_times_put_back_right_after_the_store_renamed_it_is_read_before_it_goes_out() {
    object_written_after_its_rename(Act::OtherTimesBack);
}

/// (b) through the one way out of the store that reads nothing where the object has the stamp that it was found sound with:
/// `Store::file`, which a later engine uses for the outputs of an older result that are gone (`Before::Path`), and the host
/// for the file of a content. The first run writes the object, and the hook acts right after its rename. A later store, with
/// what the first one kept, is asked for the object's file: it gives none, or one with the bytes of its digest.
///
/// The control: with nothing written, the later store gives the object's file unread, as one found sound by the first run.
fn handed_out_by_file(act: Act) {
    let _alone = ONE_AT_A_TIME.lock().unwrap_or_else(PoisonError::into_inner);
    let given = |scratch: &Scratch, act: Option<Act>| {
        let bytes = "a".repeat(1024);
        let object = scratch.store_dir().join("objects").join(digest(bytes.as_bytes()));
        let armed = Cell::new(act);
        let run = |name: &str| {
            scratch.write("out", &bytes);
            if let Some(act) = armed.take() {
                arm(&RENAME, &object, vec![(When::Call(1), act)]);
            }
            with_path(done(name, Vec::new()), "out", "out")
        };
        let mut plugin = Closures::new(vec![unit("u")], |_, asked| yes(asked), run);
        let ends = scratch.drive(&mut plugin);
        let seen = disarm(&RENAME);
        assert!(matches!(ends["u"], End::Ran(..)), "{ends:?}");
        let mut store = scratch.store();
        let stamps = store.stamps().unwrap();
        let is_noted = stamp_of(&object).is_some_and(|stamp| notes(&stamps, &stamp));
        store.know_checked(&stamps);
        let Some(Kept::Path(_, content)) = store.records("u").first().and_then(|record| record.outputs.get("out")).cloned()
        else {
            panic!("UNKNOWN: `u` has no record with its output `out`");
        };
        arm(&OPEN, &object, Vec::new());
        let file = store.file(&content);
        let opens = disarm(&OPEN).len();
        (seen, is_noted, file.map(|file| fs::read(file).unwrap()), opens)
    };
    let control = Scratch::new();
    let (_, is_noted, file, opens) = given(&control, None);
    assert!(is_noted, "UNKNOWN: with nothing written, the first run kept no stamp of the new object here");
    assert_eq!(
        (file.as_deref(), opens),
        (Some("a".repeat(1024).as_bytes()), 0),
        "UNKNOWN: with nothing written, the later store did not give the object's file unread"
    );
    let scratch = Scratch::new();
    let (seen, _, file, opens) = given(&scratch, Some(act));
    assert!(matches!(seen[..], [(_, done, _)] if done == act), "UNKNOWN: the rename to the object was not seen: {seen:?}");
    assert!(
        file.as_deref().is_none_or(|bytes| bytes == "a".repeat(1024).as_bytes()),
        "WRONG BYTES OUT: the store gave out its object with the bytes written right after its rename ({act:?}), read {opens} \
         times: it begins {:?}",
        file.as_deref().map(|bytes| String::from_utf8_lossy(&bytes[..8]).into_owned())
    );
}

#[test]
fn an_object_written_right_after_the_store_renamed_it_is_not_given_out_by_its_file() {
    handed_out_by_file(Act::Other);
}
