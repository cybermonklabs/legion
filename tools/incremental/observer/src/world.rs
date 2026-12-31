//! What the work used, gathered call by call.
//!
//! Five rules hold the record together:
//! 1. An answer is taken at the first question, before the call runs. What the work does to the path later does not change
//!    what it was told.
//! 2. What a unit made itself is no input of that unit. For every other unit of the process it is one, like any file.
//! 3. So the answers about a path have versions. Where the work makes or changes a path, the answers until then are closed,
//!    also the list of names of its directory, and whoever asks after that gets new ones. Where somebody else changed it,
//!    that is found when another unit asks, or at the end.
//! 4. The content of a file is asked for at the question and read later, while its stamp shows that nothing wrote to it. A
//!    write of the work reads it first.
//! 5. When a unit has ended, every answer that it got is asked again. One that moved, and that the work did not move, is a
//!    gap; so is every call whose effect is not known here. A gap that nobody accepted makes the record incomplete.

use crate::accept;
use crate::answer::{self, Stamp, Stands};
use crate::cache::Cache;
use crate::guard::Guard;
use crate::mem::Whose;
use crate::own::{Doer, Owned, Owner, below, join, split, ups};
use crate::span::{By, FILE, GONE, Gap, Item, LINK, Mark, NAMES, READ, RUN, SHARED, Spans, UNKNOWN, WRITE, right};
use crate::{Ask, Digest, Fact, Got, Seen, Settings, Way, mem, net};
use libc::*;
use std::borrow::Cow;
use std::cell::Cell;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::ffi::OsString;
use std::net::{IpAddr, SocketAddr, SocketAddrV6};
use std::path::{Path, PathBuf};
use std::sync::atomic::{AtomicBool, AtomicI32, AtomicU64, AtomicUsize, Ordering::*};
use std::sync::{Mutex, MutexGuard, OnceLock};
use std::time::{SystemTime, UNIX_EPOCH};

const EMPTY: u64 = AT_EMPTY_PATH as u64;
const RESOLVE_IN_ROOT: u64 = 0x10;
/// The first port that everybody may take.
const FIRST_FREE_PORT: &[u8] = b"/proc/sys/net/ipv4/ip_unprivileged_port_start";
/// Why a socket gets no port where the kernel is to pick one.
const NO_PORT: &str = "the kernel had no port left for it, or somebody else listens at the one that it had";
/// Why a call to the work's own server can fail all the same.
const FEW_PORTS: &str = "this network has so many sockets that the kernel can have no port left for the work's own end";
/// A call that stopped.
#[derive(Clone, Copy)]
pub struct Call {
    /// The thread that made it.
    pub tid: i32,
    /// Its number.
    pub nr: i32,
    /// Which set of numbers it belongs to.
    pub arch: u32,
    /// Its arguments.
    pub args: [u64; 6],
}

/// What was asked about one version of a path. A right has versions of its own: a write leaves it as it is.
#[derive(Default)]
struct Answers {
    path: Vec<u8>,
    /// Which right it is about, or 0, and whether the work has it.
    right: u8,
    may: Option<Got>,
    /// Its content, or what is at the end of it where that is no file. `None` while nobody asked, or while the content is
    /// not read yet and only `stamp` stands for it.
    file: Option<Got>,
    /// The path leads through a link into what each process has of its own, so that what the recorder sees there is not what
    /// the work saw.
    is_by_way_of_proc: bool,
    /// Where it points, or what is at the path itself.
    link: Option<Got>,
    /// The stamp that the link had right before that, and whether the next one that comes there has another.
    link_at: Option<(Stamp, bool)>,
    /// A call of the work that gives the file another stamp and leaves what it holds is on its way ([`Move`]). Until it is over, only the
    /// time of the last write says something, and what the file holds was read before.
    may_move: bool,
    /// The stamp is from after such a call. So what the file holds has to be the same once more, and then the stamp stands for it.
    is_restamped: bool,
    /// Its names with what each is, as they were at the listing.
    names: Option<Vec<(Vec<u8>, u32)>>,
    /// The stamp that the directory had right before that, where it says whether a name came or went since.
    names_at: Option<Stamp>,
    /// The stamp that the file had at the question, and its mode.
    stamp: Option<(Stamp, u32)>,
    /// What the file held at the question, where the stamp does not stand for that: somebody can be in the
    /// middle of a write, or the next change can have the same time.
    held: Option<Result<String, i32>>,
    /// When the read was over that gave `held`, in milliseconds since 1970, where nobody can tell who writes to the file. What it holds
    /// then stands for the stamp once a later read gives the same.
    first: Option<i64>,
    /// The work changed the path after these answers, so they are not asked again.
    closed: bool,
    /// Which span asked last.
    by: usize,
    /// Somebody who is not the work changed the path while these answers were open.
    moved: bool,
    /// The names that came or went after the listing while it was open. Those of the work itself did so in the moment in
    /// which it was listed.
    strayed: Vec<Vec<u8>>,
}

#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
enum Peer {
    Unix(Vec<u8>),
    Abstract(Vec<u8>),
    Inet(SocketAddr),
}

/// A port that the work has or had, at this address, and the span that has it.
struct OwnPort {
    ip: IpAddr,
    /// A socket for every address of IPv6 need not be one for those of IPv4.
    only_six: bool,
    by: usize,
}

/// A call that asks for an address, with what has to be known before it: its thread can be gone when the kernel has made it.
#[derive(Clone)]
pub struct Asks {
    call: Call,
    /// `None` for a socket that has none yet and listens. The kernel picks one for it.
    peer: Option<Peer>,
    /// Whose call it is.
    by: usize,
    /// Whether the thread has the network that the recorder has.
    is_ours: Result<bool, i32>,
    /// Whether the machine's setting keeps this port from the thread. Then the setting is in the record.
    is_low: bool,
}

impl Asks {
    pub fn call(&self) -> &Call {
        &self.call
    }
}

struct State {
    spans: Spans,
    answers: Vec<Answers>,
    /// The open version of each path, and of each right that was asked for there ([`key`]).
    places: HashMap<Vec<u8>, usize>,
    /// The places of each file and link that somebody asked for, by its device and its inode.
    by_file: HashMap<(u64, u64), Vec<usize>>,
    owned: Owned,
    /// The work's own addresses, ports and sockets, each with the span that made it.
    bound: BTreeMap<Peer, usize>,
    own_ports: HashMap<(i32, u16), Vec<OwnPort>>,
    own_sockets: HashMap<u64, usize>,
    /// The addresses that the work gave its sockets.
    addresses: HashMap<u64, Peer>,
    /// The work's sockets of IPv6, each with whether it takes nothing of IPv4.
    only_six: HashMap<u64, bool>,
    /// The calls that ask for an address, by their threads, from the read of the call until [`World::awaits`].
    asks: HashMap<i32, Asks>,
    /// Whether the one look came that only the recorder knows of.
    canary: bool,
    /// Whether the work ever made a netlink socket.
    has_netlink: bool,
    /// The processes that set a timer. Its signal ends a wait.
    timers: HashSet<i32>,
}

/// What one watched process used.
pub struct World {
    settings: Settings,
    /// The value of each variable as the work was given it.
    given: BTreeMap<String, Got>,
    /// All variables of the work's first program, each as `NAME=value`.
    born: HashSet<Vec<u8>>,
    /// What says where a place is, by the name of the place: the root by its whole path, and what the client told of others.
    places: Mutex<Vec<(String, Vec<u8>)>>,
    st: Mutex<State>,
    cache: Mutex<Cache>,
    /// The files that were read, until the client takes them.
    read: Mutex<Vec<Digest>>,
    mark: Option<Mark>,
    /// How many calls stopped.
    pub calls: AtomicU64,
    /// How many of them asked something that was not asked before.
    pub first: AtomicU64,
    /// Keeps each call of a process that a signal could end for good. Only a kernel that holds the calls needs one.
    pub guard: OnceLock<Guard>,
    /// Whether some process of the work took rights from itself that the client has.
    gave_away: AtomicBool,
    /// The first process of the work, once it is there ([`World::begins`]).
    starter: AtomicI32,
    /// The calls that give a file another stamp and may not have been made yet.
    moves: Mutex<Vec<Move>>,
    /// How many they are. Mostly there is none, and then no call and no look waits for the list.
    moving: AtomicUsize,
    /// How many such calls ever came.
    moved: AtomicUsize,
}

/// A call of the work that gives a file or a link another stamp and leaves what is there, such as another name for it. The next call of
/// its thread says that this one was made or refused.
#[derive(Clone, Copy)]
struct Move {
    tid: i32,
    /// The stamp right before it.
    from: Stamp,
    /// Whether another such call for the same file was on its way meanwhile. Then a new stamp can come from that one.
    is_beside: bool,
}

impl Move {
    fn is_of(&self, file: Stamp) -> bool {
        (self.from.dev, self.from.ino) == (file.dev, file.ino)
    }
}

impl World {
    /// A world for one process, under what the client said. `name` tells its shared lists from another process's.
    pub fn new(settings: Settings, env: &[(String, OsString)], name: String) -> Self {
        let by_family = settings.accepted.iter().any(|one| one == crate::PLUG_IN);
        let value = |name: &String| match env.iter().find(|(other, _)| other == name) {
            None => Got::Absent,
            Some((_, value)) => value.clone().into_string().map_or(Got::Unknown, Got::Found),
        };
        let given = settings.variables.iter().map(|name| (name.clone(), value(name))).collect();
        let born = env.iter().map(|(name, value)| [name.as_bytes(), b"=", value.as_encoded_bytes()].concat()).collect();
        let root = settings.root.as_os_str().as_encoded_bytes();
        let roots = [Some(root.to_vec()), mem::realpath(root)].into_iter().flatten().filter(|root| !root.is_empty());
        let places = roots.map(|root| (String::new(), root)).collect();
        let state = State {
            spans: Spans::new(settings.mark.as_deref(), by_family, name),
            answers: Vec::new(),
            places: HashMap::new(),
            by_file: HashMap::new(),
            owned: Owned::default(),
            bound: BTreeMap::new(),
            own_ports: HashMap::new(),
            own_sockets: HashMap::new(),
            addresses: HashMap::new(),
            only_six: HashMap::new(),
            asks: HashMap::new(),
            canary: false,
            has_netlink: false,
            timers: HashSet::new(),
        };
        Self {
            mark: settings.mark.as_deref().map(Mark::new),
            st: Mutex::new(state),
            cache: Mutex::new(
                Cache::open(settings.cache.as_deref(), settings.known.clone()).with_once(settings.once.clone()),
            ),
            read: Mutex::default(),
            settings,
            given,
            born,
            places: Mutex::new(places),
            calls: AtomicU64::new(0),
            first: AtomicU64::new(0),
            guard: OnceLock::new(),
            gave_away: AtomicBool::new(false),
            starter: AtomicI32::new(0),
            moves: Mutex::default(),
            moving: AtomicUsize::new(0),
            moved: AtomicUsize::new(0),
        }
    }

    /// The first process of the work is there.
    pub fn begins(&self, first: i32) {
        self.starter.store(first, SeqCst);
        self.state().spans.begins(first);
    }

    /// A thread that failed wrote that into the record ([`World::take`]), so what it held is still good to read.
    fn state(&self) -> MutexGuard<'_, State> {
        self.st.lock().unwrap_or_else(|held| held.into_inner())
    }

    fn digests(&self) -> MutexGuard<'_, Cache> {
        self.cache.lock().unwrap_or_else(|held| held.into_inner())
    }

    /// The kernel said that no process of the work is left.
    pub fn is_over(&self) {
        self.state().spans.is_over();
    }

    /// Every process of the work that was ever seen.
    pub fn known(&self) -> Vec<i32> {
        self.state().spans.known()
    }

    /// Writes the digests that this run found, for the next one.
    pub fn save(&self) -> std::io::Result<()> {
        self.digests().save()
    }

    /// Notes the variables that the work is given and the facts of the machine that it is born with.
    ///
    /// No recorder sees which variable was read, so every given one counts for every unit of the process; and a variable
    /// that the process has and that nobody named is a gap.
    pub fn given(&self, env: &[(String, OsString)]) {
        let spans = &mut self.state().spans;
        for name in &self.settings.variables {
            spans.note(SHARED, Item::Variable(name.clone()), UNKNOWN);
        }
        for (name, _) in env {
            if name != crate::MARK && !self.settings.variables.contains(name) {
                let what = format!("{name}: the work is given it, and nobody said that it is given");
                spans.gap(SHARED, "variable", b"", what);
            }
        }
        // A process is born with these, and the calls that ask for them bring nothing in, so they never stop.
        for what in ["identity", "limits", "terminal"] {
            spans.note(SHARED, Item::Host(what.into()), UNKNOWN);
        }
    }

    /// Notes something that the recorder itself could not do. It belongs to no unit, so it counts for all of them.
    pub fn blind(&self, what: String) {
        self.state().spans.gap(SHARED, "recorder", b"", what);
    }

    fn gap(&self, tid: i32, kind: &'static str, what: String) {
        self.gap_at(tid, kind, b"", what);
    }

    /// Notes what was not seen of a path.
    fn gap_at(&self, tid: i32, kind: &'static str, path: &[u8], what: impl Into<String>) {
        let mut state = self.state();
        let target = state.spans.target(tid);
        state.spans.gap(target, kind, path, what.into());
    }

    /// Notes a fact of the machine, with what it is now: it can be another one before the work is done.
    fn host(&self, tid: i32, what: impl Into<Cow<'static, str>>) {
        let target = self.state().spans.target(tid);
        self.host_of(target, what.into());
    }

    fn host_of(&self, target: usize, what: Cow<'static, str>) {
        let mut state = self.state();
        // Which processors there are stays the same, and that question takes long where they are many.
        let is_steady = what == "processors" || self.accepts("host", &what);
        let is_known = state.spans.targets[target].hosts.contains_key(&what);
        state.spans.note(target, Item::Host(what.clone()), UNKNOWN);
        if !is_steady && !is_known {
            let now = answer::host(&what);
            state.spans.targets[target].hosts.insert(what, Some(now));
        }
    }

    /// The work named this path by a whole path, or asked for the directory that it is in. Where it leads below the root,
    /// the work can know where the root is: a result of it holds in that checkout alone ([`Ask::Place`]). The client decides
    /// what follows from that, and is told which program it was ([`Item::Root`]): a tool that makes whole paths of its own
    /// tells it nothing. What the first process does before its program starts is the recorder's start, not the work's:
    /// the path of the program that the client gave, and the directories of `PATH` where it is looked for. The client's
    /// identity of the work holds those. Where the kernel does not say whether the program started, it counts.
    fn whole(&self, tid: i32, path: &[u8]) {
        if !below(path, self.settings.root.as_os_str().as_encoded_bytes()) {
            return;
        }
        if tid == self.starter.load(SeqCst) && mem::is_forked_without_exec(tid) == Some(true) {
            return;
        }
        let program = String::from_utf8_lossy(&mem::exe(tid)).into_owned();
        // By nobody: a use that only listed programs made can be left out of the record ([`crate::Watched::used_by`]), and
        // a whole path says where the work is whichever program named it.
        let mut state = self.state();
        let target = state.spans.target(tid);
        state.spans.note(target, Item::Root(program), UNKNOWN);
    }

    /// Takes what says where the places beside the root are.
    pub fn places(&self, named: Vec<(String, Vec<u8>)>) {
        self.places.lock().unwrap_or_else(|held| held.into_inner()).extend(named);
    }

    /// The places of which this text says where they are.
    fn told_by(&self, text: &[u8]) -> BTreeSet<String> {
        let places = self.places.lock().unwrap_or_else(|held| held.into_inner());
        let is_in = |(_, at): &&(String, Vec<u8>)| !at.is_empty() && text.windows(at.len()).any(|part| part == at);
        places.iter().filter(is_in).map(|(name, _)| name.clone()).collect()
    }

    /// The program at this path is started with these variables. Whoever starts it knows them, and so does the program. The
    /// client's own are no news: it has a question for each already. What the others say of a place is asked once the places
    /// are known. Where one of them says where the root is, both programs know it.
    fn hands(&self, tid: i32, path: &[u8], at: u64) {
        let both = std::cell::LazyCell::new(|| {
            let gives = String::from_utf8_lossy(&mem::exe(tid)).into_owned();
            [Some(gives), self.runs_as(tid, path)].into_iter().flatten().collect::<Vec<String>>()
        });
        let mut handed = Vec::new();
        match mem::variables(tid, at) {
            Ok(all) => {
                for text in all.into_iter().filter(|one| !self.born.contains(one)) {
                    if self.told_by(&text).contains("") {
                        let name = name_in(&text);
                        handed.extend(both.iter().map(|program| Item::RootIn(name.clone(), program.clone())));
                    }
                    handed.push(Item::Handed(text));
                }
            }
            // Nobody can tell what it hands on.
            Err(_) => handed.extend(both.iter().cloned().map(Item::Root)),
        }
        let mut state = self.state();
        let target = state.spans.target(tid);
        for one in handed {
            state.spans.note(target, one, UNKNOWN);
        }
    }

    /// The real path of the program that runs where the file at this path is started, for a script that of its interpreter. It is
    /// empty where nobody can tell, and there is none where no file is there to start.
    fn runs_as(&self, tid: i32, path: &[u8]) -> Option<String> {
        let mut at = path.to_vec();
        for step in 0..6 {
            let Some(head) = mem::head(&at) else { return (step > 0).then(String::new) };
            let words = head.strip_prefix(b"#!").and_then(|line| line.split(|byte| *byte == b'\n').next());
            let Some(word) =
                words.and_then(|line| line.split(|byte| b" \t".contains(byte)).find(|word| !word.is_empty()))
            else {
                return Some(
                    mem::realpath(&at).map_or_else(String::new, |real| String::from_utf8_lossy(&real).into_owned()),
                );
            };
            let Some(next) = self.named_by(tid, word) else { break };
            at = next;
        }
        Some(String::new())
    }
}

impl State {
    /// The work has this port, under this protocol.
    fn has_port(&mut self, port: (i32, u16), own: OwnPort) {
        let had = self.own_ports.entry(port).or_default();
        had.retain(|one| one.ip != own.ip);
        had.push(own);
    }

    /// Whose the answer to a question of this kind about a path is.
    fn owner(&self, path: &[u8], kind: u8, target: usize) -> Owner {
        self.owned.owner(path, kind, target, &|by| self.spans.is_own(by, target))
    }

    /// Who a thread is: whose use it is what it does, and which program it runs. `None` where it ended before the kernel made
    /// its call, so that it did nothing.
    fn doer(&mut self, tid: i32) -> Option<Doer> {
        let span = self.spans.target(tid);
        (span != GONE).then(|| Doer { span, program: self.spans.program(tid) })
    }

    /// A program uses what the span itself did at a path. No question says so, but the look has to be known
    /// ([`World::looked_at`]), and also that another program did it ([`World::used_by`]).
    fn use_own(&mut self, path: &[u8], who: Doer) {
        if !self.spans.tells_programs() {
            return;
        }
        self.spans.looks_at_own(who.span, path);
        if who.program == UNKNOWN || !self.owned.is_only_of(path, who.program) {
            self.spans.cross(who.span, path, who.program);
        }
    }

    /// The open version of a path, or of the right that a question of this kind is about.
    fn place(&mut self, path: &[u8], kind: u8) -> usize {
        let key = key(path, kind);
        if let Some(place) = self.places.get(&*key) {
            return *place;
        }
        let right = if right(kind).is_some() { kind } else { 0 };
        self.answers.push(Answers { path: path.to_vec(), right, ..Answers::default() });
        self.places.insert(key.into_owned(), self.answers.len() - 1);
        self.answers.len() - 1
    }

    /// The names in these directories that this span itself made or took away, before the listing or after it.
    fn own_names(&self, dirs: &HashSet<&[u8]>, target: usize) -> HashMap<Vec<u8>, Vec<Vec<u8>>> {
        self.owned.names(dirs, &|by| self.spans.is_own(by, target))
    }

    /// The names that came to a directory or went from it since its listing. `there` is what is at its end now.
    fn strayed(had: &Answers, there: &There) -> Vec<Vec<u8>> {
        let Some(names) = &had.names else { return Vec::new() };
        // A name that came or went would have moved the time of the directory.
        if had.names_at.is_some() && there.as_ref().ok().map(answer::stamp) == had.names_at {
            return Vec::new();
        }
        let mut now = answer::names(&had.path).unwrap_or_default();
        now.sort_unstable();
        let not_in = |one: &[(Vec<u8>, u32)], other: &[(Vec<u8>, u32)]| -> Vec<Vec<u8>> {
            one.iter().filter(|name| other.binary_search(name).is_err()).map(|(name, _)| name.clone()).collect()
        };
        [not_in(names, &now), not_in(&now, names)].concat()
    }
}

impl Answers {
    /// A call of the work that gave the file another stamp is over, so this is its stamp from now on. Not if somebody else did more to it.
    fn restamp(&mut self) {
        let Some((was, mode)) = self.stamp.filter(|_| self.may_move && !self.closed) else { return };
        let Ok(there) = answer::stat(&self.path, true) else { return };
        let now = answer::stamp(&there);
        if is_written_as(now, was) && there.st_mode == mode {
            (self.stamp, self.may_move, self.is_restamped) = (Some((now, mode)), false, true);
        }
    }

    /// Whether anybody asked what is at the end of the path, and not only what is at the path itself. To look there goes through each
    /// link on the way, which can wait for the host ([`answer::stat`]).
    fn has_end(&self) -> bool {
        self.file.is_some() || self.stamp.is_some() || self.names.is_some()
    }

    /// Takes the names that are in the directory, as `names` reads them.
    fn list(&mut self, names: impl FnOnce(&[u8]) -> Result<Vec<(Vec<u8>, u32)>, i32>) -> Result<(), i32> {
        let read = || names(&self.path);
        let (names, stamp) = match answer::stat(&self.path, true) {
            Ok(there) => answer::read_for(&self.path, answer::stamp(&there), read),
            Err(_) => (read(), None),
        };
        // gVisor asks another program for its files, and says nothing of when that tells it.
        self.names_at = stamp.filter(|_| crate::notify::works() && !answer::is_made_up(&self.path));
        let mut names = names?;
        names.sort_unstable();
        self.names = Some(names);
        Ok(())
    }
}

/// What is asked about a path, where this version of it has no answer yet. It gives back what it could not see.
type Look<'a> = &'a dyn Fn(&World, &mut Answers) -> Option<(&'static str, String)>;

impl World {
    /// Asks one question about a path, for the unit whose thread this is. Gives whether it is a new one for that unit.
    fn ask(&self, tid: i32, path: &[u8], kind: u8, look: Look) -> bool {
        let mut state = self.state();
        let Some(who) = state.doer(tid) else { return false };
        let target = who.span;
        if self.gave_away.load(Relaxed) && mem::may_less(tid) {
            let what = "a process that took rights from itself asked for a path, and the client has these rights";
            state.spans.gap(target, "identity", b"", what.to_owned());
        }
        let known = state.places.get(&*key(path, kind)).copied();
        if let Some(place) = known
            && state.spans.has_with(target, &Item::Path(place, kind), who.program)
            // What was shared until now is in records already, and nobody looks at it again at the end of a unit.
            && !(state.spans.is_given(target) && self.is_another_now(&mut state, place))
        {
            return false;
        }
        match state.owner(path, kind, target) {
            Owner::Own if kind != NAMES => {
                state.use_own(path, who);
                drop(state);
                self.links_to(tid, path, kind);
                return false;
            }
            Owner::Own if state.owned.is_alone_in(path, target) => {
                state.use_own(path, who);
                state.spans.targets[target].own_listed.insert(path.to_vec());
                drop(state);
                self.links_to(tid, path, kind);
                return false;
            }
            Owner::Via(to) => {
                drop(state);
                self.links_to(tid, path, kind);
                return self.ask(tid, &to, kind, look);
            }
            Owner::Own | Owner::Outside => {}
        }
        // What another span was told before can be another answer now.
        if let Some(place) = known
            && state.answers[place].by != target
            && !state.answers[place].closed
        {
            self.is_another_now(&mut state, place);
        }
        self.first.fetch_add(1, Relaxed);
        let place = state.place(path, kind);
        state.answers[place].by = target;
        let gap = look(self, &mut state.answers[place]);
        let had = &state.answers[place];
        for at in [had.stamp.map(|(at, _)| at), had.link_at.map(|(at, _)| at)].into_iter().flatten() {
            let same = state.by_file.entry((at.dev, at.ino)).or_default();
            if !same.contains(&place) {
                same.push(place);
            }
        }
        state.spans.note(target, Item::Path(place, kind), who.program);
        if let Some((kind, what)) = gap {
            state.spans.gap(target, kind, path, what);
        }
        drop(state);
        self.links_to(tid, path, kind);
        true
    }

    /// Asks where each link on the way to a path leads. Elsewhere there can be the same as here, and yet the unit makes something
    /// there itself, before this look or after it, and sees that then.
    fn links_to(&self, tid: i32, path: &[u8], kind: u8) {
        // Where a link of `/proc` leads is of one process (`self`, `cwd`, a descriptor), so no other start can ask for it.
        for at in answer::links(path, kind != LINK).iter().filter(|at| !at.starts_with(b"/proc/")) {
            self.look_at(tid, at);
        }
    }

    /// Asks what is at the end of a path and what is in it.
    ///
    /// A look at a file tells its time and its size too, and go, git, make and Python take old content for granted where
    /// those are the ones they know, with no read at all. So the content stands for the look.
    fn look(&self, tid: i32, path: &[u8]) {
        self.look_with(tid, path, None);
    }

    /// The same, where somebody has just looked at the path and found no link, with how many calls had given a file another stamp by then
    /// ([`World::moved`]). One that came since then did not find this answer, so then that look says nothing. Nor does it where one was on
    /// its way.
    fn look_with(&self, tid: i32, path: &[u8], there: Option<(Option<usize>, stat64)>) {
        let is_shut = Cell::new(false);
        self.ask(tid, path, FILE, &|_, had| {
            if had.file.is_some() || had.stamp.is_some() {
                return by_way_of_proc(had.is_by_way_of_proc); // for each unit that asks
            }
            let (moves, there) = match &there {
                Some((Some(moved), there)) if *moved == self.moved.load(SeqCst) => (Vec::new(), Ok(*there)),
                _ => (self.moves_now(), answer::stat(&had.path, true)),
            };
            is_shut.set(there.as_ref().is_err_and(|error| *error == EACCES));
            match &there {
                // Another stamp can come from that call then, so what it holds says whether it is the same, and not the stamp.
                Ok(found) if found.st_mode & S_IFMT == S_IFREG && is_moving(&moves, answer::stamp(found)) => {
                    had.may_move = true;
                    had.stamp = Some((answer::stamp(found), found.st_mode));
                    had.file = Some(answer::file(&had.path, &there));
                }
                // What the kernel makes up has no stamp that says anything, so it is read at once.
                Ok(found) if found.st_mode & S_IFMT == S_IFREG && !answer::is_on_made_up(&had.path, found) => {
                    // A write within one tick of the clock would not move the stamp. So where the content has only just
                    // changed, the work waits here until that tick is over, and from then on the stamp tells of each write that
                    // begins. One that began before goes on behind the stamp, so who writes is asked after that.
                    let found = match answer::stamp(found).ctime {
                        changed if mem::tick_is_over(changed) => Some(*found),
                        _ => steady(&had.path, *found),
                    };
                    match found {
                        Some(there) => {
                            had.stamp = Some((answer::stamp(&there), there.st_mode));
                            // The clock of another machine can be behind this one, so there the content itself has to tell.
                            let tells = mem::tells(&had.path, answer::stamp(&there).ctime);
                            match answer::stands(&had.path, &there) {
                                Stands::Yes if tells => {}
                                Stands::Untold if tells => self.look_once_more(had, &there),
                                _ => had.held = Some(answer::digest_at(&had.path)),
                            }
                        }
                        None => had.file = Some(Got::Unknown),
                    }
                }
                _ => had.file = Some(answer::file(&had.path, &there)),
            }
            had.is_by_way_of_proc = is_by_way_of_proc(&had.path, &there, true);
            by_way_of_proc(had.is_by_way_of_proc)
        });
        // A file that may not be read has the same answer as one that nobody gets to.
        if is_shut.get() {
            self.right(tid, split(path).0, RUN);
        }
    }

    /// Reads a file for which nobody can tell who writes to it, unless that was done twice before for this stamp. Where a read long enough
    /// before gave the same, the stamp stands for it from now on, as for any other file.
    fn look_once_more(&self, had: &mut Answers, there: &stat64) {
        let stamp = answer::stamp(there);
        if self.digests().get(&stamp).is_some() {
            return;
        }
        let now = || SystemTime::now().duration_since(UNIX_EPOCH).map_or(0, |now| now.as_millis() as i64);
        let began = now();
        let (sum, tells) = answer::read_for(&had.path, stamp, || answer::digest_at(&had.path));
        let over = now();
        let is_done = tells.is_some() && !mem::can_go_on(stamp.ctime, stamp.size);
        if let Ok(sum) = &sum
            && is_done
            && self.digests().is_the_same_again(&stamp, sum, began)
            && answer::stat(&had.path, true).is_ok_and(|there| answer::stamp(&there) == stamp)
        {
            self.note(&had.path, stamp, there.st_mode, sum, None);
            return;
        }
        (had.held, had.first) = (Some(sum), Some(over));
    }

    /// Keeps this digest for the stamp of the file, and gives it to the client. `first` is as in [`Digest::first`].
    fn note(&self, path: &[u8], stamp: Stamp, mode: u32, sum: &str, first: Option<i64>) {
        let is_new = match first {
            None => {
                self.digests().note(stamp, sum);
                true
            }
            Some(at) => self.digests().note_once(stamp, sum, at),
        };
        if is_new {
            let content = if answer::runs(mode) { format!("{sum} x") } else { sum.to_owned() };
            let digest = Digest { path: answer::path(path), stamp, mode, content, first };
            self.read.lock().unwrap_or_else(|held| held.into_inner()).push(digest);
        }
    }

    /// The call needs this right for what is at a path, so it is asked whether the work has it. The content of a file says
    /// that it may be read, and neither who may write to it nor who may run it.
    fn right(&self, tid: i32, path: &[u8], kind: u8) {
        self.ask(tid, path, kind, &|_, had| {
            if had.may.is_none() {
                had.may = Some(answer::may(&had.path, right(kind).unwrap_or_default()));
            }
            None
        });
    }

    /// The same for what was looked at. Where nothing is there, or for the read of a file, that look has the answer.
    fn right_at(&self, tid: i32, path: &[u8], kind: u8) {
        let mut state = self.state();
        let target = state.spans.target(tid);
        let is_asked = |place: &usize| state.spans.targets[target].has(&Item::Path(*place, kind));
        let is_asked = state.places.get(&*key(path, kind)).is_some_and(is_asked);
        // Only a file that is there has a stamp for its content.
        let is_file = state.places.get(path).is_some_and(|place| state.answers[*place].stamp.is_some());
        drop(state);
        let needs_it = || answer::stat(path, true).is_ok_and(|there| kind != READ || there.st_mode & S_IFMT != S_IFREG);
        if is_asked || is_file && kind != READ || !is_file && needs_it() {
            self.right(tid, path, kind);
        }
    }

    /// A name comes to the directory of a path or goes from it. Also where that directory is missing, which the look at
    /// the path does not tell.
    fn right_beside(&self, tid: i32, path: &[u8]) {
        self.right(tid, split(path).0, WRITE);
    }

    /// The call says itself who may do what at a path from now on, so what was asked until now is asked no more, and what
    /// is asked after it is no input. The kernel lets only the owner and root do that.
    fn sets_rights(&self, tid: i32, path: &[u8]) {
        let Ok(there) = answer::stat(path, true) else { return };
        let end = mem::realpath(path).unwrap_or_else(|| path.to_vec());
        let me = unsafe { geteuid() };
        let mut state = self.state();
        let target = state.spans.target(tid);
        for name in [path, &end] {
            self.close_rights(&mut state, name);
            if me == 0 || there.st_uid == me {
                state.owned.sets_rights(name, target, answer::stamp(&there));
            }
        }
    }

    /// Asks what is at a path itself, not following a link at its end.
    fn look_at(&self, tid: i32, path: &[u8]) {
        let file = Cell::new(None);
        let is_new = self.ask(tid, path, LINK, &|_, had| {
            let (moved, moves) = (self.moved.load(SeqCst), self.moves_now());
            let there = answer::stat(&had.path, false);
            if had.link.is_none() {
                let still = there.as_ref().ok().filter(|there| !is_moving(&moves, answer::stamp(there)));
                had.link_at = still.and_then(|there| link_at(&had.path, there));
                had.link = Some(answer::link(&had.path, &there));
            }
            let is_file = there.is_ok_and(|there| there.st_mode & S_IFMT == S_IFREG);
            file.set(there.ok().filter(|_| is_file).map(|there| (moves.is_empty().then_some(moved), there)));
            // The look at the content of a file tells it too.
            by_way_of_proc(!is_file && is_by_way_of_proc(&had.path, &there, false))
        });
        // The look told the file's time and size as well, and its content stands for those.
        if is_new && let Some(there) = file.take() {
            self.look_with(tid, path, Some(there));
        }
    }

    /// The work opens what is at a path.
    fn content(&self, tid: i32, path: &[u8]) {
        self.look(tid, path);
        // What was asked says already that it is a file.
        let state = self.state();
        if state.places.get(path).is_some_and(|place| state.answers[*place].stamp.is_some()) {
            return;
        }
        drop(state);
        let is_known = |there: &stat64| match there.st_mode & S_IFMT {
            S_IFREG | S_IFDIR => true,
            S_IFCHR => KNOWN_DEVICES.iter().any(|one| below(path, one)),
            _ => false,
        };
        if answer::stat(path, true).is_ok_and(|there| !is_known(&there)) && !self.is_own(tid, path) {
            self.gap_at(tid, "device", path, "what it gives is not in the record");
        }
    }

    /// The work lists a directory.
    fn names(&self, tid: i32, dir: &[u8]) {
        self.ask(tid, dir, NAMES, &|_, had| {
            if had.names.is_some() {
                return None;
            }
            had.list(answer::names).err().map(|error| ("unreadable", format!("error {error} at its listing")))
        });
    }

    /// Whether an answer about a path is another one now, though the work did not change it. Then these answers are closed.
    fn is_another_now(&self, state: &mut State, place: usize) -> bool {
        let had = &mut state.answers[place];
        if let (Some(right), Some(may)) = (right(had.right), &had.may) {
            had.moved |= *may != answer::may(&had.path, right);
            let is_another = had.moved;
            if is_another {
                self.close_one(state, place);
            }
            return is_another;
        }
        let there = if had.has_end() { answer::stat(&had.path, true) } else { Err(ENOENT) };
        let is_same = match (&had.file, had.stamp) {
            (Some(got), _) => is_same_file(had, got, &there),
            (None, Some((was, mode))) => {
                there.as_ref().is_ok_and(|there| answer::stamp(there) == was && there.st_mode == mode)
            }
            (None, None) => true,
        };
        let is_same_link = had.link.is_none() || is_same_link(had, &answer::stat(&had.path, false));
        had.moved |= !is_same || !is_same_link;
        had.strayed = State::strayed(had, &there);
        let is_another = had.moved || !had.strayed.is_empty();
        if is_another {
            self.close_one(state, place);
        }
        is_another
    }

    /// A name is about to come to the directory of a path or to go from it: who lists that from now on gets other names.
    fn close_listing(&self, state: &mut State, path: &[u8]) {
        let dir = split(path).0.to_vec();
        for dir in [state.owned.real_dir(&dir), dir] {
            if let Some(place) = state.places.get(&dir).copied()
                && state.answers[place].names.is_some()
                && !self.is_another_now(state, place)
            {
                self.close_one(state, place);
            }
        }
    }

    fn is_own(&self, tid: i32, path: &[u8]) -> bool {
        let mut state = self.state();
        let target = state.spans.target(tid);
        matches!(state.owner(path, FILE, target), Owner::Own)
    }

    /// Whether the span made what is at a path where nothing was before, so that nobody else can have a hold on it. What it
    /// only wrote to was there before.
    fn is_new(&self, tid: i32, path: &[u8]) -> bool {
        let mut state = self.state();
        let target = state.spans.target(tid);
        state.owned.is_new(path, &|by| state.spans.is_own(by, target))
    }

    /// Reads the content that a question left open, where the file is still the one that the work got.
    fn settle(&self, had: &mut Answers) {
        self.settle_with(had, None);
    }

    /// The same, with what is at the end of the path now, where somebody has just looked.
    fn settle_with(&self, had: &mut Answers, now: Option<&There>) {
        let (Some((was, mode)), None) = (had.stamp, &had.file) else {
            return;
        };
        let is_same = || answer::stat(&had.path, true).is_ok_and(|there| answer::stamp(&there) == was);
        // A look that somebody made just now says the same.
        let is_known_same =
            || now.map_or_else(is_same, |there| there.as_ref().is_ok_and(|it| answer::stamp(it) == was));
        let content = |sum: &str| if answer::runs(mode) { format!("{sum} x") } else { sum.to_owned() };
        let held = &had.held;
        let known = if held.is_none() { self.digests().get(&was).map(|sum| content(sum)) } else { None };
        // A stamp never goes back, so one that is still the stamp of the question says that nothing wrote to the file until now.
        had.file = Some(match known {
            Some(known) if is_known_same() => Got::Found(known),
            Some(_) => Got::Unknown,
            None => match answer::read_for(&had.path, was, || answer::hash(&had.path)) {
                // Somebody wrote to it behind the stamp, and the work read it before that, after it or in the middle.
                (now, _) if held.as_ref().is_some_and(|before| *before != now) => Got::Unknown,
                (Ok(sum), stamp) if is_same() => {
                    if let Some(stamp) = stamp.filter(|_| held.is_none() || had.first.is_some()) {
                        self.note(&had.path, stamp, mode, &sum, had.first);
                    }
                    Got::Found(content(&sum))
                }
                // Where the stamp is another one now, it may be that the work could read it.
                (Err(error @ (EACCES | EPERM)), _) if is_same() => answer::from(error),
                // The stamp says that the file was there when the work asked, so a path that leads nowhere now is no answer.
                // Nor is what a file holds that somebody writes to.
                _ => Got::Unknown,
            },
        });
    }

    /// The digests of the files that it had to read since the last time.
    pub fn read_now(&self) -> Vec<Digest> {
        std::mem::take(&mut self.read.lock().unwrap_or_else(|held| held.into_inner()))
    }

    /// The call that follows gives this file or link another stamp. The stamp says whether it is still the one that the work met. So each
    /// answer about it ends here, by whatever name it was asked, and who asks from then on has the new one. Gives the places.
    fn close_file(&self, state: &mut State, there: &stat64) -> Vec<usize> {
        let places = state.by_file.get(&(there.st_dev, there.st_ino)).cloned().unwrap_or_default();
        for place in &places {
            self.close_one(state, *place);
        }
        places
    }

    /// The same for a call that leaves what a file holds, such as another name for it. The answers about it stay, and get its new stamp
    /// once the call is over ([`World::has_moved`]). Whoever has the file open can read it after that with no call that names it.
    ///
    /// The list of these calls changes only with the state held, and so the stamp is looked at then: what a call did that is not in the
    /// list any more is in that look.
    fn moves_file(&self, state: &mut State, tid: i32, path: &[u8]) {
        let Some(there) = file_at(path) else { return };
        let from = answer::stamp(&there);
        for place in state.by_file.get(&(from.dev, from.ino)).cloned().unwrap_or_default() {
            let had = &mut state.answers[place];
            if had.closed || had.may_move {
                continue;
            }
            if had.stamp == Some((from, there.st_mode)) {
                self.settle(had);
                had.may_move = true;
            } else {
                self.close_one(state, place); // it is another one, or the link itself
            }
        }
        let mut moves = self.moves();
        let mut is_beside = false;
        for one in moves.iter_mut().filter(|one| one.is_of(from)) {
            (one.is_beside, is_beside) = (true, true);
        }
        moves.push(Move { tid, from, is_beside });
        self.moved.fetch_add(1, SeqCst);
        self.moving.store(moves.len(), SeqCst);
    }

    fn moves(&self) -> MutexGuard<'_, Vec<Move>> {
        self.moves.lock().unwrap_or_else(|held| held.into_inner())
    }

    /// A thread makes its next call, so the one before it is over. So is that of a thread that is gone. The answers about a file that
    /// nobody else is about to give another stamp get the one that it has now.
    fn has_moved(&self, tid: i32) {
        if self.moving.load(SeqCst) == 0 {
            return;
        }
        let mut state = self.state();
        let mut moves = self.moves();
        let (over, left): (Vec<Move>, Vec<Move>) =
            moves.iter().partition(|one| one.tid == tid || mem::is_gone(one.tid));
        for one in over.iter().filter(|one| !left.iter().any(|other| other.is_of(one.from))) {
            for place in state.by_file.get(&(one.from.dev, one.from.ino)).cloned().unwrap_or_default() {
                state.answers[place].restamp();
            }
        }
        self.moving.store(left.len(), SeqCst);
        *moves = left;
    }

    /// The calls that can still be on their way. Whoever looks at a file takes them before that look: what a call did that is over by then
    /// is in what the look finds.
    fn moves_now(&self) -> Vec<Move> {
        if self.moving.load(SeqCst) == 0 {
            return Vec::new();
        }
        self.moves().iter().filter(|one| !mem::is_gone(one.tid)).copied().collect()
    }

    /// Something else is at this very path from now on: every answer about it is closed.
    fn close(&self, state: &mut State, tid: i32, path: &[u8]) {
        let (dir, name) = split(path);
        let real = join(&state.owned.real_dir(dir), name);
        for name in [path, &real] {
            self.close_name(state, name);
            self.close_rights(state, name);
        }
        match file_at(path) {
            Some(there) if there.st_nlink > 1 => self.moves_file(state, tid, path), // its other names stay
            Some(there) => drop(self.close_file(state, &there)),
            None => {}
        }
    }

    fn close_name(&self, state: &mut State, path: &[u8]) {
        if let Some(place) = state.places.get(path).copied() {
            self.close_one(state, place);
        }
    }

    fn close_rights(&self, state: &mut State, path: &[u8]) {
        for kind in [READ, WRITE, RUN] {
            if let Some(place) = state.places.get(&*key(path, kind)).copied() {
                self.close_one(state, place);
            }
        }
    }

    fn close_one(&self, state: &mut State, place: usize) {
        let had = &mut state.answers[place];
        // Nobody looks at it again. So whether it was another one for a while is asked now. The read of a file asks it too.
        if !had.closed && !had.moved {
            let is_link = had.link_at.is_none() || is_same_link(had, &answer::stat(&had.path, false));
            let known = had.file.as_ref().filter(|_| had.stamp.is_some());
            let is_file = known.is_none_or(|got| is_same_file(had, got, &answer::stat(&had.path, true)));
            had.moved = !is_link || !is_file;
        }
        self.settle(had);
        had.closed = true;
        let key = key(&had.path, had.right);
        if state.places.get(&*key) == Some(&place) {
            state.places.remove(&*key);
        }
    }

    /// Something else is at a path from now on, with all that is below it.
    fn close_below(&self, state: &mut State, path: &[u8]) {
        let is_below = |place: &&usize| below(&state.answers[**place].path, path);
        let places: Vec<usize> = state.places.values().filter(is_below).copied().collect();
        for place in places {
            self.close_one(state, place);
        }
    }

    /// The call makes something at `path` where nothing is there.
    fn make(&self, tid: i32, path: &[u8], is_link: bool) {
        self.look_at(tid, path);
        // Any other error ends the call too, and then it makes nothing.
        if answer::stat(path, false).is_err_and(|error| error == ENOENT) {
            self.right_beside(tid, path);
            self.make_new(tid, path, is_link);
        }
    }

    /// The same, where that is known and what is there was asked.
    fn make_new(&self, tid: i32, path: &[u8], is_link: bool) {
        let mut state = self.state();
        let Some(who) = state.doer(tid) else { return };
        self.close(&mut state, tid, path);
        self.close_listing(&mut state, path);
        if is_link {
            self.close_below(&mut state, path);
        }
        state.owned.make(path, who, true, is_link);
    }

    /// The call changes the file that a path leads to: its content, its mode or its times.
    fn write(&self, tid: i32, path: &[u8]) {
        self.look(tid, path);
        // A directory keeps its names, whatever its mode and its times are.
        if !answer::stat(path, true).is_ok_and(|there| there.st_mode & S_IFMT == S_IFREG) {
            return;
        }
        // The file can be read by its real name afterwards, so what it held until now is asked for by that name too.
        let end = mem::realpath(path).unwrap_or_else(|| path.to_vec());
        if end != path {
            self.look(tid, &end);
        }
        let mut state = self.state();
        let Some(who) = state.doer(tid) else { return };
        let mut names = vec![path.to_vec(), end.clone()];
        for place in file_at(&end).map_or_else(Vec::new, |there| self.close_file(&mut state, &there)) {
            if state.spans.targets[who.span].has(&Item::Path(place, FILE)) {
                names.push(state.answers[place].path.clone());
            }
        }
        for name in names {
            self.close_name(&mut state, &name);
            state.owned.write(&name, who);
        }
    }

    /// The call changes the times of what is at a path. Its owner may always do that, and others where they may write to it.
    fn sets_times(&self, tid: i32, path: &[u8]) {
        if answer::stat(path, true).is_ok_and(|there| there.st_uid != unsafe { geteuid() }) {
            self.right_at(tid, path, WRITE);
        }
        self.write(tid, path);
        self.moves_link(path);
    }

    /// The call can be of a link itself.
    fn moves_link(&self, path: &[u8]) {
        if let Some(there) = file_at(path) {
            self.close_file(&mut self.state(), &there);
        }
    }

    /// The call changes something of what is at `path` itself.
    fn write_at(&self, tid: i32, path: &[u8]) {
        self.look_at(tid, path);
        // A link still leads where it led.
        if answer::stat(path, false).is_ok_and(|there| there.st_mode & S_IFMT == S_IFREG) {
            self.write(tid, path);
        } else {
            self.moves_file(&mut self.state(), tid, path);
        }
    }

    /// The call takes away what is at `path`.
    fn take_away(&self, tid: i32, path: &[u8]) {
        self.look_at(tid, path);
        let Ok(there) = answer::stat(path, false) else { return };
        let leads = [S_IFDIR, S_IFLNK].contains(&(there.st_mode & S_IFMT));
        self.right_beside(tid, path);
        if there.st_mode & S_IFMT == S_IFDIR {
            self.names(tid, path); // only an empty directory goes
        }
        let mut state = self.state();
        let Some(who) = state.doer(tid) else { return };
        if leads && !matches!(state.owner(path, LINK, who.span), Owner::Own) {
            self.close_below(&mut state, path); // paths such as `path/../file`, which lead nowhere afterwards
        }
        self.close(&mut state, tid, path);
        self.close_listing(&mut state, path);
        state.owned.take(path, who, leads);
    }

    fn open(&self, tid: i32, path: &[u8], flags: i32) {
        if flags & O_PATH != 0 {
            if flags & O_NOFOLLOW == 0 {
                self.look(tid, path);
            } else {
                self.look_at(tid, path);
            }
            return;
        }
        if flags & O_TMPFILE == O_TMPFILE {
            self.look(tid, path);
            self.right_at(tid, path, WRITE);
            return;
        }
        let reads = flags & O_ACCMODE != O_WRONLY;
        let writes = flags & O_ACCMODE != O_RDONLY || flags & O_TRUNC != 0;
        if flags & O_NOFOLLOW != 0 {
            self.look_at(tid, path);
        }
        if flags & O_CREAT != 0 {
            if answer::stat(path, true).is_err_and(|error| error == ENOENT) {
                self.look(tid, path);
                // Through a link that leads nowhere, the file is made where the link leads.
                let at = if answer::stat(path, false).is_ok() { mem::link_end(path) } else { path.to_vec() };
                self.right_beside(tid, &at);
                self.make_new(tid, &at, false);
                return;
            }
            if flags & O_EXCL != 0 {
                self.look(tid, path);
                return;
            }
        }
        // What stays in a file that is written in part goes into the result, so it is read too.
        if reads || flags & O_TRUNC == 0 {
            self.content(tid, path);
        }
        if reads {
            self.right_at(tid, path, READ);
        }
        if writes {
            self.right_at(tid, path, WRITE);
            self.write(tid, path);
        }
    }

    fn rename(&self, tid: i32, from: &[u8], to: &[u8]) {
        self.look_at(tid, from);
        self.look_at(tid, to);
        let Ok(there) = answer::stat(from, false) else {
            return;
        }; // it moves nothing
        let (is_dir, is_link) = (there.st_mode & S_IFMT == S_IFDIR, there.st_mode & S_IFMT == S_IFLNK);
        self.right_beside(tid, from);
        self.right_beside(tid, to);
        // The name `..` in it changes with the directory that it is in.
        if is_dir && split(from).0 != split(to).0 {
            self.right(tid, from, WRITE);
        }
        let is_new = answer::stat(to, false).is_err();
        if is_dir && answer::stat(to, false).is_ok_and(|there| there.st_mode & S_IFMT == S_IFDIR) {
            self.names(tid, to); // it goes only over an empty one
        }
        let mut state = self.state();
        let Some(who) = state.doer(tid) else { return };
        let target = who.span;
        let is_own = matches!(state.owner(from, LINK, target), Owner::Own);
        if is_dir && !is_own {
            // Everything below it is at a new name now, under which it would count as the span's own.
            let what = "the work moved a directory that it did not make".to_owned();
            state.spans.gap(target, "moved", from, what);
        }
        if !is_own && !is_link {
            // Under its new name the file would count as the span's own, so its content is asked for first.
            drop(state);
            self.content(tid, from);
            state = self.state();
        }
        for path in [from, to] {
            if is_dir || is_link || answer::stat(path, false).is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK) {
                self.close_below(&mut state, path);
            }
            self.close(&mut state, tid, path);
            self.close_listing(&mut state, path);
        }
        let real = |state: &mut State, path: &[u8]| {
            let (dir, name) = split(path);
            Peer::Unix(join(&state.owned.real_dir(dir), name))
        };
        if let Some(by) = {
            let from = real(&mut state, from);
            state.bound.remove(&from)
        } {
            let to = real(&mut state, to);
            state.bound.insert(to, by);
        }
        state.owned.rename(from, to, who, is_new, is_link, is_dir);
    }

    /// A program starts: its file, and the files that the kernel opens for it with no call of the process to see, which are
    /// the interpreter of a script and the loader of a dynamic program.
    fn exec(&self, tid: i32, path: &[u8], variables: u64) {
        self.program(tid, path, 0);
        self.hands(tid, path, variables);
        if !answer::stat(path, true).is_ok_and(|there| answer::runs(there.st_mode)) {
            return;
        }
        // They are inputs of whoever asks for the program, and of the program itself, which can be of another family.
        let new = self.state().spans.exec(tid);
        if new.is_some() {
            self.state().spans.starts(tid, new);
            self.program(tid, path, 0);
            self.hands(tid, path, variables);
            self.state().spans.starts(tid, None);
        }
    }

    /// The path that a program names for the kernel, in its first line or its header. The kernel goes there from the directory of
    /// the thread, and as that thread.
    fn named_by(&self, tid: i32, word: &[u8]) -> Option<Vec<u8>> {
        self.own_view(tid, &mem::absolute(tid, AT_FDCWD, word))
    }

    fn program(&self, tid: i32, path: &[u8], depth: u32) {
        self.content(tid, path);
        self.right_at(tid, path, RUN);
        let Some(head) = mem::head(path) else { return }; // not there, or refused: the look says so
        let has_rights = |there: stat64| there.st_mode & (S_ISUID | S_ISGID) != 0 || answer::has_capabilities(path);
        if answer::stat(path, true).is_ok_and(has_rights) {
            // The filter needs no_new_privs, and that takes these rights away, so the work may go another way than it goes
            // when nobody watches.
            self.gap_at(tid, "program", path, "it ran without the rights that its file gives");
        }
        if let Some(line) = head.strip_prefix(b"#!") {
            let line = line.split(|byte| *byte == b'\n').next().unwrap_or(b"");
            let mut words = line.split(|byte| *byte == b' ' || *byte == b'\t').filter(|word| !word.is_empty());
            match words.next() {
                Some(word) if depth < 5 => {
                    if let Some(interpreter) = self.named_by(tid, word) {
                        self.program(tid, &interpreter, depth + 1);
                    }
                }
                Some(_) => self.gap_at(tid, "program", path, "its #! line leads on for more than five steps"),
                None => {} // the kernel refuses it, and its content says so
            }
        } else if head.starts_with(b"\x7fELF") {
            match mem::elf_loader(path, &head) {
                Ok(Some(loader)) => {
                    if let Some(loader) = self.named_by(tid, &loader) {
                        self.content(tid, &loader);
                        self.right_at(tid, &loader, RUN);
                    }
                }
                Ok(None) => {}
                Err(()) => {
                    self.gap_at(tid, "program", path, "its loader could not be read");
                }
            }
        } else {
            self.gap_at(tid, "program", path, "a format that only the kernel's own settings explain");
        }
    }

    fn peer(&self, call: &Call, at: u64, len: u64) {
        match mem::sockaddr(call.tid, at, len as usize) {
            Ok(address) => match parse_peer(&address, call.tid).map(|peer| self.as_seen(call.tid, peer)) {
                Some(Some(peer)) => self.reach(call, peer),
                Some(None) => self.gap(call.tid, "network", "an address that only the work itself knows".to_owned()),
                None => {}
            },
            Err(error) => self.unread(call, error),
        }
    }

    /// The address as the recorder has to name it: a path can lead through an open directory, as `/proc/self/fd/7/socket`.
    fn as_seen(&self, tid: i32, peer: Peer) -> Option<Peer> {
        match peer {
            Peer::Unix(path) => self.own_view(tid, &path).map(Peer::Unix),
            peer => Some(peer),
        }
    }

    /// Who answers at this address, asked before the call goes there. What anything but the unit itself answers is in no
    /// record of that unit.
    fn reach(&self, call: &Call, peer: Peer) {
        // Which spans made what can answer there. None of them: nobody is there, and the record says so.
        let found: Result<Vec<usize>, String> = match &peer {
            Peer::Unix(path) => {
                let is_there = answer::stat(path, true).is_ok();
                let end = mem::realpath(path).unwrap_or_else(|| path.clone());
                let by = self.state().bound.get(&Peer::Unix(end)).copied();
                match by {
                    // The name of a socket that the work made can be another one at the next run, and says nothing.
                    Some(by) if is_there => Ok(vec![by]),
                    _ => {
                        self.look(call.tid, path);
                        if is_there { Err("what it answers is not in the record".to_owned()) } else { Ok(Vec::new()) }
                    }
                }
            }
            Peer::Abstract(name) => match net::abstracts(&self.tables(call), name) {
                Ok(who) => {
                    let state = self.state();
                    let who: Vec<u64> =
                        who.into_iter().filter(|(_, takes_calls)| *takes_calls).map(|(one, _)| one).collect();
                    let own: Option<Vec<usize>> = who.iter().map(|one| state.own_sockets.get(one).copied()).collect();
                    match own {
                        // It was the work's own and is closed, or nobody ever had it.
                        Some(own) if own.is_empty() => {
                            let by = state.bound.get(&peer).map(|by| vec![*by]);
                            by.ok_or_else(|| "nobody listens there, and that is in no record".to_owned())
                        }
                        own => own.ok_or_else(|| "what it answers is not in the record".to_owned()),
                    }
                }
                Err(error) => Err(net::why(error)),
            },
            Peer::Inet(address) if !net::is_here(*address) => Err("what it answers is not in the record".to_owned()),
            // Where IPv6 is off nobody can be at its loopback address, and what goes there never leaves the machine.
            Peer::Inet(address) if address.is_ipv6() && self.is_off(call.tid, *address) => Ok(Vec::new()),
            Peer::Inet(address) => {
                let there = self.sockets(call, *address, net::listeners);
                let (ip, port) = (net::end(address.ip()), (self.protocol(call), address.port()));
                let mut state = self.state();
                match there {
                    // It was the work's own and is closed. That nobody has it now is no answer from outside.
                    Ok(who) if who.is_empty() => {
                        let had = state.own_ports.get(&port).map_or(&[][..], Vec::as_slice);
                        let own =
                            had.iter().rev().find(|own| net::covers(own.ip, ip) && !(own.only_six && ip.is_ipv4()));
                        own.map(|own| vec![own.by])
                            .ok_or_else(|| "nobody listens there, and that is in no record".to_owned())
                    }
                    Ok(who) => {
                        let own: Option<Vec<usize>> =
                            who.iter().map(|one| state.own_sockets.get(one).copied()).collect();
                        // Several can share a port, and the kernel picks one of them for each call.
                        let own = own.ok_or_else(|| "what it answers is not in the record".to_owned());
                        // The kernel may have picked the port, so that bind did not name it.
                        if let Ok(by) = &own {
                            state.has_port(port, OwnPort { ip, only_six: false, by: by[0] });
                        }
                        own
                    }
                    Err(error) => Err(net::why(error)),
                }
            }
        };
        let mut state = self.state();
        let target = state.spans.target(call.tid);
        let why = match found.map(|by| by.into_iter().find(|by| !state.spans.is_own(*by, target))) {
            Ok(None) => {
                drop(state);
                let Peer::Inet(address) = peer else { return };
                let end = net::end(address.ip());
                if !net::is_everywhere(end) {
                    self.rests_on(target, has_ours(call.tid), SocketAddr::new(end, 0));
                }
                let why = match net::has_ports(&self.tables(call)) {
                    Ok(true) => return,
                    Ok(false) => FEW_PORTS.to_owned(),
                    Err(error) => net::why(error),
                };
                return self.gap(call.tid, "network", format!("{address}: {why}"));
            }
            // As a pipe from there. There are such families only where the client answers for what they hand over.
            Ok(Some(by)) if state.spans.is_family(by) => {
                let what = format!("it talks to a program that the plug-in started, at {}", self.named_peer(&peer));
                return state.spans.gap(target, crate::PLUG_IN, b"", what);
            }
            Ok(Some(_)) => "another unit of this process started it, and what it holds is in no record".to_owned(),
            Err(why) => why,
        };
        state.spans.gap(target, "network", b"", format!("{}: {why}", self.named_peer(&peer)));
    }

    /// The recorder could not read the call's memory. EFAULT is the call's own fault: the kernel refuses it too, so the
    /// call asked nothing. Nor did that of a thread that has died since or is ending, for which the kernel can give any other
    /// error too.
    fn unread(&self, call: &Call, error: i32) {
        if error != EFAULT && error != ESRCH && !mem::is_ending(call.tid) {
            let what = format!("error {error} at a read of a process's memory, at call {}", call.nr);
            self.gap(call.tid, "process", what);
        }
    }

    /// What is in one of these files of a process of the work can say where a place is: a variable that it was started with can
    /// hold it, and each file that it has mapped stands there by its whole path. A program can read them of who started it.
    fn text_of(&self, tid: i32, who: i32, name: &[u8]) {
        let text = match name {
            b"cmdline" => std::fs::read(format!("/proc/{who}/cmdline")).ok(),
            b"environ" => std::fs::read(format!("/proc/{who}/environ")).ok(),
            // All three name the same files.
            b"maps" | b"smaps" | b"numa_maps" => mem::mapped(who).map(|files| files.join(&0)),
            _ => return,
        };
        let told = text.map_or_else(|| BTreeSet::from([String::new()]), |text| self.told_by(&text));
        let program = String::from_utf8_lossy(&mem::exe(tid)).into_owned();
        let mut state = self.state();
        let target = state.spans.target(tid);
        for name in told {
            let one = if name.is_empty() { Item::Root(program.clone()) } else { Item::Place(name) };
            state.spans.note(target, one, UNKNOWN);
        }
    }

    /// The path as the recorder must name it. `/proc/self` means another process here, and what it links to is a path like
    /// any other. `None` where the path tells the work only about itself.
    fn own_view(&self, tid: i32, path: &[u8]) -> Option<Vec<u8>> {
        if let Some(fact) = answer::of_the_moment(path) {
            if let Some(fact) = fact {
                self.host(tid, fact);
            }
            return None;
        }
        let standard = [(&b"/dev/stdin"[..], &b"fd/0"[..]), (b"/dev/stdout", b"fd/1"), (b"/dev/stderr", b"fd/2")];
        let (who, what) = if let Some((_, fd)) = standard.iter().find(|(name, _)| *name == path) {
            (tid, fd.to_vec())
        } else if let Some(number) = path.strip_prefix(b"/dev/fd/") {
            (tid, [b"fd/", number].concat())
        } else {
            let Some(rest) = path.strip_prefix(b"/proc/") else {
                return Some(path.to_vec());
            };
            let mut names = rest.splitn(2, |byte| *byte == b'/');
            let who = names.next().unwrap_or(b"");
            let what = names.next().unwrap_or(b"").to_vec();
            match std::str::from_utf8(who).ok().and_then(|who| who.parse::<i32>().ok()) {
                Some(pid) if [Whose::Stranger, Whose::Client].contains(&mem::whose(pid)) => {
                    let text = format!("it reads {} of a process that is not the work's", answer::text(&what));
                    self.gap(tid, "process", text);
                    return None;
                }
                // Nobody has the number. A process of the work that has ended had it, or anybody can get it.
                Some(pid) if mem::whose(pid) == Whose::Nobody => {
                    return (!self.state().spans.is_known(pid)).then(|| path.to_vec());
                }
                Some(pid) => (pid, what),
                None if who == b"self" || who == b"thread-self" => (tid, what),
                None => return Some(path.to_vec()),
            }
        };
        if [&b"mountinfo"[..], b"mounts", b"cgroup"].contains(&&what[..]) {
            return Some([b"/proc/self/", &what[..]].concat()); // of the host, and the same for the recorder
        }
        let what =
            what.strip_prefix(b"task/").and_then(|rest| rest.splitn(2, |byte| *byte == b'/').nth(1)).unwrap_or(&what);
        // The link is the first name, or the first two for a descriptor or a mapped file.
        let depth = match what.split(|byte| *byte == b'/').next().unwrap_or(b"") {
            b"root" | b"cwd" | b"exe" => 1,
            b"fd" | b"map_files" => 2,
            name if OF_ITSELF.contains(&name) => {
                self.text_of(tid, who, name);
                if name == b"status" {
                    self.host(tid, "cpus");
                }
                // The niceness is in field 19 of `stat`, and with the way of being scheduled in `sched`.
                if name == b"stat" || name == b"sched" {
                    self.priority(tid, who);
                }
                return None;
            }
            name => {
                let what = format!("/proc/self/{}: what it holds is in no record", answer::text(name));
                self.gap(tid, "process", what);
                return None;
            }
        };
        let mut names = what.splitn(depth + 1, |byte| *byte == b'/');
        let link: Vec<&[u8]> = names.by_ref().take(depth).collect();
        if link.len() < depth {
            return None; // the list of its own descriptors
        }
        let to = mem::proc_link(who, &link.join(&b'/')).ok()?;
        if let Some(gone) = to.strip_suffix(b" (deleted)") {
            // Memory of its own, or a file that it made with no name (O_TMPFILE).
            let has_no_name = gone.starts_with(b"/memfd:")
                || split(gone).1.strip_prefix(b"#").is_some_and(|name| name.iter().all(u8::is_ascii_digit));
            if gone.starts_with(b"/") && !has_no_name && !self.is_own(tid, gone) {
                self.gap_at(tid, "moved", gone, "opened again after it was taken away");
            }
            return None;
        }
        if !to.starts_with(b"/") {
            return None; // a pipe, a socket: how it came to be was seen
        }
        Some(match names.next() {
            Some(rest) => join(&to, rest),
            None => to,
        })
    }

    /// Takes one stopped call. A fault of the recorder itself goes into the record, and is never a call that nobody
    /// read.
    pub fn take(&self, call: &Call) {
        self.calls.fetch_add(1, Relaxed);
        self.surely(call, || {
            self.has_moved(call.tid);
            self.read(call);
        });
    }

    /// Does this for a call. Where it fails, the record says so.
    pub fn surely(&self, call: &Call, what: impl FnOnce()) {
        std::panic::catch_unwind(std::panic::AssertUnwindSafe(what))
            .unwrap_or_else(|_| self.blind(format!("the recorder failed at call {}", call.nr)));
    }

    /// The call that [`World::take`] has just read, where what the kernel gives for it counts. If the kernel makes it,
    /// [`World::ended`] has to hear of that before the thread goes on.
    ///
    /// Whoever waits for it has this alone. Its thread can end with no word, and another one that begins a program then gets the
    /// number, so nothing may be found by that later.
    pub fn awaits(&self, tid: i32, nr: i32) -> Option<Asks> {
        [SYS_bind, SYS_listen].contains(&nr.into()).then(|| self.state().asks.remove(&tid)).flatten()
    }

    /// What the kernel gave for a call that [`World::awaits`] named, or nothing where it can have made the call and nobody could
    /// see that. The thread is stopped behind its call, or it is gone.
    pub fn ended(&self, asks: &Asks, gave: Option<i64>) {
        self.surely(&asks.call, || self.asked(asks, gave));
    }

    /// A signal can end a call of this process before the recorder has taken it, and nothing makes it again. Such a call says
    /// what it never says when nobody watches.
    pub fn is_unguarded(&self, tid: i32) {
        self.gap(tid, "signal", "one can end a call of a process that the recorder may not trace".to_owned());
    }

    fn read(&self, call: &Call) {
        if call.arch != 0xc000_003e || call.nr as u32 & 0x4000_0000 != 0 {
            return self.gap(call.tid, "call", "a 32-bit call: its numbers are not read here".to_owned());
        }
        let args = &call.args;
        let cwd = AT_FDCWD as u64;
        let tid = call.tid;
        let ends_in_slash = Cell::new(false);
        let at = |dir: u64, named_at: u64| match mem::path(tid, dir as i32, named_at) {
            Ok((path, ..)) if path.is_empty() => Some(path),
            Ok((path, ends, is_whole)) => {
                ends_in_slash.set(ends);
                if self.mark.as_ref().is_some_and(|mark| mark.has(&path)) {
                    let look = self.state().spans.look(tid, &path);
                    if let Some(look) = look {
                        // Without the state, since a call that it waits for can need that to end.
                        let held = mem::held(&look.of);
                        self.state().spans.held(&look, held);
                    }
                    return None;
                }
                if path == crate::child::CANARY.to_bytes() {
                    self.state().canary = true;
                    return None;
                }
                if std::str::from_utf8(&path).is_err() {
                    // A question is a text, so the engine could not ask for this path again.
                    self.gap(tid, "name", format!("{}: a path that is not UTF-8", answer::text(&path)));
                    return None;
                }
                // The C library looks there for the stack of the first thread: for the runtime of Rust as each program starts,
                // and for whoever else asks for that stack. The paths that it reads on the way reach nobody.
                let is_outside = |library: Vec<u8>| self.told_by(&library).is_empty();
                if path == b"/proc/self/maps" && mem::libc_at(tid, named_at).is_some_and(is_outside) {
                    return None;
                }
                let path = self.own_view(tid, &path)?;
                if is_whole {
                    self.whole(tid, &path);
                }
                Some(path)
            }
            Err(error) => {
                self.unread(call, error);
                None
            }
        };
        // Runs `then` on the call's path. An empty path asks about an open descriptor: nothing new.
        let with = |dir: u64, path: u64, then: &dyn Fn(&[u8])| {
            if let Some(path) = at(dir, path)
                && !path.is_empty()
            {
                then(&path);
            }
        };
        let follows = |flags: u64| flags & AT_SYMLINK_NOFOLLOW as u64 == 0;
        let look_as = |path: &[u8], follow: bool| {
            if follow || ends_in_slash.get() {
                self.look(tid, path);
            } else {
                self.look_at(tid, path);
            }
        };
        // What `access` asks for.
        let may = |path: &[u8], how: u64| {
            for (kind, bit) in [(READ, R_OK), (WRITE, W_OK), (RUN, X_OK)] {
                if how & bit as u64 != 0 {
                    self.right_at(tid, path, kind);
                }
            }
        };
        match call.nr as c_long {
            SYS_open => with(cwd, args[0], &|path| self.open(tid, path, args[1] as i32)),
            SYS_creat => with(cwd, args[0], &|path| self.open(tid, path, O_CREAT | O_WRONLY | O_TRUNC)),
            SYS_openat => with(args[0], args[1], &|path| self.open(tid, path, args[2] as i32)),
            SYS_openat2 => match mem::words::<3>(tid, args[2]) {
                // Its words are the flags, the mode and the rule. RESOLVE_IN_ROOT gives the path another root.
                Ok(how) if how[2] & RESOLVE_IN_ROOT != 0 => {
                    self.gap(tid, "call", "openat2 with a root of its own".to_owned())
                }
                Ok(how) => with(args[0], args[1], &|path| {
                    // Any other rule can refuse the path for a link on the way.
                    if how[2] != 0 {
                        ups(path).for_each(|at| self.look_at(tid, at));
                    }
                    self.open(tid, path, how[0] as i32);
                }),
                Err(error) => self.unread(call, error),
            },
            SYS_stat => with(cwd, args[0], &|path| self.look(tid, path)),
            SYS_access => with(cwd, args[0], &|path| {
                self.look(tid, path);
                may(path, args[1]);
            }),
            SYS_chdir => with(cwd, args[0], &|path| {
                self.look(tid, path);
                self.right_at(tid, path, RUN);
            }),
            SYS_fchdir => match mem::fd_path(tid, args[0] as i32) {
                Ok(path) => {
                    if let Some(path) = self.own_view(tid, &path) {
                        self.right_at(tid, &path, RUN);
                    }
                }
                Err(EBADF | ENOENT) => {}
                Err(error) => self.unread(call, error),
            },
            SYS_lstat | SYS_readlink => with(cwd, args[0], &|path| look_as(path, false)),
            SYS_newfstatat => with(args[0], args[1], &|path| look_as(path, follows(args[3]))),
            SYS_statx => with(args[0], args[1], &|path| look_as(path, follows(args[2]))),
            SYS_faccessat2 => with(args[0], args[1], &|path| {
                look_as(path, follows(args[3]));
                may(path, args[2]);
            }),
            SYS_faccessat => with(args[0], args[1], &|path| {
                self.look(tid, path);
                may(path, args[2]);
            }),
            SYS_readlinkat => with(args[0], args[1], &|path| look_as(path, false)),
            SYS_inotify_add_watch => with(cwd, args[1], &|path| {
                self.look(tid, path);
                self.right_at(tid, path, READ);
            }),
            SYS_getdents | SYS_getdents64 => match mem::fd_path(tid, args[0] as i32) {
                Ok(path) => {
                    if let Some(path) = self.own_view(tid, &path) {
                        self.names(tid, &path);
                    }
                }
                Err(EBADF | ENOENT) => {}
                Err(error) => self.unread(call, error),
            },
            SYS_statfs => with(cwd, args[0], &|path| {
                self.look(tid, path);
                // Where nothing is, that is the answer, and the look has it. What the kernel makes up takes no space.
                if answer::stat(path, true).is_ok() && !answer::is_made_up(path) {
                    self.gap_at(tid, "host", path, "how much space is free in its file system");
                }
            }),
            SYS_getxattr | SYS_lgetxattr | SYS_listxattr | SYS_llistxattr => with(cwd, args[0], &|path| {
                look_as(path, matches!(call.nr as c_long, SYS_getxattr | SYS_listxattr));
                if !self.is_new(tid, path) && answer::has_attributes(path) {
                    self.gap_at(tid, "attribute", path, "an extended attribute of it");
                }
            }),
            SYS_fgetxattr | SYS_flistxattr => {
                let path = match mem::fd_path(tid, args[0] as i32) {
                    Ok(path) => path,
                    Err(EBADF | ENOENT) => return,
                    Err(error) => return self.unread(call, error),
                };
                if path.starts_with(b"/") && !self.is_new(tid, &path) && answer::has_attributes(&path) {
                    self.gap_at(tid, "attribute", &path, "an extended attribute of it");
                }
            }
            SYS_prctl if args[0] == PR_SET_CHILD_SUBREAPER as u64 => self.state().spans.reaps(tid),
            // What a process is allowed goes by its user, its groups and its capabilities, and those a user namespace of its
            // own has no more. Who has less than the client can be refused where the client is not.
            SYS_prctl | SYS_capset | SYS_setuid | SYS_setgid | SYS_setreuid | SYS_setregid | SYS_setresuid
            | SYS_setresgid | SYS_setgroups | SYS_setfsuid | SYS_setfsgid => self.gave_away.store(true, Relaxed),
            SYS_unshare => self.gave_away.store(true, Relaxed),
            SYS_rt_sigaction => match mem::words::<2>(tid, args[1]) {
                Ok([handler, _]) if handler <= SIG_IGN as u64 => {}
                Ok([_, flags]) if flags & SA_RESTART as u64 != 0 => {}
                Ok(_) => {
                    if !self.guard.get().is_some_and(|guard| guard.holds(tid)) {
                        self.is_unguarded(tid);
                    }
                }
                Err(error) => self.unread(call, error),
            },
            SYS_fork | SYS_vfork => self.state().spans.fork(tid),
            SYS_clone => self.fork(tid, args[0]),
            SYS_clone3 => match mem::words::<1>(tid, args[0]) {
                Ok([flags]) => self.fork(tid, flags),
                Err(error) => self.unread(call, error),
            },
            SYS_execve => with(cwd, args[0], &|path| self.exec(tid, path, args[2])),
            SYS_execveat => {
                if args[4] & EMPTY != 0 && mem::is_empty(tid, args[1]) {
                    match mem::fd_path(tid, args[0] as i32) {
                        Ok(path) if path.starts_with(b"/memfd:") => {
                            self.gap(tid, "program", "a program that was run from memory".to_owned());
                        }
                        Ok(path) => self.exec(tid, &path, args[3]),
                        Err(error) => self.unread(call, error),
                    }
                } else {
                    with(args[0], args[1], &|path| self.exec(tid, path, args[3]));
                }
            }
            SYS_mkdir | SYS_mknod => with(cwd, args[0], &|path| self.make(tid, path, false)),
            SYS_mkdirat | SYS_mknodat => with(args[0], args[1], &|path| self.make(tid, path, false)),
            SYS_symlink => with(cwd, args[1], &|path| self.make(tid, path, true)),
            SYS_symlinkat => with(args[1], args[2], &|path| self.make(tid, path, true)),
            SYS_link | SYS_linkat => {
                let (from_dir, from, to_dir, to) = if call.nr as c_long == SYS_link {
                    (cwd, args[0], cwd, args[1])
                } else {
                    (args[0], args[1], args[2], args[3])
                };
                // Only linkat follows a link at the end, and only if it is told so. Else the new name is that link once more.
                let follows = call.nr as c_long == SYS_linkat && args[4] & AT_SYMLINK_FOLLOW as u64 != 0;
                let is_link = Cell::new(false);
                with(from_dir, from, &|path| {
                    let there = answer::stat(path, false);
                    is_link.set(!follows && there.is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK));
                    if is_link.get() {
                        return self.write_at(tid, path);
                    }
                    // Read under its new name, the file would count as the span's own. The new name moves its stamp.
                    self.content(tid, path);
                    let path = mem::realpath(path).unwrap_or_else(|| path.to_vec());
                    self.moves_file(&mut self.state(), tid, &path);
                });
                with(to_dir, to, &|path| self.make(tid, path, is_link.get()));
            }
            SYS_rename | SYS_renameat | SYS_renameat2 => {
                let (from_dir, from, to_dir, to) = if call.nr as c_long == SYS_rename {
                    (cwd, args[0], cwd, args[1])
                } else {
                    (args[0], args[1], args[2], args[3])
                };
                if call.nr as c_long == SYS_renameat2 && args[4] & 2 != 0 {
                    self.gap(tid, "call", "renameat2 that exchanges two paths".to_owned());
                }
                if let (Some(from), Some(to)) = (at(from_dir, from), at(to_dir, to))
                    && !from.is_empty()
                    && !to.is_empty()
                {
                    self.rename(tid, &from, &to);
                }
            }
            SYS_unlink | SYS_rmdir => with(cwd, args[0], &|path| self.take_away(tid, path)),
            SYS_unlinkat => with(args[0], args[1], &|path| self.take_away(tid, path)),
            SYS_lchown => with(cwd, args[0], &|path| {
                self.write_at(tid, path);
                self.sets_rights(tid, path);
            }),
            SYS_chmod | SYS_chown => with(cwd, args[0], &|path| {
                self.write(tid, path);
                self.sets_rights(tid, path);
            }),
            SYS_truncate | SYS_setxattr | SYS_removexattr => with(cwd, args[0], &|path| {
                self.right_at(tid, path, WRITE);
                self.write(tid, path);
            }),
            SYS_lsetxattr | SYS_lremovexattr => with(cwd, args[0], &|path| {
                self.right_at(tid, path, WRITE);
                self.write_at(tid, path);
            }),
            SYS_utime | SYS_utimes => with(cwd, args[0], &|path| self.sets_times(tid, path)),
            // A null path changes the descriptor's own file, whose opening was seen.
            SYS_utimensat | SYS_futimesat if args[1] == 0 => {}
            SYS_utimensat | SYS_futimesat => with(args[0], args[1], &|path| self.sets_times(tid, path)),
            SYS_fchmodat | SYS_fchmodat2 | SYS_fchownat => with(args[0], args[1], &|path| {
                self.write(tid, path);
                self.moves_link(path);
                self.sets_rights(tid, path);
            }),
            SYS_connect => self.peer(call, args[1], args[2]),
            SYS_sendto => {
                if mem::sockaddr(tid, args[4], 2).is_ok_and(|family| family == (AF_NETLINK as u16).to_ne_bytes()) {
                    self.netlink(call, args[1]);
                } else {
                    self.peer(call, args[4], args[5]);
                }
            }
            SYS_sendmsg => self.messages(call, args[1], 1, 56),
            SYS_sendmmsg => self.messages(call, args[1], args[2].min(1024), 64),
            SYS_bind => match mem::sockaddr(tid, args[1], args[2] as usize) {
                // The third word of the address says of what the kernel is to tell without being asked.
                Ok(address) if address.starts_with(&(AF_NETLINK as u16).to_ne_bytes()) => {
                    if address.get(8..12).is_some_and(|groups| groups != [0; 4]) {
                        self.gap(tid, "host", "what the kernel tells over netlink when something changes".to_owned());
                    }
                }
                Ok(address) => {
                    let peer = parse_peer(&address, tid);
                    // With port 0 the kernel picks one; the socket's own number is known then.
                    self.bind(call, peer.and_then(|peer| self.as_seen(tid, peer)));
                }
                Err(error) => self.unread(call, error),
            },
            SYS_listen => {
                let by = self.state().spans.target(tid);
                self.bound(call, by, None); // a socket that no bind named: the kernel picks its address
                // Several can have an address until one of them listens, and then the others are refused.
                let inode = mem::socket_inode(tid, args[0] as i32);
                let mut state = self.state();
                let peer = inode.and_then(|inode| state.addresses.get(&inode).cloned());
                state.asks.insert(tid, Asks { call: *call, peer, by, is_ours: Ok(false), is_low: false });
            }
            // It says it before the socket has an address. Later the kernel takes it no more.
            SYS_setsockopt => match (mem::socket_inode(tid, args[0] as i32), mem::sockaddr(tid, args[3], 4)) {
                (Some(inode), Ok(says)) => {
                    let mut state = self.state();
                    if !state.addresses.contains_key(&inode) {
                        state.only_six.insert(inode, says.iter().any(|byte| *byte != 0));
                    }
                }
                (None, _) => {}
                (_, Err(error)) => self.unread(call, error),
            },
            // Nearly every program that makes one asks for the interfaces, and it can do so with a call that never stops.
            // What else it asks is seen when it is sent.
            SYS_socket if args[0] == AF_NETLINK as u64 && args[2] == NETLINK_ROUTE as u64 => {
                self.state().has_netlink = true;
                self.interfaces(tid);
            }
            SYS_socket => self.gap(tid, "network", format!("a socket of the family {}", args[0])),
            SYS_uname => {
                self.host(tid, "uname");
                self.host(tid, "hostname");
            }
            SYS_sched_getaffinity => {
                self.process(tid, args[0] as i32);
                self.host(tid, "cpus");
            }
            SYS_sysinfo => self.host(tid, "memory"),
            SYS_seccomp if args[1] & 8 == 0 => {} // a filter that only refuses; the kernel asks both
            SYS_seccomp => self.gap(tid, "call", "seccomp: a second recorder is refused under this one".to_owned()),
            SYS_mount | SYS_umount2 | SYS_pivot_root | SYS_chroot | SYS_move_mount | SYS_fsmount => {
                let what = "the work changed where a path leads, and the recorder reads paths from outside".to_owned();
                self.gap(tid, "namespace", what);
            }
            SYS_flock => self.lock(call, args[1] as i32 & LOCK_NB != 0),
            SYS_fcntl if args[1] as i32 == F_SETLEASE => self.lock(call, true),
            SYS_fcntl => match mem::words::<1>(tid, args[2]) {
                Ok([lock]) if lock as u16 as i32 == F_UNLCK => {}
                Ok(_) => self.lock(call, ![F_SETLKW, F_OFD_SETLKW].contains(&(args[1] as i32))),
                Err(error) => self.unread(call, error),
            },
            // It gives the work the whole path of the directory that it is in.
            SYS_getcwd => match mem::cwd(tid) {
                Ok(path) => {
                    self.whole(tid, &path);
                    self.look(tid, &path);
                }
                Err(error) => self.unread(call, error),
            },
            SYS_ioctl if INTERFACES.contains(&args[1]) => self.interfaces(tid),
            SYS_ioctl => self.gap(tid, "host", format!("a question about the network, ioctl {:#x}", args[1])),
            SYS_kill | SYS_tkill | SYS_rt_sigqueueinfo => {
                self.sends(tid, args[0], args[1]);
                self.process(tid, args[0] as i32);
            }
            SYS_tgkill | SYS_rt_tgsigqueueinfo => {
                self.sends(tid, args[1], args[2]);
                self.process(tid, args[0] as i32);
            }
            // Its process was seen where the descriptor was made.
            SYS_pidfd_send_signal => self.sends(tid, 0, args[1]),
            // Go asks so for each program that it starts, and for itself.
            SYS_pidfd_open | SYS_getpgid | SYS_getsid | SYS_prlimit64 | SYS_sched_rr_get_interval => {
                self.process(tid, args[0] as i32)
            }
            SYS_sched_getparam
            | SYS_sched_getscheduler
            | SYS_sched_getattr
            | SYS_sched_setparam
            | SYS_sched_setscheduler
            | SYS_sched_setattr => self.priority(tid, args[0] as i32),
            // The first argument says what the second is the number of: for getpriority 0 is a process, and for ioprio_get 1.
            SYS_getpriority | SYS_setpriority if args[0] == 0 => self.priority(tid, args[1] as i32),
            SYS_ioprio_get if args[0] == 1 => self.priority(tid, args[1] as i32),
            SYS_getpriority | SYS_setpriority | SYS_ioprio_get => {
                let what = "it asks for the priority of a group of processes, or of all processes of a user";
                self.gap(tid, "process", what.to_owned());
            }
            SYS_capget => match mem::words::<1>(tid, args[0]) {
                Ok([head]) => self.process(tid, (head >> 32) as i32),
                Err(error) => self.unread(call, error),
            },
            SYS_alarm | SYS_setitimer | SYS_timer_settime => {
                let who = mem::group(tid);
                self.state().timers.insert(who);
            }
            SYS_ptrace if mem::whose(args[1] as i32) == Whose::Work => {}
            SYS_process_vm_readv | SYS_process_vm_writev if mem::whose(args[0] as i32) == Whose::Work => {}
            SYS_ptrace | SYS_process_vm_readv | SYS_process_vm_writev => {
                self.gap(tid, "process", "it takes hold of a process that is not the work's".to_owned());
            }
            number => self.gap(tid, "call", format!("call {number} is not known to the recorder")),
        }
    }

    /// The work gives a socket an address.
    fn bind(&self, call: &Call, peer: Option<Peer>) {
        let by = self.state().spans.target(call.tid);
        match &peer {
            Some(Peer::Unix(path)) => {
                // The call makes the path, and it is refused where anything is there.
                let is_free = answer::stat(path, false).is_err_and(|error| error == ENOENT);
                self.make(call.tid, path, false);
                if is_free {
                    self.bound(call, by, peer);
                }
            }
            None => self.bound(call, by, None),
            Some(named) => {
                self.bound(call, by, None); // the socket is the work's own, whatever it gets
                let (mut is_ours, mut is_low) = (Ok(false), false);
                if let Peer::Inet(address) = named {
                    let port = address.port();
                    (is_ours, is_low) = (has_ours(call.tid), port != 0 && !may_have_port(call.tid, port));
                    if is_low || (1..1024).contains(&port) {
                        self.content(call.tid, FIRST_FREE_PORT);
                    }
                }
                self.state().asks.insert(call.tid, Asks { call: *call, peer, by, is_ours, is_low });
            }
        }
    }

    /// The work got this address of the machine, or was refused it, by whether the machine has it. In a network that the work
    /// made itself nothing is the machine's.
    fn rests_on(&self, target: usize, is_ours: Result<bool, i32>, address: SocketAddr) {
        match is_ours {
            Ok(true) => self.host_of(target, answer::address(address).into()),
            Ok(false) => {}
            Err(error) => {
                let what = format!("error {error} at the question which network it has");
                self.state().spans.gap(target, "network", b"", what);
            }
        }
    }

    /// Whether nobody can be at this loopback address, since the machine does not have it.
    fn is_off(&self, tid: i32, address: SocketAddr) -> bool {
        let at = SocketAddr::new(net::end(address.ip()), 0);
        at.ip().is_loopback() && mem::has_our_network(tid) && net::has_address(at) == Ok(false)
    }

    /// The protocol of the call's own socket, and 0 where nobody can tell (gVisor).
    fn protocol(&self, call: &Call) -> i32 {
        mem::socket_protocol(call.tid, call.args[0] as i32).unwrap_or(0)
    }

    /// The work asked for this address, and `gave` is what it got. No look at who has it can stand in for that: the kernel
    /// lists no TCP socket that does not listen, and whoever is there at a look can come or go before the call.
    fn asked(&self, asks: &Asks, gave: Option<i64>) {
        let Asks { call, peer, by, is_ours, is_low } = asks;
        let error = gave.map(|gave| i32::try_from(-gave).unwrap_or(EIO));
        let address = match peer {
            Some(Peer::Inet(address)) if c_long::from(call.nr) == SYS_bind => Some(*address),
            _ => None,
        };
        if let Some(address) = address
            && (error == Some(EADDRNOTAVAIL) || !net::is_everywhere(address.ip()))
        {
            self.rests_on(*by, *is_ours, address);
        }
        let why = match error {
            Some(0) => return self.bound(call, *by, peer.clone()),
            // The kernel says this of the call itself, and it would say the same on any machine.
            Some(EBADF | ENOTSOCK | EFAULT | EAFNOSUPPORT | EOPNOTSUPP | EDESTADDRREQ) => return,
            Some(EINVAL) if !self.is_mapped(call) => return,
            Some(EADDRNOTAVAIL) if address.is_some_and(|address| lacks(*is_ours, address)) => return,
            Some(EACCES) if *is_low => return,
            Some(EADDRINUSE) => match peer.as_ref().filter(|peer| !matches!(peer, Peer::Inet(at) if at.port() == 0)) {
                None => NO_PORT.to_owned(),
                Some(named) => match self.holders(call, named) {
                    // It can be one that the kernel does not list, or one that has gone since.
                    Ok(who) if !who.is_empty() && self.are_own(&who) => return,
                    Ok(_) => "somebody else has the address that the work asks for".to_owned(),
                    Err(EAGAIN) => net::why(EAGAIN),
                    Err(error) => return self.unread(call, error),
                },
            },
            Some(error) => format!("error {error} at the question for the address, and nothing says why"),
            None => "nobody could see whether the work got the address that it asks for".to_owned(),
        };
        let what = peer.as_ref().map_or("a socket without an address".to_owned(), |peer| self.named_peer(peer));
        self.state().spans.gap(*by, "network", b"", format!("{what}: {why}"));
    }

    /// Whether the call gives an IPv6 socket an address of IPv4. By a setting of the machine (`bindv6only`) it takes none.
    fn is_mapped(&self, call: &Call) -> bool {
        let is_six = |address: &Vec<u8>| address.starts_with(&(AF_INET6 as u16).to_ne_bytes());
        c_long::from(call.nr) == SYS_bind
            && mem::sockaddr(call.tid, call.args[1], call.args[2] as usize).is_ok_and(|address| {
                is_six(&address) && matches!(parse_peer(&address, call.tid), Some(Peer::Inet(at)) if at.is_ipv4())
            })
    }

    fn are_own(&self, sockets: &[u64]) -> bool {
        let state = self.state();
        sockets.iter().all(|one| state.own_sockets.contains_key(one))
    }

    /// Where the kernel lists the sockets of the network that this thread is in.
    fn tables(&self, call: &Call) -> PathBuf {
        let planted = self.settings.sockets.clone();
        planted.unwrap_or_else(|| PathBuf::from(format!("/proc/{}/net", call.tid)))
    }

    /// The kernel's numbers of the sockets that have this address.
    fn holders(&self, call: &Call, peer: &Peer) -> Result<Vec<u64>, i32> {
        match peer {
            Peer::Unix(_) => Ok(Vec::new()),
            Peer::Abstract(name) => {
                Ok(net::abstracts(&self.tables(call), name)?.into_iter().map(|(inode, _)| inode).collect())
            }
            Peer::Inet(address) => self.sockets(call, *address, net::holders),
        }
    }

    /// The kernel's numbers of the sockets that `of` finds for this address, under the protocol of the call's own socket.
    fn sockets(
        &self,
        call: &Call,
        address: SocketAddr,
        of: fn(&Path, i32, SocketAddr) -> Result<Vec<u64>, i32>,
    ) -> Result<Vec<u64>, i32> {
        let tables = self.tables(call);
        let mut all = match mem::socket_protocol(call.tid, call.args[0] as i32) {
            Ok(protocol) => of(&tables, protocol, address)?,
            // gVisor does not say it. Then whoever has the port under either protocol can be the one.
            Err(EOPNOTSUPP) => {
                let mut all = of(&tables, IPPROTO_TCP, address)?;
                all.extend(of(&tables, IPPROTO_UDP, address)?);
                all
            }
            Err(error) => return Err(error),
        };
        if address.is_ipv4() {
            let state = self.state();
            all.retain(|one| state.only_six.get(one) != Some(&true));
        }
        Ok(all)
    }

    /// A socket of the work's own has an address now. The kernel's number for it is what tells it from a stranger's socket
    /// that has the same address later.
    fn bound(&self, call: &Call, target: usize, peer: Option<Peer>) {
        let inode = mem::socket_inode(call.tid, call.args[0] as i32);
        let protocol = if let Some(Peer::Inet(_)) = &peer { self.protocol(call) } else { 0 };
        let mut state = self.state();
        state.own_sockets.extend(inode.map(|inode| (inode, target)));
        if let (Some(inode), Some(peer @ (Peer::Inet(_) | Peer::Abstract(_)))) = (inode, &peer) {
            state.addresses.insert(inode, peer.clone());
        }
        match peer {
            Some(Peer::Inet(address)) => {
                // Where the work did not say it, the machine does.
                let says = || match std::fs::read("/proc/sys/net/ipv6/bindv6only") {
                    Ok(set) => set.starts_with(b"1"),
                    Err(error) => error.kind() != std::io::ErrorKind::NotFound, // then it is of nobody but itself
                };
                let of_six = inode.filter(|_| address.is_ipv6());
                let only_six = of_six.is_some_and(|inode| *state.only_six.entry(inode).or_insert_with(says));
                state.has_port((protocol, address.port()), OwnPort { ip: address.ip(), only_six, by: target });
            }
            Some(Peer::Unix(path)) => {
                let (dir, name) = split(&path);
                let real = join(&state.owned.real_dir(dir), name);
                state.bound.insert(Peer::Unix(real), target);
            }
            Some(peer) => drop(state.bound.insert(peer, target)),
            None => {}
        }
    }

    /// A process or a thread is made.
    fn fork(&self, tid: i32, flags: u64) {
        if flags & CLONE_THREAD as u64 != 0 {
            return;
        }
        if flags & CLONE_PARENT as u64 != 0 {
            self.gap(
                tid,
                "process",
                "it made a process that is not below it, so nobody knows whose its uses are".to_owned(),
            );
        }
        if flags & CLONE_UNTRACED as u64 != 0 && !crate::notify::works() | (self.settings.way == Way::Trace) {
            self.gap(tid, "process", "it made a process that no tracer may watch".to_owned());
        }
        if flags & CLONE_NEWUSER as u64 != 0 {
            self.gave_away.store(true, Relaxed);
        }
        self.state().spans.fork(tid);
    }

    /// A priority is asked for, or set, which works or not by the one before. A process starts with the client's, so its own
    /// is a fact of the machine (`nice`); its threads are the same process. Another process's is never kept, also where that
    /// is one of the work's: somebody can change it at any moment.
    fn priority(&self, tid: i32, who: i32) {
        if who == 0 || mem::group(who) == mem::group(tid) {
            self.host(tid, "nice");
        } else {
            self.gap(tid, "process", "it asks for the priority of another process".to_owned());
        }
    }

    /// Whether another process may be asked for: the work's own, and the client, which lives as long as the work does.
    fn process(&self, tid: i32, who: i32) {
        // 0 is the caller's own group, and a number below it a group by its first process.
        if who == 0 {
            return;
        }
        let first = who.saturating_abs();
        let is_known = who != -1 && self.state().spans.is_known(first);
        if !is_known && (who == -1 || ![Whose::Work, Whose::Client].contains(&mem::whose(first))) {
            self.gap(tid, "process", "it asks for a process that is not the work's".to_owned());
        }
    }

    /// A signal goes to this thread or process, and 0 stands for one that is not told. A handler for a signal of a
    /// fault does not count ([`crate::filter::OF_A_FAULT`]), and yet such a signal can end a call of another one than
    /// the sender.
    fn sends(&self, tid: i32, to: u64, signal: u64) {
        if crate::filter::OF_A_FAULT.contains(&(signal as i32)) && to as i32 != tid {
            let what = format!("signal {signal} was sent, and nobody sees whether it ended a call");
            self.state().spans.gap(SHARED, "signal", b"", what);
        }
    }

    /// The network interfaces are asked for. A network of the work's own is another one than the engine can ask about.
    fn interfaces(&self, tid: i32) {
        if mem::has_our_network(tid) {
            self.host(tid, "interfaces");
        } else {
            self.gap(tid, "host", "the network interfaces of a network of its own".to_owned());
        }
    }

    /// A request goes to the kernel over a netlink socket. Its kind is in the second half of its first eight bytes.
    fn netlink(&self, call: &Call, at: u64) {
        match mem::words::<1>(call.tid, at).map(|[head]| (head >> 32) as u16) {
            Ok(RTM_GETLINK | RTM_GETADDR) => self.interfaces(call.tid),
            Ok(kind) => {
                self.gap(call.tid, "host", format!("a question about the network, netlink request {kind}"));
            }
            Err(error) => self.unread(call, error),
        }
    }

    fn messages(&self, call: &Call, at: u64, many: u64, step: u64) {
        // gVisor does not say which socket is one. Then a message without an address can be for it, and is read as one.
        let is_netlink = match mem::socket_name(call.tid, call.args[0] as i32) {
            Ok(name) => name == b"NETLINK",
            Err(_) => self.state().has_netlink && matches!(mem::words::<1>(call.tid, at), Ok([0])),
        };
        if is_netlink {
            for which in 0..many {
                // The third word of a message says where its parts are, and the first word of a part where that is.
                let part =
                    mem::words::<3>(call.tid, at + which * step).and_then(|[_, _, parts]| mem::words(call.tid, parts));
                match part {
                    Ok([part]) => self.netlink(call, part),
                    Err(error) => self.unread(call, error),
                }
            }
            return;
        }
        for which in 0..many {
            match mem::words::<6>(call.tid, at + which * step) {
                Ok([name, name_len, _, _, parts, len]) => {
                    if name != 0 {
                        self.peer(call, name, name_len & 0xffff_ffff);
                    }
                    if parts != 0 && self.mark.is_some() {
                        let files = mem::sent(call.tid, parts, len);
                        self.state().spans.sends(files);
                    }
                }
                Err(error) => return self.unread(call, error),
            }
        }
    }

    /// A lock of a file. One that waits has one answer, unless a timer ends the wait. One that only tries or asks tells whether somebody else held it, which
    /// nothing in the record explains unless the file is the unit's own.
    fn lock(&self, call: &Call, tries: bool) {
        let path = match mem::fd_path(call.tid, call.args[0] as i32) {
            Ok(path) => path,
            Err(EBADF | ENOENT) => return,
            Err(error) => return self.unread(call, error),
        };
        let has_timer = || self.state().timers.contains(&mem::group(call.tid));
        if (tries || has_timer()) && path.starts_with(b"/") && !self.is_new(call.tid, &path) {
            self.gap_at(call.tid, "lock", &path, "whether another process held a lock on it");
        }
    }

    /// Descriptors that the work is born with. Nothing opens them under the recorder's eye. With `piped` its input and
    /// its output are pipes to the recorder's own client, which says itself what it puts there, and it has only standard
    /// error beside them.
    pub fn inherited(&self, piped: bool) {
        let Ok(open) = std::fs::read_dir("/proc/self/fd") else {
            return self.blind("nobody could see which descriptors the work was born with".to_owned());
        };
        let mut open: Vec<i32> = open.filter_map(|entry| entry.ok()?.file_name().to_str()?.parse().ok()).collect();
        open.retain(|fd| !piped || *fd == 2);
        open.sort_unstable();
        for fd in open {
            let mut there: stat64 = unsafe { std::mem::zeroed() };
            if unsafe { fstat64(fd, &raw mut there) } != 0 {
                continue;
            }
            if unsafe { fcntl(fd, F_GETFD) } & FD_CLOEXEC != 0 {
                continue;
            }
            let how = unsafe { fcntl(fd, F_GETFL) };
            let writes_only = how & O_ACCMODE == O_WRONLY;
            let path = std::fs::read_link(format!("/proc/self/fd/{fd}"))
                .map(|path| path.into_os_string().into_encoded_bytes())
                .unwrap_or_default();
            let is_file = there.st_mode & S_IFMT == S_IFREG;
            // Whether standard error is a terminal is a fact of its own. What goes out over a pipe brings nothing in.
            let is_out = fd == 2 || (fd == 1 && unsafe { isatty(1) } != 1);
            if writes_only || path == b"/dev/null" || (is_out && !is_file) {
                continue;
            }
            if is_file && !path.ends_with(b" (deleted)") {
                self.content(0, &path);
            } else {
                let what = format!("descriptor {fd} was open at the start: {}", answer::text(&path));
                self.gap(0, "descriptor", what);
            }
        }
    }

    /// An address in words.
    fn named_peer(&self, peer: &Peer) -> String {
        match peer {
            Peer::Unix(path) => format!("unix {}", self.named(path)),
            Peer::Abstract(name) => format!("unix @{}", answer::text(name)),
            Peer::Inet(address) => address.to_string(),
        }
    }

    /// The name that the engine uses for a path: its path from the root, or the whole path where it is outside.
    fn named(&self, path: &[u8]) -> String {
        let root = self.settings.root.as_os_str().as_encoded_bytes();
        match path.strip_prefix(root) {
            Some(b"") if below(path, root) => ".".to_owned(),
            Some(rest) if below(path, root) => answer::text(&rest[1..]),
            _ => answer::text(path),
        }
    }

    /// The facts of a list of uses, and what of them moved while the work ran. `target` is the span whose list it is, and
    /// `results` what that unit was to make.
    fn facts(&self, items: &[Item], target: usize, results: &[PathBuf]) -> (Vec<Fact>, Vec<Gap>) {
        let state = &mut *self.state();
        let results = self.results(results);
        let (mut facts, mut moved) = (Vec::with_capacity(items.len()), Vec::new());
        let now = look_again(&state.answers, items);
        let listed: HashSet<Vec<u8>> = items
            .iter()
            .filter_map(|item| match item {
                Item::Path(place, NAMES) => Some(state.answers[*place].path.clone()),
                _ => None,
            })
            .collect();
        let own_names = state.own_names(&listed.iter().map(Vec::as_slice).collect(), target);
        let (mut asks_root, mut root_in) = (false, HashSet::new());
        for item in items {
            let (place, kind) = match item {
                Item::Host(what) => {
                    if !self.accepts("host", what) {
                        let (had, now) = (state.spans.targets[target].hosts.get(what), answer::host(what));
                        if had.is_some_and(|had| had.as_ref().is_some_and(|had| *had != now)) {
                            let what = format!("{what}: it changed while the work ran");
                            moved.push(Gap { kind: "host", at: Vec::new(), what });
                        }
                        facts.push((Ask::Host(what.clone().into_owned()), now));
                    }
                    continue;
                }
                Item::Variable(name) => {
                    facts.push((Ask::Variable(name.clone()), self.given.get(name).cloned().unwrap_or(Got::Unknown)));
                    continue;
                }
                Item::Place(name) => {
                    debug_assert!(!name.is_empty(), "who learned where the root is has to be named");
                    facts.push((Ask::Place(name.clone()), Got::Unknown));
                    continue;
                }
                // The root has its own items, which name the programs.
                Item::Handed(text) => {
                    let (name, told) = (name_in(text), self.told_by(text));
                    let beside = told.into_iter().filter(|place| !place.is_empty());
                    facts.extend(beside.map(|place| (Ask::Told(name.clone(), place), Got::Unknown)));
                    continue;
                }
                // Each once, however many programs know it.
                Item::Root(_) => {
                    if !std::mem::replace(&mut asks_root, true) {
                        facts.push((Ask::Place(String::new()), Got::Unknown));
                    }
                    continue;
                }
                Item::RootIn(name, _) => {
                    if root_in.insert(name) {
                        facts.push((Ask::Told(name.clone(), String::new()), Got::Unknown));
                    }
                    continue;
                }
                Item::Path(place, kind) => (*place, *kind),
            };
            // What a unit asked about its own result before it wrote it is no input, and neither is a directory that it
            // made to put a result in. Only the client can say what a result is: a file that the unit looked for, did not
            // find and then made, such as a cache, stays a question, because the next run would read what is there.
            let path = state.answers[place].path.clone();
            let is_own = state.owned.doer(&path).is_some_and(|by| state.spans.is_own(by, target));
            let is_new = state.owned.made_at(&path).is_some_and(|made| made.new);
            if is_own && results.iter().any(|at| below(&path, at) || is_new && below(at, &path)) {
                continue;
            }
            // Whoever runs it makes room for its results, and can lock them once they are made.
            if kind == WRITE && results.iter().any(|at| below(&path, at)) {
                continue;
            }
            // What is read only now is the same now.
            let is_fresh = state.answers[place].file.is_none();
            let now = now.get(&place);
            self.settle_with(&mut state.answers[place], now.map(|(end, _)| end));
            let had = &state.answers[place];
            // What the client accepts by its name is named and is no question. What the kernel makes up is another one at each
            // read, so that never is one then, also where it was the same by chance.
            let name = self.named(&path);
            let mut is_question = |kind: &'static str, has_moved: bool, what: &str| {
                // The client does not want this very one compared.
                if self.accepts_by_name(kind, &name) {
                    moved.push(Gap { kind, at: path.clone(), what: String::new() });
                    return false;
                }
                let is_named = self.accepts_by_name("moved", &format!("{name}: {what}"));
                let has_moved = has_moved || (is_named && answer::is_made_up(&path));
                if has_moved {
                    moved.push(Gap { kind: "moved", at: path.clone(), what: what.to_owned() });
                }
                !(has_moved && is_named)
            };
            match kind {
                FILE => {
                    let Some(got) = had.file.clone() else {
                        continue;
                    };
                    let has_moved = got == Got::Unknown
                        || had.moved
                        || (!is_fresh && now.is_some_and(|(end, _)| !is_same_file(had, &got, end)));
                    let had = &mut state.answers[place];
                    // It was read again just now, so its stamp stands for what it holds, as at a first look.
                    let is_told = !had.closed && !had.may_move;
                    if !has_moved && is_told && had.stamp.is_some_and(|(at, _)| mem::tick_is_over(at.ctime)) {
                        had.is_restamped = false;
                    }
                    if is_question("file", has_moved, "its content changed while the work ran, or can not be read") {
                        facts.push((Ask::File(self.named(&path)), got));
                    }
                }
                LINK => {
                    let Some(got) = had.link.clone() else {
                        continue;
                    };
                    let has_moved = had.moved || now.is_some_and(|(_, at)| !is_same_link(had, at));
                    if is_question("link", has_moved, "what is at the path changed while the work ran") {
                        facts.push((Ask::Link(self.named(&path)), got));
                    }
                }
                _ if had.right != 0 => {
                    let (Some(got), Some(right)) = (had.may.clone(), right(had.right)) else {
                        continue;
                    };
                    // Its list says that a directory may be read.
                    if kind == READ && listed.contains(&path) && got == Got::Found("yes".to_owned()) {
                        continue;
                    }
                    let has_moved =
                        got == Got::Unknown || had.moved || (!had.closed && got != answer::may(&path, right));
                    if is_question("may", has_moved, "whether it may be used so changed while the work ran") {
                        facts.push((Ask::May(self.named(&path), right.to_owned()), got));
                    }
                }
                _ => {
                    let Some(names) = had.names.clone() else {
                        continue;
                    };
                    let strayed = now.map_or_else(|| had.strayed.clone(), |(end, _)| State::strayed(had, end));
                    // A name of the span's own is not in the question, or stays there as it was at the listing.
                    let is_own = |name: &Vec<u8>| {
                        state.owned.doer(&join(&path, name)).is_some_and(|by| state.spans.is_own(by, target))
                    };
                    let has_moved = !strayed.iter().all(is_own);
                    let without = own_names.get(&path).map_or(&[][..], Vec::as_slice);
                    let kept: Vec<_> = names.into_iter().filter(|(name, _)| !without.contains(name)).collect();
                    let left_out = without.iter().map(|name| answer::text(name)).collect();
                    if is_question("dir", has_moved, "its list of names changed while the work ran") {
                        facts.push((Ask::Dir(self.named(&path), left_out), Got::Found(answer::list(&kept))));
                    }
                }
            }
        }
        (facts, moved)
    }

    /// Whether the client named this one, and not only its kind: `file: <path>` leaves that path out of the comparison,
    /// `moved: <path>: <what>` takes it out of the record. Its very text, or a beginning that ends with `*` (`file: lib/*`).
    fn accepts_by_name(&self, kind: &str, what: &str) -> bool {
        let mut named = self.settings.accepted.iter().filter(|one| one.contains(": ")).peekable();
        named.peek().is_some() && accept::takes(named, &format!("{kind}: {what}"))
    }

    /// Whether the client accepted this gap: by its kind, by its very text, or by a beginning that ends with `*`.
    fn accepts(&self, kind: &str, what: &str) -> bool {
        let text = if what.is_empty() { kind.to_owned() } else { format!("{kind}: {what}") };
        accept::takes(&self.settings.accepted, &text)
    }

    /// What others have beside the unit's own in the directories that it made for its results and listed.
    ///
    /// That such a directory was not there before is no question ([`World::facts`]). So without this, nothing would say that
    /// nobody else had put a name there before the unit listed it.
    fn others(&self, target: usize, results: &[PathBuf]) -> Vec<Fact> {
        let state = self.state();
        let results = self.results(results);
        let has_result = |dir: &&Vec<u8>| results.iter().any(|at| at != dir && below(at, dir));
        let listed = state.spans.targets[target].own_listed.iter().filter(has_result).map(Vec::as_slice);
        let listed: HashSet<&[u8]> = listed.collect();
        let own = state.own_names(&listed, target);
        let question = |dir: &&[u8]| {
            let names = own.get(*dir).map_or(&[][..], Vec::as_slice).iter().map(|name| answer::text(name));
            (Ask::Others(self.named(dir), names.collect()), Got::Found(answer::list(&[])))
        };
        listed.iter().map(question).collect()
    }

    /// Where the results of a unit are, with those that the client named for all.
    fn results<'a>(&'a self, results: &'a [PathBuf]) -> Vec<&'a [u8]> {
        results.iter().chain(&self.settings.results).map(|at| at.as_os_str().as_encoded_bytes()).collect()
    }

    /// Whether some process marked the begin of this unit.
    pub fn is_marked(&self, unit: &str) -> bool {
        self.state().spans.is_marked(unit)
    }

    /// See [`crate::Watched::at_start`].
    pub fn at_start(&self, unit: &str, files: &[PathBuf]) -> Vec<String> {
        let state = self.state();
        let Some((uses, held)) = state.spans.of_start(unit) else { return Vec::new() };
        let files: Vec<&[u8]> = files.iter().map(|at| at.as_os_str().as_encoded_bytes()).collect();
        let (mut early, mut late) = (BTreeSet::new(), BTreeSet::new());
        for (place, is_early) in uses {
            let had = &state.answers[place];
            if !files.iter().any(|at| below(&had.path, at)) {
                continue;
            }
            let now = || answer::stat(&had.path, true).ok().map(|there| (there.st_dev, there.st_ino));
            let file = had.stamp.map(|(stamp, _)| (stamp.dev, stamp.ino)).or_else(now);
            // What can not be asked any more can be one of those that were held.
            let is_held = file.map_or(!held.is_empty(), |file| held.contains(&file));
            if is_early && !is_held {
                early.insert(&had.path)
            } else {
                late.insert(&had.path)
            };
        }
        // Whoever names a path means all below it too.
        let is_whole = |path: &&&Vec<u8>| !late.iter().any(|at| below(at, path));
        early.iter().filter(is_whole).map(|path| self.named(path)).collect()
    }

    /// See [`crate::Watched::looked_at`].
    pub fn looked_at(&self, unit: &str, files: &[PathBuf]) -> bool {
        let state = self.state();
        let Some(target) = state.spans.span_of(unit) else { return true };
        let mut spans = state.spans.shared_with(target).0;
        spans.push(target);
        // Its directory can have another name too, by a link.
        let files: Vec<_> = files
            .iter()
            .map(|file| split(file.as_os_str().as_encoded_bytes()))
            .map(|(dir, name)| (dir, name, mem::realpath(dir)))
            .collect();
        let is_one = |path: &[u8]| {
            let (at, last) = split(path);
            files
                .iter()
                .any(|(dir, name, real)| last == *name && (at == *dir || real.is_some() && mem::realpath(at) == *real))
        };
        let path_of = |place: usize| &state.answers[place].path[..];
        spans.iter().any(|one| state.spans.looks(*one, path_of).is_none_or(|mut all| all.any(is_one)))
    }

    /// See [`crate::Watched::used_by`].
    pub fn used_by(&self, unit: &str, files: &[PathBuf], programs: &[PathBuf]) -> Vec<String> {
        let state = self.state();
        let Some(target) = state.spans.span_of(unit) else { return Vec::new() };
        let mut spans = state.spans.shared_with(target).0;
        spans.push(target);
        let files: Vec<&[u8]> = files.iter().map(|at| at.as_os_str().as_encoded_bytes()).collect();
        let is_in = |path: &[u8]| files.iter().any(|at| below(path, at));
        let known = |program: &PathBuf| {
            let path = mem::realpath(program.as_os_str().as_encoded_bytes())?;
            let there = answer::stat(&path, true).ok()?;
            Some(((there.st_dev, there.st_ino), state.spans.known_program(&path)?))
        };
        let programs: Vec<((u64, u64), By)> = programs.iter().filter_map(known).collect();
        // Those of them whose bytes the record has.
        let mut these: HashSet<By> = HashSet::new();
        let mut used: Vec<(&[u8], By)> = Vec::new();
        for (place, kind, by) in spans.iter().flat_map(|one| state.spans.users_of(*one)) {
            let had = &state.answers[place];
            if is_in(&had.path) {
                used.push((&had.path, by));
            } else if kind == FILE
                && let Some((stamp, _)) = &had.stamp
                && programs.iter().any(|(file, _)| *file == (stamp.dev, stamp.ino))
                && !self.accepts_by_name("file", &self.named(&had.path))
            {
                these.extend(programs.iter().filter(|(file, _)| *file == (stamp.dev, stamp.ino)).map(|(_, by)| *by));
            }
        }
        let is_others = |by: By| !state.spans.are_among(by, &these);
        let mut others: BTreeSet<&[u8]> = used.iter().filter(|(_, by)| is_others(*by)).map(|(path, _)| *path).collect();
        for one in &spans {
            let Some(crossed) = state.spans.crossed(*one) else { return Vec::new() };
            others
                .extend(crossed.iter().filter(|(path, by)| is_in(path) && is_others(**by)).map(|(path, _)| &path[..]));
        }
        // Whoever names a path means all below it too. What is below it comes in one piece, from its name with a slash on.
        let is_theirs = |at: &[u8]| {
            let from = [at, &b"/"[..]].concat();
            let next = others.range(&from[..]..).next();
            !others.contains(at) && next.is_none_or(|path| !below(path, at))
        };
        let mut found: BTreeSet<&[u8]> = BTreeSet::new();
        for (path, _) in used {
            let whole = files.iter().copied().find(|at| below(path, at) && is_theirs(at));
            found.extend(whole.or_else(|| Some(path).filter(|path| is_theirs(path))));
        }
        found.into_iter().map(|path| self.named(path)).collect()
    }

    /// What families of processes used outside the units.
    pub fn beside(&self) -> Vec<Fact> {
        let items = self.state().spans.beside();
        self.facts(&items, SHARED, &[]).0
    }

    /// What a unit used, or what belongs to no unit where none is named. `results` says what that unit was to make, and
    /// `parts` for which paths, with all below them, the client answers.
    pub fn seen_of(&self, unit: Option<&str>, results: &[PathBuf], parts: &[PathBuf]) -> Seen {
        let mut seen = Seen::default();
        self.has_moved(0); // the calls of threads that are gone
        let mut state = self.state();
        if !state.canary {
            let what = "recorder: it did not see the one look that only it knows of, so nothing that it says holds";
            seen.gaps.push(what.to_owned());
        }
        let span = unit.map_or(Ok(SHARED), |unit| state.spans.of(unit));
        // Without both marks nobody knows all that a unit used, and no record of it is ever used. So it gets what is surely its own,
        // and not all that the other units and the programs around them used, which can be a million files.
        let of_unit = unit.and_then(|unit| state.spans.span_of(unit)).unwrap_or(SHARED);
        let target = *span.as_ref().unwrap_or(&of_unit);
        let is_nobodys = span.is_err() && target == SHARED;
        seen.gaps.extend(span.err());
        let (shared, is_more) = if is_nobodys { (vec![SHARED], false) } else { state.spans.shared_with(target) };
        if is_more {
            seen.accepted
                .insert(format!("{}: what other processes than its own used outside the units", crate::PLUG_IN));
        }
        let mut new = Vec::new();
        for one in &shared {
            let (list, names) = state.spans.cut(*one);
            new.extend(list);
            seen.names.extend(names);
        }
        drop(state);
        for (whose, name, items) in new {
            seen.knows_root.extend(programs(&items));
            let (facts, moved) = self.facts(&items, whose, if target == SHARED { results } else { &[] });
            // What moved in a shared list counts for every unit that has the list, and not only for this one.
            let spans = &mut self.state().spans;
            moved.into_iter().for_each(|gap| *spans.targets[whose].gaps.entry(gap).or_default() += 1);
            seen.shared.push((name, facts));
        }
        let own = if target == SHARED { Vec::new() } else { self.state().spans.targets[target].items.clone() };
        seen.knows_root.extend(programs(&own));
        let (facts, moved) = self.facts(&own, target, results);
        seen.asked = facts;
        seen.asked.extend(self.others(target, results));
        let mut state = self.state();
        let results = self.results(results);
        let parts: Vec<&[u8]> = parts.iter().map(|at| at.as_os_str().as_encoded_bytes()).collect();
        let mut gaps: BTreeMap<Gap, u64> = moved.into_iter().map(|gap| (gap, 1)).collect();
        for whose in shared.iter().chain((target != SHARED).then_some(&target)) {
            let one = &state.spans.targets[*whose];
            // A fact of the machine that the client accepts is not asked again, so the record has to name it.
            let accepted = one.hosts.keys().filter(|what| self.accepts("host", what));
            seen.accepted.extend(accepted.map(|what| format!("host: {what}")));
            for (gap, times) in &one.gaps {
                *gaps.entry(gap.clone()).or_default() += times;
            }
        }
        for (Gap { kind, at, what }, times) in gaps {
            let is_result = results.iter().any(|result| below(&at, result))
                && state.owned.doer(&at).is_some_and(|by| state.spans.is_own(by, target));
            if is_result || parts.iter().any(|part| below(&at, part)) {
                continue;
            }
            let what = match (at.is_empty(), what.is_empty()) {
                (true, _) => what,
                (_, true) => self.named(&at),
                _ => format!("{}: {what}", self.named(&at)),
            };
            if self.accepts(kind, &what) {
                seen.accepted.insert(format!("{kind}: {what}"));
            } else if times > 1 {
                seen.gaps.push(format!("{kind}: {what} ({times} times)"));
            } else {
                seen.gaps.push(format!("{kind}: {what}"));
            }
        }
        if let Some(target) = unit.and_then(|unit| state.spans.span_of(unit)) {
            state.spans.is_told(target);
        }
        seen
    }
}

/// The name of a variable, of which this is `NAME=value`.
fn name_in(variable: &[u8]) -> String {
    answer::text(variable.split(|byte| *byte == b'=').next().unwrap_or(variable))
}

/// The programs that learned where the root is, in these uses ([`Item::Root`], [`Item::RootIn`]).
fn programs(items: &[Item]) -> impl Iterator<Item = String> + '_ {
    items.iter().filter_map(|item| match item {
        Item::Root(program) | Item::RootIn(_, program) => Some(program.clone()),
        _ => None,
    })
}

/// Whether a path outside `/proc` leads through a link there, or to what the kernel says about the process that looks. What it
/// says about the whole machine or about its mounts is the same for the recorder.
fn is_by_way_of_proc(path: &[u8], there: &There, follows: bool) -> bool {
    if path.starts_with(b"/proc/") {
        return false; // `World::own_view` has read it
    }
    if answer::is_through_proc(path, follows) {
        return true;
    }
    let Ok(found) = there else { return false };
    let me = format!("/proc/{}/", std::process::id());
    let about_me = |real: Vec<u8>| {
        let what = real.strip_prefix(me.as_bytes())?;
        Some(![&b"mountinfo"[..], b"mounts", b"cgroup"].contains(&what))
    };
    let real = || {
        let (dir, name) = split(path);
        if follows { mem::realpath(path) } else { mem::realpath(dir).map(|dir| join(&dir, name)) }
    };
    answer::is_on_made_up(path, found) && real().and_then(about_me).unwrap_or(false)
}

/// The gap of such a path. The recorder looks from its own process, so there it sees its own files and not those of the work.
fn by_way_of_proc(is_so: bool) -> Option<(&'static str, String)> {
    is_so.then(|| ("process", "it leads through /proc/self by another way".to_owned()))
}

/// Under what the open version of a path is kept, or of a right that a question of this kind is about. No path has a zero
/// byte.
fn key(path: &[u8], kind: u8) -> Cow<'_, [u8]> {
    match right(kind) {
        Some(_) => Cow::Owned([path, &[0, kind]].concat()),
        None => Cow::Borrowed(path),
    }
}

/// What a look found, or its error.
type There = Result<stat64, i32>;

/// Looks again at each path of these that the work did not change itself: at the path itself, and at what is at its end. Where nobody
/// asked for the end of a link, the link stands for it. A look waits for the disk or the kernel and not for this process, so many go
/// side by side.
fn look_again(answers: &[Answers], items: &[Item]) -> HashMap<usize, (There, There)> {
    let place = |item: &Item| match item {
        Item::Path(place, _) if !answers[*place].closed && answers[*place].right == 0 => Some(*place),
        _ => None,
    };
    let mut places: Vec<usize> = items.iter().filter_map(place).collect();
    places.sort_unstable();
    places.dedup();
    let look = |place: &usize| {
        let had = &answers[*place];
        let at = answer::stat(&had.path, false);
        // What is no link is at its own end.
        let leads_on = at.as_ref().is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK) && had.has_end();
        (*place, (if leads_on { answer::stat(&had.path, true) } else { at }, at))
    };
    let threads = std::thread::available_parallelism().map_or(1, usize::from).min(places.len() / 256).min(8);
    if threads < 2 {
        return places.iter().map(look).collect();
    }
    let look_at = |part: &[usize]| part.iter().map(look).collect::<Vec<_>>();
    std::thread::scope(|scope| {
        let parts = places.chunks(places.len().div_ceil(threads));
        let begin = |part| (part, std::thread::Builder::new().spawn_scoped(scope, move || look_at(part)));
        let parts: Vec<_> = parts.map(begin).collect();
        // Where the system gives no more threads, this one looks itself.
        let found = |(part, thread): (_, std::io::Result<std::thread::ScopedJoinHandle<_>>)| {
            thread
                .map_or_else(|_| look_at(part), |one| one.join().expect("a look that fails is an answer and no panic"))
        };
        parts.into_iter().flat_map(found).collect()
    })
}

/// What is at the end of a path once the tick of the clock is over in which it changed: from then on each write to it moves its
/// stamp. `None` where somebody writes to it all the time, or it is no file any more.
fn steady(path: &[u8], mut found: stat64) -> Option<stat64> {
    for _ in 0..5 {
        mem::outlast(answer::stamp(&found).ctime);
        let there = answer::stat(path, true).ok().filter(|there| there.st_mode & S_IFMT == S_IFREG)?;
        if answer::stamp(&there) == answer::stamp(&found) {
            return Some(there);
        }
        found = there;
    }
    None
}

/// The file or the link that is at a path itself.
fn file_at(path: &[u8]) -> Option<stat64> {
    answer::stat(path, false).ok().filter(|there| [S_IFREG, S_IFLNK].contains(&(there.st_mode & S_IFMT)))
}

/// Whether another stamp than this one, which a look has just found, can come from one of the calls that were on their way before it. One
/// alone that gave the file another stamp by then has been made.
fn is_moving(moves: &[Move], now: Stamp) -> bool {
    moves.iter().filter(|one| one.is_of(now)).any(|one| one.is_beside || one.from == now)
}

/// Whether a file still is as the work met it: the very one, by its stamp. Somebody can have put other content there for a while, and at
/// the end it holds again what it held. Where the stamp can not tell of each write, what the file holds has to be the same as well.
fn is_same_file(had: &Answers, got: &Got, there: &There) -> bool {
    let holds_it = || answer::file(&had.path, there) == *got;
    let Some((was, mode)) = had.stamp else { return holds_it() };
    let Ok(found) = there else { return false };
    let now = answer::stamp(found);
    let is_it = if had.may_move { is_written_as(now, was) } else { now == was };
    is_it && found.st_mode == mode && (!had.may_move && !had.is_restamped && had.held.is_none() || holds_it())
}

/// Whether two stamps are of one file, with no write to it in between. Another name for it moves only the time of the last change.
fn is_written_as(one: Stamp, other: Stamp) -> bool {
    let written = |at: Stamp| (at.dev, at.ino, at.size, at.mtime);
    written(one) == written(other)
}

/// What stands for the link that was just found at a path, or nothing where no link is there, or one that the kernel makes up.
fn link_at(path: &[u8], there: &stat64) -> Option<(Stamp, bool)> {
    let is_one = there.st_mode & S_IFMT == S_IFLNK && !answer::is_made_up(path) && !answer::is_on_made_up(path, there);
    let stamp = answer::stamp(there);
    is_one.then(|| (stamp, mem::tells(path, stamp.ctime)))
}

/// Whether the link at a path is still the one that the work met there. One that was turned and turned back says what it said, and yet
/// the work can have gone elsewhere in between; its stamp is another one. A link that was young at the first look can have the
/// stamp of the next one, and says something else then.
fn is_same_link(had: &Answers, there: &There) -> bool {
    let is_still = |(was, _): (Stamp, bool)| there.as_ref().is_ok_and(|there| answer::stamp(there) == was);
    had.link_at.is_none_or(is_still)
        && (had.link_at.is_some_and(|(_, stands)| stands)
            || had.link.as_ref().is_none_or(|got| *got == answer::link(&had.path, there)))
}

/// What a process reads about itself in `/proc` that says only what it did so far, or that the record holds as a question
/// already: its variables, its limits, its priority (`stat`, `sched`) and who it is.
const OF_ITSELF: &[&[u8]] = &[
    b"",
    b"auxv",
    b"children",
    b"cmdline",
    b"comm",
    b"environ",
    b"fdinfo",
    b"io",
    b"limits",
    b"maps",
    b"numa_maps",
    b"oom_score",
    b"pagemap",
    b"sched",
    b"schedstat",
    b"smaps",
    b"smaps_rollup",
    b"stack",
    b"stat",
    b"statm",
    b"status",
    b"syscall",
    b"task",
    b"wchan",
];

/// The questions by `ioctl` that ask for a name, an address, whether an interface is up, or its number.
const INTERFACES: &[u64] = &[0x8910, 0x8912, 0x8913, 0x8915, 0x8933];

const KNOWN_DEVICES: &[&[u8]] = &[
    b"/dev/null",
    b"/dev/zero",
    b"/dev/full",
    b"/dev/tty",
    b"/dev/pts",
    b"/dev/ptmx",
    b"/dev/urandom",
    b"/dev/random",
];

/// Whether a thread that makes a call has the network that the recorder has. The kernel does not make the call of one that has
/// ended since, so nothing rests on that.
fn has_ours(tid: i32) -> Result<bool, i32> {
    mem::shares_our_network(tid).or_else(|error| if mem::is_dead(tid) { Ok(false) } else { Err(error) })
}

/// Whether the machine does not have this address, or the thread is in a network of its own.
fn lacks(is_ours: Result<bool, i32>, address: SocketAddr) -> bool {
    match is_ours {
        Ok(true) => answer::host(&answer::address(address)) == Got::Found(answer::NOT_HERE.to_owned()),
        is_ours => is_ours == Ok(false),
    }
}

/// Whether this thread may have this port, as far as the machine's setting goes.
fn may_have_port(tid: i32, port: u16) -> bool {
    let first = std::fs::read(answer::path(FIRST_FREE_PORT)).ok();
    let first = first.and_then(|text| std::str::from_utf8(&text).ok()?.trim().parse::<u32>().ok());
    first.is_none_or(|first| u32::from(port) >= first) || mem::may_take_any_port(tid)
}

fn parse_peer(address: &[u8], tid: i32) -> Option<Peer> {
    let family = u16::from_ne_bytes(address.get(..2)?.try_into().ok()?) as i32;
    let port = |address: &[u8]| Some(u16::from_be_bytes(address.get(2..4)?.try_into().ok()?));
    match family {
        AF_UNIX => {
            let name = &address[2..];
            match name.first() {
                None => None, // unnamed: the kernel picks an address
                Some(0) => Some(Peer::Abstract(name[1..].to_vec())),
                Some(_) => {
                    let name = name.split(|byte| *byte == 0).next().unwrap_or(b"");
                    Some(Peer::Unix(mem::absolute(tid, AT_FDCWD, name)))
                }
            }
        }
        AF_INET => {
            let ip = std::net::Ipv4Addr::from(<[u8; 4]>::try_from(address.get(4..8)?).ok()?);
            Some(Peer::Inet(SocketAddr::new(ip.into(), port(address)?)))
        }
        AF_INET6 => {
            let ip = std::net::Ipv6Addr::from(<[u8; 16]>::try_from(address.get(8..24)?).ok()?);
            // The interface counts only for an address that each interface can have.
            let scope = address.get(24..28).and_then(|scope| scope.try_into().ok()).map_or(0, u32::from_ne_bytes);
            Some(Peer::Inet(match ip.to_canonical() {
                IpAddr::V6(ip) if ip.is_unicast_link_local() => SocketAddrV6::new(ip, port(address)?, 0, scope).into(),
                ip => SocketAddr::new(ip, port(address)?),
            }))
        }
        _ => None, // AF_UNSPEC undoes a connection
    }
}

/// For the tests of who waits for the answer to a call.
#[cfg(test)]
impl World {
    pub fn asks_for(&self, tid: i32, at: SocketAddr) -> Asks {
        let call = Call { tid, nr: SYS_bind as i32, arch: 0, args: [0; 6] };
        Asks { call, peer: Some(Peer::Inet(at)), by: SHARED, is_ours: Ok(true), is_low: false }
    }

    pub fn gaps_of_all(&self) -> Vec<String> {
        self.state().spans.targets.iter().flat_map(|of| of.gaps.keys().map(|gap| gap.what.clone())).collect()
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::answer::tests::{MISSES_MAPS, NOBODY_TELLS};
    use crate::mem::tests::LATER_MS;
    use crate::nobody::{AGAIN_MS, tests::PLANTED};
    use crate::span::Target;
    use std::os::fd::AsRawFd;

    /// What the kernel says of who writes to a file.
    #[derive(Clone, Copy, Debug, PartialEq)]
    enum Says {
        /// Who does.
        All,
        /// Nothing, as of a file of another user.
        Nothing,
        /// That nobody does, also where somebody has it mapped. An old file stands for its time all the same.
        NobodyOnLayers,
        /// The same, and the time says nothing either.
        Nobody,
    }

    impl Says {
        /// Has it say so in this thread from now on.
        fn set(self) {
            NOBODY_TELLS.set(self == Self::Nothing);
            MISSES_MAPS.set(matches!(self, Self::NobodyOnLayers | Self::Nobody));
            PLANTED.set(match self {
                Self::All | Self::Nothing => None,
                Self::NobodyOnLayers => Some(Some(60_000)),
                Self::Nobody => Some(None),
            });
        }
    }

    /// Where the clock of the stamps is coarse, a file can change right after it was read and keep its stamp. By the end of a long
    /// read it is old, and it was not when that began.
    #[test]
    #[cfg_attr(
        not(a_change_can_keep_its_stamp),
        ignore = "not checked on this kernel: a change always moves the stamp here"
    )]
    fn no_digest_is_kept_of_a_file_that_was_young_when_the_read_began() {
        use std::os::unix::fs::FileExt;
        let world = World::new(Settings::default(), &[], String::new());
        let at = std::env::temp_dir().join(format!("observer-young-{}", std::process::id()));
        std::fs::write(&at, vec![b'a'; 16 << 20]).unwrap();
        let path = at.as_os_str().as_encoded_bytes();
        let begins_with = |byte: u8| {
            std::fs::File::options().write(true).open(&at).unwrap().write_all_at(&[byte], 0).unwrap();
        };
        // Few changes keep the stamp, so it goes on until some did.
        let (mut kept_its_stamp, mut tries) = (0, 0_u32);
        while kept_its_stamp < 12 && tries < 2000 {
            let byte = (tries * 2) as u8;
            tries += 1;
            begins_with(byte);
            let there = answer::stat(path, true).unwrap();
            let stamp = answer::stamp(&there);
            let mut had = Answers { path: path.to_vec(), stamp: Some((stamp, there.st_mode)), ..Answers::default() };
            std::thread::scope(|scope| {
                scope.spawn(|| {
                    std::thread::sleep(std::time::Duration::from_micros(300));
                    begins_with(byte + 1);
                });
                world.settle(&mut had);
            });
            if answer::stamp(&answer::stat(path, true).unwrap()) != stamp {
                continue; // the stamp says that it is another one now
            }
            kept_its_stamp += 1;
            let known = world.digests().get(&stamp).cloned();
            assert!(
                known.is_none_or(|sum| Ok(sum) == answer::hash(path)),
                "try {tries}: the digest of what it held before"
            );
        }
        std::fs::remove_file(&at).unwrap();
        println!("it changed and kept its stamp {kept_its_stamp} times of {tries}");
        assert!(kept_its_stamp > 0, "not checked: no change kept its stamp");
    }

    /// The same for a directory: a name that comes behind who lists it, in the tick of the last change, leaves the stamp as it was.
    #[test]
    #[cfg_attr(
        not(a_change_can_keep_its_stamp),
        ignore = "not checked on this kernel: a change always moves the stamp here"
    )]
    fn no_stamp_is_kept_for_a_listing_of_a_directory_that_was_young_when_it_began() {
        let at = std::env::temp_dir().join(format!("observer-young-names-{}", std::process::id()));
        std::fs::create_dir(&at).unwrap();
        let path = at.as_os_str().as_encoded_bytes();
        let makes = |name: String| drop(std::fs::File::create(at.join(name)).unwrap());
        let stamp = || answer::stamp(&answer::stat(path, true).unwrap());
        let (mut missed, mut wrong) = (0, 0);
        for time in 0..40 {
            makes(format!("first{time}"));
            let was = stamp();
            let mut had = Answers { path: path.to_vec(), ..Answers::default() };
            // One more name comes behind the reader, and the rest of the listing takes long.
            let listed = had.list(|path| {
                let names = answer::names(path);
                makes(format!("second{time}"));
                std::thread::sleep(std::time::Duration::from_millis(25));
                names
            });
            assert_eq!(listed, Ok(()));
            if stamp() == was {
                missed += 1;
                wrong += usize::from(had.names_at.is_some());
            }
        }
        std::fs::remove_dir_all(&at).unwrap();
        println!("a name came behind the listing and left the stamp as it was {missed} times of 40");
        assert!(missed > 0, "not checked: no new name left the stamp as it was");
        assert_eq!(wrong, 0, "of {missed}: the stamp stands for a listing without that name");
    }

    /// The recorder looks while the call of the work waits, and the work reads the file once it goes on. Where the clock of the
    /// stamps is coarse, somebody can write to a young file in between and leave it its stamp, and nothing would tell the two
    /// contents apart.
    #[test]
    fn what_the_work_reads_after_a_look_at_a_young_file_is_what_the_look_says_or_has_another_stamp() {
        let world = World::new(Settings::default(), &[], String::new());
        let at = std::env::temp_dir().join(format!("observer-behind-{}", std::process::id()));
        let path = at.as_os_str().as_encoded_bytes();
        let me = std::process::id().cast_signed();
        let (mut unseen, mut early) = (0, 0);
        for time in 0..40 {
            std::fs::write(&at, format!("{time:03} before")).unwrap();
            world.look(me, path);
            {
                let state = world.state();
                early += usize::from(!mem::tick_is_over(state.answers[state.places[path]].stamp.unwrap().0.ctime));
            }
            std::fs::write(&at, format!("{time:03} behind")).unwrap();
            let mut state = world.state();
            let place = state.places[path];
            let had = &state.answers[place];
            let (stamp, _) = had.stamp.expect("a file has a stamp");
            let is_noticed = answer::stamp(&answer::stat(path, true).unwrap()) != stamp;
            let is_right = had.file.as_ref().is_some_and(|got| *got == Got::Found(answer::hash(path).unwrap()));
            unseen += usize::from(!is_noticed && !is_right);
            world.close_one(&mut state, place);
        }
        std::fs::remove_file(&at).unwrap();
        // From kernel 6.13 on a look at a file gives the next change of it a finer time, so only the first number can tell there.
        assert_eq!(
            (early, unseen),
            (0, 0),
            "of 40: the work went on in the tick of the change; it got what no record names"
        );
    }

    /// A file gets its time as a `write` begins, and the bytes come after that. So the work can read a part of a write that began
    /// long before the look, and the file has the same stamp at the end and other bytes. The look reads such a file too, and where
    /// that takes longer than the write, the work gets all of it: then the last line counts none.
    #[test]
    fn what_the_work_reads_in_the_middle_of_a_long_write_is_what_the_record_says_or_a_gap() {
        use std::os::unix::fs::FileExt;
        let _alone = mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        const SIZE: usize = 256 << 20;
        let world = World::new(Settings::default(), &[], String::new());
        let at = std::env::temp_dir().join(format!("observer-long-{}", std::process::id()));
        let path = at.as_os_str().as_encoded_bytes();
        let me = std::process::id().cast_signed();
        std::fs::write(&at, vec![b'a'; SIZE]).unwrap();
        let last = |of: &std::fs::File| {
            let mut byte = [0];
            of.read_exact_at(&mut byte, SIZE as u64 - 1).unwrap();
            byte[0]
        };
        let (mut in_the_middle, mut wrong) = (0, 0);
        for (letter, is_told) in (b'b'..=b'g').zip([true, false].into_iter().cycle()) {
            NOBODY_TELLS.set(!is_told);
            std::thread::sleep(std::time::Duration::from_millis(30));
            let before = answer::stamp(&answer::stat(path, true).unwrap());
            let all = vec![letter; SIZE];
            let (reader, writer) =
                (std::fs::File::open(&at).unwrap(), std::fs::File::options().write(true).open(&at).unwrap());
            let read = std::thread::scope(|scope| {
                scope.spawn(move || writer.write_all_at(&all, 0).unwrap());
                while answer::stamp(&answer::stat(path, true).unwrap()) == before {
                    std::hint::spin_loop();
                }
                // By now the time says that nothing changes any more. A fast machine writes all of it in 25 ms.
                while !mem::tells(path, answer::stamp(&answer::stat(path, true).unwrap()).ctime) {
                    std::hint::spin_loop();
                }
                world.look(me, path);
                last(&reader)
            });
            let mut state = world.state();
            let place = state.places[path];
            let stamp = state.answers[place].stamp.expect("a file has a stamp").0;
            let is_noticed = answer::stamp(&answer::stat(path, true).unwrap()) != stamp;
            world.close_one(&mut state, place);
            if read != letter && !is_noticed {
                in_the_middle += 1;
                wrong += usize::from(state.answers[place].file != Some(Got::Unknown));
            }
        }
        std::fs::remove_file(&at).unwrap();
        println!(
            "the work read what the write had not come to yet, and the stamp said nothing of it, {in_the_middle} times of 6"
        );
        assert_eq!(wrong, 0, "of {in_the_middle}: the record says that the work read what came only after that");
    }

    /// Who has a file mapped for writing changes it with no call, and only the first change of a page moves its time. The kernel
    /// still says so where the descriptor is closed.
    #[test]
    fn what_somebody_writes_through_a_map_from_before_the_look_is_no_answer() {
        // A process that another test makes has this map too until its program starts, and so holds the file open.
        let _alone = mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let world = World::new(Settings::default(), &[], String::new());
        let at = std::env::temp_dir().join(format!("observer-mapped-{}", std::process::id()));
        let path = at.as_os_str().as_encoded_bytes();
        let me = std::process::id().cast_signed();
        // Writes these letters one after the other. The work asks after the first. Gives what the record says of it, or nothing where
        // the kernel wrote the page out to the disk in between: then the next letter moves the time, and that shows nothing.
        let once = |letters: &[u8], says: Says| {
            says.set();
            std::fs::write(&at, "a").unwrap();
            let file = std::fs::File::options().read(true).write(true).open(&at).unwrap();
            let map = unsafe { mmap(std::ptr::null_mut(), 1, PROT_READ | PROT_WRITE, MAP_SHARED, file.as_raw_fd(), 0) };
            assert_ne!(map, MAP_FAILED);
            drop(file);
            let put = |letter: u8| unsafe { map.cast::<u8>().write_volatile(letter) };
            put(letters[0]);
            std::thread::sleep(std::time::Duration::from_millis(30));
            world.look(me, path);
            letters[1..].iter().copied().for_each(put);
            assert_eq!(unsafe { munmap(map, 1) }, 0);
            let mut state = world.state();
            let place = state.places[path];
            let stamp = state.answers[place].stamp.expect("a file has a stamp").0;
            let is_shown = answer::stamp(&answer::stat(path, true).unwrap()) == stamp;
            world.close_one(&mut state, place);
            is_shown.then(|| state.answers[place].file.clone())
        };
        let recorded = |letters: &[u8], says: Says| {
            let shown = (0..10).find_map(|_| once(letters, says));
            shown.expect("the write moved the time in each of ten scenes, so this shows nothing")
        };
        for says in [Says::All, Says::Nothing, Says::NobodyOnLayers, Says::Nobody] {
            let changed = recorded(b"bc", says);
            let unchanged = recorded(b"b", says);
            let sum = answer::hash(path).unwrap();
            assert_eq!(changed, Some(Got::Unknown), "{says:?}: the work read `b`, and the file holds `c`");
            assert_eq!(unchanged, Some(Got::Found(sum)), "{says:?}: somebody had it open and changed nothing");
        }
        std::fs::remove_file(&at).unwrap();
    }

    /// Where nobody tells who writes to a file, the answer that one unit got does not stand for the next one by the stamp alone.
    #[test]
    fn what_somebody_writes_through_a_map_after_the_answer_is_seen_though_nobody_tells() {
        let _alone = mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let at = std::env::temp_dir().join(format!("observer-mapped-after-{}", std::process::id()));
        let path = at.as_os_str().as_encoded_bytes();
        // Whether the time stayed. The kernel can write the page out to the disk at any moment, and the next letter moves the time then.
        let is_shown = |next: u8, is_same: bool| {
            std::fs::write(&at, "a").unwrap();
            let file = std::fs::File::options().read(true).write(true).open(&at).unwrap();
            let map = unsafe { mmap(std::ptr::null_mut(), 1, PROT_READ | PROT_WRITE, MAP_SHARED, file.as_raw_fd(), 0) };
            assert_ne!(map, MAP_FAILED);
            let put = |letter: u8| unsafe { map.cast::<u8>().write_volatile(letter) };
            put(b'b');
            std::thread::sleep(std::time::Duration::from_millis(100));
            let world = World::new(Settings::default(), &[], String::new());
            world.look(std::process::id().cast_signed(), path);
            let mut state = world.state();
            let place = state.places[path];
            world.settle(&mut state.answers[place]);
            let had = &state.answers[place];
            let got = had.file.clone().unwrap();
            assert_eq!(got, Got::Found(answer::hash(path).unwrap()));
            put(next);
            let there = answer::stat(path, true);
            let now = answer::stamp(there.as_ref().unwrap());
            let has_stayed = had.stamp.is_some_and(|(at, _)| at == now);
            if has_stayed {
                assert_eq!(is_same_file(had, &got, &there), is_same, "it held `b`, and now {:?}", char::from(next));
            }
            assert_eq!(unsafe { munmap(map, 1) }, 0);
            has_stayed
        };
        for says in [Says::Nothing, Says::NobodyOnLayers, Says::Nobody] {
            says.set();
            for (next, is_same) in [(b'b', true), (b'c', false)] {
                let shown = (0..10).any(|_| is_shown(next, is_same));
                assert!(shown, "{says:?}: the write moved the time in each of ten scenes, so this shows nothing");
            }
        }
        std::fs::remove_file(&at).unwrap();
    }

    /// Where the time of a file says nothing of who writes to it, its digest stands for its stamp once it was the same in two reads a
    /// minute apart, by whichever recorders. Where it does once the file is old enough, that is so without a second read.
    #[test]
    fn a_digest_stands_for_a_stamp_after_a_second_read_or_once_the_file_is_old_where_that_is_enough() {
        let _alone = mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let at = std::env::temp_dir().join(format!("observer-again-{}", std::process::id()));
        let path = at.as_os_str().as_encoded_bytes();
        std::fs::write(&at, "a").unwrap();
        std::thread::sleep(std::time::Duration::from_millis(100));
        let stamp = answer::stamp(&answer::stat(path, true).unwrap());
        let sum = answer::hash(path).unwrap();
        // What the client gets from a unit that reads the file: when the first read of it was, or that its digest stands.
        let look = |once: Option<(&str, i64)>, known: Option<&str>| {
            let once = once.map(|(sum, at)| (stamp, (sum.to_owned(), at)));
            let known = known.map(|sum| (stamp, sum.to_owned()));
            let settings = Settings {
                once: std::sync::Arc::new(once.into_iter().collect()),
                known: std::sync::Arc::new(known.into_iter().collect()),
                ..Settings::default()
            };
            let world = World::new(settings, &[], String::new());
            world.look(std::process::id().cast_signed(), path);
            let mut state = world.state();
            let place = state.places[path];
            world.settle(&mut state.answers[place]);
            assert_eq!(state.answers[place].file, Some(Got::Found(sum.clone())));
            let is_held = state.answers[place].held.is_some();
            let read = world.read_now();
            assert!(read.iter().all(|one| one.content == sum && one.stamp == stamp), "{read:?}");
            (is_held, read.into_iter().map(|one| one.first).collect::<Vec<_>>())
        };
        const STANDS: Option<i64> = None;
        Says::Nobody.set();
        let first_of = |(is_held, read): (bool, Vec<Option<i64>>)| match read[..] {
            [Some(first)] if is_held => first,
            _ => panic!("the first read stands for nothing: {read:?}"),
        };
        let first = first_of(look(None, None));
        assert_eq!(look(Some((&sum, first)), None), (true, vec![]), "the client has the first read");
        assert_eq!(look(Some((&sum, first - AGAIN_MS)), None), (true, vec![]), "the write can still go on");
        LATER_MS.set(2 * AGAIN_MS);
        assert_eq!(look(Some((&sum, first - AGAIN_MS / 2)), None), (true, vec![]), "it was too soon after the first");
        assert_eq!(look(Some((&sum, first - AGAIN_MS)), None), (false, vec![STANDS]));
        assert_eq!(look(None, Some(&sum)), (false, vec![]), "nothing is read any more");
        let anew = first_of(look(Some(("another", first - AGAIN_MS)), None));
        assert!(anew >= first, "it held something else at the first read");
        LATER_MS.set(0);
        Says::NobodyOnLayers.set();
        assert_eq!(look(None, None), (true, vec![]), "the file is young");
        LATER_MS.set(AGAIN_MS);
        assert_eq!(look(None, None), (false, vec![STANDS]));
        LATER_MS.set(0);
        Says::All.set();
        assert_eq!(look(None, None), (false, vec![STANDS]));
        std::fs::remove_file(&at).unwrap();
    }

    /// What a unit wrote itself is no question of it, whichever of its processes wrote it, so nobody waits for the clock where it
    /// is read back at once, as an assembler reads what the compiler has just written. What a stranger wrote is waited for.
    #[test]
    fn a_unit_that_reads_back_what_it_wrote_does_not_wait() {
        let settings = Settings { mark: Some("/of-this-test".into()), ..Settings::default() };
        let world = World::new(settings, &[], String::new());
        let at = std::env::temp_dir().join(format!("observer-back-{}", std::process::id()));
        std::fs::create_dir_all(&at).unwrap();
        let _held = mem::STARTS.lock();
        let mut worker = std::process::Command::new("/bin/sh")
            .args(["-c", "sleep 60 & echo $!; sleep 60 & echo $!; read end; kill %1 %2"])
            .stdin(std::process::Stdio::piped())
            .stdout(std::process::Stdio::piped())
            .spawn()
            .unwrap();
        let mut says = std::io::BufRead::lines(std::io::BufReader::new(worker.stdout.take().unwrap()));
        let [compiler, assembler] = [(); 2].map(|()| says.next().unwrap().unwrap().parse::<i32>().unwrap());
        let first = worker.id().cast_signed();
        world.begins(first);
        world.state().spans.look(first, b"/of-this-test/begin/one");
        let targets = [compiler, assembler].map(|tid| world.state().spans.target(tid));
        // In how many of 40 tries the reader went on in the tick in which the file was written.
        let went_on = |of: &str, writer: Option<i32>, reader: i32| {
            (0..40)
                .filter(|time| {
                    let file = at.join(format!("{of}-{time}"));
                    let path = file.as_os_str().as_encoded_bytes();
                    if let Some(writer) = writer {
                        world.open(writer, path, O_CREAT | O_WRONLY | O_TRUNC);
                    }
                    std::fs::write(&file, of).unwrap();
                    world.open(reader, path, O_RDONLY);
                    !mem::tick_is_over(answer::stamp(&answer::stat(path, true).unwrap()).ctime)
                })
                .count()
        };
        let alone = went_on("alone", Some(compiler), compiler);
        let other = went_on("other", Some(compiler), assembler);
        let stranger = went_on("stranger", None, assembler);
        drop(worker.stdin.take());
        worker.wait().unwrap();
        std::fs::remove_dir_all(&at).unwrap();
        assert!(targets[0] == targets[1] && targets[0] != SHARED, "both are in the unit: {targets:?}");
        assert!(alone >= 10 && other >= 10, "of 40, one process {alone} and two processes {other}");
        assert_eq!(stranger, 0, "what a stranger wrote is waited for");
    }

    /// The unit gives a file another name, and with that another stamp. Whether the file is still what the unit read can hang on when
    /// the unit asked for it and on what a stranger did to it before that call was over.
    #[test]
    fn a_file_is_the_same_after_the_unit_s_own_link_unless_a_stranger_wrote_to_it() {
        #[derive(Debug, PartialEq)]
        enum Asks {
            Before,
            Beside,
            /// With a look from before the call.
            After,
        }
        let _alone = mem::STARTS.lock().unwrap_or_else(|held| held.into_inner());
        let me = std::process::id().cast_signed();
        let [at, other] = ["", "-other"].map(|end| std::env::temp_dir().join(format!("observer-own-link-{me}{end}")));
        let path = at.as_os_str().as_encoded_bytes();
        for (asks, writes, sets_time_back, is_same) in [
            (Asks::Before, &[][..], false, true),
            (Asks::Before, &["zz"], true, false),
            (Asks::Before, &["zz", "aa"], false, false),
            (Asks::Beside, &[], false, true),
            (Asks::After, &[], false, true),
        ] {
            std::fs::write(&at, "aa").unwrap();
            std::thread::sleep(std::time::Duration::from_millis(100));
            let world = World::new(Settings::default(), &[], String::new());
            let early = (Some(world.moved.load(SeqCst)), answer::stat(path, true).unwrap());
            if asks == Asks::Before {
                world.look(me, path);
            }
            world.moves_file(&mut world.state(), me, path);
            if asks == Asks::Beside {
                world.look(me, path);
            }
            std::fs::hard_link(&at, &other).unwrap();
            let was = std::fs::metadata(&at).unwrap().modified().unwrap();
            writes.iter().for_each(|what| std::fs::write(&at, what).unwrap());
            if sets_time_back {
                std::fs::File::options().write(true).open(&at).unwrap().set_modified(was).unwrap();
            }
            world.has_moved(me);
            if asks == Asks::After {
                world.look_with(me, path, Some(early));
            }
            let mut state = world.state();
            let place = state.places[path];
            world.settle(&mut state.answers[place]);
            let (had, there) = (&state.answers[place], answer::stat(path, true));
            assert!(had.held.is_none(), "somebody has it open, so this shows nothing");
            assert_ne!(answer::stamp(there.as_ref().unwrap()), answer::stamp(&early.1), "this shows nothing");
            let what = format!("asks {asks:?}, {writes:?} written, time set back: {sets_time_back}");
            assert_eq!(is_same_file(had, had.file.as_ref().unwrap(), &there), is_same, "{what}");
            std::fs::remove_file(&other).unwrap();
        }
        std::fs::remove_file(&at).unwrap();
    }

    /// Two new links after each other can have one inode, one size and one time. Then what they say tells them apart.
    #[test]
    fn a_new_link_is_another_one_also_where_it_has_the_stamp_of_the_one_before() {
        let link = std::env::temp_dir().join(format!("observer-next-link-{}", std::process::id()));
        let path = link.as_os_str().as_encoded_bytes();
        let (mut alike, mut missed) = (0, 0);
        for _ in 0..2000 {
            std::os::unix::fs::symlink("one", &link).unwrap();
            let there = answer::stat(path, false);
            let link_at = link_at(path, there.as_ref().unwrap());
            let had =
                Answers { path: path.to_vec(), link: Some(answer::link(path, &there)), link_at, ..Answers::default() };
            assert!(is_same_link(&had, &there));
            std::fs::remove_file(&link).unwrap();
            std::os::unix::fs::symlink("two", &link).unwrap();
            let now = answer::stat(path, false);
            alike += usize::from(now.as_ref().map(answer::stamp) == there.as_ref().map(answer::stamp));
            missed += usize::from(is_same_link(&had, &now));
            std::fs::remove_file(&link).unwrap();
        }
        println!("a new link had the stamp of the one before {alike} times of 2000");
        assert_eq!(missed, 0, "of {alike} with the same stamp");
    }

    /// What a call gave counts for whoever made it, also where its thread is gone by then and nobody can ask whose it was.
    #[test]
    fn a_thread_that_is_gone_behind_its_call_leaves_a_gap() {
        let world = World::new(Settings::default(), &[], String::new());
        let one = world.state().spans.targets.len();
        world.state().spans.targets.extend([Target::default(), Target::default()]);
        let tid = {
            let _held = mem::STARTS.lock();
            let mut ended = std::process::Command::new("/bin/true").spawn().unwrap();
            ended.wait().unwrap();
            ended.id().cast_signed()
        };
        let gaps =
            |of: usize| world.state().spans.targets[of].gaps.keys().map(|gap| gap.what.clone()).collect::<Vec<_>>();
        let peer = Peer::Inet(SocketAddr::from(([192, 0, 2, 1], 7001)));
        let call = Call { tid, nr: SYS_bind as i32, arch: 0, args: [0; 6] };
        let asks = |by| Asks { call, peer: Some(peer.clone()), by, is_ours: Ok(true), is_low: false };
        // The kernel did not make the first one.
        world.state().asks.insert(tid, asks(one));
        assert!(world.awaits(tid, SYS_connect as i32).is_none() && world.awaits(tid, call.nr).is_some());
        assert!(world.awaits(tid, call.nr).is_none() && gaps(one).is_empty());
        world.ended(&asks(one + 1), None);
        assert!(gaps(one + 1).len() == 1 && gaps(one + 1)[0].contains("nobody could see"), "{:?}", gaps(one + 1));
        world.ended(&asks(one), Some(-i64::from(EADDRNOTAVAIL)));
        assert_eq!(gaps(one), Vec::<String>::new());
        for of in [one, one + 1] {
            assert!(world.state().spans.targets[of].hosts.contains_key("address 192.0.2.1"), "{of}");
        }
        assert!(
            world.state().spans.targets[SHARED].gaps.is_empty() && world.state().spans.targets[SHARED].hosts.is_empty()
        );
    }
}
