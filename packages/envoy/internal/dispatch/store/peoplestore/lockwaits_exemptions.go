package peoplestore

//lockwaits:exempt ["browser_principals.go", "bindPrincipalRun", "select issuer, subject, run::text, signin_epoch from browser_principals", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["people.go", "EndSubject", "select coalesce(sub, '') from people where email = $1 for update", "a row lock whose answer its caller reads"]
//lockwaits:exempt ["people.go", "signIn", "select coalesce(sub, ''), signin_epoch from people", "a row lock whose answer its caller reads"]
