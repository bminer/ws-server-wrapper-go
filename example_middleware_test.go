package wrapper_test

import (
	"context"
	"log"
	"time"

	wrapper "github.com/bminer/ws-server-wrapper-go"
)

// logging logs when each handler starts, then how long it took and any error
// it returned.
func logging(
	ctx context.Context, channel, eventName string, next wrapper.NextFunc,
) (any, error) {
	start := time.Now()
	log.Printf("logging: start %q", eventName)
	res, err := next(ctx) // runs timeout, then the handler
	log.Printf(
		"logging: %q done in %v (err: %v)", eventName, time.Since(start), err,
	)
	return res, err
}

// timeout gives each handler 30 seconds to finish.
func timeout(
	ctx context.Context, channel, eventName string, next wrapper.NextFunc,
) (any, error) {
	log.Printf("timeout: start %q", eventName)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()        // released as soon as the handler returns
	res, err := next(ctx) // runs the handler
	log.Printf("timeout: %q done", eventName)
	return res, err
}

// ExampleServer_SetMiddleware shows how to wrap every event handler with two
// middleware functions.
//
// Middleware runs in the order given, so logging is the outermost. Code before
// next runs in that order, and code after next runs in reverse. Handling a
// "greet" event logs:
//
//	logging: start "greet"
//	timeout: start "greet"
//	timeout: "greet" done
//	logging: "greet" done in 1.2ms (err: <nil>)
//
// Because logging is the outermost, its timing includes timeout, and it sees
// the final result and error.
func ExampleServer_SetMiddleware() {
	wsServer := wrapper.NewServer()

	wsServer.On("greet", func(ctx context.Context, name string) (string, error) {
		return "Hello, " + name, nil
	})

	// SetMiddleware replaces any middleware set before, so pass all
	// middleware in one call.
	wsServer.SetMiddleware(logging, timeout)
}
