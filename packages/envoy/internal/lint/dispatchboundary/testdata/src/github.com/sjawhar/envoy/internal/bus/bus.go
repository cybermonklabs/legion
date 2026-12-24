package bus

type Client struct{ Conn int }

func (*Client) JS() int         { return 0 }
func (*Client) Connection() int { return 0 }
