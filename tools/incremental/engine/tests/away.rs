//! The one way the engine takes a thing away from its place or puts another in, without losing what came there after its look
//! ([`incremental::away`]): one rename to a name of its own or one exchange, and the comparison there. This program takes the
//! system calls that it makes, so that a write comes exactly between two of them, the system refuses the rename that does not
//! replace, or the engine is killed by signal 9 at a moment of the move.

use std::ffi::{CStr, OsStr, OsString, c_char, c_int, c_uint, c_void};
use std::fs;
use std::io::ErrorKind;
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::symlink;
use std::os::unix::process::ExitStatusExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Mutex, MutexGuard};
use std::time::{Duration, Instant, SystemTime};

use incremental::away::{self, Expect, Found, Look, Note, Other, Outcome};
use incremental::world::{self, World};

#[derive(Clone, Copy, PartialEq, Debug)]
enum Call {
    /// `renameat2(2)` with these flags.
    Rename(c_uint),
    /// `rename(2)`.
    Move,
    Unlink,
    /// `read(2)` of a file under a name of its own.
    Read,
}

#[derive(Clone, Copy, PartialEq, Debug)]
enum When {
    /// Right before the call.
    Before,
    /// Right after the call did it.
    After,
    /// In place of the call, which fails as where the file system has no such rename.
    Refuse,
}

/// What somebody does with what is at a path.
type Does = fn(&Path);
/// What lay at the place, the step, what somebody does after the kill, what is at the place then, and what is beside it.
type Killed = (Option<&'static str>, &'static str, Does, &'static str, Option<&'static str>);

#[derive(Clone, Copy)]
struct Arm {
    call: Call,
    when: When,
    then: fn(&Path, &Path),
    times: usize,
    fired: usize,
}

static ARMS: Mutex<Vec<Arm>> = Mutex::new(Vec::new());
static TURN: Mutex<()> = Mutex::new(());
const NOREPLACE: Call = Call::Rename(libc::RENAME_NOREPLACE);
const EXCHANGE: Call = Call::Rename(libc::RENAME_EXCHANGE);

fn arm(call: Call, when: When, then: fn(&Path, &Path), times: usize) {
    ARMS.lock().unwrap_or_else(|poisoned| poisoned.into_inner()).push(Arm { call, when, then, times, fired: 0 });
}

fn take(call: Call, when: When) -> Option<fn(&Path, &Path)> {
    let mut arms = ARMS.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
    let arm = arms.iter_mut().find(|arm| arm.call == call && arm.when == when && arm.times > 0)?;
    arm.times -= 1;
    arm.fired += 1;
    Some(arm.then)
}

/// Takes the arms away, and fails where one of them never fired: then the test saw nothing.
fn disarm() {
    let arms: Vec<_> = ARMS.lock().unwrap_or_else(|poisoned| poisoned.into_inner()).drain(..).collect();
    for arm in arms {
        assert!(arm.fired > 0, "UNKNOWN: the hook for {:?} {:?} never fired", arm.when, arm.call);
    }
}

unsafe fn path_of(path: *const c_char) -> PathBuf {
    PathBuf::from(OsStr::from_bytes(unsafe { CStr::from_ptr(path) }.to_bytes()))
}

/// # Safety
/// As `renameat2(2)`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn renameat2(
    old_dir: c_int,
    old: *const c_char,
    new_dir: c_int,
    new: *const c_char,
    flags: c_uint,
) -> c_int {
    let call = Call::Rename(flags);
    let (from, to) = unsafe { (path_of(old), path_of(new)) };
    if take(call, When::Refuse).is_some() {
        unsafe { *libc::__errno_location() = libc::EINVAL };
        return -1;
    }
    if let Some(then) = take(call, When::Before) {
        then(&from, &to);
    }
    let done = unsafe { libc::syscall(libc::SYS_renameat2, old_dir, old, new_dir, new, flags) } as c_int;
    if done == 0
        && let Some(then) = take(call, When::After)
    {
        then(&from, &to);
    }
    done
}

/// # Safety
/// As `rename(2)`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn rename(old: *const c_char, new: *const c_char) -> c_int {
    let (from, to) = unsafe { (path_of(old), path_of(new)) };
    if let Some(then) = take(Call::Move, When::Before) {
        then(&from, &to);
    }
    let done = unsafe { libc::syscall(libc::SYS_renameat2, libc::AT_FDCWD, old, libc::AT_FDCWD, new, 0) } as c_int;
    if done == 0
        && let Some(then) = take(Call::Move, When::After)
    {
        then(&from, &to);
    }
    done
}

/// # Safety
/// As `unlink(2)`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn unlink(path: *const c_char) -> c_int {
    if let Some(then) = take(Call::Unlink, When::Before) {
        let at = unsafe { path_of(path) };
        then(&at, &at);
    }
    unsafe { libc::syscall(libc::SYS_unlinkat, libc::AT_FDCWD, path, 0) as c_int }
}

/// # Safety
/// As `read(2)`. A thread can have files of its own, so it is asked for those.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn read(fd: c_int, buffer: *mut c_void, size: usize) -> isize {
    let done = unsafe { libc::syscall(libc::SYS_read, fd, buffer, size) } as isize;
    if done > 0
        && let Ok(path) = fs::read_link(format!("/proc/thread-self/fd/{fd}"))
        && path.file_name().is_some_and(|name| name.as_bytes().starts_with(b".incremental-"))
        && let Some(then) = take(Call::Read, When::After)
    {
        then(&path, &path);
    }
    done
}

/// Says that this process got to the moment, and waits there to be killed.
fn stop() -> ! {
    if let Some(mark) = std::env::var_os("AWAY_STOP_MARK") {
        let _ = fs::write(mark, b"stopped");
    }
    loop {
        std::thread::sleep(Duration::from_secs(1));
    }
}

struct Scratch {
    root: PathBuf,
    keep: bool,
}

impl Scratch {
    fn new() -> Self {
        static NUMBER: AtomicUsize = AtomicUsize::new(0);
        let name = format!("away-{}-{}", std::process::id(), NUMBER.fetch_add(1, Ordering::Relaxed));
        let root = std::env::temp_dir().join(name);
        let _ = fs::remove_dir_all(&root);
        fs::create_dir_all(root.join("project/out")).expect("scratch");
        fs::create_dir_all(root.join("notes")).expect("scratch");
        Self { root, keep: false }
    }

    fn of_parent() -> Self {
        Self { root: PathBuf::from(std::env::var_os("AWAY_DIR").expect("the directory of the parent")), keep: true }
    }

    fn at(&self, name: &str) -> PathBuf {
        self.root.join("project/out").join(name)
    }

    fn notes(&self) -> PathBuf {
        self.root.join("notes")
    }

    fn take(&self, name: &str, there: &Expect) -> Outcome {
        away::take_away(&self.at(name), &self.notes(), there).expect("take away")
    }

    /// Builds ours under a name of its own and puts it in.
    fn put(&self, name: &str, ours: &str, there: &Expect, other: Other) -> Outcome {
        let private = away::private_name(&self.at(name));
        let note = Note::of(&self.notes(), &private).expect("note");
        fs::write(&private, ours).expect("ours");
        let from = SystemTime::now();
        let outcome = note.put_in(&self.at(name), there, other).expect("put in");
        assert_eq!(outcome.moved.is_some_and(|moved| from <= moved && moved <= SystemTime::now()), outcome.done);
        Outcome { moved: None, ..outcome }
    }

    fn found(&self) -> Vec<Found> {
        away::found(&self.notes(), &self.root.join("project")).expect("found")
    }

    fn notes_left(&self) -> usize {
        fs::read_dir(self.notes()).map_or(0, |entries| entries.count())
    }

    /// The names of what is in the directory of the outputs.
    fn names(&self) -> Vec<String> {
        let mut names: Vec<_> = fs::read_dir(self.at(""))
            .expect("out")
            .map(|entry| entry.expect("out").file_name().to_string_lossy().into_owned())
            .collect();
        names.sort();
        names
    }

    /// Nothing else is left, under a name of its own or as a note.
    fn holds_only(&self, names: &[&str]) {
        assert_eq!((self.names(), self.notes_left()), (names.iter().map(|name| (*name).to_owned()).collect(), 0));
    }
}

impl Drop for Scratch {
    fn drop(&mut self) {
        if !self.keep {
            let _ = fs::remove_dir_all(&self.root);
        }
    }
}

fn turn() -> MutexGuard<'static, ()> {
    let turn = TURN.lock().unwrap_or_else(|poisoned| poisoned.into_inner());
    ARMS.lock().unwrap_or_else(|poisoned| poisoned.into_inner()).clear();
    turn
}

/// It went, or ours is in.
const DONE: Outcome = Outcome { done: true, beside: None, moved: None };
/// It is at its place as before.
const NOT_DONE: Outcome = Outcome { done: false, beside: None, moved: None };

fn text(path: &Path) -> String {
    fs::read_to_string(path).unwrap_or_else(|error| format!("<{error}>"))
}

fn by_content(text: &str) -> Expect {
    Expect { look: None, content: Some(world::digest(text.as_bytes())) }
}

fn content_at(path: &Path) -> String {
    world::content(path, &mut |object| object.digest()).expect("the content")
}

/// By a look alone.
fn by_look(at: &Path) -> Expect {
    Expect { look: Look::at(at).expect("look"), content: None }
}

/// As the engine gives it: a look under whose stamps the content was read.
fn by_both(at: &Path) -> Expect {
    Expect { content: Some(content_at(at)), ..by_look(at) }
}

fn dir_as_left(at: &Path) {
    fs::create_dir_all(at.join("sub")).expect("dir");
    fs::write(at.join("a"), "A").expect("a");
    fs::write(at.join("sub/b"), "B").expect("b");
}

/// Writes as many bytes as are there, and sets the time of the last write back.
fn writes_and_sets_back(at: &Path, text: &str) {
    let before = fs::metadata(at).expect("before");
    // The clock of the file system moves in this time.
    std::thread::sleep(Duration::from_millis(20));
    fs::write(at, text).expect("in place");
    let modified = before.modified().expect("time");
    fs::File::options().write(true).open(at).and_then(|file| file.set_modified(modified)).expect("time back");
    let after = fs::metadata(at).expect("after");
    assert_eq!((after.len(), after.modified().ok()), (before.len(), before.modified().ok()), "UNKNOWN: another look");
}

// What somebody does right before or after a call, which gets the two paths of the call.
fn person_writes(at: &Path, _: &Path) {
    let _ = fs::write(at, "PERSON");
}

fn newcomer_at_from(from: &Path, _: &Path) {
    let _ = fs::write(from, "NEWCOMER");
}

fn newcomer_at_to(_: &Path, to: &Path) {
    let _ = fs::write(to, "NEWCOMER");
}

fn edits_ours(_: &Path, at: &Path) {
    let _ = fs::write(at, "EDITED");
}

fn came_into_sub(from: &Path, _: &Path) {
    let _ = fs::write(from.join("sub/came"), "CAME");
}

/// By another file with that name, as most editors save.
fn saves_the_next_one(path: &Path, _: &Path) {
    let _ = fs::write(path.with_file_name("save.tmp"), "PERSON");
    let _ = fs::rename(path.with_file_name("save.tmp"), path.with_file_name("b"));
}

fn came_beside(path: &Path, _: &Path) {
    let _ = fs::write(path.with_file_name("came"), "CAME");
}

fn link_leads_elsewhere(from: &Path, _: &Path) {
    let other = from.with_file_name("other-link");
    let _ = symlink("elsewhere", &other);
    let _ = fs::rename(&other, from);
}

fn stops(_: &Path, _: &Path) {
    stop();
}

#[test]
fn what_is_as_it_was_left_goes_by_its_look_and_by_its_content() {
    let _turn = turn();
    let scratch = Scratch::new();
    let kinds: [(&str, Does); 2] =
        [("a file", |at| fs::write(at, "AS LEFT").expect("p")), ("a directory", dir_as_left)];
    for (kind, makes) in kinds {
        for expect in [by_look, by_both, |at: &Path| Expect { look: None, ..by_both(at) }] {
            makes(&scratch.at("p"));
            let there = expect(&scratch.at("p"));
            assert_eq!(scratch.take("p", &there), DONE, "{kind}, {there:?}");
            scratch.holds_only(&[]);
            makes(&scratch.at("p"));
            let there = expect(&scratch.at("p"));
            assert_eq!(scratch.put("p", "NEW", &there, Other::Beside), DONE, "{kind}, {there:?}");
            assert_eq!(text(&scratch.at("p")), "NEW");
            scratch.holds_only(&["p"]);
            fs::remove_file(scratch.at("p")).expect("the next one");
        }
    }
}

/// The content that is given here is a wrong one, so what goes was not read. Without the look it stays.
#[test]
fn what_still_has_the_stamps_under_which_it_was_read_goes_unread() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("p");
    let kinds: [(&str, Does); 3] = [
        ("a file", |at| fs::write(at, "OLD").expect("old")),
        ("a directory", dir_as_left),
        ("a link", |at| symlink("somewhere", at).expect("link")),
    ];
    for (kind, makes) in kinds {
        makes(&at);
        assert_eq!(scratch.take("p", &by_content("wrong")), NOT_DONE, "{kind}: read");
        let there = Expect { look: Look::at(&at).expect("look"), ..by_content("wrong") };
        assert_eq!(scratch.take("p", &there), DONE, "{kind}: taken away unread");
        makes(&at);
        let there = Expect { look: Look::at(&at).expect("look"), ..by_content("wrong") };
        assert_eq!(scratch.put("p", "NEW", &there, Other::Beside), DONE, "{kind}: replaced unread");
        fs::remove_file(&at).expect("the next one");
    }
    scratch.holds_only(&[]);
}

/// A file that was written right before the look can be written once more and keep its stamp, since the clock of the file system goes
/// by ticks. So a look is given only where the next write has another stamp.
#[test]
fn a_look_right_after_a_write_is_none_by_which_a_file_goes_unread() {
    let _turn = turn();
    let scratch = Scratch::new();
    let world = World::new(scratch.root.join("project"));
    dir_as_left(&scratch.at("d"));
    for (name, written) in [("p", "p"), ("d", "d/a")] {
        let (at, written) = (scratch.at(name), scratch.at(written));
        for turn in 0..300 {
            fs::write(&written, "OLD").expect("ours");
            let stands = world.stands(&at);
            fs::write(&written, "HIS").expect("his");
            if let Some(look) = stands.look {
                let now = Look::at(&at).expect("a look");
                assert_ne!(now, Some(look), "LOST FILE: {name} would go unread by this look, in turn {turn}");
            }
        }
        // Some systems give each change after a look a time of its own. Somebody who has it open can write at any time everywhere.
        let held = fs::File::options().write(true).open(&written).expect("to write");
        let stands = world.stands(&at);
        assert_eq!(
            stands.look, None,
            "LOST FILE: {name}, which somebody has open for writing, would go unread by this look"
        );
        drop(held);
        std::thread::sleep(Duration::from_millis(50));
        assert_eq!(world.stands(&at), by_both(&at), "{name}, later");
    }
    assert_eq!(world.stands(&scratch.at("nothing")), Expect::default());
}

/// Another stamp says only that it has to be read.
#[test]
fn what_was_only_touched_goes_by_its_content() {
    let _turn = turn();
    let scratch = Scratch::new();
    fs::write(scratch.at("p"), "OLD").expect("old");
    dir_as_left(&scratch.at("d"));
    for (name, touched) in [("p", "p"), ("d", "d/a")] {
        let there = by_both(&scratch.at(name));
        let file = fs::File::options().write(true).open(scratch.at(touched)).expect("open");
        file.set_modified(SystemTime::UNIX_EPOCH).expect("touch");
        drop(file);
        assert_eq!(scratch.take(name, &there), DONE, "{touched}");
    }
    scratch.holds_only(&[]);
}

/// The time of a change of the file tells it, which nobody can set back. The look right before the move compares that too, and
/// in a directory the one after it.
#[test]
fn a_write_whose_time_was_set_back_is_somebody_s() {
    let _turn = turn();
    let scratch = Scratch::new();
    fs::write(scratch.at("p"), "OLD1").expect("old");
    let there = by_both(&scratch.at("p"));
    writes_and_sets_back(&scratch.at("p"), "OLD2");
    let outcome = scratch.put("p", "NEW", &there, Other::Beside);
    assert_eq!(text(&scratch.at("p.saved-1")), "OLD2", "LOST FILE: a write whose time was set back");
    assert_eq!((text(&scratch.at("p")), outcome.beside), ("NEW".to_owned(), Some(scratch.at("p.saved-1"))));
    dir_as_left(&scratch.at("d"));
    let there = by_both(&scratch.at("d"));
    writes_and_sets_back(&scratch.at("d/sub/b"), "C");
    assert_eq!(scratch.take("d", &there), NOT_DONE);
    assert_eq!(text(&scratch.at("d/sub/b")), "C", "LOST FILE: a write whose time was set back, in a directory");
    scratch.holds_only(&["d", "p", "p.saved-1"]);
}

#[test]
fn what_is_saved_right_before_it_is_taken_away_is_back_at_its_place() {
    let _turn = turn();
    for expect in [by_look, by_both, |at: &Path| Expect { look: None, ..by_both(at) }] {
        let scratch = Scratch::new();
        fs::write(scratch.at("p"), "OLD").expect("old");
        dir_as_left(&scratch.at("d"));
        let cases =
            [("p", person_writes as fn(&Path, &Path), "p", "PERSON"), ("d", came_into_sub, "d/sub/came", "CAME")];
        for (name, person, saved, says) in cases {
            let there = expect(&scratch.at(name));
            arm(Call::Move, When::Before, person, 1);
            let outcome = scratch.take(name, &there);
            disarm();
            assert_eq!(text(&scratch.at(saved)), says, "LOST FILE: {saved}");
            assert_eq!(outcome, NOT_DONE, "{saved}");
        }
        assert_eq!((text(&scratch.at("d/a")), text(&scratch.at("d/sub/b"))), ("A".to_owned(), "B".to_owned()));
        scratch.holds_only(&["d", "p"]);
    }
}

#[test]
fn what_is_saved_right_before_it_is_taken_away_lies_beside_where_another_came_to_its_place() {
    let _turn = turn();
    let scratch = Scratch::new();
    fs::write(scratch.at("p"), "OLD").expect("old");
    fs::write(scratch.at("p.saved-1"), "AN OLDER ONE").expect("older");
    arm(Call::Move, When::Before, person_writes, 1);
    arm(Call::Move, When::After, newcomer_at_from, 1);
    let outcome = scratch.take("p", &by_both(&scratch.at("p")));
    disarm();
    assert_eq!(text(&scratch.at("p")), "NEWCOMER", "LOST FILE: what came to the place meanwhile is not there");
    assert_eq!(text(&scratch.at("p.saved-1")), "AN OLDER ONE", "LOST FILE: a saved one was replaced");
    assert_eq!(text(&scratch.at("p.saved-2")), "PERSON", "LOST FILE: what somebody wrote is not beside its place");
    assert_eq!(outcome, Outcome { done: false, beside: Some(scratch.at("p.saved-2")), moved: None });
    scratch.holds_only(&["p", "p.saved-1", "p.saved-2"]);
}

/// Between the two the caller asks whose it is.
#[test]
fn what_was_set_aside_goes_or_comes_back_as_the_caller_decides() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, there) = (scratch.at("p"), by_content("OLD"));
    for (is, goes, outcome) in [("OLD", true, DONE), ("OLD", false, NOT_DONE), ("PERSON", true, NOT_DONE)] {
        fs::write(&at, is).expect("p");
        let aside = away::set_aside(&at, &scratch.notes(), there.clone()).expect("aside");
        assert_eq!((text(aside.path()), Look::at(&at).expect("look")), (is.to_owned(), None));
        assert_eq!(if goes { aside.take_away().expect("goes") } else { aside.back() }, outcome, "{is}");
        scratch.holds_only(if outcome.done { &[] } else { &["p"] });
    }
    // The caller ended before it decided.
    drop(away::set_aside(&at, &scratch.notes(), there.clone()).expect("aside"));
    assert_eq!(scratch.found(), [Found { at: at.clone(), beside: None }]);
    assert_eq!(text(&at), "PERSON", "LOST FILE: what was set aside");
    assert!(away::set_aside(&scratch.at("nothing"), &scratch.notes(), there).is_err());
    scratch.holds_only(&["p"]);
}

#[test]
fn a_file_put_into_a_directory_while_it_goes_brings_what_is_left_back() {
    let _turn = turn();
    let scratch = Scratch::new();
    dir_as_left(&scratch.at("d"));
    let there = by_look(&scratch.at("d"));
    arm(Call::Unlink, When::Before, came_beside, 1);
    let refused = away::take_away(&scratch.at("d"), &scratch.notes(), &there).unwrap_err();
    disarm();
    assert_eq!(text(&scratch.at("d/came")), "CAME", "LOST FILE: what somebody put into the directory while it went");
    assert_eq!(refused.kind(), ErrorKind::DirectoryNotEmpty);
    scratch.holds_only(&["d"]);
}

/// A program that works in the directory still finds the files there by their names after it was moved.
#[test]
fn a_file_saved_in_a_directory_while_it_goes_stays_with_all_that_is_left() {
    let _turn = turn();
    for expect in [by_look, by_both, |at: &Path| Expect { look: None, ..by_both(at) }] {
        let scratch = Scratch::new();
        fs::create_dir(scratch.at("d")).expect("d");
        ["a", "b", "c"].iter().for_each(|name| fs::write(scratch.at("d").join(name), "AS LEFT").expect("file"));
        let there = expect(&scratch.at("d"));
        // As `a` goes, `b` was looked at with the whole directory already.
        arm(Call::Unlink, When::Before, saves_the_next_one, 1);
        let refused = away::take_away(&scratch.at("d"), &scratch.notes(), &there).unwrap_err();
        disarm();
        assert_eq!(text(&scratch.at("d/b")), "PERSON", "LOST FILE: what somebody saved in the directory while it went");
        assert_eq!((text(&scratch.at("d/c")), Look::at(&scratch.at("d/a")).expect("a")), ("AS LEFT".to_owned(), None));
        assert!(refused.to_string().contains("somebody changed b in it"), "{refused}");
        scratch.holds_only(&["d"]);
        // The same as ours comes in for it: what is left of it lies beside.
        fs::write(scratch.at("d/a"), "AS LEFT").expect("a");
        let there = expect(&scratch.at("d"));
        arm(Call::Unlink, When::Before, saves_the_next_one, 1);
        let outcome = scratch.put("d", "NEW", &there, Other::Beside);
        disarm();
        assert_eq!(
            text(&scratch.at("d.saved-1/b")),
            "PERSON",
            "LOST FILE: what somebody saved in the directory while it went"
        );
        assert_eq!(outcome, Outcome { done: true, beside: Some(scratch.at("d.saved-1")), moved: None });
        scratch.holds_only(&["d", "d.saved-1"]);
    }
}

/// As one name of a file goes, the time of its last change moves by that, and its other names are still as they were left.
#[test]
fn a_directory_with_two_names_of_one_file_goes_whole() {
    let _turn = turn();
    let scratch = Scratch::new();
    dir_as_left(&scratch.at("d"));
    fs::hard_link(scratch.at("d/a"), scratch.at("d/sub/a")).expect("a second name");
    fs::hard_link(scratch.at("d/a"), scratch.at("d/z")).expect("a third name");
    std::thread::sleep(Duration::from_millis(50));
    assert_eq!(scratch.take("d", &by_look(&scratch.at("d"))), DONE);
    scratch.holds_only(&[]);
}

#[test]
fn a_link_goes_as_it_was_left_and_is_back_where_it_leads_elsewhere() {
    let _turn = turn();
    let scratch = Scratch::new();
    let there = Expect { look: None, content: Some(world::link_content(b"target")) };
    symlink("target", scratch.at("l")).expect("link");
    assert_eq!(scratch.take("l", &there), DONE);
    scratch.holds_only(&[]);
    symlink("target", scratch.at("l")).expect("link");
    arm(Call::Move, When::Before, link_leads_elsewhere, 1);
    let outcome = scratch.take("l", &there);
    disarm();
    assert_eq!(fs::read_link(scratch.at("l")).ok(), Some(PathBuf::from("elsewhere")), "LOST FILE: somebody's link");
    assert_eq!(outcome, NOT_DONE);
    // One to a file with the content that was expected is somebody's too.
    fs::write(scratch.at("same"), "OLD").expect("same");
    symlink("same", scratch.at("m")).expect("link");
    assert_eq!(scratch.take("m", &by_content("OLD")), NOT_DONE);
    scratch.holds_only(&["l", "m", "same"]);
}

/// By a program that has it open since before it was moved, or that listed the directory.
#[test]
fn what_is_written_while_the_engine_reads_it_is_somebody_s() {
    let _turn = turn();
    let scratch = Scratch::new();
    fs::write(scratch.at("p"), "OLD").expect("old");
    std::thread::sleep(Duration::from_millis(50));
    // As long as the old text, so that the engine reads all of that and nothing of this.
    let writes = |at: &Path, _: &Path| fs::write(at, "HIS").expect("his");
    arm(Call::Read, When::After, writes, 1);
    let outcome = scratch.take("p", &by_content("OLD"));
    disarm();
    assert_eq!(text(&scratch.at("p")), "HIS", "LOST FILE: what was written while the engine read the file");
    assert_eq!(outcome, NOT_DONE);
}

#[test]
fn a_file_held_open_for_writing_does_not_go_by_its_content() {
    let _turn = turn();
    let scratch = Scratch::new();
    fs::write(scratch.at("p"), "AS LEFT").expect("p");
    let mut held = fs::File::options().append(true).open(scratch.at("p")).expect("held");
    let outcome = scratch.take("p", &by_content("AS LEFT"));
    std::io::Write::write_all(&mut held, b" AND MORE").expect("write");
    assert_eq!(text(&scratch.at("p")), "AS LEFT AND MORE", "LOST FILE: what a program wrote that held the file open");
    assert_eq!(outcome, NOT_DONE);
}

#[test]
fn ours_comes_in_where_nothing_was_and_what_came_meanwhile_lies_beside() {
    let _turn = turn();
    let scratch = Scratch::new();
    assert_eq!(scratch.put("p", "NEW", &Expect::default(), Other::Beside), DONE);
    scratch.holds_only(&["p"]);
    fs::remove_file(scratch.at("p")).expect("again");
    arm(NOREPLACE, When::Before, newcomer_at_to, 1);
    let outcome = scratch.put("p", "NEW", &Expect::default(), Other::Beside);
    disarm();
    assert_eq!(text(&scratch.at("p.saved-1")), "NEWCOMER", "LOST FILE: what came to the place after the look");
    assert_eq!(text(&scratch.at("p")), "NEW");
    assert_eq!(outcome, Outcome { done: true, beside: Some(scratch.at("p.saved-1")), moved: None });
    scratch.holds_only(&["p", "p.saved-1"]);
}

#[test]
fn what_is_saved_over_the_old_output_after_the_look_lies_beside_ours() {
    let _turn = turn();
    for expect in [by_look, by_both, |at: &Path| Expect { look: None, ..by_both(at) }] {
        let scratch = Scratch::new();
        fs::write(scratch.at("p"), "OLD").expect("old");
        let there = expect(&scratch.at("p"));
        // In place, between the look right before the exchange and the exchange.
        arm(EXCHANGE, When::Before, edits_ours, 1);
        let outcome = scratch.put("p", "NEW", &there, Other::Beside);
        disarm();
        assert_eq!(text(&scratch.at("p.saved-1")), "EDITED", "LOST FILE: what somebody saved at the output's path");
        assert_eq!((text(&scratch.at("p")), outcome.done), ("NEW".to_owned(), true));
        // By another file with this name, before that look.
        let there = expect(&scratch.at("p"));
        fs::write(scratch.at("tmp"), "PERSON").expect("person");
        fs::rename(scratch.at("tmp"), scratch.at("p")).expect("save");
        let outcome = scratch.put("p", "NEW 2", &there, Other::Beside);
        assert_eq!(text(&scratch.at("p.saved-2")), "PERSON", "LOST FILE: what somebody saved at the output's path");
        assert_eq!(outcome, Outcome { done: true, beside: Some(scratch.at("p.saved-2")), moved: None });
        scratch.holds_only(&["p", "p.saved-1", "p.saved-2"]);
    }
}

#[test]
fn a_file_of_the_person_s_own_comes_back_and_ours_goes() {
    let _turn = turn();
    let scratch = Scratch::new();
    let ours = world::digest(b"NEW");
    fs::write(scratch.at("p"), "PERSON").expect("person");
    assert_eq!(scratch.put("p", "NEW", &by_content("MADE"), Other::Back(&ours)), NOT_DONE);
    assert_eq!(text(&scratch.at("p")), "PERSON", "LOST FILE: somebody's file is not back at its place");
    scratch.holds_only(&["p"]);
    // Somebody writes into ours before that comes back.
    arm(EXCHANGE, When::After, edits_ours, 1);
    let outcome = scratch.put("p", "NEW", &by_content("MADE"), Other::Back(&ours));
    disarm();
    assert_eq!(text(&scratch.at("p")), "PERSON", "LOST FILE: somebody's file is not back at its place");
    assert_eq!(text(&scratch.at("p.saved-1")), "EDITED", "LOST FILE: what somebody wrote into ours");
    assert_eq!(outcome, Outcome { done: false, beside: Some(scratch.at("p.saved-1")), moved: None });
    scratch.holds_only(&["p", "p.saved-1"]);
}

/// As on a full disk. The caller must not take what is at the place for the person's own file.
#[test]
fn where_a_person_s_file_can_not_come_back_the_outcome_says_that_ours_is_at_the_place() {
    let _turn = turn();
    let scratch = Scratch::new();
    let ours = world::digest(b"NEW");
    fs::write(scratch.at("p"), "PERSON").expect("person");
    // The first exchange does it, and the one back is refused.
    let only_once = |_: &Path, _: &Path| arm(EXCHANGE, When::Refuse, |_, _| {}, 1);
    arm(EXCHANGE, When::After, only_once, 1);
    let outcome = scratch.put("p", "NEW", &by_content("MADE"), Other::Back(&ours));
    disarm();
    assert_eq!(text(&scratch.at("p.saved-1")), "PERSON", "LOST FILE: somebody's file");
    assert_eq!(text(&scratch.at("p")), "NEW");
    assert_eq!(outcome, Outcome { done: true, beside: Some(scratch.at("p.saved-1")), moved: None });
    scratch.holds_only(&["p", "p.saved-1"]);
    // Somebody took ours away meanwhile, so his is back.
    fs::rename(scratch.at("p.saved-1"), scratch.at("p")).expect("again");
    arm(EXCHANGE, When::After, |_, at| fs::remove_file(at).expect("ours"), 1);
    assert_eq!(scratch.put("p", "NEW", &by_content("MADE"), Other::Back(&ours)), NOT_DONE);
    disarm();
    assert_eq!(text(&scratch.at("p")), "PERSON", "LOST FILE: somebody's file");
    scratch.holds_only(&["p"]);
}

#[test]
fn where_the_system_has_no_such_rename_only_what_is_as_expected_goes() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, saved, ours) = (scratch.at("p"), scratch.at("p.saved-1"), world::digest(b"NEW"));
    arm(NOREPLACE, When::Refuse, |_, _| {}, usize::MAX);
    arm(EXCHANGE, When::Refuse, |_, _| {}, usize::MAX);
    fs::write(&at, "OLD").expect("old");
    assert_eq!(scratch.take("p", &by_content("OLD")), DONE);
    scratch.holds_only(&[]);
    fs::write(&at, "PERSON").expect("person");
    assert_eq!(scratch.take("p", &by_content("OLD")), NOT_DONE);
    assert_eq!(text(&at), "PERSON", "LOST FILE: taken away");
    assert_eq!(scratch.put("p", "NEW", &by_content("OLD"), Other::Back(&ours)), NOT_DONE);
    assert_eq!(text(&at), "PERSON", "LOST FILE: replaced, and not back");
    scratch.holds_only(&["p"]);
    assert_eq!(
        scratch.put("p", "NEW", &by_content("OLD"), Other::Beside),
        Outcome { done: true, beside: Some(saved.clone()), moved: None }
    );
    assert_eq!((text(&at), text(&saved)), ("NEW".to_owned(), "PERSON".to_owned()), "LOST FILE: replaced");
    assert_eq!(scratch.put("p", "NEW 2", &by_content("NEW"), Other::Beside), DONE);
    assert_eq!(text(&at), "NEW 2");
    scratch.holds_only(&["p", "p.saved-1"]);
    // Something comes to the place while nothing is there.
    arm(Call::Move, When::After, newcomer_at_from, 1);
    let private = away::private_name(&at);
    let note = Note::of(&scratch.notes(), &private).expect("note");
    fs::write(&private, "NEW 3").expect("ours");
    assert!(note.put_in(&at, &by_content("NEW 2"), Other::Beside).is_err());
    disarm();
    assert_eq!(text(&at), "NEWCOMER", "LOST FILE: what came to the place");
    scratch.holds_only(&["p", "p.saved-1"]);
    // A directory comes to its place, and to one that is taken it doesn't.
    arm(NOREPLACE, When::Refuse, |_, _| {}, usize::MAX);
    dir_as_left(&scratch.at("d"));
    fs::create_dir(scratch.at("e")).expect("e");
    assert_eq!(scratch.take("d", &by_content("OLD")), NOT_DONE);
    assert_eq!(text(&scratch.at("d/sub/b")), "B", "LOST FILE: in a directory");
    arm(Call::Move, When::After, |from, _| fs::create_dir(from).expect("d"), 1);
    assert_eq!(
        scratch.take("d", &by_content("OLD")),
        Outcome { done: false, beside: Some(scratch.at("d.saved-1")), moved: None }
    );
    disarm();
    assert_eq!(text(&scratch.at("d.saved-1/sub/b")), "B", "LOST FILE: in a directory");
}

/// Runs a step in another process of this program, kills that by signal 9 where it stops, and gives what the next engine found.
fn killed(scratch: &Scratch, step: &str, then: impl FnOnce()) -> Vec<Found> {
    let mark = scratch.root.join("stopped");
    let _ = fs::remove_file(&mark);
    let mut child = Command::new(std::env::current_exe().expect("this program"))
        .args(["child", "--exact", "--nocapture", "--test-threads=1"])
        .env("AWAY_CHILD", step)
        .env("AWAY_DIR", &scratch.root)
        .env("AWAY_STOP_MARK", &mark)
        .spawn()
        .expect("the child");
    let start = Instant::now();
    while !mark.exists() {
        if let Ok(Some(status)) = child.try_wait() {
            panic!("UNKNOWN: the child ended ({status}) before it got to the moment: the hook never fired");
        }
        if start.elapsed() > Duration::from_secs(120) {
            let _ = child.kill();
            panic!("UNKNOWN: the child did not get to the moment in 120 s: the hook never fired");
        }
        std::thread::sleep(Duration::from_millis(10));
    }
    let while_it_lives = (scratch.found(), scratch.notes_left());
    child.kill().expect("kill");
    let status = child.wait().expect("wait");
    assert_eq!(status.signal(), Some(libc::SIGKILL), "the child was not killed by signal 9: {status}");
    assert_eq!(while_it_lives, (Vec::new(), 1), "{step}: a living engine's note stays");
    then();
    let found = scratch.found();
    assert_eq!((scratch.found(), scratch.notes_left()), (Vec::new(), 0), "{step}: it is found once");
    assert!(!scratch.names().iter().any(|name| name.contains(".incremental-")), "{step}: {:?}", scratch.names());
    found
}

/// The step that [`killed`] runs in another process.
#[test]
fn child() {
    let Some(step) = std::env::var_os("AWAY_CHILD") else { return };
    let scratch = Scratch::of_parent();
    let (there, person_s) = (by_content("OLD"), by_content("MADE"));
    let ours = world::digest(b"NEW");
    match step.to_str().expect("a step") {
        "take" => {
            arm(Call::Move, When::After, stops, 1);
            scratch.take("p", &there);
        }
        "half" => {
            let private = away::private_name(&scratch.at("p"));
            let _note = Note::of(&scratch.notes(), &private).expect("note");
            fs::write(&private, "NE").expect("a half of it");
            stop();
        }
        "ours is whole" => {
            arm(NOREPLACE, When::Before, stops, 1);
            scratch.put("p", "NEW", &there, Other::Beside);
        }
        "before the swap" => {
            arm(EXCHANGE, When::Before, stops, 1);
            scratch.put("p", "NEW", &there, Other::Beside);
        }
        "swap" => {
            arm(EXCHANGE, When::After, stops, 1);
            scratch.put("p", "NEW", &there, Other::Beside);
        }
        "swap, back" => {
            arm(EXCHANGE, When::After, stops, 1);
            scratch.put("p", "NEW", &person_s, Other::Back(&ours));
        }
        "swapped back" => {
            arm(EXCHANGE, When::After, |_, at| fs::write(at, "LATER").expect("later"), 1);
            arm(EXCHANGE, When::After, stops, 1);
            scratch.put("p", "NEW", &person_s, Other::Back(&ours));
        }
        step => panic!("no such step: {step}"),
    }
}

/// Nobody can tell then what it is. Where its place is free it comes back there.
#[test]
fn what_a_killed_engine_left_is_at_its_place_or_beside_it_and_ours_or_a_half_is_gone() {
    let _turn = turn();
    let nobody: Does = |_| {};
    let removed: Does = |at| fs::remove_file(at).expect("p");
    let newcomer: Does = |at| fs::write(at, "NEWCOMER").expect("p");
    let cases: [Killed; 12] = [
        (Some("OLD"), "take", nobody, "OLD", None),
        (Some("PERSON"), "take", nobody, "PERSON", None),
        (Some("OLD"), "take", newcomer, "NEWCOMER", Some("OLD")),
        (Some("OLD"), "half", nobody, "OLD", None),
        (Some("OLD"), "ours is whole", nobody, "OLD", None),
        (Some("OLD"), "before the swap", nobody, "OLD", None),
        (Some("OLD"), "before the swap", newcomer, "NEWCOMER", None),
        (Some("OLD"), "swap", nobody, "NEW", Some("OLD")),
        (Some("PERSON"), "swap", nobody, "NEW", Some("PERSON")),
        (Some("PERSON"), "swap", removed, "PERSON", None),
        (Some("PERSON"), "swap, back", nobody, "NEW", Some("PERSON")),
        // He wrote into ours while it was at the place.
        (Some("PERSON"), "swapped back", nobody, "PERSON", Some("LATER")),
    ];
    for (lay, step, then, is, beside) in cases {
        let scratch = Scratch::new();
        let (at, saved) = (scratch.at("p"), scratch.at("p.saved-1"));
        if let Some(lay) = lay {
            fs::write(&at, lay).expect("p");
        }
        let found = killed(&scratch, step, || then(&at));
        let case = format!("{lay:?}, {step}");
        assert_eq!((text(&at).as_str(), beside), (is, beside.map(|_| text(&saved)).as_deref()), "LOST FILE: {case}");
        let beside = beside.map(|_| saved);
        scratch.holds_only(if beside.is_some() { &["p", "p.saved-1"] } else { &["p"] });
        let says = if ["half", "ours is whole", "before the swap"].contains(&step) {
            Vec::new()
        } else {
            vec![Found { at, beside }]
        };
        assert_eq!(found, says, "{case}");
    }
}

#[test]
fn a_whole_directory_that_a_killed_engine_left_is_at_its_place_or_beside_it() {
    let _turn = turn();
    for (step, at) in [("take", "p"), ("swap", "p.saved-1")] {
        let scratch = Scratch::new();
        dir_as_left(&scratch.at("p"));
        assert_eq!(killed(&scratch, step, || {}).len(), 1, "{step}");
        let texts = (text(&scratch.at(at).join("a")), text(&scratch.at(at).join("sub/b")));
        assert_eq!(texts, ("A".to_owned(), "B".to_owned()), "LOST FILE: {step}");
    }
}

/// Only a thing that is gone is gone. Where the look at it fails in another way, its note is all that still names it.
#[test]
fn what_can_not_be_looked_at_after_a_kill_keeps_its_note() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (dir, moved) = (scratch.at("d"), scratch.at("moved"));
    let (private, at) = (dir.join(".incremental-1-2"), dir.join("p"));
    fs::create_dir(&dir).expect("dir");
    fs::write(&private, "PERSON").expect("his");
    let says = [private.as_os_str().as_bytes(), b"\0", at.as_os_str().as_bytes(), b"\0\0"].concat();
    fs::write(scratch.notes().join(world::digest(private.as_os_str().as_bytes())), says).expect("note");
    // A link that leads to itself: no look gets through it, whoever looks.
    fs::rename(&dir, &moved).expect("away");
    symlink("d", &dir).expect("link");
    assert_eq!((scratch.found(), scratch.notes_left()), (Vec::new(), 1), "LOST FILE: no note names it any more");
    fs::remove_file(&dir).expect("link");
    fs::rename(&moved, &dir).expect("back");
    assert_eq!(scratch.found(), [Found { at: at.clone(), beside: None }]);
    assert_eq!((text(&at).as_str(), scratch.notes_left()), ("PERSON", 0));
}

/// What is left of a path can be the name of another thing, which goes as a half by it.
#[test]
fn a_note_that_was_cut_short_says_nothing_of_another_thing() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (whole, other) = (scratch.at(".incremental-1-45"), scratch.at(".incremental-1-4"));
    fs::write(&other, "ANOTHER").expect("another");
    let note = scratch.notes().join(world::digest(whole.as_os_str().as_bytes()));
    fs::write(&note, other.as_os_str().as_bytes()).expect("note");
    assert_eq!(
        (scratch.found(), text(&other).as_str()),
        (Vec::new(), "ANOTHER"),
        "LOST FILE: by a note of another one"
    );
    // With its whole path it is a note of a half.
    fs::write(&whole, "HA").expect("half");
    fs::write(&note, whole.as_os_str().as_bytes()).expect("note");
    assert_eq!(scratch.found(), Vec::new());
    scratch.holds_only(&[".incremental-1-4"]);
}

/// The note of an older engine is that of a half. That engine takes all that is in a note for one path: it has to leave what a
/// note of this one says alone, once it can be somebody's.
#[test]
fn the_notes_of_an_older_engine_and_of_this_one() {
    let _turn = turn();
    let scratch = Scratch::new();
    let half = scratch.at(".p.incremental-1-2");
    fs::write(&half, "HA").expect("half");
    let note = |half: &Path| scratch.notes().join(world::digest(half.as_os_str().as_bytes()));
    fs::write(note(&half), half.as_os_str().as_bytes()).expect("note");
    // This one is of another project.
    let elsewhere = scratch.root.join("elsewhere/.p.incremental-1-2");
    fs::write(note(&elsewhere), elsewhere.as_os_str().as_bytes()).expect("note");
    assert_eq!((scratch.found(), scratch.names(), scratch.notes_left()), (Vec::new(), Vec::new(), 1));
    fs::remove_file(note(&elsewhere)).expect("note");

    fs::write(scratch.at("p"), "OLD").expect("old");
    let notes = scratch.notes();
    killed(&scratch, "take", || {
        for entry in fs::read_dir(&notes).expect("notes") {
            let bytes = fs::read(entry.expect("note").path()).expect("note");
            let path = PathBuf::from(OsString::from_vec(bytes));
            let is_half = path.file_name().is_some_and(|name| name.to_string_lossy().contains(".incremental-"));
            assert!(!is_half && fs::symlink_metadata(&path).is_err(), "an older engine would remove {path:?}");
        }
    });
    scratch.holds_only(&["p"]);
}
