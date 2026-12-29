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
//! A process whose maker has ended is in the hands of another one, and its parents say nothing of who made it. What it does
//! still counts for the family that it is of ([`Image`]).
//!
//! By a third look a program says that the unit's own code begins now. Until then it only started, and the client can answer
//! for what a program uses for that alone ([`Spans::ready`]).

use crate::mem;
use crate::signal::{self, Signals};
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
    /// The place of a path's answers, and which of its questions: [`FILE`], [`LINK`], [`NAMES`] or a right.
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
/// Whether it may be read, or its names listed.
pub const READ: u8 = 8;
/// Whether it may be written to, or its names changed.
pub const WRITE: u8 = 16;
/// Whether it may be run, or gone through.
pub const RUN: u8 = 32;

/// The name of the right that a question is about ([`crate::answer::RIGHTS`]), where it is about one.
pub fn right(kind: u8) -> Option<&'static str> {
    match kind {
        READ => Some("read"),
        WRITE => Some("write"),
        RUN => Some("run"),
        _ => None,
    }
}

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

/// A program in the memory of a process, by where its stack begins. The kernel picks that place anew for each program that it
/// starts, and a process that is made has the one of its maker. So a process says by it of which program it is, also where its
/// maker has ended and another process took it in.
#[derive(Default)]
struct Image {
    /// The signals for which some process of it set a handler after which the kernel does not make an interrupted call again.
    signals: Signals,
    /// The families of it, each with those above. There are two only where the kernel picks no places, and then nobody can
    /// tell.
    of: Vec<(Root, Vec<Root>)>,
}

/// A process that asked for another program.
struct Program {
    /// When the process began, since the kernel uses the numbers again.
    began: u64,
    /// Where its stack began when it asked last. Each new program gets another place, so this says whether the kernel did it.
    stack: u64,
    /// Whether it did it before.
    is_one: bool,
    /// When it asked last.
    asked: u64,
    /// The families above it. `None` where nobody can tell.
    above: Option<Vec<Root>>,
}

impl Program {
    /// Whether the kernel started a program that it asked for. `now` is when the process began and where its stack
    /// begins.
    fn has_started(&self, now: Option<(u64, u64)>) -> bool {
        now.is_some_and(|(began, stack)| self.began == began && (self.is_one || self.stack != stack))
    }
}

/// A program that set a handler after which the kernel does not make an interrupted call again: when its process
/// began, and where its stack begins.
struct Handles {
    began: u64,
    stack: u64,
    /// The signals that it handles so, and those of the programs that the process was before.
    signals: Signals,
    before: Signals,
}

/// The children of a process at one moment: how many it had made by then, and which of them had not ended.
#[derive(Clone)]
struct Children {
    made: usize,
    alive: Vec<i32>,
    /// Whether it waited for them at that moment, in a call that goes on until one of them ends. The signal of the first one
    /// that ends then comes in that call, and ends no other one.
    waits: bool,
}

impl Children {
    /// Whether nothing more can come from them that ends a call: one or none is left, and that one is waited for.
    fn are_done(&self, made: usize) -> bool {
        self.made == made && self.alive.len() <= usize::from(self.waits)
    }

    /// How many of these have ended since then, and which it has now. `made` is how many it made until now. Nothing where
    /// the two do not fit, or where nobody can tell.
    fn since(&self, who: i32, made: usize) -> Option<(usize, Vec<i32>)> {
        let now = mem::children(who)?;
        let ended = self.alive.iter().filter(|child| !now.contains(child)).count();
        (now.len() + ended == self.alive.len() + made.checked_sub(self.made)?).then_some((ended, now))
    }

    /// The same at this moment, where the process waits for them, and no signal of them can have ended a call before.
    fn waited_for(&self, who: i32, made: usize) -> Option<Self> {
        let mut had = self.clone();
        if self.waits {
            let (ended, alive) = self.since(who, made)?;
            had = Self { made, alive, waits: false };
            if ended > 1 {
                return None;
            }
        }
        if !mem::waits(who) {
            return None;
        }
        // None of them ended until now, so it still waits.
        let (ended, alive) = had.since(who, made)?;
        (ended == 0).then_some(Self { made, alive, waits: true })
    }
}

/// A process in which a signal can end a call for good.
#[derive(Clone, Default)]
struct Caller {
    /// Where it was at its last call.
    line: Line,
    /// How many calls came since then from processes below it.
    asked: u32,
    /// What said that it rests, and in which turn that was asked ([`Spans::turn`]).
    rests: Option<(u64, mem::Rest)>,
    /// Its children at that call. Each that had ended by then had sent its signal before, and that signal ends no later
    /// call. Nothing where that is not known.
    children: Option<Children>,
    /// Whether every call is known that it made before it rested. So as long as it rests, no call that is lost is one
    /// of its own.
    is_sure: bool,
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
    /// When its process began, and where the stack of its program begins.
    began: u64,
    stack: u64,
    /// For which signals it has a handler after which the kernel does not make an interrupted call again. Nobody asks for it
    /// before some process of the work has such a handler.
    ends: Signals,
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
    /// The first process, once it is there.
    first: i32,
    /// Whether the client answers for what one family hands to another.
    by_family: bool,
    families: HashMap<Root, usize>,
    /// Where the uses are of units that were open together.
    groups: HashMap<Vec<usize>, usize>,
    /// The processes that started a program, with when they began.
    programs: HashMap<i32, Program>,
    /// The programs by where their stacks begin, and for each process when it began and the last such place that was seen. One
    /// that has ended does not say it any more.
    images: HashMap<u64, Image>,
    stacks: HashMap<i32, (u64, u64)>,
    /// The threads whose program is about to start, with whose use its files are.
    starting: HashMap<i32, usize>,
    /// The processes that set a handler after which the kernel does not make an interrupted call again, and whether
    /// one ever did.
    handlers: HashMap<i32, Handles>,
    is_handled: bool,
    /// The signals that can have come to any process of the work, and those that can have come to one from a timer of its
    /// own. That a child ended is not among them, since the kernel tells which children there are.
    came: Signals,
    timers: HashMap<i32, Signals>,
    /// The processes that set one after which the kernel does make it again, so that they lose calls and nothing is
    /// wrong.
    restarting: HashSet<i32>,
    /// The processes in which a signal can end a call for good. One that has ended can have lost its last call.
    callers: BTreeMap<Root, Caller>,
    /// How many calls came, and which was the last one of each thread. A thread makes its next call only after the
    /// recorder has answered the last one. So when a thread calls whose last turn was this one or a later one, every
    /// call has a lower number that was made before this turn, and it is known of each whether it was lost.
    turn: u64,
    turns: HashMap<i32, u64>,
    /// Those that had ended in some turn. They go out of `callers` once every call from before that is known.
    leave: Vec<(u64, Root)>,
    /// The processes that take in the orphans below them, and when each process of the work made another one.
    reapers: HashSet<i32>,
    forks: HashMap<i32, Vec<u64>>,
    /// Every process of the work that was ever seen, and how many of these each process made.
    known: HashSet<i32>,
    made: HashMap<i32, usize>,
    /// The spans in which a process was made.
    forked: HashSet<usize>,
    /// How many lists there were, with those that went into a longer one.
    named: usize,
    /// What the names of its lists begin with.
    name: String,
}

impl Spans {
    /// `name` tells its lists from those of every other. `by_family` says that the client answers for what one family of
    /// processes hands to another.
    pub fn new(mark: Option<&Path>, by_family: bool, name: String) -> Self {
        Self {
            mark: mark.map(Mark::new),
            targets: vec![Target::default()],
            open: HashMap::new(),
            lines: HashMap::new(),
            units: HashMap::new(),
            ready: HashMap::new(),
            first: 0,
            by_family,
            families: HashMap::new(),
            groups: HashMap::new(),
            programs: HashMap::new(),
            images: HashMap::new(),
            stacks: HashMap::new(),
            starting: HashMap::new(),
            handlers: HashMap::new(),
            is_handled: false,
            came: signal::AT_ANY_TIME,
            timers: HashMap::new(),
            restarting: HashSet::new(),
            callers: BTreeMap::new(),
            turn: 0,
            turns: HashMap::new(),
            leave: Vec::new(),
            reapers: HashSet::new(),
            forks: HashMap::new(),
            known: HashSet::new(),
            made: HashMap::new(),
            forked: HashSet::new(),
            named: 0,
            name,
        }
    }

    /// The first process of the work is there.
    pub fn begins(&mut self, first: i32) {
        self.first = first;
        self.lines.clear();
    }

    /// Takes a look at a mark.
    pub fn look(&mut self, tid: i32, path: &[u8]) {
        let Some((unit, at)) = self.mark.as_ref().and_then(|mark| mark.read(path)) else {
            return;
        };
        // The kernel uses its process numbers again, so what was learnt of the tree before a mark is not trusted after it.
        self.lines.clear();
        match at {
            At::Ready => self.ready(tid, &unit),
            At::Begin | At::End => self.begins_or_ends(tid, unit, at == At::Begin),
        }
        self.let_go(self.turn, |_| true);
    }

    fn begins_or_ends(&mut self, tid: i32, unit: String, begins: bool) {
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
        let mut lives_on = None;
        if self.forked.contains(&target) {
            let is_adopted = |parent: i32, began: u64| {
                let made = self.forks.get(&parent).map_or(&[][..], Vec::as_slice);
                self.reapers.contains(&parent) && !made.iter().any(|at| (*at..at + 20).contains(&began))
            };
            let of = self.targets[target].root;
            let is_others = |orphan: i32| {
                let line = self.new_line(orphan);
                of.zip(line.root).is_some_and(|(of, root)| root != of && !line.above.contains(&of))
            };
            lives_on = mem::started_below(by, self.first, at, &is_adopted, &is_others);
        }
        if let Some(one) = self.units.get_mut(&unit) {
            one.lives_on = lives_on;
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
        let who = if self.mark.is_some() || self.is_handled || self.by_family {
            let chain = self.line(tid).chain.clone();
            self.forked.extend(self.open_in(&chain));
            chain.first().copied()
        } else {
            None
        };
        self.forks.entry(who.unwrap_or_else(|| mem::group(tid))).or_default().push(mem::now());
        // The new process can get the number of one that is known here and has ended.
        self.lines.clear();
    }

    /// A process sets a handler for this signal after which the kernel does not make an interrupted call again. Says whether
    /// its program had none for it.
    pub fn handles(&mut self, tid: i32, signal: u64) -> bool {
        let who = mem::group(tid);
        let Some((began, stack)) = mem::program(who).map(|now| self.with_last(who, now)) else { return false };
        let (mut signals, mut before) = (signal::only(signal), 0);
        self.images.entry(stack).or_default().signals |= signals;
        if let Some(had) = self.handlers.get(&who).filter(|had| had.began == began) {
            if had.stack != stack {
                before = had.before | had.signals;
            } else if had.signals & signals == signals {
                return false;
            } else {
                (signals, before) = (had.signals | signals, had.before);
            }
        }
        self.handlers.insert(who, Handles { began, stack, signals, before });
        if !self.is_handled && mem::has_terminal(self.first) {
            self.comes(signal::OF_A_TERMINAL);
        }
        self.is_handled = true;
        // Each line of it and of those below it says so from now on.
        self.lines.clear();
        let line = self.line(tid).clone();
        self.callers.insert((who, began), Caller { line, ..Caller::default() });
        true
    }

    /// These signals can come to any process of the work from now on.
    pub fn comes(&mut self, signals: Signals) {
        self.came |= signal::with_what_follows(signals);
    }

    /// A process has a timer that sends it one of these signals.
    pub fn times(&mut self, tid: i32, signals: Signals) {
        *self.timers.entry(mem::group(tid)).or_default() |= signals;
    }

    /// Whether a process has a timer that can end a wait.
    pub fn has_timer(&self, tid: i32) -> bool {
        self.timers.contains_key(&mem::group(tid))
    }

    /// A process sets a handler after which the kernel makes an interrupted call again.
    pub fn restarts(&mut self, tid: i32) {
        if let Some(who) = self.line(tid).chain.first().copied() {
            self.restarting.insert(who);
        }
    }

    /// A thread makes a call. Says whether a signal can end it for good.
    pub fn calls(&mut self, tid: i32) -> bool {
        if !self.is_handled {
            return false;
        }
        self.turn += 1;
        let last = self.turns.insert(tid, self.turn).unwrap_or(0);
        let callers = &mut self.callers;
        self.leave.retain(|(turn, who)| {
            let stays = *turn > last;
            if !stays {
                callers.remove(who);
            }
            stays
        });
        let line = self.line(tid).clone();
        let Some(who) = line.chain.first().copied() else { return false };
        // It loses calls that the kernel makes again, or with a thread that ends.
        if self.restarting.contains(&who) || tid != who {
            for up in &line.chain[1..] {
                self.asks_whether_it_rests(*up, last);
            }
        }
        let (root, is_endable) = ((who, line.began), line.ends != 0);
        if is_endable {
            let children = if line.ends & signal::CHILD == 0 { None } else { self.children(root) };
            self.callers.insert(root, Caller { line, children, ..Caller::default() });
        } else {
            // It is another program now, and every call is known that it made before.
            self.callers.remove(&root);
        }
        is_endable
    }

    /// A process below this one makes a call, in a thread that had its last turn then. A shell that waits for its
    /// command has a handler, and a Go program below it loses calls all the time that the kernel makes again. So it
    /// has to be known that the shell did nothing meanwhile.
    fn asks_whether_it_rests(&mut self, up: i32, last: u64) {
        let turn = self.turn;
        let Some(one) = self.callers.range_mut((up, 0)..=(up, u64::MAX)).next_back().map(|(_, one)| one) else {
            return;
        };
        one.asked += 1;
        // One that is always at work is asked for ever less often, and so is one that surely rests: it can wake
        // without a call, as it does when the program has started that it waits for, and then what is known of it is
        // too old.
        let is_due = one.asked <= 8 || one.asked.is_power_of_two();
        if is_due && one.line.ends & signal::CHILD != 0 {
            let made = self.forks.get(&up).map_or(0, Vec::len);
            if let Some(had) = one.children.as_ref().filter(|had| !had.are_done(made))
                && let Some(now) = had.waited_for(up, made)
            {
                one.children = Some(now);
            }
        }
        match &one.rests {
            Some((since, _)) if last < *since || (one.is_sure && !is_due) => return,
            Some((_, rest)) if rest.goes_on() => {
                one.is_sure = true;
                return;
            }
            Some(_) if one.is_sure => one.asked = 0,
            _ => {}
        }
        one.is_sure = false;
        one.rests = if is_due { mem::Rest::of(up).map(|rest| (turn, rest)) } else { None };
        if one.rests.is_some() {
            // It speaks for each process that it made and that was not seen yet, and those speak for themselves from
            // now on.
            if self.has_unseen(up) {
                self.find_callers();
            }
            self.let_go(self.turn, |line| line.chain[1..].contains(&up));
        }
    }

    /// The children of a process that makes a call, so that it can make no other one meanwhile.
    fn children(&self, (who, began): Root) -> Option<Children> {
        let made = self.forks.get(&who).map_or(0, Vec::len);
        let had = self.callers.get(&(who, began)).and_then(|one| one.children.as_ref());
        if made == 0 || had.is_some_and(|had| had.made == made && had.alive.is_empty()) {
            return Some(Children { made, alive: Vec::new(), waits: false });
        }
        mem::children(who).map(|alive| Children { made, alive, waits: false })
    }

    /// Whether a signal can have come to this process since its last call that it has a handler for which ends a call.
    fn can_have_got(&self, who: i32, one: &Caller) -> bool {
        let came = self.came | self.timers.get(&who).copied().unwrap_or(0);
        if one.line.ends & came != 0 {
            return true;
        }
        let made = self.forks.get(&who).map_or(0, Vec::len);
        if one.line.ends & signal::CHILD == 0 || made == 0 {
            return false;
        }
        if self.reapers.contains(&who) {
            return true;
        }
        let Some(had) = &one.children else { return true };
        let is_quiet = |(ended, _)| ended <= usize::from(had.waits);
        !had.are_done(made) && !had.since(who, made).is_some_and(is_quiet)
    }

    /// Those of the callers in these lines that have ended are let go once it is known of each call from before this turn
    /// whether it was lost.
    fn let_go(&mut self, turn: u64, is_one: impl Fn(&Line) -> bool) {
        let is_told = |who: &Root| self.leave.iter().any(|(_, one)| one == who);
        let ended = self
            .callers
            .iter()
            .filter(|(who, one)| is_one(&one.line) && !is_told(who) && !mem::lives(who.0, who.1))
            .map(|(who, _)| *who);
        let ended: Vec<Root> = ended.collect();
        if ended.iter().any(|(who, _)| self.has_unseen(*who)) {
            self.find_callers();
        }
        self.leave.extend(ended.into_iter().map(|who| (turn, who)));
    }

    /// Whether this process can have made one that never made a call.
    fn has_unseen(&self, who: i32) -> bool {
        let forks = self.forks.get(&who).map_or(0, Vec::len);
        self.reapers.contains(&who) || forks > self.made.get(&who).copied().unwrap_or(0)
    }

    /// Finds the processes in which a signal can end a call for good and that made none yet. Such a one has its
    /// handlers from the process that made it.
    fn find_callers(&mut self) {
        let all = mem::below(self.first).into_iter().chain([self.first]).chain(mem::orphans());
        for pid in all {
            let line = self.line(pid).clone();
            if line.ends != 0 {
                self.callers.entry((pid, line.began)).or_insert_with(|| Caller { line, ..Caller::default() });
            }
        }
    }

    /// For which signals the process at the begin of this chain has a handler after which the kernel does not make an
    /// interrupted call again. With each process comes which program it is now. A new program has none, and a fork has
    /// all that the process had which made it.
    fn ends(&self, chain: &[(i32, Option<(u64, u64)>)]) -> Signals {
        let mut child: Option<Option<u64>> = None;
        for (who, now) in chain {
            // It may only have taken in the child, and then who made that has ended.
            if child.is_some() && self.reapers.contains(who) {
                break;
            }
            let set = self.handlers.get(who).filter(|set| now.is_none_or(|(began, _)| began == set.began));
            // A child from before the process became this program has what the process had before.
            let is_older = |asked: u64| child.is_some_and(|child| child.is_none_or(|began| began <= asked));
            let program = self.programs.get(who).filter(|one| one.has_started(*now));
            let is_its_own = set.is_some_and(|set| now.is_none_or(|(_, stack)| stack == set.stack));
            if let Some(set) = set
                && (is_its_own || program.is_none_or(|one| is_older(one.asked)))
            {
                // A child has those of the program that made it, and that can be one from before.
                return if child.is_none() && is_its_own { set.signals } else { set.signals | set.before };
            }
            if program.map_or(*who == self.first, |one| !is_older(one.asked)) {
                return 0;
            }
            child = Some(now.map(|(began, _)| began));
        }
        // Nothing tells of an orphan who made it. But it started no program since then, or it would have been found above. So
        // it has what any process of its program can have.
        match chain.first() {
            Some((_, Some((_, stack)))) if *stack != 0 => self.images.get(stack).map_or(0, |one| one.signals),
            _ => signal::ALL,
        }
    }

    /// Whose use a call can have been that a signal ended for good and that nobody saw.
    pub fn losers(&mut self) -> Vec<usize> {
        let mut callers = std::mem::take(&mut self.callers);
        let (mut found, mut roots) = (Vec::new(), HashSet::new());
        for ((who, _), one) in &mut callers {
            let rests = one.is_sure && one.rests.as_ref().is_some_and(|(_, rest)| rest.goes_on());
            if !rests && self.can_have_got(*who, one) {
                (one.asked, one.rests, one.is_sure) = (0, None, false);
                found.push(self.find_target(&one.line, *who));
                roots.insert(*who);
            }
        }
        self.callers = callers;
        // The call that brought this news can have been made before one of them ended.
        self.let_go(self.turn + 1, |line| line.chain.first().is_some_and(|who| roots.contains(who)));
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
        let (began, stack) = self.with_last(who, mem::program(who)?);
        // It goes out of `callers` with its next call, and with it goes what it says for the processes that it made.
        if self.callers.contains_key(&(who, began)) && self.has_unseen(who) {
            self.find_callers();
        }
        let is_one = self.programs.get(&who).is_some_and(|one| one.has_started(Some((began, stack))));
        let own = (who, began);
        let above =
            line.root.map(|root| if root == own { line.above.clone() } else { [&[root], &line.above[..]].concat() });
        self.programs.insert(who, Program { began, stack, is_one, asked: mem::now(), above: above.clone() });
        // Only the process itself and what is below it are of another family now, or have other handlers.
        self.lines.retain(|_, line| !line.chain.contains(&who));
        if !self.by_family {
            return None;
        }
        let has_unit = line.chain.iter().any(|who| self.open.get(who).is_some_and(|open| !open.is_empty()));
        let is_new = line.root.is_some_and(|root| root != own) && !has_unit;
        above.filter(|_| is_new).map(|above| self.family(own, above))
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
        if self.lines.get(&tid).is_none_or(|line| line.is_open) {
            let line = self.new_line(tid);
            for (at, who) in line.chain.iter().enumerate() {
                if self.known.insert(*who)
                    && let Some(by) = line.chain.get(at + 1)
                {
                    *self.made.entry(*by).or_default() += 1;
                }
            }
            if let Some(who) = line.chain.first().filter(|_| line.stack != 0) {
                self.stacks.insert(*who, (line.began, line.stack));
                if let Some(root) = line.root.filter(|root| *root == (*who, line.began)) {
                    let of = &mut self.images.entry(line.stack).or_default().of;
                    if of.len() < 2 && of.iter().all(|(one, _)| *one != root) {
                        of.push((root, line.above.clone()));
                    }
                }
            }
            self.lines.insert(tid, line);
        }
        &self.lines[&tid]
    }

    /// When a process began and where its stack begins, with the last such place that was seen of it where the kernel does not
    /// say it now: it has ended, or nobody may read of it.
    fn with_last(&self, who: i32, (began, stack): (u64, u64)) -> (u64, u64) {
        match self.stacks.get(&who) {
            Some((then, last)) if stack == 0 && *then == began => (began, *last),
            _ => (began, stack),
        }
    }

    fn new_line(&self, tid: i32) -> Line {
        // One look for all of it. A second one could be of another program.
        let mut all = mem::parents(tid);
        for (who, now) in &mut all {
            *now = now.map(|now| self.with_last(*who, now));
        }
        let mut line = Line { chain: all.iter().map(|(who, _)| *who).collect(), ..Line::default() };
        (line.began, line.stack) = all.first().and_then(|(_, now)| *now).unwrap_or_default();
        if self.is_handled
            && let Some((who, now)) = all.first()
        {
            line.ends = self.ends(&all);
            // It asked for a program, and that has not started or nobody can tell.
            line.is_open = self.programs.get(who).is_some_and(|one| {
                now.is_none_or(|(began, stack)| stack == 0 || (began, stack) == (one.began, one.stack))
            });
        }
        if self.by_family && !all.is_empty() {
            // The recorder sees a call before the kernel answers, and the kernel can refuse the program. Then the
            // process still has the memory of the one that made it.
            let is_program = |(who, now): &(i32, Option<(u64, u64)>)| {
                let is_one = *who == self.first || self.programs.get(who).is_some_and(|one| one.has_started(*now));
                now.filter(|_| is_one).map(|(began, _)| (*who, began))
            };
            // Up to one that can be in the hands of another process than the one that made it.
            let end = (1..all.len()).find(|at| self.reapers.contains(&all[*at].0)).unwrap_or(all.len());
            let mut roots: Vec<Root> = all[..end].iter().filter_map(is_program).collect();
            line.is_open |= all[..end]
                .iter()
                .any(|(who, _)| self.programs.contains_key(who) && !roots.iter().any(|(one, _)| one == who));
            if let Some(above) = self.above(all[end - 1]) {
                roots.extend(above);
                let mut roots = roots.into_iter();
                line.root = roots.next();
                line.above = roots.collect();
            }
        }
        line
    }

    /// The families that this process is below, where it is no program, or that its program is below. `None` where nobody can
    /// tell.
    fn above(&self, (who, now): (i32, Option<(u64, u64)>)) -> Option<Vec<Root>> {
        if who == self.first {
            return Some(Vec::new());
        }
        if let Some(program) = self.programs.get(&who).filter(|one| one.has_started(now)) {
            return program.above.clone();
        }
        match &self.images.get(&now?.1)?.of[..] {
            [(root, above)] => Some([&[*root], &above[..]].concat()),
            _ => None,
        }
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
        let line = self.line(tid).clone();
        let target = self.find_target(&line, tid);
        if let Some(line) = self.lines.get_mut(&tid) {
            line.target = Some(target);
        }
        target
    }

    /// Whose use it is what a thread does that is here.
    fn find_target(&mut self, line: &Line, tid: i32) -> usize {
        let Line { chain, root, above, .. } = line;
        let open = self.open_in(chain);
        let used = match (&open[..], root) {
            (&[one], _) => one,
            // More than one unit is open in one tree: nothing is guessed, and it counts for each of them.
            ([_, ..], Some(_)) => self.group(&open),
            ([], Some(root)) => return self.family(*root, above.clone()),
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
    use std::time::Duration;

    /// The one step that could keep a result wrongly: that a process is left out, since it rests or has ended.
    #[test]
    fn a_process_is_left_out_only_once_each_earlier_call_of_it_is_known() {
        let is_soon = |what: &dyn Fn() -> bool| {
            (0..2000).any(|_| {
                std::thread::sleep(Duration::from_millis(5));
                what()
            })
        };
        let _alone = mem::STARTS.lock();
        // Two programs that call, below a shell that waits.
        let mut shell = std::process::Command::new("/bin/sh");
        let mut shell = shell.args(["-c", "sleep 60 & sleep 60 & wait"]).spawn().unwrap();
        let top = shell.id().cast_signed();
        let below = || mem::below(top);
        assert!(is_soon(&|| below().len() == 2 && mem::Rest::of(top).is_some()), "{:?}", below());
        let all = below();
        let (one, other) = (all[0], all[1]);
        let mut spans = Spans::new(None, false, "process".to_owned());
        spans.begins(top);
        let any = libc::SIGIO as u64; // it can come at any time
        assert!(spans.handles(top, any) && !spans.handles(top, any), "it is told once");
        [one, other].iter().for_each(|who| spans.restarts(*who));
        let sure = |spans: &Spans| spans.callers.iter().find(|((who, _), _)| *who == top).map(|(_, one)| one.is_sure);

        // The first call sees that the shell rests. What it did before can still be lost and not known.
        spans.calls(one);
        assert_eq!(sure(&spans), Some(false), "nobody knows yet what it lost before");
        spans.calls(other);
        assert_eq!(sure(&spans), Some(false), "this call can have waited since before that");
        spans.calls(one);
        assert_eq!(sure(&spans), Some(true));
        spans.losers();
        assert_eq!(sure(&spans), Some(true), "it is left out");
        // It wakes, and makes no call that anybody sees.
        let before = mem::Rest::of(top).expect("it rests");
        unsafe { libc::kill(top, libc::SIGCHLD) };
        assert!(is_soon(&|| !before.goes_on()), "it woke");
        spans.losers();
        assert_eq!(sure(&spans), Some(false), "it is named, and has to rest anew");

        // One that has ended stays until each call from before that is known.
        let has = |spans: &Spans| spans.callers.keys().any(|(who, _)| *who == one);
        assert!(has(&spans), "it has the handler of the shell that made it");
        unsafe { libc::kill(one, libc::SIGKILL) };
        assert!(is_soon(&|| mem::is_dead(one)), "it ended");
        spans.calls(top);
        spans.let_go(spans.turn, |_| true);
        spans.calls(other);
        assert!(has(&spans), "this call can have waited since before the end");
        spans.calls(other);
        assert!(!has(&spans));
        unsafe { libc::kill(other, libc::SIGKILL) };
        shell.wait().unwrap();
    }

    #[test]
    fn few_lists_hold_all_that_is_shared() {
        let mut spans = Spans::new(None, false, "process".to_owned());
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
