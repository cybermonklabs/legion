//! Takes a thing of the project away, or puts another in its place, without losing what somebody put there after the engine
//! looked.
//!
//! The engine decides from a look at a path and acts later. What is at the path then can be another thing: somebody saved a
//! file there or wrote into it. So nothing is removed or replaced at the place itself. The thing goes to a name of its own
//! beside the place in one rename ([`take_away`]), or it changes places with what comes in, in one
//! `renameat2(RENAME_EXCHANGE)` ([`Note::put_in`]). Only there, where nobody else finds it any more, is it compared with what
//! the engine had found ([`Expect`]). The same goes. Anything else comes back to its place where that is free, or stays beside
//! it as `NAME.saved-N`, which the engine never removes and which a line has to name.
//!
//! A [`Note`] says what lies under a name of its own, so that the next engine finds it after a kill ([`found`]). That one
//! judges no content. Ours that never came to the place goes, and all else can be somebody's.
//!
//! Two writes go unnoticed. A program that has the file open since before it was moved, or that works in a directory that was
//! moved, and writes between the last look at the file there and the call that removes it, writes into a file that goes. And who
//! writes as many bytes as were there and sets the time of the last write back, all of it between the look right before the move
//! and the move, or in a directory while it is removed, is not seen where only stamps are compared.

use std::collections::BTreeMap;
use std::ffi::{OsStr, OsString};
use std::fs;
use std::io::{self, ErrorKind, Read, Write};
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::MetadataExt;
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::SystemTime;

use crate::store::{engine, remove};
use crate::world::{self, Stamp};
use crate::{On, Result};

/// What was at a path: a file, a link or a whole directory.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Look {
    /// Of the thing itself.
    pub stamp: Stamp,
    /// Where it leads, for a link.
    pub target: Option<PathBuf>,
    /// What is in it, for a directory.
    pub below: BTreeMap<OsString, Look>,
}

/// The times right before and right after a move of what was then still as the engine had found it.
type Within = Option<(SystemTime, SystemTime)>;

impl Look {
    /// What is at this path now, if anything.
    pub fn at(path: &Path) -> io::Result<Option<Look>> {
        let there = match fs::symlink_metadata(path) {
            Err(error) if error.kind() == ErrorKind::NotFound => return Ok(None),
            there => there?,
        };
        let target = there.is_symlink().then(|| fs::read_link(path)).transpose()?;
        let mut below = BTreeMap::new();
        if there.is_dir() {
            for entry in fs::read_dir(path)? {
                let name = entry?.file_name();
                let look = Self::at(&path.join(&name))?.ok_or(ErrorKind::NotFound)?;
                below.insert(name, look);
            }
        }
        Ok(Some(Look { stamp: Stamp::of(&there), target, below }))
    }

    /// Whether a look after a move found the same as this one from before it. The move itself changes one time, of the thing
    /// that is moved, and none of what is in it.
    fn is_moved_to(&self, now: &Look, (from, to): (SystemTime, SystemTime)) -> bool {
        let is_same = self.stamp == now.stamp || world::is_named_between(&self.stamp, &now.stamp, from, to);
        is_same && self.target == now.target && self.below == now.below
    }

    /// Removes what this look found, and nothing that came into a directory since. Each thing in it is looked at once more right
    /// before it goes, as a program that works in the directory still finds it by its name. Where one is another by now, that is
    /// an error, and it stays with all that is not gone yet. `from` is a time before the first of them went: of a file with more
    /// than one name each call that removes one moves the time of its last change.
    fn remove(&self, path: &Path, from: SystemTime) -> io::Result<()> {
        if !self.stamp.is_dir() {
            return fs::remove_file(path);
        }
        for (name, look) in &self.below {
            let path = path.join(name);
            let now = Stamp::of(&fs::symlink_metadata(&path)?);
            if look.stamp != now && !world::is_named_between(&look.stamp, &now, from, SystemTime::now()) {
                let name = name.to_string_lossy();
                return Err(io::Error::other(format!("somebody changed {name} in it as the engine removed it")));
            }
            look.remove(&path, from)?;
        }
        fs::remove_dir(path)
    }
}

/// What the engine had found at a place, which may go. By default nothing may.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Expect {
    /// What still has all these stamps goes without a read. Each file has to be clearly older than the look, as one that
    /// changed right before it can change once more and keep its stamp.
    pub look: Option<Look>,
    /// Anything else goes where it has this content ([`world::content`], or [`world::link_content`] for a link).
    pub content: Option<String>,
}

impl Expect {
    /// Whether this is surely what is at the path: the same by the stamp of the thing itself, or nothing where nothing was.
    pub fn is_at(&self, path: &Path) -> bool {
        match (&self.look, fs::symlink_metadata(path)) {
            (Some(look), Ok(there)) => look.stamp == Stamp::of(&there),
            (None, Err(error)) => self.content.is_none() && error.kind() == ErrorKind::NotFound,
            _ => false,
        }
    }
}

/// What becomes of somebody's thing at a place where ours comes in.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Other<'a> {
    /// Ours stays in, and somebody's lies beside it.
    Beside,
    /// Somebody's comes back to its place. Ours, with this content, goes. Where that fails, ours stays in as for the other.
    Back(&'a str),
}

/// What became of a step.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Outcome {
    /// What was at the place is gone ([`take_away`]), or ours is there ([`Note::put_in`]).
    pub done: bool,
    /// Where somebody's thing lies now, if not at its place. A line has to name it.
    pub beside: Option<PathBuf>,
    /// The time right after the move by which ours came to the place, before anything was compared. The move changes the time
    /// of its last change, and what has a later one was changed by somebody.
    pub moved: Option<SystemTime>,
}

/// What a killed engine left under a name of its own.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Found {
    /// The place that it was taken from, or was to come to.
    pub at: PathBuf,
    /// Where it lies now, if not there. Where nothing lies at this path either, it is the one that it was moved to. It never came
    /// there, or it went from there and only the note was left, or it moved on with a directory: nobody can tell which.
    pub beside: Option<PathBuf>,
}

/// Says what lies under a name of its own. It is locked for as long as this lives, so that another engine leaves both alone.
#[derive(Debug)]
pub struct Note {
    private: PathBuf,
    notes: PathBuf,
    note: PathBuf,
    file: fs::File,
}

impl Note {
    /// Before something of ours is built under this name of its own ([`private_name`]). While the note says no more, it is ours or
    /// a half of it, which the next engine removes. `notes` is the directory that [`found`] reads.
    pub fn of(notes: &Path, private: &Path) -> io::Result<Note> {
        let note = notes.join(world::digest(private.as_os_str().as_bytes()));
        let mut file = fs::File::create(&note)?;
        // Before the name is in it: a note without one says nothing yet. Only `found` of another engine can hold it now, for a
        // moment. Where the file system has no locks, that one can take this half, and the engine that builds it then says so.
        let _ = file.lock();
        file.write_all(private.as_os_str().as_bytes())?;
        Ok(Note { private: private.to_owned(), notes: notes.to_owned(), note, file })
    }

    /// Right before a move: from now on it can be somebody's, from this place, unless it is still `ours` ([`which`]).
    fn moves(&self, at: &Path, ours: &str) -> io::Result<()> {
        (&self.file).write_all(&[b"\0", at.as_os_str().as_bytes(), b"\0", ours.as_bytes(), b"\0"].concat())
    }

    /// Once nothing lies there any more, or a line names it. A note that can't go says nothing, as [`found`] finds nothing by
    /// it.
    pub fn done(self) {
        let _ = fs::remove_file(&self.note);
    }

    /// The same, where this lies beside now. What could get no other name than its own keeps its note, for the next engine.
    fn ends(self, beside: Option<&Path>) {
        if beside != Some(&self.private) {
            self.done();
        }
    }

    /// Puts ours at the place. What was `there` goes, and `other` says what becomes of anything else. Ours is not the caller's
    /// after this: it is at the place, or gone, as on an error, where nothing at the place was changed.
    pub fn put_in(self, at: &Path, there: &Expect, other: Other) -> io::Result<Outcome> {
        let outcome = self.come_in(at, there, other);
        match &outcome {
            Err(_) if remove(&self.private).is_err() => {}
            Err(_) => self.done(),
            Ok(outcome) => self.ends(outcome.beside.as_deref()),
        }
        outcome
    }

    fn come_in(&self, at: &Path, there: &Expect, other: Other) -> io::Result<Outcome> {
        const TRIES: usize = 4;
        let ours = &self.private;
        for _ in 0..TRIES {
            match put_free(ours, at) {
                Err(error) if error.kind() == ErrorKind::AlreadyExists => {}
                put => return put.map(|()| Outcome { done: true, beside: None, moved: Some(SystemTime::now()) }),
            }
            self.moves(at, &which(ours)?)?;
            let within = match moved(at, there, || rename(ours, at, How::Exchange)) {
                // Somebody took it away meanwhile.
                Err(error) if error.kind() == ErrorKind::NotFound => continue,
                Err(error) if is_refused(&error) => return self.without_exchange(at, there, other),
                within => within?,
            };
            let moved = Some(SystemTime::now());
            // What was at the place has ours' name of its own now.
            return Ok(match other {
                _ if goes(ours, there, within).unwrap_or(false) => Outcome { done: true, beside: None, moved },
                Other::Beside => Outcome { done: true, beside: Some(save(ours, at)), moved },
                Other::Back(content) => self.back(at, content, moved),
            });
        }
        Err(io::Error::other(format!("{} came and went {TRIES} times while ours came in", at.display())))
    }

    /// Exchanges them back. What somebody wrote into ours at the place meanwhile lies beside then. Where they can't be exchanged,
    /// as on a full disk, ours is still at the place, unless that is free by now. The caller has to know that: what it keeps to
    /// put the old content back must not go.
    fn back(&self, at: &Path, content: &str, moved: Option<SystemTime>) -> Outcome {
        let ours = Expect { look: None, content: Some(content.to_owned()) };
        // Ours was at the place, so what comes from there now can be somebody's.
        match self.moves(at, "").and_then(|()| rename(&self.private, at, How::Exchange)) {
            Err(_) => match give_back(&self.private, at) {
                None => Outcome::default(),
                beside => Outcome { done: true, beside, moved },
            },
            Ok(()) => {
                let is_gone = goes(&self.private, &ours, None).unwrap_or(false);
                Outcome { beside: (!is_gone).then(|| save(&self.private, at)), ..Outcome::default() }
            }
        }
    }

    /// As on NFS: what is at the place leaves it first, so for a moment nothing is there.
    fn without_exchange(&self, at: &Path, there: &Expect, other: Other) -> io::Result<Outcome> {
        let stays =
            if other == Other::Beside { |private: &Path, at: &Path| Some(save(private, at)) } else { give_back };
        let went = set_aside(at, &self.notes, there.clone())?.goes_or(stays)?;
        if went.done || other == Other::Beside {
            match put_free(&self.private, at) {
                Err(error) if went.beside.is_none() => return Err(error),
                Err(_) => {}
                Ok(()) => return Ok(Outcome { done: true, moved: Some(SystemTime::now()), ..went }),
            }
        }
        let _ = remove(&self.private);
        Ok(Outcome { done: false, ..went })
    }
}

/// A thing that was moved from its place to a name of its own. Where this goes before it is decided, the next engine finds it.
#[derive(Debug)]
pub struct Aside {
    note: Note,
    at: PathBuf,
    there: Expect,
    within: Within,
}

/// Moves what is at the place to a name of its own, so that nobody finds it while the caller decides about it. What was
/// `there` may go then. On an error nothing was moved. `notes` is the directory that [`found`] reads.
pub fn set_aside(at: &Path, notes: &Path, there: Expect) -> io::Result<Aside> {
    let note = Note::of(notes, &private_name(at))?;
    match note.moves(at, "").and_then(|()| moved(at, &there, || fs::rename(at, &note.private))) {
        Ok(within) => Ok(Aside { note, at: at.to_owned(), there, within }),
        Err(error) => {
            note.done();
            Err(error)
        }
    }
}

impl Aside {
    /// Where it lies now.
    pub fn path(&self) -> &Path {
        &self.note.private
    }

    /// Removes it where it is what was expected, and else does as [`Aside::back`]. An error says why it can't be removed: what is
    /// left of it is at its place then.
    pub fn take_away(self) -> io::Result<Outcome> {
        self.goes_or(give_back)
    }

    /// Puts it back to its place where that is still free, and beside it where not.
    pub fn back(self) -> Outcome {
        self.stays(give_back)
    }

    fn goes_or(self, stays: fn(&Path, &Path) -> Option<PathBuf>) -> io::Result<Outcome> {
        let went = goes(self.path(), &self.there, self.within);
        if let Ok(true) = went {
            self.note.done();
            return Ok(Outcome { done: true, ..Outcome::default() });
        }
        let outcome = self.stays(stays);
        went.err().filter(|_| outcome.beside.is_none()).map_or(Ok(outcome), Err)
    }

    fn stays(self, stays: fn(&Path, &Path) -> Option<PathBuf>) -> Outcome {
        let beside = stays(self.path(), &self.at);
        self.note.ends(beside.as_deref());
        Outcome { beside, ..Outcome::default() }
    }
}

/// How many things may lie aside at once: each [`Aside`] keeps its note open while it lives. Half of the files that this process
/// may still open by its soft limit, so that the rest of the run, and what decides about them, has the other half; at least one.
pub fn at_once() -> usize {
    let mut limit = libc::rlimit { rlim_cur: 0, rlim_max: 0 };
    // SAFETY: getrlimit(2) only writes the limit that it is given.
    if unsafe { libc::getrlimit(libc::RLIMIT_NOFILE, &raw mut limit) } != 0 {
        return 64;
    }
    if limit.rlim_cur == libc::RLIM_INFINITY {
        return usize::MAX;
    }
    let soft = usize::try_from(limit.rlim_cur).unwrap_or(usize::MAX);
    // Each file that is open has a name there.
    let open = fs::read_dir("/proc/self/fd").map_or(soft / 2, Iterator::count);
    (soft.saturating_sub(open) / 2).max(1)
}

/// [`set_aside`] and [`Aside::take_away`].
pub fn take_away(at: &Path, notes: &Path, there: &Expect) -> io::Result<Outcome> {
    set_aside(at, notes, there.clone())?.take_away()
}

/// What killed engines left below this root. Ours that never came to its place goes, whole or half. What can be somebody's comes
/// back to its place where that is free, and lies beside it where not, whatever it is. What a living engine works on stays as it is.
pub fn found(notes: &Path, root: &Path) -> Result<Vec<Found>> {
    let mut found = Vec::new();
    for entry in fs::read_dir(notes).on(notes.display())? {
        let note = entry.on(notes.display())?.path();
        let mut file = match fs::File::open(&note) {
            // Its engine is done with it.
            Err(error) if error.kind() == ErrorKind::NotFound => continue,
            file => file.on(note.display())?,
        };
        if matches!(file.try_lock(), Err(fs::TryLockError::WouldBlock)) {
            continue;
        }
        let mut text = Vec::new();
        file.read_to_end(&mut text).on(note.display())?;
        let parts: Vec<&[u8]> = text.split(|byte| *byte == 0).collect();
        let path = |part: &[u8]| PathBuf::from(OsStr::from_bytes(part));
        let private = path(parts[0]);
        let is_private = private.file_name().is_some_and(|name| name.to_string_lossy().contains(".incremental-"));
        // A note has its name by the whole path in it. One that a crash of the machine cut short says nothing: the rest of a path
        // can be the name of another thing.
        let is_whole = note.file_name() == Some(OsStr::new(&world::digest(parts[0])));
        if !is_whole || !is_private || !private.starts_with(root) {
            continue;
        }
        let now = match which(&private) {
            Ok(now) => Some(now),
            Err(error) if error.kind() == ErrorKind::NotFound => None,
            // Nobody can tell what lies there now, so the note stays for the next engine.
            Err(_) => continue,
        };
        // Where the last move is not whole in the note, it was never made.
        let last = parts[1..].chunks(3).rfind(|moves| moves.len() == 3);
        match last {
            Some([at, ours, _]) if now.as_ref().is_none_or(|now| now.as_bytes() != *ours) => {
                let at = path(at);
                let beside = if now.is_some() { give_back(&private, &at) } else { Some(private.clone()) };
                let is_left = now.is_some() && beside.as_ref() == Some(&private);
                found.push(Found { at, beside });
                if is_left {
                    continue;
                }
            }
            _ => remove(&private)?,
        }
        remove(&note)?;
    }
    Ok(found)
}

/// Which file, link or directory this is, by whatever name.
fn which(path: &Path) -> io::Result<String> {
    fs::symlink_metadata(path).map(|there| format!("{}:{}", there.dev(), there.ino()))
}

/// A name beside the place that nobody else knows.
pub fn private_name(at: &Path) -> PathBuf {
    static NUMBER: AtomicU64 = AtomicU64::new(0);
    at.with_file_name(format!(".incremental-{}-{}", engine(), NUMBER.fetch_add(1, Ordering::Relaxed)))
}

/// Moves what is at the place by this step, right after a look at it.
fn moved(at: &Path, there: &Expect, step: impl FnOnce() -> io::Result<()>) -> io::Result<Within> {
    let is_there = there.look.is_some() && there.is_at(at);
    let from = SystemTime::now();
    step()?;
    Ok(is_there.then(|| (from, SystemTime::now())))
}

/// Removes what a move brought to this path, where it is as expected. False where it is somebody's, and an error where it can't be
/// removed.
fn goes(path: &Path, expect: &Expect, within: Within) -> io::Result<bool> {
    let Ok(Some(look)) = Look::at(path) else { return Ok(false) };
    let is_unread = expect.look.as_ref().zip(within).is_some_and(|(then, within)| then.is_moved_to(&look, within));
    let has = |content: &String| {
        let now = match &look.target {
            Some(to) => Ok(world::link_content(to.as_os_str().as_bytes())),
            None => world::content(path, &mut |object| object.digest()),
        };
        // What was written during the read has another stamp now.
        now.is_ok_and(|now| now == *content) && matches!(Look::at(path), Ok(Some(after)) if after == look)
    };
    let is_expected = is_unread || expect.content.as_ref().is_some_and(has);
    if is_expected {
        look.remove(path, SystemTime::now())?;
    }
    Ok(is_expected)
}

/// Puts it back to its place, or beside that where something is there by now. Gives where it lies, if not at its place.
fn give_back(private: &Path, at: &Path) -> Option<PathBuf> {
    put_free(private, at).err().map(|_| save(private, at))
}

/// Gives it the first name `NAME.saved-N` that is free. Where it can have none it keeps its own.
fn save(private: &Path, at: &Path) -> PathBuf {
    for number in 1u64.. {
        let mut saved = at.as_os_str().to_owned();
        saved.push(format!(".saved-{number}"));
        match put_free(private, Path::new(&saved)) {
            Ok(()) => return PathBuf::from(saved),
            Err(error) if error.kind() == ErrorKind::AlreadyExists => {}
            Err(_) => break,
        }
    }
    private.to_owned()
}

/// Gives it this name without replacing anything: [`ErrorKind::AlreadyExists`] where something has it.
fn put_free(from: &Path, to: &Path) -> io::Result<()> {
    match rename(from, to, How::NoReplace) {
        Err(error) if is_refused(&error) => {}
        put => return put,
    }
    if !fs::symlink_metadata(from)?.is_dir() {
        fs::hard_link(from, to)?;
        return fs::remove_file(from);
    }
    // No other call can do it for a directory. An empty one that comes to this name right now is replaced.
    match fs::symlink_metadata(to) {
        Err(error) if error.kind() == ErrorKind::NotFound => fs::rename(from, to),
        there => there.and(Err(ErrorKind::AlreadyExists.into())),
    }
}

/// What [`rename`] does where something has the name.
#[derive(Clone, Copy)]
enum How {
    /// Each gets the name of the other.
    Exchange,
    /// It refuses.
    NoReplace,
}

/// Linux's `renameat2`. Where the system has none, it is refused as by a file system without it ([`is_refused`]).
#[cfg(target_os = "linux")]
fn rename(from: &Path, to: &Path, how: How) -> io::Result<()> {
    use std::ffi::CString;

    let flags = match how {
        How::Exchange => libc::RENAME_EXCHANGE,
        How::NoReplace => libc::RENAME_NOREPLACE,
    };
    let from = CString::new(from.as_os_str().as_bytes())?;
    let to = CString::new(to.as_os_str().as_bytes())?;
    // SAFETY: both are paths that end with a NUL byte and live for the whole call.
    let done = unsafe { libc::renameat2(libc::AT_FDCWD, from.as_ptr(), libc::AT_FDCWD, to.as_ptr(), flags) };
    if done == 0 { Ok(()) } else { Err(io::Error::last_os_error()) }
}

#[cfg(not(target_os = "linux"))]
fn rename(_: &Path, _: &Path, _: How) -> io::Result<()> {
    Err(io::Error::from_raw_os_error(libc::ENOSYS))
}

/// Whether the system or the file system has no such rename.
fn is_refused(error: &io::Error) -> bool {
    matches!(error.raw_os_error(), Some(libc::EINVAL | libc::ENOSYS | libc::EOPNOTSUPP))
}
