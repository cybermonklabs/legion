//! Hears the audit events of Python that somebody asked for, and no others.
//!
//! Python calls a hook of `sys.addaudithook` for each event, and it tells of `builtins.id` too: a host that looks at 400
//! stages asks for 700,000 of these numbers, and each took three times as long with such a hook. A hook in C sees the name
//! of the event first, and only for one that was asked for does it call into Python. With a table of [`Reads`] it does not
//! call for a file that is put down there.

use crate::reads::{self, New, Reads, Set};
use pyo3::ffi;
use pyo3::prelude::*;
use std::collections::HashSet;
use std::ffi::{CStr, c_char, c_int, c_void};

/// Whom to call, for which events. Python takes no hook away, so none of these is ever dropped.
struct Hook {
    events: Set<Box<[u8]>>,
    hears: Py<PyAny>,
    reads: Option<Py<Reads>>,
    /// Python calls a hook in C for each interpreter of the process, and what one of them has is not for another one.
    of: *mut ffi::PyInterpreterState,
}

// Neither is among those of `pyo3`, as neither belongs to the functions that stay the same in each version of Python. They are
// there since 3.8 and 3.11, and this crate asks for 3.13.
unsafe extern "C" {
    fn PySys_AddAuditHook(
        hook: unsafe extern "C" fn(*const c_char, *mut ffi::PyObject, *mut c_void) -> c_int,
        of: *mut c_void,
    ) -> c_int;
    fn PyThreadState_EnterTracing(thread: *mut ffi::PyThreadState);
    fn PyThreadState_LeaveTracing(thread: *mut ffi::PyThreadState);
}

/// Calls `hears` with the name and the arguments of each audit event that `events` names, from now on and for good, as
/// `sys.addaudithook` does for all events: what it raises, the call raises that the event is of, and a trace function hears
/// nothing of it. Other than there, an attribute `__cantrace__` says nothing. An `open` that `reads` takes is not told.
#[pyfunction]
#[pyo3(signature = (hears, events, reads=None))]
pub fn hear_events(
    py: Python,
    hears: Py<PyAny>,
    events: HashSet<String>,
    reads: Option<Py<Reads>>,
) -> PyResult<()> {
    let hook = Box::new(Hook {
        events: events.into_iter().map(|one| one.into_bytes().into()).collect(),
        hears,
        reads,
        // SAFETY: this thread is attached to its interpreter, as `py` shows.
        of: unsafe { ffi::PyInterpreterState_Get() },
    });
    // SAFETY: `called` has the type that Python asks for, and what it gets lives as long as the process.
    if unsafe { PySys_AddAuditHook(called, Box::into_raw(hook).cast()) } == 0 {
        Ok(())
    } else {
        Err(PyErr::fetch(py))
    }
}

/// # Safety
///
/// Python calls it, with the name of the event, a tuple, and the [`Hook`] that it was given.
unsafe extern "C" fn called(
    event: *const c_char,
    given: *mut ffi::PyObject,
    hook: *mut c_void,
) -> c_int {
    // SAFETY: the name is a text of C, and `hear_events` gave the hook, which nobody drops or changes.
    let (name, hook) = unsafe { (CStr::from_ptr(event), &*hook.cast::<Hook>()) };
    if !hook.events.contains(name.to_bytes()) {
        return 0;
    }
    // SAFETY: Python tells of an event in a thread that is attached, and `given` lives until this returns.
    unsafe {
        if ffi::PyInterpreterState_Get() != hook.of {
            return 0;
        }
        let py = Python::assume_attached();
        let mut new = Vec::new();
        if let Some(reads) = hook.reads.as_ref().filter(|_| name == c"open") {
            let at = std::ptr::from_ref(hook).cast_mut().cast();
            if reads.get().hears(py, given, &mut new, at) {
                return 0;
            }
        }
        match tell(py, hook, name, &Borrowed::from_ptr(py, given), new) {
            Ok(()) => 0,
            Err(error) => {
                error.restore(py);
                -1
            }
        }
    }
}

fn tell(
    py: Python,
    hook: &Hook,
    event: &CStr,
    given: &Bound<PyAny>,
    new: Vec<New>,
) -> PyResult<()> {
    // SAFETY: the thread is attached, and leaves as often as it enters.
    unsafe {
        let thread = ffi::PyThreadState_Get();
        PyThreadState_EnterTracing(thread);
        let heard = reads::with_new(new, || {
            hook.hears.bind(py).call1((event.to_string_lossy(), given))
        });
        PyThreadState_LeaveTracing(thread);
        heard.map(drop)
    }
}

/// The library calls it inside an open that [`Reads`] put down before, where that is none to be put down: Python hears of it
/// now, from the same place in its code.
///
/// # Safety
///
/// `path` is the text that Python opens, and `hook` is what [`called`] gave. Python runs, and this thread may be attached or not.
pub unsafe extern "C" fn asks(path: *const c_char, hook: *mut c_void) {
    // SAFETY: as above, and nobody drops or changes the hook.
    unsafe {
        let state = ffi::PyGILState_Ensure();
        let py = Python::assume_attached();
        let hook = &*hook.cast::<Hook>();
        if let Some(reads) = &hook.reads {
            reads.get().is_none_to_put_down();
        }
        let path = CStr::from_ptr(path).to_string_lossy();
        let given = (path, "r", 0).into_pyobject(py);
        if let Err(error) = given.and_then(|given| tell(py, hook, c"open", &given, Vec::new())) {
            raise_soon(py, error);
        }
        ffi::PyGILState_Release(state);
    }
}

/// Raises it as soon as code of Python runs again, as Python does with what a handler of a signal raises: an open that is on
/// its way can raise nothing else than its own error.
fn raise_soon(py: Python, error: PyErr) {
    extern "C" fn raises(error: *mut c_void) -> c_int {
        // SAFETY: Python calls it in a thread that is attached, once, with what was given below.
        unsafe {
            let py = Python::assume_attached();
            PyErr::from_value(Bound::from_owned_ptr(py, error.cast())).restore(py);
        }
        -1
    }
    let error = error.into_value(py).into_ptr();
    // SAFETY: as above, and where Python does not take it, it is still owned here.
    unsafe {
        if ffi::Py_AddPendingCall(Some(raises), error.cast()) != 0 {
            PyErr::from_value(Bound::from_owned_ptr(py, error)).write_unraisable(py, None);
        }
    }
}
