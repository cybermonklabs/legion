//! What units that ran at the same time changed for each other.
//!
//! If nobody beside a unit changed anything that it looked at, it saw what it would have seen alone. So each change is noted by
//! its place and by who made it, and at the end of a unit each of its looks is held against those of the units that ran beside
//! it. No order counts, and nobody asks whether a call was still on its way.

use crate::answer;
use crate::name::Place;
use crate::own::{split, ups};
use crate::span::{FILE, NAMES, right};
use std::collections::{BTreeSet, HashMap, HashSet};
use std::sync::atomic::{AtomicUsize, Ordering::Relaxed};
use std::sync::{Arc, OnceLock};

/// By which rule two units that ran beside each other count as in each other's way. Only for the measurement of the three.
#[derive(Clone, Copy, PartialEq, Eq, Debug)]
pub enum Rule {
    /// By who changed what before whom.
    Ordered,
    /// By any change.
    Simple,
    /// By any change, but not by a name that came or went once where the answer of the unit has that already.
    Once,
}

pub fn rule() -> Rule {
    static RULE: OnceLock<Rule> = OnceLock::new();
    *RULE.get_or_init(|| match std::env::var("OBSERVER_RULE").as_deref() {
        Ok("ordered") => Rule::Ordered,
        Ok("once") => Rule::Once,
        Ok("simple") | Err(_) => Rule::Simple,
        Ok(other) => panic!("OBSERVER_RULE is ordered, simple or once, and not {other}"),
    })
}

/// A line for each strike, where somebody measures.
pub fn log(line: std::fmt::Arguments) {
    static LOG: OnceLock<Option<std::sync::Mutex<std::fs::File>>> = OnceLock::new();
    let log = LOG.get_or_init(|| {
        let path = std::env::var_os("OBSERVER_RULE_LOG")?;
        let file = std::fs::OpenOptions::new().create(true).append(true).open(path).expect("the log of the rule");
        Some(std::sync::Mutex::new(file))
    });
    if let Some(log) = log {
        use std::io::Write;
        let mut log = log.lock().unwrap_or_else(|held| held.into_inner());
        log.write_all(format!("{line}\n").as_bytes()).expect("a line in the log of the rule");
    }
}

/// What is in a file is another content now, or can be.
pub const CONTENT: u8 = 1;
/// Who may do what there is another thing now.
pub const RIGHTS: u8 = 2;
/// A name came or went, or something else is there.
pub const ENTRY: u8 = 4;
/// All that is below the name is another thing too.
pub const BELOW: u8 = 8;

/// What one span did at one place.
#[derive(Clone, Copy, Debug)]
pub struct Change {
    pub by: usize,
    /// The first and the last time, by the count of the begins and ends of units.
    pub first: usize,
    pub last: usize,
    how: u8,
    /// How often the name came or went.
    times: usize,
    /// How many calls were to change something there, and how many did, by what was there when the recorder looked.
    meant: usize,
    done: usize,
    /// Something was there before and something else after, so that what is there does not say which of the two it was.
    is_replaced: bool,
}

impl Change {
    /// Whether a call was to change something there, and the recorder saw nothing that it could change.
    fn is_open(&self) -> bool {
        self.meant > self.done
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

/// What a unit looked at.
pub struct Look<'a> {
    pub place: &'a Place,
    pub kind: u8,
    /// Whether the answer says that something is there. `None` where no question of the record says it.
    pub was_there: Option<bool>,
    /// The names in the answer.
    pub names: Option<&'a [(Vec<u8>, u32)]>,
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
}

impl Races {
    pub fn note(&mut self, key: &[u8], by: usize, how: u8, is_replaced: bool) {
        let now = self.now.load(Relaxed);
        let times = usize::from(how & ENTRY != 0);
        let done = usize::from(how & (ENTRY | CONTENT | RIGHTS) != 0);
        let meant = usize::from(how == 0);
        if times > 0 {
            self.inside.entry(split(key).0.to_vec()).or_default().insert(key.to_vec());
        }
        let all = self.changes.entry(key.to_vec()).or_default();
        if let Some(one) = all.iter_mut().find(|one| one.by == by) {
            one.last = now;
            one.how |= how;
            one.times += times;
            one.done += done;
            one.meant += meant;
            one.is_replaced |= is_replaced;
        } else {
            all.push(Change { by, first: now, last: now, how, times, meant, done, is_replaced });
        }
    }

    /// A call is to change what is at a name. What the recorder finds there can be another thing when the kernel makes the call,
    /// so a write to a file can make one, and what takes nothing away can take what another unit has just made. That is so only
    /// where somebody else changes the name too.
    pub fn means(&mut self, key: &[u8], by: usize) {
        self.note(key, by, 0, false);
    }

    pub fn note_number(&mut self, number: &[u8], name: &[u8], by: usize, how: u8) {
        self.numbers.insert(number.to_vec(), name.to_vec());
        self.note(number, by, how, false);
    }

    pub fn has(&self, key: &[u8]) -> bool {
        self.changes.contains_key(key)
    }

    /// Who beside a unit changed what this look says, each with the place.
    pub fn hits(&self, look: &Look, once: bool, beside: &dyn Fn(&Change) -> Beside) -> Vec<(Vec<u8>, String)> {
        let mut found = Vec::new();
        if self.changes.is_empty() {
            return found;
        }
        let mut at = |key: &[u8], of: u8, was_there: Option<bool>| {
            let Some(changes) = self.changes.get(key) else { return };
            let (mut times, mut is_sure, mut who) = (0, true, BTreeSet::new());
            let is_others = |by: usize| changes.iter().any(|one| one.by != by && one.how & ENTRY != 0);
            for change in changes {
                let is_open = of & ENTRY != 0 && change.is_open() && is_others(change.by);
                if change.how & of == 0 && !is_open {
                    continue;
                }
                match beside(change) {
                    Beside::Mine => is_sure = false,
                    Beside::Past => {}
                    Beside::Units(units) if units.is_empty() => {}
                    Beside::Units(units) => {
                        times += change.times;
                        is_sure &= !is_open && !change.is_replaced && change.how & of == ENTRY;
                        who.extend(units);
                    }
                }
            }
            let is_as_now = |was: bool| answer::stat(key, false).is_ok() == was;
            if once && is_sure && times == 1 && was_there.is_some_and(is_as_now) {
                return;
            }
            found.extend(who.into_iter().map(|unit| (key.to_vec(), unit)));
        };
        let Look { place, kind, was_there, names, number } = look;
        let of_it = match *kind {
            FILE => ENTRY | CONTENT,
            kind if right(kind).is_some() => ENTRY | RIGHTS,
            _ => ENTRY,
        };
        at(&place.name, of_it, *was_there);
        place.by.iter().for_each(|way| at(way, ENTRY, None));
        for path in place.by.iter().chain([&place.name]) {
            ups(path).for_each(|up| at(up, BELOW, None));
        }
        if let Some(number) = number {
            at(number, CONTENT | RIGHTS, None);
        }
        if *kind == NAMES {
            for key in self.inside.get(&place.name).into_iter().flatten() {
                let name = split(key).1;
                at(key, ENTRY, names.map(|names| names.iter().any(|(one, _)| one == name)));
            }
        }
        found
    }

    /// The files with more than one name to which a unit wrote and another one beside it too.
    pub fn numbers(&self, beside: &dyn Fn(&Change) -> Beside) -> Vec<(Vec<u8>, String)> {
        let mut found = Vec::new();
        for (number, name) in &self.numbers {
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
