//! What the engine and a plug-in say to each other. Each message is one line of JSON.
//!
//! The engine writes a [`Request`] to the plug-in's standard input and reads the [`Reply`] from its standard output.
//! A host that drives the engine writes [`Host`] lines and reads [`Told`] lines.
//!
//! Wherever a message has a [`Named`] question, it is the question itself or its number. Only `names` lines give numbers:
//! from 0 on, over all `names` lines of one side since the plug-in started. Each side has its own numbers.

use crate::ability::Ability;
use crate::clock::Said;
use crate::place::Below;
use crate::reason::{Excluded, Missing};
use serde::de::{self, Deserializer, Visitor};
use serde::{Deserialize, Serialize, Serializer};
use serde_json::Value;
use std::collections::BTreeMap;
use std::fmt;
use std::path::PathBuf;
use std::rc::Rc;

/// The version of these messages. A plug-in says which one it speaks, and the engine refuses another.
pub const SPEAKS: u32 = 3;

/// What was found: `"text"`, `false` where nothing is there, `null` where it is not known.
#[derive(Clone, Debug, PartialEq, Eq, Hash, PartialOrd, Ord)]
pub enum Answer {
    /// The text that was found, such as a digest or a value. The engine only compares it. Where the answer is a list or a
    /// set, the text covers the order, if that matters, and what is missing, so that a new item changes it.
    Found(String),
    /// Nothing is there. A path that leads through something that is no directory is another answer
    /// ([`NO_DIRECTORY`](crate::world::NO_DIRECTORY)), since a program gets another error for it.
    Absent,
    /// It is not known. It never equals anything, itself included, so the unit runs.
    Unknown,
}

impl Serialize for Answer {
    fn serialize<S: Serializer>(&self, to: S) -> Result<S::Ok, S::Error> {
        match self {
            Self::Found(text) => to.serialize_str(text),
            Self::Absent => to.serialize_bool(false),
            Self::Unknown => to.serialize_unit(),
        }
    }
}

impl<'de> Deserialize<'de> for Answer {
    fn deserialize<D: Deserializer<'de>>(from: D) -> Result<Self, D::Error> {
        struct Read;
        impl Visitor<'_> for Read {
            type Value = Answer;
            fn expecting(&self, to: &mut fmt::Formatter) -> fmt::Result {
                to.write_str("a text, false or null")
            }
            fn visit_str<E: de::Error>(self, text: &str) -> Result<Answer, E> {
                Ok(Answer::Found(text.to_owned()))
            }
            fn visit_string<E: de::Error>(self, text: String) -> Result<Answer, E> {
                Ok(Answer::Found(text))
            }
            fn visit_bool<E: de::Error>(self, there: bool) -> Result<Answer, E> {
                if there { Err(E::custom("true is no answer")) } else { Ok(Answer::Absent) }
            }
            fn visit_unit<E: de::Error>(self) -> Result<Answer, E> {
                Ok(Answer::Unknown)
            }
        }
        from.deserialize_any(Read)
    }
}

/// Whether nothing is missing: `true`, or a text that says what is or may be missing. A message that leaves it out says
/// that something may be missing.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub enum Complete {
    /// Nothing is missing.
    Yes,
    /// Why something may be missing. A message has only the words of it.
    No(Missing),
    /// Nobody said it, so something may be missing.
    #[default]
    Unsaid,
}

impl Serialize for Complete {
    fn serialize<S: Serializer>(&self, to: S) -> Result<S::Ok, S::Error> {
        match self {
            Self::Yes => to.serialize_bool(true),
            Self::No(missing) => to.serialize_str(&missing.why),
            Self::Unsaid => to.serialize_unit(),
        }
    }
}

impl<'de> Deserialize<'de> for Complete {
    fn deserialize<D: Deserializer<'de>>(from: D) -> Result<Self, D::Error> {
        #[derive(Deserialize)]
        #[serde(untagged)]
        enum Read {
            Said(bool),
            Why(String),
            Unsaid(()),
        }
        Ok(match Read::deserialize(from)? {
            Read::Said(true) => Self::Yes,
            Read::Said(false) => Self::No("the plug-in says so".into()),
            Read::Why(why) => Self::No(why.into()),
            Read::Unsaid(()) => Self::Unsaid,
        })
    }
}

/// Something that can be looked up today, named by what it asks. Paths are relative to the root in which the work is done,
/// or absolute.
#[derive(Clone, Debug, PartialEq, Eq, Hash, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Question {
    /// `{"file": "path"}`: the content of a file, and whether it may be executed. For what is no regular file, it is what is
    /// there, such as a directory or a device. The engine answers it.
    File(String),
    /// `{"link": "path"}`: what is at a path itself: where a symbolic link points, or that it is no link. The engine answers
    /// it.
    Link(String),
    /// `{"dir": "path"}`: the names in a directory, and which are files or directories. Not what is in them. The engine
    /// answers it.
    Dir(String),
    /// `{"dir_without": ["path", ["name", …]]}`: the same without these names, such as those that the unit itself makes there.
    /// The engine answers it.
    DirWithout(String, Vec<String>),
    /// `{"others_in": ["path", ["name", …]]}`: the same, for a unit that makes these names there and the directory too. Where
    /// nothing is at the path, it has no other names, and the answer is that of an empty directory. The engine answers it.
    OthersIn(String, Vec<String>),
    /// `{"may": ["path", "write"]}`: whether the plug-in may do this with what is at a path: `read` a file or list a
    /// directory, `write` to a file or change the names in a directory, `run` a file or go through a directory. The answer
    /// is the kernel's for this user, and never comes from the mode. The engine answers it.
    May(String, String),
    /// `{"tree": "path"}`: a directory with all that is below it. The engine answers it.
    Tree(String),
    /// `{"variable": "NAME"}`: an environment variable, as the plug-in has it. The engine answers it, with a digest: it can
    /// hold a password, and an answer goes into the store ([`hidden`](crate::hidden)). Where a plug-in says the value, the
    /// engine takes the digest of it.
    Variable(String),
    /// `{"variables": null}`: the names of the variables that the plug-in has. The engine answers it, and puts it into the
    /// record of each run that it watched: no other question says that a variable was not there.
    Variables(()),
    /// `{"arguments": null}`: the arguments with which the plug-in was started. The engine answers it, and puts it into the
    /// record of each run that it watched, except where the client accepts the word of the plug-in.
    Arguments(()),
    /// `{"host": "cpus"}`: a fact of the machine that no path names. It has the same answer each time on one machine: `uname`
    /// (the kernel), `cpus` (how many the process may use), `processors` (which the machine has), `memory` (how much it is given), `identity` (its user, its groups
    /// and its umask), `limits` (its 16 limits), `nice` (its priority, where it asked for its own), `interfaces` (of the
    /// network), and `address 10.0.0.5` (whether the machine has it). The engine answers it.
    Host(String),
    /// `{"accepted": "host: cpus"}`: something that a run used, and that the engine could not see or does not compare,
    /// because the client accepts that. The engine answers it, with a text for as long as the client still accepts it.
    Accepted(String),
    /// `{"program": "name"}`: the file that `PATH` gives for this name, and its content. The engine answers it.
    Program(String),
    /// `{"on_path": "name"}`: the file that `PATH` gives for this name, without its content. A path below the root is given
    /// from the root. The engine answers it.
    OnPath(String),
    /// `{"place": "name"}`: where a place is ([`Reply::Plugin::places`]), or the root with the empty name. The engine answers
    /// it, and adds it to the record of each unit that knows it: one whose questions name it, or whose outputs have it in
    /// their bytes.
    Place(String),
    /// `{"output": ["unit", "name"]}`: an output of a unit. The engine answers it.
    Output(String, String),
    /// `{"made": null}`: all that the units of this build made. A plug-in names it among what an answer rests on, where the
    /// answer can change by the end of a unit and by nothing else. It has no answer, so no such answer is kept as a layer.
    Made(()),
    /// `{"units": null}`: the units of the project. `{"units": "unit"}`: the units that this unit makes, once it is
    /// settled. The plug-in answers it with a value that is a list of [`Unit`].
    Units(Option<String>),
    /// `{"asks": "unit"}`: what is known to matter before this unit runs. The plug-in answers it with a value that is an
    /// [`Asks`]. The engine puts it second in every record, so a question that comes or goes runs the unit.
    Asks(String),
    /// `{"may_keep": "unit"}`: may this unit be kept at all? The plug-in answers it with any text, such as `"yes"`, where it
    /// may, and with null where it may not. The engine asks it for each unit on every attempt, never keeps the answer for
    /// another one, and puts it first in every record.
    MayKeep(String),
    /// `{"own": ["kind", "of what"]}`: a question of the plug-in. The engine only compares its two texts.
    Own(String, String),
    /// `{"load": "project"}`: all that the load program read ([`Reply::Plugin::load`]), with what it started. A plug-in
    /// names it among what an answer rests on, where that answer comes from its load of the project. The engine answers it.
    Load(String),
    /// `{"view": "name"}`: a list of questions that a unit names ([`Unit::views`]). In another list it stands for all that the
    /// list has. What is known of a unit before it runs can rest on a list that the unit sees: such an answer holds while
    /// each question of the list has the answer that it had, in the same order. The engine answers it.
    View(String),
}

/// An entry of a list of what a unit sees and uses in part ([`Unit::sees`]).
#[derive(Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(untagged)]
pub enum Seen {
    /// `[question, answer]`: with its answer, where that can not change while the engine runs.
    Got(Question, Answer),
    /// The question alone, or another list. The engine finds the answers when it decides.
    Asked(Question),
}

/// Keys: each pair of one of the kinds and one of the names. Both are numbers that the plug-in chooses, such as the hash of a
/// text. Two texts with one number can cost a run, and never a wrong keep.
pub type Group = (Vec<u64>, Vec<u64>);

/// What a run used of the questions that its unit sees ([`Unit::sees`]).
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Used {
    /// What it looked for, found or not.
    #[serde(default)]
    pub keys: Vec<Group>,
    /// Whether it used the list itself: how long it is, or the place of something in it.
    #[serde(default, skip_serializing_if = "is_false")]
    pub list: bool,
}

/// Two answers to one question, of which the plug-in says where they differ.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Two<Q = Question> {
    /// The question.
    pub question: Q,
    /// The answer that a run got.
    pub then: Side,
    /// The answer of today.
    pub now: Side,
}

/// One of two answers.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Side {
    /// The answer, or false where the unit did not see the question.
    pub answer: Answer,
    /// The absolute path of a file with the content whose digest the answer is, where the engine has it. The plug-in may read
    /// it, and not change it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub file: Option<PathBuf>,
}

/// The program that loads the project, in the first line of the plug-in.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Load {
    /// The program and its arguments. It starts in the root, with the variables of the plug-in. Its first line is that of
    /// the plug-in, with the same name and version; then it answers `answer` requests until its input ends. It marks nothing.
    pub command: Vec<String>,
    /// The paths of what it reads and does not count, each with all below it, such as a directory that each run writes to.
    /// A path is from the root, or absolute. A question of an answer that names a path there still counts.
    #[serde(default)]
    pub leaves_out: Vec<String>,
}

/// A question with its answer: `[question, answer]`.
pub type Fact = (Question, Answer);

/// A question in a message: in full, or by its number.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(untagged)]
pub enum Named {
    /// Its place in the `names` lines of the side that says it.
    Number(usize),
    /// The question.
    Full(Question),
}

/// A unit of work.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Unit {
    /// Its name. It stays the same when its content changes.
    pub unit: String,
    /// Who asks where an answer depends on who asks, such as a program that holds many tests. Many units can have one
    /// asker. For a unit without one, no answer may depend on who asks.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub asker: Option<String>,
    /// One question that covers all that makes the view of the asker another one, such as the ordered list of what it can
    /// see. While its answer is the same, the engine does not ask what depends on the asker again if the answer for all
    /// ([`Full::by_asker`]) is the same too.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub standpoint: Option<Question>,
    /// The units that must be settled before this one, as far as that is known now.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub needs: Vec<String>,
    /// The units that it comes after, where they are in the run, and that it does not need: it is decided once each of them
    /// is settled as with `needs`, after whatever end, with all that its listing removed. One of them without a result keeps
    /// nothing from it, and a status does not say that it waits for them. Where such an order would close a circle, the
    /// engine drops it and says which. A name that is not listed orders nothing. No record holds this.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub after: Vec<String>,
    /// It makes other units. Once it is settled, the engine asks which, and a unit that needs this one needs them too.
    #[serde(default, skip_serializing_if = "is_false")]
    pub makes: bool,
    /// With `makes`: a unit that needs this one needs none of those that this one makes. It is ready once those are listed,
    /// and names each of them that it needs.
    #[serde(default, skip_serializing_if = "is_false")]
    pub needed_alone: bool,
    /// How many requests to run units may be open while this one runs, its own included.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub beside: Option<usize>,
    /// How long it may take. A request may take as long as its units together. Then the engine ends the plug-in, and starts
    /// it again. A unit that was alone in its request failed, and others are asked for again, each alone.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub time_ms: Option<u64>,
    /// What it sees and may use in part, in the order that counts for it. A question that comes again counts where it came
    /// first. Its run says which keys it used ([`Ran::used`]), and then the unit runs again only where one of those gives
    /// something else ([`Reply::Differs`]). How it sees something is a part of the question. An empty list is not the same as
    /// none: something can join it later.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub sees: Option<Vec<Seen>>,
    /// Lists with names, for what this unit and others see, such as what this one gives to a unit that needs it. A name counts
    /// in the whole project.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub views: BTreeMap<String, Vec<Seen>>,
    /// `"older": N`: it rests on what its last N runs with a complete record asked. The record of its next run also holds
    /// what they asked and this run did not, each with how many runs ago that was, and it decides as what the run asked
    /// does. An earlier record holds only if it has all of that too. For work that takes another way from run to run. With 0,
    /// it rests on what the run of its record asked.
    #[serde(rename = "older", default, skip_serializing_if = "is_zero")]
    pub carry_runs: usize,
    /// The paths, as an output's are given, at which a run of it, or of the units that it makes, can write or remove
    /// something, beside the outputs that its results name: of a unit that is new, or of one that makes others and removes
    /// the outputs of those that it no longer makes. A unit that read at such a path is decided after it, and a status
    /// says that such a unit waits for it while it is not settled. Without them nobody waits for a unit that never ran.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub writes: Vec<Below>,
    /// The paths, as an output's are given, of files that the host keeps beside the results of this unit and that a result
    /// need not name, such as a lock that a run which keeps nothing leaves as it is. The engine never takes such a file away,
    /// nor counts it as left by another result, only because the result that it puts back has none at that path
    /// ([`crate::engine::Engine::what_is_left`]). A result that has the path, or a directory above it, as an output still puts
    /// that back there. It holds as long as the project lists the unit: of a unit that it no longer has, what its results had
    /// at such a path counts as left like any other output.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub leaves: Vec<Below>,
}

/// What is known to matter before a unit runs.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Asks {
    /// The questions. The engine finds their answers before the unit runs and puts them in its record.
    #[serde(default)]
    pub asks: Vec<Question>,
    /// Whether nothing else can matter. The record of a run that asks something else is then never used.
    #[serde(default)]
    pub complete: Complete,
}

/// What the engine says to a plug-in.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", deny_unknown_fields)]
pub enum Request {
    /// The next questions of the engine that have numbers. There is no reply. Only a plug-in that asked for `numbers` gets
    /// such lines, and each other message to it then has the numbers.
    Names(Vec<Question>),
    /// Today's answers to these questions. The reply is [`Reply::Answers`], in the same order. One such request at most is
    /// open.
    Answer {
        /// Who asks: [`Unit::asker`], or null where the question is asked for all.
        asker: Option<String>,
        /// What is asked.
        questions: Vec<Named>,
        /// Values that the plug-in gave before and that are still good, or that it gave just now: of what these questions
        /// rested on before, and of what the plug-in asked for with [`Given::First`].
        values: Vec<Handed<Named>>,
    },
    /// The same for several askers at once, without values. The reply is one [`Reply::Answers`], with the answers for the
    /// first asker, then those for the second. Only a plug-in that says `askers` gets such a request.
    AnswerMany(Vec<Asker<Named>>),
    /// Do the work of these units. The reply is any number of [`Reply::Facts`], [`Reply::Shared`] and [`Reply::Ran`]
    /// lines, with one `ran` for each unit as soon as it ends, and then [`Reply::Done`]. Several such requests can be open.
    Run {
        /// The number of this request.
        id: u64,
        /// Any units that are ready. None of them needs another one of them.
        units: Vec<Do>,
    },
    /// The engine has taken the end of the [`Request::Run`] with this number, and looks at nothing that its units used for their
    /// records any more. So the plug-in can change or delete it. It comes once for each request that ended, and there is no
    /// reply. Only a plug-in that asked for `taken` gets such lines.
    Taken(u64),
    /// `{"all_out": null}`: the engine gives out no more units before one of the open [`Request::Run`] ends, or another run
    /// in this project does. It comes once after the last of them, and there is no reply. Only a plug-in that asked for
    /// `all_out` gets such lines.
    AllOut(()),
    /// Under which keys do these answers give something else? The reply is [`Reply::Differs`], in the same order. The engine
    /// asks it only about questions in [`Unit::sees`], once for each two answers, and keeps the reply for this version of the
    /// plug-in. Where one answer is false, that is every key that the other one gives.
    Differs(Vec<Two<Named>>),
}

/// `{"asker": …, "questions": […]}`: what is asked for one asker.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Asker<Q = Question> {
    /// Who asks: [`Unit::asker`].
    pub asker: String,
    /// What is asked.
    pub questions: Vec<Q>,
}

/// A value that the engine hands back: `{"question": …, "value": …}` or `{"question": …, "file": "…"}`.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Handed<Q = Question> {
    /// The question whose answer had it.
    pub question: Q,
    /// The value as [`Full::value`] gave it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<Rc<Value>>,
    /// The absolute path of a file with the content that [`Full::file`] gave. The plug-in may read it, and not change it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub file: Option<PathBuf>,
}

/// A unit that has to run.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Do {
    /// Its name.
    pub unit: String,
    /// Why it has to run.
    pub why: Why,
    /// The outputs of its newest result, for work that can go on from there. That result need not be good any more.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub outputs: BTreeMap<String, Before>,
    /// A result of another store that the plug-in takes over in place of a run, where there is one ([`TakeOver`]).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub take_over: Option<TakeOver>,
    /// Of a unit that may take over a result ([`Engine::take_over`](crate::engine::Engine::take_over)), what its decision
    /// found as if it were not forced, also where it takes over nothing.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub found: Option<Unforced>,
}

/// A result of another store that a unit takes over in place of a run ([`Engine::take_over`](crate::engine::Engine::take_over)).
/// The plug-in does not run the unit: it makes only what differs between the two stores, and says how the answers to these
/// questions change by that ([`Ran::replaced`]). The record that the engine writes is that result with those answers, and
/// with the outputs of the `ran` line. Where an output of the result is not there as it was, or where the answer before is
/// not the one that the result has, the record is not complete, and the next run runs the unit.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct TakeOver {
    /// The name of that result's record.
    pub record: String,
    /// Own questions of the plug-in whose answers it changes.
    pub questions: Vec<Question>,
}

/// What the decision of a unit found as if the unit were not forced ([`Do::found`]).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Unforced {
    /// How the unit would end, in the words of a status: `["holds", text]`, `["restores", {"restores": [names]}]` with the
    /// outputs that are not in their places, `["runs", why]`, or `["unknown", text]` where the record rests on the load of
    /// the project. The plug-in is not asked where outputs go back, nor the store whether it has them, so a restore can
    /// still fail or run the unit.
    pub end: (String, Words),
    /// The newest record of this store whose answers hold, where one does.
    pub own: Option<Holding>,
    /// The same of each store whose results serve here too, in the order in which they were given, each by itself.
    pub keep_from: Vec<Option<Holding>>,
}

/// Why a unit would end as it does ([`Unforced::end`]).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(untagged)]
pub enum Words {
    /// The outputs that would be put back.
    Restores {
        /// Their names.
        restores: Vec<String>,
    },
    /// Why it would run.
    Why(Why),
    /// A text.
    Text(String),
}

/// A record whose answers hold ([`Unforced`]).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Holding {
    /// Its name.
    pub record: String,
    /// Whether its outputs are in their places.
    pub outputs: Lying,
}

/// Where the outputs of a record are ([`Holding`]).
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Lying {
    /// Each is in its place, with the content of the record.
    InPlace,
    /// One or more would have to be put back.
    PutBack,
}

/// An output of an earlier run.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Before {
    /// `{"path": "…"}`: the absolute path of a file or a directory with this content, which is where the output was or in
    /// the store. The plug-in may read it, and not change it.
    Path(PathBuf),
    /// `{"text": "…"}`: a short value.
    Text(String),
}

/// What a plug-in says.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", deny_unknown_fields)]
pub enum Reply {
    /// The first line of every plug-in, before it is asked anything.
    Plugin {
        /// The version of these messages, [`SPEAKS`].
        speaks: u32,
        /// The name of the plug-in.
        name: String,
        /// Changes whenever an old record or an old answer can no longer be compared with a new one: another way to
        /// record, or another meaning of a question. Nothing that another version made is used.
        version: String,
        /// How many [`Request::Run`] can be open. While that many are, the engine asks nothing else.
        #[serde(default = "one")]
        takes: usize,
        /// Whether the engine says when it needs what the units of a request used no more ([`Request::Taken`]).
        #[serde(default)]
        taken: bool,
        /// Whether the engine says when it has given out all units that can run now ([`Request::AllOut`]). A program that does
        /// many units in one process then knows when it has them all.
        #[serde(default)]
        all_out: bool,
        /// Whether the engine says questions by their numbers.
        #[serde(default)]
        numbers: bool,
        /// Whether one request may hold the questions of several askers ([`Request::AnswerMany`]).
        #[serde(default)]
        askers: bool,
        /// The places that it names beside the root, each by its path from the root, such as `{"lib": "build/lib"}`.
        /// An output below one of them is named `{"path": ["lib", "…"]}`, and is put back wherever the place is then.
        #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
        places: BTreeMap<String, String>,
        /// The variables of which the plug-in itself hears which unit reads them. Else a unit that is given a variable with the
        /// location of a place in it, by whichever process, counts as one that knows where the place is.
        #[serde(default, skip_serializing_if = "Vec::is_empty")]
        hears: Vec<String>,
        /// A program that loads the project as the plug-in does, and answers the questions whose answers rest on
        /// [`Question::Load`]. It runs no unit. The engine starts it under the recorder, beside the plug-in, in each run.
        #[serde(default, skip_serializing_if = "Option::is_none")]
        load: Option<Load>,
        /// What it hears and checks that an earlier plug-in of the same version did not. Each record has their names, and one that was
        /// made without an ability that concerns it is not used.
        #[serde(default, skip_serializing_if = "Vec::is_empty")]
        abilities: Vec<Ability>,
    },
    /// The next questions of the plug-in that have numbers.
    Names(Vec<Question>),
    /// The answers, in the order asked.
    Answers(Vec<Given<Named>>),
    /// For each two answers, every key under which they give something else, also one that only the first gave, and one whose
    /// content the plug-in can not compare. Null where it does not know: then it is every key.
    Differs(Vec<Option<Vec<Group>>>),
    /// Facts to which [`Asked::Fact`] refers. They are numbered from 0 on, over all such lines since the plug-in started.
    Facts(Vec<Asked<Named>>),
    /// Questions that belong to no unit alone, such as those of the start-up of one process.
    Shared {
        /// The name that [`Ran::shared`] uses. No two processes have the same.
        name: String,
        /// The questions.
        asked: Vec<Asked<Named>>,
    },
    /// A unit ended.
    Ran(Box<Ran<Named>>),
    /// Nothing more comes for the `run` with this number.
    Done(u64),
    /// The plug-in cannot do what it was asked.
    Failed(String),
}

/// An answer from a plug-in.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(untagged)]
pub enum Given<Q = Question> {
    /// The answer alone. The engine asks again on each attempt.
    Answer(Answer),
    /// The answer with more.
    Full(Full<Q>),
    /// `{"first": […]}`: the plug-in needs the values of these questions to answer. The engine finds them and asks again
    /// with them.
    First {
        /// Questions of the plug-in.
        first: Vec<Q>,
    },
}

/// `{"answer": …, "value": …, "rests_on": […], "complete": true}`.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Full<Q = Question> {
    /// The answer. Where it is left out, it is the digest of the value or of the file.
    #[serde(default, deserialize_with = "given", skip_serializing_if = "Option::is_none")]
    pub answer: Option<Answer>,
    /// What a reader sees beside the answer when it is the reason of a run. It is never compared, and never written: it can
    /// show what the plug-in was given. So a reason has it for what was answered in this process.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub text: Option<String>,
    /// What the plug-in wants back. The engine keeps it with the answer.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub value: Option<Value>,
    /// The path of a file that holds what the plug-in wants back, in place of a large value. The engine takes a copy.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub file: Option<PathBuf>,
    /// The answer depends on who asks, and the engine then asks for each asker. An answer beside this is the answer for
    /// all: what everything that anyone can see says, in order, so that nothing changes for one asker and not for it.
    #[serde(default, skip_serializing_if = "is_false")]
    pub by_asker: bool,
    /// The cheaper questions on which the answer rests. They name the list or the set that was looked through, and what
    /// was looked for and is not there, not only what was found. Where they are not all ([`Full::complete`]), each counts in
    /// this run: a unit that got the answer is decided again where another one writes there after that.
    #[serde(default = "Vec::new", skip_serializing_if = "Vec::is_empty")]
    pub rests_on: Vec<Q>,
    /// Whether `rests_on` names all. The engine then keeps the answer, and next time asks those questions in its place, for
    /// as long as their answers stay the same.
    #[serde(default)]
    pub complete: Complete,
}

fn given<'de, D: Deserializer<'de>>(from: D) -> Result<Option<Answer>, D::Error> {
    Answer::deserialize(from).map(Some)
}

fn one() -> usize {
    1
}

/// Something a unit asked while it ran.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(untagged)]
pub enum Asked<Q = Question> {
    /// The number of a fact that a [`Reply::Facts`] line gives, before the end of this `run`.
    Fact(usize),
    /// `[question, answer]`: with the answer that the run got.
    Got(Q, Answer),
    /// `[question, answer, text]`: with [`Full::text`].
    Said(Q, Answer, String),
    /// `{"question": question, "as_of": time}`: as [`Asked::Alone`], from a plug-in that knows a moment at which the
    /// answer was all that the run had got until then, and after which the run did not look again. It is a time of the
    /// system clock in nanoseconds. What changed before it is then no doubt, such as what the run itself wrote before it
    /// looked, or what changed while the unit waited in its process.
    AsOf {
        /// The question in full.
        question: Question,
        /// That moment.
        as_of: u64,
        /// Whether the run itself made, moved or removed names there, so that the times of that place say nothing of
        /// anybody else. The answer is then taken where it is the same as before the run. Where the engine has none from
        /// before, which is so for a question that no record of the unit has yet, the times count all the same.
        #[serde(default, skip_serializing_if = "is_false")]
        wrote_there: bool,
    },
    /// The question alone, in full, where the engine is the one that answers it. The engine finds the answer after the run.
    Alone(Question),
}

/// Files that a process opened and used only in part, or directories whose files the plug-in answers for, such as its own
/// memory of earlier runs.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Part<Q = Question> {
    /// Their paths. That of a directory stands for all that is below it.
    pub files: Vec<String>,
    /// The questions that stand for them all. They count for the unit, and the content of a file as a whole does not.
    pub asked: Vec<Asked<Q>>,
    /// Whether the program uses these files only because it starts, such as its own binary. They then go out only as far as the
    /// engine saw that no use of them came after the program looked at `$INCREMENTAL_MARK/ready/<unit>`, right before the
    /// unit's own code. Where nobody saw such a look they all count as a whole. What lies at the path of such a file, such as a
    /// link, goes out with it. The questions in `asked` count in each case.
    #[serde(default, skip_serializing_if = "is_false")]
    pub start: bool,
    /// The questions that stand for the bytes of the files of the start, where the unit used them after it too: read them, started
    /// them again or handed them to another program. They count then beside `asked`, if the engine saw that each file was one and
    /// the same at each use. Without them, and where it was not, such a file counts as a whole.
    #[serde(default = "Vec::new", skip_serializing_if = "Vec::is_empty")]
    pub after: Vec<Asked<Q>>,
    /// The programs whose own memory these files are, such as a compiler and its cache, each by the path of its file. Where any
    /// is named, the files go out only as far as the engine saw that no other program used them, or used what one of these did
    /// there. Its bytes have to be in the record of the unit; else it is as any other program. Where nobody watched, all count.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub by: Vec<String>,
    /// Files that say that the memory can have given the result of work that nobody watched, as a cache that keeps how a test
    /// ended. Where anything of the unit looked at one of these paths, in whatever way and also where nothing was there, only
    /// those files of the part go out that were not there whenever the unit looked: the memory gave it nothing, so it did that
    /// work itself. These paths never go out then. Where nobody watched, nobody knows, so nothing goes out.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub unless: Vec<String>,
}

impl<Q> Part<Q> {
    /// Whether these files go out only as far as the engine saw how they were used.
    pub fn is_seen(&self) -> bool {
        self.start || !self.by.is_empty() || !self.unless.is_empty()
    }
}

/// How a unit ended.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Ended {
    /// It has a result, which may be kept.
    Done,
    /// It has no result. This is recorded and never kept, and what needs this unit cannot run.
    Failed,
    /// It did not run to its end, because of another unit in its process. The engine asks for it again.
    NotRun,
    /// It did not run, because another run in this project may have changed what it reads or made it since it was decided.
    /// The engine looks at all anew, takes the records that came since, and decides the unit once more.
    Again,
}

/// What the engine wants to do with the outputs of a unit, and so what another run may not do meanwhile.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Use {
    /// It leaves them as they are and says that they are good: nobody may write them.
    Keep,
    /// It puts them back: nobody may read or write them.
    PutBack,
}

/// Whether another run in this project keeps the engine from a [`Use`].
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Claim {
    /// None does, and none was there since the unit was decided.
    Mine,
    /// None does now, but one was there: the unit has to be decided once more.
    Again,
    /// One does.
    Busy,
}

/// Who saw everything that a process did.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum Observer {
    /// `"engine"`: the engine watched the process.
    Engine,
    /// `"plug-in"`: the plug-in, or the language, knows of no way in which this unit can use something unseen.
    PlugIn,
    /// `"user"`: nobody ran the unit. The user gave these outputs as its result, for the answers of that moment, and nobody
    /// knows what else a run would use.
    User,
}

/// What a run changed where no output of it is, where it looked after that, and when it ran ([`Ran::own`]). A path is where the
/// thing really is: its directory without a link on the way, then its name. It counts from the root, or from the root of the
/// file system.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Own {
    /// Each path that it made, changed, renamed or removed. A directory that it only made ends with `/`: what is below that
    /// stays as it was. Any other path stands for all below it too, and `/` for every place: a unit that wrote where nobody knows
    /// says that. An output of the unit counts without being named here.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub changed: Vec<String>,
    /// Those of its own places at which it looked after that.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub seen: Vec<String>,
    /// The directories that it made and listed after that: whoever makes or removes an entry there changes what it saw.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub listed: Vec<String>,
    /// Every directory whose names it read, whoever made it, also by a program that it started. Not one whose names it read only
    /// before it changed anything there itself, if what it read was then still there, and is there at the end but for its own. All of
    /// it is left out where nobody knows all of them. It says nothing without `ended`, and a directory that changed later than 10 ms
    /// before that was changed by somebody else: whoever compares names at the end takes `ended` before that.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub lists: Option<Vec<String>>,
    /// A moment before it did anything, in nanoseconds of the system clock. Where it is left out, the one counts at which the
    /// engine gave the unit out: units of one request that run one after the other then all count as run at the same time.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub began: Option<u64>,
    /// A moment after all that it did. Where it is left out, the one counts at which the engine heard of its end.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub ended: Option<u64>,
    /// For a path that it changed, also an output, the moment of the last call that changed it, in nanoseconds of the system
    /// clock and taken before the call: one that wrote, made, renamed, removed or set rights or times there, and for a
    /// directory one that made or removed a name in it. A file that it read and changed counts as the run left it only where
    /// its time is at most 10 ms after that moment; else somebody else can have changed it after the unit. Where the moment is
    /// left out for a path that the unit changed, the engine does not take what is there as the unit's.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub changed_at: BTreeMap<String, u64>,
}

impl Own {
    /// Whether this path of [`Own::changed`] stands for all below it too.
    pub(crate) fn has_below(path: &str) -> bool {
        !path.ends_with('/') || path == "/"
    }
}

/// How a unit ran.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Ran<Q = Question> {
    /// Its name.
    pub unit: String,
    /// How it ended.
    pub ended: Ended,
    /// How the language says that, or why it failed. It is for a reader.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub word: Option<String>,
    /// Its outputs by name.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub outputs: BTreeMap<String, Output>,
    /// What its run left at outputs of these names, as the plug-in saw it once the run was over ([`Left`]). The engine keeps
    /// such an output only where its store reads that there. Else the record is not complete, and the next run starts the unit:
    /// somebody can have written in its place between the end of the run and that read. An output that is not named here is
    /// kept as the store reads it.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub left: BTreeMap<String, Left>,
    /// For a file of an output, by its whole path as the engine finds it, also in an output that is a directory: a file of the
    /// host's own with the same bytes, such as its cache's copy. The store keeps that file itself in place of a copy of its own,
    /// as another name of it, where it is no link, nobody may write it, it is this user's on the file system of the store, and
    /// the engine finds the same bytes in it. Else the store copies the output, as it does where the host names none.
    /// It is boxed, as [`Ran::own`] is, so that a [`Reply`] stays small.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub copies: Box<BTreeMap<PathBuf, PathBuf>>,
    /// What it asked.
    #[serde(default = "Vec::new", skip_serializing_if = "Vec::is_empty")]
    pub asked: Vec<Asked<Q>>,
    /// The files that it or its process opened and that it used only in part.
    #[serde(default = "Vec::new", skip_serializing_if = "Vec::is_empty")]
    pub parts: Vec<Part<Q>>,
    /// Which keys it used of what its unit sees ([`Unit::sees`]), whichever question gives them. Where it is left out, it used
    /// all of it.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub used: Option<Used>,
    /// The questions whose answer this run itself changed. The answer of after the run counts, and the next run compares with
    /// it. One of the plug-in is which run of this unit was the last, for a unit that adds to its last result: `asked` has its
    /// answer. One of the engine is `{"file": "path"}` for a file that the unit read and also wrote and that is no output,
    /// such as a counter: the engine looks there once the unit ended, so it is not in `asked`.
    #[serde(default = "Vec::new", skip_serializing_if = "Vec::is_empty")]
    pub sets: Vec<Q>,
    /// The paths that it made or changed and that no output of it stands for, as an output's path is given. Compile-time
    /// code of a language writes such files, and the plug-in names none of them. They count for one thing alone: a unit that
    /// asks about such a path reads from this one, so it is decided again once this one has ended ([`crate::drive`]). They
    /// are no outputs: nothing is kept of them, nothing is put back, and two units may write the same one.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub touched: Vec<Below>,
    /// Of `touched`, each directory that it only made: nothing was there before it made it, and what it changed below it,
    /// `touched` names apart. So it wrote over no output of another unit below such a directory; one at the directory or above
    /// it counts as written over, as at any other path of `touched`. Where several units write into a directory that is not
    /// there yet, the first of them makes it for all.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub only_made: Vec<Below>,
    /// The places that are its own doing and that no output of it stands for, where it looked at them after it had changed
    /// them. A look at such a place is in no question of the record. Another unit that changed the place while this one ran
    /// can have left what it found there: then nobody knows on what it rests, and its record is not used ([`crate::races`]).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub own: Option<Box<Own>>,
    /// The names of the [`Reply::Shared`] lines that count for it, before or after this line.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub shared: Vec<String>,
    /// Of a unit that took over a result ([`Do::take_over`]): `[question, before, after]` for each of its questions, with the
    /// answer before the plug-in made what it makes in place of the run, and the answer after that. Both are of one look.
    #[serde(default = "Vec::new", skip_serializing_if = "Vec::is_empty")]
    pub replaced: Vec<(Q, Answer, Answer)>,
    /// Of such a unit: `[question, answer]` for own questions of the plug-in that its record has beside those of the result,
    /// with the answer after the plug-in made what it makes. Where the result has the question with that answer already, it
    /// stays as it is.
    #[serde(default = "Vec::new", skip_serializing_if = "Vec::is_empty")]
    pub added: Vec<(Q, Answer)>,
    /// Whether everything that this run used is noted, here or in the shared lines or in [`Asks::asks`]. Where this is left
    /// out, [`Asks::complete`] counts in its place. A record is never used where this says no.
    #[serde(default)]
    pub complete: Complete,
    /// Who saw everything that the process did, and vouches that no use is missing. A plug-in can say only
    /// [`Observer::PlugIn`], or [`Observer::User`] for a result that no run made, and the engine says the other. Where it is
    /// left out nobody did, and the record is never used.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub observed_by: Option<Observer>,
    /// How long it took.
    #[serde(default)]
    pub took_ms: u64,
    /// The files whose bytes the plug-in read whole for this unit, each with what it holds as the engine writes it. The engine
    /// takes each that its own rules would let it keep for its stamp ([`crate::world::World::learn_read`]) as a file that it read
    /// itself, and so does not read it again where a look finds that stamp. It reads the others itself.
    #[serde(default = "Vec::new", skip_serializing_if = "Vec::is_empty")]
    pub read: Vec<Read>,
    /// The time of each file system of its outputs when the engine got this line ([`crate::clock`]). The plug-in waited until
    /// the clock moved after the unit's last write, so an output with this time or a later one changed after the unit ended.
    /// The engine sets it, or takes it when it hears of the end where nobody did. It drops it where an output is in doubt, or
    /// where the unit did not end well.
    #[serde(skip)]
    pub said_at: Option<Said>,
}

impl<Q> Ran<Q> {
    /// What the unit made or changed: its outputs, the files in `sets`, whose path `file` gives, and `touched`.
    pub(crate) fn wrote_where(&self, file: impl Fn(&Q) -> Option<String>) -> Vec<Output> {
        let below = |path| Output::Path(Below { place: String::new(), path });
        let touched = self.touched.iter().cloned().map(Output::Path);
        self.outputs.values().cloned().chain(self.sets.iter().filter_map(file).map(below)).chain(touched).collect()
    }
}

impl Ran {
    /// What the unit made or changed: its outputs, and the files in `sets`.
    pub fn wrote(&self) -> Vec<Output> {
        self.wrote_where(Question::file)
    }
}

impl Question {
    /// The path of `{"file": "path"}`.
    pub(crate) fn file(&self) -> Option<String> {
        if let Self::File(path) = self { Some(path.clone()) } else { None }
    }
}

/// A file that a plug-in read whole for a unit ([`Ran::read`]). Each part has to be there.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Read {
    /// Its path, as a question names it.
    pub path: String,
    /// The stamp of the open file before the read.
    pub before: Stamped,
    /// The stamp of the open file after the read. Where it is another one than `before`, the file changed while it was read.
    pub after: Stamped,
    /// The time of the system clock right before the look that gave `before`, in nanoseconds since 1970.
    pub at: u64,
    /// Whether somebody had the file open for writing when it was read. One who can't tell says so, too.
    pub written_to: bool,
    /// What it holds, as the engine writes it ([`crate::world::digest`]): the digest of its bytes, with ` x` behind it for a
    /// file that may be executed.
    pub content: String,
}

/// The stamp of a file as a plug-in gives it ([`crate::world::Stamp`]), from `fstat(2)`.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Stamped {
    /// `st_dev`.
    pub device: u64,
    /// `st_ino`.
    pub inode: u64,
    /// `st_size`.
    pub size: u64,
    /// `st_mode`.
    pub mode: u32,
    /// `st_ctime` and its nanoseconds.
    pub changed: (i64, i64),
    /// `st_mtime` and its nanoseconds.
    pub modified: (i64, i64),
}

/// What a run left at the place of an output ([`Ran::left`]).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Left {
    /// `{"digest": "…"}`: its content as the engine writes it ([`crate::world::content`]). Of a file the digest of its bytes is
    /// enough, also where its owner may run it; of a directory or a link it is that content alone.
    Digest(String),
    /// `{"stamp": {…}}`: the stamp of a plain file at the place itself. The store's read of it has to find this stamp, before
    /// the read and after it. It never holds for a directory or a link, also not for a link to a file.
    Stamp(Stamped),
}

/// An output of a unit.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Output {
    /// `{"path": "…"}`: a file or a directory below the root, or `{"path": ["place", "…"]}`: one below another place
    /// ([`Reply::Plugin::places`]). The engine keeps a copy and can put it back, where the place is then.
    Path(Below),
    /// `{"text": "…"}`: a short value.
    Text(String),
}

/// What a host says to the engine that it drives.
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case", deny_unknown_fields)]
pub enum Host {
    /// As [`Reply::Names`].
    Names(Vec<Question>),
    /// Today's answers that the host already has, for the next `hold` only. The engine does not ask for them.
    Found {
        /// For whom they are the answers, or null for all.
        asker: Option<String>,
        /// The answers.
        facts: Vec<(Named, Given<Named>)>,
    },
    /// Which of these units hold? The host has settled all that they need. The reply is one [`Told::Verdict`] for each, in
    /// the same order, and then [`Told::Done`].
    Hold {
        /// The units.
        units: Vec<Unit>,
    },
    /// Give out the results of these units, for which the last `hold` said `keep` or `restore`: put each output in its
    /// place. The reply is as for `hold`. A unit gets `run` where a result can no longer be given out.
    Give {
        /// Their names.
        units: Vec<String>,
    },
    /// As [`Reply::Facts`], for units that the host ran.
    Facts(Vec<Asked<Named>>),
    /// As [`Reply::Shared`].
    Shared {
        /// As in [`Reply::Shared`].
        name: String,
        /// As in [`Reply::Shared`].
        asked: Vec<Asked<Named>>,
    },
    /// As [`Reply::Ran`], for a unit about which the host asked with `hold` before it ran, and not again until
    /// [`Host::Done`] is answered.
    Ran(Box<Ran<Named>>),
    /// The host has said all that it ran. The engine keeps the records. The reply is a [`Told::Verdict`] with `run` for each
    /// unit whose result it gave out before something was withdrawn, and then [`Told::Done`]. Such a unit is to be held again.
    Done,
}

/// What the engine says to a host.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Told {
    /// What to do with a unit.
    Verdict {
        /// Its name.
        unit: String,
        /// What to do.
        verdict: Verdict,
    },
    /// Nothing more comes for this request.
    Done,
    /// The engine cannot do what it was asked.
    Failed(String),
}

/// What to do with a unit.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Verdict {
    /// An earlier result is still good, and each output is in its place.
    Keep {
        /// Who vouches that nothing is missing from its record.
        observed_by: Observer,
        /// The outputs of that result.
        outputs: BTreeMap<String, Kept>,
    },
    /// An earlier result is still good, but an output is not in its place or has other bytes there. The store has it.
    Restore {
        /// Who vouches that nothing is missing from its record.
        observed_by: Observer,
        /// The outputs of that result.
        outputs: BTreeMap<String, Kept>,
    },
    /// It has to run.
    Run(Why),
}

/// An output as a record holds it.
#[derive(Clone, Debug, PartialEq, Eq, Hash, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Kept {
    /// `{"path": ["…", "content"]}`: where it is, as in [`Output::Path`], and the answer to the question for its content.
    Path(Below, String),
    /// `{"text": "…"}`: a short value.
    Text(String),
}

/// Why a unit runs. This is what is wrong with its newest record, and with that of its last good run where it has one.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Why {
    /// It has no record.
    NoRecord,
    /// The record may not be used, whatever is found today: `{"excluded": {"kind": "failed", "why": "it failed"}}`.
    Excluded(Excluded),
    /// The first question whose answer is not the same today.
    Changed {
        /// The question.
        question: Question,
        /// What its run found.
        then: Answer,
        /// What is found today.
        now: Answer,
        /// The text of what its run found, where the plug-in gave one.
        #[serde(default, skip_serializing_if = "Option::is_none")]
        then_text: Option<String>,
        /// The text of what is found today.
        #[serde(default, skip_serializing_if = "Option::is_none")]
        now_text: Option<String>,
    },
    /// The first question that it sees whose answer gives something else under a key that its run used.
    Used {
        /// The question.
        question: Question,
        /// What its run found, or false where it did not see the question.
        then: Answer,
        /// What is found today, or false where it does not see the question.
        now: Answer,
        /// The key, as its kind and its name. It is left out where every key counts.
        #[serde(default, skip_serializing_if = "Option::is_none")]
        key: Option<(u64, u64)>,
    },
    /// Everything is the same, but this output is not in its place, and the store does not have it.
    OutputLost(String),
}

/// Why an output of a result that holds is not put in its place: the unit has no result then, and it does not run. A run
/// says this where it fails such a unit, and a status where it says that the run would fail it.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Unplaced {
    /// The name of the output.
    pub output: String,
    /// Where the system refused: a directory that can not be written in, or the place of the output. Where the plug-in
    /// refused ([`Step::Refused`]), the place of the output.
    pub path: String,
    /// The number of the error, where the system gave one.
    pub errno: Option<i32>,
    /// The error, as the system says it, with whose result left a file that is in the way, or the plug-in's words where it
    /// refused.
    pub error: String,
    /// What could not be done.
    pub step: Step,
}

/// What could not be done with an output.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Step {
    /// To put it in its place.
    Put,
    /// To read what is in its place.
    Read,
    /// To put it in its place, which the plug-in refused ([`PutAnswer::Refuse`]).
    Refused,
}

impl Unplaced {
    /// The output of this name, which the system did not let the run put in its place, at this path with this error.
    pub fn put(output: &str, path: &std::path::Path, error: &std::io::Error) -> Self {
        Self::new(output, path, error, Step::Put)
    }

    /// The output of this name, whose place the system did not let the run read, at this path with this error.
    pub fn read(output: &str, path: &std::path::Path, error: &std::io::Error) -> Self {
        Self::new(output, path, error, Step::Read)
    }

    /// The output of this name, at this place, which the plug-in does not let the run put back, in its words.
    pub fn refused(output: &str, path: &std::path::Path, words: &str) -> Self {
        let path = path.to_string_lossy().into_owned();
        Self { output: output.to_owned(), path, errno: None, error: words.to_owned(), step: Step::Refused }
    }

    fn new(output: &str, path: &std::path::Path, error: &std::io::Error, step: Step) -> Self {
        let errno = error.raw_os_error();
        let text = error.to_string();
        // The system's words, without the number that `errno` has.
        let error = match errno {
            Some(number) => text.strip_suffix(&format!(" (os error {number})")).unwrap_or(&text).to_owned(),
            None => text,
        };
        Self { output: output.to_owned(), path: path.to_string_lossy().into_owned(), errno, error, step }
    }
}

impl fmt::Display for Unplaced {
    fn fmt(&self, to: &mut fmt::Formatter) -> fmt::Result {
        let doing = match self.step {
            Step::Put => "put back",
            Step::Read => "read",
            Step::Refused => return write!(to, "its output {} is not put back: {}", self.output, self.error),
        };
        write!(to, "its output {} can not be {doing}: {}: {}", self.output, self.path, self.error)
    }
}

/// An output of a unit whose result holds, which the run would put back in its place ([`crate::plugin::Plugin::before_put`]).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct ToPut {
    /// The name of the output.
    pub name: String,
    /// Its place.
    pub at: PathBuf,
    /// The file in the store that holds what would be put there, where that is one file, which the plug-in may read and not
    /// change.
    pub file: Option<PathBuf>,
}

/// What the plug-in says of an output that the run would put back ([`crate::plugin::Plugin::before_put`]).
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum PutAnswer {
    /// Put it back.
    Put,
    /// Put it back as another name of the store's file of each file in it, where the system lets that name be made and the
    /// file's rights fit what is put there: no right to run where a file is put, the owner's where a program is. Each other
    /// file is put back as a copy, as [`PutAnswer::Put`] puts it. Whoever writes through such a name writes the store's
    /// file, which the store finds with other bytes before it gives the file out again.
    Link,
    /// Put nothing of the unit back, in these words: the unit has no result, and it does not run ([`Step::Refused`]).
    Refuse(String),
    /// Leave what is in its place as it is, and keep the unit, with this note to the user. Only for an output that no unit
    /// reads: one that the plug-in writes beside a result for itself.
    Leave(String),
}

fn is_false(value: &bool) -> bool {
    !value
}

fn is_zero(value: &usize) -> bool {
    *value == 0
}

#[cfg(test)]
mod tests {
    /// The author of a plug-in learns the forms of questions from the README alone.
    #[test]
    fn the_readme_names_each_form_of_a_question() {
        let (source, readme) = (include_str!("message.rs"), include_str!("../README.md"));
        let forms = source.split_once("pub enum Question {").and_then(|(_, rest)| rest.split_once("\n}")).unwrap().0;
        let names: Vec<String> = forms
            .lines()
            .filter_map(|line| {
                line.trim().split_once('(').filter(|(name, _)| name.bytes().all(|b| b.is_ascii_alphabetic()))
            })
            .map(|(name, _)| {
                let words = name.char_indices().map(|(at, letter)| match letter {
                    'A'..='Z' if at > 0 => format!("_{}", letter.to_ascii_lowercase()),
                    _ => letter.to_ascii_lowercase().to_string(),
                });
                words.collect()
            })
            .collect();
        assert!(names.len() >= 22 && names.contains(&"dir_without".to_owned()), "{names:?}");
        let lacks: Vec<_> = names.iter().filter(|name| !readme.contains(&format!("`{{\"{name}\": "))).collect();
        assert!(lacks.is_empty(), "the README does not name {lacks:?}");
    }
}
