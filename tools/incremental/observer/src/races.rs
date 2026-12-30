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

impl Change {
    /// What one span did once, at this time, where only who did it and when count, as for a port that it took.
    pub fn once(by: usize, at: usize) -> Self {
        Self { by, first: at, last: at, how: 0 }
    }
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
    /// From when on all of a change was over, by the count of the begins and ends. What is not over yet has the last number.
    pub over: &'a dyn Fn(&Change) -> usize,
}

/// Who made the name at one place come or go: who of them was over last, and when the last one was that is not this one. So
/// each change there is asked once, however many there are.
#[derive(Default)]
struct Comes {
    last: Option<(usize, usize)>,
    next: usize,
}

impl Comes {
    fn new(changes: &[Change], who: &Who) -> Self {
        let mut all = Self::default();
        for one in changes.iter().filter(|one| one.how & ENTRY != 0) {
            let over = (who.over)(one);
            match all.last {
                Some((by, last)) if by == one.by => all.last = Some((by, last.max(over))),
                Some((_, last)) if over <= last => all.next = all.next.max(over),
                before => {
                    all.next = before.map_or(0, |(_, last)| last);
                    all.last = Some((one.by, over));
                }
            }
        }
        all
    }

    /// Whether another one did that, and was not over before this change began.
    fn can_meet(&self, change: &Change) -> bool {
        let of_others = self.last.map_or(0, |(by, last)| if by == change.by { self.next } else { last });
        of_others > change.first
    }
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
        // Whoever changes something now is one of the last that came here.
        let at = all.iter().rposition(is_same).unwrap_or_else(|| {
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
            let has = |how: u8| of & ENTRY != 0 && changes.iter().any(|one| one.how & how != 0);
            let comes = if has(TRIED) { Comes::new(changes, who) } else { Comes::default() };
            let is_mine = |one: &Change| one.how & ENTRY != 0 && matches!((who.beside)(one), Beside::Mine);
            let is_way = has(WAY) && changes.iter().any(is_mine);
            let counts = |one: &&Change| {
                one.how & of != 0 || one.how & TRIED != 0 && comes.can_meet(one) || one.how & WAY != 0 && is_way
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
        if !self.below.is_empty() {
            ups(&place.name).filter(|up| self.below.contains(*up)).for_each(|up| at(up, BELOW));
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
    use std::cell::Cell;

    fn place(name: &[u8]) -> Place {
        Place { name: name.to_vec(), by: Vec::new() }
    }

    /// Each number comes from the one before it, so a list that fails is the same one the next time.
    fn next(seed: &mut u64) -> usize {
        *seed = seed.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407);
        usize::try_from(*seed >> 40).expect("it is small")
    }

    #[test]
    fn a_look_asks_for_each_change_at_its_place_only_a_few_times() {
        let asked = |many: usize| {
            let mut races = Races::default();
            for by in 0..many {
                races.now.store(by, Relaxed);
                races.note(b"/a", by, ENTRY);
                races.note(b"/a", by, TRIED);
                races.note(b"/a", by, WAY);
            }
            let asked = Cell::new(0);
            let count = || asked.set(asked.get() + 1);
            let beside = |change: &Change| {
                count();
                if change.by + 1 == many { Beside::Mine } else { Beside::Units(vec![change.by.to_string()]) }
            };
            let over = |change: &Change| {
                count();
                change.last + 1
            };
            let found = races
                .hits(&Look { place: &place(b"/a"), kind: FILE, number: None }, &Who { beside: &beside, over: &over });
            assert!(found.len() >= many - 1, "each of the others changed it: {found:?}");
            asked.get()
        };
        let (few, many) = (asked(100), asked(1_000));
        assert!(many <= 11 * few, "{few} questions for 100 units and {many} for 1,000");
    }

    /// What [`Races::hits`] says in one pass is what the rule says: what was only tried counts where another one made the name
    /// come or go and was not over before, and what went through a link where the unit itself took that away or made it.
    #[test]
    fn what_was_only_tried_counts_beside_each_change_that_was_not_over_before() {
        let mut seed = 9656;
        let (mut hit, mut missed) = (0, 0);
        for _ in 0..200_000 {
            let mut races = Races::default();
            let ends: Vec<usize> =
                (0..5).map(|_| next(&mut seed) % 9).map(|at| if at == 8 { usize::MAX } else { at }).collect();
            for _ in 0..next(&mut seed) % 7 {
                races.now.store(next(&mut seed) % 8, Relaxed);
                let how = [CONTENT, RIGHTS, ENTRY, WAY, TRIED, TRIED][next(&mut seed) % 6];
                races.note(b"/a", next(&mut seed) % 5, how);
            }
            let beside = |change: &Change| match change.by {
                0 => Beside::Mine,
                1 => Beside::Past,
                by => Beside::Units(vec![by.to_string()]),
            };
            let over = |change: &Change| ends[change.by];
            let kind = [FILE, NAMES][next(&mut seed) % 2];
            let of = if kind == FILE { ENTRY | CONTENT } else { ENTRY };
            let all = races.changes.get(&b"/a"[..]).cloned().unwrap_or_default();
            let comes = |one: &&Change| one.how & ENTRY != 0;
            let counts = |one: &&Change| {
                let meets = |other: &Change| other.by != one.by && over(other) > one.first;
                one.how & of != 0
                    || one.how & TRIED != 0 && all.iter().filter(comes).any(meets)
                    || one.how & WAY != 0 && all.iter().filter(comes).any(|other| other.by == 0)
            };
            let right: Vec<String> =
                all.iter().filter(counts).filter(|one| one.by > 1).map(|one| one.by.to_string()).collect();
            let look = Look { place: &place(b"/a"), kind, number: None };
            let found: Vec<String> =
                races.hits(&look, &Who { beside: &beside, over: &over }).into_iter().map(|(_, unit)| unit).collect();
            assert_eq!(found, right, "{all:?}, over at {ends:?}");
            if right.is_empty() { missed += 1 } else { hit += 1 }
        }
        assert!(hit > 20_000 && missed > 20_000, "{hit} with somebody beside and {missed} without");
    }
}
