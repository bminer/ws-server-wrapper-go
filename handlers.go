package wrapper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"sync"
)

// List of reserved event names. It is an error to send or receive events on the
// main channel with these event names.
const (
	EventOpen       = "open"
	EventConnect    = "connect"
	EventError      = "error"
	EventMessage    = "message"
	EventClose      = "close"
	EventDisconnect = "disconnect"
)

// IsReservedEvent checks if the event name is a reserved event name
func IsReservedEvent(eventName string) bool {
	switch eventName {
	case EventOpen:
		return true
	case EventConnect:
		return true
	case EventError:
		return true
	case EventMessage:
		return true
	case EventClose:
		return true
	case EventDisconnect:
		return true
	default:
		return false
	}
}

// handlerName is a unique key for a handler function. For named and main
// channels AnonymousChannel is nil; for anonymous (request-scoped) channels
// Channel is empty and AnonymousChannel is the channel. Anonymous channel IDs
// are only unique within a connection, so the channel itself is the key.
type handlerName struct {
	Channel          string
	AnonymousChannel *AnonymousChannel
	Event            string
}

var errorType = reflect.TypeFor[error]()
var contextType = reflect.TypeFor[context.Context]()

// HandlerContextFunc is a function that can modify the context passed to every
// registered event handler before it is called.
//
// Deprecated: Use [HandlerMiddleware] instead. A HandlerContextFunc has no way
// to release resources when the handler returns, so a context created with
// [context.WithTimeout] or [context.WithCancel] leaks until it expires or the
// connection closes.
type HandlerContextFunc func(
	ctx context.Context,
	channel string,
	eventName string,
) context.Context

// NextFunc calls the next [HandlerMiddleware] in the chain or, for the last
// middleware, the event handler itself. It returns the handler's result and
// error, a [NoEventListenerError] if no handler is registered for the event, or
// an [ArgumentError] if the event's arguments cannot be passed to the handler.
type NextFunc func(ctx context.Context) (any, error)

// HandlerMiddleware wraps every event handler call on a [Server]. channel is
// the channel name ("" for the main channel, or the numeric ID for an anonymous
// channel) and eventName is the name of the event being handled. Middleware
// runs in the same goroutine as the handler, so it can modify the handler's
// context, run code after the handler returns (e.g. `defer cancel()`), recover
// from panics, or inspect and replace the handler's result and error.
//
// Middleware must call next synchronously and at most once. Once the
// middleware returns, the handler's context is cancelled and, for requests, the
// response is sent. If middleware does not call next, neither subsequent
// middleware nor the event handler is called. For requests, the returned
// result and error are sent as the response; for events that are not requests,
// they are ignored.
//
// Middleware is also called for events that have no registered handler, so it
// can handle them itself. In that case, next returns a [NoEventListenerError],
// which middleware can detect with [errors.As] to respond differently to
// unknown events (much like a "404 Not Found" handler in an HTTP router).
// Similarly, if the event's arguments cannot be passed to the handler, next
// returns an [ArgumentError] (much like "400 Bad Request").
//
// When a request handler returns the *[AnonymousChannel] obtained from
// [Channel], middleware must return that exact pointer as the result for the
// anonymous channel to be opened.
type HandlerMiddleware func(
	ctx context.Context,
	channel string,
	eventName string,
	next NextFunc,
) (any, error)

// OpenHandler is the function signature for "open"/"connect" event handlers
// registered on the main channel of a [Server] or [Client].
type OpenHandler = func(*Client)

// ErrorHandler is the function signature for "error" event handlers registered
// on the main channel of a [Server] or [Client].
type ErrorHandler = func(*Client, error)

// MessageHandler is the function signature for "message" event handlers
// registered on the main channel of a [Server] or [Client]. The handler is
// called for every inbound message before the message is dispatched to its
// event handler; it is primarily useful for logging.
type MessageHandler = func(*Client, Message)

// CloseHandler is the function signature for "close"/"disconnect" event
// handlers. userClosed is true only when [Client.Close] was called explicitly
// by local code, which lets reconnection logic skip deliberate disconnections.
type CloseHandler = func(*Client, StatusCode, string, bool)

// CloseHandlerOld is the legacy three-argument form of [CloseHandler], kept for
// backward compatibility. Prefer [CloseHandler] for new code.
type CloseHandlerOld = func(*Client, StatusCode, string)

// Calls the handler function with the given arguments. Passes the Context to
// the handler if the first argument is a Context. The handler function must
// return two values: the result and an error. This function returns the result
// and error from the handler function.
func callHandler(
	ctx context.Context, handler any, arguments []json.RawMessage,
) (res any, err error) {
	handlerV := reflect.ValueOf(handler)
	handlerT := handlerV.Type()

	// Ensure handler is a function with the correct number of parameters
	if handlerT.Kind() != reflect.Func {
		return nil, errors.New("handler is not a function")
	}

	// Allow for optional Context as the first argument
	numIn := handlerT.NumIn()
	hasContext := numIn > 0 && handlerT.In(0) == contextType
	argOffset := 0
	if hasContext {
		argOffset = 1
	}
	if len(arguments) != numIn-argOffset {
		return nil, ArgumentError{Index: -1, Err: fmt.Errorf(
			"incorrect number of arguments: expected %d, got %d",
			numIn-argOffset, len(arguments),
		)}
	}

	// Ensure handler has the correct return values
	errOffset := 0
	switch handlerT.NumOut() {
	case 1:
	case 2:
		errOffset = 1
	default:
		return nil, errors.New("handler should return one or two values")
	}
	if !handlerT.Out(errOffset).Implements(errorType) {
		return nil, errors.New(
			"handler's last output type must implement error",
		)
	}

	// Decode JSON arguments based on parameter type
	ins := make([]reflect.Value, numIn)
	if hasContext {
		ins[0] = reflect.ValueOf(ctx)
	}
	for i := range arguments {
		paramT := handlerT.In(argOffset + i) // function parameter type
		argV := reflect.New(paramT)
		err = json.Unmarshal(arguments[i], argV.Interface())
		if err != nil {
			return nil, ArgumentError{Index: i, Err: err}
		}
		ins[argOffset+i] = argV.Elem()
	}

	// Call the handler
	outs := handlerV.Call(ins)

	// Convert output parameters
	if errOffset > 0 {
		res = outs[0].Interface()
	}
	errVal := outs[errOffset].Interface()
	if errVal != nil {
		err = errVal.(error)
	}

	return res, err
}

// emitReserved calls all handlers on the main channel with the specified event
// names. caller is called for each handler function; it is caller's
// responsibility to cast f to the appropriate function type and call it.
func emitReserved(
	caller func(f any) bool,
	lock *sync.Mutex,
	handlers map[handlerName]any,
	handlersOnce map[handlerName]any,
	eventNames ...string,
) bool {
	// Make a slice of handler functions to call
	handlerFuncs := make([]any, 0)
	// Populate handlerFuncs by reading from handlers and handlersOnce
	lock.Lock()
	for _, eventName := range eventNames {
		key := handlerName{Channel: "", Event: eventName}
		if h := handlers[key]; h != nil {
			handlerFuncs = append(handlerFuncs, h)
		}
		if h, ok := handlersOnce[key]; ok {
			delete(handlersOnce, key)
			if h != nil {
				handlerFuncs = append(handlerFuncs, h)
			}
		}
	}
	lock.Unlock()
	// Call each handler function
	called := false
	for _, f := range handlerFuncs {
		if caller(f) {
			called = true
		} // else f does not have a valid function signature
	}
	return called
}

// closeHandlersForChannel removes all handlers registered for the given
// channel from both persistent and one-time handler maps.
func closeHandlersForChannel(
	channel string,
	anon *AnonymousChannel,
	handlers map[handlerName]any,
	handlersOnce map[handlerName]any,
) {
	for key := range handlers {
		if key.Channel == channel && key.AnonymousChannel == anon {
			delete(handlers, key)
		}
	}
	for key := range handlersOnce {
		if key.Channel == channel && key.AnonymousChannel == anon {
			delete(handlersOnce, key)
		}
	}
}

// registerClientHandler adds a handler for the given channel and event to the
// appropriate handler map. It acquires the client's handlersMu.
func registerClientHandler(
	c *Client,
	key handlerName,
	handler any,
	once bool,
) {
	if handler == nil {
		c.handlersMu.Lock()
		defer c.handlersMu.Unlock()
		if once {
			delete(c.handlersOnce, key)
		} else {
			delete(c.handlers, key)
		}
	} else {
		chanName := key.Channel
		if key.AnonymousChannel != nil {
			chanName = strconv.Itoa(key.AnonymousChannel.id)
		}
		if err := checkHandler(chanName, key.Event, handler); err != nil {
			panic(err)
		}
		c.handlersMu.Lock()
		defer c.handlersMu.Unlock()
		if once {
			c.handlersOnce[key] = handler
		} else {
			c.handlers[key] = handler
		}
	}
}

// checkHandler ensures that reserved event handlers have the proper function
// signature
func checkHandler(channel, eventName string, handler any) error {
	if handler == nil {
		// No validation needed if handler is nil
		return nil
	}
	// Perform validation for reserved events
	if channel == "" {
		switch eventName {
		case EventOpen:
			fallthrough
		case EventConnect:
			_, ok := handler.(OpenHandler)
			if !ok {
				return fmt.Errorf(
					"handler %q must be func(*Client)", eventName,
				)
			}
			return nil
		case EventError:
			_, ok := handler.(ErrorHandler)
			if !ok {
				return fmt.Errorf(
					"handler %q must be func(*Client, error)", eventName,
				)
			}
			return nil
		case EventMessage:
			_, ok := handler.(MessageHandler)
			if !ok {
				return fmt.Errorf(
					"handler %q must be func(*Client, Message)", eventName,
				)
			}
			return nil
		case EventClose:
			fallthrough
		case EventDisconnect:
			_, ok1 := handler.(CloseHandler)
			_, ok2 := handler.(CloseHandlerOld)
			if !ok1 && !ok2 {
				return fmt.Errorf(
					"handler %q must be func(*Client, StatusCode, string, bool)",
					eventName,
				)
			}
			return nil
		}
	}

	// Perform validation for normal events
	t := reflect.TypeOf(handler)
	if t.Kind() != reflect.Func {
		return errors.New("handler must be a function")
	}

	// Ensure handler has the correct return values
	errOffset := 0
	switch t.NumOut() {
	case 1:
	case 2:
		errOffset = 1
	default:
		return errors.New("handler should return one or two values")
	}
	if !t.Out(errOffset).Implements(errorType) {
		return errors.New(
			"handler's last output type must implement error",
		)
	}

	// Passed validation
	return nil
}
