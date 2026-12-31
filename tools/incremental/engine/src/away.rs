//! Takes a thing of the project away, or puts another in its place, without losing what somebody put there after the engine
//! looked.
//!
//! The engine decides from a look at a path and acts later. What is at the path then can be another thing: somebody saved a
//! file there or wrote into it. So nothing is removed or replaced at the place itself. The thing goes to a name of its own
//! beside the place in one rename ([`take_away`]), or it changes places with what comes in, in one
//! `renameat2(RENAME_EXCHANGE)` ([`Note::put_in`]). Only there, where nobody else finds it by its name any more, is it compared
//! with what the decision expects ([`Expect`]). What is as expected goes. What is not goes back to its place without replacing
//! anything that came there meanwhile, or stays beside it under a name that no step of the engine removes, `NAME.saved-N`,
//! which a line has to name ([`Outcome::beside`]).
//!
//! Each step is noted before it moves anything ([`Note`]). The next engine finds what a killed one left ([`found`]) and
//! applies the same rule.
//!
//! What no look can see: a program that holds the file open and writes into it after the last look, right before it goes. A
//! comparison of the content says "something else" while another program has the file open for writing, as
//! [`world::content`] does; a comparison by the look alone does not.

use std::ffi::{CString, OsStr, OsString};
use std::fmt::Write as _;
use std::fs;
use std::io::{self, ErrorKind, Read, Write};
use std::os::unix::ffi::{OsStrExt, OsStringExt};
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::{SystemTime, UNIX_EPOCH};

use crate::world;

/// What kind of thing a look found.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Kind {
    /// A file.
    File,
    /// A directory.
    Dir,
    /// A symbolic link.
    Link,
    /// Anything else: a pipe, a socket, a device.
    Other,
}

/// What a look at a path found, without following a link at it.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Look {
    /// What it is.
    pub kind: Kind,
    /// The device of its file system.
    pub dev: u64,
    /// Its number on that file system.
    pub ino: u64,
    /// Its size.
    pub size: u64,
    /// Its kind and rights, as the system gives them.
    pub mode: u32,
    /// The time of its last write, in seconds and nanoseconds.
    pub mtime: (i64, i64),
    /// The time of its last change, in seconds and nanoseconds. A rename moves it.
    pub ctime: (i64, i64),
    /// Where a link leads.
    pub target: Option<Vec<u8>>,
    /// For a directory looked at whole ([`Look::whole`]): all that is below it, each by its path below it, a directory before
    /// what is in it.
    pub below: Option<Vec<(Vec<u8>, Look)>>,
}

impl Look {
    /// What is at this path: nothing where nothing is there.
    pub fn at(path: &Path) -> io::Result<Option<Look>> {
        match fs::symlink_metadata(path) {
            Ok(there) => Self::of(path, &there).map(Some),
            Err(error) if error.kind() == ErrorKind::NotFound => Ok(None),
            Err(error) => Err(error),
        }
    }

    /// The same, and for a directory all that is below it.
    pub fn whole(path: &Path) -> io::Result<Option<Look>> {
        let Some(mut look) = Self::at(path)? else { return Ok(None) };
        if look.kind == Kind::Dir {
            let mut below = Vec::new();
            walk(path, &[], &mut below)?;
            look.below = Some(below);
        }
        Ok(Some(look))
    }

    fn of(path: &Path, there: &fs::Metadata) -> io::Result<Look> {
        let is = there.file_type();
        let kind = if is.is_symlink() {
            Kind::Link
        } else if is.is_dir() {
            Kind::Dir
        } else if is.is_file() {
            Kind::File
        } else {
            Kind::Other
        };
        let target = match kind {
            Kind::Link => Some(fs::read_link(path)?.into_os_string().into_vec()),
            _ => None,
        };
        Ok(Look {
            kind,
            dev: there.dev(),
            ino: there.ino(),
            size: there.size(),
            mode: there.mode(),
            mtime: (there.mtime(), there.mtime_nsec()),
            ctime: (there.ctime(), there.ctime_nsec()),
            target,
            below: None,
        })
    }

    /// Whether the other look found the same thing in all but the time of its last change, which a rename moves: the same
    /// kind, number, size, rights, time of the last write and link target, and for a directory looked at whole the same of all
    /// below it. A directory that only one of the two looked at whole is not the same.
    pub fn same_but_ctime(&self, other: &Look) -> bool {
        let top = |look: &Look| (look.kind, look.dev, look.ino, look.size, look.mode, look.mtime);
        let below = match (&self.below, &other.below) {
            (None, None) => true,
            (Some(mine), Some(theirs)) => {
                mine.len() == theirs.len()
                    && mine
                        .iter()
                        .zip(theirs)
                        .all(|((one, mine), (other, theirs))| one == other && mine.same_but_ctime(theirs))
            }
            _ => false,
        };
        top(self) == top(other) && self.target == other.target && below
    }
}

fn walk(dir: &Path, prefix: &[u8], below: &mut Vec<(Vec<u8>, Look)>) -> io::Result<()> {
    let mut names =
        fs::read_dir(dir)?.map(|entry| entry.map(|entry| entry.file_name())).collect::<io::Result<Vec<_>>>()?;
    names.sort();
    for name in names {
        let path = dir.join(&name);
        let look = Look::of(&path, &fs::symlink_metadata(&path)?)?;
        let name = match prefix {
            [] => name.into_vec(),
            _ => [prefix, &b"/"[..], name.as_bytes()].concat(),
        };
        let is_dir = look.kind == Kind::Dir;
        below.push((name.clone(), look));
        if is_dir {
            walk(&path, &name, below)?;
        }
    }
    Ok(())
}

/// What the engine expects of a thing at a place: what makes it the one that may go.
///
/// A look that differs in anything but the time of the last change decides alone: it is something else. A look that is the same
/// decides alone only where no content is given; with content, the content decides, read between two looks that have to
/// be the same, the time of the last change too. Where neither is given, nothing is as expected: what is there is somebody's.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Expect {
    /// As this look found it ([`Look::same_but_ctime`]). For a directory, a look at it whole ([`Look::whole`]).
    pub look: Option<Look>,
    /// With this content ([`world::content`]; a link by [`world::link_content`]).
    pub content: Option<String>,
}

impl Expect {
    /// Nothing at the place may go.
    pub fn nothing() -> Self {
        Self::default()
    }
}

/// What becomes of what lies at the place where it is not as expected, when another thing comes in.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Other {
    /// Ours is in, and what lay there stays beside it under a name of its own (for an output that is put back).
    Beside,
    /// What lay there goes back to its place, and ours goes (for a file of the person's own).
    Back,
}

/// What is to be put in at a place, and what may go of what lies there.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Swap {
    /// Ours, under a name of its own beside the place that nobody else knows.
    pub new: PathBuf,
    /// The place.
    pub at: PathBuf,
    /// What may go of what lies at the place. Where nothing lay there when the engine looked, [`Expect::nothing`].
    pub there: Expect,
    /// The content of ours. Ours goes again only where it still has it: somebody can write into it at its place.
    pub ours: String,
    /// What becomes of what lies there where it is not as expected.
    pub other: Other,
}

/// What became of the thing at a place.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Outcome {
    /// [`take_away`]: what lay at the place went. [`Note::put_in`]: ours is at the place.
    pub done: bool,
    /// Where something that was not as expected lies now, away from its place, which a line has to name.
    pub beside: Option<PathBuf>,
}

/// What a killed engine left and what became of it now ([`found`]).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Found {
    /// The place.
    pub at: PathBuf,
    /// The name of its own beside the place under which the engine found it.
    pub private: PathBuf,
    /// What became of it. A thing that was taken away and is back at its place is not done.
    pub outcome: Outcome,
}

#[derive(Clone, Debug, PartialEq, Eq)]
enum Plan {
    Take { private: PathBuf, at: PathBuf, expect: Expect },
    Swap(Swap),
}

/// A note of a step that moves something away from its place, which is there before the step moves anything and goes when
/// nothing is left to do. It is locked for as long as this lives, so the next engine ([`found`]) leaves it alone while its
/// engine lives.
#[derive(Debug)]
pub struct Note {
    dir: PathBuf,
    path: PathBuf,
    _file: fs::File,
    plan: Plan,
}

const TRIES: usize = 4;
const SAVED_MAX: u32 = 10_000;
const FIRST: &str = "away 1";
static NUMBER: AtomicU64 = AtomicU64::new(0);

impl Note {
    /// Notes that ours is to come in at a place, before it is built under its name of its own: a killed engine leaves one
    /// note for both. `notes` is the directory of the notes, which [`found`] reads at the next start.
    pub fn swap(notes: &Path, swap: Swap) -> io::Result<Note> {
        Self::write(notes, Plan::Swap(swap))
    }

    fn write(notes: &Path, plan: Plan) -> io::Result<Note> {
        let nanos = SystemTime::now().duration_since(UNIX_EPOCH).map_or(0, |since| since.as_nanos());
        let number = NUMBER.fetch_add(1, Ordering::Relaxed);
        let path = notes.join(format!("away-{}-{number}-{nanos}", std::process::id()));
        let mut file = fs::OpenOptions::new().write(true).create_new(true).open(&path)?;
        // Before the text is in it: a note that is locked is one that its engine still works on.
        let _ = file.lock();
        file.write_all(plan.text().as_bytes())?;
        Ok(Note { dir: notes.to_owned(), path, _file: file, plan })
    }

    /// Removes the note: nothing is left to do, or the step was not taken.
    pub fn done(self) -> io::Result<()> {
        match fs::remove_file(&self.path) {
            Err(error) if error.kind() != ErrorKind::NotFound => Err(error),
            _ => Ok(()),
        }
    }

    /// Ends with this outcome: the note goes where nothing is left to do, else it stays for the next engine.
    fn end(self, outcome: Outcome, settled: bool) -> io::Result<Outcome> {
        if settled {
            self.done()?;
        }
        Ok(outcome)
    }

    /// Puts ours in at the place, by one exchange with what lies there, and compares that where it went: what is as expected
    /// goes, anything else stays beside or goes back to its place ([`Swap::other`]). Where nothing lay at the place, ours goes
    /// in without replacing anything that came meanwhile.
    ///
    /// After this, ours is not the caller's: it is at the place, or gone. On an error nothing was moved, and ours is where it
    /// was.
    pub fn put_in(self) -> io::Result<Outcome> {
        let Plan::Swap(swap) = self.plan.clone() else {
            return Err(io::Error::new(ErrorKind::InvalidInput, "a note of a thing that goes puts nothing in"));
        };
        let Swap { new, at, there, .. } = &swap;
        let mut exchange_first = there != &Expect::nothing();
        for _ in 0..TRIES {
            let tried = match exchange_first {
                true => renameat2(new, at, libc::RENAME_EXCHANGE),
                false => renameat2(new, at, libc::RENAME_NOREPLACE),
            };
            match tried {
                Ok(()) if exchange_first => return self.exchanged(&swap),
                Ok(()) => return self.end(Outcome { done: true, beside: None }, true),
                Err(error) if is_refused(&error) => return self.without_exchange(&swap),
                // Nothing at the place, or nothing of ours.
                Err(error)
                    if exchange_first
                        && error.kind() == ErrorKind::NotFound
                        && matches!(Look::at(new), Ok(Some(_))) =>
                {
                    exchange_first = false;
                }
                // Something came to the place since the engine looked.
                Err(error) if !exchange_first && error.kind() == ErrorKind::AlreadyExists => exchange_first = true,
                Err(error) => {
                    self.done()?;
                    return Err(error);
                }
            }
        }
        self.done()?;
        Err(io::Error::other(format!("what is at {} changed {TRIES} times while ours came in", at.display())))
    }

    /// Ours is at the place, and what lay there is under ours' name of its own.
    fn exchanged(self, swap: &Swap) -> io::Result<Outcome> {
        let Swap { new, at, there, other, .. } = swap;
        if let Ok(Some(look)) = as_expected(new, there) {
            // What was expected and can't go stays for the next engine, which takes it away; it is nobody's.
            let removed = remove_looked(new, &look).is_ok();
            return self.end(Outcome { done: true, beside: None }, removed);
        }
        let (outcome, settled) = match other {
            Other::Beside => match save(new, at) {
                Ok(saved) => (Outcome { done: true, beside: Some(saved) }, true),
                Err(_) => (Outcome { done: true, beside: Some(new.clone()) }, false),
            },
            Other::Back => back(swap),
        };
        self.end(outcome, settled)
    }

    /// Where the file system has no exchange: what lies at the place goes aside first, as [`take_away`] does, and ours comes
    /// in without replacing anything.
    fn without_exchange(self, swap: &Swap) -> io::Result<Outcome> {
        let Swap { new, at, there, ours, other } = swap;
        let planned = private_name(at, "goes").and_then(|private| {
            let plan = Plan::Take { private: private.clone(), at: at.clone(), expect: there.clone() };
            Note::write(&self.dir, plan).map(|take| (private, take))
        });
        let (private, take) = match planned {
            Ok(planned) => planned,
            Err(error) => {
                self.done()?;
                return Err(error);
            }
        };
        match move_aside(at, &private) {
            Err(error) if error.kind() == ErrorKind::NotFound => take.done()?,
            Err(error) => {
                take.done()?;
                self.done()?;
                return Err(error);
            }
            Ok(()) => {
                let (outcome, settled) = match as_expected(&private, there) {
                    Ok(Some(look)) => {
                        let removed = remove_looked(&private, &look).is_ok();
                        (put_free_or_drop(new, at, ours, None), removed)
                    }
                    _ if *other == Other::Back => {
                        drop_ours(new, ours);
                        give_back(&private, at)
                    }
                    _ => {
                        let put = put_free(new, at).is_ok();
                        let (outcome, settled) = match put {
                            true => match save(&private, at) {
                                Ok(saved) => (Outcome { done: true, beside: Some(saved) }, true),
                                Err(_) => (Outcome { done: true, beside: Some(private.clone()) }, false),
                            },
                            false => {
                                drop_ours(new, ours);
                                give_back(&private, at)
                            }
                        };
                        (outcome, settled)
                    }
                };
                take.end(Outcome::default(), settled)?;
                return self.end(outcome, true);
            }
        }
        let outcome = put_free_or_drop(new, at, ours, None);
        self.end(outcome, true)
    }

    /// What a killed engine left of this step, and what becomes of it now.
    fn after_a_kill(self) -> io::Result<Option<Found>> {
        match self.plan.clone() {
            Plan::Take { private, at, .. } => {
                if Look::at(&private)?.is_none() {
                    self.done()?;
                    return Ok(None);
                }
                // Nobody can tell any more whether it changed before the engine was killed: it goes back to its place, and the
                // next decision looks at it there.
                let (outcome, settled) = give_back(&private, &at);
                self.end(outcome.clone(), settled)?;
                Ok(Some(Found { at, private, outcome }))
            }
            Plan::Swap(swap) => {
                let Swap { new, at, there, ours, other } = &swap;
                if Look::at(new)?.is_none() {
                    self.done()?;
                    return Ok(None);
                }
                // Not exchanged: what is at the place is as the engine expected it, and ours, or a half of it, is under its
                // name of its own.
                let not_exchanged = match (&there.look, &there.content) {
                    (Some(look), _) => Look::whole(at)?.is_some_and(|now| look.same_but_ctime(&now)),
                    (None, None) => Look::at(at)?.is_none(),
                    (None, Some(_)) => false,
                };
                if not_exchanged || is_still(new, ours).is_some() {
                    remove_any(new)?;
                    self.done()?;
                    return Ok(None);
                }
                let (outcome, settled) = match as_expected(new, there) {
                    Ok(Some(look)) => (Outcome { done: true, beside: None }, remove_looked(new, &look).is_ok()),
                    _ => match other {
                        Other::Beside => match save(new, at) {
                            Ok(saved) => (Outcome { done: true, beside: Some(saved) }, true),
                            Err(_) => (Outcome { done: true, beside: Some(new.clone()) }, false),
                        },
                        Other::Back => back(&swap),
                    },
                };
                self.end(outcome.clone(), settled)?;
                Ok(Some(Found { at: at.clone(), private: new.clone(), outcome }))
            }
        }
    }
}

/// Takes away what lies at `at` where it is as expected: moves it to a name of its own beside the place, compares it there, and
/// removes it, or puts it back without replacing anything that came to the place meanwhile, or else leaves it beside under a
/// name that a line has to name. `notes` is the directory of the notes, which [`found`] reads at the next start.
///
/// On an error nothing was moved, and the thing is at its place.
pub fn take_away(at: &Path, notes: &Path, expect: &Expect) -> io::Result<Outcome> {
    let private = private_name(at, "goes")?;
    let note = Note::write(notes, Plan::Take { private: private.clone(), at: at.to_owned(), expect: expect.clone() })?;
    if let Err(error) = move_aside(at, &private) {
        note.done()?;
        return Err(error);
    }
    if let Ok(Some(look)) = as_expected(&private, expect)
        && remove_looked(&private, &look).is_ok()
    {
        return note.end(Outcome { done: true, beside: None }, true);
    }
    // What went of a directory by now was as expected: the rest goes back.
    let (outcome, settled) = give_back(&private, at);
    note.end(outcome, settled)
}

/// Finds what engines left that were killed while they moved something away from its place in this project, below `root`,
/// and applies the same rule: a thing that was taken away goes back to its place, or else beside it; what came out of an
/// exchange goes where it is as expected, and else stays beside or goes back as the step said. A note that a living engine
/// holds stays as it is.
pub fn found(notes: &Path, root: &Path) -> io::Result<Vec<Found>> {
    let mut found = Vec::new();
    let entries = match fs::read_dir(notes) {
        Err(error) if error.kind() == ErrorKind::NotFound => return Ok(found),
        entries => entries?,
    };
    for entry in entries {
        let path = entry?.path();
        if !path.file_name().is_some_and(|name| name.as_bytes().starts_with(b"away-")) {
            continue;
        }
        let file = match fs::File::open(&path) {
            Err(error) if error.kind() == ErrorKind::NotFound => continue,
            file => file?,
        };
        if matches!(file.try_lock(), Err(fs::TryLockError::WouldBlock)) {
            continue;
        }
        let mut text = Vec::new();
        (&file).read_to_end(&mut text)?;
        let Some(plan) = std::str::from_utf8(&text).ok().and_then(Plan::read) else {
            // A note that its engine did not finish: it moved nothing yet.
            remove_any(&path)?;
            continue;
        };
        let at = match &plan {
            Plan::Take { at, .. } => at,
            Plan::Swap(swap) => &swap.at,
        };
        if !at.starts_with(root) {
            continue;
        }
        let note = Note { dir: notes.to_owned(), path, _file: file, plan };
        found.extend(note.after_a_kill()?);
    }
    Ok(found)
}

/// Whether what is at this path holds this content ([`world::content`]). A link at the path counts as a file where it
/// leads to one, as the store puts a file by a link.
pub fn holds(path: &Path, content: &str) -> bool {
    let Ok(there) = fs::symlink_metadata(path) else { return false };
    let found = match world::kind_of(content).0 {
        world::Kind::Link if there.is_symlink() => {
            fs::read_link(path).map(|to| world::link_content(to.as_os_str().as_bytes()))
        }
        world::Kind::Tree if there.is_dir() => world::content(path, &mut |object| object.digest()),
        world::Kind::File | world::Kind::Program if fs::metadata(path).is_ok_and(|there| there.is_file()) => {
            world::content(path, &mut |object| object.digest())
        }
        _ => return false,
    };
    found.is_ok_and(|found| found == content)
}

/// A name beside the place that nobody else knows, for what goes from it or comes to it: `.NAME.incremental-WORD-PID-N`.
pub fn private_name(at: &Path, word: &str) -> io::Result<PathBuf> {
    let number = NUMBER.fetch_add(1, Ordering::Relaxed);
    name_beside(at, |file| {
        let mut name = OsString::from(".");
        name.push(file);
        name.push(format!(".incremental-{word}-{}-{number}", std::process::id()));
        name
    })
}

fn name_beside(at: &Path, name: impl FnOnce(&OsStr) -> OsString) -> io::Result<PathBuf> {
    match (at.parent(), at.file_name()) {
        (Some(dir), Some(file)) => Ok(dir.join(name(file))),
        _ => Err(io::Error::new(ErrorKind::InvalidInput, format!("{} has no directory", at.display()))),
    }
}

/// Whether what is at this path is as expected, and the look by which it is.
fn as_expected(path: &Path, expect: &Expect) -> io::Result<Option<Look>> {
    let Some(before) = Look::whole(path)? else { return Ok(None) };
    match &expect.look {
        Some(look) if !look.same_but_ctime(&before) => return Ok(None),
        Some(_) if expect.content.is_none() => return Ok(Some(before)),
        _ => {}
    }
    let Some(content) = &expect.content else { return Ok(None) };
    if !holds(path, content) {
        return Ok(None);
    }
    // The look before the read says nothing of what was written during it: the one after it has to find the same.
    Ok(Look::whole(path)?.filter(|after| *after == before))
}

/// Whether ours, at this path, still has its content, and the look by which it does.
fn is_still(path: &Path, ours: &str) -> Option<Look> {
    as_expected(path, &Expect { look: None, content: Some(ours.to_owned()) }).ok().flatten()
}

/// Removes what a look found: for a directory, what the look found in it and then the directory, which the system refuses
/// where anything else came into it meanwhile.
fn remove_looked(path: &Path, look: &Look) -> io::Result<()> {
    if look.kind != Kind::Dir {
        return fs::remove_file(path);
    }
    for (name, below) in look.below.iter().flatten().rev() {
        let at = path.join(OsStr::from_bytes(name));
        match below.kind {
            Kind::Dir => fs::remove_dir(&at)?,
            _ => fs::remove_file(&at)?,
        }
    }
    fs::remove_dir(path)
}

/// Removes what is under a name that only this engine knows.
fn remove_any(path: &Path) -> io::Result<()> {
    let removed = match fs::symlink_metadata(path) {
        Ok(there) if there.is_dir() => fs::remove_dir_all(path),
        Ok(_) => fs::remove_file(path),
        Err(error) => Err(error),
    };
    match removed {
        Err(error) if error.kind() != ErrorKind::NotFound => Err(error),
        _ => Ok(()),
    }
}

/// Ours goes where it still is ours, and else it stays where it is: somebody wrote into it.
fn drop_ours(new: &Path, ours: &str) -> Option<PathBuf> {
    match is_still(new, ours) {
        Some(look) if remove_looked(new, &look).is_ok() => None,
        _ => Some(new.to_owned()),
    }
}

/// Puts ours in without replacing anything; where something came to the place meanwhile, ours goes.
fn put_free_or_drop(new: &Path, at: &Path, ours: &str, beside: Option<PathBuf>) -> Outcome {
    match put_free(new, at) {
        Ok(()) => Outcome { done: true, beside },
        Err(_) => Outcome { done: false, beside: beside.or_else(|| drop_ours(new, ours)) },
    }
}

/// After an exchange, where what came out is somebody's: it goes back to its place, and ours goes, where ours is still as it
/// was put. Where somebody wrote into ours at the place, that stays there, and what came out stays beside.
fn back(swap: &Swap) -> (Outcome, bool) {
    let Swap { new, at, ours, .. } = swap;
    if is_still(at, ours).is_none() || renameat2(new, at, libc::RENAME_EXCHANGE).is_err() {
        return match save(new, at) {
            Ok(saved) => (Outcome { done: false, beside: Some(saved) }, true),
            Err(_) => (Outcome { done: false, beside: Some(new.clone()) }, false),
        };
    }
    match is_still(new, ours) {
        Some(look) if remove_looked(new, &look).is_ok() => (Outcome { done: false, beside: None }, true),
        _ => match save(new, at) {
            Ok(saved) => (Outcome { done: false, beside: Some(saved) }, true),
            Err(_) => (Outcome { done: false, beside: Some(new.clone()) }, false),
        },
    }
}

/// Puts what is under its name of its own back to its place without replacing anything, or else beside it.
fn give_back(private: &Path, at: &Path) -> (Outcome, bool) {
    match put_free(private, at) {
        Ok(()) => (Outcome { done: false, beside: None }, true),
        Err(_) => match save(private, at) {
            Ok(saved) => (Outcome { done: false, beside: Some(saved) }, true),
            Err(_) => (Outcome { done: false, beside: Some(private.to_owned()) }, false),
        },
    }
}

/// Gives it the first name `NAME.saved-N` beside the place that is free, which no step of the engine removes.
fn save(private: &Path, at: &Path) -> io::Result<PathBuf> {
    for number in 1..=SAVED_MAX {
        let saved = name_beside(at, |file| {
            let mut name = file.to_owned();
            name.push(format!(".saved-{number}"));
            name
        })?;
        match put_free(private, &saved) {
            Ok(()) => return Ok(saved),
            Err(error) if error.kind() == ErrorKind::AlreadyExists => continue,
            Err(error) => return Err(error),
        }
    }
    Err(io::Error::new(ErrorKind::AlreadyExists, format!("{SAVED_MAX} names beside {} are taken", at.display())))
}

/// Moves it to a name of its own that nobody else knows.
fn move_aside(from: &Path, to: &Path) -> io::Result<()> {
    match renameat2(from, to, libc::RENAME_NOREPLACE) {
        Err(error) if is_refused(&error) => fs::rename(from, to),
        moved => moved,
    }
}

/// Renames without replacing anything: fails with [`ErrorKind::AlreadyExists`] where something is at `to`.
fn put_free(from: &Path, to: &Path) -> io::Result<()> {
    match renameat2(from, to, libc::RENAME_NOREPLACE) {
        Err(error) if is_refused(&error) => {
            if fs::symlink_metadata(from)?.is_dir() {
                // No other call puts a directory in without replacing an empty one: only where nothing is there.
                match fs::symlink_metadata(to) {
                    Ok(_) => Err(io::Error::from(ErrorKind::AlreadyExists)),
                    Err(error) if error.kind() == ErrorKind::NotFound => fs::rename(from, to),
                    Err(error) => Err(error),
                }
            } else {
                fs::hard_link(from, to)?;
                fs::remove_file(from)
            }
        }
        put => put,
    }
}

fn renameat2(from: &Path, to: &Path, flags: libc::c_uint) -> io::Result<()> {
    let from = CString::new(from.as_os_str().as_bytes())?;
    let to = CString::new(to.as_os_str().as_bytes())?;
    // SAFETY: both are paths that end with a NUL byte and live for the whole call.
    let done = unsafe { libc::renameat2(libc::AT_FDCWD, from.as_ptr(), libc::AT_FDCWD, to.as_ptr(), flags) };
    match done {
        0 => Ok(()),
        _ => Err(io::Error::last_os_error()),
    }
}

/// Whether the system or the file system has no such rename.
fn is_refused(error: &io::Error) -> bool {
    matches!(error.raw_os_error(), Some(libc::EINVAL | libc::ENOSYS | libc::EOPNOTSUPP))
}

impl Plan {
    fn text(&self) -> String {
        let mut text = format!("{FIRST}\n");
        let mut line = |word: &str, value: &str| {
            let _ = writeln!(text, "{word} {value}");
        };
        let (private, at, expect) = match self {
            Self::Take { private, at, expect } => {
                line("take", "-");
                (private, at, expect)
            }
            Self::Swap(Swap { new, at, there, ours, other }) => {
                line("swap", if *other == Other::Back { "back" } else { "beside" });
                line("ours", &hex(ours.as_bytes()));
                (new, at, there)
            }
        };
        line("private", &hex(private.as_os_str().as_bytes()));
        line("at", &hex(at.as_os_str().as_bytes()));
        if let Some(content) = &expect.content {
            line("content", &hex(content.as_bytes()));
        }
        if let Some(look) = &expect.look {
            line("look", &look_text(look));
            if let Some(below) = &look.below {
                line("whole", &below.len().to_string());
                for (name, look) in below {
                    line("in", &format!("{} {}", hex(name), look_text(look)));
                }
            }
        }
        text.push_str("end\n");
        text
    }

    fn read(text: &str) -> Option<Plan> {
        let mut lines = text.lines();
        if lines.next()? != FIRST {
            return None;
        }
        let (mut kind, mut ours, mut private, mut at, mut content, mut look) = (None, None, None, None, None, None);
        let mut below: Option<Vec<(Vec<u8>, Look)>> = None;
        let (mut count, mut is_ended) = (0, false);
        for line in lines {
            let (word, value) = line.split_once(' ').unwrap_or((line, ""));
            match word {
                "take" | "swap" => kind = Some((word, value)),
                "ours" => ours = Some(String::from_utf8(unhex(value)?).ok()?),
                "private" => private = Some(path_of(value)?),
                "at" => at = Some(path_of(value)?),
                "content" => content = Some(String::from_utf8(unhex(value)?).ok()?),
                "look" => look = Some(read_look(&value.split(' ').collect::<Vec<_>>())?),
                "whole" => {
                    count = value.parse().ok()?;
                    below = Some(Vec::new());
                }
                "in" => {
                    let (name, rest) = value.split_once(' ')?;
                    below.as_mut()?.push((unhex(name)?, read_look(&rest.split(' ').collect::<Vec<_>>())?));
                }
                "end" => is_ended = true,
                _ => return None,
            }
        }
        if !is_ended || below.as_ref().is_some_and(|below| below.len() != count) {
            return None;
        }
        let look = look.map(|look: Look| Look { below, ..look });
        let expect = Expect { look, content };
        let (private, at) = (private?, at?);
        match kind? {
            ("take", _) => Some(Plan::Take { private, at, expect }),
            ("swap", other) => {
                let other = if other == "back" { Other::Back } else { Other::Beside };
                Some(Plan::Swap(Swap { new: private, at, there: expect, ours: ours?, other }))
            }
            _ => None,
        }
    }
}

fn look_text(look: &Look) -> String {
    let kind = match look.kind {
        Kind::File => "f",
        Kind::Dir => "d",
        Kind::Link => "l",
        Kind::Other => "o",
    };
    let target = look.target.as_deref().map_or_else(|| "-".to_owned(), hex);
    let Look { dev, ino, size, mode, mtime, ctime, .. } = look;
    format!("{kind} {dev} {ino} {size} {mode} {} {} {} {} {target}", mtime.0, mtime.1, ctime.0, ctime.1)
}

fn read_look(fields: &[&str]) -> Option<Look> {
    let [kind, dev, ino, size, mode, mtime, mtime_nsec, ctime, ctime_nsec, target] = fields else { return None };
    let kind = match *kind {
        "f" => Kind::File,
        "d" => Kind::Dir,
        "l" => Kind::Link,
        "o" => Kind::Other,
        _ => return None,
    };
    let target = match *target {
        "-" => None,
        target => Some(unhex(target)?),
    };
    Some(Look {
        kind,
        dev: dev.parse().ok()?,
        ino: ino.parse().ok()?,
        size: size.parse().ok()?,
        mode: mode.parse().ok()?,
        mtime: (mtime.parse().ok()?, mtime_nsec.parse().ok()?),
        ctime: (ctime.parse().ok()?, ctime_nsec.parse().ok()?),
        target,
        below: None,
    })
}

fn path_of(text: &str) -> Option<PathBuf> {
    Some(PathBuf::from(OsString::from_vec(unhex(text)?)))
}

fn hex(bytes: &[u8]) -> String {
    bytes.iter().fold(String::with_capacity(bytes.len() * 2), |mut text, byte| {
        let _ = write!(text, "{byte:02x}");
        text
    })
}

fn unhex(text: &str) -> Option<Vec<u8>> {
    if !text.len().is_multiple_of(2) {
        return None;
    }
    (0..text.len()).step_by(2).map(|at| u8::from_str_radix(text.get(at..at + 2)?, 16).ok()).collect()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_note_reads_back_as_it_was_written() {
        let look = Look {
            kind: Kind::Dir,
            dev: 1,
            ino: 2,
            size: 3,
            mode: 0o40755,
            mtime: (4, 5),
            ctime: (6, 7),
            target: None,
            below: Some(vec![(
                b"a b/c\n".to_vec(),
                Look { kind: Kind::Link, target: Some(b"to \xff".to_vec()), below: None, ..look_of_file() },
            )]),
        };
        let swap = Swap {
            new: PathBuf::from(OsString::from_vec(b"/p/.o\nut.incremental-x".to_vec())),
            at: PathBuf::from("/p/o ut"),
            there: Expect { look: Some(look), content: Some("tree abc".to_owned()) },
            ours: "abc x".to_owned(),
            other: Other::Back,
        };
        assert_eq!(Plan::read(&Plan::Swap(swap.clone()).text()), Some(Plan::Swap(swap)));
        let take = Plan::Take { private: PathBuf::from("/p/.q"), at: PathBuf::from("/p/q"), expect: Expect::nothing() };
        assert_eq!(Plan::read(&take.text()), Some(take.clone()));
        let text = take.text();
        assert_eq!(
            Plan::read(text.strip_suffix("end\n").unwrap_or(&text)),
            None,
            "a note without its end moved nothing"
        );
    }

    fn look_of_file() -> Look {
        Look {
            kind: Kind::File,
            dev: 8,
            ino: 9,
            size: 10,
            mode: 0o100644,
            mtime: (11, 12),
            ctime: (13, 14),
            target: None,
            below: None,
        }
    }
}
