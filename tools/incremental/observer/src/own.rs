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

use crate::answer::{self, Stamp};
use crate::name::{Names, Place, Swapped, Turn};
use crate::races::{BELOW, CONTENT, ENTRY, RIGHTS, Races};
use crate::span::{By, FILE, LINK, SHARED, right};
use libc::*;
use std::collections::{BTreeMap, HashMap, HashSet};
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
    made: HashMap<Vec<u8>, Made>,
    /// Those of them that are symbolic links.
    links: HashSet<Vec<u8>>,
    /// The directories that one span made and in which another one made something or took something away.
    mixed: HashSet<Vec<u8>>,
    /// All who wrote to a file since it is there, the last one at the end. One of them can have it open still and write once
    /// more, which nobody sees. Also by its number, where it has more names ([`number`]).
    written: HashMap<Vec<u8>, Vec<Doer>>,
    /// Whether any file is there by its number.
    has_numbers: bool,
    /// Which span said last who may do what at a path, with the stamp from before.
    rights: HashMap<Vec<u8>, (usize, Stamp)>,
    taken: HashMap<Vec<u8>, Doer>,
    /// Each place that the work changed, also by the number of a file, and for its rights ([`rights_of`]).
    changed: HashSet<Vec<u8>>,
    /// When each span last made a call that changes a place, in nanoseconds of the system clock: by the place, which span and the
    /// moment. The moment is taken before the kernel makes the call. A directory counts where a name came to it or went from it.
    /// The moments of a unit go once its record is made; those of the client and of the processes outside the units stay, since
    /// they count for each unit that ends later.
    changed_at: BTreeMap<Vec<u8>, Vec<(usize, u64)>>,
    /// The places of [`Self::changed_at`] by the span that changed them, so that a record reads only those of the spans that
    /// count for its unit.
    changed_by: HashMap<usize, HashSet<Vec<u8>>>,
    /// A clock of its own, which goes on at each listing and at each name that comes or goes.
    clock: usize,
    /// When a name came or went by the work, by which span, and whether it was there until then.
    turns: HashMap<Vec<u8>, Vec<(usize, usize, bool)>>,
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
        let place = self.place_now(path, follow);
        self.note_strangers();
        place
    }

    /// What was at such a place and all below it is another thing since the last look that found it as it was, and nobody of the
    /// work did that.
    fn note_strangers(&mut self) {
        for Swapped { dir, seen, is_only_younger } in std::mem::take(&mut self.names.swapped) {
            if !is_only_younger || self.nearest(&dir).is_some() {
                self.races.note_at(&dir, SHARED, ENTRY | BELOW, seen);
            }
        }
    }

    /// Somebody lists this directory, so it counts itself which one it is, and not only the one that it is in.
    pub fn lists(&mut self, dir: &[u8]) {
        self.names.at(self.races.now.load(Relaxed)).dir(dir);
        self.note_strangers();
    }

    /// Looks once more at these places, where they are directories, and at the directories that they are in.
    pub fn look_again<'a>(&mut self, places: impl Iterator<Item = &'a Place>) {
        self.names.at(self.races.now.load(Relaxed));
        let dirs: HashSet<&[u8]> = places.flat_map(|place| [&place.name[..], split(&place.name).0]).collect();
        dirs.into_iter().for_each(|dir| self.names.look_again(dir));
        self.note_strangers();
    }

    fn place_now(&mut self, path: &[u8], follow: bool) -> Place {
        // What the work made is no link unless it made one, so nobody has to look.
        // Where it was to be taken away, the kernel can have refused that.
        if follow && self.made.contains_key(path) && !self.links.contains(path) && !self.taken.contains_key(path) {
            let place = self.names.place(path, false);
            if place.name == path && place.by.is_empty() {
                return place;
            }
        }
        self.names.place(path, follow)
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
        if self.changed.is_empty() {
            Owner::Outside
        } else if self.is_own(&place.name, kind, target, is_own) {
            Owner::Own
        } else if place.by.iter().any(|at| self.is_own(at, LINK, target, is_own)) {
            Owner::Via
        } else {
            Owner::Outside
        }
    }

    fn is_own(&self, name: &[u8], kind: u8, target: usize, is_own: &dyn Fn(usize) -> bool) -> bool {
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
        // The same for who may do what there, which a write leaves as it is. A call that was refused moved no time.
        if right(kind).is_some()
            && let Some((by, was)) = self.rights.get(name)
            && answer::stat(name, true).is_ok_and(|there| answer::stamp(&there).ctime != was.ctime)
        {
            return is_own(*by);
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
                if is_exact && answer::stat(at, false).is_err() {
                    return true;
                }
            }
            if let Some(made) = self.made_at(at) {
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
        self.made.get(path).filter(|made| made.is_there(path))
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
    pub fn names(&self, dirs: &HashSet<&[u8]>, is_own: &dyn Fn(usize) -> bool) -> HashMap<Vec<u8>, Vec<Vec<u8>>> {
        let mut own: HashMap<Vec<u8>, Vec<Vec<u8>>> = HashMap::new();
        if dirs.is_empty() {
            return own;
        }
        let made = self.made.iter().map(|(path, made)| (path, made.by.span));
        let taken = self.taken.iter().map(|(path, by)| (path, by.span));
        for (path, _) in made.chain(taken).filter(|(_, by)| is_own(*by)) {
            let (dir, name) = split(path);
            if dirs.contains(dir) {
                own.entry(dir.to_vec()).or_default().push(name.to_vec());
            }
        }
        for names in own.values_mut() {
            names.sort_unstable();
            names.dedup();
        }
        own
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
        self.races.note(name, by.span, CONTENT);
        self.changes_now(name, by.span, false);
        self.changed.insert(name.to_vec());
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

    /// Who may do what at a path is about to be another one. `was` is what is there until then.
    pub fn sets_rights(&mut self, name: &[u8], by: usize, was: Stamp, there: &stat64) {
        // Whether a file may be run is in the answer about its content too.
        let how = if there.st_mode & S_IFMT == S_IFREG { RIGHTS | CONTENT } else { RIGHTS };
        self.races.note(name, by, how);
        if how & CONTENT != 0 && there.st_nlink > 1 {
            self.races.note_number(&number(there), name, by, how);
        }
        self.changes_now(name, by, false);
        self.changed.insert(rights_of(name).to_vec());
        self.rights.insert(name.to_vec(), (by, was));
    }

    /// What is at a path is about to go.
    pub fn take(&mut self, name: &[u8], by: Doer) {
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
        self.taken.insert(name.to_vec(), by);
    }

    /// Something is about to be made at a path. `new` says that nothing is there now.
    pub fn make(&mut self, name: &[u8], by: Doer, new: bool, is_link: bool) {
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
        let was_taken = self.taken.remove(name).is_some();
        // What a run makes, takes away and makes again was not there before it either.
        let new = self.made.get(name).map_or(new && !was_taken, |before| before.new);
        self.made.insert(name.to_vec(), Made { by, new, moved: None });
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
            self.mixed.insert(dir.to_vec());
        }
    }

    /// What is at `from`, a directory if `is_dir`, is about to be at `to`.
    pub fn rename(&mut self, from: &[u8], to: &[u8], by: Doer, new: bool, is_link: bool, is_dir: bool) {
        let is_mixed = self.mixed.contains(from);
        let moved = answer::stat(from, false).ok().map(|there| (there.st_dev, there.st_ino));
        if is_dir {
            self.carry(from, to);
        }
        self.take(from, by);
        self.make(to, by, new, is_link);
        self.races.note(from, by.span, BELOW);
        self.races.note(to, by.span, BELOW);
        if let Some(made) = self.made.get_mut(to) {
            made.moved = moved;
        }
        if is_mixed {
            self.mixed.insert(to.to_vec());
        }
    }

    /// The same for all below a directory. It stays at its old names too, since the kernel can refuse the move.
    fn carry(&mut self, from: &[u8], to: &[u8]) {
        let is_below = |path: &[u8]| path.len() > from.len() && below(path, from);
        let new = |path: &[u8]| [to, &path[from.len()..]].concat();
        let links: Vec<_> = self.links.iter().filter(|path| is_below(path)).map(|path| new(path)).collect();
        let mixed: Vec<_> = self.mixed.iter().filter(|path| is_below(path)).map(|path| new(path)).collect();
        let made: Vec<_> =
            self.made.iter().filter(|(path, _)| is_below(path)).map(|(path, made)| (new(path), *made)).collect();
        let written: Vec<_> = self
            .written
            .iter()
            .filter(|(path, _)| is_below(path))
            .map(|(path, all)| (new(path), all.clone()))
            .collect();
        let taken: Vec<_> =
            self.taken.iter().filter(|(path, _)| is_below(path)).map(|(path, by)| (new(path), *by)).collect();
        let changed_at: Vec<_> = self
            .changed_at
            .range(from.to_vec()..)
            .take_while(|(path, _)| path.starts_with(from))
            .filter(|(path, _)| is_below(path))
            .map(|(path, all)| (new(path), all.clone()))
            .collect();
        for (path, all) in &changed_at {
            for (span, _) in all {
                self.changed_by.entry(*span).or_default().insert(path.clone());
            }
        }
        self.links.extend(links);
        self.mixed.extend(mixed);
        self.made.extend(made);
        self.written.extend(written);
        self.taken.extend(taken);
        self.changed_at.extend(changed_at);
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::span::UNKNOWN;

    /// On an overlay, the first write of the work into a directory from below gives it a new time.
    #[test]
    fn a_directory_that_is_only_younger_is_another_one_only_below_what_the_work_made() {
        let mut owned = Owned::default();
        owned.make(b"/made", Doer { span: 7, program: UNKNOWN }, true, false);
        let mut is_said = |dir: &[u8], is_only_younger| {
            owned.names.swapped.push(Swapped { dir: dir.to_vec(), seen: 1, is_only_younger });
            owned.note_strangers();
            owned.races.has(dir)
        };
        assert!(!is_said(b"/there", true));
        assert!(is_said(b"/there", false));
        assert!(is_said(b"/made/sub", true));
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
