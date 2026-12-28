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

pub mod answer;
mod cache;
mod child;
mod filter;
mod mem;
mod net;
mod notify;
mod own;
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
    "permission bits other than execute, which is one for all, and the owner, of a path",
    "the number, the names, the holes and the flags of a file, and whether two names are one file",
    "the time of a file whose content is the same, the time of a directory, and the size of a file that may not be read",
    "the order in which a directory gives its names",
    "who connects to a port that the work opens, and whether a port was free",
    "how much time and memory the work used",
    "the load, the free memory and the number of processes, which come with the total memory",
    "which processors the work may use, beside how many",
    "the limits that hold for all processes of a user together (processes, waiting signals, message queues), where the work \
     did not ask for them",
    "how much space is free in a file system, where that was asked through an open file (`fstatfs`)",
    "how wide the terminal is",
    "a signal from outside, and what inotify tells of the files of others",
    "a call that a signal ended, where that is a signal for a fault of the program and somebody sent it, or where the \
     recorder had answered the call already and Linux has no repair for that (`cce436aafc2`)",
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
    /// An environment variable.
    Variable(String),
    /// A fact of the machine: one of [`answer::HOST`].
    Host(String),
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
    /// `<mark>/end/<unit>`, with the unit's name in the form of [`Mark::name`]. Nothing is ever there. Where the client
    /// answers for what a program uses to start, the program looks at `<mark>/ready/<unit>` right before the unit's own code
    /// begins ([`Watched::seen`]).
    pub mark: Option<PathBuf>,
    /// How to watch.
    pub way: Way,
    /// How many threads may serve the stops at the same time. Only as many are made as there are calls that wait at once, and
    /// one more that waits for the next call.
    pub threads: usize,
    /// Whether a stopped thread gives its processor straight to the one that serves it. Without this, a machine whose
    /// processors are all busy spends about twice the time on each stop.
    pub hand_over: bool,
    /// A file with the digests of files whose stamp has not moved, from an earlier run.
    pub cache: Option<PathBuf>,
    /// The same from a client that keeps them itself, without the ` x` of a file that may be run.
    pub known: Arc<std::collections::HashMap<answer::Stamp, String>>,
    /// A planted fault: these calls pass the filter unseen, so that the recorder misses what they did. Only the controls
    /// of the tests give any, to show that a check of the record can fail at all.
    pub blind: Vec<i64>,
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
            threads: 8,
            hand_over: true,
            cache: None,
            known: Arc::default(),
            blind: Vec::new(),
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
    /// The paths that the unit used only while its program started, of those that the client asked for. The questions about
    /// them are in the lists all the same. Each is named as there, and stands for all below it that the unit used.
    pub at_start: Vec<String>,
    /// The facts of the machine that the unit asked for only while its program started, by their names in [`Ask::Host`]. The
    /// questions about them are in the lists all the same. What the program keeps of such a fact in its memory, the code of the
    /// unit can still use, and only the client can say whether it does.
    pub facts_at_start: std::collections::BTreeSet<String>,
}

impl Seen {
    /// Why the record of this unit may not be used, or `None` where nothing is missing. It names ten gaps at most.
    pub fn missing(&self) -> Option<String> {
        const NAMED: usize = 10;
        let more = self.gaps.len().saturating_sub(NAMED);
        let named = self.gaps[..self.gaps.len() - more].join("; ");
        match (self.gaps.is_empty(), more) {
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
    // An orphan of the work is given to this process, so that the chain of its parents never breaks.
    unsafe { libc::prctl(libc::PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0) };
    // The kernel uses its numbers again, and a client can keep the lists of several processes.
    static STARTED: std::sync::atomic::AtomicU64 = std::sync::atomic::AtomicU64::new(0);
    let name = format!("watched process {}, list", STARTED.fetch_add(1, Relaxed));
    let world = Arc::new(World::new(settings.clone(), env, name));
    world.given(env);
    let watching = if way == Way::Notify {
        let keeper = child::Keeper::new(filter::build(filter::RET_USER_NOTIF, &settings.blind))?;
        Some(notify::watch(keeper, &world, settings.threads, settings.hand_over))
    } else {
        None
    };
    let filter = (way == Way::Trace).then(|| filter::build(filter::RET_TRACE, &settings.blind));
    let keeper = watching.as_ref().map(|watching| &watching.keeper);
    let mut process = child::start(command, dir, env, keeper, filter, piped)?;
    world.begins(process.pid);
    let tracing = if way == Way::Trace { Some(trace::watch(process.pid, world.clone())?) } else { None };
    world.inherited(piped);
    process.go()?;
    Ok(Watched { world, process, way, watching, tracing, ended: None })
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

    /// What this unit used. The plug-in must have said that it ended, so that its end mark came before this. `results` are
    /// the paths that the unit was to make: what it asked about one of them before it wrote there is no input. For `parts`
    /// the client answers, with all that is below them: nothing about them is a gap.
    ///
    /// For `starts`, with all below them, it answers only as far as the unit's program used them to start.
    /// [`Seen::at_start`] says which these are: every use of them that counts for this unit came before the program looked at
    /// its `ready` mark ([`Settings::mark`]). Only the first such look of a process counts, and only from the process that
    /// made the begin mark or from one below it. A use is each call that names the file, by this process or by another, also
    /// one that runs it as a program. A file that a process could still read then with no call that stops counts as used later:
    /// one that was open or mapped, in the process that began the unit, below it or in an orphan, or that was sent over a
    /// socket before. Without [`PLUG_IN`] the client answers for no other process of the work either, so each of them counts.
    /// The pages of a program that it runs from count for nothing: its code is what the client answers for. Where the look
    /// never came, or another thread was still in the middle of a call, there are none.
    pub fn seen(&self, unit: &str, results: &[PathBuf], parts: &[PathBuf], starts: &[PathBuf]) -> Seen {
        self.world.seen_of(Some(unit), results, parts, starts)
    }

    /// Whether some process marked the begin of this unit.
    pub fn is_marked(&self, unit: &str) -> bool {
        self.world.is_marked(unit)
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

    /// What belongs to no unit, for a process that marks nothing.
    pub fn whole(&self) -> Seen {
        self.world.seen_of(None, &[], &[], &[])
    }

    /// Ends the process and everything that it started, also what left its process group or its session.
    pub fn kill(&mut self) {
        self.process.kill();
        // Those that lost their parent before this. The recorder is the one that they were given to.
        for _ in 0..100 {
            let is_left = |pid: &i32| mem::whose(*pid) == mem::Whose::Work && !mem::has_ended(*pid);
            let left: Vec<i32> = self.world.known().into_iter().filter(is_left).collect();
            if left.is_empty() {
                return;
            }
            for pid in left {
                unsafe { libc::kill(pid, libc::SIGKILL) };
            }
            std::thread::sleep(std::time::Duration::from_millis(1));
            mem::bury();
        }
    }

    /// Waits for the process to end, lets the watching end, and asks every answer again. Gives how it ended.
    pub fn wait(&mut self) -> Result<i32> {
        if let Some(ended) = self.ended {
            return Ok(ended);
        }
        let (ended, lives_on) = match (self.watching.take(), self.tracing.take()) {
            (Some(mut watching), _) => watching.wait(self.process.pid),
            // Only the thread that traces may wait for it.
            (None, Some(thread)) => thread.join().unwrap_or((125, false)),
            (None, None) => (child::wait(self.process.pid), false),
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
        self.kill(); // before the threads that serve its stops end
    }
}
