//! Which unit a use belongs to.
//!
//! A process that does one unit at a time looks at a path that the engine gave it, at the begin and at the end of each
//! unit. The recorder sees that look among the others, so what the process and its children used in between is that unit's.
//!
//! A mark belongs to the process that made it and to everything below that process, and never to the whole request: eight
//! test programs side by side, each with one mark of its own, are eight spans. Where a process and its parents have more
//! than one mark open together, nothing is guessed: the use is shared, and counts for each unit that had not ended.
//!
//! What is used outside the marks counts for every unit that ends later. Only where the client accepts [`crate::PLUG_IN`]
//! it is told apart by families of processes. A family is a program that was started, with all processes that it forked and
//! all that these started. The uses of a family count for the units that one of its processes marked: they have its memory,
//! or can read from it. What another process hands to a family is an argument, a variable or a pipe, and for that the client
//! answers.
//!
//! A program can also show where its start ends and the unit's own code begins, by a third look. Then each use is told to be
//! from before that or not, so that the client can answer for what a program uses only because it starts. All that ran before
//! the look counts as the start, and so does what it left in memory. But a file that some process still holds then can be read
//! at any time with no call that stops, so it counts as used later: one that is open or mapped, or on its way over a socket.

use crate::mem::{self, Held};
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

    /// The unit that this path marks, and what of it.
    fn read(&self, path: &[u8]) -> Option<(String, At)> {
        let rest = path.strip_prefix(&self.at[..])?;
        let words = [(&b"/begin/"[..], At::Begin), (b"/ready/", At::Ready), (b"/end/", At::End)];
        let (name, at) = words.into_iter().find_map(|(word, at)| Some((rest.strip_prefix(word)?, at)))?;
        Self::unit(name).map(|unit| (unit, at))
    }
}

/// What a look at a mark says.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
enum At {
    /// The unit begins.
    Begin,
    /// The unit's own code begins. Until now its program only started.
    Ready,
    /// The unit ends.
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
    /// When it asked last.
    asked: u64,
}

impl Program {
    /// Whether the kernel started a program that it asked for. `now` is when the process began and where its stack begins.
    fn has_started(&self, now: Option<(u64, u64)>) -> bool {
        now.is_some_and(|(began, stack)| self.began == began && (self.is_one || self.stack != stack))
    }
}

/// A process that started a program: its number, and when it began, since the kernel uses the numbers again.
type Root = (i32, u64);

/// How many threads are remembered at most. Nobody says when one ends.
const MANY: usize = 1000;

/// How many looks that say "ready" there were when something was used. No such look comes after [`LATE`].
type Looks = u32;
const LATE: Looks = Looks::MAX;

/// A look at a "ready" mark, whose thread waits until it is known what its unit's processes hold.
pub struct AtReady {
    unit: String,
    tid: i32,
    pub processes: Vec<i32>,
}

/// What one unit used, or what a family of processes used outside the units.
#[derive(Default)]
pub struct Target {
    /// Each thing once, in the order in which it was asked first.
    pub items: Vec<Item>,
    /// When each was used last.
    noted: HashMap<Item, Looks>,
    /// The first look at a "ready" mark by a process whose uses come here.
    ready: Option<Looks>,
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
    /// The processes that did something for this unit, beside the one that marked it.
    helpers: HashSet<i32>,
    /// The lists that together hold these uses, where they are no unit's: the name of each, and where it begins and ends.
    lists: Vec<(String, usize, usize)>,
}

impl Target {
    fn note(&mut self, item: Item, at: Looks) {
        if let Some(last) = self.noted.get_mut(&item) {
            *last = at.max(*last);
            return;
        }
        self.noted.insert(item.clone(), at);
        if let Item::Host(what) = item {
            self.hosts.insert(what);
        }
        self.items.push(item);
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
    /// The first look by which its process said that a unit's own code begins, if it said that of this unit too.
    ready: Option<Looks>,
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
    /// Whether it has a handler after which the kernel does not make an interrupted call again.
    is_endable: bool,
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
    /// Where each thread is. A line is forgotten when a mark or a program changes it for one of its processes, and when the
    /// kernel can have given its number to another thread.
    lines: HashMap<i32, Line>,
    /// The number that the kernel had given last when that was looked at.
    last_number: Option<i32>,
    units: HashMap<String, Unit>,
    /// How many looks said that a unit's own code begins, and the first one of each process, with when the process began.
    looks: Looks,
    looked: HashMap<i32, (u64, Looks)>,
    /// What the processes of the units could still read at one of these looks with no call that stops, and what a process of the
    /// work sent to another one.
    pub held: Held,
    /// The first process, once it is there.
    pub first: i32,
    /// Whether the client answers for what one family hands to another.
    by_family: bool,
    families: HashMap<Root, usize>,
    /// The processes that started a program, with when they began.
    programs: HashMap<i32, Program>,
    /// The threads whose program is about to start, with whose use its files are.
    starting: HashMap<i32, usize>,
    /// The processes that set a handler after which the kernel does not make an interrupted call again.
    endable: HashMap<i32, Program>,
    /// Whether one that has such a handler made another process. That one has the same handlers until it becomes another
    /// program, also when its parent has ended, and then nothing tells any more whose fork it was.
    has_endable_forks: bool,
    /// The processes with such a handler that made a call: when each began, and whose use the last one was. One that has ended
    /// can have lost a call after it.
    callers: HashMap<i32, (u64, usize)>,
    /// The processes that take in the orphans below them, and when each process of the work made another one.
    reapers: HashSet<i32>,
    forks: HashMap<i32, Vec<u64>>,
    /// Every process of the work that was ever seen.
    known: HashSet<i32>,
    /// Every thread that made a call.
    threads: HashSet<i32>,
    /// The spans in which a process was made.
    forked: HashSet<usize>,
    /// How many lists there were, with those that went into a longer one.
    named: usize,
    /// What the names of its lists begin with.
    name: String,
}

impl Spans {
    /// `name` tells its lists from those of every other. `by_family` says that the client answers for what one family of processes
    /// hands to another.
    pub fn new(mark: Option<&Path>, by_family: bool, name: String) -> Self {
        Self {
            mark: mark.map(Mark::new),
            targets: vec![Target::default()],
            open: HashMap::new(),
            lines: HashMap::new(),
            last_number: None,
            units: HashMap::new(),
            looks: 0,
            looked: HashMap::new(),
            held: Held::default(),
            first: 0,
            by_family,
            families: HashMap::new(),
            programs: HashMap::new(),
            starting: HashMap::new(),
            endable: HashMap::new(),
            has_endable_forks: false,
            callers: HashMap::new(),
            reapers: HashSet::new(),
            forks: HashMap::new(),
            known: HashSet::new(),
            threads: HashSet::new(),
            forked: HashSet::new(),
            named: 0,
            name,
        }
    }

    /// Takes a look at a mark. After one at a "ready" mark the caller has to ask what these processes hold, and to say that with
    /// [`Spans::hold`].
    pub fn look(&mut self, tid: i32, path: &[u8]) -> Option<AtReady> {
        let (unit, at) = self.mark.as_ref().and_then(|mark| mark.read(path))?;
        self.forget_used_numbers();
        if at == At::Ready {
            return Some(self.is_ready(tid, unit));
        }
        self.begins_or_ends(tid, unit, at == At::Begin);
        // Every call before the mark is known. A process that has ended can lose none after it, and one that lives on can work for
        // another unit now.
        for (who, (began, _)) in std::mem::take(&mut self.callers) {
            if mem::lives(who, began) {
                let target = self.target(who);
                self.callers.insert(who, (began, target));
            }
        }
        None
    }

    /// The first process of the work is there.
    pub fn begins(&mut self, first: i32) {
        self.first = first;
        self.forget_all();
    }

    /// Forgets where each thread is.
    pub fn forget_all(&mut self) {
        self.lines.clear();
    }

    /// Forgets the threads whose number another one can have now, or gets with the next thread that is made. The kernel counts
    /// up. So that is one with a higher number than the last that it gave, which it made before it began again, or any once it
    /// did begin again.
    ///
    /// All the numbers have to be given once between two of these looks for one to be missed. There is one before each thread
    /// and each process that the work makes, and at each mark.
    pub fn forget_used_numbers(&mut self) {
        self.forget_numbers(mem::last_number());
    }

    fn forget_numbers(&mut self, last: Option<i32>) {
        match (self.last_number, last) {
            (Some(before), Some(last)) if before <= last && self.lines.len() <= MANY => {
                self.lines.retain(|tid, _| *tid <= last);
            }
            _ => self.lines.clear(),
        }
        self.last_number = last;
    }

    /// Forgets what is known of the threads of these processes and of all below them. Whose use it is what a thread does comes
    /// from the marks of its own process and of those above it, and from no other.
    fn forget_below(&mut self, processes: &[i32]) {
        self.lines.retain(|_, line| !line.chain.iter().any(|who| processes.contains(who)));
    }

    /// A process that has ended marks no end. What was used for its unit, also by a process that it left running, can have
    /// reached any other unit, so it counts for each that ends later.
    fn close_unended(&mut self) {
        let ended: Vec<i32> = self
            .open
            .iter()
            .filter(|(who, open)| !open.is_empty() && mem::has_ended(**who))
            .map(|(who, _)| *who)
            .collect();
        let targets: Vec<usize> = ended.iter().filter_map(|who| self.open.remove(who)).flatten().collect();
        for target in targets {
            self.count_for_all(target, None, SHARED);
        }
        self.forget_below(&ended);
    }

    /// All that one unit used counts for others too, with what was not seen of it.
    fn count_for_all(&mut self, target: usize, ready: Option<Looks>, shared: usize) {
        self.hand_on(target, ready, shared);
        for (gap, times) in self.targets[target].gaps.clone() {
            *self.targets[shared].gaps.entry(gap).or_default() += times;
        }
    }

    fn begins_or_ends(&mut self, tid: i32, unit: String, begins: bool) {
        let old = self.units.get(&unit).map(|one| (one.target, one.ready)).filter(|_| begins);
        if let Some(target) = self.units.get(&unit).map(|one| one.target) {
            // Another process than this one can have marked its begin.
            let had: Vec<i32> =
                self.open.iter().filter(|(_, open)| open.contains(&target)).map(|(who, _)| *who).collect();
            self.open.values_mut().for_each(|open| open.retain(|one| *one != target));
            self.forget_below(&had);
        }
        if begins {
            let line = self.line(tid).clone();
            let by = *line.chain.first().unwrap_or(&tid);
            let target = self.targets.len();
            self.targets.push(Target { root: line.root, above: line.above, is_unit: true, ..Target::default() });
            // The same unit once more: this time can go on from what the first time left in the memory of the process.
            if let Some((old, ready)) = old {
                self.hand_on(old, ready, target);
                self.targets[target].gaps = self.targets[old].gaps.clone();
            }
            self.open.entry(by).or_default().push(target);
            self.forget_below(&[by]);
            let one = Unit { target, ended: false, is_split: false, by, at: mem::now(), lives_on: None, ready: None };
            self.units.insert(unit, one);
            return;
        }
        self.close_unended();
        let who = self.line(tid).chain.first().copied();
        let Some(one) = self.units.get_mut(&unit).filter(|one| !one.ended) else { return };
        one.ended = true;
        one.is_split = who != Some(one.by);
        let (target, by, at, ready) = (one.target, one.by, one.at, one.ready);
        // The unit can still be at work in a process that it started, and then its record stops in the middle.
        if self.forked.contains(&target) {
            let lives_on = mem::started_below(by, self.first, at, &|parent, began| self.is_adopted(parent, began));
            if let Some(one) = self.units.get_mut(&unit) {
                one.lives_on = lives_on;
            }
        }
        // A process that did something for this unit and lives on can hand that to a later one, over a pipe or from its
        // memory. So all that this unit used counts for the later ones as well.
        if self.targets[target].helpers.iter().any(|pid| !mem::has_ended(*pid)) {
            let shared = match self.targets[target].root {
                Some(root) => self.family(root, self.targets[target].above.clone()),
                None => SHARED,
            };
            self.count_for_all(target, ready, shared);
        }
    }

    /// A look says that the own code of a unit begins. The first one of a process counts, for each of its units: from then on
    /// the code of a unit has run in it, and a process that it starts can have anything from it.
    fn is_ready(&mut self, tid: i32, unit: String) -> AtReady {
        self.looks += 1;
        let chain = self.line(tid).chain.clone();
        let target = self.target(tid);
        let by = self.units.get(&unit).filter(|one| !one.ended && chain.contains(&one.by)).map(|one| one.by);
        let first = chain.iter().find_map(|who| {
            let (began, first) = self.looked.get(who)?;
            mem::process(*who).is_some_and(|(_, now)| now == *began).then_some(*first)
        });
        let first = first.unwrap_or(self.looks);
        self.targets[target].ready.get_or_insert(first);
        if let Some(who) = chain.first()
            && let Some((_, began)) = mem::process(*who)
        {
            self.looked.insert(*who, (began, first));
        }
        if let Some(one) = self.units.get_mut(&unit).filter(|_| by.is_some()) {
            one.ready.get_or_insert(first);
        }
        AtReady { processes: self.around(&chain, by), unit, tid }
    }

    /// The processes that can hold something for a unit: the one that began it, and all below that one. Where the client does not
    /// answer for what the others hand to it, they are all processes of the work. An orphan can be anybody's.
    fn around(&self, chain: &[i32], by: Option<i32>) -> Vec<i32> {
        let top = if self.by_family { by.or(chain.first().copied()) } else { chain.last().copied() };
        let end = chain.iter().position(|who| Some(*who) == top).map_or(chain.len(), |at| at + 1);
        // To look at every process of the machine takes long, and mostly there are only those of the chain.
        let forks: usize = self.forks.values().map(Vec::len).sum();
        if forks + 1 == chain.len() {
            return chain[..end].to_vec();
        }
        let top = top.unwrap_or(self.first);
        let all = mem::below_or_orphan(top, self.first, &|parent, began| self.is_adopted(parent, began));
        all.into_iter().map(|(pid, _)| pid).chain([top]).collect()
    }

    /// Whether a process that began at this time was only taken in by its parent, as far as that can be told.
    fn is_adopted(&self, parent: i32, began: u64) -> bool {
        let made = self.forks.get(&parent).map_or(&[][..], Vec::as_slice);
        self.reapers.contains(&parent) && !made.iter().any(|at| (*at..at + 20).contains(&began))
    }

    /// What the processes held at a look at a "ready" mark. Where that could not be told, nothing that came before it counts as
    /// used only at the start.
    pub fn hold(&mut self, look: &AtReady, held: Option<Held>) {
        if let Some(held) = held {
            return self.held.extend(held);
        }
        let target = self.target(look.tid);
        self.targets[target].ready = Some(0);
        if let Some(one) = self.units.get_mut(&look.unit) {
            one.ready = one.ready.map(|_| 0);
        }
        let who = self.line(look.tid).chain.first().copied();
        if let Some((_, first)) = who.and_then(|who| self.looked.get_mut(&who)) {
            *first = 0;
        }
    }

    /// All that one target holds counts for another one too. What the first unit used after its start stays a late use there,
    /// however late the other one looks.
    fn hand_on(&mut self, from: usize, ready: Option<Looks>, to: usize) {
        let start = self.start(from, ready);
        let of = &self.targets[from];
        let items: Vec<(Item, Looks)> = of.items.iter().map(|item| (item.clone(), of.noted[item])).collect();
        for (item, at) in items {
            self.targets[to].note(item, if at < start { at } else { LATE });
        }
    }

    /// What was used in this target at a lower number than this was used before the own code of a unit began, whose program
    /// said that there. It is 0 where the program never did.
    fn start(&self, target: usize, ready: Option<Looks>) -> Looks {
        let of_unit = ready.unwrap_or(0);
        self.targets[target].ready.map_or(of_unit, |first| first.min(of_unit))
    }

    /// The uses of a target, each with whether the own code of the unit began after it, as its program said that. `None` where
    /// it never said it.
    pub fn uses(&self, target: usize, unit: &str) -> Option<Vec<(&Item, bool)>> {
        let ready = self.units.get(unit)?.ready?;
        let start = self.start(target, Some(ready));
        Some(self.targets[target].noted.iter().map(|(item, at)| (item, *at < start)).collect())
    }

    /// Notes a use.
    pub fn note(&mut self, target: usize, item: Item) {
        self.targets[target].note(item, self.looks);
    }

    /// Notes something that holds for all that a program does, whether it asks or not, so also after its start.
    pub fn note_for_good(&mut self, target: usize, item: Item) {
        self.targets[target].note(item, LATE);
    }

    /// Whether this use is noted already. It is made once more now.
    pub fn has(&mut self, target: usize, item: &Item) -> bool {
        self.targets[target].noted.get_mut(item).map(|last| *last = self.looks.max(*last)).is_some()
    }

    /// A process is about to be made.
    pub fn fork(&mut self, tid: i32) {
        self.forget_used_numbers();
        self.has_endable_forks |= self.can_lose() && self.line(tid).is_endable;
        if self.mark.is_none() {
            return;
        }
        let chain = self.line(tid).chain.clone();
        let open = chain.iter().filter_map(|who| self.open.get(who)).flatten();
        self.forked.extend(open);
        if let Some(who) = chain.first() {
            self.forks.entry(*who).or_default().push(mem::now());
        }
    }

    /// A process set a handler after which the kernel does not make an interrupted call again.
    pub fn can_be_ended(&mut self, tid: i32) {
        let who = mem::group(tid);
        if let Some((began, stack)) = mem::program(who) {
            self.endable.insert(who, Program { began, stack, is_one: true, asked: 0 });
            self.lines.retain(|_, line| !line.chain.contains(&who));
            self.calls(tid);
        }
    }

    /// Whether a signal can end a call here for good.
    pub fn can_lose(&self) -> bool {
        !self.endable.is_empty() || self.has_endable_forks
    }

    /// A thread makes a call.
    pub fn calls(&mut self, tid: i32) {
        if self.threads.insert(tid) && self.first != 0 {
            mem::claim(tid, self.first);
        }
        if !self.can_lose() {
            return;
        }
        let line = self.line(tid);
        let is_endable = line.is_endable;
        let Some(who) = line.chain.first().copied() else { return };
        if !is_endable {
            // It is another program now, and what it was before can lose nothing any more.
            self.callers.remove(&who);
            return;
        }
        let target = self.target(tid);
        if self.callers.get(&who).is_none_or(|(_, had)| *had != target)
            && let Some((_, began)) = mem::process(who)
        {
            self.callers.insert(who, (began, target));
        }
    }

    /// Whether a signal can end a call for good in the process at the begin of this chain. `first` says which program that is now. A
    /// new program has no handler, and a fork has all those that the process had which made it.
    fn is_endable(&self, chain: &[i32], first: Option<(u64, u64)>) -> bool {
        if !self.can_lose() {
            return false;
        }
        let mut child = None;
        for who in chain {
            // It may only have taken in the child, and then who made that has ended.
            if child.is_some() && self.reapers.contains(who) {
                return self.has_endable_forks;
            }
            let set = self.endable.get(who);
            let now = if child.is_none() { first } else { mem::program(*who) };
            if set.is_some_and(|one| now == Some((one.began, one.stack))) {
                return true;
            }
            // A child from before the process became this program has what the process had before.
            let is_older =
                |asked: u64| child.and_then(mem::process).is_some_and(|(_, began): (i32, u64)| began <= asked);
            match self.programs.get(who).filter(|one| one.has_started(now)) {
                Some(one) if !is_older(one.asked) => return false,
                Some(_) if set.is_some() => return true,
                Some(_) => {}
                None if *who == self.first => return false,
                None => {}
            }
            child = Some(*who);
        }
        self.has_endable_forks
    }

    /// Whose use it is what the processes do in which a signal can end a call for good. Those that have ended are named once.
    pub fn where_a_signal_ends_calls(&mut self) -> Vec<usize> {
        let mut found = Vec::new();
        self.callers.retain(|who, (began, target)| {
            let lives = mem::lives(*who, *began);
            if !lives {
                found.push(*target);
            }
            lives
        });
        self.endable.retain(|who, one| mem::lives(*who, one.began));
        let all = mem::below_or_orphan(self.first, self.first, &|_, _| false);
        for pid in all.into_iter().map(|(pid, _)| pid).chain([self.first]) {
            if mem::process(pid).is_some() && self.line(pid).is_endable {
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
        let is_one = self.programs.get(&who).is_some_and(|one| one.has_started(Some((began, stack))));
        self.programs.insert(who, Program { began, stack, is_one, asked: mem::now() });
        // Only the process itself and what is below it are of another family now, or have other handlers.
        self.lines.retain(|_, line| !line.chain.contains(&who));
        if !self.by_family {
            return None;
        }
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
        if self.lines.get(&tid).is_none_or(|line| line.is_open) {
            // All that is known of a thread is known of its process.
            let process = mem::group(tid);
            let line = match self.lines.get(&process).filter(|line| !line.is_open) {
                Some(line) => line.clone(),
                None => self.new_line(process),
            };
            self.known.extend(&line.chain);
            self.lines.insert(tid, line);
        }
        &self.lines[&tid]
    }

    fn new_line(&self, tid: i32) -> Line {
        let chain = mem::parents(tid);
        // Both from one look: where it becomes another program in between, a second look can say of the new program what was so
        // for the old one.
        let now = chain.first().and_then(|who| mem::program(*who));
        let is_endable = self.is_endable(&chain, now);
        // It asked for a program, and that has not started or nobody can tell. So the next call has to look again.
        let is_open = chain.first().and_then(|who| self.programs.get(who)).is_some_and(|one| {
            self.can_lose() && now.is_none_or(|(began, stack)| stack == 0 || (began, stack) == (one.began, one.stack))
        });
        let mut line = Line { is_endable, is_open, chain, ..Line::default() };
        // An orphan has lost its parents, and with them whose memory it has or who reads from it.
        if self.by_family && line.chain.last() == Some(&self.first) {
            // The recorder sees a call before the kernel answers, and the kernel can refuse the program. Then the process
            // still has the memory of the one that made it.
            let is_program = |who: &i32| {
                let now = mem::program(*who)?;
                let is_one = *who == self.first || self.programs.get(who).is_some_and(|one| one.has_started(Some(now)));
                is_one.then_some((*who, now.0))
            };
            let mut roots = line.chain.iter().filter_map(is_program);
            line.root = roots.next();
            line.above = roots.collect();
            let of_root = line.root.into_iter().chain(line.above.iter().copied());
            let started: Vec<i32> = of_root.map(|(who, _)| who).collect();
            line.is_open |= line.chain.iter().any(|who| self.programs.contains_key(who) && !started.contains(who));
        }
        line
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
        let mut open = chain.iter().filter_map(|who| self.open.get(who)).flatten();
        match (open.next(), open.next()) {
            (Some(one), None) => {
                let (one, who) = (*one, chain.first().copied());
                if !self.open.contains_key(&who.unwrap_or(tid)) {
                    self.targets[one].helpers.extend(who);
                }
                return one;
            }
            // More than one unit is open in one tree: nothing is guessed, and it counts for each of them.
            (Some(_), _) => return SHARED,
            (None, _) => {}
        }
        let Some(root) = root else { return SHARED };
        self.family(root, above)
    }

    /// Where the uses of a family outside the units are.
    fn family(&mut self, root: Root, above: Vec<Root>) -> usize {
        *self.families.entry(root).or_insert_with(|| {
            self.targets.push(Target { root: Some(root), above, ..Target::default() });
            self.targets.len() - 1
        })
    }

    /// Whether what a family used outside the units counts for this target.
    fn reaches(&self, family: usize, target: usize) -> bool {
        let of = &self.targets[family];
        match self.targets[target].root {
            Some(root) => of.root == Some(root) || of.above.contains(&root),
            None => true,
        }
    }

    /// Whether a target may take what another made as its own, because all that the other used counts for it too.
    pub fn is_own(&self, by: usize, target: usize) -> bool {
        let is_told = target != SHARED && self.targets[target].root.is_some();
        by == target || by == SHARED || (is_told && !self.targets[by].is_unit && self.reaches(by, target))
    }

    /// What was used outside the units and counts for this one: [`SHARED`], and the families that reach it. Then whether
    /// there is more, for which the client answers.
    pub fn shared_with(&self, target: usize) -> (Vec<usize>, bool) {
        let families =
            (1..self.targets.len()).filter(|one| !self.targets[*one].is_unit && !self.targets[*one].is_empty());
        let (mut counts, more): (Vec<usize>, Vec<usize>) = families.partition(|one| self.reaches(*one, target));
        counts.insert(0, SHARED);
        (counts, !more.is_empty())
    }

    /// Whether something that was used outside the units is in a list already, and so in records.
    pub fn is_given(&self, target: usize) -> bool {
        !self.targets[target].lists.is_empty()
    }

    /// Whether this is what a family of processes did outside the units.
    pub fn is_family(&self, target: usize) -> bool {
        target != SHARED && !self.targets[target].is_unit
    }

    /// Whether some process marked the begin of this unit.
    pub fn is_marked(&self, unit: &str) -> bool {
        self.units.contains_key(unit)
    }

    /// What families of processes used outside the units.
    pub fn beside(&self) -> Vec<Item> {
        let families = self.targets[1..].iter().filter(|one| !one.is_unit);
        let mut seen = HashSet::new();
        families.flat_map(|one| &one.items).filter(|item| seen.insert(*item)).cloned().collect()
    }

    /// Notes what was not seen.
    pub fn gap(&mut self, target: usize, kind: &'static str, at: &[u8], what: String) {
        self.gaps(target, kind, at, what, 1);
    }

    /// The same, for something that was not seen so many times.
    pub fn gaps(&mut self, target: usize, kind: &'static str, at: &[u8], what: String, times: u64) {
        *self.targets[target].gaps.entry(Gap { kind, at: at.to_vec(), what }).or_default() += times;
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
        let mut spans = Spans::new(None, false, "process".to_owned());
        let mut given: HashMap<String, Vec<Item>> = HashMap::new();
        let mut handed = 0;
        for place in 0..1000 {
            spans.note(SHARED, Item::Path(place, FILE));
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
    fn a_number_that_the_kernel_can_give_again_is_forgotten() {
        let mut spans = Spans::new(None, false, "process".to_owned());
        let mut left = |known: &[i32], last| {
            spans.lines.extend(known.iter().map(|tid| (*tid, Line::default())));
            spans.forget_numbers(last);
            let mut left: Vec<i32> = spans.lines.keys().copied().collect();
            left.sort_unstable();
            left
        };
        assert_eq!(left(&[10], Some(40)), [], "nothing is known of what it gave before the first look");
        assert_eq!(left(&[10, 40, 41, 90], Some(40)), [10, 40], "41 is the next one");
        assert_eq!(left(&[45], Some(50)), [10, 40, 45], "it only went on");
        assert_eq!(left(&[], Some(20)), [], "it began again, so 10 can be another one's");
        assert_eq!(left(&[10], Some(30)), [10]);
        assert_eq!(left(&[], None), [], "it does not say it");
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
