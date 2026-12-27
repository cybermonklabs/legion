//! A plug-in, and the program that is one.

use crate::message::{Asked, Given, Question, Ran, Reply, Request, SPEAKS};
use crate::{Error, On, Result};
use serde_json::Value;
use std::collections::BTreeSet;
use std::ffi::OsString;
use std::io::{BufRead, BufReader, BufWriter, Write};
use std::path::Path;
use std::process::{Child, ChildStdin, ChildStdout, Command, Stdio};

/// What the engine asks of a language. [`Program`] asks a program; a test or a tool in Rust can answer by itself.
pub trait Plugin {
    /// Its name.
    fn name(&self) -> &str;
    /// Its version. Nothing that another version made is used.
    fn version(&self) -> &str;
    /// Today's answers, in the order of the questions. `values` holds what the plug-in asked for and what the questions
    /// rested on before.
    fn answer(
        &mut self,
        asker: Option<&str>,
        questions: &[Question],
        values: Vec<(Question, Value)>,
    ) -> Result<Vec<Given>>;
    /// Runs these units, and calls `ended` as each one ends.
    fn run(&mut self, units: &[String], jobs: usize, ended: &mut dyn FnMut(&Ran)) -> Result<Rans>;
}

/// What was said of the units that ran.
#[derive(Clone, Default)]
pub struct Rans {
    /// The numbered facts.
    pub facts: Vec<Asked>,
    /// The questions that several units of one process share, by name.
    pub shared: Vec<(String, Vec<Asked>)>,
    /// Each unit that ended.
    pub ran: Vec<Ran>,
}

/// A plug-in that is a program, which waits for a request.
pub struct Program {
    process: Child,
    to: Option<BufWriter<ChildStdin>>,
    from: BufReader<ChildStdout>,
    line: String,
    name: String,
    version: String,
}

impl Program {
    /// Starts the program in `root` and waits for its first line.
    pub fn start(command: &[OsString], root: &Path) -> Result<Self> {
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
        let to = process.stdin.take().map(BufWriter::new);
        let from = BufReader::new(process.stdout.take().ok_or_else(|| Error::new("the plug-in has no output"))?);
        let mut plugin = Self {
            process,
            to,
            from,
            line: String::new(),
            name: program.display().to_string(),
            version: String::new(),
        };
        match plugin.read()? {
            Reply::Plugin { speaks: SPEAKS, name, version } => {
                plugin.name = name;
                plugin.version = version;
                Ok(plugin)
            }
            Reply::Plugin { speaks, .. } => {
                Err(plugin
                    .wrong(&format!("it speaks version {speaks} of the messages, and the engine speaks {SPEAKS}")))
            }
            _ => Err(plugin.wrong("its first line does not say which plug-in it is")),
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

    fn read(&mut self) -> Result<Reply> {
        self.line.clear();
        if self.from.read_line(&mut self.line).on(format_args!("plug-in {}", self.name))? == 0 {
            return Err(self.wrong("it ended before it answered"));
        }
        match serde_json::from_str(&self.line) {
            Ok(Reply::Failed(why)) => Err(self.wrong(&why)),
            Ok(reply) => Ok(reply),
            Err(error) => {
                let start: String = self.line.chars().take(200).collect();
                Err(self.wrong(&format!("this line is no reply ({error}): {}", start.trim_end())))
            }
        }
    }

    fn ask(&mut self, request: &Request) -> Result<()> {
        let name = &self.name;
        let to = self.to.as_mut().ok_or_else(|| Error::new(format!("plug-in {name}: it was told to end")))?;
        serde_json::to_writer(&mut *to, request).on(format_args!("plug-in {name}"))?;
        to.write_all(b"\n").and_then(|()| to.flush()).on(format_args!("plug-in {name}"))
    }
}

impl Plugin for Program {
    fn name(&self) -> &str {
        &self.name
    }

    fn version(&self) -> &str {
        &self.version
    }

    fn answer(
        &mut self,
        asker: Option<&str>,
        questions: &[Question],
        values: Vec<(Question, Value)>,
    ) -> Result<Vec<Given>> {
        let asker = asker.map(str::to_owned);
        self.ask(&Request::Answer { asker, questions: questions.to_vec(), values })?;
        match self.read()? {
            Reply::Answers(answers) if answers.len() == questions.len() => Ok(answers),
            Reply::Answers(answers) => {
                Err(self.wrong(&format!("it gave {} answers to {} questions", answers.len(), questions.len())))
            }
            _ => Err(self.wrong("it did not answer `answer` with `answers`")),
        }
    }

    fn run(&mut self, units: &[String], jobs: usize, ended: &mut dyn FnMut(&Ran)) -> Result<Rans> {
        self.ask(&Request::Run { units: units.to_vec(), jobs })?;
        let mut all = Rans::default();
        let mut open: BTreeSet<&str> = units.iter().map(String::as_str).collect();
        loop {
            match self.read()? {
                Reply::Facts(mut facts) => all.facts.append(&mut facts),
                Reply::Shared { name, asked } => all.shared.push((name, asked)),
                Reply::Ran(ran) => {
                    if !open.remove(ran.unit.as_str()) {
                        return Err(self.wrong(&format!("it says that {} ended, which does not run", ran.unit)));
                    }
                    ended(&ran);
                    all.ran.push(ran);
                }
                Reply::Done => break,
                _ => return Err(self.wrong("this reply does not belong to `run`")),
            }
        }
        match open.first() {
            Some(unit) => Err(self.wrong(&format!("it did not say how {unit} ended"))),
            None => Ok(all),
        }
    }
}

impl Drop for Program {
    fn drop(&mut self) {
        if self.to.is_some() {
            let _ = self.process.kill();
            let _ = self.process.wait();
        }
    }
}
