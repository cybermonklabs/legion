//! The load program of a plug-in (contract, draft 30).
//!
//! A plug-in that loads the project for itself, and is not watched, can name a program that loads it in the same way
//! ([`crate::message::Load`]). The engine starts that program under the recorder, beside the plug-in, where what it read
//! last time is not all the same now. An answer of the plug-in that rests on `{"load": "project"}` rests on all that the load
//! read. After the last unit, the engine asks the load program each such answer of this run, in one request. Where every
//! answer is the same, the recorder saw all that the load used, and all of that is still the same, what it read is kept.

use crate::facts::NoteNo;
use crate::message::{Answer, Complete, Given, Load, Question};
use crate::sets::{Settings, WATCH};
use crate::start::{Handover, Seen};
use crate::store::Maker;
use crate::world::digest;
use crate::{Error, Result};
use std::collections::BTreeSet;
use std::path::Path;

/// The load of a plug-in in one run.
pub struct State {
    /// What the plug-in names.
    pub load: Load,
    /// The options of the run ([`handed`]).
    pub settings: Settings,
    /// Where the recorded load holds, the questions that it was asked, each as the engine asks it. It holds for no other.
    pub asked: BTreeSet<Question>,
    /// The answer to `{"load": "project"}` in this run.
    pub answer: Answer,
    /// Where the recorded load holds, what it read, as notes. None while the load program runs.
    pub read: Vec<NoteNo>,
    /// Whether the load program runs in this run, because the recorded load does not hold.
    pub runs: bool,
}

/// The name in `{"load": "project"}`.
pub const PROJECT: &str = "project";

/// The answer to the load while its program runs: what it reads is known at the end of the run.
pub const LOADING: &str = "what the load that runs now reads";

/// What the engine hands the load program, as one digest, with what the client said for the run beside it: a record of the
/// load holds only for a load that would get exactly the same. That is all of [`Handover`], the plug-in that the load says
/// it is, what it leaves out, and each option of the client, such as a `--fact`: the plug-in may load the project with one
/// by a way that the recorder does not see. Left out: whether the client watches the units, as the load program is watched
/// either way and gets the same.
pub fn handed(handover: &Handover, maker: &Maker, load: &Load, settings: &Settings) -> Result<String> {
    let options: Vec<(&String, &String)> = settings.iter().filter(|(name, _)| *name != WATCH).collect();
    let all = (handover.digest()?, &maker.plugin, &maker.version, load, options);
    let bytes = serde_json::to_vec(&all).map_err(|error| Error::new(error.to_string()))?;
    Ok(digest(&bytes))
}

/// The answer to the load that read this and was handed what this digest is of ([`handed`]): one text for all of it, the
/// same in each process. A load that read the same with other options is another: a layer made with one holds not with the
/// other.
pub fn answer_of(handed: &str, read: &[(Question, Answer)]) -> Answer {
    let mut lines: Vec<String> = read.iter().map(|fact| serde_json::to_string(fact).unwrap_or_default()).collect();
    lines.sort_unstable();
    lines.dedup();
    lines.push(format!("handed {handed}"));
    Answer::Found(digest(lines.join("\n").as_bytes()))
}

/// All that the recorder saw the load use, without what is at a path of `leaves_out` or below it. Such a path is from the
/// root or absolute, as the recorder names a path.
pub fn read(seen: Seen, root: &Path, leaves_out: &[String]) -> Vec<(Question, Answer)> {
    let root = root.to_string_lossy();
    let named = |path: &str| -> String {
        match path.strip_prefix(&*root) {
            Some("") => String::new(),
            Some(rest) if rest.starts_with('/') => rest[1..].to_owned(),
            _ => path.trim_end_matches('/').to_owned(),
        }
    };
    let out: Vec<String> = leaves_out.iter().map(|path| named(path)).collect();
    let is_out = |path: &str| {
        let path = named(path);
        out.iter().any(|one| {
            one.is_empty() || path == *one || path.strip_prefix(one.as_str()).is_some_and(|rest| rest.starts_with('/'))
        })
    };
    let all = seen.lists.into_iter().flat_map(|(_, used)| used).chain(seen.own);
    let mut read: Vec<(Question, Answer)> =
        all.filter(|(question, _)| path_of(question).is_none_or(|path| !is_out(path))).collect();
    read.sort();
    read.dedup();
    read
}

/// The path that a question names, where it names one.
fn path_of(question: &Question) -> Option<&str> {
    match question {
        Question::File(path)
        | Question::Link(path)
        | Question::Dir(path)
        | Question::DirWithout(path, _)
        | Question::OthersIn(path, _)
        | Question::Tree(path) => Some(path),
        _ => None,
    }
}

/// The answer of the load program, as the engine keeps an answer of the plug-in, or why it is none that can be compared.
/// Only the answer counts, and not its text or what it rests on.
pub fn given(given: Given, question: &Question) -> std::result::Result<Answer, String> {
    let text = serde_json::to_string(question).unwrap_or_default();
    match given {
        Given::Answer(answer) => Ok(answer),
        Given::First { .. } => Err(format!("the load program first wants other answers for {text}")),
        Given::Full(full) => {
            match full.complete {
                Complete::Yes => {}
                Complete::No(why) => return Err(format!("its answer to {text} is not all: {why}")),
                Complete::Unsaid => return Err(format!("its answer to {text} does not say that it is all")),
            }
            match (full.answer, full.value, full.file) {
                (Some(answer), _, _) => Ok(answer),
                (None, Some(value), None) => Ok(Answer::Found(digest(value.to_string().as_bytes()))),
                _ => Err(format!("the load program answers {text} with a file")),
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::ffi::OsString;
    use std::path::PathBuf;

    type Change = fn(&mut Handover, &mut Maker, &mut Load, &mut Settings);

    /// Each part of what the load is handed and each option of the client changes the digest, and nothing else does.
    #[test]
    fn each_thing_that_the_load_is_handed_counts() {
        let handover = Handover {
            command: vec![OsString::from("load")],
            root: PathBuf::from("/a"),
            environment: vec![("PATH".to_owned(), OsString::from("/bin"))],
            variables: vec!["PATH".to_owned()],
            accepted: vec![],
            mark: None,
        };
        let maker = Maker { plugin: "p".to_owned(), version: "1".to_owned(), by: Default::default() };
        let load = Load { command: vec!["load".to_owned()], leaves_out: vec![] };
        let settings = Settings::from([("fact a".to_owned(), "1".to_owned())]);
        let digest = |change: Change| {
            let (mut handover, mut maker, mut load, mut settings) =
                (handover.clone(), maker.clone(), load.clone(), settings.clone());
            change(&mut handover, &mut maker, &mut load, &mut settings);
            handed(&handover, &maker, &load, &settings).unwrap()
        };
        let same = digest(|_, _, _, _| ());
        let counts: [(&str, Change); 11] = [
            ("argument", |handover, _, _, _| handover.command.push("x".into())),
            ("variable", |handover, _, _, _| handover.environment[0].1 = "/usr/bin".into()),
            ("noted variable", |handover, _, _, _| handover.variables.push("HOME".to_owned())),
            ("accepted", |handover, _, _, _| handover.accepted.push("host".to_owned())),
            ("mark", |handover, _, _, _| handover.mark = Some("/m".into())),
            ("plug-in", |_, maker, _, _| maker.plugin = "q".to_owned()),
            ("version", |_, maker, _, _| maker.version = "2".to_owned()),
            ("left out", |_, _, load, _| load.leaves_out.push("state".to_owned())),
            ("fact", |_, _, _, settings| drop(settings.insert("fact a".to_owned(), "2".to_owned()))),
            ("give", |_, _, _, settings| drop(settings.insert("give".to_owned(), "HOME".to_owned()))),
            ("accept", |_, _, _, settings| drop(settings.insert("accept".to_owned(), "host".to_owned()))),
        ];
        for (what, change) in counts {
            assert_ne!(digest(change), same, "{what}");
        }
        let none: [(&str, Change); 3] = [
            ("root", |handover, _, _, _| handover.root = PathBuf::from("/b")),
            ("by", |_, maker, _, _| drop(maker.by.insert("ref".to_owned(), "x".to_owned()))),
            ("watch", |_, _, _, settings| drop(settings.insert(WATCH.to_owned(), String::new()))),
        ];
        for (what, change) in none {
            assert_eq!(digest(change), same, "{what}");
        }
        // A field that is added to what is handed counts by itself, as the digest is over all that is written of it. Only
        // the root is not written, for its reason.
        let written = serde_json::to_value(&handover).unwrap();
        let fields: Vec<&String> = written.as_object().unwrap().keys().collect();
        assert_eq!(fields, ["accepted", "command", "environment", "mark", "variables"]);
    }
}
