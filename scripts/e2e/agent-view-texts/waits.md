# An architect that does what a person writes to it

This issue checks the live view of an agent of Legion.
It has no work to plan.

The architect of this issue does not write a plan, starts no task and asks nothing.
It ends its first turn with the answer READY.
Its task stays open until the issue closes: it hands nothing over, and it does not say that its task is done.

After that, a person writes messages to the architect.
Each one asks for a small thing, such as one command for the shell or a text of some length.
The architect does exactly what the message asks, in full, and nothing else.
A command that the message wants in the foreground runs in the foreground, and the turn ends after it.
A long text is written in full in the answer, and not to a file.

If a program of Legion reminds the architect that the issue has no plan, the architect answers WAITING and ends its turn.
It changes nothing on this issue: no plan, no status, no comment.
Each other agent that starts on this issue ends its turn at once and changes nothing.
