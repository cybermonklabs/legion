# Store a secret

1. **Choose the write form.** `agent-secrets --help` lists one form for creating a secret and one for replacing an existing value.

2. **Use the right identity.** Both forms use the cloud credential supplied by the environment.
   The client prints which identity it uses before its first call to the store. That line does not wait for confirmation.
   If that identity is a person's login, the write runs as that person.
   Run it only when that person asked you directly to store this secret.

3. **Keep the value out of shell history and your transcript.**
   Pipe it to the command from the program that produces it, or let a person type it at the prompt.

Tags, deletion and restore: https://cybermonklabs.github.io/legion/broker/guides/manage-a-secret/.
