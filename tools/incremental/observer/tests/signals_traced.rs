//! The longest test of `signals`, where the recorder traces the work.

mod common;
mod heard;

#[test]
fn a_signal_ends_no_look_that_it_does_not_end_when_nobody_watches_by_tracing() {
    heard::a_signal_ends_no_look(observer::Way::Trace);
}
