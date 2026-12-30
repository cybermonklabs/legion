//! What a unit asked already, so that a call that asks it again ends without the common state.
//!
//! Most calls bring nothing new: the unit has asked the same before, or asks for what it made itself. Under the common state
//! each of them waits for the calls of all other units. So what [`crate::world::World`] found there is noted here for the
//! unit, and a note says "nothing new" for as long as the common state would say it.
//!
//! - A note is made only while the common state is held, and has the number of the last change by then ([`Changes`]).
//! - Each change of what a note rests on gets a number while the common state is held, and so before the kernel gets the
//!   answer to the call that makes the change. Whoever learns of the change asks after that, and finds the number.
//! - A thread is known here only while the common state knows whose it is ([`Threads`]).
//!
//! Where one of these is not certain, nothing is said here, and the call takes the common state.

use crate::own::ups;
use crate::span::By;
use std::collections::HashMap;
use std::sync::atomic::{AtomicBool, AtomicU64, Ordering};
use std::sync::{Arc, Mutex, MutexGuard};

/// How many places there are for the numbers of the changes. Two paths with one place only end a note too early.
const PLACES: usize = 1 << 17;

/// A table in parts, so that threads that ask for different things do not wait for each other.
struct Parts<T>(Vec<Mutex<T>>);

impl<T: Default> Parts<T> {
    fn new(count: usize) -> Self {
        Self((0..count).map(|_| Mutex::default()).collect())
    }

    fn of(&self, hash: u64) -> MutexGuard<'_, T> {
        self.0[(hash % self.0.len() as u64) as usize].lock().unwrap_or_else(|held| held.into_inner())
    }

    fn all(&self) -> impl Iterator<Item = MutexGuard<'_, T>> {
        self.0.iter().map(|part| part.lock().unwrap_or_else(|held| held.into_inner()))
    }
}

/// A hash that goes on from the one of the bytes before.
fn hash_on(from: u64, bytes: &[u8]) -> u64 {
    bytes.iter().fold(from, |hash, byte| (hash ^ u64::from(*byte)).wrapping_mul(0x0100_0000_01b3))
}

fn hash(bytes: &[u8]) -> u64 {
    hash_on(0xcbf2_9ce4_8422_2325, bytes)
}

/// When something changed last at each path, as the number of that change. The numbers go up while the common state is held, and
/// anybody reads them.
pub struct Changes {
    last: AtomicU64,
    /// At the very path.
    at: Vec<AtomicU64>,
    /// At the path and anywhere below it.
    below: Vec<AtomicU64>,
}

impl Default for Changes {
    fn default() -> Self {
        let places = || (0..PLACES).map(|_| AtomicU64::new(0)).collect();
        Self { last: AtomicU64::new(0), at: places(), below: places() }
    }
}

impl Changes {
    fn place(hash: u64) -> usize {
        // The low bits of such a hash say little of the first bytes.
        ((hash ^ (hash >> 32)) % PLACES as u64) as usize
    }

    fn next(&self) -> u64 {
        self.last.fetch_add(1, Ordering::SeqCst) + 1
    }

    /// The number of the last change.
    pub fn last(&self) -> u64 {
        self.last.load(Ordering::SeqCst)
    }

    /// What was found for this key is not so any more.
    pub fn at(&self, key: &[u8]) {
        self.at[Self::place(hash(key))].store(self.next(), Ordering::SeqCst);
    }

    /// What was found for this path and for all below it is not so any more.
    pub fn below(&self, path: &[u8]) {
        let (place, next) = (Self::place(hash(path)), self.next());
        self.at[place].store(next, Ordering::SeqCst);
        self.below[place].store(next, Ordering::SeqCst);
    }

    fn is_same_at(&self, key: &[u8], since: u64) -> bool {
        self.at[Self::place(hash(key))].load(Ordering::SeqCst) <= since
    }

    fn is_same_above(&self, path: &[u8], since: u64) -> bool {
        let is_same = |hash: u64| self.below[Self::place(hash)].load(Ordering::SeqCst) <= since;
        ups(path).all(|at| is_same(hash(at)))
    }
}

/// Why a question brings nothing new.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Why {
    /// The unit has asked it, and nobody closed the answer. The key is that of the answer.
    Asked,
    /// The unit did itself what is there.
    Own(Rests),
}

/// What on the disk it rests on that a path is the unit's own.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Rests {
    Nothing,
    /// What was moved to this path, by its device and its inode, is still there.
    Moved(Box<[u8]>, (u64, u64)),
    /// Nothing is there since the unit took it away.
    Gone,
}

#[derive(Clone, Debug)]
pub struct Note {
    pub why: Why,
    /// The path has an open answer that only the stamp of a file stands for or stood for.
    pub is_file: bool,
    /// The number of the last change when it was noted.
    pub since: u64,
}

/// The notes of one unit.
pub struct Notes {
    /// By the path: of which program and which kind of question each one is.
    paths: Parts<HashMap<Box<[u8]>, Vec<(By, u8, Note)>>>,
    /// The unit named a path below the root by its whole path, and that is noted.
    pub whole: AtomicBool,
}

impl Default for Notes {
    fn default() -> Self {
        Self { paths: Parts::new(16), whole: AtomicBool::new(false) }
    }
}

impl Notes {
    pub fn get(&self, path: &[u8], kind: u8, by: By) -> Option<Note> {
        let part = self.paths.of(hash(path));
        part.get(path)?.iter().find(|(who, what, _)| (*who, *what) == (by, kind)).map(|(.., note)| note.clone())
    }

    /// `ends` names a kind of note about this path that ends with this one, whichever program it is of.
    pub fn put(&self, path: &[u8], kind: u8, by: By, note: Note, ends: Option<u8>) {
        let mut part = self.paths.of(hash(path));
        if !part.contains_key(path) {
            part.insert(path.into(), Vec::new());
        }
        let Some(all) = part.get_mut(path) else { return };
        all.retain(|(who, what, _)| (*who, *what) != (by, kind) && Some(*what) != ends);
        all.push((by, kind, note));
    }
}

/// Whose the calls of a thread are.
pub struct Who {
    pub program: By,
    pub process: i32,
    pub notes: Arc<Notes>,
    holds: AtomicBool,
}

impl Who {
    pub fn new(program: By, process: i32, notes: Arc<Notes>) -> Self {
        Self { program, process, notes, holds: AtomicBool::new(true) }
    }

    /// Whether the common state still says the same of the thread.
    pub fn holds(&self) -> bool {
        self.holds.load(Ordering::SeqCst)
    }
}

/// The threads of which it is certain whose calls theirs are. This is changed only while the common state is held.
pub struct Threads(Parts<HashMap<i32, Arc<Who>>>);

impl Default for Threads {
    fn default() -> Self {
        Self(Parts::new(64))
    }
}

impl Threads {
    fn of(&self, tid: i32) -> MutexGuard<'_, HashMap<i32, Arc<Who>>> {
        self.0.of(u64::from(tid.unsigned_abs()))
    }

    pub fn get(&self, tid: i32) -> Option<Arc<Who>> {
        self.of(tid).get(&tid).cloned()
    }

    pub fn put(&self, tid: i32, who: Arc<Who>) {
        self.of(tid).insert(tid, who);
    }

    pub fn forget(&self, tid: i32) {
        if let Some(who) = self.of(tid).remove(&tid) {
            who.holds.store(false, Ordering::SeqCst);
        }
    }

    pub fn clear(&self) {
        for mut part in self.0.all() {
            part.drain().for_each(|(_, who)| who.holds.store(false, Ordering::SeqCst));
        }
    }
}

impl Note {
    /// Whether nothing changed what this note about a path rests on. `key` is that of the answer to such a question.
    pub fn holds(&self, changes: &Changes, path: &[u8], key: &[u8]) -> bool {
        match self.why {
            Why::Asked => changes.is_same_at(key, self.since),
            Why::Own(_) => changes.is_same_at(path, self.since) && changes.is_same_above(path, self.since),
        }
    }
}
