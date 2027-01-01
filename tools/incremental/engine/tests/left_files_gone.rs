//! The files of a unit that the project does not have any more (`Engine::clear_gone`). Where one of them can't be taken from
//! its place, it stays with a line, and each other one is decided as ever. A person's file among those that the engine moved to
//! a name of its own goes back to its own name; where it can't, a line names both that and where it lies, and the next run puts
//! it back. Nothing lies under a name of the engine's own without a line.
//!
//! This binary takes the place of `rename`, and forwards each call unchanged where nothing is armed.
#![allow(missing_docs)]

mod common;

use common::*;
use std::collections::BTreeSet;
use std::ffi::{CStr, c_char, c_int};
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::sync::{Mutex, PoisonError};

static TOLD: Mutex<Vec<String>> = Mutex::new(Vec::new());
/// The hook is the process's: one scene at a time.
static TURN: Mutex<()> = Mutex::new(());

/// What a person does as the engine moves the file at a path to a name of its own.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum Person {
    /// Writes into it right before the move.
    Writes,
    /// Removes it and makes a file of their own under its name right before the move.
    Replaces,
    /// Writes into it right before the move, and makes its directory one that nobody may change right after it.
    WritesThenLocks,
}

static ARMED: Mutex<Vec<(&'static str, Person)>> = Mutex::new(Vec::new());
static FIRED: Mutex<Vec<&'static str>> = Mutex::new(Vec::new());

const WROTE: &str = "what the person wrote into it";
const OWN: &str = "a file that the person made under that name";
const MINE: &str = "a file of the person's own from before";

fn text_of(path: *const c_char) -> String {
    // SAFETY: as the call, a string that ends with a zero.
    unsafe { CStr::from_ptr(path) }.to_string_lossy().into_owned()
}

/// A name that the engine gives a thing beside its place, which nobody else knows.
fn is_private(path: &Path) -> bool {
    path.file_name().is_some_and(|name| {
        let name = name.to_string_lossy();
        name.starts_with('.') && name.contains(".incremental-")
    })
}

/// The armed move, where this call is it: it is taken, so that it is the only one for its path.
fn armed(old: *const c_char, new: *const c_char) -> Option<(&'static str, Person, String)> {
    if old.is_null() || new.is_null() {
        return None;
    }
    let (old, new) = (text_of(old), text_of(new));
    if !is_private(Path::new(&new)) {
        return None;
    }
    let mut armed = ARMED.lock().unwrap_or_else(PoisonError::into_inner);
    let index = armed.iter().position(|(at, _)| old.ends_with(at))?;
    let (at, person) = armed.remove(index);
    Some((at, person, old))
}

/// Every `rename` of this process comes here.
///
/// # Safety
///
/// As `rename`.
#[unsafe(no_mangle)]
pub unsafe extern "C" fn rename(from: *const c_char, to: *const c_char) -> c_int {
    let armed = armed(from, to);
    // No panic here: this runs inside a call of the system, which can not unwind.
    if let Some((_, person, place)) = &armed {
        if *person == Person::Replaces {
            let _ = fs::remove_file(place);
        }
        let _ = fs::write(place, if *person == Person::Replaces { OWN } else { WROTE });
    }
    // SAFETY: the arguments of `rename`, as given.
    let done = unsafe { libc::syscall(libc::SYS_renameat2, libc::AT_FDCWD, from, libc::AT_FDCWD, to, 0) as c_int };
    if let Some((at, person, place)) = armed {
        if done == 0
            && person == Person::WritesThenLocks
            && let Some(dir) = Path::new(&place).parent()
        {
            let _ = fs::set_permissions(dir, fs::Permissions::from_mode(0o555));
        }
        FIRED.lock().unwrap_or_else(PoisonError::into_inner).push(at);
    }
    done
}

/// Each file below this directory, hidden ones too, with its text.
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

/// The project after a step: where each text lies, the lines that the step told, and what lies under a name of the engine's own.
struct After {
    all: Vec<(PathBuf, String)>,
    told: Vec<String>,
    root: PathBuf,
}

impl After {
    fn of(scratch: &Scratch) -> After {
        let mut all = Vec::new();
        files_below(&scratch.path(""), &mut all);
        let told = std::mem::take(&mut *TOLD.lock().unwrap_or_else(PoisonError::into_inner));
        After { all, told, root: scratch.path("") }
    }

    fn shown(&self, path: &Path) -> String {
        path.strip_prefix(&self.root).unwrap_or(path).display().to_string()
    }

    fn is_named(&self, path: &Path) -> bool {
        self.told.iter().any(|line| line.contains(&self.shown(path)))
    }

    /// Where the text lies, as the project shows it, and whether a line names that path.
    fn of_text(&self, text: &str) -> String {
        match self.all.iter().find(|(_, there)| there == text) {
            None => "nowhere: it is gone".to_owned(),
            Some((path, _)) => {
                let named = if self.is_named(path) { "a line names that" } else { "no line names that" };
                format!("at {} ({named})", self.shown(path))
            }
        }
    }

    fn at(&self, text: &str) -> Option<String> {
        self.all.iter().find(|(_, there)| there == text).map(|(path, _)| self.shown(path))
    }

    /// What lies under a name of the engine's own and no line names.
    fn hidden_and_unnamed(&self) -> Vec<String> {
        let hidden = self.all.iter().filter(|(path, _)| path.ancestors().any(is_private));
        hidden.filter(|(path, _)| !self.is_named(path)).map(|(path, _)| self.shown(path)).collect()
    }
}

/// `stays` makes `stays`, and `gone` makes these files with the text `gone PATH`; both ran.
fn project(scratch: &Scratch, gone: &'static [&'static str]) {
    let run = move |name: &str| {
        let mut ran = done(name, Vec::new());
        let paths: &[&str] = if name == "gone" { gone } else { &["stays"] };
        for path in paths {
            scratch.write(path, &format!("{name} {path}"));
            ran = with_path(ran, path, path);
        }
        ran
    };
    for name in ["stays", "gone"] {
        scratch.drive(&mut Closures::new(vec![unit(name)], |_, asked| yes(asked), run));
    }
}

/// The plug-in of the project now, which has `stays` only.
fn stays_only() -> Closures<'static> {
    Closures::new(
        vec![unit("stays")],
        |_, asked| yes(asked),
        |name: &str| with_path(done(name, Vec::new()), "stays", "stays"),
    )
}

fn lock(scratch: &Scratch, dir: &str, mode: u32) {
    fs::set_permissions(scratch.path(dir), fs::Permissions::from_mode(mode)).unwrap();
}

/// Runs `clear_gone` of `gone` with these moves armed, and then the engine of the next run. Gives what it says and the
/// project after each.
fn gone_then_next(scratch: &Scratch, arm: &[(&'static str, Person)], between: impl FnOnce()) -> (String, After, After) {
    incremental::aside::tell_by(|line| TOLD.lock().unwrap_or_else(PoisonError::into_inner).push(line.to_owned()));
    let mut plugin = stays_only();
    let mut engine = scratch.engine(&mut plugin);
    TOLD.lock().unwrap_or_else(PoisonError::into_inner).clear();
    FIRED.lock().unwrap_or_else(PoisonError::into_inner).clear();
    *ARMED.lock().unwrap_or_else(PoisonError::into_inner) = arm.to_vec();
    let went = engine.clear_gone(&BTreeSet::from(["gone".to_owned()]));
    ARMED.lock().unwrap_or_else(PoisonError::into_inner).clear();
    let first = After::of(scratch);
    drop(engine);
    between();
    // The next run: a new engine reads what a run left.
    let mut plugin = stays_only();
    drop(scratch.engine(&mut plugin));
    let next = After::of(scratch);
    let fired = FIRED.lock().unwrap_or_else(PoisonError::into_inner).clone();
    let missed: Vec<_> = arm.iter().filter(|(at, _)| !fired.contains(at)).collect();
    assert!(
        missed.is_empty(),
        "UNKNOWN: the hook never fired for {missed:?}; it says {went:?}; lines: {:?}",
        first.told
    );
    (format!("{went:?}"), first, next)
}

/// `gone` made `a/f0` to `a/f3` and `b/f`, and `b` can't be changed now. The engine moves `a/f1` and `a/f2` to names of its own;
/// right before, a person wrote into `a/f2`, and put a file of their own at `a/f1`. `a/mine` is theirs from before. The
/// person's files are at their own names when `clear_gone` returns, `a/f0` and `a/f3` are gone, and a line names `b/f`.
#[test]
fn a_persons_files_among_those_set_aside_go_back_to_their_own_names_though_another_can_not_be_taken_away() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    project(&scratch, &["a/f0", "a/f1", "a/f2", "a/f3", "b/f"]);
    scratch.write("a/mine", MINE);
    lock(&scratch, "b", 0o555);
    let can_write = fs::write(scratch.path("b/probe"), "").is_ok();
    let arm = [("/a/f1", Person::Replaces), ("/a/f2", Person::Writes)];
    let ran = (!can_write).then(|| gone_then_next(&scratch, &arm, || {}));
    lock(&scratch, "b", 0o755);
    assert!(!can_write, "UNKNOWN: this user can write in a directory that nobody may write in");
    let (went, first, next) = ran.unwrap();
    for (text, place) in [(WROTE, "a/f2"), (OWN, "a/f1"), (MINE, "a/mine")] {
        assert!(
            first.at(text).as_deref() == Some(place),
            "--> LOST FILE: the person's file at {place} lies {} once clear_gone returned ({went}); after the next engine it lies \
             {}; lines: {:?}; of the next engine: {:?}",
            first.of_text(text),
            next.of_text(text),
            first.told,
            next.told
        );
    }
    let hidden = first.hidden_and_unnamed();
    assert!(
        hidden.is_empty(),
        "--> LOST FILE: under a name of the engine's own, and no line names it: {hidden:?}; {went}"
    );
    assert_eq!(went, "Ok(2)", "a/f0 and a/f3 go; lines: {:?}", first.told);
    assert_eq!(names(&scratch.path("a")), ["f1", "f2", "mine"], "lines: {:?}", first.told);
    assert!(
        first.told.iter().any(|line| line.starts_with("b/f, which a result of gone left, stays: ")),
        "--> b/f stays and no line names it: {:?}",
        first.told
    );
}

/// `gone` made `c/f0` to `c/f2`. Right before the engine moves `c/f1` to a name of its own, a person writes into it, and right
/// after, `c` becomes a directory that nobody may change: nothing can go back to its name. Each thing that lies under a name of
/// the engine's own has a line that names it, the person's file with both names; once `c` can be changed again, the next run
/// puts it back to its name.
#[test]
fn a_persons_file_that_can_not_go_back_to_its_name_is_named_with_where_it_lies_and_comes_back_in_the_next_run() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    let scratch = Scratch::new();
    project(&scratch, &["c/f0", "c/f1", "c/f2"]);
    let arm = [("/c/f1", Person::WritesThenLocks)];
    let (went, first, next) = gone_then_next(&scratch, &arm, || lock(&scratch, "c", 0o755));
    lock(&scratch, "c", 0o755);
    let lies = first.at(WROTE);
    let both = lies.as_ref().is_some_and(|lies| {
        first.told.iter().any(|line| line.contains("c/f1") && (lies == "c/f1" || line.contains(lies.as_str())))
    });
    assert!(
        lies.as_deref() == Some("c/f1") || both,
        "--> LOST FILE: the person's file at c/f1 lies {} once clear_gone returned ({went}), and no line names both c/f1 and \
         that; after the next engine it lies {}; lines: {:?}; of the next engine: {:?}",
        first.of_text(WROTE),
        next.of_text(WROTE),
        first.told,
        next.told
    );
    let hidden = first.hidden_and_unnamed();
    assert!(
        hidden.is_empty(),
        "--> LOST FILE: under a name of the engine's own, and no line names it: {hidden:?}; {went}; lines: {:?}",
        first.told
    );
    assert_eq!(
        next.at(WROTE).as_deref(),
        Some("c/f1"),
        "--> the next run did not put the person's file back to its name: it lies {}; lines: {:?}",
        next.of_text(WROTE),
        next.told
    );
    let hidden = next.hidden_and_unnamed();
    assert!(
        hidden.is_empty(),
        "--> after the next run, under a name of the engine's own, and no line names it: {hidden:?}"
    );
}

/// `gone` made `a/f0` to `a/f4` and `b/f`, and `b` can't be changed now. The files in `a` go, and a line names `b/f`.
#[test]
fn a_file_of_a_unit_that_is_gone_that_can_not_be_taken_away_keeps_none_of_the_others_from_going() {
    let _turn = TURN.lock().unwrap_or_else(PoisonError::into_inner);
    incremental::aside::tell_by(|line| TOLD.lock().unwrap_or_else(PoisonError::into_inner).push(line.to_owned()));
    let scratch = Scratch::new();
    project(&scratch, &["a/f0", "a/f1", "a/f2", "a/f3", "a/f4", "b/f"]);
    let mut plugin = stays_only();
    let mut engine = scratch.engine(&mut plugin);
    lock(&scratch, "b", 0o555);
    let can_write = fs::write(scratch.path("b/probe"), "").is_ok();
    TOLD.lock().unwrap_or_else(PoisonError::into_inner).clear();
    let went = if can_write { None } else { Some(engine.clear_gone(&BTreeSet::from(["gone".to_owned()]))) };
    lock(&scratch, "b", 0o755);
    assert!(!can_write, "UNKNOWN: this user can write in a directory that nobody may write in");
    let went = went.unwrap();
    let told = TOLD.lock().unwrap_or_else(PoisonError::into_inner).clone();
    let (in_a, in_b) = (names(&scratch.path("a")), names(&scratch.path("b")));
    assert!(
        matches!(went, Ok(5)) && in_a.is_empty(),
        "--> the files in a did not go though only b/f can't be taken away: it says {went:?}; in a: {in_a:?}; in b: {in_b:?}; \
         lines: {told:?}"
    );
    assert_eq!(in_b, ["f"], "b/f stays where it is");
    assert!(
        told.iter().any(|line| line.starts_with("b/f, which a result of gone left, stays: ")),
        "--> b/f stays and no line names it: {told:?}"
    );
}
