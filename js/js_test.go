package js

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func variables() map[string]any {
	return map[string]any{
		"price": 12.5, "amount": 3, "name": "Ann", "none": nil,
		"list":  []any{3, 1, 2},
		"ints":  []int{1, 2},
		"order": map[string]any{"total": 5, "lines": []any{1}},
		"day":   time.Date(2024, 2, 1, 0, 0, 0, 0, time.UTC),
	}
}

// run stops the test when a script is not stopped by its time limit.
func run(t *testing.T, script string, given map[string]any) (any, string, error) {
	t.Helper()
	guard := time.AfterFunc(10*time.Second, func() { panic("not stopped: " + script) })
	defer guard.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	return Engine().Run(ctx, script, given)
}

func TestValues(t *testing.T) {
	tests := []struct {
		script   string
		expected any
	}{
		{"1 + 2", 3},
		{"5 / 2", 2.5},
		{"const a = 5;\nlet b = a * 2;\nb", 10},
		{"let t = 0; for (let i = 1; i <= 10; i++) t += i; t", 55},
		{"function f(n) { return n < 2 ? n : f(n-1) + f(n-2) } f(10)", 55},
		{"'a' + `b${1 + 1}`", "ab2"},
		{"true && !false", true},
		{"undefined", nil}, {"null", nil}, {"", nil}, {"const a = 1", nil},
		{"[1, 'a', [2.5, null]]", []any{1, "a", []any{2.5, nil}}},
		{"({a: 1, b: {c: [2]}})", map[string]any{"a": 1, "b": map[string]any{"c": []any{2}}}},
		{"new Date(0)", time.Unix(0, 0)},
		{"(async () => { return await 5 })()", 5},
		{"price * amount", 37.5},
		{"list.sort().join('-') + name", "1-2-3Ann"},
		{"ints[1] + order.total + order.lines.length", 8},
		{"none === null", true},
		{"day.getUTCMonth()", 1},
		{"typeof require + typeof process + typeof fetch", "undefinedundefinedundefined"},
	}
	for _, tt := range tests {
		t.Run(tt.script, func(t *testing.T) {
			value, _, err := run(t, tt.script, variables())
			if err != nil {
				t.Fatal(err)
			}
			if day, ok := value.(time.Time); ok && day.Equal(tt.expected.(time.Time)) {
				return
			}
			if !reflect.DeepEqual(value, tt.expected) {
				t.Errorf("expected %#v, got %#v", tt.expected, value)
			}
		})
	}
}

func TestVariablesAreCopied(t *testing.T) {
	given := variables()
	if _, _, err := run(t, "list.push(9); order.total = 0; order.lines[0] = 7; name = 'Bo'", given); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(given, variables()) {
		t.Errorf("the variables were changed: %v", given)
	}
	if _, _, err := run(t, "1", map[string]any{"f": func() {}}); err == nil {
		t.Error("expected an error for a function")
	}
}

func TestOutput(t *testing.T) {
	_, output, err := run(t, "console.log('a', 1, [1, {b: 2}]); console.error(null, new Error('x')); const o = {}; o.o = o; console.log(o); oops", nil)
	if err == nil || output != "a 1 [1,{\"b\":2}]\nnull Error: x\n[object Object]\n" {
		t.Errorf("unexpected output: %q, %v", output, err)
	}
	if _, output, _ := run(t, "for (let i = 0; i < 20000; i++) console.log('ééééé')", nil); len(output) > maxOutput {
		t.Errorf("output of %d bytes", len(output))
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		script, message string
		line            int
	}{
		{"1\nfoo", "ReferenceError: foo is not defined", 2},
		{"let a = 1\n\nnull.x", "TypeError", 3},
		{"1\nlet = = 2", "SyntaxError", 2},
		{"let a = 1\nlet a = 2", "SyntaxError", 2},
		{"\nthrow 'own'", "own", 2},
		{"\nthrow new Error('own')", "Error: own", 2},
		{"\n[1].map(x => {\n x.y.z })", "TypeError", 3},
		{"Promise.reject(new Error('later'))", "later", 0},
		{"new Promise(() => {})", "never settled", 0},
		{"const a = []; a[0] = a; a", "contains itself", 0},
		{"new Array(1e9)", "too large", 0},
		{"({get a() { throw new Error('getter') }})", "getter", 1},
		{"throw {toString() { throw 1 }}", "unknown error", 1},
	}
	for _, tt := range tests {
		t.Run(tt.script, func(t *testing.T) {
			value, _, err := run(t, tt.script, nil)
			if err == nil {
				t.Fatalf("expected an error, got %v", value)
			}
			line := 0
			var located interface{ Line() int }
			if errors.As(err, &located) {
				line = located.Line()
			}
			if !strings.Contains(err.Error(), tt.message) || line != tt.line {
				t.Errorf("unexpected error on line %d: %v", line, err)
			}
		})
	}
}

// A script may not run longer than its time limit, whatever it tries.
func TestIsStopped(t *testing.T) {
	for _, script := range []string{
		"for (;;);",
		"for (;;) { try { for (;;); } catch (e) {} finally { for (;;); } }",
		"console.log({toJSON() { for (;;); }}); for (;;);",
		"[1].map(() => { for (;;); })",
		"({get a() { for (;;); }})",
		"throw {toString() { for (;;); }}",
		"Promise.resolve().then(() => { for (;;); })",
		"function f() { f() } f()",
	} {
		t.Run(script, func(t *testing.T) {
			start := time.Now()
			if _, _, err := run(t, script, nil); err == nil {
				t.Error("expected an error")
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("took %v", took)
			}
		})
	}
}

var errNotFound = errors.New("not found")

type named func(context.Context, ...any) (any, error)

func functions(got *[]any) map[string]any {
	return map[string]any{
		"find": func(ctx context.Context, args ...any) (any, error) {
			*got = args
			if len(args) == 0 {
				return nil, errNotFound
			}
			return map[string]any{"name": "Ann", "orders": []int{5, 7}}, nil
		},
		"named":  named(func(context.Context, ...any) (any, error) { return nil, nil }),
		"tools":  map[string]any{"two": func(context.Context, ...any) (any, error) { return 2, nil }},
		"panics": func(context.Context, ...any) (any, error) { panic("oops") },
		"broken": func(context.Context, ...any) (any, error) { return struct{}{}, nil },
		"wait":   func(ctx context.Context, _ ...any) (any, error) { <-ctx.Done(); return nil, ctx.Err() },
	}
}

func TestFunctions(t *testing.T) {
	tests := []struct {
		script   string
		expected any
		args     []any
	}{
		{"const c = find(12, 'a', undefined, [1.5, {b: true}]); c.name + c.orders[1]", "Ann7",
			[]any{12, "a", nil, []any{1.5, map[string]any{"b": true}}}},
		{"named()", nil, nil},
		{"[1, 2].map(tools.two)", []any{2, 2}, nil},
		{"let m; try { find() } catch (e) { m = e.message + (e instanceof Error) + Object.keys(e) } m", "not foundtrue", []any{}},
		{"(async () => (await find(1)).name)()", "Ann", []any{1}},
		{"String(find)", "function () { [native code] }", nil},
		{"let n = 0; for (let i = 0; i < 1000; i++) n += tools.two(); n", 2000, nil},
	}
	for _, tt := range tests {
		t.Run(tt.script, func(t *testing.T) {
			var got []any
			value, _, err := run(t, tt.script, functions(&got))
			if err != nil || !reflect.DeepEqual(value, tt.expected) || !reflect.DeepEqual(got, tt.args) {
				t.Errorf("unexpected result: %#v, %v, called with %#v", value, err, got)
			}
		})
	}
}

func TestFunctionErrors(t *testing.T) {
	tests := []struct {
		script, message string
		line            int
		cause           error
	}{
		{"1\nfind()", "Error: not found", 2, errNotFound},
		{"\ntry { find() } catch (e) { throw e }", "Error: not found", 2, errNotFound},
		{"try { find() } catch (e) {}\nthrow new Error('own')", "Error: own", 2, nil},
		{"(async () => { find() })()", "Error: not found", 0, errNotFound},
		{"Error = null; find()", "Error: not found", 1, errNotFound},
		{"\npanics()", "function failed: oops", 2, nil},
		{"\nbroken()", "result can not be used: type struct {} is not supported", 2, nil},
		{"const a = []; a[0] = a\nfind(1, a)", "argument 2 can not be used", 2, nil},
		{"find(new Array(1e9))", "too large", 1, nil},
		{"find({get a() { throw new Error('getter') }})", "Error: getter", 1, nil},
		{"wait()", "deadline", 0, context.DeadlineExceeded},
		{"for (;;) { try { wait() } catch (e) {} }", "deadline", 0, context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.script, func(t *testing.T) {
			var got []any
			_, _, err := run(t, tt.script, functions(&got))
			if err == nil || !strings.Contains(err.Error(), tt.message) {
				t.Fatalf("unexpected error: %v", err)
			}
			var located interface{ Line() int }
			if tt.line > 0 && (!errors.As(err, &located) || located.Line() != tt.line) {
				t.Errorf("unexpected line: %#v", err)
			}
			if tt.cause != nil && !errors.Is(err, tt.cause) || tt.cause == nil && errors.Is(err, errNotFound) {
				t.Errorf("unexpected cause: %#v", err)
			}
		})
	}
}
