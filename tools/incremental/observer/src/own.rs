//! What the work itself did to the files, and which span did it, so that none of that counts as an input.
//!
//! Three things are told apart, since each says something else about a path:
//! - What was **made** there where nothing was, with all that is below it.
//! - What was **written**: the content of a file that was there before. Its first content has a question of its own.
//! - What was **taken away**, for as long as nothing is there.
//!
//! A change of a mode, a time or an owner makes nothing the work's own but who may do what there. Neither does a call that was refused: the recorder
//! sees a call before the kernel answers it, so what a path holds now has the last word.

use crate::answer::{self, Stamp};
use crate::mem;
use crate::span::{By, FILE, LINK, right};
use std::collections::{BTreeMap, HashMap, HashSet};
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
    /// A link or a directory of the span's own is on the way, and it leads here.
    Via(Vec<u8>),
}

/// All that the work did to the files.
#[derive(Default)]
pub struct Owned {
    /// Also under the real name, where a link leads to it.
    made: HashMap<Vec<u8>, Made>,
    /// Those of them that are symbolic links.
    links: HashSet<Vec<u8>>,
    /// The directories that one span made and in which another one made something.
    mixed: HashSet<Vec<u8>>,
    written: HashMap<Vec<u8>, Doer>,
    /// Which span said last who may do what at a path, with the stamp from before.
    rights: HashMap<Vec<u8>, (usize, Stamp)>,
    taken: HashMap<Vec<u8>, Doer>,
    /// The real name of each directory in which something was made. A link or a directory that comes or goes can change any.
    real_dirs: HashMap<Vec<u8>, Vec<u8>>,
    /// When each span last made a call that changes a place, in nanoseconds of the system clock: by the place, also under the
    /// real name of its directory, which span and the moment. The moment is taken before the kernel makes the call. A
    /// directory counts where a name came to it or went from it. The moments of a unit go once its record is made; those of
    /// the client and of the processes outside the units stay, since they count for each unit that ends later.
    changed_at: BTreeMap<Vec<u8>, Vec<(usize, u64)>>,
    /// The places of [`Self::changed_at`] by the span that changed them, so that a record reads only those of the spans that
    /// count for its unit.
    changed_by: HashMap<usize, HashSet<Vec<u8>>>,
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

/// The path with every link on the way followed; the last name may be absent.
fn real(path: &[u8], follow: bool) -> Option<Vec<u8>> {
    let (dir, name) = split(path);
    if (follow || name == b"..")
        && let Some(real) = mem::realpath(path)
    {
        return Some(real);
    }
    Some(join(&mem::realpath(dir)?, name))
}

impl Owned {
    /// Whose the answer to a question of this kind about a path is. `is_own` says whether what another span did counts for
    /// `target` too.
    pub fn owner(&self, path: &[u8], kind: u8, target: usize, is_own: &dyn Fn(usize) -> bool) -> Owner {
        if self.made.is_empty() && self.written.is_empty() && self.taken.is_empty() && self.rights.is_empty() {
            return Owner::Outside;
        }
        let follow = kind != LINK;
        let own = |path: &[u8]| self.is_own(path, kind, target, is_own);
        // A made link counts where the kernel goes through it: anywhere above the last name, and at the last name where the
        // call follows.
        let through = |at: &[u8]| {
            (follow || at.len() < path.len())
                && self.links.contains(at)
                && self.made_at(at).is_some_and(|made| is_own(made.by.span))
        };
        let is_dotted = path.windows(4).any(|part| part == b"/../") || path.ends_with(b"/..");
        // What `..` leads to depends on what is before it. If the span made that, the path means nothing without it.
        let is_out_of_own = || {
            let before = |at: &&[u8]| at.ends_with(b"/..");
            ups(path).filter(before).any(|at| self.made_at(split(at).0).is_some_and(|made| is_own(made.by.span)))
        };
        if !is_dotted && !(!self.links.is_empty() && ups(path).any(through)) {
            return if own(path) { Owner::Own } else { Owner::Outside };
        }
        match real(path, follow) {
            Some(real) if own(&real) => Owner::Own,
            Some(real) if ups(path).any(through) || is_out_of_own() => Owner::Via(real),
            None if own(path) => Owner::Own, // a loop or a dead end of the span's own making
            _ => Owner::Outside,
        }
    }

    fn is_own(&self, path: &[u8], kind: u8, target: usize, is_own: &dyn Fn(usize) -> bool) -> bool {
        // Who wrote last says what is in a file, whoever made it.
        if kind == FILE
            && let Some(by) = self.written.get(path)
        {
            return is_own(by.span);
        }
        // The same for who may do what there, which a write leaves as it is. A call that was refused moved no time.
        if right(kind).is_some()
            && let Some((by, was)) = self.rights.get(path)
            && answer::stat(path, true).is_ok_and(|there| answer::stamp(&there).ctime != was.ctime)
        {
            return is_own(*by);
        }
        // Below a directory that belongs to no unit, another unit can have made something, or can make it at the next run.
        // So there only the very path tells.
        if self
            .nearest(path)
            .is_some_and(|(made, is_exact)| made.by.span == target || (is_exact && is_own(made.by.span)))
        {
            return true;
        }
        self.taken.get(path).is_some_and(|by| is_own(by.span)) && answer::stat(path, false).is_err()
    }

    /// What the work made at this very path.
    pub fn made_at(&self, path: &[u8]) -> Option<&Made> {
        self.made.get(path).filter(|made| made.is_there(path))
    }

    /// What the work made at a path or the closest above it, and whether that is the very path.
    fn nearest(&self, path: &[u8]) -> Option<(&Made, bool)> {
        ups(path).find_map(|at| Some((self.made_at(at)?, at.len() == path.len())))
    }

    /// Whether these spans made it, or a directory above it, where nothing was before the run.
    pub fn is_new(&self, path: &[u8], is_own: &dyn Fn(usize) -> bool) -> bool {
        ups(path).any(|at| self.made_at(at).is_some_and(|made| made.new && is_own(made.by.span)))
    }

    /// Which span made what is at a path, wrote to it or took it away.
    pub fn doer(&self, path: &[u8]) -> Option<usize> {
        self.did(path).map(|by| by.span)
    }

    /// Whether this program did all that the work did at a path. Which one said who may do what there is not known.
    pub fn is_only_of(&self, path: &[u8], program: By) -> bool {
        !self.rights.contains_key(path) && self.did(path).is_some_and(|by| by.program == program)
    }

    fn did(&self, path: &[u8]) -> Option<Doer> {
        let at = self.written.get(path).or_else(|| self.taken.get(path)).copied();
        at.or_else(|| self.nearest(path).map(|(made, _)| made.by))
    }

    /// Whether all in a directory is this span's own.
    pub fn is_alone_in(&self, dir: &[u8], target: usize) -> bool {
        self.nearest(dir).is_some_and(|(made, _)| made.by.span == target) && !self.mixed.contains(dir)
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

    /// The real name of a directory.
    pub fn real_dir(&mut self, dir: &[u8]) -> Vec<u8> {
        if let Some(real) = self.real_dirs.get(dir) {
            return real.clone();
        }
        let real = mem::realpath(dir).unwrap_or_else(|| dir.to_vec());
        self.real_dirs.insert(dir.to_vec(), real.clone());
        real
    }

    /// The path with the real name of its directory, where that is another one.
    fn both(&mut self, path: &[u8]) -> Vec<Vec<u8>> {
        let (dir, name) = split(path);
        let real = join(&self.real_dir(dir), name);
        if real == path { vec![real] } else { vec![path.to_vec(), real] }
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
    fn changes_now(&mut self, path: &[u8], span: usize, in_dir: bool) {
        let since = SystemTime::now().duration_since(UNIX_EPOCH).unwrap_or_default();
        let now = u64::try_from(since.as_nanos()).unwrap_or(u64::MAX);
        let mut paths = self.both(path);
        if in_dir {
            let dirs: Vec<Vec<u8>> = paths.iter().map(|path| split(path).0.to_vec()).collect();
            paths.extend(dirs);
        }
        let its = self.changed_by.entry(span).or_default();
        for path in paths {
            let all = self.changed_at.entry(path.clone()).or_default();
            all.retain(|(by, _)| *by != span);
            all.push((span, now));
            its.insert(path);
        }
    }

    /// The content of the file at a path is about to be another one. Each name of the file whose first content has a question
    /// has to be given.
    pub fn write(&mut self, path: &[u8], by: Doer) {
        self.changes_now(path, by.span, false);
        self.written.insert(path.to_vec(), by);
    }

    /// Who may do what at a path is about to be another one. `was` is what is there until then.
    pub fn sets_rights(&mut self, path: &[u8], by: usize, was: Stamp) {
        self.changes_now(path, by, false);
        self.rights.insert(path.to_vec(), (by, was));
    }

    /// What is at a path is about to go. `leads` says that it is a link or a directory, so that other paths went through it.
    pub fn take(&mut self, path: &[u8], by: Doer, leads: bool) {
        self.changes_now(path, by.span, true);
        for path in self.both(path) {
            self.written.remove(&path);
            self.rights.remove(&path);
            self.links.remove(&path);
            self.taken.insert(path, by);
        }
        if leads {
            self.real_dirs.clear();
        }
    }

    /// Something is about to be made at a path. `new` says that nothing is there now.
    pub fn make(&mut self, path: &[u8], by: Doer, new: bool, is_link: bool) {
        self.changes_now(path, by.span, true);
        for path in self.both(path) {
            if is_link {
                self.links.insert(path.clone());
            } else {
                self.links.remove(&path);
            }
            self.written.remove(&path);
            self.rights.remove(&path);
            let was_taken = self.taken.remove(&path).is_some();
            let dir = split(&path).0;
            if self.nearest(dir).is_some_and(|(made, _)| made.by.span != by.span) {
                self.mixed.insert(dir.to_vec());
            }
            // What a run makes, takes away and makes again was not there before it either.
            let new = self.made.get(&path).map_or(new && !was_taken, |before| before.new);
            self.made.insert(path, Made { by, new, moved: None });
        }
        if is_link {
            self.real_dirs.clear();
        }
    }

    /// What is at `from`, a directory if `is_dir`, is about to be at `to`.
    pub fn rename(&mut self, from: &[u8], to: &[u8], by: Doer, new: bool, is_link: bool, is_dir: bool) {
        let links: Vec<Vec<u8>> =
            self.links.iter().filter(|link| below(link, from) && link.len() > from.len()).cloned().collect();
        let is_mixed = self.mixed.contains(from);
        let moved = answer::stat(from, false).ok().map(|there| (there.st_dev, there.st_ino));
        // What the work changed below a directory that it moves, it changed at the new names too.
        let is_below = |path: &Vec<u8>| is_dir && path.len() > from.len() && below(path, from);
        let carried: Vec<_> = self
            .changed_at
            .range(from.to_vec()..)
            .take_while(|(path, _)| path.starts_with(from))
            .filter(|(path, _)| is_below(path))
            .map(|(path, all)| ([to, &path[from.len()..]].concat(), all.clone()))
            .collect();
        for (path, all) in &carried {
            for (span, _) in all {
                self.changed_by.entry(*span).or_default().insert(path.clone());
            }
        }
        self.changed_at.extend(carried);
        self.take(from, by, is_dir || is_link);
        self.make(to, by, new, is_link);
        for path in self.both(to) {
            if let Some(made) = self.made.get_mut(&path) {
                made.moved = moved;
            }
        }
        if is_mixed {
            self.mixed.insert(to.to_vec());
        }
        for link in links {
            self.make(&[to, &link[from.len()..]].concat(), by, true, true);
        }
        self.real_dirs.clear();
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::span::{SHARED, UNKNOWN};
    use std::time::{Duration, Instant};

    /// Gives the time that the moments of the last thousand units take, after 2,000 and after 20,000 units, and asks that what is
    /// kept of them stays as small as after one unit: where it grows with the units, each record costs more the longer the recorder
    /// lives.
    #[test]
    fn what_the_moments_of_a_unit_cost_after_many_units() {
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
