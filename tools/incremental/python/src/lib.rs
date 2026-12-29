//! Trial: the engine as a module of Python. It decides and stores inside the process that calls it, and asks that process by
//! calls, with no program beside it while nothing has to run.
//!
//! What is the same as in the program: the whole library `incremental`, its order (`drive`), its store and its records. What
//! is another: [`Inside`] stands where `plugin::Program` stands, and the recorder starts with the first unit that runs.

mod contents;

use incremental::clock::Clock;
use incremental::drive::{End, Now, drive, status};
use incremental::engine::Engine;
use incremental::message::{Answer, Do, Given, Handed, Observer, Question, Ran, Why};
use incremental::plugin::{Event, Plugin, watched};
use incremental::profile::{self, Class, Span};
use incremental::start::{Pipes, Started, Watch, recorder};
use incremental::store::{Maker, Store};
use incremental::world::World;
use incremental::{Error, Result};
use pyo3::exceptions::{PyRuntimeError, PyValueError};
use pyo3::prelude::*;
use pythonize::{depythonize, pythonize};
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};
use std::ffi::OsString;
use std::path::PathBuf;
use std::sync::mpsc::{Receiver, RecvTimeoutError, Sender, channel};
use std::sync::{Arc, Mutex, PoisonError};
use std::time::Instant;

/// What a host says of the units that it runs, in the words of `message::Reply`.
#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Said {
    Ran(Ran),
    Done(u64),
}

/// What the host is asked to run, in the words of `message::Request`.
#[derive(Serialize)]
struct Work<'a> {
    id: u64,
    units: &'a [Do],
}

type Times = Arc<Mutex<Option<Clock>>>;

/// Where a host says what became of the units.
#[pyclass(frozen)]
struct Sink {
    to: Mutex<Sender<Result<Said>>>,
    clock: Times,
}

#[pymethods]
impl Sink {
    /// Takes `{"ran": …}` or `{"done": …}`. An output has the time of this call, as a line has the time when it comes.
    fn say(&self, py: Python, said: Bound<PyAny>) -> PyResult<()> {
        let mut said: Said = depythonize(&said)?;
        py.detach(|| {
            if let Said::Ran(ran) = &mut said
                && let Some(clock) = self
                    .clock
                    .lock()
                    .unwrap_or_else(PoisonError::into_inner)
                    .as_ref()
            {
                ran.said_at = Some(clock.take(ran.outputs.values()));
            }
            let _ = self
                .to
                .lock()
                .unwrap_or_else(PoisonError::into_inner)
                .send(Ok(said));
        });
        Ok(())
    }

    /// Ends the call that settles: nothing more is decided.
    fn stop(&self) {
        let _ = self
            .to
            .lock()
            .unwrap_or_else(PoisonError::into_inner)
            .send(Err(Error::new("it was told to stop")));
    }
}

/// The process that called, as a plug-in.
struct Inside {
    host: Py<PyAny>,
    name: String,
    version: String,
    takes: usize,
    /// The number of the engine's looks ([`Plugin::look`]).
    look: Option<u64>,
    root: PathBuf,
    from: Receiver<Result<Said>>,
    events: VecDeque<Event>,
    open: HashMap<u64, HashSet<String>>,
    ended: u64,
    /// How the recorder starts the program that starts the units, until it did.
    watch: Option<Watch>,
    command: Vec<OsString>,
    process: Option<(Box<dyn Started>, Option<Pipes>)>,
    clock: Times,
}

fn python(error: impl std::fmt::Display) -> Error {
    Error::new(format!("the host: {error}"))
}

impl Inside {
    fn end(mut self) -> Result<()> {
        let _span = Span::new(Class::End);
        let Some((mut process, pipes)) = self.process.take() else {
            return Ok(());
        };
        drop(pipes);
        match process.wait()? {
            None => Ok(()),
            Some(how) => Err(Error::new(format!(
                "what starts the units ended with {how}"
            ))),
        }
    }

    fn take(&mut self, said: Said) -> Result<()> {
        let event = match said {
            Said::Ran(ran) => {
                if !self.open.values_mut().any(|units| units.remove(&ran.unit)) {
                    return Err(python(format!(
                        "it says that {} ended, which does not run",
                        ran.unit
                    )));
                }
                self.ended += 1;
                match &mut self.process {
                    Some((process, _)) => watched(
                        &mut **process,
                        &self.root,
                        &BTreeMap::new(),
                        &mut self.events,
                        ran,
                    ),
                    None => Event::Ran(ran),
                }
            }
            Said::Done(id) => match self.open.remove(&id) {
                None => {
                    return Err(python(format!(
                        "no request that is open has the number {id}"
                    )));
                }
                Some(units) if units.is_empty() => Event::Done(id),
                Some(units) => {
                    let units: Vec<String> = units.into_iter().collect();
                    return Err(python(format!(
                        "it did not say how these ended: {}",
                        units.join(", ")
                    )));
                }
            },
        };
        self.events.push_back(event);
        Ok(())
    }
}

impl Plugin for Inside {
    fn name(&self) -> &str {
        &self.name
    }

    fn version(&self) -> &str {
        &self.version
    }

    fn takes(&self) -> usize {
        self.takes
    }

    fn ended(&self) -> u64 {
        self.ended
    }

    fn look(&mut self, number: Option<u64>) {
        self.look = number;
    }

    fn answer(
        &mut self,
        _: Option<&str>,
        questions: Vec<Question>,
        _: Vec<Handed>,
    ) -> Result<Vec<Given>> {
        let count = questions.len();
        let span = Span::new(Class::Plugin);
        let answers: Vec<Given> = Python::attach(|py| {
            let asked = {
                let _span = Span::new(Class::Text);
                pythonize(py, &questions)?
            };
            let answers = self
                .host
                .bind(py)
                .call_method1("answer", (asked, self.look))?;
            let _span = Span::new(Class::Text);
            PyResult::Ok(depythonize(&answers)?)
        })
        .map_err(python)?;
        drop(span);
        profile::note("requests", 1);
        if answers.len() != count {
            return Err(python(format!(
                "it gave {} answers to {count} questions",
                answers.len()
            )));
        }
        Ok(answers)
    }

    fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
        if let Some(watch) = self.watch.take() {
            let _span = Span::new(Class::Start);
            let mut process = recorder(watch)?.start(&self.command, &self.root)?;
            let pipes = process.pipes();
            self.process = Some((process, pipes));
        }
        self.open
            .insert(id, units.iter().map(|unit| unit.unit.clone()).collect());
        Python::attach(|py| {
            let work = pythonize(py, &Work { id, units: &units })?;
            self.host.bind(py).call_method1("run", (work,))?;
            PyResult::Ok(())
        })
        .map_err(python)
    }

    fn event(&mut self, until: Option<Instant>) -> Result<Option<Event>> {
        loop {
            if let Some(event) = self.events.pop_front() {
                return Ok(Some(event));
            }
            let _span = Span::new(Class::Plugin);
            let said = match until {
                None => self.from.recv().map_err(|_| RecvTimeoutError::Disconnected),
                Some(until) => self
                    .from
                    .recv_timeout(until.saturating_duration_since(Instant::now())),
            };
            match said {
                Ok(said) => self.take(said?)?,
                Err(RecvTimeoutError::Timeout) => return Ok(None),
                Err(RecvTimeoutError::Disconnected) => return Err(python("it is gone")),
            }
        }
    }

    fn restart(&mut self) -> Result<()> {
        // Trial: the units of a host cannot be ended from here yet.
        Err(python("it cannot start anew"))
    }

    fn clock(&mut self, clock: &Clock) {
        *self.clock.lock().unwrap_or_else(PoisonError::into_inner) = Some(clock.clone());
    }
}

/// All that a call says, as the program gets it from its command line and from the first line of its plug-in.
struct Asked {
    does_run: bool,
    store: PathBuf,
    root: PathBuf,
    wanted: Vec<String>,
    jobs: usize,
    given: Vec<String>,
    accepted: Vec<String>,
    command: Vec<OsString>,
    name: String,
    version: String,
}

/// What became of a unit: how, its name, and why.
type Told = (String, String, String);

fn whole(
    asked: Asked,
    host: Py<PyAny>,
    from: Receiver<Result<Said>>,
    clock: Times,
) -> Result<Vec<Told>> {
    let open = Span::new(Class::Open);
    let store = Store::open(&asked.store)?;
    for refused in &store.refused {
        eprintln!("not used: {refused}");
    }
    let mut store = store;
    let root = asked
        .root
        .canonicalize()
        .map_err(|error| Error::new(format!("{}: {error}", asked.root.display())))?;
    let world = World::new(root)
        .accepting(asked.accepted.clone())
        .starting(Some(asked.given.clone()), asked.command.clone());
    let _lock = world.lock()?;
    for (path, was) in store.put_back(world.root())? {
        eprintln!(
            "{} was changed by a check that was killed, and since; it was {}",
            path.display(),
            was.display()
        );
    }
    let watch = Watch {
        given: asked.given,
        accepted: asked.accepted,
        stamps: store.stamps()?,
        unmarked: false,
    };
    let mut plugin = Inside {
        host,
        name: asked.name,
        version: asked.version,
        takes: asked.jobs,
        look: None,
        root: world.place(""),
        from,
        events: VecDeque::new(),
        open: HashMap::new(),
        ended: 0,
        watch: Some(watch),
        command: asked.command,
        process: None,
        clock,
    };
    drop(open);
    let mut engine = Engine::new(world, store, Some(&mut plugin), Maker::default())?;
    let told = if asked.does_run {
        drive(&mut engine, &asked.wanted, asked.jobs)?
            .into_iter()
            .map(|(unit, end)| ended(unit, end))
            .collect()
    } else {
        status(&mut engine, &asked.wanted)?
            .into_iter()
            .map(|(unit, now)| is(unit, now))
            .collect()
    };
    for why in engine.clocks() {
        eprintln!("nothing here can be kept: {why}");
    }
    profile::note("questions_to_the_plug_in", engine.counts().asked as u64);
    profile::note("paths_looked_at", engine.paths_looked_at() as u64);
    {
        let _span = profile::Span::new(profile::Class::Free);
        drop(engine);
    }
    plugin.end()?;
    Ok(told)
}

/// Settles units, or says what would become of each, with the project's own process as the plug-in: `host.began(sink)` gives
/// it the way to say what became of a unit, `host.answer(questions, look)` gives the answers, and `host.run(work)` begins to
/// run units and comes back at once. While `look` is the same number, what the host read of the project for one answer serves
/// the others ([`Plugin::look`]); where it is `None`, nothing does.
#[pyfunction]
#[pyo3(signature = (*, does_run, store, root, wanted, jobs, given, accepted, command, name, version, host))]
#[expect(
    clippy::too_many_arguments,
    reason = "they are named where it is called"
)]
fn settle(
    py: Python,
    does_run: bool,
    store: PathBuf,
    root: PathBuf,
    wanted: Vec<String>,
    jobs: usize,
    given: Vec<String>,
    accepted: Vec<String>,
    command: Vec<OsString>,
    name: String,
    version: String,
    host: Py<PyAny>,
) -> PyResult<Vec<Told>> {
    let began = Instant::now();
    profile::begin();
    let (to, from) = channel();
    let clock = Times::default();
    let sink = Sink {
        to: Mutex::new(to),
        clock: Arc::clone(&clock),
    };
    host.bind(py).call_method1("began", (sink,))?;
    let asked = Asked {
        does_run,
        store,
        root,
        wanted,
        jobs,
        given,
        accepted,
        command,
        name,
        version,
    };
    let told = py.detach(|| whole(asked, host, from, clock).map_err(|error| error.to_string()));
    if profile::is_on() {
        profile::write(began);
    }
    told.map_err(PyRuntimeError::new_err)
}

/// The digests of what a pickle holds and of the places of its code in the source files ([`contents::contents`]).
/// `random` holds the names that differ in each process, `is_named(name, number)` says whether a class of that name lies at
/// that address, and `places` names the directories that may lie elsewhere, one that lies in another one first.
#[pyfunction]
#[pyo3(signature = (pickle, *, random, is_named, places))]
fn pickle_digests(
    pickle: &[u8],
    random: HashSet<String>,
    is_named: Bound<PyAny>,
    places: Vec<Vec<u8>>,
) -> PyResult<(String, String)> {
    let mut is_named = |name: &str, number: u64| {
        let told = is_named.call1((name, number)).and_then(|is| is.is_truthy());
        told.map_err(|error| error.to_string())
    };
    let leaves = contents::Leaves {
        random: &random,
        is_named: &mut is_named,
        places: &places,
    };
    contents::contents(pickle, leaves).map_err(PyValueError::new_err)
}

// The words of the program (`main.rs`), so that a run says the same in both forms.

fn told(how: &str, unit: String, why: String) -> Told {
    (how.to_owned(), unit, why)
}

fn ended(unit: String, end: End) -> Told {
    match end {
        End::Kept(by) => told("kept", unit, seen(by).to_owned()),
        End::Restored(by) => told("restored", unit, seen(by).to_owned()),
        End::Ran(why, None) => told("ran", unit, because(&why)),
        End::Ran(why, Some(word)) => told("ran", format!("{unit} ({word})"), because(&why)),
        End::Failed(why, word) => told(
            "failed",
            unit,
            format!("{word}; it ran, because {}", because(&why)),
        ),
        End::CannotRun(why) => told("no run", unit, why),
        End::Unplaced(word) => told("failed", unit, word),
    }
}

fn is(unit: String, now: Now) -> Told {
    match now {
        Now::Holds(by) => told("holds", unit, seen(by).to_owned()),
        Now::Restores => told("restores", unit, String::new()),
        Now::Runs(why) => told("runs", unit, because(&why)),
        Now::Waits(need) => told("waits", unit, format!("it needs {need}")),
        Now::Unknown => told(
            "unknown",
            unit,
            "it rests on the load of the project".to_owned(),
        ),
    }
}

fn seen(by: Observer) -> &'static str {
    match by {
        Observer::Engine => "nothing that it used changed; the engine saw its run",
        Observer::PlugIn => "nothing that it used changed; the plug-in vouches that this is all",
    }
}

fn because(why: &Why) -> String {
    let is_whole = |question: &Question| {
        matches!(
            question,
            Question::Variables(()) | Question::Arguments(()) | Question::Host(_)
        )
    };
    let short = |question: &Question, answer: &Answer, text: &Option<String>| match (text, answer) {
        (Some(text), _) => text.clone(),
        (_, Answer::Found(text)) if text.chars().count() > 20 && !is_whole(question) => {
            text.chars().take(12).chain("…".chars()).collect()
        }
        (_, Answer::Found(text)) => text.clone(),
        (_, Answer::Absent) => "nothing".to_owned(),
        (_, Answer::Unknown) => "not known".to_owned(),
    };
    match why {
        Why::NoRecord => "it has no record".to_owned(),
        Why::Excluded(why) => format!("its record is not used: {why}"),
        Why::Changed {
            question,
            then,
            now,
            then_text,
            now_text,
        } => {
            let (then, now) = (
                short(question, then, then_text),
                short(question, now, now_text),
            );
            format!(
                "{} was {then}, and is {now}",
                serde_json::to_string(question).unwrap_or_default()
            )
        }
        Why::Used {
            question,
            then,
            now,
            key,
        } => {
            let (then, now) = (short(question, then, &None), short(question, now, &None));
            let key = key.map_or("all of it".to_owned(), |(kind, name)| {
                format!("the key {kind:x}/{name:x}")
            });
            format!(
                "it used {key} of {}, which was {then}, and is {now}",
                serde_json::to_string(question).unwrap_or_default()
            )
        }
        Why::OutputLost(name) => {
            format!("its output {name} is gone, and the store does not have it")
        }
    }
}

/// The module.
#[pymodule]
fn incremental_python(module: &Bound<PyModule>) -> PyResult<()> {
    module.add_class::<Sink>()?;
    module.add_function(wrap_pyfunction!(pickle_digests, module)?)?;
    module.add_function(wrap_pyfunction!(settle, module)?)
}
