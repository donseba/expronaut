package expronaut

import (
	"context"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func regressionContext() context.Context {
	return SetVariables(context.Background(), map[string]any{
		"x":    3,
		"y":    2.5,
		"yes":  true,
		"none": nil,
		"list": []any{1, 2, 3},
		"loop": "map(any[_x], _x)",
		"A1":   4,
		"B1":   0,
		"B2":   2.5,
	})
}

// guard fails the test run when f does not return in time. It panics instead of
// failing only the test, because a hanging parser can also keep allocating memory.
func guard(input string, f func()) {
	timer := time.AfterFunc(5*time.Second, func() {
		panic(fmt.Sprintf("no result in time for %q", input))
	})
	defer timer.Stop()

	f()
}

func evaluateGuarded(input string) (out any, err error) {
	guard(input, func() { out, err = Evaluate(regressionContext(), input) })
	return out, err
}

func TestInvalidInput(t *testing.T) {
	tests := []struct {
		input string
		err   string // part of the expected error
	}{
		// unclosed parentheses, function calls and arrays
		{`(1 + 2`, `expected ')'`},
		{`((1)`, `expected ')'`},
		{`max(1, 2`, `expected ')'`},
		{`max(`, `end of expression`},
		{`(1 2)`, `expected ')' after expression, got "2" at offset 3`},
		{`int[1, 2`, `expected ']'`},
		{`int[`, `end of expression`},

		// incomplete expressions
		{``, `expression is empty`},
		{"  \n", `expression is empty`},
		{`1 +`, `expected a value, got end of expression`},
		{`1 + + 2`, `expected a value, got "+" at offset 4`},
		{`* 2`, `expected a value, got "*" at offset 0`},
		{`()`, `expected a value`},
		{`add(1,)`, `expected a value`},
		{`-`, `expected a value`},

		// trailing input
		{`1 2`, `unexpected "2" at offset 2`},
		{`)`, `got ")" at offset 0`},
		{`1)`, `unexpected ")" at offset 1`},
		{`if x`, `unexpected "x" at offset 3`},
		{`2 sqrt(4)`, `unexpected "sqrt" at offset 2`},

		// illegal characters
		{`x = 3`, `unexpected character "=" at offset 2`},
		{`5 @ 3`, `unexpected character "@" at offset 2`},
		{`1 + é`, `unexpected character "é" at offset 4`},
		{"1\x00 + 2", `unexpected character "\x00" at offset 1`},
		{"\xff", `unexpected character "\xff" at offset 0`},

		// unterminated strings
		{`"open`, `unterminated string at offset 0`},
		{`"`, `unterminated string`},
		{`'open"`, `unterminated string`},
		{"1 + `open", `unterminated string at offset 4`},

		// numbers
		{`99999999999999999999`, `out of range`},
		{`1e999`, `out of range`},
		{`1e`, `unexpected "e"`},
		{`1e5.5`, `unexpected character "."`},

		// nesting
		{strings.Repeat("(", 100000), `nested too deeply`},
		{strings.Repeat("- ", 100000) + "1", `nested too deeply`},
		{strings.Repeat("2 ^ ", 100000) + "1", `nested too deeply`},
		{`map(any[loop], loop)`, `nested too deeply`},
	}

	for _, tt := range tests {
		t.Run(shorten(tt.input), func(t *testing.T) {
			out, err := evaluateGuarded(tt.input)
			if err == nil {
				t.Fatalf("expected an error, got %v", out)
			}
			if !strings.Contains(err.Error(), tt.err) {
				t.Errorf("expected error with %q, got %q", tt.err, err)
			}
		})
	}
}

func TestEvaluationErrors(t *testing.T) {
	tests := []struct {
		input string
		err   string
	}{
		{`1 / 0`, `division by zero`},
		{`1 // 0`, `division by zero`},
		{`5 // 0.5`, `division by zero`},
		{`5 % 0`, `division by zero`},
		{`5.5 % 0.5`, `division by zero`},
		{`div(1, 0)`, `division by zero`},
		{`divint(1, 0)`, `division by zero`},
		{`mod(1, 0)`, `division by zero`},
		{`1 << -1`, `negative shift count`},
		{`1 >> -1`, `negative shift count`},

		{`unknown`, `variable unknown not defined`},
		{`unknown + 1`, `variable unknown not defined`},

		{`"a" + 1`, `add function does not support arguments of type (string, int)`},
		{`"a" - 1`, `sub function`},
		{`"a" * 1`, `mul function`},
		{`"a" / 1`, `div function`},
		{`"a" // 1`, `divint function`},
		{`"a" % 1`, `mod function`},
		{`"a" ^ 1`, `exp function`},
		{`none + 1`, `add function`},
		{`pow("a", 1)`, `pow function`},
		{`root("a", 1)`, `root function`},
		{`log("a", 1)`, `log function`},
		{`hypot("a", 1)`, `hypot function`},
		{`double("a")`, `double function`},
		{`diffdate(1, 2)`, `diffdate function`},
		{`difftime(1, 2)`, `difftime function`},
		{`rand("unknown")`, `rand function`},
		{`"100% sure" < 3`, `string(100% sure)`},

		{`sum(any["a"])`, `sum function`},
		{`sort(any[1, "a"])`, `sort function`},
		{`sort(any[true])`, `sort function`},
		{`slice(list, 1, 9)`, `slice function`},
		{`slice(list, 2, 1)`, `slice function`},
		{`slice(list, -1, 1)`, `slice function`},
		{`unique(any[any[1]])`, `unique function`},
	}

	for name := range BuiltinFunctions {
		switch name {
		case "custom": // registered by another test
			continue
		}
		tests = append(tests, struct{ input, err string }{name + `()`, `function`})
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			out, err := evaluateGuarded(tt.input)
			if err == nil {
				t.Fatalf("expected an error, got %v", out)
			}
			if !strings.Contains(err.Error(), tt.err) {
				t.Errorf("expected error with %q, got %q", tt.err, err)
			}
		})
	}
}

func TestValidInput(t *testing.T) {
	tests := []struct {
		input    string
		expected any
	}{
		// a minus after an operand is a subtraction
		{`5-3`, 2},
		{`5 -3`, 2},
		{`x-1`, 2},
		{`(5)-3`, 2},
		{`5 - -3`, 8},
		{`add(-1, -2)`, -3},

		// signs
		{`-5`, -5},
		{`-x`, -3},
		{`-x ^ 2`, -9.0},
		{`-5 ^ 2`, 25.0},
		{`+5`, 5},
		{`2 * -x`, -6},
		{`5 - -x`, 8},
		{`2 ^ -x`, 0.125},
		{`--x`, 3},

		// booleans directly followed by another token
		{`(true)`, true},
		{`true&&false`, false},
		{`len(any[true,false])`, 2},
		{`yes == true`, true},
		{`yes != true`, false},

		// numbers
		{`1e5+3`, 100003.0},
		{`1e5-3`, 99997.0},
		{`1.5e-3`, 0.0015},
		{`1.`, 1.0},
		{`-9223372036854775808`, math.MinInt64},
		{`abs(-9007199254740993)`, 9007199254740993},

		// strings
		{`'abc'`, `abc`},
		{`'a' == 'a'`, true},
		{`'say "hi"'`, `say "hi"`},
		{"`abc`", `abc`},
		{"`a` + `b`", `ab`},
		{`""`, ``},

		{`none`, nil},

		// functions
		{`max(-5.5, -7.5)`, -5.5},
		{`median(3, 1, 2)`, 2.0},
		{`median(4, 1, 3, 2)`, 2.5},
		{`mode(2, 1, 1, 2)`, 2.0},
		{`sum(int[])`, 0.0},
		{`sum(int[1, 2], 3)`, 6.0},
		{`sort(int[])`, []any{}},
		{`sort(int[3, 1, 2])`, []any{1, 2, 3}},
		{`sort(float[2.5, 1])`, []any{1.0, 2.5}},
		{`sort(any[2.5, 1])`, []any{1.0, 2.5}},
		{`sort(string["b", "a"])`, []any{"a", "b"}},

		// the result of sort can be used in other functions
		{`max(sort(int[3, 1, 2]))`, 3.0},
		{`min(sort(int[3, 1, 2]))`, 1},
		{`sum(sort(float[2.5, 1]))`, 3.5},
		{`median(sort(int[3, 1, 2]))`, 2.0},
		{`len(sort(int[3, 1, 2]))`, 3},
		{`slice(sort(int[3, 1, 2]), 0, 2)`, []any{1, 2}},
		{`reverse(sort(int[3, 1, 2]))`, []any{3, 2, 1}},
		{`unique(sort(int[2, 1, 2]))`, []any{1, 2}},
		{`sort(sort(int[3, 1, 2]))`, []any{1, 2, 3}},
		{`map(sort(int[3, 1, 2]), "_x * 2")`, []any{2, 4, 6}},
		{`filter(sort(int[3, 1, 2]), "x > 1")`, []any{2, 3}},
		{`reduce(sort(int[3, 1, 2]), "sub")`, -4},
		{`slice(list, 3, 3)`, []any{}},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			out, err := evaluateGuarded(tt.input)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(out, tt.expected) {
				t.Errorf("expected %T(%v), got %T(%v)", tt.expected, tt.expected, out, out)
			}
		})
	}
}

func TestReverseKeepsVariable(t *testing.T) {
	list := []any{1, 2, 3}
	ctx := SetVariables(context.Background(), map[string]any{"list": list})

	out, err := Evaluate(ctx, `reverse(list)`)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(out, []any{3, 2, 1}) {
		t.Errorf("unexpected result %v", out)
	}
	if !reflect.DeepEqual(list, []any{1, 2, 3}) {
		t.Errorf("variable was changed to %v", list)
	}
}

func TestToGoTemplate(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{`foo == 5`, `eq .foo 5`},
		{`5-3`, `sub 5 3`},
		{`'say "hi"'`, `"say \"hi\""`},
		{`(1 + 2`, ``},
		{`max(1`, ``},
		{`1 +`, ``},
		{`"open`, ``},
		{"`open", ``},
		{`99999999999999999999`, ``},
		{``, ``},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			guard(tt.input, func() {
				if out := ToGoTemplate(tt.input); out != tt.expected {
					t.Errorf("expected %q, got %q", tt.expected, out)
				}
			})
		})
	}
}

func TestTokenPosition(t *testing.T) {
	lexer := NewLexer(`foo >= "a b" + -1`)

	for _, expected := range []Token{
		{Type: TokenTypeVariable, Literal: "foo", Pos: 0},
		{Type: TokenTypeGreaterThanOrEqual, Literal: ">=", Pos: 4},
		{Type: TokenTypeString, Literal: "a b", Pos: 7},
		{Type: TokenTypePlus, Literal: "+", Pos: 13},
		{Type: TokenTypeInt, Literal: "-1", Pos: 15},
		{Type: TokenTypeEOF, Pos: 17},
		{Type: TokenTypeEOF, Pos: 17},
	} {
		if tok := lexer.NextToken(); tok != expected {
			t.Errorf("expected %+v, got %+v", expected, tok)
		}
	}
}

func FuzzEvaluate(f *testing.F) {
	for _, input := range []string{
		`-2 + 3 * 4 - 5 // 2 ^ 2 << 1 >> 2 % 3`,
		`x > 2 && y <= 3.5e1 || yes != false`,
		`max(1, 2.5) == sum(int[1,2], 3)`,
		`map(list, "_x * 2")`,
		`filter(list, 'x > 1')`,
		`reduce(list, "add", 10)`,
		`slice(sort(list), 0, 2)`,
		"unique(any[1, 'a', `b`, true])",
		`if(A1 > 1, A1 / B1, mean(A1:B3))`,
		`sum(a1:zzz999)`, `A1:`, `if(`,
		`diffdate(date("2024-01-01"), date("2024-01-02"))`,
		`(1 + 2`, `max(1`, `int[1`, `1 / 0`, `1 << -1`, `"open`, "`open", `x = 3`, ``, `)`, `1e+`, "\x00",
	} {
		f.Add(input)
	}

	f.Fuzz(func(t *testing.T, input string) {
		_, _ = evaluateGuarded(input)
		guard(input, func() { ToGoTemplate(input) })
	})
}

func shorten(input string) string {
	if len(input) > 20 {
		return input[:20]
	}
	return input
}
