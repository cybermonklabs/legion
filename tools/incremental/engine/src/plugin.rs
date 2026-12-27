//! A plug-in, and the program that is one.

use crate::message::{Asked, Asker, Do, Full, Given, Handed, Named, Part, Question, Ran, Reply, Request, SPEAKS};
use crate::{Error, On, Result};
use std::collections::{HashMap, HashSet, VecDeque};
use std::ffi::OsString;
use std::io::{BufRead, BufReader, BufWriter, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, ChildStdin, ChildStdout, Command, Stdio};
use std::sync::mpsc::{Receiver, RecvTimeoutError, channel};
use std::time::Instant;

/// What the engine asks of a language. [`Program`] asks a program; a test or a tool in Rust can answer by itself.
pub trait Plugin {
    /// Its name.
    fn name(&self) -> &str;
    /// Its version. Nothing that another version made is used.
    fn version(&self) -> &str;
    /// How many `run` requests it can have open.
    fn takes(&self) -> usize;
    /// How many units it said to have ended so far, whether [`Plugin::event`] gave them already or not.
    fn ended(&self) -> u64;
    /// Today's answers, in the order of the questions. `values` holds what the plug-in asked for and what the questions
    /// rested on before.
    fn answer(&mut self, asker: Option<&str>, questions: Vec<Question>, values: Vec<Handed>) -> Result<Vec<Given>>;
    /// Today's answers for several askers, for each in the order of its questions.
    fn answer_many(&mut self, asks: Vec<Asker>) -> Result<Vec<Vec<Given>>> {
        asks.into_iter().map(|one| self.answer(Some(&one.asker), one.questions, Vec::new())).collect()
    }
    /// Asks it to run these units.
    fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()>;
    /// The next thing that it says of the units that run. `None` where it says nothing until then.
    fn event(&mut self, until: Option<Instant>) -> Result<Option<Event>>;
    /// Ends all that runs. The plug-in is then as new.
    fn restart(&mut self) -> Result<()>;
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
                Asked::Alone(question) => Asked::Alone(question),
            })
        };
        asked.into_iter().map(one).collect()
    }

    pub(crate) fn ran(&self, ran: Ran<Named>) -> Result<Ran> {
        let parts = ran.parts.into_iter().map(|part| Ok(Part { files: part.files, asked: self.asked(part.asked)? }));
        Ok(Ran {
            unit: ran.unit,
            ended: ran.ended,
            word: ran.word,
            outputs: ran.outputs,
            asked: self.asked(ran.asked)?,
            parts: parts.collect::<Result<_>>()?,
            shared: ran.shared,
            complete: ran.complete,
            observed_by: ran.observed_by,
            took_ms: ran.took_ms,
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

/// A plug-in that is a program.
pub struct Program {
    command: Vec<OsString>,
    root: PathBuf,
    process: Child,
    to: Option<BufWriter<ChildStdin>>,
    from: Receiver<Result<Reply>>,
    events: VecDeque<Event>,
    open: HashMap<u64, HashSet<String>>,
    said: Names,
    sent: Option<HashMap<Question, usize>>,
    name: String,
    version: String,
    takes: usize,
    askers: bool,
    ended: u64,
}

impl Program {
    /// Starts the program in `root` and waits for its first line.
    pub fn start(command: Vec<OsString>, root: PathBuf) -> Result<Self> {
        let (process, to, from) = spawn(&command, &root)?;
        let name = command[0].display().to_string();
        let mut plugin = Self {
            command,
            root,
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
            askers: false,
            ended: 0,
        };
        plugin.greet()?;
        Ok(plugin)
    }

    fn greet(&mut self) -> Result<()> {
        match self.next(None)? {
            Some(Reply::Plugin { speaks: SPEAKS, name, version, takes, numbers, askers }) => {
                (self.name, self.version, self.takes, self.askers) = (name, version, takes.max(1), askers);
                self.sent = numbers.then(HashMap::new);
                Ok(())
            }
            Some(Reply::Plugin { speaks, .. }) => {
                Err(self.wrong(&format!("it speaks version {speaks} of the messages, and the engine speaks {SPEAKS}")))
            }
            _ => Err(self.wrong("its first line does not say which plug-in it is")),
        }
    }

    /// Lets the program end, and says if it failed.
    pub fn end(mut self) -> Result<()> {
        self.to = None;
        let status = self.process.wait().on(format_args!("plug-in {}", self.name))?;
        if status.success() { Ok(()) } else { Err(self.wrong(&format!("it ended with {status}"))) }
    }

    fn wrong(&self, what: &str) -> Error {
        Error::new(format!("plug-in {}: {what}", self.name))
    }

    fn next(&mut self, until: Option<Instant>) -> Result<Option<Reply>> {
        let said = match until {
            None => self.from.recv().map_err(|_| RecvTimeoutError::Disconnected),
            Some(until) => self.from.recv_timeout(until.saturating_duration_since(Instant::now())),
        };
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
                Event::Ran(self.said.ran(ran)?)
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

    fn ask(&mut self, request: &Request) -> Result<()> {
        let name = &self.name;
        let to = self.to.as_mut().ok_or_else(|| Error::new(format!("plug-in {name}: it was told to end")))?;
        serde_json::to_writer(&mut *to, request).on(format_args!("plug-in {name}"))?;
        to.write_all(b"\n").and_then(|()| to.flush()).on(format_args!("plug-in {name}"))
    }

    /// Asks this, which has so many questions. `new` holds those of them that get their numbers now.
    fn answers(&mut self, new: Vec<Question>, request: &Request, count: usize) -> Result<Vec<Given>> {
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
        loop {
            let Some(reply) = self.next(None)? else { continue };
            match self.take(reply)? {
                None => {}
                Some(Reply::Answers(answers)) if answers.len() == count => {
                    return answers.into_iter().map(|given| self.said.given(given)).collect();
                }
                Some(Reply::Answers(answers)) => {
                    return Err(self.wrong(&format!("it gave {} answers to {count} questions", answers.len())));
                }
                Some(_) => return Err(self.wrong("it did not answer `answer` with `answers`")),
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

    fn ended(&self) -> u64 {
        self.ended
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

    fn start(&mut self, id: u64, units: Vec<Do>) -> Result<()> {
        self.open.insert(id, units.iter().map(|unit| unit.unit.clone()).collect());
        self.ask(&Request::Run { id, units })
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
        let _ = self.process.kill();
        self.process.wait().on(format_args!("plug-in {}", self.name))?;
        let (process, to, from) = spawn(&self.command, &self.root)?;
        (self.process, self.to, self.from) = (process, Some(to), from);
        (self.events, self.open, self.said) = (VecDeque::new(), HashMap::new(), Names::default());
        let before = (self.name.clone(), self.version.clone());
        self.greet()?;
        if before == (self.name.clone(), self.version.clone()) {
            Ok(())
        } else {
            Err(self.wrong("it is another version than when it started first"))
        }
    }
}

fn spawn(command: &[OsString], root: &Path) -> Result<(Child, BufWriter<ChildStdin>, Receiver<Result<Reply>>)> {
    let [program, arguments @ ..] = command else {
        return Err(Error::new("no plug-in is given: put its command after --"));
    };
    let mut process = Command::new(program)
        .args(arguments)
        .current_dir(root)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .spawn()
        .on(format_args!("the plug-in {}", program.display()))?;
    let pipes = process.stdin.take().zip(process.stdout.take());
    let (to, from) = pipes.ok_or_else(|| Error::new("the plug-in has no input or no output"))?;
    let (say, said) = channel();
    std::thread::spawn(move || {
        for reply in replies(from) {
            if say.send(reply).is_err() {
                return;
            }
        }
    });
    Ok((process, BufWriter::new(to), said))
}

fn replies(from: ChildStdout) -> impl Iterator<Item = Result<Reply>> {
    BufReader::new(from).split(b'\n').map(|line| {
        let line = line.on("its output")?;
        serde_json::from_slice(&line).map_err(|error| {
            let start = String::from_utf8_lossy(&line[..line.len().min(200)]).into_owned();
            Error::new(format!("this line is no reply ({error}): {start}"))
        })
    })
}

impl Drop for Program {
    fn drop(&mut self) {
        if self.to.is_some() {
            let _ = self.process.kill();
            let _ = self.process.wait();
        }
    }
}
