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

use crate::ends::{Ends, Now};
use crate::fast::{Map, Set};
use crate::name::Place;
use crate::netlink::{self, Asked, Netlink};
use crate::races::{Beside, Change};
use crate::{Got, mem};
use std::borrow::Cow;
use std::cell::Cell;
use std::collections::hash_map::Entry;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::path::Path;
use std::sync::Arc;
use std::sync::atomic::{AtomicU64, AtomicUsize, Ordering::Relaxed};

/// Why no answer holds once the work changed its world ([`Spans::breaks`]).
const ELSEWHERE: &str =
    "the work changed its network, its mounts, its root or the machine's name, and the recorder asks from outside";

/// How many units began or ended in this program.
static TURNS: AtomicU64 = AtomicU64::new(0);

thread_local! {
    /// How many that were when this thread began to wait for the call that it serves now. Nothing where it serves none.
    static WAITED: Cell<Option<u64>> = const { Cell::new(None) };
}

/// This thread waits for a call that the kernel holds, until [`answers`].
pub fn waits() {
    WAITED.set(Some(TURNS.load(Relaxed)));
}

/// The kernel makes that call now.
pub fn answers() {
    WAITED.set(None);
}

/// What belongs to no unit, and counts for each.
pub const SHARED: usize = 0;
/// Where a call goes that the kernel never made: its thread ended while it waited for the recorder. It is in no record. That
/// is right only for what is noted before the answer, since after it the call was made.
pub const GONE: usize = 1;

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
    Host(Cow<'static, str>),
    /// A variable that the work was given.
    Variable(String),
    /// The work read this text about one of its processes, which can say where a place beside the root is. Which ones it names is asked
    /// once the places are known.
    Read(Vec<u8>),
    /// A program was started with this variable, as `NAME=value`, and the client did not give the work the same one.
    Handed(Vec<u8>),
    /// Where the root is, which this program learned, by the real path of its file ([`crate::Seen::knows_root`]). A client can know
    /// what some programs do with that. So no use says that the work knows the root without the program that knows it.
    Root(String),
    /// The same, for a program that was started with the root in the variable of this name, or that started another one so.
    RootIn(String, String),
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

/// A set of programs, by its number in [`Users`].
pub type By = usize;

/// Nobody can tell which program it was.
pub const UNKNOWN: By = 0;

/// The programs of the work, each by the real path of its file, and every set of them that used one thing.
struct Users {
    programs: HashMap<Vec<u8>, By>,
    /// The programs in each set. A program alone is a set, and has its number.
    sets: Vec<Vec<By>>,
    both: HashMap<(By, By), By>,
}

impl Default for Users {
    fn default() -> Self {
        Self { programs: HashMap::new(), sets: vec![vec![UNKNOWN]], both: HashMap::new() }
    }
}

impl Users {
    fn program(&mut self, path: Vec<u8>) -> By {
        *self.programs.entry(path).or_insert_with(|| {
            self.sets.push(vec![self.sets.len()]);
            self.sets.len() - 1
        })
    }

    /// All that are in one of these two sets.
    fn both(&mut self, one: By, other: By) -> By {
        if one == other {
            return one;
        }
        *self.both.entry((one, other)).or_insert_with(|| {
            let mut all = [&self.sets[one][..], &self.sets[other]].concat();
            all.sort_unstable();
            all.dedup();
            self.sets.iter().position(|had| *had == all).unwrap_or_else(|| {
                self.sets.push(all);
                self.sets.len() - 1
            })
        })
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
    /// The families above it. `None` where nobody can tell.
    above: Option<Vec<Root>>,
}

impl Program {
    /// Whether the kernel started a program that it asked for. `now` is when the process began and where its stack
    /// begins.
    fn has_started(&self, now: Option<(u64, u64)>) -> bool {
        now.is_some_and(|(began, stack)| self.began == began && (self.is_one || self.stack != stack))
    }

    /// Whether the kernel has not started the last one that it asked for, or has refused it, or nobody can tell.
    fn is_asked_for(&self, now: Option<(u64, u64)>) -> bool {
        now.is_none_or(|(began, stack)| stack == 0 || (began, stack) == (self.began, self.stack))
    }
}

thread_local! {
    /// The thread whose call this thread of the recorder reads, and whether somebody saw during that call who it is. It waits in
    /// its call until the recorder lets it go, so it is nobody else before that, and one look holds for the whole call.
    static STOPPED: Cell<Option<(i32, bool)>> = const { Cell::new(None) };
}

/// Says that this thread of the recorder reads a call of that one from now on, or none any more.
pub fn stops(tid: Option<i32>) {
    STOPPED.set(tid.map(|tid| (tid, false)));
}

/// Files by their device and inode.
pub type Files = HashSet<(u64, u64)>;

/// A process that started a program: its number, and when it began, since the kernel uses the numbers again.
type Root = (i32, u64);

/// What one unit used, or several that were open together, or what a family of processes used outside the units.
pub struct Target {
    /// Each thing once, in the order in which it was asked first.
    pub items: Vec<Item>,
    /// When each of them was used first, by the count of the begins and ends of units.
    pub used_at: Vec<usize>,
    /// The same, each with the programs that used it. Where the own code of a unit has begun, `before` has those of the time
    /// before that, and a thing that is used again is in both.
    noted: Map<Item, By>,
    before: Map<Item, By>,
    /// What the span did itself at a path is no question. So here is where another program than the one that did it used
    /// that. `None` once the record of the unit is made.
    crossed: Option<HashMap<Vec<u8>, By>>,
    /// Every path of its own doing at which it looked, whichever program that was.
    own_looks: Set<Vec<u8>>,
    /// The directories that it made and listed itself, where all that was in them was its own.
    pub own_listed: BTreeSet<Vec<u8>>,
    /// Each look at a place of its own doing, with when it looked there first.
    pub own_places: HashMap<(Arc<Place>, u8), usize>,
    /// Those of them that the work had taken away by then, or that were below such a place.
    pub away: BTreeSet<Vec<u8>>,
    /// Which unit it is, and from when to when it ran, by the count of the begins and ends of units.
    name: String,
    began: usize,
    ended: Option<usize>,
    /// The directories which its processes held when a call went from there, each by its name and with its device and its inode. Nothing
    /// where nobody asks for it again.
    pub held: HashMap<Vec<u8>, Option<(u64, u64)>>,
    /// The facts of the machine among them, each with what it was at the first use, where it can change while work runs, and with how many
    /// changes the kernel had told of by then ([`crate::news`]).
    pub hosts: BTreeMap<Cow<'static, str>, Option<(Got, u64)>>,
    /// What was not seen, and how often.
    pub gaps: BTreeMap<Gap, u64>,
    /// The family of the process that marked the unit, or whose uses these are. `None` where nobody can tell.
    root: Option<Root>,
    /// The families above that one.
    above: Vec<Root>,
    is_unit: bool,
    /// When it began.
    at: u64,
    /// The units that were open together when this was used, where it is theirs.
    units: Vec<usize>,
    /// The other way round for a unit: where the uses are of it together with others ([`Spans::group`]).
    with: Vec<usize>,
    /// The processes that did something for this unit, beside the one that marked it.
    helpers: HashSet<i32>,
    /// The lists that together hold these uses, where they are no unit's: the name of each, and where it begins and ends.
    lists: Vec<(String, usize, usize)>,
    /// A unit left a process running that did something for it, and what the unit used is here too.
    has_left: bool,
}

impl Default for Target {
    fn default() -> Self {
        Self {
            items: Vec::new(),
            used_at: Vec::new(),
            noted: Map::default(),
            before: Map::default(),
            crossed: Some(HashMap::new()),
            own_looks: Set::default(),
            own_listed: BTreeSet::new(),
            own_places: HashMap::new(),
            away: BTreeSet::new(),
            name: String::new(),
            began: 0,
            ended: None,
            held: HashMap::new(),
            hosts: BTreeMap::new(),
            gaps: BTreeMap::new(),
            root: None,
            above: Vec::new(),
            is_unit: false,
            at: 0,
            units: Vec::new(),
            with: Vec::new(),
            helpers: HashSet::new(),
            lists: Vec::new(),
            has_left: false,
        }
    }
}

impl Target {
    /// Whether this use is noted already.
    pub fn has(&self, item: &Item) -> bool {
        self.noted.contains_key(item)
    }

    /// All that is noted of it.
    pub fn asked(&self) -> impl Iterator<Item = &Item> {
        self.noted.keys()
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
    /// The process that marked its begin.
    by: i32,
    /// The processes that it can have started and that were still running at its end mark, with when each began.
    lives_on: Vec<(i32, u64)>,
    /// What its program did to start, once that is known, by its place in [`Spans::starts`].
    start: Option<usize>,
}

/// What was used before the own code of a unit began.
#[derive(Default)]
struct Start {
    /// The spans that have such uses, each with how many it had then. A thing that is used again later is in it once more.
    until: Vec<(usize, usize)>,
    /// The files that somebody held then: a read of one of them does not stop. `None` where nobody can tell, and then nothing
    /// is of the start.
    held: Option<Files>,
}

/// A start whose files nobody has looked for yet.
pub struct Look {
    start: usize,
    pub of: mem::Holders,
}

/// The first look by which a process said that the own code of a unit begins.
struct Ready {
    /// When the process began.
    began: u64,
    /// The units that were open then, and those of them that have not said it yet. Until each has, code of one of them can have
    /// run before.
    units: Vec<usize>,
    waits: Vec<usize>,
    start: usize,
}

/// Where a thread is in the tree of processes.
#[derive(Clone, Default)]
struct Line {
    /// Its process and the parents of that, up to the first process.
    chain: Vec<i32>,
    /// Its family, and the families above.
    root: Option<Root>,
    above: Vec<Root>,
    /// Which program it is, once somebody asked, and whether that can be another one at the next look.
    program: Option<By>,
    is_asking: bool,
    /// Whose use it is what it does. That changes only at a mark or where a program starts, and then the line is forgotten.
    target: Option<usize>,
    /// When its process began, and where the stack of its program begins.
    began: u64,
    stack: u64,
    /// A process in the chain asked for a program, and the kernel has not started it, or has refused it. So this line can be
    /// another one at the next look.
    is_open: bool,
    /// It holds until a process in the chain ends or starts a program. Else it holds only until the next process is made.
    lasts: bool,
    /// How many processes had been made when it was read.
    made: u64,
}

/// How many lines are kept at most. A program can make and end threads without end, and nobody says that they are gone.
const LINES: usize = 8192;

/// A list of uses that is new: whose it is, its name, and the uses.
pub type New = (usize, String, Vec<Item>);

/// The places that a unit used, each with whether that was before its start was over.
pub type StartUses = Vec<(usize, bool)>;

/// Every span of one watched process.
pub struct Spans {
    mark: Option<Mark>,
    /// How many units began or ended until now, for [`crate::races::Races`] too.
    pub now: Arc<AtomicUsize>,
    /// [`SHARED`], [`GONE`], and then the units and the families as they came.
    pub targets: Vec<Target>,
    /// For each of these counts, when the oldest unit began that had not ended by then. Most often that is a short while ago.
    since: Vec<usize>,
    /// When each unit began that has not ended.
    unended: BTreeSet<usize>,
    /// The units that ended just now, for whoever has something to do at the end of one.
    pub over: Vec<usize>,
    /// The spans that are open, by the process that marked them. Nothing where none is: each call can go through all of these.
    open: HashMap<i32, Vec<usize>>,
    /// Every process that marked one, with when it began.
    openers: HashSet<Root>,
    /// Where each thread is, as far as that holds ([`Spans::holds`]). It is forgotten at each mark, because then what the
    /// thread does counts for another unit.
    lines: HashMap<i32, Line>,
    ends: Ends,
    /// How many processes the work has made.
    made: u64,
    units: HashMap<String, Unit>,
    /// The processes that said that the own code of a unit begins, and what was used until then. The first of these is for a
    /// unit of which nobody can tell.
    ready: HashMap<i32, Ready>,
    starts: Vec<Start>,
    /// The files that some process sent to another one. `None` where nobody can tell which.
    sent: Option<Files>,
    /// The first process, once it is there.
    first: i32,
    /// Whether the client answers for what one family hands to another.
    by_family: bool,
    /// Whether the work changed its world ([`Spans::breaks`]).
    is_broken: bool,
    netlink: Netlink,
    families: HashMap<Root, usize>,
    /// Where the uses are of units that were open together.
    groups: HashMap<Vec<usize>, usize>,
    /// The processes that started a program, with when they began.
    programs: HashMap<i32, Program>,
    users: Users,
    /// The programs by where their stacks begin, and for each process when it began and the last such place that was seen. One
    /// that has ended does not say it any more.
    images: HashMap<u64, Image>,
    stacks: HashMap<i32, (u64, u64)>,
    /// The threads whose program is about to start, with whose use its files are.
    starting: HashMap<i32, usize>,
    /// The processes that take in the orphans below them, and when each process of the work made another one.
    reapers: HashSet<i32>,
    forks: HashMap<i32, Vec<u64>>,
    /// Every process of the work that was ever seen.
    known: HashSet<i32>,
    heard: mem::Heard,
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
            targets: vec![Target::default(), Target::default()],
            open: HashMap::new(),
            openers: HashSet::new(),
            lines: HashMap::new(),
            ends: Ends::new(),
            made: 0,
            units: HashMap::new(),
            ready: HashMap::new(),
            starts: vec![Start::default()],
            sent: Some(Files::new()),
            first: 0,
            by_family,
            is_broken: false,
            netlink: Netlink::default(),
            families: HashMap::new(),
            groups: HashMap::new(),
            programs: HashMap::new(),
            users: Users::default(),
            images: HashMap::new(),
            stacks: HashMap::new(),
            starting: HashMap::new(),
            reapers: HashSet::new(),
            forks: HashMap::new(),
            known: HashSet::new(),
            now: Arc::default(),
            since: vec![0],
            unended: BTreeSet::new(),
            over: Vec::new(),
            heard: mem::Heard::default(),
            forked: HashSet::new(),
            named: 0,
            name,
        }
    }

    /// No process of the work is left.
    pub fn is_over(&mut self) {
        self.heard.is_over();
    }

    /// The first process of the work is there.
    pub fn begins(&mut self, first: i32) {
        self.first = first;
        self.lines.clear();
    }

    /// Notes a use, and which program it was.
    pub fn note(&mut self, target: usize, item: Item, by: By) {
        self.note_at(target, item, by, self.now.load(Relaxed));
    }

    /// Notes a look at a place of the span's own doing, and whether the work had taken it away.
    pub fn note_own(&mut self, target: usize, place: Arc<Place>, kind: u8, is_away: bool) {
        let now = self.now.load(Relaxed);
        if is_away {
            self.targets[target].away.insert(place.name.clone());
        }
        self.targets[target].own_places.entry((place, kind)).or_insert(now);
    }

    fn note_at(&mut self, target: usize, item: Item, by: By, at: usize) {
        let Self { targets, users, .. } = self;
        let target = &mut targets[target];
        match target.noted.entry(item) {
            Entry::Occupied(mut had) => {
                let both = users.both(*had.get(), by);
                had.insert(both);
            }
            Entry::Vacant(new) => {
                if let Item::Host(what) = new.key() {
                    target.hosts.entry(what.clone()).or_default();
                }
                target.items.push(new.key().clone());
                target.used_at.push(at);
                new.insert(by);
            }
        }
    }

    /// Whether this use is noted already. If it is, this program is one of those that made it.
    pub fn has_with(&mut self, target: usize, item: &Item, by: By) -> bool {
        let Some(had) = self.targets[target].noted.get_mut(item) else { return false };
        *had = self.users.both(*had, by);
        true
    }

    /// A program uses what another one did at this path for the same span.
    pub fn cross(&mut self, target: usize, path: &[u8], by: By) {
        let Some(crossed) = &mut self.targets[target].crossed else { return };
        if let Some(had) = crossed.get_mut(path) {
            *had = self.users.both(*had, by);
        } else {
            crossed.insert(path.to_vec(), by);
        }
    }

    /// It looks at a path of its own doing, which no question says.
    pub fn looks_at_own(&mut self, target: usize, path: &[u8]) {
        let looks = &mut self.targets[target].own_looks;
        if !looks.contains(path) {
            looks.insert(path.to_vec());
        }
    }

    /// Notes all that was used here for another one too.
    fn copy(&mut self, from: usize, to: usize) {
        let Self { targets, users, .. } = self;
        let Target { items, used_at, noted, before, crossed, own_looks, hosts, .. } = &targets[from];
        let mut of = |item: &Item| match (before.get(item), noted.get(item)) {
            (Some(one), Some(other)) => users.both(*one, *other),
            (one, other) => one.or(other).copied().unwrap_or(UNKNOWN),
        };
        let items: Vec<_> = items.iter().zip(used_at).map(|(item, at)| (item.clone(), of(item), *at)).collect();
        let (crossed, own_looks, hosts) = (crossed.clone(), own_looks.clone(), hosts.clone());
        self.targets[to].own_looks.extend(own_looks);
        items.into_iter().for_each(|(item, by, at)| self.note_at(to, item, by, at));
        for (what, was) in hosts {
            let had = self.targets[to].hosts.entry(what).or_default();
            *had = had.take().or(was);
        }
        match crossed {
            Some(crossed) => crossed.into_iter().for_each(|(path, by)| self.cross(to, &path, by)),
            None => self.targets[to].crossed = None,
        }
    }

    /// Who made a change, for a look of this unit: itself, nobody that ran beside it, or which units. `at` is when the unit looked
    /// there first, or `None` where that says nothing: a unit that had ended by then changed all that it changed before the look,
    /// and so the look says it.
    pub fn who_changed(&self, change: &Change, target: usize, at: Option<usize>) -> Beside {
        let (me, by) = (&self.targets[target], &self.targets[change.by]);
        let is_nobodys = change.by != target && !by.is_unit && by.units.is_empty();
        let is_beside = change.last >= me.began;
        // What belongs to no unit counts for each that it reaches, since it is there for each. That holds for what it did before
        // the unit began, and of the rest nobody can say when it comes the next time.
        if self.is_own(change.by, target) && !(is_nobodys && is_beside) {
            return Beside::Mine;
        }
        if me.ended.is_some_and(|ended| change.first >= ended) {
            return Beside::Past;
        }
        let units = match (by.is_unit, is_nobodys) {
            (true, _) => vec![change.by],
            (_, false) => by.units.clone(),
            _ if is_beside => return Beside::Units(vec![String::new()]),
            _ => return Beside::Past,
        };
        // What a process does after the end of its unit is not the unit's any more.
        let ran = |unit: &usize| {
            let it = &self.targets[*unit];
            it.name != me.name
                && it.ended.is_none_or(|ended| ended > at.unwrap_or(me.began))
                && me.ended.is_none_or(|ended| it.began < ended)
        };
        Beside::Units(units.iter().filter(|unit| ran(unit)).map(|unit| self.targets[*unit].name.clone()).collect())
    }

    /// Whether all that a change was made of was over at this time: each unit that can have made it had ended. What belongs to no
    /// unit has no end, so there its last time says it.
    pub fn was_over(&self, change: &Change, at: usize) -> bool {
        let by = &self.targets[change.by];
        let has_ended = |unit: &usize| self.targets[*unit].ended.is_some_and(|ended| ended <= at);
        match (by.is_unit, by.units.is_empty()) {
            (true, _) => has_ended(&change.by),
            (_, false) => by.units.iter().all(has_ended),
            _ => change.last < at,
        }
    }

    /// When a unit began, by the count of the begins and ends.
    pub fn began(&self, target: usize) -> usize {
        self.targets[target].began
    }

    /// Where what a unit looked at is: with it, and with those that were open together with it.
    pub fn looks_of(&self, target: usize) -> impl Iterator<Item = &Target> {
        let one = &self.targets[target];
        one.with.iter().map(|with| &self.targets[*with]).chain([one])
    }

    /// Whether it is noted which programs use what.
    pub fn tells_programs(&self) -> bool {
        self.by_family
    }

    /// Which program this thread is now, by the file that the kernel runs there. It waits in a call, so it is no other one
    /// before that call is over. A process that was only forked is the program of the one that made it, whatever that one is
    /// by now. Where the client answers for nothing that one program hands to another, nobody asks.
    pub fn program(&mut self, tid: i32) -> By {
        if !self.by_family {
            return UNKNOWN;
        }
        if let Some(by) = self.line(tid).program {
            return by;
        }
        let by = mem::runs(tid).map_or(UNKNOWN, |path| self.users.program(path));
        if let Some(line) = self.lines.get_mut(&tid).filter(|line| !line.is_open && !line.is_asking) {
            line.program = Some(by);
        }
        by
    }

    /// The number of the program in this file, if the work ever was that one.
    pub fn known_program(&self, path: &[u8]) -> Option<By> {
        self.users.programs.get(path).copied()
    }

    /// Whether each program in a set is one of these.
    pub fn are_among(&self, by: By, these: &HashSet<By>) -> bool {
        self.users.sets[by].iter().all(|one| these.contains(one))
    }

    /// The uses of paths here, each with the programs that made it.
    pub fn users_of(&self, target: usize) -> impl Iterator<Item = (usize, u8, By)> {
        let target = &self.targets[target];
        target.before.iter().chain(&target.noted).filter_map(|(item, by)| match item {
            Item::Path(place, kind) => Some((*place, *kind, *by)),
            _ => None,
        })
    }

    /// Every path at which this span looked: those of the questions and those of its own doing. `path_of` gives the path of a
    /// place. `None` once the record of the unit is made, or where the paths of its own doing are not noted.
    pub fn looks<'a>(
        &'a self,
        target: usize,
        path_of: impl Fn(usize) -> &'a [u8] + 'a,
    ) -> Option<impl Iterator<Item = &'a [u8]>> {
        let one = &self.targets[target];
        (self.by_family && one.crossed.is_some()).then(|| {
            let asked = self.users_of(target).map(move |(place, ..)| path_of(place));
            asked.chain(one.own_looks.iter().map(|path| &path[..]))
        })
    }

    /// The paths at which programs used what another one did for the same span. `None` once the record of the unit is made.
    pub fn crossed(&self, target: usize) -> Option<&HashMap<Vec<u8>, By>> {
        self.targets[target].crossed.as_ref()
    }

    /// The span of a unit that was marked, whatever is wrong with its marks.
    pub fn span_of(&self, unit: &str) -> Option<usize> {
        self.units.get(unit).map(|one| one.target)
    }

    /// The record of a unit is made, so nobody asks any more which programs used what.
    pub fn is_told(&mut self, target: usize) {
        self.targets[target].crossed = None;
        self.targets[target].own_looks = Set::default();
    }

    /// Takes a look at a mark. Where a start ends with it, that is given back: somebody has to say what is held now
    /// ([`Spans::held`]), and to find it can take until a call of another thread is over, which can need the spans.
    pub fn look(&mut self, tid: i32, path: &[u8]) -> Option<Look> {
        let (unit, at) = self.mark.as_ref().and_then(|mark| mark.read(path))?;
        self.lines.clear();
        match at {
            At::Ready => self.ready(tid, &unit),
            At::Begin | At::End => {
                self.leave_unended();
                self.begins_or_ends(tid, unit, at == At::Begin);
                None
            }
        }
    }

    /// What was held when a start ended. What was ever sent counts too, since a message can hold it that nobody has taken yet.
    pub fn held(&mut self, look: &Look, held: Option<Files>) {
        self.starts[look.start].held = held.zip(self.sent.as_ref()).map(|(mut all, sent)| {
            all.extend(sent);
            all
        });
    }

    /// A process sends these files to another one.
    pub fn sends(&mut self, files: Option<Files>) {
        self.sent = self.sent.take().zip(files).map(|(mut all, files)| {
            all.extend(files);
            all
        });
    }

    /// A process can end without the end mark of a unit that it began. What it left running can hand on what it had from it, so
    /// that counts as where the mark came.
    fn leave_unended(&mut self) {
        let began = |open: &[usize]| open.first().map(|one| self.targets[*one].at);
        let is_over = |(who, open): &(&i32, &Vec<usize>)| began(open).is_some_and(|at| mem::is_over_since(**who, at));
        let over: Vec<i32> = self.open.iter().filter(is_over).map(|(who, _)| *who).collect();
        for who in over {
            for target in self.open.remove(&who).unwrap_or_default() {
                let is_left = self.left_running(target, who).is_none_or(|left| !left.is_empty());
                self.leave(target, is_left);
            }
        }
    }

    /// The processes that a unit can have started, and those below them, which still run, with when each began. `by` is the
    /// process that began the unit. `None` where nobody can tell.
    fn left_running(&self, target: usize, by: i32) -> Option<Vec<(i32, u64)>> {
        if !self.forked.contains(&target) {
            return Some(Vec::new());
        }
        let Target { root, at, .. } = self.targets[target];
        let is_adopted = |parent: i32, began: u64| self.is_adopted(parent, began);
        let is_others = |orphan: i32| self.is_others(root, orphan);
        let orphans = mem::Orphans { first: self.first, is_adopted: &is_adopted, is_others: &is_others };
        mem::started_below(by, at, &orphans)
    }

    /// Whether a parent only took in a child that began at this time.
    fn is_adopted(&self, parent: i32, began: u64) -> bool {
        let made = self.forks.get(&parent).map_or(&[][..], Vec::as_slice);
        self.reapers.contains(&parent) && !made.iter().any(|at| (*at..at + 20).contains(&began))
    }

    /// Whether an orphan is of another family than this one and of none below it, or of the work of another recorder.
    fn is_others(&self, of: Option<Root>, orphan: i32) -> bool {
        let line = self.new_line(mem::parents(orphan));
        of.zip(line.root).is_some_and(|(of, root)| root != of && !line.above.contains(&of))
            || self.heard.is_anothers(orphan, (line.began, line.stack))
    }

    /// A unit is over, so what it used and what it used together with others can be handed on.
    fn leave(&mut self, target: usize, is_left: bool) {
        let groups = self.targets[target].with.clone();
        groups.into_iter().chain([target]).for_each(|used| self.hand_on(used, is_left));
    }

    /// A unit begins or ends, or it begins once more and with that ends for the last time. Gives the count from then on.
    fn goes_on(&mut self, begins: bool, ends: Option<usize>) -> usize {
        let now = self.now.fetch_add(1, Relaxed) + 1;
        if let Some(one) = ends.map(|one| &mut self.targets[one]).filter(|one| one.ended.is_none()) {
            one.ended = Some(now);
            self.unended.remove(&one.began);
        }
        if begins {
            self.unended.insert(now);
        }
        self.since.resize(now, 0);
        self.since.push(self.unended.first().copied().unwrap_or(now));
        now
    }

    /// When the oldest unit began that had not ended at this time, by the count of the begins and ends. No later one is earlier. A unit
    /// changes something only between its begin and its end, so what was changed for the last time before that was changed by none of
    /// these.
    pub fn since(&self, at: usize) -> usize {
        self.since.get(at).map_or(0, |since| at.min(*since))
    }

    fn begins_or_ends(&mut self, tid: i32, unit: String, begins: bool) {
        TURNS.fetch_add(1, Relaxed);
        let old = self.units.get(&unit).map(|one| one.target).filter(|_| begins);
        if let Some(target) = self.units.get(&unit).map(|one| one.target) {
            self.open.retain(|_, open| {
                open.retain(|one| *one != target);
                !open.is_empty()
            });
        }
        if begins {
            let line = self.line(tid).clone();
            let by = *line.chain.first().unwrap_or(&tid);
            let target = self.targets.len();
            let began = self.goes_on(true, old);
            let name = unit.clone();
            let at = mem::now();
            self.targets.push(Target {
                root: line.root,
                above: line.above,
                is_unit: true,
                name,
                began,
                at,
                ..Target::default()
            });
            self.over.extend(old);
            // The same unit once more: this time can go on from what the first time left in the memory of the process.
            if let Some(old) = old {
                self.copy(old, target);
                self.targets[target].gaps = self.targets[old].gaps.clone();
            }
            if self.is_broken {
                self.is_elsewhere(target);
            }
            if self.netlink.is_held(by) {
                self.gap(target, "host", b"", netlink::FROM_BEFORE.to_owned());
            }
            self.open.entry(by).or_default().push(target);
            self.openers.insert((by, line.began));
            // What it used the first time is no start of this time.
            let start = old.map(|_| 0);
            let one = Unit { target, ended: false, is_split: false, by, lives_on: Vec::new(), start };
            self.units.insert(unit, one);
            return;
        }
        let who = self.line(tid).chain.first().copied();
        let Some(one) = self.units.get_mut(&unit).filter(|one| !one.ended) else { return };
        one.ended = true;
        one.is_split = who != Some(one.by);
        let (target, by) = (one.target, one.by);
        self.goes_on(false, Some(target));
        self.over.push(target);
        // The unit can still be at work in a process that it started, and then its record stops in the middle.
        let lives_on = self.left_running(target, by);
        let is_told = lives_on.is_some();
        if !is_told {
            let what = "nobody could see whether it left a process running".to_owned();
            self.gap(target, "process", b"", what);
        }
        if let Some(one) = self.units.get_mut(&unit) {
            one.lives_on = lives_on.unwrap_or_default();
        }
        self.leave(target, !is_told);
    }

    /// A process that did something for a unit and lives on can hand that to a later one, over a pipe or from its memory. So
    /// all that was used here counts for the later ones as well. `is_left` says that some process lives on, whether it did
    /// something or not.
    fn hand_on(&mut self, used: usize, is_left: bool) {
        let helpers = std::mem::take(&mut self.targets[used].helpers);
        if !is_left && helpers.iter().all(|pid| mem::is_over(*pid)) {
            return;
        }
        let shared = match self.targets[used].root {
            Some(root) => self.family(root, self.targets[used].above.clone()),
            None => SHARED,
        };
        self.copy(used, shared);
        for (gap, times) in self.targets[used].gaps.clone() {
            *self.targets[shared].gaps.entry(gap).or_default() += times;
        }
        self.targets[shared].has_left = true;
    }

    /// The own code of a unit begins. The start of a process is over at its first such look, and only where no process above it
    /// had one: else the code of a unit has run there already. It is the start of each unit that is open at that look, once all
    /// of these have said it.
    fn ready(&mut self, tid: i32, unit: &str) -> Option<Look> {
        let chain = self.line(tid).chain.clone();
        let began = |who: &i32| mem::process(*who).map(|(_, began)| began);
        let (who, now) = chain.first().and_then(|who| Some((*who, began(who)?)))?;
        let mut look = None;
        if !chain.iter().any(|who| self.ready.get(who).is_some_and(|one| Some(one.began) == began(who))) {
            let units = self.open_in(&chain);
            look = self.start_of(&units);
            let start = look.as_ref().map_or(0, |look| look.start);
            self.ready.insert(who, Ready { began: now, waits: units.clone(), units, start });
        }
        if let Some(target) = self.units.get(unit).map(|one| one.target)
            && let Some(said) = self.ready.get_mut(&who).filter(|one| one.began == now)
        {
            said.waits.retain(|one| *one != target);
            if said.waits.is_empty() {
                for target in &said.units {
                    let one = self.units.get_mut(&self.targets[*target].name).filter(|one| one.target == *target);
                    one.into_iter().for_each(|one| one.start = one.start.or(Some(said.start)));
                }
            }
        }
        look
    }

    /// What was used until now for these units, which are all that are open here. `None` where nobody can tell.
    fn start_of(&mut self, units: &[usize]) -> Option<Look> {
        // What their own program used before they began is of the start too. What is shared by all is not: it can be anybody's.
        let families: BTreeSet<usize> =
            units.iter().filter_map(|one| self.families.get(&self.targets[*one].root?).copied()).collect();
        if families.iter().any(|one| self.targets[*one].has_left) {
            return None;
        }
        let unit = |target: &usize| self.units.get(&self.targets[*target].name).filter(|one| one.target == *target);
        let own = units.iter().filter_map(unit).map(|one| one.by).collect();
        // The process that made the family, where a unit is in one that was forked, and the orphans of the family.
        let roots: BTreeSet<Option<Root>> = units.iter().map(|one| self.targets[*one].root).collect();
        let is_adopted = |parent: i32, began: u64| self.is_adopted(parent, began);
        let is_others = |orphan: i32| roots.iter().all(|root| self.is_others(*root, orphan));
        let orphans = mem::Orphans { first: self.first, is_adopted: &is_adopted, is_others: &is_others }.all()?;
        let makers =
            roots.iter().flatten().filter(|(who, began)| mem::process(*who).is_some_and(|(_, now)| now == *began));
        let around = makers.map(|(who, _)| *who).chain(orphans).collect();
        // What other units hold is not for these.
        let others = self.open.iter().filter(|(_, open)| open.iter().any(|one| !units.contains(one)));
        let others = others.map(|(who, _)| *who).collect();
        let is_theirs = |group: &usize| self.targets[*group].units.iter().all(|one| units.contains(one));
        let groups: BTreeSet<usize> =
            units.iter().flat_map(|one| &self.targets[*one].with).copied().filter(is_theirs).collect();
        let used: Vec<usize> = groups.into_iter().chain(families).chain(units.iter().copied()).collect();
        let until = used.iter().map(|of| (*of, self.targets[*of].items.len())).collect();
        for of in used {
            let target = &mut self.targets[of];
            for (item, by) in target.noted.drain() {
                let had = target.before.entry(item).or_insert(by);
                *had = self.users.both(*had, by);
            }
        }
        self.starts.push(Start { until, held: None });
        Some(Look { start: self.starts.len() - 1, of: mem::Holders { own, around, others } })
    }

    /// The uses of paths that count for a unit, each with whether it came before the unit's own code began, and the files that
    /// were held at that moment, if somebody could tell. `None` where nobody can tell which uses came before.
    pub fn of_start(&self, unit: &str) -> Option<(StartUses, Option<&Files>)> {
        let (one, mut uses) = (self.units.get(unit)?, Vec::new());
        let start = &self.starts[one.start?];
        for of in self.shared_with(one.target).0.into_iter().chain([one.target]) {
            let until = start.until.iter().find(|(at, _)| *at == of).map_or(0, |(_, until)| *until);
            uses.extend(self.targets[of].items.iter().enumerate().filter_map(|(at, item)| match item {
                Item::Path(place, _) => Some((*place, at < until)),
                _ => None,
            }));
        }
        Some((uses, start.held.as_ref()))
    }

    /// A process is about to be made.
    pub fn fork(&mut self, tid: i32) {
        let who = if self.mark.is_some() || self.by_family {
            let chain = self.line(tid).chain.clone();
            self.forked.extend(self.open_in(&chain));
            chain.first().copied()
        } else {
            // Another recorder has to know whose the new process is, also where this one tells no processes apart.
            let who = mem::group(tid);
            mem::program(who).into_iter().for_each(|now| self.heard.hears(who, now));
            None
        };
        self.forks.entry(who.unwrap_or_else(|| mem::group(tid))).or_default().push(mem::now());
        self.made += 1;
    }

    /// A process says that it takes in the orphans below it.
    pub fn reaps(&mut self, tid: i32) {
        self.reapers.insert(mem::group(tid));
        self.lines.clear();
    }

    /// A process is about to become another program. It keeps nothing of the memory that it had. Gives whose use the files of
    /// the new program are, where that is another family than the one that starts it.
    pub fn exec(&mut self, tid: i32) -> Option<usize> {
        let line = self.line(tid).clone();
        let who = line.chain.first().copied().unwrap_or(tid);
        let (began, stack) = self.with_last(who, mem::program(who)?);
        let is_one = self.programs.get(&who).is_some_and(|one| one.has_started(Some((began, stack))));
        let own = (who, began);
        let above =
            line.root.map(|root| if root == own { line.above.clone() } else { [&[root], &line.above[..]].concat() });
        self.programs.insert(who, Program { began, stack, is_one, above: above.clone() });
        // Only the process itself and what is below it are of another family now.
        self.lines.retain(|_, line| !line.chain.contains(&who));
        if !self.by_family {
            return None;
        }
        let has_unit = line.chain.iter().any(|who| self.open.contains_key(who));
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

    /// Whether this process belongs to the unit that this thread works for, or has ended. Where no unit is marked, all the work
    /// is one.
    pub fn is_of_one_unit(&self, tid: i32, who: i32) -> bool {
        let units = |tid| self.open_in(&mem::parents(tid).iter().map(|(who, _)| *who).collect::<Vec<_>>());
        let asking = units(tid);
        if mem::process(who).is_none() {
            return self.is_known(who);
        }
        if asking.is_empty() {
            return !self.by_family && self.open.is_empty() && mem::whose(who) == mem::Whose::Work;
        }
        units(who) == asking
    }

    /// Every process of the work that was ever seen.
    pub fn known(&self) -> Vec<i32> {
        self.known.iter().copied().collect()
    }

    /// Whether what is kept of where a thread is holds still.
    fn holds(&mut self, tid: i32) -> bool {
        let is_seen = STOPPED.get() == Some((tid, true));
        if !is_seen {
            let ended = self.ends.ended();
            if !ended.is_empty() {
                self.lines.retain(|_, line| !line.chain.iter().any(|who| ended.contains(who)));
            }
        }
        self.lines.get(&tid).is_some_and(|line| match line.chain.first() {
            _ if line.is_open => false,
            // The thread can have ended, and its number be that of another process or of a thread there.
            Some(who) if line.lasts => is_seen || mem::is_of(tid, *who),
            _ => line.made == self.made,
        })
    }

    fn line(&mut self, tid: i32) -> &Line {
        if !self.holds(tid) {
            let programs = &self.programs;
            let is_open =
                |who: i32, now: Now| now.1 == 0 || programs.get(&who).is_some_and(|one| one.is_asked_for(Some(now)));
            let (all, holds) = self.ends.parents(tid, is_open);
            let mut line = self.new_line(all);
            line.lasts &= holds;
            self.known.extend(&line.chain);
            if let Some(who) = line.chain.first().filter(|_| line.began != 0) {
                self.heard.hears(*who, (line.began, line.stack));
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
            if self.lines.len() >= LINES {
                self.lines.clear();
            }
            self.lines.insert(tid, line);
        }
        if STOPPED.get() == Some((tid, false)) {
            STOPPED.set(Some((tid, true)));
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

    /// Where a thread is that has these processes above it. All that is said of them has to come from one look: a second one
    /// could be of another program.
    fn new_line(&self, mut all: Vec<(i32, Option<Now>)>) -> Line {
        for (who, now) in &mut all {
            *now = now.map(|now| self.with_last(*who, now));
        }
        let chain = all.iter().map(|(who, _)| *who).collect();
        let mut line = Line { chain, lasts: !self.by_family, made: self.made, ..Line::default() };
        (line.began, line.stack) = all.first().and_then(|(_, now)| *now).unwrap_or_default();
        if self.by_family
            && let Some((who, now)) = all.first()
        {
            line.is_asking = self.programs.get(who).is_some_and(|one| one.is_asked_for(*now));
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
            // Else it rests on [`Spans::images`], and what is said there can change with each new program.
            line.lasts = is_program(&all[end - 1]).is_some();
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
        // A unit began or ended since this thread of the recorder waits for the call. If the one that made it has died meanwhile, its
        // call would count for whoever is open now, and the kernel never makes it.
        if WAITED.get().is_some_and(|at| at != TURNS.load(Relaxed)) && mem::is_gone(tid) {
            return self.nobody(tid);
        }
        if !self.by_family && self.open.is_empty() {
            return SHARED;
        }
        if let Some(target) = self.starting.get(&tid) {
            return *target;
        }
        let line = self.line(tid);
        if let Some(target) = line.target {
            return target;
        }
        let line = line.clone();
        let target = self.find_target(&line, tid);
        // Nobody can say whose this is, since the thread is not there any more. So its call was never made: the kernel makes
        // it once the recorder has taken it.
        if target == SHARED && mem::is_gone(tid) {
            return self.nobody(tid);
        }
        if let Some(line) = self.lines.get_mut(&tid) {
            line.target = Some(target);
        }
        target
    }

    /// This thread is not there any more. The next one can get the same number.
    fn nobody(&mut self, tid: i32) -> usize {
        self.lines.remove(&tid);
        self.targets[GONE] = Target::default();
        GONE
    }

    /// Whose use it is what a thread does that is here.
    fn find_target(&mut self, line: &Line, tid: i32) -> usize {
        let Line { chain, root, above, began, .. } = line;
        let open = self.open_in(chain);
        let used = match (&open[..], root) {
            (&[one], _) => one,
            // More than one unit is open in one tree: nothing is guessed, and it counts for each of them.
            ([_, ..], Some(_)) => self.group(&open),
            ([], Some(root)) => return self.family(*root, above.clone()),
            (_, None) => return SHARED,
        };
        let who = chain.first().copied();
        // Another process can have its number by now, so it is asked for with when it began.
        if !self.openers.contains(&(who.unwrap_or(tid), *began)) {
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
        let group = self.targets.len() - 1;
        units.iter().for_each(|one| self.targets[*one].with.push(group));
        self.groups.insert(units, group);
        group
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
        let all = &self.targets;
        // What reaches units that were open together reaches each of them.
        let unit = all[target].units.first().unwrap_or(&target);
        let used = self.families.values().chain(&all[*unit].with).copied().filter(|one| !all[*one].is_empty());
        let (mut counts, more): (Vec<usize>, Vec<usize>) = used.partition(|one| self.reaches(*one, target));
        counts.push(SHARED);
        counts.sort_unstable();
        (counts, more.into_iter().any(|one| self.is_family(one)))
    }

    /// What is kept for each unit is what a look at all targets finds. Gives how many are of units that were open together.
    #[cfg(test)]
    pub fn groups_as_a_look_at_all(&self) -> usize {
        let all = GONE + 1..self.targets.len();
        for (at, one) in self.targets.iter().enumerate() {
            let with: Vec<usize> = all.clone().filter(|other| self.targets[*other].units.contains(&at)).collect();
            assert_eq!(one.with, with);
            let others = all.clone().filter(|one| !self.targets[*one].is_unit && !self.targets[*one].is_empty());
            let (mut counts, more): (Vec<usize>, Vec<usize>) = others.partition(|one| self.reaches(*one, at));
            counts.insert(0, SHARED);
            assert_eq!(self.shared_with(at), (counts, more.into_iter().any(|one| self.is_family(one))));
        }
        let unended = self.targets.iter().filter(|one| one.is_unit && one.ended.is_none()).map(|one| one.began);
        assert_eq!(self.unended, unended.collect());
        assert!(self.open.values().all(|open| !open.is_empty()));
        self.groups.len()
    }

    /// What is in a list of uses outside the units, each with when it was used first, by the count of the begins and ends.
    pub fn listed(&self, shared: usize, name: &str) -> impl Iterator<Item = (&Item, usize)> {
        let target = &self.targets[shared];
        let (from, end) = target.lists.iter().find(|one| one.0 == name).map_or((0, 0), |(_, from, end)| (*from, *end));
        target.items[from..end].iter().zip(target.used_at[from..end].iter().copied())
    }

    /// Whether something that was used outside the units is in a list already, and so in records.
    pub fn is_given(&self, target: usize) -> bool {
        !self.targets[target].lists.is_empty()
    }

    /// Whether this is what a family of processes did outside the units.
    pub fn is_family(&self, target: usize) -> bool {
        target > GONE && !self.targets[target].is_unit && self.targets[target].units.is_empty()
    }

    /// Whether some process marked the begin of this unit.
    pub fn is_marked(&self, unit: &str) -> bool {
        self.units.contains_key(unit)
    }

    /// What families of processes used outside the units.
    pub fn beside(&self) -> Vec<Item> {
        let families = (GONE + 1..self.targets.len()).filter(|one| self.is_family(*one));
        let mut seen = HashSet::new();
        families.flat_map(|one| &self.targets[one].items).filter(|item| seen.insert(*item)).cloned().collect()
    }

    /// Notes what was not seen.
    pub fn gap(&mut self, target: usize, kind: &'static str, at: &[u8], what: String) {
        *self.targets[target].gaps.entry(Gap { kind, at: at.to_vec(), what }).or_default() += 1;
    }

    /// The work makes a netlink socket: a gap, until the recorder knows what it asks ([`crate::netlink`]).
    pub fn makes_netlink(&mut self, tid: i32) {
        let target = self.target(tid);
        self.gap(target, "host", b"", netlink::SILENT.to_owned());
        if self.netlink.makes(tid, target) {
            self.gap(target, "host", b"", netlink::FROM_BEFORE.to_owned());
        }
    }

    /// The recorder knows what the work asks over this netlink socket.
    pub fn knows_netlink(&mut self, tid: i32, socket: Option<u64>) {
        let target = self.target(tid);
        match self.netlink.asks(tid, socket, target) {
            Asked::First => {
                let silent = Gap { kind: "host", at: Vec::new(), what: netlink::SILENT.to_owned() };
                if let Some(times) = self.targets[target].gaps.get_mut(&silent) {
                    *times -= 1;
                    if *times == 0 {
                        self.targets[target].gaps.remove(&silent);
                    }
                }
            }
            Asked::Again => {}
            Asked::FromBefore => self.gap(target, "host", b"", netlink::FROM_BEFORE.to_owned()),
        }
    }

    /// Whether the work ever made a netlink socket.
    pub fn has_netlink(&self) -> bool {
        !self.netlink.is_empty()
    }

    /// The work starts a program. Where that gets a netlink socket, it is one that was made before.
    pub fn hands_netlink(&mut self, tid: i32) {
        if self.netlink.goes_on(tid) {
            let target = self.target(tid);
            self.gap(target, "host", b"", netlink::FROM_BEFORE.to_owned());
        }
    }

    /// The work sends these descriptors to some process, or nobody can tell which. Who takes a netlink socket can be anybody.
    pub fn sends_netlink(&mut self, tid: i32, sent: Option<&[i32]>) {
        if !self.netlink.is_empty() && sent.is_none_or(|sent| sent.iter().any(|fd| mem::is_netlink(tid, *fd))) {
            self.gap(SHARED, "host", b"", netlink::FROM_BEFORE.to_owned());
        }
    }

    /// The work changed its world, and each answer of the recorder is one from outside. So each unit that is open now has a gap, and
    /// each one that begins later: set here and at its begin alone, so that no way to an answer can miss it. A unit that ended before
    /// is as it was.
    pub fn breaks(&mut self) {
        self.is_broken = true;
        let open: Vec<usize> = self.open.values().flatten().copied().collect();
        open.into_iter().for_each(|unit| self.is_elsewhere(unit));
    }

    fn is_elsewhere(&mut self, unit: usize) {
        self.gap(unit, "namespace", b"", ELSEWHERE.to_owned());
    }

    /// What is used outside the units has the same gap from then on, for who asks for that alone. A unit that ended before has all that is
    /// its own, and what came later outside the units is only more than that, so this is none for it.
    pub fn outside(&self) -> Option<Gap> {
        self.is_broken.then(|| Gap { kind: "namespace", at: Vec::new(), what: ELSEWHERE.to_owned() })
    }

    /// The span of a unit, or why its use can not be told apart from that of others.
    pub fn of(&self, unit: &str) -> Result<usize, String> {
        let left = self.units.get(unit).filter(|one| one.ended).and_then(|one| one.lives_on.first());
        if let Some((who, _)) = left {
            return Err(format!("mark: it left the process {who} running, which can still be at work for it"));
        }
        match self.units.get(unit) {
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
    use crate::ends::Three;
    use std::os::unix::fs::MetadataExt;

    #[test]
    fn a_use_by_nobody_knows_which_program_is_never_one_of_these() {
        let mut spans = Spans::new(None, true, "process".to_owned());
        let me = std::process::id().cast_signed();
        let (own, gone) = (spans.program(me), spans.program(i32::MAX));
        assert_eq!((own == UNKNOWN, gone), (false, UNKNOWN));
        assert_eq!(spans.known_program(std::env::current_exe().unwrap().as_os_str().as_encoded_bytes()), Some(own));
        let one = Item::Path(0, FILE);
        spans.note(SHARED, one.clone(), own);
        let these = HashSet::from([own]);
        let by = |spans: &Spans| spans.users_of(SHARED).next().unwrap().2;
        assert!(spans.are_among(by(&spans), &these));
        assert!(spans.has_with(SHARED, &one, gone));
        assert!(!spans.are_among(by(&spans), &these));
    }

    /// Who has it from another one has what that one was told, and not what is so now.
    #[test]
    fn a_fact_of_the_machine_is_handed_on_with_what_it_was() {
        let mut spans = Spans::new(None, true, "process".to_owned());
        let (from, to) = (spans.targets.len(), spans.targets.len() + 1);
        spans.targets.extend([Target::default(), Target::default()]);
        let (was, later) = (Some((Got::Found("one".to_owned()), 0)), Some((Got::Found("two".to_owned()), 0)));
        spans.note(from, Item::Host("hostname".into()), UNKNOWN);
        spans.targets[from].hosts.insert("hostname".into(), was.clone());
        spans.copy(from, to);
        assert_eq!(spans.targets[to].hosts["hostname"], was);
        // The first of two that had it was told it earlier.
        spans.targets[from].hosts.insert("hostname".into(), later);
        spans.copy(from, to);
        assert_eq!(spans.targets[to].hosts["hostname"], was);
    }

    /// Whoever had not ended at the first look ran beside that look, whatever comes after it.
    #[test]
    fn a_place_of_ones_own_counts_from_the_first_look() {
        let mut spans = Spans::new(None, true, "process".to_owned());
        let place = Arc::new(Place { name: b"/at".to_vec(), by: Vec::new() });
        for now in [3, 7] {
            spans.now.store(now, Relaxed);
            spans.note_own(SHARED, place.clone(), FILE, false);
        }
        assert_eq!(spans.targets[SHARED].own_places.values().collect::<Vec<_>>(), [&3]);
    }

    /// The next thread with its number is another one, and what that does counts.
    #[test]
    fn a_thread_that_has_ended_is_nobody_and_not_for_good() {
        let _held = mem::STARTS.lock();
        for by_family in [false, true] {
            let mut spans = Spans::new(None, by_family, "process".to_owned());
            spans.open.insert(i32::MAX, vec![SHARED]);
            let mut child = std::process::Command::new("/bin/true").spawn().unwrap();
            let tid = child.id().cast_signed();
            child.wait().unwrap();
            assert_eq!(spans.target(tid), GONE);
            assert!(!spans.lines.contains_key(&tid), "{:?}", spans.lines.keys());
            spans.note(GONE, Item::Path(0, FILE), UNKNOWN);
            assert_eq!((spans.shared_with(SHARED).0, spans.beside()), (vec![SHARED], Vec::new()));
            assert_eq!(spans.target(std::process::id().cast_signed()), SHARED, "this one is there, whoever it is");
        }
        // The kernel says something else of a process of another user, and that one is there.
        let mine = std::fs::metadata("/proc/self").unwrap().uid();
        let all = std::fs::read_dir("/proc").unwrap().filter_map(|entry| entry.ok());
        let others = all.filter(|entry| entry.metadata().is_ok_and(|about| about.uid() != mine));
        let other = others.filter_map(|entry| entry.file_name().to_str()?.parse().ok()).next();
        assert!(other.is_none_or(|pid: i32| !mem::is_gone(pid)), "{other:?}");
        println!("a process of another user: {other:?}");
    }

    /// Another thread of the recorder can be at the end of the unit while this one has a call of the unit in its hands.
    #[test]
    fn a_call_whose_thread_died_before_its_unit_ended_counts_for_nobody() {
        let _held = mem::STARTS.lock();
        for (by_family, waits_for) in [false, true].into_iter().flat_map(|one| [(one, false), (one, true)]) {
            let mut shell = std::process::Command::new("/bin/sh")
                .args(["-c", "sleep 9 & echo $!; wait; echo over; read end"])
                .stdin(std::process::Stdio::piped())
                .stdout(std::process::Stdio::piped())
                .spawn()
                .unwrap();
            let by = shell.id().cast_signed();
            let mut says = std::io::BufRead::lines(std::io::BufReader::new(shell.stdout.take().unwrap()));
            let tid: i32 = says.next().unwrap().unwrap().parse().unwrap();
            let mut spans = Spans::new(None, by_family, "process".to_owned());
            spans.begins(by);
            spans.begins_or_ends(by, "one".to_owned(), true);
            waits();
            let unit = spans.target(tid);
            assert!(unit > GONE, "{by_family}: it is of the unit while it is there");
            unsafe { libc::kill(tid, libc::SIGKILL) };
            assert_eq!(says.next().unwrap().unwrap(), "over");
            if !waits_for {
                answers();
            }
            spans.begins_or_ends(by, "one".to_owned(), false);
            // The control waits for no call. Where families count, the processes above it are looked for, and that says it as well.
            assert_eq!(spans.target(tid) == GONE, waits_for || by_family, "{by_family}, {waits_for}");
            assert_ne!(spans.target(by), GONE, "{by_family}: this one is there");
            answers();
            drop(shell.stdin.take());
            shell.wait().unwrap();
        }
    }

    #[test]
    fn few_lists_hold_all_that_is_shared() {
        let mut spans = Spans::new(None, false, "process".to_owned());
        let mut given: HashMap<String, Vec<Item>> = HashMap::new();
        let mut handed = 0;
        for place in 0..1000 {
            spans.note(SHARED, Item::Path(place, FILE), UNKNOWN);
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

    /// Where a thread is now, until it is as it should be.
    fn comes_to(spans: &mut Spans, tid: i32, chain: &[i32]) {
        let start = std::time::Instant::now();
        while spans.line(tid).chain != chain {
            assert!(start.elapsed().as_secs() < 20, "{:?} instead of {chain:?}", spans.line(tid).chain);
            std::thread::yield_now();
        }
    }

    #[test]
    fn where_a_thread_is_holds_until_it_changes() {
        for by_family in [false, true] {
            let (three, mut spans) = (Three::new(), Spans::new(None, by_family, "process".to_owned()));
            let [top, middle, last] = three.pids;
            spans.begins(top);
            assert_eq!(spans.line(last).chain, [last, middle, top]);
            spans.fork(top);
            assert!(spans.holds(last), "another new process changes nothing for this one");
            assert_eq!(spans.line(middle).chain, [middle, top]);

            // The number of a thread that has ended is that of another process now.
            let other = spans.users.program(b"/another".to_vec());
            let old = Line { program: Some(other), ..spans.lines[&last].clone() };
            spans.lines.insert(middle, old.clone());
            assert_eq!(spans.line(middle).chain, [middle, top]);
            spans.lines.insert(middle, old);
            assert_ne!(spans.program(middle), other);

            three.end_middle();
            comes_to(&mut spans, last, &mem::parents(last).iter().map(|(who, _)| *who).collect::<Vec<_>>());
            assert!(!spans.lines[&last].chain.contains(&middle));
        }
    }

    #[test]
    fn what_the_kernel_would_not_say_the_end_of_holds_until_the_next_process() {
        let (three, mut spans) = (Three::new(), Spans::new(None, false, "process".to_owned()));
        spans.ends.keeps_at_most(0);
        let last = three.pids[2];
        spans.line(last);
        assert!(spans.holds(last));
        spans.fork(three.pids[0]);
        assert!(!spans.holds(last));
    }

    #[test]
    fn a_line_that_rests_on_other_programs_holds_until_the_next_process() {
        let (three, mut spans) = (Three::new(), Spans::new(None, true, "process".to_owned()));
        let [top, _, last] = three.pids;
        // Nobody said how the first one began, as it is with an orphan.
        assert!(spans.line(last).root.is_none());
        spans.fork(top);
        assert!(!spans.holds(last));
        spans.begins(top);
        assert!(spans.line(last).root.is_some());
        // A process that takes in orphans is above it now.
        spans.reaps(three.pids[1]);
        assert!(!spans.holds(last));
    }

    #[test]
    fn a_program_that_is_asked_for_is_looked_for_each_time() {
        let (three, mut spans) = (Three::new(), Spans::new(None, true, "process".to_owned()));
        let [top, middle, last] = three.pids;
        spans.begins(top);
        assert_eq!(spans.line(last).root.map(|(who, _)| who), Some(top));
        spans.exec(middle);
        assert_eq!(spans.line(last).root.map(|(who, _)| who), Some(top), "the kernel has not started it");
        assert!(!spans.holds(last));
        // The place where its stack began was another one before.
        spans.programs.get_mut(&middle).unwrap().stack += 1;
        assert_eq!(spans.line(last).root.map(|(who, _)| who), Some(middle));
        assert!(spans.holds(last));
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
