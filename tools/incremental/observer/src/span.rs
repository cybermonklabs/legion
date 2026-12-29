//! Which unit a use belongs to.
//!
//! A process that does one unit at a time looks at a path that the engine gave it, at the begin and at the end of each
//! unit. The recorder sees that look among the others, so what the process and its children used in between is that unit's.
//!
//! A mark belongs to the process that made it and to everything below that process, and never to the whole request: eight
//! test programs side by side, each with one mark of its own, are eight spans. Where a process and its parents have more
//! than one mark open together, nothing is guessed: the use is shared, and counts for each unit that had not ended. Where uses
//! are told apart by families, as below, it counts for the units that were open together, and for no other.
//!
//! What is used outside the marks counts for every unit that ends later. Only where the client accepts [`crate::PLUG_IN`]
//! it is told apart by families of processes. A family is a program that was started, with all processes that it forked and
//! all that these started. The uses of a family count for the units that one of its processes marked: they have its memory,
//! or can read from it. What another process hands to a family is an argument, a variable or a pipe, and for that the client
//! answers.
//!
//! By a third look a program says that the unit's own code begins now. Until then it only started, and the client can answer
//! for what a program uses for that alone ([`Spans::ready`]).

use crate::mem;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::path::Path;

/// What belongs to no unit, and counts for each.
pub const SHARED: usize = 0;

/// The path at which a process says where a unit begins and ends.
#[derive(Clone, Debug)]
pub struct Mark {
    at: Vec<u8>,
}

impl Mark {
    /// The marks below this path. Nothing is ever made there: the work only looks.
    pub fn new(at: &Path) -> Self {
        Self { at: at.as_os_str().as_encoded_bytes().to_vec() }
    }

    /// The name of a unit in a mark: every byte outside `A-Z a-z 0-9 . _ -` is written `%XX` in upper-case hex. Without
    /// this a unit whose name holds a slash would be another path.
    pub fn name(unit: &str) -> String {
        let mut name = String::with_capacity(unit.len());
        for byte in unit.bytes() {
            match byte {
                b'A'..=b'Z' | b'a'..=b'z' | b'0'..=b'9' | b'.' | b'_' | b'-' => name.push(char::from(byte)),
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
        path.strip_prefix(&self.at[..]).is_some_and(|rest| rest.is_empty() || rest[0] == b'/')
    }

    /// The unit that this path marks, and what it says of it.
    fn read(&self, path: &[u8]) -> Option<(String, At)> {
        let rest = path.strip_prefix(&self.at[..])?;
        let words = [(&b"/begin/"[..], At::Begin), (b"/ready/", At::Ready), (b"/end/", At::End)];
        let (name, at) = words.into_iter().find_map(|(word, at)| Some((rest.strip_prefix(word)?, at)))?;
        Self::unit(name).map(|unit| (unit, at))
    }
}

/// What a look at a mark says of its unit: it begins, its own code begins, or it ends.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum At {
    Begin,
    Ready,
    End,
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

/// Something that was not seen.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub struct Gap {
    /// Of which kind it is, such as `host`.
    pub kind: &'static str,
    /// The path that it is about, or nothing.
    pub at: Vec<u8>,
    /// What was not seen.
    pub what: String,
}

/// A process that asked for another program.
#[derive(Clone, Copy)]
struct Program {
    /// When the process began, since the kernel uses the numbers again.
    began: u64,
    /// Where its stack began when it asked last. Each new program gets another place, so this says whether the kernel did it.
    stack: u64,
    /// Whether it did it before.
    is_one: bool,
}

/// Files by their device and inode.
pub type Files = HashSet<(u64, u64)>;

/// A process that started a program: its number, and when it began, since the kernel uses the numbers again.
type Root = (i32, u64);

/// What one unit used, or several that were open together, or what a family of processes used outside the units.
#[derive(Default)]
pub struct Target {
    /// Each thing once, in the order in which it was asked first.
    pub items: Vec<Item>,
    noted: HashSet<Item>,
    /// The directories that it made and listed itself, where all that was in them was its own.
    pub own_listed: BTreeSet<Vec<u8>>,
    /// The facts of the machine among them.
    pub hosts: BTreeSet<&'static str>,
    /// What was not seen, and how often.
    pub gaps: BTreeMap<Gap, u64>,
    /// The family of the process that marked the unit, or whose uses these are. `None` where nobody can tell.
    root: Option<Root>,
    /// The families above that one.
    above: Vec<Root>,
    is_unit: bool,
    /// The units that were open together when this was used, where it is theirs.
    units: Vec<usize>,
    /// The processes that did something for this unit, beside the one that marked it.
    helpers: HashSet<i32>,
    /// The lists that together hold these uses, where they are no unit's: the name of each, and where it begins and ends.
    lists: Vec<(String, usize, usize)>,
    /// A unit left a process running that did something for it, and what the unit used is here too.
    has_left: bool,
}

impl Target {
    /// Notes a use.
    pub fn note(&mut self, item: Item) {
        if self.noted.insert(item.clone()) {
            if let Item::Host(what) = item {
                self.hosts.insert(what);
            }
            self.items.push(item);
        }
    }

    /// Whether this use is noted already.
    pub fn has(&self, item: &Item) -> bool {
        self.noted.contains(item)
    }

    fn is_empty(&self) -> bool {
        self.items.is_empty() && self.gaps.is_empty()
    }
}

struct Unit {
    target: usize,
    ended: bool,
    /// Its two marks came from two processes, so nobody knows whose the uses in between are.
    is_split: bool,
    /// The process that marked its begin, and when.
    by: i32,
    at: u64,
    /// A process that it started and that was still running at its end mark.
    lives_on: Option<i32>,
    /// What its program did to start, once that is known.
    start: Option<Start>,
}

/// What was used before the own code of a unit began. An empty one says that nobody can tell.
#[derive(Clone, Default)]
struct Start {
    /// The spans that have such uses, each with how many it had then. A thing that is used again later is in it once more.
    until: Vec<(usize, usize)>,
    /// The files that were open then. A read of one of them does not stop.
    open: Files,
}

/// The first look by which a process said that the own code of a unit begins.
struct Ready {
    /// When the process began.
    began: u64,
    /// The units that were open then, and those of them that have not said it yet. Until each has, code of one of them can have
    /// run before.
    units: Vec<usize>,
    waits: Vec<usize>,
    start: Start,
}

/// Where a thread is in the tree of processes.
#[derive(Clone, Default)]
struct Line {
    /// Its process and the parents of that, up to the first process.
    chain: Vec<i32>,
    /// Its family, and the families above.
    root: Option<Root>,
    above: Vec<Root>,
    /// Whose use it is what it does. That changes only at a mark or where a program starts, and then the line is forgotten.
    target: Option<usize>,
    /// A process in the chain asked for a program, and the kernel has not started it, or has refused it. So this line can be
    /// another one at the next look.
    is_open: bool,
}

/// A list of uses that is new: whose it is, its name, and the uses.
pub type New = (usize, String, Vec<Item>);

/// Every span of one watched process.
pub struct Spans {
    mark: Option<Mark>,
    /// [`SHARED`], and then the units and the families as they came.
    pub targets: Vec<Target>,
    /// The spans that are open, by the process that marked them.
    open: HashMap<i32, Vec<usize>>,
    /// Where each thread is. It is forgotten at each mark, because the kernel uses its numbers again.
    lines: HashMap<i32, Line>,
    units: HashMap<String, Unit>,
    /// The processes that said that the own code of a unit begins.
    ready: HashMap<i32, Ready>,
    /// The first process.
    first: i32,
    /// Whether the client answers for what one family hands to another.
    by_family: bool,
    families: HashMap<Root, usize>,
    /// Where the uses are of units that were open together.
    groups: HashMap<Vec<usize>, usize>,
    /// The processes that started a program, with when they began.
    programs: HashMap<i32, Program>,
    /// The threads whose program is about to start, with whose use its files are.
    starting: HashMap<i32, usize>,
    /// The processes that set a handler after which the kernel does not make an interrupted call again.
    endable: HashMap<i32, Program>,
    /// The processes that take in the orphans below them, and when each process of the work made another one.
    reapers: HashSet<i32>,
    forks: HashMap<i32, Vec<u64>>,
    /// Every process of the work that was ever seen.
    known: HashSet<i32>,
    /// The spans in which a process was made.
    forked: HashSet<usize>,
    /// How many lists there were, with those that went into a longer one.
    named: usize,
    /// What the names of its lists begin with.
    name: String,
}

impl Spans {
    /// `first` is the first process, and `name` tells its lists from those of every other. `by_family` says that the client
    /// answers for what one family of processes hands to another.
    pub fn new(mark: Option<&Path>, first: i32, by_family: bool, name: String) -> Self {
        Self {
            mark: mark.map(Mark::new),
            targets: vec![Target::default()],
            open: HashMap::new(),
            lines: HashMap::new(),
            units: HashMap::new(),
            ready: HashMap::new(),
            first,
            by_family,
            families: HashMap::new(),
            groups: HashMap::new(),
            programs: HashMap::new(),
            starting: HashMap::new(),
            endable: HashMap::new(),
            reapers: HashSet::new(),
            forks: HashMap::new(),
            known: HashSet::new(),
            forked: HashSet::new(),
            named: 0,
            name,
        }
    }

    /// Takes a look at a mark.
    pub fn look(&mut self, tid: i32, path: &[u8]) {
        let Some((unit, at)) = self.mark.as_ref().and_then(|mark| mark.read(path)) else {
            return;
        };
        // The kernel uses its process numbers again, so what was learnt of the tree before a mark is not trusted after it.
        self.lines.clear();
        if at == At::Ready {
            return self.ready(tid, &unit);
        }
        let begins = at == At::Begin;
        let old = self.units.get(&unit).map(|one| one.target).filter(|_| begins);
        if let Some(target) = self.units.get(&unit).map(|one| one.target) {
            self.open.values_mut().for_each(|open| open.retain(|one| *one != target));
        }
        if begins {
            let line = self.line(tid).clone();
            let by = *line.chain.first().unwrap_or(&tid);
            let target = self.targets.len();
            self.targets.push(Target { root: line.root, above: line.above, is_unit: true, ..Target::default() });
            // The same unit once more: this time can go on from what the first time left in the memory of the process.
            if let Some(old) = old {
                let (items, gaps) = (self.targets[old].items.clone(), self.targets[old].gaps.clone());
                items.into_iter().for_each(|item| self.targets[target].note(item));
                self.targets[target].gaps = gaps;
            }
            self.open.entry(by).or_default().push(target);
            // What it used the first time is no start of this time.
            let start = old.map(|_| Start::default());
            let one = Unit { target, ended: false, is_split: false, by, at: mem::now(), lives_on: None, start };
            self.units.insert(unit, one);
            return;
        }
        let who = self.line(tid).chain.first().copied();
        let Some(one) = self.units.get_mut(&unit).filter(|one| !one.ended) else { return };
        one.ended = true;
        one.is_split = who != Some(one.by);
        let (target, by, at) = (one.target, one.by, one.at);
        // The unit can still be at work in a process that it started, and then its record stops in the middle.
        if self.forked.contains(&target) {
            let is_adopted = |parent: i32, began: u64| {
                let made = self.forks.get(&parent).map_or(&[][..], Vec::as_slice);
                self.reapers.contains(&parent) && !made.iter().any(|at| (*at..at + 20).contains(&began))
            };
            one.lives_on = mem::started_below(by, self.first, at, &is_adopted);
        }
        let groups: Vec<usize> = self.groups.values().copied().filter(|one| self.reaches(*one, target)).collect();
        groups.into_iter().chain([target]).for_each(|used| self.hand_on(used));
    }

    /// A process that did something for a unit and lives on can hand that to a later one, over a pipe or from its memory. So
    /// all that was used here counts for the later ones as well.
    fn hand_on(&mut self, used: usize) {
        if !std::mem::take(&mut self.targets[used].helpers).iter().any(|pid| !mem::is_dead(*pid)) {
            return;
        }
        let shared = match self.targets[used].root {
            Some(root) => self.family(root, self.targets[used].above.clone()),
            None => SHARED,
        };
        let (items, gaps) = (self.targets[used].items.clone(), self.targets[used].gaps.clone());
        items.into_iter().for_each(|item| self.targets[shared].note(item));
        for (gap, times) in gaps {
            *self.targets[shared].gaps.entry(gap).or_default() += times;
        }
        self.targets[shared].has_left = true;
    }

    /// The own code of a unit begins. The start of a process is over at its first such look, and only where no process above it
    /// had one: else the code of a unit has run there already. It is the start of each unit that is open at that look, once all
    /// of these have said it.
    fn ready(&mut self, tid: i32, unit: &str) {
        let chain = self.line(tid).chain.clone();
        let began = |who: &i32| mem::process(*who).map(|(_, began)| began);
        let Some((who, now)) = chain.first().and_then(|who| Some((*who, began(who)?))) else { return };
        if !chain.iter().any(|who| self.ready.get(who).is_some_and(|one| Some(one.began) == began(who))) {
            let units = self.open_in(&chain);
            let start = self.start_of(&units).unwrap_or_default();
            self.ready.insert(who, Ready { began: now, waits: units.clone(), units, start });
        }
        let Some(target) = self.units.get(unit).map(|one| one.target) else { return };
        let Some(said) = self.ready.get_mut(&who).filter(|one| one.began == now) else { return };
        said.waits.retain(|one| *one != target);
        if said.waits.is_empty() {
            for one in self.units.values_mut().filter(|one| one.start.is_none() && said.units.contains(&one.target)) {
                one.start = Some(said.start.clone());
            }
        }
    }

    /// What was used until now for these units, which are all that are open here. `None` where nobody can tell.
    fn start_of(&mut self, units: &[usize]) -> Option<Start> {
        // What their own program used before they began is of the start too. What is shared by all is not: it can be anybody's.
        let families: BTreeSet<usize> =
            units.iter().filter_map(|one| self.families.get(&self.targets[*one].root?).copied()).collect();
        if families.iter().any(|one| self.targets[*one].has_left) {
            return None;
        }
        let by = self.units.values().filter(|one| units.contains(&one.target)).map(|one| one.by);
        let pids: BTreeSet<i32> = by.flat_map(|by| mem::below(by).into_iter().chain([by])).collect();
        let open = mem::open_files(&pids.into_iter().collect::<Vec<_>>())?;
        let groups =
            self.groups.iter().filter(|(all, _)| all.iter().all(|one| units.contains(one))).map(|(_, group)| *group);
        let used: Vec<usize> = groups.chain(families).chain(units.iter().copied()).collect();
        let until = used.iter().map(|of| (*of, self.targets[*of].items.len())).collect();
        used.iter().for_each(|of| self.targets[*of].noted.clear());
        Some(Start { until, open })
    }

    /// The uses of paths that count for a unit, each with whether it came before the unit's own code began, and the files that
    /// were open at that moment. `None` where nobody can tell.
    pub fn of_start(&self, unit: &str) -> Option<(Vec<(usize, bool)>, &Files)> {
        let (one, mut uses) = (self.units.get(unit)?, Vec::new());
        let start = one.start.as_ref()?;
        for of in self.shared_with(one.target).0.into_iter().chain([one.target]) {
            let until = start.until.iter().find(|(at, _)| *at == of).map_or(0, |(_, until)| *until);
            uses.extend(self.targets[of].items.iter().enumerate().filter_map(|(at, item)| match item {
                Item::Path(place, _) => Some((*place, at < until)),
                _ => None,
            }));
        }
        Some((uses, &start.open))
    }

    /// A process is about to be made.
    pub fn fork(&mut self, tid: i32) {
        if self.mark.is_none() {
            return;
        }
        let chain = self.line(tid).chain.clone();
        self.forked.extend(self.open_in(&chain));
        if let Some(who) = chain.first() {
            self.forks.entry(*who).or_default().push(mem::now());
        }
        // The new process can get the number of one that is known here and has ended.
        self.lines.clear();
    }

    /// A process sets a handler after which the kernel does not make an interrupted call again.
    pub fn can_be_ended(&mut self, tid: i32) {
        let who = mem::group(tid);
        if let Some((began, stack)) = mem::program(who) {
            self.endable.insert(who, Program { began, stack, is_one: true });
        }
    }

    /// Whose use it is what the processes do that have such a handler now. A new program has none, and a fork has all that the
    /// process had which made it.
    pub fn where_a_signal_ends_calls(&mut self) -> Vec<usize> {
        let Self { endable, .. } = self;
        endable.retain(|who, one| mem::program(*who).is_some_and(|now| now == (one.began, one.stack)));
        if endable.is_empty() {
            return Vec::new();
        }
        let mut found = Vec::new();
        for pid in mem::below(self.first).into_iter().chain([self.first]) {
            let mut at = pid;
            let has_one = loop {
                if self.endable.contains_key(&at) {
                    break true;
                }
                let is_program = at == self.first || self.programs.get(&at).is_some_and(|one| one.is_one);
                match mem::process(at) {
                    Some((parent, _)) if !is_program => at = parent,
                    _ => break false,
                }
            };
            if has_one {
                found.push(self.target(pid));
            }
        }
        found.sort_unstable();
        found.dedup();
        found
    }

    /// A process says that it takes in the orphans below it.
    pub fn reaps(&mut self, tid: i32) {
        self.reapers.insert(mem::group(tid));
    }

    /// A process is about to become another program. It keeps nothing of the memory that it had. Gives whose use the files of
    /// the new program are, where that is another family than the one that starts it.
    pub fn exec(&mut self, tid: i32) -> Option<usize> {
        let line = self.line(tid).clone();
        let who = line.chain.first().copied().unwrap_or(tid);
        let (began, stack) = mem::program(who)?;
        let before = self.programs.get(&who).filter(|one| one.began == began);
        let is_one = before.is_some_and(|one| one.is_one || one.stack != stack);
        self.programs.insert(who, Program { began, stack, is_one });
        if !self.by_family {
            return None;
        }
        // Only the process itself and what is below it are of another family now.
        self.lines.retain(|_, line| !line.chain.contains(&who));
        let has_unit = line.chain.iter().any(|who| self.open.get(who).is_some_and(|open| !open.is_empty()));
        let old = line.root.filter(|root| *root != (who, began) && !has_unit)?;
        let above = [&[old][..], &line.above].concat();
        Some(self.family((who, began), above))
    }

    /// Says whose use it is what is asked for this thread, until it is said again with `None`.
    pub fn starts(&mut self, tid: i32, target: Option<usize>) {
        match target {
            Some(target) => drop(self.starting.insert(tid, target)),
            None => drop(self.starting.remove(&tid)),
        }
    }

    /// Whether this is or was a process of the work.
    pub fn is_known(&self, pid: i32) -> bool {
        self.known.contains(&pid)
    }

    /// Every process of the work that was ever seen.
    pub fn known(&self) -> Vec<i32> {
        self.known.iter().copied().collect()
    }

    fn line(&mut self, tid: i32) -> &Line {
        let (programs, first, by_family) = (&self.programs, self.first, self.by_family);
        let known = &mut self.known;
        if self.lines.get(&tid).is_some_and(|line| line.is_open) {
            self.lines.remove(&tid);
        }
        self.lines.entry(tid).or_insert_with(|| {
            let mut line = Line { chain: mem::parents(tid), ..Line::default() };
            known.extend(&line.chain);
            // An orphan has lost its parents, and with them whose memory it has or who reads from it.
            if by_family && line.chain.last() == Some(&first) {
                // The recorder sees a call before the kernel answers, and the kernel can refuse the program. Then the process
                // still has the memory of the one that made it.
                let is_program = |who: &i32| {
                    let (began, stack) = mem::program(*who)?;
                    let is_one = |one: &Program| one.began == began && (one.is_one || one.stack != stack);
                    (*who == first || programs.get(who).is_some_and(is_one)).then_some((*who, began))
                };
                let mut roots = line.chain.iter().filter_map(is_program);
                line.root = roots.next();
                line.above = roots.collect();
                let of_root = line.root.into_iter().chain(line.above.iter().copied());
                let started: Vec<i32> = of_root.map(|(who, _)| who).collect();
                line.is_open = line.chain.iter().any(|who| programs.contains_key(who) && !started.contains(who));
            }
            line
        })
    }

    /// Whose use it is what this thread does now.
    pub fn target(&mut self, tid: i32) -> usize {
        if !self.by_family && self.open.values().all(Vec::is_empty) {
            return SHARED;
        }
        if let Some(target) = self.starting.get(&tid) {
            return *target;
        }
        if let Some(target) = self.lines.get(&tid).filter(|line| !line.is_open).and_then(|line| line.target) {
            return target;
        }
        let target = self.find_target(tid);
        if let Some(line) = self.lines.get_mut(&tid) {
            line.target = Some(target);
        }
        target
    }

    fn find_target(&mut self, tid: i32) -> usize {
        let Line { chain, root, above, .. } = self.line(tid).clone();
        let open = self.open_in(&chain);
        let used = match (&open[..], root) {
            (&[one], _) => one,
            // More than one unit is open in one tree: nothing is guessed, and it counts for each of them.
            ([_, ..], Some(_)) => self.group(&open),
            ([], Some(root)) => return self.family(root, above),
            (_, None) => return SHARED,
        };
        let who = chain.first().copied();
        if !self.open.contains_key(&who.unwrap_or(tid)) {
            self.targets[used].helpers.extend(who);
        }
        used
    }

    /// The units that these processes marked and that have not ended.
    fn open_in(&self, chain: &[i32]) -> Vec<usize> {
        chain.iter().filter_map(|who| self.open.get(who)).flatten().copied().collect()
    }

    /// Where the uses are of these units, which are open together.
    fn group(&mut self, open: &[usize]) -> usize {
        let mut units = open.to_vec();
        units.sort_unstable();
        if let Some(group) = self.groups.get(&units) {
            return *group;
        }
        let Target { root, above, .. } = &self.targets[units[0]];
        self.targets.push(Target { root: *root, above: above.clone(), units: units.clone(), ..Target::default() });
        self.groups.insert(units, self.targets.len() - 1);
        self.targets.len() - 1
    }

    /// Where the uses of a family outside the units are.
    fn family(&mut self, root: Root, above: Vec<Root>) -> usize {
        *self.families.entry(root).or_insert_with(|| {
            self.targets.push(Target { root: Some(root), above, ..Target::default() });
            self.targets.len() - 1
        })
    }

    /// Whether what units used together, or a family outside the units, counts for this target.
    fn reaches(&self, used: usize, target: usize) -> bool {
        let (of, to) = (&self.targets[used], &self.targets[target]);
        if !to.units.is_empty() {
            return to.units.iter().all(|one| self.reaches(used, *one));
        }
        if !of.units.is_empty() {
            return of.units.contains(&target);
        }
        match to.root {
            Some(root) => of.root == Some(root) || of.above.contains(&root),
            None => true,
        }
    }

    /// Whether a target may take what another made as its own, because all that the other used counts for it too.
    pub fn is_own(&self, by: usize, target: usize) -> bool {
        let is_told = target != SHARED && self.targets[target].root.is_some();
        by == target || by == SHARED || (is_told && !self.targets[by].is_unit && self.reaches(by, target))
    }

    /// What is not this unit's alone and counts for it: [`SHARED`], what it used together with others, and the families that
    /// reach it. Then whether there is more that was used outside the units, for which the client answers.
    pub fn shared_with(&self, target: usize) -> (Vec<usize>, bool) {
        let families =
            (1..self.targets.len()).filter(|one| !self.targets[*one].is_unit && !self.targets[*one].is_empty());
        let (mut counts, more): (Vec<usize>, Vec<usize>) = families.partition(|one| self.reaches(*one, target));
        counts.insert(0, SHARED);
        (counts, more.into_iter().any(|one| self.is_family(one)))
    }

    /// Whether something that was used outside the units is in a list already, and so in records.
    pub fn is_given(&self, target: usize) -> bool {
        !self.targets[target].lists.is_empty()
    }

    /// Whether this is what a family of processes did outside the units.
    pub fn is_family(&self, target: usize) -> bool {
        target != SHARED && !self.targets[target].is_unit && self.targets[target].units.is_empty()
    }

    /// Whether some process marked the begin of this unit.
    pub fn is_marked(&self, unit: &str) -> bool {
        self.units.contains_key(unit)
    }

    /// What families of processes used outside the units.
    pub fn beside(&self) -> Vec<Item> {
        let families = (1..self.targets.len()).filter(|one| self.is_family(*one));
        let mut seen = HashSet::new();
        families.flat_map(|one| &self.targets[one].items).filter(|item| seen.insert(*item)).cloned().collect()
    }

    /// Notes what was not seen.
    pub fn gap(&mut self, target: usize, kind: &'static str, at: &[u8], what: String) {
        *self.targets[target].gaps.entry(Gap { kind, at: at.to_vec(), what }).or_default() += 1;
    }

    /// The span of a unit, or why its use can not be told apart from that of others.
    pub fn of(&self, unit: &str) -> Result<usize, String> {
        match self.units.get(unit) {
            Some(Unit { ended: true, lives_on: Some(who), .. }) => {
                Err(format!("mark: it left the process {who} running, which can still be at work for it"))
            }
            // Where all that is outside the units counts for each, nothing is lost by that.
            Some(Unit { ended: true, is_split: true, .. }) if self.by_family => Err(
                "mark: its begin and its end came from two processes, so nobody knows whose the uses in between are"
                    .to_owned(),
            ),
            Some(Unit { ended: true, target, .. }) => Ok(*target),
            Some(_) => Err("mark: its end mark is missing".to_owned()),
            // A process that marks nothing shares all that it used.
            None if self.units.is_empty() && !self.by_family => Ok(SHARED),
            None => Err("mark: its begin mark is missing".to_owned()),
        }
    }

    /// Makes one more list of what is shared here and in no list yet, and gives the names of the lists that together hold
    /// all of it until now.
    ///
    /// A list that is not much longer than what is new goes into the new one. So there are few lists however many units
    /// there were, and each use is in few lists over all.
    pub fn cut(&mut self, shared: usize) -> (Option<New>, Vec<String>) {
        let target = &mut self.targets[shared];
        let end = target.items.len();
        let mut from = target.lists.last().map_or(0, |(_, _, end)| *end);
        let new = (from < end).then(|| {
            while let Some((_, start, stop)) = target.lists.last()
                && stop - start <= 2 * (end - from)
            {
                from = *start;
                target.lists.pop();
            }
            let name = format!("{} {}", self.name, self.named);
            self.named += 1;
            target.lists.push((name.clone(), from, end));
            (shared, name, target.items[from..end].to_vec())
        });
        (new, target.lists.iter().map(|(name, _, _)| name.clone()).collect())
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn few_lists_hold_all_that_is_shared() {
        let mut spans = Spans::new(None, 1, false, "process".to_owned());
        let mut given: HashMap<String, Vec<Item>> = HashMap::new();
        let mut handed = 0;
        for place in 0..1000 {
            spans.targets[SHARED].note(Item::Path(place, FILE));
            let (new, names) = spans.cut(SHARED);
            let (_, name, items) = new.expect("something is new");
            handed += items.len();
            assert!(given.insert(name, items).is_none(), "each list has a name of its own");
            let held: Vec<&Item> = names.iter().flat_map(|name| &given[name]).collect();
            assert_eq!(held, spans.targets[SHARED].items.iter().collect::<Vec<_>>());
            assert!(names.len() <= 12, "{} lists for {} uses", names.len(), place + 1);
        }
        assert!(handed < 20_000, "{handed} uses were handed over for 1000");
        assert!(spans.cut(SHARED).0.is_none(), "nothing is new");
    }

    #[test]
    fn a_mark_names_its_unit() {
        let mark = Mark::new(Path::new("/m"));
        for unit in ["a", "//pkg:target", "a b%/ü", ".."] {
            for (word, at) in [("begin", At::Begin), ("ready", At::Ready), ("end", At::End)] {
                let path = format!("/m/{word}/{}", Mark::name(unit));
                assert_eq!(mark.read(path.as_bytes()), Some((unit.to_owned(), at)));
            }
        }
        assert_eq!(Mark::name("//pkg:target"), "%2F%2Fpkg%3Atarget");
        assert!(mark.has(b"/m") && mark.has(b"/m/x") && !mark.has(b"/mx"));
        assert_eq!(mark.read(b"/m/begin/%2"), None);
    }
}
