//! The general recorder: it starts a process, watches every system call that can bring something in, and says what that
//! process and its children used, as questions that the engine answers itself.
//!
//! It knows no language. A process that does one unit of work at a time says where a unit begins and ends by looking at a
//! path that the engine gave it ([`Settings::mark`]); what it and its children used in between is that unit's, and the rest
//! is shared.
//!
//! What no record of this recorder holds is in [`NEVER_SEEN`]. Everything else that it could not see is a gap, and a gap
//! that nobody accepted makes the record incomplete.

#![deny(missing_docs)]
#![allow(non_upper_case_globals)] // libc names the call numbers so

pub mod accept;
pub mod answer;
mod cache;
mod child;
mod ends;
mod filter;
mod guard;
mod keeper;
mod looks;
mod mem;
mod name;
mod net;
mod notify;
mod own;
mod races;
mod span;
mod trace;
mod world;

use std::ffi::OsString;
use std::io::Result;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::Ordering::Relaxed;

pub use span::Mark;
use world::World;

/// What no record of this recorder holds, whatever the work did. Every record repeats it, so that "nothing is missing" is
/// never read as more than it says.
pub const NEVER_SEEN: &[&str] = &[
    "the clock",
    "random numbers",
    "the processor's own answers (cpuid, rdtsc)",
    "the order in which threads and processes ran",
    "a right of a path that the work did not need: its other permission bits are never compared",
    "the owner of a path, also where only an owner may do a thing, as to change its mode or its times, or to take it out of \
     a directory such as /tmp",
    "the number, the names, the holes and the flags of a file, and whether two names are one file",
    "the time of a file whose content is the same, the time of a directory, and the size of a file that may not be read",
    "the order in which a directory gives its names",
    "who connects to a port that the work opens, and whether a port was free",
    "how much time and memory the work used",
    "the load, the free memory and the number of processes, which come with the total memory",
    "which processors the work may use, beside how many",
    "how much space is free in a file system, where that was asked through an open file (`fstatfs`)",
    "how wide the terminal is",
    "a signal from outside, and what inotify tells of the files of others",
    "a change by somebody else during the run that was taken back before anybody asked again, or that was made through a \
     shared mapping",
    "what an earlier unit left in the memory, in an open file or in a helper of the process that does this one, and what two \
     units hand each other over a pipe",
    "what was in a file before the unit wrote its own result there",
    "where the root is: a path below it is named from there",
    "which file system is mounted at a path below /proc or /sys",
    "an extended attribute of a file that had none",
    "a question about the network other than for its interfaces, sent over netlink with `write` or with `send` and no \
     address",
    "which of the given variables were read, so every given variable counts",
];

/// The gap that a client accepts where the first process is not the work but the program that hands it out. Then what other
/// processes do outside the units counts only for the units of their own family (`src/span.rs`), such as what they read to
/// find out which units there are. What such a process hands to the one that does a unit, as an argument, a variable or over
/// a pipe, is the client's to answer for, and each record says so.
pub const PLUG_IN: &str = "plug-in";

/// The variable in which the work is told where its marks are.
pub const MARK: &str = "INCREMENTAL_MARK";

/// Something that the engine can look up today. The names are the engine's own questions.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, serde::Serialize, serde::Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Ask {
    /// The content of a file, and whether it may be run. For what is no regular file, what is there.
    File(String),
    /// Where a symbolic link points, or that the path is no link.
    Link(String),
    /// The names in a directory with what each is, without the names that the work itself made there.
    Dir(String, Vec<String>),
    /// The names in a directory without these, and none where nothing is there: what others have put beside the work's own.
    Others(String, Vec<String>),
    /// Whether this may be done with what is at a path: one of the names in [`answer::RIGHTS`].
    May(String, String),
    /// An environment variable.
    Variable(String),
    /// A fact of the machine: one of [`answer::HOST`], or whether it has an address ([`answer::address`]).
    Host(String),
    /// Where a place is, with the empty name for the root: the work named a path below it by a whole path, so a result of
    /// it holds in that checkout alone. The engine gives the answer.
    Place(String),
    /// Where the second is, as [`Ask::Place`]: the work started a program with the variable that has the first as its name,
    /// and its value says where that place is. Nobody sees who reads a variable. A client that hears it from the work leaves
    /// this out. It never has the value.
    Told(String, String),
}

/// What was found.
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash, serde::Serialize, serde::Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Got {
    /// The text that was found.
    Found(String),
    /// Nothing is there.
    Absent,
    /// It is not known, and never equals anything, so the unit runs.
    Unknown,
}

/// A question with the answer that the work got.
pub type Fact = (Ask, Got);

/// How to watch.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Default)]
pub enum Way {
    /// Seccomp user notification where the kernel has it, else `ptrace`.
    #[default]
    Either,
    /// Seccomp user notification: the kernel holds each call until the recorder has read it.
    Notify,
    /// `ptrace` with a seccomp filter: the only way under gVisor.
    Trace,
    /// Do not watch. Nothing can be kept; this is for measuring what the watching costs.
    None,
}

/// What the client has to say. Nothing here is about a language.
#[derive(Clone, Debug)]
pub struct Settings {
    /// The directory of the project. A path below it is recorded by its path from here, so that a record made in one
    /// sandbox holds in the next, whose number is another one.
    pub root: PathBuf,
    /// Where results are made. What a unit asked about a path below one of these, and then wrote there itself, is no
    /// input of that unit. A result that it reads and that another unit made is one, like any other file.
    pub results: Vec<PathBuf>,
    /// The variables that the work is given. Each counts for every unit of the process, because no recorder sees which of
    /// them were read. A variable that the process has and that is not named here is a gap.
    pub variables: Vec<String>,
    /// The gaps that the client accepts, and the facts of the machine that it does not want compared: by their kind
    /// (`host`), by the fact (`host: cpus`), or by the start of their text (`host: /work: how much space`). An accepted
    /// one does not make a record incomplete, and every record that has one names it. See also [`PLUG_IN`].
    pub accepted: Vec<String>,
    /// The path at which the work says where a unit begins and ends: it looks at `<mark>/begin/<unit>` and
    /// `<mark>/end/<unit>`, with the unit's name in the form of [`Mark::name`]. Nothing is ever there. For a third such look
    /// see [`Watched::at_start`].
    pub mark: Option<PathBuf>,
    /// How to watch.
    pub way: Way,
    /// How many threads serve the stops.
    pub threads: usize,
    /// A file with the digests of files whose stamp has not moved, from an earlier run.
    pub cache: Option<PathBuf>,
    /// The same from a client that keeps them itself, without the ` x` of a file that may be run.
    pub known: Arc<std::collections::HashMap<answer::Stamp, String>>,
    /// A planted fault: these calls pass the filter unseen, so that the recorder misses what they did. Only the controls
    /// of the tests give any, to show that a check of the record can fail at all.
    pub blind: Vec<i64>,
    /// Another planted fault: the tables of sockets are read from this directory and not from `/proc/<number>/net`.
    pub sockets: Option<PathBuf>,
    /// Whether a piped process writes its standard error into its output too, for a client that keeps the two as one log.
    pub errors_into_output: bool,
    /// Whether the work has the session of this process, with its terminal. Else it gets a session of its own, which has none, and
    /// what a piped one writes to its standard error comes out of [`Watched::errors`]. Then no terminal is in what it can see.
    pub terminal: bool,
    /// A file whose lock (`flock`) is held as long as anything of the work is there, also once this process was killed. So who takes
    /// that lock next finds nobody of the work at what it is about.
    pub lock: Option<Arc<std::fs::File>>,
}

impl Default for Settings {
    fn default() -> Self {
        Self {
            root: PathBuf::new(),
            results: Vec::new(),
            variables: Vec::new(),
            accepted: Vec::new(),
            mark: None,
            way: Way::Either,
            threads: 2,
            cache: None,
            known: Arc::default(),
            blind: Vec::new(),
            sockets: None,
            errors_into_output: false,
            terminal: true,
            lock: None,
        }
    }
}

/// A file that the recorder had to read, for a client that keeps the digests.
#[derive(Clone, Debug)]
pub struct Digest {
    /// Its path.
    pub path: PathBuf,
    /// The stamp that it had before the read and after it.
    pub stamp: answer::Stamp,
    /// Its mode.
    pub mode: u32,
    /// Its content, as the answer to [`Ask::File`].
    pub content: String,
}

/// What one unit, or one whole process, used.
#[derive(Clone, Debug, Default)]
pub struct Seen {
    /// What its own span used: between its begin mark and its end mark.
    pub asked: Vec<Fact>,
    /// The lists that belong to no unit alone, each one new since the last time: its name and its facts.
    pub shared: Vec<(String, Vec<Fact>)>,
    /// The names of every shared list that counts for this unit, those of earlier times included.
    pub names: Vec<String>,
    /// Why this record may not be used, each as a text. It is empty where nothing is missing.
    pub gaps: Vec<String>,
    /// The gaps that the client accepted and that this record has. They are named and not compared.
    pub accepted: std::collections::BTreeSet<String>,
    /// The units that ran beside this one and changed something that it looked at. It can have seen what it would not have seen
    /// alone, so its record may not be used either. No order counts: the next time the two must not run beside each other.
    pub raced: Vec<Raced>,
    /// The programs, each by the real path of its file, that learned where the root is: they asked for the current directory
    /// below it, named a path below it whole, or read it in what the kernel says of a process. Who starts a program with the
    /// root in a variable is one of them, and so is the program that got it. Each is why the record has [`Ask::Place`] or
    /// [`Ask::Told`] of the root; a client that knows what all of them do with the place can judge whether the results hold
    /// elsewhere. A program that nobody could tell is in it as an empty text.
    pub knows_root: std::collections::BTreeSet<String>,
}

/// Another unit that changed what this one looked at while both ran.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Raced {
    /// The first such place, as the unit's questions name it.
    pub path: String,
    /// The other one, by the name in its begin mark.
    pub unit: String,
}

impl Seen {
    /// Why the record of this unit may not be used, or `None` where nothing is missing. It names ten reasons at most, and among them
    /// those with whom it raced, so that a client that does not know [`Seen::raced`] keeps none of these units.
    pub fn missing(&self) -> Option<String> {
        const NAMED: usize = 10;
        let raced =
            self.raced.iter().map(|Raced { path, unit }| format!("raced: {path}: {unit} changed it beside this one"));
        let all: Vec<String> = self.gaps.iter().cloned().chain(raced).collect();
        let more = all.len().saturating_sub(NAMED);
        let named = all[..all.len() - more].join("; ");
        match (all.is_empty(), more) {
            (true, _) => None,
            (_, 0) => Some(named),
            _ => Some(format!("{named} (and {more} more)")),
        }
    }
}

/// Whether this kernel lets a recorder hold a call until it has read it. Where it does not, as under gVisor, the recorder
/// watches through `ptrace`.
pub fn can_notify() -> bool {
    notify::works()
}

/// A process that is watched.
pub struct Watched {
    world: Arc<World>,
    process: child::Child,
    way: Way,
    watching: Option<notify::Watching>,
    tracing: Option<std::thread::JoinHandle<(i32, bool)>>,
    ended: Option<i32>,
}

/// Starts a process under the recorder.
///
/// `command` is the program and its arguments, `dir` the directory to start it in, and `env` its whole environment. With
/// `piped`, [`Watched::pipes`] gives its input and its output; else it has those of this process.
///
/// It ends when this process ends, however that is, with all that it started. A process beside it sees to that, which is its parent.
pub fn start(
    command: &[OsString],
    dir: &Path,
    env: &[(String, OsString)],
    settings: &Settings,
    piped: bool,
) -> Result<Watched> {
    let way = match settings.way {
        Way::Either if notify::works() => Way::Notify,
        Way::Either => Way::Trace,
        way => way,
    };
    // The kernel uses its numbers again, and a client can keep the lists of several processes.
    static STARTED: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);
    let name = format!("watched process {}, list", STARTED.fetch_add(1, Relaxed));
    let world = Arc::new(World::new(settings.clone(), env, name));
    world.given(env);
    world.meets(dir.as_os_str().as_encoded_bytes());
    let stop = match way {
        Way::Notify => Some(filter::RET_USER_NOTIF),
        Way::Trace => Some(filter::RET_TRACE),
        Way::Either | Way::None => None,
    };
    let filter = || stop.map(|stop| filter::build(stop, &settings.blind));
    let watching = if way == Way::Notify {
        let _ = filter().map(|filter| world.guard.set(guard::Guard::new(filter)));
        Some(notify::Watching::new(settings.threads)?)
    } else {
        None
    };
    let Settings { errors_into_output, terminal, ref lock, .. } = *settings;
    let how = child::How { piped, errors_into_output, terminal, lock: lock.as_deref() };
    let mut process = child::start(command, dir, env, filter(), way == Way::Notify, how)?;
    // Until it is let go, it makes no call that stops.
    if let Some((watching, listener)) = watching.as_ref().zip(process.listener.take()) {
        watching.serve(listener, &world);
    }
    world.begins(process.pid, process.keeper.unwrap_or(-1));
    let tracing = if way == Way::Trace { Some(trace::watch(process.pid, world.clone())?) } else { None };
    world.inherited(piped);
    process.go()?;
    Ok(Watched { world, process, way, watching, tracing, ended: None })
}

/// A process that nobody watches. It starts and ends as one that is watched.
pub struct Unwatched {
    process: child::Child,
    ended: Option<i32>,
}

/// Starts a process with an input and an output of its own, and does not watch it. `terminal` and `lock` are as in [`Settings`].
///
/// It fails where nothing that may be started is at the place of the program, or in no directory of the `PATH` in `env`.
pub fn start_unwatched(
    command: &[OsString],
    dir: &Path,
    env: &[(OsString, OsString)],
    terminal: bool,
    lock: Option<&std::fs::File>,
) -> Result<Unwatched> {
    child::may_start(command, dir, env)?;
    let how = child::How { piped: true, errors_into_output: false, terminal, lock };
    let mut process = child::start(command, dir, env, None, false, how)?;
    process.go()?;
    Ok(Unwatched { process, ended: None })
}

impl Unwatched {
    /// Takes its input and its output ([`Watched::pipes`]).
    pub fn pipes(&mut self) -> Option<(std::fs::File, std::fs::File)> {
        self.process.pipes.take()
    }

    /// Takes what comes out of its standard error ([`Watched::errors`]).
    pub fn errors(&mut self) -> Option<std::fs::File> {
        self.process.errors.take()
    }

    /// Ends it and all that it started.
    pub fn kill(&mut self) {
        self.process.kill();
    }

    /// Asks it and all that it started to end, as [`Watched::interrupt`].
    pub fn interrupt(&mut self) {
        self.process.interrupt();
    }

    /// Waits for it to end, ends what it left running, and gives how it ended.
    pub fn wait(&mut self) -> i32 {
        if self.ended.is_none() {
            self.ended = Some(self.process.wait());
            self.process.kill();
        }
        self.ended.unwrap_or_default()
    }
}

impl Watched {
    /// Its process.
    pub fn pid(&self) -> i32 {
        self.process.pid
    }

    /// Takes the two pipes to the process: what is written to the first is its input, and what it writes comes out of the
    /// second. They can be taken once.
    pub fn pipes(&mut self) -> Option<(std::fs::File, std::fs::File)> {
        self.process.pipes.take()
    }

    /// Takes what comes out of its standard error, where it has a pipe of its own for that ([`Settings::terminal`]). It can be taken
    /// once.
    pub fn errors(&mut self) -> Option<std::fs::File> {
        self.process.errors.take()
    }

    /// What this unit used. The plug-in must have said that it ended, so that its end mark came before this. `results` are
    /// the paths that the unit was to make: what it asked about one of them before it wrote there is no input. For `parts`
    /// the client answers, with all that is below them: nothing about them is a gap.
    pub fn seen(&self, unit: &str, results: &[PathBuf], parts: &[PathBuf]) -> Seen {
        self.world.seen_of(Some(unit), results, parts)
    }

    /// Which of these files, with all below them, the program of a unit used only to start, each named as in the questions. A
    /// client that answers for those gives them to [`seen`](Self::seen) as `parts`.
    ///
    /// The program says that its start is over by a look at `<mark>/ready/<unit>` ([`Settings::mark`]) right before the unit's
    /// own code. That counts from the process that made the begin mark or from one below it, once in the life of a process.
    /// Where several units are open there it has to come for each of them, and the start was over at the first. A file that is
    /// used again after the look is none of these, whoever uses it and by which path. Nor is one that a process of the unit or
    /// of its family still held at the look, since a read of that does not stop: it had it open or mapped, a message that
    /// nobody has taken yet carried it, or a thread was just opening it. The program that such a process runs is not meant.
    /// Nor is one at which a unit beside this one changed anything, before the look or after it: the client answers for the file
    /// as it was made, and nobody can say which one the start got. Without the look there are none, and also where nobody could
    /// tell what was held.
    pub fn at_start(&self, unit: &str, files: &[PathBuf]) -> Vec<String> {
        self.world.at_start(unit, files)
    }

    /// What of these files, with all that is below them, only these programs used for this unit, each named as in the
    /// questions. A client that answers for that gives it to [`seen`](Self::seen) as `parts`, and has to ask this first.
    ///
    /// A program is a file, by its real path, and what it did is what each process did while the kernel ran that file. So a
    /// script is its interpreter, a process that was only forked is still the program that made it, and whoever starts a
    /// file uses it. A program whose bytes the record does not have is as any other, and so is one that nobody could tell.
    /// Where another program used a file, or used what one of these did there for the unit, that file is none of these.
    /// Nothing is where the client does not accept [`PLUG_IN`]. What a program reads from a file that another one opened
    /// and handed to it counts as a use by that other one.
    pub fn used_by(&self, unit: &str, files: &[PathBuf], programs: &[PathBuf]) -> Vec<String> {
        self.world.used_by(unit, files, programs)
    }

    /// Whether anything that counts for this unit looked at one of these paths: whichever program it was, whether or not
    /// something was there or the look failed, and also where the unit made that file itself. It is so too where nobody can
    /// tell: for a unit that nobody marked, where the client does not accept [`PLUG_IN`], and once [`seen`](Self::seen) was
    /// asked.
    pub fn looked_at(&self, unit: &str, files: &[PathBuf]) -> bool {
        self.world.looked_at(unit, files)
    }

    /// Those of these files that the program of this unit used as it started ([`at_start`](Self::at_start)), and that were one
    /// and the same file at each use after that too: with the same number on the disk, and neither its content nor anything
    /// else of it changed, by this unit or by one that ran beside it. Each is named as in the questions. A client can say of
    /// such a file what stands for its bytes. A directory is none of these, without the look that ends the start there are
    /// none, and there are none once the record of the unit is made.
    pub fn unchanged(&self, unit: &str, files: &[PathBuf]) -> Vec<String> {
        self.world.unchanged(unit, files)
    }

    /// Those of these files, with all that is below them, that were not there whenever anything that counts for this unit looked
    /// at them, each named as in the questions. A memory gave the unit nothing there, so the unit did that work itself. A path in
    /// `but` is none of these. Neither is one at which somebody else put something while the unit ran, since it can have looked
    /// there again, nor one at which a unit beside this one changed anything, before the look or after it. What the unit then
    /// made there itself does not matter. As with [`used_by`](Self::used_by), a client that answers for these gives them to
    /// [`seen`](Self::seen) as `parts`, and has to ask this first: once the record is made there are none.
    pub fn missed(&self, unit: &str, files: &[PathBuf], but: &[PathBuf]) -> Vec<String> {
        self.world.missed(unit, files, but)
    }

    /// Whether some process marked the begin of this unit.
    pub fn is_marked(&self, unit: &str) -> bool {
        self.world.is_marked(unit)
    }

    /// Takes the places beside the root, each by its name and a text that says where it is. [`Ask::Told`] is about these too
    /// from now on, also for what was started before.
    pub fn places(&self, named: Vec<(String, Vec<u8>)>) {
        self.world.places(named);
    }

    /// The files that it had to read since the last time that this was asked.
    pub fn read_now(&self) -> Vec<Digest> {
        self.world.read_now()
    }

    /// What was used outside the units by families of processes, where the client accepts [`PLUG_IN`]. A unit's record has
    /// only what its own family used of it. A value that such a process handed to a unit can come from any of these.
    pub fn beside(&self) -> Vec<Fact> {
        self.world.beside()
    }

    /// What belongs to no unit, for a process that marks nothing. The client answers for the paths in `parts` and for all
    /// below them, so no gap is about them.
    pub fn whole(&self, parts: &[PathBuf]) -> Seen {
        self.world.seen_of(None, &[], parts)
    }

    /// Ends the process and everything that it started, also what left its process group or its session.
    pub fn kill(&mut self) {
        self.process.kill();
        self.end_what_is_left();
    }

    /// Asks the process and what it started to end, as Ctrl-C at a terminal does. What does not is ended two seconds later. It comes
    /// back when nothing is left.
    pub fn interrupt(&mut self) {
        self.process.interrupt();
        self.end_what_is_left();
    }

    /// Where somebody ended the process that sees to the end of the work, this one is given what was below it.
    fn end_what_is_left(&mut self) {
        if !self.process.is_left() {
            return;
        }
        for _ in 0..100 {
            let is_left = |pid: &i32| mem::whose(*pid) == mem::Whose::Work && !mem::has_ended(*pid);
            let left: Vec<i32> = self.world.known().into_iter().filter(is_left).collect();
            // Also those that ended since the last round, before nobody looks any more.
            mem::bury();
            if left.is_empty() {
                return;
            }
            for pid in left {
                unsafe { libc::kill(pid, libc::SIGKILL) };
            }
            std::thread::sleep(std::time::Duration::from_millis(1));
        }
    }

    /// Waits for the process to end, lets the watching end, and asks every answer again. Gives how it ended.
    pub fn wait(&mut self) -> Result<i32> {
        if let Some(ended) = self.ended {
            return Ok(ended);
        }
        let (ended, lives_on) = match (self.watching.take(), self.tracing.take()) {
            (Some(mut watching), _) => {
                let (ended, lives_on) = watching.wait(&mut self.process);
                if !lives_on {
                    self.world.is_over();
                }
                (ended, lives_on)
            }
            // Only the thread that traces may wait for it.
            (None, Some(thread)) => thread.join().unwrap_or((125, false)),
            (None, None) => (self.process.wait(), false),
        };
        if lives_on {
            self.world.blind("a process of the work was still running at its end".to_owned());
        }
        self.kill();
        if self.way != Way::None {
            let _ = self.save();
        }
        self.ended = Some(ended);
        Ok(ended)
    }

    /// How many calls stopped, and how many of them asked something that was not asked before.
    pub fn counts(&self) -> (u64, u64) {
        (self.world.calls.load(Relaxed), self.world.first.load(Relaxed))
    }

    /// Writes the digests of the files that it read to [`Settings::cache`], for the next run.
    pub fn save(&self) -> Result<()> {
        self.world.save()
    }
}

impl Drop for Watched {
    fn drop(&mut self) {
        self.kill();
    }
}
