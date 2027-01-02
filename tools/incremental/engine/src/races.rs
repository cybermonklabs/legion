//! Places that one unit changed while another one that also changed them ran.
//!
//! What a unit finds where it made or changed something itself is its own doing, and no question of its record. That holds only
//! while nobody else changes that place. Where another unit did, and nothing says that the two did not run at the same time,
//! the unit can have got what the other one left, and nothing in its record says so: so that record may not be used
//! ([`crate::message::Own`]). A unit that writes there and never looks loses nothing, whatever the other one does.

use crate::message::Own;
use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::time::SystemTime;

/// A path that was changed.
struct Changed {
    /// From the root of the file system, without a link on the way.
    path: PathBuf,
    /// Whether what lies below it can be another one too. Not where somebody only made a directory there.
    has_below: bool,
}

/// What a unit changed from one moment to another, in nanoseconds of the system clock, and where it looked after that.
struct One {
    unit: String,
    began: u64,
    ended: u64,
    changed: Vec<Changed>,
    seen: Vec<PathBuf>,
    listed: Vec<PathBuf>,
    /// Whether this is the last run of the unit.
    is_last: bool,
    /// Whether nobody knows what it changed, as nobody heard of its end.
    broke_off: bool,
}

/// A unit that looked at a place of its own which another one changed while both ran.
#[derive(Debug, PartialEq, Eq)]
pub struct Raced {
    /// The unit that looked.
    pub unit: String,
    /// The one that changed the place.
    pub other: String,
    /// What that one changed. Where it broke off, a place at which the unit looked.
    pub path: PathBuf,
    /// Whether the other one did not come to its end, so that nobody knows what it changed.
    pub broke_off: bool,
}

/// What the units changed that ended while another one ran.
#[derive(Default)]
pub struct Races {
    /// The units that run, each with when it was given out.
    running: HashMap<String, u64>,
    /// Only those that ended after the first of these was given out: no other one can have run beside it.
    all: Vec<One>,
}

/// This moment in the time of [`Own::began`].
pub fn nanos(at: SystemTime) -> u64 {
    let since = at.duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
    u64::try_from(since.as_nanos()).unwrap_or(u64::MAX)
}

impl Races {
    /// Notes that this unit is given out now.
    pub fn starts(&mut self, unit: &str) {
        self.running.insert(unit.to_owned(), nanos(SystemTime::now()));
    }

    /// Whether a unit runs now, beside which something can change.
    pub fn is_open(&self) -> bool {
        !self.running.is_empty()
    }

    /// Notes that the engine has just put back what is at this path, or taken it away, for this unit, and that it had not begun with that
    /// at `began`.
    pub fn put(&mut self, unit: &str, path: &Path, began: SystemTime) {
        self.all.push(One {
            unit: unit.to_owned(),
            began: nanos(began),
            ended: nanos(SystemTime::now()),
            changed: vec![Changed { path: path.to_owned(), has_below: true }],
            seen: Vec::new(),
            listed: Vec::new(),
            is_last: false,
            broke_off: false,
        });
    }

    /// Notes that this unit did not run, though it was given out.
    pub fn did_not_run(&mut self, unit: &str) {
        self.running.remove(unit);
        self.forget();
    }

    /// The units that run now.
    pub fn running(&self) -> Vec<String> {
        self.running.keys().cloned().collect()
    }

    /// Notes that this unit was ended in the middle, or that nobody hears of its end any more. It can have changed any place, and
    /// nobody will say which. So each unit that looked at a place of its own while this one ran is given, as [`Races::ends`] gives
    /// them, and so is each that ends after this.
    pub fn breaks_off(&mut self, unit: &str) -> Vec<Raced> {
        let Some(began) = self.running.remove(unit) else { return Vec::new() };
        let one = One {
            unit: unit.to_owned(),
            began,
            ended: nanos(SystemTime::now()),
            changed: Vec::new(),
            seen: Vec::new(),
            listed: Vec::new(),
            is_last: false,
            broke_off: true,
        };
        let raced = self.all.iter().filter(|other| other.is_last).filter_map(|other| other.raced(&one)).collect();
        self.all.push(one);
        self.forget();
        raced
    }

    /// Notes that this unit ended and has these outputs, and gives each unit, this one or another, that looked at a place of its
    /// own which was changed while it ran. `place` says where a path of [`Own`] is.
    pub fn ends(
        &mut self,
        unit: &str,
        own: &Own,
        outputs: impl Iterator<Item = PathBuf>,
        place: impl Fn(&str) -> PathBuf,
    ) -> Vec<Raced> {
        let given_out = self.running.remove(unit).unwrap_or_default();
        let changed = own.changed.iter().map(|path| Changed { path: place(path), has_below: Own::has_below(path) });
        let places = |paths: &[String]| paths.iter().map(|path| place(path)).collect();
        let one = One {
            unit: unit.to_owned(),
            began: own.began.unwrap_or(given_out),
            ended: own.ended.unwrap_or_else(|| nanos(SystemTime::now())),
            changed: changed.chain(outputs.map(|path| Changed { path, has_below: true })).collect(),
            seen: places(&own.seen),
            listed: places(&own.listed),
            is_last: true,
            broke_off: false,
        };
        self.all.iter_mut().filter(|other| other.unit == one.unit).for_each(|other| other.is_last = false);
        let mine = self.all.iter().find_map(|other| one.raced(other));
        let theirs = self.all.iter().filter(|other| other.is_last).filter_map(|other| other.raced(&one));
        let raced = mine.into_iter().chain(theirs).collect();
        self.all.push(one);
        self.forget();
        raced
    }

    /// Forgets what ended before each unit that runs was given out.
    fn forget(&mut self) {
        match self.running.values().min() {
            None => self.all.clear(),
            Some(first) => self.all.retain(|one| one.ended > *first),
        }
    }
}

impl One {
    /// What the other one changed where this one looked, if both ran at the same time.
    fn raced(&self, other: &Self) -> Option<Raced> {
        if self.seen.is_empty() && self.listed.is_empty() || self.unit == other.unit {
            return None;
        }
        if self.began >= other.ended || other.began >= self.ended {
            return None;
        }
        if other.broke_off {
            let path = self.seen.iter().chain(&self.listed).next()?.clone();
            return Some(Raced { unit: self.unit.clone(), other: other.unit.clone(), path, broke_off: true });
        }
        let is_seen = |changed: &&Changed| {
            let is_it = |looked: &PathBuf| *looked == changed.path;
            let is_above = |looked: &PathBuf| changed.has_below && looked.starts_with(&changed.path);
            let is_entry = |listed: &PathBuf| changed.path.parent() == Some(listed);
            self.seen.iter().any(|looked| is_it(looked) || is_above(looked))
                || self.listed.iter().any(|listed| is_entry(listed) || is_above(listed))
        };
        let changed = other.changed.iter().find(is_seen)?;
        Some(Raced { unit: self.unit.clone(), other: other.unit.clone(), path: changed.path.clone(), broke_off: false })
    }
}
