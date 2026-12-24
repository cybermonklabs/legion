package actionlintexpr

type ExprNode interface {
	Token() *Token
}

type VariableNode struct {
	Name string
	tok  *Token
}

func (n *VariableNode) Token() *Token {
	return n.tok
}

type NullNode struct {
	tok *Token
}

func (n *NullNode) Token() *Token {
	return n.tok
}

type BoolNode struct {
	Value bool
	tok   *Token
}

func (n *BoolNode) Token() *Token {
	return n.tok
}

type IntNode struct {
	Value int
	tok   *Token
}

func (n *IntNode) Token() *Token {
	return n.tok
}

type FloatNode struct {
	Value float64
	tok   *Token
}

func (n *FloatNode) Token() *Token {
	return n.tok
}

type StringNode struct {
	Value string
	tok   *Token
}

func (n *StringNode) Token() *Token {
	return n.tok
}

type ObjectDerefNode struct {
	Receiver ExprNode
	Property string
}

func (n ObjectDerefNode) Token() *Token {
	return n.Receiver.Token()
}

type ArrayDerefNode struct {
	Receiver ExprNode
}

func (n ArrayDerefNode) Token() *Token {
	return n.Receiver.Token()
}

type IndexAccessNode struct {
	Operand ExprNode
	Index   ExprNode
}

func (n *IndexAccessNode) Token() *Token {
	return n.Operand.Token()
}

type NotOpNode struct {
	Operand ExprNode
	tok     *Token
}

func (n *NotOpNode) Token() *Token {
	return n.tok
}

type CompareOpNodeKind int

const (
	CompareOpNodeKindInvalid CompareOpNodeKind = iota
	CompareOpNodeKindLess
	CompareOpNodeKindLessEq
	CompareOpNodeKindGreater
	CompareOpNodeKindGreaterEq
	CompareOpNodeKindEq
	CompareOpNodeKindNotEq
)

func (kind CompareOpNodeKind) IsEqualityOp() bool {
	return kind == CompareOpNodeKindEq || kind == CompareOpNodeKindNotEq
}

func (kind CompareOpNodeKind) String() string {
	switch kind {
	case CompareOpNodeKindLess:
		return "<"
	case CompareOpNodeKindLessEq:
		return "<="
	case CompareOpNodeKindGreater:
		return ">"
	case CompareOpNodeKindGreaterEq:
		return ">="
	case CompareOpNodeKindEq:
		return "=="
	case CompareOpNodeKindNotEq:
		return "!="
	default:
		return ""
	}
}

type CompareOpNode struct {
	Kind  CompareOpNodeKind
	Left  ExprNode
	Right ExprNode
}

func (n *CompareOpNode) Token() *Token {
	return n.Left.Token()
}

type LogicalOpNodeKind int

const (
	LogicalOpNodeKindInvalid LogicalOpNodeKind = iota
	LogicalOpNodeKindAnd
	LogicalOpNodeKindOr
)

func (k LogicalOpNodeKind) String() string {
	switch k {
	case LogicalOpNodeKindAnd:
		return "&&"
	case LogicalOpNodeKindOr:
		return "||"
	default:
		return "INVALID LOGICAL OPERATOR"
	}
}

type LogicalOpNode struct {
	Kind  LogicalOpNodeKind
	Left  ExprNode
	Right ExprNode
}

func (n *LogicalOpNode) Token() *Token {
	return n.Left.Token()
}

type FuncCallNode struct {
	Callee string
	Args   []ExprNode
	tok    *Token
}

func (n *FuncCallNode) Token() *Token {
	return n.tok
}

type VisitExprNodeFunc func(node, parent ExprNode, entering bool)

func visitExprNode(n, p ExprNode, f VisitExprNodeFunc) {
	f(n, p, true)
	switch n := n.(type) {
	case *ObjectDerefNode:
		visitExprNode(n.Receiver, n, f)
	case *ArrayDerefNode:
		visitExprNode(n.Receiver, n, f)
	case *IndexAccessNode:
		visitExprNode(n.Index, n, f)
		visitExprNode(n.Operand, n, f)
	case *NotOpNode:
		visitExprNode(n.Operand, n, f)
	case *CompareOpNode:
		visitExprNode(n.Left, n, f)
		visitExprNode(n.Right, n, f)
	case *LogicalOpNode:
		visitExprNode(n.Left, n, f)
		visitExprNode(n.Right, n, f)
	case *FuncCallNode:
		for _, a := range n.Args {
			visitExprNode(a, n, f)
		}
	}
	f(n, p, false)
}

func VisitExprNode(n ExprNode, f VisitExprNodeFunc) {
	visitExprNode(n, nil, f)
}
