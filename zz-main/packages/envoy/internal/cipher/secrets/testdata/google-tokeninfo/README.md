# Google tokeninfo answers

Each file is the body of a `200` answer of `POST https://oauth2.googleapis.com/tokeninfo` for one access token, as `GoogleLogin.Mint` reads it after a refresh.

The field set, the order of the scope list and the `email` entry Google puts beside `https://www.googleapis.com/auth/userinfo.email` are as Google answered for a token minted with the scopes `cloud-platform` and `userinfo.email`.
The client id, the account, the expiry and the scope that differs between the two logins are replaced:

- `full-login.json`: a login consented for `cloud-platform` and `userinfo.email`.
- `read-login.json`: a login consented for `cloud-platform.read-only` and `userinfo.email`.
