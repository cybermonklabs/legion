# Store a secret

1. **Choose the write form.** `agent-secrets --help` lists one form for creating a secret and one for replacing an existing value.

2. **Use the right identity.** Both forms use the cloud credential supplied by the environment.
   The client prints which credential it will use before the write.
   If the `gcloud` configuration or account holds a person's login, ask that person to run the command.
   Do not run it yourself under that login: the write runs as that person.

3. **Enter the value without saving it in shell history.** Both forms accept standard input or a prompt with echo off.
   Type the value at the prompt to keep it out of shell history.
   Neither form takes the value as an argument.

Tags, deletion and restore: https://cybermonklabs.github.io/legion/broker/guides/manage-a-secret/.
