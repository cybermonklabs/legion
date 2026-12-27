// A request that presents a credential in its Authorization header, as an agent's page does, is
// answered by that credential, as the API resolves it, and a cookie beside it decides nothing. The
// route answers the person the credential acts for when it holds the person scope, and 401
// UNAUTHORIZED when it does not. A credential that does not resolve gets the API's own refusal. An
// approve-only token gets 403 APPROVE_ONLY_TOKEN, and a token that reads as of a cut 403
// AS_OF_TOKEN_NOT_SERVED, since event_head is the present. No answer to a bearer sets a cookie.
package routes
