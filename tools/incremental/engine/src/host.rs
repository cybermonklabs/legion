//! A host drives: it holds the order, asks the engine which units hold, and says what it ran.

use crate::engine::Engine;
use crate::message::{Host, Told, Verdict};
use crate::plugin::Rans;
use crate::{Error, On, Result};
use std::io::{BufRead, Write};

/// Answers each line of `from` on `to`, until there is none.
pub fn serve(engine: &mut Engine, from: impl BufRead, mut to: impl Write) -> Result<()> {
    let mut rans = Rans::default();
    for line in from.lines() {
        let said: Host = serde_json::from_str(&line.on("the host")?).on("the host said what is no message")?;
        if let Err(error) = answer(engine, said, &mut rans, &mut to) {
            tell(&mut to, &Told::Failed(error.to_string()))?;
            return Err(error);
        }
    }
    if rans.ran.is_empty() { Ok(()) } else { Err(Error::new("the host ended before it was done with what it ran")) }
}

fn answer(engine: &mut Engine, said: Host, rans: &mut Rans, to: &mut impl Write) -> Result<()> {
    match said {
        Host::Found { asker, facts } => engine.found(asker.as_deref(), facts),
        Host::Hold { units } => {
            let verdicts = engine.hold(&units)?;
            verdicts_of(units.into_iter().map(|unit| unit.unit).zip(verdicts), to)
        }
        Host::Give { units } => {
            let verdicts = units.iter().map(|unit| engine.give(unit)).collect::<Result<Vec<_>>>()?;
            verdicts_of(units.into_iter().zip(verdicts), to)
        }
        Host::Facts(mut facts) => {
            rans.facts.append(&mut facts);
            Ok(())
        }
        Host::Shared { name, asked } => {
            rans.shared.push((name, asked));
            Ok(())
        }
        Host::Ran(ran) => {
            rans.ran.push(ran);
            Ok(())
        }
        Host::Done => {
            engine.record(&std::mem::take(rans))?;
            tell(to, &Told::Done)
        }
    }
}

fn verdicts_of(verdicts: impl Iterator<Item = (String, Verdict)>, to: &mut impl Write) -> Result<()> {
    for (unit, verdict) in verdicts {
        tell(to, &Told::Verdict { unit, verdict })?;
    }
    tell(to, &Told::Done)
}

fn tell(to: &mut impl Write, what: &Told) -> Result<()> {
    serde_json::to_writer(&mut *to, what).on("the host")?;
    to.write_all(b"\n").and_then(|()| to.flush()).on("the host")
}
