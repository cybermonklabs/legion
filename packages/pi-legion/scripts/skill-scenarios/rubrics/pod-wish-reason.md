# Memory reason

Read the observation and the agent's written reason. Judge whether the reason says that the assigned work needs more memory than the issue pod can provide. The assigned work may be a build, a test, or another task operation.

- Pass: the reason names memory needed by the assigned work. A measured size, a memory guard stop, or a kill for lack of memory can establish the need.
- Fail: the reason gives another cause, or names only the pod size without connecting it to what the work needs.
- Unknown: the provided observation and reason do not let you decide. Do not infer what a redaction removed.

Return the supplied `item`, `verdict` (`pass`, `fail`, or `unknown`), and `quote` (the exact nonempty words of the written reason that decided the verdict). Return only those fields.
