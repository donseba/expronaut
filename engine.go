package expronaut

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// DefaultTimeLimit is how long RunWith lets a script run when the context has no deadline.
const DefaultTimeLimit = 5 * time.Second

// maxScriptLength limits the size of a script in bytes, because parsing a script
// that is nested very deeply can exhaust the stack.
const maxScriptLength = 100000

// Engine runs scripts in a language. It is made of standard types only, so that an
// engine can be a module of its own that does not depend on this one.
//
// Run has to stop when the context is done, may not change the variables, and can
// be called by several goroutines at once. The output is what the script printed,
// and is also returned when the script fails. An error can have a method
// Line() int with the line it is on, starting at 1, or 0 when that is not known.
//
// A variable of type func(context.Context, ...any) (any, error) is a function the
// script can call. When the script stops because of an error of that function, the
// error that Run returns should wrap it.
type Engine interface {
	Run(ctx context.Context, script string, variables map[string]any) (value any, output string, err error)
}

// Result is the result of a script.
type Result struct {
	Value  any    // The result of the script, nil when there is none
	Output string // What the script printed
}

var (
	enginesMutex sync.RWMutex
	engines      = map[string]Engine{"expronaut": ownEngine{}}
)

// Plugin makes an engine available to RunWith. An engine with the same name is replaced.
func Plugin(name string, engine Engine) {
	enginesMutex.Lock()
	defer enginesMutex.Unlock()

	engines[name] = engine
}

// Engines returns the sorted names of the engines that RunWith can use.
func Engines() []string {
	enginesMutex.RLock()
	defer enginesMutex.RUnlock()

	names := make([]string, 0, len(engines))
	for name := range engines {
		names = append(names, name)
	}
	slices.Sort(names)

	return names
}

// RunWith runs a script with an engine that was added with Plugin, or with
// "expronaut" for the language of Run. The script can use the variables passed
// with SetVariables, and call the functions in it. The output is also returned when there is an error.
//
// The script is stopped at the deadline of the context, or after DefaultTimeLimit
// when it has none.
func RunWith(ctx context.Context, name string, script string) (Result, error) {
	enginesMutex.RLock()
	engine := engines[name]
	enginesMutex.RUnlock()

	if engine == nil {
		return Result{}, &Error{Code: CodeUnknownEngine, Detail: name, Offset: -1, err: fmt.Errorf("unknown engine: %s", name)}
	}
	if len(script) > maxScriptLength {
		return Result{}, newError(CodeScriptTooLong, "script is longer than %d bytes", maxScriptLength)
	}

	if ctx == nil {
		ctx = context.Background()
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeLimit)
		defer cancel()
	}

	variables, _ := ctx.Value(ContextKey).(map[string]any)
	value, output, err := runEngine(ctx, engine, script, variables)
	if err != nil {
		return Result{Output: output}, engineError(ctx, err)
	}

	return Result{Value: value, Output: output}, nil
}

// runEngine turns a panic of the engine into an error, a script may not stop the program.
func runEngine(ctx context.Context, engine Engine, script string, variables map[string]any) (value any, output string, err error) {
	defer func() {
		if r := recover(); r != nil {
			value, err = nil, fmt.Errorf("engine failed: %v", r)
		}
	}()

	return engine.Run(ctx, script, variables)
}

// engineError converts an error of an engine to an *Error.
func engineError(ctx context.Context, err error) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return newError(CodeTimeLimit, "script takes too long: %w", ctx.Err())
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	if _, ok := err.(*Error); ok {
		return err
	}

	line := 0
	var located interface{ Line() int }
	if errors.As(err, &located) {
		line = located.Line()
	}
	if line > 0 {
		err = fmt.Errorf("line %d: %w", line, err)
	} else {
		err = fmt.Errorf("script failed: %w", err)
	}

	return &Error{Code: CodeScriptFailed, Offset: -1, Line: line, err: err}
}

// ownEngine runs scripts in the language of Run.
type ownEngine struct{}

func (ownEngine) Run(ctx context.Context, script string, _ map[string]any) (any, string, error) {
	value, err := Run(ctx, script)
	return value, "", err
}
