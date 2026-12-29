//! What the engine says to a reader of each unit, one line for each.

use crate::drive::End;
use crate::message::{Answer, Observer, Question, Why};

/// Who vouches that a unit is kept rightly.
pub fn seen(by: Observer) -> &'static str {
    match by {
        Observer::Engine => "nothing that it used changed; the engine saw its run",
        Observer::PlugIn => "nothing that it used changed; the plug-in vouches that this is all",
    }
}

/// Why a unit runs.
pub fn because(why: &Why) -> String {
    // A fact of the machine is a list of short values, and which of them moved is what a reader needs to see.
    let is_whole =
        |question: &Question| matches!(question, Question::Variables(()) | Question::Arguments(()) | Question::Host(_));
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
        Why::Changed { question, then, now, then_text, now_text } => {
            let (then, now) = (short(question, then, then_text), short(question, now, now_text));
            format!("{} was {then}, and is {now}", serde_json::to_string(question).unwrap_or_default())
        }
        Why::Used { question, then, now, key } => {
            let (then, now) = (short(question, then, &None), short(question, now, &None));
            let key =
                key.map_or_else(String::new, |(kind, name)| format!(" under the key {kind:x}/{name:x}, which it used"));
            let question = serde_json::to_string(question).unwrap_or_default();
            format!("{question} was {then}, and is {now}, and gives something else{key}")
        }
        Why::OutputLost(name) => format!("its output {name} is gone, and the store does not have it"),
    }
}

/// What became of a unit. `from` stands before the reason of one that is kept.
pub fn line(unit: &str, end: &End, from: &str) -> String {
    match end {
        End::Kept(by) => format!("kept      {unit}: {from}{}", seen(*by)),
        End::Restored(by) => format!("restored  {unit}: {from}{}", seen(*by)),
        End::Ran(why, None) => format!("ran       {unit}: {}", because(why)),
        End::Ran(why, Some(word)) => format!("ran       {unit} ({word}): {}", because(why)),
        End::Failed(why, word) => format!("failed    {unit}: {word}; it ran, because {}", because(why)),
        End::CannotRun(why) => format!("no run    {unit}: {why}"),
        End::Unplaced(word) => format!("failed    {unit}: {word}"),
    }
}

#[cfg(test)]
mod tests {
    use super::because;
    use crate::message::{Answer, Question, Why};

    #[test]
    fn a_fact_of_the_machine_that_changed_is_shown_whole() {
        let (then, now) = ("-1 -1, 8192 8192, -1 -1, nice 0", "-1 -1, 8192 8192, -1 -1, nice 5");
        let found = |text: &str| Answer::Found(text.to_owned());
        let question = Question::Host("limits".to_owned());
        let why = Why::Changed { question, then: found(then), now: found(now), then_text: None, now_text: None };
        let said = because(&why);
        assert!(said.contains(then) && said.contains(now), "{said}");
    }
}
