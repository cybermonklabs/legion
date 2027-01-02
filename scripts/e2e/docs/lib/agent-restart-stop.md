# lib/agent-restart-stop.sh

[`agent-restart.sh`](../agent-restart.md) sources this file.
It holds the runs `cannot-start` and `no-controller` of the case `frozen-pod`, their judge and its self-test.

In both runs, the first pod of the issue is deleted while a command of the agent runs, and each process of each new pod is paused as soon as the pod runs.
The first pod is not paused, because an agent has finished a turn in it: its freeze would count as one of the day, and three of those give the controller a notice of their own.

After `launch_failure_limit` failures in a row the daemon must stop, and the controller must get one notice that says so, with the number of failures, the issue, the last pod, its node and the last error.
The notice must come before the order that the script gives for the controller.
One pod can count as more than one failure, so the daemon may stop after fewer new pods than the limit, and never after more.
No new pod may come until the controller gives its order.
After the order, a new pod must come, and the agent must go on there with the same task in the same conversation.
The controller must also be able to run a command in that pod.

- In `cannot-start`, the controller is there when the daemon stops.
  The daemon then starts again, and no second notice may come.
  The order is `legion controller delete-pod`.
  The daemon has ended the last frozen pod by then, so the order has no pod to delete and lets the tries go on.

- In `no-controller`, each process of the controller's pod is paused too, from the second frozen pod on.
  When the issue has had no pod for 2 minutes, the script deletes the controller's pod, and the notice must come to the new controller.
  The order is `legion controller retry --issue`.

The script gives both orders itself, in the controller's pod and with its login.
As soon as the notice is there, it holds the agent program of the controller, because the controller could otherwise act by itself.
When a new pod comes before that, the result is UNKNOWN.
A controller that is held is soon no longer live for Envoy, and the daemon sends a notice only to a live one.
So a second notice can wait until the controller goes on.
After the last reading of the agent, the script lets it go on, and reads the notices 3 minutes later.
