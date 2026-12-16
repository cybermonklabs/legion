// Package routes assembles the Dispatch HTTP server routes.
//
// Authenticated people use a signed cookie issued when they sign in through a Cognito sign-in
// pool or with Google directly. Test and local harnesses can inject header identity. The web
// app's GitHub reads go to GitHub as the GitHub App.
//
// # Guards before routing
//
// With DISPATCH_DEV_SIGNIN=1, a Host that does not match the dashboard origin returns 421
// HOST_MISMATCH. This guard runs before the v1 retirement check and sets none of Deprecation, Link
// or Sunset.
//
// The router returns 400 FORWARDED_FOR_INVALID if a peer in DISPATCH_TRUSTED_PROXY_RANGES sends an
// X-Forwarded-For value it could not have written. This guard runs before the v1 retirement check
// and sets none of Deprecation, Link or Sunset.
//
// # Sign-in routes
//
// GET /auth/start needs no credential.
//
// This route starts Google sign-in at the issuer.
//
// The issuer is a Cognito sign-in pool or Google directly. With DISPATCH_SIGNIN_DOMAIN, the
// request asks for offline access, sets prompt=consent and sends the domain as hd. The signed
// dispatch_oauth_state cookie holds the sign-in state.
//
// The callback uses the origin in DISPATCH_SERVER_URL unless the request Host names a served
// origin in DISPATCH_SERVED_ORIGINS.
//
// Without a sign-in issuer, the route returns 503 SIGNIN_UNCONFIGURED.
// This includes a server with none of the DISPATCH_SIGNIN_* settings.
//
// Before issuer discovery succeeds, the route returns 503 SIGNIN_UNAVAILABLE and sets no cookie.
//
// If Dispatch cannot generate a state or nonce, or sign the state cookie, it returns 500
// SIGNIN_START_FAILED.
//
// On a former origin’s host at any port, the start and callback routes return the same 404 as an
// unmatched route. An issuer callback would otherwise go to a different host.
//
// GET /auth/callback uses the sign-in state.
//
// The callback exchanges the issuer code and admits people under DISPATCH_SIGNIN_GROUP or
// DISPATCH_SIGNIN_DOMAIN.
//
// For a Cognito group, the pool username supplies the email. Dispatch returns a 403 page naming
// the person if they are outside the group.
//
// For a Google domain, the account must have a verified email and a matching hd claim. A 403 page
// gives the reason for a refusal.
//
// Dispatch records the person and refresh token before it issues the session cookie. Google domain
// sign-in also records sub and ends sessions if a different account previously used that email.
// Sign-in also records the issuer's verified name claim. An empty claim keeps the stored name,
// except that a Google sign-in with a changed subject clears it.
//
// Any process with the signing key can finish a sign-in that another process started.
//
// The code exchange uses the same callback URL that the start route sent for that origin.
//
// A missing, invalid, expired or mismatched state cookie returns 400 AUTH_STATE_INVALID with
// invalid or expired state.
//
// An issuer error, missing code or state, or a code longer than oidc.MaxCallbackCode returns 400
// AUTH_PARAMS_INVALID before Dispatch contacts the issuer.
//
// An issuer error such as access_denied gives "sign-in callback <error>: <description>".
// If error_description is empty or absent, the text is "sign-in callback: <error>".
// A missing code or state gives "missing code or state in callback".
// A code over the limit gives "the callback's code is longer than 2048 bytes".
//
// The callback returns 503 SIGNIN_UNAVAILABLE before issuer discovery succeeds. It also returns
// this code for a token exchange with status 5xx, 408 or 429, an incomplete body, or no response,
// and when the issuer's key set cannot be read to check the ID token.
//
// Other failed exchanges return 502 SIGNIN_FAILED. Examples are other 4xx responses, a 2xx with an
// OAuth error or no token, and a 3xx response.
//
// Failure to record the person or the session generation returns 500 SIGNIN_RECORD_FAILED or 500
// SESSION_FAILED, respectively.
//
// Google domain sign-in returns 409 SIGNIN_SUPERSEDED without a cookie if a different account
// signs in to the address before the cookie is issued.
//
// POST /auth/logout resolves a browser session or a trusted harness header. It also accepts
// browser identity from IAP where configured.
//
// Logout ends the person’s sessions and clears the cookie. It attempts to forget the refresh token
// and logs a warning if that operation fails.
//
// The caller lookup returns 401 NO_IDENTITY if there is no sign-in, 503 SIGNIN_UNAVAILABLE if
// issuer confirmation is unavailable, and 500 IDENTITY_ERROR if identity lookup fails.
//
// Logout returns 500 SESSION_FAILED if it cannot end the sessions.
//
// For a cookie-authenticated logout, the origin guard returns 403 ORIGIN_REFUSED for an untrusted
// origin.
//
// GET /auth/whoami resolves a browser session or a trusted harness header. It also accepts browser
// identity from IAP where configured.
//
// A request that presents a credential in its Authorization header, as an agent's page does, is
// answered by that credential, as the API resolves it, and a cookie beside it decides nothing. The
// route answers the person the credential acts for when it holds the person scope, and 401
// UNAUTHORIZED when it does not. A credential that does not resolve gets the API's own refusal. An
// approve-only token gets 403 APPROVE_ONLY_TOKEN, and a token that reads as of a cut 403
// AS_OF_TOKEN_NOT_SERVED, since event_head is the present. No answer to a bearer sets a cookie.
//
// The response names kind: "user", login as the lowercase email, and event_head as the decimal ID
// at or below which every event is final.
//
// The dashboard resumes its first event subscription after that ID.
//
// With DISPATCH_SERVED_ORIGINS or DISPATCH_FORMER_ORIGINS set, origins lists the
// DISPATCH_SERVER_URL origin first. Served origins follow, then former origins.
//
// If neither address list is configured, the response omits origins.
//
// On startup the dashboard recognizes references at those origins and opens them at the
// dashboard’s own origin.
//
// Without origins, the dashboard recognizes links at its own origin only.
//
// The sign-in check runs first. If it fails, the route does not read the event head. The caller
// lookup returns 401 NO_IDENTITY, 503 SIGNIN_UNAVAILABLE or 500 IDENTITY_ERROR for the same
// conditions as logout.
//
// If no event ID is proven final, the route returns 503 EVENT_HEAD_UNAVAILABLE. The dashboard
// retries until it can read a final ID. Other read failures return 503 EVENT_HEAD_READ_FAILED. The
// dashboard retries twice before showing the failure.
//
// GET /auth/_dev/signin exists only with DISPATCH_DEV_SIGNIN=1. It needs no existing credential.
// It accepts only loopback peers without forwarding headers.
//
// The route lowercases login and signs in that person without an issuer. It returns 302 with the
// session cookie and an absolute redirect to next on the dashboard origin. The default is that
// origin’s root.
//
// The next value can be an absolute path or an absolute URL on the dashboard origin.
//
// A missing login or invalid next returns 400 DEV_SIGNIN_INPUT before Dispatch records a person or
// issues a cookie. The route refuses another scheme, host or port, a protocol-relative or relative
// path, user information, or a backslash. A non-loopback peer or a Forwarded, X-Forwarded-For,
// X-Forwarded-Host, X-Forwarded-Proto, X-Real-IP or Via header returns 403 DEV_SIGNIN_FORBIDDEN.
//
// Each successful dev sign-in logs the email and peer at WARN.
//
// # Served and former origins
//
// At each served origin, `/auth/start` uses that origin's `/auth/callback`. `/auth/callback` uses
// the same URL to exchange the code. Register the canonical callback and every served callback with
// the sign-in client.
//
// Dispatch issues the same `dsession` cookie name at every served origin. The cookie belongs to the
// host that issued it. Signing in there does not sign the person in on another host.
//
// `GET /auth/start` and `GET /auth/callback` return 404 on a former host name at any port.
//
// The dashboard reads the list of origins from `GET /auth/whoami` and opens matching links at the
// page's own origin.
//
// With both origin lists empty, `GET /auth/whoami` omits `origins`.
//
// # Dashboard and unknown paths
//
// An unknown v2 path returns JSON 404 NO_ROUTE. The error names the method and path. The hint says
// GET /api/v2 lists every route.
//
// An unmatched path under /api, /v1, /auth, /ws or /healthz outside v2 returns JSON 404 NOT_FOUND.
// The error names the method and path. The hint says GET /api/v1 lists every route. Neither
// version serves the dashboard shell at those paths.
//
// A process with a dashboard build publishes its assets to the database before it serves. If a
// local /assets/ file is missing, the router reads the entire asset from the database before it
// responds. It uses assets/<file> as the key.
// The process shares a cache capped at maxCachedAssetBytes across requests.
//
// The router does not read index.html or other non-asset files from the database.
//
// If the asset store has no file under the requested name, Dispatch returns 404 and an error of
// not found.
//
// A store failure returns 502 without the immutable cache header. An expired fetch budget returns
// 503 with Retry-After. A canceled request can end without a response.
//
// The dashboard build writes .br and .gz copies beside each JavaScript, CSS or SVG asset of at
// least 1 KiB. Dispatch uses Accept-Encoding to choose Brotli first, then gzip, then the original.
// It sends the original file’s Content-Type and sets Content-Encoding to br or gzip for a copy.
//
// JavaScript, CSS and SVG responses under /assets/ carry Vary: Accept-Encoding, even if no
// compressed copy exists.
//
// For an asset from another build, Dispatch makes one store read. It tries accepted copies in
// preference order and the original last. This also serves old builds with no copies. The cache
// key is the ordered list.
//
// The dashboard HTML and browser-route shell carry Cache-Control: no-cache and an ETag of their
// bytes. They omit Last-Modified so the browser validates the page by its contents. Hashed assets
// use the long-lived public, immutable policy in assetCacheControl.
//
// Every HTML page carries Strict-Transport-Security with pageTransportSecurity, including over
// plain HTTP, where browsers ignore it, and X-Content-Type-Options: nosniff. This includes
// index.html, every other build HTML file, the browser-route shell and a sign-in refusal page.
//
// Content-Security-Policy-Report-Only is pageReportPolicy: default-src 'self'; script-src 'self'
// followed by each inline script's SHA-256 source; style-src 'self' 'unsafe-inline'; img-src 'self'
// data:; font-src 'self'; connect-src 'self'; worker-src 'self'; object-src 'none'; base-uri 'none';
// form-action 'self'; report-uri /api/csp-reports. Dispatch reads the served page's inline scripts
// once per build's page, so a new web build needs no server change. CSP Level 3 matches the page's
// own /ws/ sockets with connect-src 'self'; a browser that does not sends a report.
//
// The resource policy blocks nothing: browsers send reports to POST /api/csp-reports. Frame
// protection is enforced separately. Every page except an issue's conversation page has
// Content-Security-Policy: frame-ancestors 'none' and X-Frame-Options: DENY.
//
// The conversation path is /issues/<key>/conversation with nothing after it and any query.
// Its frame-ancestors contains DISPATCH_CONVERSATION_FRAME_ORIGINS in the configured order, and
// it has no X-Frame-Options, which cannot name a site. Unset or empty, the setting leaves that
// page with neither frame header.
//
// Dispatch matches the path the browser sent, not the cleaned file path, because the web app's
// parseIssuePath routes on the browser's path. A trailing slash, an encoded slash or dot segments
// behind an encoded slash, such as /credentials/..%2fissues%2fACME-1%2fconversation, is another page
// and refuses every frame. Every static file and its 404 also carry nosniff, under /assets or not.
//
// The web build writes a hidden source map of each chunk into dist/source-maps, which the static
// handler never serves: /source-maps and every path below it answer 404 STATIC_NOT_FOUND to every
// caller before any file is looked for (sourceMapRoots). So does every other path whose last
// element ends in .map, in any case, before any file or the asset store is looked at: a map left
// in dist/assets would otherwise be published with the build's assets and served to anyone. A page
// of the app is still the app's page, since a person's login is an email whose domain can be
// .map (isBrowserRoute). A signed-in caller reads a map at GET /api/v2/source-maps/{file}.
//
// The catch-all at / serves the dashboard outside the reserved server paths.
//
// The router serves local dashboard files or the dashboard shell for a browser path.
//
// For deployment limits, see [Operating limits].
//
// [Operating limits]: https://cybermonklabs.github.io/legion/dispatch/reference/limits/
package routes
