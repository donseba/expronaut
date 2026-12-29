package expronaut

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

func runGuarded(ctx context.Context, script string) (out any, err error) {
	guard(script, func() { out, err = Run(ctx, script) })
	return out, err
}

func TestRun(t *testing.T) {
	tests := []struct {
		script   string
		expected any
	}{
		{"1 + 2", 3},
		{"1\n2", 2},
		{"a = 5", 5},
		{"a = 5\na * 2", 10},
		{"a=5\r\nb=a+1\r\na*b\r\n", 30},
		{"\n\n  a = 5\n\n\n  a\n\n", 5},
		{"a = 1\na = a + 1\na = a + 1", 3},
		{"price = 12.50\namount = 3\ntotal = price * amount\nif(total > 30, total * 0.9, total)", 33.75},

		// comments
		{"# only a comment\n1 # one\n# the end", 1},
		{"a = '# text' # comment\na", "# text"},
		{"sum(1, # one\n2)", 3.0},
		{"1 + # one\n2", 3},

		// an expression over several lines
		{"1 +\n2", 3},
		{"a = (1\n+ 2)\na", 3},
		{"sum(\n  1,\n  2\n)\n", 3.0},
		{"a = int[\n1,\n2\n]\nsum(a)", 3.0},
		{"a = 'one\ntwo'\na", "one\ntwo"},

		// a sign at the start of a line does not continue the previous line
		{"5\n-2", -2},
		{"a = 5\n-a", -5},
		{"a = 5\n(a)", 5},

		// comparing
		{"a = 5\na == 5", true},
		{"a = 5 == 5\na", true},

		// given variables
		{"x + 1", 4},
		{"x = x + 1\nx", 4},
		{"C1 = 6\nsum(A1:C1)", 10.0},
		{"sum = 3\nsum(sum, 1)", 4.0},
	}

	for _, tt := range tests {
		t.Run(tt.script, func(t *testing.T) {
			out, err := runGuarded(regressionContext(), tt.script)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(out, tt.expected) {
				t.Errorf("expected %v (%T), got %v (%T)", tt.expected, tt.expected, out, out)
			}
		})
	}
}

func TestRunErrors(t *testing.T) {
	tests := []struct {
		script string
		code   ErrorCode
		detail string
		line   int
	}{
		{"", CodeEmptyExpression, "", 1},
		{"# nothing\n\n", CodeEmptyExpression, "", 1},
		{"a = 1\nb = a + c\nb", CodeUnknownVariable, "c", 2},
		{"b = a\na = 1", CodeUnknownVariable, "a", 1},
		{"a = 0\n\n1 / a", CodeDivisionByZero, "/", 3},
		{"a = sum(\n1,\nc)", CodeUnknownVariable, "c", 3},
		{"list2 = any[1]\nmap(list2, 'nope')", CodeUnknownVariable, "nope", 2},

		{"a = \nb = 2", CodeMissingValue, "", 1},
		{"a = 1 +\n\n\n", CodeMissingValue, "", 1},
		{"= 5", CodeMissingValue, "=", 1},
		{"1\n1 2", CodeUnexpectedToken, "2", 2},
		{"a = (1 + 2\nb = 3", CodeMissingBracket, ")", 2},
		{"1\n\n$", CodeUnexpectedCharacter, "$", 3},
		{"1\n'open\n\n", CodeUnterminatedString, "", 2},

		{"1\n5 = a", CodeInvalidAssignment, "=", 2},
		{"a = b = 2", CodeInvalidAssignment, "=", 1},
		{"a + 1 = 2", CodeInvalidAssignment, "=", 1},
		{"true = 2", CodeInvalidAssignment, "=", 1},
		{"a = 1\nif(a = 1, 2, 3)", CodeInvalidAssignment, "=", 2},
		{"a.b = 2", CodeInvalidAssignment, "a.b", 1},
	}

	for _, tt := range tests {
		t.Run(tt.script, func(t *testing.T) {
			out, err := runGuarded(context.Background(), tt.script)

			var e *Error
			if !errors.As(err, &e) {
				t.Fatalf("expected an *Error, got %v (%v)", err, out)
			}
			if e.Code != tt.code || e.Detail != tt.detail || e.Line != tt.line {
				t.Errorf("expected %s %q on line %d, got %s %q on line %d: %v", tt.code, tt.detail, tt.line, e.Code, e.Detail, e.Line, err)
			}
			if !strings.HasPrefix(err.Error(), "line ") {
				t.Errorf("expected the line in the message, got %q", err)
			}
		})
	}
}

func TestRunKeepsGivenVariables(t *testing.T) {
	variables := map[string]any{"a": 1}
	if _, err := Run(SetVariables(context.Background(), variables), "a = 2\nb = 3"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(variables, map[string]any{"a": 1}) {
		t.Errorf("the given variables were changed: %v", variables)
	}
}

func TestRunCustomFunctionError(t *testing.T) {
	failure := errors.New("failure")
	RegisterFunction("failing", func(ctx context.Context, args ...any) (any, error) { return nil, failure })
	defer delete(BuiltinFunctions, "failing")

	_, err := Run(context.Background(), "1\nfailing()")
	if !errors.Is(err, failure) || err.Error() != "line 2: failure" {
		t.Errorf("unexpected error: %v", err)
	}
}

// Doubling a value on every line may not use up all memory or time.
func TestRunLimitsValues(t *testing.T) {
	for _, script := range []string{
		"a = 'text'" + strings.Repeat("\na = a + a", 60),
		"a = any[1]" + strings.Repeat("\na = any[a, a]", 60) + "\nsum(a)",
		"a = any[]" + strings.Repeat("\na = any[a, a]", 60) + "\nsum(a)",
	} {
		_, err := runGuarded(context.Background(), script)

		var e *Error
		if !errors.As(err, &e) || e.Code != CodeValueTooLarge || e.Detail != "a" {
			t.Errorf("%s: unexpected error: %v", shorten(script), err)
		}
	}
}

func TestRunCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	RegisterFunction("cancel", func(context.Context, ...any) (any, error) { cancel(); return 1, nil })
	defer delete(BuiltinFunctions, "cancel")

	if _, err := Run(ctx, "cancel()\n2"); !errors.Is(err, context.Canceled) {
		t.Errorf("expected the script to stop, got %v", err)
	}
}

// Assignments and comments are only for scripts.
func TestEvaluateIsNotAScript(t *testing.T) {
	for _, input := range []string{"a = 5", "1 # one", "1\n2"} {
		if out, err := evaluateGuarded(input); err == nil {
			t.Errorf("%q: expected an error, got %v", input, out)
		}
	}
}

func FuzzRun(f *testing.F) {
	for _, script := range []string{
		"a = 5\nb = a * 2 # double\nif(b == 10, 'yes', \"no\")",
		"a = (1 +\n2)\n-a", "a = \n", "a = b = 1", "x.y = 1", "a = int[1,\n2]\nsum(a)", "#", "\r\n", ")\n(", "'\n#",
	} {
		f.Add(script)
	}

	f.Fuzz(func(t *testing.T, script string) {
		_, _ = runGuarded(regressionContext(), script)
	})
}
