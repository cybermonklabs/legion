//! Starts a plug-in, watched or not.
//!
//! If a run is watched is a setting of each run, because watching costs time. [`Plain`] starts a program and sees nothing.
//! [`recorder`] starts it under the general recorder, which says for each unit what its processes used.

use crate::message::{Answer, Question};
use crate::{Error, On, Result};
use std::ffi::OsString;
use std::io::{Read, Write};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};

/// The path at which a watched plug-in marks where a unit begins and ends. It is told in `INCREMENTAL_MARK`, and nothing is
/// ever there. It is the same in each run, so that it makes no difference to what the work does.
pub const MARK: &str = "/incremental-mark";

/// What a client says about watching.
#[derive(Clone, Debug, Default)]
pub struct Watch {
    /// The variables that the plug-in is given, beside `PATH`. Nobody sees which of them a unit reads, so each counts for
    /// every unit, and the plug-in gets no other.
    pub given: Vec<String>,
    /// What the client accepts not to know or not to compare ([`accepts`]).
    pub accepted: Vec<String>,
}

/// Whether one of these names this gap or this fact of the machine: by its kind (`host`), or by the start of its text
/// (`host: cpus`).
pub fn accepts(accepted: &[String], what: &str) -> bool {
    accepted.iter().any(|one| {
        what.strip_prefix(one.as_str())
            .is_some_and(|rest| one.contains(": ") || rest.is_empty() || rest.starts_with(": "))
    })
}

/// What a unit used, as the recorder saw it.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Seen {
    /// Lists that are new, each with its name and the answers that the work got. No two ever have the same name.
    pub lists: Vec<(String, Vec<(Question, Answer)>)>,
    /// The names of all lists that count for this unit, those that came with an earlier unit included.
    pub names: Vec<String>,
    /// What the unit used and the recorder could not see, or `None` where it saw all.
    pub missing: Option<String>,
}

/// A way to start a program.
pub trait Start {
    /// Starts it in this directory.
    fn start(&mut self, command: &[OsString], root: &Path) -> Result<Box<dyn Started>>;
}

/// The input and the output of a program that runs.
pub type Pipes = (Box<dyn Write>, Box<dyn Read + Send>);

/// A program that runs.
pub trait Started {
    /// Takes its input and its output. They can be taken once.
    fn pipes(&mut self) -> Option<Pipes>;
    /// What a unit used that has just ended and made these files, or `None` where nobody watched. The plug-in answers for
    /// the paths in `parts` and for all below them, so nothing about them is missing.
    fn seen(&mut self, unit: &str, made: &[PathBuf], parts: &[PathBuf]) -> Option<Seen>;
    /// Ends it, and where it is watched also all that it started.
    fn kill(&mut self);
    /// Waits until it ends. Gives how it failed, or `None` where it did not.
    fn wait(&mut self) -> Result<Option<String>>;
}

/// Starts a program and does not watch it.
pub struct Plain;

impl Start for Plain {
    fn start(&mut self, command: &[OsString], root: &Path) -> Result<Box<dyn Started>> {
        let [program, arguments @ ..] = command else { return Err(Error::new("there is no program to start")) };
        let process = Command::new(program)
            .args(arguments)
            .current_dir(root)
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .spawn()
            .on(program.display())?;
        Ok(Box::new(process))
    }
}

impl Started for Child {
    fn pipes(&mut self) -> Option<Pipes> {
        let (to, from) = self.stdin.take().zip(self.stdout.take())?;
        Some((Box::new(to), Box::new(from)))
    }

    fn seen(&mut self, _: &str, _: &[PathBuf], _: &[PathBuf]) -> Option<Seen> {
        None
    }

    fn kill(&mut self) {
        let _ = Child::kill(self);
        let _ = Child::wait(self);
    }

    fn wait(&mut self) -> Result<Option<String>> {
        let status = Child::wait(self).on("its end")?;
        Ok((!status.success()).then(|| status.to_string()))
    }
}

#[cfg(not(all(target_os = "linux", target_arch = "x86_64")))]
mod watched {
    use super::*;

    pub fn recorder(_: Watch) -> Result<Box<dyn Start>> {
        Err(Error::new("a run can only be watched on Linux with an x86-64 processor"))
    }

    pub fn host(_: &str) -> Answer {
        Answer::Unknown
    }
}

#[cfg(all(target_os = "linux", target_arch = "x86_64"))]
mod watched {
    use super::*;
    use observer::{Ask, Got, Settings};

    pub fn recorder(watch: Watch) -> Result<Box<dyn Start>> {
        Ok(Box::new(Recorder(watch)))
    }

    pub fn host(name: &str) -> Answer {
        answer(observer::answer::host(name))
    }

    struct Recorder(Watch);

    impl Start for Recorder {
        fn start(&mut self, command: &[OsString], root: &Path) -> Result<Box<dyn Started>> {
            let program = command.first().ok_or_else(|| Error::new("there is no program to start"))?.display();
            let mut variables = vec!["PATH".to_owned()];
            variables.extend(self.0.given.iter().filter(|name| *name != "PATH").cloned());
            let value = |name: &String| Some((name.clone(), std::env::var_os(name)?));
            let mut env: Vec<(String, OsString)> = variables.iter().filter_map(value).collect();
            env.push((observer::MARK.to_owned(), MARK.into()));
            let settings = Settings {
                root: root.canonicalize().on(root.display())?,
                variables,
                accepted: self.0.accepted.clone(),
                mark: Some(MARK.into()),
                ..Settings::default()
            };
            let process = observer::start(command, root, &env, &settings, true).on(program)?;
            Ok(Box::new(Watched { process, own: 0 }))
        }
    }

    struct Watched {
        process: observer::Watched,
        /// How many units had a list of their own.
        own: usize,
    }

    impl Started for Watched {
        fn pipes(&mut self) -> Option<Pipes> {
            let (to, from) = self.process.pipes()?;
            Some((Box::new(to), Box::new(from)))
        }

        fn seen(&mut self, unit: &str, made: &[PathBuf], parts: &[PathBuf]) -> Option<Seen> {
            let seen = self.process.seen(unit, made, parts);
            let missing = seen.missing();
            let mut lists: Vec<_> = seen.shared.into_iter().map(|(name, used)| (name, facts(used))).collect();
            let mut names = seen.names;
            // Its own uses are a list that nobody else names, so that a file it used only in part goes out of them too.
            let mut own = facts(seen.asked);
            let accepted = |what| (Question::Accepted(what), Answer::Found(ACCEPTED.to_owned()));
            own.extend(seen.accepted.into_iter().map(accepted));
            let name = format!("watched process {}, unit {}", self.process.pid(), self.own);
            self.own += 1;
            names.push(name.clone());
            lists.push((name, own));
            Some(Seen { lists, names, missing })
        }

        fn kill(&mut self) {
            self.process.kill();
        }

        fn wait(&mut self) -> Result<Option<String>> {
            let code = self.process.wait().on("its end")?;
            Ok((code != 0).then(|| format!("exit status: {code}")))
        }
    }

    fn facts(used: Vec<(Ask, Got)>) -> Vec<(Question, Answer)> {
        used.into_iter().map(|(ask, got)| (question(ask), answer(got))).collect()
    }

    fn question(ask: Ask) -> Question {
        match ask {
            Ask::File(path) => Question::File(path),
            Ask::Link(path) => Question::Link(path),
            Ask::Dir(path, without) if without.is_empty() => Question::Dir(path),
            Ask::Dir(path, without) => Question::DirWithout(path, without),
            Ask::Variable(name) => Question::Variable(name),
            Ask::Host(name) => Question::Host(name),
        }
    }

    fn answer(got: Got) -> Answer {
        match got {
            Got::Found(text) => Answer::Found(text),
            Got::Absent => Answer::Absent,
            Got::Unknown => Answer::Unknown,
        }
    }
}

/// The answer to [`Question::Accepted`] while the client accepts it.
pub const ACCEPTED: &str = "accepted";

/// Starts programs under the general recorder. It fails on a machine that has none.
pub fn recorder(watch: Watch) -> Result<Box<dyn Start>> {
    watched::recorder(watch)
}

/// Today's answer to [`Question::Host`].
pub fn host(name: &str) -> Answer {
    watched::host(name)
}

#[cfg(test)]
mod tests {
    use super::accepts;

    #[test]
    fn a_client_accepts_by_kind_or_by_the_start_of_the_text() {
        let accepted = ["host: cpus".to_owned(), "lock".to_owned(), "host: /work: how much".to_owned()];
        for what in ["host: cpus", "lock: a: whether", "host: /work: how much space is free"] {
            assert!(accepts(&accepted, what), "{what}");
        }
        for what in ["host: uname", "host", "locks: a", "host: /other: how much space is free"] {
            assert!(!accepts(&accepted, what), "{what}");
        }
    }
}
