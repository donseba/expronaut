package lua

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
		{"return 5 / 2", 2.5},
		{"local a = 5\nlocal b = a * 2\nreturn b", 10},
		{"local t = 0\nfor i = 1, 10 do t = t + i end\nreturn t", 55},
		{"local function f(n) if n < 2 then return n end return f(n-1) + f(n-2) end\nreturn f(10)", 55},
		{"'a' .. 1", "a1"},
		{"-- comment\nreturn not false", true},
		{"nil", nil}, {"", nil}, {"local a = 1", nil},
		{"1, 'a'", []any{1, "a"}},
		{"{1, 'a', {2.5}}", []any{1, "a", []any{2.5}}},
		{"{}", []any{}},
		{"{a = 1, b = {c = {2}}}", map[string]any{"a": 1, "b": map[string]any{"c": []any{2}}}},
		{"{1, 2, x = 3}", map[string]any{"1": 1, "2": 2, "x": 3}},
		{"price * amount", 37.5},
		{"table.sort(list)\nreturn table.concat(list, '-') .. name", "1-2-3Ann"},
		{"ints[2] + order.total + #order.lines", 8},
		{"none == nil", true},
		{"day", 86400},
		{"string.rep('ab', 3)", "ababab"},
		{"select(2, pcall(error, 'x', 0))", "x"},
		{"tostring(os) .. tostring(io) .. tostring(require) .. tostring(load) .. tostring(debug)", "nilnilnilnilnil"},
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
	if _, _, err := run(t, "list[1] = 9\norder.total = 0\norder.lines[1] = 7\nname = 'Bo'", given); err != nil {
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
	_, output, err := run(t, "print('a', 1, nil)\nprint()\noops()", nil)
	if err == nil || output != "a\t1\tnil\n\n" {
		t.Errorf("unexpected output: %q, %v", output, err)
	}
	if _, output, _ := run(t, "for i = 1, 20000 do print('ééééé') end", nil); len(output) > maxOutput {
		t.Errorf("output of %d bytes", len(output))
	}
}

func TestErrors(t *testing.T) {
	tests := []struct {
		script, message string
		line            int
	}{
		{"local a = 1\nfoo()", "attempt to call", 2},
		{"local a = 1\n\nreturn a.b.c", "attempt to index", 3},
		{"local a = 1\nlocal = = 2", "syntax error", 2},
		{"local a = 1\nif a then\n\n", "end of the script", 2},
		{"local a = 1\ngoto nowhere", "", 2},
		{"\nerror('own')", "own", 2},
		{"\nerror({})", "table", 0},
		{"local a = {}\na[1] = a\nreturn a", "contains itself", 0},
		{"\nreturn string.rep('x', 1e9)", "too long", 2},
		{"local s = ''\nreturn s:rep(5) .. ('x'):rep(1e9)", "too long", 2},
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
		"while true do end",
		"while true do pcall(function() while true do end end) end",
		"coroutine.wrap(function() while true do end end)()",
		"print(setmetatable({}, {__tostring = function() while true do end end}))",
		"table.sort({3, 2, 1}, function() while true do end end)",
		"('a'):gsub('a', function() while true do end end)",
		"local function f() return 1 + f() end\nf()",
		"local t = setmetatable({}, {})\ngetmetatable(t).__index = function(_, k) return t[k] end\nreturn t.x",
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
