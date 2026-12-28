package expronaut

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

func formulaContext() context.Context {
	return SetVariables(context.Background(), map[string]any{
		"A1": 1, "B1": 10,
		"A2": 2, "B2": 20,
		"A3": nil,
		"A5": 6,
		"Z1": 26, "AA1": 27, "AB1": 28,
		"c1": 3, "c2": 4,
		"T1": "text",
		"x":  0,
	})
}

func TestFormulas(t *testing.T) {
	tests := []struct {
		input    string
		expected any
	}{
		// division
		{`5 / 2`, 2.5},
		{`6 / 2`, 3},
		{`-5 / 2`, -2.5},
		{`5.0 / 2`, 2.5},
		{`0 / 5`, 0},
		{`div(1, 4)`, 0.25},
		{`5 // 2`, 2},
		{`A1 / A2`, 0.5},

		// ranges
		{`A1:A5`, []any{1, 2, 6}},
		{`A1:B2`, []any{1, 10, 2, 20}},
		{`B2:A1`, []any{1, 10, 2, 20}},
		{`A2:B1`, []any{1, 10, 2, 20}},
		{`A1:A1`, []any{1}},
		{`A1 : A2`, []any{1, 2}},
		{`Z1:AB1`, []any{26, 27, 28}},
		{`c1:c2`, []any{3, 4}},
		{`D1:D9`, []any{}},
		{`sum(A1:A5)`, 9.0},
		{`sum(A1:A2, B1, 0.5)`, 13.5},
		{`sum(D1:D9)`, 0.0},
		{`mean(A1:A5)`, 3.0},
		{`mean(A1:A2, 3)`, 2.0},
		{`max(A1:B2)`, 20.0},
		{`max(D1:D9, -4)`, -4.0},
		{`min(A1:B2)`, 1},
		{`median(A1:A5)`, 2.0},
		{`mode(A1:A5, 6)`, 6.0},
		{`stddev(c1:c2)`, 0.5},
		{`variance(c1:c2)`, 0.5},
		{`len(A1:A5)`, 3},
		{`sum(map(A1:A5, "_x * 2"))`, 18.0},
		{`mean(int[1,2,3,4,5])`, 3.0},

		// if
		{`if(A1 < A2, "less", "more")`, "less"},
		{`if(A1 > A2, "less", "more")`, "more"},
		{`if(x == 0, 0, 10 / x)`, 0},
		{`1 + if(true, 2, 3) * 2`, 5},
		{`if(true, if(false, 1, 2), 3)`, 2},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			out, err := Evaluate(formulaContext(), tt.input)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(out, tt.expected) {
				t.Errorf("expected %T(%v), got %T(%v)", tt.expected, tt.expected, out, out)
			}
		})
	}
}

func TestErrorCodes(t *testing.T) {
	tests := []struct {
		input  string
		code   ErrorCode
		detail string
		offset int
	}{
		{``, CodeEmptyExpression, "", 0},
		{`5 @ 3`, CodeUnexpectedCharacter, "@", 2},
		{`1 + "open`, CodeUnterminatedString, "", 4},
		{`1 + 99999999999999999999`, CodeNumberOutOfRange, "99999999999999999999", 4},
		{`1 +`, CodeMissingValue, "", 3},
		{`1 + * 2`, CodeMissingValue, "*", 4},
		{`(1 + 2`, CodeMissingBracket, ")", 6},
		{`int[1`, CodeMissingBracket, "]", 5},
		{`1 2`, CodeUnexpectedToken, "2", 2},
		{`5:3`, CodeUnexpectedToken, ":", 1},

		{`sum(A1:)`, CodeInvalidRange, "A1:)", 4},
		{`A1:5`, CodeInvalidRange, "A1:5", 0},
		{`A1:`, CodeInvalidRange, "A1:", 0},
		{`A1:b2`, CodeInvalidRange, "A1:b2", 0},
		{`A0:A2`, CodeInvalidRange, "A0:A2", 0},
		{`first:last`, CodeInvalidRange, "first:last", 0},
		{`sum(A1:ZZZ9999999)`, CodeRangeTooLarge, "A1:ZZZ9999999", 4},

		{`A1 + total`, CodeUnknownVariable, "total", 5},
		{`1 + total(2)`, CodeUnknownFunction, "total", 4},
		{`1 + A1 / x`, CodeDivisionByZero, "/", 7},
		{`1.5 / 0`, CodeDivisionByZero, "/", 4},
		{`1 / 0.0`, CodeDivisionByZero, "/", 2},
		{`1 + div(1, 0)`, CodeDivisionByZero, "div", 4},
		{`sqrt()`, CodeArgumentCount, "sqrt", 0},
		{`if(true, 1)`, CodeArgumentCount, "if", 0},
		{`mean()`, CodeArgumentCount, "mean", 0},
		{`A1 + T1`, CodeArgumentType, "+", 3},
		{`A1 < T1`, CodeArgumentType, "<", 3},
		{`sqrt(T1)`, CodeArgumentType, "sqrt", 0},
		{`sum(T1:T2)`, CodeArgumentType, "sum", 0},
		{`1 << -1`, CodeArgumentValue, "<<", 2},
		{`date("tomorrow")`, CodeArgumentValue, "date", 0},
		{`mean(D1:D9)`, CodeNotEnoughValues, "mean", 0},
		{`variance(A1:A1)`, CodeNotEnoughValues, "variance", 0},
		{`if(1, 2, 3)`, CodeNotBoolean, "if", 0},
		{`true && 1`, CodeNotBoolean, "&&", 5},
		{`1 + map(A1:A2, "_x / 0")`, CodeDivisionByZero, "/", 4},
		{`reduce(A1:A2, "total")`, CodeUnknownFunction, "total", 0},

		// off by default
		{`env("HOME")`, CodeUnknownFunction, "env", 0},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			out, err := Evaluate(formulaContext(), tt.input)

			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("expected an *Error, got %v and error %v", out, err)
			}
			if e.Code != tt.code || e.Detail != tt.detail || e.Offset != tt.offset {
				t.Errorf("expected %s %q at %d, got %s %q at %d", tt.code, tt.detail, tt.offset, e.Code, e.Detail, e.Offset)
			}
			if e.Error() == "" {
				t.Error("expected a message")
			}
		})
	}
}

// Every error of a builtin function has a code.
func TestBuiltinErrorCodes(t *testing.T) {
	for name := range BuiltinFunctions {
		if name == "custom" { // registered by another test
			continue
		}
		for _, args := range []string{``, `true`, `true, true`, `true, true, true`} {
			input := name + `(` + args + `)`
			_, err := Evaluate(formulaContext(), input)

			var e *Error
			if err != nil && !errors.As(err, &e) {
				t.Errorf("%s: no code for error %q", input, err)
			}
		}
	}
}

func TestCustomFunctionError(t *testing.T) {
	expected := errors.New("custom error")
	RegisterFunction("fails", func(context.Context, ...any) (any, error) { return nil, expected })
	defer delete(BuiltinFunctions, "fails")

	if _, err := Evaluate(formulaContext(), `1 + fails()`); err != expected {
		t.Errorf("expected the error of the function, got %v", err)
	}
	if _, err := Evaluate(formulaContext(), `map(A1:A2, "fails()")`); !errors.Is(err, expected) {
		t.Errorf("expected the error of the function, got %v", err)
	}
}

func TestIfDoesNotEvaluateOtherValue(t *testing.T) {
	calls := 0
	RegisterFunction("count", func(context.Context, ...any) (any, error) { calls++; return calls, nil })
	defer delete(BuiltinFunctions, "count")

	if _, err := Evaluate(formulaContext(), `if(true, 1, count())`); err != nil {
		t.Fatal(err)
	}
	if calls != 0 {
		t.Errorf("expected no calls, got %d", calls)
	}
}
