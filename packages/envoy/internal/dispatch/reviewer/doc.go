// Package reviewer is the model component of INFRA-3231's changes 4 to 6: the rewrite of a text
// from Dispatch's record for its reader (Rewrite, changes 4 and 5) and the definition of words a
// person selected in it (Define, change 6).
//
// Every input a model call reads is built here: Dispatch's record of a text (Record, built from
// the store by BuildRecord), the rule sets (RuleSet), the prompts (prompts/) and the side
// questions Dispatch puts to the writer session (RewriteQuestion, DefineQuestion). The rules text
// is skills/plain-words, read from package plainwords, never copied here.
//
// The component reads no session text. Its functions take Dispatch's record of a text, which
// holds only texts that Dispatch stores for people to read, and the writer session's answer to
// one side question: text the agent wrote for a person, as any Dispatch text is. No function here
// takes a transcript, a session's turns or an export of them.
//
// Every model call goes through the caller's share of the deployment's pacer (modelpace) and
// agentloop.Run, with the model the caller chose (Model), and each result names, for each call,
// the deployment the request named and the model id the provider served (Call).
package reviewer
