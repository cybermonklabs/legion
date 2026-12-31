//! The one way the engine takes a thing away from its place or puts another in, without losing what came there after its look
//! ([`incremental::away`]): one rename to a name of its own or one exchange, and the comparison there. This program takes the
//! system calls that it makes, so that a write comes exactly between two of them, the system refuses the rename that does not
//! replace, or the engine is killed by signal 9 right after the move.

use std::ffi::{CStr, OsStr, c_char, c_int, c_uint};
use std::fs;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::symlink;
use std::os::unix::process::ExitStatusExt;
use std::path::{Path, PathBuf};
use std::process::Command;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::sync::{Mutex, MutexGuard};
use std::time::{Duration, Instant};

use incremental::away::{self, Expect, Found, Look, Note, Other, Outcome, Swap};
use incremental::world;

#[derive(Clone, Copy, PartialEq, Debug)]
enum Call {
    Rename(c_uint),
    Unlink,
}

#[derive(Clone, Copy, PartialEq, Debug)]
enum When {
    /// Right before the call.
    Before,
    /// Right after the call did it.
    After,
    /// In place of the call, which fails as where the file system has no such rename.
    Refuse,
    /// Right after the call did it, this process stops until it is killed.
    Stop,
}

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

fn nothing(_: &Path, _: &Path) {}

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
    if done == 0 {
        if let Some(then) = take(call, When::After) {
            then(&from, &to);
        }
        if take(call, When::Stop).is_some() {
            stop();
        }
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
        self.out().join(name)
    }

    fn out(&self) -> PathBuf {
        self.root.join("project/out")
    }

    fn project(&self) -> PathBuf {
        self.root.join("project")
    }

    fn notes(&self) -> PathBuf {
        self.root.join("notes")
    }

    fn notes_left(&self) -> usize {
        fs::read_dir(self.notes()).map_or(0, |entries| entries.count())
    }

    fn listing(&self) -> Vec<String> {
        let mut names: Vec<_> = fs::read_dir(self.out())
            .expect("out")
            .map(|entry| entry.expect("out").file_name().to_string_lossy().into_owned())
            .collect();
        names.sort();
        names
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

fn text(path: &Path) -> String {
    fs::read_to_string(path).unwrap_or_else(|error| format!("<{error}>"))
}

fn content(bytes: &str) -> Option<String> {
    Some(world::digest(bytes.as_bytes()))
}

fn content_at(path: &Path) -> Option<String> {
    Some(world::content(path, &mut |object| object.digest()).expect("the content"))
}

fn saved(at: &Path, number: u32) -> PathBuf {
    PathBuf::from(format!("{}.saved-{number}", at.display()))
}

fn dir_as_left(at: &Path) {
    fs::create_dir_all(at.join("sub")).expect("dir");
    fs::write(at.join("a"), "A").expect("a");
    fs::write(at.join("sub/b"), "B").expect("b");
}

fn swap(new: &Path, at: &Path, there: Expect, ours: &str, other: Other) -> Swap {
    Swap { new: new.to_owned(), at: at.to_owned(), there, ours: content(ours).expect("ours"), other }
}

fn expect_content(of: &str) -> Expect {
    Expect { look: None, content: content(of) }
}

// What lies at the place where somebody wrote, a moment before the rename takes it from there.
fn person_writes_from(from: &Path, _: &Path) {
    let _ = fs::write(from, "PERSON");
}

fn newcomer_at_from(from: &Path, _: &Path) {
    let _ = fs::write(from, "NEWCOMER");
}

fn newcomer_at_to(_: &Path, to: &Path) {
    let _ = fs::write(to, "NEWCOMER");
}

fn person_writes_into_to(_: &Path, to: &Path) {
    let _ = fs::write(to, "EDITED");
}

fn came_into_sub(from: &Path, _: &Path) {
    let _ = fs::write(from.join("sub/came"), "CAME");
}

fn came_beside(path: &Path, _: &Path) {
    if let Some(dir) = path.parent() {
        let _ = fs::write(dir.join("came"), "CAME");
    }
}

fn link_leads_elsewhere(from: &Path, _: &Path) {
    let other = from.with_file_name("other-link");
    let _ = symlink("elsewhere", &other);
    let _ = fs::rename(&other, from);
}

#[test]
fn a_file_as_it_was_left_goes() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("p");
    fs::write(&at, "AS LEFT").expect("p");
    let outcome = away::take_away(&at, &scratch.notes(), &expect_content("AS LEFT")).expect("take away");
    assert_eq!(outcome, Outcome { done: true, beside: None });
    assert_eq!(scratch.listing(), Vec::<String>::new(), "it went, and nothing is left beside");
    assert_eq!(scratch.notes_left(), 0, "no note is left");
}

#[test]
fn a_file_written_right_before_it_goes_is_back_at_its_place() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("p");
    fs::write(&at, "AS LEFT").expect("p");
    arm(NOREPLACE, When::Before, person_writes_from, 1);
    let outcome = away::take_away(&at, &scratch.notes(), &expect_content("AS LEFT")).expect("take away");
    disarm();
    assert_eq!(text(&at), "PERSON", "LOST FILE: what somebody wrote right before it went is not at its place");
    assert_eq!(outcome, Outcome { done: false, beside: None });
    assert_eq!(scratch.listing(), ["p"]);
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn a_file_written_before_it_goes_lies_beside_where_another_came_to_its_place() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("p");
    fs::write(&at, "AS LEFT").expect("p");
    arm(NOREPLACE, When::Before, person_writes_from, 1);
    arm(NOREPLACE, When::After, newcomer_at_from, 1);
    let outcome = away::take_away(&at, &scratch.notes(), &expect_content("AS LEFT")).expect("take away");
    disarm();
    assert_eq!(text(&at), "NEWCOMER", "LOST FILE: what came to the place meanwhile is not there");
    assert_eq!(text(&saved(&at, 1)), "PERSON", "LOST FILE: what somebody wrote is not beside its place");
    assert_eq!(outcome, Outcome { done: false, beside: Some(saved(&at, 1)) });
    assert_eq!(scratch.listing(), ["p", "p.saved-1"]);
}

#[test]
fn a_whole_directory_as_it_was_left_goes_by_its_look_and_by_its_content() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("d");
    dir_as_left(&at);
    let expect = Expect { look: Look::whole(&at).expect("look"), content: None };
    assert_eq!(
        away::take_away(&at, &scratch.notes(), &expect).expect("take away"),
        Outcome { done: true, beside: None }
    );
    assert_eq!(scratch.listing(), Vec::<String>::new());
    dir_as_left(&at);
    let expect = Expect { look: None, content: content_at(&at) };
    assert_eq!(
        away::take_away(&at, &scratch.notes(), &expect).expect("take away"),
        Outcome { done: true, beside: None }
    );
    assert_eq!(scratch.listing(), Vec::<String>::new());
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn a_file_put_into_a_directory_right_before_it_goes_keeps_the_directory_at_its_place() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("d");
    dir_as_left(&at);
    let expect = Expect { look: Look::whole(&at).expect("look"), content: content_at(&at) };
    arm(NOREPLACE, When::Before, came_into_sub, 1);
    let outcome = away::take_away(&at, &scratch.notes(), &expect).expect("take away");
    disarm();
    assert_eq!(text(&at.join("sub/came")), "CAME", "LOST FILE: what somebody put into the directory went with it");
    assert_eq!((text(&at.join("a")), text(&at.join("sub/b"))), ("A".to_owned(), "B".to_owned()));
    assert_eq!(outcome, Outcome { done: false, beside: None });
}

#[test]
fn a_file_put_into_a_directory_while_it_goes_brings_what_is_left_back() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("d");
    dir_as_left(&at);
    let expect = Expect { look: Look::whole(&at).expect("look"), content: None };
    arm(Call::Unlink, When::Before, came_beside, 1);
    let outcome = away::take_away(&at, &scratch.notes(), &expect).expect("take away");
    disarm();
    assert_eq!(
        text(&at.join("sub/came")),
        "CAME",
        "LOST FILE: what somebody put into the directory while it went is gone"
    );
    assert_eq!(text(&at.join("a")), "A", "what was not taken yet is back");
    assert_eq!(outcome, Outcome { done: false, beside: None });
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn a_link_goes_as_it_was_left_and_is_back_where_it_leads_elsewhere() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("l");
    symlink("target", &at).expect("link");
    let expect = Expect { look: None, content: Some(world::link_content(b"target")) };
    assert_eq!(
        away::take_away(&at, &scratch.notes(), &expect).expect("take away"),
        Outcome { done: true, beside: None }
    );
    assert_eq!(scratch.listing(), Vec::<String>::new());
    symlink("target", &at).expect("link");
    arm(NOREPLACE, When::Before, link_leads_elsewhere, 1);
    let outcome = away::take_away(&at, &scratch.notes(), &expect).expect("take away");
    disarm();
    assert_eq!(
        fs::read_link(&at).ok(),
        Some(PathBuf::from("elsewhere")),
        "LOST FILE: the link that somebody made is gone"
    );
    assert_eq!(outcome, Outcome { done: false, beside: None });
}

#[test]
fn a_file_held_open_for_writing_does_not_go() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("p");
    fs::write(&at, "AS LEFT").expect("p");
    let mut held = fs::OpenOptions::new().append(true).open(&at).expect("held");
    let outcome = away::take_away(&at, &scratch.notes(), &expect_content("AS LEFT")).expect("take away");
    std::io::Write::write_all(&mut held, b" AND MORE").expect("write");
    assert_eq!(text(&at), "AS LEFT AND MORE", "LOST FILE: what a program wrote into the file it held open went");
    assert_eq!(outcome, Outcome { done: false, beside: None });
}

#[test]
fn ours_comes_in_without_replacing_where_nothing_was() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    fs::write(&new, "NEW").expect("new");
    let note = Note::swap(&scratch.notes(), swap(&new, &at, Expect::nothing(), "NEW", Other::Beside)).expect("note");
    assert_eq!(note.put_in().expect("put in"), Outcome { done: true, beside: None });
    assert_eq!(text(&at), "NEW");
    assert_eq!(scratch.listing(), ["p"]);
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn ours_comes_in_by_one_exchange_and_the_old_output_as_it_was_left_goes() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    for by_look in [false, true] {
        fs::write(&at, "OLD").expect("old");
        let expect = match by_look {
            true => Expect { look: Look::whole(&at).expect("look"), content: None },
            false => expect_content("OLD"),
        };
        fs::write(&new, "NEW").expect("new");
        let note = Note::swap(&scratch.notes(), swap(&new, &at, expect, "NEW", Other::Beside)).expect("note");
        assert_eq!(note.put_in().expect("put in"), Outcome { done: true, beside: None }, "by its look: {by_look}");
        assert_eq!(text(&at), "NEW");
        assert_eq!(scratch.listing(), ["p"]);
    }
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn a_file_saved_over_the_old_output_after_the_look_lies_beside_ours() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    fs::write(&at, "OLD").expect("old");
    let expect = Expect { look: Look::whole(&at).expect("look"), content: content("OLD") };
    let person = scratch.at("person-tmp");
    fs::write(&person, "PERSON").expect("person");
    fs::rename(&person, &at).expect("save");
    fs::write(&new, "NEW").expect("new");
    let note = Note::swap(&scratch.notes(), swap(&new, &at, expect, "NEW", Other::Beside)).expect("note");
    let outcome = note.put_in().expect("put in");
    assert_eq!(text(&saved(&at, 1)), "PERSON", "LOST FILE: what somebody saved at the output's path is gone");
    assert_eq!(text(&at), "NEW");
    assert_eq!(outcome, Outcome { done: true, beside: Some(saved(&at, 1)) });
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn a_write_in_place_with_its_times_put_back_lies_beside_ours_although_the_look_is_the_same() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    fs::write(&at, "OLD1").expect("old");
    let before = Look::whole(&at).expect("look");
    let modified = fs::metadata(&at).and_then(|there| there.modified()).expect("time");
    fs::write(&at, "OLD2").expect("in place");
    fs::File::options().write(true).open(&at).and_then(|file| file.set_modified(modified)).expect("time back");
    assert!(
        before
            .as_ref()
            .is_some_and(|before| Look::whole(&at).ok().flatten().is_some_and(|now| before.same_but_ctime(&now)))
    );
    fs::write(&new, "NEW").expect("new");
    let note = Note::swap(
        &scratch.notes(),
        swap(&new, &at, Expect { look: before, content: content("OLD1") }, "NEW", Other::Beside),
    )
    .expect("note");
    let outcome = note.put_in().expect("put in");
    assert_eq!(
        text(&saved(&at, 1)),
        "OLD2",
        "LOST FILE: a write in place with the times put back went with the old output"
    );
    assert_eq!(outcome, Outcome { done: true, beside: Some(saved(&at, 1)) });
}

#[test]
fn somebody_s_file_goes_back_to_its_place_and_ours_goes() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    fs::write(&at, "PERSON").expect("person");
    fs::write(&new, "NEW").expect("new");
    let note = Note::swap(&scratch.notes(), swap(&new, &at, expect_content("MADE"), "NEW", Other::Back)).expect("note");
    let outcome = note.put_in().expect("put in");
    assert_eq!(text(&at), "PERSON", "LOST FILE: somebody's file is not back at its place");
    assert_eq!(outcome, Outcome { done: false, beside: None });
    assert_eq!(scratch.listing(), ["p"]);
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn a_file_that_came_after_the_look_where_nothing_was_lies_beside_ours() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    fs::write(&new, "NEW").expect("new");
    arm(NOREPLACE, When::Before, newcomer_at_to, 1);
    let note = Note::swap(&scratch.notes(), swap(&new, &at, Expect::nothing(), "NEW", Other::Beside)).expect("note");
    let outcome = note.put_in().expect("put in");
    disarm();
    assert_eq!(text(&saved(&at, 1)), "NEWCOMER", "LOST FILE: what came to the place after the look is gone");
    assert_eq!(text(&at), "NEW");
    assert_eq!(outcome, Outcome { done: true, beside: Some(saved(&at, 1)) });
}

#[test]
fn ours_written_in_place_before_the_way_back_stays_and_somebody_s_file_lies_beside() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    fs::write(&at, "PERSON").expect("person");
    fs::write(&new, "NEW").expect("new");
    arm(EXCHANGE, When::After, person_writes_into_to, 1);
    let note = Note::swap(&scratch.notes(), swap(&new, &at, expect_content("MADE"), "NEW", Other::Back)).expect("note");
    let outcome = note.put_in().expect("put in");
    disarm();
    let mut texts = [text(&at), text(&saved(&at, 1))];
    texts.sort();
    assert_eq!(texts, ["EDITED".to_owned(), "PERSON".to_owned()], "LOST FILE: one of the two writes is gone");
    assert_eq!(outcome, Outcome { done: false, beside: Some(saved(&at, 1)) });
}

#[test]
fn where_the_system_has_no_such_rename_only_what_is_as_expected_goes() {
    let _turn = turn();
    let scratch = Scratch::new();
    arm(NOREPLACE, When::Refuse, nothing, usize::MAX);
    arm(EXCHANGE, When::Refuse, nothing, usize::MAX);
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    fs::write(&at, "AS LEFT").expect("p");
    assert_eq!(
        away::take_away(&at, &scratch.notes(), &expect_content("AS LEFT")).expect("take"),
        Outcome { done: true, beside: None }
    );
    fs::write(&at, "PERSON").expect("p");
    assert_eq!(
        away::take_away(&at, &scratch.notes(), &expect_content("AS LEFT")).expect("take"),
        Outcome { done: false, beside: None }
    );
    assert_eq!(text(&at), "PERSON", "LOST FILE: somebody's file went without the rename that does not replace");
    fs::write(&at, "OLD").expect("old");
    fs::write(&new, "NEW").expect("new");
    let note =
        Note::swap(&scratch.notes(), swap(&new, &at, expect_content("OLD"), "NEW", Other::Beside)).expect("note");
    assert_eq!(note.put_in().expect("put in"), Outcome { done: true, beside: None });
    assert_eq!((text(&at), scratch.listing()), ("NEW".to_owned(), vec!["p".to_owned()]));
    fs::write(&at, "PERSON").expect("person");
    fs::write(&new, "NEW").expect("new");
    let note =
        Note::swap(&scratch.notes(), swap(&new, &at, expect_content("OLD"), "NEW", Other::Beside)).expect("note");
    assert_eq!(note.put_in().expect("put in"), Outcome { done: true, beside: Some(saved(&at, 1)) });
    assert_eq!(text(&saved(&at, 1)), "PERSON", "LOST FILE: somebody's file is not beside ours");
    assert_eq!(text(&at), "NEW");
    fs::remove_file(saved(&at, 1)).expect("saved");
    fs::write(&new, "NEW 2").expect("new");
    let note =
        Note::swap(&scratch.notes(), swap(&new, &at, expect_content("MADE"), "NEW 2", Other::Back)).expect("note");
    assert_eq!(note.put_in().expect("put in"), Outcome { done: false, beside: None });
    assert_eq!((text(&at), scratch.listing()), ("NEW".to_owned(), vec!["p".to_owned()]), "LOST FILE: not back");
    let (dir, new_dir) = (scratch.at("d"), scratch.at(".d.incremental-new"));
    dir_as_left(&new_dir);
    let ours = content_at(&new_dir).expect("ours");
    let swap = Swap { new: new_dir, at: dir.clone(), there: Expect::nothing(), ours, other: Other::Beside };
    assert_eq!(
        Note::swap(&scratch.notes(), swap).expect("note").put_in().expect("put in"),
        Outcome { done: true, beside: None }
    );
    assert_eq!(text(&dir.join("sub/b")), "B");
    disarm();
    assert_eq!(scratch.notes_left(), 0);
}

/// Runs a step in another process of this program, kills that by signal 9 right where the step moved a thing from its place, and
/// gives what the next engine found.
fn killed(scratch: &Scratch, step: &str, then: impl FnOnce()) -> Vec<Found> {
    let mark = scratch.root.join("stopped");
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
    child.kill().expect("kill");
    let status = child.wait().expect("wait");
    assert_eq!(status.signal(), Some(libc::SIGKILL), "the child was not killed by signal 9: {status}");
    assert_eq!(scratch.notes_left(), 1, "the killed step left its note");
    then();
    away::found(&scratch.notes(), &scratch.project()).expect("found")
}

/// The step that [`killed`] runs in another process.
#[test]
fn child() {
    let Some(step) = std::env::var_os("AWAY_CHILD") else { return };
    let scratch = Scratch::of_parent();
    let (notes, at, dir) = (scratch.notes(), scratch.at("p"), scratch.at("d"));
    let (new, new_dir) = (scratch.at(".p.incremental-new"), scratch.at(".d.incremental-new"));
    match step.to_str() {
        Some("take-file") => {
            arm(NOREPLACE, When::Stop, nothing, 1);
            let _ = away::take_away(&at, &notes, &expect_content("AS LEFT"));
        }
        Some("take-dir") => {
            let expect = Expect { look: Look::whole(&dir).expect("look"), content: None };
            arm(NOREPLACE, When::Stop, nothing, 1);
            let _ = away::take_away(&dir, &notes, &expect);
        }
        Some("swap-file") => {
            let expect = Expect { look: Look::whole(&at).expect("look"), content: content("OLD") };
            let note = Note::swap(&notes, swap(&new, &at, expect, "NEW", Other::Beside)).expect("note");
            arm(EXCHANGE, When::Stop, nothing, 1);
            let _ = note.put_in();
        }
        Some("swap-back") => {
            let note = Note::swap(&notes, swap(&new, &at, expect_content("MADE"), "NEW", Other::Back)).expect("note");
            arm(EXCHANGE, When::Stop, nothing, 1);
            let _ = note.put_in();
        }
        Some("swap-dir") => {
            let expect = Expect { look: Look::whole(&dir).expect("look"), content: content_at(&dir) };
            let ours = content_at(&new_dir).expect("ours");
            let swap = Swap { new: new_dir, at: dir, there: expect, ours, other: Other::Beside };
            let note = Note::swap(&notes, swap).expect("note");
            arm(EXCHANGE, When::Stop, nothing, 1);
            let _ = note.put_in();
        }
        _ => panic!("no such step: {step:?}"),
    }
    let _ = fs::write(scratch.root.join("returned"), b"");
}

fn private_of(scratch: &Scratch) -> Vec<String> {
    scratch.listing().into_iter().filter(|name| name.contains(".incremental-")).collect()
}

#[test]
fn killed_right_after_a_file_is_moved_aside_the_next_engine_puts_it_back() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("p");
    fs::write(&at, "AS LEFT").expect("p");
    let found = killed(&scratch, "take-file", || {
        assert!(Look::at(&at).expect("look").is_none(), "UNKNOWN: the child was not killed after the move");
    });
    assert_eq!(text(&at), "AS LEFT", "LOST FILE: the file that a killed engine moved aside is not back at its place");
    assert_eq!(found.iter().map(|found| (&found.at, &found.outcome)).collect::<Vec<_>>(), [(&at, &Outcome::default())]);
    assert_eq!(scratch.listing(), ["p"], "nothing is left under a name of its own");
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn killed_right_after_a_file_is_moved_aside_the_next_engine_names_it_where_another_came_to_its_place() {
    let _turn = turn();
    let scratch = Scratch::new();
    let at = scratch.at("p");
    fs::write(&at, "AS LEFT").expect("p");
    let found = killed(&scratch, "take-file", || fs::write(&at, "NEWCOMER").expect("newcomer"));
    assert_eq!(text(&saved(&at, 1)), "AS LEFT", "LOST FILE: the file that a killed engine moved aside is not named");
    assert_eq!(text(&at), "NEWCOMER");
    assert_eq!(
        found.iter().map(|found| found.outcome.clone()).collect::<Vec<_>>(),
        [Outcome { done: false, beside: Some(saved(&at, 1)) }]
    );
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn killed_right_after_a_whole_directory_is_moved_aside_the_next_engine_puts_it_back() {
    let _turn = turn();
    let scratch = Scratch::new();
    let dir = scratch.at("d");
    dir_as_left(&dir);
    let found = killed(&scratch, "take-dir", || {
        assert!(Look::at(&dir).expect("look").is_none(), "UNKNOWN: the child was not killed after the move");
    });
    assert_eq!(
        (text(&dir.join("a")), text(&dir.join("sub/b"))),
        ("A".to_owned(), "B".to_owned()),
        "LOST FILE: not back"
    );
    assert_eq!(found.len(), 1);
    assert_eq!(scratch.listing(), ["d"]);
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn killed_right_after_the_exchange_the_next_engine_removes_the_old_file_as_it_was_left() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    fs::write(&at, "OLD").expect("old");
    fs::write(&new, "NEW").expect("new");
    let found = killed(&scratch, "swap-file", || {
        assert_eq!(
            (text(&at), text(&new)),
            ("NEW".to_owned(), "OLD".to_owned()),
            "UNKNOWN: not killed after the exchange"
        );
    });
    assert_eq!(text(&at), "NEW");
    assert_eq!(
        found.iter().map(|found| found.outcome.clone()).collect::<Vec<_>>(),
        [Outcome { done: true, beside: None }]
    );
    assert_eq!(scratch.listing(), ["p"], "the old output as it was left went");
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn killed_right_after_the_exchange_the_next_engine_names_the_old_file_that_was_changed() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    fs::write(&at, "OLD").expect("old");
    fs::write(&new, "NEW").expect("new");
    let found = killed(&scratch, "swap-file", || fs::write(&new, "CHANGED").expect("changed"));
    assert_eq!(
        text(&saved(&at, 1)),
        "CHANGED",
        "LOST FILE: the changed file that a killed engine exchanged is not named"
    );
    assert_eq!(text(&at), "NEW");
    assert_eq!(
        found.iter().map(|found| found.outcome.clone()).collect::<Vec<_>>(),
        [Outcome { done: true, beside: Some(saved(&at, 1)) }]
    );
    assert_eq!(private_of(&scratch), Vec::<String>::new());
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn killed_right_after_the_exchange_the_next_engine_removes_the_old_directory_as_it_was_left() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (dir, new_dir) = (scratch.at("d"), scratch.at(".d.incremental-new"));
    dir_as_left(&dir);
    fs::create_dir(&new_dir).expect("new");
    fs::write(new_dir.join("n"), "N").expect("new");
    let found = killed(&scratch, "swap-dir", || {
        assert_eq!(text(&dir.join("n")), "N", "UNKNOWN: the child was not killed after the exchange");
    });
    assert_eq!(text(&dir.join("n")), "N");
    assert_eq!(
        found.iter().map(|found| found.outcome.clone()).collect::<Vec<_>>(),
        [Outcome { done: true, beside: None }]
    );
    assert_eq!(scratch.listing(), ["d"], "the old directory as it was left went");
    assert_eq!(scratch.notes_left(), 0);
}

#[test]
fn killed_right_after_the_exchange_the_next_engine_puts_somebody_s_file_back() {
    let _turn = turn();
    let scratch = Scratch::new();
    let (at, new) = (scratch.at("p"), scratch.at(".p.incremental-new"));
    fs::write(&at, "PERSON").expect("person");
    fs::write(&new, "NEW").expect("new");
    let found = killed(&scratch, "swap-back", || {
        assert_eq!(text(&new), "PERSON", "UNKNOWN: the child was not killed after the exchange");
    });
    assert_eq!(text(&at), "PERSON", "LOST FILE: somebody's file that a killed engine exchanged is not back");
    assert_eq!(found.iter().map(|found| found.outcome.clone()).collect::<Vec<_>>(), [Outcome::default()]);
    assert_eq!(scratch.listing(), ["p"]);
    assert_eq!(scratch.notes_left(), 0);
}
