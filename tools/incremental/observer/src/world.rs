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
use crate::answer::{self, Born, Directory, Stamp, Stands};
use crate::cache::Cache;
use crate::doings::{Doing, Doings};
use crate::fast::{Map, Set};
use crate::filter::{ARCH_X86_64, FROM_A_DESCRIPTOR};
use crate::guard::Guard;
use crate::looks::{self, Listens};
use crate::mem::{Through, Whose};
use crate::name::{Place, There, Turn};
use crate::news::News;
use crate::opens::{self, Opens};
use crate::order::{self, Done, Heard, Order, Places};
use crate::own::{Before, Doer, Found, Owned, Owner, below, join, number_of, split, ups};
use crate::races::{self, Look as Looked};
use crate::span::{By, FILE, GONE, Gap, Item, LINK, Mark, NAMES, READ, RUN, SHARED, Spans, UNKNOWN, WRITE, right};
use crate::{Ask, Digest, Fact, Got, Raced, Seen, Settings, Way, mem, net, netlink};
use libc::*;
use std::borrow::Cow;
use std::cell::Cell;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::ffi::OsString;
use std::net::{IpAddr, SocketAddr, SocketAddrV6};
use std::path::PathBuf;
use std::sync::atomic::{AtomicBool, AtomicI32, AtomicU64, AtomicUsize, Ordering::*};
use std::sync::{Arc, Mutex, MutexGuard, OnceLock};
use std::time::{SystemTime, UNIX_EPOCH};

const EMPTY: u64 = AT_EMPTY_PATH as u64;
const RESOLVE_IN_ROOT: u64 = 0x10;
/// The first port that everybody may take.
const FIRST_FREE_PORT: &[u8] = b"/proc/sys/net/ipv4/ip_unprivileged_port_start";
/// Why a socket gets no port where the kernel is to pick one.
const NO_PORT: &str = "the kernel had no port left for it, or somebody else listens at the one that it had";
/// Why a call to the work's own server can fail all the same.
const FEW_PORTS: &str = "this network has so many sockets that the kernel can have no port left for the work's own end";
/// Why the call that makes a network of the work's own is a gap: each socket stays in the network in which it was made.
const OWN_NETWORK: &str = "it went into a network of its own, with the sockets that it had";
/// The namespaces in which the machine can have another name ([`World::host`]) or `/proc` other values, and why one of them is a gap.
pub const OTHER_ANSWERS: i32 = CLONE_NEWUTS | CLONE_NEWIPC | CLONE_NEWCGROUP;
const OWN_ANSWERS: &str = "it went where the machine can have another name or other limits than the recorder sees";
/// Why mounts of the work's own are a gap before anything is mounted there.
const OWN_MOUNTS: &str = "it has mounts of its own, and each of them has another number than the recorder sees";
/// Why a change of the machine itself is a gap for each unit: one that asks just before it is taken back gets an answer that is gone at
/// the next look.
const SETS: &str = "the work sets how the machine is";
/// Why a process that the work names by its number is a gap where the thread has a pid namespace of its own.
const OTHER_PIDS: &str = "it names a process by a number that means another one in its pid namespace";
/// A call that stopped.
#[derive(Clone, Copy, Debug)]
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
    /// Where the path leads: for a look at a link itself, and for any other question.
    leads: [Option<Arc<Place>>; 2],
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
    /// When it was listed, by the clock of [`Owned`].
    listed: usize,
    /// The stamp that the file had at the question, and its mode.
    stamp: Option<(Stamp, u32)>,
    /// What the file held at the question, where the stamp does not stand for that: somebody has it open for writing or can be in
    /// the middle of a write, or the next change can have the same time.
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

/// A call of which it counts what the kernel gives, with what has to be known before it: its thread can be gone when the kernel has made it.
///
/// Each call that makes something, writes to what is not the unit's own, or moves it or takes it away is such a call. What it does counts from
/// the moment the recorder takes it, since another thread can use the place at once. But it is true only once the kernel did it. So its thread
/// stops once more behind the call, and [`World::ended`] takes all of it back if the kernel refused it. Who leaves one of these calls out saves
/// that one stop. Then what somebody else puts there after a refusal counts as the unit's own, no question asks for it, and the result is kept
/// wrongly. `src/refused.rs` goes through the orders of such calls and finds that. Only a change to a single file of the unit's own
/// needs no second stop: what is there afterwards says whether the kernel did it.
#[derive(Clone)]
pub struct Asks {
    call: Call,
    /// Whose call it is.
    by: usize,
    what: What,
    /// The answers that were closed for it ([`State::opens_again`]).
    closed: Vec<usize>,
}

/// What such a call asks for.
#[derive(Clone)]
enum What {
    Address {
        /// `None` for a socket that has none yet and listens. The kernel picks one for it.
        peer: Option<Peer>,
        /// Whether the thread has the network that the recorder has.
        is_ours: Result<bool, i32>,
        /// Whether the machine's setting keeps this port from the thread. Then the setting is in the record.
        is_low: bool,
    },
    /// To take away what is at a name, or to move it, where the unit did not make it. Somebody else can take it away between the look of the
    /// recorder and the call. Then the call fails, and nothing but its answer says so.
    Goes {
        /// The path by which the call names it, and the name of the place.
        path: Vec<u8>,
        name: Vec<u8>,
        /// Where it is moved to.
        to: Option<Vec<u8>>,
    },
    /// To move a directory that the unit made, with all that is in it, or a socket that it listens at, or any thing of its own over a file that
    /// the work read. Or to write to a file that the unit neither made nor wrote to before, or that the work read, or to make an empty one. From
    /// then on that is the unit's own, unless the kernel refuses it.
    Changes {
        path: Vec<u8>,
        /// The number of the change ([`Owned::hears`]).
        change: usize,
        /// What was known of each of the two names of a move in [`State::moved`] and in [`State::bound`].
        were: Vec<Carried>,
    },
    /// The same where nothing is there, or what the kernel does not take away. By then somebody else can have put something there.
    Stays {
        path: Vec<u8>,
        /// The errors with which the kernel refuses it, if all is as the recorder saw it.
        errors: Vec<i32>,
    },
    /// To make what is not there. By then somebody else can have made it.
    Makes {
        path: Vec<u8>,
        /// Whether the kernel refuses it then. Else the call opens what somebody else made.
        refuses: bool,
        /// The number of the change ([`Owned::hears`]).
        change: usize,
    },
}

/// The first and the last of the errors with which the kernel gives up a call that it makes again. No program sees them, but a tracer.
const ERESTART_SYS: i64 = 512;
const ERESTART_BLOCK: i64 = 516;

/// A name, when a span moved a directory there, and which one listens there.
type Carried = (Vec<u8>, Option<(usize, usize)>, Option<usize>);

const NOBODY_SAW: &str = "nobody could see whether the kernel took it away for this call";

/// The calls that [`What`] is about.
#[rustfmt::skip]
const ASKS: &[c_long] = &[
    SYS_bind, SYS_listen, SYS_unlink, SYS_unlinkat, SYS_rmdir, SYS_rename, SYS_renameat, SYS_renameat2, SYS_open, SYS_openat, SYS_openat2,
    SYS_mkdir, SYS_mkdirat, SYS_mknod, SYS_mknodat, SYS_link, SYS_linkat, SYS_symlink, SYS_symlinkat, SYS_creat, SYS_truncate,
    SYS_chmod, SYS_fchmodat, SYS_fchmodat2, SYS_chown, SYS_lchown, SYS_fchownat, SYS_setxattr, SYS_lsetxattr, SYS_removexattr,
    SYS_lremovexattr, SYS_utime, SYS_utimes, SYS_utimensat, SYS_futimesat,
];

#[cfg(test)]
impl Asks {
    pub fn call(&self) -> &Call {
        &self.call
    }
}

struct State {
    spans: Spans,
    answers: Vec<Answers>,
    /// The open version of each path, and of each right that was asked for there ([`key`]).
    places: Map<Vec<u8>, usize>,
    /// The same versions by the one name of the place that the path leads to, and by each on which it depends that it leads
    /// there ([`Place`]). Whoever changes a place finds them here, whatever path they were asked by.
    at: Map<Vec<u8>, Vec<usize>>,
    /// The places of each file and link that somebody asked for, by its device and its inode.
    by_file: Map<(u64, u64), Vec<usize>>,
    /// The versions of the rights at a file, by its device and inode, since it has the same under each of its names.
    by_right: Map<(u64, u64), Vec<usize>>,
    owned: Owned,
    /// The directories that got another name, by that: which span moved it, and how many versions of answers there were then.
    moved: Map<Vec<u8>, (usize, usize)>,
    /// The work's own addresses, ports and sockets, each with the span that made it.
    bound: BTreeMap<Peer, usize>,
    own_ports: HashMap<(i32, u16), Vec<OwnPort>>,
    own_sockets: HashMap<u64, usize>,
    /// The addresses that the work gave its sockets.
    addresses: HashMap<u64, Peer>,
    /// The files of the work's own Unix sockets. Somebody else can take one away and put a socket of his own at its path.
    servers: HashSet<Born>,
    /// The work's sockets of IPv6, each with whether it takes nothing of IPv4.
    only_six: HashMap<u64, bool>,
    /// The calls of which it counts what the kernel gives, by their threads, from the read of the call until [`World::awaits`].
    asks: HashMap<i32, Asks>,
    /// The answers about what a file holds that are closed for the call that is taken now, where the kernel's word about it is waited for.
    closing: Option<Vec<usize>>,
    /// Whether the one look came that only the recorder knows of.
    canary: bool,
    /// The processes that set a timer. Its signal ends a wait.
    timers: HashSet<i32>,
    /// Those of whom a call waited too long for another one ([`order`]). The record says so, and no more of their calls wait.
    late: HashSet<usize>,
    /// As [`World::doings`].
    doings: Arc<Doings>,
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
    /// How many of them stopped once more, behind the call, since the unit was to take away what it did not make ([`What::Goes`],
    /// [`What::Stays`]), or to make what somebody else can have made before it ([`What::Makes`]).
    pub twice: AtomicU64,
    /// How many of them asked something that was not asked before.
    pub first: AtomicU64,
    /// Keeps each call of a process that a signal could end for good. Only a kernel that holds the calls needs one.
    pub guard: OnceLock<Guard>,
    /// Whether some process of the work took rights from itself that the client has.
    gave_away: AtomicBool,
    /// Whether the work made a link that leads into `/proc`.
    links_to_proc: AtomicBool,
    /// What the work was born with as its output and can read from, by what `/proc` says of it.
    outputs: Mutex<Vec<Vec<u8>>>,
    /// Whether two processes of the work can have one directory or one table of open files, which each changes for both.
    shares: AtomicBool,
    /// [`looks::unheard`] at the start.
    unheard: u64,
    /// Where the work hears of it if the recorder opens something.
    opens: Opens,
    /// The first process of the work, once it is there ([`World::begins`]).
    starter: AtomicI32,
    /// The calls that give a file another stamp and may not have been made yet.
    moves: Mutex<Vec<Move>>,
    /// How many they are. Mostly there is none, and then no call and no look waits for the list.
    moving: AtomicUsize,
    /// How many such calls ever came.
    moved: AtomicUsize,
    /// Whether the work ever gave a directory another name.
    moved_dirs: AtomicBool,
    ways: Mutex<Ways>,
    /// Which call of a unit comes first where two of them meet at one name.
    order: Order,
    met: Mutex<Met>,
    pub doings: Arc<Doings>,
    /// The changes of the network that the kernel tells of.
    news: OnceLock<News>,
}

/// The directories that the work met. A process holds the one in which it is and each one that it has open, also when somebody moves it.
/// A new run looks for it under the old name, and another one can be there.
#[derive(Default)]
struct Met {
    /// By the device and the inode.
    dirs: HashMap<(u64, u64), Known>,
}

struct Known {
    /// When it was made.
    born: (i64, u32),
    /// The names under which the work came to it.
    names: Vec<Vec<u8>>,
}

/// The calls that go from the directory of their process, and those that change it. The recorder reads that directory before the kernel
/// makes the call, and another thread can change it in between. So whichever of the two comes later asks for both directories.
#[derive(Default)]
struct Ways {
    /// The last call of each thread, where it goes from there. It can still be on its way.
    from: HashMap<i32, FromThere>,
    /// The last call of each thread that changes the directory for others too, and where to.
    to: HashMap<i32, Vec<u8>>,
}

struct FromThere {
    call: Call,
    /// The paths that it gave. `None` while it is read.
    texts: Option<Vec<(u64, Vec<u8>)>>,
    /// The directories that others changed to while it was read.
    late: Vec<Vec<u8>>,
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
        let mut state = State {
            spans: Spans::new(settings.mark.as_deref(), by_family, name),
            answers: Vec::new(),
            places: Map::default(),
            at: Map::default(),
            by_file: Map::default(),
            by_right: Map::default(),
            owned: Owned::default(),
            moved: Map::default(),
            bound: BTreeMap::new(),
            own_ports: HashMap::new(),
            own_sockets: HashMap::new(),
            addresses: HashMap::new(),
            servers: HashSet::new(),
            only_six: HashMap::new(),
            asks: HashMap::new(),
            closing: None,
            canary: false,
            timers: HashSet::new(),
            late: HashSet::new(),
            doings: Arc::default(),
        };
        state.owned.races.now = state.spans.now.clone();
        let doings = state.doings.clone();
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
            twice: AtomicU64::new(0),
            first: AtomicU64::new(0),
            guard: OnceLock::new(),
            gave_away: AtomicBool::new(false),
            links_to_proc: AtomicBool::new(false),
            outputs: Mutex::default(),
            shares: AtomicBool::new(false),
            unheard: looks::unheard(),
            opens: Opens::new(),
            starter: AtomicI32::new(0),
            moves: Mutex::default(),
            moving: AtomicUsize::new(0),
            moved: AtomicUsize::new(0),
            moved_dirs: AtomicBool::new(false),
            ways: Mutex::default(),
            order: Order::default(),
            met: Mutex::default(),
            doings,
            news: OnceLock::new(),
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
        self.opens.is_over();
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

    /// The work changes its world, or the machine: its network, its mounts, its root or the name. The recorder asks from outside, and a
    /// process keeps what it made or opened before the change, gives it to others and does the next unit with it. So this is a gap for
    /// each unit from here on ([`Spans::breaks`]). The kernel can still refuse the call, but the recorder does not see its answer without
    /// a second stop, so a try counts.
    fn changes(&self, tid: i32, kind: &'static str, why: String) {
        self.gap(tid, kind, why);
        self.state().spans.breaks();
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

    /// How many changes of this fact the kernel told of. It tells only of the network, and somebody listens from the first question on.
    fn told_of(&self, what: &str) -> u64 {
        if what == "interfaces" { self.news.get_or_init(News::listen).count() } else { 0 }
    }

    fn host_of(&self, target: usize, what: Cow<'static, str>) {
        let mut state = self.state();
        // Which processors there are stays the same, and that question takes long where they are many.
        let is_steady = what == "processors" || self.accepts("host", &what);
        let is_known = state.spans.targets[target].hosts.contains_key(&what);
        state.spans.note(target, Item::Host(what.clone()), UNKNOWN);
        if !is_steady && !is_known {
            let told = self.told_of(&what);
            let now = answer::host(&what);
            state.spans.targets[target].hosts.insert(what, Some((now, told)));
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

    /// Whose the answer to a question of this kind about a place is.
    fn owner(&self, at: &Place, kind: u8, target: usize) -> Owner {
        self.owned.owner(at, kind, target, &|by| self.spans.is_own(by, target))
    }

    /// Where the path of an open version leads. Nobody of the work changed that since the version was opened. `there` is what is at the
    /// path itself, where somebody looked already, and gets it where this takes a look.
    fn leads(
        &mut self,
        known: Option<usize>,
        path: &[u8],
        kind: u8,
        began: usize,
        there: &mut Option<There>,
    ) -> Arc<Place> {
        let follow = kind != LINK;
        let had = known.and_then(|place| self.answers[place].leads[usize::from(follow)].clone());
        had.unwrap_or_else(|| {
            let (place, found) = self.owned.place_asked(path, follow, began, *there);
            *there = found;
            Arc::new(place)
        })
    }

    /// Whether the path leads to another place now, or by another way, than as this version was asked.
    fn leads_elsewhere(
        &mut self,
        place: usize,
        path: &[u8],
        kind: u8,
        began: usize,
        there: &mut Option<There>,
    ) -> bool {
        let follow = kind != LINK;
        let Some(had) = self.answers[place].leads[usize::from(follow)].clone() else { return false };
        let (now, found) = self.owned.place_asked(path, follow, began, *there);
        *there = found;
        *had != now
    }

    /// Notes where the path of a version leads.
    fn note_leads(&mut self, place: usize, kind: u8, to: &Arc<Place>) {
        let had = &mut self.answers[place].leads[usize::from(kind != LINK)];
        if had.is_some() {
            return;
        }
        *had = Some(to.clone());
        for name in std::iter::once(&to.name).chain(&to.by) {
            let there = self.at.entry(name.clone()).or_default();
            if !there.contains(&place) {
                there.push(place);
            }
        }
    }

    /// The one name of the place that a version is about.
    fn name_of(&self, place: usize, kind: u8) -> &[u8] {
        let had = &self.answers[place];
        had.leads[usize::from(kind != LINK)].as_ref().map_or(&had.path, |to| &to.name)
    }

    /// The open versions about a place, under whatever path they were asked.
    fn open_at(&mut self, name: &[u8]) -> Vec<usize> {
        let Some(there) = self.at.get_mut(name) else { return Vec::new() };
        there.retain(|place| !self.answers[*place].closed);
        let there = there.clone();
        if there.is_empty() {
            self.at.remove(name);
        }
        there
    }

    /// The call counts as made from now on, until the recorder knows what the kernel gave for it.
    fn waits(&mut self, tid: i32, path: &[u8], before: Before, were: Vec<Carried>, closed: Vec<usize>) {
        let (Some(who), Some(call)) = (self.doer(tid), Doings::call()) else { return };
        let what = What::Changes { path: path.to_vec(), change: self.owned.waits(before), were };
        self.asks.insert(tid, Asks { call, by: who.span, what, closed });
    }

    /// The kernel refused the call for which these were closed, so they are open again. Who has such a file open reads it later with no call
    /// that names it, and then only the look at the end says whether somebody else wrote there.
    fn opens_again(&mut self, closed: &[usize]) {
        for &place in closed {
            let had = &mut self.answers[place];
            let key = key(&had.path, had.right).into_owned();
            if self.places.contains_key(&key) {
                had.moved = true; // another call looked there since, and nobody compares the two
                continue;
            }
            had.closed = false;
            self.places.insert(key, place);
            for to in self.answers[place].leads.iter().flatten() {
                for name in std::iter::once(&to.name).chain(&to.by) {
                    let there = self.at.entry(name.clone()).or_default();
                    if !there.contains(&place) {
                        there.push(place);
                    }
                }
            }
        }
    }

    fn note_own(&mut self, target: usize, to: &Arc<Place>, kind: u8) {
        self.spans.note_own(target, to.clone(), kind, self.owned.is_away(&to.name));
    }

    /// Takes a look at a mark ([`Spans::look`]). For a unit that ends with it, the directories in which it was at places of its
    /// own are looked at once more.
    fn mark(&mut self, tid: i32, path: &[u8]) -> Option<crate::span::Look> {
        let look = self.spans.look(tid, path);
        for target in std::mem::take(&mut self.spans.over) {
            let own = self.spans.looks_of(target).flat_map(|one| one.own_places.keys()).map(|(place, _)| place);
            let asked = self.spans.looks_of(target).flat_map(|one| &one.items).filter_map(|item| match item {
                Item::Path(place, kind) => self.answers[*place].leads[usize::from(*kind != LINK)].as_ref(),
                _ => None,
            });
            self.owned.look_again(own.chain(asked).map(|place| &**place));
        }
        look
    }

    /// Who a thread is: whose use it is what it does, and which program it runs. `None` where it ended before the kernel made
    /// its call, so that it did nothing.
    fn doer(&mut self, tid: i32) -> Option<Doer> {
        let span = self.spans.target(tid);
        order::is_of(tid, span);
        (span != GONE).then(|| Doer { span, program: self.spans.program(tid) })
    }

    /// The call of this thread is to take away what is at a place, or to move it, and it counts what the kernel gives for it
    /// ([`World::awaits`]). That is one more stop, so nobody asks it where the unit made that itself and no unit has read it: most of what a
    /// program takes away is so.
    fn asks_whether_it_goes(
        &mut self,
        tid: i32,
        name: &[u8],
        path: &[u8],
        to: Option<&[u8]>,
        by: usize,
        closed: Vec<usize>,
    ) {
        if let Some(call) = Doings::call() {
            let what = What::Goes { path: path.to_vec(), name: name.to_vec(), to: to.map(<[u8]>::to_vec) };
            self.asks.insert(tid, Asks { call, by, what, closed });
        }
    }

    /// The same for what its call changes at a place. It counts as done from now on.
    fn does(&mut self, tid: i32, name: &[u8]) -> Option<Doer> {
        let who = self.doer(tid)?;
        self.doings.begins(tid, who.span, name);
        Some(who)
    }

    /// What this span made at a path, where it is gone and nobody of the work took it away ([`Owned::missed`]).
    fn missed(&self, name: &[u8], target: usize) -> Option<(usize, Option<Call>)> {
        self.owned.missed(name, &|by| self.spans.is_own(by, target))
    }

    /// A program uses what the span itself did at a path. No question says so, but the look has to be known
    /// ([`World::looked_at`]), and also that another program did it ([`World::used_by`]).
    fn use_own(&mut self, path: &[u8], to: &Place, who: Doer) {
        if !self.spans.tells_programs() {
            return;
        }
        self.spans.looks_at_own(who.span, path);
        if who.program == UNKNOWN || !self.owned.is_only_of(&to.name, who.program) {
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
    fn own_names(&self, dirs: &Set<&[u8]>, target: usize) -> Map<Vec<u8>, Vec<Vec<u8>>> {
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

/// Why a unit runs again that looks where it took something away itself.
const BACK: &str = "the unit took it away, and somebody else put something there while the work ran";
/// How often a call looks again where its path leads, if somebody turns a link on the way each time.
const WAYS: usize = 8;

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
        let began = state.spans.began(target);
        let (mut waited_for, mut ahead) = (None, None);
        let (known, to, there) = loop {
            let mut known = state.places.get(&*key(path, kind)).copied();
            // Somebody can have turned a link since another span asked. Then the path leads elsewhere, also where the same is there, such
            // as nothing. A turn while this span runs is a gap at the link itself, so where this one has the answer nobody looks.
            let has = known.is_some_and(|place| state.spans.has_with(target, &Item::Path(place, kind), who.program));
            // What was shared until now is in records already, and nobody looks at it again at the end of a unit.
            let is_given = state.spans.is_given(target);
            let asked = known.filter(|place| state.answers[*place].by != target && (is_given || !has));
            // Others wait for the state, so the look at what somebody was told before comes without it. It is as good as one that comes
            // now while the clock of the files stands. A call of the work that changes something there closes the version first.
            if ahead.is_none() && asked.is_some() && right(kind).is_none() {
                let at = mem::tick();
                drop(state);
                ahead = Some((at, answer::stat(path, false)));
                #[cfg(test)]
                tests::comes_after_the_look(path, at);
                state = self.state();
                continue;
            }
            let mut there = ahead.filter(|(at, _)| asked.is_some() && *at == mem::tick()).map(|(_, there)| there);
            if let Some(place) = asked
                && state.leads_elsewhere(place, path, kind, began, &mut there)
            {
                self.close_one(&mut state, place);
                known = None;
            }
            let to = state.leads(known, path, kind, began, &mut there);
            order::comes_to(&to, right(kind).is_some());
            if let Some(place) = known.filter(|_| has)
                && !(is_given && self.is_another_now(&mut state, place, there))
            {
                return false;
            }
            let Some((turn, call)) = state.missed(&to.name, target) else { break (known, to, there) };
            // Another thread of the unit can be at making it: the recorder hears of a call before the kernel makes it.
            let Some(call) = call.filter(|call| call.tid != tid && waited_for != Some(turn)) else {
                let what = "the unit made it, and somebody else took it away while the work ran";
                state.spans.gap(target, "moved", path, what.to_owned());
                break (known, to, there);
            };
            drop(state);
            mem::until_made(&call);
            waited_for = Some(turn);
            // The path can lead elsewhere by now.
            state = self.state();
        };
        let (owner, is_back) = state.owned.owner_and_back(&to, kind, target, &|by| state.spans.is_own(by, target));
        if is_back {
            state.spans.gap(target, "moved", path, BACK.to_owned());
        }
        match owner {
            // The recorder's own `/proc/self` led to it, and that of the unit leads elsewhere.
            Owner::Own | Owner::Via if to.goes_by_proc() => {
                if let Some((kind, what)) = by_way_of_proc(true) {
                    state.spans.gap(target, kind, path, what);
                }
                return false;
            }
            Owner::Own if kind != NAMES || state.owned.is_alone_in(&to.name, target) => {
                state.use_own(path, &to, who);
                state.note_own(target, &to, kind);
                if kind == NAMES {
                    state.owned.lists(&to.name);
                    state.spans.targets[target].own_listed.insert(path.to_vec());
                }
                drop(state);
                self.by_way_of(tid, &to);
                return false;
            }
            // A dead end of the span's own making, or of nobody's: what is on the way says which.
            Owner::Via if to.name == path => {
                state.note_own(target, &to, kind);
                drop(state);
                self.by_way_of(tid, &to);
                return false;
            }
            Owner::Via => {
                drop(state);
                self.by_way_of(tid, &to);
                return self.ask(tid, &to.name, kind, look);
            }
            Owner::Own | Owner::Outside => {}
        }
        if std::str::from_utf8(path).is_err() {
            // A question is a text, so the engine could not ask for this path again. What is the span's own needs none.
            state.spans.gap(target, "name", path, "a path that is not UTF-8".to_owned());
            return false;
        }
        // What another span was told before can be another answer now.
        if let Some(place) = known
            && state.answers[place].by != target
            && !state.answers[place].closed
        {
            // That one had no answer, as somebody was just writing there. The same stamp does not make it one for this span.
            if state.answers[place].file == Some(Got::Unknown) {
                self.close_one(&mut state, place);
            } else {
                self.is_another_now(&mut state, place, there);
            }
        }
        if kind == NAMES {
            state.owned.lists(&to.name); // so that a look at the end can say whether it was away
        }
        self.first.fetch_add(1, Relaxed);
        let place = state.place(path, kind);
        state.note_leads(place, kind, &to);
        state.answers[place].by = target;
        let was_listed = state.answers[place].names.is_some();
        if state.answers[place].right != 0
            && state.answers[place].may.is_none()
            && let Ok(there) = answer::stat(path, true)
            && there.st_mode & S_IFMT != S_IFDIR
        {
            state.by_right.entry((there.st_dev, there.st_ino)).or_default().push(place);
        }
        let gap = look(self, &mut state.answers[place]);
        if !was_listed && state.answers[place].names.is_some() {
            state.answers[place].listed = state.owned.tick();
        }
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
        // Elsewhere there can be the same, and yet the unit makes something there itself, before this look or after it.
        self.by_way_of(tid, &to);
        true
    }

    /// That a path leads to what the unit itself did is no fact of the unit's own where a link is on the way, or a `..`.
    fn by_way_of(&self, tid: i32, to: &Place) {
        // Where a link of `/proc` leads is of one process (`self`, `cwd`, a descriptor), so no other start can ask for it.
        for at in to.by.iter().filter(|at| !at.starts_with(b"/proc/")) {
            self.itself(tid, at);
        }
    }

    /// The same, for a call that changes what is at a path. Gives where the path leads.
    fn way(&self, tid: i32, path: &[u8], follow: bool) -> Place {
        self.way_with(tid, path, follow).1
    }

    /// The same for whoever goes on with the state.
    fn way_with(&self, tid: i32, path: &[u8], follow: bool) -> (MutexGuard<'_, State>, Place) {
        let mut state = self.state();
        let mut to = state.owned.place(path, follow);
        // Somebody can turn a link while the way is noted. What the call does then, it does where the link leads now.
        let mut turns = 0;
        while !to.by.is_empty() {
            drop(state);
            self.by_way_of(tid, &to);
            if to.goes_by_proc()
                && let Some((kind, what)) = by_way_of_proc(true)
            {
                self.gap_at(tid, kind, path, &what);
            }
            state = self.state();
            let now = state.owned.place(path, follow);
            if now == to {
                break;
            }
            (to, turns) = (now, turns + 1);
            if turns == WAYS {
                let target = state.spans.target(tid);
                let what = "somebody turned a link on its way each time the recorder looked where it leads";
                state.spans.gap(target, "moved", path, what.to_owned());
                break;
            }
        }
        order::comes_to(&Arc::new(to.clone()), false);
        (state, to)
    }

    /// Whether a call that comes to these places can meet an earlier one that goes by this path.
    fn can_meet(&self, own: &[Arc<Place>], path: &[u8], changes: [bool; 2]) -> bool {
        let mut state = self.state();
        let places = [false, true].map(|follow| Arc::new(state.owned.place(path, follow)));
        drop(state);
        Places::from(places.to_vec()).meets(own, changes).is_some()
    }

    /// Waits for an earlier call of the unit that meets this one at this path ([`order`]). Says whether it did. Then the path can lead
    /// elsewhere, and another call can be the next to wait for.
    fn waits_for_earlier(&self, tid: i32, path: &[u8]) -> bool {
        let Some((earlier, changes)) = order::earlier() else { return false };
        let mut state = self.state();
        // Said first, so that a call of another unit does not wait here to hear it.
        let target = state.spans.target(tid);
        order::is_of(tid, target);
        if target == GONE || state.late.contains(&target) {
            return false;
        }
        let is_ours = |state: &State, span| state.spans.is_own(span, target) || state.spans.is_own(target, span);
        // Most are of other units, so all are asked for that at once.
        let can_be_ours = |one: Arc<Heard>| {
            let is_told = one.is_told();
            one.can_be_of(|span| is_ours(&state, span)).then_some((one, is_told))
        };
        let earlier: Vec<(Arc<Heard>, bool)> = earlier.into_iter().filter_map(can_be_ours).collect();
        if earlier.is_empty() {
            return false;
        }
        // Once for all of them. Where one of them turns this way later, it changes a name on it, so the two meet.
        let own = [false, true].map(|follow| Arc::new(state.owned.place(path, follow)));
        drop(state);
        let is_late = |what: &str| {
            self.gap_at(tid, "process", path, what);
            self.state().late.insert(target);
        };
        for (one, is_told) in earlier {
            if !is_told {
                let Some(span) = one.span() else {
                    is_late("an earlier call was read for too long, and it can have changed what this one finds here");
                    return false;
                };
                let state = self.state();
                if state.late.contains(&target) || !span.is_some_and(|span| is_ours(&state, span)) {
                    continue;
                }
            }
            let Some(goes_by) = one.path() else {
                is_late(
                    "an earlier call of the unit was read for too long, and it can have changed what this one finds here",
                );
                return false;
            };
            if goes_by.is_some_and(|path| !self.can_meet(&own, path, [changes, one.changes()])) {
                continue;
            }
            let Some(places) = one.places() else {
                is_late(
                    "an earlier call of the unit was read for too long, and it can have changed what this one finds here",
                );
                return false;
            };
            // To open anything but a file or a directory can take until another call comes there, and that can be this one.
            let is_file = |at: &[u8]| {
                let kind = answer::stat(at, false).map(|there| there.st_mode & S_IFMT);
                kind.is_err() || [Ok(S_IFREG), Ok(S_IFDIR), Ok(S_IFLNK)].contains(&kind)
            };
            // Whether the kernel is through with it costs several looks into `/proc`, and of a hundred processes that wait for a processor each
            // name that one of them makes would ask that. So only one that meets this call is asked. If it is over by now, this call can lead
            // elsewhere since, and begins anew too.
            if places.meets(&own, [changes, one.changes()]).is_some_and(is_file) {
                let (kind, why) = match one.ends() {
                    Through::Surely => return true,
                    Through::Likely => ("moved", "can still have been on its way"),
                    Through::Not => ("process", "took too long"),
                };
                let what = format!(
                    "an earlier call of the unit that meets this one here {why}, so nobody knows which one came first"
                );
                let mut state = self.state();
                // The record of either one can be wrong then.
                if let Some(other) = one.known_span().filter(|other| *other != target) {
                    state.spans.gap(other, kind, path, what.clone());
                }
                state.spans.gap(target, kind, path, what);
                state.late.insert(target);
                return true;
            }
        }
        false
    }

    /// A path of the call ([`mem::path`]), once no earlier call of the unit can turn it any more.
    fn path_in_turn(&self, tid: i32, dir: i32, at: u64) -> Result<(Vec<u8>, bool, usize), i32> {
        loop {
            order::begins();
            let got = mem::path(tid, dir, at)?;
            if got.0.is_empty() || !self.waits_for_earlier(tid, &got.0) {
                return Ok(got);
            }
        }
    }

    /// The same for what the process holds.
    fn held_in_turn(&self, tid: i32, fd: i32) -> Result<Vec<u8>, i32> {
        loop {
            order::begins();
            let path = mem::fd_path(tid, fd)?;
            if !path.starts_with(b"/") || !self.waits_for_earlier(tid, &path) {
                return Ok(path);
            }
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
        let (is_shut, is_dir) = (Cell::new(false), Cell::new(false));
        self.ask(tid, path, FILE, &|_, had| {
            if had.file.is_some() || had.stamp.is_some() {
                if matches!(&had.file, Some(Got::Found(what)) if what == answer::kind(S_IFDIR)) {
                    is_dir.set(true);
                }
                return by_way_of_proc(had.is_by_way_of_proc); // for each unit that asks
            }
            let (moves, there) = match &there {
                Some((Some(moved), there)) if *moved == self.moved.load(SeqCst) => (Vec::new(), Ok(*there)),
                _ => (self.moves_now(), answer::stat(&had.path, true)),
            };
            is_shut.set(there.as_ref().is_err_and(|error| *error == EACCES));
            is_dir.set(there.as_ref().is_ok_and(|there| there.st_mode & S_IFMT == S_IFDIR));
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
                _ => {
                    had.file = Some(answer::file(&had.path, &there));
                    if there.is_ok_and(|there| there.st_mode & S_IFMT == S_IFDIR) {
                        self.meets(&had.path);
                    }
                }
            }
            had.is_by_way_of_proc = is_by_way_of_proc(&had.path, &there, true);
            by_way_of_proc(had.is_by_way_of_proc)
        });
        // Nobody gets there, and this says why.
        if is_shut.get() {
            self.right(tid, split(path).0, RUN);
        }
        if is_dir.get() {
            self.which(tid, path);
        }
    }

    /// Asks which directory is at a path: whether the path itself and each directory on the way to it is a link, and where one
    /// is, the same of the place to which it leads.
    ///
    /// A look at a directory tells its device and its inode, and the C compiler drops the second of two names of one directory by
    /// those: it never looks into it, so no other question stands for that. With no link on either way, two paths are two
    /// directories. A directory that is mounted at two places has no question that says so, and neither has a file with two names.
    fn which(&self, tid: i32, path: &[u8]) {
        let root = self.settings.root.as_os_str().as_encoded_bytes();
        if answer::is_made_up(path) {
            return; // the kernel has one name for each
        }
        let to = self.way(tid, path, true);
        for path in [path, &to.name] {
            let is_inside = below(path, root);
            for at in ups(path).take_while(|at| !(is_inside && below(root, at))) {
                self.itself(tid, at);
            }
            if to.name == path {
                break;
            }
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

    /// The call says whether something is there, what it is, and whether the work may use it so. It tells nothing of what a file holds, nor
    /// its time or its size, so nobody opens it here.
    fn may(&self, tid: i32, path: &[u8], how: u64, follows: bool) {
        if self.end_of(tid, path, follows).is_some_and(|there| there.st_mode & S_IFMT == S_IFDIR) {
            self.which(tid, path);
        }
        for (kind, bit) in [(READ, R_OK), (WRITE, W_OK), (RUN, X_OK)] {
            if how & bit as u64 != 0 && answer::stat(path, true).is_ok() {
                self.right(tid, path, kind);
            }
        }
    }

    /// Asks whether anything is where a path leads, and what: each link on the way says where it points, and the last look what is there.
    /// Gives what is there where the look at that is a new one for the unit.
    fn end_of(&self, tid: i32, path: &[u8], follows: bool) -> Option<stat64> {
        let found = self.itself(tid, path).map(|(_, there)| there);
        // The unit can have asked for the link itself before, or made it.
        let there = found.or_else(|| answer::stat(path, false).ok());
        if follows && there.is_some_and(|there| there.st_mode & S_IFMT == S_IFLNK) {
            let to = self.way(tid, path, true);
            return self.itself(tid, &to.name).map(|(_, there)| there);
        }
        found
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
        self.means(tid, path, true);
        let Ok(there) = answer::stat(path, true) else { return };
        let me = unsafe { geteuid() };
        let (mut state, Place { name, .. }) = self.way_with(tid, path, true);
        let Some(Doer { span: target, .. }) = state.does(tid, &name) else { return };
        self.close_rights(&mut state, &name);
        if there.st_nlink > 1 {
            // The file has them under its other names too.
            let others = state.by_right.remove(&(there.st_dev, there.st_ino)).unwrap_or_default();
            others.into_iter().for_each(|place| self.end(&mut state, place));
        }
        if me == 0 || there.st_uid == me {
            state.owned.sets_rights(&name, target, &there);
        }
    }

    /// Asks what is at a path itself, not following a link at its end.
    fn look_at(&self, tid: i32, path: &[u8]) {
        let found = self.itself(tid, path);
        // Another call of the unit can have asked for that alone, such as whether anything is there.
        let there = found.map(|(_, there)| there).or_else(|| answer::stat(path, false).ok());
        match there.map_or(0, |there| there.st_mode & S_IFMT) {
            // The look told the file's time and size as well, and its content stands for those.
            S_IFREG => self.look_with(tid, path, found),
            S_IFDIR => self.which(tid, path),
            _ => {}
        }
    }

    /// Asks that, and nothing that follows from it. Gives what is there, where the question is a new one for that unit, as
    /// [`World::look_with`] takes it.
    fn itself(&self, tid: i32, path: &[u8]) -> Option<(Option<usize>, stat64)> {
        let found = Cell::new(None);
        let is_new = self.ask(tid, path, LINK, &|_, had| {
            let (moved, moves) = (self.moved.load(SeqCst), self.moves_now());
            let there = answer::stat(&had.path, false);
            if had.link.is_none() {
                let still = there.as_ref().ok().filter(|there| !is_moving(&moves, answer::stamp(there)));
                had.link_at = still.and_then(|there| link_at(&had.path, there));
                had.link = Some(answer::link(&had.path, &there));
            }
            if there.as_ref().is_ok_and(|there| there.st_mode & S_IFMT == S_IFDIR) {
                self.meets(&had.path);
            }
            // The look at the content of a file tells it too.
            let is_file = there.as_ref().is_ok_and(|there| there.st_mode & S_IFMT == S_IFREG);
            let is_by_way = !is_file && is_by_way_of_proc(&had.path, &there, false);
            found.set(there.ok().map(|there| (moves.is_empty().then_some(moved), there)));
            by_way_of_proc(is_by_way)
        });
        found.get().filter(|_| is_new)
    }

    /// The work opens what is at a path. Gives what is there where that is no file whose content is in the record.
    fn content(&self, tid: i32, path: &[u8]) -> Option<stat64> {
        self.look(tid, path);
        // What was asked says already that it is a file.
        let state = self.state();
        if state.places.get(path).is_some_and(|place| state.answers[*place].stamp.is_some()) {
            return None;
        }
        drop(state);
        let is_known = |there: &stat64| match there.st_mode & S_IFMT {
            S_IFREG | S_IFDIR => true,
            S_IFCHR => KNOWN_DEVICES.iter().any(|one| below(path, one)),
            _ => false,
        };
        let there = answer::stat(path, true).ok();
        if there.is_some_and(|there| !is_known(&there)) && !self.is_own(tid, path) {
            self.gap_at(tid, "device", path, "what it gives is not in the record");
        }
        there
    }

    /// The work opens a device, which can be a terminal. What somebody types there is known to nobody, as where the work starts with a
    /// terminal as its input.
    fn terminal(&self, tid: i32, path: &[u8], device: dev_t, reads: bool) {
        /// Those of `/dev/pts`.
        const BY_NAME: std::ops::RangeInclusive<c_uint> = 136..=143;
        let is_strange = match (major(device), minor(device)) {
            // That of its session, by whatever name. Whether there is one is not in what is at the path: without one the open fails.
            (5, 0) => {
                self.host(tid, "tty");
                reads && answer::session_terminal() != Some(None)
            }
            (number, _) => reads && BY_NAME.contains(&number),
        };
        if is_strange {
            self.gap_at(tid, "device", path, "what somebody types there is not in the record");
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

    /// Whether an answer about a path is another one now, though the work did not change it. Then these answers are closed. `itself` is
    /// what somebody has just found at the path itself.
    fn is_another_now(&self, state: &mut State, place: usize, itself: Option<There>) -> bool {
        let had = &mut state.answers[place];
        if let (Some(right), Some(may)) = (right(had.right), &had.may) {
            had.moved |= *may != answer::may(&had.path, right);
            let is_another = had.moved;
            if is_another {
                self.close_one(state, place);
            }
            return is_another;
        }
        // One look says both, unless a link is there.
        let itself = || itself.unwrap_or_else(|| answer::stat(&had.path, false));
        let itself = if had.has_end() || had.link.is_some() { itself() } else { Err(ENOENT) };
        let is_link = itself.is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK);
        let there = match (had.has_end(), is_link) {
            (false, _) => Err(ENOENT),
            (true, false) => itself,
            (true, true) => answer::stat(&had.path, true),
        };
        let is_same = match (&had.file, had.stamp) {
            (Some(got), _) => is_same_file(had, got, &there),
            // The unit that asked first still runs. Where the stamp does not stand for the content, only the content says it.
            (None, Some((was, mode))) => {
                there.as_ref().is_ok_and(|there| answer::stamp(there) == was && there.st_mode == mode)
                    && had.held.as_ref().is_none_or(|held| held.is_ok() && *held == answer::digest_at(&had.path))
            }
            (None, None) => true,
        };
        let is_same_link = had.link.is_none() || is_same_link(had, &itself);
        had.moved |= !is_same || !is_same_link;
        had.strayed = State::strayed(had, &there);
        let is_another = had.moved || !had.strayed.is_empty();
        if is_another {
            self.close_one(state, place);
        }
        is_another
    }

    /// A name is about to come to the directory of a place or to go from it: who lists that from now on gets other names.
    fn close_listing(&self, state: &mut State, name: &[u8]) {
        let dir = split(name).0;
        for place in state.open_at(dir) {
            if state.answers[place].names.is_some() {
                self.end(state, place);
            }
        }
    }

    fn is_own(&self, tid: i32, path: &[u8]) -> bool {
        let mut state = self.state();
        let target = state.spans.target(tid);
        let to = state.owned.place(path, true);
        matches!(state.owner(&to, FILE, target), Owner::Own)
    }

    /// Whether the span made what is at a path where nothing was before, so that nobody else can have a hold on it. What it
    /// only wrote to was there before.
    fn is_new(&self, tid: i32, path: &[u8]) -> bool {
        let mut state = self.state();
        let target = state.spans.target(tid);
        let name = state.owned.place(path, true).name;
        state.owned.is_new(&name, &|by| state.spans.is_own(by, target))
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
                (now, _) if held.as_ref().is_some_and(|had| had.as_ref() != now.as_ref().map(|(sum, _)| sum)) => {
                    Got::Unknown
                }
                // Somebody opened it for writing after the look, so there is no content of then to compare. Where a change through
                // a map can leave the stamp, nobody knows what the work read.
                (Ok((_, true)), _) if held.is_none() && !mem::moves_with_a_map(&had.path) => Got::Unknown,
                (Ok((sum, is_held)), stamp) if is_same() => {
                    // Whoever has it open or mapped can change it after this unit too, and leave the stamp. So its digest is good
                    // for this answer alone, and never for the stamp.
                    if let Some(stamp) = stamp.filter(|_| (held.is_none() || had.first.is_some()) && !is_held) {
                        self.note(&had.path, stamp, mode, &sum, had.first);
                    }
                    Got::Found(content(&sum))
                }
                // Where the stamp is another one now, it may be that the work could read it.
                (Err(error @ (EACCES | EPERM)), _) => match answer::stat(&had.path, true) {
                    Ok(there) if answer::stamp(&there) == was => answer::from_read(&had.path, &there, error),
                    _ => Got::Unknown,
                },
                // The stamp says that the file was there when the work asked, so a path that leads nowhere now is no answer.
                _ => Got::Unknown,
            },
        });
    }

    /// The digests of the files that it had to read since the last time.
    pub fn read_now(&self) -> Vec<Digest> {
        std::mem::take(&mut self.read.lock().unwrap_or_else(|held| held.into_inner()))
    }

    /// The call that follows gives this file or link another stamp. The stamp says whether it is still the one that the work met. So each
    /// open answer about it ends here, by whatever name it was asked, and who asks from then on has the new one. Gives the places of these.
    fn close_file(&self, state: &mut State, there: &stat64) -> Vec<usize> {
        let mut places = state.by_file.get(&(there.st_dev, there.st_ino)).cloned().unwrap_or_default();
        // Under a name that is closed another one may have taken it away since.
        places.retain(|place| !state.answers[*place].closed);
        for place in &places {
            self.end(state, *place);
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
                self.end(state, place); // it is another one, or the link itself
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

    /// Something else is at this very place from now on: every answer about it is closed, and every one that a path gave which
    /// went through it.
    fn close(&self, state: &mut State, tid: i32, name: &[u8]) {
        for place in state.open_at(name) {
            self.end(state, place);
        }
        match file_at(name) {
            Some(there) if there.st_nlink > 1 => self.moves_file(state, tid, name), // its other names stay
            Some(there) => drop(self.close_file(state, &there)),
            None => {}
        }
    }

    fn close_rights(&self, state: &mut State, name: &[u8]) {
        for place in state.open_at(name) {
            if state.answers[place].right != 0 {
                self.end(state, place);
            }
        }
    }

    /// Closes a version. If what is there is another thing already, whoever got the answer can have seen that too: the recorder
    /// asks before the kernel makes the call, and a change that it knew of was still on its way then.
    fn end(&self, state: &mut State, place: usize) {
        if !state.answers[place].closed && !self.is_another_now(state, place, None) {
            self.close_one(state, place);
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
        if !had.closed
            && !had.moved
            && had.stamp.is_some()
            && let Some(closing) = &mut state.closing
        {
            closing.push(place);
        }
        had.closed = true;
        let key = key(&had.path, had.right);
        if state.places.get(&*key) == Some(&place) {
            state.places.remove(&*key);
        }
    }

    /// Something else is at a place from now on, with all that is below it.
    fn close_below(&self, state: &mut State, name: &[u8]) {
        let is_below = |to: &Place, name: &[u8]| below(&to.name, name) || to.by.iter().any(|at| below(at, name));
        let is_it = |place: &&usize| state.answers[**place].leads.iter().flatten().any(|to| is_below(to, name));
        let places: Vec<usize> = state.places.values().filter(is_it).copied().collect();
        for place in places {
            self.end(state, place);
        }
    }

    /// The call makes something at `path` where nothing is there.
    fn make(&self, tid: i32, path: &[u8], is_link: bool) {
        self.means(tid, path, false);
        if is_link {
            self.state().owned.turns_dir(path, Turn::Link);
        }
        self.look_at(tid, path);
        // Any other error ends the call too, and then it makes nothing.
        if answer::stat(path, false).is_err_and(|error| error == ENOENT) {
            self.right_beside(tid, path);
            let before = self.make_new(tid, path, is_link);
            self.is_to_make(tid, path, true, before);
        }
    }

    /// The same for a symbolic link with the text at `text`.
    fn make_link(&self, tid: i32, text: u64, path: &[u8]) {
        if let Ok((mut to, _, base)) = mem::path(tid, AT_FDCWD, text) {
            // The kernel goes on from the directory of the link, not from that of the process.
            if base != 0 {
                to = join(split(path).0, to.get(base + 1..).unwrap_or_default());
            }
            if answer::way_into_proc(&to, true).is_some() {
                self.links_to_proc.store(true, Relaxed);
            }
        }
        self.make(tid, path, true);
    }

    /// The same, where that is known and what is there was asked. Gives what was known of the place.
    fn make_new(&self, tid: i32, path: &[u8], is_link: bool) -> Option<Before> {
        let (mut state, Place { name, .. }) = self.way_with(tid, path, false);
        let who = state.does(tid, &name)?;
        self.close(&mut state, tid, &name);
        self.close_listing(&mut state, &name);
        if is_link {
            self.close_below(&mut state, &name);
        }
        let before = state.owned.make(&name, who, true, is_link);
        order::does(Done::Comes(name));
        Some(before)
    }

    /// The call changes the file that a path leads to: its content, its mode or its times.
    fn write(&self, tid: i32, path: &[u8]) {
        self.means(tid, path, true);
        self.look(tid, path);
        // A directory keeps its names, whatever its mode and its times are.
        match answer::stat(path, true).map(|there| there.st_mode & S_IFMT) {
            Ok(S_IFREG) => {}
            Ok(S_IFDIR) => return self.state().owned.stamps_dir(path),
            _ => return,
        }
        // The file can be read by its real name afterwards, so by what the path leads there is asked for too.
        let (mut state, Place { name, .. }) = self.way_with(tid, path, true);
        let Some(who) = state.does(tid, &name) else { return };
        if [&b"/proc/sys/"[..], b"/sys/"].iter().any(|dir| name.starts_with(dir)) {
            state.spans.gap(who.span, "host", b"", format!("{SETS}: {}", answer::text(&name)));
            state.spans.breaks();
        }
        let mut names = vec![name.clone()];
        state.closing = Some(Vec::new());
        let there = file_at(&name).map(|there| (there, (there.st_dev, there.st_ino)));
        for place in there.map_or_else(Vec::new, |(there, _)| self.close_file(&mut state, &there)) {
            let is_asked = state.spans.targets[who.span].has(&Item::Path(place, FILE));
            let other = state.name_of(place, FILE);
            // Where somebody turned a link after the recorder had found this name by it and before it looked at the file, the name is one of
            // another file, and the unit does nothing to that.
            let is_its = || file_at(other).map(|at| (at.st_dev, at.st_ino)) == there.map(|(_, number)| number);
            if is_asked && other != name && is_its() {
                names.push(other.to_vec());
            }
        }
        for name in &names {
            for place in state.open_at(name) {
                if state.answers[place].right == 0 {
                    self.end(&mut state, place);
                }
            }
        }
        let closed = state.closing.take().unwrap_or_default();
        let is_more = !closed.is_empty() || !state.owned.has_written(&name, who.span);
        let before = is_more.then(|| state.owned.before_write(&names, who.span));
        names.iter().for_each(|name| state.owned.write(name, who));
        if let Some(before) = before {
            state.waits(tid, path, before, Vec::new(), closed);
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

    /// The call gives what is behind a descriptor other rights or another time.
    fn stamps_held(&self, tid: i32, fd: u64) {
        if let Ok(path) = self.held_in_turn(tid, fd as i32)
            && answer::directory(&path).is_some()
        {
            self.state().owned.stamps_dir(&path);
        }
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
        let kind = answer::stat(path, false).map(|there| there.st_mode & S_IFMT);
        if kind == Ok(S_IFREG) {
            self.write(tid, path);
        } else {
            self.means(tid, path, false);
            self.moves_file(&mut self.state(), tid, path);
        }
        if kind == Ok(S_IFDIR) {
            self.state().owned.stamps_dir(path);
        }
    }

    /// The call is to change what is at a path, whatever the recorder finds there ([`races::Races::means`]).
    fn means(&self, tid: i32, path: &[u8], follow: bool) {
        let (mut state, to) = self.way_with(tid, path, follow);
        let Some(who) = state.doer(tid) else { return };
        state.owned.races.means(&to, who.span);
    }

    /// The call is to take away or to move what is at this path, and nothing is there, or the kernel does not do it. It says so with one of
    /// these errors, if all is as it is now. Of what the unit made itself nobody asks that.
    fn is_to_fail(&self, tid: i32, path: &[u8], is_there: bool, errors: &[i32]) {
        let (mut state, at) = self.way_with(tid, path, false);
        let Some(who) = state.doer(tid) else { return };
        if is_there && matches!(state.owner(&at, LINK, who.span), Owner::Own) {
            return;
        }
        // These the kernel can say before it looks at the name, and those of what it finds there, whatever that is.
        let (first, any) = ([EROFS, EXDEV, EINVAL], [EPERM, EACCES, EBUSY]);
        let errors = [errors, &first, if is_there { &any } else { &[] }].concat();
        if let Some(call) = Doings::call() {
            let what = What::Stays { path: path.to_vec(), errors };
            state.asks.insert(tid, Asks { call, by: who.span, what, closed: Vec::new() });
        }
    }

    /// The call takes away what is at `path`.
    fn take_away(&self, tid: i32, path: &[u8], is_rmdir: bool) {
        self.means(tid, path, false);
        if is_rmdir {
            self.state().owned.turns_dir(path, Turn::Goes);
        }
        self.look_at(tid, path);
        let there = match answer::stat(path, false) {
            Ok(there) => there,
            Err(error) => return self.is_to_fail(tid, path, false, &[error, ENOENT]),
        };
        self.right_beside(tid, path);
        let is_dir = there.st_mode & S_IFMT == S_IFDIR;
        if is_dir && is_rmdir {
            self.names(tid, path); // only an empty directory goes
        }
        // What the kernel refuses takes nothing away: `rmdir` anything but an empty directory, and `unlink` a directory.
        let is_full = || answer::has_any(path).unwrap_or(false);
        let refuses = match (is_dir, is_rmdir) {
            (true, false) => Some(EISDIR),
            (false, true) => Some(ENOTDIR),
            _ => (is_dir && is_full()).then_some(ENOTEMPTY),
        };
        if let Some(error) = refuses {
            return self.is_to_fail(tid, path, true, &[error]);
        }
        let (mut state, at) = self.way_with(tid, path, false);
        let Some(who) = state.does(tid, &at.name) else { return };
        let is_own = matches!(state.owner(&at, LINK, who.span), Owner::Own);
        let name = at.name;
        state.closing = Some(Vec::new());
        self.close(&mut state, tid, &name);
        self.close_listing(&mut state, &name);
        let closed = state.closing.take().unwrap_or_default();
        // Another unit can have read what this one made.
        if !is_own || !closed.is_empty() {
            state.asks_whether_it_goes(tid, &name, path, None, who.span, closed);
        }
        state.moved.remove(&name);
        state.owned.takes(&name, who, answer::stamp(&there));
        order::does(Done::Goes(name));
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
            let is_absent = answer::stat(path, true).is_err_and(|error| error == ENOENT);
            if is_absent || flags & O_EXCL != 0 || !writes {
                self.means(tid, path, flags & O_EXCL == 0);
            }
            if is_absent {
                self.look(tid, path);
                // A link that leads nowhere is as absent as nothing at all, and the call does something else there.
                self.itself(tid, path);
                let is_link = answer::stat(path, false).is_ok();
                if is_link && flags & O_EXCL != 0 {
                    return;
                }
                // Through the link, the file is made where it leads.
                let at = if is_link { mem::link_end(path) } else { path.to_vec() };
                self.right_beside(tid, &at);
                let before = self.make_new(tid, &at, false);
                let refuses = flags & O_EXCL != 0;
                if refuses || flags & O_TRUNC == 0 {
                    self.is_to_make(tid, &at, refuses, before);
                } else if let Some(before) = before {
                    // Of what somebody else put there nothing stays, so what it gets is no question.
                    self.state().waits(tid, &at, before, Vec::new(), Vec::new());
                }
                return;
            }
            order::makes_nothing();
            if flags & O_EXCL != 0 {
                self.look(tid, path);
                return;
            }
        }
        // What stays in a file that is written in part goes into the result, so it is read too.
        let there = if reads || flags & O_TRUNC == 0 { self.content(tid, path) } else { answer::stat(path, true).ok() };
        if let Some(there) = there.filter(|there| there.st_mode & S_IFMT == S_IFCHR) {
            self.terminal(tid, path, there.st_rdev, reads);
        }
        if reads {
            self.right_at(tid, path, READ);
        }
        if writes {
            self.right_at(tid, path, WRITE);
            self.write(tid, path);
        }
    }

    fn rename(&self, tid: i32, from: &[u8], to: &[u8], replaces: bool) {
        for at in [from, to] {
            self.means(tid, at, false);
            self.state().owned.turns_dir(at, Turn::Moves);
        }
        self.look_at(tid, from);
        self.look_at(tid, to);
        let there = match answer::stat(from, false) {
            Ok(there) => there,
            // It moves nothing, and the kernel can say first what is wrong with the other name.
            Err(error) => {
                let other = answer::stat(to, false).err().unwrap_or(error);
                return self.is_to_fail(tid, from, false, &[error, other, ENOENT]);
            }
        };
        if !replaces && answer::stat(to, false).is_ok() {
            return self.is_to_fail(tid, from, true, &[EEXIST]); // `mv` asks so first
        }
        let (is_dir, is_link) = (there.st_mode & S_IFMT == S_IFDIR, there.st_mode & S_IFMT == S_IFLNK);
        if answer::stat(to, false).is_ok_and(|other| (other.st_dev, other.st_ino) == (there.st_dev, there.st_ino)) {
            // The kernel does nothing then. Whether two names are of one file is no question.
            if self.way(tid, from, false).name != self.way(tid, to, false).name {
                self.gap_at(tid, "call", from, "a file was moved to another name of its own");
            }
            return;
        }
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
        let (from_to, to_to) = (self.way(tid, from, false), self.way(tid, to, false));
        let mut state = self.state();
        let Some(who) = state.does(tid, &from_to.name) else { return };
        let target = who.span;
        let is_own = matches!(state.owner(&from_to, LINK, target), Owner::Own);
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
        let (named, from, to) = (from, &from_to.name[..], &to_to.name[..]);
        state.closing = Some(Vec::new());
        for name in [from, to] {
            if is_dir || is_link || answer::stat(name, false).is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK) {
                self.close_below(&mut state, name);
            }
            self.close(&mut state, tid, name);
            self.close_listing(&mut state, name);
        }
        let closed = state.closing.take().unwrap_or_default();
        let were = [from, to].map(|name| {
            (name.to_vec(), state.moved.get(name).copied(), state.bound.get(&Peer::Unix(name.to_vec())).copied())
        });
        if let Some(by) = state.bound.remove(&Peer::Unix(from.to_vec())) {
            state.bound.insert(Peer::Unix(to.to_vec()), by);
        }
        state.moved.remove(from);
        if is_dir {
            let since = state.answers.len();
            state.moved.insert(to.to_vec(), (target, since));
            self.moved_dirs.store(true, SeqCst);
        }
        let before = state.owned.rename(from, to, who, is_new, is_link, is_dir);
        // Of any other thing that the unit made, what is there afterwards says whether it was moved.
        let is_more = is_dir || were[0].2.is_some() || !closed.is_empty();
        if !is_own {
            state.asks_whether_it_goes(tid, from, named, Some(to), target, closed);
        } else if is_more {
            state.waits(tid, named, before, were.into(), closed);
        }
        order::does(Done::Moves(from.to_vec(), to.to_vec(), (there.st_dev, there.st_ino)));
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
        self.state().spans.hands_netlink(tid);
        let new = self.state().spans.exec(tid);
        if new.is_some() {
            self.state().spans.starts(tid, new);
            self.state().spans.hands_netlink(tid);
            self.program(tid, path, 0);
            self.hands(tid, path, variables);
            self.state().spans.starts(tid, None);
        }
    }

    /// The path that a program names for the kernel, in its first line or its header. The kernel goes there from the directory of
    /// the thread, and as that thread.
    fn named_by(&self, tid: i32, word: &[u8]) -> Option<Vec<u8>> {
        loop {
            order::begins();
            let path = self.own_view(tid, &mem::absolute(tid, AT_FDCWD, word))?;
            if !self.waits_for_earlier(tid, &path) {
                return self.followed(tid, &path).map(Cow::into_owned);
            }
        }
    }

    fn program(&self, tid: i32, path: &[u8], depth: u32) {
        self.content(tid, path);
        self.right_at(tid, path, RUN);
        let Some(head) = mem::head(path) else {
            // Not there, or no file: the look says so. Else nobody can say which interpreter or loader it names.
            let is_file = answer::stat(path, true).is_ok_and(|there| there.st_mode & S_IFMT == S_IFREG);
            if is_file && answer::may(path, "run") == Got::Found("yes".to_owned()) {
                self.gap_at(
                    tid,
                    "program",
                    path,
                    "it may be run and not read, so nobody knows what the kernel starts for it",
                );
            }
            return;
        };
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
            Ok(address) => match parse_peer(&address, call.tid).map(|peer| self.as_reached(call.tid, peer)) {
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

    /// The same for a call that goes there, also by a link at the end.
    fn as_reached(&self, tid: i32, peer: Peer) -> Option<Peer> {
        match self.as_seen(tid, peer)? {
            Peer::Unix(path) => self.followed(tid, &path).map(|path| Peer::Unix(path.into_owned())),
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
                let born = answer::born(path);
                let mut state = self.state();
                // Most work has no such socket at all, and then nobody asks where the path leads.
                let has_any = state.bound.keys().any(|one| matches!(one, Peer::Unix(_)));
                let end = has_any.then(|| state.owned.place(path, true).name);
                let by = end.and_then(|end| state.bound.get(&Peer::Unix(end)).copied());
                let by = by.filter(|_| born.is_some_and(|born| state.servers.contains(&born)));
                drop(state);
                match by {
                    // The name of a socket that the work made can be another one at the next run, and says nothing.
                    Some(by) if is_there => Ok(vec![by]),
                    _ => {
                        self.look(call.tid, path);
                        if is_there { Err("what it answers is not in the record".to_owned()) } else { Ok(Vec::new()) }
                    }
                }
            }
            Peer::Abstract(name) => match net::abstracts(&self.tables(call).at, name) {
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
            // Nobody can be at port 0: the kernel gives another port to each socket that asks for that one.
            Peer::Inet(address) if address.port() == 0 => Ok(Vec::new()),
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
                // At port 0 what the call gets goes by whether the machine has the address, also that of loopback.
                if !net::is_everywhere(end) || address.port() == 0 {
                    self.rests_on(target, has_ours(call.tid), SocketAddr::new(end, 0));
                }
                let why = match net::has_ports(&self.tables(call).at) {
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
    /// hold it, and each file that it has mapped stands there by its whole path. A program can read them of who started it. Where the
    /// root is stands fast from the start. What the text says of another place is asked once the places are known: a plug-in can read
    /// before it names them.
    fn text_of(&self, tid: i32, who: i32, name: &[u8]) {
        let text = match name {
            b"cmdline" | b"environ" => mem::bytes_of(format!("/proc/{who}/{}", answer::text(name))).ok(),
            // All three name the same files.
            b"maps" | b"smaps" | b"numa_maps" => mem::mapped(who).map(|files| files.join(&0)),
            _ => return,
        };
        let root = text.as_ref().is_none_or(|text| self.told_by(text).contains(""));
        let root = root.then(|| Item::Root(String::from_utf8_lossy(&mem::exe(tid)).into_owned()));
        let mut state = self.state();
        let target = state.spans.target(tid);
        for one in root.into_iter().chain(text.map(Item::Read)) {
            state.spans.note(target, one, UNKNOWN);
        }
    }

    /// Where a path leads in `/proc` by a link that the unit itself made. That counts as if the unit had named what is there,
    /// since `/proc/self` is another process here. By a link that was there before, it is a gap.
    fn own_way(&self, tid: i32, path: &[u8]) -> Option<Vec<u8>> {
        if !self.links_to_proc.load(Relaxed) {
            return None;
        }
        let mut state = self.state();
        let target = state.spans.target(tid);
        let by = state.owned.place(path, true).by;
        // Behind the first name in `/proc`, the way is the recorder's own.
        let by: Vec<_> = by.into_iter().take_while(|at| !at.starts_with(b"/proc/")).collect();
        let to = Place { name: Vec::new(), by };
        if !matches!(state.owner(&to, LINK, target), Owner::Via) {
            return None;
        }
        drop(state);
        let way = answer::way_into_proc(path, true)?;
        self.by_way_of(tid, &to);
        Some(way)
    }

    /// The path for a call that follows a link at its end. `None` as [`World::own_view`] says.
    fn followed<'a>(&self, tid: i32, path: &'a [u8]) -> Option<Cow<'a, [u8]>> {
        match self.own_way(tid, path) {
            Some(way) => self.led(tid, &way).map(Cow::Owned),
            None => Some(Cow::Borrowed(path)),
        }
    }

    /// The same as [`World::own_view`] for such a way. The directory of a process and its open files can change up to the call
    /// itself, unless nobody is there to do that: the caller waits in its call. Where somebody is, it is a gap.
    fn led(&self, tid: i32, way: &[u8]) -> Option<Vec<u8>> {
        let names: Vec<&[u8]> = way.split(|byte| *byte == b'/').skip(2).collect();
        let (who, what) = match names[..] {
            [who, b"task", _, what, ..] | [who, what, ..] => (who, what),
            _ => return self.own_view(tid, way),
        };
        let number = std::str::from_utf8(who).ok().and_then(|who| who.parse().ok());
        let is_itself = who == b"self" || who == b"thread-self" || number.map(mem::group) == Some(mem::group(tid));
        let stays = match what {
            b"root" | b"fd" | b"map_files" => {
                is_itself && !self.shares.load(Relaxed) && mem::status(tid, "Threads") == Some(1)
            }
            // Where another one changes the directory, both are asked for ([`World::turns`]).
            b"cwd" | b"exe" => is_itself,
            _ => true,
        };
        if !stays {
            let way = answer::text(way);
            let text =
                format!("a link that it made leads to {way}, and another thread or process can change what is there");
            self.gap(tid, "process", text);
            return None;
        }
        let path = self.own_view(tid, way)?;
        // The kernel's link says where that is, also to a program that came to it by a path from here.
        self.whole(tid, &path);
        Some(path)
    }

    /// The path as the recorder must name it. `/proc/self` means another process here, and what it links to is a path like
    /// any other. `None` where the path tells the work only about itself.
    fn own_view(&self, tid: i32, path: &[u8]) -> Option<Vec<u8>> {
        // Below `/dev/fd` is what is below `/proc/self/fd`, also behind a `..`.
        if let Some(rest) = path.strip_prefix(b"/dev/fd/").filter(|rest| rest.starts_with(b"..")) {
            return self.own_view(tid, &[b"/proc/self/fd/", rest].concat());
        }
        if let Cow::Owned(straight) = answer::straight_in_proc(path) {
            return self.own_view(tid, &straight);
        }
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
                let (dir, name) = split(path);
                return match self.own_way(tid, dir) {
                    Some(way) => self.led(tid, &join(&way, name)),
                    None => Some(path.to_vec()),
                };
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
        let link = link.join(&b'/');
        let is_its_own = link == b"cwd" && mem::group(who) == mem::group(tid);
        let to = if is_its_own { mem::cwd(tid) } else { mem::proc_link(who, &link) }.ok()?;
        if let Some(gone) = to.strip_suffix(b" (deleted)") {
            // Memory of its own, or a file that it made with no name (O_TMPFILE).
            let has_no_name = gone.starts_with(b"/memfd:")
                || split(gone).1.strip_prefix(b"#").is_some_and(|name| name.iter().all(u8::is_ascii_digit));
            if let Some(rest) = names.next().filter(|rest| !rest.is_empty()) {
                return self.opened(tid, &to, rest);
            }
            if gone.starts_with(b"/") && !has_no_name && !self.is_own(tid, gone) {
                self.gap_at(tid, "moved", gone, "opened again after it was taken away");
            }
            return None;
        }
        if !to.starts_with(b"/") {
            return None; // a pipe, a socket: how it came to be was seen
        }
        let to = self.opened(tid, &to, names.next().unwrap_or_default())?;
        // From the root of a process it can go to its directory, and so on. Each time less of the path is left.
        if to.starts_with(b"/proc/") || to.starts_with(b"/dev/") { self.own_view(tid, &to) } else { Some(to) }
    }

    /// A path from a directory that a process is in or has open, by the name that the kernel has for that now. It is the one
    /// by which the unit came there, unless somebody moved the directory or took it away.
    fn opened(&self, tid: i32, base: &[u8], rest: &[u8]) -> Option<Vec<u8>> {
        let at = |base: &[u8], rest: &[u8]| if rest.is_empty() { base.to_vec() } else { join(base, rest) };
        if let Some(gone) = base.strip_suffix(b" (deleted)")
            && answer::stat(base, false).is_err()
        {
            if !self.is_own(tid, gone) {
                self.gap_at(tid, "moved", gone, "a directory that it works in or has open was taken away");
            }
            // The kernel still gets from there to the one above, which has its name as before unless it is gone too.
            let (mut dir, mut rest) = (gone, rest);
            while let Some(more) = rest.strip_prefix(b"..").filter(|more| more.is_empty() || more[0] == b'/')
                && (dir == gone || answer::stat(dir, false).is_err())
            {
                (dir, rest) = (split(dir).0, more.strip_prefix(b"/").unwrap_or(more));
            }
            return Some(at(dir, rest));
        }
        mem::goes_from(base);
        if self.is_moved(tid, base) {
            self.gap_at(tid, "moved", base, "another unit gave a directory this name in which this one was already");
        }
        Some(at(base, rest))
    }

    /// Whether another unit moved this directory, and the unit of this thread has not asked for it under its new name.
    fn is_moved(&self, tid: i32, dir: &[u8]) -> bool {
        // Each call with a path by the working directory comes here.
        if !self.moved_dirs.load(SeqCst) {
            return false;
        }
        let mut state = self.state();
        let target = state.spans.target(tid);
        let is_other = |(by, _): &&(usize, usize)| !state.spans.is_own(*by, target);
        let Some(since) = ups(dir).filter_map(|at| state.moved.get(at)).filter(is_other).map(|(_, since)| *since).max()
        else {
            return false;
        };
        let is_it = |item: &Item| {
            let Item::Path(place, _) = item else { return false };
            *place >= since && state.answers[*place].leads.iter().flatten().any(|to| to.name == dir)
        };
        let knows = [target, SHARED].iter().any(|one| state.spans.targets[*one].asked().any(is_it));
        let place = Place { name: dir.to_vec(), by: Vec::new() };
        !knows && !matches!(state.owner(&place, FILE, target), Owner::Own)
    }

    /// Takes one stopped call. A fault of the recorder itself goes into the record, and is never a call that nobody
    /// read.
    pub fn take(&self, call: &Call) {
        self.calls.fetch_add(1, Relaxed);
        self.doings.takes();
        // A program in Go sets some sixty handlers at its start, and one call in four of its tests is such a one. It asks for nothing
        // and changes nothing that a record is about, so it does not wait for its turn beside the others. After a rename the call
        // that comes next says that it is over, whichever it is.
        let is_handler = call.arch == ARCH_X86_64 && c_long::from(call.nr) == SYS_rt_sigaction;
        if is_handler && self.moving.load(SeqCst) == 0 && ends_no_call(call.tid, call.args[1]) == Ok(true) {
            return;
        }
        self.has_moved(call.tid);
        if let Some(lost) = self.doings.comes(call) {
            self.was_not_made(lost);
        }
        crate::span::stops(Some(call.tid));
        self.order.comes(call);
        let mut turns = self.comes(call);
        let mut read = mem::based(|| self.surely(call, || self.read(call)));
        let texts = std::mem::take(&mut read.texts);
        self.holds(call.tid, &read.from);
        turns.extend(self.was_read(call.tid, read.is_used.then(|| texts.clone())));
        if read.is_used {
            turns.iter().for_each(|to| self.read_from(call, &texts, to));
        }
        #[cfg(test)]
        tests::comes_before_it_counts(call, &texts);
        order::is_read();
        crate::span::stops(None);
        #[cfg(test)]
        tests::comes_before_it_goes(call, &texts);
        #[cfg(test)]
        tests::comes_between(call, &texts);
    }

    fn met(&self) -> MutexGuard<'_, Met> {
        self.met.lock().unwrap_or_else(|held| held.into_inner())
    }

    /// The work comes to a directory by this path.
    pub fn meets(&self, path: &[u8]) {
        let Some(Directory { number, born, .. }) = answer::directory(path) else { return };
        if self
            .met()
            .dirs
            .get(&number)
            .is_some_and(|known| known.born == born && known.names.iter().any(|had| had == path))
        {
            return;
        }
        let Some(name) = mem::realpath(path) else { return };
        let mut met = self.met();
        let known = met.dirs.entry(number).or_insert_with(|| Known { born, names: vec![name.clone()] });
        let is_there = |had: &Vec<u8>| answer::directory(had).is_some_and(|there| there.number == number);
        if !known.names.contains(&name) {
            // Under a second name it was moved, unless one that it had still leads there too.
            if known.names.iter().any(is_there) {
                known.names.push(name);
            } else if known.born != born {
                // The number of one that is gone was given again. Where the file system is a layered one, the first write into a
                // directory from below gives that a new time too, so there nobody knows.
                known.names = if mem::has_the_kernels_clock(path) { vec![name] } else { Vec::new() };
            }
        }
        known.born = born;
    }

    /// A call was read that goes from directories which the process holds. Each has to have a name by which the work came to it. This is
    /// asked after the looks, so that they were at the right directory, and once for each name in a unit: one that is moved has
    /// another name from then on. Where it comes back, or another one gets its name, the end of the unit shows it ([`World::left`]).
    fn holds(&self, tid: i32, from: &[Vec<u8>]) {
        // Nobody gives the root another name, and a process can go from there without ever having come to it (`/proc/self/root`).
        for name in from.iter().filter(|name| !name.starts_with(b"/proc/") && name[..] != *b"/") {
            let mut state = self.state();
            let target = state.spans.target(tid);
            if target == GONE || state.spans.targets[target].held.contains_key(name) {
                continue;
            }
            drop(state);
            let number = answer::directory(name).map(|there| there.number);
            let is_right = number
                .is_some_and(|number| self.met().dirs.get(&number).is_some_and(|known| known.names.contains(name)));
            let mut state = self.state();
            state.spans.targets[target].held.insert(name.clone(), number.filter(|_| is_right));
            // It can be a file that the process has open, such as its program.
            if is_right || number.is_none() && answer::stat(name, true).is_ok() {
                continue;
            }
            let at = name.strip_suffix(b" (deleted)").filter(|_| number.is_none()).unwrap_or(name);
            self.was_moved(&mut state, target, at);
        }
    }

    /// This is another directory now than the one that the work had, or none.
    fn was_moved(&self, state: &mut State, target: usize, at: &[u8]) {
        // What the unit made it can move and take away itself.
        let place = Place { name: at.to_vec(), by: Vec::new() };
        if matches!(state.owner(&place, LINK, target), Owner::Outside) {
            let named = self.named(at);
            let what = format!("{named}: somebody else moved this directory or took it away while the work was in it");
            state.spans.gap(target, "moved", b"", what);
        }
    }

    /// The directories on the way to what is in a list of uses outside the units. For a unit, [`Races`] says who changed one.
    fn were_away(&self, whose: usize, list: &str) {
        let state = &mut *self.state();
        let State { owned, spans, answers, .. } = state;
        let uses: Vec<(&Arc<Place>, usize)> = spans
            .listed(whose, list)
            .filter_map(|(item, at)| match item {
                Item::Path(place, kind) => Some((answers[*place].leads[usize::from(*kind != LINK)].as_ref()?, at)),
                _ => None,
            })
            .collect();
        owned.look_again(uses.iter().map(|(place, _)| &***place));
        let gone = owned.were_away(&uses);
        for dir in gone {
            let what = "somebody else moved this directory or gave it other rights, or did so for a while, while the work used it";
            let what = format!("{}: {what}", self.named(&dir));
            spans.gap(whose, "moved", b"", what);
        }
    }

    /// A unit is over, and its answers are looked at once more after this. Each directory from which it went has to be at its name
    /// still. Else what they rest on can be of the one that is there now. And where it took something away and looked again, there has to
    /// be nothing still.
    fn left(&self, target: usize) {
        let held = std::mem::take(&mut self.state().spans.targets[target].held);
        for (name, number) in held.into_iter().filter(|(_, number)| number.is_some()) {
            if answer::directory(&name).map(|there| there.number) != number {
                self.was_moved(&mut self.state(), target, &name);
            }
        }
        let state = &mut *self.state();
        // Not all its own places: what belongs to no unit has as many as the whole run, and this comes at the end of each unit.
        let looked = state.spans.looks_of(target).flat_map(|one| &one.away);
        let back: BTreeSet<Vec<u8>> = looked.filter(|name| state.owned.is_back(name)).cloned().collect();
        back.into_iter().for_each(|name| state.spans.gap(target, "moved", &name, BACK.to_owned()));
    }

    fn ways(&self) -> MutexGuard<'_, Ways> {
        self.ways.lock().unwrap_or_else(|held| held.into_inner())
    }

    /// A thread makes a call, so the one before it is over. Gives the directories to which others change at this moment.
    fn comes(&self, call: &Call) -> Vec<Vec<u8>> {
        let mut ways = self.ways();
        ways.to.remove(&call.tid);
        if ways.from.len() == ways.from.capacity() {
            ways.from.retain(|tid, _| !mem::is_gone(*tid));
        }
        ways.from.insert(call.tid, FromThere { call: *call, texts: None, late: Vec::new() });
        ways.to.retain(|by, _| mem::is_in(*by, &TURNS));
        let is_it = |by: i32| mem::have_one_directory(by, call.tid, self.shares.load(Relaxed));
        ways.to.iter().filter(|(by, _)| is_it(**by)).map(|(_, to)| to.clone()).collect()
    }

    /// The call is read: with these paths, where it goes from the directory of its process. Gives the directories to which others
    /// changed meanwhile.
    fn was_read(&self, tid: i32, texts: Option<Vec<(u64, Vec<u8>)>>) -> Vec<Vec<u8>> {
        let mut ways = self.ways();
        let Some(mut way) = ways.from.remove(&tid) else { return Vec::new() };
        let late = std::mem::take(&mut way.late);
        if texts.is_some() {
            way.texts = texts;
            ways.from.insert(tid, way);
        }
        late
    }

    /// A call changes the directory of its process. The calls of others that go from there and are still on their way can come to
    /// either one.
    fn turns(&self, tid: i32, to: &[u8]) {
        let shares = self.shares.load(Relaxed);
        if !shares && mem::status(tid, "Threads") == Some(1) {
            return;
        }
        let Some(to) = mem::realpath(to) else { return }; // it changes nothing
        let mut ways = self.ways();
        ways.to.insert(tid, to.clone());
        let mut on_their_way = Vec::new();
        for (other, way) in ways.from.iter_mut().filter(|(other, _)| **other != tid) {
            if !mem::is_in(*other, &[way.call.nr.into()]) || !mem::have_one_directory(tid, *other, shares) {
                continue;
            }
            match &way.texts {
                Some(texts) => on_their_way.push((way.call, texts.clone())),
                None => way.late.push(to.clone()),
            }
        }
        drop(ways);
        for (call, texts) in on_their_way {
            self.read_from(&call, &texts, &to);
        }
    }

    /// Reads a call once more, from another directory than the one in which its process was.
    fn read_from(&self, call: &Call, texts: &[(u64, Vec<u8>)], to: &[u8]) {
        if only_asks(call) {
            mem::based_on(to, texts, || self.surely(call, || self.read(call)));
        } else {
            let what =
                "another thread or process changed its directory while a call that goes from there was on its way";
            self.gap(call.tid, "process", what.to_owned());
        }
    }

    /// Does this for a call. Where it fails, the record says so.
    pub fn surely(&self, call: &Call, what: impl FnOnce()) {
        let listens = Listens::new();
        std::panic::catch_unwind(std::panic::AssertUnwindSafe(what))
            .unwrap_or_else(|_| self.blind(format!("the recorder failed at call {}", call.nr)));
        for lost in listens.heard() {
            match &lost.path[..] {
                _ if lost.is_own_lack() => self.blind(lost.says()),
                path if answer::is_made_up(path) => self.gap(call.tid, "look", lost.says()),
                path => self.gap_at(call.tid, "look", path, lost.says()),
            }
        }
    }

    /// The call that [`World::take`] has just read, where what the kernel gives for it counts. If the kernel makes it,
    /// [`World::ended`] has to hear of that before the thread goes on, and before [`Doings::ends`] has, for which the record waits.
    ///
    /// Whoever waits for it has this alone. Its thread can end with no word, and another one that begins a program then gets the
    /// number, so nothing may be found by that later.
    pub fn awaits(&self, tid: i32, nr: i32) -> Option<Asks> {
        let asks = ASKS.contains(&nr.into()).then(|| self.state().asks.remove(&tid)).flatten()?;
        self.twice.fetch_add(u64::from(!matches!(asks.what, What::Address { .. })), Relaxed);
        self.doings.asks(tid, asks.by);
        Some(asks)
    }

    /// The call was to take away what is at a name that the unit did not make, or to move it, and `gave` is what the kernel said. From the
    /// read of the call on that counts as done. Where it was not, what is there now is no doing of the unit.
    fn went(&self, by: usize, path: &[u8], name: &[u8], to: Option<&[u8]>, gave: Option<i64>) {
        let mut state = self.state();
        let what = match gave {
            Some(0) => return,
            None => NOBODY_SAW,
            Some(gave) => {
                let is_as_before = state.owned.stays(name, to, by);
                // It found nothing there, though there is a directory to which it could have moved it.
                let was_away = gave == -i64::from(ENOENT)
                    && to.is_none_or(|to| {
                        answer::stat(split(to).0, true).is_ok_and(|dir| dir.st_mode & S_IFMT == S_IFDIR)
                    });
                if is_as_before && !was_away {
                    return; // the kernel refused it, and what the record says of the place is so still
                }
                "somebody else took it away or changed it right before a call that was to take it away, and that call failed"
            }
        };
        state.spans.gap(by, "moved", path, what.to_owned());
    }

    /// The same for a call that the kernel was to refuse, as the recorder saw the place.
    fn stayed(&self, by: usize, path: &[u8], errors: &[i32], gave: Option<i64>) {
        let what = match gave {
            Some(gave) if errors.iter().any(|error| gave == -i64::from(*error)) => return,
            // A signal ended it before it did anything, and the kernel makes it again.
            Some(gave) if (-ERESTART_BLOCK..=-ERESTART_SYS).contains(&gave) => return,
            Some(_) => {
                "somebody else put something else there right before a call that was to take it away, and that call did not find what was there before"
            }
            None => NOBODY_SAW,
        };
        self.state().spans.gap(by, "moved", path, what.to_owned());
    }

    /// The kernel made the change with this number, or refused it. A call of the unit that came before the recorder knew that counts what it
    /// found there as the unit's own.
    fn hears(&self, by: usize, path: &[u8], change: usize, gave: Option<i64>) -> bool {
        let mut state = self.state();
        let is_made = gave.is_none_or(|gave| gave >= 0);
        if !state.owned.hears(change, is_made) {
            let what = "the kernel refused a call that was to change this, and another one of the unit used it before the recorder knew that";
            state.spans.gap(by, "moved", path, what.to_owned());
        }
        is_made
    }

    /// The same for the move of what the unit made, and for a write to what was not its own.
    fn changed(&self, by: usize, path: &[u8], change: usize, were: &[Carried], gave: Option<i64>) {
        if gave.is_none() {
            self.state().spans.gap(by, "moved", path, NOBODY_SAW.to_owned());
        }
        if self.hears(by, path, change, gave) {
            return;
        }
        let mut state = self.state();
        for (name, moved, bound) in were {
            state.moved.remove(name);
            state.moved.extend(moved.map(|moved| (name.clone(), moved)));
            let peer = Peer::Unix(name.clone());
            state.bound.remove(&peer);
            state.bound.extend(bound.map(|by| (peer, by)));
        }
    }

    /// The same for a call that was to make what the recorder did not find there. What its thread gets must be what it would have made. `found`
    /// is what another call of the work found there since, before it did anything itself: it can have emptied the file by now.
    fn made(&self, asks: &Asks, path: &[u8], refuses: bool, found: Option<Found>, gave: Option<i64>) {
        let what = match gave {
            None => "nobody could see whether the kernel made it for this call",
            Some(gave) if refuses && [-i64::from(EEXIST), -i64::from(EADDRINUSE)].contains(&gave) => {
                "somebody else made it right before a call that was to make it, and that call failed"
            }
            Some(0) if c_long::from(asks.call.nr) == SYS_bind => {
                self.state().servers.extend(answer::born(path));
                return;
            }
            Some(_) if refuses => return,
            // The kernel refused it for another reason.
            Some(gave) if gave < 0 && answer::stat(path, true).is_err() => return,
            // An empty file is what the call would have made, whoever made it. Its thread has not gone on, so it wrote nothing yet. What is
            // at the path can be another file by now than the one that the thread got.
            Some(gave) => {
                let there = found.or_else(|| answer::stat(path, true).ok().map(Found::from));
                let is_its = |there: &Found| {
                    mem::held_file(asks.call.tid, gave).is_ok_and(|its| Found::from(its).number == there.number)
                };
                if there.is_some_and(|there| there.is_empty_file && is_its(&there)) {
                    return;
                }
                "somebody else made it or changed it right at a call that was to make it"
            }
        };
        self.state().spans.gap(asks.by, "moved", path, what.to_owned());
    }

    /// The call is to make what is not at this path. `before` is what [`World::make_new`] gave.
    fn is_to_make(&self, tid: i32, path: &[u8], refuses: bool, before: Option<Before>) {
        let mut state = self.state();
        let (Some(who), Some(before)) = (state.doer(tid), before) else { return };
        if let Some(call) = Doings::call() {
            let what = What::Makes { path: path.to_vec(), refuses, change: state.owned.waits(before) };
            state.asks.insert(tid, Asks { call, by: who.span, what, closed: Vec::new() });
        }
    }

    /// The kernel gave up a call that counts as done.
    fn was_not_made(&self, Doing { span, at }: Doing) {
        let what = "a process was ended in the middle of a call that was to change this, and nobody saw the kernel make that call";
        self.state().spans.gap(span, "process", &at, what.to_owned());
    }

    /// What the kernel gave for a call that [`World::awaits`] named, or nothing where it can have made the call and nobody could
    /// see that. The thread is stopped behind its call, or it is gone.
    pub fn ended(&self, asks: &Asks, gave: Option<i64>) {
        #[cfg(test)]
        tests::comes_behind_it(asks);
        self.surely(&asks.call, || {
            if gave.is_some_and(|gave| gave < 0) {
                self.state().opens_again(&asks.closed);
            }
            match &asks.what {
                What::Address { peer, is_ours, is_low } => self.asked(asks, (peer, *is_ours, *is_low), gave),
                What::Goes { path, name, to } => self.went(asks.by, path, name, to.as_deref(), gave),
                What::Stays { path, errors } => self.stayed(asks.by, path, errors, gave),
                What::Changes { path, change, were } => self.changed(asks.by, path, *change, were, gave),
                What::Makes { path, refuses, change } => {
                    let found = self.state().owned.found(*change);
                    self.hears(asks.by, path, *change, gave);
                    self.made(asks, path, *refuses, found, gave);
                }
            }
        });
    }

    /// A signal can end a call of this process before the recorder has taken it, and nothing makes it again. Such a call says
    /// what it never says when nobody watches.
    pub fn is_unguarded(&self, tid: i32) {
        self.gap(tid, "signal", "one can end a call of a process that the recorder may not trace".to_owned());
    }

    fn read(&self, call: &Call) {
        if call.arch != ARCH_X86_64 || call.nr as u32 & 0x4000_0000 != 0 {
            return self.gap(call.tid, "call", "a 32-bit call: its numbers are not read here".to_owned());
        }
        let args = &call.args;
        let cwd = AT_FDCWD as u64;
        let tid = call.tid;
        let ends_in_slash = Cell::new(false);
        let at = |dir: u64, named_at: u64| match self.path_in_turn(tid, dir as i32, named_at) {
            Ok((path, ..)) if path.is_empty() => Some(path),
            Ok((path, ends, base)) => {
                ends_in_slash.set(ends);
                if self.mark.as_ref().is_some_and(|mark| mark.has(&path)) {
                    let look = self.state().mark(tid, &path);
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
                // The C library looks there for the stack of the first thread: for the runtime of Rust as each program starts,
                // and for whoever else asks for that stack. The paths that it reads on the way reach nobody.
                let is_outside = |library: Vec<u8>| self.told_by(&library).is_empty();
                if path == b"/proc/self/maps" && mem::libc_at(tid, named_at).is_some_and(is_outside) {
                    return None;
                }
                if base == 0 {
                    let path = self.own_view(tid, &path)?;
                    self.whole(tid, &path);
                    return Some(path);
                }
                let (base, rest) = path.split_at(base.min(path.len()));
                let rest = rest.strip_prefix(b"/").unwrap_or(rest);
                self.own_view(tid, &self.opened(tid, base, rest)?)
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
                order::goes_by(&path);
                then(&path);
            }
        };
        // The same for a call that goes on by a link at the end, or with a slash there, which says so.
        let goes_on = |dir: u64, path: u64, follows: bool, then: &dyn Fn(&[u8])| {
            with(dir, path, &|path| {
                let follows = follows || ends_in_slash.get();
                let end = if follows { self.followed(tid, path) } else { Some(Cow::Borrowed(path)) };
                end.iter().for_each(|path| then(path));
            });
        };
        let to_end = |dir: u64, path: u64, then: &dyn Fn(&[u8])| goes_on(dir, path, true, then);
        // With a slash at the end the kernel goes through a link there, whatever the flags say.
        let opens = |dir: u64, path: u64, flags: i32| {
            goes_on(dir, path, flags & O_NOFOLLOW == 0 && flags & (O_CREAT | O_EXCL) != O_CREAT | O_EXCL, &|path| {
                self.open(tid, path, if ends_in_slash.get() { flags & !O_NOFOLLOW } else { flags });
            });
        };
        let follows = |flags: u64| flags & AT_SYMLINK_NOFOLLOW as u64 == 0;
        let look_as = |dir: u64, path: u64, follow: bool, then: &dyn Fn(&[u8])| {
            goes_on(dir, path, follow, &|path| {
                if follow || ends_in_slash.get() {
                    self.look(tid, path);
                } else {
                    self.look_at(tid, path);
                }
                then(path);
            });
        };
        // The rights come first: what the kernel refuses is undone as [`World::write`] found it.
        let sets_rights = |dir: u64, path: u64, follow: bool| {
            goes_on(dir, path, follow, &|path| {
                if follow || ends_in_slash.get() {
                    self.sets_rights(tid, path);
                    self.write(tid, path);
                    self.moves_link(path);
                    return;
                }
                if answer::stat(path, false).is_ok_and(|there| there.st_mode & S_IFMT != S_IFLNK) {
                    self.sets_rights(tid, path);
                }
                self.write_at(tid, path);
            });
        };
        let may = |dir: u64, path: u64, how: u64, follow: bool| {
            goes_on(dir, path, follow, &|path| self.may(tid, path, how, follow || ends_in_slash.get()));
        };
        match call.nr as c_long {
            SYS_open => opens(cwd, args[0], args[1] as i32),
            SYS_creat => to_end(cwd, args[0], &|path| self.open(tid, path, O_CREAT | O_WRONLY | O_TRUNC)),
            SYS_openat => opens(args[0], args[1], args[2] as i32),
            SYS_openat2 => match mem::words::<3>(tid, args[2]) {
                // Its words are the flags, the mode and the rule. RESOLVE_IN_ROOT gives the path another root.
                Ok(how) if how[2] & RESOLVE_IN_ROOT != 0 => {
                    self.gap(tid, "call", "openat2 with a root of its own".to_owned())
                }
                Ok(how) => {
                    // Any other rule can refuse the path for a link on the way.
                    if how[2] != 0 {
                        with(args[0], args[1], &|path| ups(path).for_each(|at| self.look_at(tid, at)));
                    }
                    opens(args[0], args[1], how[0] as i32);
                }
                Err(error) => self.unread(call, error),
            },
            SYS_stat => to_end(cwd, args[0], &|path| self.look(tid, path)),
            SYS_access => may(cwd, args[0], args[1], true),
            SYS_chdir => to_end(cwd, args[0], &|path| {
                self.look(tid, path);
                self.right_at(tid, path, RUN);
                self.turns(tid, path);
            }),
            SYS_fchdir => match self.held_in_turn(tid, args[0] as i32) {
                Ok(path) => {
                    if let Some(path) = self.opened(tid, &path, b"").and_then(|path| self.own_view(tid, &path)) {
                        self.right_at(tid, &path, RUN);
                    }
                    self.turns(tid, &path);
                }
                Err(EBADF | ENOENT) => {}
                Err(error) => self.unread(call, error),
            },
            SYS_lstat | SYS_readlink => look_as(cwd, args[0], false, &|_| {}),
            SYS_newfstatat => look_as(args[0], args[1], follows(args[3]), &|_| {}),
            SYS_statx => look_as(args[0], args[1], follows(args[2]), &|_| {}),
            SYS_faccessat2 => may(args[0], args[1], args[2], follows(args[3])),
            SYS_faccessat => may(args[0], args[1], args[2], true),
            SYS_readlinkat => look_as(args[0], args[1], false, &|_| {}),
            SYS_inotify_add_watch => {
                let follow = args[2] as u32 & IN_DONT_FOLLOW == 0;
                goes_on(cwd, args[1], follow, &|path| {
                    self.may(tid, path, R_OK as u64, follow || ends_in_slash.get());
                    if args[2] as u32 & opens::INOTIFY != 0 {
                        self.opens.are_heard_at(path);
                    }
                });
            }
            SYS_getdents | SYS_getdents64 => match self.held_in_turn(tid, args[0] as i32) {
                Ok(path) => {
                    if let Some(path) = self.opened(tid, &path, b"").and_then(|path| self.own_view(tid, &path)) {
                        self.names(tid, &path);
                    }
                }
                Err(EBADF | ENOENT) => {}
                Err(error) => self.unread(call, error),
            },
            SYS_statfs => to_end(cwd, args[0], &|path| {
                self.look(tid, path);
                // Where nothing is, that is the answer, and the look has it. What the kernel makes up takes no space.
                if answer::stat(path, true).is_ok() && !answer::is_made_up(path) {
                    self.gap_at(tid, "host", path, "how much space is free in its file system");
                }
            }),
            SYS_getxattr | SYS_lgetxattr | SYS_listxattr | SYS_llistxattr => {
                // One of the user's own is as the content: who may not read that gets none. `ls` asks for others, at each file.
                let is_to_read = matches!(call.nr as c_long, SYS_getxattr | SYS_lgetxattr)
                    && mem::words::<1>(tid, args[1]).map_or(true, |[name]| name.to_ne_bytes().starts_with(b"user."));
                look_as(cwd, args[0], matches!(call.nr as c_long, SYS_getxattr | SYS_listxattr), &|path| {
                    if is_to_read {
                        self.right_at(tid, path, READ);
                    }
                    if !self.is_new(tid, path) && answer::has_attributes(path) {
                        self.gap_at(tid, "attribute", path, "an extended attribute of it");
                    }
                });
            }
            SYS_fgetxattr | SYS_flistxattr => {
                let path = match self.held_in_turn(tid, args[0] as i32) {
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
            SYS_prctl if args[0] == PR_SET_SECCOMP as u64 => {
                self.own_filter(call, (args[1] == SECCOMP_MODE_FILTER as u64).then_some(args[2]));
            }
            SYS_prctl | SYS_capset | SYS_setuid | SYS_setgid | SYS_setreuid | SYS_setregid | SYS_setresuid
            | SYS_setresgid | SYS_setgroups | SYS_setfsuid | SYS_setfsgid => self.gave_away.store(true, Relaxed),
            SYS_unshare => {
                if args[0] & CLONE_NEWUSER as u64 != 0 {
                    self.gave_away.store(true, Relaxed);
                }
                self.own_world(tid, "unshare", args[0]);
            }
            // Into a namespace of another process, with all that it has open.
            SYS_setns => {
                let why = "setns: it went into a namespace of another process, with what it had open";
                self.changes(tid, "namespace", why.to_owned());
            }
            SYS_exit | SYS_exit_group => {}
            SYS_rt_sigaction => match ends_no_call(tid, args[1]) {
                Ok(true) => {}
                Ok(false) => {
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
            SYS_execve => to_end(cwd, args[0], &|path| self.exec(tid, path, args[2])),
            SYS_execveat => {
                if args[4] & EMPTY != 0 && mem::is_empty(tid, args[1]) {
                    match self.held_in_turn(tid, args[0] as i32) {
                        Ok(path) if path.starts_with(b"/memfd:") => {
                            self.gap(tid, "program", "a program that was run from memory".to_owned());
                        }
                        Ok(path) => self.exec(tid, &path, args[3]),
                        Err(error) => self.unread(call, error),
                    }
                } else if follows(args[4]) {
                    to_end(args[0], args[1], &|path| self.exec(tid, path, args[3]));
                } else {
                    goes_on(args[0], args[1], false, &|path| {
                        self.itself(tid, path);
                        let is_link = answer::stat(path, false).is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK);
                        if !is_link || ends_in_slash.get() {
                            self.exec(tid, path, args[3]);
                        }
                    });
                }
            }
            SYS_mkdir | SYS_mknod => with(cwd, args[0], &|path| self.make(tid, path, false)),
            SYS_mkdirat | SYS_mknodat => with(args[0], args[1], &|path| self.make(tid, path, false)),
            SYS_symlink => with(cwd, args[1], &|path| self.make_link(tid, args[0], path)),
            SYS_symlinkat => with(args[1], args[2], &|path| self.make_link(tid, args[0], path)),
            SYS_link | SYS_linkat => {
                let (from_dir, from, to_dir, to) = if call.nr as c_long == SYS_link {
                    (cwd, args[0], cwd, args[1])
                } else {
                    (args[0], args[1], args[2], args[3])
                };
                // Only linkat follows a link at the end, and only if it is told so. Else the new name is that link once more.
                let follows = call.nr as c_long == SYS_linkat && args[4] & AT_SYMLINK_FOLLOW as u64 != 0;
                let is_link = Cell::new(false);
                goes_on(from_dir, from, follows, &|path| {
                    let follows = follows || ends_in_slash.get();
                    let there = answer::stat(path, false);
                    is_link.set(!follows && there.as_ref().is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK));
                    if !follows {
                        self.look_at(tid, path);
                        if is_link.get() {
                            self.moves_file(&mut self.state(), tid, path); // a second name moves the stamp of the link
                        }
                        if is_link.get() || there.is_err() {
                            return;
                        }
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
                    let replaces = call.nr as c_long != SYS_renameat2 || args[4] & u64::from(RENAME_NOREPLACE) == 0;
                    self.rename(tid, &from, &to, replaces);
                }
            }
            SYS_unlink | SYS_rmdir => {
                with(cwd, args[0], &|path| self.take_away(tid, path, call.nr as c_long == SYS_rmdir));
            }
            SYS_unlinkat => {
                with(args[0], args[1], &|path| self.take_away(tid, path, args[2] as i32 & AT_REMOVEDIR != 0));
            }
            SYS_lchown => sets_rights(cwd, args[0], false),
            SYS_chmod | SYS_chown => sets_rights(cwd, args[0], true),
            SYS_truncate | SYS_setxattr | SYS_removexattr => to_end(cwd, args[0], &|path| {
                self.right_at(tid, path, WRITE);
                self.write(tid, path);
            }),
            SYS_lsetxattr | SYS_lremovexattr => goes_on(cwd, args[0], false, &|path| {
                self.right_at(tid, path, WRITE);
                if ends_in_slash.get() {
                    self.write(tid, path);
                } else {
                    self.write_at(tid, path);
                }
            }),
            SYS_utime | SYS_utimes => to_end(cwd, args[0], &|path| self.sets_times(tid, path)),
            // These change the descriptor's own file, whose opening was seen. A directory has no such opening.
            SYS_fchmod | SYS_fchown | SYS_fsetxattr | SYS_fremovexattr => self.stamps_held(tid, args[0]),
            SYS_utimensat | SYS_futimesat if args[1] == 0 => self.stamps_held(tid, args[0]),
            SYS_utimensat if !follows(args[3]) => goes_on(args[0], args[1], false, &|path| {
                if ends_in_slash.get() {
                    self.sets_times(tid, path);
                } else {
                    self.write_at(tid, path);
                }
            }),
            SYS_utimensat | SYS_futimesat => to_end(args[0], args[1], &|path| self.sets_times(tid, path)),
            SYS_fchmodat => sets_rights(args[0], args[1], true),
            SYS_fchmodat2 => sets_rights(args[0], args[1], follows(args[3])),
            SYS_fchownat => sets_rights(args[0], args[1], follows(args[4])),
            SYS_connect if is_of_netlink(tid, args[1]) => self.gap(tid, "host", netlink::ITS_OWN_WAY.to_owned()),
            SYS_connect => self.peer(call, args[1], args[2]),
            SYS_sendto if is_of_netlink(tid, args[4]) => self.netlink(call, Some(args[4]), args[1], args[2]),
            SYS_sendto => self.peer(call, args[4], args[5]),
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
                let what = What::Address { peer, is_ours: Ok(false), is_low: false };
                state.asks.insert(tid, Asks { call: *call, by, what, closed: Vec::new() });
            }
            SYS_setsockopt if args[1] as i32 == SOL_NETLINK => self.gap(tid, "host", netlink::ITS_OWN_WAY.to_owned()),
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
            // Nearly every program that makes one asks for the interfaces.
            SYS_socket if args[0] == AF_NETLINK as u64 && args[2] == NETLINK_ROUTE as u64 => {
                self.state().spans.makes_netlink(tid);
                self.interfaces(tid);
            }
            SYS_socket if [AF_INET, AF_INET6].contains(&(args[0] as i32)) => {
                self.gap(tid, "network", "a raw socket, which gets what comes for others".to_owned());
            }
            SYS_socket => self.gap(tid, "network", format!("a socket of the family {}", args[0])),
            number if let Some((_, at)) = FROM_A_DESCRIPTOR.iter().find(|(reads, _)| *reads == number) => {
                self.reads_output(call, args[*at as usize] as i32);
            }
            // Which descriptors it reads from is in the memory of the program. Almost nobody makes this call.
            SYS_io_submit => [STDOUT_FILENO, STDERR_FILENO].into_iter().for_each(|fd| self.reads_output(call, fd)),
            SYS_uname => {
                self.host(tid, "uname");
                self.host(tid, "hostname");
            }
            SYS_sched_getaffinity => {
                self.process(tid, args[0] as i32);
                self.host(tid, "cpus");
            }
            SYS_sysinfo => self.host(tid, "memory"),
            SYS_seccomp if args[0] == SECCOMP_SET_MODE_STRICT as u64 => self.own_filter(call, None),
            SYS_seccomp if args[0] != SECCOMP_SET_MODE_FILTER as u64 => {} // what the kernel can do
            SYS_seccomp if args[1] & SECCOMP_FILTER_FLAG_NEW_LISTENER == 0 => self.own_filter(call, Some(args[2])),
            SYS_seccomp => {
                // What its own listener answers the kernel does not show to a tracer.
                let what = if self.traces() {
                    "the work answers some of its calls itself"
                } else {
                    "a second recorder is refused under this one"
                };
                self.gap(tid, "call", format!("seccomp: {what}"));
            }
            SYS_mount | SYS_umount2 | SYS_pivot_root | SYS_chroot | SYS_move_mount | SYS_fsmount | SYS_open_tree
            | SYS_mount_setattr | SYS_fspick => {
                let what = "the work changed where a path leads, and the recorder reads paths from outside".to_owned();
                self.changes(tid, "namespace", what);
            }
            SYS_flock => self.lock(call, args[1] as i32 & LOCK_NB != 0),
            SYS_fcntl if args[1] as i32 == F_SETLEASE => self.lock(call, true),
            SYS_fcntl if args[1] as i32 == F_NOTIFY => {
                if args[2] & opens::DIRECTORY != 0 {
                    self.opens.are_heard();
                    self.gap(tid, "call", "fcntl F_NOTIFY: the work hears of each read in a directory".to_owned());
                }
            }
            SYS_fanotify_mark if args[2] & opens::FANOTIFY != 0 => {
                self.opens.are_heard();
                self.gap(tid, "call", "fanotify_mark: the work hears of each open".to_owned());
            }
            SYS_fcntl => match mem::words::<1>(tid, args[2]) {
                Ok([lock]) if lock as u16 as i32 == F_UNLCK => {}
                Ok(_) => self.lock(call, ![F_SETLKW, F_OFD_SETLKW].contains(&(args[1] as i32))),
                Err(error) => self.unread(call, error),
            },
            // It gives the work the whole path of the directory that it is in.
            SYS_getcwd => match mem::cwd(tid) {
                Ok(path) => {
                    if let Some(path) = self.opened(tid, &path, b"") {
                        self.whole(tid, &path);
                        self.look(tid, &path);
                    }
                }
                Err(error) => self.unread(call, error),
            },
            SYS_ioctl if INTERFACES.contains(&args[1]) => self.interfaces(tid),
            // Of those about a wireless interface each odd one asks.
            SYS_ioctl if ONLY_ASKS.contains(&args[1]) || (0x8b01..0x8c00).step_by(2).any(|asks| asks == args[1]) => {
                self.gap(tid, "host", format!("a question about the network, ioctl {:#x}", args[1]));
            }
            SYS_ioctl => self.changes(tid, "host", format!("{SETS}: ioctl {:#x} of the network", args[1])),
            SYS_sethostname | SYS_setdomainname => self.changes(tid, "host", format!("{SETS}: its name")),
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
            | SYS_sched_setattr => self.numbered(tid, args[0] as i32),
            // The first argument says what the second is the number of: for getpriority 0 is a process, and for ioprio_get 1.
            SYS_getpriority | SYS_setpriority if args[0] == 0 => self.numbered(tid, args[1] as i32),
            SYS_ioprio_get if args[0] == 1 => self.numbered(tid, args[1] as i32),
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
            // Only one can trace a process. By notification the recorder lets it go before this call.
            SYS_ptrace if args[0] == PTRACE_TRACEME as u64 => {
                if self.traces() {
                    self.gap(tid, "process", "its parent was to trace it, and the recorder does".to_owned());
                }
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
                let what = What::Address { peer, is_ours, is_low };
                self.state().asks.insert(call.tid, Asks { call: *call, by, what, closed: Vec::new() });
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
    fn asked(&self, asks: &Asks, of: (&Option<Peer>, Result<bool, i32>, bool), gave: Option<i64>) {
        let (Asks { call, by, .. }, (peer, is_ours, is_low)) = (asks, of);
        let error = gave.map(|gave| i32::try_from(-gave).unwrap_or(EIO));
        let address = match peer {
            Some(Peer::Inet(address)) if c_long::from(call.nr) == SYS_bind => Some(*address),
            _ => None,
        };
        if let Some(address) = address
            && (error == Some(EADDRNOTAVAIL) || !net::is_everywhere(address.ip()))
        {
            self.rests_on(*by, is_ours, address);
        }
        let why = match error {
            Some(0) => return self.bound(call, *by, peer.clone()),
            // The kernel says this of the call itself, and it would say the same on any machine.
            Some(EBADF | ENOTSOCK | EFAULT | EAFNOSUPPORT | EOPNOTSUPP | EDESTADDRREQ) => return,
            Some(EINVAL) if !self.is_mapped(call) => return,
            Some(EADDRNOTAVAIL) if address.is_some_and(|address| lacks(is_ours, address)) => return,
            Some(EACCES) if is_low => return,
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

    /// Where to ask who has a socket in the network that this thread is in.
    fn tables(&self, call: &Call) -> net::Tables {
        let planted = self.settings.sockets.clone();
        let is_ours = planted.is_none() && mem::has_our_network(call.tid);
        let at = planted.unwrap_or_else(|| PathBuf::from(format!("/proc/{}/net", call.tid)));
        net::Tables { at, is_ours, diag: self.settings.diag }
    }

    /// The kernel's numbers of the sockets that have this address.
    fn holders(&self, call: &Call, peer: &Peer) -> Result<Vec<u64>, i32> {
        match peer {
            Peer::Unix(_) => Ok(Vec::new()),
            Peer::Abstract(name) => {
                Ok(net::abstracts(&self.tables(call).at, name)?.into_iter().map(|(inode, _)| inode).collect())
            }
            Peer::Inet(address) => self.sockets(call, *address, net::holders),
        }
    }

    /// The kernel's numbers of the sockets that `of` finds for this address, under the protocol of the call's own socket.
    fn sockets(
        &self,
        call: &Call,
        address: SocketAddr,
        of: fn(&net::Tables, i32, SocketAddr) -> Result<Vec<u64>, i32>,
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
                let says = || match mem::text_of("/proc/sys/net/ipv6/bindv6only") {
                    Ok(set) => set.starts_with('1'),
                    Err(error) => error != ENOENT, // then it is of nobody but itself
                };
                let of_six = inode.filter(|_| address.is_ipv6());
                let only_six = of_six.is_some_and(|inode| *state.only_six.entry(inode).or_insert_with(says));
                state.has_port((protocol, address.port()), OwnPort { ip: address.ip(), only_six, by: target });
            }
            Some(Peer::Unix(path)) => {
                let name = state.owned.place(&path, false).name;
                state.bound.insert(Peer::Unix(name), target);
            }
            Some(peer) => drop(state.bound.insert(peer, target)),
            None => {}
        }
    }

    /// A call with these flags gives a process or a thread a network of its own, or a name and limits of the machine.
    fn own_world(&self, tid: i32, call: &str, flags: u64) {
        for (kind, why) in [(CLONE_NEWNET, OWN_NETWORK), (CLONE_NEWNS, OWN_MOUNTS), (OTHER_ANSWERS, OWN_ANSWERS)] {
            if flags & kind as u64 != 0 {
                self.changes(tid, "host", format!("{call}: {why}"));
            }
        }
    }

    /// A process or a thread is made.
    fn fork(&self, tid: i32, flags: u64) {
        self.own_world(tid, "clone", flags); // also for a thread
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
        if flags & (CLONE_FS | CLONE_FILES) as u64 != 0 {
            self.shares.store(true, Relaxed);
        }
        self.state().spans.fork(tid);
    }

    /// A priority is asked for, or set, which works or not by the one before. A process starts with the one of its maker, so
    /// that of each process of the unit is the client's, a fact of the machine (`nice`). That of another process is never
    /// kept, also where it is one of the work's: another unit can have set it.
    fn priority(&self, tid: i32, who: i32) {
        if who == 0 || mem::group(who) == mem::group(tid) || self.state().spans.is_of_one_unit(tid, who) {
            self.host(tid, "nice");
        } else {
            self.gap(tid, "process", "it asks for the priority of another process".to_owned());
        }
    }

    /// The same, where a call names the process by its number: in a pid namespace of its own the thread means another one by it.
    fn numbered(&self, tid: i32, who: i32) {
        if who != 0 && !mem::has_our_pids(tid) {
            return self.gap(tid, "process", OTHER_PIDS.to_owned());
        }
        self.priority(tid, who);
    }

    /// Whether another process may be asked for: the work's own, and the client, which lives as long as the work does.
    fn process(&self, tid: i32, who: i32) {
        // 0 is the caller's own group, and a number below it a group by its first process. The C library asks for each new thread by its
        // own number, and where its process is ending just then, nobody has that any more.
        if who == 0 || who == tid {
            return;
        }
        if !mem::has_our_pids(tid) {
            return self.gap(tid, "process", OTHER_PIDS.to_owned());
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

    /// This many bytes go over a netlink socket, to this address if they name one. The C library and Go ask for all interfaces, or for
    /// all addresses, with a head of sixteen bytes and the family that is no family. That is what the recorder knows.
    fn netlink(&self, call: &Call, to: Option<u64>, at: u64, len: u64) {
        // The address is a family of two bytes, two that are nothing, the process, which is 0 for the kernel, and the groups.
        let of_address = mem::sockaddr(call.tid, to.unwrap_or(0), if to.is_some() { 12 } else { 0 });
        let (head, to) = match (mem::sockaddr(call.tid, at, len.min(20) as usize), of_address) {
            (Ok(head), Ok(to)) => (head, to),
            (Err(error), _) | (_, Err(error)) => return self.unread(call, error),
        };
        let Some((start, [family, ..])) = head.split_first_chunk::<16>() else {
            return self.gap(call.tid, "host", netlink::ITS_OWN_WAY.to_owned());
        };
        let word = |at: usize| u32::from_ne_bytes([start[at], start[at + 1], start[at + 2], start[at + 3]]);
        let (size, kind, flags) = (word(0), word(4) as u16, word(4) >> 16);
        let is_to_kernel = to.iter().skip(4).all(|byte| *byte == 0);
        let is_for_all = len <= 20 && *family == AF_UNSPEC as u8 && flags == (NLM_F_REQUEST | NLM_F_DUMP) as u32;
        if u64::from(size).next_multiple_of(4) < len {
            self.changes(call.tid, "host", format!("{SETS}: several netlink requests at once"));
        } else if is_to_kernel && is_for_all && [RTM_GETLINK, RTM_GETADDR].contains(&kind) {
            let socket = mem::socket_inode(call.tid, call.args[0] as i32);
            self.state().spans.knows_netlink(call.tid, socket);
            self.interfaces(call.tid);
        // Each kind of thing has four requests, one after the other: to make it, to take it away, to ask for it and to set it.
        } else if kind >= RTM_GETLINK && kind % 4 == RTM_GETLINK % 4 {
            self.gap(call.tid, "host", format!("a question about the network, netlink request {kind}"));
        } else {
            self.changes(call.tid, "host", format!("{SETS}: netlink request {kind}"));
        }
    }

    fn messages(&self, call: &Call, at: u64, many: u64, step: u64) {
        // gVisor does not say which socket is one. Then a message without an address can be for it, and is read as one.
        let is_netlink = match mem::socket_name(call.tid, call.args[0] as i32) {
            Ok(name) => name == b"NETLINK",
            Err(_) => self.state().spans.has_netlink() && matches!(mem::words::<1>(call.tid, at), Ok([0])),
        };
        if is_netlink {
            for which in 0..many {
                // A message says where its address is, and where its parts are and how many. A part says where it is and how long.
                let message = mem::words::<4>(call.tid, at + which * step);
                let part = message.and_then(|[_, _, parts, _]| mem::words::<2>(call.tid, parts));
                match (message, part) {
                    (Ok([to, _, _, 1]), Ok([part, len])) => {
                        self.netlink(call, Some(to).filter(|to| *to != 0), part, len)
                    }
                    (Ok(_), Ok(_)) => {
                        self.changes(call.tid, "host", format!("{SETS}: several netlink requests at once"));
                    }
                    (Err(error), _) | (_, Err(error)) => self.unread(call, error),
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
                    if parts != 0 {
                        let sent = mem::sent(call.tid, parts, len);
                        let files = self.mark.as_ref().map(|_| mem::files_sent(call.tid, sent.as_deref()));
                        let mut state = self.state();
                        files.into_iter().for_each(|files| state.spans.sends(files));
                        state.spans.sends_netlink(call.tid, sent.as_deref());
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
        let Ok(open) = mem::entries("/proc/self/fd") else {
            return self.blind("nobody could see which descriptors the work was born with".to_owned());
        };
        let mut open: Vec<i32> = open.iter().filter_map(|name| name.to_str()?.parse().ok()).collect();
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
            let path = answer::read_link(format!("/proc/self/fd/{fd}").as_bytes()).unwrap_or_default();
            let is_file = there.st_mode & S_IFMT == S_IFREG;
            // Whether standard error is a terminal is a fact of its own. What goes out over a pipe brings nothing in.
            let is_out = fd == 2 || (fd == 1 && unsafe { isatty(1) } != 1);
            if writes_only || path == b"/dev/null" {
                continue;
            }
            if is_out && !is_file {
                self.outputs.lock().unwrap().push(path); // a gap only for who reads there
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

    /// The call reads from standard output or standard error. That brings something in where it is still what the work was born with, and
    /// where that can be read.
    fn reads_output(&self, call: &Call, fd: i32) {
        match answer::read_link(format!("/proc/{}/fd/{fd}", call.tid).as_bytes()) {
            Ok(path) if self.outputs.lock().unwrap().contains(&path) => {
                let what =
                    format!("descriptor {fd} was open at the start, and it was read from: {}", answer::text(&path));
                self.gap(call.tid, "descriptor", what);
            }
            Ok(_) | Err(ENOENT) => {}
            Err(error) => self.unread(call, error),
        }
    }

    /// Whether the recorder traces every process of the work.
    fn traces(&self) -> bool {
        !crate::notify::works() || self.settings.way == Way::Trace
    }

    /// The work sets a filter of its own for its calls, the one at `at`, or with no address the mode in which it can only read, write and end.
    /// The kernel asks each filter and takes the strictest answer. To stop a call for a tracer is less strict than to ask the recorder, and
    /// where the recorder traces, it is that tracer. So the kernel makes such a call, which fails when nobody watches.
    fn own_filter(&self, call: &Call, at: Option<u64>) {
        const RETURNS: u64 = (BPF_RET | BPF_K) as u64;
        let what = match at.map(|at| mem::words::<2>(call.tid, at)) {
            None => "the kernel refuses that mode to who has a filter, and the recorder set one",
            Some(Err(error)) => return self.unread(call, error),
            Some(Ok([count, all])) => {
                // Each step has its kind in the first two bytes and its value in the last four. One can also give what it worked out.
                let stops = (0..count & 0xffff).map(|at| mem::words::<1>(call.tid, all + at * 8)).any(|step| {
                    step.is_ok_and(|[step]| match step & 0xffff {
                        RETURNS => (step >> 32) as u32 & SECCOMP_RET_ACTION_FULL == SECCOMP_RET_TRACE,
                        kind => kind & 7 == u64::from(BPF_RET),
                    })
                });
                if !stops {
                    return;
                }
                "a filter of the work's own can stop a call for a tracer, and under the recorder the call is made"
            }
        };
        self.gap(call.tid, "call", format!("seccomp: {what}"));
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
        let to_look_at = open_ones(&self.state().answers, items);
        let mut now = look_again(&to_look_at);
        let state = &mut *self.state();
        // The other units go on meanwhile. An answer about what one of them changes is closed before the kernel does it, with what was there
        // until then. Where it only gives other rights or another time, the answer has another stamp by now.
        for (place, was) in &to_look_at {
            let had = &state.answers[*place];
            if had.closed {
                now.remove(place);
            } else if let is = Open::of(had)
                && is != *was
            {
                now.insert(*place, is.look());
            }
        }
        let results = self.results(results);
        let (mut facts, mut moved) = (Vec::with_capacity(items.len()), Vec::new());
        let listed: HashSet<Vec<u8>> = items
            .iter()
            .filter_map(|item| match item {
                Item::Path(place, NAMES) => Some(state.answers[*place].path.clone()),
                _ => None,
            })
            .collect();
        let dirs: Vec<Vec<u8>> = items
            .iter()
            .filter_map(|item| match item {
                Item::Path(place, NAMES) => Some(state.name_of(*place, NAMES).to_vec()),
                _ => None,
            })
            .collect();
        let own_names = state.own_names(&dirs.iter().map(Vec::as_slice).collect(), target);
        let (mut asks_place, mut root_in) = (HashSet::new(), HashSet::new());
        for item in items {
            let (place, kind) = match item {
                Item::Host(what) => {
                    if !self.accepts("host", what) {
                        let now = answer::host(what);
                        let told = self.told_of(what);
                        let had = state.spans.targets[target].hosts.get(what).and_then(Option::as_ref);
                        if had.is_some_and(|(was, told_then)| *was != now || *told_then != told) {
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
                // The root has its own items, which name the programs.
                Item::Read(text) => {
                    let beside = self.told_by(text).into_iter().filter(|place| !place.is_empty());
                    let new = beside.filter(|place| asks_place.insert(place.clone()));
                    facts.extend(new.map(|place| (Ask::Place(place), Got::Unknown)));
                    continue;
                }
                Item::Handed(text) => {
                    let (name, told) = (name_in(text), self.told_by(text));
                    let beside = told.into_iter().filter(|place| !place.is_empty());
                    facts.extend(beside.map(|place| (Ask::Told(name.clone(), place), Got::Unknown)));
                    continue;
                }
                // Each once, however many programs know it.
                Item::Root(_) => {
                    if asks_place.insert(String::new()) {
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
            let name = state.name_of(place, kind).to_vec();
            let is_own = state.owned.doer(&name).is_some_and(|by| state.spans.is_own(by, target));
            let is_new = state.owned.made_at(&name).is_some_and(|made| made.new);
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
            let at = name;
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
                        state.owned.doer(&join(&at, name)).is_some_and(|by| state.spans.is_own(by, target))
                    };
                    let has_moved = !strayed.iter().all(is_own);
                    // Before it made or took one away, the span asked what was there. Where the list says something else of
                    // that name, another unit changed it in between, and the name stays in the question.
                    let is_known = |name: &&Vec<u8>| {
                        let was_there =
                            state.owned.was_there(&join(&at, name), had.listed, &|by| state.spans.is_own(by, target));
                        was_there.is_none_or(|was| was == names.iter().any(|(one, _)| one == *name))
                    };
                    let without: Vec<Vec<u8>> =
                        own_names.get(&at).into_iter().flatten().filter(is_known).cloned().collect();
                    let kept: Vec<_> = names.iter().filter(|(name, _)| !without.contains(name)).cloned().collect();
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
        let state = &mut *self.state();
        let results = self.results(results);
        let has_result = |dir: &&Vec<u8>| results.iter().any(|at| at != dir && below(at, dir));
        let listed: Vec<&Vec<u8>> = state.spans.targets[target].own_listed.iter().filter(has_result).collect();
        let dirs: Vec<Vec<u8>> = listed.iter().map(|dir| state.owned.place(dir, true).name).collect();
        let dir_names = dirs.iter().map(Vec::as_slice).collect();
        let own = state.owned.names(&dir_names, &|by| state.spans.is_own(by, target));
        let question = |(dir, name): (&&Vec<u8>, &Vec<u8>)| {
            let names = own.get(name).map_or(&[][..], Vec::as_slice).iter().map(|name| answer::text(name));
            (Ask::Others(self.named(dir), names.collect()), Got::Found(answer::list(&[])))
        };
        listed.iter().zip(&dirs).map(question).collect()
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
        let Some((uses, Some(held))) = state.spans.of_start(unit) else { return Vec::new() };
        let Some(target) = state.spans.span_of(unit) else { return Vec::new() };
        let files: Vec<&[u8]> = files.iter().map(|at| at.as_os_str().as_encoded_bytes()).collect();
        // The client answers for a file as it was made. Where a unit beside this one wrote there, nobody can say which one the
        // start got.
        let beside = self.changed_beside(&state, target);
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
            if is_early && !is_held && !beside.contains(&had.path) {
                early.insert(&had.path)
            } else {
                late.insert(&had.path)
            };
        }
        // Whoever names a path means all below it too.
        let is_whole = |path: &&&Vec<u8>| !late.iter().any(|at| below(at, path));
        early.iter().filter(is_whole).map(|path| self.named(path)).collect()
    }

    /// See [`crate::Watched::unchanged`].
    pub fn unchanged(&self, unit: &str, files: &[PathBuf]) -> Vec<String> {
        let state = self.state();
        let Some(target) = state.spans.span_of(unit).filter(|one| state.spans.crossed(*one).is_some()) else {
            return Vec::new();
        };
        // What was held at the look doesn't matter: a read of that still gets the same file, and nothing changed it.
        let Some((uses, _)) = state.spans.of_start(unit) else { return Vec::new() };
        // No order counts there, so nobody can say that a unit beside this one did it after the last use.
        let beside = self.changed_beside(&state, target);
        let is_one = |path: &[u8]| files.iter().any(|at| at.as_os_str().as_encoded_bytes() == path);
        let uses: Vec<(&Answers, bool)> =
            uses.into_iter().map(|(place, is_early)| (&state.answers[place], is_early)).collect();
        // The stamp that each of them had as the program started.
        let first = uses.iter().filter(|(had, is_early)| *is_early && is_one(&had.path));
        let first: BTreeMap<&[u8], Stamp> = first.filter_map(|(had, _)| Some((&had.path[..], had.stamp?.0))).collect();
        // Any answer that somebody closed, or that is of another file, says that not every use was of that one. Where the stamp does not
        // stand for the content, only the content says it.
        let is_same = |path: &[u8], stamp: Stamp| {
            let of_it = || uses.iter().map(|(had, _)| had).filter(|had| had.path == path);
            let mut held = of_it().filter_map(|had| had.held.as_ref()).peekable();
            of_it().all(|had| !had.closed && !had.moved && had.stamp.is_none_or(|(one, _)| one == stamp))
                && answer::stat(path, true).is_ok_and(|there| answer::stamp(&there) == stamp)
                && (held.peek().is_none() || {
                    let now = answer::digest_at(path);
                    now.is_ok() && held.all(|one| *one == now)
                })
        };
        let is_ours = |path: &[u8], stamp: Stamp| !beside.contains(path) && is_same(path, stamp);
        first.iter().filter(|(path, stamp)| is_ours(path, **stamp)).map(|(path, _)| self.named(path)).collect()
    }

    /// See [`crate::Watched::looked_at`].
    pub fn looked_at(&self, unit: &str, files: &[PathBuf]) -> bool {
        let state = self.state();
        let Some(target) = state.spans.span_of(unit) else { return true };
        let mut spans = state.spans.shared_with(target).0;
        spans.push(target);
        let is_one = is_one_of(files);
        let path_of = |place: usize| &state.answers[place].path[..];
        spans.iter().any(|one| state.spans.looks(*one, path_of).is_none_or(|mut all| all.any(&is_one)))
    }

    /// See [`crate::Watched::missed`].
    pub fn missed(&self, unit: &str, files: &[PathBuf], but: &[PathBuf]) -> Vec<String> {
        let state = self.state();
        let Some(target) = state.spans.span_of(unit).filter(|one| state.spans.crossed(*one).is_some()) else {
            return Vec::new();
        };
        let mut spans = state.spans.shared_with(target).0;
        spans.push(target);
        let files: Vec<&[u8]> = files.iter().map(|at| at.as_os_str().as_encoded_bytes()).collect();
        let is_shown = is_one_of(but);
        // What a unit beside this one put there or took away can have been there at a look that found nothing.
        let beside = self.changed_beside(&state, target);
        let (mut missed, mut found) = (BTreeSet::new(), beside.iter().collect::<BTreeSet<_>>());
        for (place, ..) in spans.iter().flat_map(|one| state.spans.users_of(*one)) {
            let had = &state.answers[place];
            if !files.iter().any(|at| below(&had.path, at)) {
                continue;
            }
            let answers = [&had.file, &had.link, &had.may];
            let was_none = answers.iter().any(|got| **got == Some(Got::Absent)) && !had.moved;
            // What somebody else has put there since then can be what the unit saw at a later look.
            let is_none = || had.closed || answer::stat(&had.path, false).is_err_and(|error| error == ENOENT);
            if was_none && !is_shown(&had.path) && is_none() {
                missed.insert(&had.path);
            } else {
                found.insert(&had.path);
            }
        }
        // Whoever names a path means all below it too.
        let is_whole = |path: &&&Vec<u8>| !found.iter().any(|at| below(at, path));
        missed.iter().filter(is_whole).map(|path| self.named(path)).collect()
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

    /// Each look of a unit at a place that somebody beside it changed: the path, the kind and the unit that did it. An empty name
    /// is what belongs to no unit.
    fn looks_beside(&self, state: &State, target: usize, more: &[usize]) -> Vec<(Vec<u8>, u8, String)> {
        let (spans, all) = (&state.spans, &state.owned.races);
        let beside = |at: Option<usize>| move |change: &races::Change| spans.who_changed(change, target, at);
        let is_over = |change: &races::Change, at: usize| spans.was_over(change, at);
        let since = |at: usize| spans.since(at);
        let hits = |look: &Looked, used_at: usize| {
            let (beside, at) = (beside(Some(used_at)), used_at.min(spans.began(target)));
            all.hits(look, &races::Who { beside: &beside, is_over: &is_over, at, since: &since })
        };
        let mut found = Vec::new();
        for with in spans.looks_of(target).chain(more.iter().map(|one| &spans.targets[*one])) {
            for ((place, kind), used_at) in &with.own_places {
                let look = Looked { place, kind: *kind, number: None };
                found.extend(hits(&look, *used_at).into_iter().map(|(_, unit)| (place.name.clone(), *kind, unit)));
            }
            for (item, used_at) in with.items.iter().zip(&with.used_at) {
                let Item::Path(at, kind) = item else { continue };
                let had = &state.answers[*at];
                let Some(place) = &had.leads[usize::from(*kind != LINK)] else { continue };
                let number = had.stamp.filter(|_| *kind == FILE).map(|(stamp, _)| number_of(stamp.dev, stamp.ino));
                let look = Looked { place, kind: *kind, number };
                found.extend(hits(&look, *used_at).into_iter().map(|(_, unit)| (had.path.clone(), *kind, unit)));
            }
        }
        found.extend(all.numbers(&beside(None)).into_iter().map(|(name, unit)| (name, FILE, unit)));
        found
    }

    /// The paths of [`World::looks_beside`]: what a unit saw there is not what it would have seen alone.
    fn changed_beside(&self, state: &State, target: usize) -> BTreeSet<Vec<u8>> {
        // What its program used before the unit began goes out with it.
        let more = state.spans.shared_with(target).0;
        let more: Vec<usize> = more.into_iter().filter(|one| *one != SHARED).collect();
        self.looks_beside(state, target, &more).into_iter().map(|(path, ..)| path).collect()
    }

    /// Notes with whom a unit raced: each unit that ran beside it and changed what it looked at, with the first such place. What
    /// changed there and belongs to no unit is a gap, since nothing can keep the two apart the next time.
    fn raced(&self, state: &State, target: usize, parts: &[&[u8]], seen: &mut Seen) {
        let mut found: BTreeMap<String, String> = BTreeMap::new();
        for (path, kind, unit) in self.looks_beside(state, target, &[]) {
            let named = self.named(&path);
            if !self.accepts_by_name(question(kind), &named) && !parts.iter().any(|part| below(&path, part)) {
                found.entry(unit).or_insert(named);
            }
        }
        for (unit, path) in found {
            if !unit.is_empty() {
                seen.raced.push(Raced { path, unit });
                continue;
            }
            let what = format!("{path}: what belongs to no unit changed it while this one ran");
            if self.accepts("moved", &what) {
                seen.accepted.insert(format!("moved: {what}"));
            } else {
                seen.gaps.push(format!("moved: {what}"));
            }
        }
    }

    /// What a unit used, or what belongs to no unit where none is named. `results` says what that unit was to make, and
    /// `parts` for which paths, with all below them, the client answers.
    pub fn seen_of(&self, unit: Option<&str>, results: &[PathBuf], parts: &[PathBuf]) -> Seen {
        let mut seen = Seen::default();
        let listens = Listens::new();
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
        let lost = self.doings.lost_of(|span| span == target || shared.contains(&span));
        lost.into_iter().for_each(|one| self.was_not_made(one));
        shared.iter().chain((target != SHARED).then_some(&target)).for_each(|whose| self.left(*whose));
        for (whose, name, items) in new {
            self.were_away(whose, &name);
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
        for lost in listens.heard() {
            let what = lost.says();
            if lost.is_own_lack() {
                state.spans.gap(SHARED, "recorder", b"", what.clone());
            }
            let at = if answer::is_made_up(&lost.path) || lost.is_own_lack() { Vec::new() } else { lost.path };
            *gaps.entry(Gap { kind: "look", at, what }).or_default() += 1;
        }
        let unheard = looks::unheard() - self.unheard;
        if unheard != 0 {
            seen.gaps
                .push(format!("recorder: {unheard} of its looks gave no answer, and nobody knows what rested on them"));
        }
        for whose in shared.iter().chain((target != SHARED).then_some(&target)) {
            let one = &state.spans.targets[*whose];
            // A fact of the machine that the client accepts is not asked again, so the record has to name it.
            let accepted = one.hosts.keys().filter(|what| self.accepts("host", what));
            seen.accepted.extend(accepted.map(|what| format!("host: {what}")));
            for (gap, times) in &one.gaps {
                *gaps.entry(gap.clone()).or_default() += times;
            }
        }
        if let Some(gap) = state.spans.outside().filter(|_| unit.is_none()) {
            *gaps.entry(gap).or_default() += 1;
        }
        if target != SHARED {
            self.raced(&state, target, &parts, &mut seen);
            let state = &mut *state;
            seen.changed_at = state.owned.changed_at(target, &|by| state.spans.is_own(by, target));
        }
        for (Gap { kind, at, what }, times) in gaps {
            let name = state.owned.place(&at, true).name;
            let is_result = results.iter().any(|result| below(&at, result))
                && state.owned.doer(&name).is_some_and(|by| state.spans.is_own(by, target));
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
    let me = format!("/{}/", std::process::id());
    let about_me = |real: Vec<u8>| {
        let at = real.windows(me.len()).position(|names| names == me.as_bytes())?;
        let what = &real[at + me.len()..];
        Some(answer::is_proc(&real[..at]) && ![&b"mountinfo"[..], b"mounts", b"cgroup"].contains(&what))
    };
    let real = || {
        let (dir, name) = split(path);
        if follows { mem::realpath(path) } else { mem::realpath(dir).map(|dir| join(&dir, name)) }
    };
    answer::is_on_made_up(path, found) && real().and_then(about_me).unwrap_or(false)
}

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

/// How a question of this kind is called.
fn question(kind: u8) -> &'static str {
    match kind {
        FILE => "file",
        LINK => "link",
        NAMES => "dir",
        _ => "may",
    }
}

/// Whether a path is one of these files. The directory of one can have another name too, by a link.
fn is_one_of(files: &[PathBuf]) -> impl Fn(&[u8]) -> bool {
    let files: Vec<_> = files
        .iter()
        .map(|file| split(file.as_os_str().as_encoded_bytes()))
        .map(|(dir, name)| (dir, name, mem::realpath(dir)))
        .collect();
    move |path| {
        let (at, last) = split(path);
        files
            .iter()
            .any(|(dir, name, real)| last == *name && (at == *dir || real.is_some() && mem::realpath(at) == *real))
    }
}

/// An answer that is open, as it is before somebody looks at its path again ([`look_again`]).
#[derive(PartialEq, Eq)]
struct Open {
    path: Vec<u8>,
    has_end: bool,
    stamp: Option<(Stamp, u32)>,
    link_at: Option<(Stamp, bool)>,
    may_move: bool,
    is_restamped: bool,
}

impl Open {
    fn of(had: &Answers) -> Self {
        Self {
            path: had.path.clone(),
            has_end: had.has_end(),
            stamp: had.stamp,
            link_at: had.link_at,
            may_move: had.may_move,
            is_restamped: had.is_restamped,
        }
    }

    /// What is at the end of the path, and what is at the path itself. Where nobody asked for the end of a link, the link stands for it.
    fn look(&self) -> (There, There) {
        let at = answer::stat(&self.path, false);
        // What is no link is at its own end.
        let leads_on = at.as_ref().is_ok_and(|there| there.st_mode & S_IFMT == S_IFLNK) && self.has_end;
        (if leads_on { answer::stat(&self.path, true) } else { at }, at)
    }
}

/// The answers of these that the work did not change itself, by their number.
fn open_ones(answers: &[Answers], items: &[Item]) -> BTreeMap<usize, Open> {
    let is_open = |had: &&Answers| !had.closed && had.right == 0;
    let of = |place: &usize| Some(&answers[*place]).filter(is_open).map(|had| (*place, Open::of(had)));
    let places = items.iter().filter_map(|item| match item {
        Item::Path(place, _) => Some(place),
        _ => None,
    });
    places.filter_map(of).collect()
}

/// Looks again at the path of each of these answers. A look waits for the disk or the kernel and not for this process, so many go
/// on side by side.
fn look_again(all: &BTreeMap<usize, Open>) -> HashMap<usize, (There, There)> {
    let all: Vec<_> = all.iter().collect();
    let look = |(place, one): &(&usize, &Open)| (**place, one.look());
    let threads = std::thread::available_parallelism().map_or(1, usize::from).min(all.len() / 256).min(8);
    if threads < 2 {
        return all.iter().map(look).collect();
    }
    std::thread::scope(|scope| {
        let parts = all.chunks(all.len().div_ceil(threads));
        let look_at_all = |part: &[(&usize, &Open)]| {
            let listens = Listens::new();
            (part.iter().map(look).collect::<Vec<_>>(), listens.heard())
        };
        let begin = |part| (part, std::thread::Builder::new().spawn_scoped(scope, move || look_at_all(part)));
        let parts: Vec<_> = parts.map(begin).collect();
        // Where the system gives no more threads, this one looks itself.
        let found = |(part, thread): (_, std::io::Result<std::thread::ScopedJoinHandle<_>>)| {
            let (found, lost) = thread.map_or_else(
                |_| look_at_all(part),
                |one| one.join().expect("a look that fails is an answer and no panic"),
            );
            lost.into_iter().for_each(looks::lose);
            found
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

/// Those that ask for something else of a socket or an interface, and change nothing. Each other one can.
const ONLY_ASKS: &[u64] = &[
    0x8904, 0x8905, 0x8906, 0x8907, 0x8917, 0x8919, 0x891b, 0x891d, 0x8921, 0x8927, 0x8929, 0x8935, 0x8938, 0x8942,
    0x8954, 0x8970,
];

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

/// Whether what a thread sets for a signal, which it has at this place, never ends one of its calls: no handler, or one after which the
/// kernel makes the call again ([`crate::guard`]).
fn ends_no_call(tid: i32, at: u64) -> Result<bool, i32> {
    let [handler, flags] = mem::words::<2>(tid, at)?;
    Ok(handler <= SIG_IGN as u64 || flags & SA_RESTART as u64 != 0)
}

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
    let first = mem::text_of(answer::path(FIRST_FREE_PORT)).ok().and_then(|text| text.trim().parse::<u32>().ok());
    first.is_none_or(|first| u32::from(port) >= first) || mem::may_take_any_port(tid)
}

/// Whether an address that the work gives is one of netlink.
fn is_of_netlink(tid: i32, at: u64) -> bool {
    at != 0 && mem::sockaddr(tid, at, 2).is_ok_and(|family| family == (AF_NETLINK as u16).to_ne_bytes())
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

const TURNS: [c_long; 2] = [SYS_chdir, SYS_fchdir];

/// Whether a call asks for what is at its path, and changes nothing.
fn only_asks(call: &Call) -> bool {
    let flags = match call.nr.into() {
        SYS_open => call.args[1],
        SYS_openat => call.args[2],
        SYS_stat
        | SYS_lstat
        | SYS_newfstatat
        | SYS_statx
        | SYS_statfs
        | SYS_access
        | SYS_faccessat
        | SYS_faccessat2
        | SYS_readlink
        | SYS_readlinkat
        | SYS_getxattr
        | SYS_lgetxattr
        | SYS_listxattr
        | SYS_llistxattr
        | SYS_inotify_add_watch
        | SYS_getcwd => return true,
        _ => return false,
    };
    flags as i32 & (O_ACCMODE | O_CREAT | O_TRUNC) == O_RDONLY
}

/// For the tests of who waits for the answer to a call.
#[cfg(test)]
impl World {
    pub fn asks_for(&self, tid: i32, at: SocketAddr) -> Asks {
        let call = Call { tid, nr: SYS_bind as i32, arch: 0, args: [0; 6] };
        Asks {
            call,
            by: SHARED,
            what: What::Address { peer: Some(Peer::Inet(at)), is_ours: Ok(true), is_low: false },
            closed: Vec::new(),
        }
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
    use std::io::{BufRead as _, Write as _};
    use std::os::fd::AsRawFd;

    /// What the kernel says of who writes to a file.
    #[derive(Clone, Copy, Debug, PartialEq)]
    enum Says {
        /// Who does.
        All,
        /// Nothing, as of a file of another user.
        Nothing,
        /// That it can't tell, as on a file system that has no leases.
        CannotTell,
        /// That nobody does, also where somebody has it mapped. An old file stands for its time all the same.
        NobodyOnLayers,
        /// The same, and the time says nothing either.
        Nobody,
    }

    impl Says {
        /// Has it say so in this thread from now on.
        fn set(self) {
            NOBODY_TELLS.set(match self {
                Self::Nothing => Some(EACCES),
                Self::CannotTell => Some(EINVAL),
                _ => None,
            });
            MISSES_MAPS.set(matches!(self, Self::NobodyOnLayers | Self::Nobody));
            PLANTED.set(match self {
                Self::All | Self::Nothing | Self::CannotTell => None,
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
                known.is_none_or(|sum| answer::hash(path).is_ok_and(|(now, _)| now == sum)),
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

    /// At the end of each unit the recorder asks again for all of these, also for those that belong to no unit.
    #[test]
    fn only_what_the_work_took_away_is_asked_for_again_at_the_end_of_a_unit() {
        let world = World::new(Settings::default(), &[], String::new());
        let dir = std::env::temp_dir().join(format!("observer-away-{}", std::process::id()));
        std::fs::create_dir(&dir).unwrap();
        let me = std::process::id().cast_signed();
        let path = |name: &str| dir.join(name).into_os_string().into_encoded_bytes();
        let by = world.state().doer(me).unwrap();
        world.state().owned.make(dir.as_os_str().as_encoded_bytes(), by, true, false);
        for name in ["one", "two", "three"] {
            std::fs::write(dir.join(name), "").unwrap();
            world.state().owned.make(&path(name), by, true, false);
            world.look(me, &path(name));
        }
        let away = |world: &World| world.state().spans.targets[by.span].away.clone();
        assert_eq!(world.state().spans.targets[by.span].own_places.len(), 3);
        assert_eq!(away(&world), BTreeSet::new());
        let was = answer::stamp(&answer::stat(&path("two"), false).unwrap());
        world.state().owned.takes(&path("two"), by, was);
        std::fs::remove_file(dir.join("two")).unwrap();
        world.look(me, &path("two"));
        assert_eq!(away(&world), BTreeSet::from([path("two")]));
        std::fs::remove_dir_all(&dir).unwrap();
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
            let is_right = had.file.as_ref().is_some_and(|got| *got == Got::Found(answer::digest_at(path).unwrap()));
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
    /// that takes longer than the write, the work gets all of it: then the last line counts none. A look that leaves the reading for
    /// later is over in the middle of the write, so it is enough that the write goes on when the look begins.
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
        let (mut goes_on, mut in_the_middle, mut wrong) = (0, 0, 0);
        // The kernel tells it, says that the file is somebody else's, or that this file system can't tell.
        for (letter, error) in (b'b'..=b'g').zip([None, Some(EACCES), Some(EINVAL)].into_iter().cycle()) {
            NOBODY_TELLS.set(error);
            std::thread::sleep(std::time::Duration::from_millis(30));
            let before = answer::stamp(&answer::stat(path, true).unwrap());
            let all = vec![letter; SIZE];
            let (reader, writer) =
                (std::fs::File::open(&at).unwrap(), std::fs::File::options().write(true).open(&at).unwrap());
            let (first, read) = std::thread::scope(|scope| {
                scope.spawn(move || writer.write_all_at(&all, 0).unwrap());
                while answer::stamp(&answer::stat(path, true).unwrap()) == before {
                    std::hint::spin_loop();
                }
                // By now the time says that nothing changes any more. A fast machine writes all of it in 25 ms.
                while !mem::tells(path, answer::stamp(&answer::stat(path, true).unwrap()).ctime) {
                    std::hint::spin_loop();
                }
                let first = last(&reader);
                world.look(me, path);
                (first, last(&reader))
            });
            goes_on += usize::from(first != letter);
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
        assert_ne!(goes_on, 0, "each write was over before the look began, so this shows nothing");
        assert_eq!(wrong, 0, "of {in_the_middle}: the record says that the work read what came only after that");
    }

    /// Plays this scene until it shows something. The kernel writes a mapped page out to the disk whenever it likes, and while much
    /// is written there it does so in nearly each scene: ten in a row showed nothing once beside 23 other programs.
    fn until_shown<T>(scene: impl FnMut() -> Option<T>) -> T {
        let until = std::time::Instant::now() + std::time::Duration::from_secs(20);
        let shown = std::iter::repeat_with(scene).take_while(|_| std::time::Instant::now() < until).flatten().next();
        shown.expect("the write moved the time in each scene, so this shows nothing")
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
        let recorded = |letters: &[u8], says: Says| until_shown(|| once(letters, says));
        for says in [Says::All, Says::Nothing, Says::CannotTell, Says::NobodyOnLayers, Says::Nobody] {
            let changed = recorded(b"bc", says);
            let unchanged = recorded(b"b", says);
            let sum = answer::digest_at(path).unwrap();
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
            assert_eq!(got, Got::Found(answer::hash(path).unwrap().0));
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
        for says in [Says::Nothing, Says::CannotTell, Says::NobodyOnLayers, Says::Nobody] {
            says.set();
            for (next, is_same) in [(b'b', true), (b'c', false)] {
                until_shown(|| is_shown(next, is_same).then_some(()));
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
        let sum = answer::digest_at(path).unwrap();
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
        // Whether the reader went on in the tick in which the file was written.
        let goes_on = |of: &str, time: usize, writer: Option<i32>, reader: i32| {
            let file = at.join(format!("{of}-{time}"));
            let path = file.as_os_str().as_encoded_bytes();
            if let Some(writer) = writer {
                world.open(writer, path, O_CREAT | O_WRONLY | O_TRUNC);
            }
            std::fs::write(&file, of).unwrap();
            world.open(reader, path, O_RDONLY);
            !mem::tick_is_over(answer::stamp(&answer::stat(path, true).unwrap()).ctime)
        };
        // One who waits never goes on in it. One who does not is late by himself on a machine with much to do, so he has 20 s to
        // do it ten times.
        let went_on = |of: &str, reader: i32| {
            let until = std::time::Instant::now() + std::time::Duration::from_secs(20);
            let tries = (0..).take_while(|_| std::time::Instant::now() < until);
            tries.filter(|time| goes_on(of, *time, Some(compiler), reader)).take(10).count()
        };
        let alone = went_on("alone", compiler);
        let other = went_on("other", assembler);
        let stranger = (0..40).filter(|time| goes_on("stranger", *time, None, assembler)).count();
        drop(worker.stdin.take());
        worker.wait().unwrap();
        std::fs::remove_dir_all(&at).unwrap();
        assert!(targets[0] == targets[1] && targets[0] != SHARED, "both are in the unit: {targets:?}");
        assert_eq!((alone, other), (10, 10), "who wrote it goes on at once: one process, and two of the unit");
        assert_eq!(stranger, 0, "what a stranger wrote is waited for");
    }

    /// `open` with `O_CREAT` is asked for a file that is there most often, such as a database or a file to lock.
    #[test]
    fn a_look_waits_for_no_call_that_finds_what_it_would_make() {
        let world = World::new(Settings::default(), &[], String::new());
        let at = std::env::temp_dir().join(format!("observer-makes-{}", std::process::id()));
        std::fs::create_dir(&at).unwrap();
        std::fs::write(at.join("there"), "it").unwrap();
        // Of threads that are there. Nobody asks here whether they are in these calls.
        let (one, two) = (std::process::id().cast_signed(), 1);
        let waits = |name: &str, flags: i32, later: c_long| {
            let path = at.join(name).into_os_string().into_encoded_bytes();
            world.order.comes(&Call { tid: one, nr: SYS_openat as i32, arch: 0, args: [0, 0, flags as u64, 0, 0, 0] });
            world.open(one, &path, flags);
            order::is_read();
            world.order.comes(&Call { tid: two, nr: later as i32, arch: 0, args: [0; 6] });
            let waits = order::earlier().is_some();
            order::is_read();
            waits
        };
        let makes = O_CREAT | O_RDWR;
        let of_what_is_there = [(makes, SYS_stat), (makes | O_EXCL, SYS_stat), (makes, SYS_unlink)];
        let of_what_is_there = of_what_is_there.map(|(flags, later)| waits("there", flags, later));
        let of_a_new_one = waits("not there", makes, SYS_stat);
        std::fs::remove_dir_all(&at).unwrap();
        assert_eq!(of_what_is_there, [false, false, true], "two that look, and one that takes it away");
        assert!(of_a_new_one, "that one makes the file");
    }

    /// One call of a unit ends after the recorder read where a path of a later one begins. That can have been the name from before.
    #[test]
    fn a_path_is_read_anew_where_an_earlier_call_that_meets_it_ended_since() {
        let world = World::new(Settings::default(), &[], String::new());
        let at = std::env::temp_dir().join(format!("observer-since-{}", std::process::id()));
        std::fs::create_dir(&at).unwrap();
        let bytes = |name: &str| at.join(name).into_os_string().into_encoded_bytes();
        // Of threads that are there. Nobody asks here whether they are in these calls.
        let (one, two) = (std::process::id().cast_signed(), 1);
        let of = |tid, nr: c_long, args| Call { tid, nr: nr as i32, arch: 0, args };
        let reads = |later: &str| {
            world.order.comes(&of(one, SYS_openat, [0, 0, O_CREAT as u64, 0, 0, 0]));
            world.open(one, &bytes("made"), O_CREAT | O_WRONLY);
            order::is_read();
            world.order.comes(&of(two, SYS_stat, [0; 6]));
            order::begins();
            std::thread::scope(|threads| {
                threads.spawn(|| world.order.comes(&of(one, SYS_getpid, [0; 6]))).join().unwrap()
            });
            let first = world.waits_for_earlier(one, &bytes(later));
            order::begins();
            let then = world.waits_for_earlier(one, &bytes(later));
            order::is_read();
            [first, then]
        };
        let (meets, does_not) = (reads("made"), reads("other"));
        std::fs::remove_dir_all(&at).unwrap();
        assert_eq!([meets, does_not], [[true, false], [false, false]], "at the name that it made, and at another one");
    }

    /// One call of a unit is on its way, and the recorder has read no more of it than its path. A later one goes on at once where the two do not
    /// meet, and waits where they do.
    #[test]
    fn a_call_passes_by_an_earlier_one_that_is_not_read_yet_where_the_two_do_not_meet() {
        let at = std::env::temp_dir().join(format!("observer-passes-{}", std::process::id()));
        std::fs::create_dir_all(at.join("dir")).unwrap();
        std::os::unix::fs::symlink("dir", at.join("link")).unwrap();
        let bytes = |name: &str| at.join(name).into_os_string().into_encoded_bytes();
        let pipe = std::ffi::CString::new(bytes("pipe")).unwrap();
        assert_eq!(unsafe { mkfifo(pipe.as_ptr(), 0o600) }, 0);
        let goes_on = |earlier: &str, earlier_makes: bool, later: &str, later_makes: bool| {
            let world = World::new(Settings::default(), &[], String::new());
            let flags = |makes: bool| if makes { O_WRONLY | O_CREAT } else { O_WRONLY } as u64;
            let (say, said) = std::sync::mpsc::channel();
            let went_on = AtomicBool::new(false);
            std::thread::scope(|threads| {
                // The kernel leaves it in this call until somebody opens the other end. What it is about is said below.
                let args = [AT_FDCWD as u64, pipe.as_ptr() as u64, flags(earlier_makes), 0o600, 0, 0];
                threads.spawn(move || {
                    say.send(crate::guard::gettid()).unwrap();
                    let fd = unsafe { syscall(SYS_openat, args[0], args[1], args[2], args[3], args[4], args[5]) };
                    unsafe { close(fd as c_int) };
                });
                let one = Call { tid: said.recv().unwrap(), nr: SYS_openat as i32, arch: ARCH_X86_64, args };
                while !std::fs::read_to_string(format!("/proc/{}/syscall", one.tid)).unwrap().starts_with("257 ") {
                    std::thread::yield_now();
                }
                world.order.comes(&one);
                let target = world.state().spans.target(one.tid);
                order::is_of(one.tid, target);
                order::goes_by(&bytes(earlier));
                let later = threads.spawn(|| {
                    let tid = crate::guard::gettid();
                    let args = [0, 0, flags(later_makes), 0, 0, 0];
                    world.order.comes(&Call { tid, nr: SYS_openat as i32, arch: ARCH_X86_64, args });
                    world.waits_for_earlier(tid, &bytes(later));
                    went_on.store(true, SeqCst);
                    order::is_read();
                });
                let began = std::time::Instant::now();
                while !went_on.load(SeqCst) && began.elapsed() < std::time::Duration::from_millis(400) {
                    std::thread::sleep(std::time::Duration::from_millis(1));
                }
                let passed = went_on.load(SeqCst);
                order::is_read();
                drop(std::fs::File::open(at.join("pipe")).unwrap());
                later.join().unwrap();
                passed
            })
        };
        let mut wrong = Vec::new();
        for (earlier, makes, later, later_makes, passes) in [
            ("dir/x", true, "dir/y", false, true),
            ("dir/x", true, "dir/y", true, true),
            ("dir/x", false, "dir/y", true, true),
            ("dir/x", true, "dir/x", false, false),
            ("dir/x", false, "dir/x", true, false),
            ("dir/x", true, "link/x", false, false),
            ("link/x", true, "dir/x/below", false, false),
            ("dir/x", true, "dir", false, false),
        ] {
            if goes_on(earlier, makes, later, later_makes) != passes {
                wrong.push(format!(
                    "{later} (makes: {later_makes}) after {earlier} (makes: {makes}): passes is not {passes}"
                ));
            }
        }
        std::fs::remove_dir_all(&at).unwrap();
        assert!(wrong.is_empty(), "{wrong:#?}");
    }

    /// What happens at one call of a work: a process above the one that makes it, the call's number, and a path that it names.
    type Happens = (i32, &'static [c_long], &'static str, Box<dyn FnOnce() + Send>);
    /// Right after the recorder has made its looks for the call, and before that call counts as read.
    static BEFORE: Mutex<Vec<Happens>> = Mutex::new(Vec::new());
    /// Once it counts as read, and before the kernel makes it.
    static BEFORE_IT_GOES: Mutex<Vec<Happens>> = Mutex::new(Vec::new());
    /// Once the kernel has made it, and before the recorder looks what came of it. Only for a call that makes something, by its name.
    static BEHIND_IT: Mutex<Vec<Happens>> = Mutex::new(Vec::new());

    fn happens(all: &Mutex<Vec<Happens>>, call: &Call, texts: &[(u64, Vec<u8>)]) {
        let mut all = all.lock().unwrap();
        let is_it = |(of, numbers, path, _): &Happens| {
            numbers.contains(&call.nr.into())
                && texts.iter().any(|(_, text)| text == path.as_bytes())
                && mem::parents(call.tid).iter().any(|(above, _)| above == of)
        };
        if let Some(at) = all.iter().position(is_it) {
            let (.., does) = all.remove(at);
            drop(all);
            does();
        }
    }

    pub fn comes_before_it_counts(call: &Call, texts: &[(u64, Vec<u8>)]) {
        happens(&BEFORE, call, texts);
    }

    pub fn comes_before_it_goes(call: &Call, texts: &[(u64, Vec<u8>)]) {
        happens(&BEFORE_IT_GOES, call, texts);
    }

    pub fn comes_behind_it(asks: &Asks) {
        if let What::Makes { path, .. } = &asks.what {
            happens(&BEHIND_IT, &asks.call, &[(0, split(path).1.to_vec())]);
        }
    }

    /// Two processes of one unit with a call each, and both calls come to one name.
    struct Meeting {
        /// What the first one runs, its call, and the path that the call names.
        first: (&'static str, &'static [c_long], &'static str),
        second: (&'static str, &'static [c_long], &'static str),
        /// What the two say where the calls are made in this order.
        says: &'static str,
    }

    const OPENS: &[c_long] = &[SYS_open, SYS_openat];
    const ASKS: &[c_long] = &[SYS_open, SYS_openat, SYS_stat, SYS_newfstatat, SYS_statx, SYS_faccessat2];
    /// Without those by which the other one makes the file.
    const LOOKS: &[c_long] = &[SYS_stat, SYS_newfstatat, SYS_statx, SYS_access, SYS_faccessat, SYS_faccessat2];
    const MOVES: &[c_long] = &[SYS_rename, SYS_renameat, SYS_renameat2];
    const TAKES: &[c_long] = &[SYS_unlink, SYS_unlinkat];
    const MAKES: &[c_long] = &[SYS_mkdir, SYS_mkdirat];
    const LINKS: &[c_long] = &[SYS_symlink, SYS_symlinkat];

    const MEETINGS: [Meeting; 10] = [
        Meeting { first: ("cat l/f", OPENS, "l/f"), second: ("mv -T new l", MOVES, "new"), says: "1" },
        Meeting { first: ("cat f", OPENS, "f"), second: ("mv g f", MOVES, "g"), says: "a" },
        Meeting { first: ("cat f", OPENS, "f"), second: ("unlink f", TAKES, "f"), says: "a" },
        Meeting { first: ("unlink f", TAKES, "f"), second: ("cat f", ASKS, "f"), says: "" },
        Meeting { first: ("unlink l", TAKES, "l"), second: ("cat l/f", ASKS, "l/f"), says: "" },
        Meeting { first: ("unlink one/f", TAKES, "one/f"), second: ("ls one", ASKS, "one"), says: "" },
        Meeting { first: ("mkdir d", MAKES, "d"), second: ("test -d d && echo it is", ASKS, "d"), says: "it is" },
        Meeting { first: ("touch n", OPENS, "n"), second: ("test -e n && echo it is", LOOKS, "n"), says: "it is" },
        Meeting { first: ("mv -T new l", MOVES, "new"), second: ("cat l/f", ASKS, "l/f"), says: "2" },
        Meeting { first: ("ln -s two k", LINKS, "two"), second: ("cat k/f", ASKS, "k/f"), says: "2" },
    ];

    /// Lets the second process of a meeting begin, and asks how far it is.
    struct Second {
        world: Arc<World>,
        root: PathBuf,
        call: (&'static [c_long], &'static str),
        starts: std::fs::File,
    }

    fn within(millis: u64, is_so: &dyn Fn() -> bool) -> bool {
        let began = std::time::Instant::now();
        // What was so once counts. A call that was seen here can have made way for the next one a moment later.
        while !is_so() {
            if began.elapsed() >= std::time::Duration::from_millis(millis) {
                return false;
            }
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
        true
    }

    impl Second {
        fn begins(&mut self) {
            self.starts.write_all(b"\n").unwrap();
        }

        /// It has made all its calls.
        fn went(&self) -> bool {
            self.root.join("went").exists()
        }

        fn is_heard(&self) -> bool {
            self.world.order.reads_one(self.call.0, self.call.1).is_some() || self.went()
        }

        /// The recorder has looked for it and does not keep it back.
        fn goes_on(&self) -> bool {
            self.world.order.reads_one(self.call.0, self.call.1) == Some(true) || self.went()
        }
    }

    /// Runs the two processes of a meeting as one unit, and gives what is wrong with what they got, with the gaps of the record. `at` is told
    /// of the work before the first call comes.
    fn meets(meeting: &Meeting, name: &str, at: impl FnOnce(i32, Second)) -> (Option<String>, Vec<String>) {
        let Meeting { first: (first, ..), second: (second, second_nrs, second_path), says } = *meeting;
        let root = std::env::temp_dir().join(format!("observer-heard-{}-{name}", std::process::id()));
        for (name, what) in [("one/f", "1"), ("two/f", "2"), ("f", "a"), ("g", "b")] {
            std::fs::create_dir_all(root.join(name).parent().unwrap()).unwrap();
            std::fs::write(root.join(name), what).unwrap();
        }
        let root = root.canonicalize().unwrap();
        for (name, to) in [("l", "one"), ("new", "two")] {
            std::os::unix::fs::symlink(to, root.join(name)).unwrap();
        }
        let of = |name: &str| {
            let path = root.join(name).into_os_string().into_encoded_bytes();
            answer::file(&path, &answer::stat(&path, true))
        };
        let contents = [("1", of("one/f")), ("2", of("two/f")), ("a", of("f")), ("b", of("g"))];
        let variables = vec!["PATH".to_owned()];
        let settings = Settings { root: root.clone(), way: Way::Notify, variables, ..Settings::default() };
        let line = format!(
            "read x; exec 3<&0; {{ read x; {second}; : > went; }} <&3 >> said 2> /dev/null & {first} >> said; : > made; wait"
        );
        let env = [("PATH".to_owned(), "/usr/bin:/bin".into())];
        let mut watched =
            crate::start(&["/bin/sh", "-c", &line].map(Into::into), &root, &env, &settings, true).unwrap();
        let (starts, _from) = watched.pipes().unwrap();
        let (world, mut goes_on) = (watched.world.clone(), starts.try_clone().unwrap());
        at(watched.pid(), Second { world, root: root.clone(), call: (second_nrs, second_path), starts });
        // Only now: on a busy machine the first call else comes before somebody waits for it.
        goes_on.write_all(b"\n").unwrap();
        watched.wait().unwrap();
        let said = std::fs::read_to_string(root.join("said")).unwrap().replace('\n', "");
        let seen = watched.whole(&[]);
        let facts = || seen.asked.iter().chain(seen.shared.iter().flat_map(|(_, facts)| facts));
        let has = |content: &Got| facts().any(|(ask, got)| matches!(ask, Ask::File(_)) && got == content);
        let not_named = contents.iter().any(|(text, content)| said.contains(text) && !has(content));
        std::fs::remove_dir_all(&root).unwrap();
        let named = if not_named { ", and its record does not name what it read" } else { "" };
        let wrong = (said != says || not_named).then(|| format!("it got {said:?} and not {says:?}{named}"));
        (wrong, seen.gaps)
    }

    /// Somebody else makes what a unit is to make, after the look of the recorder and before the kernel makes the call. What the unit gets
    /// then is not what it would have made, unless that is an empty file.
    #[test]
    fn what_somebody_else_made_right_before_the_unit_is_a_gap() {
        let text = |to: &std::path::Path| std::fs::write(to, "B").unwrap();
        let empty = |to: &std::path::Path| std::fs::write(to, "").unwrap();
        let dir = |to: &std::path::Path| std::fs::create_dir(to).unwrap();
        let link = |to: &std::path::Path| std::os::unix::fs::symlink("two", to).unwrap();
        // Once the kernel has opened it, an empty one is at the path and the thread has the other one.
        let swaps = |to: &std::path::Path| {
            std::fs::rename(to, to.with_extension("held")).unwrap();
            std::fs::write(to, "").unwrap();
        };
        type Makes = fn(&std::path::Path);
        /// The line, its calls, the path in them, who comes before, who comes behind the call, what the line says, and whether that is a gap.
        type Line = (&'static str, &'static [c_long], &'static str, Option<Makes>, Option<Makes>, &'static str, bool);
        let all: [Line; 11] = [
            ("echo w >> n; cat n", OPENS, "n", None, None, "w", false),
            ("echo w >> n; cat n", OPENS, "n", Some(text), None, "Bw", true),
            ("echo w >> n; cat n", OPENS, "n", Some(empty), None, "w", false),
            ("{ cat <&3; } 3<> n", OPENS, "n", Some(text), Some(swaps), "B", true),
            ("echo w > n; cat n", OPENS, "n", Some(text), None, "w", false),
            ("mkdir n && echo w", MAKES, "n", None, None, "w", false),
            ("mkdir n || echo B", MAKES, "n", Some(dir), None, "B", true),
            ("ln -s two n && echo w", LINKS, "two", None, None, "w", false),
            ("ln -s two n || echo B", LINKS, "two", Some(link), None, "B", true),
            ("set -C; true > n || echo B", OPENS, "n", Some(text), None, "B", true),
            ("echo w >> n; cat n", OPENS, "n", None, Some(swaps), "", true),
        ];
        let ways = if crate::notify::works() { vec![Way::Notify, Way::Trace] } else { vec![Way::Trace] };
        let mut wrong = Vec::new();
        for (at, way) in ways.iter().enumerate() {
            for (n, (line, nrs, path, comes, behind, says, is_named)) in all.iter().enumerate() {
                let root = std::env::temp_dir().join(format!("observer-before-{}-{at}-{n}", std::process::id()));
                std::fs::create_dir_all(&root).unwrap();
                let root = root.canonicalize().unwrap();
                let settings = Settings { root: root.clone(), way: *way, ..Settings::default() };
                let line = format!("read x; ({line}) > said 2> /dev/null");
                let env = [("PATH".to_owned(), "/usr/bin:/bin".into())];
                let mut watched =
                    crate::start(&["/bin/sh", "-c", &line].map(Into::into), &root, &env, &settings, true).unwrap();
                let (mut goes_on, _from) = watched.pipes().unwrap();
                let came = Arc::new(AtomicBool::new(comes.is_none()));
                if let Some(makes) = *comes {
                    let (to, came) = (root.join("n"), came.clone());
                    let does = move || {
                        makes(&to);
                        came.store(true, SeqCst);
                    };
                    BEFORE_IT_GOES.lock().unwrap().push((watched.pid(), *nrs, *path, Box::new(does)));
                }
                let went = Arc::new(AtomicBool::new(behind.is_none()));
                if let Some(makes) = *behind {
                    let (to, went) = (root.join("n"), went.clone());
                    let does = move || {
                        makes(&to);
                        went.store(true, SeqCst);
                    };
                    BEHIND_IT.lock().unwrap().push((watched.pid(), *nrs, "n", Box::new(does)));
                }
                goes_on.write_all(b"\n").unwrap();
                watched.wait().unwrap();
                let said = std::fs::read_to_string(root.join("said")).unwrap().replace('\n', "");
                let gaps = watched.whole(&[]).gaps;
                std::fs::remove_dir_all(&root).unwrap();
                assert!(came.load(SeqCst), "{line}: nobody came before the call, so this shows nothing");
                assert!(went.load(SeqCst), "{line}: nobody came behind the call, so this shows nothing");
                let has = gaps.iter().any(|gap| gap.starts_with("moved: "));
                if (said.as_str(), has) != (*says, *is_named) {
                    wrong.push(format!("way {at}, {line}: it got {said:?}, and the gaps are {gaps:?}"));
                }
            }
        }
        assert!(wrong.is_empty(), "{}", wrong.join("\n"));
    }

    /// Two processes of one unit make a call each, and both come to one name. The recorder hears the second call while it is at the first one,
    /// after its last look for that. So if the second one does not wait, the kernel makes it first, and what the recorder found for
    /// the first one is not what that one gets. Both ways round: the first one changes the name, or the second one does. What the
    /// unit got has to be what it gets where the calls are made as they were heard, and the record has to name each file
    /// whose content it got.
    #[test]
    fn two_calls_of_a_unit_that_meet_at_a_name_are_made_as_they_were_heard() {
        // The other way to listen reads a call to the end before it hears the next one.
        if !crate::notify::works() {
            return;
        }
        let _alone = looks::tests::alone();
        let mut all = Vec::new();
        // While a call that names two paths is read, every other one waits that comes to a path, so the second one is not even heard.
        for (n, meeting) in
            MEETINGS.iter().enumerate().filter(|(_, meeting)| ![MOVES, LINKS].contains(&meeting.first.1))
        {
            let (_, nrs, path) = meeting.first;
            let is_heard = Arc::new(AtomicBool::new(false));
            let heard = is_heard.clone();
            let (wrong, gaps) = meets(meeting, &n.to_string(), |pid, mut second| {
                let meanwhile = move || {
                    let _aside = crate::notify::stands_aside();
                    second.begins();
                    heard.store(within(4000, &|| second.is_heard()), SeqCst);
                    // It is to wait. If it goes on, it makes all its calls before the first one.
                    if within(300, &|| second.goes_on()) {
                        within(4000, &|| second.went());
                    }
                };
                BEFORE.lock().unwrap().push((pid, nrs, path, Box::new(meanwhile)));
            });
            let what = format!("{}, then {}", meeting.first.0, meeting.second.0);
            assert!(is_heard.load(SeqCst), "{what}: the second one was not heard, so this shows nothing");
            if wrong.is_some() || !gaps.is_empty() {
                all.push(format!("{what}: {} {gaps:?}", wrong.unwrap_or_default()));
            }
        }
        assert!(all.is_empty(), "{}", all.join("\n"));
    }

    /// The same where the thread of the first call has run for so long that the kernel should be through with it, and is not. Then the second
    /// call goes on. The kernel makes it before the first one, or the first one comes between the recorder's look for the second one and that.
    /// In some of these cases nothing else in the record says that it is wrong.
    #[test]
    fn a_call_that_meets_one_that_nobody_saw_made_is_a_gap() {
        if !crate::notify::works() {
            return;
        }
        let _alone = looks::tests::alone();
        let mut all = Vec::new();
        for (n, meeting) in MEETINGS.iter().enumerate() {
            for comes_first in [true, false] {
                let (_, nrs, path) = meeting.first;
                let is_met = Arc::new(AtomicBool::new(false));
                let met = is_met.clone();
                let (wrong, gaps) = meets(meeting, &format!("{n}-{comes_first}"), |pid, mut second| {
                    mem::tests::LIKELY_BELOW.lock().unwrap().insert(pid);
                    let (call, root) = (second.call, second.root.clone());
                    let first_goes = move || {
                        let _aside = crate::notify::stands_aside();
                        second.begins();
                        met.store(within(4000, &|| second.goes_on()), SeqCst);
                        if comes_first {
                            within(4000, &|| second.went());
                        }
                    };
                    BEFORE_IT_GOES.lock().unwrap().push((pid, nrs, path, Box::new(first_goes)));
                    if !comes_first {
                        let second_goes = move || {
                            let _aside = crate::notify::stands_aside();
                            within(4000, &|| root.join("made").exists());
                        };
                        BEFORE_IT_GOES.lock().unwrap().push((pid, call.0, call.1, Box::new(second_goes)));
                    }
                });
                let what = format!("{}, then {}", meeting.first.0, meeting.second.0);
                let order =
                    if comes_first { "the second one is made first" } else { "the first one is made in between" };
                assert!(is_met.load(SeqCst), "{what}, and {order}: the second one waited, so this shows nothing");
                if !gaps.iter().any(|gap| gap.contains("can still have been on its way")) {
                    let wrong = wrong.unwrap_or_else(|| "it got what it was to get".to_owned());
                    all.push(format!("{what}, and {order}: {wrong} {gaps:?}"));
                }
            }
        }
        mem::tests::LIKELY_BELOW.lock().unwrap().clear();
        assert!(all.is_empty(), "{}", all.join("\n"));
    }

    /// A process that is gone or sleeps elsewhere is through with its last call, however short ago that was.
    #[test]
    fn a_unit_that_turns_its_links_in_turn_has_no_gap() {
        let _alone = looks::tests::alone();
        let root = std::env::temp_dir().join(format!("observer-in-turn-{}", std::process::id()));
        for (name, what) in [("one/f", "1\n"), ("two/f", "2\n")] {
            std::fs::create_dir_all(root.join(name).parent().unwrap()).unwrap();
            std::fs::write(root.join(name), what).unwrap();
        }
        let root = root.canonicalize().unwrap();
        let line = "ln -s one l; cat l/f; ln -s two new; mv -T new l; cat l/f; ln -sfn one l; \
                    { read x < l/f; echo $x; sleep 0.3; } & while ! test -s said; do sleep 0.01; done; sleep 0.1; \
                    ln -s two new; mv -T new l; cat l/f; rm l; wait";
        let variables = vec!["PATH".to_owned()];
        let settings = Settings { root: root.clone(), variables, ..Settings::default() };
        let env = [("PATH".to_owned(), "/usr/bin:/bin".into())];
        let line = format!("{{ {line}; }} >> said");
        let mut watched =
            crate::start(&["/bin/sh", "-c", &line].map(Into::into), &root, &env, &settings, true).unwrap();
        watched.wait().unwrap();
        let said = std::fs::read_to_string(root.join("said")).unwrap().replace('\n', "");
        let gaps = watched.whole(&[]).gaps;
        std::fs::remove_dir_all(&root).unwrap();
        assert_eq!((&said[..], gaps), ("1212", Vec::new()));
    }

    /// What a stranger does right after the recorder has read a call and before the kernel makes it: by the parent of the process that
    /// makes it, and a path that it names.
    type Between = (i32, String, Box<dyn FnOnce() + Send>);
    static BETWEEN: Mutex<Vec<Between>> = Mutex::new(Vec::new());

    pub fn comes_between(call: &Call, texts: &[(u64, Vec<u8>)]) {
        const GOES: [c_long; 6] = [SYS_unlink, SYS_unlinkat, SYS_rmdir, SYS_rename, SYS_renameat, SYS_renameat2];
        if !GOES.contains(&call.nr.into()) {
            return;
        }
        let mut all = BETWEEN.lock().unwrap();
        let is_it = |(of, path, _): &Between| {
            texts.iter().any(|(_, text)| text == path.as_bytes()) && mem::status(call.tid, "PPid") == Some(*of)
        };
        if let Some(at) = all.iter().position(is_it) {
            let (.., does) = all.remove(at);
            drop(all);
            does();
        }
    }

    /// A unit takes away or moves what it did not make, goes on where that fails, and looks for it by another name. Between the look of
    /// the recorder and the call somebody else takes it away, so the call fails. Once it is back, all that the record says is so again,
    /// though a new run would do something else. A search through all orders of a look and a change found two such records that were
    /// kept: of a file that was to be removed, and of one that was to get another name. Where the kernel refuses the call, what is
    /// there is no doing of the unit either, and what a stranger does to it after that counts.
    #[test]
    fn a_unit_is_not_kept_where_what_it_was_to_take_away_was_taken_from_it() {
        /// Makes the `f` of a unit: a file, an empty directory, or one with a file in it.
        fn puts(dir: &std::path::Path, what: &str) {
            match what {
                "file" => std::fs::write(dir.join("f"), "a").unwrap(),
                _ => std::fs::create_dir(dir.join("f")).unwrap(),
            }
            if what == "full" {
                std::fs::write(dir.join("f/x"), "a").unwrap();
            }
        }
        fn takes(at: &std::path::Path) {
            if at.is_dir() { std::fs::remove_dir_all(at) } else { std::fs::remove_file(at) }.unwrap();
        }
        fn may_write(dir: &std::path::Path, may: bool) {
            use std::os::unix::fs::PermissionsExt as _;
            std::fs::set_permissions(dir, std::fs::Permissions::from_mode(if may { 0o755 } else { 0o555 })).unwrap();
        }
        // What a unit does in its directory, and what its `f` is there. `look` asks for `f` by another name.
        // By which path the call goes before which somebody else comes, and whether that one takes `f` away, makes it, or empties it.
        // Whether any call stops twice, and whether nobody may write to the directory.
        let own = "echo a > g; rm g; mkdir e; echo b > e/x; mv e/x y; mv y z; rm -r e z; look";
        let units = [
            ("rm f", "file", Some(("f", "takes")), true, false),
            ("mv f q", "file", Some(("f", "takes")), true, false),
            ("rm f; look", "file", None, true, false),
            ("rm f; look", "file", Some(("f", "takes")), true, false),
            ("mv f q; look", "file", None, true, false),
            ("mv f q; look", "file", Some(("f", "takes")), true, false),
            ("rmdir f; look", "directory", None, true, false),
            ("rmdir f; look", "directory", Some(("f", "takes")), true, false),
            ("rm -f f; look", "file", None, true, true),
            ("rm -f f; echo a > ../own; rm ../own; look", "file", Some(("../own", "takes")), true, true),
            ("rm f; unlink ./f", "file", None, true, false),
            ("rm f; unlink ./f", "file", Some(("./f", "makes")), true, false),
            ("rm f; mv ./f q", "file", None, true, false),
            ("rm f; mv ./f q", "file", Some(("./f", "makes")), true, false),
            ("echo b > q; mv -n f q", "file", None, true, false),
            ("rmdir f", "full", None, true, false),
            ("rmdir f", "full", Some(("f", "empties")), true, false),
            ("unlink f", "directory", None, true, false),
            (own, "file", None, false, false),
        ];
        // Such a rule is none for who may do all.
        let may_all = unsafe { geteuid() } == 0;
        let units: Vec<_> = units.into_iter().filter(|(.., is_refused)| !may_all || !is_refused).collect();
        let _alone = looks::tests::alone();
        let ways = if crate::notify::works() { vec![Way::Notify, Way::Trace] } else { vec![Way::Trace] };
        let mut wrong = Vec::new();
        for way in ways {
            let root = std::env::temp_dir().join(format!("observer-goes-{}-{way:?}", std::process::id()));
            std::fs::create_dir_all(&root).unwrap();
            let root = root.canonicalize().unwrap();
            let mut line = String::new();
            for (n, (does, what, .., is_refused)) in units.iter().enumerate() {
                let dir = root.join(format!("d{n}"));
                std::fs::create_dir(&dir).unwrap();
                puts(&dir, what);
                std::os::unix::fs::symlink(&dir, root.join(format!("l{n}"))).unwrap();
                may_write(&dir, !is_refused);
                let does = does.replace("look", &format!("test -e ../l{n}/f"));
                line += &format!("read x; test -e marks/begin/u{n}; cd d{n}; {{ {does}; }} 2> /dev/null; ");
                line += &format!("cd ..; test -e marks/end/u{n}; echo on; ");
            }
            let variables = vec!["PATH".to_owned()];
            let settings =
                Settings { root: root.clone(), way, mark: Some(root.join("marks")), variables, ..Settings::default() };
            let line = ["/bin/sh", "-c", &(line + "read x")].map(Into::into);
            let env = [("PATH".to_owned(), "/usr/bin:/bin".into())];
            let mut watched = crate::start(&line, &root, &env, &settings, true).unwrap();
            let (mut to, from) = watched.pipes().unwrap();
            let mut from = std::io::BufReader::new(from);
            for (n, (does, what, before, asks, is_refused)) in units.iter().enumerate() {
                let (dir, has_come) = (root.join(format!("d{n}")), Arc::new(AtomicBool::new(false)));
                if let Some((path, act)) = *before {
                    let (dir, came, is_refused) = (dir.clone(), has_come.clone(), *is_refused);
                    let acts = move || {
                        may_write(&dir, true);
                        match act {
                            "takes" => takes(&dir.join("f")),
                            "makes" => puts(&dir, "file"),
                            _ => takes(&dir.join("f/x")),
                        }
                        may_write(&dir, !is_refused);
                        came.store(true, SeqCst);
                    };
                    BETWEEN.lock().unwrap().push((watched.pid(), path.to_owned(), Box::new(acts)));
                }
                let had = watched.world.twice.load(Relaxed);
                to.write_all(b"\n").unwrap();
                from.read_line(&mut String::new()).unwrap();
                assert_eq!(has_come.load(SeqCst), before.is_some(), "{way:?}, {does}: this shows nothing");
                let seen = watched.seen(&format!("u{n}"), &[], &[]);
                // What makes the directory and the two files there stops too: the kernel can refuse that. What moves them and takes them
                // away does not.
                let twice = watched.world.twice.load(Relaxed) - had - if *does == own { 3 } else { 0 };
                // All is as it was before the unit, so what the unit was the only one to change has to be kept.
                may_write(&dir, true);
                std::fs::read_dir(&dir).unwrap().for_each(|one| takes(&one.unwrap().path()));
                puts(&dir, what);
                may_write(&dir, !is_refused);
                let holds = |(ask, got): &Fact| {
                    let at = |path: &String| root.join(path).to_str().unwrap().to_owned();
                    let ask = match ask.clone() {
                        Ask::File(path) => Ask::File(at(&path)),
                        Ask::Link(path) => Ask::Link(at(&path)),
                        Ask::Dir(path, without) => Ask::Dir(at(&path), without),
                        Ask::Others(path, own) => Ask::Others(at(&path), own),
                        Ask::May(path, what) => Ask::May(at(&path), what),
                        Ask::Variable(_) | Ask::Host(_) | Ask::Place(_) | Ask::Told(..) => return true,
                    };
                    answer::now(&ask) == *got
                };
                let other = seen.asked.iter().find(|fact| !holds(fact));
                let is_kept = seen.gaps.is_empty() && other.is_none();
                if (is_kept, twice > 0) != (before.is_none(), *asks) {
                    let says = format!("kept {is_kept}, {twice} stopped twice, {:?}, {other:?}", seen.gaps);
                    wrong.push(format!("{way:?}, {does} ({what}), before {before:?}: {says}"));
                }
                may_write(&dir, true);
            }
            to.write_all(b"\n").unwrap();
            watched.wait().unwrap();
            std::fs::remove_dir_all(root).unwrap();
        }
        assert!(wrong.is_empty(), "{}", wrong.join("\n"));
    }

    /// What the kernel says of a call that it was to refuse.
    #[test]
    fn a_call_that_was_to_fail_and_did_not_leaves_a_gap() {
        for (gave, is_named) in [
            (Some(-ENOENT), false),
            (Some(-EROFS), false),
            (Some(0), true),
            (Some(-EACCES), true),
            // A signal ended it, and it is made again.
            (Some(-512), false),
            (Some(-513), false),
            (None, true),
        ] {
            let world = World::new(Settings::default(), &[], String::new());
            let by = world.state().spans.targets.len();
            world.state().spans.targets.push(Target::default());
            let call = Call { tid: 1, nr: SYS_unlink as i32, arch: ARCH_X86_64, args: [0; 6] };
            let what = What::Stays { path: b"/no/f".to_vec(), errors: vec![ENOENT, EROFS] };
            world.ended(&Asks { call, by, what, closed: Vec::new() }, gave.map(i64::from));
            let state = world.state();
            let gaps: Vec<_> = state.spans.targets[by].gaps.keys().map(|gap| &gap.what).collect();
            assert_eq!(gaps.len(), usize::from(is_named), "{gave:?}: {gaps:?}");
        }
    }

    /// What the kernel says of a call that was to take away or to move what the unit did not make, by what is there behind it.
    #[test]
    fn what_the_kernel_did_not_take_away_is_no_doing_of_the_unit() {
        let root = std::env::temp_dir().join(format!("observer-went-{}", std::process::id()));
        std::fs::create_dir_all(&root).unwrap();
        let root = root.canonicalize().unwrap();
        let name = |of: &str| root.join(of).as_os_str().as_encoded_bytes().to_vec();
        let (at, call) = (name("f"), Call { tid: 1, nr: SYS_rename as i32, arch: ARCH_X86_64, args: [0; 6] });
        // Whether it is there, where it was to go, what the kernel gave, whether that is a gap, and whether it is gone by the unit.
        for (n, (is_there, to, gave, is_named, is_gone)) in [
            (false, None, Some(0), false, true),
            (true, None, Some(-EACCES), false, false),
            (true, Some("q"), Some(-EXDEV), false, false),
            // Somebody else took it away and put it back.
            (true, None, Some(-ENOENT), true, false),
            (true, Some("q"), Some(-ENOENT), true, false),
            (true, Some("none/q"), Some(-ENOENT), false, false),
            (false, None, Some(-ENOENT), true, false),
            (false, Some("q"), Some(-ENOENT), true, false),
            (false, None, None, true, true),
        ]
        .into_iter()
        .enumerate()
        {
            let world = World::new(Settings::default(), &[], String::new());
            let by = world.state().spans.targets.len();
            world.state().spans.targets.push(Target::default());
            std::fs::write(root.join("f"), "a").unwrap();
            let there = answer::stamp(&answer::stat(&at, false).unwrap());
            let who = Doer { span: by, program: UNKNOWN };
            match to {
                Some(to) => _ = world.state().owned.rename(&at, &name(to), who, true, false, false),
                None => world.state().owned.takes(&at, who, there),
            }
            if !is_there {
                std::fs::remove_file(root.join("f")).unwrap();
            }
            let what = What::Goes { path: at.clone(), name: at.clone(), to: to.map(name) };
            world.ended(&Asks { call, by, what, closed: Vec::new() }, gave.map(i64::from));
            let state = world.state();
            let gaps: Vec<_> = state.spans.targets[by].gaps.keys().map(|gap| &gap.what).collect();
            let says = (gaps.len() == 1, state.owned.is_away(&at));
            assert_eq!(says, (is_named, is_gone), "case {n}, {gave:?}: {gaps:?}");
            let is_made = to.map(|to| {
                matches!(
                    state.owned.owner(&Place { name: name(to), by: Vec::new() }, LINK, by, &|one| one == by),
                    Owner::Own
                )
            });
            assert_ne!(is_made, Some(true), "case {n}: it counts as moved");
        }
        std::fs::remove_dir_all(&root).unwrap();
    }

    /// Each kind of look at what the work asks for, where the disk fails, and where the recorder may open no more files.
    #[test]
    fn a_look_that_gave_no_answer_is_in_the_record() {
        use looks::{BYTES, NAMES, PLACE, TARGET, tests};
        let _alone = tests::alone();
        let root = std::env::temp_dir().join(format!("observer-lost-{}", std::process::id()));
        std::fs::create_dir_all(root.join("dir")).unwrap();
        let root = root.canonicalize().unwrap();
        std::fs::write(root.join("file"), "a").unwrap();
        std::os::unix::fs::symlink("file", root.join("link")).unwrap();
        let dir = std::fs::File::open(root.join("dir")).unwrap();
        let of_dir = dir.as_raw_fd().cast_unsigned().into();
        // The bytes of a file that somebody has open for writing are read at the look, and else at the end.
        for (name, what, nr, is_held) in [
            ("file", PLACE, SYS_newfstatat, false),
            ("none", PLACE, SYS_newfstatat, false),
            ("file", BYTES, SYS_openat, false),
            ("file", BYTES, SYS_openat, true),
            ("dir", NAMES, SYS_getdents64, false),
            ("link", TARGET, SYS_readlinkat, false),
        ] {
            let _held = is_held.then(|| std::fs::File::options().write(true).open(root.join(name)).unwrap());
            for error in [None, Some(EIO), Some(EMFILE)] {
                let at = root.join(name);
                let path = at.as_os_str().as_encoded_bytes();
                let asked = std::ffi::CString::new(path).unwrap();
                if what == TARGET {
                    // What a link says is kept for its stamp, and then nobody looks. A new one has another.
                    std::fs::remove_file(&at).unwrap();
                    std::os::unix::fs::symlink("file", &at).unwrap();
                }
                let world = World::new(Settings::default(), &[], String::new());
                let args = match nr {
                    SYS_getdents64 => [of_dir, 0, 0, 0, 0, 0],
                    _ => [AT_FDCWD as u64, asked.as_ptr() as u64, 0, 0, 0, 0],
                };
                if let Some(error) = error {
                    tests::plant(what, path, error);
                }
                world.take(&Call { tid: crate::guard::gettid(), nr: nr as i32, arch: 0xc000_003e, args });
                let seen = world.seen_of(None, &[], &[]);
                tests::unplant(path);
                let about = |word: &str| {
                    seen.gaps.iter().any(|gap| gap.contains("when the recorder looked") && gap.contains(word))
                };
                let gaps = (about(name), about("recorder: "));
                assert_eq!(
                    gaps,
                    (error == Some(EIO), error == Some(EMFILE)),
                    "{name}, {what}, {error:?}, held {is_held}: {:?}",
                    seen.gaps
                );
            }
        }
        std::fs::remove_dir_all(&root).unwrap();
    }

    /// A unit opens a file through a link to write to it, and somebody else turns the link right before one of the looks that the recorder
    /// makes at that path: at the first one, at the second one, and so on. The unit writes to one file, so one is its own and the other is not,
    /// though the recorder found the way to the one and then looked at the other. Which one it is nobody knows where the link turns
    /// after the last look, and then the link is a gap. Where the kernel refuses the call, neither is its own.
    #[test]
    fn a_write_through_a_link_that_turns_is_noted_at_no_other_file() {
        let mut wrong = Vec::new();
        for at in 0..48 {
            let (number, is_young, is_refused) = (at / 4, at & 1 != 0, at & 2 != 0);
            let root = std::env::temp_dir().join(format!("observer-turned-{}-{at}", std::process::id()));
            for (name, what) in [("one/f", "1"), ("two/f", "2")] {
                std::fs::create_dir_all(root.join(name).parent().unwrap()).unwrap();
                std::fs::write(root.join(name), what).unwrap();
            }
            let root = root.canonicalize().unwrap();
            std::os::unix::fs::symlink("one", root.join("l")).unwrap();
            std::os::unix::fs::symlink("two", root.join("new")).unwrap();
            if !is_young {
                std::thread::sleep(std::time::Duration::from_millis(30)); // so that its stamp stands for it
            }
            let bytes = |name: &str| root.join(name).into_os_string().into_encoded_bytes();
            let (asked, has_come) = (std::ffi::CString::new(bytes("l/f")).unwrap(), Arc::new(AtomicBool::new(false)));
            fn at_look(path: Vec<u8>, number: usize, does: Box<dyn FnOnce() + Send>) {
                let again = path.clone();
                let meanwhile = move || if number == 0 { does() } else { at_look(again, number - 1, does) };
                looks::tests::meanwhile(&path, Box::new(meanwhile));
            }
            let (from, to, came) = (root.join("new"), root.join("l"), has_come.clone());
            let turns = move || {
                std::fs::rename(from, to).unwrap();
                came.store(true, SeqCst);
            };
            at_look(bytes("l/f"), number, Box::new(turns));
            let world = World::new(Settings::default(), &[], String::new());
            let tid = crate::guard::gettid();
            let args = [asked.as_ptr() as u64, O_RDWR as u64, 0, 0, 0, 0];
            world.take(&Call { tid, nr: SYS_open as i32, arch: ARCH_X86_64, args });
            if has_come.load(SeqCst) {
                if is_refused && let Some(asks) = world.awaits(tid, SYS_open as i32) {
                    world.ended(&asks, Some(i64::from(-EMFILE)));
                }
                let mut state = world.state();
                let target = state.spans.target(tid);
                let own = ["one/f", "two/f"].map(|name| {
                    let to = Place { name: bytes(name), by: Vec::new() };
                    matches!(state.owned.owner(&to, FILE, target, &|by| by == target), Owner::Own)
                });
                if if is_refused { own[0] || own[1] } else { own[0] == own[1] || number == 0 && own[0] } {
                    wrong.push(format!(
                        "young {is_young}, refused {is_refused}, at look {number}: own are one/f {}, two/f {}",
                        own[0], own[1]
                    ));
                }
            } else {
                assert!(number > 0, "no look at the file, so this shows nothing");
                looks::tests::no_more(&bytes("l/f"));
            }
            std::fs::remove_dir_all(&root).unwrap();
        }
        assert!(wrong.is_empty(), "{}", wrong.join("\n"));
    }

    /// The look at what another unit was told comes while nobody has the state. What a unit changes then is asked anew.
    #[test]
    fn what_another_unit_changes_during_a_look_without_the_state_is_asked_anew() {
        const MARK: &str = "/of-the-look-ahead";
        let root = std::env::temp_dir().join(format!("observer-ahead-{}", std::process::id()));
        std::fs::create_dir_all(&root).unwrap();
        let root = root.canonicalize().unwrap();
        for changes in [false, true] {
            let file = root.join(if changes { "changed" } else { "same" });
            std::fs::write(&file, "before").unwrap();
            std::thread::sleep(std::time::Duration::from_millis(30)); // so that its stamp stands for it
            let asked = std::ffi::CString::new(file.as_os_str().as_encoded_bytes()).unwrap();
            let settings = Settings { mark: Some(MARK.into()), ..Settings::default() };
            let world = Arc::new(World::new(settings, &[], String::new()));
            world.state().canary = true; // here nobody watches
            let me = std::process::id().cast_signed();
            world.begins(me);
            let says = |world: &World, what: &str| drop(world.state().mark(me, format!("{MARK}/{what}").as_bytes()));
            let [a, b] = ["a", "b"].map(|unit| {
                says(&world, &format!("begin/{unit}"));
                world.state().spans.span_of(unit).expect("the unit began")
            });
            let opens = |world: &World, unit, how: c_int| {
                let tid = crate::guard::gettid();
                world.state().spans.starts(tid, Some(unit));
                let args = [asked.as_ptr() as u64, how as u64, 0, 0, 0, 0];
                world.take(&Call { tid, nr: SYS_open as i32, arch: 0xc000_003e, args });
            };
            std::thread::scope(|scope| drop(scope.spawn(|| opens(&world, b, O_RDONLY)).join()));
            let was_made = AtomicBool::new(false);
            std::thread::scope(|scope| {
                let (goes, waits) = std::sync::mpsc::channel::<()>();
                let (is_over, over) = std::sync::mpsc::channel::<()>();
                let (world, file, opens, was_made) = (&world, &file, &opens, &was_made);
                scope.spawn(move || {
                    if waits.recv().is_ok() {
                        if changes {
                            opens(world, b, O_WRONLY | O_TRUNC);
                            std::fs::write(file, "after it").unwrap();
                        }
                        was_made.store(true, SeqCst);
                    }
                    drop(is_over);
                });
                let meanwhile = move || {
                    goes.send(()).unwrap();
                    let _ = over.recv();
                };
                looks::tests::meanwhile(asked.as_bytes(), Box::new(meanwhile));
                scope.spawn(move || opens(world, a, O_RDONLY));
            });
            assert!(was_made.load(SeqCst), "nobody looked at the file, so this shows nothing");
            ["end/b", "end/a"].iter().for_each(|what| says(&world, what));
            let seen = world.seen_of(Some("a"), &[], &[]);
            let now = answer::file(asked.as_bytes(), &answer::stat(asked.as_bytes(), true));
            let mut facts = seen.asked.iter().chain(seen.shared.iter().flat_map(|(_, facts)| facts));
            let is_now = facts.any(|(ask, got)| matches!(ask, Ask::File(_)) && *got == now);
            assert!(
                is_now,
                "changes {changes}: the record has not what the unit read: {:?} {:?}",
                seen.asked, seen.gaps
            );
        }
        std::fs::remove_dir_all(&root).unwrap();
    }

    /// What happens once after a look at a path without the state, before the one that looked has the state again.
    type After = (Vec<u8>, Box<dyn FnOnce((i64, i64)) + Send>);
    static AFTER: Mutex<Vec<After>> = Mutex::new(Vec::new());

    pub fn comes_after_the_look(path: &[u8], at: (i64, i64)) {
        let mut all = AFTER.lock().unwrap();
        if let Some(number) = all.iter().position(|(of, _)| of == path) {
            let (_, does) = all.remove(number);
            drop(all);
            does(at);
        }
    }

    /// The look without the state is no longer good once the clock of the files went on, since a stranger can have come. What a process
    /// between the units used is in a record once a unit ends, and nobody looks at it again after that. So with an old look the next
    /// record has what was there before, and no gap. Where another unit changes something there, the clock can stand meanwhile.
    #[test]
    fn what_changes_right_after_a_look_without_the_state_is_asked_anew() {
        const MARK: &str = "/of-the-old-look";
        // A change waits for the looks that are under way, and here that takes until it waits no longer. So the cases go side by side.
        let cases = [
            ("a stranger writes to it", None, "f", 0),
            ("a unit writes to it", Some(SYS_open), "f", (O_WRONLY | O_TRUNC) as u64),
            ("a unit gives it other rights", Some(SYS_chmod), "f", 0o600),
            ("a unit takes it away", Some(SYS_unlink), "f", 0),
            ("a unit puts another file there", Some(SYS_rename), "other", 0),
            ("a unit puts a link there", Some(SYS_rename), "link", 0),
        ];
        let goes_wrong = |(n, (what, nr, of, how)): (usize, (&'static str, Option<c_long>, &str, u64))| {
            let root = std::env::temp_dir().join(format!("observer-old-look-{n}-{}", std::process::id()));
            std::fs::create_dir_all(&root).unwrap();
            let root = root.canonicalize().unwrap();
            for (name, what) in [("f", "before"), ("other", "after it"), ("end", "by the link")] {
                std::fs::write(root.join(name), what).unwrap();
            }
            std::os::unix::fs::symlink("end", root.join("link")).unwrap();
            std::thread::sleep(std::time::Duration::from_millis(30)); // so that their stamps stand for them
            let text = |name: &str| std::ffi::CString::new(root.join(name).as_os_str().as_encoded_bytes()).unwrap();
            let (asked, first) = (Arc::new(text("f")), text(of));
            let settings = Settings { mark: Some(MARK.into()), ..Settings::default() };
            let world = Arc::new(World::new(settings, &[], String::new()));
            world.state().canary = true; // here nobody watches
            let me = std::process::id().cast_signed();
            world.begins(me);
            let says = |what: &str| drop(world.state().mark(me, format!("{MARK}/{what}").as_bytes()));
            fn makes(world: &World, of: usize, nr: c_long, args: [u64; 2]) {
                let tid = crate::guard::gettid();
                world.state().spans.starts(tid, Some(of));
                let args = [args[0], args[1], 0, 0, 0, 0];
                world.take(&Call { tid, nr: nr as i32, arch: ARCH_X86_64, args });
            }
            // A process that is no unit's reads the file, and then a unit does. Both uses are in the record of that unit.
            says("begin/a");
            let a = world.state().spans.span_of("a").expect("the unit began");
            let reads = |of| makes(&world, of, SYS_open, [asked.as_ptr() as u64, O_RDONLY as u64]);
            [SHARED, a].iter().for_each(|of| std::thread::scope(|scope| drop(scope.spawn(|| reads(*of)).join())));
            says("end/a");
            drop(world.seen_of(Some("a"), &[], &[]));
            assert!(world.state().spans.is_given(SHARED), "the use is in no record, so this shows nothing");
            // It reads the file again, and right after the look somebody else changes what is there.
            says("begin/b");
            let b = world.state().spans.span_of("b").expect("the unit began");
            let was_made = Arc::new(AtomicBool::new(false));
            let (other, to, made) = (world.clone(), asked.clone(), was_made.clone());
            let changes = move |at| {
                let another_thread = || {
                    let second = if nr == Some(SYS_rename) { to.as_ptr() as u64 } else { how };
                    if let Some(nr) = nr {
                        makes(&other, b, nr, [first.as_ptr() as u64, second]);
                    }
                    let gave = match nr {
                        None | Some(SYS_open) => unsafe {
                            let fd = open(first.as_ptr(), O_WRONLY | O_TRUNC);
                            write(fd, c"after it".as_ptr().cast(), 8) - 8 + close(fd) as isize
                        },
                        Some(nr) => unsafe { syscall(nr, first.as_ptr(), second) as isize },
                    };
                    assert_eq!(gave, 0, "{what}");
                };
                std::thread::scope(|scope| drop(scope.spawn(another_thread)));
                if nr.is_none() {
                    std::thread::sleep(std::time::Duration::from_millis(30));
                } else {
                    mem::STANDS.set(Some(at));
                }
                made.store(true, SeqCst);
            };
            AFTER.lock().unwrap().push((asked.as_bytes().to_vec(), Box::new(changes)));
            std::thread::scope(|scope| drop(scope.spawn(|| reads(SHARED)).join()));
            assert!(was_made.load(SeqCst), "nobody looked at the file without the state, so this shows nothing");
            says("end/b");
            let seen = world.seen_of(Some("b"), &[], &[]);
            let now = answer::file(asked.as_bytes(), &answer::stat(asked.as_bytes(), true));
            let facts = || seen.asked.iter().chain(seen.shared.iter().flat_map(|(_, facts)| facts));
            let is_there = facts().any(|(ask, got)| matches!(ask, Ask::File(_)) && *got == now);
            let says =
                format!("{what}: the record has not what was read: {:?} {:?}", facts().collect::<Vec<_>>(), seen.gaps);
            std::fs::remove_dir_all(&root).unwrap();
            (!is_there).then_some(says)
        };
        let wrong: Vec<String> = std::thread::scope(|scope| {
            let all: Vec<_> = cases.into_iter().enumerate().map(|one| scope.spawn(move || goes_wrong(one))).collect();
            all.into_iter().filter_map(|one| one.join().unwrap()).collect()
        });
        assert!(wrong.is_empty(), "{}", wrong.join("\n"));
    }

    /// The record of a unit is made while the others go on. What one of them changes right before the look at the end is no change by a
    /// stranger, and the record has what was there before. What a stranger changes then is a gap.
    #[test]
    fn what_another_unit_changes_while_a_record_is_made_is_no_change_by_a_stranger() {
        let root = std::env::temp_dir().join(format!("observer-meanwhile-{}", std::process::id()));
        std::fs::create_dir_all(&root).unwrap();
        let root = root.canonicalize().unwrap();
        for (what, nr, args) in [
            ("nothing", None, [0; 2]),
            ("a stranger", None, [0; 2]),
            ("a write", Some(SYS_open), [(O_WRONLY | O_TRUNC) as u64, 0]),
            ("other rights", Some(SYS_chmod), [0o600, 0]),
            ("it goes", Some(SYS_unlink), [0; 2]),
        ] {
            let file = root.join(what.replace(' ', "-"));
            std::fs::write(&file, "before").unwrap();
            std::thread::sleep(std::time::Duration::from_millis(30)); // so that its stamp stands for it
            let asked = std::ffi::CString::new(file.as_os_str().as_encoded_bytes()).unwrap();
            let had = answer::file(asked.as_bytes(), &answer::stat(asked.as_bytes(), true));
            let world = Arc::new(World::new(Settings::default(), &[], String::new()));
            let call = |nr, more: [u64; 2]| Call {
                tid: crate::guard::gettid(),
                nr: nr as i32,
                arch: 0xc000_003e,
                args: [asked.as_ptr() as u64, more[0], more[1], 0, 0, 0],
            };
            world.take(&call(SYS_open, [O_RDONLY as u64, 0]));
            let (other, there, was_made) = (world.clone(), file.clone(), Arc::new(AtomicBool::new(false)));
            let (made, changes) = (was_made.clone(), nr.map(|nr| call(nr, args)));
            let change = move || {
                let another_thread = || {
                    if let Some(call) = changes {
                        other.take(&Call { tid: crate::guard::gettid(), ..call });
                    }
                    match what {
                        "nothing" => {}
                        "other rights" => {
                            let mode = std::os::unix::fs::PermissionsExt::from_mode(0o600);
                            std::fs::set_permissions(&there, mode).unwrap();
                        }
                        "it goes" => std::fs::remove_file(&there).unwrap(),
                        _ => std::fs::write(&there, "after it").unwrap(),
                    }
                };
                std::thread::scope(|scope| drop(scope.spawn(another_thread)));
                made.store(true, SeqCst);
            };
            looks::tests::meanwhile(asked.as_bytes(), Box::new(change));
            let seen = world.seen_of(None, &[], &[]);
            assert!(was_made.load(SeqCst), "{what}: nobody looked at the file, so this shows nothing");
            let is_moved = seen.gaps.iter().any(|gap| gap.contains("its content changed"));
            assert_eq!(is_moved, what == "a stranger", "{what}: {:?}", seen.gaps);
            let is_before = |(ask, got): &Fact| matches!(ask, Ask::File(_)) && *got == had;
            let mut facts = seen.asked.iter().chain(seen.shared.iter().flat_map(|(_, facts)| facts));
            assert!(what == "a stranger" || facts.any(is_before), "{what}: the record has not what the unit read");
        }
        std::fs::remove_dir_all(&root).unwrap();
    }

    /// A link or a directory on the way to what the work asks for is a look of its own, and an error of it is in the record too. Each
    /// case has its own, since what a link says is kept.
    #[test]
    fn an_error_at_a_link_or_a_directory_on_the_way_is_in_the_record() {
        use looks::{PLACE, TARGET, tests};
        let _alone = tests::alone();
        let root = std::env::temp_dir().join(format!("observer-lost-way-{}", std::process::id()));
        std::fs::create_dir_all(root.join("dir")).unwrap();
        let root = root.canonicalize().unwrap();
        std::fs::write(root.join("dir/file"), "a").unwrap();
        for (number, (what, error)) in [TARGET, PLACE]
            .into_iter()
            .flat_map(|what| [None, Some(EIO), Some(EMFILE)].map(|error| (what, error)))
            .enumerate()
        {
            let on_way = root.join(number.to_string());
            if what == TARGET {
                std::os::unix::fs::symlink("dir", &on_way).unwrap();
            } else {
                std::fs::create_dir(&on_way).unwrap();
                std::fs::write(on_way.join("file"), "a").unwrap();
            }
            let on_way = on_way.as_os_str().as_encoded_bytes();
            let asked = std::ffi::CString::new([on_way, b"/file"].concat()).unwrap();
            let world = World::new(Settings::default(), &[], String::new());
            if let Some(error) = error {
                tests::plant(what, on_way, error);
            }
            let args = [AT_FDCWD as u64, asked.as_ptr() as u64, 0, 0, 0, 0];
            world.take(&Call { tid: crate::guard::gettid(), nr: SYS_newfstatat as i32, arch: 0xc000_003e, args });
            let gaps = world.seen_of(None, &[], &[]).gaps;
            tests::unplant(on_way);
            let is_told = gaps.iter().any(|gap| gap.contains("when the recorder looked"));
            assert_eq!(is_told, error.is_some(), "{what}, {error:?}: {gaps:?}");
        }
        std::fs::remove_dir_all(&root).unwrap();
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
        let what = What::Address { peer: Some(peer), is_ours: Ok(true), is_low: false };
        let asks = |by| Asks { call, by, what: what.clone(), closed: Vec::new() };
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
