// Package lua runs Lua 5.1 for expronaut.RunWith.
//
//	expronaut.Plugin("lua", lua.Engine())
//	result, err := expronaut.RunWith(ctx, "lua", "local a = 5\nreturn a * 2")
package lua

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	lua "github.com/yuin/gopher-lua"
	"github.com/yuin/gopher-lua/ast"
	"github.com/yuin/gopher-lua/parse"
)

const (
	chunkName    = "script"
	maxCallStack = 200     // calls inside each other
	maxRegistry  = 1 << 18 // values on the stack
	maxString    = 1000000 // bytes that string.rep can make
	maxOutput    = 100000  // bytes that are printed, the rest is left out
	maxValues    = 100000  // values in the result, or in a variable
	maxDepth     = 100     // tables inside each other
)

// function is a Go function that a script can call.
type function = func(ctx context.Context, args ...any) (any, error)

var errTooLarge = errors.New("value is too large, or contains itself")

type engine struct{}

// Engine returns the engine to use with expronaut.Plugin. Scripts have print and the
// string, table, math and coroutine libraries, but no access to files, the network or
// the system, other than with the functions they are given. The memory they use is
// not limited.
func Engine() engine { return engine{} }

// scriptError is an error with the line in the script it is on.
type scriptError struct {
	message string
	line    int
	cause   error // the error of a Go function
}

func (e *scriptError) Error() string { return e.message }
func (e *scriptError) Line() int     { return e.line }
func (e *scriptError) Unwrap() error { return e.cause }

// Run runs the script and returns what it returns, as an array when that is more
// than one value. A script of a single expression does not need a return.
func (engine) Run(ctx context.Context, script string, variables map[string]any) (any, string, error) {
	proto, err := compile(script)
	if err != nil {
		return nil, "", err
	}

	state := lua.NewState(lua.Options{
		SkipOpenLibs:    true,
		CallStackSize:   maxCallStack,
		RegistryMaxSize: maxRegistry,
	})
	defer state.Close()
	state.SetContext(ctx)

	var output strings.Builder
	openLibraries(state, &output)
	r := &session{ctx: ctx, state: state}

	for name, value := range variables {
		size := maxValues
		converted, err := r.toLua(reflect.ValueOf(value), 0, &size)
		if err != nil {
			return nil, "", fmt.Errorf("variable %s can not be used: %w", name, err)
		}
		state.SetGlobal(name, converted)
	}

	state.Push(state.NewFunctionFromProto(proto))
	if err := state.PCall(0, lua.MultRet, nil); err != nil {
		return nil, output.String(), r.runtimeError(err)
	}

	size := maxValues
	values := make([]any, state.GetTop())
	for i := range values {
		if values[i], err = toGo(state.Get(i+1), 0, &size); err != nil {
			return nil, output.String(), err
		}
	}

	switch len(values) {
	case 0:
		return nil, output.String(), nil
	case 1:
		return values[0], output.String(), nil
	}
	return values, output.String(), nil
}

// session is a single run of a script.
type session struct {
	ctx   context.Context
	state *lua.LState

	// The last error of a Go function, and its message in the script.
	failure error
	raised  string
}

func compile(script string) (*lua.FunctionProto, error) {
	// A single expression, such as 1 + 2, is not a script in Lua.
	statements, err := parseScript("return " + script)
	if err != nil {
		statements, err = parseScript(script)
	}
	if err != nil {
		return nil, syntaxError(script, err)
	}

	proto, err := lua.Compile(statements, chunkName)
	if err != nil {
		return nil, syntaxError(script, err)
	}
	return proto, nil
}

func parseScript(script string) ([]ast.Stmt, error) {
	return parse.Parse(strings.NewReader(script), chunkName)
}

func openLibraries(state *lua.LState, output *strings.Builder) {
	for name, open := range map[string]lua.LGFunction{
		lua.BaseLibName:      lua.OpenBase,
		lua.StringLibName:    lua.OpenString,
		lua.TabLibName:       lua.OpenTable,
		lua.MathLibName:      lua.OpenMath,
		lua.CoroutineLibName: lua.OpenCoroutine,
	} {
		state.Push(state.NewFunction(open))
		state.Push(lua.LString(name))
		state.Call(1, 0)
	}

	// These read files, load code that is not limited in size, or are for debugging.
	for _, name := range []string{
		"dofile", "loadfile", "load", "loadstring", "require", "module",
		"collectgarbage", "newproxy", "_printregs",
	} {
		state.SetGlobal(name, lua.LNil)
	}

	state.SetGlobal("print", state.NewFunction(func(state *lua.LState) int {
		words := make([]string, state.GetTop())
		for i := range words {
			words[i] = state.ToStringMeta(state.Get(i + 1)).String()
		}
		text := strings.Join(words, "\t") + "\n"
		if left := maxOutput - output.Len(); len(text) > left {
			text = strings.ToValidUTF8(text[:left], "")
		}
		output.WriteString(text)
		return 0
	}))

	state.SetField(state.GetGlobal("string"), "rep", state.NewFunction(func(state *lua.LState) int {
		text, count := state.CheckString(1), max(state.CheckInt(2), 0)
		if len(text) > 0 && count > maxString/len(text) {
			state.RaiseError("string.rep makes a text that is too long")
		}
		state.Push(lua.LString(strings.Repeat(text, count)))
		return 1
	}))
}

// toGo converts a value to nil, bool, int, float64, string, []any or map[string]any.
func toGo(value lua.LValue, depth int, size *int) (any, error) {
	*size--
	if *size < 0 || depth > maxDepth {
		return nil, errTooLarge
	}

	switch v := value.(type) {
	case *lua.LNilType:
		return nil, nil
	case lua.LBool:
		return bool(v), nil
	case lua.LString:
		return string(v), nil
	case lua.LNumber:
		return number(float64(v)), nil
	case *lua.LTable:
		return tableToGo(v, depth, size)
	}
	return value.String(), nil // a function or coroutine
}

// number returns whole numbers as int, Lua has a single type for all numbers.
func number(f float64) any {
	if f == math.Trunc(f) && math.Abs(f) <= 1<<53 {
		return int(f)
	}
	return f
}

// tableToGo returns a table as an array when its keys are 1, 2, 3 and so on.
func tableToGo(table *lua.LTable, depth int, size *int) (any, error) {
	count := 0
	table.ForEach(func(lua.LValue, lua.LValue) { count++ })
	if count > *size {
		return nil, errTooLarge
	}

	if table.Len() == count {
		array := make([]any, count)
		for i := range array {
			element, err := toGo(table.RawGetInt(i+1), depth+1, size)
			if err != nil {
				return nil, err
			}
			array[i] = element
		}
		return array, nil
	}

	fields := make(map[string]any, count)
	var failure error
	table.ForEach(func(key, value lua.LValue) {
		if failure == nil {
			fields[key.String()], failure = toGo(value, depth+1, size)
		}
	})
	if failure != nil {
		return nil, failure
	}
	return fields, nil
}

// toLua copies a value, so that the script can not change the one it was given.
func (r *session) toLua(value reflect.Value, depth int, size *int) (lua.LValue, error) {
	*size--
	if *size < 0 || depth > maxDepth {
		return nil, errTooLarge
	}
	if !value.IsValid() {
		return lua.LNil, nil
	}
	if date, ok := value.Interface().(time.Time); ok {
		return lua.LNumber(date.Unix()), nil // as os.time in Lua
	}

	switch value.Kind() {
	case reflect.Interface:
		return r.toLua(value.Elem(), depth, size)
	case reflect.Bool:
		return lua.LBool(value.Bool()), nil
	case reflect.String:
		return lua.LString(value.String()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return lua.LNumber(value.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return lua.LNumber(value.Uint()), nil
	case reflect.Float32, reflect.Float64:
		return lua.LNumber(value.Float()), nil
	case reflect.Func:
		if value.IsNil() || !value.CanConvert(reflect.TypeFor[function]()) {
			break
		}
		return r.toFunction(value.Convert(reflect.TypeFor[function]()).Interface().(function)), nil
	case reflect.Slice, reflect.Array:
		table := r.state.NewTable()
		for i := range value.Len() {
			element, err := r.toLua(value.Index(i), depth+1, size)
			if err != nil {
				return nil, err
			}
			table.RawSetInt(i+1, element)
		}
		return table, nil
	case reflect.Map:
		if value.Type().Key().Kind() != reflect.String {
			break
		}
		table := r.state.NewTable()
		for _, key := range value.MapKeys() {
			field, err := r.toLua(value.MapIndex(key), depth+1, size)
			if err != nil {
				return nil, err
			}
			table.RawSetString(key.String(), field)
		}
		return table, nil
	}
	return nil, fmt.Errorf("type %s is not supported", value.Type())
}

// toFunction returns a function that calls f with copies of the arguments. An error
// of f is raised as a text with its message, the script gets nothing else of it.
func (r *session) toFunction(f function) lua.LValue {
	return r.state.NewFunction(func(state *lua.LState) int { // the state of a coroutine is another one
		value, err := r.call(f, state)
		if err != nil {
			r.failure, r.raised = err, state.Where(1)+" "+err.Error()
			state.Error(lua.LString(r.raised), 0)
		}
		state.Push(value)
		return 1
	})
}

func (r *session) call(f function, state *lua.LState) (lua.LValue, error) {
	size := maxValues
	args := make([]any, state.GetTop())
	for i := range args {
		var err error
		if args[i], err = toGo(state.Get(i+1), 0, &size); err != nil {
			return nil, fmt.Errorf("argument %d can not be used: %w", i+1, err)
		}
	}

	result, err := callGo(r.ctx, f, args)
	if err != nil {
		return nil, err
	}

	size = maxValues
	value, err := r.toLua(reflect.ValueOf(result), 0, &size)
	if err != nil {
		return nil, fmt.Errorf("result can not be used: %w", err)
	}
	return value, nil
}

// callGo turns a panic of f into an error, a script may not stop the program.
func callGo(ctx context.Context, f function, args []any) (result any, err error) {
	defer func() {
		if r := recover(); r != nil {
			result, err = nil, fmt.Errorf("function failed: %v", r)
		}
	}()

	return f(ctx, args...)
}

// position is the start of a message such as "script:2: attempt to call a nil value".
var position = regexp.MustCompile(`^` + chunkName + `:(\d+): ?`)

var atLine = regexp.MustCompile(` at line (\d+)$`)

func (r *session) runtimeError(err error) error {
	message := err.Error()
	var failure *lua.ApiError
	if errors.As(err, &failure) && failure.Object != nil {
		message = failure.Object.String() // without the stack trace
	}

	var cause error
	if r.failure != nil && message == r.raised {
		cause = r.failure
	}

	line := 0
	if parts := position.FindStringSubmatch(message); parts != nil {
		line, _ = strconv.Atoi(parts[1])
		message = message[len(parts[0]):]
	}
	return &scriptError{message: message, line: line, cause: cause}
}

func syntaxError(script string, err error) error {
	var syntax *parse.Error
	if errors.As(err, &syntax) {
		if syntax.Pos.Line == parse.EOF {
			return &scriptError{message: "syntax error at the end of the script", line: 1 + strings.Count(strings.TrimRight(script, " \t\r\n"), "\n")}
		}
		return &scriptError{message: fmt.Sprintf("%s near %q", syntax.Message, syntax.Token), line: syntax.Pos.Line}
	}

	var compile *lua.CompileError
	if errors.As(err, &compile) {
		line := compile.Line // the end of the function, the message can be more precise
		if parts := atLine.FindStringSubmatch(compile.Message); parts != nil {
			line, _ = strconv.Atoi(parts[1])
		}
		return &scriptError{message: compile.Message, line: line}
	}
	return err
}
