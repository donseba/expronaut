package python

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func variables() map[string]any {
	return map[string]any{
		"price": 12.5, "amount": 3, "name": "Ann", "none": nil,
		"list":  []any{3, 1, 2},
		"ints":  []int{1, 2},
		"order": map[string]any{"total": 5, "lines": []any{1}},
		"day":   time.Unix(86400, 0),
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
		{"a = 5\nb = a * 2\nb", 10},
		{"t = 0\nfor i in range(1, 11):\n    t += i\nt  # total\n\n", 55},
		{"def f(n):\n    return n if n < 2 else f(n-1) + f(n-2)\nf(10)", 55},
		{"a = 1; a + 1", 2},
		{"a = [\n  1,\n  2]\nsum(\n  a\n)", 3},
		{`"""a` + "\n" + `b"""`, "a\nb"},
		{"f'{price:.2f} {name!r}'", "12.50 'Ann'"},
		{"None", nil}, {"", nil}, {"# nothing", nil}, {"a = 1", nil},
		{"for i in range(3):\n    i", nil},
		{"print(1)", nil},
		{"1, 'a'", []any{1, "a"}},
		{"[1, 'a', (2.5, True)]", []any{1, "a", []any{2.5, true}}},
		{"[]", []any{}}, {"{}", map[string]any{}}, {"{3}", []any{3}},
		{"range(3)", []any{0, 1, 2}},
		{"{'a': 1}.items()", []any{[]any{"a", 1}}},
		{"{'a': 1, 2: {'c': [2]}}", map[string]any{"a": 1, "2": map[string]any{"c": []any{2}}}},
		{"2 ** 100", float64(1<<50) * (1 << 50)},
		{"price * amount", 37.5},
		{"list.sort()\n'-'.join(str(x) for x in list) + name", "1-2-3Ann"},
		{"ints[1] + order['total'] + len(order['lines'])", 8},
		{"none is None", true},
		{"day", 86400},
		{"import math, random\nrandom.seed(1)\nmath.sqrt(16) + random.randint(1, 1)", 5.0},
		{"class A:\n    def __str__(self): return 'text'\nA()", "text"},
		{"__name__", "__main__"},
		{"[*ints, *list]", []any{1, 2, 3, 1, 2}},
		{"{**order, 'total': 1_000}", map[string]any{"total": 1000, "lines": []any{1}}},
		{"total: int = 3\ntotal", 3},
		{"total: int = 3", nil},
		{"(n := amount) + n", 6},
		{"order | {'lines': 0}", map[string]any{"total": 5, "lines": 0}},
		{"'order-12'.removeprefix('order-')", "12"},
		{"import math\n[math.gcd(12, 18), math.isclose(0.1 + 0.2, 0.3)]", []any{6, true}},
		{"for x, in [(1,)]: y = x\ny", 1},
	}
	for _, tt := range tests {
		t.Run(tt.script, func(t *testing.T) {
			value, _, err := run(t, tt.script, variables())
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(value, tt.expected) {
				t.Errorf("expected %#v, got %#v", tt.expected, value)
			}
		})
	}
}

func TestVariablesAreCopied(t *testing.T) {
	given := variables()
	if _, _, err := run(t, "list[0] = 9\norder['total'] = 0\norder['lines'].append(7)\nname = 'Bo'", given); err != nil {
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
	_, output, err := run(t, "print('a', 1, None)\nprint()\noops()", nil)
	if err == nil || output != "a 1 None\n\n" {
		t.Errorf("unexpected output: %q, %v", output, err)
	}
	if _, output, _ := run(t, "for i in range(20000): print('ééééé')", nil); len(output) > maxOutput || len(output) < maxOutput-10 {
		t.Errorf("output of %d bytes", len(output))
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		script, message string
		line            int
	}{
		{"a = 1\nfoo()", "NameError: name 'foo' is not defined", 2},
		{"a = {}\n\na['b']", "KeyError: 'b'", 3},
		{"a = 1\nb = = 2", "SyntaxError: ", 2},
		{"a = 1\nif a:\n\n", "SyntaxError: ", 2},
		{"a = 1\nreturn a", "SyntaxError: ", 2},
		{"def f():\n    raise ValueError('own')\n\nf()", "ValueError: own", 2},
		{"class Own(Exception): pass\nraise Own", "Own", 2},
		{"a = []\na.append(a)\na", "contains itself", 0},
		{"\n2 ** 5000", "number is too large", 0},
		{"\ndef f(): f()\nf()", "RecursionError", 2},
		{"\nopen('/etc/passwd')", "NameError", 2},
		{"\nimport os", "ImportError", 2},
		{"\nimport sys", "ImportError", 2},
		{"\n'x' * 10**9", "too much memory", 0},
		{"a = 'x' * 10**6\nwhile True: b = a + a", "too much memory", 0},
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
		"while True: pass",
		"while True:\n    try:\n        while True: pass\n    except: pass",
		"def f():\n    try:\n        while True: yield 1\n    finally:\n        while True: pass\nfor x in f(): pass",
		"class A:\n    def __str__(self):\n        while True: pass\nprint(A())",
		"class A:\n    def __str__(self):\n        while True: pass\nA()",
		"sorted([3, 2, 1], key=lambda x: sum(range(10**15)))",
		"sum(range(10**15))",
		"any(iter(int, 1))",
	} {
		t.Run(script, func(t *testing.T) {
			start := time.Now()
			_, _, err := run(t, script, nil)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("unexpected error: %v", err)
			}
			if took := time.Since(start); took > 2*time.Second {
				t.Errorf("took %v", took)
			}
		})
	}
}

func TestConcurrent(t *testing.T) {
	var wait sync.WaitGroup
	for i := range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			value, _, err := Engine().Run(context.Background(), "import random\nclass A:\n    n = i\nd = {k: A.n for k in range(100)}\nsum(d.values())", map[string]any{"i": i})
			if err != nil || value != i*100 {
				t.Errorf("unexpected result: %v, %v", value, err)
			}
		}()
	}
	wait.Wait()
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
		"panics": func(context.Context, ...any) (any, error) { panic("oops %d") },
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
		{"c = find(12, 'a', None, [1.5, {'b': True}])\nc['name'] + str(c['orders'][1])", "Ann7",
			[]any{12, "a", nil, []any{1.5, map[string]any{"b": true}}}},
		{"named()", nil, nil},
		{"tools['two']() + tools['two']()", 4, nil},
		{"m = ''\ntry:\n    find()\nexcept RuntimeError as e:\n    m = str(e)\nm", "not found", []any{}},
		{"[find(x)['name'] for x in (1,)][0]", "Ann", []any{1}},
		{"find(1, size=[2, 3], color='red')['name']", "Ann", []any{1, map[string]any{"size": []any{2, 3}, "color": "red"}}},
		{"find(1, {'a': 2}, b=3)['name']", "Ann", []any{1, map[string]any{"a": 2}, map[string]any{"b": 3}}},
		{"find(1, **{'a': 2})['name']", "Ann", []any{1, map[string]any{"a": 2}}},
		{"find(x=1)['name']", "Ann", []any{map[string]any{"x": 1}}},
		{"find(1, **{})['name']", "Ann", []any{1}},
		{"list(map(find, [1]))[0]['name']", "Ann", []any{1}},
		{"n = 0\nfor i in range(1000): n += tools['two']()\nn", 2000, nil},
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
		{"a = 1\nfind()", "not found", 2, errNotFound},
		{"a = 1\nb = find()", "not found", 2, errNotFound},
		{"def f():\n    find()\ntry:\n    f()\nexcept Exception as e:\n    raise e", "not found", 0, errNotFound},
		{"try:\n    find()\nexcept: pass\nraise ValueError('own')", "ValueError: own", 4, nil},
		{"\na = panics()", "function failed: oops %d", 2, nil},
		{"\na = broken()", "result can not be used: type struct {} is not supported", 2, nil},
		{"a = []\na.append(a)\nb = find(1, a)", "argument 2 can not be used", 3, nil},
		{"a = []\na.append(a)\nb = find(1, x=a)", "argument x can not be used", 3, nil},
		{"a = wait()", "deadline", 0, context.DeadlineExceeded},
		{"while True:\n    try: wait()\n    except: pass", "deadline", 0, nil},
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
