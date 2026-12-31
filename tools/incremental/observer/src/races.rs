//! What units that ran at the same time changed for each other.
//!
//! If nobody beside a unit changed anything that it looked at, it saw what it would have seen alone. So each change is noted by
//! its place and by who made it, and at the end of a unit each of its looks is held against those of the units that ran beside
//! it. No order counts, and nobody asks whether a call was still on its way.

use crate::fast::{Map, Set};
use crate::name::Place;
use crate::own::{split, ups};
use crate::span::{FILE, NAMES, right};
use std::cell::LazyCell;
use std::collections::BTreeSet;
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

/// All changes at one place.
#[derive(Default)]
struct Changes {
    /// In the order of their last times.
    all: Vec<Change>,
    /// What any of them was. Through a link that leads to the work's own directory each unit writes, and nobody ever changes the link: a
    /// look there need not go through what all units of the run did.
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
    /// When the unit looked there first, or when it began, whichever was earlier.
    pub at: usize,
    /// What changed for the last time before this was over at that time, and nobody made it who ran since then
    /// ([`crate::span::Spans::since`]).
    pub since: &'a dyn Fn(usize) -> usize,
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
    changes: Map<Vec<u8>, Changes>,
    /// The names that came or went, by their directory.
    inside: Map<Vec<u8>, Set<Vec<u8>>>,
    /// A name for each file that is here by its number.
    numbers: Map<Vec<u8>, Vec<u8>>,
    /// The names of which all below is another thing too. Few names are here, and each look has all above it held against them.
    below: Set<Vec<u8>>,
    /// The numbers with changes of more than one span. Two units can have written only to such a file.
    shared: BTreeSet<Vec<u8>>,
}

impl Races {
    pub fn sizes(&self) -> String {
        let of = [self.numbers.len(), self.changes.len(), self.shared.len(), self.below.len()];
        format!(" race-numbers {} race-changes {} race-shared {} race-below {}", of[0], of[1], of[2], of[3])
    }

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
        let Changes { all, how: any } = self.changes.entry(key.to_vec()).or_default();
        *any |= how;
        let is_same = |one: &Change| one.by == by && (one.how & NOTHING != 0) == (how & NOTHING != 0);
        // There is at most one, and most often it is one of the last.
        let at = all.iter().rposition(is_same).unwrap_or_else(|| {
            all.push(Change { by, first: now, last: now, how });
            all.len() - 1
        });
        let mut one = all.remove(at);
        (one.first, one.last) = (one.first.min(now), one.last.max(now));
        one.how |= how;
        // Mostly it is the last one now.
        let at = all.iter().rposition(|other| other.last <= one.last).map_or(0, |at| at + 1);
        all.insert(at, one);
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
        if self.changes[number].all.iter().any(|one| one.by != by) {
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
            // What changes nothing itself counts only beside a name that came or went, and only where that is asked for.
            let Some(Changes { all: changes, .. }) = self.changes.get(key).filter(|all| all.how & of != 0) else {
                return;
            };
            let comes = |one: &Change| one.how & ENTRY != 0;
            let not_before = |since: usize| changes.iter().rev().take_while(move |one| one.last >= since);
            let can_meet = |one: &Change| {
                let mut others = not_before((who.since)(one.first)).filter(|other| other.by != one.by && comes(other));
                others.any(|other| !(who.is_over)(other, one.first))
            };
            let is_mine = |one: &Change| comes(one) && matches!((who.beside)(one), Beside::Mine);
            let is_any_mine = LazyCell::new(|| changes.iter().any(is_mine));
            let counts = |one: &Change| {
                one.how & of != 0
                    || of & ENTRY != 0 && (one.how & TRIED != 0 && can_meet(one) || one.how & WAY != 0 && *is_any_mine)
            };
            // Few ran beside the unit, and to say whether a change counts can take a look at all others.
            for change in not_before((who.since)(who.at)).filter(|one| one.how & (of | NOTHING) != 0) {
                if let Beside::Units(units) = (who.beside)(change)
                    && counts(change)
                {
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
        let _took = crate::world::held::Part::new(14);
        let mut found = Vec::new();
        for number in &self.shared {
            let name = &self.numbers[number];
            let (mut is_mine, mut who) = (false, Vec::new());
            for change in self.changes.get(number).into_iter().flat_map(|one| &one.all) {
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
    use crate::ends::Three;
    use crate::span::{Item, LINK, Spans, UNKNOWN, WRITE};

    fn hits(races: &Races, place: &Place) -> Vec<(Vec<u8>, String)> {
        let beside = |_: &Change| Beside::Units(vec!["other".to_owned()]);
        let who = Who { beside: &beside, is_over: &|_, _| false, at: 0, since: &|_| 0 };
        races.hits(&Look { place, kind: FILE, number: None }, &who)
    }

    /// All changes at one place held against all others, with no regard to when they were.
    fn of_all(races: &Races, key: &[u8], of: u8, spans: &Spans, me: usize, at: usize) -> BTreeSet<(Vec<u8>, String)> {
        let all = races.changes.get(key).map_or(&[][..], |changes| &changes.all);
        let comes = |one: &Change| one.how & ENTRY != 0;
        let beside = |one: &Change| spans.who_changed(one, me, Some(at));
        let counts = |one: &&Change| {
            let can_meet = |other: &Change| other.by != one.by && comes(other) && !spans.was_over(other, one.first);
            let is_mine = |other: &Change| comes(other) && matches!(beside(other), Beside::Mine);
            one.how & of != 0
                || one.how & TRIED != 0 && all.iter().any(can_meet)
                || one.how & WAY != 0 && all.iter().any(is_mine)
        };
        let units = |one: &Change| if let Beside::Units(units) = beside(one) { units } else { Vec::new() };
        all.iter().filter(counts).flat_map(units).map(|unit| (key.to_vec(), unit)).collect()
    }

    /// Units of three processes begin, end and change two places in any order, some of them as a group, and some never end.
    #[test]
    fn who_changed_something_long_ago_is_passed_over_only_where_that_says_the_same() {
        let three = Three::new();
        let (mut state, mut groups, mut hits, mut passed) = (1_u64, 0, 0, 0);
        let mut any = |below: usize| {
            state = state.wrapping_mul(6_364_136_223_846_793_005).wrapping_add(1_442_695_040_888_963_407);
            (state >> 33) as usize % below
        };
        let mut wrong = Vec::new();
        for round in 0..240 {
            let mut spans = Spans::new(Some(std::path::Path::new("/mark")), round % 2 == 0, "process".to_owned());
            spans.begins(three.pids[0]);
            let mut races = Races { now: spans.now.clone(), ..Races::default() };
            let mut open: Vec<(i32, usize)> = Vec::new();
            for unit in 0..90 {
                let who = three.pids[any(3)];
                // In some rounds few are open at once, so that what is long over is near.
                match any(5 + round % 4) {
                    0 | 1 => {
                        spans.look(who, format!("/mark/begin/u{unit}").as_bytes());
                        open.push((who, unit));
                    }
                    2.. if any(4) != 0 && !open.is_empty() => {
                        let (who, unit) = open.swap_remove(any(open.len()));
                        spans.look(who, format!("/mark/end/u{unit}").as_bytes());
                    }
                    _ => {}
                }
                let (by, how) = (spans.target(who), [ENTRY, CONTENT, RIGHTS, TRIED, WAY, ENTRY | BELOW][any(6)]);
                spans.note(by, Item::Path(unit, FILE), UNKNOWN);
                // Where changes are few, no other one says the same as one that is missed.
                if any(1 + round % 15) == 0 {
                    races.note([&b"/a"[..], b"/b"][any(2)], by, how);
                }
            }
            groups += spans.groups_as_a_look_at_all();
            let now = spans.now.load(Relaxed);
            for _ in 0..100 {
                let Some(me) = spans.span_of(&format!("u{}", any(90))) else { continue };
                let (used_at, kind) = (any(now + 1), [FILE, LINK, WRITE][any(3)]);
                let of = [ENTRY | CONTENT, ENTRY, ENTRY | RIGHTS]
                    [[FILE, LINK, WRITE].iter().position(|one| *one == kind).unwrap()];
                let at = used_at.min(spans.began(me));
                let beside = |one: &Change| spans.who_changed(one, me, Some(used_at));
                let (is_over, since) = (|one: &Change, at: usize| spans.was_over(one, at), |at: usize| spans.since(at));
                let place = Place { name: b"/a".to_vec(), by: vec![b"/b".to_vec()] };
                let who = Who { beside: &beside, is_over: &is_over, at, since: &since };
                let found: BTreeSet<_> =
                    races.hits(&Look { place: &place, kind, number: None }, &who).into_iter().collect();
                let mut all = of_all(&races, b"/a", of, &spans, me, used_at);
                all.append(&mut of_all(&races, b"/b", ENTRY, &spans, me, used_at));
                hits += usize::from(!all.is_empty());
                let is_old = |one: &Change| one.last < since(at);
                passed += usize::from(!all.is_empty() && races.changes.values().any(|one| one.all.iter().any(is_old)));
                if found != all {
                    wrong.push(format!("round {round}, look at {used_at}: {found:?} and not {all:?}"));
                }
            }
        }
        println!("{hits} looks at what somebody changed, {passed} of them with changes that were passed over");
        assert!(wrong.is_empty(), "{} of them wrong: {}", wrong.len(), wrong[0]);
        assert!(groups > 100 && hits > 1000 && passed > 100, "{groups} {hits} {passed}");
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
