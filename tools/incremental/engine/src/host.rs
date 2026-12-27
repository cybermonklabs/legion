//! A host drives: it holds the order, asks the engine which units hold, and says what it ran.

use crate::engine::Engine;
use crate::message::{Host, Told, Verdict, Why};
use crate::plugin::{Event, Names};
use crate::{On, Result};
use std::io::{BufRead, Write};

/// Answers each line of `from` on `to`, until there is none.
pub fn serve(engine: &mut Engine, from: impl BufRead, mut to: impl Write) -> Result<()> {
    let mut names = Names::default();
    for line in from.split(b'\n') {
        let said: Host = serde_json::from_slice(&line.on("the host")?).on("the host said what is no message")?;
        if let Err(error) = answer(engine, said, &mut names, &mut to) {
            tell(&mut to, &Told::Failed(error.to_string()))?;
            return Err(error);
        }
    }
    engine.close()
}

fn answer(engine: &mut Engine, said: Host, names: &mut Names, to: &mut impl Write) -> Result<()> {
    let event = match said {
        Host::Names(mut more) => {
            names.0.append(&mut more);
            return Ok(());
        }
        Host::Found { asker, facts } => {
            let facts = facts.into_iter().map(|fact| names.fact(fact)).collect::<Result<_>>()?;
            engine.found(asker, facts);
            return Ok(());
        }
        Host::Hold { units } => {
            let verdicts = engine.hold(&units)?;
            return verdicts_of(units.into_iter().map(|unit| unit.unit).zip(verdicts), to);
        }
        Host::Give { units } => {
            let verdicts = units.iter().map(|unit| engine.give(unit)).collect::<Result<Vec<_>>>()?;
            return verdicts_of(units.into_iter().zip(verdicts), to);
        }
        Host::Done => {
            let why = || Why::Excluded("something was withdrawn since it was given out".to_owned());
            let old = engine.finish_all()?.into_iter();
            return verdicts_of(old.map(|unit| (unit, Verdict::Run(why()))), to);
        }
        Host::Facts(facts) => Event::Facts(names.asked(facts)?),
        Host::Shared { name, asked } => Event::Shared(name, names.asked(asked)?),
        Host::Ran(ran) => Event::Ran(names.ran(ran)?),
    };
    engine.hear(event).map(drop)
}

fn verdicts_of(verdicts: impl Iterator<Item = (String, Verdict)>, to: &mut impl Write) -> Result<()> {
    for (unit, verdict) in verdicts {
        write(to, &Told::Verdict { unit, verdict })?;
    }
    tell(to, &Told::Done)
}

fn write(to: &mut impl Write, what: &Told) -> Result<()> {
    serde_json::to_writer(&mut *to, what).on("the host")?;
    to.write_all(b"\n").on("the host")
}

fn tell(to: &mut impl Write, what: &Told) -> Result<()> {
    write(to, what)?;
    to.flush().on("the host")
}
