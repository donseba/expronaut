package expronaut

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type engineFunc func(ctx context.Context, script string, variables map[string]any) (any, string, error)

func (f engineFunc) Run(ctx context.Context, script string, variables map[string]any) (any, string, error) {
	return f(ctx, script, variables)
}

type lineError struct{ line int }

func (e lineError) Error() string { return "failure" }
func (e lineError) Line() int     { return e.line }

func plugin(t *testing.T, engine engineFunc) {
	t.Helper()
	Plugin("test", engine)
	t.Cleanup(func() { delete(engines, "test") })
}

func TestRunWithOwnLanguage(t *testing.T) {
	result, err := RunWith(regressionContext(), "expronaut", "a = x + 1 # four\na * 2")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(result, Result{Value: 8}) {
		t.Errorf("unexpected result: %#v", result)
	}

	var e *Error
	if _, err = RunWith(nil, "expronaut", "1\n1 / 0"); !errors.As(err, &e) || e.Code != CodeDivisionByZero || e.Line != 2 {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestPlugin(t *testing.T) {
	plugin(t, func(ctx context.Context, script string, variables map[string]any) (any, string, error) {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("expected a time limit")
		}
		return script, "printed", nil
	})

	if names := Engines(); !reflect.DeepEqual(names, []string{"expronaut", "test"}) {
		t.Errorf("unexpected engines: %v", names)
	}

	result, err := RunWith(context.Background(), "test", "script")
	if err != nil || !reflect.DeepEqual(result, Result{Value: "script", Output: "printed"}) {
		t.Errorf("unexpected result: %#v, %v", result, err)
	}
}

func TestRunWithErrors(t *testing.T) {
	failure := errors.New("failure")
	wait := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }

	tests := []struct {
		name    string
		run     func(ctx context.Context) error
		code    ErrorCode
		line    int
		message string
	}{
		{"plain", func(context.Context) error { return failure }, CodeScriptFailed, 0, "script failed: failure"},
		{"line", func(context.Context) error { return lineError{3} }, CodeScriptFailed, 3, "line 3: failure"},
		{"no line", func(context.Context) error { return lineError{0} }, CodeScriptFailed, 0, "script failed: failure"},
		{"panic", func(context.Context) error { panic("oops") }, CodeScriptFailed, 0, "script failed: engine failed: oops"},
		{"time limit", wait, CodeTimeLimit, 0, "script takes too long: context deadline exceeded"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plugin(t, func(ctx context.Context, _ string, _ map[string]any) (any, string, error) {
				return nil, "printed", tt.run(ctx)
			})
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()

			result, err := RunWith(ctx, "test", "")
			var e *Error
			if !errors.As(err, &e) || e.Code != tt.code || e.Line != tt.line || err.Error() != tt.message {
				t.Errorf("unexpected error: %#v, %v", err, err)
			}
			if tt.name != "panic" && result.Output != "printed" {
				t.Errorf("expected the output, got %#v", result)
			}
		})
	}

	var e *Error
	if _, err := RunWith(context.Background(), "nope", ""); !errors.As(err, &e) || e.Code != CodeUnknownEngine || e.Detail != "nope" {
		t.Errorf("unexpected error: %v", err)
	}
	if _, err := RunWith(context.Background(), "expronaut", string(make([]byte, maxScriptLength+1))); !errors.As(err, &e) || e.Code != CodeScriptTooLong {
		t.Errorf("unexpected error: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RunWith(ctx, "expronaut", "1"); !errors.Is(err, context.Canceled) {
		t.Errorf("unexpected error: %v", err)
	}
}

func TestFunctionVariables(t *testing.T) {
	failure := errors.New("not found")
	ctx := SetVariables(context.Background(), map[string]any{
		"find": func(_ context.Context, args ...any) (any, error) {
			if len(args) != 1 || args[0] != 12 {
				return nil, failure
			}
			return "Ann", nil
		},
		"sum":   func(context.Context, ...any) (any, error) { return "own", nil },
		"total": BuiltinFunctions["sum"],
		"max":   5,
		"none":  (func(context.Context, ...any) (any, error))(nil),
	})

	for script, expected := range map[string]any{
		"find(12)":               "Ann",
		"sum(1, 2)":              "own",
		"total(1, 2)":            3,
		"max(1, 2) + max":        7,
		"f = find\nf(3 * 4)":     "Ann",
		"if(true, 1, find('x'))": 1,
	} {
		if result, err := RunWith(ctx, "expronaut", script); err != nil || !equalNumber(result.Value, expected) && result.Value != expected {
			t.Errorf("%s: expected %v, got %v, %v", script, expected, result.Value, err)
		}
	}

	if _, err := Evaluate(ctx, "find(1)"); err != failure {
		t.Errorf("unexpected error: %v", err)
	}
	for _, name := range []string{"none", "unknown"} {
		var e *Error
		if _, err := Evaluate(ctx, name+"()"); !errors.As(err, &e) || e.Code != CodeUnknownFunction {
			t.Errorf("unexpected error: %v", err)
		}
	}
}
