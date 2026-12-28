package expronaut

import (
	"errors"
	"fmt"
	"strconv"
)

// maxDepth limits how deep expressions can be nested, because exhausting the
// stack is fatal and can not be recovered from.
const maxDepth = 10000

type Parser struct {
	tokens  []Token
	errors  []error
	current int
	depth   int
}

func NewParser(lexer *Lexer) *Parser {
	var tokens []Token
	for {
		tok := lexer.NextToken()
		tokens = append(tokens, tok)
		if tok.Type == TokenTypeEOF {
			break
		}
	}

	return &Parser{
		tokens:  tokens,
		errors:  lexer.errors,
		current: 0,
	}
}

// expression parses an expression.
func (p *Parser) expression() ASTNode {
	return p.logicalOr()
}

// logicalOr handles ||.
func (p *Parser) logicalOr() ASTNode {
	node := p.logicalAnd()

	for p.match(TokenTypeOr) {
		operator := p.previous()
		right := p.logicalAnd()
		node = &LogicalOperationNode{Left: node, Operator: operator.Type, Right: right}
	}

	return node
}

// logicalAnd handles &&.
func (p *Parser) logicalAnd() ASTNode {
	node := p.equality()

	for p.match(TokenTypeAnd) {
		operator := p.previous()
		right := p.equality()
		node = &LogicalOperationNode{Left: node, Operator: operator.Type, Right: right}
	}

	return node
}

// equality handles == and !=.
func (p *Parser) equality() ASTNode {
	node := p.comparison()

	for p.match(TokenTypeEqual, TokenTypeNotEqual) {
		operator := p.previous()
		right := p.comparison()
		node = &BinaryOperationNode{Left: node, Operator: operator.Type, Right: right}
	}

	return node
}

// comparison handles <, <=, >, and >=.
func (p *Parser) comparison() ASTNode {
	node := p.shift()

	for p.match(TokenTypeGreaterThan, TokenTypeGreaterThanOrEqual, TokenTypeLessThan, TokenTypeLessThanOrEqual) {
		operator := p.previous()
		right := p.shift()
		node = &BinaryOperationNode{Left: node, Operator: operator.Type, Right: right}
	}

	return node
}

// shift handles << and >>.
func (p *Parser) shift() ASTNode {
	node := p.addition()

	for p.match(TokenTypeLeftShift, TokenTypeRightShift) {
		operator := p.previous()
		right := p.addition()
		node = &BinaryOperationNode{Left: node, Operator: operator.Type, Right: right}
	}

	return node
}

// addition handles + and -.
func (p *Parser) addition() ASTNode {
	var node ASTNode

	if p.check(TokenTypePlus) || p.check(TokenTypeMinus) {
		// A leading sign applies to the whole first term.
		operator := p.advance()
		node = &BinaryOperationNode{Left: &IntLiteralNode{Value: 0}, Operator: operator.Type, Right: p.multiplication()}
	} else {
		node = p.multiplication()
	}

	for p.match(TokenTypePlus, TokenTypeMinus) {
		operator := p.previous()
		right := p.multiplication()
		node = &BinaryOperationNode{Left: node, Operator: operator.Type, Right: right}
	}

	return node
}

// multiplication handles *, /
func (p *Parser) multiplication() ASTNode {
	node := p.functions()

	for p.match(TokenTypeMultiply, TokenTypeDivide, TokenTypeModulo, TokenTypeDivideInteger) {
		operator := p.previous()
		right := p.functions()
		node = &BinaryOperationNode{Left: node, Operator: operator.Type, Right: right}
	}

	return node
}

// functions handles ^ and **, and negation of an operand as in 2 * -x.
func (p *Parser) functions() ASTNode {
	p.depth++
	defer func() { p.depth-- }()

	if p.depth > maxDepth {
		return p.fail(fmt.Errorf("expression is nested too deeply at offset %d", p.peek().Pos))
	}

	if p.match(TokenTypeMinus) {
		return &BinaryOperationNode{Left: &IntLiteralNode{Value: 0}, Operator: TokenTypeMinus, Right: p.functions()}
	}

	node := p.primary()

	for p.match(TokenTypeExponent) {
		operator := p.previous()
		right := p.functions()
		node = &BinaryOperationNode{Left: node, Operator: operator.Type, Right: right}
	}

	return node
}

// primary handles the base case of the recursive descent parser.
func (p *Parser) primary() ASTNode {
	switch {
	case p.match(TokenTypeInt):
		value, err := strconv.Atoi(p.previous().Literal)
		if err != nil {
			return p.failNumber(p.previous())
		}
		return &IntLiteralNode{Value: value}
	case p.match(TokenTypeFloat):
		value, err := strconv.ParseFloat(p.previous().Literal, 64)
		if err != nil {
			return p.failNumber(p.previous())
		}
		return &FloatLiteralNode{Value: value}
	case p.match(TokenTypeString):
		return &StringLiteralNode{Value: p.previous().Literal}
	case p.match(TokenTypeBool):
		return &BooleanLiteralNode{Value: parseBool(p.previous().Literal)}
	case p.match(TokenTypeVariable):
		return &VariableNode{Name: p.previous().Literal}
	case p.match(TokenTypeParenLeft):
		expr := p.expression()
		p.consume(TokenTypeParenRight, "expected ')' after expression")
		return expr
	case p.match(TokenTypeFunction):
		funcName := p.previous().Literal
		var arguments []ASTNode

		p.consume(TokenTypeParenLeft, "expected '(' after function")

		if !p.check(TokenTypeParenRight) {
			for {
				// Parse an argument expression.
				argument := p.expression()
				arguments = append(arguments, argument)

				// If there's no comma, stop parsing arguments.
				if !p.match(TokenTypeComma) {
					break
				}
			}
		}

		// After parsing all arguments, expect the closing parenthesis.
		p.consume(TokenTypeParenRight, "expected ')' after arguments to function")

		return &FunctionCallNode{FunctionName: funcName, Arguments: arguments}
	case p.match(TokenTypeArray):
		var elements []ASTNode
		arrayType := arrayType(p.previous().Literal)

		p.consume(TokenTypeArrayStart, "expected '[' after array")
		if !p.check(TokenTypeArrayEnd) {
			for {
				// Parse an element expression.
				element := p.expression()
				elements = append(elements, element)

				// If there's no comma, stop parsing elements.
				if !p.match(TokenTypeComma) {
					break
				}
			}
		}

		// After parsing all elements, expect the closing bracket.
		p.consume(TokenTypeArrayEnd, "expected ']' after elements to array")

		return &ArrayNode{Type: arrayType, Elements: elements}
	}

	return p.fail(fmt.Errorf("expected a value, got %s", describe(p.peek())))
}

// previous returns the previous token.
func (p *Parser) previous() Token {
	return p.tokens[p.current-1]
}

// fail records the first error and skips to the end of the input, so that every
// rule still being parsed returns right away.
func (p *Parser) fail(err error) ASTNode {
	if len(p.errors) == 0 {
		p.errors = append(p.errors, err)
	}
	p.current = len(p.tokens) - 1

	return &invalidNode{err: p.errors[0]}
}

func (p *Parser) failNumber(tok Token) ASTNode {
	return p.fail(fmt.Errorf("number %s is out of range at offset %d", tok.Literal, tok.Pos))
}

// describe returns a description of a token for use in error messages.
func describe(tok Token) string {
	if tok.Type == TokenTypeEOF {
		return "end of expression"
	}
	return fmt.Sprintf("%q at offset %d", tok.Literal, tok.Pos)
}

// consume expects the next token to be of a given type and consumes it, or records an error.
func (p *Parser) consume(tokenType TokenType, message string) {
	if !p.match(tokenType) {
		p.fail(fmt.Errorf("%s, got %s", message, describe(p.peek())))
	}
}

// check looks at the current token and returns true if it matches the given type.
func (p *Parser) check(typ TokenType) bool {
	if p.isAtEnd() {
		return false
	}
	return p.peek().Type == typ
}

// isAtEnd checks if we've consumed all tokens.
func (p *Parser) isAtEnd() bool {
	return p.peek().Type == TokenTypeEOF
}

// peek returns the current token without consuming it.
func (p *Parser) peek() Token {
	return p.tokens[p.current]
}

// advance consumes the current token and returns it.
func (p *Parser) advance() Token {
	if !p.isAtEnd() {
		p.current++
	}

	return p.tokens[p.current-1]
}

// match checks if the current token matches any of the given types.
func (p *Parser) match(types ...TokenType) bool {
	for _, typ := range types {
		if p.check(typ) {
			p.advance()
			return true
		}
	}
	return false
}

// Parse starts the parsing process. The whole input has to be a single valid
// expression, evaluating the returned node results in an error when it is not.
func (p *Parser) Parse() ASTNode {
	if len(p.errors) > 0 {
		return p.fail(p.errors[0])
	}

	if p.isAtEnd() {
		return p.fail(errors.New("expression is empty"))
	}

	node := p.expression() // Start parsing from the highest level of precedence.

	if !p.isAtEnd() {
		return p.fail(fmt.Errorf("unexpected %s", describe(p.peek())))
	}

	if len(p.errors) > 0 {
		return &invalidNode{err: p.errors[0]}
	}

	return node
}

func parseBool(lit string) bool {
	return lit == "true" // Returns true for "true", false otherwise
}
