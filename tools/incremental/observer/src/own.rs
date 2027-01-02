//! What the work itself did to the files, and which span did it, so that none of that counts as an input.
//!
//! Three things are told apart, since each says something else about a path:
//! - What was **made** there where nothing was, with all that is below it.
//! - What was **written**: the content of a file that was there before. Its first content has a question of its own.
//! - What was **taken away**, for as long as nothing is there.
//!
//! A change of a mode, a time or an owner makes nothing the work's own but who may do what there. Neither does a call that was refused: the recorder
//! sees a call before the kernel answers it, so what a path holds now has the last word.
//!
//! All of it goes by the one name of a place ([`crate::name`]).
//!
//! Units can be at work at the same time, so one can change what another one did. No question of the other one says that, and
//! nobody asks here who came first: [`crate::races`] says who changed what beside whom.

use crate::Got;
use crate::answer::{self, Stamp};
use crate::doings::Doings;
use crate::fast::{Map, Set};
use crate::mem;
use crate::name::{How, Names, Place, Swapped, There, Turn};
use crate::races::{BELOW, CONTENT, ENTRY, RIGHTS, Races};
use crate::span::{By, FILE, LINK, SHARED, right};
use crate::world::Call;
use libc::*;
use std::cell::Cell;
use std::collections::{BTreeMap, BTreeSet};
use std::sync::Arc;
use std::sync::atomic::Ordering::Relaxed;
use std::time::{SystemTime, UNIX_EPOCH};

/// Who did something.
#[derive(Clone, Copy)]
pub struct Doer {
    pub span: usize,
    pub program: By,
}

/// What the work made at a path.
#[derive(Clone, Copy)]
pub struct Made {
    /// Which span made it.
    pub by: Doer,
    /// Nothing was there before the run.
    pub new: bool,
    /// What was moved there, by its device and its inode. The kernel can refuse a move, and then this is not what is there.
    moved: Option<(u64, u64)>,
    /// When the call that makes it came, by the clock that gives files their times.
    since: (i64, i64),
    /// The same by [`Owned::tick`].
    turn: usize,
    /// Whether nobody may make anything there, so that the kernel refuses the call.
    is_refused: bool,
    /// The call that makes it.
    call: Option<Call>,
}

/// What was known of some places before a call was to change them. The kernel can refuse the call, and then that is so again.
pub struct Before {
    /// Whose call it is.
    by: usize,
    /// The names at which it changes something, each with all that is below it.
    at: Vec<Vec<u8>>,
    /// The moment before it, by [`Owned::tick`].
    since: usize,
    places: Vec<(Vec<u8>, Was)>,
    /// When the span last changed each of these places and directories before that, and with this call.
    moments: Vec<(Vec<u8>, [Option<u64>; 2])>,
}

/// Who said last who may do what at a place, and what was so before.
#[derive(Clone, Copy)]
struct Rights {
    by: usize,
    was: Stamp,
    mode: u32,
    owner: [u32; 2],
}

/// All that is kept of one place.
struct Was {
    made: Option<Made>,
    is_link: bool,
    is_mixed: bool,
    written: Option<Vec<Doer>>,
    rights: Option<Rights>,
    taken: Option<Doer>,
    went: Option<Stamp>,
}

/// A call that counts as made, and of which the recorder has yet to hear whether the kernel made it.
struct Open {
    number: usize,
    before: Before,
    /// Whether another call of the work used what counts since it, or changed something there.
    is_used: Cell<bool>,
    /// What the first such call found at the first of its names. The kernel was through with this one by then ([`crate::order`]), and that one
    /// had done nothing yet.
    found: Cell<Option<Found>>,
}

/// Which file is at a place, by its device and its inode, and whether that is an empty one.
#[derive(Clone, Copy)]
pub struct Found {
    pub number: (u64, u64),
    pub is_empty_file: bool,
}

impl From<stat64> for Found {
    fn from(there: stat64) -> Self {
        let is_empty_file = there.st_mode & S_IFMT == S_IFREG && there.st_size == 0;
        Self { number: (there.st_dev, there.st_ino), is_empty_file }
    }
}

impl Open {
    fn comes_another(&self) {
        self.is_used.set(true);
        if self.found.get().is_none() {
            self.found.set(answer::stat(&self.before.at[0], true).ok().map(Found::from));
        }
    }
}

impl Made {
    fn is_there(&self, path: &[u8]) -> bool {
        let is_it = |moved| answer::stat(path, false).is_ok_and(|there| (there.st_dev, there.st_ino) == moved);
        self.moved.is_none_or(is_it)
    }
}

/// Whose the answer to a question is.
pub enum Owner {
    /// What the span itself did says it.
    Own,
    /// It was there before the run, or another unit made it.
    Outside,
    /// A link or a directory of the span's own is on the way. What is asked is what is at the place itself.
    Via,
}

/// All that the work did to the files.
#[derive(Default)]
pub struct Owned {
    names: Names,
    /// Each path that is below in one of the maps of what was made, taken away and written, in order. So what the work did in one
    /// directory is found without a look at all that it ever did.
    paths: BTreeSet<Vec<u8>>,
    made: Map<Vec<u8>, Made>,
    /// Those of them that are symbolic links.
    links: Set<Vec<u8>>,
    /// The directories that one span made and in which another one made something or took something away.
    mixed: Set<Vec<u8>>,
    /// All who wrote to a file since it is there, the last one at the end. One of them can have it open still and write once
    /// more, which nobody sees. Also by its number, where it has more names ([`number`]).
    written: Map<Vec<u8>, Vec<Doer>>,
    /// Whether any file is there by its number.
    has_numbers: bool,
    rights: Map<Vec<u8>, Rights>,
    taken: Map<Vec<u8>, Doer>,
    /// The stamp of each of them from before. The kernel can have refused to take it away.
    went: Map<Vec<u8>, Stamp>,
    /// Each place that the work changed, also by the number of a file, and for its rights ([`rights_of`]).
    changed: Set<Vec<u8>>,
    /// When each span last made a call that changes a place, in nanoseconds of the system clock: by the place, which span and the
    /// moment. The moment is taken before the kernel makes the call. A directory counts where a name came to it or went from it.
    /// The moments of a unit go once its record is made; those of the client and of the processes outside the units stay, since
    /// they count for each unit that ends later.
    changed_at: BTreeMap<Vec<u8>, Vec<(usize, u64)>>,
    /// The places of [`Self::changed_at`] by the span that changed them, so that a record reads only those of the spans that
    /// count for its unit.
    changed_by: Map<usize, Set<Vec<u8>>>,
    /// A clock of its own, which goes on at each listing and at each name that comes or goes.
    clock: usize,
    /// Mostly there is none.
    open: Vec<Open>,
    /// When a name came or went by the work, by which span, and whether it was there until then.
    turns: Map<Vec<u8>, Vec<(usize, usize, bool)>>,
    /// The directories that a stranger moved for a while, and how many units had begun or ended when that was seen.
    were_away: Map<Vec<u8>, usize>,
    /// The same changes for the units that ran beside each other.
    pub races: Races,
}

/// Under what the rights at a place are kept. No path has a zero byte.
fn rights_of(name: &[u8]) -> Vec<u8> {
    [name, b"\0may"].concat()
}

/// Under what a file is kept by its number.
pub fn number(there: &stat64) -> Vec<u8> {
    number_of(there.st_dev, there.st_ino)
}

pub fn number_of(dev: u64, ino: u64) -> Vec<u8> {
    [&b"\0"[..], &dev.to_ne_bytes(), &ino.to_ne_bytes()].concat()
}

/// A path and each directory above it, without the root.
pub fn ups(path: &[u8]) -> impl Iterator<Item = &[u8]> {
    let mut end = path.len();
    std::iter::from_fn(move || {
        if end <= 1 {
            return None;
        }
        let part = &path[..end];
        end = part.iter().rposition(|byte| *byte == b'/').unwrap_or(0);
        Some(part)
    })
}

/// The directory of a path, and its name there.
pub fn split(path: &[u8]) -> (&[u8], &[u8]) {
    match path.iter().rposition(|byte| *byte == b'/') {
        Some(0) => (b"/", &path[1..]),
        Some(at) => (&path[..at], &path[at + 1..]),
        None => (b"/", path),
    }
}

/// Whether a path is this one or below it.
pub fn below(path: &[u8], at: &[u8]) -> bool {
    !at.is_empty() && path.starts_with(at) && matches!(path.get(at.len()), None | Some(b'/'))
}

/// A name in a directory.
pub fn join(dir: &[u8], name: &[u8]) -> Vec<u8> {
    let mut path = dir.to_vec();
    if path != b"/" {
        path.push(b'/');
    }
    path.extend_from_slice(name);
    path
}

impl Owned {
    /// Where a path leads. `follow` says whether a link at its end is followed.
    pub fn place(&mut self, path: &[u8], follow: bool) -> Place {
        self.names.at(self.races.now.load(Relaxed));
        let place = self.place_now(path, follow, None).0;
        self.note_strangers();
        place
    }

    /// The same for a question of a unit that began when so many had begun or ended ([`Names::for_unit`]), with what
    /// [`Names::place_with`] found at the path itself.
    pub fn place_asked(
        &mut self,
        path: &[u8],
        follow: bool,
        began: usize,
        there: Option<There>,
    ) -> (Place, Option<There>) {
        self.names.at(self.races.now.load(Relaxed)).for_unit(Some(began));
        let place = self.place_now(path, follow, there);
        self.names.for_unit(None);
        self.note_strangers();
        place
    }

    /// What was at such a place and all below it is another thing since the last look that found it as it was, and nobody of the
    /// work did that.
    fn note_strangers(&mut self) {
        for Swapped { dir, seen, how } in std::mem::take(&mut self.names.swapped) {
            let how = match how {
                How::PutBack(since) if self.copied_up_in(&dir, since) => continue,
                How::PutBack(_) => How::Back,
                how => how,
            };
            if how != How::Younger || self.nearest(&dir).is_some() {
                self.races.note_at(&dir, SHARED, ENTRY | BELOW, seen);
            }
            if how == How::Back {
                self.were_away.insert(dir, self.races.now.load(Relaxed));
            }
        }
    }

    /// Whether the work made, wrote or took away something in an entry of this directory of an overlay that is newer than that tick of the
    /// clock of the files. No name came to the directory since ([`How::PutBack`]), so that entry was there, and the first write below it
    /// from below copied it into the layer on top. That gave the directory its new time of a change.
    fn copied_up_in(&self, dir: &[u8], since: (i64, i64)) -> bool {
        let is_new = |entry: &Vec<u8>| {
            answer::born(entry).is_some_and(|(.., seconds, nanos)| mem::is_since((seconds, nanos.into()), since))
        };
        self.entries_with_own(dir).iter().any(is_new)
    }

    /// The entries of a directory at which or below which the work made, wrote or took away something ([`Self::paths`]).
    fn entries_with_own(&self, dir: &[u8]) -> BTreeSet<Vec<u8>> {
        use std::ops::Bound::{Excluded, Included, Unbounded};
        let dir = join(dir, b"");
        let (mut found, mut from) = (BTreeSet::new(), Included(dir.clone()));
        while let Some(path) = self.paths.range((from, Unbounded)).next().filter(|path| path.starts_with(&dir)) {
            let name = &path[dir.len()..];
            let end = name.iter().position(|byte| *byte == b'/');
            found.insert([&dir[..], &name[..end.unwrap_or(name.len())]].concat());
            // All below this entry is passed over. What comes next is the byte after the slash.
            from = match end {
                Some(end) => Included([&dir[..], &name[..end], &[b'/' + 1][..]].concat()),
                None => Excluded(path.clone()),
            };
        }
        found
    }

    /// The directories on the way to these places that a stranger moved for a while after the first use, each of these with when that
    /// was.
    pub fn were_away(&self, uses: &[(&Arc<Place>, usize)]) -> BTreeSet<Vec<u8>> {
        if self.were_away.is_empty() {
            return BTreeSet::new();
        }
        let of = |(place, used): &(&Arc<Place>, usize)| {
            let ways = std::iter::once(&place.name).chain(&place.by).flat_map(|at| ups(at));
            ways.filter(|up| self.were_away.get(*up).is_some_and(|at| at >= used))
                .map(<[u8]>::to_vec)
                .collect::<Vec<_>>()
        };
        uses.iter().flat_map(of).collect()
    }

    /// Somebody lists this directory, so it counts itself which one it is, and not only the one that it is in.
    pub fn lists(&mut self, dir: &[u8]) {
        self.names.at(self.races.now.load(Relaxed)).dir(dir);
        self.note_strangers();
    }

    /// Looks once more at these places, where they are directories, and at each directory on the way there.
    pub fn look_again<'a>(&mut self, places: impl Iterator<Item = &'a Place>) {
        self.names.at(self.races.now.load(Relaxed));
        let mut dirs = Set::default();
        for at in places.flat_map(|place| std::iter::once(&place.name).chain(&place.by)) {
            // Where one is among them, all above it are.
            ups(at).take_while(|up| dirs.insert(*up)).for_each(drop);
        }
        dirs.into_iter().for_each(|dir| self.names.look_again(dir));
        self.note_strangers();
    }

    fn place_now(&mut self, path: &[u8], follow: bool, there: Option<There>) -> (Place, Option<There>) {
        // What the work made is no link unless it made one, so nobody has to look.
        // Where it was to be taken away, the kernel can have refused that.
        if follow && self.made.contains_key(path) && !self.links.contains(path) && !self.taken.contains_key(path) {
            let place = self.names.place(path, false);
            if place.name == path && place.by.is_empty() {
                return (place, there);
            }
        }
        self.names.place_with(path, follow, there)
    }

    /// The call gives the directory at this path other rights or another time.
    pub fn stamps_dir(&mut self, path: &[u8]) {
        let name = self.place(path, true).name;
        self.names.stamps(&name);
        self.note_strangers();
    }

    /// The call can turn what is at this path ([`Names::turns`]).
    pub fn turns_dir(&mut self, path: &[u8], turn: Turn) {
        // Nothing is below what is no directory.
        let is_dir = || answer::stat(path, false).is_ok_and(|there| there.st_mode & S_IFMT == S_IFDIR);
        let turn = if turn == Turn::Moves && !is_dir() { Turn::Link } else { turn };
        let name = self.place(path, false).name;
        // Nobody can tell afterwards whether it was still the same one.
        self.names.look_again(&name);
        self.note_strangers();
        // Where the path leads can be another place by the time of the call.
        [path, &name].into_iter().for_each(|at| self.names.turns(at, turn));
    }

    /// Whose the answer to a question of this kind about a place is. `is_own` says whether what another span did counts for
    /// `target` too.
    pub fn owner(&self, place: &Place, kind: u8, target: usize, is_own: &dyn Fn(usize) -> bool) -> Owner {
        self.owner_and_back(place, kind, target, is_own).0
    }

    /// The same, with whether something is there again though the span took away what was there ([`Owned::is_back`]).
    pub fn owner_and_back(
        &self,
        place: &Place,
        kind: u8,
        target: usize,
        is_own: &dyn Fn(usize) -> bool,
    ) -> (Owner, bool) {
        let is_back = Cell::new(false);
        let owner = if self.changed.is_empty() {
            Owner::Outside
        } else if self.is_own(&place.name, kind, target, is_own, &is_back) {
            self.uses(&place.name);
            Owner::Own
        } else if let Some(at) = place.by.iter().find(|at| self.is_own(at, LINK, target, is_own, &Cell::new(false))) {
            self.uses(at);
            Owner::Via
        } else {
            Owner::Outside
        };
        (owner, is_back.get())
    }

    fn is_own(
        &self,
        name: &[u8],
        kind: u8,
        target: usize,
        is_own: &dyn Fn(usize) -> bool,
        is_back: &Cell<bool>,
    ) -> bool {
        // Who wrote says what is in a file, whoever made it.
        if kind == FILE {
            let are_own = |all: &Vec<Doer>| all.iter().all(|by| is_own(by.span));
            if self.by_number(name).and_then(|number| self.written.get(&number)).is_some_and(|all| !are_own(all)) {
                return false;
            }
            if let Some(all) = self.written.get(name) {
                return are_own(all);
            }
        }
        // The same for who may do what there, which a write leaves as it is. A call that was refused moved no time. One that was made may not
        // have moved it either, where the thing had changed within the same tick of the clock: then the mode or the owner tells it.
        let is_done = |Rights { was, mode, owner, .. }: &Rights| {
            let is_other = |now: stat64| {
                answer::stamp(&now).ctime != was.ctime || (now.st_mode, [now.st_uid, now.st_gid]) != (*mode, *owner)
            };
            answer::stat(name, true).is_ok_and(is_other)
        };
        if right(kind).is_some()
            && let Some(rights) = self.rights.get(name)
            && is_done(rights)
        {
            return is_own(rights.by);
        }
        for at in ups(name) {
            let is_exact = at.len() == name.len();
            // Below a directory that belongs to no unit, another unit can have made something, or can make it at the next
            // run. So there only the very path tells.
            let counts = |by: &Doer| by.span == target || (is_exact && is_own(by.span));
            if let Some(by) = self.taken.get(at) {
                // Also where it is still there: then the call that takes it away can be under way.
                if !counts(by) {
                    return false;
                }
                match answer::stat(at, false) {
                    Ok(there) if self.is_another(at, &there) => is_back.set(true),
                    Err(_) if is_exact => return true,
                    _ => {}
                }
            }
            if let Some(made) = self.made_there(at) {
                return counts(&made.by);
            }
        }
        false
    }

    /// Under what a file is kept that has more names, where any is.
    fn by_number(&self, name: &[u8]) -> Option<Vec<u8>> {
        let there = self.has_numbers.then(|| answer::stat(name, true).ok()).flatten()?;
        Some(number(&there))
    }

    pub fn tick(&mut self) -> usize {
        self.clock += 1;
        self.clock
    }

    /// The name at a path comes or goes.
    fn turns(&mut self, name: &[u8], by: usize, was_there: bool) {
        let now = self.tick();
        self.turns.entry(name.to_vec()).or_default().push((now, by, was_there));
    }

    /// Whether a name was there when these spans changed it first after this time. `None` where they did not.
    pub fn was_there(&self, name: &[u8], after: usize, is_own: &dyn Fn(usize) -> bool) -> Option<bool> {
        let mut turns = self.turns.get(name)?.iter();
        turns.find(|(when, by, _)| *when > after && is_own(*by)).map(|(.., was_there)| *was_there)
    }

    /// What the work made at this very path.
    pub fn made_at(&self, path: &[u8]) -> Option<&Made> {
        self.uses(path);
        self.made_there(path)
    }

    fn made_there(&self, path: &[u8]) -> Option<&Made> {
        self.made.get(path).filter(|made| made.is_there(path))
    }

    /// What these spans made at this very path, where it is gone and nobody of the work took it away: when that was, and by which call. The
    /// kernel can have refused to make it. Then nothing came into the directory either, and that has the time from before. Or it is not
    /// through with that call yet ([`mem::until_made`]).
    pub fn missed(&self, name: &[u8], is_own: &dyn Fn(usize) -> bool) -> Option<(usize, Option<Call>)> {
        let made = self.made.get(name).filter(|made| !made.is_refused && is_own(made.by.span))?;
        if self.taken.contains_key(name) || answer::stat(name, false).is_ok() {
            return None;
        }
        // What is below a directory goes with it. One of that name that came later never had it.
        let is_another =
            |at| self.taken.contains_key(at) || self.made.get(at).is_some_and(|above| above.turn > made.turn);
        let dir = split(name).0;
        if ups(dir).any(is_another) {
            return None;
        }
        match answer::stat(dir, false) {
            Ok(there) => mem::is_since(answer::stamp(&there).ctime, made.since).then_some((made.turn, made.call)),
            Err(_) => self.missed(dir, is_own),
        }
    }

    /// What the work made at a path or the closest above it.
    fn nearest(&self, path: &[u8]) -> Option<&Made> {
        ups(path).find_map(|at| self.made_at(at))
    }

    /// Whether these spans made it, or a directory above it, where nothing was before the run.
    pub fn is_new(&self, path: &[u8], is_own: &dyn Fn(usize) -> bool) -> bool {
        ups(path).any(|at| self.made_at(at).is_some_and(|made| made.new && is_own(made.by.span)))
    }

    /// Which span made what is at a path, wrote to it or took it away.
    pub fn doer(&self, path: &[u8]) -> Option<usize> {
        let at = self.written.get(path).and_then(|all| all.last()).or_else(|| self.taken.get(path));
        at.or_else(|| self.nearest(path).map(|made| &made.by)).map(|by| by.span)
    }

    /// Whether this program did all that the work did at a path. Which one said who may do what there is not known.
    pub fn is_only_of(&self, path: &[u8], program: By) -> bool {
        let is_its = |by: &Doer| by.program == program;
        !self.rights.contains_key(path)
            && match (self.written.get(path), self.taken.get(path)) {
                (Some(all), _) => all.iter().all(is_its),
                (None, Some(by)) => is_its(by),
                (None, None) => self.nearest(path).is_some_and(|made| is_its(&made.by)),
            }
    }

    /// Whether all in a directory is this span's own.
    pub fn is_alone_in(&self, dir: &[u8], target: usize) -> bool {
        self.nearest(dir).is_some_and(|made| made.by.span == target) && !self.mixed.contains(dir)
    }

    /// The names that these spans made or took away in these directories. They are no part of the question for the names
    /// there: before it made or took one away, the span asked what was there.
    pub fn names(&self, dirs: &Set<&[u8]>, is_own: &dyn Fn(usize) -> bool) -> Map<Vec<u8>, Vec<Vec<u8>>> {
        let is_its = |path: &Vec<u8>| {
            self.made.get(path).is_some_and(|made| is_own(made.by.span))
                || self.taken.get(path).is_some_and(|by| is_own(by.span))
        };
        let names = |dir: &[u8]| -> Vec<Vec<u8>> {
            self.right_in(dir).into_iter().filter(|path| is_its(path)).map(|path| split(path).1.to_vec()).collect()
        };
        dirs.iter().map(|dir| (dir.to_vec(), names(dir))).filter(|(_, names)| !names.is_empty()).collect()
    }

    /// The paths of [`Self::paths`] whose directory this is.
    fn right_in(&self, dir: &[u8]) -> Vec<&Vec<u8>> {
        let dir = join(dir, b"");
        let (mut found, mut from) = (Vec::new(), Some(dir.clone()));
        while let Some(at) = from.take() {
            for path in self.paths.range(at..) {
                let Some(name) = path.strip_prefix(&dir[..]) else { break };
                let Some(end) = name.iter().position(|byte| *byte == b'/') else {
                    found.push(path);
                    continue;
                };
                // All below this one is passed over. What comes next is the byte after the slash.
                from = Some([&dir, &name[..end], &[b'/' + 1]].concat());
                break;
            }
        }
        found
    }

    /// The paths of [`Self::paths`] that are below this one.
    fn all_below(&self, dir: &[u8]) -> Vec<Vec<u8>> {
        let dir = join(dir, b"");
        self.paths.range(dir.clone()..).take_while(|path| path.starts_with(&dir)).cloned().collect()
    }

    /// For each place that a span changed of which `is_own` says yes, the moment of the last call of those spans that changed
    /// it ([`Owned::changed_at`]). Only the places of those spans are read. The moments of `target` go then, since its record is
    /// made: so what a record costs goes with what its unit and the spans that count for it changed, and not with the units
    /// before it.
    pub fn changed_at(&mut self, target: usize, is_own: &dyn Fn(usize) -> bool) -> Vec<(Vec<u8>, u64)> {
        let mut changed: BTreeMap<&[u8], u64> = BTreeMap::new();
        for places in self.changed_by.iter().filter(|(span, _)| is_own(**span)).map(|(_, places)| places) {
            for place in places {
                if changed.contains_key(place.as_slice()) {
                    continue;
                }
                let all = self.changed_at.get(place).into_iter().flatten();
                if let Some(at) = all.filter(|(span, _)| is_own(*span)).map(|(_, at)| *at).max() {
                    changed.insert(place, at);
                }
            }
        }
        let changed: Vec<(Vec<u8>, u64)> = changed.into_iter().map(|(place, at)| (place.to_vec(), at)).collect();
        for place in self.changed_by.remove(&target).unwrap_or_default() {
            if let Some(all) = self.changed_at.get_mut(&place) {
                all.retain(|(span, _)| *span != target);
                if all.is_empty() {
                    self.changed_at.remove(&place);
                }
            }
        }
        changed
    }

    /// A call of this span is about to change what is at a path, or the names in its directory where `in_dir`.
    fn changes_now(&mut self, name: &[u8], span: usize, in_dir: bool) {
        let since = SystemTime::now().duration_since(UNIX_EPOCH).unwrap_or_default();
        let now = u64::try_from(since.as_nanos()).unwrap_or(u64::MAX);
        let dir = in_dir.then(|| split(name).0);
        let its = self.changed_by.entry(span).or_default();
        for path in std::iter::once(name).chain(dir) {
            let all = self.changed_at.entry(path.to_vec()).or_default();
            all.retain(|(by, _)| *by != span);
            all.push((span, now));
            its.insert(path.to_vec());
        }
    }

    /// The content of the file at a path is about to be another one. Each name of the file whose first content has a question
    /// has to be given.
    pub fn write(&mut self, name: &[u8], by: Doer) {
        self.changes(name);
        self.races.note(name, by.span, CONTENT);
        self.changes_now(name, by.span, false);
        self.changed.insert(name.to_vec());
        self.paths.insert(name.to_vec());
        let maker = self.made.get(name).map(|made| made.by);
        let mut keys = vec![name.to_vec()];
        // A file that had more names stays under its number: who wrote to it by another name did not see this.
        if let Ok(there) = answer::stat(name, true)
            && (there.st_nlink > 1
                || self.has_numbers && self.changed.contains(&number(&there))
                || self.races.has(&number(&there)))
        {
            self.has_numbers = true;
            let number = number(&there);
            self.races.note_number(&number, name, by.span, CONTENT);
            self.changed.insert(number.to_vec());
            keys.push(number);
        }
        for key in keys {
            let all = self.written.entry(key).or_insert_with(|| maker.into_iter().collect());
            all.retain(|one| (one.span, one.program) != (by.span, by.program));
            all.push(by);
        }
    }

    /// Whether this span made the file at a place, or wrote to it.
    pub fn has_written(&self, name: &[u8], span: usize) -> bool {
        self.written.get(name).is_some_and(|all| all.iter().any(|by| by.span == span))
            || self.made.get(name).is_some_and(|made| made.by.span == span)
    }

    /// What is known of the file with these names, to which this span is about to write.
    pub fn before_write(&self, names: &[Vec<u8>], by: usize) -> Before {
        let at: Vec<&[u8]> = names.iter().map(Vec::as_slice).collect();
        self.before(by, &at, answer::stat(at[0], true).ok().map(|there| number(&there)))
    }

    /// Who may do what at a path is about to be another one. `there` is what a look gives until then.
    pub fn sets_rights(&mut self, name: &[u8], by: usize, there: &stat64) {
        self.changes(name);
        // Whether a file may be run is in the answer about its content too.
        let how = if there.st_mode & S_IFMT == S_IFREG { RIGHTS | CONTENT } else { RIGHTS };
        self.races.note(name, by, how);
        if how & CONTENT != 0 && there.st_nlink > 1 {
            self.races.note_number(&number(there), name, by, how);
        }
        self.changes_now(name, by, false);
        self.changed.insert(rights_of(name).to_vec());
        let (was, mode, owner) = (answer::stamp(there), there.st_mode, [there.st_uid, there.st_gid]);
        self.rights.insert(name.to_vec(), Rights { by, was, mode, owner });
    }

    /// Whether something is where the work took away what was there, at this place or above it, though nobody of the work made it.
    pub fn is_back(&self, name: &[u8]) -> bool {
        self.away(name).is_some_and(|at| answer::stat(at, false).is_ok_and(|there| self.is_another(at, &there)))
    }

    /// Whether the work took away what was at this place or above it, and nobody of it made something there since.
    pub fn is_away(&self, name: &[u8]) -> bool {
        self.away(name).is_some()
    }

    fn away<'a>(&self, name: &'a [u8]) -> Option<&'a [u8]> {
        if self.taken.is_empty() { None } else { ups(name).find(|at| self.taken.contains_key(*at)) }
    }

    /// Whether what is at a place from which the work took something away is not that very thing.
    fn is_another(&self, taken: &[u8], there: &stat64) -> bool {
        self.went.get(taken) != Some(&answer::stamp(there))
    }

    /// What is at a path is about to go. It has this stamp now.
    pub fn takes(&mut self, name: &[u8], by: Doer, was: Stamp) {
        self.take(name, by);
        self.went.insert(name.to_vec(), was);
    }

    /// The kernel did not do what this span asked for: to take away what is at a name, or to move it to another one. So nothing of that
    /// counts as done. Says whether the very thing is there still that was there before.
    pub fn stays(&mut self, name: &[u8], to: Option<&[u8]>, by: usize) -> bool {
        let is_as_before = answer::stat(name, false).is_ok_and(|there| !self.is_another(name, &there));
        // Another thread can have made something there since, or taken that away.
        if self.taken.get(name).is_some_and(|taken| taken.span == by) {
            self.taken.remove(name);
            self.went.remove(name);
        }
        if let Some(to) = to
            && self.made.get(to).is_some_and(|made| made.by.span == by && !made.is_there(to))
        {
            self.made.remove(to);
        }
        is_as_before
    }

    fn take(&mut self, name: &[u8], by: Doer) {
        self.changes(name);
        self.races.note(name, by.span, ENTRY);
        self.changes_now(name, by.span, true);
        self.changed.insert(name.to_vec());
        self.mix(name, by);
        // Another file can get its number.
        if self.has_numbers
            && let Ok(there) = answer::stat(name, false)
            && there.st_nlink == 1
        {
            let number = number(&there);
            self.written.remove(&number);
            self.changed.remove(&number);
        }
        self.forget(name);
        self.turns(name, by.span, true);
        self.links.remove(name);
        self.paths.insert(name.to_vec());
        self.taken.insert(name.to_vec(), by);
    }

    fn was(&self, name: &[u8]) -> Was {
        Was {
            made: self.made.get(name).copied(),
            is_link: self.links.contains(name),
            is_mixed: self.mixed.contains(name),
            written: self.written.get(name).cloned(),
            rights: self.rights.get(name).copied(),
            taken: self.taken.get(name).copied(),
            went: self.went.get(name).copied(),
        }
    }

    fn is_again(&mut self, name: &[u8], was: Was) {
        fn puts<T>(all: &mut Map<Vec<u8>, T>, name: &[u8], was: Option<T>) {
            match was {
                Some(was) => _ = all.insert(name.to_vec(), was),
                None => _ = all.remove(name),
            }
        }
        puts(&mut self.made, name, was.made);
        puts(&mut self.written, name, was.written);
        puts(&mut self.rights, name, was.rights);
        puts(&mut self.taken, name, was.taken);
        puts(&mut self.went, name, was.went);
        for (all, was) in [(&mut self.links, was.is_link), (&mut self.mixed, was.is_mixed)] {
            if was {
                all.insert(name.to_vec());
            } else {
                all.remove(name);
            }
        }
    }

    /// When this span last changed what is at a place ([`Self::changed_at`]).
    fn moment(&self, name: &[u8], span: usize) -> Option<u64> {
        self.changed_at.get(name)?.iter().find(|(by, _)| *by == span).map(|(_, at)| *at)
    }

    /// What is known of these names and of all that is below them, and when this span changed something in their directories.
    fn before(&self, by: usize, at: &[&[u8]], more: impl IntoIterator<Item = Vec<u8>>) -> Before {
        let places: BTreeSet<Vec<u8>> = at.iter().map(|name| name.to_vec()).chain(more).collect();
        let dirs = at.iter().map(|name| split(name).0.to_vec());
        Before {
            by,
            at: at.iter().map(|name| name.to_vec()).collect(),
            since: self.clock,
            moments: places.iter().cloned().chain(dirs).map(|at| (at.clone(), [self.moment(&at, by), None])).collect(),
            places: places.into_iter().map(|at| (at.clone(), self.was(&at))).collect(),
        }
    }

    /// The call that was to change this counts as made from now on, and [`Owned::hears`] says whether the kernel made it. Gives the number
    /// of it.
    pub fn waits(&mut self, mut before: Before) -> usize {
        for (at, moments) in &mut before.moments {
            moments[1] = self.moment(at, before.by);
        }
        let number = self.tick();
        self.open.push(Open { number, before, is_used: Cell::new(false), found: Cell::new(None) });
        number
    }

    /// What was at the place of the call with this number before any other call of the work did something there, where one came.
    pub fn found(&self, number: usize) -> Option<Found> {
        self.open.iter().find(|one| one.number == number)?.found.get()
    }

    /// Whether the kernel made the call with this number. If it did not, nothing of that counts any more: else what somebody else puts
    /// there would count as the span's own. Gives `false` where another call of the work already used what counted since this one, or
    /// changed something there. Nobody can say then what it found.
    pub fn hears(&mut self, number: usize, is_made: bool) -> bool {
        let Some(at) = self.open.iter().position(|one| one.number == number) else { return true };
        let Open { before, is_used, .. } = self.open.swap_remove(at);
        if is_made || is_used.get() {
            return is_made;
        }
        for (name, was) in before.places {
            self.is_again(&name, was);
        }
        for name in &before.at {
            if let Some(all) = self.turns.get_mut(name) {
                all.retain(|(when, ..)| *when <= before.since);
            }
        }
        for (name, [was, with_it]) in before.moments {
            // In a directory the span can have changed something else since.
            if self.moment(&name, before.by) != with_it {
                continue;
            }
            let all = self.changed_at.entry(name.clone()).or_default();
            all.retain(|(by, _)| *by != before.by);
            all.extend(was.map(|was| (before.by, was)));
            if all.is_empty() {
                self.changed_at.remove(&name);
            }
            if was.is_none()
                && let Some(its) = self.changed_by.get_mut(&before.by)
            {
                its.remove(&name);
            }
        }
        true
    }

    /// Another call uses what counts at a place.
    fn uses(&self, name: &[u8]) {
        for one in &self.open {
            if one.before.at.iter().any(|at| below(name, at)) {
                one.comes_another();
            }
        }
    }

    /// Another call changes what is at a place, and all below it.
    fn changes(&self, name: &[u8]) {
        self.uses(name);
        for one in &self.open {
            if one.before.at.iter().any(|at| below(at, name)) {
                one.comes_another();
            }
        }
    }

    /// Something is about to be made at a path. `new` says that nothing is there now.
    pub fn make(&mut self, name: &[u8], by: Doer, new: bool, is_link: bool) -> Before {
        let before = self.before(by.span, &[name], None);
        self.makes(name, by, new, is_link);
        before
    }

    fn makes(&mut self, name: &[u8], by: Doer, new: bool, is_link: bool) {
        self.changes(name);
        self.races.note(name, by.span, ENTRY);
        self.changes_now(name, by.span, true);
        self.changed.insert(name.to_vec());
        self.mix(name, by);
        self.forget(name);
        if is_link {
            self.links.insert(name.to_vec());
        } else {
            self.links.remove(name);
        }
        self.turns(name, by.span, !new);
        let (since, turn, call) = (mem::file_tick(), self.clock, Doings::call());
        let is_refused = matches!(answer::may(split(name).0, "write"), Got::Found(how) if how != "yes");
        let was_taken = self.taken.remove(name).is_some();
        self.went.remove(name);
        // What a run makes, takes away and makes again was not there before it either.
        let new = self.made.get(name).map_or(new && !was_taken, |before| before.new);
        self.paths.insert(name.to_vec());
        self.made.insert(name.to_vec(), Made { by, new, moved: None, since, turn, is_refused, call });
    }

    /// Another file is about to be at a path, or none.
    fn forget(&mut self, name: &[u8]) {
        self.written.remove(name);
        self.rights.remove(name);
    }

    /// A name comes to the directory of a path, or goes from it.
    fn mix(&mut self, name: &[u8], by: Doer) {
        let dir = split(name).0;
        if self.nearest(dir).is_some_and(|made| made.by.span != by.span) {
            self.paths.insert(dir.to_vec());
            self.mixed.insert(dir.to_vec());
        }
    }

    /// What is at `from`, a directory if `is_dir`, is about to be at `to`.
    pub fn rename(&mut self, from: &[u8], to: &[u8], by: Doer, new: bool, is_link: bool, is_dir: bool) -> Before {
        let carried = self.all_below(from).into_iter().map(|path| [to, &path[from.len()..]].concat());
        let more: Vec<_> = if is_dir { carried.chain(self.all_below(to)).collect() } else { Vec::new() };
        let before = self.before(by.span, &[from, to], more);
        let is_mixed = self.mixed.contains(from);
        let was = answer::stat(from, false).ok().map(|there| answer::stamp(&there));
        let moved = was.map(|was| (was.dev, was.ino));
        if is_dir {
            self.carry(from, to);
        }
        self.take(from, by);
        was.and_then(|was| self.went.insert(from.to_vec(), was));
        self.makes(to, by, new, is_link);
        self.races.note(from, by.span, BELOW);
        self.races.note(to, by.span, BELOW);
        if let Some(made) = self.made.get_mut(to) {
            made.moved = moved;
        }
        if is_dir {
            // What is below it is there under the new names from now on.
            let (turn, call) = (self.clock, Doings::call());
            for path in std::iter::once(to.to_vec()).chain(self.all_below(to)) {
                if let Some(made) = self.made.get_mut(&path) {
                    (made.turn, made.call) = (turn, call);
                }
            }
        }
        if is_mixed {
            self.mixed.insert(to.to_vec());
        }
        before
    }

    /// The same for all below a directory. It stays at its old names too, since the kernel can refuse the move.
    fn carry(&mut self, from: &[u8], to: &[u8]) {
        // All is read before anything is set, since one of these can be below the other where the kernel refuses the move.
        let all: Vec<_> = self
            .all_below(from)
            .into_iter()
            .map(|path| {
                let (is_link, is_mixed) = (self.links.contains(&path), self.mixed.contains(&path));
                let (made, written) = (self.made.get(&path).copied(), self.written.get(&path).cloned());
                let (taken, went) = (self.taken.get(&path).copied(), self.went.get(&path).copied());
                ([to, &path[from.len()..]].concat(), is_link, is_mixed, made, written, taken, went)
            })
            .collect();
        for (new, is_link, is_mixed, made, written, taken, went) in all {
            self.links.extend(is_link.then(|| new.clone()));
            self.mixed.extend(is_mixed.then(|| new.clone()));
            self.made.extend(made.map(|made| (new.clone(), made)));
            self.written.extend(written.map(|all| (new.clone(), all)));
            self.taken.extend(taken.map(|by| (new.clone(), by)));
            self.went.extend(went.map(|was| (new.clone(), was)));
            self.paths.insert(new);
        }
        let moments: Vec<_> = self
            .changed_at
            .range(from.to_vec()..)
            .take_while(|(path, _)| path.starts_with(from))
            .filter(|(path, _)| path.get(from.len()) == Some(&b'/'))
            .map(|(path, all)| ([to, &path[from.len()..]].concat(), all.clone()))
            .collect();
        for (path, all) in moments {
            for (span, _) in &all {
                self.changed_by.entry(*span).or_default().insert(path.clone());
            }
            self.changed_at.insert(path, all);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::span::{UNKNOWN, WRITE};

    /// The kernel has the same time for both where a thing gets other rights within the tick of the clock in which it was made, and then the
    /// time alone says that the call was refused. So here the time is put in as the kernel would give it.
    #[test]
    fn a_right_that_the_work_gave_itself_is_its_own_also_within_the_tick_in_which_the_thing_was_made() {
        use std::os::unix::fs::PermissionsExt;
        let at = std::env::temp_dir().canonicalize().unwrap().join(format!("observer-rights-{}", std::process::id()));
        std::fs::create_dir(&at).unwrap();
        let name = at.as_os_str().as_encoded_bytes();
        std::fs::set_permissions(&at, std::fs::Permissions::from_mode(0o755)).unwrap();
        let now = answer::stat(name, true).unwrap();
        let is_own = |before: &dyn Fn(&mut stat64)| {
            let (mut owned, mut there) = (Owned::default(), now);
            before(&mut there);
            owned.sets_rights(name, 7, &there);
            owned.is_own(name, WRITE, 7, &|by| by == 7, &Cell::new(false))
        };
        let found = [
            is_own(&|_| {}),
            is_own(&|was| was.st_mode ^= 0o200),
            is_own(&|was| was.st_gid += 1),
            is_own(&|was| was.st_ctime -= 1),
        ];
        std::fs::remove_dir(&at).unwrap();
        assert_eq!(found, [false, true, true, true], "nothing is otherwise; the mode is; the group is; the time is");
    }

    /// The work makes, writes, takes away and moves names that are beginnings of each other. What is found by the order of the paths is what
    /// a look at all of them finds.
    #[test]
    fn what_was_done_in_a_directory_is_found_without_a_look_at_all() {
        let mut state = 7_u64;
        let mut any = |below: usize| {
            state = state.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407);
            (state >> 33) as usize % below
        };
        let (mut found, mut carried) = (0, 0);
        for _ in 0..40 {
            let mut owned = Owned::default();
            for _ in 0..60 {
                let mut path = || {
                    let names = [&b"a"[..], b"a-b", b"a0", b"ab", b"a.b"];
                    (0..=any(3)).fold(b"/not there".to_vec(), |at, _| join(&at, names[any(names.len())]))
                };
                let (from, to) = (path(), path());
                let by = Doer { span: 7 + any(3), program: UNKNOWN };
                match any(5) {
                    0 | 1 => _ = owned.make(&from, by, true, any(3) == 0),
                    2 => owned.write(&from, by),
                    3 => owned.take(&from, by),
                    _ => {
                        let below_it = |owned: &Owned, at: &[u8]| -> Map<Vec<u8>, String> {
                            let doers = |all: &[Doer]| all.iter().map(|by| by.span).collect::<Vec<_>>();
                            let paths = owned.made.keys().chain(owned.taken.keys()).chain(owned.written.keys());
                            let paths = paths.chain(&owned.mixed);
                            let is_below = |path: &&Vec<u8>| path.len() > at.len() && below(path, at);
                            let says = |path: &Vec<u8>| {
                                let made = owned.made.get(path).map(|made| (made.by.span, made.new));
                                let taken = owned.taken.get(path).map(|by| by.span);
                                let written = owned.written.get(path).map(|all| doers(all));
                                let links = (owned.links.contains(path), owned.mixed.contains(path));
                                (path[at.len()..].to_vec(), format!("{made:?} {taken:?} {written:?} {links:?}"))
                            };
                            paths.filter(is_below).map(says).collect()
                        };
                        let was = below_it(&owned, &from);
                        // The kernel refuses these, and there nobody can tell what is below.
                        if !below(&to, &from) && !below(&from, &to) {
                            let there = below_it(&owned, &to);
                            owned.rename(&from, &to, by, true, false, true);
                            let now = below_it(&owned, &to);
                            let is_new = |path: &&Vec<u8>| !there.contains_key(*path);
                            for path in was.keys().filter(is_new) {
                                assert_eq!(now.get(path), was.get(path), "{}", answer::text(path));
                                carried += 1;
                            }
                        }
                    }
                }
            }
            let all = [&owned.links, &owned.mixed].into_iter().flatten();
            let all = all.chain(owned.made.keys()).chain(owned.taken.keys()).chain(owned.went.keys());
            for path in all.chain(owned.written.keys()) {
                assert!(owned.paths.contains(path), "{}", answer::text(path));
            }
            let dirs: BTreeSet<&[u8]> = owned.paths.iter().flat_map(|path| ups(path)).chain([&b"/"[..]]).collect();
            for dir in dirs {
                for span in 7..10 {
                    let made = owned.made.iter().map(|(path, made)| (path, made.by.span));
                    let done = made.chain(owned.taken.iter().map(|(path, by)| (path, by.span)));
                    let its = done.filter(|(path, by)| *by == span && split(path).0 == dir);
                    let all: BTreeSet<Vec<u8>> = its.map(|(path, _)| split(path).1.to_vec()).collect();
                    let names = owned.names(&Set::from_iter([dir]), &|by| by == span).remove(dir).unwrap_or_default();
                    assert_eq!(names, all.into_iter().collect::<Vec<_>>(), "{}", answer::text(dir));
                    found += names.len();
                }
                let entry = |path: &Vec<u8>| ups(path).find(|up| split(up).0 == dir).map(<[u8]>::to_vec);
                let entries: BTreeSet<Vec<u8>> = owned.paths.iter().filter_map(entry).collect();
                assert_eq!(owned.entries_with_own(dir), entries, "{}", answer::text(dir));
            }
        }
        assert!(found > 500 && carried > 100, "{found} {carried}");
    }

    /// On an overlay, the first write of the work into a directory from below gives it a new time.
    #[test]
    fn a_directory_that_is_only_younger_is_another_one_only_below_what_the_work_made() {
        let mut owned = Owned::default();
        owned.make(b"/made", Doer { span: 7, program: UNKNOWN }, true, false);
        let mut is_said = |dir: &[u8], how| {
            owned.names.swapped.push(Swapped { dir: dir.to_vec(), seen: 1, how });
            owned.note_strangers();
            owned.races.has(dir)
        };
        assert!(!is_said(b"/there", How::Younger));
        assert!(is_said(b"/there", How::Another));
        assert!(is_said(b"/made/sub", How::Younger));
    }

    /// On an overlay the first write below a directory from below gives it a new time of a change, as a move would ([`How::PutBack`]). That
    /// is no change only where the work made, wrote or took away something in an entry that is newer than the look before. Here the test
    /// makes the entries itself.
    #[test]
    fn a_time_that_an_overlay_put_back_is_no_change_only_where_the_work_wrote_in_a_new_entry() {
        use std::os::unix::ffi::OsStringExt;
        let at = std::env::temp_dir().join(format!("observer-put-back-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&at);
        let path = |name: &str| at.join(name).into_os_string().into_vec();
        let dir = at.clone().into_os_string().into_vec();
        std::fs::create_dir_all(at.join("old")).expect("a directory");
        std::thread::sleep(std::time::Duration::from_millis(15)); // into another tick of the clock
        let since = mem::file_tick();
        std::fs::create_dir_all(at.join("new")).expect("a directory");
        let mut owned = Owned::default();
        let mut is_said = |written: &[&str]| {
            for name in written {
                owned.write(&path(name), Doer { span: 7, program: UNKNOWN });
            }
            owned.names.swapped.push(Swapped { dir: dir.clone(), seen: 1, how: How::PutBack(since) });
            owned.note_strangers();
            let is_said = owned.races.has(&dir) && owned.were_away.contains_key(&dir);
            owned.races = Races::default();
            owned.were_away.clear();
            is_said
        };
        assert!(is_said(&[]), "nothing of the work is there");
        assert!(is_said(&["old/f"]), "the work wrote in an entry that is older than the look");
        assert!(!is_said(&["new/f"]), "the work wrote in an entry that is newer");
        std::fs::remove_dir_all(at).expect("it goes");
    }

    /// Gives the time that the moments of the last thousand units take, after 2,000 and after 20,000 units, and asks that what is
    /// kept of them stays as small as after one unit: where it grows with the units, each record costs more the longer the recorder
    /// lives.
    #[test]
    fn what_the_moments_of_a_unit_cost_after_many_units() {
        use std::time::{Duration, Instant};
        let mut kept = Vec::new();
        for units in [2_000, 20_000] {
            let mut owned = Owned::default();
            let client = Doer { span: SHARED, program: UNKNOWN };
            let (started, mut last, mut found) = (Instant::now(), Duration::ZERO, 0);
            for unit in 0..units {
                let by = Doer { span: 10 + unit, program: UNKNOWN };
                owned.write(format!("/not there/{unit}").as_bytes(), by);
                owned.write(b"/not there/all", by);
                owned.write(b"/not there/client", client);
                let call = Instant::now();
                found += owned.changed_at(by.span, &|span| span == by.span || span == SHARED).len();
                if unit + 1_000 >= units {
                    last += call.elapsed();
                }
            }
            let all = owned.changed_at.get(&b"/not there/all"[..]).map_or(0, Vec::len);
            println!(
                "test note: {units} units: all {:?}, the last 1000 calls {last:?}, places kept {}, moments of /not there/all {all}, found {found}",
                started.elapsed(),
                owned.changed_at.len()
            );
            assert_eq!(found, 3 * units, "each record has the two places of its unit and that of the client");
            kept.push((units, owned.changed_at.len()));
        }
        assert!(kept.iter().all(|(_, places)| *places <= 2), "what is kept grows with the units: {kept:?}");
    }

    /// What the client and a process outside the units changed keeps its moment for each unit that it counts for, and the moments
    /// of a unit go once its record is made.
    #[test]
    fn the_moments_of_the_client_and_of_a_helper_stay_and_those_of_a_unit_go_with_its_record() {
        let mut owned = Owned::default();
        let (first, second, helper) = (10, 11, 5);
        let by = |span| Doer { span, program: UNKNOWN };
        owned.write(b"/not there/client", by(SHARED));
        owned.write(b"/not there/helped", by(helper));
        owned.write(b"/not there/first", by(first));
        owned.write(b"/not there/second", by(second));
        let is_own = |of: usize| move |span: usize| span == of || span == SHARED || span == helper;
        let names = |changed: Vec<(Vec<u8>, u64)>| changed.into_iter().map(|(place, _)| place).collect::<Vec<_>>();
        let [client, helped, first_place, second_place] =
            ["client", "helped", "first", "second"].map(|name| format!("/not there/{name}").into_bytes());
        let found = names(owned.changed_at(first, &is_own(first)));
        assert_eq!(found, [client.clone(), first_place.clone(), helped.clone()], "the record of the first unit");
        assert!(!owned.changed_at.contains_key(&first_place), "the moments of a unit whose record is made stay");
        let found = names(owned.changed_at(second, &is_own(second)));
        assert_eq!(found, [client.clone(), helped.clone(), second_place], "the record of the second unit");
        assert!(owned.changed_at.contains_key(&client), "the client's moment went");
        assert!(owned.changed_at.contains_key(&helped), "the helper's moment went");
    }
}
