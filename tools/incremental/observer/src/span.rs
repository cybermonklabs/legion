//! Which unit a use belongs to.
//!
//! A process that does one unit at a time looks at a path that the engine gave it, at the begin and at the end of each
//! unit. The recorder sees that look among the others, so what the process and its children used in between is that unit's.
//!
//! A mark belongs to the process that made it and to everything below that process, and never to the whole request: eight
//! test programs side by side, each with one mark of its own, are eight spans. Where a process and its parents have more
//! than one mark open together, nothing is guessed: the use is shared, and counts for each unit that had not ended.

use crate::mem;
use std::collections::{BTreeMap, HashMap, HashSet};
use std::path::Path;

/// What belongs to no unit.
pub const SHARED: usize = 0;

/// The path at which a process says where a unit begins and ends.
#[derive(Clone, Debug)]
pub struct Mark {
    at: Vec<u8>,
}

impl Mark {
    /// The marks below this path. Nothing is ever made there: the work only looks.
    pub fn new(at: &Path) -> Self {
        Self {
            at: at.as_os_str().as_encoded_bytes().to_vec(),
        }
    }

    /// The name of a unit in a mark: every byte outside `A-Z a-z 0-9 . _ -` is written `%XX` in upper-case hex. Without
    /// this a unit whose name holds a slash would be another path.
    pub fn name(unit: &str) -> String {
        let mut name = String::with_capacity(unit.len());
        for byte in unit.bytes() {
            match byte {
                b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'.' | b'_' | b'-' => {
                    name.push(char::from(byte))
                }
                _ => name.push_str(&format!("%{byte:02X}")),
            }
        }
        name
    }

    fn unit(name: &[u8]) -> Option<String> {
        let mut bytes = Vec::with_capacity(name.len());
        let mut rest = name.iter().copied();
        while let Some(byte) = rest.next() {
            if byte == b'%' {
                let hex = [rest.next()?, rest.next()?];
                bytes.push(u8::from_str_radix(std::str::from_utf8(&hex).ok()?, 16).ok()?);
            } else {
                bytes.push(byte);
            }
        }
        String::from_utf8(bytes).ok()
    }

    /// Whether the path is the mark or below it, so that it is no input whatever it says.
    pub fn has(&self, path: &[u8]) -> bool {
        path.strip_prefix(&self.at[..])
            .is_some_and(|rest| rest.is_empty() || rest[0] == b'/')
    }

    /// The unit that this path marks, and whether it begins there.
    fn read(&self, path: &[u8]) -> Option<(String, bool)> {
        let rest = path.strip_prefix(&self.at[..])?;
        let (name, begins) = match rest.strip_prefix(b"/begin/") {
            Some(name) => (name, true),
            None => (rest.strip_prefix(b"/end/")?, false),
        };
        Self::unit(name).map(|unit| (unit, begins))
    }
}

/// One thing that was used.
#[derive(Clone, Debug, PartialEq, Eq, Hash)]
pub enum Item {
    /// The place of a path's answers, and which of its questions: [`FILE`], [`LINK`] or [`NAMES`].
    Path(usize, u8),
    /// A fact of the machine.
    Host(&'static str),
    /// A variable that the work was given.
    Variable(String),
}

/// What is at the end of a path, with its content.
pub const FILE: u8 = 1;
/// What is at a path itself.
pub const LINK: u8 = 2;
/// The names in a directory.
pub const NAMES: u8 = 4;

/// What one unit used, or what belongs to none.
#[derive(Default)]
pub struct Target {
    /// Each thing once, in the order in which it was asked first.
    pub items: Vec<Item>,
    noted: HashSet<Item>,
    /// What was not seen, by its kind and its text, and how often.
    pub gaps: BTreeMap<(&'static str, String), u64>,
}

impl Target {
    /// Notes a use.
    pub fn note(&mut self, item: Item) {
        if self.noted.insert(item.clone()) {
            self.items.push(item);
        }
    }

    /// Whether this use is noted already.
    pub fn has(&self, item: &Item) -> bool {
        self.noted.contains(item)
    }
}

struct Unit {
    target: usize,
    ended: bool,
    /// The process that marked its begin.
    by: i32,
    /// Every process whose use went to this span.
    processes: HashSet<i32>,
    /// A process that it started and that was still running at its end mark.
    lives_on: Option<i32>,
}

/// Every span of one watched process.
pub struct Spans {
    mark: Option<Mark>,
    /// [`SHARED`], and then one for each begin mark.
    pub targets: Vec<Target>,
    /// The spans that are open, by the process that marked them.
    open: HashMap<i32, Vec<usize>>,
    /// A thread's process and the parents of that. It is forgotten at each mark, because the kernel uses numbers again.
    chains: HashMap<i32, Vec<i32>>,
    units: HashMap<String, Unit>,
    lists: Vec<String>,
    taken: usize,
    /// What the names of its lists begin with.
    name: String,
}

impl Spans {
    /// `name` tells the lists of this process from those of every other.
    pub fn new(mark: Option<&Path>, name: String) -> Self {
        Self {
            mark: mark.map(Mark::new),
            targets: vec![Target::default()],
            open: HashMap::new(),
            chains: HashMap::new(),
            units: HashMap::new(),
            lists: Vec::new(),
            taken: 0,
            name,
        }
    }

    /// Takes a look at a mark.
    pub fn look(&mut self, tid: i32, path: &[u8]) {
        let Some((unit, begins)) = self.mark.as_ref().and_then(|mark| mark.read(path)) else {
            return;
        };
        // The kernel uses its process numbers again, so what was learnt of the tree before a mark is not trusted after it.
        self.chains.clear();
        if let Some(old) = self.units.get(&unit).map(|one| one.target) {
            self.open
                .values_mut()
                .for_each(|open| open.retain(|one| *one != old));
        }
        if begins {
            let by = self.group(tid);
            let target = self.targets.len();
            self.targets.push(Target::default());
            self.open.entry(by).or_default().push(target);
            let one = Unit {
                target,
                ended: false,
                by,
                processes: HashSet::new(),
                lives_on: None,
            };
            self.units.insert(unit, one);
        } else if let Some(one) = self.units.get_mut(&unit)
            && !one.ended
        {
            one.ended = true;
            // A process that the unit started and that is still running can answer a later unit with what it read for this
            // one, and no mark tells that. The plug-in has to say what such a process holds; until it does, this is named.
            one.lives_on = one
                .processes
                .iter()
                .find(|who| **who != one.by && mem::alive(**who))
                .copied();
        }
    }

    /// The process of a thread.
    fn group(&mut self, tid: i32) -> i32 {
        *self
            .chains
            .entry(tid)
            .or_insert_with(|| mem::parents(tid))
            .first()
            .unwrap_or(&tid)
    }

    /// Whose use it is what this thread does now.
    pub fn target(&mut self, tid: i32) -> usize {
        if self.open.values().all(Vec::is_empty) {
            return SHARED;
        }
        let chain = self.chains.entry(tid).or_insert_with(|| mem::parents(tid));
        let mut open = chain.iter().filter_map(|who| self.open.get(who)).flatten();
        let target = match (open.next(), open.next()) {
            // More than one unit is open in one tree: nothing is guessed, and it counts for each of them.
            (Some(one), None) => *one,
            _ => SHARED,
        };
        if target != SHARED {
            let who = *chain.first().unwrap_or(&tid);
            for one in self.units.values_mut().filter(|one| one.target == target) {
                one.processes.insert(who);
            }
        }
        target
    }

    /// Notes what was not seen.
    pub fn gap(&mut self, target: usize, kind: &'static str, what: String) {
        *self.targets[target].gaps.entry((kind, what)).or_default() += 1;
    }

    /// The span of a unit, or why its use can not be told apart from that of others.
    pub fn of(&self, unit: &str) -> Result<usize, String> {
        match self.units.get(unit) {
            Some(one) if one.ended && one.lives_on.is_some() => {
                let who = one.lives_on.unwrap_or_default();
                Err(format!(
                    "mark: it left the process {who} running, which can answer a later unit with what it read"
                ))
            }
            Some(one) if one.ended => Ok(one.target),
            Some(_) => Err("mark: its end mark is missing".to_owned()),
            // A process that marks nothing shares all that it used.
            None if self.units.is_empty() => Ok(SHARED),
            None => Err(
                "mark: its begin mark is missing, and another unit of its process has one"
                    .to_owned(),
            ),
        }
    }

    /// Makes one more list of what is shared and in no list yet. Gives it, and the names of all lists until now.
    pub fn cut(&mut self) -> (Option<(String, Vec<Item>)>, Vec<String>) {
        let new = self.targets[SHARED].items[self.taken..].to_vec();
        self.taken += new.len();
        let new = (!new.is_empty()).then(|| {
            self.lists
                .push(format!("{} {}", self.name, self.lists.len()));
            (self.lists[self.lists.len() - 1].clone(), new)
        });
        (new, self.lists.clone())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_mark_names_its_unit() {
        let mark = Mark::new(Path::new("/m"));
        for unit in ["a", "//pkg:target", "a b%/ü", ".."] {
            for (word, begins) in [("begin", true), ("end", false)] {
                let path = format!("/m/{word}/{}", Mark::name(unit));
                assert_eq!(mark.read(path.as_bytes()), Some((unit.to_owned(), begins)));
            }
        }
        assert_eq!(Mark::name("//pkg:target"), "%2F%2Fpkg%3Atarget");
        assert!(mark.has(b"/m") && mark.has(b"/m/x") && !mark.has(b"/mx"));
        assert_eq!(mark.read(b"/m/begin/%2"), None);
    }
}
