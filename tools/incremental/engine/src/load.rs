//! The load program of a plug-in (contract, draft 30).
//!
//! A plug-in that loads the project for itself, and is not watched, can name a program that loads it in the same way
//! ([`crate::message::Load`]). The engine starts that program under the recorder, beside the plug-in, where what it read
//! last time is not all the same now. An answer of the plug-in that rests on `{"load": "project"}` rests on all that the load
//! read. After the last unit, the engine asks the load program each such answer of this run, in one request. Where every
//! answer is the same, the recorder saw all that the load used, and all of that is still the same, what it read is kept.

use crate::facts::NoteNo;
use crate::message::{Answer, Complete, Given, Load, Question};
use crate::start::Seen;
use crate::world::digest;
use std::path::Path;

/// The load of a plug-in in one run.
pub struct State {
    /// What the plug-in names.
    pub load: Load,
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

/// The answer to the load that read this: one text for all of it, the same in each process.
pub fn answer_of(read: &[(Question, Answer)]) -> Answer {
    let mut lines: Vec<String> = read.iter().map(|fact| serde_json::to_string(fact).unwrap_or_default()).collect();
    lines.sort_unstable();
    lines.dedup();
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
