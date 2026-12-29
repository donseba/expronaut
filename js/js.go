// Package js runs JavaScript for expronaut.RunWith.
//
//	expronaut.Plugin("js", js.Engine())
//	result, err := expronaut.RunWith(ctx, "js", "const a = 5; a * 2")
package js

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"time"

	"github.com/dop251/goja"
	"github.com/dop251/goja/parser"
)

const (
	maxCallStack = 1000   // calls inside each other
	maxOutput    = 100000 // bytes that are printed, the rest is left out
	maxValues    = 100000 // values in the result, or in a variable
	maxDepth     = 100    // arrays and objects inside each other
)

// function is a Go function that a script can call.
type function = func(ctx context.Context, args ...any) (any, error)

var errTooLarge = errors.New("value is too large, or contains itself")

type engine struct{}

// Engine returns the engine to use with expronaut.Plugin. Scripts have the standard
// JavaScript objects and console.log, but no access to files, the network or the
// system, other than with the functions they are given. The memory they use is not limited.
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

// Run runs the script and returns the value of its last statement. When that is
// a promise that is settled, its result is used.
func (engine) Run(ctx context.Context, script string, variables map[string]any) (any, string, error) {
	program, err := parser.ParseFile(nil, "", script, 0, parser.WithDisableSourceMaps)
	if err != nil {
		return nil, "", syntaxError(err)
	}
	compiled, err := goja.CompileAST(program, false)
	if err != nil {
		return nil, "", syntaxError(err)
	}

	r := &session{ctx: ctx, vm: goja.New()}
	r.vm.SetMaxCallStackSize(maxCallStack)
	r.newError, r.newDate = r.vm.Get("Error"), r.vm.Get("Date")

	for name, value := range variables {
		size := maxValues
		converted, err := r.toJS(reflect.ValueOf(value), 0, &size)
		if err == nil {
			err = r.vm.Set(name, converted)
		}
		if err != nil {
			return nil, "", fmt.Errorf("variable %s can not be used: %w", name, err)
		}
	}
	r.addConsole()

	stop := context.AfterFunc(ctx, func() { r.vm.Interrupt(ctx.Err()) })
	defer stop()

	result, err := r.vm.RunProgram(compiled)
	if err != nil {
		return nil, r.output.String(), r.runtimeError(err)
	}

	value, err := r.result(result)
	return value, r.output.String(), err
}

// session is a single run of a script.
type session struct {
	ctx    context.Context
	vm     *goja.Runtime
	output strings.Builder

	// Kept from before the script starts, which can replace them.
	newError, newDate goja.Value

	// The last error of a Go function, and what was thrown in the script for it.
	failure error
	thrown  *goja.Object
}

func (r *session) addConsole() {
	json := r.vm.GlobalObject().Get("JSON").ToObject(r.vm)
	stringify, _ := goja.AssertFunction(json.Get("stringify"))

	log := func(call goja.FunctionCall) goja.Value {
		words := make([]string, len(call.Arguments))
		for i, argument := range call.Arguments {
			words[i] = r.text(argument, stringify)
		}
		r.print(strings.Join(words, " ") + "\n")
		return goja.Undefined()
	}

	console := r.vm.NewObject()
	for _, name := range []string{"log", "info", "warn", "error", "debug"} {
		_ = console.Set(name, log)
	}
	_ = r.vm.Set("console", console)
}

// text returns a value as it is printed, objects and arrays as JSON.
func (r *session) text(value goja.Value, stringify goja.Callable) string {
	object, ok := value.(*goja.Object)
	if !ok || object.ClassName() == "Function" || object.ClassName() == "Error" {
		return value.String()
	}

	json, err := stringify(goja.Undefined(), object)
	if r.ctx.Err() != nil {
		// The call above took the interrupt, the script has to stop as well.
		r.vm.Interrupt(r.ctx.Err())
		return ""
	}
	if err != nil || goja.IsUndefined(json) {
		return "[object " + object.ClassName() + "]"
	}
	return json.String()
}

func (r *session) print(text string) {
	if left := maxOutput - r.output.Len(); len(text) > left {
		text = strings.ToValidUTF8(text[:left], "")
	}
	r.output.WriteString(text)
}

// protect calls f and returns an error when the script code it uses, such as a getter, fails.
func (r *session) protect(f func() error) error {
	var err error
	call, _ := goja.AssertFunction(r.vm.ToValue(func(goja.FunctionCall) goja.Value {
		err = f()
		return goja.Undefined()
	}))
	if _, failure := call(goja.Undefined()); failure != nil {
		return r.runtimeError(failure)
	}
	return err
}

// toPromise returns nil when the value is not a promise. Only a promise may be
// exported here, exporting a large array takes long and can not be stopped.
func toPromise(value goja.Value) *goja.Promise {
	object, ok := value.(*goja.Object)
	if !ok || object.ExportType() != reflect.TypeFor[*goja.Promise]() {
		return nil
	}
	promise, _ := object.Export().(*goja.Promise)
	return promise
}

func (r *session) result(value goja.Value) (result any, err error) {
	if promise := toPromise(value); promise != nil {
		switch promise.State() {
		case goja.PromiseStateRejected:
			reason := promise.Result()
			return nil, &scriptError{message: r.safeString(reason), cause: r.cause(reason)}
		case goja.PromiseStateFulfilled:
			value = promise.Result()
		default:
			return nil, errors.New("the result is a promise that is never settled")
		}
	}

	err = r.protect(func() (err error) {
		size := maxValues
		result, err = r.toGo(value, 0, &size)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// toGo converts a value to nil, bool, int, float64, string, time.Time, []any or map[string]any.
func (r *session) toGo(value goja.Value, depth int, size *int) (any, error) {
	*size--
	if *size < 0 || depth > maxDepth {
		return nil, errTooLarge
	}
	if value == nil || goja.IsUndefined(value) || goja.IsNull(value) {
		return nil, nil
	}

	object, ok := value.(*goja.Object)
	if !ok {
		switch v := value.Export().(type) {
		case int64:
			return int(v), nil
		case bool, float64, string:
			return v, nil
		}
		return value.String(), nil // a symbol or bigint
	}

	switch object.ClassName() {
	case "Array":
		length := object.Get("length").ToInteger()
		if length > int64(*size) {
			return nil, errTooLarge
		}
		array := make([]any, length)
		for i := range array {
			element, err := r.toGo(object.Get(fmt.Sprint(i)), depth+1, size)
			if err != nil {
				return nil, err
			}
			array[i] = element
		}
		return array, nil
	case "Object":
		fields := map[string]any{}
		for _, key := range object.Keys() {
			field, err := r.toGo(object.Get(key), depth+1, size)
			if err != nil {
				return nil, err
			}
			fields[key] = field
		}
		return fields, nil
	case "Date":
		if date, ok := object.Export().(time.Time); ok {
			return date, nil
		}
	}
	return object.String(), nil
}

// toJS copies a value, so that the script can not change the one it was given.
func (r *session) toJS(value reflect.Value, depth int, size *int) (goja.Value, error) {
	*size--
	if *size < 0 || depth > maxDepth {
		return nil, errTooLarge
	}
	if !value.IsValid() {
		return goja.Null(), nil
	}
	if date, ok := value.Interface().(time.Time); ok {
		return r.vm.New(r.newDate, r.vm.ToValue(date.UnixMilli()))
	}

	switch value.Kind() {
	case reflect.Interface:
		return r.toJS(value.Elem(), depth, size)
	case reflect.Bool:
		return r.vm.ToValue(value.Bool()), nil
	case reflect.String:
		return r.vm.ToValue(value.String()), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return r.vm.ToValue(value.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if value.Uint() > math.MaxInt64 {
			return r.vm.ToValue(float64(value.Uint())), nil
		}
		return r.vm.ToValue(int64(value.Uint())), nil
	case reflect.Float32, reflect.Float64:
		return r.vm.ToValue(value.Float()), nil
	case reflect.Func:
		if value.IsNil() || !value.CanConvert(reflect.TypeFor[function]()) {
			break
		}
		return r.toFunction(value.Convert(reflect.TypeFor[function]()).Interface().(function)), nil
	case reflect.Slice, reflect.Array:
		elements := make([]any, value.Len())
		for i := range elements {
			element, err := r.toJS(value.Index(i), depth+1, size)
			if err != nil {
				return nil, err
			}
			elements[i] = element
		}
		return r.vm.NewArray(elements...), nil
	case reflect.Map:
		if value.Type().Key().Kind() != reflect.String {
			break
		}
		object := r.vm.NewObject()
		for _, key := range value.MapKeys() {
			field, err := r.toJS(value.MapIndex(key), depth+1, size)
			if err != nil {
				return nil, err
			}
			if err := object.Set(key.String(), field); err != nil {
				return nil, err
			}
		}
		return object, nil
	}
	return nil, fmt.Errorf("type %s is not supported", value.Type())
}

// toFunction returns a function that calls f with copies of the arguments. An error
// of f is thrown as an Error with its message, the script gets nothing else of it.
func (r *session) toFunction(f function) goja.Value {
	result := r.vm.ToValue(func(call goja.FunctionCall) goja.Value {
		value, err := r.call(f, call.Arguments)
		if err != nil {
			r.throw(err)
		}
		return value
	}).(*goja.Object)

	// The default is the name of the function in this package.
	_ = result.DefineDataProperty("name", r.vm.ToValue(""), goja.FLAG_FALSE, goja.FLAG_TRUE, goja.FLAG_FALSE)
	return result
}

func (r *session) call(f function, arguments []goja.Value) (goja.Value, error) {
	size := maxValues
	args := make([]any, len(arguments))
	for i, argument := range arguments {
		var err error
		if args[i], err = r.toGo(argument, 0, &size); err != nil {
			return nil, fmt.Errorf("argument %d can not be used: %w", i+1, err)
		}
	}

	result, err := callGo(r.ctx, f, args)
	if err != nil {
		return nil, err
	}

	size = maxValues
	value, err := r.toJS(reflect.ValueOf(result), 0, &size)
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

// throw stops the script with an error it can catch.
func (r *session) throw(err error) {
	thrown, failure := r.vm.New(r.newError, r.vm.ToValue(err.Error()))
	if failure != nil {
		panic(r.vm.ToValue(err.Error()))
	}
	r.failure, r.thrown = err, thrown
	panic(thrown)
}

// cause returns the error of the Go function that a value was thrown for, if there is one.
func (r *session) cause(value goja.Value) error {
	if object, ok := value.(*goja.Object); ok && object == r.thrown {
		return r.failure
	}
	return nil
}

// safeString returns the text of a thrown value, whose toString can fail as well.
func (r *session) safeString(value goja.Value) string {
	text := "unknown error"
	_ = r.protect(func() error { text = value.String(); return nil })
	return text
}

func (r *session) runtimeError(err error) error {
	var exception *goja.Exception
	if !errors.As(err, &exception) {
		return err // interrupted, or too many calls inside each other
	}

	result := &scriptError{message: "unknown error", cause: r.cause(exception.Value())}
	for _, frame := range exception.Stack() {
		if line := frame.Position().Line; line > 0 {
			result.line = line
			break
		}
	}
	// Not with protect, an error that fails to show itself would never end.
	func() {
		defer func() { _ = recover() }()
		result.message = exception.Value().String()
	}()
	return result
}

func syntaxError(err error) error {
	var list parser.ErrorList
	if errors.As(err, &list) && len(list) > 0 {
		first := list[0]
		return &scriptError{message: "SyntaxError: " + first.Message, line: first.File.Position(first.Offset).Line}
	}

	var syntax *goja.CompilerSyntaxError
	if errors.As(err, &syntax) && syntax.File != nil {
		return &scriptError{message: "SyntaxError: " + syntax.Message, line: syntax.File.Position(syntax.Offset).Line}
	}
	return err
}
