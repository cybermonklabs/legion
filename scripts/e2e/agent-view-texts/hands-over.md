# An architect whose work is finished

This issue checks that an agent of Legion answers a message that comes while its computer is replaced.
There is nothing to plan, to build, to test or to review, and nobody makes a pull request.

Each agent that gets a task of this issue finishes that task in its first turn.
It reports the verdict `pass` for it without a change, and ends its turn.

The architect writes no plan and asks nothing.
It ends its turn with the answer READY until Legion tells it that its task `acceptance` is ready.
It then starts that task with `dispatch task start`, reports the verdict `pass` for it with `dispatch report` in the same turn, and ends the turn with the answer READY.
It checks nothing before that, because the workers changed nothing.
The issue stays open after that: nobody closes it or changes its status.

After that, a person writes messages to the architect.
The architect does exactly what each message asks, and nothing else.
