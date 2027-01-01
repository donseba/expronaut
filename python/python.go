// Package python runs Python for expronaut.RunWith.
//
//	expronaut.Plugin("python", python.Engine())
//	result, err := expronaut.RunWith(ctx, "python", "a = 5\na * 2")
package python

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/donseba/gpython/ast"
	"github.com/donseba/gpython/compile"
	"github.com/donseba/gpython/parser"
	"github.com/donseba/gpython/py"
	_ "github.com/donseba/gpython/stdlib"
)

const (
	scriptName = "script"
	resultName = "<result>" // a script can not have a variable with this name
	maxCalls   = 500        // calls inside each other
	maxMemory  = 256 << 20  // bytes that a script uses in total, about
	maxOutput  = 100000     // bytes that are printed, the rest is left out
	maxValues  = 100000     // values in the result, or in a variable
	maxDepth   = 100        // lists and dicts inside each other
)

// function is a Go function that a script can call.
type function = func(ctx context.Context, args ...any) (any, error)

var errTooLarge = errors.New("value is too large, or contains itself")

type engine struct{}

// Engine returns the engine to use with expronaut.Plugin. Scripts have the builtin
// functions and the modules math and random, but no access to files, the network or
// the system, other than with the functions they are given. A script that uses about
// 256 MB in total is stopped, also when it did not need all of it at once.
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

// Run runs the script and returns the value of its last line, when that is an expression.
func (engine) Run(ctx context.Context, script string, variables map[string]any) (any, string, error) {
	code, err := compileScript(script)
	if err != nil {
		return nil, "", syntaxError(script, err)
	}

	output := &limitedOutput{}
	vm := py.NewContext(py.ContextOpts{
		GoContext:  ctx,
		MaxAlloc:   maxMemory,
		MaxDepth:   maxCalls,
		Restricted: true,
		Modules:    []string{"math", "random"},
		Stdout:     output,
		Stderr:     output,
	})
	defer vm.Close()
	r := &session{ctx: ctx}

	globals := py.StringDict{}
	for name, value := range variables {
		size := maxValues
		if globals[name], err = r.toPython(name, reflect.ValueOf(value), 0, &size); err != nil {
			return nil, "", fmt.Errorf("variable %s can not be used: %w", name, err)
		}
	}
	module, err := vm.ModuleInit(&py.ModuleImpl{Info: py.ModuleInfo{Name: "__main__"}, Globals: globals})
	if err != nil {
		return nil, "", err
	}

	if _, err := vm.RunCode(code, module.Globals, module.Globals, nil); err != nil {
		return nil, output.String(), r.runtimeError(err)
	}

	var value any
	if result := module.Globals[resultName]; result != nil {
		size := maxValues
		if value, err = toGo(result, 0, &size); err != nil {
			return nil, output.String(), r.runtimeError(err)
		}
	}
	return value, output.String(), nil
}

// compileScript changes a last line such as a * 2 into an assignment to resultName.
func compileScript(script string) (*py.Code, error) {
	tree, err := parser.Parse(strings.NewReader(script), scriptName, py.ExecMode)
	if err != nil {
		return nil, err
	}
	if module, ok := tree.(*ast.Module); ok && len(module.Body) > 0 {
		last := len(module.Body) - 1
		if statement, ok := module.Body[last].(*ast.ExprStmt); ok {
			module.Body[last] = &ast.Assign{
				StmtBase: statement.StmtBase,
				Targets: []ast.Expr{&ast.Name{
					ExprBase: ast.ExprBase{Pos: statement.Pos},
					Id:       resultName,
					Ctx:      ast.Store,
				}},
				Value: statement.Value,
			}
		}
	}
	return compile.CompileAst(tree, scriptName)
}

// limitedOutput keeps the first maxOutput bytes that are printed.
type limitedOutput struct {
	text strings.Builder
	full bool
}

func (o *limitedOutput) String() string { return o.text.String() }

func (o *limitedOutput) Write(text []byte) (int, error) {
	if o.full {
		return len(text), nil
	}
	if left := maxOutput - o.text.Len(); len(text) > left {
		o.full = true
		o.text.WriteString(strings.ToValidUTF8(string(text[:left]), ""))
		return len(text), nil
	}
	return o.text.Write(text)
}

// session is a single run of a script.
type session struct {
	ctx context.Context

	// The last error of a Go function, and the exception in the script for it.
	failure error
	raised  *py.Exception
}

// toGo converts a value to nil, bool, int, float64, string, []any or map[string]any.
func toGo(value py.Object, depth int, size *int) (any, error) {
	*size--
	if *size < 0 || depth > maxDepth {
		return nil, errTooLarge
	}

	switch v := value.(type) {
	case py.NoneType:
		return nil, nil
	case py.Bool:
		return bool(v), nil
	case py.String:
		return string(v), nil
	case py.Int:
		return int(v), nil
	case *py.BigInt:
		f, _ := new(big.Float).SetInt((*big.Int)(v)).Float64()
		if math.IsInf(f, 0) {
			return nil, errors.New("number is too large")
		}
		return f, nil
	case py.Float:
		return float64(v), nil
	case py.Mapping:
		fields := make(map[string]any, min(v.Len(), max(*size, 0)))
		for _, key := range v.Keys() {
			name, err := py.StrAsString(key)
			if err != nil {
				return nil, err
			}
			field, _, err := v.Get(key)
			if err != nil {
				return nil, err
			}
			if fields[name], err = toGo(field, depth+1, size); err != nil {
				return nil, err
			}
		}
		return fields, nil
	case *py.List, py.Tuple, *py.Set, *py.FrozenSet, *py.Range, *py.DictView:
		array := []any{}
		var failure error
		err := py.Iterate(value, func(item py.Object) bool {
			var element any
			element, failure = toGo(item, depth+1, size)
			array = append(array, element)
			return failure != nil
		})
		if failure != nil {
			err = failure
		}
		if err != nil {
			return nil, err
		}
		return array, nil
	}
	return py.StrAsString(value) // an object, function or generator
}

// toPython copies a value, so that the script can not change the one it was given.
func (r *session) toPython(name string, value reflect.Value, depth int, size *int) (py.Object, error) {
	*size--
	if *size < 0 || depth > maxDepth {
		return nil, errTooLarge
	}
	if !value.IsValid() {
		return py.None, nil
	}
	if date, ok := value.Interface().(time.Time); ok {
		return py.Int(date.Unix()), nil // as time.time() in Python, in whole seconds
	}

	switch value.Kind() {
	case reflect.Interface:
		return r.toPython(name, value.Elem(), depth, size)
	case reflect.Bool:
		return py.NewBool(value.Bool()), nil
	case reflect.String:
		return py.String(value.String()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return py.Int(value.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return (*py.BigInt)(new(big.Int).SetUint64(value.Uint())).MaybeInt(), nil
	case reflect.Float32, reflect.Float64:
		return py.Float(value.Float()), nil
	case reflect.Func:
		if value.IsNil() || !value.CanConvert(reflect.TypeFor[function]()) {
			break
		}
		return r.toFunction(name, value.Convert(reflect.TypeFor[function]()).Interface().(function))
	case reflect.Slice, reflect.Array:
		list := py.NewListWithCapacity(min(value.Len(), max(*size, 0)))
		for i := range value.Len() {
			element, err := r.toPython(name, value.Index(i), depth+1, size)
			if err != nil {
				return nil, err
			}
			list.Append(element)
		}
		return list, nil
	case reflect.Map:
		if value.Type().Key().Kind() != reflect.String {
			break
		}
		keys := value.MapKeys()
		sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
		dict := py.NewDict()
		for _, key := range keys {
			field, err := r.toPython(key.String(), value.MapIndex(key), depth+1, size)
			if err != nil {
				return nil, err
			}
			if err := dict.Set(py.String(key.String()), field); err != nil {
				return nil, err
			}
		}
		return dict, nil
	}
	return nil, fmt.Errorf("type %s is not supported", value.Type())
}

// toFunction returns a function that calls f with copies of the arguments. An error of
// f is raised as a RuntimeError with its message, the script gets nothing else of it.
// Keyword arguments are one map after the others: f(1, a=2) calls it with 1 and {a: 2}.
func (r *session) toFunction(name string, f function) (py.Object, error) {
	return py.NewMethod(name, func(_ py.Object, args py.Tuple, named py.StringDict) (py.Object, error) {
		value, err := r.call(name, f, args, named)
		if err != nil {
			r.failure, r.raised = err, py.ExceptionNewf(py.RuntimeError, "%s", err)
			return nil, r.raised
		}
		return value, nil
	}, 0, "")
}

func (r *session) call(name string, f function, args py.Tuple, named py.StringDict) (py.Object, error) {
	size := maxValues
	given := make([]any, len(args), len(args)+1)
	for i, arg := range args {
		var err error
		if given[i], err = toGo(arg, 0, &size); err != nil {
			return nil, fmt.Errorf("argument %d can not be used: %w", i+1, err)
		}
	}
	if len(named) > 0 {
		fields := make(map[string]any, len(named))
		for key, arg := range named {
			var err error
			if fields[key], err = toGo(arg, 0, &size); err != nil {
				return nil, fmt.Errorf("argument %s can not be used: %w", key, err)
			}
		}
		given = append(given, fields)
	}

	result, err := callGo(r.ctx, f, given)
	if err != nil {
		return nil, err
	}

	size = maxValues
	value, err := r.toPython(name, reflect.ValueOf(result), 0, &size)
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

func (r *session) runtimeError(err error) error {
	if r.raised != nil {
		var info py.ExceptionInfo
		if errors.As(err, &info) && info.Value == py.Object(r.raised) {
			return &scriptError{message: r.failure.Error(), line: lineOf(info), cause: r.failure}
		}
	}
	return newError(err)
}

// lineOf returns the line where an exception was raised, in the function that was called last.
func lineOf(info py.ExceptionInfo) int {
	line := 0
	for trace := info.Traceback; trace != nil; trace = trace.Next {
		line = int(trace.Lineno)
	}
	return line
}

// syntaxError keeps the line of an unexpected end within the script.
func syntaxError(script string, err error) error {
	err = newError(err)
	if e, ok := err.(*scriptError); ok {
		e.line = min(e.line, 1+strings.Count(strings.TrimRight(script, " \t\r\n"), "\n"))
	}
	return err
}

// newError converts a Python exception, other errors are returned as they are.
func newError(err error) error {
	line := 0
	var info py.ExceptionInfo
	var exception *py.Exception
	if errors.As(err, &info) {
		line = lineOf(info)
		exception, _ = info.Value.(*py.Exception)
	} else {
		errors.As(err, &exception)
	}
	if exception == nil {
		return err
	}

	if exception.Base.IsSubtype(py.SyntaxError) {
		if number, ok := exception.Dict["lineno"].(py.Int); ok {
			line = int(number)
		}
	}
	message := exception.Base.Name
	if text, err := py.StrAsString(exception); err == nil && text != "" {
		message += ": " + text
	}
	return &scriptError{message: message, line: line}
}
