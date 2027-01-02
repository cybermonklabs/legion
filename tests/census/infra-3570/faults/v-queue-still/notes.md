main: 1
3: the daemon has no code that writes the merge queue, so 3.patch adds code in one place (the read of an issue's waits) that takes a stale entry out of the queue and enters it again through the daemon's GitHub client; the test names the stray requests.
