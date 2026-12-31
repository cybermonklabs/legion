//! A plug-in, and the program that is one.

use crate::ability::Ability;
use crate::clock::Clock;
use crate::drive::End;
use crate::foreseen::Entry;
use crate::message::{
    Answer, Asked, Asker, Asks, Claim, Complete, Do, Full, Given, Group, Handed, Load, Named, Observer, Output, Part,
    PutAnswer, Question, Ran, Reply, Request, SPEAKS, ToPut, Two, Unit, Use, Why,
};
use crate::place::Places;
use crate::profile::{self, Class, Span};
use crate::reason::News;
use crate::start::{ACCEPTED, PLUG_IN, Plain, Seen, Start, Started};
use crate::world::Stamps;
use crate::{Error, On, Result};
use serde::Serialize;
use serde::de::DeserializeOwned;
use std::collections::{BTreeMap, BTreeSet, HashMap, HashSet, VecDeque};
use std::ffi::OsString;
use std::io::{BufRead, BufReader, BufWriter, Read, Write};
use std::path::{Path, PathBuf};
use std::sync::mpsc::{Receiver, RecvTimeoutError, channel};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::{Duration, Instant, SystemTime};

/// What the engine asks of a language. [`Program`] asks a program; a test or a tool in Rust can answer by itself.
pub trait Plugin {
    /// Its name.
    fn name(&self) -> &str;
    /// Its version. Nothing that another version made is used.
    fn version(&self) -> &str;
    /// What it hears and checks that an earlier one of the same version did not ([`Reply::Plugin::abilities`]).
    fn abilities(&self) -> Vec<Ability> {
        Vec::new()
    }
    /// How many `run` requests it can have open.
    fn takes(&self) -> usize;
    /// The places that it names, each with its path from the root ([`Reply::Plugin::places`]).
    fn places(&self) -> BTreeMap<String, String> {
        BTreeMap::new()
    }
    /// Since when what it answers may come from what it read, on the steady clock and on the system clock: the start of its
    /// process where it may answer from what it read then, as a program that names a load may. `None` where it reads at each
    /// request what an answer rests on.
    fn reads_from(&self) -> Option<(Instant, SystemTime)> {
        None
    }
    /// What it read of the project before the engine asked it anything, and answers from, such as a file that the load read
    /// beside its code; with a moment before the first of these reads, on the steady clock and on the system clock. Where a
    /// unit of the run makes one of these anew, the run ends with [`Error::read_too_early`] ([`crate::drive`]). An answer about
    /// a directory above the outputs that changed after these reads and before the run, as where the load wrote into the
    /// directory, is made anew only by a unit that gives it another answer.
    fn loaded(&self) -> Option<(Instant, SystemTime, Vec<Question>)> {
        None
    }
    /// How many units it said to have ended so far, whether [`Plugin::event`] gave them already or not.
    fn ended(&self) -> u64;
    /// Comes before each question, with the number of the looks of the engine that its answer goes with
    /// ([`World::looks_number`]). While the number is the same, the engine takes no path to have changed, so what the plug-in
    /// read of the project since the first question with it serves the others too. `None`: nothing serves again. An answer that
    /// says what it rests on ([`Given`]) is kept for later runs, so what it comes from is read anew at each question.
    ///
    /// Where the number is another one only because the engine put outputs back since the last question, `put` has their
    /// paths, and what was read elsewhere serves on. `None`: anything can have been written.
    fn look(&mut self, _number: Option<u64>, _put: Option<Vec<PathBuf>>) {}
    /// Today's answers, in the order of the questions. `values` holds what the plug-in asked for and what the questions
    /// rested on before.
    fn answer(&mut self, asker: Option<&str>, questions: Vec<Question>, values: Vec<Handed>) -> Result<Vec<Given>>;
    /// The units of the project, or those that a unit makes, where its answer to [`Question::Units`] has no value. A plug-in
    /// in this process has them as they are, and a value would only be made to be taken apart again.
    fn units(&mut self, _of: Option<&str>) -> Option<Vec<Unit>> {
        None
    }
    /// What is known of this unit before it runs, where its answer to [`Question::Asks`] has no value, for the same reason.
    fn asks(&mut self, _unit: &str) -> Option<Asks> {
        None
    }
    /// Today's answers for several askers, for each in the order of its questions.
    fn answer_many(&mut self, asks: Vec<Asker>) -> Result<Vec<Vec<Given>>> {
        asks.into_iter().map(|one| self.answer(Some(&one.asker), one.questions, Vec::new())).collect()
    }
    /// Under which keys these answers give something else, for each two in their order, or `None` where it does not know. That
    /// means every key. The engine asks it once for each two answers.
    fn differs(&mut self, two: Vec<Two>) -> Result<Vec<Option<Vec<Group>>>> {
        Ok(vec![None; two.len()])
    }
    /// Asks it to run these units.
    fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()>;
    /// The engine looks at nothing that the units of these requests used any more for their records ([`Request::Taken`]).
    fn taken(&mut self, _requests: &[u64]) -> Result<()> {
        Ok(())
    }
    /// The next thing that it says of the units that run. `None` where it says nothing until then.
    fn event(&mut self, until: Option<Instant>) -> Result<Option<Event>>;
    /// Asks for each of these units that no other run in this project writes what it reads or makes, until
    /// [`Plugin::let_go`]. A plug-in that knows of no other run says [`Claim::Mine`], and holds nothing for it.
    fn claim(&mut self, units: &[&str], _what: Use) -> Result<Vec<Claim>> {
        Ok(vec![Claim::Mine; units.len()])
    }
    /// The engine is done with these units, and what is known of them is in the store: others may work on them. That goes for
    /// a unit that ran too.
    fn let_go(&mut self, _units: &[&str]) -> Result<()> {
        Ok(())
    }
    /// Whether this unit, which it lists no more and which was settled in this run, is another run's now: that one made it
    /// anew, and as this run knows the unit it would put its own result over that. The unit keeps the end that it had.
    fn leaves(&mut self, _unit: &str) -> Result<bool> {
        Ok(false)
    }
    /// Whether a run of its units replaces an output whose content can't be read, for another reason than that it is not there.
    /// A unit whose result would be kept or put back runs then. Else it fails, and nothing is put over that output. It is one
    /// answer for all units.
    fn replaces_unread(&self) -> bool {
        false
    }
    /// These units have their end in this pass, and nobody had to run them. It comes as soon as that is so, for whoever shows
    /// how far the run is. A later pass can decide each of them again, and run it ([`crate::drive::drive`]).
    fn ended_without_run(&mut self, _units: Vec<WithoutRun>) -> Result<()> {
        Ok(())
    }

    /// These units ran in this run and stay as they ended, and the next run starts them: something that came while they ran or
    /// after it speaks against their records, such as another unit that changed what they read. It comes once, with all of them, when
    /// the run ends, and not where there are none. True says that the plug-in tells it to whoever has to know. Else the engine
    /// says a line of each, but for those of which nothing shows that somebody changed something ([`News::Nothing`]).
    /// The next run can start more than these: a unit that failed, and one whose own record misses something as it ends, are not
    /// said here unless they were decided once more, or somebody changed what they had read and the host looks back
    /// ([`crate::engine::Engine::look_back`]).
    fn starts_next_run(&mut self, _units: &[StartsLater]) -> Result<bool> {
        Ok(false)
    }
    /// The results of these units may be out of date as the run ends: each read at a path that another unit changed in this
    /// run, and holds what was there before, or nobody knows which of the two it holds. Nobody had said that the unit reads there,
    /// or the run had ordered the two. It comes once, with all of them, when the run ends, and not where there are none. True says that the plug-in tells it to whoever has to know. Else
    /// the engine says one line of them all. The run is no failure by that.
    fn out_of_date(&mut self, _units: &[OutOfDate]) -> Result<bool> {
        Ok(false)
    }
    /// Whether it says which units the project does not have any more ([`Plugin::gone`]).
    fn says_who_is_gone(&self) -> bool {
        false
    }
    /// Only where it says so ([`Plugin::says_who_is_gone`]): those of these units that the project certainly does not have any more. Each
    /// has a result of this project in the store, and this pass did not settle it: in a status that is so of a unit that would run too.
    /// One of which it cannot say that is left out: a unit of a part of the project that it did not read, or one that another unit makes which did not run. The engine asks in a run and in
    /// a status, at the end of each pass, right before it looks for what units left ([`crate::engine::Engine::has_only`]), and not where
    /// there is no such unit.
    fn gone(&mut self, _units: &BTreeSet<String>) -> Result<BTreeSet<String>> {
        Ok(BTreeSet::new())
    }
    /// Only a status calls this: a run would put this output of `unit` back, which is not in its place now. `entries` is
    /// what lies there then, each by its path below that place, the place itself by the empty path ([`World::foresee`]). It
    /// comes before anything of a unit behind `unit` is asked, so that a plug-in that lists the output for an answer lists
    /// it as the run finds it, and not as it lies there now. Where the output is a file, `file` is one of the store with its
    /// content, which the plug-in may read and not change.
    fn foresees(
        &mut self,
        _unit: &str,
        _output: &str,
        _entries: &[(PathBuf, Entry)],
        _file: Option<&Path>,
    ) -> Result<()> {
        Ok(())
    }
    /// Ends all that runs. The plug-in is then as new.
    fn restart(&mut self) -> Result<()>;
    /// Why the results of these units may not be used by a later run, where there is a reason, as where somebody wrote to the
    /// compiler while they ran. The engine asks before it writes the records of units that ended. The run goes on after a
    /// reason. A later one runs these units again.
    fn vouch(&mut self, _ended: &[&str]) -> Option<String> {
        None
    }
    /// Comes where the outputs of a unit are about to be put back in their places, once for the unit, and only where one
    /// of them is not there. What the plug-in writes beside an output, and that no store holds, belongs here: a run that
    /// is killed after this leaves no outputs in their places without it.
    fn outputs_come_back(&mut self, _unit: &str) -> Result<()> {
        Ok(())
    }
    /// What it says of each output of `unit` that the run would put back in its place, in their order, which is that of
    /// `puts`: [`PutAnswer::Put`], or [`PutAnswer::Refuse`] with its words, where what stands there or beside it is
    /// somebody's that the plug-in keeps, or [`PutAnswer::Leave`]. The engine asks it before anything of the unit is
    /// written, in a run and in a status alike, and only where an output is not as the result has it: a unit whose outputs
    /// are all in their places asks nothing. It asks twice where another result left a file that may have to go: before
    /// that one goes, and before the outputs come. One refusal puts nothing of the unit back: it has no result then, and it does
    /// not run. [`PutAnswer::Put`] says that what stands there may go, a symbolic link too. A plug-in that keeps nothing of
    /// anybody's has no word for these places, which is `None`: each is put back, but nothing is put over a link that stands
    /// where the result has a file or a directory, and the unit runs.
    fn before_put(&mut self, _unit: &str, _puts: &[ToPut]) -> Result<Option<Vec<PutAnswer>>> {
        Ok(None)
    }
    /// Where it takes the times of the file systems of the outputs when a `ran` line comes ([`Ran::said_at`]). One that
    /// takes none leaves that to the engine, which takes them when it hears of the end.
    fn clock(&mut self, _clock: &Clock) {}
    /// Whether it takes the digests of the files that recorders read in this run ([`Plugin::read_in_run`]). For one that does
    /// not, the engine keeps no such list and makes no such call.
    fn asks_read_in_run(&self) -> bool {
        false
    }
    /// Only where it asks ([`Plugin::asks_read_in_run`]): the digests of the files that recorders read in this run, each by
    /// its path with the stamp that the file had, which the engine adds to as they come ([`Event::Stamps`]). It comes once,
    /// before anything starts. It holds within this run alone: it is empty at the start of each run, and nothing in it comes
    /// from the store or from what the engine read itself. A recorder that a unit starts with it ([`crate::start::Watch`])
    /// reads such a file again only where its stamp moved.
    fn read_in_run(&mut self, _read: ReadInRun) {}
}

/// The digests that recorders read in this run, which the engine shares with a plug-in that asks ([`Plugin::read_in_run`]).
pub type ReadInRun = Arc<Mutex<Stamps>>;

/// A unit that ran and that the next run starts.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct StartsLater {
    /// Its name.
    pub unit: String,
    /// Why, as the next run says it to the plug-in with the unit ([`crate::message::Do::why`]), unless something else changes
    /// before that.
    pub why: Why,
    /// What is known of the change behind that, for whoever says it in words of its own: whether something changed while the unit
    /// ran, after that, or not at all as far as anybody can tell.
    pub news: News,
}

/// A unit whose result may be out of date as the run ends ([`Plugin::out_of_date`]).
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct OutOfDate {
    /// Its name.
    pub unit: String,
    /// A path at which it read, as it asked for it: what has to be declared as an input of the unit.
    pub path: String,
    /// A unit that writes there.
    pub by: String,
    /// How many more such paths it read.
    pub more: usize,
}

/// How a unit ended that nobody had to run.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct WithoutRun {
    /// Its name.
    pub unit: String,
    /// Its end: [`End::Kept`], [`End::Restored`] or [`End::Unplaced`].
    pub end: End,
    /// The outputs that were put back.
    pub restored: Vec<String>,
    /// How long that took, with the look at those that were in their place.
    pub took: Duration,
}

/// What a plug-in says of the units that run.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Event {
    /// The next facts that have numbers.
    Facts(Vec<Asked>),
    /// What several units of one process share.
    Shared(String, Vec<Asked>),
    /// A unit ended.
    Ran(Ran),
    /// A unit ended, and the engine itself saw what it used, which comes beside it. The last says whether something of that
    /// changed while it ran.
    Watched(Ran, Vec<Asked>, bool),
    /// Digests of files that the engine did not have.
    Stamps(Stamps),
    /// Nothing more comes for this request.
    Done(u64),
}

/// The questions to which one side gave numbers.
#[derive(Default)]
pub(crate) struct Names(pub(crate) Vec<Question>);

impl Names {
    fn question(&self, named: Named) -> Result<Question> {
        match named {
            Named::Full(question) => Ok(question),
            Named::Number(number) => {
                let question = self.0.get(number).cloned();
                question.ok_or_else(|| Error::new(format!("no question has the number {number}")))
            }
        }
    }

    pub(crate) fn asked(&self, asked: Vec<Asked<Named>>) -> Result<Vec<Asked>> {
        let one = |one| {
            Ok(match one {
                Asked::Fact(place) => Asked::Fact(place),
                Asked::Got(question, answer) => Asked::Got(self.question(question)?, answer),
                Asked::Said(question, answer, text) => Asked::Said(self.question(question)?, answer, text),
                Asked::AsOf { question, as_of, wrote_there } => Asked::AsOf { question, as_of, wrote_there },
                Asked::Alone(question) => Asked::Alone(question),
            })
        };
        asked.into_iter().map(one).collect()
    }

    pub(crate) fn ran(&self, ran: Ran<Named>) -> Result<Ran> {
        let parts = ran.parts.into_iter();
        let parts = parts.map(|part| {
            Ok(Part {
                files: part.files,
                asked: self.asked(part.asked)?,
                start: part.start,
                after: self.asked(part.after)?,
                by: part.by,
                unless: part.unless,
            })
        });
        Ok(Ran {
            unit: ran.unit,
            ended: ran.ended,
            word: ran.word,
            outputs: ran.outputs,
            asked: self.asked(ran.asked)?,
            parts: parts.collect::<Result<_>>()?,
            used: ran.used,
            touched: ran.touched,
            own: ran.own,
            sets: ran.sets.into_iter().map(|one| self.question(one)).collect::<Result<_>>()?,
            shared: ran.shared,
            replaced: ran
                .replaced
                .into_iter()
                .map(|(one, before, after)| Ok((self.question(one)?, before, after)))
                .collect::<Result<_>>()?,
            added: ran
                .added
                .into_iter()
                .map(|(one, answer)| Ok((self.question(one)?, answer)))
                .collect::<Result<_>>()?,
            complete: ran.complete,
            observed_by: ran.observed_by,
            took_ms: ran.took_ms,
            read: ran.read,
            said_at: ran.said_at,
        })
    }

    pub(crate) fn given(&self, given: Given<Named>) -> Result<Given> {
        let all = |questions: Vec<Named>| questions.into_iter().map(|one| self.question(one)).collect::<Result<_>>();
        Ok(match given {
            Given::Answer(answer) => Given::Answer(answer),
            Given::First { first } => Given::First { first: all(first)? },
            Given::Full(full) => Given::Full(Full {
                answer: full.answer,
                text: full.text,
                value: full.value,
                file: full.file,
                by_asker: full.by_asker,
                rests_on: all(full.rests_on)?,
                complete: full.complete,
            }),
        })
    }

    pub(crate) fn fact(&self, (question, given): (Named, Given<Named>)) -> Result<(Question, Given)> {
        Ok((self.question(question)?, self.given(given)?))
    }
}

/// How long a program may take to say which plug-in it is, from its start: two minutes, or the seconds that
/// `INCREMENTAL_GREETING_S` says. A plug-in that loads its project first takes seconds; one that never says it would hold
/// the run for good.
pub fn greeting_limit() -> Duration {
    let named = std::env::var("INCREMENTAL_GREETING_S").ok().and_then(|seconds| seconds.parse().ok());
    Duration::from_secs(named.unwrap_or(120))
}

/// What happens with the program that a plug-in names outside ([`Reply::Plugin::outside`]).
#[derive(Default)]
pub enum Outside {
    /// It is started in this way, and nobody watches it.
    By(Box<dyn Start>),
    /// There is none. Nobody needs to hear that, as it costs nothing or is what somebody asked for.
    #[default]
    None,
    /// There is none, and this is why.
    Not(String),
}

/// The program that the plug-in named outside, while it is there.
struct Outsider {
    /// The name of its file. The directories before it and its arguments can be others in each run, as the path of a socket is.
    name: String,
    process: Box<dyn Started>,
    /// Its input, on which nothing comes. It ends when this process is gone.
    _to: Box<dyn Write>,
}

impl Outsider {
    fn start(starter: &mut dyn Start, command: &[String], root: &Path) -> Result<Self> {
        let words: Vec<OsString> = command.iter().map(OsString::from).collect();
        let mut process = starter.start(&words, root)?;
        let (to, mut from) = process.pipes().ok_or_else(|| Error::new("it has no input or no output"))?;
        // What it prints is for the person who runs this, as what it writes to its errors is.
        let hands_on = move || std::io::copy(&mut from, &mut std::io::stderr());
        std::thread::Builder::new().spawn(hands_on).on("the thread that reads its output")?;
        let name = Path::new(&command[0]).file_name().map_or(command[0].clone(), |name| name.display().to_string());
        Ok(Self { name, process, _to: to })
    }

    /// What each record of the run says: nobody saw what this program did.
    fn accepted(&self) -> Asked {
        let what = format!("{PLUG_IN}: what its program outside did ({})", self.name);
        Asked::Got(Question::Accepted(what), Answer::Found(ACCEPTED.to_owned()))
    }
}

impl Drop for Outsider {
    fn drop(&mut self) {
        self.process.kill();
    }
}

/// A plug-in that is a program.
pub struct Program {
    command: Vec<OsString>,
    root: PathBuf,
    starter: Box<dyn Start>,
    process: Box<dyn Started>,
    to: Option<BufWriter<Box<dyn Write>>>,
    from: Receiver<Result<Reply>>,
    events: VecDeque<Event>,
    open: HashMap<u64, HashSet<String>>,
    said: Names,
    sent: Option<HashMap<Question, usize>>,
    name: String,
    version: String,
    takes: usize,
    taken: bool,
    askers: bool,
    places: BTreeMap<String, String>,
    outside: Outside,
    outsider: Option<Outsider>,
    load: Option<Load>,
    abilities: Vec<Ability>,
    ended: u64,
    /// When this process of the program started, and how many processes of it started: its first line has to come within
    /// [`greeting_limit`] of its start.
    launched: Instant,
    /// When this process started, by the system clock.
    launched_at: SystemTime,
    starts: u32,
    /// Where the thread that reads its lines takes the times of each `ran` line.
    clock: Arc<Mutex<Option<Clock>>>,
}

impl Program {
    /// Starts the program in `root`, with all variables that this process has, and waits for its first line. Nobody watches
    /// what it does.
    pub fn start(command: Vec<OsString>, root: PathBuf) -> Result<Self> {
        Self::start_with(Box::new(Plain::default()), command, root)
    }

    /// The same, started in this way.
    pub fn start_with(starter: Box<dyn Start>, command: Vec<OsString>, root: PathBuf) -> Result<Self> {
        Self::start_beside(starter, Outside::None, command, root)
    }

    /// The same, and this is what happens with a program that it names outside.
    pub fn start_beside(
        starter: Box<dyn Start>,
        outside: Outside,
        command: Vec<OsString>,
        root: PathBuf,
    ) -> Result<Self> {
        let began = Instant::now();
        let mut plugin = Self::launch(starter, command, root)?;
        plugin.outside = outside;
        let greeting = profile::clock_ns();
        plugin.greet()?;
        profile::note("greeting_ns", profile::clock_ns() - greeting);
        profile::event("plug-in started", 0, began.elapsed());
        Ok(plugin)
    }

    /// Starts the program in this way, and does not wait for its first line: that comes when it is first asked something
    /// ([`Program::greet`]). A load program starts so, beside the plug-in.
    pub fn launch(mut starter: Box<dyn Start>, command: Vec<OsString>, root: PathBuf) -> Result<Self> {
        if command.is_empty() {
            return Err(Error::new("its command is empty"));
        }
        let clock = Arc::new(Mutex::new(None));
        let (launched, launched_at) = (Instant::now(), SystemTime::now());
        let (process, to, from) = spawn(&mut *starter, &command, &root, &clock)?;
        let name = command[0].display().to_string();
        Ok(Self {
            command,
            root,
            starter,
            process,
            to: Some(to),
            from,
            events: VecDeque::new(),
            open: HashMap::new(),
            said: Names::default(),
            sent: None,
            name,
            version: String::new(),
            takes: 1,
            taken: false,
            askers: false,
            places: BTreeMap::new(),
            outside: Outside::None,
            outsider: None,
            ended: 0,
            load: None,
            abilities: Vec::new(),
            launched,
            launched_at,
            starts: 1,
            clock,
        })
    }

    /// Lets the program end, and gives how it failed, if it did, with what the recorder saw it and all that it started use
    /// where it was watched ([`Started::whole`]). Such a program marks no unit. Nothing is missing about a path of
    /// `leaves_out` or below it.
    pub fn end_seen(mut self, leaves_out: &[String]) -> Result<(Option<String>, Option<Seen>)> {
        self.to = None;
        let failed = self.process.wait()?;
        // Without a slash at its end, which would be a part of the name.
        let parts: Vec<PathBuf> = leaves_out.iter().map(|path| self.root.join(path).components().collect()).collect();
        Ok((failed, self.process.whole(&parts)))
    }

    /// Takes the first line of the program, which says which plug-in it is. Where it does not come within
    /// [`greeting_limit`] of the start of this process, the process is ended, and the error names it and which start it was.
    pub fn greet(&mut self) -> Result<()> {
        let limit = greeting_limit();
        let Some(first) = self.next(Some(self.launched + limit))? else {
            self.process.kill();
            let start = match self.starts {
                1 => "first".to_owned(),
                2 => "second".to_owned(),
                n => format!("{n}th"),
            };
            let within = limit.as_secs();
            return Err(
                self.wrong(&format!("it did not say which plug-in it is within {within} s of its {start} start"))
            );
        };
        match first {
            Reply::Plugin {
                speaks: SPEAKS,
                name,
                version,
                takes,
                taken,
                numbers,
                askers,
                places,
                hears,
                load,
                outside,
                abilities,
            } => {
                (self.name, self.version, self.takes, self.askers) = (name, version, takes.max(1), askers);
                self.taken = taken;
                let mut named = Places::new(self.root.clone());
                named.name(places.clone())?;
                self.process.greeted(named.locations(), hears);
                (self.places, self.load, self.abilities) = (places, load, abilities);
                self.sent = numbers.then(HashMap::new);
                self.begin_outside(&outside)
            }
            Reply::Plugin { speaks, .. } => {
                Err(self.wrong(&format!("it speaks version {speaks} of the messages, and the engine speaks {SPEAKS}")))
            }
            _ => Err(self.wrong("its first line does not say which plug-in it is")),
        }
    }

    /// Starts the program that the plug-in named outside, where there is to be one, and tells the plug-in whether it is there.
    fn begin_outside(&mut self, command: &[String]) -> Result<()> {
        let Some(program) = command.first() else { return Ok(()) };
        let why = match &mut self.outside {
            Outside::None => None,
            Outside::Not(why) => Some(why.clone()),
            Outside::By(starter) => match Outsider::start(&mut **starter, command, &self.root) {
                Ok(outsider) => {
                    self.outsider = Some(outsider);
                    None
                }
                Err(error) => Some(error.to_string()),
            },
        };
        if let Some(why) = why {
            crate::aside::tell(&format!(
                "plug-in {}: {program} was to do a part of the work where nobody records it, and was not started: {why}. The \
                 results are the same, but the plug-in does that part under the recorder now, which takes longer.",
                self.name
            ));
        }
        self.ask(&Request::Outside(self.outsider.is_some()))
    }

    /// Its load program, where its first line names one ([`Reply::Plugin::load`]).
    pub fn load(&self) -> Option<&Load> {
        self.load.as_ref()
    }

    /// What the program itself used, and counts for no unit ([`Started::beside`]).
    pub fn beside(&mut self) -> Vec<(Question, Answer)> {
        self.process.beside()
    }

    /// Lets the program end, and says if it failed.
    pub fn end(mut self) -> Result<()> {
        let _span = Span::new(Class::End);
        self.to = None;
        match self.process.wait()? {
            None => Ok(()),
            Some(how) => Err(self.wrong(&format!("it ended with {how}"))),
        }
    }

    fn wrong(&self, what: &str) -> Error {
        Error::new(format!("plug-in {}: {what}", self.name))
    }

    fn next(&mut self, until: Option<Instant>) -> Result<Option<Reply>> {
        let span = Span::new(Class::Plugin);
        let said = match until {
            None => self.from.recv().map_err(|_| RecvTimeoutError::Disconnected),
            Some(until) => self.from.recv_timeout(until.saturating_duration_since(Instant::now())),
        };
        drop(span);
        match said {
            Ok(Ok(Reply::Failed(why))) => Err(self.wrong(&why)),
            Ok(Ok(reply)) => Ok(Some(reply)),
            Ok(Err(error)) => Err(self.wrong(&error.to_string())),
            Err(RecvTimeoutError::Timeout) => Ok(None),
            Err(RecvTimeoutError::Disconnected) => Err(self.wrong("it ended before it had answered")),
        }
    }

    /// Takes a reply that belongs to the units that run. Gives back one that does not.
    fn take(&mut self, reply: Reply) -> Result<Option<Reply>> {
        let event = match reply {
            Reply::Names(mut names) => {
                self.said.0.append(&mut names);
                return Ok(None);
            }
            Reply::Facts(facts) => Event::Facts(self.said.asked(facts)?),
            Reply::Shared { name, asked } => Event::Shared(name, self.said.asked(asked)?),
            Reply::Ran(ran) => {
                if !self.open.values_mut().any(|units| units.remove(&ran.unit)) {
                    return Err(self.wrong(&format!("it says that {} ended, which does not run", ran.unit)));
                }
                self.ended += 1;
                let ran = self.said.ran(*ran)?;
                self.watched(ran)
            }
            Reply::Done(id) => match self.open.remove(&id) {
                None => return Err(self.wrong(&format!("no request that is open has the number {id}"))),
                Some(units) if units.is_empty() => Event::Done(id),
                Some(units) => {
                    let units: Vec<String> = units.into_iter().collect();
                    return Err(self.wrong(&format!("it did not say how these ended: {}", units.join(", "))));
                }
            },
            other => return Ok(Some(other)),
        };
        self.events.push_back(event);
        Ok(None)
    }

    fn watched(&mut self, ran: Ran) -> Event {
        let mut event = watched(&mut *self.process, &self.root, &self.places, &mut self.events, ran);
        if let Some(outsider) = &self.outsider {
            match &mut event {
                Event::Ran(ran) => ran.asked.push(outsider.accepted()),
                Event::Watched(_, own, _) => own.push(outsider.accepted()),
                _ => {}
            }
        }
        event
    }

    fn ask(&mut self, request: &Request) -> Result<()> {
        let _span = Span::new(Class::Text);
        let name = &self.name;
        let to = self.to.as_mut().ok_or_else(|| Error::new(format!("plug-in {name}: it was told to end")))?;
        serde_json::to_writer(&mut *to, request).on(format_args!("plug-in {name}"))?;
        to.write_all(b"\n").and_then(|()| to.flush()).on(format_args!("plug-in {name}"))
    }

    /// Asks this, which has so many questions. `new` holds those of them that get their numbers now.
    fn answers(&mut self, new: Vec<Question>, request: &Request, count: usize) -> Result<Vec<Given>> {
        match self.reply(new, request, count)? {
            Reply::Answers(answers) if answers.len() == count => {
                answers.into_iter().map(|given| self.said.given(given)).collect()
            }
            Reply::Answers(answers) => {
                Err(self.wrong(&format!("it gave {} answers to {count} questions", answers.len())))
            }
            _ => Err(self.wrong("it did not answer `answer` with `answers`")),
        }
    }

    /// Asks this, and gives the first reply that belongs to no unit that runs.
    fn reply(&mut self, new: Vec<Question>, request: &Request, count: usize) -> Result<Reply> {
        if !new.is_empty() {
            self.ask(&Request::Names(new))?;
        }
        while let Ok(said) = self.from.try_recv() {
            let said = said.map_err(|error| self.wrong(&error.to_string()))?;
            if self.take(said)?.is_some() {
                return Err(self.wrong("it said something that nobody asked"));
            }
        }
        self.ask(request)?;
        let began = Instant::now();
        loop {
            let Some(reply) = self.next(None)? else { continue };
            if let Some(reply) = self.take(reply)? {
                profile::event("answer", count, began.elapsed());
                profile::event_at("answered");
                return Ok(reply);
            }
        }
    }

    fn named(sent: &mut Option<HashMap<Question, usize>>, new: &mut Vec<Question>, question: Question) -> Named {
        let Some(sent) = sent else { return Named::Full(question) };
        if let Some(number) = sent.get(&question) {
            return Named::Number(*number);
        }
        let number = sent.len();
        new.push(question.clone());
        sent.insert(question, number);
        Named::Number(number)
    }
}

impl Plugin for Program {
    fn name(&self) -> &str {
        &self.name
    }

    fn version(&self) -> &str {
        &self.version
    }

    fn takes(&self) -> usize {
        self.takes
    }

    fn abilities(&self) -> Vec<Ability> {
        self.abilities.clone()
    }

    fn places(&self) -> BTreeMap<String, String> {
        self.places.clone()
    }

    fn ended(&self) -> u64 {
        self.ended
    }

    fn reads_from(&self) -> Option<(Instant, SystemTime)> {
        self.load.as_ref().map(|_| (self.launched, self.launched_at))
    }

    fn answer(&mut self, asker: Option<&str>, questions: Vec<Question>, values: Vec<Handed>) -> Result<Vec<Given>> {
        let count = questions.len();
        let mut new = Vec::new();
        let mut named = |question| Self::named(&mut self.sent, &mut new, question);
        let questions = questions.into_iter().map(&mut named).collect();
        let values = values.into_iter().map(|one| {
            let question = named(one.question);
            Handed { question, value: one.value, file: one.file }
        });
        let values = values.collect();
        self.answers(new, &Request::Answer { asker: asker.map(str::to_owned), questions, values }, count)
    }

    fn answer_many(&mut self, asks: Vec<Asker>) -> Result<Vec<Vec<Given>>> {
        if !self.askers {
            return asks.into_iter().map(|one| self.answer(Some(&one.asker), one.questions, Vec::new())).collect();
        }
        let counts: Vec<usize> = asks.iter().map(|one| one.questions.len()).collect();
        let mut new = Vec::new();
        let mut named = |question| Self::named(&mut self.sent, &mut new, question);
        let asks = asks.into_iter().map(|one| {
            let questions = one.questions.into_iter().map(&mut named).collect();
            Asker { asker: one.asker, questions }
        });
        let asks = asks.collect();
        let mut given = self.answers(new, &Request::AnswerMany(asks), counts.iter().sum())?.into_iter();
        Ok(counts.into_iter().map(|count| given.by_ref().take(count).collect()).collect())
    }

    fn differs(&mut self, two: Vec<Two>) -> Result<Vec<Option<Vec<Group>>>> {
        let count = two.len();
        let mut new = Vec::new();
        let mut named = |question| Self::named(&mut self.sent, &mut new, question);
        let two = two.into_iter().map(|one| Two { question: named(one.question), then: one.then, now: one.now });
        let two = two.collect();
        match self.reply(new, &Request::Differs(two), count)? {
            Reply::Differs(all) if all.len() == count => Ok(all),
            Reply::Differs(all) => {
                Err(self.wrong(&format!("it said of {} answers where they differ, and {count} were asked", all.len())))
            }
            _ => Err(self.wrong("it did not answer `differs` with `differs`")),
        }
    }

    fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
        self.open.insert(id, units.iter().map(|unit| unit.unit.clone()).collect());
        self.ask(&Request::Run { id, units })
    }

    fn taken(&mut self, requests: &[u64]) -> Result<()> {
        // One that was told to end needs no such line.
        if !self.taken || self.to.is_none() {
            return Ok(());
        }
        requests.iter().try_for_each(|id| self.ask(&Request::Taken(*id)))
    }

    fn event(&mut self, until: Option<Instant>) -> Result<Option<Event>> {
        loop {
            if let Some(event) = self.events.pop_front() {
                return Ok(Some(event));
            }
            let Some(reply) = self.next(until)? else { return Ok(None) };
            if self.take(reply)?.is_some() {
                return Err(self.wrong("this reply belongs to no request that is open"));
            }
        }
    }

    fn restart(&mut self) -> Result<()> {
        self.process.kill();
        self.outsider = None;
        let (launched, launched_at) = (Instant::now(), SystemTime::now());
        let (process, to, from) = spawn(&mut *self.starter, &self.command, &self.root, &self.clock)?;
        (self.process, self.to, self.from) = (process, Some(to), from);
        (self.launched, self.launched_at, self.starts) = (launched, launched_at, self.starts + 1);
        (self.events, self.open, self.said) = (VecDeque::new(), HashMap::new(), Names::default());
        let before = (self.name.clone(), self.version.clone(), self.places.clone());
        self.greet()?;
        if before == (self.name.clone(), self.version.clone(), self.places.clone()) {
            Ok(())
        } else {
            Err(self.wrong("it is another version than when it started first, or its places are elsewhere"))
        }
    }

    fn clock(&mut self, clock: &Clock) {
        *self.clock.lock().unwrap_or_else(PoisonError::into_inner) = Some(clock.clone());
    }
}

/// A program that runs, what goes to it, and what it says.
type Running = (Box<dyn Started>, BufWriter<Box<dyn Write>>, Receiver<Result<Reply>>);

fn spawn(
    starter: &mut dyn Start,
    command: &[OsString],
    root: &Path,
    clock: &Arc<Mutex<Option<Clock>>>,
) -> Result<Running> {
    let [program, ..] = command else {
        return Err(Error::new("no plug-in is given: put its command after --"));
    };
    let mut process = starter.start(command, root).on(format_args!("the plug-in {}", program.display()))?;
    let (to, from) = process.pipes().ok_or_else(|| Error::new("the plug-in has no input or no output"))?;
    let ran: fn(&mut Reply) -> Option<&mut Ran<Named>> =
        |reply| if let Reply::Ran(ran) = reply { Some(&mut **ran) } else { None };
    Ok((process, BufWriter::new(to), read_lines(from, Arc::clone(clock), ran)))
}

/// Adds what the engine saw of a unit that ended, if it watched.
pub fn watched(
    process: &mut dyn Started,
    root: &Path,
    places: &BTreeMap<String, String>,
    events: &mut VecDeque<Event>,
    mut ran: Ran,
) -> Event {
    let whole = |path: &String| root.join(path).components().collect::<PathBuf>();
    let named: Vec<String> = ran.parts.iter().map(|part| part.files.join(", ")).collect();
    // Where the unit looked at what says that its memory can have given the result of work that nobody saw, all counts that the
    // memory had. For what it did not have, the unit did the work itself.
    for part in ran.parts.iter_mut().filter(|part| !part.unless.is_empty()) {
        let shown: Vec<PathBuf> = part.unless.iter().map(whole).collect();
        if process.looked_at(&ran.unit, &shown) {
            let files: Vec<PathBuf> = part.files.iter().map(whole).collect();
            part.files = process.missed(&ran.unit, &files, &shown);
        }
    }
    // Of a part of the start only those files go out that its program used for nothing else, or that the plug-in can say the
    // bytes of.
    for part in ran.parts.iter_mut().filter(|part| part.start) {
        let files: Vec<PathBuf> = part.files.iter().map(|path| root.join(path)).collect();
        part.files = process.at_start(&ran.unit, &files);
        if !part.after.is_empty() {
            let mut used_again = process.unchanged(&ran.unit, &files);
            used_again.retain(|path| !part.files.contains(path));
            if !used_again.is_empty() {
                part.files.extend(used_again);
                part.asked.append(&mut part.after);
            }
        }
    }
    // The memory of some programs goes out only where no other one used it. What the record then does not have can't say
    // which program it was.
    let left_out: Vec<PathBuf> = ran.parts.iter().flat_map(|part| &part.files).map(whole).collect();
    let has_bytes = |program: &PathBuf| {
        let real = program.canonicalize().unwrap_or_else(|_| program.clone());
        !left_out.iter().any(|at| program.starts_with(at) || real.starts_with(at))
    };
    let mut answers_for: Vec<String> = Vec::new();
    for (part, named) in ran.parts.iter_mut().zip(named).filter(|(part, _)| !part.by.is_empty()) {
        let files: Vec<PathBuf> = part.files.iter().map(whole).collect();
        let programs: Vec<PathBuf> = part.by.iter().map(whole).filter(has_bytes).collect();
        part.files = process.used_by(&ran.unit, &files, &programs);
        if !part.files.is_empty() {
            answers_for.push(format!("what {} used of {named}", part.by.join(", ")));
        }
    }
    // A unit for which no process did anything, such as one that only says which units there are. Its record says that
    // the plug-in vouches. Where a process marked it, what was seen counts, whatever the plug-in says.
    if matches!(ran.observed_by, Some(Observer::PlugIn | Observer::User)) && !process.is_marked(&ran.unit) {
        return Event::Ran(ran);
    }
    let made = |output: &Output| match output {
        Output::Path(path) => {
            let place = places.get(&path.place).map_or("", String::as_str);
            Some(root.join(place).join(&path.path))
        }
        Output::Text(_) => None,
    };
    let made: Vec<PathBuf> = ran.outputs.values().filter_map(made).collect();
    let parts: Vec<PathBuf> = ran.parts.iter().flat_map(|part| &part.files).map(|path| root.join(path)).collect();
    let Some(seen) = process.seen(&ran.unit, &made, &parts) else { return Event::Ran(ran) };
    // The recorder says that the work named a path below a place by its whole path; the engine says where the place is.
    let asked = |used: Vec<(Question, Answer)>| {
        used.into_iter().map(|(question, answer)| match question {
            Question::Place(_) => Asked::Alone(question),
            _ => Asked::Got(question, answer),
        })
    };
    events.push_back(Event::Stamps(seen.stamps));
    for (name, used) in seen.lists {
        events.push_back(Event::Shared(name, asked(used).collect()));
    }
    let mut own: Vec<Asked> = asked(seen.own).collect();
    ran.complete = match (ran.complete, seen.missing) {
        // The plug-in knows of something that nobody can see.
        (Complete::No(why), _) => Complete::No(why),
        (_, Some(why)) => Complete::No(why.into()),
        (_, None) => Complete::Yes,
    };
    // What was not seen can be another program that used the same files.
    if matches!(ran.complete, Complete::No(_)) {
        ran.parts.iter_mut().filter(|part| !part.by.is_empty()).for_each(|part| part.files.clear());
        answers_for.clear();
    }
    ran.shared.extend(seen.names);
    // The recorder names a file by its path from the root.
    for file in ran.parts.iter_mut().flat_map(|part| &mut part.files) {
        if let Some(below) = Path::new(&*file).strip_prefix(root).ok().and_then(Path::to_str) {
            *file = below.to_owned();
        }
    }
    // For a file the questions beside it stand. For all below a directory only the word of the plug-in does, so the
    // client has to accept that, and the record says it. What is gone by now can have been a directory.
    let alone = ran.parts.iter().filter(|part| part.by.is_empty());
    let dirs = alone.flat_map(|part| &part.files).filter(|path| !root.join(path).is_file());
    answers_for.extend(dirs.map(|path| format!("all below {path}")));
    for what in answers_for {
        let what = Question::Accepted(format!("{PLUG_IN}: it answers for {what}"));
        own.push(Asked::Got(what, Answer::Found(ACCEPTED.to_owned())));
    }
    if ran.observed_by == Some(Observer::Engine) { Event::Ran(ran) } else { Event::Watched(ran, own, seen.moved) }
}

/// Notes how long a line took to read, on the thread that reads while the engine waits (trial).
struct Reading(u64);

impl Drop for Reading {
    fn drop(&mut self) {
        profile::note("text_read_ns", profile::clock_ns() - self.0);
    }
}

/// Reads the lines of a program in a thread of its own, each as a message. A `ran` line gets the times of the file systems
/// of its outputs when it comes ([`Ran::said_at`]), and not when the engine takes it: an output can change in between. Where the system
/// gives no more threads, the one message is that.
pub(crate) fn read_lines<T: DeserializeOwned + Send + 'static>(
    from: impl Read + Send + 'static,
    clock: Arc<Mutex<Option<Clock>>>,
    ran: fn(&mut T) -> Option<&mut Ran<Named>>,
) -> Receiver<Result<T>> {
    let (say, said) = channel();
    let refused = say.clone();
    let reads = move || {
        for line in BufReader::new(from).split(b'\n') {
            let mut one = line.on("its output").and_then(|line| {
                let _reading = Reading(profile::clock_ns());
                serde_json::from_slice(&line).map_err(|error| {
                    let start = String::from_utf8_lossy(&line[..line.len().min(200)]).into_owned();
                    Error::new(format!("this line is no reply ({error}): {start}"))
                })
            });
            if let Ok(Some(ran)) = one.as_mut().map(ran)
                && let Some(clock) = clock.lock().unwrap_or_else(PoisonError::into_inner).as_ref()
            {
                // A number is known to who takes the line. Most files lie where the root is.
                let file = |named: &Named| match named {
                    Named::Full(question) => question.file(),
                    Named::Number(_) => Some(String::new()),
                };
                ran.said_at = Some(clock.take(&ran.wrote_where(file)));
            }
            if say.send(one).is_err() {
                return;
            }
        }
    };
    if let Err(error) = std::thread::Builder::new().spawn(reads).on("the thread that reads its output") {
        let _ = refused.send(Err(error));
    }
    said
}

impl Drop for Program {
    fn drop(&mut self) {
        if self.to.is_some() {
            self.process.kill();
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::place::Places;
    use std::os::unix::net::UnixStream;

    /// A unit wrote its output and its `ran` line. The line waits for the engine, which is busy, and somebody edits the output
    /// in that time. The edit has the time of the line or a later one; what the unit wrote before the plug-in waited has none.
    #[test]
    fn a_ran_line_has_the_time_when_it_came() {
        let dir = std::env::temp_dir().join(format!("incremental-lines-{}", std::process::id()));
        std::fs::create_dir_all(dir.join("store")).unwrap();
        let out = dir.join("out");
        std::fs::write(&out, "made").unwrap();
        crate::clock::settle(std::slice::from_ref(&out));
        let (mut to, from) = UnixStream::pair().unwrap();
        let ran: fn(&mut Reply) -> Option<&mut Ran<Named>> =
            |reply| if let Reply::Ran(ran) = reply { Some(&mut **ran) } else { None };
        let clock = Clock::new(dir.join("store"), Places::new(dir.clone()));
        let lines = read_lines(from, Arc::new(Mutex::new(Some(clock))), ran);
        writeln!(to, r#"{{"ran": {{"unit": "u", "ended": "done", "outputs": {{"o": {{"path": "out"}}}}}}}}"#).unwrap();
        let Ok(Reply::Ran(said)) = lines.recv().unwrap() else { panic!("no ran line") };
        let said = said.said_at.expect("the times when it came");
        let before = said.changed(&out);
        std::fs::write(&out, "edited").unwrap();
        let after = said.changed(&out);
        std::fs::remove_dir_all(&dir).unwrap();
        assert_eq!(before, None);
        assert!(after.is_some());
    }

    /// What was started and ended in turn, and what the plug-in was told. The one that is outside belongs to one start of the plug-in.
    #[test]
    fn a_plug_in_that_starts_again_gets_another_program_outside_once_the_first_one_has_ended() {
        use std::{cell::RefCell, rc::Rc};
        type Log = Rc<RefCell<Vec<String>>>;
        struct Starts(&'static str, Log);
        struct Is(&'static str, Log, Option<UnixStream>, UnixStream);
        impl Start for Starts {
            fn start(&mut self, command: &[OsString], _: &Path) -> Result<Box<dyn Started>> {
                self.1.borrow_mut().push(format!("starts {}", self.0));
                let (mut its, ours) = UnixStream::pair().unwrap();
                if self.0 == "plug-in" {
                    let hello = r#""name": "says", "version": "1", "outside": ["/some/where/builds", "/a/socket"]"#;
                    writeln!(its, r#"{{"plugin": {{"speaks": {SPEAKS}, {hello}}}}}"#).unwrap();
                } else {
                    assert_eq!(command, ["/some/where/builds", "/a/socket"]);
                }
                Ok(Box::new(Is(self.0, self.1.clone(), Some(ours), its)))
            }
        }
        impl Started for Is {
            fn pipes(&mut self) -> Option<crate::start::Pipes> {
                let ours = self.2.take()?;
                Some((Box::new(ours.try_clone().unwrap()), Box::new(ours)))
            }
            fn is_marked(&mut self, _: &str) -> bool {
                false
            }
            fn seen(&mut self, _: &str, _: &[PathBuf], _: &[PathBuf]) -> Option<Seen> {
                None
            }
            fn beside(&mut self) -> Vec<(Question, Answer)> {
                Vec::new()
            }
            fn kill(&mut self) {
                let mut told = String::new();
                if self.0 == "plug-in" {
                    BufReader::new(&self.3).read_line(&mut told).unwrap();
                }
                let _ = self.3.shutdown(std::net::Shutdown::Both);
                self.1.borrow_mut().push(format!("ends {} {}", self.0, told.trim()));
            }
            fn wait(&mut self) -> Result<Option<String>> {
                Ok(None)
            }
        }
        let log = Log::default();
        let outside = Outside::By(Box::new(Starts("outside", log.clone())));
        let starter = Box::new(Starts("plug-in", log.clone()));
        let mut plugin = Program::start_beside(starter, outside, vec!["says".into()], std::env::temp_dir()).unwrap();
        plugin.restart().unwrap();
        drop(plugin);
        let once = ["starts plug-in", "starts outside", r#"ends plug-in {"outside":true}"#, "ends outside "];
        assert_eq!(*log.borrow(), [once, once].concat());
    }
}
