package indexer

// Endpoint holds the token a dial sends, which main writes too: the census table names it a
// field main wires in, so package api's pass follows what the program writes there and pins what
// main writes.
type Endpoint struct{ Token func() }

// AnyEndpoint's token is whatever value holds, which the census cannot follow.
func AnyEndpoint(value any) Endpoint {
	token, _ := value.(func())
	return Endpoint{Token: token}
}

// Dial sends e's token.
func Dial(e Endpoint) {
	e.Token()
}

// Signer signs with the key its caller hands it; package served alone makes values of it.
type Signer interface{ Sign(key func() error) error }

// SignWith signs with a key that runs nothing.
func SignWith(s Signer) error { return s.Sign(func() error { return nil }) }
