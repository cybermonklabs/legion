//! Why a record is not used: as a kind, by which a program can tell one reason from another, and in words for a reader. And what is
//! known of the change behind that ([`News`]).
//!
//! The words can change with any version. Who acts on a reason reads the kind, and what stands beside it.

use crate::message::{Question, Step, Unplaced};
use serde::{Deserialize, Serialize};
use std::fmt;

/// Why a record may not be used, whatever is found today: `{"kind": "failed", "why": "it failed"}`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Excluded {
    /// What it is.
    #[serde(flatten)]
    pub kind: NotUsed,
    /// The same in words.
    pub why: String,
}

/// What stands against a record.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum NotUsed {
    /// Its run failed.
    Failed,
    /// It may miss something on which its run rests. The gap says what.
    Incomplete(Gap),
    /// Nobody vouches that all is in it that its run did.
    Unseen,
    /// Another plug-in made it, or another version of this one, or a version that could miss something of its unit
    /// ([`crate::ability::Ability`]).
    Version,
    /// It was withdrawn, or reuse is switched off, or a withdrawal is lost.
    Withdrawn,
    /// Whoever started the run asked for the unit to run.
    Asked,
    /// It rests on the load of the project, which does not hold in this run.
    Load,
    /// This changed while the unit was decided.
    Moved {
        /// The question whose answer changed.
        question: Question,
    },
    /// An earlier run asked something that this record does not have, or may have ([`crate::message::Unit::carry_runs`]).
    Lacks,
    /// What its unit saw through a view can not be compared with what it sees now.
    View,
    /// Its unit looked where a file or a directory is that a result of another one left, and that may not be there from nothing.
    LeftBehind {
        /// The file or the directory.
        path: String,
        /// The unit whose result left it.
        unit: String,
    },
    /// An output of it can not be put back or used where it is. The gap is one of those that name an output.
    Output(Gap),
}

/// What is known of the change for which the next run starts a unit that ran in this one: `{"kind": "meanwhile", "question": {"file":
/// "a"}}` ([`crate::plugin::StartsLater`]).
///
/// The reason itself does not say when something changed. `changed` with a file can be one that somebody changed while the unit ran,
/// one that changed after its end, and one that nobody changed.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum News {
    /// Somebody else changed this, which the unit had read, while the unit ran. Nobody knows which of the two it got.
    Meanwhile {
        /// The question whose answer changed.
        question: Question,
    },
    /// This changed after the unit had run, or the plug-in answers it otherwise now and nobody knows since when.
    After {
        /// The question whose answer changed.
        question: Question,
    },
    /// Nothing that it had read is known to be another one. The reason says what is wrong. The gap `raced` is one of these: the two
    /// units ran at the same time, and nobody knows whether the other one changed the place before this one looked or after it.
    Why,
    /// Nothing shows that somebody changed something, whatever the reason names: the unit changed itself what it had read, which a
    /// build from nothing has too, or it says "nothing" of a path where it could not open what is there. The engine says no line of
    /// such a unit. One that gets no further start in this run is never one of these: its reason is said ([`News::Why`]).
    Nothing,
}

/// What a record may miss: `{"gap": "changed", "question": {"file": "a"}, "why": "…"}`.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
pub struct Missing {
    /// What it is. In a box, as few records miss anything.
    #[serde(flatten)]
    pub gap: Box<Gap>,
    /// The same in words.
    pub why: String,
}

/// What nobody knows of a run, or of an output.
#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "gap", rename_all = "snake_case")]
pub enum Gap {
    /// This changed while the unit ran, so nobody knows which of the two it got.
    Changed {
        /// The question whose answer changed.
        question: Question,
        /// Where it has any: each file that changed while the unit ran and holds at its end what it held when the unit began,
        /// `question` first, and nothing else is missing. Nobody could say whose these changes were. Where the next run of the unit
        /// ends so too, with the same files and answers, its record is complete ([`crate::engine`]).
        #[serde(default, skip_serializing_if = "Vec::is_empty")]
        same: Vec<Question>,
    },
    /// Nobody can tell whether this changed while the unit ran.
    Unsure {
        /// The question.
        question: Question,
    },
    /// This was not asked again after the unit ran.
    NotAskedAgain {
        /// The question.
        question: Question,
    },
    /// Nobody has the answer that the run got for this.
    NoAnswer {
        /// The question.
        question: Question,
    },
    /// The run asked this, and the plug-in had said that it knows before what the run asks.
    NotForeseen {
        /// The question.
        question: Question,
    },
    /// The run read an output of a unit that its needs do not name.
    NoNeed {
        /// The question for the output.
        question: Question,
        /// The unit that makes it.
        unit: String,
    },
    /// The plug-in was ended before it had said all of it.
    CutOff,
    /// Nobody knows what the unit saw through its view.
    View,
    /// An output was open for writing when it was kept.
    OutputOpen {
        /// The name of the output.
        output: String,
    },
    /// An output was gone when it was to be kept.
    OutputGone {
        /// The name of the output.
        output: String,
    },
    /// An output can not be read.
    OutputUnread {
        /// The name of the output.
        output: String,
    },
    /// An output changed after its unit had ended.
    OutputChanged {
        /// The name of the output.
        output: String,
    },
    /// An output is not what its run left there, as the plug-in says that ([`crate::message::Ran::left`]): somebody wrote in its
    /// place before the store read it.
    OutputNotLeft {
        /// The name of the output.
        output: String,
    },
    /// Nobody can tell whether an output is what its unit made, or what it leads to.
    OutputUnsure {
        /// The name of the output.
        output: String,
    },
    /// The system does not let an output be put in its place.
    OutputUnput {
        /// The name of the output.
        output: String,
    },
    /// The plug-in does not let an output be put in its place.
    OutputRefused {
        /// The name of the output.
        output: String,
    },
    /// The place of an output is an output of another unit too, wholly or in part.
    OutputShared {
        /// The name of the output.
        output: String,
        /// The other unit.
        unit: String,
    },
    /// A symbolic link stands where the record has a file or a directory.
    OutputLink {
        /// The name of the output.
        output: String,
    },
    /// The plug-in does not say where the place of an output is.
    OutputNoPlace {
        /// The name of the output.
        output: String,
    },
    /// The unit read and wrote this, and nobody can tell that it holds what the unit left there.
    WroteWhatItRead {
        /// Where it is.
        path: String,
    },
    /// Another unit that ran at the same time changed a place at which this one looked again ([`crate::races`]).
    Raced {
        /// The place.
        path: String,
        /// The other unit.
        unit: String,
        /// The others with which it raced too: in the same run, and in those before it from which its record had a gap of this
        /// kind already. The next run gives it out only while nothing else runs.
        #[serde(default, skip_serializing_if = "Vec::is_empty")]
        others: Vec<String>,
    },
    /// Another unit wrote over an output of this one while this one ran, so what the record holds there can be what that one
    /// wrote: the engine reads an output when it hears the end. Not even the run that made the record uses it, and the unit
    /// starts again in that run where it may ([`crate::drive`]).
    WrittenOver {
        /// The output.
        path: String,
        /// The other unit.
        unit: String,
    },
    /// The unit had two starts in one run, and what the first one wrote was there for the second.
    RanTwice {
        /// One of the places that the first start wrote.
        path: String,
    },
    /// The plug-in or the recorder says that something may be missing. The words are its own.
    Said,
    /// Nobody said whether anything is missing.
    Unsaid,
    /// It has no kind here: the record is from an engine that kept only the words, or that knows more kinds than this one.
    #[serde(other)]
    Other,
}

impl Excluded {
    /// This kind of reason, in these words.
    pub fn new(kind: NotUsed, why: impl Into<String>) -> Self {
        Self { kind, why: why.into() }
    }

    /// The run of the record failed.
    pub fn failed() -> Self {
        Self::new(NotUsed::Failed, "it failed")
    }

    /// Nobody vouches for the record.
    pub fn unseen() -> Self {
        Self::new(NotUsed::Unseen, "nobody saw all that its run did")
    }

    /// The record may miss this.
    pub fn incomplete(missing: &Missing) -> Self {
        Self::new(NotUsed::Incomplete(Gap::clone(&missing.gap)), format!("its record may miss something: {missing}"))
    }
}

impl From<&Unplaced> for Excluded {
    fn from(unplaced: &Unplaced) -> Self {
        let output = unplaced.output.clone();
        let gap = match unplaced.step {
            Step::Put => Gap::OutputUnput { output },
            Step::Read => Gap::OutputUnread { output },
            Step::Refused => Gap::OutputRefused { output },
        };
        Self::new(NotUsed::Output(gap), unplaced.to_string())
    }
}

impl fmt::Display for Excluded {
    fn fmt(&self, to: &mut fmt::Formatter) -> fmt::Result {
        to.write_str(&self.why)
    }
}

impl Missing {
    /// This gap, in these words.
    pub fn new(gap: Gap, why: impl Into<String>) -> Self {
        Self { gap: Box::new(gap), why: why.into() }
    }

    /// Where the one who ran it did not say whether anything is missing.
    pub fn unsaid() -> Self {
        Self::new(Gap::Unsaid, "nobody said that it is complete")
    }
}

/// What a plug-in says in its own words.
impl From<String> for Missing {
    fn from(why: String) -> Self {
        Self::new(Gap::Said, why)
    }
}

/// What a plug-in says in its own words.
impl From<&str> for Missing {
    fn from(why: &str) -> Self {
        Self::new(Gap::Said, why)
    }
}

impl fmt::Display for Missing {
    fn fmt(&self, to: &mut fmt::Formatter) -> fmt::Result {
        to.write_str(&self.why)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::message::Why;
    use serde_json::{Value, json};

    /// What stands in a message, and that it is read as the same.
    fn written(why: &Why) -> Value {
        let text = serde_json::to_value(why).unwrap();
        assert_eq!(serde_json::from_value::<Why>(text.clone()).unwrap(), *why, "{text}");
        text
    }

    #[test]
    fn a_reason_is_one_object_with_its_kind_what_it_is_about_and_its_words() {
        let file = || Question::File("a".to_owned());
        let of = |kind| Why::Excluded(Excluded::new(kind, "words"));
        for (kind, wanted) in [
            (NotUsed::Failed, json!({"kind": "failed"})),
            (NotUsed::Moved { question: file() }, json!({"kind": "moved", "question": {"file": "a"}})),
            (
                NotUsed::Incomplete(Gap::Changed { question: file(), same: Vec::new() }),
                json!({"kind": "incomplete", "gap": "changed", "question": {"file": "a"}}),
            ),
            (
                NotUsed::Incomplete(Gap::Changed { question: file(), same: vec![file()] }),
                json!({"kind": "incomplete", "gap": "changed", "question": {"file": "a"}, "same": [{"file": "a"}]}),
            ),
            (NotUsed::Incomplete(Gap::CutOff), json!({"kind": "incomplete", "gap": "cut_off"})),
            (
                NotUsed::Incomplete(Gap::Raced { path: "r/x".to_owned(), unit: "b".to_owned(), others: Vec::new() }),
                json!({"kind": "incomplete", "gap": "raced", "path": "r/x", "unit": "b"}),
            ),
            (
                NotUsed::Incomplete(Gap::NoNeed { question: Question::Arguments(()), unit: "b".to_owned() }),
                json!({"kind": "incomplete", "gap": "no_need", "question": {"arguments": null}, "unit": "b"}),
            ),
            (
                NotUsed::Output(Gap::OutputUnread { output: "o".to_owned() }),
                json!({"kind": "output", "gap": "output_unread", "output": "o"}),
            ),
        ] {
            let mut wanted = wanted;
            wanted["why"] = json!("words");
            assert_eq!(written(&of(kind)), json!({ "excluded": wanted }));
        }
    }

    #[test]
    fn what_is_known_of_a_change_is_one_object_with_its_kind_and_its_question() {
        let question = || Question::File("a".to_owned());
        for (news, wanted) in [
            (News::Meanwhile { question: question() }, json!({"kind": "meanwhile", "question": {"file": "a"}})),
            (News::After { question: question() }, json!({"kind": "after", "question": {"file": "a"}})),
            (News::Why, json!({"kind": "why"})),
            (News::Nothing, json!({"kind": "nothing"})),
        ] {
            let text = serde_json::to_value(&news).unwrap();
            assert_eq!((serde_json::from_value(text.clone()).ok(), text), (Some(news), wanted));
        }
    }

    #[test]
    fn a_sentence_alone_is_no_reason_any_more() {
        assert!(serde_json::from_value::<Why>(json!({"excluded": "it failed"})).is_err());
    }
}
