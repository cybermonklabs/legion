//! What both ways to run the engine share: which units hold, and the records of what ran.

use crate::ability::Abilities;
use crate::alone::Alone;
use crate::away;
use crate::back;
use crate::clock::{self, Clock};
use crate::decide::{Decision, Entry, Failure, decide, holds};
use crate::facts::{Facts, Map, Note, NoteNo, Notes, QuestionNo, Set};
use crate::left::{self, Left, Leftover, Leftovers, Marks, Real};
use crate::links::{self, Had, Known, Link, One};
use crate::load;
use crate::makers::Makers;
use crate::message::{
    Answer, Asked, Asks, Before, Claim, Complete, Do, Ended, Fact, Full, Given, Holding, Kept, Load, Lying, Observer,
    Output, Own, Part, PutAnswer, Question, Ran, TakeOver, ToPut, Unforced, Unit, Unplaced, Use, Verdict, Why, Words,
};
use crate::place::{Below, Search};
use crate::plugin::{Coming, Event, OutOfDate, OwnName, Plugin, Program, ReadInRun, StartsLater, WithoutRun};
use crate::profile;
use crate::races::{Raced, Races};
use crate::reads::{Places, Reads, ReadsFrom, Rests};
use crate::reason::{Excluded, Gap, Missing, News, NotUsed};
use crate::say;
use crate::store::{
    Fill, Filled, LOOKED_AT, Listed, Maker, Ranks, Record, Store, Withdrawal, Withdrawn, output, tell_beside,
};
use crate::today::{
    Answers, AskedBy, AskerNo, Back, Counts, Difference, Found, Grounds, Key, Made, Settled, Sources, Today, found,
    highest,
};
use crate::views::ViewNo;
use crate::world::{self, At, Kind, Moment, REFUSED, Since, Stamps, WRITTEN_TO, Ways, World, Write, path_of};
use crate::{Early, Error, On, Result, foreseen};
use serde::de::DeserializeOwned;
use std::borrow::{Borrow, Cow};
use std::cell::{Cell, LazyCell, OnceCell, RefCell};
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet};
use std::ffi::{OsStr, OsString};
use std::fs;
use std::io::ErrorKind;
use std::ops::Bound;
use std::os::unix::ffi::OsStrExt;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};
use std::rc::Rc;
use std::sync::PoisonError;
use std::time::{Duration, Instant, SystemTime};

#[path = "used.rs"]
mod used;
use used::{Lists, Sight};

/// What the run does with the outputs of a unit whose result holds and is not all in place ([`Engine::placing`]).
enum Placing {
    /// It runs the unit, for this reason.
    Runs(Why),
    /// It can not put an output in its place.
    Unplaced(Unplaced),
    /// It puts these outputs in their places, in this order.
    Puts(Vec<Put>),
    /// It puts nothing back: the plug-in leaves what stands at each place as it is ([`PutAnswer::Leave`]), and the unit
    /// is kept.
    Keeps,
    /// This output is not in its place any more, and the plug-in holds the unit only to keep it ([`Use::Keep`]).
    Moved(String),
}

/// An output that the run puts in its place.
struct Put {
    name: String,
    at: PathBuf,
    content: String,
    /// The directory that it makes writable first.
    chmod: Option<PathBuf>,
    /// Whether a directory that stands at its place may be removed for it ([`Engine::dir_is_its_own`]).
    dir_goes: bool,
    /// Whether each file of it is put there as another name of the store's file where it can be ([`PutAnswer::Link`]).
    by_link: bool,
    /// Where the plug-in said that it may be put back: the links that were on the way to it then ([`Seen::These`]).
    seen: Option<Vec<(PathBuf, String)>>,
    /// What was at its place as this was decided, which may go. Anything else that is there later is somebody's.
    there: away::Expect,
}

/// Which links on the way to an output the plug-in could see when it said that the output may be put back ([`Plugin::before_put`]).
/// What is at the end of such a link is for the plug-in to judge ([`Engine::stopped_by_a_link`]).
#[derive(Clone, Copy)]
enum Seen<'s> {
    /// It said nothing of the output.
    Nothing,
    /// It has just said it, so each link that is on the way now.
    All,
    /// It said it before, as these links were on the way, each by where it is and its text. The puts of the unit can have made
    /// others since.
    These(&'s [(PathBuf, String)]),
}

/// What [`Engine::placing`] is asked for.
enum For<'d> {
    /// To say what a run would do, or what goes before anything is put.
    Foresight,
    /// To put the outputs right after this. So it gives what is at each place now ([`Put::there`]). That is looked at before the plug-in is
    /// asked, so that what somebody saves while it answers is not taken for it.
    Put,
    /// The same where nothing is at any of these places, and no link is on the way to one. It has the directories of which this round
    /// knows that a file can come into them, as nothing else about its place matters for one.
    Fill(&'d mut HashSet<PathBuf>),
}

/// A unit whose outputs come back side by side with those of others.
struct Together<'u> {
    unit: &'u str,
    /// Where it is among the units that are given out together.
    number: usize,
    outputs: BTreeMap<String, Kept>,
    ats: Vec<Option<At>>,
    puts: Vec<Put>,
    /// How long it took until this was known.
    took: Duration,
}

/// Units whose outputs come back side by side ([`Engine::fill`]): each at places of its own, and what is not there comes to a place at
/// which nothing is. So it does not matter which of them comes first.
#[derive(Default)]
struct SideBySide<'u> {
    units: Vec<Together<'u>>,
    /// Where they make something.
    made: Makers,
    /// Directories in which it was found that something can be put.
    dirs: HashSet<PathBuf>,
}

/// What became of the units that are given out together ([`Engine::give_all`]).
struct Gives<'u> {
    given: Vec<Option<(Placed, Duration)>>,
    /// How each was settled before.
    before: HashMap<&'u str, Option<Settled>>,
    /// The outputs that came back.
    back: HashMap<&'u str, Vec<String>>,
}

/// The names of the outputs of a unit that came back, or what [`Engine::give_all`] gives for a unit whose result is not given out.
type CameBack = std::result::Result<Vec<String>, Box<Placed>>;

/// What a status foresees of a unit whose result holds and is not all in place ([`Engine::foresee`]).
#[derive(Debug)]
pub enum Foresight {
    /// The run runs it, for this reason.
    Runs(Why),
    /// The run fails it: an output can not be put in its place.
    Unplaced(Unplaced),
    /// The run puts these outputs back. `false` where what is foreseen can't show them, so that nothing that reads them
    /// can be told. Then those of them that are not here: another place holds an object of each, which the host said it
    /// can bring ([`Store::rests_on_promise`]).
    Restores(Vec<String>, bool, Vec<String>),
    /// The run keeps it as it is: the plug-in leaves each output that is not in its place ([`PutAnswer::Leave`]).
    Keeps,
}

fn failed() -> Verdict {
    Verdict::Run(Why::Excluded(Excluded::failed()))
}

/// Why a unit runs whose record rests on the load of the project, where the load does not hold in this run.
fn load_refused(one: &str, why: String) -> Why {
    let what = format!("{one} rests on the load of the project, which does not hold in this run");
    Why::Excluded(Excluded::new(NotUsed::Load, format!("{what}: {why}")))
}

/// How many records are looked at together with the newest that are not among those. Where none of all these holds, each
/// other one follows ([`Engine::add_older`]).
const OLDER: usize = 4;

/// So many records at most wait to be written together, and none for longer than this. One file for each unit would be
/// many files. For records of units with a standpoint the plug-in has to be asked for the answers for all, and it is asked
/// the same for each file, so they wait longer.
const PENDING: usize = 256;
const WAITS: Duration = Duration::from_secs(1);
const WAITS_TO_ASK: Duration = Duration::from_secs(60);

/// Records wait so many times as long as the plug-in took to vouch for the last ones ([`Plugin::vouch`]), so that asking takes
/// a hundredth of the time at most.
const WAITS_TO_VOUCH: u32 = 100;

/// A link was there before a run only if it is older than what [`Store::began`] says by this, in milliseconds: a record is written later
/// than its run ended ([`WAITS_TO_ASK`]).
const WRITTEN_WITHIN: u64 = 62_000;

/// The same for who made a link. To take one for somebody's that a unit made costs no file, as what is at its end is looked at then. To
/// take somebody's for one that a unit left stops units without need.
const MADE_WITHIN: u64 = 2_000;

/// Something that the plug-in read before this pass.
struct Loaded {
    question: Question,
    /// Where its path led at the start of the pass, with what is below that.
    at: Option<At>,
    /// How it was then, or `None` where it can have changed between that read and the start of the pass.
    was: Option<Answer>,
    /// How it was at the start of the pass, when no unit had written.
    first: Option<Answer>,
}

/// The engine, for one directory in which work is done.
pub struct Engine<'a> {
    world: World,
    store: Store,
    plugin: Option<&'a mut dyn Plugin>,
    maker: Rc<Maker>,
    /// What the plug-in of now hears and checks ([`Plugin::abilities`]).
    abilities: Abilities,
    /// How many units this run started as their record lacks an ability, by what a version without it could do wrong.
    once_more: BTreeMap<String, usize>,
    today: Today,
    given: Vec<(Option<String>, Question, Given)>,
    held: HashMap<String, Held>,
    settled: HashMap<String, Settled>,
    /// Those that were settled since the last decision, which have no moment yet ([`Settled::at`]).
    settled_since: Vec<String>,
    /// Those whose outputs an end in this run gave otherwise than the end before it, until [`crate::drive`] takes that
    /// ([`Engine::made_otherwise`]).
    made_otherwise: HashSet<String>,
    /// The unit that each output in the project is of.
    made: Makers,
    /// The unit that each output is of, of the units with a record that no list of this run names ([`Engine::take_gone`]).
    gone: Makers,
    /// The unit that wrote at each path that no output stands for ([`Ran::touched`]), for the reads alone.
    touched: Makers,
    /// Those paths by the unit that wrote them, for [`Engine::reads`]. A unit that ran twice has them once.
    touched_by: BTreeMap<String, Vec<PathBuf>>,
    /// Of those paths, the directories that each run of the unit that had one only made ([`Ran::only_made`]).
    only_made_by: BTreeMap<String, BTreeSet<PathBuf>>,
    /// Of each unit that ended since [`Engine::take_wrote_over`] was called last, the settled units with an output at a path that
    /// its run wrote, above it or below it, where no output of its own stands for that path ([`Ran::touched`]). Below a
    /// directory that the run only made, it wrote over nothing.
    wrote_over: Vec<WroteOver>,
    /// How many decisions there were.
    turn: u64,
    /// The units that run whatever holds.
    forced: BTreeSet<String>,
    /// Whether all do.
    forces_all: bool,
    /// The units that take over a result of another store where one holds, each with the own questions of the plug-in whose
    /// answers change by that ([`Engine::take_over`]).
    take_over: BTreeMap<String, Vec<Question>>,
    /// The result that each of them would take over, as [`Engine::hold`] found it last.
    taking: BTreeMap<String, Rc<Record>>,
    /// The result that each of them takes over, as the plug-in was told when the unit started ([`Do::take_over`]).
    takes: BTreeMap<String, Rc<Record>>,
    /// The name of the result that each unit took over ([`Engine::took_over_from`]).
    taken: BTreeMap<String, String>,
    /// What [`Engine::hold`] found last of each of them as if it were not forced ([`Do::found`]).
    finding: BTreeMap<String, Unforced>,
    /// The units whose result was given out, each under a withdrawal number.
    out: BTreeMap<String, u64>,
    /// The outputs that were put back in their places as the result of a unit was given out ([`Engine::restored`]).
    restored: BTreeMap<String, BTreeSet<String>>,
    /// The files that were put back in this round, whatever leads to them.
    back: back::Back,
    /// The outputs of each unit that the plug-in left as they are where they would have been put back, the last time the
    /// engine looked at what it puts back of that unit ([`PutAnswer::Leave`]).
    left: HashMap<String, BTreeMap<String, Below>>,
    /// The notes of the plug-in for what it left, each said once.
    left_told: BTreeSet<String>,
    /// The outputs in the store that a link can be ([`Engine::left_by`]), once something was put back below a link.
    had: RefCell<Option<Had>>,
    /// The units for which the plug-in refused last that anything is put back ([`PutAnswer::Refuse`]).
    refused: BTreeSet<String>,
    /// The units that the project does not have any more ([`Engine::clear_gone`]).
    gone_units: BTreeSet<String>,
    /// Those of them of which something was taken away in this run.
    cleared: BTreeSet<String>,
    /// How the results of this project are named.
    own: OwnNames,
    /// The units that the project does not have any more, and of which all stays that they left ([`Engine::has_only`]).
    missing: BTreeSet<String>,
    /// Where the files and directories are that units read and none makes ([`AllUnits::inputs`]). Where nobody needed them yet, it is
    /// not set, and `says_inputs` gives them ([`Engine::has_inputs_of`]).
    inputs: OnceCell<HashSet<PathBuf>>,
    says_inputs: Option<SaysInputs<'a>>,
    /// Why it did not give them.
    no_inputs: RefCell<Option<Error>>,
    /// What is at the place of an output of a unit that the project does not have any more and is like none that a result of that unit
    /// had there, with the unit.
    changed: BTreeMap<PathBuf, String>,
    /// Those of `doubted` of which only the place is known: a unit had something there, and it can be a person's file now
    /// ([`world::any_of`]).
    by_place: HashSet<PathBuf>,
    /// The files that results left and on which no result may rest, each with the unit ([`Engine::note_left`]).
    doubted: BTreeMap<PathBuf, String>,
    /// The same for directories in which nothing else is, or nothing at all.
    doubted_dirs: BTreeMap<PathBuf, String>,
    /// The units whose result was given out last with nothing put back, as the plug-in left each output that was not in its
    /// place ([`Engine::is_kept_as_is`]).
    as_is: BTreeSet<String>,
    open: HashMap<u64, Vec<String>>,
    next: u64,
    facts: Vec<Told>,
    shared: HashMap<String, Vec<Told>>,
    /// The units that ended and have no record yet.
    ran: HashMap<String, Over>,
    pending: Vec<Record>,
    /// The requests that ended and whose plug-in may not know yet that nothing looks at their units' files any more.
    ended_requests: Vec<u64>,
    pending_since: Instant,
    /// When the first of the units that wait to be written was decided.
    pending_at: Option<Moment>,
    /// How long the plug-in took to vouch for what was written last.
    vouched_in: Duration,
    /// What each note comes to by the looks with the number `states_of`, where that is known.
    states: Vec<State>,
    states_of: Option<u64>,
    /// Which unit turned out to read what another one makes.
    reads: Reads,
    part: usize,
    /// Each file system whose clock does not tell a unit's writes from a later change, with why: nothing there is kept.
    clocks: BTreeMap<u64, String>,
    /// How often it waited for the clock before it looked ([`Engine::waited`]).
    waits: Cell<usize>,
    /// The record that each unit's run made in this engine, once it is written.
    made_now: HashMap<String, Rc<Record>>,
    /// Every record that this run made of each unit, by its [`Record::first`].
    made_in_run: HashMap<String, BTreeSet<String>>,
    /// The units that the plug-in said were disturbed ([`Plugin::disturbed`]), and that did not start again for that, with why.
    disturbed: BTreeMap<String, String>,
    /// Those that did in this run.
    was_disturbed: HashSet<String>,
    /// Those of them that start again in this run, whatever their record of it says ([`Engine::starts_disturbed`]).
    starts_anew: HashSet<String>,
    /// The newest answer to the units of the project, and to those that each unit makes, each with the units of that answer.
    listed: BTreeMap<Option<String>, (Answer, Rc<[Unit]>)>,
    /// Of each listed unit, the paths at which it keeps files beside its results that no result need name ([`Unit::leaves`]),
    /// with the listing that gave them, by its key in `listed`.
    leaves: HashMap<String, (Option<String>, Rc<[Below]>)>,
    /// The names that the store made itself, and the files that it put back, since the plug-in heard of them last
    /// ([`Plugin::named`]).
    named: RefCell<Vec<OwnName>>,
    /// The load of the plug-in, where it names one ([`crate::load`]).
    load: Option<load::State>,
    /// What units see and use in part.
    lists: Lists,
    /// What the plug-in read before this pass and answers from, each with its answer then, or `None` where that is not
    /// known because it changed since ([`Engine::made_anew`]).
    loaded: Vec<Loaded>,
    /// Where each of these asks.
    loaded_at: Places,
    /// The number of the looks with which that was noted, where they were kept.
    loaded_with: Option<u64>,
    /// Whether a unit waits to be started, so that no look from before a write serves on ([`World::puts`]).
    runs: bool,
    /// Why each of these units has to run that has a result by its record ([`Engine::is_decided_again`]).
    not_given: BTreeMap<String, Why>,
    /// The units that were to be kept, and of which an output was not in its place any more as they were given out.
    moved_on: BTreeSet<String>,
    /// Whether an answer turned out to be another one than the looks gave that served on after an output was put back
    /// ([`Engine::confirm_looks`]), so that something was decided with an old one.
    is_doubted: bool,
    /// Whether that was so once in this run: from then on no look serves on after a write.
    is_careful: bool,
    /// Whether another run worked in this project beside this one ([`Engine::look_again`]).
    is_beside: bool,
    /// Whether an output of a settled unit was gone or another one then.
    is_old: bool,
    /// Whether an output of somebody went in this run with what a result had left ([`Engine::look_after`]).
    lost_an_output: bool,
    /// Whether [`Engine::look_back`] was called.
    looks_back: bool,
    /// How often it had all units of this run decided once more.
    looked_back: usize,
    /// When each unit that ran in this run had ended: what it says that it made or wrote was there before.
    ended_by: HashMap<String, SystemTime>,
    /// What each unit that ran in this run wrote first where no output of it is ([`Ran::touched`]). `None` where nobody said
    /// when the run began ([`Engine::begin_run`]).
    wrote_first: Option<HashMap<String, PathBuf>>,
    /// Where the engine put back an output of a unit in this run, by each path of it without a link on the way: of which units
    /// and when ([`Engine::note_put`]).
    put_in_run: BTreeMap<PathBuf, Vec<(String, SystemTime)>>,
    /// The units that failed in this run and do not start again in it ([`Engine::ran_already`]).
    stay_failed: BTreeSet<String>,
    /// How often each unit was started in this run: the one count, whatever sent the unit back and however it ended. What was
    /// asked for and did not run is no start ([`STARTS`]).
    starts: HashMap<String, usize>,
    /// The units that stay failed in this run, whatever is decided about them ([`Engine::stays_failed_now`]).
    stay: BTreeSet<String>,
    /// The units of which this run said that the next one decides them, since something changed after all had been decided once
    /// more ([`Engine::tell_left`]).
    told_old: BTreeSet<String>,
    /// The units that stay as they ended for this run ([`Engine::later`]), by what was decided of each last.
    later: BTreeMap<String, Later>,
    /// The most earlier runs that a unit of this run rests on ([`Unit::carry_runs`]).
    most_runs: usize,
    /// What the units changed that run at the same time ([`Ran::own`]).
    races: Races,
    /// The units of this run whose records are not used, because another unit changed what they looked at.
    struck: BTreeSet<String>,
    /// With whom each unit that runs in this run raced, in this run and by its last record ([`Gap::Raced`]).
    raced: HashMap<String, BTreeSet<String>>,
    /// The digests that recorders read in this run, shared with a plug-in that asks ([`Plugin::read_in_run`]). `None` for
    /// one that does not: then the engine keeps no such list.
    read_in_run: Option<ReadInRun>,
    /// The word for a person where nothing runs and this computes on for long ([`Engine::says_alone_after`]).
    pub(crate) alone: Alone,
    /// How long a unit is held back behind one that runs only because its record read where that one writes
    /// ([`Engine::holds_for`]).
    pub(crate) hold: crate::hold::Times,
}

/// What the next run does with a unit that ran in this one and stays as it ended, though something is wrong with its record.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Later {
    /// What is wrong with it.
    pub why: Why,
    /// Whether the next run starts the unit. Else an earlier result of it holds, and the next run puts that back.
    pub starts: bool,
    /// What is known of the change behind that.
    pub news: News,
}

/// That a unit wrote where a settled unit has an output, and does not have one there itself ([`Engine::take_wrote_over`]).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct WroteOver {
    /// The unit that wrote.
    pub writer: String,
    /// The unit whose output is there.
    pub owner: String,
    /// Where it wrote, below the root of the project where it is in that.
    pub path: String,
}

/// When something became another thing than a unit found there that ran.
#[derive(Clone, Copy, PartialEq, Eq)]
enum When {
    /// Before the unit ended.
    Meanwhile,
    /// After that, as far as anybody can tell.
    After,
}

/// The moment that a run named for its look at something ([`Asked::AsOf`]).
struct AsOf {
    at: Moment,
    /// Whether the unit was decided before it, with all looks that this took.
    is_seen: bool,
    /// Whether the run wrote there.
    wrote: bool,
}

/// How often a unit can start in one run as long as its result may be used: once, and once more where an output of another unit
/// that it read is another one now ([`Engine::ran_already`]). For more than that it is not decided to run: it stays as it ended,
/// and the run says that the next one starts it.
const STARTS: usize = 2;

/// How often a unit can start in one run at all. It starts more often than [`STARTS`] where its result of this run can't be used: it
/// was withdrawn, no result may be used, it can't be put back, or the load on which its other results rest does not hold. Each of
/// these comes from outside of the unit and can come again, so only the number counts, whatever the reason is. Without a limit a run
/// could go on for ever. This is three times the most that was seen in random projects, which was six. Nobody proved that it is
/// enough for each run that would come to rest.
const MOST_STARTS: usize = 18;

/// What the units that are put back together share ([`Engine::placing`]).
struct Round<'r> {
    /// The directories that are made writable before.
    writable: &'r mut BTreeSet<PathBuf>,
    /// What other results left, of which some goes before.
    left: &'r Leftovers,
    /// Whether an object that the host promised counts as there ([`Store::promise`]).
    or_promised: bool,
    /// What becomes of them right after this.
    what: For<'r>,
}

/// Where an output at this path lands once these links, each by its place and its text, are back in their places: below the
/// innermost of them in which it lies, where that link leads, and so on. A link that is its own way does not end: there the
/// path stays as it is after a few of them, as the system gives up too.
fn lands(at: &Path, links: &[(PathBuf, PathBuf)]) -> PathBuf {
    let mut at = at.to_owned();
    for _ in 0..8 {
        let is_behind = |(link, _): &&(PathBuf, PathBuf)| at != *link && at.starts_with(link);
        let Some((link, to)) = links.iter().filter(is_behind).max_by_key(|(link, _)| link.components().count()) else {
            break;
        };
        let rest = at.strip_prefix(link).unwrap_or(Path::new(""));
        at = link.parent().unwrap_or(link).join(to).join(rest);
    }
    at
}

/// Whether this is a directory in which nothing is but directories of which that holds too.
fn has_no_file(dir: &Path) -> bool {
    let is_one = |entry: std::io::Result<fs::DirEntry>| {
        entry.is_ok_and(|entry| entry.file_type().is_ok_and(|kind| kind.is_dir()) && has_no_file(&entry.path()))
    };
    fs::symlink_metadata(dir).is_ok_and(|there| there.is_dir())
        && fs::read_dir(dir).is_ok_and(|mut all| all.all(is_one))
}

/// The names of a project by the key under which its results have them ([`Engine::own_first`]), each with its end.
pub type OwnNames = BTreeMap<String, BTreeMap<String, Option<u64>>>;

/// Gives the paths that units read and none makes ([`Engine::has_inputs_of`]).
pub type SaysInputs<'a> = Box<dyn Fn() -> Result<Vec<Below>> + 'a>;

/// What a plug-in says that read the whole project ([`Engine::has_only`]).
#[derive(Clone, Debug, Default)]
pub struct AllUnits {
    /// The names of all units of the project, also of those for which this run does not ask.
    pub units: BTreeSet<String>,
    /// What units read and none makes: files, and directories with all that is in them. What is there is somebody's, whoever made it
    /// once.
    pub inputs: Vec<Below>,
}

/// A unit about which a decision was made.
struct Held {
    asker: Option<AskerNo>,
    standpoint: Option<NoteNo>,
    asks: Asks,
    before: Vec<NoteNo>,
    /// What it sees and may use in part.
    sight: Sight,
    /// What earlier runs asked, with the answer of now, where its own run may not ask it: how many runs ago, and the note
    /// ([`Unit::carry_runs`]). The latest first.
    carried: Vec<(usize, NoteNo)>,
    /// What the engine found for the questions of the newest record that it answers itself.
    seen: Map<QuestionNo, Answer>,
    /// A time after each look that gave these. The looks can have begun long before, for another unit.
    seen_by: SystemTime,
    /// The stamp of the file of each answer of [`Held::seen`] and of each that is known before it runs, and the most links that
    /// it was seen with, from the look before it runs, with that answer ([`Engine::stamps_of`]).
    stamps: Map<QuestionNo, (world::Stamp, u64, Answer)>,
    at: Moment,
    turn: u64,
    number: u64,
    kept: Option<(Observer, BTreeMap<String, Kept>)>,
    /// Whether [`Engine::hold`] said to restore it.
    is_put_back: bool,
    record: Option<Rc<Record>>,
    again: Option<Record>,
    /// Whether the record on which it holds rests on the load of the project ([`Engine::rests_on_the_load`]).
    on_load: bool,
    /// Whether it ended since it was decided that it runs.
    ended: bool,
    /// Whether something that it asked for changed while it ran, so that nobody knows what it saw.
    moved: bool,
    /// The first question of that whose answer the unit did not change itself, as far as it says.
    meanwhile: Option<Question>,
    /// What it says of its own changes.
    own: Own,
    /// How many answers the recorder saw it get. They are the first of those that the engine has beside its own word.
    recorded: usize,
}

/// Whether this first list of a record has each of these answers to what is known of its unit before it runs. They stand first in
/// it, in their order, but for those that its run set itself ([`Ran::sets`]), as what a forced run was sent: these stand further
/// on.
fn has_known(list: &Notes, before: &[NoteNo]) -> bool {
    let mut at = 0;
    before.iter().all(|note| {
        let is_next = list.get(at) == Some(note);
        at += usize::from(is_next);
        is_next || list[at..].contains(note)
    })
}

/// How many results of a unit are picked, one after the other, before all count at once ([`Engine::pick`]). One serves a unit
/// that holds, also by an older result where a file was set back. The second one serves it where an answer of the plug-in was.
const PICKS: usize = 2;

/// What speaks against the picked results of a unit: the questions to which such a result has another answer than was found in
/// its turn, with that answer. A result that has another one there too is not picked.
type Against = HashMap<QuestionNo, Answer>;

/// What [`Engine::decide`] finds.
enum Decided {
    /// The verdict, with the record that holds.
    Is(Verdict, Option<Rc<Record>>),
    /// The picked record ([`Candidate::only`]) does not hold, and by which of its answers. Where it is none of them, all records
    /// of the unit are compared in the same turn.
    PickedFails(Option<NoteNo>),
}

/// A unit about which a decision is made.
struct Candidate<'u> {
    unit: &'u str,
    asker: Option<AskerNo>,
    asks: Asks,
    before: Vec<NoteNo>,
    standpoint: Option<NoteNo>,
    /// What it sees now and may use in part.
    sight: Sight,
    /// Each with why it may not be used, whatever is found today.
    records: Vec<(Rc<Record>, Option<Excluded>)>,
    /// The one of these that its run in this run made ([`Engine::ran_already`]).
    own: Option<Rc<Record>>,
    /// That record as it is, with why it may not be used, whatever is found today. The next run decides by it.
    ran: Option<(Rc<Record>, Option<Excluded>)>,
    /// [`Unit::carry_runs`].
    carry_runs: usize,
    /// The place of the only one of its records that is looked at ([`Engine::pick`]), or `None` where all are.
    only: Option<usize>,
}

impl Candidate<'_> {
    /// Whether its run in this run made this record ([`Engine::ran_already`]).
    fn is_own(&self, record: &Rc<Record>) -> bool {
        self.own.as_ref().is_some_and(|own| Rc::ptr_eq(own, record))
    }

    /// The same unit as the next run meets it, where it ran in this run: with the record of that as it is, and the older ones
    /// or none beside it.
    fn in_the_next_run(&self, with_older: bool) -> Option<Self> {
        let ran = self.ran.as_ref()?;
        let one = |one: &(Rc<Record>, Option<Excluded>)| if self.is_own(&one.0) { ran.clone() } else { one.clone() };
        let records = self.records.iter().filter(|(record, _)| with_older || self.is_own(record)).map(one).collect();
        let (asks, before, sight) = (self.asks.clone(), self.before.clone(), self.sight.clone());
        Some(Self { asks, before, sight, records, own: None, ran: None, only: None, ..*self })
    }

    /// Those of its records that are looked at, the newest first: each that may be used, or the one that was picked.
    fn looked_at(&self) -> impl Iterator<Item = &Rc<Record>> {
        let is_one = |place: usize| self.only.is_none_or(|only| only == place);
        let usable = self.records.iter().enumerate().filter(move |(place, one)| one.1.is_none() && is_one(*place));
        usable.map(|(_, (record, _))| record)
    }

    /// The place of the first of its records from this place on that may be used.
    fn usable_from(&self, place: usize) -> Option<usize> {
        self.records.iter().skip(place).position(|(_, excluded)| excluded.is_none()).map(|after| place + after)
    }

    /// Whether its asker sees what it saw when this record was made.
    fn sees_the_same(&self, record: &Record) -> bool {
        self.asker.is_some() && self.standpoint.is_some() && self.standpoint == record.standpoint
    }
}

/// Something that a unit asked, as far as it is known before the end of its run.
#[derive(Clone, Copy)]
enum Told {
    Note(NoteNo),
    /// With the moment that the plug-in named, and whether the run wrote there ([`Asked::AsOf`]).
    Alone(QuestionNo, Option<(u64, bool)>),
}

/// A shared list by its name and the files that a unit used only in part: its notes without those files, the questions in it
/// that the engine answered itself, and the places that it names.
type SharedLists = HashMap<(String, Vec<InPart>), (Notes, Vec<NoteNo>, BTreeSet<String>)>;

/// Nothing where the outputs of a unit are in their places, why it has to run, or why it can do neither.
pub type Placed = std::result::Result<Option<Why>, Unplaced>;

/// A unit that ended: how, its outputs, and what the engine itself saw of it.
type Over = (Ran, BTreeMap<String, Kept>, Vec<Asked>);

/// How many questions of an asker are asked before anybody looks at the answers. Each later part is so many times as large as
/// the one before.
const PART: usize = 64;

/// What has to be asked for the asker of one unit, in the order in which its records are compared.
struct Walk {
    asker: AskerNo,
    /// The record that is looked at, and those behind it.
    now: Compared,
    later: std::vec::IntoIter<Compared>,
}

/// The notes of a record that its asker has to answer.
struct Compared {
    notes: Vec<NoteNo>,
    /// How many of them were found to hold.
    held: usize,
    /// Behind them is one that does not hold for anybody.
    fails: bool,
}

impl Walk {
    /// `None` where nothing has to be asked.
    fn new(asker: AskerNo, records: Vec<Compared>) -> Option<Self> {
        let mut later = records.into_iter();
        let now = later.next()?;
        Self { asker, now, later }.go_on()
    }

    /// The notes that are asked next.
    fn part(&self, size: usize) -> &[NoteNo] {
        let notes = &self.now.notes[self.now.held..];
        &notes[..size.min(notes.len())]
    }

    /// Goes behind that part where it holds, and else to the next record.
    fn behind(mut self, size: usize, holds: impl FnMut(&NoteNo) -> bool) -> Option<Self> {
        let part = self.part(size);
        let count = part.len();
        if part.iter().all(holds) {
            self.now.held += count;
        } else {
            self.now = self.later.next()?;
        }
        self.go_on()
    }

    /// Goes to the record that has something left to ask. `None` where one before it holds, or where there is none.
    fn go_on(mut self) -> Option<Self> {
        while self.now.held == self.now.notes.len() {
            if !self.now.fails {
                return None;
            }
            self.now = self.later.next()?;
        }
        Some(self)
    }
}

/// What the engine heard of the units that run.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Heard {
    /// Something that counts later.
    More,
    /// A unit ended. Its record is written with those of its request.
    Ended {
        /// Its name.
        unit: String,
        /// How it ended.
        ended: Ended,
        /// How the language says that.
        word: Option<String>,
    },
    /// Every unit of this request ended.
    Done(u64),
}

/// What a note comes to today, as far as that is the same for every asker.
#[derive(Clone, Copy, PartialEq, Eq)]
enum State {
    /// No unit has it.
    NotAsked,
    /// The answer is the same.
    Holds,
    /// It is another one, or not known.
    Fails,
    /// It depends on the asker, and the answer for all is the same.
    SameForAll,
    /// It depends on the asker, and the answer for all is another one.
    Depends,
}

/// What one list of notes comes to today, for every asker.
struct Look {
    /// The place of the first note that does not hold, of those that do not depend on the asker.
    fails: Option<usize>,
    /// The places of the notes before that which do, and whether the answer for all is the same as then.
    depends: Vec<(usize, bool)>,
}

impl Look {
    fn at(list: &Notes, states: &[State]) -> Self {
        let mut depends = Vec::new();
        for (place, note) in list.iter().enumerate() {
            match states[*note as usize] {
                State::Holds => {}
                State::SameForAll => depends.push((place, true)),
                State::Depends => depends.push((place, false)),
                State::Fails | State::NotAsked => return Self { fails: Some(place), depends },
            }
        }
        Self { fails: None, depends }
    }
}

/// What an engine reads from its store before it does anything else. It rests on the store and on who makes the records,
/// and on nothing of a plug-in or of a project, so whoever makes an engine can read it while this process waits for
/// something that the engine does not need, such as a language loading its project.
pub struct Ready {
    maker: Maker,
    today: Today,
    stamps: Stamps,
}

/// Which asker asks for a unit, where that is known.
fn asker_of(held: &HashMap<String, Held>) -> impl Fn(&str) -> Option<AskerNo> {
    move |unit| held.get(unit).and_then(|held| held.asker)
}

impl Ready {
    /// Reads it. `maker` has to be the maker of the engine that takes it, with the plug-in and the version that the
    /// engine will have: a layer holds only for those. [`Engine::with`] reads it again itself where they differ.
    pub fn of(store: &mut Store, maker: Maker) -> Result<Self> {
        let _span = profile::Span::new(profile::Class::Open);
        store.serve(&maker);
        let today = Today::open(store, &maker)?;
        let stamps = store.stamps()?;
        Ok(Self { maker, today, stamps })
    }
}

impl<'a> Engine<'a> {
    /// `maker` says who runs this engine; its plug-in and version are those of `plugin`, where there is one.
    pub fn new(world: World, store: Store, plugin: Option<&'a mut dyn Plugin>, maker: Maker) -> Result<Self> {
        Self::opened(world, store, plugin, maker, None)
    }

    /// The same, with what [`Ready::of`] read from the store before the engine was made. Where that was read for another
    /// maker than this engine has, it is read again here.
    pub fn with(
        world: World,
        store: Store,
        plugin: Option<&'a mut dyn Plugin>,
        maker: Maker,
        ready: Ready,
    ) -> Result<Self> {
        Self::opened(world, store, plugin, maker, Some(ready))
    }

    fn opened(
        mut world: World,
        mut store: Store,
        mut plugin: Option<&'a mut dyn Plugin>,
        mut maker: Maker,
        ready: Option<Ready>,
    ) -> Result<Self> {
        let _span = profile::Span::new(profile::Class::Open);
        if let Some(plugin) = &mut plugin {
            maker.plugin = plugin.name().to_owned();
            maker.version = plugin.version().to_owned();
            world.name_places(plugin.places())?;
            plugin.clock(&Clock::new(store.clock_dir(), world.places().clone()));
        }
        world.hide_with(|| store.key())?;
        crate::start::try_in(store.clock_dir());
        let ready = match ready {
            Some(ready) if ready.maker == maker => ready,
            _ => Ready::of(&mut store, maker.clone())?,
        };
        let abilities = plugin.as_ref().map_or_else(Vec::new, |plugin| plugin.abilities());
        let abilities = Abilities::new(abilities, crate::start::RECORDER_HEARS)?;
        abilities.note(&mut maker);
        let Ready { today, stamps, .. } = ready;
        world.remember(stamps);
        store.clean(world.root())?;
        let read_in_run = plugin.as_deref_mut().filter(|plugin| plugin.asks_read_in_run()).map(|plugin| {
            let read = ReadInRun::default();
            plugin.read_in_run(read.clone());
            read
        });
        Ok(Self {
            world,
            store,
            plugin,
            maker: Rc::new(maker),
            abilities,
            once_more: BTreeMap::new(),
            today,
            given: Vec::new(),
            held: HashMap::new(),
            settled: HashMap::new(),
            settled_since: Vec::new(),
            made_otherwise: HashSet::new(),
            made: Makers::default(),
            gone: Makers::default(),
            touched: Makers::default(),
            touched_by: BTreeMap::new(),
            only_made_by: BTreeMap::new(),
            wrote_over: Vec::new(),
            turn: 0,
            forced: BTreeSet::new(),
            forces_all: false,
            take_over: BTreeMap::new(),
            taking: BTreeMap::new(),
            takes: BTreeMap::new(),
            taken: BTreeMap::new(),
            finding: BTreeMap::new(),
            out: BTreeMap::new(),
            restored: BTreeMap::new(),
            back: back::Back::default(),
            left: HashMap::new(),
            left_told: BTreeSet::new(),
            had: RefCell::default(),
            refused: BTreeSet::new(),
            gone_units: BTreeSet::new(),
            cleared: BTreeSet::new(),
            own: OwnNames::new(),
            missing: BTreeSet::new(),
            inputs: OnceCell::new(),
            says_inputs: None,
            no_inputs: RefCell::default(),
            changed: BTreeMap::new(),
            by_place: HashSet::new(),
            doubted: BTreeMap::new(),
            doubted_dirs: BTreeMap::new(),
            as_is: BTreeSet::new(),
            open: HashMap::new(),
            next: 0,
            facts: Vec::new(),
            shared: HashMap::new(),
            ran: HashMap::new(),
            pending: Vec::new(),
            ended_requests: Vec::new(),
            pending_since: Instant::now(),
            pending_at: None,
            vouched_in: Duration::ZERO,
            states: Vec::new(),
            states_of: None,
            reads: Reads::default(),
            part: PART,
            clocks: BTreeMap::new(),
            waits: Cell::new(0),
            made_now: HashMap::new(),
            made_in_run: HashMap::new(),
            disturbed: BTreeMap::new(),
            was_disturbed: HashSet::new(),
            starts_anew: HashSet::new(),
            listed: BTreeMap::new(),
            leaves: HashMap::new(),
            named: RefCell::new(Vec::new()),
            load: None,
            lists: Lists::default(),
            loaded: Vec::new(),
            loaded_at: Places::default(),
            loaded_with: None,
            runs: false,
            not_given: BTreeMap::new(),
            moved_on: BTreeSet::new(),
            is_doubted: false,
            is_careful: false,
            is_beside: false,
            is_old: false,
            lost_an_output: false,
            looks_back: false,
            looked_back: 0,
            ended_by: HashMap::new(),
            wrote_first: None,
            put_in_run: BTreeMap::new(),
            stay_failed: BTreeSet::new(),
            starts: HashMap::new(),
            stay: BTreeSet::new(),
            told_old: BTreeSet::new(),
            later: BTreeMap::new(),
            most_runs: 0,
            races: Races::default(),
            struck: BTreeSet::new(),
            raced: HashMap::new(),
            read_in_run,
            alone: Alone::default(),
            hold: crate::hold::Times::of_rule(),
        })
    }

    /// The store.
    pub fn store(&self) -> &Store {
        &self.store
    }

    /// How many times a record was compared with what its unit sees now in part.
    pub fn results_compared(&self) -> usize {
        self.lists.results_compared
    }

    /// How many lists of what a run saw in part were taken in from the store ([`crate::views`]).
    pub fn lists_taken_in(&self) -> usize {
        self.lists.taken_in()
    }

    /// What the layers did.
    pub fn counts(&self) -> Counts {
        self.today.counts
    }

    /// Asks each asker for so many answers before it looks at them, and for more only while none of them differs.
    pub fn ask_first(&mut self, count: usize) {
        self.part = count.max(1);
    }

    /// Keeps the digests that were worked out here, where any was, after a look that runs nothing. A copy of a project has
    /// other times, and maybe nobody ever runs anything there: its content is then read once, and not at each look. A store in
    /// which this can not be written serves as before, and the next one works them out again.
    pub fn keep_digests(&self) {
        self.take_named();
        let _ = self.store.keep_checked();
        if self.world.learned() {
            let _ = self.store.keep_stamps(&self.world.seen());
        }
    }

    /// Takes each name that the store made itself since this was asked last as no change of what was known of its file:
    /// what was found out about the file with the stamp before it holds with the stamp after it ([`World::named`]). The
    /// plug-in hears of each later ([`Engine::tell_named`]).
    fn take_named(&self) {
        for (path, before, after) in self.store.named() {
            self.world.named(&before, &after);
            self.named.borrow_mut().push(OwnName { path, before, after });
        }
    }

    /// Tells the plug-in of each name that the store made itself since it heard of them last ([`Plugin::named`]).
    fn tell_named(&mut self) -> Result<()> {
        self.take_named();
        let names = std::mem::take(self.named.get_mut());
        match self.plugin.as_deref_mut() {
            Some(plugin) if !names.is_empty() => plugin.named(names),
            _ => Ok(()),
        }
    }

    /// Writes what is not written yet: records, and the layers.
    pub fn close(&mut self) -> Result<()> {
        let _span = profile::Span::new(profile::Class::Give);
        self.flush()?;
        self.close_lists()?;
        self.store.keep_uses()?;
        // It only saves reads, so a run does not fail where it can not be written.
        let _ = self.store.keep_checked();
        self.tell_named()?;
        // Else the store has the same ones.
        if self.world.learned() {
            self.store.keep_stamps(&self.world.seen())?;
        }
        self.today.close(&self.store, &self.maker)
    }

    /// For each unit that makes others, the text that the plug-in gave beside the answer to which units those are.
    pub fn lines(&self) -> Vec<(String, String)> {
        let facts = &self.store.facts;
        let line = |(of, (answer, _)): (&Option<String>, &(Answer, Rc<[Unit]>))| {
            let of = of.as_ref()?;
            let question = facts.questions.find(&Question::Units(Some(of.clone())))?;
            Some((of.clone(), facts.text(question, answer)?.clone()))
        };
        self.listed.iter().filter_map(line).collect()
    }

    /// The store, once the engine is done.
    pub fn into_store(self) -> Store {
        self.store
    }

    /// Starts the load program, at the start of the run. Where it does not start, no keep may rest on the load in this run.
    /// Until the program ends, the answer to the load is one of this run alone, and no layer that rests on it is kept for
    /// another run ([`Today::close`]).
    pub fn begin_load(&mut self, load: &Load, starts: load::Starts) -> Result<()> {
        let (began, answer) = (self.now()?, self.answer_to_the_load());
        let (program, refused) = match starts(self.stamps()) {
            Ok(program) => (Some(program), None),
            Err(why) => {
                crate::aside::tell(&format!("load: nothing that rests on it is kept: it did not start: {why}"));
                (None, Some(format!("it did not start: {why}")))
            }
        };
        self.load = Some(load::State { load: load.clone(), answer, program, began, starts, again: 0, refused });
        Ok(())
    }

    /// Notes how that is now which the plug-in read before this run and answers from ([`Plugin::loaded`]).
    pub fn note_loaded(&mut self) -> Result<()> {
        let Some((then, at, questions)) = self.plugin.as_deref().and_then(Plugin::loaded) else { return Ok(()) };
        let first = |(question, was): (Question, Option<Answer>)| {
            let first = self.world.answer(&question);
            (question, was, first)
        };
        let loaded = self.as_read(then, at, questions)?.into_iter().map(first).collect();
        self.set_loaded(loaded);
        self.loaded_with = self.world.looks_number();
        Ok(())
    }

    /// The answer to each of these questions as somebody read it who began at this moment, or `None` where it can have
    /// changed since.
    pub fn as_read(
        &self,
        then: Instant,
        at: SystemTime,
        questions: Vec<Question>,
    ) -> Result<Vec<(Question, Option<Answer>)>> {
        let since = self.begin_looks()?.back_to(then, at);
        // Each answer is read before anybody asks whether it changed: a write between a look and the read is in the answer, and only
        // a look from after the read shows it ([`World::since`]). All are read first, so that one look at a directory serves all.
        let read = |question: Question| (self.world.answer(&question), question);
        let read: Vec<_> = questions.into_iter().map(read).collect();
        let as_read = |(answer, question): (Option<Answer>, Question)| {
            let is_same = self.world.since(&question, since, false) == Since::Same;
            (question, answer.filter(|_| is_same))
        };
        Ok(read.into_iter().map(as_read).collect())
    }

    /// Whether each of these questions still has this answer.
    pub fn are_as<'f>(&self, facts: impl IntoIterator<Item = &'f (Question, Answer)>) -> Result<bool> {
        self.begin_looks()?;
        Ok(facts.into_iter().all(|(question, was)| self.world.answer(question).is_some_and(|now| holds(was, &now))))
    }

    /// A unit of this pass that may have another answer than the one there now for a path that goes up by `..`, with that path.
    /// While a directory before the `..` is not there, the path leads nowhere, and a unit that puts something into that
    /// directory makes it lead somewhere: the answer "nothing" rests on all that is below that directory. A unit of this pass
    /// can have done that after the answer was found, also the unit itself, or the engine where it put an output back. Each
    /// such unit is decided once more in another pass: the directory is there then ([`crate::drive`]). Only a pass in which
    /// something was written can have made it, so nothing is looked at where none was, nor where no question has such a path.
    pub fn went_up_early<'u>(&mut self, wrote: bool, units: impl Iterator<Item = &'u str>) -> Option<(String, String)> {
        if !wrote {
            return None;
        }
        let facts = &self.store.facts;
        let goes_up = |question: &Question| {
            let (Question::File(path)
            | Question::Link(path)
            | Question::Dir(path)
            | Question::DirWithout(path, _)
            | Question::OthersIn(path, _)
            | Question::May(path, _)
            | Question::Tree(path)) = question
            else {
                return None;
            };
            let is_up = |part| part == std::path::Component::ParentDir;
            (path.contains("..") && std::path::Path::new(path).components().any(is_up)).then(|| path.clone())
        };
        let up = (0u32..).zip(facts.questions.all());
        let up: Map<QuestionNo, String> = up.filter_map(|(number, one)| Some((number, goes_up(one)?))).collect();
        if up.is_empty() {
            return None;
        }
        // The looks of the pass are forgotten first: what is there now is asked, not what was there before the pass wrote.
        // Many units ask for the same path, so each question is looked at once in this call and its answer serves all of
        // them. Whether the unit ran while the path changed is asked from its own moment, so that stays one look for each.
        self.world.moved();
        let mut now_of: Map<QuestionNo, Option<Answer>> = Map::default();
        // One that ran and stays has its word already: the next run starts it.
        for unit in units.filter(|unit| !self.later.contains_key(*unit)) {
            let Some(record) = self.used(unit).or_else(|| self.of_last(unit).cloned()) else { continue };
            let held = self.held.get(unit);
            // What it saw when it was decided, and where it ran, what it saw then can be what it was or what it is now.
            let asked = record.notes.iter().flat_map(|list| list.iter()).map(|note| {
                let note = facts.notes.get(*note);
                (note, held.and_then(|held| held.seen.get(&note.question)))
            });
            // What it sees in part is in no question of its record.
            let in_part = held.into_iter().flat_map(|held| &held.sight.loose).map(|note| {
                let note = facts.notes.get(*note);
                (note, Some(&note.answer))
            });
            for (note, seen) in asked.chain(in_part) {
                let Some(path) = up.get(&note.question) else { continue };
                let question = facts.questions.get(note.question);
                let now = &*now_of.entry(note.question).or_insert_with(|| self.world.answer(question));
                let ran_unseen = held.is_some_and(|held| {
                    held.ended && seen.is_none() && self.world.since(question, held.at, false) != Since::Same
                });
                if ran_unseen
                    || now.as_ref() != Some(&note.answer)
                    || seen.is_some_and(|seen| now.as_ref() != Some(seen))
                {
                    return Some((unit.to_owned(), path.clone()));
                }
            }
        }
        None
    }

    /// Has a run in which something ran or was put back look once more at all that it had looked at, and decide all once more
    /// where something else is there and no unit said that it wrote there ([`Engine::saw_another`]). A host that does not call
    /// this has the next run decide that. It is for a host whose units write where they do not say so: an edit of the user during
    /// the run looks the same. A unit that ran already stays as it is all the same, as in every run ([`Engine::ran_already`]).
    pub fn look_back(&mut self) {
        self.looks_back = true;
    }

    /// Where units of a run ended, nothing runs any more and the engine still computes after this time, it says so once, with
    /// how many units have their end and what it is doing. That is ten seconds where nobody says another time.
    pub fn says_alone_after(&mut self, long: Duration) {
        self.alone.after(long);
    }

    /// Holds a unit back behind one that runs, only because its record read where that one writes, for these times and not
    /// for those of the rule ([`crate::hold`]): for a test, which shortens them.
    pub fn holds_for(&mut self, times: crate::hold::Times) {
        self.hold = times;
    }

    /// How long the newest record of this unit says that its run took. `None` where it has none.
    pub fn took(&self, unit: &str) -> Option<Duration> {
        self.results(unit).next().map(|record| Duration::from_millis(record.took_ms))
    }

    /// Begins a run: no unit ran in it yet.
    pub(crate) fn begin_run(&mut self) {
        self.looked_back = 0;
        self.ended_by.clear();
        self.starts.clear();
        self.made_in_run.clear();
        self.stay.clear();
        self.told_old.clear();
        self.made_otherwise.clear();
        self.later.clear();
        self.once_more.clear();
        self.disturbed.clear();
        self.was_disturbed.clear();
        self.starts_anew.clear();
        self.lists.begin_run();
        self.struck.clear();
        self.raced.clear();
        self.wrote_first = Some(HashMap::new());
        self.put_in_run.clear();
        if let Some(read) = &self.read_in_run {
            *read.lock().unwrap_or_else(PoisonError::into_inner) = Stamps::default();
        }
    }

    /// Ends the run, and says once of each unit that ran in it and stays, though its record is not used, what the next run does
    /// with it: to the plug-in, where it takes that ([`Plugin::starts_next_run`]), or as a line. What is decided after this is
    /// decided as in a run of its own.
    pub(crate) fn end_run(&mut self) -> Result<()> {
        self.alone.end();
        self.wrote_first = None;
        for (lacks, count) in std::mem::take(&mut self.once_more) {
            let units = if count == 1 { "1 unit" } else { &format!("{count} units") };
            crate::aside::tell(&format!("{units} started once more: {lacks}"));
        }
        let starts = self.later.iter().filter(|(_, later)| later.starts);
        let starts: Vec<StartsLater> = starts
            .map(|(unit, Later { why, news, .. })| StartsLater {
                unit: unit.clone(),
                why: why.clone(),
                news: news.clone(),
            })
            .collect();
        let is_told = match self.plugin.as_deref_mut() {
            Some(plugin) if !starts.is_empty() => plugin.starts_next_run(&starts)?,
            _ => false,
        };
        for (unit, later) in self.later.iter().filter(|(_, later)| !(later.starts && is_told)) {
            let starts = self.starts.get(unit).filter(|_| self.had_all_starts(unit));
            let last = starts.map(|starts| (*starts, !self.stay_failed.contains(unit)));
            if let Some(line) = crate::say::later(later, self.starts.contains_key(unit), last) {
                crate::aside::tell(&format!("{unit}: {line}"));
            }
        }
        let old = self.out_of_date();
        if old.is_empty() {
            return Ok(());
        }
        let is_told = self.plugin.as_deref_mut().map_or(Ok(false), |plugin| plugin.out_of_date(&old))?;
        if !is_told {
            crate::aside::tell(&crate::say::out_of_date(&old));
        }
        Ok(())
    }

    /// The units that ran in this run and whose results may be out of date as it ends ([`Plugin::out_of_date`]). Only one that
    /// raced, or with whose record something is wrong, can be one: what each other one read was written before it was decided.
    /// Of those, one that read what is there now is right all the same. But where the engine looked only after the unit ended,
    /// it found what is there now, and the unit can have read what was there before: its record says of which path that is so.
    fn out_of_date(&self) -> Vec<OutOfDate> {
        let units: BTreeSet<&String> = self.struck.iter().chain(self.later.keys()).collect();
        let mut all = Vec::new();
        if units.is_empty() {
            return all;
        }
        // What another unit wrote was there when that one ended, and no look from before that is kept.
        let (facts, mut ways) = (&self.store.facts, Ways::new(&self.world));
        for unit in units {
            let Some(record) = self.of_own_run(unit).filter(|record| record.ended == Ended::Done) else { continue };
            // Not what only an earlier run of it asked.
            let itself = record.notes.len() - record.carried.len();
            // The path of which nobody knows what it read there, and who changed that where the record says it.
            let doubt = match &record.complete {
                Complete::No(missing) => match &*missing.gap {
                    Gap::Changed { question, .. } => path_of(question).map(|path| (path, None)),
                    Gap::Raced { path, unit, .. } => Some((path.as_str(), Some(unit))),
                    _ => None,
                },
                _ => None,
            };
            let mut paths: Vec<(&str, String)> = Vec::new();
            for note in record.notes[..itself].iter().flat_map(|list| list.iter()) {
                let Note { question, answer, .. } = facts.notes.get(*note);
                let question = facts.questions.get(*question);
                let Some(path) = path_of(question).filter(|path| paths.iter().all(|(one, _)| one != path)) else {
                    continue;
                };
                let Some(at) = ways.of(question) else { continue };
                let writes = |makers: &Makers| {
                    at.places().find_map(|(place, _)| {
                        makers.around(place).into_iter().find(|one| *one != unit.as_str()).map(str::to_owned)
                    })
                };
                let doubt = doubt.filter(|(one, _)| *one == path);
                let by = doubt.and_then(|(_, by)| by.cloned());
                let by =
                    by.or_else(|| writes(&self.made)).or_else(|| writes(&self.touched)).or_else(|| writes(&self.gone));
                if let Some(by) = by.filter(|_| doubt.is_some() || self.world.answer(question).as_ref() != Some(answer))
                {
                    paths.push((path, by));
                }
            }
            let more = paths.len().saturating_sub(1);
            let first = paths.into_iter().next();
            all.extend(first.map(|(path, by)| OutOfDate { unit: unit.clone(), path: path.to_owned(), by, more }));
        }
        all
    }

    /// Lets each unit start again that the plug-in said was disturbed ([`Plugin::disturbed`]) as its last record was written.
    /// Whether there is one. An error where one of them did so before in this run: it ends with something that nobody vouches for.
    pub(crate) fn starts_disturbed(&mut self) -> Result<bool> {
        let disturbed = std::mem::take(&mut self.disturbed);
        if let Some((unit, why)) = disturbed.iter().find(|(unit, _)| self.was_disturbed.contains(*unit)) {
            let again = "for the second time in this run, and its result is not used: run it once more";
            return Err(Error::new(format!("{unit}: {why}, {again}")));
        }
        let is_one = !disturbed.is_empty();
        for unit in disturbed.into_keys() {
            self.was_disturbed.insert(unit.clone());
            self.starts_anew.insert(unit);
        }
        Ok(is_one)
    }

    /// Begins a pass of a run ([`Engine::look_back`]).
    pub(crate) fn begin_pass(&mut self) {
        self.stay_failed.clear();
        if self.looks_back {
            self.world.keep_all();
        }
    }

    /// A path at which this run looked and something else is now, or was in between, while no unit that ended after the look
    /// says that it made or wrote anything there. A unit can write where it does not say so: compile-time code of a language
    /// that renames a file, or a program that it runs. Whoever read there before that was decided, or ran, on what was there
    /// before, and nothing else shows it before the next run. An edit of somebody else during the run is seen too. `None`
    /// where nobody asked for it.
    ///
    /// What a unit says that it wrote is no news: whoever read there before that unit ended was decided again
    /// ([`Engine::sees_another`]). It says nothing of what came there later.
    pub fn saw_another(&mut self) -> Option<PathBuf> {
        if !self.looks_back {
            return None;
        }
        let _span = profile::Span::new(profile::Class::Confirm);
        self.moved();
        let says = |makers: &Makers, path: &Path, then: SystemTime| {
            makers.around(path).into_iter().any(|unit| self.ended_by.get(unit).is_some_and(|by| *by > then))
        };
        let is_said = |path: &Path, then| says(&self.made, path, then) || says(&self.touched, path, then);
        let another = self.ran_on_another(is_said).or_else(|| self.world.found_another(is_said));
        self.looked_back += usize::from(another.is_some());
        another
    }

    /// How often this run decided all units once more, because something else was there than what it had looked at
    /// ([`Engine::look_back`]).
    pub fn looked_back(&self) -> usize {
        self.looked_back
    }

    /// A path of which a unit that ran says that it found something else there than is there now, where that changed after the
    /// unit ended: the engine did not look there itself for a unit without a record. What changed before its end can be its
    /// own doing, which another run would do again. That is for the next run, which decides by the same record.
    fn ran_on_another(&self, is_said: impl Fn(&Path, SystemTime) -> bool) -> Option<PathBuf> {
        let facts = &self.store.facts;
        let mut is_so: Set<NoteNo> = Set::default();
        for (unit, by) in &self.ended_by {
            let (Some(held), Some(record)) = (self.held.get(unit), self.of_last(unit)) else { continue };
            let ended = by.duration_since(SystemTime::UNIX_EPOCH).ok().and_then(|by| as_of(held, by));
            for number in record.notes.iter().flat_map(|list| list.iter()) {
                if is_so.contains(number) {
                    continue;
                }
                let note = facts.notes.get(*number);
                let question = facts.questions.get(note.question);
                let Some(path) = world::path_of(question) else { continue };
                if self.is_so_still(note, question) {
                    is_so.insert(*number);
                    continue;
                }
                let path = self.world.place(path);
                if !is_said(&path, held.seen_by) && self.when(note, question, held.at, ended) == Some(When::After) {
                    return Some(path);
                }
            }
        }
        None
    }

    /// What is decided about a unit once more that ran in this run already: its record of that, whatever it may miss, also
    /// where the unit failed, with what other units make alone. So the unit starts again where an output that it read is
    /// another one now, as else this run would end with parts that do not fit each other, and for nothing else. What it did
    /// outside of its outputs is done, such as a file that it moved, and a second start would find that, which no build does
    /// that starts each unit once.
    ///
    /// Such an output can be another one before the unit ends too, and then its record says that it changed meanwhile
    /// ([`Gap::Changed`]) and has the answer of the end. Then the record stays one that is not used, where the output itself is
    /// one that came since the unit began. So it makes no difference which of the two units ends first.
    ///
    /// So it is where another unit wrote over an output of it while it ran ([`Gap::WrittenOver`]): what the record holds there
    /// can be what that one wrote, and no look can tell, as the record and the output then agree.
    ///
    /// So it is where the engine put back an output of another unit after this one was decided, at the place of what it asked
    /// about itself, above it or below it, and that is another one now ([`Engine::note_put`]). That is the engine's own write:
    /// what the plug-in or somebody else writes beside an output as the plug-in hears that it comes back counts as a part of
    /// it ([`Engine::place`]), so no look of the run names anybody else for it.
    ///
    /// So it is where the plug-in said that somebody disturbed it ([`Engine::starts_disturbed`]).
    ///
    /// For all else that is wrong with its record, from before its end or after, the unit stays as it ended, and the run says
    /// so ([`Engine::note_later`]). So it does where the unit had its second start already, as two units that read what the
    /// other makes would start each other for ever. The next run decides by the record as it is.
    fn ran_already(&mut self, unit: &str, withdrawn: &Withdrawn) -> Option<Rc<Record>> {
        let (_, record) = self.ran_in_this(unit)?;
        if self.starts_anew.contains(unit) {
            return None;
        }
        if self.forbidden(&record, withdrawn).is_some() {
            // Somebody took back what it made, or no result may be used at all, which is no fault of this run.
            return None;
        }
        let facts = &self.store.facts;
        let mut ways = Ways::new(&self.world);
        let is_theirs =
            |at: &Path| self.made.around(at).into_iter().any(|maker| maker != unit) && !self.is_written_by(unit, at);
        let is_output = |number| matches!(facts.questions.get(number), Question::Output(maker, _) if maker != unit);
        let is_at_theirs = |at: &At| at.places().any(|(place, _)| is_theirs(place));
        // Which entries a directory has says nothing of what an output holds.
        let is_of_content = |question: &Question| {
            matches!(question, Question::File(_) | Question::Link(_) | Question::May(..) | Question::Tree(_))
        };
        // What rests on the load of the project rests on what that read.
        let of_load = std::cell::OnceCell::new();
        let is_load_of_theirs = || {
            let mut read = self.loaded.iter().filter(|read| is_of_content(&read.question));
            read.any(|read| read.at.as_ref().is_some_and(is_at_theirs))
        };
        // What the engine put back for another unit after this one was decided, with all that came as it did. It counts for a
        // question that the unit asked itself, of which the engine finds whether it rests on what a result left; that is not
        // known of what an answer of the plug-in rests on, so an older record that rests on such a file could be taken.
        let decided = self.held.get(unit).map(|held| held.seen_by);
        let is_put_back_since = |at: &At| {
            decided.is_some_and(|since| at.places().any(|(place, below)| self.is_put_since(unit, place, below, since)))
        };
        let mut others_make = |number: QuestionNo, itself: bool| match facts.questions.get(number) {
            Question::Output(..) => is_output(number),
            Question::View(_) => self.lists.has(number, is_output),
            // This names no unit, so nobody can say that it is only this one.
            Question::Made(()) => true,
            Question::Load(_) => *of_load.get_or_init(is_load_of_theirs),
            question if is_of_content(question) || itself && !self.put_in_run.is_empty() => {
                ways.of(question).is_some_and(|at| {
                    is_of_content(question) && is_at_theirs(&at)
                        || itself && !self.is_written_there(unit, question) && is_put_back_since(&at)
                })
            }
            _ => false,
        };
        // An answer of the plug-in is another one with what others make where it rests on that.
        let mut grounds = self.today.layered_grounds(facts, asker_of(&self.held)(unit));
        let mut is_of_others = |note: &NoteNo| {
            let number = facts.notes.get(*note).question;
            match facts.questions.get(number) {
                Question::Own(..) => grounds.have(number, |number| others_make(number, false)),
                _ => others_make(number, true),
            }
        };
        // What changed while it ran counts where it is an output that came since the unit began. An older one is what the unit
        // read, wherever the unit itself made the path lead since.
        let is_theirs_anew = |question: &Question| {
            let Some(began) = self.held.get(unit).map(|held| held.at) else { return false };
            let is_new = |at: &Path, has_below| self.world.is_new(at, has_below, began);
            let at = Ways::new(&self.world).of(question).filter(|_| is_of_content(question));
            at.is_some_and(|at| at.places().any(|(place, has_below)| is_theirs(place) && is_new(place, has_below)))
        };
        let is_changed = match &record.complete {
            Complete::No(missing) => match &*missing.gap {
                Gap::Changed { question, .. } => is_theirs_anew(question),
                Gap::WrittenOver { .. } => true,
                _ => false,
            },
            _ => false,
        };
        let of_others = |list: &Notes| list.iter().copied().filter(&mut is_of_others).collect::<Vec<_>>().into();
        let notes = record.notes.iter().map(of_others).collect();
        let complete = if is_changed { record.complete.clone() } else { Complete::Yes };
        // Of a run whose record may miss something nobody says what of the list it used, so that is all that it saw.
        let of_list = || Some(self.lists.all_of(self.held.get(unit)?.sight.view??));
        let sees = record.sees.clone().or_else(of_list);
        // Who vouches for it is not told: the unit is one that ran.
        let observed_by = record.observed_by.or(Some(Observer::PlugIn));
        Some(Rc::new(Record { notes, sees, observed_by, complete, ..Record::clone(&record) }))
    }

    /// Whether the engine put back an output of another unit than this one after this time, at this place, above it, or below
    /// it where `below` says that what is below it counts ([`Engine::note_put`]).
    fn is_put_since(&self, unit: &str, place: &Path, below: bool, since: SystemTime) -> bool {
        let is_of_another = |puts: &Vec<(String, SystemTime)>| puts.iter().any(|(of, at)| of != unit && *at > since);
        let is_at_or_above = place.ancestors().any(|path| self.put_in_run.get(path).is_some_and(is_of_another));
        let under = self.put_in_run.range::<Path, _>((Bound::Excluded(place), Bound::Unbounded));
        is_at_or_above
            || below && under.take_while(|(path, _)| path.starts_with(place)).any(|(_, puts)| is_of_another(puts))
    }

    /// Whether this unit made or wrote what is at this path or below it, by what it said. A directory that it made says nothing of
    /// what another one makes in there.
    fn is_written_by(&self, unit: &str, at: &Path) -> bool {
        let wrote = self.touched_by.get(unit).into_iter().flatten();
        self.made.around(at).contains(&unit) || wrote.into_iter().any(|path| path.starts_with(at))
    }

    /// Whether the engine finds what this note of a unit that ran says. "Nothing" was there also for a run that could not look, and
    /// nobody can tell then whether something else is there now.
    fn is_so_still(&self, note: &Note, question: &Question) -> bool {
        let now = self.world.answer(question);
        note.answer == Answer::Absent && now == Some(Answer::Found(REFUSED.to_owned()))
            || now.is_some_and(|now| holds(&note.answer, &now))
    }

    /// When this became another thing than the note of a unit says that ran, where it did and the engine answers the question itself.
    /// The unit was decided at `began`, and `ended` is as of its end, where that is known.
    ///
    /// A run says "nothing" also of a file that is there and that it could not open the way it wanted. So where something is there,
    /// only its time shows that it came, and nobody says so where the time tells nothing, as after another entry in its directory. The
    /// next run decides by the same record all the same.
    fn when(&self, note: &Note, question: &Question, began: Moment, ended: Option<Moment>) -> Option<When> {
        if !World::answers(question) || self.is_so_still(note, question) {
            return None;
        }
        let is_known = note.answer != Answer::Absent;
        let since = |moment| self.world.since(question, moment, false);
        match ended.map_or(Since::CannotTell, since) {
            Since::Changed => Some(When::After),
            Since::CannotTell => is_known.then_some(When::After),
            Since::Same => (is_known || since(began) == Since::Changed).then_some(When::Meanwhile),
        }
    }

    /// Whether this unit says that it wrote the file or the link of this question. What it wrote right before its end has a time from
    /// which nobody can tell that it was before.
    fn is_written_there(&self, unit: &str, question: &Question) -> bool {
        matches!(question, Question::File(_) | Question::Link(_))
            && world::path_of(question).is_some_and(|path| self.is_written_by(unit, &self.world.place(path)))
    }

    /// Whether what this question asks about can be another one by what this unit did itself: an output, or what it says that it wrote
    /// or changed ([`Own::changed`]). An answer of the plug-in can be so where it rests on that.
    fn is_own_doing(&self, unit: &str, number: QuestionNo) -> bool {
        let changed = self.held.get(unit).map_or(&[][..], |held| &held.own.changed);
        let is_by_it = |number| {
            let path = world::path_of(self.store.facts.questions.get(number)).map(|path| self.world.place(path));
            path.is_some_and(|path| self.is_written_by(unit, &path) || self.is_among(changed, &path))
        };
        match self.store.facts.questions.get(number) {
            Question::Own(..) => {
                let asker = asker_of(&self.held)(unit);
                self.today.layered_grounds(&self.store.facts, asker).have(number, is_by_it)
            }
            _ => is_by_it(number),
        }
    }

    /// Whether one of these paths, as [`Own::changed`] names them, is this one, is below it, or stands for it.
    fn is_among(&self, changed: &[String], path: &Path) -> bool {
        if changed.is_empty() {
            return false;
        }
        let real = |path: &Path| path.canonicalize().ok();
        let root = real(self.world.root()).unwrap_or_else(|| self.world.root().to_owned());
        let in_its_directory = || Some(real(path.parent()?)?.join(path.file_name()?));
        let places = [in_its_directory(), real(path), Some(path.to_owned())];
        changed.iter().any(|one| {
            let (at, has_below) = (root.join(one), Own::has_below(one));
            places.iter().flatten().any(|place| at.starts_with(place) || has_below && place.starts_with(&at))
        })
    }

    /// What changed that this unit had read which ran in this run, and that is another thing now: while it ran, by somebody else, or
    /// after that. Notes that are so go into `is_so`: units share most of them.
    fn changed_for(&self, unit: &str, is_so: &mut Set<NoteNo>) -> Option<News> {
        let held = self.held.get(unit)?;
        if let Some(question) = &held.meanwhile {
            return Some(News::Meanwhile { question: question.clone() });
        }
        let (by, record) = self.ran_in_this(unit)?;
        record
            .notes
            .iter()
            .flat_map(|list| list.iter())
            .find_map(|number| self.change_of(unit, held, by, *number, is_so))
    }

    /// The same for one note of the unit, which ended at `by`.
    fn change_of(
        &self,
        unit: &str,
        held: &Held,
        by: Duration,
        number: NoteNo,
        is_so: &mut Set<NoteNo>,
    ) -> Option<News> {
        if is_so.contains(&number) {
            return None;
        }
        let note = self.store.facts.notes.get(number);
        let question = self.store.facts.questions.get(note.question);
        if !World::answers(question) || self.is_so_still(note, question) {
            is_so.insert(number);
            return None;
        }
        match self.when(note, question, held.at, as_of(held, by))? {
            When::Meanwhile if self.is_own_doing(unit, note.question) => None,
            When::Meanwhile => Some(News::Meanwhile { question: question.clone() }),
            When::After if self.is_written_there(unit, question) => None,
            // What it changed right before its end looks as if it came after that. So the time has to lie after the end itself.
            When::After if self.is_own_doing(unit, note.question) => {
                let itself = as_of(held, by + crate::clock::TICK)?;
                (self.when(note, question, held.at, Some(itself)) == Some(When::After))
                    .then(|| News::After { question: question.clone() })
            }
            When::After => Some(News::After { question: question.clone() }),
        }
    }

    /// The units that ran and of which nothing is said so far, though somebody else changed what they had read before they ended.
    /// Nobody knows then what they saw, or they saw what was there before, and they start again in this run only for what another unit
    /// makes. For a host that looks back: only the plug-in of one says where its units may write without naming it
    /// ([`Own::changed`]).
    fn changed_meanwhile(&self) -> Vec<String> {
        let mut is_so = Set::default();
        let is_told = |unit: &str| self.told_old.contains(unit) || self.later.contains_key(unit);
        let units = self.ended_by.keys().filter(|unit| self.looks_back && !is_told(unit));
        units
            .filter(|unit| matches!(self.changed_for(unit, &mut is_so), Some(News::Meanwhile { .. })))
            .cloned()
            .collect()
    }

    /// Says of each unit where something that it read changed again after all had been decided once more. This run decides no third
    /// time, and the next one does. An answer of the plug-in is not asked again for this.
    pub(crate) fn tell_left(&mut self) {
        self.moved();
        let mut left = Vec::new();
        // Each unit with a note that is so shares it with most others. For one that ran, "nothing" is so also where nobody can look.
        let (mut is_so, mut is_so_of_ran) = (Set::default(), Set::default());
        let has_news = |unit: &str| self.later.get(unit).is_some_and(|later| later.news != News::Nothing);
        // A unit whose record this run took back gets its line from `later` ([`Engine::note_struck`]), after this.
        let is_told = |unit: &str| self.told_old.contains(unit) || has_news(unit) || self.struck.contains(unit);
        let mut changed = |note: NoteNo| {
            let of = self.store.facts.notes.get(note);
            let question = self.store.facts.questions.get(of.question);
            let holds_now =
                || is_so.contains(&note) || self.world.answer(question).is_some_and(|now| holds(&of.answer, &now));
            if !World::answers(question) || holds_now() {
                is_so.insert(note);
                return None;
            }
            Some(name(question))
        };
        for (unit, held) in self.held.iter().filter(|(unit, _)| !is_told(unit)) {
            let another = match self.ran_in_this(unit) {
                Some((by, record)) => {
                    let mut notes = record.notes.iter().flat_map(|list| list.iter());
                    notes.find_map(|note| match self.change_of(unit, held, by, *note, &mut is_so_of_ran) {
                        Some(News::After { question }) => Some(name(&question)),
                        _ => None,
                    })
                }
                None => {
                    let notes = held.record.iter().flat_map(|record| record.notes.iter());
                    notes.flat_map(|list| list.iter()).find_map(|note| changed(*note))
                }
            };
            left.extend(another.map(|name| (unit.clone(), name)));
        }
        left.sort_unstable();
        for (unit, name) in left {
            let what =
                "changed after all had been decided once more, and one run does that once: the next run decides it";
            crate::aside::tell(&format!("{unit}: {name} {what}"));
            self.told_old.insert(unit);
        }
    }

    /// When this unit ended in this run, where it ran in it ([`Engine::begin_run`]), and the record of that.
    fn ran_in_this(&self, unit: &str) -> Option<(Duration, Rc<Record>)> {
        let by = self.wrote_first.as_ref().and_then(|_| self.ended_by.get(unit))?;
        let by = by.duration_since(SystemTime::UNIX_EPOCH).ok()?;
        let of_run = |record: &&Rc<Record>| u128::from(record.at_ms) >= by.as_millis();
        Some((by, self.of_own_run(unit).filter(of_run)?.clone()))
    }

    /// The record of the last run of a unit in this engine, once it is written, as it was stated last. It need not be the
    /// newest one of the unit: another engine can have written one since, or one of the same millisecond, and this engine reads
    /// those too where it works beside others ([`Engine::look_again`]).
    fn of_own_run(&self, unit: &str) -> Option<&Rc<Record>> {
        let made = self.made_now.get(unit)?;
        let mut records = self.store.each(unit);
        records.find(|record| record.first() == made.first())
    }

    /// The record by which a unit stands now that this engine did not keep by one: that of its own run, or else its newest.
    fn of_last(&self, unit: &str) -> Option<&Rc<Record>> {
        self.of_own_run(unit).or_else(|| self.store.records(unit).first())
    }

    /// The units that ran in the last run ([`crate::drive::drive`]) and stay as they ended, though something is wrong with
    /// their records: each with what the next run does with it.
    pub fn later(&self) -> &BTreeMap<String, Later> {
        &self.later
    }

    /// Whether this unit failed in this run already, and does not start again in it ([`Engine::ran_already`]).
    pub(crate) fn stays_failed(&self, unit: &str) -> bool {
        self.stay_failed.contains(unit) || self.stay.contains(unit)
    }

    /// Takes that this unit stays failed in this run, whatever is decided about it: it took too long, so nobody knows what it
    /// read, or it does not come to rest.
    pub(crate) fn stays_failed_now(&mut self, unit: &str) {
        self.stay.insert(unit.to_owned());
        self.later.remove(unit);
    }

    /// Why the plug-in may answer from what is no longer so, where a unit of this run made something anew after the plug-in
    /// had read it ([`Engine::note_loaded`]). What nobody of the run made counts in the next run, as each edit after a look.
    pub fn made_anew(&mut self) -> Option<Early> {
        // The same looks: no unit ran, and the engine put nothing in its place.
        if self.loaded.is_empty() || self.loaded_with.is_some() && self.loaded_with == self.world.looks_number() {
            return None;
        }
        self.moved();
        let others = self.loaded.iter().filter(|read| self.is_made_anew(read));
        let others: Vec<(Question, Option<At>)> = others.map(|read| (read.question.clone(), read.at.clone())).collect();
        let is_beside = self.is_beside;
        others.iter().find_map(|(question, at)| {
            let unit = self.maker_of(question, at.as_ref());
            // What another run made while this one waited for it is as what a unit of this one made.
            if unit.is_none() && !is_beside {
                return None;
            }
            let read = match question {
                Question::File(path) | Question::Link(path) | Question::Dir(path) | Question::Tree(path) => {
                    path.clone()
                }
                _ => text(question),
            };
            Some(Early { unit, read, restored: Vec::new() })
        })
    }

    /// Whether this unit, which ended or got its outputs back just now, made something anew that the plug-in had read
    /// before.
    pub fn changes_the_load(&self, unit: &str) -> bool {
        let outputs = self.settled.get(unit).into_iter().flat_map(|settled| settled.outputs.values());
        let mut paths = outputs.filter_map(|kept| match kept {
            Kept::Path(path, _) => self.world.places().at(path),
            Kept::Text(_) => None,
        });
        paths.any(|path| self.loaded_at.at(&path).any(|place| self.is_made_anew(&self.loaded[place])))
    }

    /// Whether a unit of this pass made this another one than it was when the plug-in read it, or can have.
    ///
    /// What can have changed before the pass counts as another one where it is in an output: a unit made that. A directory
    /// above the outputs is another one by a unit only where it is another one than at the start of the pass. A load that
    /// lists a directory and then keeps what it compiled there changes the directory itself, and each output below it would
    /// count as made anew.
    fn is_made_anew(&self, Loaded { question, at, was, first }: &Loaded) -> bool {
        let now = self.world.answer(question);
        let is_as = |then: &Option<Answer>| then.as_ref().zip(now.as_ref()).is_some_and(|(then, now)| holds(then, now));
        let is_in_an_output = || {
            let is_made = |(place, _): (&Path, bool)| self.made.is_in_one(place);
            at.as_ref().is_none_or(|at| at.places().any(is_made))
        };
        !is_as(was) && (is_in_an_output() || !is_as(first))
    }

    /// Takes what the plug-in read before this pass, with the answer then and the one at the start of the pass.
    fn set_loaded(&mut self, loaded: Vec<(Question, Option<Answer>, Option<Answer>)>) {
        let mut ways = Ways::new(&self.world);
        let with_place = |(question, was, first)| {
            let at = ways.of(&question).map(At::with_below);
            Loaded { question, at, was, first }
        };
        let loaded: Vec<Loaded> = loaded.into_iter().map(with_place).collect();
        self.loaded_at = Places::of(loaded.iter().map(|read| read.at.as_ref()));
        self.loaded = loaded;
    }

    /// A unit of this run that makes what this question asks about: where its path leads now, or where it led `then`.
    fn maker_of(&mut self, question: &Question, then: Option<&At>) -> Option<String> {
        let now = Ways::new(&self.world).of(question).map(At::with_below);
        now.iter().chain(then).find_map(|at| {
            let units = self.settled.keys().map(String::as_str);
            self.reads.makers_of(&self.store, &self.world, at, units).into_iter().next()
        })
    }

    /// Loads the project anew because of what a unit made, for one pass more. False where that can't be, or was done
    /// [`load::AGAIN`] times.
    pub fn loads_again(&mut self, why: &str) -> Result<bool> {
        match &mut self.load {
            Some(state) if state.again < load::AGAIN => state.again += 1,
            _ => return Ok(false),
        }
        crate::aside::tell(&format!("load: the units are decided again: {why}"));
        self.load_anew(why.to_owned())?;
        Ok(true)
    }

    /// Starts the plug-in anew, so that it loads the project again, and its load program beside it, which says what that
    /// reads. It ends before a unit runs, so what it read is from before all that the pass makes.
    fn load_anew(&mut self, why: String) -> Result<()> {
        let stamps = self.stamps();
        let program = self.load.as_ref().map(|state| (state.starts)(stamps));
        if let Some(plugin) = self.plugin.as_deref_mut() {
            plugin.restart()?;
            // What the old process numbered is not what the new one numbers, and the new one can have other units.
            self.facts.clear();
            self.shared.clear();
            self.listed.clear();
            self.leaves.clear();
        }
        self.moved();
        let answer = self.answer_to_the_load();
        let Some(state) = &mut self.load else { return Ok(()) };
        (state.answer, state.refused) = (answer, Some(why));
        let leaves_out = state.load.leaves_out.clone();
        let read = program.map_or_else(
            || Ok(Vec::new()),
            |program| {
                let mut program = program?;
                program.greet().map_err(|error| error.to_string())?;
                let (_, seen) = program.end_seen(&leaves_out).map_err(|error| error.to_string())?;
                seen.map(|seen| load::read(seen, self.world.root(), &leaves_out)).ok_or("nobody watched it".to_owned())
            },
        );
        self.loaded_with = None;
        let loaded = match read {
            Ok(read) => {
                read.into_iter().map(|(question, answer)| (question, Some(answer.clone()), Some(answer))).collect()
            }
            Err(why) => {
                crate::aside::tell(&format!(
                    "load: nobody can tell what it read, so not whether a unit makes that anew: {why}"
                ));
                Vec::new()
            }
        };
        self.set_loaded(loaded);
        Ok(())
    }

    /// A new answer to the load, of this moment alone: no layer that rests on another one holds.
    fn answer_to_the_load(&mut self) -> Answer {
        let since = SystemTime::now().duration_since(SystemTime::UNIX_EPOCH).unwrap_or_default();
        let answer = Answer::Found(format!("{} {} {}", load::LOADING, std::process::id(), since.as_nanos()));
        self.world.set_load(load::PROJECT, answer.clone());
        answer
    }

    /// The digests that the engine knows, for a program that it starts beside the plug-in.
    pub fn stamps(&self) -> Stamps {
        self.world.seen().clone()
    }

    /// Confirms the load of this run once the units of a pass ended ([`crate::drive`]): the load program gave each answer
    /// that rests on the load as the plug-in did, the recorder saw all that it used, and all that it read is still as it
    /// read it. True where it holds, or where there is nothing to confirm, as after the first pass.
    ///
    /// Where it does not hold, standard error says why, and no keep may rest on the load for the rest of the run: the units
    /// that were kept on it run, after their needs, and those behind them are decided again. The plug-in starts anew, as
    /// it may answer and run its units from what it read at its start, and so does the answer to the load, so that no layer
    /// of the old process that rests on the load holds. A layer of it that rests on no load rests on what is the same since
    /// the old process started ([`Plugin::reads_from`]). False says that the units have to be decided once more.
    pub fn confirm_load(&mut self) -> Result<bool> {
        let Some(state) = self.load.as_mut() else { return Ok(true) };
        let Some(program) = state.program.take() else { return Ok(true) };
        let (load, answer, run_began) = (state.load.clone(), state.answer.clone(), state.began);
        let old = self.store.facts.note(Question::Load(load::PROJECT.to_owned()), answer);
        let (began, cpu) = (Instant::now(), profile::children_cpu_ms());
        let settled = self.settle_load(program, &load, old, run_began);
        profile::note("load_wait_ms", u64::try_from(began.elapsed().as_millis()).unwrap_or(u64::MAX));
        profile::note("load_cpu_ms", profile::children_cpu_ms().saturating_sub(cpu));
        let Err(why) = settled else { return Ok(true) };
        crate::aside::tell(&format!("load: nothing that rests on it is kept: {why}"));
        self.load_anew(why)?;
        Ok(false)
    }

    /// Whether the load program gave each answer that rests on the load as the plug-in did, the recorder saw all that it
    /// used, all that it read is still as it read it, and no unit made any of that since `began`, or why not.
    fn settle_load(
        &mut self,
        mut program: Program,
        load: &Load,
        old: NoteNo,
        began: Moment,
    ) -> std::result::Result<(), String> {
        program.greet().map_err(|error| format!("it did not say which plug-in it is: {error}"))?;
        let (name, version) = (program.name().to_owned(), program.version().to_owned());
        if (name.as_str(), version.as_str()) != (self.maker.plugin.as_str(), self.maker.version.as_str()) {
            let plugin = format!("{} {}", self.maker.plugin, self.maker.version);
            return Err(format!("it says that it is {name} {version}, and the plug-in is {plugin}"));
        }
        let asked = self.today.resting_on(old);
        if asked.iter().any(|((asker, _), _)| asker.is_some()) {
            return Err("an answer that rests on it depends on who asks".to_owned());
        }
        let questions: Vec<Question> =
            asked.iter().map(|((_, question), _)| self.store.facts.questions.get(*question).clone()).collect();
        if !questions.is_empty() {
            let given = program.answer(None, questions.clone(), Vec::new()).map_err(|error| error.to_string())?;
            if given.len() != questions.len() {
                return Err(format!("it gave {} answers to {} questions", given.len(), questions.len()));
            }
            for ((question, (_, kept)), given) in questions.iter().zip(&asked).zip(given) {
                let given =
                    self.world.hide(question, load::given(given, question)?).map_err(|error| error.to_string())?;
                if !holds(kept, &given) {
                    return Err(format!("the two loads differ: {}", text(question)));
                }
            }
        }
        let (failed, seen) = program.end_seen(&load.leaves_out).map_err(|error| format!("it did not end: {error}"))?;
        if let Some(how) = failed {
            return Err(format!("it ended with {how}"));
        }
        let seen = seen.ok_or_else(|| "nobody watched it".to_owned())?;
        if let Some(missing) = &seen.missing {
            return Err(format!("the recorder did not see all that it used: {missing}"));
        }
        let mut read = load::read(seen, self.world.root(), &load.leaves_out);
        for (question, answer) in &mut read {
            *answer = self
                .world
                .hide(question, std::mem::replace(answer, Answer::Unknown))
                .map_err(|error| error.to_string())?;
        }
        // What it read is looked at anew, after the units: a change between the two loads, or since, shows here.
        self.moved();
        let is_other = |(question, answer): &&Fact| !self.world.answer(question).is_some_and(|now| holds(answer, &now));
        if let Some((question, _)) = read.iter().find(is_other) {
            self.note_again(question);
            return Err(format!("{} is not as it was when it read it", text(question)));
        }
        // It can have read after a unit what the plug-in read before that. No answer that was compared shows it, as a unit
        // that ran had no question to compare.
        for (question, _) in &read {
            if self.world.came_since(question, began)
                && let Some(unit) = self.note_again(question)
            {
                return Err(format!("{unit} made {} while the project was loaded", text(question)));
            }
        }
        Ok(())
    }

    /// Notes that the project is loaded anew because of the unit that makes what this question asks about, where one does.
    fn note_again(&mut self, question: &Question) -> Option<String> {
        let unit = self.maker_of(question, None)?;
        if let Some(state) = &mut self.load {
            state.again += 1;
        }
        Some(unit)
    }

    /// Asks the plug-in every question that a layer answers today, and gives how many those are and which answers differ.
    pub fn check(&mut self) -> Result<(usize, Vec<Difference>)> {
        // As in each other command, a plug-in is first asked for its units. It may learn there what it needs for the rest.
        self.units(None)?;
        let (now, ended) = (self.now()?, self.ended());
        let (today, mut from) = self.sources();
        today.check(&mut from, now, ended)
    }

    /// The moment from which on an attempt counts what changes: no later than each look that it uses. Where looks are kept
    /// that is their moment. With a later one, an edit after a look and before that moment is not seen: a layer then pairs an
    /// answer from after the edit with the look from before it, and holds as soon as the edit is undone.
    fn began(&self) -> Result<Moment> {
        self.world.looks_moment().map_or_else(|| self.now(), Ok)
    }

    /// Forgets all looks: something wrote, or may write next. Those that served on after an output was put back are compared
    /// with what is so now, before that.
    fn moved(&mut self) {
        let old = self.world.end_looks();
        self.compare(&old);
        self.world.moved();
    }

    /// The same, and keeps looks from a moment that begins now.
    fn look_anew(&mut self) -> Result<Moment> {
        let old = self.world.end_looks();
        self.world.moved();
        let at = self.begin_looks()?;
        self.compare(&old);
        Ok(at)
    }

    /// Notes whether one of these answers is another one now. They were given after the engine put an output back, by looks
    /// from before that, which it can have changed where a link or a mount leads to it by another path ([`World::puts`]).
    fn compare(&mut self, old: &[(Question, Option<Answer>)]) {
        let _span = profile::Span::new(profile::Class::Confirm);
        self.is_doubted = self.is_doubted || old.iter().any(|(question, was)| self.world.answer(question) != *was);
    }

    /// Whether each answer with which this pass kept a unit is still so, of those that served on after an output was put back.
    /// Where one is another one, the units have to be decided once more, and from now on each write ends all looks, so this
    /// is asked in vain once at most. No unit runs now, and none did since the first of these outputs was put back.
    pub fn confirm_looks(&mut self) -> bool {
        self.moved();
        self.is_careful |= self.is_doubted;
        !std::mem::take(&mut self.is_doubted)
    }

    /// Keeps looks from now on, where they may be kept, and gives the moment before all of them. Those that are kept already
    /// serve on: they are from after the last end of a unit, and what the engine wrote since then is no longer among them
    /// ([`World::puts`]).
    fn begin_looks(&self) -> Result<Moment> {
        self.begin_looks_after(None)
    }

    /// The same, where all that was written so far and counts has a time before `written`, if that is known. Else it waits
    /// until the clock of the files moves on, since what was written in the same step would count as changed since then.
    fn begin_looks_after(&self, written: Option<SystemTime>) -> Result<Moment> {
        // Of a unit that another engine or a host runs nobody hears when it ends.
        if self.today.others_run {
            self.world.moved();
        }
        match self.world.looks_moment() {
            Some(at) => Ok(at),
            None => {
                let began = Instant::now();
                let at = match written.filter(|_| !self.today.others_run) {
                    Some(written) => Some(self.now()?).filter(|at| !at.is_before(written)),
                    None => None,
                };
                let at = match at {
                    Some(at) => at,
                    None => {
                        self.waits.set(self.waits.get() + 1);
                        self.store.tick().map(Moment::now)?
                    }
                };
                profile::note("looks_begun", 1);
                profile::note("tick_ns", u64::try_from(began.elapsed().as_nanos()).unwrap_or(u64::MAX));
                Ok(if self.today.others_run { at } else { self.world.begin_looks(at) })
            }
        }
    }

    /// A moment that has begun. What changed right before it can count as changed since then, which only costs time.
    fn now(&self) -> Result<Moment> {
        self.store.moment().map(Moment::now)
    }

    fn ended(&self) -> u64 {
        self.plugin.as_ref().map_or(0, |plugin| plugin.ended())
    }

    /// Forgets which outputs are of units that are not among these.
    pub fn only<'u>(&mut self, units: impl Iterator<Item = &'u str>) {
        let units: BTreeSet<&str> = units.collect();
        self.made.retain(|unit| units.contains(unit));
    }

    /// Makes these units run, also where a record holds.
    pub fn force(&mut self, units: impl IntoIterator<Item = String>) {
        self.forced = units.into_iter().collect();
    }

    /// The same for each unit, also one that another unit makes.
    pub fn force_all(&mut self) {
        self.forces_all = true;
    }

    /// Makes these units run, also where a record holds, as [`Engine::force`] does. Where the record that would hold is one
    /// of another store ([`Store::also_from`]), the plug-in takes it over in place of a run ([`Do::take_over`]), and changes
    /// the answers to these own questions. It does so only where the unit has no asker and sees nothing in part, and where
    /// that record is complete, has all of its outputs in their places, and has each of these questions in its first list
    /// alone. It does not where this store has a newer good result of the unit with the same other answers and other outputs,
    /// nor where no question is named: such a unit is only forced.
    pub fn take_over(&mut self, units: BTreeMap<String, Vec<Question>>) {
        self.take_over = units;
    }

    /// The name of the record of another store that this unit took over in this run, where it did ([`Engine::take_over`]).
    pub fn took_over_from(&self, unit: &str) -> Option<&str> {
        self.taken.get(unit).map(String::as_str)
    }

    /// The record that [`Engine::hold`] found to hold.
    pub fn used(&self, unit: &str) -> Option<Rc<Record>> {
        self.held.get(unit)?.record.clone()
    }

    /// Whether the record on which [`Engine::hold`] found this unit to hold rests on the load of the project: one of its
    /// questions is the load, or an answer that says that it rests on the load, also through other answers. Only a run
    /// starts the load and compares its answers with the plug-in's.
    pub fn rests_on_the_load(&self, unit: &str) -> bool {
        self.held.get(unit).is_some_and(|held| held.on_load)
    }

    /// Whether each of these units rests on the load of the project, by the answers of this attempt and by the record on which
    /// it was decided. The answers of an asker are gone through once for all its units.
    fn rest_on_load<'d>(&self, decided: impl Iterator<Item = (&'d Candidate<'d>, &'d Decided)>) -> Vec<bool> {
        let mut grounds = Map::default();
        let on_load = |(candidate, decided): (&Candidate, &Decided)| {
            let Decided::Is(_, Some(record)) = decided else { return false };
            // Of a unit that ran and stays, all counts that its run asked.
            let ran = candidate.ran.as_ref().filter(|_| candidate.is_own(record)).map(|(ran, _)| ran);
            self.rests_on_load(candidate, ran.unwrap_or(record), &mut grounds)
        };
        decided.map(on_load).collect()
    }

    /// The same for this record of a unit, whether or not it is the one that holds. `grounds` has what was gone through before.
    fn rests_on_load<'e>(
        &'e self,
        candidate: &Candidate,
        record: &Record,
        grounds: &mut Map<Option<AskerNo>, Grounds<'e>>,
    ) -> bool {
        let facts = &self.store.facts;
        let is_load = |question: QuestionNo| matches!(facts.questions.get(question), Question::Load(_));
        let mut rests = |asker: Option<AskerNo>, note: &NoteNo| {
            let question = facts.notes.get(*note).question;
            // What the engine answers itself rests on nothing else.
            match World::answers(facts.questions.get(question)) {
                true => is_load(question),
                false => grounds.entry(asker).or_insert_with(|| self.today.grounds(asker)).have(question, is_load),
            }
        };
        record.notes.iter().flat_map(|list| list.iter()).any(|note| rests(candidate.asker, note))
            || candidate.sight.loose.iter().any(|note| rests(None, note))
    }

    /// The outputs of a unit that is settled.
    pub fn outputs(&self, unit: &str) -> Option<&BTreeMap<String, Kept>> {
        self.settled.get(unit).map(|one| &one.outputs)
    }

    /// Has to come before these units are ordered by what they read, and before they are decided ([`Store::meet`]).
    pub fn meet<'u>(&mut self, units: impl IntoIterator<Item = &'u str>) {
        self.store.meet(units);
    }

    /// The units that make something that each of these units asked about by its path when it ran, as far as the results of
    /// all these units say what each makes, and the plug-in where each writes. Every result counts that a decision can use,
    /// since an older one can come back. Each with whether the plug-in says that it writes there ([`Reads::of`]).
    pub fn reads<'u>(
        &mut self,
        units: &[Unit],
        makers: impl Iterator<Item = &'u str>,
    ) -> Result<BTreeMap<String, BTreeMap<String, bool>>> {
        let _span = profile::Span::new(profile::Class::Reads);
        // It follows each path, and the decision after it looks at the same ones.
        self.begin_looks()?;
        let rests = Rests { asker_of: asker_of(&self.held), today: &self.today };
        Ok(self.reads.of(&self.store, &self.world, units, makers, &self.touched_by, &rests))
    }

    /// Takes the units that have a record but that no list of this run names, for [`Engine::reads`] and for
    /// [`Engine::sees_another`], and gives their names: the list of their maker took their outputs away, or left them, maybe
    /// after a unit had read them. Whoever read from such a unit is asked whether it sees another thing there now
    /// ([`crate::drive`]).
    pub fn take_gone(&mut self) -> Result<BTreeSet<String>> {
        let listed: HashSet<&str> =
            self.listed.values().flat_map(|(_, units)| units.iter().map(|unit| unit.unit.as_str())).collect();
        let gone: BTreeSet<String> =
            self.store.units().filter(|unit| !listed.contains(unit.as_str())).cloned().collect();
        let mut made = Makers::default();
        for unit in &gone {
            let done = self.store.records(unit).iter().find(|record| record.ended == Ended::Done);
            let Some(record) = done.cloned() else { continue };
            let name: Rc<str> = unit.as_str().into();
            let ats = self.ats_of(&record.outputs);
            ats.iter().flatten().flat_map(At::as_output).for_each(|at| made.insert(at, &name));
        }
        self.gone = made;
        self.reads(&[], gone.iter().map(String::as_str))?;
        Ok(gone)
    }

    /// From which units the units of the project read, as far as that is another thing since they were listed: `did` are all
    /// that did something since then. For these it is all from which they read, and for the others only that on which an
    /// answer of the plug-in rests, which may have come only now. `None` where it can be more than that: an output is at a path
    /// where none was, or a path that led to an output of theirs, or through one, leads elsewhere.
    pub fn reads_since(&mut self, units: &[Unit], did: &[Unit]) -> Result<Option<Vec<ReadsFrom>>> {
        let names = || did.iter().map(|unit| unit.unit.as_str());
        let paths = self.reads.paths();
        self.reads(&[], names())?;
        if self.reads.paths() != paths || !self.reads.lead_as_before(&self.store, &self.world, names()) {
            return Ok(None);
        }
        let all_of_these = self.reads(did, names())?;
        let rests = Rests { asker_of: asker_of(&self.held), today: &self.today };
        let by_answers = self.reads.of_answers(&self.store, &self.world, units.iter(), &rests);
        // Whether the plug-in says that one writes there, or it only turned out so, orders the two the same.
        let all_of_these = all_of_these.into_iter().map(|(unit, makers)| (unit, makers.into_keys().collect()));
        Ok(Some(all_of_these.chain(by_answers).collect()))
    }

    /// From which units these read that were decided just now, as far as answers of the plug-in say it. Nothing where the
    /// plug-in said of no answer in this run on what it rests: then the order of the units had all that ([`Engine::reads`]).
    ///
    /// An older result is asked about only where the newest does not hold ([`Engine::hold`]). So on what an answer rests that
    /// only older ones have can be known as late as this. What the result asked that keeps a unit was asked in the run before,
    /// so a unit that is kept is left out.
    pub fn reads_learned(&mut self, decided: &[(impl Borrow<Unit>, Verdict)]) -> BTreeMap<String, BTreeSet<String>> {
        if !self.today.has_learned() {
            return BTreeMap::new();
        }
        let units = decided.iter().filter(|(_, verdict)| !matches!(verdict, Verdict::Keep { .. }));
        let rests = Rests { asker_of: asker_of(&self.held), today: &self.today };
        self.reads.of_answers(&self.store, &self.world, units.map(|(unit, _)| -> &Unit { unit.borrow() }), &rests)
    }

    /// How often this engine waited until the clock of the files moved on, before it looked at anything.
    pub fn waited(&self) -> usize {
        self.waits.get()
    }

    /// How many paths were followed to see whose output they lead to ([`World::followed`]).
    pub fn followed(&self) -> usize {
        self.world.followed()
    }

    /// How many directories on the way of a path were followed for that ([`World::dirs_followed`]).
    pub fn dirs_followed(&self) -> usize {
        self.world.dirs_followed()
    }

    /// How many answers and paths it went through to see from which units the others read ([`Reads::count_walked`]).
    pub fn walked(&self) -> usize {
        self.reads.count_walked()
    }

    /// How many questions about paths were compared with the outputs of the project ([`Reads::count_compared`]).
    pub fn compared(&self) -> usize {
        self.reads.count_compared()
    }

    /// Those of these units, each of which has a result while others did something after it was decided, that rest on an answer
    /// of the plug-in that is another one now, or that it does not give now, each with one such answer. The run of a unit can
    /// say such an answer itself, and nobody asked the plug-in for it then. A unit can be kept or put back by an answer of which
    /// the plug-in does not say on what it rests. Neither the order of the units counts such an answer, nor
    /// [`Engine::sees_another`]. So the plug-in is asked now, once for all of these. An answer that says on what it rests is
    /// known to both from then on, and is not asked for again. But where that is no path, as an output by its name or all that
    /// this run made, neither sees that it changed. Such an answer is asked for where a unit with one of those outputs got its
    /// end after this one was decided, since what an output holds is known by that end. All that this run made counts as that
    /// always. What a unit saw in part is compared here too.
    ///
    /// Each of these units comes with how many units had an end when it was decided, and `settled` says of a unit how many had
    /// one when it got its own. One of which that says nothing can have ended at any time.
    ///
    /// Of a unit that ran, only questions of the plug-in's own count: whether it may be kept, and what it would ask, is for the
    /// next run. What the run itself did not know is not asked: the next run runs the unit for that, whatever is said now. Where
    /// `is_asked`, what [`Engine::flush`] just asked for serves, since only the store was written after that.
    pub fn answered_otherwise(
        &mut self,
        units: &[(Unit, usize)],
        settled: impl Fn(&str) -> Option<usize>,
        is_asked: bool,
    ) -> Result<BTreeMap<String, Why>> {
        let facts = &self.store.facts;
        let askers = units.iter().map(|(unit, _)| unit.asker.as_deref().map(|asker| self.today.asker(asker)));
        let askers: Vec<Option<AskerNo>> = askers.collect();
        // When the last output of which a question tells got what it holds now.
        let of_output = |question| match facts.questions.get(question) {
            Question::Output(unit, _) => settled(unit).unwrap_or(usize::MAX),
            _ => 0,
        };
        let is_list = |question| matches!(facts.questions.get(question), Question::View(_));
        let mut of_lists: Map<QuestionNo, usize> = Map::default();
        let mut last_of = |question| match facts.questions.get(question) {
            Question::View(_) => self.lists.highest(question, &mut of_lists, of_output, is_list),
            Question::Made(()) => usize::MAX,
            _ => of_output(question),
        };
        let mut open = Vec::new();
        let (mut lists, mut by_list) = (BTreeMap::<ViewNo, Vec<NoteNo>>::new(), Vec::new());
        let mut of_askers: Map<Option<AskerNo>, (Grounds, Map<QuestionNo, usize>)> = Map::default();
        for ((unit, decided), asker) in units.iter().zip(askers) {
            let (grounds, known) =
                of_askers.entry(asker).or_insert_with(|| (self.today.layered_grounds(facts, asker), Map::default()));
            let of_run = self.ran_in_this(&unit.unit).map(|(_, record)| record);
            let used = self.used(&unit.unit).filter(|_| of_run.is_none());
            let is_used = used.is_some();
            let Some(record) = of_run.or(used).or_else(|| self.of_last(&unit.unit).cloned()) else { continue };
            // What it saw in part is in no question of its record, so nothing else compares that, whatever it is. Many units see
            // the same list.
            let sight = self.held.get(&unit.unit).map(|held| &held.sight);
            if let Some(sight) = sight.filter(|sight| !sight.loose.is_empty())
                && let Some(list) = sight.view.flatten()
            {
                lists.entry(list).or_insert_with(|| sight.loose.clone());
                by_list.push((unit, list));
            }
            let stands = record.standpoint.filter(|note| unit.standpoint.as_ref() == Some(facts.question(*note)));
            let mut is_open = |note: &NoteNo| {
                let Note { question, answer, .. } = facts.notes.get(*note);
                let is_asked = match facts.questions.get(*question) {
                    Question::Own(..) => true,
                    Question::MayKeep(_) | Question::Asks(_) => is_used,
                    _ => false,
                };
                is_asked
                    && *answer != Answer::Unknown
                    && (!self.today.is_grounded(asker, *question)
                        || self.today.is_another(asker, *question, answer)
                        || highest(*question, known, &mut last_of, |one, below| grounds.of(one, below)) > *decided)
            };
            let notes = record.notes.iter().flat_map(|list| list.iter()).filter(|note| is_open(note));
            open.extend(notes.map(|note| (unit, asker, stands, *note)));
        }
        if open.is_empty() && lists.is_empty() || self.plugin.is_none() {
            return Ok(BTreeMap::new());
        }
        let notes =
            open.iter().flat_map(|(.., stands, note)| stands.iter().chain([note])).chain(lists.values().flatten());
        let all: BTreeSet<QuestionNo> = notes.map(|note| facts.notes.get(*note).question).collect();
        self.begin_looks()?;
        if !is_asked {
            self.today.begin(self.began()?, self.ended(), &self.world, &self.store.facts);
        }
        self.find(None, &all.into_iter().collect::<Vec<_>>())?;
        let (mut otherwise, mut of_askers) = (Vec::new(), Vec::new());
        for (unit, asker, stands, note) in open {
            let state = |note| self.state(self.store.facts.notes.get(note));
            match (state(note), asker) {
                (State::Holds, _) => {}
                // Its asker sees what it saw.
                (State::SameForAll, Some(_)) if stands.is_some_and(|note| state(note) == State::Holds) => {}
                (State::SameForAll | State::Depends, Some(asker)) => of_askers.push((unit, asker, note)),
                _ => otherwise.push((unit, asker, note)),
            }
        }
        let is_same =
            |note: &NoteNo| matches!(self.state(self.store.facts.notes.get(*note)), State::Holds | State::SameForAll);
        let others: BTreeMap<ViewNo, NoteNo> = lists
            .iter()
            .filter_map(|(list, notes)| Some((*list, *notes.iter().find(|note| !is_same(note))?)))
            .collect();
        otherwise.extend(by_list.into_iter().filter_map(|(unit, list)| Some((unit, None, *others.get(&list)?))));
        let mut asks: BTreeMap<AskerNo, BTreeSet<QuestionNo>> = BTreeMap::new();
        for (_, asker, note) in &of_askers {
            asks.entry(*asker).or_default().insert(self.store.facts.notes.get(*note).question);
        }
        let asks: Vec<_> = asks.into_iter().map(|(asker, all)| (asker, all.into_iter().collect())).collect();
        let (today, mut from) = self.sources();
        today.find_many(&mut from, &asks)?;
        let is_another = |(_, asker, note): &(&Unit, AskerNo, NoteNo)| {
            let note = self.store.facts.notes.get(*note);
            !holds(&note.answer, self.answer(Some(*asker), note.question))
        };
        let of_askers = of_askers.into_iter().filter(is_another);
        otherwise.extend(of_askers.map(|(unit, asker, note)| (unit, Some(asker), note)));
        let why = |(unit, asker, note): (&Unit, Option<AskerNo>, NoteNo)| {
            let Note { question, answer, .. } = self.store.facts.notes.get(note);
            let (question, then, now) = (*question, answer.clone(), self.answer(asker, *question).clone());
            let why = Why::Changed { question: self.question(question), then, now, then_text: None, now_text: None };
            (unit.unit.clone(), why)
        };
        Ok(otherwise.into_iter().map(why).collect())
    }

    /// Why this unit may have seen something else than what is there now at some path where one of these others makes
    /// something, by the record that it was kept for or that its run made, or `None` where it saw the same. What an answer of
    /// the plug-in rests on counts too: where that answer is no layer ([`Today::unlayered`]), it counts as another one if it
    /// rests on such a path at all.
    pub fn sees_another(&self, unit: &str, others: &BTreeSet<&str>) -> Option<Why> {
        let is_theirs = |at: At| {
            let mut places = at.places();
            let around =
                |makers: &Makers, place: &Path| makers.around(place).into_iter().any(|unit| others.contains(unit));
            places.any(|(place, _)| {
                around(&self.made, place) || around(&self.touched, place) || around(&self.gone, place)
            })
        };
        let mut ways = Ways::new(&self.world);
        if self.held.get(unit).is_some_and(|held| held.moved) {
            // Where what changed while it ran is what one of these wrote, that is what it sees otherwise now.
            let newest = self.of_last(unit).cloned();
            let changed = newest.as_ref().and_then(|record| match &record.complete {
                Complete::No(missing) => match &*missing.gap {
                    Gap::Changed { question, .. } => Some(question.clone()),
                    _ => None,
                },
                Complete::Yes | Complete::Unsaid => None,
            });
            if let Some(question) = changed.filter(|question| ways.of(question).is_some_and(is_theirs)) {
                let why = format!("{} changed while it ran, where another unit wrote", name(&question));
                return Some(Why::Excluded(Excluded::new(NotUsed::Moved { question }, why)));
            }
            let why = "nobody knows what it saw: something that it asked for changed while it ran";
            return Some(Why::Excluded(Excluded::new(NotUsed::Incomplete(Gap::View), why)));
        }
        // What it was kept by after its run has only what others had made by then ([`Engine::ran_already`]).
        let of_run = self.ran_in_this(unit).map(|(_, record)| record);
        let record = of_run.or_else(|| self.used(unit)).or_else(|| self.of_last(unit).cloned());
        let Some(record) = record else { return Some(Why::NoRecord) };
        let (facts, asker) = (&self.store.facts, self.held.get(unit).and_then(|held| held.asker));
        let mut grounds = self.today.layered_grounds(facts, asker);
        let mut next: Vec<NoteNo> = record.notes.iter().flat_map(|list| list.iter().copied()).collect();
        let mut seen: Set<NoteNo> = Set::default();
        while let Some(number) = next.pop() {
            if !seen.insert(number) {
                continue;
            }
            let note = facts.notes.get(number);
            let question = facts.questions.get(note.question);
            if let Some(at) = ways.of(question) {
                let now = self.world.answer(question);
                if is_theirs(at) && now.as_ref() != Some(&note.answer) {
                    let (then, now) = (note.answer.clone(), now.unwrap_or(Answer::Unknown));
                    return Some(Why::Changed {
                        question: question.clone(),
                        then,
                        now,
                        then_text: None,
                        now_text: None,
                    });
                }
                continue;
            }
            for layer in self.today.layers_of(asker, note.question) {
                // Another unit was decided since, and got another answer.
                if !layer.found.by_asker && layer.found.answer != note.answer {
                    let (then, now) = (note.answer.clone(), layer.found.answer.clone());
                    return Some(Why::Changed {
                        question: question.clone(),
                        then,
                        now,
                        then_text: None,
                        now_text: None,
                    });
                }
                next.extend(&layer.notes);
            }
            // Nobody kept what that answer was, and with which answer of the other.
            if self.today.unlayered(asker, note.question).next().is_some() {
                let mut theirs = None;
                grounds.have(note.question, |one| {
                    theirs = ways.of(facts.questions.get(one)).is_some_and(is_theirs).then_some(one);
                    theirs.is_some()
                });
                if let Some(one) = theirs {
                    let why = format!("an answer that it got rests on {}, where another unit wrote", self.text(one));
                    return Some(Why::Excluded(Excluded::new(NotUsed::Moved { question: self.question(one) }, why)));
                }
            }
        }
        None
    }

    /// Whether this unit may be decided once more in this run for what it sees otherwise now ([`Engine::sees_another`]): not
    /// where it started twice in this run already. Where it is decided again, only what another unit made counts
    /// ([`Engine::ran_already`]): it starts once more for that, and not for a file that somebody outside of the run changed
    /// meanwhile, for which the next run starts it.
    pub fn may_start_again(&self, unit: &str) -> bool {
        !self.had_all_starts(unit)
    }

    /// Whether the run can start this unit, about which it is decided that it runs. A unit whose result may be used does not come
    /// here a third time ([`Engine::had_all_starts`]), so this is only the end of a run that would have none ([`MOST_STARTS`]).
    pub(crate) fn can_start(&self, unit: &str) -> bool {
        self.starts.get(unit).is_none_or(|starts| *starts < MOST_STARTS)
    }

    /// Whether this unit had as many starts in this run as one can have whose result may be used ([`STARTS`]).
    fn had_all_starts(&self, unit: &str) -> bool {
        self.starts.get(unit).is_some_and(|starts| *starts >= STARTS)
    }

    /// Takes back one start of each of these units, which were asked for and did not run.
    fn did_not_start<'u>(&mut self, units: impl IntoIterator<Item = &'u str>) {
        for unit in units {
            self.starts.entry(unit.to_owned()).and_modify(|starts| *starts = starts.saturating_sub(1));
        }
    }

    /// What is said of a unit that would start more often in this run than one can ([`Engine::can_start`]), for this reason. Nothing is
    /// kept that it made in this run, from whichever of its starts: that rests on something that did not come to rest.
    pub(crate) fn comes_to_no_rest(&mut self, unit: &str, why: &Why) -> String {
        let question = match why {
            Why::Changed { question, .. } | Why::Used { question, .. } => Some(question),
            _ => None,
        };
        let path = match question {
            Some(Question::File(path) | Question::Link(path) | Question::Tree(path) | Question::Dir(path)) => {
                Some(path)
            }
            _ => None,
        };
        let at = question.and_then(|question| Ways::new(&self.world).of(question));
        let places = at.iter().flat_map(|at| at.places());
        let others = places.flat_map(|(place, _)| self.made.around(place)).filter(|other| *other != unit);
        let others: BTreeSet<&str> = others.collect();
        let others = if others.is_empty() {
            String::new()
        } else {
            format!(", where {} writes", others.into_iter().collect::<Vec<_>>().join(", "))
        };
        let count = self.starts.get(unit).copied().unwrap_or_default();
        let what = format!(
            "it started {count} times in this run and does not come to rest: {}{others}. Nothing of it is kept",
            crate::say::because(why)
        );
        let made = self.made_in_run.get(unit).into_iter().flatten();
        let made = made.filter_map(|first| self.store.each(unit).find(|record| record.first() == first));
        let whole: Vec<Rc<Record>> =
            made.filter(|record| !matches!(record.complete, Complete::No(_))).cloned().collect();
        for record in whole {
            let gap = path.map_or(Gap::Said, |path| Gap::RanTwice { path: path.clone() });
            let (id, of) = (String::new(), Some(record.first().to_owned()));
            let complete = Complete::No(Missing::new(gap, what.clone()));
            self.keep_later(Record { id, of, complete, ..Record::clone(&record) });
        }
        what
    }

    /// Notes that the next run starts this unit, which settles in this run as it is: what it read changed again after it
    /// was decided again for such a change, and it is not decided a third time ([`crate::drive`]).
    pub fn starts_next_run(&mut self, unit: &str, why: Why) {
        let news = match &why {
            Why::Changed { question, then, now, .. } if *then != Answer::Unknown && *now != Answer::Unknown => {
                News::After { question: question.clone() }
            }
            _ => News::Why,
        };
        self.later.insert(unit.to_owned(), Later { why, starts: true, news });
    }

    /// Looks at everything anew, because another run worked in this project since these units were decided: drops every
    /// look, with all that was found with one, takes the records that came since, and forgets how these units were decided.
    /// The plug-in holds the claims of these units, so what they read stays as it is from now on.
    ///
    /// False where what this run rests on is no longer so: an output of a unit that is settled already, or what the load of
    /// the project had read. Then all units have to be decided again ([`Engine::takes_old`]).
    pub fn look_again(&mut self, units: &[&str]) -> Result<bool> {
        self.is_beside = true;
        self.moved();
        self.store.refresh()?;
        for unit in units {
            self.held.remove(*unit);
            self.moved_on.remove(*unit);
        }
        self.begin_looks()?;
        // An output that can't be read now is not there: all units are decided again, as for one that is gone.
        let is_there = |kept: &Kept| match kept {
            Kept::Path(path, content) => matches!(self.world.has(path, content), Ok(true)),
            Kept::Text(_) => true,
        };
        let outputs_are = self.settled.values().flat_map(|one| one.outputs.values()).all(is_there);
        let load_is = !self.loaded.iter().any(|read| self.is_made_anew(read));
        self.is_old |= !outputs_are;
        Ok(outputs_are && load_is)
    }

    /// Whether an output of a settled unit was no longer there when this was looked at last ([`Engine::look_again`]). Says it
    /// once, and forgets which units are settled: the next pass settles them again.
    pub fn takes_old(&mut self) -> bool {
        if self.is_old {
            self.settled.clear();
            // What the lists name was found with those outputs.
            self.lists.made_another();
        }
        std::mem::take(&mut self.is_old)
    }

    /// Whether the plug-in leaves this unit to another run ([`Plugin::leaves`]).
    pub fn leaves(&mut self, unit: &str) -> Result<bool> {
        self.plugin.as_deref_mut().map_or(Ok(false), |plugin| plugin.leaves(unit))
    }

    /// Asks the plug-in for these units ([`Plugin::claim`]). Without one, nobody else is known.
    pub fn claim(&mut self, units: &[&str], what: Use) -> Result<Vec<Claim>> {
        match self.plugin.as_deref_mut() {
            Some(plugin) if !units.is_empty() => plugin.claim(units, what),
            _ => Ok(vec![Claim::Mine; units.len()]),
        }
    }

    /// Tells the plug-in that these units are done ([`Plugin::let_go`]).
    pub fn let_go(&mut self, units: &[&str]) -> Result<()> {
        // What the plug-in found out about a file that the store named holds before others may work on the units.
        self.tell_named()?;
        match self.plugin.as_deref_mut() {
            Some(plugin) if !units.is_empty() => plugin.let_go(units),
            _ => Ok(()),
        }
    }

    /// Tells the plug-in how these units ended, which nobody had to run ([`Plugin::ended_without_run`]).
    pub fn tell_ended(&mut self, units: Vec<WithoutRun>) -> Result<()> {
        self.tell_named()?;
        match self.plugin.as_deref_mut() {
            Some(plugin) if !units.is_empty() => plugin.ended_without_run(units),
            _ => Ok(()),
        }
    }

    /// Says whether units run now that this engine did not start. Nobody hears when one of them ends.
    pub fn others_run(&mut self, others_run: bool) {
        self.today.others_run = others_run;
    }

    /// Where the times of the file systems of outputs can be had ([`crate::clock`]).
    pub fn clock(&self) -> Clock {
        Clock::new(self.store.clock_dir(), self.world.places().clone())
    }

    /// Why nothing can be kept that units wrote on some file system, once for each such file system that held an output.
    pub fn clocks(&self) -> impl Iterator<Item = &String> {
        self.clocks.values()
    }

    /// The paths of all outputs of units that are settled.
    pub fn made(&self) -> impl Iterator<Item = PathBuf> {
        self.made.paths()
    }

    /// The questions of the plug-in in the records that [`Engine::hold`] found to hold, each with who asks it there.
    pub fn asked(&self) -> BTreeSet<AskedBy> {
        let facts = &self.store.facts;
        let mut all = BTreeSet::new();
        for held in self.held.values() {
            let asker = held.asker.map(|asker| self.today.name(asker).to_owned());
            let notes = held.record.iter().flat_map(|record| &record.notes).flat_map(|list| list.iter());
            let own = notes.map(|note| facts.question(*note)).filter(|question| matches!(question, Question::Own(..)));
            all.extend(own.map(|question| (asker.clone(), question.clone())));
            all.extend(held.standpoint.map(|note| (None, facts.question(note).clone())));
        }
        all
    }

    /// Asks the plug-in all these questions, and what their answers rest on, whatever a layer holds.
    pub fn anew(&mut self, asked: &BTreeSet<AskedBy>) -> Result<Answers> {
        self.units(None)?;
        let mut of_asker: BTreeMap<Option<AskerNo>, Vec<QuestionNo>> = BTreeMap::new();
        for (asker, question) in asked {
            let asker = asker.as_deref().map(|asker| self.today.asker(asker));
            let question = self.number(question.clone());
            of_asker.entry(asker).or_default().push(question);
        }
        let (now, ended) = (self.now()?, self.ended());
        let (today, mut from) = self.sources();
        today.anew(&mut from, now, ended, &of_asker)
    }

    /// The answers of [`Engine::anew`], if it was just called, that are others than these from before a moment, although by
    /// all that they rest on nothing changed since then.
    pub fn unsaid(&mut self, before: &Answers, moment: Moment) -> Vec<Difference> {
        let (today, from) = self.sources();
        today.unsaid(&from, before, moment)
    }

    /// Whether the plug-in can be asked something now.
    pub fn can_ask(&self) -> bool {
        self.plugin.as_ref().is_none_or(|plugin| self.open.len() < plugin.takes())
    }

    /// How many requests are open.
    pub fn open(&self) -> usize {
        self.open.len()
    }

    /// Takes answers that a host found. They count for the next [`Engine::hold`] only.
    pub fn found(&mut self, asker: Option<String>, facts: Vec<(Question, Given)>) {
        self.given.extend(facts.into_iter().map(|(question, given)| (asker.clone(), question, given)));
    }

    fn sources(&mut self) -> (&mut Today, Sources<'_>) {
        let plugin = self.plugin.as_mut().map(|plugin| &mut **plugin as _);
        let (settled, lists) = (&self.settled, self.lists.answers());
        let from = Sources { world: &self.world, store: &mut self.store, plugin, settled, lists };
        (&mut self.today, from)
    }

    fn find(&mut self, asker: Option<AskerNo>, questions: &[QuestionNo]) -> Result<()> {
        let (today, mut from) = self.sources();
        today.find(&mut from, asker, questions)
    }

    fn number(&mut self, question: Question) -> QuestionNo {
        self.store.facts.questions.number(question)
    }

    /// The value of the answer for all to this question, which the engine itself has to read.
    fn read<T: DeserializeOwned>(&self, question: QuestionNo) -> Result<Option<T>> {
        let name = || text(self.store.facts.questions.get(question));
        match self.today.for_all(question).and_then(|found| found.back.as_ref()) {
            None => Ok(None),
            Some(Back::Value(value)) => T::deserialize(&**value).on(format_args!("the value of {}", name())).map(Some),
            Some(Back::File(_)) => Err(Error::new(format!("the value of {} is a file", name()))),
        }
    }

    /// The units that the plug-in gave with its answer to this question, or beside it ([`Plugin::units`]).
    fn listed_units(&mut self, question: QuestionNo, of: Option<&str>) -> Result<Option<Vec<Unit>>> {
        let units: Option<Vec<Unit>> = self.read(question)?;
        Ok(units.or_else(|| self.plugin.as_deref_mut()?.units(of)))
    }

    /// The units of the project, or those that a unit makes. Where the answer is the one that this engine got before, they
    /// are the units of that answer: the answer is what says whether they are others, and all that is compared.
    pub fn units(&mut self, of: Option<&str>) -> Result<Rc<[Unit]>> {
        let _span = profile::Span::new(profile::Class::Units);
        let question = self.number(Question::Units(of.map(str::to_owned)));
        self.today.begin(self.began()?, self.ended(), &self.world, &self.store.facts);
        self.find(None, &[question])?;
        let answer = self.answer(None, question).clone();
        let of_unit = of.map(str::to_owned);
        let before = self.listed.get(&of_unit);
        if let Some(units) = before.filter(|(before, _)| *before == answer && answer != Answer::Unknown) {
            return Ok(units.1.clone());
        }
        let units = self
            .listed_units(question, of)?
            .ok_or_else(|| Error::new(format!("{} has no value", text(self.store.facts.questions.get(question)))))?;
        let units: Rc<[Unit]> = units.into();
        self.take_lists(units.iter())?;
        let replaced = self.listed.insert(of_unit.clone(), (answer, units.clone()));
        // Kept up to date by this one listing: built again from every listing, it cost each new listing all listed units,
        // which is the square of the units where each of many units makes a few.
        for unit in replaced.iter().flat_map(|(_, before)| before.iter()) {
            if self.leaves.get(&unit.unit).is_some_and(|(of, _)| *of == of_unit) {
                self.leaves.remove(&unit.unit);
            }
        }
        for unit in units.iter().filter(|unit| !unit.leaves.is_empty()) {
            self.leaves.insert(unit.unit.clone(), (of_unit.clone(), unit.leaves.as_slice().into()));
        }
        Ok(units)
    }

    /// Whether this unit, as the project lists it now, keeps a file at this path beside its results, which no result need name
    /// ([`Unit::leaves`]): such a file is nobody's leftover.
    fn leaves_at(&self, unit: &str, path: &Below) -> bool {
        self.leaves.get(unit).is_some_and(|(_, leaves)| leaves.contains(path))
    }

    /// The units whose newest result rests on something that the engine sees as another thing today: a file, a directory,
    /// a right, a variable.
    ///
    /// It asks the plug-in nothing. So a unit of which only an answer of the plug-in is another one is not named, and one
    /// that has no result yet is not named either, since it has nothing that can rest on anything.
    ///
    /// This is for the order in which units are decided, and it decides nothing: no unit is given out before all that it
    /// needs and all that it reads from is decided, whatever is named here. An order can never keep anything wrongly.
    pub fn what_changed<'u>(&mut self, units: impl Iterator<Item = &'u str>) -> Result<Vec<String>> {
        let _span = profile::Span::new(profile::Class::Look);
        // What it finds is found as a decision finds it, with the looks that the decisions then take: they ask no more
        // for it, and nothing is looked at twice. What each note comes to is worked out again by the first decision: no
        // count showed that keeping it here saves anything.
        let at = self.begin_looks()?;
        self.today.begin(at, self.ended(), &self.world, &self.store.facts);
        let newest = units.filter_map(|unit| Some((unit, self.results(unit).next()?.clone())));
        let newest: Vec<(&str, Rc<Record>)> = newest.collect();
        // Records share lists, and most of what a unit rests on stands in lists that thousands of them share.
        let mut lists: Set<*const NoteNo> = Set::default();
        let notes = newest.iter().flat_map(|(_, record)| record.notes.iter());
        let notes = notes.filter(|list| lists.insert(list.as_ptr())).flat_map(|list| list.iter().copied());
        let notes: Vec<NoteNo> = notes.filter(|note| self.engine_answers(*note)).collect();
        let (mut states, mut asked) = (self.states_now(), Vec::new());
        let found = self.find_notes(&mut states, &mut asked, notes);
        let is_another = |note: &NoteNo| states[*note as usize] == State::Fails && self.engine_answers(*note);
        let rests_on = |record: &Rc<Record>| record.notes.iter().flat_map(|list| list.iter()).any(is_another);
        let changed = newest.iter().filter(|(_, record)| rests_on(record));
        let changed: Vec<String> = changed.map(|(unit, _)| (*unit).to_owned()).collect();
        found?;
        profile::note("units_changed", changed.len() as u64);
        Ok(changed)
    }

    /// Several projects can share this store, and each names itself in what it writes ([`Maker::by`]). From now on the results
    /// of this one come first for each unit, and those of the others after them. Of two results that hold, one of this project
    /// counts, also where another one is newer.
    ///
    /// `own` has for each key of that name all names that this project had, each with when it ended, in milliseconds since
    /// 1970, or `None` for one that it still has. What was made under a name after its end is of another project: that one
    /// is a copy of this one, or this one a copy of it, and both had the name before.
    ///
    /// Only that order changes. Which result may be used, what a unit asks because of its last runs, and what is removed go by
    /// the time alone.
    pub fn own_first(&mut self, own: OwnNames) {
        self.own = own;
    }

    /// The results of this unit in the order in which a decision looks at them: the newest first, and before those of others
    /// each of this project ([`Engine::own_first`]).
    fn results(&self, unit: &str) -> impl Iterator<Item = &Rc<Record>> {
        self.in_order(unit).map(Listed::record)
    }

    /// [`Engine::results`], each as the store has it before it is read ([`Listed`]).
    fn in_order(&self, unit: &str) -> impl Iterator<Item = Listed<'_>> {
        let all = self.store.listed(unit);
        let is_ours = move |look: &Listed| self.is_ours(look.maker(), look.at_ms());
        all.clone().filter(is_ours).chain(all.filter(move |look| !is_ours(look)))
    }

    /// Which of these units hold. All that they need is settled. Each answer is found within this call, so after all that
    /// they need was settled: an answer that came before is asked again, or its layer is looked at again.
    ///
    /// All answers have to be of one moment. Where something changes while they are found, they are found once more, and a
    /// unit under which it still changes has to run.
    ///
    /// Of a unit with several results it asks the plug-in about one first ([`Engine::pick`]), so a unit that holds asks no more,
    /// however many runs were before it. Where that one does not hold, nothing that was found for it lets another one hold:
    /// the next pick, and after [`PICKS`] all of its results at once, are decided with answers that are asked anew and in one
    /// request.
    pub fn hold<U: Borrow<Unit>>(&mut self, units: &[U]) -> Result<Vec<Verdict>> {
        let _span = profile::Span::new(profile::Class::Compare);
        let units: Vec<&Unit> = units.iter().map(Borrow::borrow).collect();
        let given = std::mem::take(&mut self.given);
        self.meet(units.iter().map(|unit| unit.unit.as_str()));
        loop {
            let mut verdicts: Vec<Option<Verdict>> = units.iter().map(|_| None).collect();
            let mut open: Vec<usize> = (0..units.len()).collect();
            let (mut against, mut number) = (HashMap::new(), None);
            for pass in 0..=PICKS {
                let left: Vec<&Unit> = open.iter().map(|place| units[*place]).collect();
                let picks = (pass < PICKS).then_some(&mut against);
                let (found, under) = self.hold_by(&left, &given, picks)?;
                if number.replace(under).is_some_and(|before| before != under) {
                    break;
                }
                for (place, verdict) in open.iter().zip(found) {
                    verdicts[*place] = verdict;
                }
                open.retain(|place| verdicts[*place].is_none());
                if open.is_empty() {
                    return Ok(verdicts.into_iter().flatten().collect());
                }
            }
        }
    }

    /// [`Engine::hold`] for these units, with what the host found (`given`), and the withdrawal number under which it was
    /// decided. Where it picks, `against` has of each unit what speaks against the results that were picked before. A unit
    /// whose picked result does not hold gets no verdict: nothing is noted of it, but what speaks against that one.
    fn hold_by<'u>(
        &mut self,
        units: &[&'u Unit],
        given: &[(Option<String>, Question, Given)],
        mut against: Option<&mut HashMap<&'u str, Against>>,
    ) -> Result<(Vec<Option<Verdict>>, u64)> {
        let mut is_last = false;
        // What an asker is asked is stated anew with the moment of the looks, which an output that was put back is not older than.
        if self.world.has_put() && units.iter().any(|unit| unit.asker.is_some()) {
            self.look_anew()?;
        }
        loop {
            self.turn += 1;
            // Until a unit starts or ends, the looks of an earlier turn serve this one, and so does that turn's moment, which is
            // before all of them: what someone else changes after a look counts in the next run (contract, draft 29). A unit
            // that runs is such a someone for each unit that is decided meanwhile, as that one needs nothing of it.
            let at = self.begin_looks()?;
            // What was settled before this tick has its outputs in their places, and nobody who reads them started yet. An
            // output that was put back since then is no such one.
            let settled = if self.world.has_put() { Vec::new() } else { std::mem::take(&mut self.settled_since) };
            for unit in settled {
                if let Some(one) = self.settled.get_mut(&unit) {
                    one.at.get_or_insert(at);
                }
            }
            let withdrawn = self.store.withdrawn()?;
            self.today.begin(at, self.ended(), &self.world, &self.store.facts);
            for (asker, question, given) in given {
                self.take(asker.as_deref(), question, given)?;
            }
            let mut candidates = self.candidates(units, &withdrawn)?;
            let tried = match &against {
                Some(against) => self.pick(&mut candidates, against)?,
                None => Vec::new(),
            };
            self.add_older(units, &mut candidates, &withdrawn, &tried, against.as_deref())?;
            let mut looks = self.look(&candidates)?;
            let doubted = self.at_doubted();
            let mut decided: Vec<_> = candidates.iter().map(|one| self.decide(one, &looks, &doubted)).collect();
            // A picked result that fails for no answer of it, as for what it saw in part, says nothing about the next one. So all
            // results of its unit count, in this turn: the files are looked at once in it. What the plug-in said before is
            // forgotten first, so that the older results are asked about in one request: answers from the request before and
            // from a later one can be of two moments, and somebody can change both between them.
            let fails = |(_, one): &(usize, &Decided)| matches!(one, Decided::PickedFails(None));
            let again: Vec<usize> = decided.iter().enumerate().filter(fails).map(|(no, _)| no).collect();
            if !again.is_empty() {
                again.iter().for_each(|no| candidates[*no].only = None);
                self.add_older(units, &mut candidates, &withdrawn, &[], None)?;
                self.today.forget_said(&self.store.facts);
                for (asker, question, given) in given {
                    self.take(asker.as_deref(), question, given)?;
                }
                self.look_on(&candidates, &mut looks)?;
                let doubted = self.at_doubted();
                for no in again {
                    decided[no] = self.decide(&candidates[no], &looks, &doubted);
                }
            }
            let changed = {
                let (today, from) = self.sources();
                today.changed(&from)
            };
            let is_refused = self.load.as_ref().is_some_and(|state| state.refused.is_some());
            let is_run = |decided: &Decided| matches!(decided, Decided::Is(Verdict::Run(_), _));
            let runs = decided.iter().any(is_run);
            // What was put back since the looks began is a change since their moment, for a unit that runs and for an answer of
            // the plug-in that rests on it. So they serve only where each unit is kept, and else all is found once more.
            if self.world.has_put() && (runs || is_refused || !changed.is_empty()) {
                self.look_anew()?;
                continue;
            }
            if !changed.is_empty() && !is_last {
                is_last = true;
                continue;
            }
            self.runs |= runs;
            let on_load = self.rest_on_load(candidates.iter().zip(&decided));
            let (mut verdicts, mut later) = (Vec::with_capacity(units.len()), Vec::new());
            let mut lists = Map::default();
            for ((candidate, decided), on_load) in candidates.into_iter().zip(decided).zip(on_load) {
                let (mut verdict, mut record) = match decided {
                    Decided::Is(verdict, record) => (verdict, record),
                    Decided::PickedFails(why) => {
                        if let (Some(all), Some(why)) = (against.as_deref_mut(), why) {
                            self.speaks_against(&candidate, why, all.entry(candidate.unit).or_default());
                        }
                        verdicts.push(None);
                        continue;
                    }
                };
                if let Some(question) = record.as_ref().and_then(|record| self.first_of(&changed, &candidate, record)) {
                    verdict = Verdict::Run(self.moved_why(question));
                    record = None;
                }
                let is_own = record.as_ref().is_some_and(|record| candidate.is_own(record));
                let on_load = on_load && record.is_some();
                // The record of one that ran here says itself whether it is good, and the next run asks anew what rests on the load.
                let refused = self.load.as_ref().and_then(|state| state.refused.clone()).filter(|_| on_load && !is_own);
                let has_all_starts = candidate.own.is_some() && self.had_all_starts(candidate.unit);
                let one = if has_all_starts { "an older result of it fits, and" } else { "it" };
                let refused = refused.map(|why| load_refused(one, why));
                let mut waits = None;
                match (refused, &candidate.own) {
                    // Also where an older result would fit and may not be used: from the third start on that is one of this run,
                    // so each start would be the reason for the next one.
                    (refused, Some(own)) if has_all_starts => {
                        let is_good = own.ended == Ended::Done && !self.stay.contains(candidate.unit);
                        let gives = if is_good { self.in_place(own) } else { failed() };
                        waits = match std::mem::replace(&mut verdict, gives) {
                            Verdict::Run(why) => Some(why),
                            _ => refused,
                        };
                        record = Some(own.clone());
                    }
                    (Some(why), _) => (verdict, record) = (Verdict::Run(why), None),
                    _ => {}
                }
                let is_own = record.as_ref().is_some_and(|record| candidate.is_own(record));
                // Of one that stays failed its end says it all.
                if is_own
                    && !self.stay.contains(candidate.unit)
                    && let Some(alone) = candidate.in_the_next_run(false)
                {
                    later.extend(candidate.in_the_next_run(true).map(|next| (alone, next, waits)));
                }
                if is_own && record.as_ref().is_some_and(|record| record.ended != Ended::Done) {
                    self.stay_failed.insert(candidate.unit.to_owned());
                    record = None;
                } else {
                    self.stay_failed.remove(candidate.unit);
                }
                let again = record.as_ref().filter(|_| !is_own).and_then(|record| {
                    let again = self.again(&candidate, record, &looks, &mut lists, at);
                    again.or_else(|| self.in_this_version(record))
                });
                // One that may take over a result of another store does so where that result would hold if it were not forced.
                if self.take_over.contains_key(candidate.unit) {
                    let found = self.unforced(&candidate, &looks, &changed);
                    self.finding.insert(candidate.unit.to_owned(), found);
                    let taking =
                        matches!(verdict, Verdict::Run(_)).then(|| self.taken_over(&candidate, &looks, &changed));
                    match taking.flatten() {
                        Some(record) => drop(self.taking.insert(candidate.unit.to_owned(), record)),
                        None => drop(self.taking.remove(candidate.unit)),
                    }
                }
                let kept = match &verdict {
                    Verdict::Keep { observed_by, outputs } | Verdict::Restore { observed_by, outputs } => {
                        Some((*observed_by, outputs.clone()))
                    }
                    Verdict::Run(_) => None,
                };
                let is_put_back = matches!(verdict, Verdict::Restore { .. });
                let seen = if kept.is_none() { self.seen(&candidate) } else { Map::default() };
                let stamps = if kept.is_none() { self.stamps_of(&candidate.before, &seen) } else { Map::default() };
                let on_load = on_load && kept.is_some();
                if kept.is_none() {
                    self.watch_ways(&candidate, &seen, at);
                }
                let Candidate { unit, asker, asks, before, standpoint, sight, .. } = candidate;
                let (turn, number) = (self.turn, withdrawn.number);
                // A unit that is held again before it has a record may run already, since the first time. And of one that ran and
                // does not start again, all that is known is from before that run.
                let open = self.held.remove(unit).filter(|old| is_own || old.kept.is_none() && !old.ended);
                let held = match open {
                    Some(old) => Held { kept, is_put_back, record, again, on_load, ..old },
                    None => {
                        let (ended, moved, meanwhile, own) = (false, false, None, Own::default());
                        Held {
                            asker,
                            standpoint,
                            asks,
                            before,
                            sight,
                            carried: Vec::new(),
                            seen,
                            stamps,
                            seen_by: SystemTime::now(),
                            at,
                            turn,
                            number,
                            kept,
                            is_put_back,
                            record,
                            again,
                            ended,
                            moved,
                            meanwhile,
                            own,
                            recorded: 0,
                            on_load,
                        }
                    }
                };
                // What is given out is given out under today's number.
                self.held.insert(unit.to_owned(), Held { number, ..held });
                verdicts.push(Some(verdict));
            }
            let is_decided = units.iter().zip(&verdicts).filter(|(_, verdict)| verdict.is_some());
            self.carry(&is_decided.map(|(unit, _)| *unit).collect::<Vec<_>>())?;
            self.note_later(later)?;
            if self.store.withdrawn()?.number == withdrawn.number {
                return Ok((verdicts, withdrawn.number));
            }
        }
    }

    /// Notes of each of these units, which ran in this run and stay as they ended, why the next run does not leave them so,
    /// where it does not: it decides by their record as it is, and by the older ones. Each comes with that record alone, and
    /// with all. Where nothing in that is another one now, the last can say why. The run says it when it ends
    /// ([`Engine::end_run`]), since a unit can still start again for an output of another one.
    fn note_later(&mut self, units: Vec<(Candidate, Candidate, Option<Why>)>) -> Result<()> {
        if units.is_empty() {
            return Ok(());
        }
        let (candidates, waits): (Vec<[Candidate; 2]>, Vec<Option<Why>>) =
            units.into_iter().map(|(alone, next, waits)| ([alone, next], waits)).unzip();
        let candidates = candidates.into_iter().flatten().collect::<Vec<_>>();
        let looks = self.look(&candidates)?;
        let mut is_so = Set::default();
        for (both, waits) in candidates.chunks(2).zip(waits) {
            let [alone, next] = both else { continue };
            let doubted = self.at_doubted();
            let now = self.find_record(alone, &looks, &doubted).err().map(|why| *why);
            let is_now = now.is_some();
            let news = self.changed_for(alone.unit, &mut is_so);
            // The record of a failed run can have what is there now, though it came while the unit ran.
            let is_of_failed = matches!(news, Some(News::Meanwhile { .. }));
            let failed = || is_of_failed.then(|| Why::Excluded(Excluded::failed()));
            let Some(why) = now.or(waits).or_else(failed) else {
                self.later.remove(alone.unit);
                continue;
            };
            let news = news.unwrap_or_else(|| match &why {
                Why::Changed { question, then, now, .. } | Why::Used { question, then, now, .. }
                    if *then != Answer::Unknown && *now != Answer::Unknown =>
                {
                    // No time says since when the plug-in answers something else. One that gets no further start in this run is
                    // out of date by its end, whoever changed that, and nobody else would say so.
                    if is_now && World::answers(question) {
                        if self.had_all_starts(alone.unit) { News::Why } else { News::Nothing }
                    } else {
                        News::After { question: question.clone() }
                    }
                }
                _ => News::Why,
            });
            let is_of_run = |place: usize| alone.records.iter().any(|(own, _)| Rc::ptr_eq(own, &next.records[place].0));
            let starts = self.find_record(next, &looks, &doubted).map_or(true, is_of_run);
            self.later.insert(alone.unit.to_owned(), Later { why, starts, news });
        }
        Ok(())
    }

    /// Whether the run of this record counts as one of the last of its unit: this plug-in and version made it, and it is
    /// complete.
    fn is_a_run_of_now(&self, record: &Record) -> bool {
        let is_of_now = (&record.maker.plugin, &record.maker.version) == (&self.maker.plugin, &self.maker.version);
        is_of_now && record.complete == Complete::Yes
    }

    /// What the last runs of this unit asked, in the lists of their records, each with how many runs before the next one
    /// that was, the latest first ([`Unit::carry_runs`]). It is taken from each record that is there. So a record that is
    /// gone takes nothing away that a later one has, and neither do two runs at once, of which none has what the other asked.
    ///
    /// Of two that were written in the same millisecond nobody knows which one was the last, so both count as that
    /// ([`Ranks`]): then neither holds without what the other one asked.
    fn of_last_runs(&self, unit: &str, runs: usize) -> Vec<(usize, &Notes)> {
        let mut lists = Vec::new();
        let records = self.store.each(unit);
        let mut ranks = Ranks::default();
        let records = records.filter(|record| self.is_a_run_of_now(record));
        for (later, record) in
            records.map(|record| (ranks.newer_than(record), record)).take_while(|(later, _)| *later < runs)
        {
            let itself = record.notes.len() - record.carried.len();
            let before = std::iter::repeat_n(0, itself).chain(record.carried.iter().copied());
            let before = before.map(|before| before.saturating_add(later + 1));
            lists.extend(before.zip(&record.notes).filter(|(before, _)| *before <= runs));
        }
        lists.sort_by_key(|(before, _)| *before);
        lists
    }

    /// Why no record of this unit says all that its last runs asked, where that is so: a file of records that the store could
    /// not read, damaged or of another version, can have a later one (contract, case 52). The unit runs once, as the record of
    /// that run is later than the file. A file older than its newest record says nothing here: that record and the later ones
    /// were made without what the file holds, so what only the run in it asked is not carried, as with any damaged file.
    fn lost(&self, unit: &Unit) -> Option<Excluded> {
        let (at, what) = self.store.unread.as_ref().filter(|_| unit.carry_runs > 0)?;
        let mut records = self.store.each(&unit.unit);
        let newest = records.find(|record| self.is_a_run_of_now(record))?;
        let why = || format!("{what}, and it can have the record of a later run");
        (newest.at_ms <= *at).then(|| Excluded::new(NotUsed::Lacks, why()))
    }

    /// Why this record does not say all that the last runs of the unit asked, where that is so ([`Unit::carry_runs`]).
    fn lacks(&self, candidate: &Candidate, record: &Record) -> Option<Excluded> {
        let lists = self.of_last_runs(candidate.unit, candidate.carry_runs);
        if lists.is_empty() {
            return None;
        }
        let facts = &self.store.facts;
        let question_of = |note: &NoteNo| facts.notes.get(*note).question;
        let has: Set<QuestionNo> =
            record.notes.iter().flat_map(|list| list.iter()).chain(&candidate.before).map(question_of).collect();
        let mut asked = lists.iter().flat_map(|(_, list)| list.iter()).map(question_of);
        let other = asked.find(|question| !has.contains(question))?;
        let why = format!("another run asked {}, and this one did not", text(facts.questions.get(other)));
        Some(Excluded::new(NotUsed::Lacks, why))
    }

    /// Finds the answers of now to what the last runs of these units asked, for those that run and carry it into the record
    /// of that run ([`Unit::carry_runs`]), each question once. The plug-in is asked in one request for all.
    fn carry(&mut self, units: &[&Unit]) -> Result<()> {
        self.most_runs = units.iter().map(|unit| unit.carry_runs).chain([self.most_runs]).max().unwrap_or(0);
        let facts = &self.store.facts;
        let mut carried = Vec::new();
        let mut of_asker: BTreeMap<Option<AskerNo>, Vec<QuestionNo>> = BTreeMap::new();
        for unit in units.iter().filter(|unit| unit.carry_runs > 0) {
            // One that is held again may run already, and has its answers from before it started.
            let runs = |held: &&Held| held.kept.is_none() && held.carried.is_empty();
            let Some(held) = self.held.get(&unit.unit).filter(runs) else { continue };
            let mut questions: Set<QuestionNo> =
                held.before.iter().map(|note| facts.notes.get(*note).question).collect();
            let lists = self.of_last_runs(&unit.unit, unit.carry_runs).into_iter();
            let notes = lists.flat_map(|(before, list)| list.iter().map(move |note| (before, *note)));
            let all = notes.map(|(before, note)| (before, facts.notes.get(note).question));
            let new: Vec<(usize, QuestionNo)> = all.filter(|(_, question)| questions.insert(*question)).collect();
            of_asker.entry(held.asker).or_default().extend(new.iter().map(|(_, question)| *question));
            carried.push((&unit.unit, held.asker, new));
        }
        self.find_all(&of_asker)?;
        for (unit, asker, questions) in carried {
            let note = |(before, question)| {
                let answer = self.answer(asker, question).clone();
                (before, self.store.facts.notes.number(Note { question, answer, for_all: None }))
            };
            let notes = questions.into_iter().map(note).collect();
            self.held.entry(unit.clone()).and_modify(|held| held.carried = notes);
        }
        Ok(())
    }

    /// Looks after the directories on the way to what this unit is known to use, while it runs.
    fn watch_ways(&self, candidate: &Candidate, seen: &Map<QuestionNo, Answer>, at: Moment) {
        let facts = &self.store.facts;
        let known = candidate.before.iter().map(|note| facts.question(*note));
        for question in known.chain(seen.keys().map(|question| facts.questions.get(*question))) {
            let of_output = match question {
                Question::Output(unit, name) => match self.settled.get(unit).and_then(|one| one.outputs.get(name)) {
                    Some(Kept::Path(path, content)) => Some(self.world.question(path, content)),
                    _ => continue,
                },
                _ => None,
            };
            self.world.watch_way(of_output.as_ref().unwrap_or(question), at);
        }
    }

    /// Keeps looks in [`Engine::hold`] from now on: the engine starts every unit itself, so it knows when one may write. Those
    /// that an earlier run of this engine kept end here: somebody can have edited a file since.
    pub fn share_looks(&self) {
        self.world.moved();
        self.world.share_looks();
    }

    /// Runs `work`, which starts no unit and writes nothing, with looks kept as in [`Engine::share_looks`]. Where they were
    /// not kept before, they are dropped after it: the caller can change a file next, and the engine has to see that.
    pub fn with_shared_looks<R>(&mut self, work: impl FnOnce(&mut Self) -> R) -> R {
        if self.world.shares_looks() {
            return work(self);
        }
        self.world.share_looks();
        let done = work(self);
        self.world.stop_sharing_looks();
        done
    }

    /// How many looks were at a path that had been looked at before ([`World::looked_again`]).
    /// With nothing changed, none.
    pub fn looked_again(&self) -> usize {
        self.world.looked_again()
    }

    /// How many answers about the project were worked out before for the same looks ([`World::answered_again`]).
    pub fn answered_again(&self) -> usize {
        self.world.answered_again()
    }

    /// How many paths were looked at, each once ([`World::paths_looked_at`]).
    pub fn paths_looked_at(&self) -> usize {
        self.world.paths_looked_at()
    }

    /// The files that somebody had open for writing when this run or status read them last ([`World::held_open`]).
    pub fn held_open(&self) -> Vec<PathBuf> {
        self.world.held_open()
    }

    /// The first question of this record that is among these.
    fn first_of(&self, changed: &Set<Key>, candidate: &Candidate, record: &Record) -> Option<QuestionNo> {
        if changed.is_empty() {
            return None;
        }
        let notes = record.notes.iter().flat_map(|list| list.iter()).chain(&candidate.sight.loose);
        let questions = notes.map(|note| self.store.facts.notes.get(*note).question);
        questions.into_iter().find(|one| changed.contains(&(None, *one)) || changed.contains(&(candidate.asker, *one)))
    }

    /// What the engine finds now for the questions of the newest record that it answers itself, whether that may be used or
    /// not. A run that asks them again then has something to compare.
    fn seen(&self, candidate: &Candidate) -> Map<QuestionNo, Answer> {
        let newest =
            candidate.records.iter().take(1).flat_map(|(record, _)| &record.notes).flat_map(|list| list.iter());
        let questions = newest.map(|note| self.store.facts.notes.get(*note).question);
        let answer = |question: QuestionNo| {
            let of = self.store.facts.questions.get(question);
            let found = self.today.for_all(question).map(|found| found.answer.clone());
            Some((question, found.or_else(|| self.world.answer(of))?))
        };
        let own = questions.filter(|question| World::answers(self.store.facts.questions.get(*question)));
        own.filter_map(answer).collect()
    }

    /// The stamp and the most links of the file of each of these answers, where what was found out about the file says that it
    /// had that answer: those known before the unit runs, and those of [`Engine::seen`]. They are from before it runs, and the
    /// look after it can note other ones ([`World::known_stamp`]).
    fn stamps_of(
        &self,
        before: &[NoteNo],
        seen: &Map<QuestionNo, Answer>,
    ) -> Map<QuestionNo, (world::Stamp, u64, Answer)> {
        let facts = &self.store.facts;
        let known = before.iter().map(|note| facts.notes.get(*note)).map(|note| (note.question, &note.answer));
        let with_stamp = |(question, answer): (QuestionNo, &Answer)| {
            let Answer::Found(found) = answer else { return None };
            let (stamp, links) = self.world.known_stamp(facts.questions.get(question), found)?;
            Some((question, (stamp, links, answer.clone())))
        };
        known.chain(seen.iter().map(|(question, answer)| (*question, answer))).filter_map(with_stamp).collect()
    }

    fn text(&self, question: QuestionNo) -> String {
        text(self.store.facts.questions.get(question))
    }

    fn question(&self, question: QuestionNo) -> Question {
        self.store.facts.questions.get(question).clone()
    }

    fn changed_while_it_ran(&self, question: QuestionNo) -> Missing {
        changed_while_it_ran(self.store.facts.questions.get(question))
    }

    fn take(&mut self, asker: Option<&str>, question: &Question, given: &Given) -> Result<()> {
        let number = self.number(question.clone());
        let asker = asker.map(|asker| self.today.asker(asker));
        let full = match given.clone() {
            Given::Full(full) => full,
            Given::Answer(answer) => Full {
                answer: Some(answer),
                text: None,
                value: None,
                file: None,
                by_asker: false,
                rests_on: Vec::new(),
                complete: Complete::Unsaid,
            },
            Given::First { .. } => return Err(Error::new(format!("the host found no answer to {}", text(question)))),
        };
        let (today, mut from) = self.sources();
        let found = found(&mut from, number, full, &mut Search::nothing())?;
        if today.insert(asker, number, found) {
            Ok(())
        } else {
            Err(Error::new(format!("the host found two answers to {}, so nothing holds", text(question))))
        }
    }

    /// The answer for a unit with this asker. An answer that depends on who asks is not known to a unit without one.
    fn answer(&self, asker: Option<AskerNo>, question: QuestionNo) -> &Answer {
        match self.today.for_all(question) {
            Some(found) if found.by_asker && asker.is_none() => &Answer::Unknown,
            _ => self.today.answer(asker, question),
        }
    }

    /// Finds what is known of each unit before it runs, and the records that may hold: the newest, and older ones for which
    /// the known questions had the same answers.
    fn candidates<'u>(&mut self, units: &[&'u Unit], withdrawn: &Withdrawn) -> Result<Vec<Candidate<'u>>> {
        // First, because what is known of a unit can rest on a list.
        let sights = self.sights(units)?;
        let first =
            units.iter().flat_map(|unit| [Question::MayKeep(unit.unit.clone()), Question::Asks(unit.unit.clone())]);
        let first: Vec<QuestionNo> = first.map(|question| self.number(question)).collect();
        if self.plugin.is_none() {
            for asks in first.iter().skip(1).step_by(2) {
                if self.today.for_all(*asks).is_none() {
                    self.today.insert(None, *asks, Found::plain(Answer::Found(String::new())));
                }
            }
        }
        self.find(None, &first)?;
        let mut candidates = Vec::with_capacity(units.len());
        let mut of_asker: BTreeMap<Option<AskerNo>, Vec<QuestionNo>> = BTreeMap::new();
        let names_a_load = self.plugin.as_deref().and_then(Plugin::reads_from).is_some();
        for (unit, first) in units.iter().copied().zip(first.chunks(2)) {
            if let Some(standpoint) = unit.standpoint.as_ref().filter(|_| names_a_load && unit.asker.is_some()) {
                refuse_standpoint(&unit.unit, standpoint)?;
            }
            let asks: Option<Asks> = self.read(first[1])?;
            let asks = asks.or_else(|| self.plugin.as_deref_mut()?.asks(&unit.unit)).unwrap_or_default();
            let asker = unit.asker.as_deref().map(|asker| self.today.asker(asker));
            let known = asks.asks.iter().map(|question| self.number(question.clone()));
            let questions: Vec<QuestionNo> = first.iter().copied().chain(known).collect();
            of_asker.entry(asker).or_default().extend(&questions);
            if let Some((_, record)) = self.ran_in_this(&unit.unit) {
                // Only its answer of now says on what it rests, and so whether others make that.
                let facts = &self.store.facts;
                let asked =
                    record.notes.iter().flat_map(|list| list.iter()).map(|note| facts.notes.get(*note).question);
                let own = asked.filter(|question| matches!(facts.questions.get(*question), Question::Own(..)));
                of_asker.entry(asker).or_default().extend(own);
            }
            let standpoint = unit.standpoint.clone().map(|question| self.number(question));
            of_asker.entry(None).or_default().extend(standpoint);
            candidates.push((unit, asker, asks, questions, standpoint));
        }
        self.find_all(&of_asker)?;
        let candidates =
            candidates.into_iter().zip(sights).map(|((unit, asker, asks, questions, standpoint), sight)| {
                let mut note = |asker, question| {
                    let answer = self.answer(asker, question).clone();
                    self.store.facts.notes.number(Note { question, answer, for_all: None })
                };
                let before: Vec<NoteNo> = questions.into_iter().map(|question| note(asker, question)).collect();
                let standpoint = standpoint.map(|question| note(None, question));
                let standpoint = standpoint.filter(|note| self.store.facts.notes.get(*note).answer != Answer::Unknown);
                // One that may not be used, such as that of a run that failed, takes no place from one that may.
                let may_hold = |record: &&Rc<Record>| self.excluded(record, withdrawn).is_none();
                let older = self.older_of_same(&unit.unit, &before).filter(may_hold).take(OLDER);
                let records = self.results(&unit.unit).take(LOOKED_AT).chain(older);
                let lost = self.lost(unit);
                let why_not = |record: &Record| self.excluded(record, withdrawn).or_else(|| lost.clone());
                let mut records: Vec<_> = records.map(|record| (record.clone(), why_not(record))).collect();
                let own = self.ran_already(&unit.unit, withdrawn);
                let its = own.as_ref().and_then(|own| records.iter_mut().find(|(one, _)| one.first() == own.first()));
                let ran = its.zip(own.clone()).map(|(its, own)| {
                    let (is_whole, sees) = (own.complete == Complete::Yes, own.sees.clone());
                    let (record, why) = std::mem::replace(its, (own, None));
                    its.1 = why.clone().filter(|_| !is_whole);
                    if record.ended == Ended::Done {
                        return (record, why);
                    }
                    // That it failed is told as its end. What changed since says more. Its record does not say what it saw in part.
                    (Rc::new(Record { sees, ..Record::clone(&record) }), None)
                });
                // A run that failed is never kept, and says nothing of what changed since a good one: it is asked last.
                let (good, failed): (Vec<_>, Vec<_>) =
                    records.into_iter().partition(|(record, _)| record.ended == Ended::Done);
                let records = good.into_iter().chain(failed).collect();
                Candidate {
                    unit: &unit.unit,
                    asker,
                    asks,
                    before,
                    standpoint,
                    sight,
                    records,
                    own,
                    ran,
                    carry_runs: unit.carry_runs,
                    only: None,
                }
            });
        Ok(candidates.collect())
    }

    /// The records of this unit that are not among the newest and have these answers to what is known of it before it runs. Of
    /// the others none holds.
    fn older_of_same(&self, unit: &str, before: &[NoteNo]) -> impl Iterator<Item = &Rc<Record>> {
        let others = self.in_order(unit).skip(LOOKED_AT);
        others.filter(move |look| has_known(look.first_list(), before)).map(Listed::record)
    }

    /// Adds to each of these units of which no record was picked all other records that can hold, however many there are:
    /// else a unit would run although the store has its result. Those are left out against which something speaks that the engine
    /// answers itself, as the content of a file, so the plug-in is asked about the rest alone. They come last, so the newest
    /// ones say why a unit runs. Where the outputs of an older one are there, that one says it ([`Engine::stands_on`]), and is
    /// added too.
    ///
    /// Of a unit of which no newer record can hold (`tried`, [`Engine::pick`]), the first of them is picked against which no
    /// answer speaks that was found when an earlier pick did not hold.
    fn add_older(
        &mut self,
        units: &[&Unit],
        candidates: &mut [Candidate],
        withdrawn: &Withdrawn,
        tried: &[usize],
        against: Option<&HashMap<&str, Against>>,
    ) -> Result<()> {
        let (mut older, mut there): (Vec<(usize, Rc<Record>)>, Vec<_>) = (Vec::new(), Vec::new());
        for (no, (unit, one)) in units.iter().zip(&*candidates).enumerate() {
            if one.only.is_some() || !self.store.has_older(one.unit) || self.lost(unit).is_some() {
                continue;
            }
            let is_new = |record: &&Rc<Record>| !one.records.iter().any(|(has, _)| Rc::ptr_eq(has, record));
            let others = self.older_of_same(one.unit, &one.before).filter(is_new);
            let usable = others.filter(|record| self.excluded(record, withdrawn).is_none());
            older.extend(usable.map(|record| (no, record.clone())));
            if !one.records.iter().any(|(record, _)| self.is_there(record)) {
                let mut others = self.results(one.unit).filter(is_new);
                there.extend(others.find(|record| self.is_there(record)).map(|record| (no, record.clone())));
            }
        }
        let (mut states, mut asked, mut is_other) = (self.states_now(), Vec::new(), Map::default());
        for place in 0.. {
            let lists: Vec<Notes> = older.iter().filter_map(|(_, record)| record.notes.get(place)).cloned().collect();
            if lists.is_empty() {
                break;
            }
            self.find_others(lists.iter(), &mut states, &mut asked, &mut is_other)?;
            older.retain(|(_, record)| record.notes.get(place).is_none_or(|list| !is_other[&list.as_ptr()]));
        }
        self.keep_states(states, asked);
        for of_unit in older.chunk_by(|(one, _), (other, _)| one == other) {
            let no = of_unit[0].0;
            let Candidate { unit, records, only, .. } = &mut candidates[no];
            let place = records.len();
            records.extend(of_unit.iter().map(|(_, record)| (record.clone(), None)));
            if tried.contains(&no) {
                let against = against.and_then(|against| against.get(*unit));
                let first = of_unit.iter().position(|(_, record)| !self.speaks(against, record));
                *only = first.map(|after| place + after);
            }
        }
        for (no, record) in there {
            let records = &mut candidates[no].records;
            if !records.iter().any(|(has, _)| Rc::ptr_eq(has, &record)) {
                let why_not = self.excluded(&record, withdrawn);
                records.push((record, why_not));
            }
        }
        Ok(())
    }

    /// Notes in `is_other` which of these lists have an answer that is another one now, of those that the engine finds itself.
    /// Records share lists, so each list is looked at once.
    fn find_others<'l>(
        &mut self,
        lists: impl Iterator<Item = &'l Notes>,
        states: &mut [State],
        asked: &mut Vec<NoteNo>,
        is_other: &mut Map<*const NoteNo, bool>,
    ) -> Result<()> {
        let mut new: Vec<&Notes> = lists.filter(|list| !is_other.contains_key(&list.as_ptr())).collect();
        new.sort_unstable_by_key(|list| list.as_ptr());
        new.dedup_by_key(|list| list.as_ptr());
        let of_engine = |list: &&Notes| list.iter().copied().filter(|note| self.engine_answers(*note)).collect();
        let notes: Vec<Vec<NoteNo>> = new.iter().map(of_engine).collect();
        self.find_notes(states, asked, notes.iter().flatten().copied())?;
        let fails = |notes: &Vec<NoteNo>| notes.iter().any(|note| states[*note as usize] == State::Fails);
        is_other.extend(new.iter().map(|list| list.as_ptr()).zip(notes.iter().map(fails)));
        Ok(())
    }

    /// Finds the answers for each of these askers. The plug-in is asked in one request what is the same for all.
    fn find_all(&mut self, of_asker: &BTreeMap<Option<AskerNo>, Vec<QuestionNo>>) -> Result<()> {
        let all: Vec<QuestionNo> = of_asker.values().flatten().copied().collect();
        self.find(None, &all)?;
        of_asker.iter().try_for_each(|(asker, questions)| self.find(*asker, questions))
    }

    /// Picks of each of these units with several usable records the newest against which nothing speaks that the engine
    /// answers itself, as the content of a file, and no answer that was found when an earlier pick did not hold (`against`). It
    /// asks the plug-in nothing. Where a unit has no such record, nothing is picked: it gives the places of those units. A record
    /// that was found last not to hold by what its unit sees now, from the same lists, is passed over too: those lists refuse it
    /// again ([`Engine::refused_before`]). So a run after going back compares no list for a newer record that it refused before.
    ///
    /// Where the picked one holds, it is the one that [`decide`] finds among all, since no newer one does. One that may take over
    /// a result says what each store has, so all of its records count.
    fn pick(&mut self, candidates: &mut [Candidate], against: &HashMap<&str, Against>) -> Result<Vec<usize>> {
        let several = |one: &Candidate| {
            let first = one.usable_from(0).filter(|_| !self.take_over.contains_key(one.unit))?;
            one.usable_from(first + 1).map(|_| first)
        };
        let mut open: Vec<(usize, usize)> =
            candidates.iter().enumerate().filter_map(|(no, one)| Some((no, several(one)?))).collect();
        if open.is_empty() {
            return Ok(Vec::new());
        }
        let mut tried: Vec<usize> = open.iter().map(|(no, _)| *no).collect();
        let refused = self.refused_before(candidates)?;
        let is_refused = |no: usize, place: usize| refused.contains(&(no, place));
        let (mut states, mut asked) = (self.states_now(), Vec::new());
        let mut is_other: Map<*const NoteNo, bool> = Map::default();
        while !open.is_empty() {
            // What the plug-in said already speaks against a result before anybody looks at its files.
            for (no, place) in &mut open {
                let (one, against) = (&candidates[*no], against.get(candidates[*no].unit));
                let speaks = |place: usize, record: &Record| self.speaks(against, record) || is_refused(*no, place);
                while one.records.get(*place).is_some_and(|(record, _)| speaks(*place, record)) {
                    *place = one.usable_from(*place + 1).unwrap_or(usize::MAX);
                }
            }
            open.retain(|(no, place)| *place < candidates[*no].records.len());
            let lists = open.iter().flat_map(|(no, place)| candidates[*no].records[*place].0.notes.iter());
            self.find_others(lists, &mut states, &mut asked, &mut is_other)?;
            let mut next = Vec::new();
            for (no, place) in open {
                let one = &candidates[no];
                if one.records[place].0.notes.iter().any(|list| is_other[&list.as_ptr()]) {
                    next.extend(one.usable_from(place + 1).map(|place| (no, place)));
                } else {
                    candidates[no].only = Some(place);
                }
            }
            open = next;
        }
        self.keep_states(states, asked);
        tried.retain(|no| candidates[*no].only.is_none());
        Ok(tried)
    }

    /// Whether an answer that was found when an earlier pick did not hold is another one than this record has.
    fn speaks(&self, against: Option<&Against>, record: &Record) -> bool {
        let Some(now) = against else { return false };
        record.notes.iter().flat_map(|list| list.iter()).any(|note| {
            let note = self.store.facts.notes.get(*note);
            now.get(&note.question).is_some_and(|now| !holds(&note.answer, now))
        })
    }

    /// Notes what speaks against the picked record of this unit, which does not hold for this answer of it (`why`): that one,
    /// and each other one that the plug-in gave otherwise in this turn. It serves only to pick the next one ([`Engine::pick`]),
    /// for which all is asked anew.
    fn speaks_against(&self, candidate: &Candidate, why: NoteNo, against: &mut Against) {
        let Some(place) = candidate.only else { return };
        for number in candidate.records[place].0.notes.iter().flat_map(|list| list.iter()) {
            let note = self.store.facts.notes.get(*number);
            let now = self.answer(candidate.asker, note.question);
            if *number == why || !self.engine_answers(*number) && *now != Answer::Unknown && *now != note.answer {
                against.insert(note.question, now.clone());
            }
        }
    }

    /// Finds all that has to be known to decide about these units, and looks at each list of notes once. What only the plug-in
    /// answers is asked first, for all lists at once, so this asks it no more often. A record holds up to its first note that
    /// does not, and nothing after that note decides: so the engine looks at what it answers itself only up to the first
    /// answer of the plug-in that is another one, and at a record's later lists only while the lists before them hold.
    fn look(&mut self, candidates: &[Candidate]) -> Result<Map<*const NoteNo, Look>> {
        let mut looks = Map::default();
        self.lists.forget_faults();
        self.look_on(candidates, &mut looks)?;
        Ok(looks)
    }

    /// The same once more in one turn, where more records of these units are to be looked at than before. What was found then
    /// (`looks`) stays, of each list and of each record, as the looks are the same. Both are found by the address of what they
    /// are about, so no record of these units may have gone since.
    fn look_on(&mut self, candidates: &[Candidate], looks: &mut Map<*const NoteNo, Look>) -> Result<()> {
        let records = candidates.iter().flat_map(Candidate::looked_at).filter(|record| !record.notes.is_empty());
        let records: Vec<&Record> = records.map(|record| &**record).collect();
        let mut states = self.states_now();
        let mut asked = Vec::new();
        let lists = records.iter().flat_map(|record| record.notes.iter());
        let all = lists.filter(|list| !looks.contains_key(&list.as_ptr())).flat_map(|list| list.iter());
        let is_open = |note: &NoteNo| states[*note as usize] == State::NotAsked;
        let of_plugin = all.copied().filter(|note| is_open(note) && !self.engine_answers(*note));
        let of_plugin: Vec<NoteNo> = of_plugin.collect();
        self.find_notes(&mut states, &mut asked, of_plugin)?;
        let mut open: Vec<(&Record, usize)> = records.iter().map(|record| (*record, 0)).collect();
        while !open.is_empty() {
            let lists = open.iter().map(|(record, place)| &record.notes[*place]);
            let lists: Map<*const NoteNo, &Notes> =
                lists.filter(|list| !looks.contains_key(&list.as_ptr())).map(|list| (list.as_ptr(), list)).collect();
            let mut notes = Vec::new();
            for list in lists.values() {
                // All of the plug-in's answers are known now, so a failed one is a real failure, not one still asked.
                let fails = |note: &NoteNo| states[*note as usize] == State::Fails && !self.engine_answers(*note);
                notes.extend(list.iter().take(list.iter().position(fails).unwrap_or(list.len())));
            }
            self.find_notes(&mut states, &mut asked, notes)?;
            looks.extend(lists.iter().map(|(place, list)| (*place, Look::at(list, &states))));
            open.retain_mut(|(record, place)| {
                let holds = looks[&record.notes[*place].as_ptr()].fails.is_none();
                *place += 1;
                holds && *place < record.notes.len()
            });
        }
        self.keep_states(states, asked);
        self.ask_askers(candidates, looks)?;
        self.look_at_views(candidates, looks)
    }

    /// What each note comes to by the looks of now. What was found with these looks in an earlier turn stays found.
    fn states_now(&mut self) -> Vec<State> {
        let mut states = std::mem::take(&mut self.states);
        let looks = self.world.looks_number();
        if self.states_of != looks {
            match self.states_of.and_then(|of| self.world.gone_since(of)) {
                Some(gone) => {
                    let facts = &self.store.facts;
                    let gone: Set<QuestionNo> = gone.iter().filter_map(|one| facts.questions.find(one)).collect();
                    for (note, state) in facts.notes.all().iter().zip(&mut states) {
                        if *state != State::NotAsked && gone.contains(&note.question) {
                            *state = State::NotAsked;
                        }
                    }
                }
                None => states.clear(),
            }
            self.states_of = looks;
        }
        states.resize(self.store.facts.notes.len(), State::NotAsked);
        states
    }

    /// Keeps these states for the turns that come: what the engine found with looks that it keeps stays found.
    fn keep_states(&mut self, mut states: Vec<State>, asked: Vec<NoteNo>) {
        for note in asked {
            if !self.today.is_steady(self.store.facts.notes.get(note).question) {
                states[note as usize] = State::NotAsked;
            }
        }
        self.states = states;
    }

    /// Whether the engine answers the question of this note itself.
    fn engine_answers(&self, note: NoteNo) -> bool {
        World::answers(self.store.facts.questions.get(self.store.facts.notes.get(note).question))
    }

    /// Finds the answers to the questions of those of these notes that nobody asked yet in this look, and what each comes to.
    fn find_notes(
        &mut self,
        states: &mut [State],
        asked: &mut Vec<NoteNo>,
        notes: impl IntoIterator<Item = NoteNo>,
    ) -> Result<()> {
        let mut new = Vec::new();
        for note in notes {
            // A note found in an earlier round keeps its state; one that is new is marked so it comes once.
            if states[note as usize] == State::NotAsked {
                states[note as usize] = State::Fails;
                new.push(note);
            }
        }
        asked.extend(&new);
        let mut questions: Vec<QuestionNo> =
            new.iter().map(|note| self.store.facts.notes.get(*note).question).collect();
        questions.sort_unstable();
        questions.dedup();
        self.find(None, &questions)?;
        for note in new {
            states[note as usize] = self.state(self.store.facts.notes.get(note));
        }
        Ok(())
    }

    /// Asks what the records of these units need for one asker. A unit runs at the first answer that differs, so it is asked
    /// in parts, in the order of the record: for all units their first part, and then a larger one for those that are open.
    fn ask_askers(&mut self, candidates: &[Candidate], looks: &Map<*const NoteNo, Look>) -> Result<()> {
        let walk = |candidate: &Candidate| {
            let compared = |record: &Record| {
                let same = candidate.sees_the_same(record);
                let (mut notes, mut fails) = (Vec::new(), false);
                for list in record.notes.iter() {
                    let look = &looks[&list.as_ptr()];
                    let depends = look.depends.iter().filter(|(_, for_all)| !(same && *for_all));
                    notes.extend(depends.map(|(place, _)| list[*place]));
                    fails = look.fails.is_some();
                    if fails {
                        break;
                    }
                }
                Compared { notes, held: 0, fails }
            };
            Walk::new(candidate.asker?, candidate.looked_at().map(|record| compared(record)).collect())
        };
        let mut walks: Vec<Walk> = candidates.iter().filter_map(walk).collect();
        let mut size = self.part;
        while !walks.is_empty() {
            let mut of_asker: BTreeMap<AskerNo, Set<QuestionNo>> = BTreeMap::new();
            for walk in &walks {
                let questions = walk.part(size).iter().map(|note| self.store.facts.notes.get(*note).question);
                of_asker.entry(walk.asker).or_default().extend(questions);
            }
            let sorted = |questions: Set<QuestionNo>| {
                let mut questions: Vec<QuestionNo> = questions.into_iter().collect();
                questions.sort_unstable();
                questions
            };
            let asks: Vec<_> = of_asker.into_iter().map(|(asker, questions)| (asker, sorted(questions))).collect();
            let (today, mut from) = self.sources();
            today.find_many(&mut from, &asks)?;
            let behind = |walk: Walk| {
                let asker = Some(walk.asker);
                walk.behind(size, |note| {
                    let note = self.store.facts.notes.get(*note);
                    holds(&note.answer, self.answer(asker, note.question))
                })
            };
            walks = walks.into_iter().filter_map(behind).collect();
            size = size.saturating_mul(PART);
        }
        Ok(())
    }

    /// What a note comes to today, for every asker.
    fn state(&self, note: &Note) -> State {
        match self.today.for_all(note.question) {
            _ if note.answer == Answer::Unknown => State::Fails,
            Some(now) if now.by_asker => match &note.for_all {
                Some(then) if holds(then, &now.answer) => State::SameForAll,
                _ => State::Depends,
            },
            Some(now) if holds(&note.answer, &now.answer) => State::Holds,
            _ => State::Fails,
        }
    }

    /// The record of a unit that holds with today's answers for all, where the asker had to be asked again because one of
    /// them, or its standpoint, is another one now. Without it the asker would be asked each time until the unit runs.
    fn again(
        &mut self,
        candidate: &Candidate,
        record: &Record,
        looks: &Map<*const NoteNo, Look>,
        lists: &mut Map<*const NoteNo, Notes>,
        at: Moment,
    ) -> Option<Record> {
        candidate.standpoint.and(candidate.asker)?;
        let same = candidate.sees_the_same(record);
        let is_spared = |for_all: bool| same && for_all;
        let spared = |list: &Notes| looks[&list.as_ptr()].depends.iter().all(|(_, for_all)| is_spared(*for_all));
        if record.notes.iter().all(spared) {
            return None;
        }
        let depends = record.notes.iter().flat_map(|list| {
            let question = |place: usize| self.store.facts.notes.get(list[place]).question;
            looks[&list.as_ptr()].depends.iter().map(move |(place, for_all)| (question(*place), is_spared(*for_all)))
        });
        let depends: Set<(QuestionNo, bool)> = depends.collect();
        let mut seen = Map::default();
        let (today, from) = self.sources();
        let made = today.made(&from);
        // This record is for a later run: what it rests on is looked at anew where the kept look is older than the request.
        let fresh = today.asked_at();
        let mut is_same =
            |key| from.world.anew_since(fresh, || today.since(&from, key, at, made, &mut seen)) == Since::Same;
        // The two answers to a question were found one after the other. They belong together only if nothing changed.
        // Where the asker was spared, both are as the record has them already.
        let belong = |(question, is_spared): &(QuestionNo, bool)| {
            *is_spared || is_same((None, *question)) && is_same((candidate.asker, *question))
        };
        if !depends.iter().all(belong) {
            return None;
        }
        let notes = record.notes.iter().map(|list| {
            let with = || with_for_all(&self.today, &mut self.store.facts, list);
            lists.entry(list.as_ptr()).or_insert_with(with).clone()
        });
        let notes: Vec<Notes> = notes.collect();
        let is_new = !same || notes != record.notes;
        let (id, of) = (String::new(), Some(record.first().to_owned()));
        is_new.then(|| Record { id, of, standpoint: candidate.standpoint, notes, ..record.clone() })
    }

    /// The same record for this version of the engine to write, where the version before wrote it. The next version reads this
    /// one, and not that before.
    fn in_this_version(&self, record: &Record) -> Option<Record> {
        let again = || Record { id: String::new(), of: Some(record.first().to_owned()), ..record.clone() };
        self.store.is_of_before(record).then(again)
    }

    /// Whether this unit runs whatever holds, or takes over a result of another store in place of that.
    fn is_forced(&self, unit: &str) -> bool {
        self.forces_all || self.forced.contains(unit) || self.take_over.contains_key(unit)
    }

    /// The verdict, and the record that holds.
    fn decide(&self, candidate: &Candidate, looks: &Map<*const NoteNo, Look>, doubted: &Writes) -> Decided {
        let found = match candidate.only {
            None => self.find_record(candidate, looks, doubted),
            Some(place) => match self.fails(candidate, looks, doubted, &candidate.records[place].0) {
                None => Ok(place),
                // Why the unit runs, or which other one holds, is found with other answers.
                Some(why) => return Decided::PickedFails(why),
            },
        };
        let record = match found {
            Ok(place) => &candidate.records[place].0,
            Err(why) => return Decided::Is(Verdict::Run(*why), None),
        };
        let is_own = candidate.is_own(record);
        if is_own && record.ended != Ended::Done {
            return Decided::Is(failed(), Some(record.clone()));
        }
        if !is_own && self.is_forced(candidate.unit) {
            let why = Why::Excluded(Excluded::new(NotUsed::Asked, "it was asked to run"));
            return Decided::Is(Verdict::Run(why), None);
        }
        match self.not_given.get(candidate.unit) {
            Some(why) => Decided::Is(Verdict::Run(why.clone()), None),
            None => Decided::Is(self.in_place(record), Some(record.clone())),
        }
    }

    /// The record of another store that this unit takes over in place of a run ([`Engine::take_over`]): the one that would
    /// hold if the unit were not forced, where it may be taken over. `changed` has what changed while the units were decided.
    fn taken_over(
        &self,
        candidate: &Candidate,
        looks: &Map<*const NoteNo, Look>,
        changed: &Set<Key>,
    ) -> Option<Rc<Record>> {
        // With no question named, the record would keep the answers of its own run: such a unit is only forced.
        let questions = self.take_over.get(candidate.unit).filter(|questions| !questions.is_empty())?;
        let is_plain = candidate.asker.is_none() && candidate.sight.view.is_none() && candidate.own.is_none();
        if !is_plain || self.not_given.contains_key(candidate.unit) {
            return None;
        }
        let place = self.find_record(candidate, looks, &self.at_doubted()).ok()?;
        let record = &candidate.records[place].0;
        let is_whole = record.ended == Ended::Done && record.complete == Complete::Yes && record.sees.is_none();
        if !is_whole || record.standpoint.is_some() || self.store.is_own(record) || candidate.is_own(record) {
            return None;
        }
        if !matches!(self.in_place(record), Verdict::Keep { .. }) || self.first_of(changed, candidate, record).is_some()
        {
            return None;
        }
        let is_refused = self.load.as_ref().is_some_and(|state| state.refused.is_some());
        if is_refused && self.rests_on_load(candidate, record, &mut Map::default()) {
            return None;
        }
        // Each of its questions is an own one of the plug-in, in the first list alone, which no other record shares.
        let facts = &self.store.facts;
        let has = |list: &Notes, question: &Question| list.iter().any(|note| facts.question(*note) == question);
        let (first, rest) = record.notes.split_first()?;
        let is_alone = |question: &Question| {
            matches!(question, Question::Own(..))
                && has(first, question)
                && !rest.iter().any(|list| has(list, question))
        };
        if !questions.iter().all(is_alone) {
            return None;
        }
        // A newer result of this store with the same other answers and other outputs says that the same can make another one.
        let named: Set<QuestionNo> = questions.iter().filter_map(|question| facts.questions.find(question)).collect();
        let others = |record: &Record| -> BTreeSet<(QuestionNo, Answer)> {
            let notes = record.notes.iter().flat_map(|list| list.iter()).map(|note| facts.notes.get(*note));
            notes
                .filter(|note| !named.contains(&note.question))
                .map(|note| (note.question, note.answer.clone()))
                .collect()
        };
        let of = others(record);
        let is_other = |(newer, _): &(Rc<Record>, Option<Excluded>)| {
            self.store.is_own(newer)
                && newer.ended == Ended::Done
                && newer.outputs != record.outputs
                && others(newer) == of
        };
        if candidate.records[..place].iter().any(is_other) {
            return None;
        }
        Some(record.clone())
    }

    /// What the decision of a unit of [`Engine::take_over`] finds as if the unit were not forced ([`Do::found`]): how it
    /// would end, and in each store, by itself, the newest record whose answers hold. `changed` is as for
    /// [`Engine::taken_over`].
    fn unforced(&self, candidate: &Candidate, looks: &Map<*const NoteNo, Look>, changed: &Set<Key>) -> Unforced {
        let refused = self.load.as_ref().and_then(|state| state.refused.clone());
        let grounds = RefCell::new(Map::default());
        let on_load = |record: &Record| self.rests_on_load(candidate, record, &mut grounds.borrow_mut());
        let is_refused = |record: &Rc<Record>| refused.is_some() && !candidate.is_own(record) && on_load(record);
        // As the decision has it, of the records of one store alone.
        let holds = |(record, excluded): &(Rc<Record>, Option<Excluded>)| {
            excluded.is_none()
                && self.change(candidate, looks, record).is_none()
                && self.first_of(changed, candidate, record).is_none()
                && !is_refused(record)
                && self.lacks(candidate, record).is_none()
        };
        let holding = |record: &Record| {
            let outputs = match self.in_place(record) {
                Verdict::Keep { .. } => Lying::InPlace,
                Verdict::Restore { .. } => Lying::PutBack,
                Verdict::Run(_) => return None,
            };
            (record.ended == Ended::Done).then(|| Holding { record: record.id.clone(), outputs })
        };
        // The first place is this store's, then one for each store given.
        let mut stores: Vec<Option<Option<Holding>>> = vec![None; 1 + self.store.given()];
        for entry in &candidate.records {
            let record = &entry.0;
            let place = match self.store.is_own(record) {
                true => Some(0),
                false => self.store.given_from(record).map(|place| place + 1),
            };
            if let Some(store) = place.and_then(|place| stores.get_mut(place)).filter(|store| store.is_none())
                && holds(entry)
            {
                *store = Some(holding(record));
            }
        }
        let mut stores = stores.into_iter().map(Option::flatten);
        let own = stores.next().flatten();
        let keep_from = stores.collect();
        // The verdict of the decision, as [`Engine::decide`] and [`Engine::hold`] give it to one that is not forced.
        let (verdict, record) = match self.find_record(candidate, looks, &self.at_doubted()) {
            Err(why) => (Verdict::Run(*why), None),
            Ok(place) => {
                let record = &candidate.records[place].0;
                let verdict = match self.first_of(changed, candidate, record) {
                    Some(question) => Verdict::Run(self.moved_why(question)),
                    None if candidate.is_own(record) && record.ended != Ended::Done => failed(),
                    None => match (self.not_given.get(candidate.unit), &refused) {
                        (Some(why), _) => Verdict::Run(why.clone()),
                        (None, Some(why)) if is_refused(record) => Verdict::Run(load_refused("it", why.clone())),
                        (None, _) => self.in_place(record),
                    },
                };
                (verdict, Some(record))
            }
        };
        let words = |how: &str, said: Words| (how.to_owned(), said);
        let end = match verdict {
            Verdict::Keep { .. } | Verdict::Restore { .. } if record.is_some_and(|record| on_load(record)) => {
                words("unknown", Words::Text("it rests on the load of the project".to_owned()))
            }
            Verdict::Keep { observed_by, .. } => words("holds", Words::Text(say::seen(observed_by).to_owned())),
            Verdict::Restore { outputs, .. } => {
                let is_gone = |kept: &Kept| match kept {
                    Kept::Path(path, content) => !matches!(self.world.has(path, content), Ok(true)),
                    Kept::Text(_) => false,
                };
                let restores = outputs.iter().filter(|(_, kept)| is_gone(kept)).map(|(name, _)| name.clone()).collect();
                words("restores", Words::Restores { restores })
            }
            Verdict::Run(why) => words("runs", Words::Why(why)),
        };
        Unforced { end, own, keep_from }
    }

    /// Why a unit runs whose record has an answer to this question that changed while the unit was decided.
    fn moved_why(&self, question: QuestionNo) -> Why {
        let why = format!("{} changed while it was decided", self.text(question));
        Why::Excluded(Excluded::new(NotUsed::Moved { question: self.question(question) }, why))
    }

    /// The place of the first record that holds, or what is wrong with the record whose result the unit stands on now
    /// ([`Engine::stands_on`]).
    fn find_record(
        &self,
        candidate: &Candidate,
        looks: &Map<*const NoteNo, Look>,
        doubted: &Writes,
    ) -> std::result::Result<usize, Box<Why>> {
        let records = &candidate.records;
        let entry = |(record, excluded): &(Rc<Record>, Option<Excluded>)| {
            // Whether it lacks something takes longer to find than whether something changed, and says less.
            let changed = if excluded.is_none() { self.change(candidate, looks, record) } else { None };
            let is_open = excluded.is_none() && changed.is_none();
            let lacks = if is_open { self.lacks_or_rests(candidate, doubted, record) } else { None };
            Entry { excluded: excluded.clone().or(lacks), changed: move || changed }
        };
        let failure = match decide(records.iter().map(&entry)) {
            Decision::Reuse(place) => return Ok(place),
            Decision::Run(failure) => failure,
        };
        // A unit that went back to an older result runs for what changed since that one, as its outputs are that result's.
        // What the newest record differs in can be what a person set back. A file that another result left says it itself: the
        // unit runs until somebody deletes that one, whichever result it stands on.
        let is_left_behind =
            matches!(&failure, Some(Failure::Excluded(why)) if matches!(why.kind, NotUsed::LeftBehind { .. }));
        let failure = match self.stands_on(candidate) {
            Some(place) if place > 0 && !is_left_behind => match decide([entry(&records[place])]) {
                Decision::Run(Some(failure)) => Some(failure),
                _ => failure,
            },
            _ => failure,
        };
        // Where something changed, it says that.
        Err(Box::new(match failure {
            None => Why::NoRecord,
            Some(Failure::Excluded(why)) => Why::Excluded(why),
            Some(Failure::Changed(Err(fault))) => self.why(fault),
            Some(Failure::Changed(Ok(note))) => {
                let facts = &self.store.facts;
                let note = facts.notes.get(note);
                let now = self.answer(candidate.asker, note.question);
                Why::Changed {
                    question: facts.questions.get(note.question).clone(),
                    then: note.answer.clone(),
                    now: now.clone(),
                    then_text: facts.text(note.question, &note.answer).cloned(),
                    now_text: facts.text(note.question, now).cloned(),
                }
            }
        }))
    }

    /// Whether this record that may be used does not hold, as [`Engine::find_record`] has it, and the answer that speaks against
    /// it where one does.
    fn fails(
        &self,
        candidate: &Candidate,
        looks: &Map<*const NoteNo, Look>,
        doubted: &Writes,
        record: &Rc<Record>,
    ) -> Option<Option<NoteNo>> {
        let changed = self.change(candidate, looks, record).map(|changed| changed.ok());
        changed.or_else(|| self.lacks_or_rests(candidate, doubted, record).map(|_| None))
    }

    /// Why this record cannot count, each answer of which holds: it lacks something, or it rests on a file that a result left
    /// and of which nobody can tell whose it is. What ran in this run stays, and the next run decides about it.
    fn lacks_or_rests(&self, candidate: &Candidate, doubted: &Writes, record: &Rc<Record>) -> Option<Excluded> {
        self.lacks(candidate, record).or_else(|| {
            let rests = self.rests_on_left(doubted, candidate.asker, record, &candidate.sight.loose);
            rests.filter(|_| !candidate.is_own(record))
        })
    }

    /// The first answer of this record that does not hold now, or what it saw in part that is in no question of it.
    fn change(
        &self,
        candidate: &Candidate,
        looks: &Map<*const NoteNo, Look>,
        record: &Record,
    ) -> Option<std::result::Result<NoteNo, used::Fault>> {
        let same = candidate.sees_the_same(record);
        let changed = record.notes.iter().find_map(|list| {
            let look = &looks[&list.as_ptr()];
            let mut depends = look.depends.iter().filter(|(_, for_all)| !(same && *for_all));
            let changed = depends.find(|(place, _)| {
                let note = self.store.facts.notes.get(list[*place]);
                !holds(&note.answer, self.answer(candidate.asker, note.question))
            });
            changed.map(|(place, _)| *place).or(look.fails).map(|place| list[place])
        });
        changed.map(Ok).or_else(|| self.lists.fault(record, &candidate.sight).map(Err))
    }

    /// The place of the record of a unit that has outputs and whose outputs all lie in their places, the newest first: the result
    /// that the unit stands on now. Of results with the same outputs nobody can say which one that is, and the newest counts.
    /// `None` where the unit has one record or none, or where no record's outputs are all there.
    fn stands_on(&self, candidate: &Candidate) -> Option<usize> {
        candidate.records.get(1)?;
        candidate.records.iter().position(|(record, _)| self.is_there(record))
    }

    /// Whether this record has outputs and they are in their places.
    fn is_there(&self, record: &Record) -> bool {
        !record.outputs.is_empty() && matches!(self.in_place(record), Verdict::Keep { .. })
    }

    fn in_place(&self, record: &Record) -> Verdict {
        let Some(observed_by) = record.observed_by else { return Verdict::Run(Why::Excluded(Excluded::unseen())) };
        let outputs = record.outputs.clone();
        let without = outputs.iter().find_map(|(name, kept)| match kept {
            Kept::Path(path, _) if self.world.places().at(path).is_none() => Some((name, path)),
            _ => None,
        });
        if let Some((name, path)) = without {
            let kind = NotUsed::Output(Gap::OutputNoPlace { output: name.clone() });
            let why = format!("the plug-in does not say where the place of {path} is");
            return Verdict::Run(Why::Excluded(Excluded::new(kind, why)));
        }
        let is_there = |kept: &Kept| match kept {
            // What becomes of one that can't be read, [`Engine::placing`] says.
            Kept::Path(path, content) => matches!(self.world.has(path, content), Ok(true)),
            Kept::Text(_) => true,
        };
        if outputs.values().all(is_there) {
            Verdict::Keep { observed_by, outputs }
        } else {
            Verdict::Restore { observed_by, outputs }
        }
    }

    /// Settles a unit that [`Engine::hold`] said to keep, and changes nothing.
    pub fn settle(&mut self, unit: &str) {
        if let Some((_, outputs)) = self.held.get(unit).and_then(|held| held.kept.clone()) {
            let ats = self.ats_of(&outputs);
            let outputs = self.without_left(unit, outputs);
            self.settle_with(unit, outputs, &ats);
        }
    }

    /// Forbids the result of this record, and of each that has the same result for the same answers.
    pub fn withdraw(&mut self, record: &Record, why: &str) -> Result<()> {
        let ids: BTreeSet<String> = self.store.same(record).iter().map(|one| one.first().to_owned()).collect();
        for id in ids {
            self.store.withdraw(&Withdrawal::Record { id, why: why.to_owned() })?;
        }
        Ok(())
    }

    /// Where each of these outputs is, in their order: `None` for one that is a text, or whose place nobody knows.
    fn ats_of(&self, outputs: &BTreeMap<String, Kept>) -> Vec<Option<At>> {
        let mut ways = Ways::new(&self.world);
        let at = |kept: &Kept| match kept {
            Kept::Path(path, _) => Some(ways.of_output(self.world.places().at(path)?)),
            Kept::Text(_) => None,
        };
        outputs.values().map(at).collect()
    }

    /// Another unit whose output is at one of these paths, or above or below it, with that path. `ats` says where each is
    /// ([`Engine::ats_of`]).
    fn other_maker(&self, unit: &str, outputs: &BTreeMap<String, Kept>, ats: &[Option<At>]) -> Option<Excluded> {
        outputs.iter().zip(ats).find_map(|((name, kept), at)| {
            let (Kept::Path(path, _), Some(at)) = (kept, at) else { return None };
            let other = at.as_output().find_map(|place| self.made.other(place, unit))?;
            let gap = Gap::OutputShared { output: name.clone(), unit: other.to_string() };
            let why = format!("{path} is, wholly or in part, an output of {other} too");
            Some(Excluded::new(NotUsed::Output(gap), why))
        })
    }

    /// Notes the outputs of a unit that has its end, and where each is ([`Engine::ats_of`]). Gives what was noted of it before.
    fn settle_with(&mut self, unit: &str, outputs: BTreeMap<String, Kept>, ats: &[Option<At>]) -> Option<Settled> {
        if let Some(before) = self.settled.get(unit) {
            if before.outputs != outputs {
                self.lists.made_another();
                self.made_otherwise.insert(unit.to_owned());
            }
            self.made.retain(|other| other != unit);
        }
        self.note_made(unit, ats);
        // A unit that can read them starts after the next decision, whose tick of the clock gives their moment.
        self.settled_since.push(unit.to_owned());
        self.settled.insert(unit.to_owned(), Settled { turn: self.turn, at: None, outputs, marks: OnceCell::new() })
    }

    /// Whether the last end of this unit gave it other outputs than the end before it in this run, as an older result with another
    /// text that keeps it once more. Who read the outputs of the end before can have read another thing than is there now. Says
    /// it once.
    pub fn made_otherwise(&mut self, unit: &str) -> bool {
        self.made_otherwise.remove(unit)
    }

    /// What [`Engine::made_otherwise`] says the next time.
    pub(crate) fn is_made_otherwise(&self, unit: &str) -> bool {
        self.made_otherwise.contains(unit)
    }

    /// Notes the paths that a run of this unit wrote and that no output stands for, or at which the engine took away what another
    /// result of it had left ([`Engine::clear_left`]). They are no outputs: the engine keeps nothing of them and lets two units
    /// write the same one. They say only that whoever asks about such a path reads from this unit, so [`crate::drive`] decides
    /// that one again once this one has ended. A directory that it only made counts for that too, since a list of it changed.
    fn note_touched(&mut self, unit: &str, touched: &[Below], only_made: &BTreeSet<&Below>) {
        let mut ways = Ways::new(&self.world);
        let mut paths: Vec<(PathBuf, bool)> = Vec::new();
        for path in touched {
            let Some(at) = self.world.places().at(path) else { continue };
            let is_made = only_made.contains(path);
            paths.extend(ways.of_output(at).as_output().map(|place| (place.to_owned(), is_made)));
        }
        if paths.is_empty() {
            return;
        }
        let name: Rc<str> = unit.into();
        paths.iter().for_each(|(path, _)| self.touched.insert(path, &name));
        let mine = self.touched_by.entry(unit.to_owned()).or_default();
        let made = self.only_made_by.entry(unit.to_owned()).or_default();
        for (path, is_made) in paths {
            let is_new = !mine.contains(&path);
            // One run that wrote there more than make it counts for all of them.
            if !is_made {
                made.remove(&path);
            } else if is_new {
                made.insert(path.clone());
            }
            if is_new {
                mine.push(path);
            }
        }
    }

    /// Notes each settled unit that has an output at one of these paths that this unit wrote, or above or below one, for
    /// [`crate::drive`] ([`Engine::take_wrote_over`]). Below a directory that the unit only made, there was nothing to write over.
    fn note_wrote_over(&mut self, unit: &str, touched: &[Below], only_made: &BTreeSet<&Below>) {
        let mut ways = Ways::new(&self.world);
        let mut over: BTreeMap<&str, PathBuf> = BTreeMap::new();
        for path in touched {
            let Some(at) = self.world.places().at(path) else { continue };
            let is_made = only_made.contains(path);
            for place in ways.of_output(at).as_output() {
                let owners = if is_made { self.made.at_or_above(place) } else { self.made.around(place) };
                for owner in owners.into_iter().filter(|owner| *owner != unit) {
                    over.entry(owner).or_insert_with(|| place.to_owned());
                }
            }
        }
        let over: Vec<WroteOver> = over
            .into_iter()
            .map(|(owner, at)| WroteOver { writer: unit.to_owned(), owner: owner.to_owned(), path: self.shown(&at) })
            .collect();
        self.wrote_over.extend(over);
    }

    /// The units of which a unit that ended since the last call wrote over an output, with the writer and the path. Only what a
    /// run says that it wrote counts, where no output of its own stands for that path ([`Ran::touched`]), and only an output of
    /// a unit that was settled then: kept, put back or run.
    pub fn take_wrote_over(&mut self) -> Vec<WroteOver> {
        std::mem::take(&mut self.wrote_over)
    }

    /// Notes that this unit makes what is at these places ([`Engine::ats_of`]).
    fn note_made(&mut self, unit: &str, ats: &[Option<At>]) {
        let unit: Rc<str> = unit.into();
        ats.iter().flatten().flat_map(At::as_output).for_each(|at| self.made.insert(at, &unit));
    }

    /// Takes back that these units were settled ([`Engine::settle_with`]), each of which gave this.
    fn unsettle(&mut self, units: HashMap<&str, Option<Settled>>) {
        self.made.retain(|unit| !units.contains_key(unit));
        for (unit, before) in units {
            self.settled.remove(unit);
            if let Some(before) = before {
                let ats = self.ats_of(&before.outputs);
                self.note_made(unit, &ats);
                self.settled.insert(unit.to_owned(), before);
            }
        }
    }

    /// Why the result of this record may not be given to anybody.
    fn forbidden(&self, record: &Record, withdrawn: &Withdrawn) -> Option<Excluded> {
        let (then, now) = (&record.maker, &self.maker);
        if (&then.plugin, &then.version) != (&now.plugin, &now.version) {
            let what = format!("{} {} made it, and this is {} {}", then.plugin, then.version, now.plugin, now.version);
            return Some(Excluded::new(NotUsed::Version, what));
        }
        if let Some(ability) = self.abilities.lacked(record, &self.store.facts) {
            return Some(Excluded::new(NotUsed::Version, ability.lacks.clone()));
        }
        withdrawn.forbids(record.first()).map(|why| Excluded::new(NotUsed::Withdrawn, why))
    }

    fn excluded(&self, record: &Record, withdrawn: &Withdrawn) -> Option<Excluded> {
        if record.ended != Ended::Done {
            return Some(Excluded::failed());
        }
        if let Complete::No(missing) = &record.complete {
            return Some(Excluded::incomplete(missing));
        }
        if record.observed_by.is_none() {
            return Some(Excluded::unseen());
        }
        self.forbidden(record, withdrawn)
    }

    /// Why a unit that [`Engine::hold`] said to restore runs, where its record has a file or a directory for an output that
    /// is not in its place, and a symbolic link stands there now: a record of an engine that kept a link as what it led to,
    /// or somebody's link. The engine can't tell which, so it puts nothing over the link of itself. A host that answers
    /// "put" for this place says that what stands there may go, a link too ([`Plugin::before_put`]): the output is then put
    /// back in place of the link, and never through it. A link that the host's checkout put there ([`World::checking_out`])
    /// is its copy of a content, over which the output is put back.
    fn link_in_place(&self, name: &str, path: &Below, content: &str) -> Option<Excluded> {
        let why = || {
            let why =
                format!("its output {name} is a symbolic link now, and the record has a file or a directory there");
            Excluded::new(NotUsed::Output(Gap::OutputLink { output: name.to_owned() }), why)
        };
        (world::kind_of(content).0 != world::Kind::Link && self.world.is_link_of_no_checkout(path)).then(why)
    }

    /// Why this output of a unit is not put back, where a symbolic link is on the way to its place: the engine would write where that
    /// leads, over what somebody has there. `outputs` are those of the result that is put back, `goes` says which link is taken away
    /// before, and `seen` which links the plug-in could see when it said that the output may be put back.
    ///
    /// - Through a link that a unit made and that no result of now has, nothing is put back ([`Engine::left_by`]).
    /// - Each other link leads on: somebody made it, as where a project has its outputs on another disk, or a unit has it now. One that is
    ///   older than the run of this result was on the way then, so what is at its end is the place of the output, as without a link. Behind
    ///   one that is newer, or of which nobody can say that, somebody can have files of his own. There nothing is put over a file or a
    ///   link that no result had there with that content. What a result had is in the store.
    /// - Except where the plug-in said that the output may be put back with such a link on the way: what is at its end is then for the
    ///   plug-in to judge, as what stands at the place of an output without a link is. It refuses, or it puts a file of somebody's
    ///   aside first ([`Plugin::before_put`], [`Plugin::outputs_come_back`]). That holds only for a link that it could see then, and not
    ///   for one that the puts of the unit made after it.
    ///
    /// The time is that of the link itself, which no program can set back. A copy of a project has only new links.
    fn stopped_by_a_link(
        &self,
        unit: &str,
        outputs: &BTreeMap<String, Kept>,
        (name, path): (&str, &Below),
        at: &Path,
        goes: impl Fn(&Path) -> bool,
        seen: Seen<'_>,
    ) -> Option<Unplaced> {
        let stopped = |at: &Path, why: String| Some(Unplaced::put(name, at, &std::io::Error::other(why)));
        let (mut links, end) = match self.links_on_the_way(path, at)? {
            Ok(found) => found,
            Err(error) => return Some(Unplaced::put(name, at, &error)),
        };
        links.retain(|link| !goes(&link.at));
        for link in &links {
            if let Some((other, path)) = self.left_by(unit, outputs, link) {
                let to = link.to();
                return stopped(
                    &link.at,
                    format!(
                        "this link leads to {to}, and the output would go there; a result of {other} left it as {path}, and it can be \
                         deleted if no unit makes it now"
                    ),
                );
            }
        }
        let is_unseen = |link: &&Link| match seen {
            Seen::Nothing => true,
            Seen::All => false,
            Seen::These(these) => !these.iter().any(|(at, content)| *at == link.at && *content == link.content),
        };
        let record = self.held.get(unit).and_then(|held| held.record.as_ref());
        let began = record.and_then(|record| self.store.began(record));
        let link = links.iter().filter(is_unseen).find(|link| !link.is_older(began, WRITTEN_WITHIN))?;
        let mut known = Known::default();
        let waiting = self.store.waiting(unit);
        let had = self.outputs_of(unit).chain(&waiting).flat_map(BTreeMap::values);
        had.for_each(|kept| known.add(&self.store, path, kept));
        let (link, to) = (self.shown(&link.at), link.to());
        let places = self.world.places();
        let is = |path: &Below, at: &Path| places.at(path).is_some_and(|is| left::is_one(&is, at));
        let other_had = |at: &Path, content: &str| links::had_there(&self.store, at, content, is);
        match known.first_other(&end, &|link| self.world.leads_into_checkout(link), &other_had) {
            Ok(None) => None,
            Ok(Some(other)) => stopped(
                &other,
                format!(
                    "the link {link} leads there, to {to}, and no result had what is there now: it can be somebody's. Move it away, or \
                     delete the link"
                ),
            ),
            Err((at, error)) => stopped(
                &at,
                format!(
                    "the link {link} leads there, to {to}, and nobody can tell whose this is, as it can't be read ({error})"
                ),
            ),
        }
    }

    /// The links on the way to the place of an output, with where the place is without them ([`links::on_the_way`]), or nothing where
    /// none is on the way.
    fn links_on_the_way(&self, path: &Below, at: &Path) -> Option<std::io::Result<(Vec<Link>, PathBuf)>> {
        let places = self.world.places();
        let from = if at.starts_with(places.root()) { places.root() } else { places.of(&path.place)? };
        // Nearly no output has a link on the way.
        if !at.ancestors().skip(1).take_while(|above| *above != from).any(Path::is_symlink) {
            return None;
        }
        Some(links::on_the_way(from, at))
    }

    /// The links that a plug-in sees on the way to the place of an output as it says that the output may be put back ([`Seen::These`]).
    fn seen_on_the_way(&self, path: &Below, at: &Path) -> Vec<(PathBuf, String)> {
        let found = self.links_on_the_way(path, at).and_then(std::io::Result::ok);
        found.into_iter().flat_map(|(links, _)| links).map(|link| (link.at, link.content)).collect()
    }

    /// The unit that made this link, and the path that it had for it, where no result of now has the link: neither the `outputs` that this
    /// unit gets back, nor what another unit has.
    ///
    /// A record says that an output is a link and not who made it: a unit can name one that somebody made. That one is older than each
    /// run whose result has it, and no unit made it.
    ///
    /// Of a unit that is not decided yet nobody knows whether it has the link in the end. What lies there says it then
    /// ([`Engine::has_now`]), and where that is the link, it leads on: what is at its end is looked at.
    fn left_by(&self, unit: &str, outputs: &BTreeMap<String, Kept>, link: &Link) -> Option<(String, Below)> {
        let mut had = self.had.borrow_mut();
        let had = match had.take().filter(|had| had.changes == self.store.changes()) {
            Some(known) => had.insert(known),
            None => had.insert(Had::of(&self.store)),
        };
        let is = |path: &Below, at: &Path| self.world.places().at(path).is_some_and(|is| left::is_one(&is, at));
        let all: Vec<&One> = had.with(link, &self.store, is).collect();
        let has = |outputs: &BTreeMap<String, Kept>, one: &One, but: Option<&str>| {
            let is_it =
                |kept: &Kept| matches!(kept, Kept::Path(path, content) if *path == one.path && *content == one.content);
            outputs.iter().any(|(name, kept)| Some(name.as_str()) != but && is_it(kept))
        };
        let has_now = |one: &One| {
            let of_unit = || self.held.get(&one.unit).filter(|held| !held.ended)?.kept.as_ref();
            if one.unit == unit {
                has(outputs, one, None)
            } else if self.gone_units.contains(&one.unit) {
                false
            } else if let Some(settled) = self.settled.get(&one.unit) {
                // What it has of another unit is not its own.
                has(&settled.outputs, one, self.with_others(&one.unit))
            } else if let Some((_, outputs)) = of_unit() {
                has(outputs, one, None)
            } else {
                has(&self.has_now(&one.unit), one, None)
            }
        };
        if all.iter().any(|one| has_now(one)) {
            return None;
        }
        let made = all.into_iter().find(|one| !link.is_older(one.began, MADE_WITHIN))?;
        // In a directory that the result had as a whole it is below the path of that.
        let dir = self.world.places().at(&made.path).and_then(|at| fs::canonicalize(at).ok());
        let below = dir.and_then(|dir| Some(in_dir(&made.path, link.at.strip_prefix(dir).ok()?)));
        let is_whole = world::kind_of(&made.content).0 == world::Kind::Tree;
        Some((made.unit.clone(), below.filter(|_| is_whole).unwrap_or_else(|| made.path.clone())))
    }

    /// Whether the directory that stands at the place of an output is one that this unit wrote itself, and may go to put
    /// a file or a link of another result of it there: one of all records of this unit, of whichever version, has a
    /// directory at that place, and what stands there now is that directory, each entry of it and its bytes. As soon as one
    /// entry is somebody else's, it stays, and the unit has no result ([`foreseen::can_put`]). Where no directory stands
    /// there, nothing is asked: a file or a link at the place of an output is replaced, as it was before.
    fn dir_is_its_own(&self, unit: &str, path: &Below, at: &Path) -> bool {
        match fs::symlink_metadata(at) {
            Ok(there) if there.is_dir() => {}
            Ok(_) => return true,
            Err(error) => return world::is_answer(&error),
        }
        let waiting = self.store.waiting(unit);
        let all = self.outputs_of(unit).chain(&waiting).flat_map(BTreeMap::values);
        all.filter(|kept| is_at(kept, path)).any(|kept| match kept {
            Kept::Path(_, content) => {
                world::kind_of(content).0 == world::Kind::Tree && matches!(self.world.has(path, content), Ok(true))
            }
            Kept::Text(_) => false,
        })
    }

    /// How the outputs of a unit that [`Engine::hold`] said to restore are put in their places, as the run puts them there
    /// and a status foresees it: each that is not there, with its place, its content and the directory that is made
    /// writable for it first, where one is. `writable` has the directories that are made writable before, and what goes of
    /// `left` is in nobody's way. It checks all before anything is written, and changes nothing.
    ///
    /// Where the content of an output can't be read for another reason than that it is not there, nobody can tell what would
    /// be put over it. So nothing is, and the unit fails, or it runs where the plug-in says that a run replaces it
    /// ([`Plugin::replaces_unread`]).
    ///
    /// The plug-in says of the outputs that would be put back whether they are ([`Plugin::before_put`]), once, before the
    /// system is asked whether they can be: one that it refuses puts nothing of the unit back, and one that it leaves is
    /// not put back, with its note said once ([`Engine::is_kept_as_is`]). Where it has no word for them, a link in the place
    /// of one runs the unit ([`Engine::link_in_place`]).
    ///
    /// `or_promised`: an object that the store does not hold but that the host promised counts as there
    /// ([`Store::promise`]). Only a look foresees with it; what puts back never does.
    fn placing(
        &mut self,
        unit: &str,
        outputs: &BTreeMap<String, Kept>,
        ats: &[Option<At>],
        what: Use,
        round: Round,
    ) -> Result<Placing> {
        let Round { writable, left, or_promised, what: mut asked_for } = round;
        if let Some(runs) = self.begins_placing(unit, outputs, ats) {
            return Ok(runs);
        }
        let mut gone = Vec::new();
        for (name, kept) in outputs {
            let Kept::Path(path, content) = kept else { continue };
            match self.world.has(path, content) {
                Ok(true) => {}
                Ok(false) => gone.push((name, path, content)),
                Err(unread) => {
                    let unplaced = Unplaced::read(name, &unread.path, &unread.error);
                    return Ok(match self.plugin.as_deref().is_some_and(Plugin::replaces_unread) {
                        true => Placing::Runs(Why::Excluded((&unplaced).into())),
                        false => Placing::Unplaced(unplaced),
                    });
                }
            }
        }
        if what == Use::Keep
            && let Some((name, ..)) = gone.first()
        {
            return Ok(Placing::Moved((*name).clone()));
        }
        let places = self.world.places();
        // An output below a link of the unit that comes back before it lands where that link leads then. What stands there now
        // may go for it, and not what its path leads to before the link is back: that is another place, or none.
        let links: Vec<(PathBuf, PathBuf)> = gone
            .iter()
            .filter_map(|(_, path, content)| {
                let to = PathBuf::from(OsStr::from_bytes(&world::link_target(content)?));
                Some((places.at(path).filter(|_| places.is_below(path))?, to))
            })
            .collect();
        let mut found = Vec::with_capacity(gone.len());
        let mut link = None;
        for (name, path, content) in gone {
            let Some(at) = places.at(path).filter(|_| places.is_below(path)) else {
                return Ok(Placing::Runs(Why::OutputLost(name.clone())));
            };
            // A link that goes is nobody's.
            if !matches!(asked_for, For::Fill(_)) {
                link = link.or_else(|| self.link_in_place(name, path, content).filter(|_| !left.takes(&at)));
            }
            let held = if or_promised { self.store.has_or_promised(content) } else { self.store.has_object(content) };
            if !held {
                return Ok(Placing::Runs(Why::OutputLost(name.clone())));
            }
            let there = match asked_for {
                For::Put => self.world.stands(&lands(&at, &links)),
                For::Foresight | For::Fill(_) => away::Expect::default(),
            };
            found.push((name, path, content, at, there));
        }
        let said =
            match self.plugin.as_deref_mut() {
                Some(plugin) if !found.is_empty() => {
                    let to_put = |(name, _, content, at, _): &(&String, &Below, &String, PathBuf, away::Expect)| {
                        ToPut { name: (*name).clone(), at: at.clone(), file: self.store.file_of(content) }
                    };
                    let asked: Vec<ToPut> = found.iter().map(to_put).collect();
                    let answers = plugin.before_put(unit, &asked)?;
                    if let Some(said) = answers.as_ref().map(Vec::len).filter(|said| *said != asked.len()) {
                        let of = asked.len();
                        return Err(Error::new(format!("the plug-in said {said} answers for {of} outputs of {unit}")));
                    }
                    answers
                }
                _ => None,
            };
        let answered = said.is_some();
        let answers = match (said, link) {
            (Some(answers), _) => answers,
            (None, Some(why)) => return Ok(Placing::Runs(Why::Excluded(why))),
            (None, None) => vec![PutAnswer::Put; found.len()],
        };
        let refused = found.iter().zip(&answers).find_map(|((name, _, _, at, _), answer)| match answer {
            PutAnswer::Refuse(words) => Some(Unplaced::refused(name, at, words)),
            _ => None,
        });
        if let Some(refused) = refused {
            self.refused.insert(unit.to_owned());
            return Ok(Placing::Unplaced(refused));
        }
        let mut puts = Vec::with_capacity(found.len());
        for ((name, path, content, at, there), answer) in found.into_iter().zip(answers) {
            if let PutAnswer::Leave(note) = answer {
                if self.left_told.insert(note.clone()) {
                    crate::aside::tell(&note);
                }
                self.left.entry(unit.to_owned()).or_default().insert(name.clone(), path.clone());
                continue;
            }
            let by_link = answer == PutAnswer::Link;
            let is_tree = world::kind_of(content).0 == world::Kind::Tree;
            let known = match &mut asked_for {
                For::Fill(dirs) => at.parent().map(|dir| (dirs, dir)),
                _ => None,
            };
            if known.as_ref().is_some_and(|(dirs, dir)| dirs.contains(*dir)) {
                let (name, content, seen) = (name.clone(), content.clone(), answered.then(Vec::new));
                puts.push(Put { name, at, content, chmod: None, dir_goes: false, by_link, seen, there });
                continue;
            }
            let dir_goes = is_tree || (known.is_none() && self.dir_is_its_own(unit, path, &at));
            match if left.takes(&at) { Ok(None) } else { foreseen::can_put(&at, is_tree, dir_goes, writable) } {
                Ok(chmod) => {
                    // What is taken away before is not on the way, nor a link of the unit that comes back before it: the
                    // output lands where that leads then ([`lands`]). The put looks at the way once more.
                    let seen = if answered { Seen::All } else { Seen::Nothing };
                    let goes = |link: &Path| left.takes(link) || links.iter().any(|(own, _)| own == link);
                    if let Some(why) = self.stopped_by_a_link(unit, outputs, (name, path), &at, goes, seen) {
                        return Ok(Placing::Unplaced(why));
                    }
                    if let Some((dirs, dir)) = known.filter(|_| chmod.is_none()) {
                        dirs.insert(dir.to_owned());
                    }
                    writable.extend(chmod.clone());
                    let seen = answered.then(|| self.seen_on_the_way(path, &at));
                    let (name, content) = (name.clone(), content.clone());
                    puts.push(Put { name, at, content, chmod, dir_goes, by_link, seen, there });
                }
                Err((path, error)) => {
                    let mut unplaced = Unplaced::put(name, &path, &error);
                    unplaced.error += &self.who_left(&path);
                    return Ok(Placing::Unplaced(unplaced));
                }
            }
        }
        if puts.is_empty() && self.left.contains_key(unit) {
            return Ok(Placing::Keeps);
        }
        Ok(Placing::Puts(puts))
    }

    /// Forgets what the plug-in said of these outputs when they were placed before. Gives why the unit has to run where another one makes one
    /// of them too.
    fn begins_placing(&mut self, unit: &str, outputs: &BTreeMap<String, Kept>, ats: &[Option<At>]) -> Option<Placing> {
        self.left.remove(unit);
        self.refused.remove(unit);
        self.other_maker(unit, outputs, ats).map(|why| Placing::Runs(Why::Excluded(why)))
    }

    /// The outputs of a unit as they are once it is given out or foreseen: without those that the plug-in left as they are
    /// ([`PutAnswer::Leave`]). Nothing that is noted of the unit says that such a one is in its place, so the next look
    /// finds it not there and asks again.
    fn without_left(&self, unit: &str, mut outputs: BTreeMap<String, Kept>) -> BTreeMap<String, Kept> {
        if let Some(left) = self.left.get(unit) {
            outputs.retain(|name, _| !left.contains_key(name));
        }
        outputs
    }

    /// What the run does with the result of a unit that [`Engine::hold`] said to restore, as a status foresees it. Nothing
    /// is written: from now on until [`Engine::forget_foreseen`], what the world answers about each output that is put
    /// back is what the run finds once it is back, and the plug-in is told what that is ([`Plugin::foresees`]).
    /// `left` is what [`Engine::what_is_left`] says of the units that are decided together.
    pub fn foresee(&mut self, unit: &str, outputs: &BTreeMap<String, Kept>, left: &Leftovers) -> Result<Foresight> {
        let mut writable = self.world.foreseen_writable();
        let ats = self.ats_of(outputs);
        // A look counts what the host promised it can bring ([`Store::promise`]): it brings nothing.
        let round = Round { writable: &mut writable, left, or_promised: true, what: For::Foresight };
        let puts = match self.placing(unit, outputs, &ats, Use::PutBack, round)? {
            Placing::Runs(why) => return Ok(Foresight::Runs(why)),
            Placing::Moved(name) => return Ok(Foresight::Runs(Why::OutputLost(name))),
            Placing::Unplaced(unplaced) => return Ok(Foresight::Unplaced(unplaced)),
            Placing::Keeps => return Ok(Foresight::Keeps),
            Placing::Puts(puts) => puts,
        };
        // The run puts it back only where the store has it all, and runs the unit where not. A look counts what the host
        // promised to bring as had: where it does not come, the run finds it missing and runs the unit.
        // Where the system refuses the read of an object, the run's restore fails there, and names that object.
        for put in &puts {
            match self.store.can_restore_or_promised(&put.content) {
                Ok(true) => {}
                Ok(false) => return Ok(Foresight::Runs(Why::OutputLost(put.name.clone()))),
                Err(refused) => {
                    return Ok(Foresight::Unplaced(Unplaced::put(&put.name, &refused.path, &refused.error)));
                }
            }
        }
        // The run takes away what other results of the unit left, and what is foreseen has no word for that.
        let mut is_told = !left.goes.contains_key(unit);
        for put in &puts {
            let entries = self.store.entries(&put.content).on(&put.content)?.unwrap_or_default();
            if let Some(plugin) = self.plugin.as_deref_mut() {
                plugin.foresees(unit, &put.name, &entries, self.store.file_of(&put.content).as_deref())?;
            }
            is_told &= self.world.foresee(&put.at, unit, entries);
            if let Some(dir) = &put.chmod {
                self.world.foresee_writable(dir.clone());
            }
        }
        // What the look counts as there only because another place holds it: the run has it only once the host brings it.
        let mut elsewhere = Vec::new();
        for put in &puts {
            if self.store.rests_on_promise(&put.content)? {
                elsewhere.push(put.name.clone());
            }
        }
        Ok(Foresight::Restores(puts.into_iter().map(|put| put.name).collect(), is_told, elsewhere))
    }

    /// Forgets what [`Engine::foresee`] and [`Engine::foresee_start`] foresaw.
    pub fn forget_foreseen(&self) {
        self.world.forget_foreseen();
    }

    /// What the start of the run writes before any unit, and the directories whose owner write bit it sets, as a status
    /// foresees them ([`World::foresee_start`]). Nothing is written, and nothing of it gets into a record: only a status that
    /// runs nothing foresees it.
    pub fn foresee_start(&self, puts: Vec<(PathBuf, foreseen::StartPut)>, writable: Vec<PathBuf>) -> Result<()> {
        self.world.foresee_start(puts, writable)
    }

    /// The unit that puts back an output that an answer rests on that a record of this unit has, where the world can not
    /// say that answer before the output is back, or the plug-in gave it from what is there before. Nobody can say then
    /// what this unit does before that one is back.
    pub fn untold(&self, unit: &str) -> Option<String> {
        if !self.world.is_foreseeing() {
            return None;
        }
        // It was decided with all that can hold.
        let known = self.held.get(unit).map(|held| self.older_of_same(unit, &held.before));
        let records = self.results(unit).take(LOOKED_AT + OLDER).chain(known.into_iter().flatten());
        let rest = |rest: &Question| World::answers(rest).then(|| self.world.foreseen_by(rest)).flatten();
        self.find_asked(unit, records, |_, question| self.world.untold(question), |_, question| rest(question))
    }

    /// Where a run of this unit writes: the places of the outputs that its results name, also where an output that is a link
    /// leads, and those that the plug-in says (`writes`, [`Unit::writes`]). None where it has no result and the plug-in
    /// says none: then nobody knows, and nobody is said to read there.
    pub fn places_of(&self, unit: &str, writes: &[Below]) -> Vec<PathBuf> {
        let places = self.world.places();
        let outputs = self.results(unit).take(LOOKED_AT + OLDER).flat_map(|record| record.outputs.values());
        let outputs = outputs.filter_map(|kept| if let Kept::Path(path, _) = kept { Some(path) } else { None });
        let paths: Vec<&Below> = outputs.chain(writes).collect();
        let mut ways = Ways::new(&self.world);
        let at = paths.into_iter().filter_map(|path| places.at(path));
        at.flat_map(|at| ways.of_output(at).as_output().map(Path::to_owned).collect::<Vec<_>>()).collect()
    }

    /// The path at which a record of `reader` asked where `writer` writes, as far as its outputs and what the plug-in says
    /// (`writes`) tell: the reason why `reader` waits for it ([`crate::plan`]). `None` where none of them names one.
    pub fn read_where(&self, reader: &str, writer: &str, writes: &[Below]) -> Option<String> {
        let mut at = self.writes();
        for place in self.places_of(writer, writes) {
            at.add(&place, writer);
        }
        let path = |no: QuestionNo, question: &Question| {
            at.of(no, question).iter().any(|by| by == writer).then(|| path_of(question).map(str::to_owned)).flatten()
        };
        self.find_asked(reader, self.results(reader).take(LOOKED_AT + OLDER), path, path)
    }

    /// No places yet where units write, for [`Engine::reads_from`].
    pub fn writes(&self) -> Writes<'_> {
        Writes {
            at: BTreeMap::new(),
            alone: HashSet::new(),
            dirs: HashSet::new(),
            ways: RefCell::new(Ways::new(&self.world)),
            found: RefCell::default(),
        }
    }

    /// Whether a question that a record of a unit asks, one that a unit sees in part, or one on which an answer of the plug-in
    /// rests, can ask about one of these places. Where none can, [`Engine::reads_from`] finds nothing for any unit, and nothing
    /// is compared unit by unit.
    pub fn may_read_at(&self, writes: &Writes) -> bool {
        let Some(asked) = self.reads.asked(&self.world) else { return true };
        let facts = &self.store.facts;
        let falls = |no: QuestionNo| !writes.of(no, facts.questions.get(no)).is_empty();
        let mut asked = asked.map(|(no, at)| at.map_or_else(|| falls(no), |at| at.is_some_and(|at| writes.falls(at))));
        // What a unit sees in part is in no question of its records ([`Engine::find_asked`]).
        let mut in_part =
            self.held.values().flat_map(|held| &held.sight.loose).map(|note| facts.notes.get(*note).question);
        asked.any(|falls| falls) || in_part.any(falls) || self.today.rested(facts).any(falls)
    }

    /// The unit, of those that write at these places (`writes`), at whose output the record of this unit asks about a path,
    /// itself or through what an answer of the plug-in rests on. The plan orders a unit only by the paths that its records
    /// ask about themselves ([`Reads`]), so nothing orders these two: the run decides this unit before that one writes
    /// there, or after.
    pub fn reads_from(&self, unit: &str, writes: &Writes) -> Option<String> {
        let writer =
            |no: QuestionNo, question: &Question| writes.of(no, question).iter().find(|by| *by != unit).cloned();
        match self.used(unit) {
            Some(record) => self.find_asked(unit, std::iter::once(&record), writer, writer),
            None => self.find_asked(unit, self.results(unit).take(LOOKED_AT + OLDER), writer, writer),
        }
    }

    /// The first that `asked` gives of the questions in these records of this unit, or, for a question that the plug-in
    /// answers, that `rest` gives of what its answer rests on, also where a layer that the store kept gave it.
    fn find_asked<'r, T>(
        &self,
        unit: &str,
        records: impl Iterator<Item = &'r Rc<Record>>,
        asked: impl Fn(QuestionNo, &Question) -> Option<T>,
        rest: impl Fn(QuestionNo, &Question) -> Option<T>,
    ) -> Option<T> {
        let held = self.held.get(unit);
        // What it sees in part is in no question of its records.
        let in_part = held.into_iter().flat_map(|held| &held.sight.loose);
        let notes = records.flat_map(|record| record.notes.iter().flat_map(|list| list.iter())).chain(in_part);
        self.find_noted(held.and_then(|held| held.asker), notes, asked, rest)
    }

    /// The same for these notes of a unit with this asker.
    fn find_noted<'n, T>(
        &self,
        asker: Option<AskerNo>,
        notes: impl Iterator<Item = &'n NoteNo>,
        asked: impl Fn(QuestionNo, &Question) -> Option<T>,
        rest: impl Fn(QuestionNo, &Question) -> Option<T>,
    ) -> Option<T> {
        let facts = &self.store.facts;
        let questions: BTreeSet<QuestionNo> = notes.map(|note| facts.notes.get(*note).question).collect();
        let mut grounds = self.today.layered_grounds(facts, asker);
        questions.into_iter().find_map(|number| {
            let question = facts.questions.get(number);
            if World::answers(question) {
                return asked(number, question);
            }
            let mut by = None;
            grounds.have(number, |one| {
                by = rest(one, facts.questions.get(one));
                by.is_some()
            });
            by
        })
    }

    /// Gives out the result of a unit that [`Engine::hold`] said to keep or to restore: puts each output in its place, and
    /// settles the unit. Where that can no longer be done, the unit has to run. Where an output can not be put in its place,
    /// gives why: the unit can not be kept, and it does not run either. That is found before anything is written, where the
    /// system says so before.
    pub fn give(&mut self, unit: &str) -> Result<std::result::Result<Verdict, Unplaced>> {
        let given = self.give_all(&[(unit, Use::PutBack)], |_| false)?.pop().map(|(given, _)| given);
        let kept = self.held.get(unit).and_then(|held| held.kept.clone());
        Ok(match given.zip(kept) {
            Some((Ok(None), (observed_by, outputs))) => Ok(Verdict::Keep { observed_by, outputs }),
            Some((Ok(Some(why)), _)) => Ok(Verdict::Run(why)),
            Some((Err(why), _)) => Err(why),
            None => return Err(Error::new(format!("{unit} has no result to give out"))),
        })
    }

    /// Whether this unit runs by [`Engine::give_all`], and it was decided with looks from before an output was put back.
    /// What was put back is a change since then, so what the unit makes would have no record that is used. It has to be
    /// given to [`Engine::hold`] once more, which finds all anew and says why it runs. The same goes for a unit that was
    /// given out only to be kept, and of which an output is not in its place any more: another run may be making it by now,
    /// so nothing is put there before the plug-in was asked for that ([`Use::PutBack`]).
    pub fn is_decided_again(&self, unit: &str) -> bool {
        self.not_given.contains_key(unit) || self.moved_on.contains(unit)
    }

    /// Compares each object that this round of units puts back with its digest before any of them goes out, several at once
    /// ([`Store::sound_all`]): the outputs that are not in their places, of the units whose results are put back. A name of
    /// an object comes only after its compare, never before it.
    fn sound_round(&self, units: &[(&str, Use)]) {
        let mut contents = Vec::new();
        for (unit, what) in units {
            let Some((_, outputs)) = self.held.get(*unit).and_then(|held| held.kept.as_ref()) else { continue };
            if !matches!(what, Use::PutBack) {
                continue;
            }
            for kept in outputs.values() {
                if let Kept::Path(path, content) = kept
                    && !matches!(self.world.has(path, content), Ok(true))
                {
                    contents.push(content.as_str());
                }
            }
        }
        self.store.sound_all(&contents);
    }

    /// The same for several units, one after the other: for each nothing where its result is given out, or why it has to
    /// run, or why it can do neither, and how long the look at its outputs took, with what was put back. Each comes with that
    /// for which the plug-in holds it: of one to keep, nothing is put back.
    ///
    /// Whoever calls this starts nothing on one of these results before it has them all. So the withdrawals are looked at
    /// before the first unit and after the last, and one that came in between counts for all: then none of them is given out.
    ///
    /// `comes` says whether the run still decides about a unit that is not settled ([`Engine::what_is_left`]).
    pub fn give_all(&mut self, units: &[(&str, Use)], comes: impl Fn(&str) -> bool) -> Result<Vec<(Placed, Duration)>> {
        let _span = profile::Span::new(profile::Class::Give);
        let what = "something was withdrawn since it was decided";
        let withdrawn = || Why::Excluded(Excluded::new(NotUsed::Withdrawn, what));
        let number = self.store.withdrawn()?.number;
        let given = units.iter().map(|_| None).collect();
        let mut gives = Gives { given, before: HashMap::new(), back: HashMap::new() };
        self.back.begins();
        let left = self.what_is_left(units, number, &comes, false)?;
        self.clear_left(&left, units, number, &comes);
        self.sound_round(units);
        let mut round = SideBySide::default();
        for (at, (unit, what)) in units.iter().enumerate() {
            let held = self.held.get(*unit).and_then(|held| Some((held.number, &held.kept.as_ref()?.1)));
            let (decided, outputs) = held.ok_or_else(|| Error::new(format!("{unit} has no result to give out")))?;
            if decided != number {
                self.fill(&mut round, &mut gives)?;
                gives.given[at] = Some((self.has_to_run(unit, withdrawn()), Duration::ZERO));
                continue;
            }
            let (outputs, began) = (outputs.clone(), Instant::now());
            let ats = self.ats_of(&outputs);
            self.as_is.remove(*unit);
            let joins = match self.joins(&mut round, unit, &outputs, &ats, *what)? {
                Some(Placing::Puts(puts)) if !puts.iter().any(|put| put.by_link) => {
                    round.units.push(Together { unit, number: at, outputs, ats, puts, took: began.elapsed() });
                    continue;
                }
                joins => joins,
            };
            // It comes after those that were before it.
            self.fill(&mut round, &mut gives)?;
            let did = match joins {
                Some(Placing::Puts(puts)) => self.put_alone(unit, &outputs, puts, false)?,
                Some(not) => self.not_put(unit, not),
                None => self.place(unit, &outputs, &ats, *what)?,
            };
            self.settles(&mut gives, (unit, at), outputs, ats, (did, false), began.elapsed());
        }
        self.fill(&mut round, &mut gives)?;
        let Gives { given, mut before, mut back } = gives;
        let mut given: Vec<(Placed, Duration)> = given.into_iter().flatten().collect();
        if !left.goes.is_empty() {
            self.look_after(&left);
        }
        self.tell_what_stays(&left);
        if self.store.withdrawn()?.number != number {
            self.unsettle(before);
            for ((unit, _), (one, _)) in units.iter().zip(&mut given).filter(|(_, (one, _))| matches!(one, Ok(None))) {
                *one = self.has_to_run(unit, withdrawn());
            }
            return Ok(given);
        }
        // One unit can write over what was put back for one before it. So this comes after all of them.
        let (changed, found) = self.back.changed(|put, now| self.world.is_ours(put, now));
        // The names that the store made until now come before, since each look found a file as it is after them.
        self.take_named();
        self.named.get_mut().extend(found.into_iter().map(|(path, now)| OwnName { path, before: now, after: now }));
        for ((unit, _), (one, _)) in units.iter().zip(&mut given).filter(|(_, (one, _))| matches!(one, Ok(None))) {
            if let Some((output, at)) = changed.get(*unit) {
                self.unsettle(HashMap::from([(*unit, before.remove(*unit).flatten())]));
                *one = self.has_to_run(unit, self.is_not_as_put(output, at));
            }
        }
        for ((unit, _), _) in units.iter().zip(&given).filter(|(_, (one, _))| matches!(one, Ok(None))) {
            self.out.insert((*unit).to_owned(), number);
            if let Some(names) = back.remove(unit) {
                self.restored.entry((*unit).to_owned()).or_default().extend(names);
            }
            let Some(held) = self.held.get_mut(*unit) else { continue };
            if let Some(record) = &held.record {
                self.store.uses(record);
            }
            if let Some(again) = held.again.take() {
                self.keep_later(again);
            }
        }
        Ok(given)
    }

    /// Why a unit runs of which this output, or a file in it, is not what the engine has just put there.
    fn is_not_as_put(&self, output: &str, at: &Path) -> Why {
        let gap = Gap::OutputChanged { output: output.to_owned() };
        let at = at.strip_prefix(self.world.root()).unwrap_or(at).display();
        let why = format!(
            "its output {output} was put back, and {at} was taken away or changed right after that; it runs again by itself, \
             and nobody has to do anything"
        );
        Why::Excluded(Excluded::new(NotUsed::Output(gap), why))
    }

    /// Notes that this unit runs, whose result was to be given out ([`Engine::is_decided_again`]).
    fn has_to_run(&mut self, unit: &str, why: Why) -> Placed {
        self.runs = true;
        if self.world.has_put() {
            self.not_given.insert(unit.to_owned(), why.clone());
        }
        Ok(Some(why))
    }

    /// Has to come right before the engine writes an output at this path, or takes one away, and [`World::wrote`] right after.
    /// While something runs, or is about to, no look from before serves a later decision.
    fn writes_at(&mut self, at: &Path) -> Write {
        let is_quiet = self.is_quiet();
        if !is_quiet {
            self.moved();
        }
        if !is_quiet && !self.looks_back {
            return Write::default();
        }
        let ways = Ways::new(&self.world).of_output(at.to_owned());
        let places: Vec<PathBuf> = ways.as_output().map(Path::to_owned).collect();
        if is_quiet {
            self.world.puts(&places);
        }
        self.world.begins_to_write(places)
    }

    /// Whether nothing runs or is about to run, so that looks from before an output was put back can serve on.
    fn is_quiet(&self) -> bool {
        self.open.is_empty() && !self.runs && !self.is_careful
    }

    /// What becomes of a unit of which nothing is put back.
    fn not_put(&mut self, unit: &str, why: Placing) -> CameBack {
        match why {
            Placing::Runs(why) => Err(Box::new(Ok(Some(why)))),
            Placing::Moved(name) => {
                self.moved_on.insert(unit.to_owned());
                Err(Box::new(Ok(Some(Why::OutputLost(name)))))
            }
            Placing::Unplaced(unplaced) => Err(Box::new(Err(unplaced))),
            Placing::Keeps | Placing::Puts(_) => Ok(Vec::new()),
        }
    }

    /// Puts these outputs of a unit in their places. Gives the names of those that were not there, or what
    /// [`Engine::give_all`] gives for a unit whose result is not given out.
    fn place(
        &mut self,
        unit: &str,
        outputs: &BTreeMap<String, Kept>,
        ats: &[Option<At>],
        what: Use,
    ) -> Result<CameBack> {
        // Only what a store holds is put back, never what was promised ([`Store::promise`]).
        let round =
            Round { writable: &mut BTreeSet::new(), left: &Leftovers::default(), or_promised: false, what: For::Put };
        match self.placing(unit, outputs, ats, what, round)? {
            Placing::Puts(puts) => self.put_in_place(unit, outputs, puts, false),
            not => Ok(self.not_put(unit, not)),
        }
    }

    /// As [`Engine::put_in_place`], for outputs that were to come side by side with others, at whose places nothing was as that was
    /// decided. By now something can be there. That came after it, so it is somebody's.
    fn put_alone(
        &mut self,
        unit: &str,
        outputs: &BTreeMap<String, Kept>,
        mut puts: Vec<Put>,
        knows: bool,
    ) -> Result<CameBack> {
        for put in &mut puts {
            put.dir_goes = outputs.get(&put.name).is_some_and(|kept| match kept {
                Kept::Path(path, _) => self.dir_is_its_own(unit, path, &put.at),
                Kept::Text(_) => false,
            });
        }
        self.put_in_place(unit, outputs, puts, knows)
    }

    /// Puts these outputs of a unit in their places one after the other. `knows`: the plug-in heard already that they come back.
    fn put_in_place(
        &mut self,
        unit: &str,
        outputs: &BTreeMap<String, Kept>,
        puts: Vec<Put>,
        knows: bool,
    ) -> Result<CameBack> {
        let puts = self.the_outer_first(puts);
        // What the plug-in does at the places as it hears of it, as where it moves a file of somebody's aside, is a part of the
        // engine's write, and nobody else's: each place is looked at before it hears ([`World::begins_to_write`]).
        let writes: Vec<Write> = puts.iter().map(|put| self.writes_at(&put.at)).collect();
        if !puts.is_empty() && !knows {
            self.come_back(&[Coming { unit, outputs: outputs.keys().map(String::as_str).collect() }])?;
        }
        let (mut names, mut back) = (Vec::with_capacity(puts.len()), Vec::with_capacity(puts.len()));
        let mut before: Vec<(PathBuf, String)> = Vec::new();
        for (Put { name, at, content, chmod, dir_goes, by_link, seen, mut there }, write) in
            puts.into_iter().zip(writes)
        {
            // What was put back before can be a link on the way to it. Behind one that the plug-in saw, a file of somebody's that went
            // aside on another file system as a copy is still there, and goes now.
            let seen = seen.as_deref().map_or(Seen::Nothing, Seen::These);
            if let Some(Kept::Path(path, _)) = outputs.get(&name)
                && let Some(why) = self.stopped_by_a_link(unit, outputs, (&name, path), &at, |_| false, seen)
            {
                return Ok(Err(Box::new(Err(why))));
            }
            let began = SystemTime::now();
            if let Some(dir) = chmod {
                // It stays writable, as the host's own restore left it before the engine.
                let made = fs::metadata(&dir).and_then(|there| {
                    fs::set_permissions(&dir, fs::Permissions::from_mode(there.permissions().mode() | 0o200))
                });
                if let Err(error) = made {
                    return Ok(Err(Box::new(Err(Unplaced::put(&name, &dir, &error)))));
                }
            }
            if !before.is_empty()
                && !there.is_at(&at)
                && let Some(put) = self.just_put(&before, &at).on(at.display())?
            {
                there = away::Expect { look: None, content: Some(put) };
            }
            let did = self.store.restore(&content, &at, dir_goes, by_link, &there)?;
            self.note_put(unit, &at, true, began);
            match did {
                Ok(Some(outcome)) => {
                    self.world.wrote(write);
                    outcome.beside.iter().for_each(|beside| tell_beside(self.world.root(), &at, beside));
                    let put = self.store.stamps_put();
                    if let Some([(_, stamp)]) = put.as_deref() {
                        self.world.knows_put(&at, *stamp, &content);
                    }
                    before.push((at.clone(), content));
                    back.push((name.clone(), at, put));
                    names.push(name);
                }
                Ok(None) => {
                    if let Some((was, now)) = self.store.damaged_object() {
                        let line = crate::store::damaged_line(&was, &now);
                        crate::aside::tell(&format!("{unit}: its output {name} is not put back: {line}"));
                    }
                    return Ok(Err(Box::new(Ok(Some(Why::OutputLost(name))))));
                }
                Err(refused) => {
                    return Ok(Err(Box::new(Err(Unplaced::put(&name, &refused.path, &refused.error)))));
                }
            }
        }
        // The names that the store made of its objects moved their times of a change, and nothing else.
        self.take_named();
        // One output can lie in another one, or at its place by another path. So this comes after all of them.
        let wrote: Vec<_> = back.iter().flat_map(|(_, _, put)| put.iter().flatten().map(|(_, stamp)| *stamp)).collect();
        back.into_iter().for_each(|(name, at, put)| self.back.note(unit, &name, &at, put, &wrote));
        Ok(Ok(names))
    }

    /// These outputs of one unit, each after the directory in which it lies, where that is one of them: else the directory would
    /// come over it. So also each after the link by which it lies there: else it would come where nothing leads, or where
    /// another link led ([`lands`]).
    fn the_outer_first(&self, puts: Vec<Put>) -> Vec<Put> {
        let is_outer = |put: &Put| matches!(world::kind_of(&put.content).0, world::Kind::Tree | world::Kind::Link);
        if puts.len() < 2 || !puts.iter().any(is_outer) {
            return puts;
        }
        let mut puts: Vec<(PathBuf, Put)> = puts.into_iter().map(|put| (self.end_of(&put.at), put)).collect();
        let mut number = 0;
        while number < puts.len() {
            let end = &puts[number].0;
            let is_around = |other: &(PathBuf, Put)| other.0 != *end && end.starts_with(&other.0);
            match puts[number + 1..].iter().position(is_around) {
                Some(after) => {
                    let outer = puts.remove(number + 1 + after);
                    puts.insert(number, outer);
                }
                None => number += 1,
            }
        }
        puts.into_iter().map(|(_, put)| put).collect()
    }

    /// Where this path leads, with each link on the way to it followed, whether something is there or not.
    fn end_of(&self, at: &Path) -> PathBuf {
        // Of a path below the root the way before the root is the same for all.
        let from = Some(self.world.root()).filter(|root| at.starts_with(root)).or(at.ancestors().last());
        from.and_then(|from| links::on_the_way(from, at).ok()).map_or_else(|| at.to_owned(), |(_, end)| end)
    }

    /// The content that is at this place since one of these outputs of the same unit was put back, each at its place: one can lie
    /// in another one, or at its place by another path. That is nobody's.
    fn just_put(&self, before: &[(PathBuf, String)], at: &Path) -> std::io::Result<Option<String>> {
        let end = self.end_of(at);
        for (other, content) in before.iter().rev() {
            let other = self.end_of(other);
            let Ok(below) = end.strip_prefix(&other) else { continue };
            let parts = self.store.entries(content)?.unwrap_or_default();
            let part = parts.into_iter().find(|(part, _)| part == below).map(|(_, entry)| entry);
            return Ok(part.and_then(|part| match part {
                foreseen::Entry::File(content) | foreseen::Entry::Tree(content, _) => Some(content),
                foreseen::Entry::Link(to) => Some(world::link_content(&to)),
                foreseen::Entry::Gone => None,
            }));
        }
        Ok(None)
    }

    /// Tells the plug-in that outputs of these units are put back next. It hears of it before the first write, so that what it writes beside
    /// an output is there whatever kills this program after.
    fn come_back(&mut self, coming: &[Coming<'_>]) -> Result<()> {
        self.plugin.as_deref_mut().map_or(Ok(()), |plugin| plugin.outputs_come_back(coming))
    }

    /// What becomes of a unit whose outputs could come back side by side with those of the units of this round, if nothing about it speaks
    /// against that. Nothing else than what [`Engine::placing`] says of it is asked, and nothing is written.
    fn joins(
        &mut self,
        round: &mut SideBySide<'_>,
        unit: &str,
        outputs: &BTreeMap<String, Kept>,
        ats: &[Option<At>],
        what: Use,
    ) -> Result<Option<Placing>> {
        if !self.is_quiet() || self.races.is_open() {
            return Ok(None);
        }
        let is_there = |kept: &Kept| match kept {
            Kept::Path(path, content) => matches!(self.world.has(path, content), Ok(true)),
            Kept::Text(_) => true,
        };
        if round.units.is_empty() && outputs.values().all(is_there) {
            // It has nothing to wait for. In most runs that is nearly each unit, so nothing more is asked or noted of it than
            // [`Engine::placing`] does.
            return Ok(Some(self.begins_placing(unit, outputs, ats).unwrap_or(Placing::Keeps)));
        }
        for (kept, at) in outputs.values().zip(ats) {
            let Kept::Path(path, content) = kept else { continue };
            // One that lies elsewhere than its path says has two places.
            let mut places = at.iter().flat_map(At::as_output);
            let (Some(place), None) = (places.next(), places.next()) else { return Ok(None) };
            if round.made.other(place, unit).is_some() {
                return Ok(None);
            }
            if matches!(self.world.has(path, content), Ok(true)) {
                continue;
            }
            let is_file = matches!(world::kind_of(content).0, world::Kind::File | world::Kind::Program);
            let is_free = || fs::symlink_metadata(place).is_err_and(|error| error.kind() == ErrorKind::NotFound);
            let is_plain = self.world.places().at(path).is_some_and(|at| at.as_os_str() == place.as_os_str());
            if !is_file || !is_plain || !place.starts_with(self.world.root()) || !is_free() {
                return Ok(None);
            }
        }
        let asked = Round {
            writable: &mut BTreeSet::new(),
            left: &Leftovers::default(),
            or_promised: false,
            what: For::Fill(&mut round.dirs),
        };
        let placing = self.placing(unit, outputs, ats, what, asked)?;
        if matches!(placing, Placing::Puts(_)) {
            let unit: Rc<str> = unit.into();
            ats.iter().flatten().flat_map(At::as_output).for_each(|at| round.made.insert(at, &unit));
        }
        Ok(Some(placing))
    }

    /// Puts the outputs of these units in their places, several at a time, and settles the units. An output that can not come in this way
    /// is put as if its unit were alone ([`Engine::put_alone`]), which says why where it can not come at all.
    fn fill<'u>(&mut self, round: &mut SideBySide<'u>, gives: &mut Gives<'u>) -> Result<()> {
        let units = std::mem::take(round).units;
        let coming: Vec<Coming<'_>> = units
            .iter()
            .filter(|one| !one.puts.is_empty())
            .map(|one| Coming { unit: one.unit, outputs: one.outputs.keys().map(String::as_str).collect() })
            .collect();
        let (began, moment) = (Instant::now(), SystemTime::now());
        let mut filled = Vec::new();
        if !coming.is_empty() {
            let puts = || units.iter().flat_map(|one| &one.puts);
            let places: Vec<PathBuf> = puts().map(|put| put.at.clone()).collect();
            self.world.puts(&places);
            let write = self.world.begins_to_fill(places);
            self.come_back(&coming)?;
            let files: Vec<Fill<'_>> = puts().map(|put| Fill { content: &put.content, at: &put.at }).collect();
            filled = self.store.fill(self.world.root(), &files);
            let came = filled.iter().zip(puts()).filter_map(|(did, put)| match did {
                Filled::Came(there, _) => Some((put.at.clone(), there.clone())),
                Filled::Not => None,
            });
            self.world.filled(write, came);
        }
        let each = began.elapsed() / u32::try_from(coming.len().max(1)).unwrap_or(u32::MAX);
        let mut filled = filled.into_iter();
        for Together { unit, number, outputs, ats, puts, took } in units {
            let took = took + if puts.is_empty() { Duration::ZERO } else { each };
            let (mut names, mut rest) = (Vec::with_capacity(puts.len()), Vec::new());
            for (put, did) in puts.into_iter().zip(filled.by_ref()) {
                match did {
                    Filled::Came(there, is_its_own) => {
                        self.note_put(unit, &put.at, true, moment);
                        let stamp = is_its_own.then(|| world::Stamp::of(&there));
                        stamp.iter().for_each(|stamp| self.world.knows_put(&put.at, *stamp, &put.content));
                        self.back.note_filled(unit, &put.name, &put.at, stamp);
                        names.push(put.name);
                    }
                    Filled::Not => rest.push(put),
                }
            }
            let is_all = rest.is_empty();
            let did = match is_all {
                true => Ok(names),
                false => {
                    let others = self.put_alone(unit, &outputs, rest, true)?;
                    others.map(|others| names.into_iter().chain(others).collect())
                }
            };
            self.settles(gives, (unit, number), outputs, ats, (did, is_all), took);
        }
        Ok(())
    }

    /// Settles a unit whose outputs are in their places, or notes why it is not given out. `are_files` says that only files came, each to a
    /// place at which nothing was.
    fn settles<'u>(
        &mut self,
        gives: &mut Gives<'u>,
        (unit, number): (&'u str, usize),
        outputs: BTreeMap<String, Kept>,
        mut ats: Vec<Option<At>>,
        (did, are_files): (CameBack, bool),
        took: Duration,
    ) {
        let placed = match did {
            Ok(names) => {
                if !names.is_empty() {
                    gives.back.entry(unit).or_default().extend(names);
                    if !are_files {
                        // What was put there can lead elsewhere than what was there before.
                        ats = self.ats_of(&outputs);
                    }
                } else if self.left.contains_key(unit) {
                    self.as_is.insert(unit.to_owned());
                }
                let outputs = self.without_left(unit, outputs);
                let was = self.settle_with(unit, outputs, &ats);
                gives.before.entry(unit).or_insert(was);
                Ok(None)
            }
            Err(not) => match *not {
                Ok(Some(why)) if !self.moved_on.contains(unit) => self.has_to_run(unit, why),
                not => not,
            },
        };
        gives.given[number] = Some((placed, took));
    }

    /// What other results left of those of these units whose results are put back: files that are as such a result had them, at
    /// places where the one of now has nothing. Such a file goes only where it is certain that nobody has it, as an output that
    /// somebody has may be it by another path ([`Left`]). Else it stays, and a line says so ([`Engine::tell_what_stays`]). A
    /// directory that was an output goes so with all that is in it, or stays with all of it.
    ///
    /// The other units of the round have the outputs with which they are given out, and one that is settled those of now: what older
    /// results of it had, it does not have any more. What results had of a unit to which the run still `comes` counts for nothing:
    /// if it turns out to have the file, it gets it back from the store then, and a link of it that leads to the file leads nowhere,
    /// as after a run from nothing. Of each other unit nobody knows which result is wanted, so where one of those that the store has
    /// had the file, that is a doubt. It is none for a link, which that unit gets back: if it stayed, somebody who runs later could
    /// write through it.
    ///
    /// Before anything goes, the plug-in and the system are asked about each unit that has to do with such a file
    /// ([`Engine::placing`]). What a unit left stays where nothing of the unit comes back, and so does a file in a directory which
    /// the plug-in leaves as it is, or of a unit that it refuses. It is asked once more as the outputs come back, as it is after a
    /// status.
    ///
    /// A unit that the plug-in holds only to keep it has nothing taken away, as nothing of it is put back. `or_promised`: as for
    /// [`Engine::placing`], for a status.
    pub fn what_is_left(
        &mut self,
        units: &[(&str, Use)],
        number: u64,
        comes: impl Fn(&str) -> bool,
        or_promised: bool,
    ) -> Result<Leftovers> {
        let mut left = self.leftovers(units, number, comes);
        loop {
            let (mut comes_back, mut whole): (BTreeSet<&str>, HashSet<PathBuf>) = Default::default();
            for (unit, what) in units.iter().filter(|(unit, _)| left.concerns(unit)) {
                let Some((_, outputs)) = self.held.get(*unit).and_then(|held| held.kept.clone()) else { continue };
                let (ats, mut writable) = (self.ats_of(&outputs), self.world.foreseen_writable());
                let round = Round { writable: &mut writable, left: &left, or_promised, what: For::Foresight };
                if let Placing::Puts(puts) = self.placing(unit, &outputs, &ats, *what, round)? {
                    comes_back.insert(unit);
                    let is_tree = |put: &Put| world::kind_of(&put.content).0 == world::Kind::Tree;
                    whole.extend(puts.into_iter().filter(|put| put.dir_goes && !is_tree(put)).map(|put| put.at));
                }
            }
            let places = self.world.places();
            let stays_so = |(unit, dir): &(String, PathBuf)| {
                let left = self.left.get(unit).into_iter().flat_map(|left| left.values());
                self.refused.contains(unit) || left.filter_map(|path| places.at(path)).any(|at| at == *dir)
            };
            // A directory in whose place a file or a link comes goes as a whole, if it is as the unit left it: not without a file.
            let goes_so = |one: &Leftover| one.at.ancestors().skip(1).any(|above| whole.contains(above));
            // A unit that comes back only where a file of another one goes does not, if that one stays.
            if !left.keep(|unit| comes_back.contains(unit), |one| !goes_so(one) && !one.within.iter().any(stays_so)) {
                return Ok(left);
            }
        }
    }

    /// Says of each file that stays, as nobody can tell whose it is, why. It comes after the outputs of the round are back, or are
    /// foreseen to be: one that is another file then, or an output of its unit, is no leftover any more.
    ///
    /// Of a directory that a result had as a whole there is one line, however many files of it are there.
    pub fn tell_what_stays(&mut self, left: &Leftovers) {
        let real = Real::default();
        for (unit, all) in &left.stays {
            let mut wholes: BTreeMap<PathBuf, (left::Whole, &str)> = BTreeMap::new();
            for (one, why) in all {
                let path = self.with_no_link(&one.path, &real);
                if !self.is_as_left(&path, &one.content) || self.is_output_of(unit, &one.at) {
                    continue;
                }
                match one.whole.as_ref().and_then(|whole| Some((self.world.places().at(&whole.0)?, whole))) {
                    None => self.tell_that_stays(unit, &one.at, why),
                    // What is said of a file in it says more than that it is a directory.
                    Some((at, whole)) => match wholes.entry(at) {
                        std::collections::btree_map::Entry::Vacant(vacant) => {
                            vacant.insert((whole.clone(), why));
                        }
                        std::collections::btree_map::Entry::Occupied(mut is) if is.get().1 == left::IN_A_WHOLE => {
                            is.get_mut().1 = why;
                        }
                        std::collections::btree_map::Entry::Occupied(_) => {}
                    },
                }
            }
            for (at, (whole, why)) in wholes {
                let is_whole =
                    why != left::IN_A_WHOLE || self.is_as_left(&self.with_no_link(&whole.0, &real), &whole.1);
                self.tell_that_stays(unit, &at, if is_whole { why } else { "not all that is in it is as it was then" });
            }
        }
    }

    fn tell_that_stays(&mut self, unit: &str, at: &Path, why: &str) {
        let note = format!("{}, which a result of {unit} left, stays: {why}", self.shown(at));
        if self.left_told.insert(note.clone()) {
            crate::aside::tell(&note);
        }
    }

    /// Finds, as a pass ends, the files that other results of its units left. Then all outputs are known, and what is one of them by
    /// whichever path is no such file. No result is kept that rests on one ([`Engine::rests_on_left`]). So all is decided once more
    /// ([`Engine::takes_old`]) where one is new that a unit can have read.
    ///
    /// It does not matter here whether anybody can tell whose such a file is. One that is certainly nobody's goes only where its unit
    /// is put back: a run takes nothing away, and nor does a unit that is kept.
    ///
    /// Of a unit that the run did not settle, as it failed, waits for one that did or was not asked for, its results say what it has
    /// now ([`Engine::has_now`]).
    ///
    /// A directory counts too in which results had something, if there is nothing in it but what counts here: from nothing it would not
    /// be there either. Nobody can tell one that a unit made from one that somebody made for it, so it stays. Where the unit was put
    /// back in this run, or what it left was taken away as the project does not have it any more, and the directory is empty, a line
    /// says so.
    pub fn note_left(&mut self) {
        self.missing.retain(|unit| !self.settled.contains_key(unit));
        self.tell_what_is_changed();
        let real = Real::default();
        let at = |path: &Below| self.real_at(path, &real);
        let is_new_here = |unit: &&String| self.restored.contains_key(*unit) || self.cleared.contains(*unit);
        let came_back = |of: &[String]| of.iter().find(is_new_here).cloned();
        let missing = |of: &[String]| of.iter().find(|unit| self.missing.contains(*unit)).cloned();
        // Where nobody asks for something there that is new here, no result rests on it, and it does not matter what it is and whose. To
        // find that out takes a look at each result in the store, but none at a file.
        let (mut maybe, mut asked) = (Left::new(&self.world, &self.store), self.writes());
        let mut has_missing = false;
        self.each_left(|unit, path, content, now| {
            let Some(place) = self.world.places().of(&path.place) else { return };
            let is_whole = world::kind_of(content).0 == world::Kind::Tree;
            let dir = if is_whole { &path.path } else { left::above(&path.path) };
            if maybe.add_dir(place, &path.place, dir, now, unit)
                && let Some(at) = at(path)
            {
                has_missing |= self.missing.contains(unit) && maybe.is_at(&at);
                if !self.doubted.contains_key(&at) {
                    asked.add(&at, "");
                }
            }
        });
        let dirs = maybe.take_dirs();
        dirs.values()
            .filter_map(|(path, _)| at(path))
            .filter(|at| !self.doubted_dirs.contains_key(at))
            .for_each(|at| asked.add_dir(&at, ""));
        let is_asked = |asked: &Writes| !asked.is_empty() && self.can_have_read(asked);
        // Each run names a directory too in which nothing is any more.
        has_missing |=
            dirs.values().any(|(path, of)| missing(of).is_some() && at(path).is_some_and(|at| has_no_file(&at)));
        if !has_missing && !dirs.values().any(|(_, of)| came_back(of).is_some()) && !is_asked(&asked) {
            return;
        }
        let mut left = Left::new(&self.world, &self.store);
        left.knows(maybe);
        self.each_left(|unit, path, content, now| self.add_as_left(&mut left, unit, path, content, now));
        let dirs = left.take_dirs();
        let mut asked = self.writes();
        let there: BTreeSet<PathBuf> = left.paths().filter_map(at).collect();
        there.iter().filter(|at| !self.doubted.contains_key(*at)).for_each(|at| asked.add(at, ""));
        let maybe = self.dirs_with_only(dirs, &real, |at| there.contains(at) || self.doubted.contains_key(at));
        maybe.keys().filter(|at| !self.doubted_dirs.contains_key(*at)).for_each(|at| asked.add_dir(at, ""));
        if !has_missing && !maybe.values().any(|(of, _)| came_back(of).is_some()) && !is_asked(&asked) {
            return;
        }
        let gone = self.gone_units.iter().chain(&self.missing).map(|unit| (unit.as_str(), None)).collect();
        let mut left = self.whose_is_left(left, &gone, |_| false);
        // Of what a unit left that is gone only that counts which certainly nobody has: a unit to which this run does not come can have it.
        let mut of_missing: Vec<(String, Leftover)> = Vec::new();
        for unit in &self.missing {
            let stays = left.stays.remove(unit).into_iter().flatten().map(|(one, _)| one).filter(|one| one.is_nobodys);
            let all = left.goes.remove(unit).into_iter().flatten().chain(stays);
            of_missing.extend(all.map(|one| (unit.clone(), one)));
        }
        let stays = left.stays.iter().flat_map(|(unit, all)| all.iter().map(move |(one, _)| (unit, one)));
        let nobodys = left.goes.iter().flat_map(|(unit, all)| all.iter().map(move |one| (unit, one)));
        let stays = stays.chain(nobodys).chain(of_missing.iter().map(|(unit, one)| (unit, one)));
        let stays: Vec<_> = stays.collect();
        let is_by_place = |(_, one): &&(&String, &Leftover)| world::is_any(&one.content);
        let by_place: Vec<PathBuf> = stays.iter().filter(is_by_place).filter_map(|(_, one)| at(&one.path)).collect();
        let mut stays: BTreeMap<_, _> =
            stays.into_iter().filter_map(|(unit, one)| Some((at(&one.path)?, unit.clone()))).collect();
        self.without_outputs(&mut stays);
        self.without_outputs_of_others(&mut stays, &real);
        let mut lines: BTreeMap<PathBuf, (String, bool)> = BTreeMap::new();
        for (unit, one) in &of_missing {
            // One line for a directory, however many files of it are there.
            let whole = one.whole.as_ref().filter(|whole| whole.0 != one.path).and_then(|whole| at(&whole.0));
            if at(&one.path).is_some_and(|at| stays.contains_key(&at)) {
                let is_part = whole.is_some();
                lines.entry(whole.unwrap_or_else(|| one.at.clone())).or_insert_with(|| (unit.clone(), is_part));
            }
        }
        let mut dirs: BTreeMap<PathBuf, Vec<String>> = BTreeMap::new();
        for (dir, (of, inside)) in maybe.into_iter().rev() {
            let is_left =
                |at: &PathBuf| stays.contains_key(at) || self.doubted.contains_key(at) || dirs.contains_key(at);
            if inside.iter().all(is_left) {
                dirs.insert(dir, of);
            }
        }
        self.without_dirs_of_outputs(&mut dirs);
        let has_file = |dir: &Path| stays.range(dir.to_owned()..).next().is_some_and(|(at, _)| at.starts_with(dir));
        let is_empty = |dir: &Path| dirs.contains_key(dir) && !has_file(dir);
        let empty = dirs.iter().filter(|(dir, _)| is_empty(dir) && !dir.parent().is_some_and(is_empty));
        let end = "the project does not have that unit any more; delete it, or declare it as an input";
        let line = |(dir, of): (&PathBuf, &Vec<String>)| {
            let of_missing = missing(of).map(|unit| (unit, format!("it is empty, and {end}")));
            let of_one = || Some((came_back(of)?, "it is empty, and nobody can tell who made it".to_owned()));
            of_missing.or_else(of_one).map(|(unit, why)| (dir.clone(), unit, why))
        };
        let empty: Vec<_> = empty.filter_map(line).collect();
        stays.retain(|at, _| !self.doubted.contains_key(at));
        dirs.retain(|at, _| !self.doubted_dirs.contains_key(at));
        let is_new = !stays.is_empty() || !dirs.is_empty();
        self.by_place.extend(by_place.into_iter().filter(|at| stays.contains_key(at)));
        self.doubted.append(&mut stays);
        self.doubted_dirs.extend(dirs.into_iter().filter_map(|(at, of)| Some((at, of.into_iter().next()?))));
        for (at, (unit, is_part)) in lines {
            let part = if is_part { "not all that is in it is as it was then, and " } else { "" };
            self.tell_that_stays(&unit, &at, &format!("{part}{end}"));
        }
        for (dir, unit, why) in empty {
            self.tell_that_stays(&unit, &dir, &why);
        }
        if is_new && self.can_have_read(&self.at_doubted()) {
            self.moved();
            self.is_old = true;
        }
    }

    /// Those of these directories in which nothing is but files of which this says so and other ones of them, by the path to which no
    /// link leads: each with the units and with what is in it.
    fn dirs_with_only(
        &self,
        dirs: left::Dirs,
        real: &Real,
        is_left: impl Fn(&Path) -> bool,
    ) -> BTreeMap<PathBuf, (Vec<String>, Vec<PathBuf>)> {
        let mut there: BTreeMap<PathBuf, Vec<String>> = BTreeMap::new();
        for (path, of) in dirs.into_values() {
            if let Some(at) = self.real_at(&path, real) {
                there.entry(at).or_default().extend(of);
            }
        }
        let mut found = BTreeMap::new();
        // Each comes after what is in it.
        for (dir, mut of) in there.into_iter().rev() {
            let is_one = |at: &PathBuf| is_left(at) || found.contains_key(at);
            // The first one that is no such file ends it, however many are there.
            let one = |entry: std::io::Result<fs::DirEntry>| entry.ok().map(|entry| entry.path()).filter(is_one);
            if let Some(inside) = fs::read_dir(&dir).ok().and_then(|entries| entries.map(one).collect())
                && !self.is_input(&dir)
            {
                of.sort_unstable();
                of.dedup();
                found.insert(dir, (of, inside));
            }
        }
        found
    }

    /// Forgets those of these directories that are an output of a settled unit, or lie in one, and those in which one has its place:
    /// as a status foresees it, that output is not there yet.
    fn without_dirs_of_outputs(&self, dirs: &mut BTreeMap<PathBuf, Vec<String>>) {
        if dirs.is_empty() {
            return;
        }
        let mut others: BTreeMap<PathBuf, String> = dirs.keys().map(|dir| (dir.clone(), String::new())).collect();
        self.without_outputs(&mut others);
        let mut taken: HashSet<PathBuf> = dirs.keys().filter(|dir| !others.contains_key(*dir)).cloned().collect();
        let by_number: HashMap<left::Number, &PathBuf> =
            dirs.keys().filter_map(|dir| Some((left::number(dir)?, dir))).collect();
        let mut seen: HashSet<PathBuf> = HashSet::new();
        for kept in self.settled.values().flat_map(|one| one.outputs.values()) {
            let Kept::Path(path, _) = kept else { continue };
            let Some(at) = self.world.places().at(path) else { continue };
            for above in at.ancestors().skip(1) {
                if !seen.insert(above.to_owned()) {
                    break;
                }
                taken.extend(left::number(above).and_then(|number| by_number.get(&number)).map(|dir| (*dir).clone()));
            }
        }
        dirs.retain(|dir, _| !taken.iter().any(|one| one.starts_with(dir)));
    }

    /// Gives what other results left of each unit in the store and of each that the project does not have any more
    /// ([`Engine::each_other`]).
    fn each_left(&self, mut each: impl FnMut(&str, &Below, &str, &HashSet<(&str, &str)>)) {
        let none = BTreeMap::new();
        let settled = self.settled.iter().map(|(unit, one)| (unit, &one.outputs));
        let gone = self.gone_units.iter().chain(&self.missing);
        for (unit, outputs) in settled.chain(gone.map(|unit| (unit, &none))) {
            self.each_other(unit, outputs, self.missing.contains(unit), |path, content, now| {
                each(unit, path, content, now)
            });
        }
        for unit in self.others() {
            let outputs = self.has_now(unit);
            self.each_other(unit, &outputs, false, |path, content, now| each(unit, path, content, now));
        }
    }

    /// The units with a result of which this run does not know what they have now: it did not come to them, or could not settle them.
    /// One that the project does not have any more has nothing now.
    fn others(&self) -> impl Iterator<Item = &String> {
        let is_gone = |unit: &String| self.gone_units.contains(unit) || self.missing.contains(unit);
        self.store.units().filter(move |unit| !self.settled.contains_key(*unit) && !is_gone(unit))
    }

    /// What a unit has now to which the run did not come: the outputs of its result that is whole in its place. Where that is so of
    /// more than one, however old, nobody can tell which one is wanted, and it is what all of them have. The others count as left then. A
    /// result of another version that was not taken in can be the later one, so it only takes away from that. So does one that is given up:
    /// another one that had less can be gone already.
    fn has_now(&self, unit: &str) -> Cow<'_, BTreeMap<String, Kept>> {
        let done = || self.store.all(unit).iter().filter(|record| record.ended == Ended::Done);
        let good = || done().map(|record| &record.outputs);
        let has = |all: &BTreeMap<String, Kept>, one: &Kept| match one {
            Kept::Path(path, _) => all.values().any(|other| is_at(other, path)),
            Kept::Text(_) => true,
        };
        let has_all = |all: &BTreeMap<String, Kept>, of: &BTreeMap<String, Kept>| of.values().all(|one| has(all, one));
        let Some(newest) = good().next() else { return Cow::default() };
        let waiting = self.store.waiting(unit);
        // Nearly all results of a unit have the same paths, and then it does not matter which one it is.
        let is_alike = |had: &BTreeMap<String, Kept>| has_all(had, newest) && has_all(newest, had);
        if good().all(is_alike) && waiting.iter().all(|had| has_all(had, newest)) {
            return Cow::Borrowed(newest);
        }
        let is_there = |kept: &Kept| match kept {
            Kept::Path(path, content) if world::is_any(content) => {
                self.world.places().at(path).is_some_and(|at| at.symlink_metadata().is_ok())
            }
            Kept::Path(path, content) => matches!(self.world.has(path, content), Ok(true)),
            Kept::Text(_) => true,
        };
        let whole: Vec<_> = done().filter(|record| record.outputs.values().all(is_there)).collect();
        let stays = whole.iter().find(|record| !record.is_given_up());
        let mut now = stays.map(|record| record.outputs.clone()).unwrap_or_default();
        whole.iter().for_each(|record| now.retain(|_, one| has(&record.outputs, one)));
        for had in waiting.iter().filter(|had| had.values().all(is_there)) {
            now.retain(|_, one| has(had, one));
        }
        Cow::Owned(now)
    }

    /// Forgets those of these files that another unit has now to which the run did not come ([`Engine::has_now`]), if such a unit
    /// left them: in a run of a part, a file that moved from the one to the other is not in doubt.
    fn without_outputs_of_others(&self, files: &mut BTreeMap<PathBuf, String>, real: &Real) {
        let is_other = |unit: &String| !self.settled.contains_key(unit) && !self.gone_units.contains(unit);
        if !files.values().any(is_other) {
            return;
        }
        for unit in self.others() {
            for kept in self.has_now(unit).values() {
                let at = if let Kept::Path(path, _) = kept { self.real_at(path, real) } else { None };
                if let Some(at) = at.filter(|at| files.get(at).is_some_and(is_other)) {
                    files.remove(&at);
                }
            }
        }
    }

    /// Forgets those of these files that are an output of a settled unit, or lie in one, by whichever path.
    fn without_outputs(&self, files: &mut BTreeMap<PathBuf, String>) {
        if files.is_empty() {
            return;
        }
        // A place is a directory, by its number, and a name in it.
        let place = |at: &Path| Some((left::number(at.parent()?)?, at.file_name()?.to_owned()));
        let mut by_place: HashMap<_, PathBuf> = files.keys().filter_map(|at| Some((place(at)?, at.clone()))).collect();
        let above: HashSet<&Path> = files.keys().flat_map(|at| at.ancestors()).collect();
        let above: HashSet<left::Number> = above.into_iter().filter_map(left::number).collect();
        let names: HashSet<_> = files.keys().filter_map(|at| at.file_name().map(OsStr::to_owned)).collect();
        let mut is_output = |at: &Path| {
            if !at.file_name().is_some_and(|name| names.contains(name)) {
                return;
            }
            let file = place(at).and_then(|place| by_place.remove(&place));
            file.into_iter().for_each(|file| drop(files.remove(&file)));
        };
        let all =
            self.settled.iter().flat_map(|(unit, one)| one.outputs.iter().map(move |(name, kept)| (unit, name, kept)));
        for (unit, name, kept) in all {
            let Kept::Path(path, content) = kept else { continue };
            let Some(at) = self.world.places().at(path) else { continue };
            let (kind, has_others) = (world::kind_of(content).0, self.with_others(unit) == Some(name));
            if kind == world::Kind::Link && has_others {
                continue;
            }
            is_output(&at);
            // Few of the directories lie above one, and the list of what is in one is read from the store.
            if kind == world::Kind::Tree
                && !has_others
                && left::number(&at).is_some_and(|number| above.contains(&number))
            {
                let entries = self.store.entries(content).ok().flatten();
                entries.into_iter().flatten().for_each(|(below, _)| is_output(&at.join(below)));
            }
        }
    }

    /// Whether a record of before this run asks where one of these files lies, or that of a unit which ran in it.
    fn can_have_read(&self, files: &Writes) -> bool {
        let asker = |unit: &String| self.held.get(unit).and_then(|held| held.asker);
        let mut ran = self.settled.keys().filter_map(|unit| Some((unit, self.ran_in_this(unit)?.1)));
        self.may_read_at(files) || ran.any(|(unit, record)| self.asks_at(files, asker(unit), &record, &[]).is_some())
    }

    /// Where such files lie, each with its path as the one who writes there.
    fn at_doubted(&self) -> Writes<'_> {
        let mut writes = self.writes();
        self.doubted.keys().for_each(|at| writes.add(at, &at.to_string_lossy()));
        self.doubted_dirs.keys().for_each(|at| writes.add_dir(at, &at.to_string_lossy()));
        writes
    }

    /// Why this record is not used where its unit looked for such a file, or listed a directory above it: from nothing the file
    /// would not be there. What an output that is a link leads to is no look of the unit: the engine asks that itself
    /// ([`Engine::led_to`]).
    fn rests_on_left(
        &self,
        doubted: &Writes,
        asker: Option<AskerNo>,
        record: &Record,
        loose: &[NoteNo],
    ) -> Option<Excluded> {
        let at = self.asks_at(doubted, asker, record, loose)?;
        let at = Path::new(&at);
        let file = self.doubted.get(at).map(|unit| (unit, "file"));
        let (unit, what) = file.or_else(|| self.doubted_dirs.get(at).map(|unit| (unit, "directory")))?;
        let (unit, path) = (unit.clone(), self.shown(at));
        let is_by_place = self.by_place.contains(at);
        let or = if is_by_place || self.missing.contains(&unit) { " or declares it as an input" } else { "" };
        let whose = if is_by_place {
            format!("where {unit} had a file once, and nobody knows any more whether it is this one")
        } else {
            format!("which a result of {unit} left and which may not be there from nothing")
        };
        let why =
            format!("it looked where {path} is, {whose}; it runs each time until somebody deletes that {what}{or}");
        Some(Excluded::new(NotUsed::LeftBehind { path, unit }, why))
    }

    /// The first of these files about which this record asks.
    fn asks_at(&self, files: &Writes, asker: Option<AskerNo>, record: &Record, loose: &[NoteNo]) -> Option<String> {
        if files.is_empty() {
            return None;
        }
        let at = |no: QuestionNo, question: &Question| files.of(no, question).first().cloned();
        let is_led_to = |path: &String| self.led_to(&record.outputs).into_iter().flatten().any(|to| to == *path);
        let asked = |no: QuestionNo, question: &Question| {
            let looked = |_: &String| !matches!(question, Question::File(at) | Question::Tree(at) if is_led_to(at));
            at(no, question).filter(looked)
        };
        let notes = record.notes.iter().flat_map(|list| list.iter()).chain(loose);
        self.find_noted(asker, notes, asked, at)
    }

    fn shown(&self, at: &Path) -> String {
        at.strip_prefix(self.world.root()).unwrap_or(at).display().to_string()
    }

    /// The path below its place by which no link leads to this, where there is one: what comes back is foreseen by that.
    fn with_no_link(&self, path: &Below, real: &Real) -> Below {
        let place = Below { path: String::new(), ..path.clone() };
        let below = || {
            let at = self.world.places().at(path)?;
            let to = real.of(at.parent()?)?.join(at.file_name()?);
            to.strip_prefix(real.of(&self.world.places().at(&place)?)?).ok()?.to_str().map(str::to_owned)
        };
        below().map_or_else(|| path.clone(), |path| Below { path, ..place })
    }

    /// Where this is by such a path ([`Engine::with_no_link`]).
    fn real_at(&self, path: &Below, real: &Real) -> Option<PathBuf> {
        let (place, at) = (self.world.places().of(&path.place)?, self.world.places().at(path)?);
        let found = || {
            let (dir, top) = (real.of(at.parent()?)?, real.of(place)?);
            let to = dir.join(at.file_name()?);
            let below = to.strip_prefix(&top).ok()?;
            // Nearly always there is no link above the place either.
            Some(if top == place { to } else { place.join(below) })
        };
        Some(found().unwrap_or(at))
    }

    /// Whether what is at this path is an output that this unit has now, or in one, by whichever path.
    fn is_output_of(&self, unit: &str, at: &Path) -> bool {
        let outputs =
            self.held.get(unit).and_then(|held| held.kept.as_ref()).into_iter().flat_map(|(_, all)| all.values());
        outputs.filter_map(|kept| if let Kept::Path(path, content) = kept { Some((path, content)) } else { None }).any(
            |(path, content)| {
                let Some(own) = self.world.places().at(path) else { return false };
                let mut entries = self.store.entries(content).ok().flatten().into_iter().flatten();
                left::is_one(&own, at) || entries.any(|(below, _)| left::is_one(&own.join(below), at))
            },
        )
    }

    /// Whose result left what is in the way of an output, as words for that ([`Unplaced::error`]). Of a directory it says that it can
    /// be deleted only where nothing else is in it.
    fn who_left(&self, at: &Path) -> String {
        let is_dir = fs::symlink_metadata(at).is_ok_and(|there| there.is_dir());
        let is_empty = is_dir && fs::read_dir(at).is_ok_and(|mut entries| entries.next().is_none());
        let (mut words, mut of_a_part) = (String::new(), String::new());
        self.store.each_output(|unit, outputs| {
            if !words.is_empty() {
                return;
            }
            for (path, content) in outputs.values().filter_map(|kept| match kept {
                Kept::Path(path, content) => Some((path, content)),
                Kept::Text(_) => None,
            }) {
                let Some(left) = self.world.places().at(path) else { continue };
                let is_it = left::is_one(&left, at);
                if world::is_any(content) {
                    continue;
                }
                if is_it && self.is_as_left(path, content) {
                    words = format!(
                        "; a result of {unit} left it as {path}, and it can be deleted if no unit makes it now"
                    );
                    return;
                }
                if !is_dir || !of_a_part.is_empty() || !is_it && !left.starts_with(at) {
                    continue;
                }
                if is_empty {
                    of_a_part = format!("; it is empty, and a result of {unit} had {path} there: it can be deleted");
                } else if is_it && self.has_a_part(path, content) {
                    of_a_part =
                        format!("; a result of {unit} left it as {path}, and not all that is in it is as it was then");
                } else if !is_it && self.is_as_left(path, content) {
                    of_a_part = format!("; {path} is in it, which a result of {unit} had");
                }
            }
        });
        if words.is_empty() { of_a_part } else { words }
    }

    /// Whether something in the directory at this path is as a result had it that had the whole directory.
    fn has_a_part(&self, path: &Below, content: &str) -> bool {
        let entries = self.store.entries(content).ok().flatten().into_iter().flatten();
        entries.filter_map(|(below, entry)| in_a_whole(path, &below, entry)).any(|(at, is)| self.is_as_left(&at, &is))
    }

    /// The files that other results left of those of these units that are to be put back, before anybody is asked.
    fn leftovers(&self, units: &[(&str, Use)], number: u64, comes: impl Fn(&str) -> bool) -> Leftovers {
        let round = self.round(units, number);
        let mut left = Left::new(&self.world, &self.store);
        left.links_go = true;
        for (unit, (_, outputs)) in round.iter().filter(|(_, (is_put_back, _))| *is_put_back) {
            self.add_left(&mut left, unit, outputs);
        }
        self.whose_is_left(left, &round.into_iter().map(|(unit, (_, outputs))| (unit, Some(outputs))).collect(), comes)
    }

    /// The units of a round that were decided with this number, each with the outputs that it gets, and whether they are put back.
    fn round<'u>(&self, units: &[(&'u str, Use)], number: u64) -> BTreeMap<&'u str, (bool, &BTreeMap<String, Kept>)> {
        let held = |unit: &str| self.held.get(unit).filter(|held| held.number == number);
        units
            .iter()
            .filter_map(|(unit, what)| {
                let held = held(unit)?;
                Some((*unit, (held.is_put_back && *what == Use::PutBack, &held.kept.as_ref()?.1)))
            })
            .collect()
    }

    /// Adds the files that other results of this unit left at places where this one has none, or where they left a link and this
    /// one has something else.
    fn add_left(&self, left: &mut Left, unit: &str, outputs: &BTreeMap<String, Kept>) {
        let only_ours = self.missing.contains(unit);
        self.each_other(unit, outputs, only_ours, |path, content, now| {
            self.add_as_left(left, unit, path, content, now)
        });
    }

    /// Gives each output that other results of this unit had at places where this one has none, or where they had a link and this one
    /// has something else, and with it the directories in which this one has something, each by its place and its path. With `only_ours`
    /// only those results count that say that this project made them.
    fn each_other<'o>(
        &self,
        unit: &str,
        outputs: &'o BTreeMap<String, Kept>,
        only_ours: bool,
        mut each: impl FnMut(&Below, &str, &HashSet<(&'o str, &'o str)>),
    ) {
        let counts = |look: &Listed| !only_ours || self.says_ours(look.maker(), look.at_ms());
        let records = self.store.listed(unit).filter(counts).map(|look| &look.record().outputs);
        // Nearly all results of a unit have the same paths.
        let leaves_nothing = |had: &BTreeMap<String, Kept>| left::leaves_nothing(had, outputs);
        if !self.store.is_waiting(unit) && self.reads.last_of_equals(&self.store, unit).is_some_and(leaves_nothing) {
            return;
        }
        // What was not taken in does not say who made it.
        let waiting = match only_ours {
            true => self.store.all_left(unit, |had| self.had_ours(had)),
            false => self.store.waiting(unit),
        };
        let now = LazyCell::new(|| {
            let mut dirs = HashSet::new();
            for kept in outputs.values() {
                let Kept::Path(path, _) = kept else { continue };
                let mut dir = left::above(&path.path);
                while !dir.is_empty() && dirs.insert((path.place.as_str(), dir)) {
                    dir = left::above(dir);
                }
            }
            dirs
        });
        let others = records.chain(&waiting).filter(|had| !leaves_nothing(had));
        for kept in others.flat_map(BTreeMap::values) {
            if let Kept::Path(path, content) = kept
                && !outputs.values().any(|now| left::is_same_place(kept, now))
                && !self.leaves_at(unit, path)
            {
                each(path, content, LazyCell::force(&now));
            }
        }
    }

    /// Adds this file, if it is as this unit had it, or each such file in this directory. Adds the directories above it too, as
    /// nothing else can be in one of them.
    fn add_as_left(&self, left: &mut Left, unit: &str, path: &Below, content: &str, now: &HashSet<(&str, &str)>) {
        let Some(place) = self.world.places().of(&path.place) else { return };
        // Nearly all that older results had is gone, and often its directory too. Each directory is looked at once.
        if !left.add_dir(place, &path.place, left::above(&path.path), now, unit) {
            return;
        }
        let at = place.join(&path.path);
        if world::kind_of(content).0 != world::Kind::Tree {
            if self.is_as_left(path, content) && !self.is_input(&at) {
                left.add(place, path, unit, content, None);
            }
            return;
        }
        if !fs::symlink_metadata(&at).is_ok_and(|there| there.is_dir()) {
            return;
        }
        let whole = Rc::new((path.clone(), content.to_owned()));
        if world::is_any(content) {
            // Nobody knows any more what was in it, so all that is there can be of it.
            let mut show = |below: &Path, is: world::Kind| {
                let inside = in_dir(path, below);
                if is == world::Kind::Tree {
                    left.add_dir(place, &path.place, &inside.path, now, unit);
                } else if !self.is_input(&place.join(&inside.path)) {
                    left.add(place, &inside, unit, &world::any(is), Some(&whole));
                }
            };
            if all_in(&at, Path::new(""), &mut show).is_err() && !self.is_input(&at) {
                left.add(place, path, unit, content, Some(&whole));
            }
            return;
        }
        let Some(entries) = self.store.entries(content).ok().flatten() else {
            // Nobody can say what was in it, and it is one that was left all the same if its content is that.
            if self.is_as_left(path, content) && !self.is_input(&at) {
                left.add(place, path, unit, content, Some(&whole));
            }
            return;
        };
        // Then each thing in it is so too, and nothing else is there.
        let mut is_whole = self.is_as_left(path, content);
        let is_whole_as_left = is_whole;
        let mut inside = Vec::new();
        for (below, entry) in entries {
            if let foreseen::Entry::Tree(..) = entry {
                left.add_dir(place, &path.place, &in_dir(path, &below).path, now, unit);
            }
            let Some((path, content)) = in_a_whole(path, &below, entry) else { continue };
            // The inputs are asked for only here, where something is as it was left.
            if !is_whole_as_left && !self.is_as_left(&path, &content) {
                continue;
            }
            // What the unit keeps there beside its results stays, and so does the directory then.
            if self.leaves_at(unit, &path) || self.is_input(&place.join(&path.path)) {
                is_whole = false;
            } else {
                inside.push(place.join(&path.path));
                left.add(place, &path, unit, &content, Some(&whole));
            }
        }
        if is_whole && !self.is_input(&at) {
            left.add_whole(at, &whole, inside, unit);
        }
    }

    /// Whose these files are. A unit in `now` has these outputs, or none where the project does not have it any more.
    fn whose_is_left(
        &self,
        mut left: Left,
        now: &BTreeMap<&str, Option<&BTreeMap<String, Kept>>>,
        comes: impl Fn(&str) -> bool,
    ) -> Leftovers {
        if left.is_empty() {
            return Leftovers::default();
        }
        self.ask_whose(&mut left, now, comes);
        left.found(self.lost_an_output)
    }

    /// Compares each output that somebody has with the files ([`Engine::whose_is_left`]).
    fn ask_whose(
        &self,
        left: &mut Left,
        now: &BTreeMap<&str, Option<&BTreeMap<String, Kept>>>,
        comes: impl Fn(&str) -> bool,
    ) {
        let places = self.world.places();
        now.iter().for_each(|(unit, outputs)| left.has(unit, outputs.iter().flat_map(|all| all.values()), true));
        let is_settled = |unit: &str| !now.contains_key(unit) && self.settled.contains_key(unit);
        // Each round in which a file was left comes through here, and few units have anything to do with it.
        for (unit, settled) in &self.settled {
            let marks = settled.marks.get_or_init(|| Marks::of(settled.outputs.values()));
            if left.can_be_among(marks) && is_settled(unit) {
                let with_others = self.with_others(unit).and_then(|name| settled.outputs.get(name));
                left.has(unit, settled.outputs.values().filter(|kept| Some(*kept) != with_others), true);
                with_others.into_iter().for_each(|kept| left.has_with_others(unit, kept));
            }
        }
        // Those are not among the outputs of now of their units.
        for (unit, as_they_are) in self.left.iter().filter(|(unit, _)| is_settled(unit)) {
            as_they_are.values().filter_map(|path| places.at(path)).for_each(|at| left.has_left(unit, &at));
        }
        for unit in self.refused.iter().filter(|unit| !now.contains_key(unit.as_str())) {
            let outputs =
                self.held.get(unit).and_then(|held| held.kept.as_ref()).into_iter().flat_map(|(_, all)| all.values());
            let paths = outputs.filter_map(|kept| if let Kept::Path(path, _) = kept { places.at(path) } else { None });
            paths.for_each(|at| left.has_left(unit, &at));
        }
        // A run comes to nearly all units, however many results the store has of each.
        let is_known = |unit: &str| comes(unit) || now.contains_key(unit) || self.settled.contains_key(unit);
        for unit in self.store.units().filter(|unit| !is_known(unit)) {
            let waiting = self.store.waiting_apart(unit);
            left.had(unit, self.outputs_of(unit).chain(&waiting));
            if self.store.has_forgotten(unit) {
                left.had_something(unit, self.outputs_of(unit).chain(&waiting));
            }
        }
    }

    /// Takes away the files that go, before the first output of the round is put back, so that none is in the way of another unit.
    /// One that can't be taken away keeps no unit from being put back. `units`, `number` and `comes` are those that found them
    /// ([`Engine::what_is_left`]): whose each file is, is asked once more as it goes ([`Engine::set_aside`]). No more of them lie
    /// aside at a time than the process can keep open ([`away::at_once`]).
    fn clear_left(&mut self, left: &Leftovers, units: &[(&str, Use)], number: u64, comes: impl Fn(&str) -> bool) {
        let at_once = away::at_once();
        let mut aside = Vec::new();
        for (unit, goes) in &left.goes {
            for one in goes {
                let began = SystemTime::now();
                let did = match one.whole {
                    Some(_) => self.clear(one),
                    None => self.set_aside(one).map(|set| {
                        let is_aside = set.is_some();
                        aside.extend(set.map(|set| (unit.as_str(), one, set)));
                        is_aside
                    }),
                };
                self.note_put(unit, &one.at, false, began);
                // Whoever was decided before this saw it there. No result says that this unit makes something there: it was another
                // version of the plug-in that made it, or a result that is no more.
                if !matches!(did, Ok(false)) {
                    self.note_touched(unit, std::slice::from_ref(&one.path), &BTreeSet::new());
                }
                if let Err(error) = did {
                    self.tell_that_stays(unit, &one.at, &error.to_string());
                }
                if aside.len() >= at_once {
                    self.take_left_aside(std::mem::take(&mut aside), units, number, &comes);
                }
            }
        }
        self.take_left_aside(aside, units, number, &comes);
    }

    /// Asks whose these files that were set aside are now, and takes them away or back ([`Engine::whose_now`],
    /// [`Engine::take_aside`]).
    fn take_left_aside(
        &mut self,
        aside: Vec<(&str, &Leftover, away::Aside)>,
        units: &[(&str, Use)],
        number: u64,
        comes: impl Fn(&str) -> bool,
    ) {
        if aside.is_empty() {
            return;
        }
        let whys = {
            let round = self.round(units, number).into_iter();
            let now: BTreeMap<&str, Option<&BTreeMap<String, Kept>>> =
                round.map(|(unit, (_, outputs))| (unit, Some(outputs))).collect();
            self.whose_now(&aside, &now, comes, true)
        };
        self.take_aside(aside, whys);
    }

    /// Sets this file aside, under a name of its own in its directory, where it is still as the result left it: from then on it is
    /// gone for everybody ([`away::set_aside`]). Nothing that was found before says whose it is in that moment: a link to it can
    /// have come from the place of an output since. So that is asked once more, now that nothing can come any more
    /// ([`Engine::whose_now`]), and the file goes for good, or comes back ([`Engine::take_aside`]). An engine that is killed in
    /// between leaves a note, by which the next one puts it back.
    fn set_aside(&mut self, one: &Leftover) -> std::io::Result<Option<away::Aside>> {
        self.forget_looks_at(one);
        // This look comes first: what the second one finds as it was left is what may go.
        let there = self.world.stands(&one.at);
        let is_it = there.content.as_ref() == Some(&one.content) || one.at.is_symlink();
        if !is_it || !self.is_as_left(&one.path, &one.content) {
            return Ok(None);
        }
        let write = self.writes_at(&one.at);
        let set = away::set_aside(&one.at, &self.store.halves(), there);
        self.world.wrote(write);
        match set {
            Ok(set) => {
                let beside = self.writes_at(set.path());
                self.world.wrote(beside);
                Ok(Some(set))
            }
            // Somebody took it away meanwhile.
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(None),
            Err(error) => Err(error),
        }
    }

    /// Why each of these files that were set aside may be somebody's now, or nothing where it is nobody's: each output that somebody
    /// has is compared with them once more, by the place of each, which a link to it names as well as the file itself.
    fn whose_now(
        &self,
        aside: &[(&str, &Leftover, away::Aside)],
        now: &BTreeMap<&str, Option<&BTreeMap<String, Kept>>>,
        comes: impl Fn(&str) -> bool,
        links_go: bool,
    ) -> Vec<Option<String>> {
        let mut left = Left::new(&self.world, &self.store);
        left.links_go = links_go;
        for (unit, one, _) in aside {
            if let Some(place) = self.world.places().of(&one.path.place) {
                left.add(place, &one.path, unit, &one.content, None);
            }
        }
        self.ask_whose(&mut left, now, comes);
        aside.iter().map(|(_, one, _)| left.why_not_nobodys(&one.at)).collect()
    }

    /// Takes away each file that was set aside where nobody has it now either, and where it is still as the result left it there,
    /// where nobody else can name it ([`away::Aside::take_away`]). Each other one goes back to its place, unless something else came
    /// there meanwhile: then it stays beside that as NAME.saved-N, and a line names it ([`tell_beside`]). Gives the units of those
    /// that went.
    fn take_aside(&mut self, aside: Vec<(&str, &Leftover, away::Aside)>, whys: Vec<Option<String>>) -> Vec<String> {
        let mut went = Vec::new();
        for ((unit, one, set), why) in aside.into_iter().zip(whys) {
            let (write, beside) = (self.writes_at(&one.at), self.writes_at(set.path()));
            let outcome = match &why {
                None => set.take_away(),
                Some(_) => Ok(set.back()),
            };
            self.world.wrote(write);
            self.world.wrote(beside);
            match outcome {
                Ok(away::Outcome { done: true, .. }) => went.push(unit.to_owned()),
                Ok(away::Outcome { beside: Some(saved), .. }) => tell_beside(self.world.root(), &one.at, &saved),
                Ok(_) => self.tell_that_stays(unit, &one.at, why.as_deref().unwrap_or("it changed as it went")),
                Err(error) => self.tell_that_stays(unit, &one.at, &error.to_string()),
            }
        }
        went
    }

    /// Looks whether an output is gone that was there before files went that results had left ([`Leftovers::there`]). No path is
    /// known by which that can be. If it is so all the same, all units are decided again, and in this run no such file goes any
    /// more.
    fn look_after(&mut self, left: &Leftovers) {
        if !left.there.iter().all(|at| at.exists()) {
            self.moved();
            (self.is_old, self.lost_an_output) = (true, true);
        }
    }

    /// Whether an output of a settled unit is not there any more, so that all units have to be decided again
    /// ([`Engine::takes_old`]).
    pub fn is_old(&self) -> bool {
        self.is_old
    }

    /// The outputs of all results of this unit, however many there are: another project with this store can have made more of
    /// them than a decision looks at since a file came to its place here.
    fn outputs_of(&self, unit: &str) -> impl Iterator<Item = &BTreeMap<String, Kept>> {
        self.store.each(unit).map(|record| &record.outputs)
    }

    /// Takes away the files of units that the project does not have any more, for a language whose tools find a file that no
    /// unit makes now. The language says which units these are: for others such a file is a person's result. Only a file goes
    /// that is still as a run of such a unit left it, and that no result of another unit has as an output or in one, and a whole
    /// directory only if that holds for all that is in it. Gives how many of these outputs went. A line says of each other one that is
    /// still there why it stays.
    pub fn clear_gone(&mut self, units: &BTreeSet<String>) -> Result<usize> {
        let mut left = Left::new(&self.world, &self.store);
        units.iter().for_each(|unit| self.add_left(&mut left, unit, &BTreeMap::new()));
        let now: BTreeMap<&str, Option<&BTreeMap<String, Kept>>> =
            units.iter().map(|unit| (unit.as_str(), None)).collect();
        let left = self.whose_is_left(left, &now, |_| false);
        let at_once = away::at_once();
        let (mut went, mut aside) = (0, Vec::new());
        for (unit, one) in left.goes.iter().flat_map(|(unit, all)| all.iter().map(move |one| (unit, one))) {
            let did = if one.whole.is_none() {
                // Whose it is is asked once more as it goes. One that can't be set aside keeps none of the others from going, nor
                // those that are aside from being decided.
                match self.set_aside(one) {
                    Ok(set) => aside.extend(set.map(|to| (unit.as_str(), one, to))),
                    Err(error) => self.tell_that_stays(unit, &one.at, &error.to_string()),
                }
                if aside.len() >= at_once {
                    went += self.take_gone_aside(std::mem::take(&mut aside), &now);
                }
                false
            } else {
                // Somebody can put something into the directory while it goes.
                self.clear(one).unwrap_or_else(|error| {
                    self.tell_that_stays(unit, &one.at, &error.to_string());
                    false
                })
            };
            if did {
                went += 1;
                self.cleared.insert(unit.clone());
            }
        }
        went += self.take_gone_aside(aside, &now);
        self.tell_what_stays(&left);
        self.gone_units.extend(units.iter().cloned());
        self.note_changed();
        Ok(went)
    }

    /// [`Engine::take_left_aside`] for units that the project does not have any more. Gives how many went.
    fn take_gone_aside(
        &mut self,
        aside: Vec<(&str, &Leftover, away::Aside)>,
        now: &BTreeMap<&str, Option<&BTreeMap<String, Kept>>>,
    ) -> usize {
        if aside.is_empty() {
            return 0;
        }
        let whys = self.whose_now(&aside, now, |_| false, false);
        let went = self.take_aside(aside, whys);
        let count = went.len();
        self.cleared.extend(went);
        count
    }

    /// Whether this result has a name of this project under each of its keys ([`Engine::own_first`]), and was made while it had it.
    fn is_ours(&self, maker: &Maker, at_ms: u64) -> bool {
        self.own.iter().all(|(key, names)| {
            let end = maker.by.get(key).and_then(|name| names.get(name));
            end.is_some_and(|end| end.is_none_or(|end| at_ms <= end))
        })
    }

    /// Whether this result says that this project made it ([`Engine::own_first`]). One that names no project says so of none.
    fn says_ours(&self, maker: &Maker, at_ms: u64) -> bool {
        !self.own.is_empty() && self.is_ours(maker, at_ms)
    }

    /// The plug-in read the whole project, and these are all units that it has. What results of other units left counts as left from
    /// now on: it stays, as it can be all that somebody has of such a result, and each run names it. No result is kept of a unit that
    /// looked at it.
    ///
    /// Only this says that a unit is gone, and never that a run does not ask for it. It is so for this project alone, though others can
    /// have the same store: only a result counts that has a name of this project, so say those first ([`Engine::own_first`]). One that
    /// names another project, or none, says nothing of what is here. Where a unit of the project can have
    /// the file, by a result of it to which this run does not come, nobody can tell, and nothing is said.
    ///
    /// What is at one of the `inputs` counts as left for no unit, also not for those that the project has.
    ///
    /// A unit that the run settles is not gone, whether it is one of these or not. A plug-in that read a part of the project, or that
    /// knows some units only once another one ran, is asked instead ([`Plugin::gone`]).
    pub fn has_only(&mut self, all: AllUnits) {
        let is_gone = |unit: &&String| !all.units.contains(*unit);
        self.missing = self.store.units().filter(is_gone).filter(|unit| self.has_ours(unit)).cloned().collect();
        self.has_inputs(&all.inputs);
        self.note_changed();
    }

    /// What is at one of these paths, or below it, counts as left for no unit ([`AllUnits::inputs`]).
    pub fn has_inputs(&mut self, inputs: &[Below]) {
        self.inputs = OnceCell::from(self.at_inputs(inputs));
    }

    /// The same, for a plug-in that has to look for those paths: it is asked once at most, and only where a unit left something that is
    /// still there. Where it fails, nothing counts as left, and the run or status ends with its error.
    pub fn has_inputs_of(&mut self, says: SaysInputs<'a>) {
        (self.inputs, self.says_inputs) = (OnceCell::new(), Some(says));
    }

    fn at_inputs(&self, inputs: &[Below]) -> HashSet<PathBuf> {
        let real = Real::default();
        let ats = inputs.iter().flat_map(|path| [self.world.places().at(path), self.real_at(path, &real)]);
        ats.flatten().collect()
    }

    /// The error of whoever was asked for the inputs ([`Engine::has_inputs_of`]).
    pub(crate) fn got_inputs(&self) -> Result<()> {
        self.no_inputs.take().map_or(Ok(()), Err)
    }

    /// Whether a result of this unit says that this project made it.
    fn has_ours(&self, unit: &str) -> bool {
        self.store.listed(unit).any(|look| self.says_ours(look.maker(), look.at_ms()))
            || self.store.left(unit).any(|had| self.had_ours(had))
    }

    /// Whether this project made one of the results that had this, as far as is known.
    fn had_ours(&self, had: &crate::store::Had) -> bool {
        !self.own.is_empty() && had.maker.as_ref().is_none_or(|maker| self.is_ours(maker, had.at_ms))
    }

    /// Asks the plug-in at the end of a pass which units the project does not have any more, where it says that ([`Plugin::gone`]).
    pub(crate) fn ask_who_is_gone(&mut self) -> Result<()> {
        if !self.plugin.as_deref().is_some_and(Plugin::says_who_is_gone) {
            return Ok(());
        }
        let is_open = |unit: &&String| !self.settled.contains_key(*unit) && self.has_ours(unit);
        let open: BTreeSet<String> = self.store.units().filter(is_open).cloned().collect();
        let gone = match self.plugin.as_deref_mut() {
            Some(plugin) if !open.is_empty() => plugin.gone(&open)?,
            _ => BTreeSet::new(),
        };
        self.missing = &gone & &open;
        self.note_changed();
        Ok(())
    }

    /// Notes what is at the places of these units, which the project does not have any more, and is like nothing that they had there.
    /// Only what this project had there counts: another one with this store can have a unit of that name, and not this one.
    fn note_changed(&mut self) {
        let (none, real) = (BTreeMap::new(), Real::default());
        let (mut there, mut left) = (HashMap::new(), Left::new(&self.world, &self.store));
        for unit in self.missing.union(&self.gone_units) {
            self.each_other(unit, &none, true, |path, content, _| {
                let Some(at) = self.world.places().at(path).filter(|at| left.is_at(at)) else { return };
                let is_dir = world::kind_of(content).0 == world::Kind::Tree;
                let is_dir_as_left = || self.has_a_part(path, content) || has_no_file(&at);
                let is_like = self.is_as_left(path, content) || is_dir && is_dir_as_left();
                let (_, was) = there.entry(at).or_insert_with(|| (self.real_at(path, &real), None));
                // Whoever of them had it as it is left it so.
                *was = if is_like { Some(None) } else { was.take().or_else(|| Some(Some(unit.clone()))) };
            });
        }
        let changed = there.into_values().filter_map(|(at, unit)| Some((at?, unit??)));
        let changed: Vec<_> = changed.filter(|(at, _)| !self.is_input(at)).collect();
        self.changed = changed.into_iter().collect();
    }

    /// Says of each file that somebody changed where a unit had it that is gone that it stays, if no other unit can have it: by its
    /// result of now, or by one of those that it has where this run did not come to it.
    fn tell_what_is_changed(&mut self) {
        let mut changed = std::mem::take(&mut self.changed);
        changed.retain(|at, _| at.symlink_metadata().is_ok());
        if changed.is_empty() {
            return;
        }
        let is_gone = |unit: &str| self.missing.contains(unit) || self.gone_units.contains(unit);
        let others = self.store.units().filter(|unit| !self.settled.contains_key(*unit) && !is_gone(unit));
        let results = others.flat_map(|unit| self.outputs_of(unit));
        let real = Real::default();
        for kept in self.settled.values().map(|one| &one.outputs).chain(results).flat_map(BTreeMap::values) {
            let Kept::Path(path, _) = kept else { continue };
            let Some(at) = self.real_at(path, &real) else { continue };
            changed.retain(|one, _| !one.starts_with(&at) && !at.starts_with(one));
        }
        changed.iter().for_each(|(at, unit)| self.tell_that_stays(unit, at, "somebody changed it"));
        self.changed = changed;
    }

    /// Whether this is something that a unit reads and none makes, or lies in it.
    fn is_input(&self, at: &Path) -> bool {
        let inputs = self.inputs.get_or_init(|| match self.says_inputs.as_ref().map(|says| says()) {
            None => HashSet::new(),
            Some(Ok(inputs)) => self.at_inputs(&inputs),
            Some(Err(error)) => {
                self.no_inputs.replace(Some(error));
                // Nobody knows what is somebody's, so all may be.
                [PathBuf::from("/")].into()
            }
        });
        let is_one = |at: &Path| at.ancestors().any(|at| inputs.contains(at));
        let real = || Some(fs::canonicalize(at.parent()?).ok()?.join(at.file_name()?));
        !inputs.is_empty() && (is_one(at) || real().is_some_and(|at| is_one(&at)))
    }

    /// Notes that the engine has just changed what is at this path for this unit, and had not begun with that at `began`, for whoever
    /// runs now and looks there ([`Races`]). Where it puts an output back in a run, also for whoever read there before in this run
    /// ([`Engine::ran_already`]), by the moment when it was done. What a result left and goes is not noted so: whoever ran on that
    /// stays as it ended, as for any path that nobody declared.
    fn note_put(&mut self, unit: &str, at: &Path, comes_back: bool, began: SystemTime) {
        let is_noted = comes_back && self.wrote_first.is_some();
        if !self.races.is_open() && !is_noted {
            return;
        }
        let (at, now) = (Ways::new(&self.world).of_output(at.to_owned()), SystemTime::now());
        for at in at.without_links() {
            if self.races.is_open() {
                self.races.put(unit, at, began);
            }
            if is_noted {
                self.put_in_run.entry(at.to_owned()).or_default().push((unit.to_owned(), now));
            }
        }
    }

    /// Takes this directory away if it is still as the result left it, and says whether it did. Somebody can have changed it since
    /// the engine found whose it is, and then it is his. So it goes from its place first, and is compared only then
    /// ([`away::take_away`]): what is another one by now comes back to its place, or a line says where it lies. A directory goes so
    /// with all that is in it, or stays with all of it. A file that a result left goes as [`Engine::set_aside`] says.
    fn clear(&mut self, one: &Leftover) -> std::io::Result<bool> {
        self.forget_looks_at(one);
        // Of a place that is known only by its name, nobody knows what was in it: it can be a person's.
        if world::is_any(&one.content) {
            return Ok(false);
        }
        // This look comes first: what the second one finds as it was left is what may go.
        let there = self.world.stands(&one.at);
        let is_it = there.content.as_ref() == Some(&one.content) || one.at.is_symlink();
        if !is_it || !self.is_as_left(&one.path, &one.content) {
            return Ok(false);
        }
        let write = self.writes_at(&one.at);
        let outcome = away::take_away(&one.at, &self.store.halves(), &there);
        self.world.wrote(write);
        let outcome = outcome?;
        outcome.beside.iter().for_each(|beside| tell_beside(self.world.root(), &one.at, beside));
        Ok(outcome.done)
    }

    /// Forgets the looks at it from before, also by the path of an output that comes in its place.
    fn forget_looks_at(&mut self, one: &Leftover) {
        let others = one.within.iter().map(|(_, at)| at).filter(|at| !one.at.starts_with(at));
        for at in others.chain([&one.at]) {
            let write = self.writes_at(at);
            self.world.wrote(write);
        }
    }

    /// Whether the file or the directory at this path is as a result had it. A link where the result had one of these is
    /// somebody's, as in [`Engine::link_in_place`].
    fn is_as_left(&self, path: &Below, content: &str) -> bool {
        let places = self.world.places();
        let Some(at) = places.at(path).filter(|_| places.is_below(path)) else { return false };
        let can_be_its = match world::kind_of(content).0 {
            world::Kind::Link => at.is_symlink(),
            world::Kind::Tree => at.is_dir() && !at.is_symlink(),
            _ => at.is_file() && !self.world.is_link_of_no_checkout(path),
        };
        can_be_its && (world::is_any(content) || matches!(self.world.has(path, content), Ok(true)))
    }

    /// The outputs of this unit that this engine put back in their places, in all its passes. The others were there: a host
    /// that writes files of its own beside a result can tell whether only those came back.
    pub fn restored(&self, unit: &str) -> Vec<String> {
        self.restored.get(unit).into_iter().flatten().cloned().collect()
    }

    /// Whether the result of this unit was given out last with nothing put back, as the plug-in left as it is each output
    /// that was not in its place ([`PutAnswer::Leave`]): the unit is kept, as one whose outputs are all there.
    pub fn is_kept_as_is(&self, unit: &str) -> bool {
        self.as_is.contains(unit)
    }

    /// The host's own questions in the record that this unit is kept from or put back from, each as its kind and text, in the
    /// order of the record. `None` where it was decided to run, or not decided. A later record of the unit is not what holds.
    pub fn own_notes_of_kept(&self, unit: &str) -> Option<Vec<(String, String)>> {
        let held = self.held.get(unit).filter(|held| held.kept.is_some())?;
        let notes = held.record.iter().flat_map(|record| record.notes.iter()).flat_map(|list| list.iter());
        let own = notes.filter_map(|note| match self.store.facts.question(*note) {
            Question::Own(kind, text) => Some((kind.clone(), text.clone())),
            _ => None,
        });
        Some(own.collect())
    }

    /// Asks the plug-in to run these units. Gives the number of the request.
    pub fn start(&mut self, units: Vec<(String, Why)>) -> Result<u64> {
        // The units can write anything: no look from before serves a later decision, nor what they read ([`Engine::hold`]).
        self.moved();
        self.runs = false;
        units.iter().for_each(|(unit, _)| drop(self.not_given.remove(unit)));
        let id = self.next;
        self.next += 1;
        let names = units.iter().map(|(unit, _)| unit.clone()).collect();
        for (unit, why) in &units {
            if let Why::Excluded(Excluded { kind: NotUsed::Version, why }) = why
                && self.abilities.is_of_one(why)
            {
                *self.once_more.entry(why.clone()).or_default() += 1;
            }
            self.races.starts(unit);
            *self.starts.entry(unit.clone()).or_default() += 1;
        }
        let withdrawn = self.store.withdrawn()?;
        // What a unit takes over is what the plug-in is told now, whatever a later decision finds.
        for (unit, _) in &units {
            match self.taking.remove(unit) {
                Some(record) => drop(self.takes.insert(unit.clone(), record)),
                None => drop(self.takes.remove(unit)),
            }
        }
        let mut found: BTreeMap<String, Unforced> =
            units.iter().filter_map(|(unit, _)| Some((unit.clone(), self.finding.remove(unit)?))).collect();
        let one = |(unit, why): (String, Why)| {
            let questions = |record: &Rc<Record>| Some((record.id.clone(), self.take_over.get(&unit)?.clone()));
            let take_over = self.takes.get(&unit).and_then(questions);
            let take_over = take_over.map(|(record, questions)| TakeOver { record, questions });
            let found = found.remove(&unit);
            Do { outputs: self.before(&unit, &withdrawn), take_over, found, unit, why }
        };
        let units = units.into_iter().map(one).collect();
        let plugin = self.plugin.as_deref_mut().ok_or_else(|| Error::new("there is no plug-in to run units"))?;
        plugin.start(id, units)?;
        self.open.insert(id, names);
        Ok(id)
    }

    /// Whether the file at `at` of one of these outputs, which had the stamp `was` in the look before its unit's line and has
    /// `now` with only its time of a change moved, holds what it held then: the store moved that time with a name of its own
    /// ([`World::is_ours`]), or a whole read finds the bytes that the store kept of it now, with one stamp before the read and
    /// after it. Somebody may name the file again between the look and the read: the read decides, and the next look that
    /// finds a stamp other than `now` reads again. With `is_of_now`, the read has to find `now` too, as what it found is then
    /// noted for `now`: a look taken before a read never gets the bytes of that read. Any other move is a write for all that
    /// anybody can tell. That read starts nothing.
    fn holds_kept(
        &self,
        outputs: &BTreeMap<String, Kept>,
        at: &Path,
        stamps: (&world::Stamp, &world::Stamp),
        is_of_now: bool,
    ) -> bool {
        let (was, now) = stamps;
        if self.world.is_ours(was, now) {
            return true;
        }
        let Some(digest) = self.kept_digest(outputs, at) else { return false };
        matches!(world::check(at, &digest), Ok(Some((read, _))) if !is_of_now || read == *now)
    }

    /// The digest of the bytes that the store kept of the file at `at`, where that is one of these outputs or a file in one.
    fn kept_digest(&self, outputs: &BTreeMap<String, Kept>, at: &Path) -> Option<String> {
        let places = self.world.places();
        outputs.values().find_map(|kept| {
            let Kept::Path(path, content) = kept else { return None };
            let below = at.strip_prefix(places.at(path)?).ok()?.to_owned();
            let entries = self.store.entries(content).ok()??;
            let (_, entry) = entries.into_iter().find(|(one, _)| *one == below)?;
            let crate::foreseen::Entry::File(content) = entry else { return None };
            let (kind, digest) = world::kind_of(&content);
            matches!(kind, Kind::File | Kind::Program).then(|| digest.to_owned())
        })
    }

    /// The outputs of the newest result of a unit that is not forbidden, where they still are somewhere.
    fn before(&self, unit: &str, withdrawn: &Withdrawn) -> BTreeMap<String, Before> {
        let is_free = |record: &&Rc<Record>| record.ended == Ended::Done && self.forbidden(record, withdrawn).is_none();
        let done = self.store.records(unit).iter().find(is_free);
        let outputs = done.into_iter().flat_map(|record| &record.outputs).filter_map(|(name, kept)| {
            let before = match kept {
                Kept::Text(text) => Before::Text(text.clone()),
                Kept::Path(path, content) if matches!(self.world.has(path, content), Ok(true)) => {
                    Before::Path(self.world.places().at(path)?)
                }
                Kept::Path(_, content) => Before::Path(self.store.file(content)?),
            };
            Some((name.clone(), before))
        });
        outputs.collect()
    }

    /// Waits for the next thing that the plug-in says of the units that run. `None` where it says nothing until then.
    pub fn event(&mut self, until: Option<Instant>) -> Result<Option<Heard>> {
        let plugin = self.plugin.as_deref_mut().ok_or_else(|| Error::new("there is no plug-in to wait for"))?;
        match plugin.event(until)? {
            Some(event) => self.hear(event).map(Some),
            None => Ok(None),
        }
    }

    /// Writes the records of the units that ended, though their request did not. The plug-in cannot be asked again whether
    /// its own known questions have the same answers, so a record with one of them is not complete. The host's record
    /// holds no answers of the host's own, so the next run makes that stage once more.
    pub fn rescue(&mut self) -> Result<()> {
        for (_, (mut ran, outputs, used)) in std::mem::take(&mut self.ran) {
            if matches!(ran.ended, Ended::NotRun | Ended::Again) {
                continue;
            }
            if let Some(record) = self.took_over_record(&mut ran, &outputs) {
                self.keep_later(record);
            } else if let Ok(record) = self.record(ran, outputs, used, &mut SharedLists::new(), None) {
                self.keep_later(record);
            }
        }
        self.write()
    }

    /// Ends all that runs. Gives the units that had not ended.
    pub fn abandon(&mut self) -> Result<Vec<String>> {
        let open: Vec<String> = std::mem::take(&mut self.open).into_values().flatten().collect();
        let plugin = self.plugin.as_deref_mut().ok_or_else(|| Error::new("there is no plug-in to end"))?;
        plugin.restart()?;
        self.moved();
        let ended: Vec<String> = open.iter().filter(|unit| self.ran.contains_key(*unit)).cloned().collect();
        let open: Vec<String> = open.into_iter().filter(|unit| !self.ran.contains_key(unit)).collect();
        self.did_not_start(open.iter().map(String::as_str));
        self.finish(ended, true)?;
        self.facts.clear();
        self.shared.clear();
        Ok(open)
    }

    /// Takes what was said of the units that run.
    pub fn hear(&mut self, event: Event) -> Result<Heard> {
        match event {
            Event::Facts(facts) => {
                for one in facts {
                    let told = self.told(one)?;
                    self.facts.push(told);
                }
            }
            Event::Stamps(stamps) => {
                if let Some(read) = &self.read_in_run {
                    let digests = stamps.files.iter().filter(|(_, known)| known.content.is_some());
                    let files = digests.map(|(path, known)| (path.clone(), known.clone())).collect();
                    let digests = Stamps { files, once: stamps.once.clone(), ..Stamps::default() };
                    read.lock().unwrap_or_else(PoisonError::into_inner).take(digests);
                }
                self.world.learn(stamps);
            }
            Event::Shared(name, asked) => {
                let asked = asked.into_iter().map(|one| self.told(one)).collect::<Result<_>>()?;
                if self.shared.insert(name.clone(), asked).is_some() {
                    return Err(Error::new(format!("two shared lists have the name {name}")));
                }
            }
            Event::Ran(ran) if ran.observed_by == Some(Observer::Engine) => {
                return Err(Error::new(format!(
                    "of {} it says that the engine saw it, which only the engine can say",
                    ran.unit
                )));
            }
            Event::Ran(mut ran) => {
                // Nobody saw how its program used these files.
                ran.parts.iter_mut().filter(|part| part.is_seen()).for_each(|part| part.files.clear());
                return self.hear_end(ran, Vec::new());
            }
            Event::Watched(ran, used, moved) => {
                let unit = ran.unit.clone();
                let heard = self.hear_end(Ran { observed_by: Some(Observer::Engine), ..ran }, used)?;
                self.held.entry(unit).and_modify(|held| held.moved = moved);
                return Ok(heard);
            }
            Event::Done(id) => {
                let units =
                    self.open.remove(&id).ok_or_else(|| Error::new(format!("no request has the number {id}")))?;
                self.ended_requests.push(id);
                self.finish(units, false)?;
                self.tell_taken()?;
                return Ok(Heard::Done(id));
            }
        }
        Ok(Heard::More)
    }

    /// Takes that a unit ended.
    fn hear_end(&mut self, mut ran: Ran, mut used: Vec<Asked>) -> Result<Heard> {
        let (unit, recorded) = (ran.unit.clone(), used.len());
        if !self.held.contains_key(&unit) || self.ran.contains_key(&unit) {
            return Err(Error::new(format!("{unit} ended, and it was not asked to run")));
        }
        // What the plug-in read whole for it the engine need not read again, where the stamp is the same at its own look.
        let read = std::mem::take(&mut ran.read);
        self.world.learn_read(&read).map_err(|why| Error::new(format!("the plug-in's read for {unit}: {why}")))?;
        self.later.remove(&unit);
        self.struck.remove(&unit);
        // It can have written anything, also what it does not name as an output.
        self.ended_by.insert(unit.clone(), SystemTime::now());
        if self.had_all_starts(&unit) && self.wrote_first.is_some() && ran.ended == Ended::Failed {
            let starts = self.starts.get(&unit).copied().unwrap_or_default();
            let which = if starts == 2 { "its second start".to_owned() } else { format!("start {starts} of it") };
            let word = ran.word.unwrap_or_default();
            ran.word = Some(format!("{word}; it had run in this run already, and this was {which}"));
        }
        // What a unit makes that starts twice in one run can rest on what its first start left, and no other build has that.
        if let Some(path) = self.wrote_first.as_ref().and_then(|wrote| wrote.get(&unit))
            && !matches!(ran.complete, Complete::No(_))
        {
            let what = "it ran twice in this run, and the second time what it wrote the first time was there";
            let path = path.display().to_string();
            let why = format!("{what}: {path}");
            ran.complete = Complete::No(Missing::new(Gap::RanTwice { path }, why));
        }
        self.moved();
        let mut outputs = BTreeMap::new();
        if ran.ended == Ended::Done {
            // Where nobody took the times when the line came, the plug-in is in this process and says it now.
            let said = ran.said_at.take().unwrap_or_else(|| self.clock().take(&ran.wrote()));
            let mut search = self.world.places().search();
            self.store.copies_are(&ran.copies);
            for (name, output) in &ran.outputs {
                let kept = self.keep(output, ran.left.get(name), &mut search)?;
                if let Some(path) = self.store.written_to().first()
                    && !matches!(ran.complete, Complete::No(_))
                {
                    let path = path.display();
                    let why = format!("its output {name}: {path} {WRITTEN_TO}");
                    ran.complete = Complete::No(Missing::new(Gap::OutputOpen { output: name.clone() }, why));
                }
                match kept {
                    Ok((kept, not_left)) => {
                        if let Some(why) = not_left {
                            let why = format!("its output {name} {why}");
                            if self.plugin.as_deref().is_some_and(Plugin::gives_what_was_left) {
                                ran.ended = Ended::Failed;
                                ran.word = Some(format!("{why}; something else wrote there meanwhile"));
                            } else if !matches!(ran.complete, Complete::No(_)) {
                                let gap = Gap::OutputNotLeft { output: name.clone() };
                                ran.complete = Complete::No(Missing::new(gap, why));
                            }
                        }
                        drop(outputs.insert(name.clone(), kept));
                    }
                    Err(why) => {
                        ran.ended = Ended::Failed;
                        ran.word = Some(why);
                    }
                }
            }
            // What it says its run left at a name that is none of its outputs is nothing that the store read.
            if let Some(name) = ran.left.keys().find(|name| !ran.outputs.contains_key(*name))
                && !matches!(ran.complete, Complete::No(_))
            {
                let why = format!("it says what its run left at {name}, which is none of its outputs");
                ran.complete = Complete::No(Missing::new(Gap::OutputNotLeft { output: name.clone() }, why));
            }
            self.store.copies_are(&BTreeMap::new());
            // A host's file that the store kept was seen before its name moved the file's time of a change: a unit decided
            // later that reads it, through an output or the host's own path, finds that move no change where the bytes are
            // still those ([`World::held_since`]).
            for (path, stamp, links, digest) in self.store.read_before() {
                self.world.see_first(&path, &stamp, links, Some(&digest));
            }
            self.take_named();
            if let Some(why) = self.holds_what_another_left(&unit, &outputs)
                && !matches!(ran.complete, Complete::No(_))
            {
                ran.complete = Complete::No(why);
            }
            // What changed after the line came is no part of what the unit made, though the store took it. A time of a change
            // that alone moved since the look before the line holds by the store's own name, or by one read of the bytes that
            // the store kept ([`Engine::holds_kept`]).
            let changed = |(name, output): (&String, &Output)| match output {
                Output::Path(path) => {
                    let at = self.world.places().at(path)?;
                    let holds = |at: &Path, was: &world::Stamp, now: &world::Stamp| {
                        self.holds_kept(&outputs, at, (was, now), false)
                    };
                    Some((name.clone(), said.changed_holding(&at, &holds)?))
                }
                Output::Text(_) => None,
            };
            // Whether these times are later than each write of the unit that counts.
            let mut is_over = true;
            if let Some((name, doubt)) = ran.outputs.iter().find_map(changed) {
                is_over = false;
                if let Some((device, why)) = &doubt.clock {
                    self.clocks.entry(*device).or_insert_with(|| why.clone());
                }
                if !matches!(ran.complete, Complete::No(_)) {
                    let why = format!("its output {name} {}", doubt.why);
                    ran.complete = Complete::No(Missing::new(doubt.kind.gap(name), why));
                }
            }
            // The store read each file that it kept: where the file has not changed since before the line, that read is one of
            // its stamp now, and the next run does not read it again.
            for (name, output) in &ran.outputs {
                if let (Output::Path(path), Some(Kept::Path(_, content))) = (output, outputs.get(name))
                    && matches!(world::kind_of(content).0, Kind::File | Kind::Program)
                    && let Some(at) = self.world.places().at(path)
                    && let Ok(there) = fs::symlink_metadata(&at)
                    && there.is_file()
                    && said.is_kept(&at, &there, &|at: &Path, was: &world::Stamp, now: &world::Stamp| {
                        self.holds_kept(&outputs, at, (was, now), true)
                    })
                {
                    self.world.kept(&at, &there, content);
                }
            }
            // An output that is a link counts as there only while what it leads to is as it was then: a directory whole.
            for led_to in self.led_to(&outputs) {
                // Nobody compared these times with those of what it leads to.
                is_over = false;
                match led_to {
                    Ok(path) => {
                        let file = Question::File(path.clone());
                        let answer = self.world.answer(&file);
                        let (question, answer) = match answer {
                            Some(Answer::Found(kind)) if kind == "directory" => {
                                let tree = Question::Tree(path);
                                (tree.clone(), self.world.answer(&tree))
                            }
                            answer => (file, answer),
                        };
                        used.extend(answer.map(|answer| Asked::Got(question, answer)));
                    }
                    Err(why) if !matches!(ran.complete, Complete::No(_)) => ran.complete = Complete::No(why),
                    Err(_) => {}
                }
            }
            for place in search.found() {
                used.extend(self.knows(place));
            }
            for question in ran.sets.iter().filter(|question| World::answers(question)) {
                let Question::File(path) = question else {
                    return Err(Error::new(format!("{unit} sets {}, which is no file", text(question))));
                };
                // The look first: what changes after it has a later time than the line.
                let answer = self.world.answer(question);
                let at = self.world.places().at(&Below { place: String::new(), path: path.clone() });
                let doubt = match (&answer, at) {
                    (None, _) | (_, None) => Some("nobody knows what it holds".to_owned()),
                    (Some(Answer::Absent), Some(at)) if at.try_exists().is_ok_and(|is_there| !is_there) => None,
                    (Some(_), Some(at)) => {
                        let holds = |_: &Path, was: &world::Stamp, now: &world::Stamp| self.world.is_ours(was, now);
                        said.changed_holding(&at, &holds).map(|doubt| doubt.why)
                    }
                };
                used.extend(answer.map(|answer| Asked::Got(question.clone(), answer)));
                is_over &= doubt.is_none();
                if let Some(why) = doubt.filter(|_| !matches!(ran.complete, Complete::No(_))) {
                    let why = format!("{path}, which it read and wrote, {why}");
                    ran.complete = Complete::No(Missing::new(Gap::WroteWhatItRead { path: path.clone() }, why));
                }
            }
            if let Some(shared) = self.other_maker(&unit, &outputs, &self.ats_of(&outputs)) {
                ran.ended = Ended::Failed;
                ran.word = Some(shared.why);
            }
            ran.said_at = is_over.then_some(said);
        }
        if ran.ended == Ended::Done {
            self.out.remove(&unit);
            let ats = self.ats_of(&outputs);
            self.settle_with(&unit, outputs.clone(), &ats);
        } else {
            ran.said_at = None;
        }
        let only_made: BTreeSet<&Below> = ran.only_made.iter().collect();
        self.note_touched(&unit, &ran.touched, &only_made);
        self.note_wrote_over(&unit, &ran.touched, &only_made);
        if let Some(wrote) = &mut self.wrote_first
            && let Some(first) = ran.touched.iter().find_map(|path| self.world.places().at(path))
        {
            wrote.entry(unit.clone()).or_insert(first);
        }
        let own = ran.own.take().map_or_else(Own::default, |own| *own);
        let raced = if matches!(ran.ended, Ended::NotRun | Ended::Again) {
            self.races.did_not_run(&unit);
            self.did_not_start([unit.as_str()]);
            Vec::new()
        } else {
            let ats = self.ats_of(&outputs);
            let real = ats.iter().flatten().flat_map(At::without_links).map(Path::to_owned);
            let root = self.world.root();
            // The host names real paths, so the root has to be one too.
            let has_own = !(own.changed.is_empty() && own.seen.is_empty() && own.listed.is_empty());
            let root = has_own.then(|| root.canonicalize().ok()).flatten().unwrap_or(root.to_owned());
            self.races.ends(&unit, &own, real, |path| root.join(path))
        };
        self.held
            .entry(unit.clone())
            .and_modify(|held| (held.meanwhile, held.own, held.recorded) = (None, own, recorded));
        let (ended, word) = (ran.ended, ran.word.clone());
        self.ran.insert(unit.clone(), (ran, outputs, used));
        raced.into_iter().for_each(|one| self.strike(one));
        Ok(Heard::Ended { unit, ended, word })
    }

    /// Takes back that the record of this unit has all that it rests on, since another one changed what it looked at. Its run may
    /// be over for long, and its record written: then one that says so takes its place.
    fn strike(&mut self, raced: Raced) {
        let Raced { unit, other, path } = raced;
        let root = self.world.root();
        let path = root
            .canonicalize()
            .ok()
            .and_then(|root| path.strip_prefix(root).ok())
            .unwrap_or(&path)
            .display()
            .to_string();
        let why =
            format!("{other} changed {path} while it ran, where it looked once more after it had changed that itself");
        let all = self.raced.entry(unit.clone()).or_default();
        all.insert(other.clone());
        let others: Vec<String> = all.iter().filter(|one| **one != other).cloned().collect();
        // What it misses for another reason stays. The other unit has the gap then, and one of the two is enough.
        let note = |complete: &mut Complete| match complete {
            Complete::No(missing) => match &mut *missing.gap {
                Gap::Raced { unit: first, others, .. } if *first != other && !others.contains(&other) => {
                    others.push(other.clone());
                    true
                }
                _ => false,
            },
            _ => {
                let gap = Gap::Raced { path: path.clone(), unit: other.clone(), others: others.clone() };
                *complete = Complete::No(Missing::new(gap, why.clone()));
                true
            }
        };
        self.take_back_record(&unit, note);
        self.struck.insert(unit);
    }

    /// Changes what the record of the last run of this unit in this run says that it misses, by `note`, which says whether it
    /// changed that. The run may be over for long, and its record written: then one that says so takes its place.
    fn take_back_record(&mut self, unit: &str, mut note: impl FnMut(&mut Complete) -> bool) {
        if let Some((ran, ..)) = self.ran.get_mut(unit) {
            note(&mut ran.complete);
        } else if let Some(record) = self.pending.iter_mut().rfind(|record| record.unit == unit) {
            note(&mut record.complete);
        } else if let Some(record) = self.of_own_run(unit).cloned() {
            let mut complete = record.complete.clone();
            if note(&mut complete) {
                let (id, of) = (String::new(), Some(record.first().to_owned()));
                self.keep_later(Record { id, of, complete, ..Record::clone(&record) });
            }
        }
    }

    /// Takes back the record of the last run of this unit in this run, since the writer wrote over its output at `path` while
    /// it ran ([`Gap::WrittenOver`]). The engine read that output when it heard the end, and the writer can have written
    /// before that and after the unit itself, so what the record holds can be what the writer wrote; the record and what lies
    /// there then agree, and no later look can tell. What it misses for another reason gives way: the record is not used in
    /// this run either ([`Engine::ran_already`]), so the unit runs again where it may ([`crate::drive`]).
    pub(crate) fn written_over(&mut self, unit: &str, writer: &str, path: &str) {
        let why =
            format!("{writer} wrote {path} while it ran, and what its record holds there can be what {writer} wrote");
        let note = |complete: &mut Complete| {
            if matches!(complete, Complete::No(missing) if matches!(*missing.gap, Gap::WrittenOver { .. })) {
                return false;
            }
            let gap = Gap::WrittenOver { path: path.to_owned(), unit: writer.to_owned() };
            *complete = Complete::No(Missing::new(gap, why.clone()));
            true
        };
        self.take_back_record(unit, note);
        self.struck.insert(unit.to_owned());
    }

    /// Where the writer said that it wrote at an output of `owner`, or above or below one, in this run ([`Ran::touched`]): that
    /// path, below the root of the project where it is in that. Only an output of a unit that is settled counts, and none below a
    /// directory that the writer only made.
    pub(crate) fn wrote_over_by(&self, owner: &str, writer: &str) -> Option<String> {
        let touched = self.touched_by.get(writer)?;
        let made = self.only_made_by.get(writer);
        let is_over = |at: &&PathBuf| {
            let is_made = made.is_some_and(|made| made.contains(*at));
            let owners = if is_made { self.made.at_or_above(at) } else { self.made.around(at) };
            owners.contains(&owner)
        };
        let at = touched.iter().find(is_over)?;
        Some(self.shown(at))
    }

    /// Reads with whom a unit that is to run raced when it ran last, so that nothing runs beside it now.
    pub(crate) fn note_raced(&mut self, unit: &str) {
        let last = self.pending.iter().rfind(|record| record.unit == unit).map(|record| &record.complete);
        let last = last.or_else(|| self.store.records(unit).first().map(|record| &record.complete));
        if let Some(Complete::No(missing)) = last
            && let Gap::Raced { unit: other, others, .. } = &*missing.gap
        {
            let all = others.iter().chain([other]).cloned();
            self.raced.entry(unit.to_owned()).or_default().extend(all);
        }
    }

    /// Whether a unit raced that [`Engine::note_raced`] was asked about, or raced in this run.
    pub(crate) fn has_raced(&self, unit: &str) -> bool {
        self.raced.contains_key(unit)
    }

    /// Notes what the next run does with the units whose records this run took back ([`Engine::strike`]), with those that ran
    /// while somebody changed what they had read ([`Engine::changed_meanwhile`]), and with those that ended well and get no further
    /// start, of which nothing is said so far. Nothing else has them decided once more.
    pub(crate) fn note_struck(&mut self) -> Result<()> {
        let mut noted = self.struck.clone();
        noted.extend(self.changed_meanwhile());
        let is_good = |unit: &str| {
            !self.stays_failed(unit) && self.of_own_run(unit).is_some_and(|record| record.ended == Ended::Done)
        };
        let is_told = |unit: &str| self.told_old.contains(unit) || self.later.contains_key(unit);
        let of_last = self.starts.keys().filter(|unit| self.had_all_starts(unit) && !is_told(unit) && is_good(unit));
        noted.extend(of_last.cloned());
        if noted.is_empty() {
            return Ok(());
        }
        let of_run = self.listed.values().flat_map(|(_, units)| units.iter());
        let units: Vec<Unit> = of_run.filter(|unit| noted.contains(&unit.unit)).cloned().collect();
        self.flush()?;
        self.turn += 1;
        let at = self.begin_looks()?;
        let withdrawn = self.store.withdrawn()?;
        self.today.begin(at, self.ended(), &self.world, &self.store.facts);
        let units: Vec<&Unit> = units.iter().collect();
        let mut candidates = self.candidates(&units, &withdrawn)?;
        self.add_older(&units, &mut candidates, &withdrawn, &[], None)?;
        let both = candidates.iter().map(|one| (one.in_the_next_run(false), one.in_the_next_run(true)));
        let later = both.filter_map(|(alone, next)| Some((alone?, next?, None))).collect();
        self.note_later(later)
    }

    /// Withdraws each record that still holds of these units, whose run in this run failed though nothing had changed: the same
    /// answers gave a result once and none now, and nothing says which of the two is right. So the next run starts the unit, and
    /// a result of that one is kept as any other. Where something changed since the unit was decided, its run can have failed for
    /// that, and the records stay.
    pub(crate) fn take_back(&mut self, failed: &BTreeSet<&str>) -> Result<()> {
        if failed.is_empty() {
            return Ok(());
        }
        let of_run = self.listed.values().flat_map(|(_, units)| units.iter());
        let units: Vec<Unit> = of_run.filter(|unit| failed.contains(unit.unit.as_str())).cloned().collect();
        self.flush()?;
        self.turn += 1;
        let at = self.begin_looks()?;
        let withdrawn = self.store.withdrawn()?;
        self.today.begin(at, self.ended(), &self.world, &self.store.facts);
        let mut candidates = self.candidates(&units.iter().collect::<Vec<_>>(), &withdrawn)?;
        let looks = self.look(&candidates)?;
        for candidate in &mut candidates {
            // They are compared as before the run, which knew nothing of its own record.
            let own = candidate.own.take();
            candidate.records.retain(|(record, _)| !own.as_ref().is_some_and(|own| Rc::ptr_eq(own, record)));
            let mut is_withdrawn = false;
            loop {
                // What a result left there meanwhile says nothing about which of the two is right, so it spares no record.
                let found = self.find_record(candidate, &looks, &self.writes());
                let Ok(place) = found else { break };
                let why = "it ran again with nothing changed, and failed";
                let (record, excluded) = &mut candidate.records[place];
                *excluded = Some(Excluded::new(NotUsed::Withdrawn, why));
                let record = record.clone();
                self.withdraw(&record, why)?;
                is_withdrawn = true;
            }
            if is_withdrawn {
                let unit = candidate.unit;
                crate::aside::tell(&format!(
                    "{unit}: it failed with nothing changed since a run that gave a result. That result is not used again"
                ));
            }
        }
        Ok(())
    }

    fn told(&mut self, asked: Asked) -> Result<Told> {
        let facts = &mut self.store.facts;
        Ok(match asked {
            Asked::Fact(place) => {
                *self.facts.get(place).ok_or_else(|| Error::new(format!("no fact has the number {place}")))?
            }
            Asked::Got(question, answer) => {
                let answer = self.world.hide(&question, answer)?;
                Told::Note(facts.note(question, answer))
            }
            // A text for a reader would show the value.
            Asked::Said(question @ Question::Variable(_), answer, _) => {
                let answer = self.world.hide(&question, answer)?;
                Told::Note(facts.note(question, answer))
            }
            Asked::Said(question, answer, text) => {
                let question = facts.questions.number(question);
                facts.say(question, answer.clone(), text);
                Told::Note(facts.notes.number(Note { question, answer, for_all: None }))
            }
            Asked::AsOf { question, as_of, wrote_there } => {
                Told::Alone(facts.questions.number(question), Some((as_of, wrote_there)))
            }
            Asked::Alone(question) => Told::Alone(facts.questions.number(question), None),
        })
    }

    /// Why the result of a unit that just ran is not one to keep, where a directory among its outputs has a file or a link that a
    /// result of another unit left, or an output is such a link, through which the unit wrote: the run did not make it, no whole
    /// result of the unit has it, and one of the other unit had it there. A run from nothing would not make it, and once such an
    /// output is put back nothing shows whose the file was. It counts as not made if its time does not say that it is.
    fn holds_what_another_left(&self, unit: &str, outputs: &BTreeMap<String, Kept>) -> Option<Missing> {
        let began = clock::time_of(self.held.get(unit)?.seen_by);
        // A place is a directory, by its number, and a name in it.
        let place = |at: &Path| Some((left::number(at.parent()?)?, at.file_name()?.to_owned()));
        let mut left = HashMap::new();
        self.each_that_can_be_left(outputs, |name, at, content| {
            if fs::symlink_metadata(&at).is_ok_and(|there| clock::changed(&there) <= began)
                && let Some(place) = place(&at)
            {
                left.insert(place, (name.to_owned(), at, content));
            }
        });
        if left.is_empty() {
            return None;
        }
        for record in self.store.records(unit).iter().filter(|record| record.complete == Complete::Yes) {
            self.each_that_can_be_left(&record.outputs, |_, at, content| {
                place(&at)
                    .filter(|place| left.get(place).is_some_and(|(.., is)| *is == content))
                    .map(|at| left.remove(&at));
            });
        }
        let contents: HashSet<&str> = left.values().map(|(.., content)| content.as_str()).collect();
        let names: HashSet<OsString> = left.keys().map(|(_, name)| name.clone()).collect();
        // Of what a result had that a collection took out only the places are known.
        let can_be = |path: &Below, content: &str, is_any: bool| match is_any {
            true => Path::new(&path.path).file_name().is_some_and(|name| names.contains(name)),
            false => contents.contains(content),
        };
        for other in self.store.units().filter(|other| *other != unit && !contents.is_empty()) {
            let (waiting, is_forgotten) = (self.store.waiting_apart(other), self.store.has_forgotten(other));
            for kept in self.outputs_of(other).chain(&waiting).flat_map(BTreeMap::values) {
                if let Kept::Path(path, content) = kept
                    && let is_any = (is_forgotten || world::is_any(content))
                    && can_be(path, content, is_any)
                    && let Some(at) = self.world.places().at(path).and_then(|at| place(&at))
                    && let Some((name, at, _)) = left.get(&at).filter(|(.., is)| is_any || is == content)
                {
                    let is_whole = matches!(outputs.get(name), Some(Kept::Path(path, _)) if self.world.places().at(path).is_some_and(|own| own == *at));
                    let at = self.shown(at);
                    let why = match is_whole {
                        true => format!(
                            "its output {name} is the link {at}, which it did not make and a result of {other} left"
                        ),
                        false => {
                            format!("its output {name} has {at}, which it did not write and a result of {other} left")
                        }
                    };
                    return Some(Missing::new(Gap::OutputUnsure { output: name.clone() }, why));
                }
            }
        }
        None
    }

    /// The output of this unit that has, or is, what a result of another unit left ([`Engine::holds_what_another_left`]), if the unit
    /// ran in this run and has one. It is not all its own.
    fn with_others(&self, unit: &str) -> Option<&str> {
        match &self.of_own_run(unit)?.complete {
            Complete::No(missing) => match &*missing.gap {
                Gap::OutputUnsure { output } => Some(output),
                _ => None,
            },
            _ => None,
        }
    }

    /// Shows each file and each link in a directory that is one of these outputs, and each output that is a link, with the name of
    /// the output, where it is and its content.
    fn each_that_can_be_left(&self, outputs: &BTreeMap<String, Kept>, mut show: impl FnMut(&str, PathBuf, String)) {
        for (name, kept) in outputs {
            let Kept::Path(path, content) = kept else { continue };
            let kind = world::kind_of(content).0;
            if !matches!(kind, world::Kind::Tree | world::Kind::Link) {
                continue;
            }
            let Some(at) = self.world.places().at(path) else { continue };
            if kind == world::Kind::Link {
                show(name, at, content.clone());
                continue;
            }
            for (below, entry) in self.store.entries(content).ok().flatten().into_iter().flatten() {
                match entry {
                    foreseen::Entry::File(content) => show(name, at.join(below), content),
                    foreseen::Entry::Link(to) => show(name, at.join(below), world::link_content(&to)),
                    _ => {}
                }
            }
        }
    }

    /// That a unit knows where this place is.
    fn knows(&self, place: String) -> Option<Asked> {
        let question = Question::Place(place);
        let answer = self.world.answer(&question)?;
        Some(Asked::Got(question, answer))
    }

    /// Keeps an output, or says why that cannot be one. Where the plug-in says what its run left there, also why what the
    /// store read is not that, where it is not ([`Engine::not_left`]).
    fn keep(
        &self,
        output: &Output,
        left: Option<&crate::message::Left>,
        search: &mut Search,
    ) -> Result<std::result::Result<(Kept, Option<String>), String>> {
        let path = match output {
            Output::Text(text) => {
                search.whole(text.as_bytes());
                // A text lies at no place, so nothing that a run left at one is it.
                let not_left = left.map(|_| "is a text, and a run leaves none at a place".to_owned());
                return Ok(Ok((Kept::Text(text.clone()), not_left)));
            }
            Output::Path(path) => path,
        };
        let places = self.world.places();
        let Some(at) = places.at(path) else {
            return Ok(Err(format!("it says that it made {path}, and the plug-in does not say where that place is")));
        };
        if !places.is_below(path) {
            return Ok(Err(format!("it says that it made {:?}, which is no path below the project", path.path)));
        }
        // A link of the host's checkout is its copy of a content, kept as that content, as a copy or a hard link would be. A
        // stamp is of the file at the place itself: never of one that a link there leads to.
        let (put, stamp) = match left {
            _ if self.world.leads_into_checkout(&at) => (self.store.put_through(&at, search), None),
            Some(crate::message::Left::Stamp(_)) => self.store.put_stamped(&at, search),
            _ => (self.store.put(&at, search), None),
        };
        let content = match put {
            Ok(content) => content,
            // Where the output itself can't be read, only its unit fails. Any other error is the store's.
            Err(error) => {
                let unread = world::unread_at(&at).ok_or(error)?;
                let where_ = unread.path.display();
                return Ok(Err(format!(
                    "it says that it made {path}, which can not be read: {where_}: {}",
                    unread.error
                )));
            }
        };
        let not_there = || format!("it says that it made {path}, which is not there");
        let kept = match content {
            // A link that leads nowhere is not there for whoever reads the output, as for the client's own check.
            Some(content) if world::link_target(&content).is_some() => match fs::metadata(&at) {
                Ok(_) => Ok(Kept::Path(places.relative(path), content)),
                Err(error)
                    if matches!(error.kind(), std::io::ErrorKind::NotFound | std::io::ErrorKind::NotADirectory)
                        || error.raw_os_error() == Some(libc::ELOOP) =>
                {
                    Err(not_there())
                }
                Err(error) => {
                    Err(format!("it says that it made {path}, a link that leads to what can't be read: {error}"))
                }
            },
            Some(content) => Ok(Kept::Path(places.relative(path), content)),
            None => Err(not_there()),
        };
        Ok(kept.map(|kept| {
            let not_left = match (&kept, left) {
                (Kept::Path(_, content), Some(left)) => Self::not_left(left, content, stamp),
                _ => None,
            };
            (kept, not_left)
        }))
    }

    /// Why what the store read at the place of an output is not what its run left there, as the plug-in says that, where it is
    /// not: the content that the store read, and the stamp of the file that it read there where it found one. Of a file, the
    /// digest of its bytes stands for it also where its owner may run it.
    fn not_left(left: &crate::message::Left, content: &str, stamp: Option<world::Stamp>) -> Option<String> {
        let what = match left {
            crate::message::Left::Digest(digest) => {
                let (kind, bare) = world::kind_of(content);
                if digest == content || matches!(kind, Kind::File | Kind::Program) && digest == bare {
                    return None;
                }
                format!("that had the content {digest}, and the store read {content}")
            }
            crate::message::Left::Stamp(stamped) => match stamp {
                Some(stamp) if stamp == world::Stamp::given(stamped) => return None,
                Some(_) => "the file there has another stamp than the one that it had then".to_owned(),
                None => {
                    "it says a stamp, and the store read no file there that kept one stamp while it read it".to_owned()
                }
            },
        };
        Some(format!("is not what its run left there: {what}"))
    }

    /// The path that each output that is a symbolic link leads to, as the link names it from its own directory. Such an
    /// output counts as there only while that has the answer that it had when the unit ended, as what it leads to is what
    /// a reader of the output gets. Not where it leads into an output of the same unit, which comes back with the record,
    /// and not for a link in a directory that is an output: that is its text, as a run from nothing makes it, and whoever
    /// reads through it asks about its path. Why not, where the path is no text.
    fn led_to(&self, outputs: &BTreeMap<String, Kept>) -> Vec<std::result::Result<String, Missing>> {
        let is_link = |kept: &Kept| matches!(kept, Kept::Path(_, content) if world::link_target(content).is_some());
        if !outputs.values().any(is_link) {
            return Vec::new();
        }
        let places = self.world.places();
        let mut ways = Ways::new(&self.world);
        let at = |kept: &Kept| match kept {
            Kept::Path(path, _) => places.at(path),
            Kept::Text(_) => None,
        };
        let own: Vec<At> = outputs.values().filter_map(at).map(|path| ways.of_output(path)).collect();
        let mut found = Vec::new();
        for (name, kept) in outputs {
            let (Some(link), Kept::Path(_, content)) = (at(kept), kept) else { continue };
            let Some(to) = world::link_target(content) else { continue };
            let to = Path::new(OsStr::from_bytes(&to));
            let leads_to: PathBuf = link.parent().map_or_else(|| to.to_owned(), |dir| dir.join(to));
            let Some(path) = leads_to.strip_prefix(self.world.root()).unwrap_or(&leads_to).to_str() else {
                let why = format!("its output {name} is a link to {}, which is no text", leads_to.display());
                found.push(Err(Missing::new(Gap::OutputUnsure { output: name.clone() }, why)));
                continue;
            };
            let is_own =
                ways.of(&Question::File(path.to_owned())).is_some_and(|at| own.iter().any(|one| at.is_in(one)));
            if !is_own {
                found.push(Ok(path.to_owned()));
            }
        }
        found
    }

    /// Makes the records of all units that ran and have none yet, for a host. Gives the units whose result was given out
    /// before something was withdrawn.
    pub fn finish_all(&mut self) -> Result<Vec<String>> {
        let units = self.ran.keys().cloned().collect();
        self.finish(units, false)?;
        self.shared.clear();
        self.flush()?;
        let number = self.store.withdrawn()?.number;
        let old: Vec<String> =
            self.out.iter().filter(|(_, one)| **one != number).map(|(unit, _)| unit.clone()).collect();
        self.out.retain(|_, one| *one == number);
        Ok(old)
    }

    /// Makes the records of these units, which all ended. What changed since they were decided makes a record
    /// incomplete, because nobody knows which of the two the run saw.
    /// `is_cut` says that the plug-in was ended before it had said all.
    fn finish(&mut self, units: Vec<String>, is_cut: bool) -> Result<()> {
        let mut lists = SharedLists::new();
        let mut ran = Vec::with_capacity(units.len());
        for unit in units {
            let one = self.ran.remove(&unit).ok_or_else(|| Error::new(format!("nobody said how {unit} ended")))?;
            if matches!(one.0.ended, Ended::NotRun | Ended::Again) {
                self.takes.remove(&unit);
            } else {
                ran.push(one);
            }
        }
        // All of these ended, so one look at each path serves all their records, and what is decided next.
        if !ran.is_empty() && self.world.shares_looks() {
            let times: Option<Vec<SystemTime>> = ran.iter().map(|(ran, ..)| self.wrote_before(ran)).collect();
            self.begin_looks_after(times.and_then(|times| times.into_iter().max()))?;
        }
        // The record of one that takes over a result rests on what that result's run asked, not on what is known now.
        let asked: Vec<String> =
            ran.iter().map(|(ran, ..)| ran.unit.clone()).filter(|unit| !self.takes.contains_key(unit)).collect();
        self.ask_again(asked.iter().map(String::as_str))?;
        let mut seen = HashMap::new();
        for (mut ran, outputs, used) in ran {
            if let Some(record) = self.took_over_record(&mut ran, &outputs) {
                self.keep_later(record);
                continue;
            }
            let changed = self.changed(&ran.unit, &mut seen);
            let mut short = is_cut.then(|| (ran.clone(), outputs.clone()));
            let record = match (self.record(ran, outputs, used, &mut lists, Some(&changed)), short.take()) {
                (Err(_), Some((mut ran, outputs))) => {
                    ran.asked.clear();
                    ran.parts.clear();
                    ran.shared.clear();
                    let why = "the plug-in was ended before it had said all of it";
                    ran.complete = Complete::No(Missing::new(Gap::CutOff, why));
                    self.record(ran, outputs, Vec::new(), &mut lists, Some(&changed))?
                }
                (record, _) => record?,
            };
            self.keep_later(record);
        }
        if self.write_by().is_some_and(|by| by <= Instant::now()) { self.flush().map(drop) } else { Ok(()) }
    }

    /// The record of a unit that took over a result of another store ([`Engine::take_over`]), where it did. Where something
    /// is not as the plug-in was told, its run is not complete, and says why.
    fn took_over_record(&mut self, ran: &mut Ran, outputs: &BTreeMap<String, Kept>) -> Option<Record> {
        let of = self.takes.remove(&ran.unit)?;
        match self.took_over(ran, outputs, &of) {
            Ok(record) => {
                self.taken.insert(ran.unit.clone(), of.id.clone());
                Some(record)
            }
            Err(missing) => {
                if !matches!(ran.complete, Complete::No(_)) {
                    ran.complete = Complete::No(missing);
                }
                None
            }
        }
    }

    /// The record of a unit that took over this result ([`Do::take_over`]): that result's record with the answers that the
    /// plug-in changed and those that it added, and with the outputs of the `ran` line. Why not, where the unit did not end
    /// well, where an output of the result is not there as it was, or where an answer before is not the one that it has.
    fn took_over(
        &mut self,
        ran: &Ran,
        outputs: &BTreeMap<String, Kept>,
        of: &Record,
    ) -> std::result::Result<Record, Missing> {
        let unit = &ran.unit;
        if let Complete::No(missing) = &ran.complete {
            return Err(missing.clone());
        }
        if ran.ended != Ended::Done {
            return Err(Missing::from(format!("it did not end well, and was to take over the result {}", of.id)));
        }
        for (name, kept) in &of.outputs {
            if outputs.get(name) != Some(kept) {
                let why = format!("its output {name} is not as in the result {} that it took over", of.id);
                return Err(Missing::new(Gap::OutputChanged { output: name.clone() }, why));
            }
        }
        let questions = self.take_over.get(unit).cloned().unwrap_or_default();
        if let Some((question, ..)) = ran.replaced.iter().find(|(one, ..)| !questions.contains(one)) {
            let why = format!("the plug-in changed the answer to {}, which it was not to change", text(question));
            return Err(Missing::new(Gap::NotForeseen { question: question.clone() }, why));
        }
        let (first, rest) = of.notes.split_first().ok_or_else(|| Missing::from(format!("{} has no notes", of.id)))?;
        let mut first = first.to_vec();
        for question in &questions {
            let mut said = ran.replaced.iter().filter(|(one, ..)| one == question);
            let no_answer = |why: &str| {
                Missing::new(Gap::NoAnswer { question: question.clone() }, format!("{} {why}", text(question)))
            };
            let (Some((_, before, after)), None) = (said.next(), said.next()) else {
                return Err(no_answer("was not said once with its answer before and after"));
            };
            // The list can have the question more than once, as asked before the run and said by it.
            let facts = &self.store.facts;
            let places: Vec<usize> =
                (0..first.len()).filter(|place| facts.question(first[*place]) == question).collect();
            if places.is_empty() {
                return Err(no_answer("is not in the result"));
            }
            if places.iter().any(|place| !holds(&facts.notes.get(first[*place]).answer, before)) {
                let why =
                    format!("{} was another one before the result was taken over than in that result", text(question));
                return Err(Missing::new(Gap::Changed { question: question.clone(), same: Vec::new() }, why));
            }
            let note = self.store.facts.note(question.clone(), after.clone());
            places.into_iter().for_each(|place| first[place] = note);
        }
        for (question, answer) in &ran.added {
            if !matches!(question, Question::Own(..)) {
                let why = format!("the plug-in added {}, which is none of its own", text(question));
                return Err(Missing::new(Gap::NotForeseen { question: question.clone() }, why));
            }
            let facts = &self.store.facts;
            match first
                .iter()
                .find(|note| facts.question(**note) == question)
                .map(|note| &facts.notes.get(*note).answer)
            {
                Some(there) if there == answer => {}
                Some(_) => {
                    let why = format!("the plug-in added {} with another answer than the result has", text(question));
                    return Err(Missing::new(Gap::Changed { question: question.clone(), same: Vec::new() }, why));
                }
                None => first.push(self.store.facts.note(question.clone(), answer.clone())),
            }
        }
        let under = self.held.get(unit).map_or(0, |held| held.number);
        self.held.entry(unit.clone()).and_modify(|held| (held.ended, held.moved, held.meanwhile) = (true, false, None));
        Ok(Record {
            id: String::new(),
            of: None,
            unit: unit.clone(),
            maker: self.maker.clone(),
            at_ms: 0,
            standpoint: None,
            under,
            took_ms: of.took_ms,
            ended: Ended::Done,
            complete: Complete::Yes,
            observed_by: of.observed_by,
            outputs: outputs.clone(),
            notes: std::iter::once(first.into()).chain(rest.iter().cloned()).collect(),
            sees: None,
            carried: of.carried.clone(),
        })
    }

    /// A time that all that this unit made is older than, where that is known ([`Words::after`]). It left [`Engine::hear_end`]
    /// with its times only where none of what it made was in doubt.
    fn wrote_before(&self, ran: &Ran) -> Option<SystemTime> {
        ran.said_at.as_ref()?.after(&self.clock().paths(&ran.wrote()))
    }

    /// The known questions of the plug-in for this unit, and its standpoint, each with what was found before it ran.
    fn known_of_plugin(&self, unit: &str) -> Vec<(Key, Answer)> {
        let Some(held) = self.held.get(unit).filter(|_| self.plugin.is_some()) else { return Vec::new() };
        let notes =
            held.before.iter().map(|note| (held.asker, note)).chain(held.standpoint.iter().map(|one| (None, one)));
        let notes = notes.chain(held.sight.loose.iter().map(|note| (None, note)));
        let notes = notes.map(|(asker, note)| (asker, self.store.facts.notes.get(*note)));
        let is_own = |note: &Note| {
            matches!(self.store.facts.questions.get(note.question), Question::Own(..) | Question::Asks(_))
        };
        let notes = notes.filter(|(_, note)| is_own(note));
        notes.map(|(asker, note)| ((asker, note.question), note.answer.clone())).collect()
    }

    /// Asks the plug-in again what was known of these units before they ran. A host has no plug-in to ask, and has to see to
    /// this itself.
    fn ask_again<'u>(&mut self, units: impl Iterator<Item = &'u str>) -> Result<()> {
        let mut of_asker: BTreeMap<Option<AskerNo>, Vec<QuestionNo>> = BTreeMap::new();
        let units: Vec<&str> = units.collect();
        for (asker, question) in units.iter().flat_map(|unit| self.known_of_plugin(unit)).map(|(key, _)| key) {
            of_asker.entry(asker).or_default().push(question);
        }
        if of_asker.is_empty() {
            return Ok(());
        }
        self.today.begin(self.began()?, self.ended(), &self.world, &self.store.facts);
        self.find_lists(&units);
        self.find_all(&of_asker)
    }

    /// The questions among those of [`Engine::ask_again`] of which nobody can say that they are the same since this unit was
    /// decided, each with what is known. What a unit of this build wrote since then at a path on which a known question rests
    /// counts as a change, because this one may have read it half made. It does not for a standpoint, which rests on what the
    /// unit needs.
    /// `seen` has what was found for units that were decided at the same turn.
    fn changed(&mut self, unit: &str, seen: &mut HashMap<(u64, bool), Map<Key, Since>>) -> Map<Key, Since> {
        let known = self.known_of_plugin(unit);
        let mut changed = Map::default();
        let Some((at, turn, standpoint)) = self.held.get(unit).map(|held| (held.at, held.turn, held.standpoint)) else {
            return changed;
        };
        let standpoint = standpoint.map(|note| self.store.facts.notes.get(note).question);
        for (key, then) in known {
            let is_other = *self.answer(key.0, key.1) != then;
            let is_standpoint = Some(key.1) == standpoint && key.0.is_none();
            let made = if is_standpoint { Made::All } else { Made::Named };
            let (today, from) = self.sources();
            let seen = seen.entry((turn, is_standpoint)).or_default();
            match today.since(&from, key, at, made, seen) {
                Since::Same if !is_other => {}
                Since::CannotTell if !is_other => drop(changed.insert(key, Since::CannotTell)),
                _ => drop(changed.insert(key, Since::Changed)),
            }
        }
        changed
    }

    fn keep_later(&mut self, record: Record) {
        if self.pending.is_empty() {
            self.pending_since = Instant::now();
            self.pending_at = None;
        }
        if let Some(held) = self.held.get(&record.unit).filter(|_| record.of.is_none()) {
            self.pending_at = Some(self.pending_at.map_or(held.at, |at| at.min(held.at)));
        }
        self.pending.push(record);
    }

    /// When [`Engine::flush`] has to be called, so that no result waits for long. `None` where nothing waits, or where the
    /// plug-in has to be asked first and cannot be now.
    pub fn write_by(&self) -> Option<Instant> {
        let asks = self.pending.iter().any(|record| record.standpoint.is_some());
        let by = if self.pending.len() >= PENDING {
            self.pending_since
        } else {
            self.pending_since + if asks { WAITS_TO_ASK } else { WAITS }.max(self.vouched_in * WAITS_TO_VOUCH)
        };
        (!self.pending.is_empty() && (!asks || self.can_ask())).then_some(by)
    }

    /// Makes the record of a unit that ran. `changed` has the known questions of the plug-in that are not surely the same
    /// since it was decided, or is `None` where the plug-in cannot be asked.
    fn record(
        &mut self,
        ran: Ran,
        outputs: BTreeMap<String, Kept>,
        used: Vec<Asked>,
        lists: &mut SharedLists,
        changed: Option<&Map<Key, Since>>,
    ) -> Result<Record> {
        let (unit, sets) = (ran.unit, ran.sets);
        let held = self.held.get(&unit).ok_or_else(|| Error::new(format!("nobody asked whether {unit} holds")))?;
        let (under, asker) = (held.number, held.asker);
        // Of what the run itself changed, only the answer of after it counts, which the plug-in gives.
        let is_set = |note: &NoteNo| {
            let question = self.store.facts.question(*note);
            let says = |one: &Asked| matches!(one, Asked::Got(of, _) | Asked::Said(of, ..) if of == question);
            sets.contains(question) && ran.asked.iter().chain(&used).any(says)
        };
        let before: Vec<NoteNo> = held.before.iter().copied().filter(|note| !is_set(note)).collect();
        let (decided, seen_by) = (held.at, held.seen_by);
        let asks_all = held.asks.complete == Complete::Yes;
        let in_part = |part: &Part| {
            let is_seen = part.is_seen();
            part.files.iter().map(|file| (file.clone(), is_seen)).collect::<Vec<InPart>>()
        };
        let mut parts: Vec<InPart> = ran.parts.iter().flat_map(in_part).collect();
        parts.sort_unstable();
        let (keys, view) = (ran.used, held.sight.view);
        if keys.is_some() && view.is_none() {
            return Err(Error::new(format!("{unit} says what it used of what it sees, and it sees nothing in part")));
        }
        let asked = ran.asked.into_iter().chain(ran.parts.into_iter().flat_map(|part| part.asked));
        let asked = asked.map(|one| self.told(one)).collect::<Result<Vec<Told>>>()?;
        let as_of = |one: &Told| match one {
            Told::Alone(question, Some((at, wrote))) => {
                let is_seen = seen_by < SystemTime::UNIX_EPOCH + Duration::from_nanos(*at);
                Some((*question, AsOf { at: decided.as_of(*at)?, is_seen, wrote: *wrote }))
            }
            _ => None,
        };
        let as_of: Map<QuestionNo, AsOf> = asked.iter().filter_map(as_of).collect();
        let (own, mut alone) = self.notes(&asked, &[])?;
        let used = used.into_iter().map(|one| self.told(one)).collect::<Result<Vec<Told>>>()?;
        let (of_recorder, of_engine) = used.split_at(self.held[&unit].recorded.min(used.len()));
        let (mut used, _) = self.notes(of_recorder, &parts)?;
        let recorded: Set<NoteNo> = used.iter().copied().collect();
        used.extend(self.notes(of_engine, &parts)?.0.into_iter().filter(|note| !recorded.contains(note)));
        let mut first: Vec<NoteNo> = before.iter().copied().chain(own).chain(used).collect();
        let mut knows = self.named_by(&first);
        let mut shared: Vec<Notes> = Vec::new();
        // A process that lives through several units read what it shares before all of them but the first were decided, so
        // the answer of today is not what it saw. Only the plug-in knows when it read.
        let mut unanswered = None;
        for name in ran.shared {
            let key = (name, parts.clone());
            if !lists.contains_key(&key) {
                let list = self.shared.get(&key.0).cloned();
                let list = list.ok_or_else(|| Error::new(format!("{unit} shares {}, which nobody gave", key.0)))?;
                let (list, alone) = self.notes(&list, &parts)?;
                let of_list = self.named_by(&list);
                lists.insert(key.clone(), (list.into(), alone, of_list));
            }
            let (list, of_list, places) = &lists[&key];
            // A place is no question of the process: the engine found it and answers it itself.
            let is_asked = |note: &&NoteNo| !matches!(self.store.facts.question(**note), Question::Place(_));
            unanswered = unanswered.or_else(|| of_list.iter().find(is_asked).copied());
            alone.extend(of_list);
            knows.extend(places.iter().cloned());
            shared.push(list.clone());
        }
        for place in knows {
            if let Some(Asked::Got(question, answer)) = self.knows(place) {
                let note = self.store.facts.note(question, answer);
                if !first.contains(&note) {
                    first.push(note);
                }
            }
        }
        let mut notes: Vec<Notes> = std::iter::once(first.into()).chain(shared).collect();
        // Its run did not ask what it carries, so its result does not rest on that. Where such an answer changed while it ran,
        // the next decision finds another one than that of before the run, and runs it again.
        let facts = &self.store.facts;
        let question_of = |note: &NoteNo| facts.notes.get(*note).question;
        let itself: Set<QuestionNo> = notes.iter().flat_map(|list| list.iter()).map(question_of).collect();
        let carried = self.held[&unit].carried.iter().copied();
        let carried: Vec<(usize, NoteNo)> = carried.filter(|(_, note)| !itself.contains(&question_of(note))).collect();
        let mut complete = match ran.complete {
            Complete::Unsaid if asks_all => Complete::Yes,
            said => said,
        };
        let (as_said, mut gaps) = (complete.clone(), 0);
        let mut miss = |missing: Missing| {
            gaps += 1;
            // The first gap says why, and where the run did not say whether anything is missing, it says more than that.
            if matches!(complete, Complete::Yes | Complete::Unsaid) {
                complete = Complete::No(missing);
            }
        };
        if let Some(note) = unanswered {
            let question = self.store.facts.notes.get(note).question;
            let why = format!("{} is shared without the answer that the process got", self.text(question));
            miss(Missing::new(Gap::NoAnswer { question: self.question(question) }, why));
        }
        let held = &self.held[&unit];
        let (mut moved, mut meanwhile) = (held.moved, None);
        // The files that hold again what they held before, though their times moved, once for each gap that they make.
        let (watched, mut again) = (ran.observed_by == Some(Observer::Engine), Vec::new());
        let of_another = |number| (!self.is_own_doing(&unit, number)).then(|| self.question(number));
        let is_said = |note: &NoteNo| {
            let own = &notes[0][before.len()..];
            !alone.contains(note) && (own.contains(note) || notes[1..].iter().any(|list| list.contains(note)))
        };
        // What the run said by digest that it got for each question: one answer, or none that is the only one. A unit can ask of
        // tens of thousands of files, so they are gone through once.
        let mut told: Map<QuestionNo, Option<&Answer>> = Map::default();
        let own = notes[0][before.len()..].iter().chain(notes[1..].iter().flat_map(|list| list.iter()));
        for note in own.filter(|one| !alone.contains(*one)) {
            let one = self.store.facts.notes.get(*note);
            let only = told.entry(one.question).or_insert(Some(&one.answer));
            if *only != Some(&one.answer) {
                *only = None;
            }
        }
        // Of the question of a note: nothing, the answer of the note alone, or another.
        let said = |note: &NoteNo| {
            let one = self.store.facts.notes.get(*note);
            told.get(&one.question).map(|only| *only == Some(&one.answer))
        };
        for note in alone.iter().chain(&before) {
            let (question, is_before) = (self.store.facts.notes.get(*note).question, before.contains(note));
            match self.doubt(held, *note, is_before, as_of.get(&question).filter(|_| !is_before), said(note)) {
                None => {}
                // The run says that it got this answer too, so what came and went made no difference to it.
                Some((Since::CannotTell, _)) if is_said(note) => {}
                // The recorder saw the run get this answer and no other one, and it is the same still. So only the time is new, as
                // where the run itself wrote anew what was there. What the run changed there itself must be as it left it: else
                // somebody put back what it read, and a run on that would change it again.
                Some(_)
                    if recorded.contains(note) && self.is_as_noted(*note) && self.is_left_by(&unit, held, *note) => {}
                Some((_, why)) => {
                    moved = true;
                    if matches!(*why.gap, Gap::Changed { .. }) {
                        meanwhile = meanwhile.or_else(|| of_another(question));
                        if is_before && self.holds_as_it_began(&unit, held, *note, &notes, watched) {
                            again.push(question);
                        }
                    }
                    miss(why);
                }
            }
        }
        let facts = &self.store.facts;
        for note in notes.iter().flat_map(|list| list.iter()) {
            let question = facts.question(*note);
            if facts.notes.get(*note).answer == Answer::Unknown
                && let Some(why) = self.world.why_not_read(question)
            {
                let why = format!("{} {why}", text(question));
                miss(Missing::new(Gap::NoAnswer { question: question.clone() }, why));
            }
        }
        for note in &before {
            let question = facts.notes.get(*note).question;
            let is_list = matches!(facts.questions.get(question), Question::Asks(_));
            if !is_list && !matches!(facts.questions.get(question), Question::Own(..)) {
                continue;
            }
            let Some(changed) = changed else {
                let why = format!("{} was not asked again after it ran", self.text(question));
                miss(Missing::new(Gap::NotAskedAgain { question: self.question(question) }, why));
                continue;
            };
            match changed.get(&(asker, question)) {
                Some(Since::Changed) => {
                    moved = true;
                    meanwhile = meanwhile.or_else(|| of_another(question));
                    miss(self.changed_while_it_ran(question));
                }
                // For a list of questions its own answers count.
                Some(Since::CannotTell) if !is_list && !is_said(note) => {
                    moved = true;
                    let why =
                        "nothing says what it rests on, and the plug-in does not give the answer that the run got";
                    let why = format!("nobody can tell if {} changed while it ran, because {why}", self.text(question));
                    miss(Missing::new(Gap::Unsure { question: self.question(question) }, why));
                }
                _ => {}
            }
        }
        if asks_all {
            let known: Set<QuestionNo> = held.before.iter().map(|note| facts.notes.get(*note).question).collect();
            let led_to: BTreeSet<String> = self.led_to(&outputs).into_iter().flatten().collect();
            for note in notes.iter().flat_map(|list| list.iter()) {
                let question = facts.question(*note);
                // A place is no input that the plug-in forgot, nor what an output that is a link leads to. The engine found
                // these itself.
                let is_found = match question {
                    Question::Place(_) => true,
                    Question::File(path) | Question::Tree(path) => led_to.contains(path),
                    _ => false,
                };
                if !is_found && !known.contains(&facts.notes.get(*note).question) {
                    let why = format!("it asked {}, which was not known before", text(question));
                    miss(Missing::new(Gap::NotForeseen { question: question.clone() }, why));
                }
            }
        }
        if view == Some(None) {
            miss(Missing::new(Gap::View, "nobody knows what it saw"));
        }
        if let Some(why) = self.doubt_of_loose(held, changed) {
            moved = true;
            miss(why);
        }
        // Where all that it misses is that files that it was given hold again what they held before, though their times moved, and
        // nobody says that somebody else changed them, its run before tells: where that ended so too, these are the unit's own
        // writes, and the record is complete. Else the next run starts it again, and that run tells ([`Gap::Changed`]).
        if !again.is_empty() && gaps == again.len() && as_said == Complete::Yes && ran.ended == Ended::Done {
            let mut files = again;
            files.sort_unstable();
            files.dedup();
            let same: Vec<Question> = files.iter().map(|one| self.question(*one)).collect();
            if self.ended_so_before(&unit, held, &files) {
                (complete, moved, meanwhile) = (as_said, held.moved, None);
                crate::aside::tell(&crate::say::same_again(&unit, &same.iter().map(name).collect::<Vec<_>>()));
            } else {
                let holds = if same.len() == 1 { "holds" } else { "each holds" };
                let names = same.iter().map(text).collect::<Vec<_>>().join(" and ");
                let why = format!("{names} changed while it ran, and {holds} again what it held before");
                complete = Complete::No(Missing::new(Gap::Changed { question: same[0].clone(), same }, why));
            }
        }
        // A run that did not say whether anything is missing is not complete, here as in the file: a store that stays open
        // between runs serves this record as it is ([`Store::again`]), and one that is read anew reads that from the file.
        if complete == Complete::Unsaid {
            complete = Complete::No(Missing::unsaid());
        }
        // Without its standpoint the asker is asked, which is always right.
        let is_steady =
            |note: &NoteNo| changed.is_some_and(|all| !all.contains_key(&(None, facts.notes.get(*note).question)));
        let standpoint = held.standpoint.filter(is_steady);
        let carried: Vec<&[(usize, NoteNo)]> = carried.chunk_by(|one, other| one.0 == other.0).collect();
        notes.extend(carried.iter().map(|list| list.iter().map(|(_, note)| *note).collect::<Notes>()));
        let carried = carried.iter().map(|list| list[0].0).collect();
        self.held.entry(unit.clone()).and_modify(|held| {
            (held.ended, held.moved, held.meanwhile) = (true, moved, meanwhile);
        });
        let (maker, id) = (self.maker.clone(), String::new());
        let (took_ms, ended) = (ran.took_ms, ran.ended);
        // A record that is never used needs none.
        let sees = match view.flatten().filter(|_| ended == Ended::Done && complete == Complete::Yes) {
            Some(view) => Some(self.saw(&unit, view, decided, keys)?),
            None => None,
        };
        Ok(Record {
            id,
            of: None,
            unit,
            maker,
            at_ms: 0,
            standpoint,
            under,
            took_ms,
            ended,
            complete,
            observed_by: ran.observed_by,
            outputs,
            notes,
            sees,
            carried,
        })
    }

    /// Whether the answer to this question about a path is the noted one now, after the run.
    fn is_as_noted(&self, note: NoteNo) -> bool {
        let note = self.store.facts.notes.get(note);
        self.world.answer_after(self.store.facts.questions.get(note.question)).as_ref() == Some(&note.answer)
    }

    /// Whether what this unit changed itself at the path of this note, or below it, is as the unit left it, so that only its time
    /// can be new. It is so where the unit changed nothing there. The recorder says when the unit last changed each place
    /// ([`Own::changed_at`]), and what is there has a time at most a tick after that. That time is read now, after the look of
    /// [`Engine::is_as_noted`]: a time from before that look says nothing of what it found. What is gone counts by its directory.
    /// A place that the unit changed and of which nobody says when is not taken as left by it.
    fn is_left_by(&self, unit: &str, held: &Held, note: NoteNo) -> bool {
        let number = self.store.facts.notes.get(note).question;
        self.left_as_said(held, number).unwrap_or_else(|| !self.is_own_doing(unit, number))
    }

    /// [`Engine::is_left_by`] where the recorder says when the unit last changed a place at the path of this question or below it,
    /// else `None`.
    fn left_as_said(&self, held: &Held, number: QuestionNo) -> Option<bool> {
        use std::os::unix::fs::MetadataExt;
        let Some(path) = world::path_of(self.store.facts.questions.get(number)) else { return Some(true) };
        let real = |path: &Path| path.canonicalize().ok();
        let root = real(self.world.root()).unwrap_or_else(|| self.world.root().to_owned());
        let place = self.world.place(path);
        let in_its_directory = || Some(real(place.parent()?)?.join(place.file_name()?));
        let places = [in_its_directory(), real(&place), Some(place.clone())];
        let moments: Vec<(PathBuf, u64)> =
            held.own.changed_at.iter().map(|(name, moment)| (root.join(name), *moment)).collect();
        let is_there = |at: &Path| places.iter().flatten().any(|place| at.starts_with(place));
        let its: Vec<&(PathBuf, u64)> = moments.iter().filter(|(at, _)| is_there(at)).collect();
        if its.is_empty() {
            return None;
        }
        let tick = u64::try_from(clock::TICK.as_nanos()).unwrap_or(u64::MAX);
        let changed = |meta: fs::Metadata| {
            let seconds = u64::try_from(meta.ctime()).unwrap_or(0);
            seconds.saturating_mul(1_000_000_000).saturating_add(u64::try_from(meta.ctime_nsec()).unwrap_or(0))
        };
        let moment_of = |at: &Path| moments.iter().find(|(one, _)| one == at).map(|(_, moment)| *moment);
        let is_as_left = |at: &Path, moment: u64| match fs::symlink_metadata(at) {
            Ok(meta) => changed(meta) <= moment.saturating_add(tick),
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
                let Some(dir) = at.parent() else { return false };
                let Some(moment) = moment_of(dir) else { return false };
                fs::symlink_metadata(dir).is_ok_and(|meta| changed(meta) <= moment.saturating_add(tick))
            }
            Err(_) => false,
        };
        Some(its.iter().all(|(at, moment)| is_as_left(at, *moment)))
    }

    /// Whether this note of a file from before the run is what the file holds again after the run, though its time moved, where
    /// nobody says that somebody else changed it: no recorder saw the run, the unit says that it changed the file and nobody
    /// says when, or the recorder says that the unit left it so ([`Engine::left_as_said`]). Each answer that the run says that
    /// it got there is this one too: one that it read in between, after somebody wrote something else there, is another one.
    fn holds_as_it_began(&self, unit: &str, held: &Held, note: NoteNo, notes: &[Notes], watched: bool) -> bool {
        let facts = &self.store.facts;
        let Note { question, answer, .. } = facts.notes.get(note);
        let is_known = held.seen.get(question).is_none_or(|seen| seen == answer)
            && held.stamps.get(question).is_some_and(|(.., was)| was == answer);
        let is_nobody_elses = match self.left_as_said(held, *question) {
            Some(is_left) => is_left,
            None => !watched || self.is_own_doing(unit, *question),
        };
        let is_other = |one: &NoteNo| {
            let one = facts.notes.get(*one);
            one.question == *question && one.answer != *answer
        };
        let says_other = notes.iter().any(|list| list.iter().any(is_other));
        is_known && is_nobody_elses && !says_other && self.is_as_noted(note)
    }

    /// Whether the newest record of this unit is of a run that ended as this one: its one gap was that these files held again
    /// what they held before ([`Gap::Changed`]), with the answers that this run found before it began, and nothing changed them
    /// after that record was written. A run in between that failed has a record of its own, and one that was ended before its
    /// record left at least its write.
    fn ended_so_before(&self, unit: &str, held: &Held, files: &[QuestionNo]) -> bool {
        let Some(record) = self.store.records(unit).first() else { return false };
        let Complete::No(missing) = &record.complete else { return false };
        let Gap::Changed { same, .. } = &*missing.gap else { return false };
        let facts = &self.store.facts;
        let is_same = same.len() == files.len() && files.iter().all(|one| same.contains(facts.questions.get(*one)));
        let written = i128::from(record.at_ms) * 1_000_000;
        let notes = || record.notes.iter().flat_map(|list| list.iter()).map(|note| facts.notes.get(*note));
        let holds = |one: &QuestionNo| {
            let Some((stamp, _, answer)) = held.stamps.get(one) else { return false };
            let changed = i128::from(stamp.changed.0) * 1_000_000_000 + i128::from(stamp.changed.1);
            changed <= written && notes().any(|note| note.question == *one && note.answer == *answer)
        };
        record.of.is_none()
            && record.ended == Ended::Done
            && record.maker == self.maker
            && is_same
            && files.iter().all(holds)
    }

    /// Why this note may not be what the run got, where the engine found the answer: before the run where `is_before`, else
    /// after it. `as_of` has the moment that the run named for it, and whether the run wrote there ([`Asked::AsOf`]). `said` is
    /// whether the run said by digest that it got this answer, and no other one, where it said any for the question.
    fn doubt(
        &self,
        held: &Held,
        note: NoteNo,
        is_before: bool,
        as_of: Option<&AsOf>,
        said: Option<bool>,
    ) -> Option<(Since, Missing)> {
        let note = self.store.facts.notes.get(note);
        let question = self.store.facts.questions.get(note.question);
        let changed = |question: &Question| Some((Since::Changed, changed_while_it_ran(question)));
        let moment = as_of.map_or(held.at, |one| one.at);
        // What the run itself put into a directory was no part of what it was given.
        let is_but_for_own = |question: &Question, content: &Answer| match content {
            Answer::Found(content) => self.world.is_but_for_own(question, content, moment, &held.own),
            _ => false,
        };
        // Where only the time of a change of the file moved since the look before the run, which found it with this answer, its
        // bytes say whether it changed ([`World::since_holding`]), unless the run said that it got another one. The look after
        // the run can note another stamp.
        let was = held.stamps.get(&note.question).filter(|(.., answer)| *answer == note.answer && said != Some(false));
        let was = was.and_then(|(stamp, links, answer)| match answer {
            Answer::Found(found) => {
                Some(world::Was { stamp: *stamp, links: *links, content: found.as_str(), said: said == Some(true) })
            }
            _ => None,
        });
        let of_path = |question: &Question, content: &Answer, is_known: bool, was: Option<world::Was<&str>>| {
            if is_known && self.world.answer_after(question).as_ref() != Some(content) {
                return if is_but_for_own(question, content) { None } else { changed(question) };
            }
            match self.world.since_holding(question, moment, is_known, was) {
                Since::Same => None,
                Since::Changed if is_known && is_but_for_own(question, content) => None,
                Since::Changed => changed(question),
                Since::CannotTell => {
                    let what = "changed while it ran, because the plug-in does not give the answer that the run got";
                    let why = format!("nobody can tell if {} {what}", text(question));
                    Some((Since::CannotTell, Missing::new(Gap::Unsure { question: question.clone() }, why)))
                }
            }
        };
        if let Question::Output(unit, name) = question {
            let one = self.settled.get(unit).filter(|one| one.turn < held.turn);
            return match one.and_then(|one| one.outputs.get(name)) {
                None => {
                    let what = "was not there when it was decided: its needs do not name";
                    let why = format!("{} {what} {unit}", text(question));
                    let gap = Gap::NoNeed { question: question.clone(), unit: unit.clone() };
                    Some((Since::Changed, Missing::new(gap, why)))
                }
                Some(Kept::Text(_)) => None,
                Some(Kept::Path(path, content)) => {
                    of_path(&self.world.question(path, content), &Answer::Found(content.clone()), true, None)
                }
            };
        }
        if !World::answers(question) {
            return None;
        }
        let seen = held.seen.get(&note.question);
        let is_same = seen.is_none_or(|seen| *seen == note.answer);
        match as_of {
            // The look before the run says nothing of what was there when the run looked.
            Some(one) => {
                let is_known = seen.is_some() && is_same;
                if one.wrote && is_known {
                    return None;
                }
                of_path(question, &note.answer, is_known && one.is_seen, was)
            }
            None if !is_same => changed(question),
            None => of_path(question, &note.answer, is_before || seen.is_some(), was),
        }
    }

    /// The places whose location these notes name: by the path of a question, or by the value that a question has.
    fn named_by(&self, notes: &[NoteNo]) -> BTreeSet<String> {
        let questions: Vec<&Question> = notes.iter().map(|note| self.store.facts.question(*note)).collect();
        let mut named = self.world.places().named_by(questions.iter().copied());
        named.extend(self.world.in_values(questions));
        named
    }

    /// These as notes, each once and without the files that were used only in part, and those among them that the engine
    /// answers now.
    fn notes(&mut self, told: &[Told], parts: &[InPart]) -> Result<(Vec<NoteNo>, Vec<NoteNo>)> {
        let mut seen = Set::with_capacity_and_hasher(told.len(), Default::default());
        let mut notes = Vec::with_capacity(told.len());
        let mut alone = Vec::new();
        for one in told {
            let (note, is_alone) = match one {
                Told::Note(note) => (*note, false),
                Told::Alone(question, _) => {
                    let answer = self.answer_now(*question)?;
                    (self.store.facts.notes.number(Note { question: *question, answer, for_all: None }), true)
                }
            };
            if is_in_part(self.store.facts.question(note), parts) {
                continue;
            }
            if is_alone {
                alone.push(note);
            }
            if seen.insert(note) {
                notes.push(note);
            }
        }
        // What the run also says with its answer needs no word of the engine.
        if !alone.is_empty() {
            let said = |one: &Told| if let Told::Note(note) = one { Some(*note) } else { None };
            let said: Set<NoteNo> = told.iter().filter_map(said).collect();
            alone.retain(|note| !said.contains(note));
        }
        Ok((notes, alone))
    }

    fn answer_now(&self, question: QuestionNo) -> Result<Answer> {
        let question = self.store.facts.questions.get(question);
        if let Question::Output(unit, name) = question {
            let kept = self.settled.get(unit).and_then(|one| one.outputs.get(name));
            return Ok(kept.map_or(Answer::Unknown, output));
        }
        let answer = self.world.answer(question);
        answer.ok_or_else(|| Error::new(format!("{} came without its answer, and the engine has none", text(question))))
    }

    /// Writes the records that wait. True where the plug-in was asked for the answers for all before that: what it said is
    /// from after all that ended by now.
    pub fn flush(&mut self) -> Result<bool> {
        let mut records = std::mem::take(&mut self.pending);
        let added = if self.plugin.is_some() { self.add_for_all(&mut records) } else { Ok(false) };
        self.pending = records;
        self.write()?;
        added
    }

    /// Writes the records that wait, as they are.
    fn write(&mut self) -> Result<()> {
        let mut records = std::mem::take(&mut self.pending);
        let is_of_run = |record: &Record| record.of.is_none() && record.complete == Complete::Yes;
        let ended: Vec<&str> = records.iter().filter(|one| is_of_run(one)).map(|one| one.unit.as_str()).collect();
        if let Some(plugin) = self.plugin.as_deref_mut().filter(|_| !ended.is_empty()) {
            let _span = profile::Span::new(profile::Class::Look);
            let asked = Instant::now();
            let refused = plugin.vouch(&ended);
            let disturbed: HashMap<String, String> = plugin.disturbed(&ended).into_iter().collect();
            self.vouched_in = asked.elapsed();
            for record in records.iter_mut().filter(|one| is_of_run(one)) {
                if let Some(why) = refused.as_ref().or_else(|| disturbed.get(&record.unit)) {
                    (record.complete, record.sees) = (Complete::No(why.as_str().into()), None);
                }
            }
            for (unit, why) in disturbed {
                crate::aside::tell(&format!("{unit}: {why}: its result is not used"));
                self.disturbed.insert(unit, why);
            }
        }
        self.look_at_seen(&mut records)?;
        let ran = records.iter().filter(|record| record.of.is_none()).map(|record| record.unit.clone());
        let ran: Vec<String> = ran.collect();
        // All records of a file have one time. So a later one of a unit goes into a later file: one that ran twice since the last
        // time, or that ran after an earlier result of it was stated anew.
        let mut of_maker: Vec<(Rc<Maker>, HashSet<String>, Vec<Record>)> = Vec::new();
        for record in records {
            let last = of_maker.iter().rposition(|(_, units, _)| units.contains(&record.unit));
            let mut later = of_maker[last.map_or(0, |last| last + 1)..].iter_mut();
            match later.find(|(maker, ..)| *maker == record.maker) {
                Some((_, units, records)) => {
                    units.insert(record.unit.clone());
                    records.push(record);
                }
                None => of_maker.push((record.maker.clone(), HashSet::from([record.unit.clone()]), vec![record])),
            }
        }
        if self.most_runs > 0 && !of_maker.is_empty() {
            self.store.rests_on_runs(self.most_runs)?;
        }
        of_maker.into_iter().try_for_each(|(maker, _, records)| self.store.write(&maker, records))?;
        // A record that is written is newer than all others that this engine has of its unit.
        for unit in &ran {
            if let Some(record) = self.store.records(unit).iter().find(|record| record.of.is_none()) {
                self.made_in_run.entry(unit.clone()).or_default().insert(record.first().to_owned());
                self.made_now.insert(unit.clone(), record.clone());
            }
        }
        self.starts_anew.retain(|unit| !ran.contains(unit));
        // Not before: a run that finds a unit free has to find its record too.
        self.let_go(&ran.iter().map(String::as_str).collect::<Vec<_>>())?;
        self.tell_taken()
    }

    /// Tells the plug-in which requests ended whose units' files no record needs any more. A record that waits to be written is
    /// looked at once more then, if it has a standpoint ([`Engine::add_for_all`]) or keys that its unit used
    /// ([`Engine::look_at_seen`]).
    fn tell_taken(&mut self) -> Result<()> {
        if self.pending.iter().any(|record| record.standpoint.is_some() || record.sees.is_some()) {
            return Ok(());
        }
        let ended = std::mem::take(&mut self.ended_requests);
        self.plugin.as_deref_mut().filter(|_| !ended.is_empty()).map_or(Ok(()), |plugin| plugin.taken(&ended))
    }

    /// Adds the answer for all to each note whose answer depends on the asker, where the asker has a standpoint. It is asked
    /// later than the run, and the two belong together only if the asker would get the same answer now as in its run. A unit
    /// that ended since then can make another one of it only for a unit that needs it. So the answer for all is left out where
    /// the unit needs one now that was not settled before it was decided, as after an edit since the units were listed. What it
    /// needs now says what it needed then only if its run would ask the same now, so it is also left out of a record of which
    /// anything else is not surely the same. The asker is then asked the next time. True where the plug-in was asked.
    fn add_for_all(&mut self, records: &mut [Record]) -> Result<bool> {
        let lacks = |record: &&mut Record| record.standpoint.is_some() && record.of.is_none();
        let mut records: Vec<&mut Record> = records.iter_mut().filter(lacks).collect();
        let facts = &self.store.facts;
        let notes = records.iter().flat_map(|record| record.notes.iter().flat_map(|list| list.iter()));
        let notes: Set<NoteNo> = notes.copied().collect();
        let of_plugin = |question: &QuestionNo| {
            matches!(facts.questions.get(*question), Question::Own(..) | Question::Asks(_) | Question::MayKeep(_))
        };
        let questions = notes.iter().map(|note| facts.notes.get(*note).question).filter(of_plugin);
        let mut questions: Vec<QuestionNo> = questions.collect::<Set<_>>().into_iter().collect();
        questions.sort_unstable();
        let has_own = questions.iter().any(|question| matches!(facts.questions.get(*question), Question::Own(..)));
        let Some(at) = self.pending_at.filter(|_| has_own) else { return Ok(false) };
        let listed = self.number(Question::Units(None));
        // What the plug-in says now is compared with the project as it is after that. A look from before it, as one for a unit
        // that was decided since these ran, says nothing of an edit between the two.
        self.moved();
        self.today.begin(self.now()?, self.ended(), &self.world, &self.store.facts);
        self.find(None, &[&questions[..], &[listed]].concat())?;
        let units = self.listed_units(listed, None)?.unwrap_or_default();
        let needs = self.needs_settled(&units);
        let mut seen = Map::default();
        let (today, from) = self.sources();
        questions.retain(|question| today.since(&from, (None, *question), at, Made::All, &mut seen) == Since::Same);
        let steady: Set<QuestionNo> = questions.into_iter().collect();
        let others: Set<NoteNo> = notes.into_iter().filter(|note| !self.is_the_same_now(*note, &steady)).collect();
        records.retain(|record| {
            let turn = self.held.get(&record.unit).map(|held| held.turn);
            let needs = needs.get(record.unit.as_str()).copied().flatten();
            needs.zip(turn).is_some_and(|(needs, turn)| needs < turn)
                && !record.notes.iter().flat_map(|list| list.iter()).any(|note| others.contains(note))
        });
        let mut with: Map<*const NoteNo, Notes> = Map::default();
        for list in records.iter_mut().flat_map(|record| &mut record.notes) {
            let with =
                with.entry(list.as_ptr()).or_insert_with(|| with_for_all(&self.today, &mut self.store.facts, list));
            *list = with.clone();
        }
        Ok(true)
    }

    /// Whether this note is what is found now. For one that depends on the asker that is known where what it rests on is the
    /// same since the run, as for these.
    fn is_the_same_now(&self, note: NoteNo, steady: &Set<QuestionNo>) -> bool {
        let note = self.store.facts.notes.get(note);
        match self.today.for_all(note.question) {
            Some(found) if found.by_asker => steady.contains(&note.question),
            Some(found) => found.answer == note.answer,
            None => self.answer_now(note.question).is_ok_and(|now| now == note.answer),
        }
    }

    /// The turn by which all was settled that each of these units needs. `None` where nobody knows: something of it is not
    /// settled or not among these units, or it makes units of its own, or some need each other.
    fn needs_settled<'u>(&self, units: &'u [Unit]) -> HashMap<&'u str, Option<u64>> {
        let by_name: HashMap<&str, &Unit> = units.iter().map(|unit| (unit.unit.as_str(), unit)).collect();
        let mut turns = HashMap::with_capacity(units.len());
        let mut open: Vec<(&Unit, bool)> = units.iter().map(|unit| (unit, false)).collect();
        while let Some((unit, are_known)) = open.pop() {
            if are_known {
                let turn = |need: &String| {
                    let one = by_name.get(need.as_str()).filter(|one| !one.makes)?;
                    Some(self.settled.get(need)?.turn.max(turns.get(one.unit.as_str()).copied().flatten()?))
                };
                let last = unit.needs.iter().map(turn).try_fold(0, |last, turn| Some(turn?.max(last)));
                turns.insert(unit.unit.as_str(), last);
            } else if !turns.contains_key(unit.unit.as_str()) {
                turns.insert(unit.unit.as_str(), None);
                open.push((unit, true));
                let needs = unit.needs.iter().filter_map(|need| by_name.get(need.as_str()));
                open.extend(needs.map(|need| (*need, false)));
            }
        }
        turns
    }
}

/// These notes, each with today's answer for all where its answer depends on the asker and this says that the two belong
/// together.
fn with_for_all(today: &Today, facts: &mut Facts, list: &Notes) -> Notes {
    let with = |note: &NoteNo| {
        let old = facts.notes.get(*note);
        if old.answer == Answer::Unknown {
            return *note;
        }
        let now = today.for_all(old.question).filter(|found| found.by_asker);
        let for_all = now.map(|found| found.answer.clone()).filter(|answer| *answer != Answer::Unknown);
        if for_all == old.for_all {
            return *note;
        }
        let note = Note { for_all, ..old.clone() };
        facts.notes.number(note)
    };
    list.iter().map(with).collect()
}

/// Refuses the standpoint of an asker that the engine answers itself, where the plug-in names a load. Such a plug-in may
/// answer an asker from what it read at its start, and a record stated anew or given its answers for all could pair that
/// answer with a look at the standpoint after an edit. Nothing in the engine keeps the two apart yet.
fn refuse_standpoint(unit: &str, standpoint: &Question) -> Result<()> {
    match standpoint {
        Question::Own(..) | Question::Units(_) | Question::Asks(_) | Question::MayKeep(_) => Ok(()),
        _ => Err(Error::new(format!(
            "{unit}: its asker has the standpoint {}, which the engine answers, and the plug-in names a load: the engine \
             does not support that pairing yet",
            text(standpoint)
        ))),
    }
}

/// Whether this output is at this path.
fn is_at(kept: &Kept, path: &Below) -> bool {
    matches!(kept, Kept::Path(here, _) if here.place == path.place && here.path == path.path)
}

/// The path of what is at `below` in the directory at this path.
fn in_dir(path: &Below, below: &Path) -> Below {
    let below = Path::new(&path.path).join(below);
    // A path that is joined with nothing gets a slash at its end.
    Below { path: below.components().collect::<PathBuf>().to_string_lossy().into_owned(), ..path.clone() }
}

/// Gives all that is in this directory, each by its path below it: the directories in it and what is no directory.
fn all_in(dir: &Path, below: &Path, show: &mut impl FnMut(&Path, world::Kind)) -> std::io::Result<()> {
    for entry in fs::read_dir(dir)? {
        let entry = entry?;
        let (below, kind) = (below.join(entry.file_name()), entry.file_type()?);
        if kind.is_dir() {
            show(&below, world::Kind::Tree);
            all_in(&entry.path(), &below, show)?;
        } else {
            show(&below, if kind.is_symlink() { world::Kind::Link } else { world::Kind::File });
        }
    }
    Ok(())
}

/// The path and the content of this entry of a directory at this path, where it is a file, a link or a directory with nothing in it.
fn in_a_whole(path: &Below, below: &Path, entry: foreseen::Entry) -> Option<(Below, String)> {
    let content = match entry {
        foreseen::Entry::File(content) => content,
        foreseen::Entry::Link(to) => world::link_content(&to),
        foreseen::Entry::Tree(content, inside) if inside.is_empty() => content,
        foreseen::Entry::Tree(..) | foreseen::Entry::Gone => return None,
    };
    Some((in_dir(path, below), content))
}

fn changed_while_it_ran(question: &Question) -> Missing {
    let gap = Gap::Changed { question: question.clone(), same: Vec::new() };
    Missing::new(gap, format!("{} changed while it ran", text(question)))
}

/// The moment at which a unit ended that was decided under this, `by` since 1970, or a bit before: the times of files lag behind.
/// `None` where nobody can tell.
fn as_of(held: &Held, by: Duration) -> Option<Moment> {
    held.at.as_of(u64::try_from(by.as_nanos()).ok()?)
}

/// What a reader calls that about which this asks.
pub(crate) fn name(question: &Question) -> String {
    world::path_of(question).map_or_else(|| text(question), str::to_owned)
}

fn text(question: &Question) -> String {
    serde_json::to_string(question).unwrap_or_default()
}

/// The path of a file that a unit used only in part, and whether the engine saw that all its uses are of that kind
/// ([`Part::is_seen`]).
type InPart = (String, bool);

/// Whether a question is about the content of one of these paths, or about something below one that is a directory. What lies
/// at the path itself, such as a link, is another question. That counts, but not where the path was used only to start, or
/// only by the programs of the part.
fn is_in_part(question: &Question, parts: &[InPart]) -> bool {
    let is_part = |path: &str| parts.binary_search_by(|(part, _)| part.as_str().cmp(path)).is_ok();
    let is_below = |path: &str| path.match_indices('/').any(|(end, _)| end > 0 && is_part(&path[..end]));
    match question {
        Question::File(path)
        | Question::Dir(path)
        | Question::DirWithout(path, _)
        | Question::OthersIn(path, _)
        | Question::Tree(path) => is_part(path) || is_below(path),
        Question::Link(path) | Question::May(path, _) => {
            let is_it = |(part, is_seen): &InPart| (part.as_str(), *is_seen).cmp(&(path.as_str(), true));
            is_below(path) || parts.binary_search_by(is_it).is_ok()
        }
        _ => false,
    }
}

/// Where the units that can run in this run write, each place with the first of them that writes there
/// ([`Engine::reads_from`]). While no place is added, what was found at each question serves the next unit that asks it,
/// and so does the way of each directory: nothing is written meanwhile.
pub struct Writes<'e> {
    /// Each place by the bytes of its path, as [`Path::components`] gives it.
    at: BTreeMap<Vec<u8>, String>,
    /// Those of them where nothing is written below: who asks for something there finds nothing, as without the place.
    alone: HashSet<Vec<u8>>,
    /// All that were added as a directory. A path that goes up out of one of them leads nowhere without it.
    dirs: HashSet<Vec<u8>>,
    ways: RefCell<Ways<'e>>,
    found: RefCell<HashMap<QuestionNo, Rc<[String]>>>,
}

impl Writes<'_> {
    /// Adds a place where this unit writes, unless another one was added there first.
    pub fn add(&mut self, place: &Path, unit: &str) {
        if let std::collections::btree_map::Entry::Vacant(vacant) = self.at.entry(place.as_os_str().as_bytes().to_vec())
        {
            vacant.insert(unit.to_owned());
            self.found.get_mut().clear();
        }
    }

    /// Adds a directory for whoever asks for itself or lists one above it, unless its place was added before. What is in it is not
    /// said by this.
    pub fn add_dir(&mut self, place: &Path, by: &str) {
        let bytes = place.as_os_str().as_bytes();
        if self.dirs.insert(bytes.to_vec()) {
            self.found.get_mut().clear();
        }
        if !self.at.contains_key(bytes) {
            self.alone.insert(bytes.to_vec());
            self.add(place, by);
        }
    }

    /// Whether there is no place.
    pub fn is_empty(&self) -> bool {
        self.at.is_empty()
    }

    /// The units that write where this question asks, through links, nearest first: at each of its places or above it, or
    /// below it where it asks about that too.
    fn of(&self, no: QuestionNo, question: &Question) -> Rc<[String]> {
        if let Some(found) = self.found.borrow().get(&no) {
            return found.clone();
        }
        let at = self.ways.borrow_mut().of(question);
        let found: Rc<[String]> = at.as_ref().map_or_else(Vec::new, |at| self.writers(at).cloned().collect()).into();
        self.found.borrow_mut().insert(no, found.clone());
        found
    }

    /// Whether a unit writes where a question asks that asks there.
    fn falls(&self, at: &At) -> bool {
        self.writers(at).next().is_some()
    }

    /// The units that write where a question asks that asks there, nearest first.
    fn writers<'s>(&'s self, at: &'s At) -> impl Iterator<Item = &'s String> + 's {
        let ups = at.ups().map(|up| up.as_os_str().as_bytes()).filter(|up| self.dirs.contains(*up));
        let ups = ups.filter_map(|up| self.at.get(up));
        let around = at.places().flat_map(move |(place, has_below)| {
            let bytes = place.as_os_str().as_bytes();
            let above = place.ancestors().map(|above| above.as_os_str().as_bytes());
            let above = above.filter(move |above| above.len() == bytes.len() || !self.alone.contains(*above));
            let above = above.filter_map(|above| self.at.get(above));
            let below = self.at.range::<[u8], _>((Bound::Included(bytes), Bound::Unbounded));
            let below = below.take_while(move |(one, _)| has_below && one.starts_with(bytes));
            // The bytes of a path that only begins as this one does sort among those below it.
            let below = below.filter(move |(one, _)| one.len() > bytes.len() && one[bytes.len()] == b'/');
            above.chain(below.map(|(_, by)| by))
        });
        around.chain(ups)
    }
}
