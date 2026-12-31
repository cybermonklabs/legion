//! What units that ran at the same time changed for each other.
//!
//! If nobody beside a unit changed anything that it looked at, it saw what it would have seen alone. So each change is noted by
//! its place and by who made it, and at the end of a unit each of its looks is held against those of the units that ran beside
//! it. No order counts, and nobody asks whether a call was still on its way.

use crate::name::Place;
use crate::own::{split, ups};
use crate::span::{FILE, NAMES, right};
use std::collections::{BTreeSet, HashMap, HashSet};
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering::Relaxed};

/// What is in a file is another content now, or can be.
pub const CONTENT: u8 = 1;
/// Who may do what there is another thing now.
pub const RIGHTS: u8 = 2;
/// A name came or went, or something else is there.
pub const ENTRY: u8 = 4;
/// All that is below the name is another thing too.
pub const BELOW: u8 = 8;
/// It is a link, and a change went through it to somewhere else.
pub const WAY: u8 = 16;
/// A call was to change what is there, whether it found something to do or not.
pub const TRIED: u8 = 32;
/// These change nothing themselves.
const NOTHING: u8 = WAY | TRIED;

/// What one span did at one place, or what it was to do there. The two are apart, since each has its own times.
#[derive(Clone, Copy, Debug)]
pub struct Change {
    pub by: usize,
    /// The first and the last time, by the count of the begins and ends of units.
    pub first: usize,
    pub last: usize,
    how: u8,
}

/// Who made a change, for the unit that is asked about.
pub enum Beside {
    /// The unit itself, or somebody whose doings count for it.
    Mine,
    /// Nobody who ran at the same time.
    Past,
    /// These units. An empty name is what belongs to no unit.
    Units(Vec<String>),
}

/// What is known of who made a change, for the unit that is asked about.
pub struct Who<'a> {
    pub beside: &'a dyn Fn(&Change) -> Beside,
    /// Whether all of a change was over at this time, by the count of the begins and ends.
    pub is_over: &'a dyn Fn(&Change, usize) -> bool,
}

/// What a unit looked at. Each link on the way there is a look of its own.
pub struct Look<'a> {
    pub place: &'a Place,
    pub kind: u8,
    /// The file by its number ([`crate::own::number`]).
    pub number: Option<Vec<u8>>,
}

#[derive(Default)]
pub struct Races {
    pub now: Arc<AtomicUsize>,
    changes: HashMap<Vec<u8>, Vec<Change>>,
    /// The names that came or went, by their directory.
    inside: HashMap<Vec<u8>, HashSet<Vec<u8>>>,
    /// A name for each file that is here by its number.
    numbers: HashMap<Vec<u8>, Vec<u8>>,
    /// The names of which all below is another thing too. Few names are here, and each look has all above it held against them.
    below: HashSet<Vec<u8>>,
    /// The numbers with changes of more than one span. Two units can have written only to such a file.
    shared: BTreeSet<Vec<u8>>,
}

impl Races {
    pub fn note(&mut self, key: &[u8], by: usize, how: u8) {
        self.note_at(key, by, how, self.now.load(Relaxed));
    }

    /// The same for a change that was made after this time, by the count of the begins and ends of units.
    pub fn note_at(&mut self, key: &[u8], by: usize, how: u8, now: usize) {
        if how & ENTRY != 0 {
            self.inside.entry(split(key).0.to_vec()).or_default().insert(key.to_vec());
        }
        if how & BELOW != 0 {
            self.below.insert(key.to_vec());
        }
        let all = self.changes.entry(key.to_vec()).or_default();
        let is_same = |one: &Change| one.by == by && (one.how & NOTHING != 0) == (how & NOTHING != 0);
        let at = all.iter().position(is_same).unwrap_or_else(|| {
            all.push(Change { by, first: now, last: now, how });
            all.len() - 1
        });
        let one = &mut all[at];
        (one.first, one.last) = (one.first.min(now), one.last.max(now));
        one.how |= how;
    }

    /// A call is to change what is at a name. What the recorder finds there can be another thing when the kernel makes the call,
    /// so a write to a file can make one, and what takes nothing away can take what another unit has just made. That is so only
    /// where somebody else changes the name too, and was not done with that before. Where a link leads there, the call goes
    /// elsewhere if somebody takes that away.
    pub fn means(&mut self, to: &Place, by: usize) {
        self.note(&to.name, by, TRIED);
        to.by.iter().for_each(|way| self.note(way, by, WAY));
    }

    pub fn note_number(&mut self, number: &[u8], name: &[u8], by: usize, how: u8) {
        self.numbers.insert(number.to_vec(), name.to_vec());
        self.note(number, by, how);
        if self.changes[number].iter().any(|one| one.by != by) {
            self.shared.insert(number.to_vec());
        }
    }

    pub fn has(&self, key: &[u8]) -> bool {
        self.changes.contains_key(key)
    }

    /// Who beside a unit changed what this look says, each with the place.
    pub fn hits(&self, look: &Look, who: &Who) -> Vec<(Vec<u8>, String)> {
        let mut found = Vec::new();
        if self.changes.is_empty() {
            return found;
        }
        let mut at = |key: &[u8], of: u8| {
            let Some(changes) = self.changes.get(key) else { return };
            let comes = |one: &Change| one.how & ENTRY != 0;
            let can_meet = |one: &Change| {
                changes.iter().any(|other| other.by != one.by && comes(other) && !(who.is_over)(other, one.first))
            };
            let is_mine = |one: &Change| comes(one) && matches!((who.beside)(one), Beside::Mine);
            let counts = |one: &&Change| {
                one.how & of != 0
                    || of & ENTRY != 0
                        && (one.how & TRIED != 0 && can_meet(one) || one.how & WAY != 0 && changes.iter().any(is_mine))
            };
            for change in changes.iter().filter(counts) {
                if let Beside::Units(units) = (who.beside)(change) {
                    found.extend(units.into_iter().map(|unit| (key.to_vec(), unit)));
                }
            }
        };
        let Look { place, kind, number } = look;
        let of_it = match *kind {
            FILE => ENTRY | CONTENT,
            kind if right(kind).is_some() => ENTRY | RIGHTS,
            _ => ENTRY,
        };
        at(&place.name, of_it);
        // Each of these is a look of its own too, but a later one. By then somebody can have turned a link and ended.
        place.by.iter().for_each(|way| at(way, ENTRY));
        if !self.below.is_empty() {
            let names = std::iter::once(&place.name).chain(&place.by);
            let above: BTreeSet<&[u8]> =
                names.flat_map(|name| ups(name)).filter(|up| self.below.contains(*up)).collect();
            above.into_iter().for_each(|up| at(up, BELOW));
        }
        if let Some(number) = number {
            at(number, CONTENT | RIGHTS);
        }
        if *kind == NAMES {
            self.inside.get(&place.name).into_iter().flatten().for_each(|key| at(key, ENTRY));
        }
        found
    }

    /// The files with more than one name to which a unit wrote and another one beside it too.
    pub fn numbers(&self, beside: &dyn Fn(&Change) -> Beside) -> Vec<(Vec<u8>, String)> {
        let mut found = Vec::new();
        for number in &self.shared {
            let name = &self.numbers[number];
            let (mut is_mine, mut who) = (false, Vec::new());
            for change in self.changes.get(number).into_iter().flatten() {
                match beside(change) {
                    Beside::Mine => is_mine = true,
                    Beside::Past => {}
                    Beside::Units(units) => who.extend(units),
                }
            }
            if is_mine {
                found.extend(who.into_iter().map(|unit| (name.clone(), unit)));
            }
        }
        found
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn hits(races: &Races, place: &Place) -> Vec<(Vec<u8>, String)> {
        let who = Who { beside: &|_| Beside::Units(vec!["other".to_owned()]), is_over: &|_, _| false };
        races.hits(&Look { place, kind: FILE, number: None }, &who)
    }

    /// The recorder looks at the end of a path first and at the links on the way after that. Whoever turns one in between and ends has
    /// changed what the first look said, and the look at the link comes too late to say it.
    #[test]
    fn a_change_on_the_way_counts_for_the_look_at_the_end() {
        let place = Place { name: b"/w/one/f".to_vec(), by: vec![b"/w/l".to_vec(), b"/w/dir/l".to_vec()] };
        for (at, how) in [("/w/l", ENTRY), ("/w/dir/l", ENTRY), ("/w/dir", ENTRY | BELOW)] {
            let mut races = Races::default();
            races.note(at.as_bytes(), 7, how);
            assert_eq!(hits(&races, &place), [(at.as_bytes().to_vec(), "other".to_owned())], "{at}");
        }
        // A name beside the way, what is in the directory of a link, and a call that went by the link and changed nothing there.
        for (at, how) in [("/w/other", ENTRY), ("/w/dir/x", ENTRY), ("/w/dir", ENTRY), ("/w/l", WAY), ("/w/l", TRIED)] {
            let mut races = Races::default();
            races.note(at.as_bytes(), 7, how);
            assert_eq!(hits(&races, &place), [], "{at}");
        }
    }
}
