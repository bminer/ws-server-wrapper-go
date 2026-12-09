package wrapper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

// TestSetMiddlewareOrder verifies that middleware runs in the order given, with
// mw[0] outermost, and receives the channel and event names.
func TestSetMiddlewareOrder(t *testing.T) {
	server := NewServer()
	conn := newMockConn()

	var mu sync.Mutex
	var calls []string
	record := func(s string) {
		mu.Lock()
		calls = append(calls, s)
		mu.Unlock()
	}
	named := func(name string) HandlerMiddleware {
		return func(
			ctx context.Context, channel, eventName string, next NextFunc,
		) (any, error) {
			record(fmt.Sprintf("%s before %s/%s", name, channel, eventName))
			defer record(name + " after")
			return next(ctx)
		}
	}
	// nil middleware is skipped
	server.SetMiddleware(named("a"), nil, named("b"))

	server.Of("io").On("action", func() (string, error) {
		record("handler")
		return "ok", nil
	})

	if err := server.Accept(conn); err != nil {
		t.Fatal(err)
	}

	reqID := 1
	conn.send(Message{
		Channel:   "io",
		RequestID: &reqID,
		Arguments: []json.RawMessage{[]byte(`"action"`)},
	})

	// The response is sent after all middleware returns.
	resp := conn.waitWritten(t, time.Second)
	if resp.ResponseData != "ok" {
		t.Fatalf("expected response data 'ok', got %v", resp.ResponseData)
	}
	mu.Lock()
	defer mu.Unlock()
	exp := []string{
		"a before io/action",
		"b before io/action",
		"handler",
		"b after",
		"a after",
	}
	if !reflect.DeepEqual(exp, calls) {
		t.Fatalf("expected calls %v, got %v", exp, calls)
	}

	conn.Close(StatusNormalClosure, "done")
}

// TestSetMiddlewareCancelsContext verifies that middleware can release a
// derived context as soon as the handler returns, for both requests and
// events that are not requests (the motivation for HandlerMiddleware; see
// issue #14).
func TestSetMiddlewareCancelsContext(t *testing.T) {
	server := NewServer()
	conn := newMockConn()

	released := make(chan context.Context, 2)
	server.SetMiddleware(func(
		ctx context.Context, channel, eventName string, next NextFunc,
	) (any, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Hour)
		defer func() {
			cancel()
			released <- ctx
		}()
		return next(ctx)
	})

	server.On("work", func(ctx context.Context) (string, error) {
		return "done", nil
	})

	if err := server.Accept(conn); err != nil {
		t.Fatal(err)
	}

	// Request
	reqID := 1
	conn.send(Message{
		RequestID: &reqID,
		Arguments: []json.RawMessage{[]byte(`"work"`)},
	})
	conn.waitWritten(t, time.Second)
	// Event (not a request)
	conn.send(Message{
		Arguments: []json.RawMessage{[]byte(`"work"`)},
	})

	for range 2 {
		select {
		case ctx := <-released:
			if !errors.Is(ctx.Err(), context.Canceled) {
				t.Fatalf("expected context.Canceled, got %v", ctx.Err())
			}
		case <-time.After(2 * time.Second):
			t.Fatal("middleware did not return within timeout")
		}
	}

	conn.Close(StatusNormalClosure, "done")
}

// TestSetMiddlewareShortCircuit verifies that middleware can reject a request
// without calling the handler.
func TestSetMiddlewareShortCircuit(t *testing.T) {
	server := NewServer()
	conn := newMockConn()

	called := make(chan string, 2)
	server.SetMiddleware(func(
		ctx context.Context, channel, eventName string, next NextFunc,
	) (any, error) {
		return nil, errors.New("unauthorized")
	}, func(
		ctx context.Context, channel, eventName string, next NextFunc,
	) (any, error) {
		called <- "second middleware"
		return next(ctx)
	})

	server.On("secret", func() (string, error) {
		called <- "handler"
		return "secret", nil
	})

	if err := server.Accept(conn); err != nil {
		t.Fatal(err)
	}

	reqID := 1
	conn.send(Message{
		RequestID: &reqID,
		Arguments: []json.RawMessage{[]byte(`"secret"`)},
	})

	resp := conn.waitWritten(t, time.Second)
	if exp := map[string]any{
		"message": "unauthorized",
	}; !reflect.DeepEqual(exp, resp.ResponseError) {
		t.Fatalf("expected error %v, got %v", exp, resp.ResponseError)
	}
	select {
	case c := <-called:
		t.Fatalf("%s should not have been called", c)
	default:
	}

	conn.Close(StatusNormalClosure, "done")
}

// TestSetMiddlewareNoHandler verifies that middleware is called for events
// with no registered handler: it can handle them itself without calling next,
// and if it calls next, next returns a "no event listener" error.
func TestSetMiddlewareNoHandler(t *testing.T) {
	server := NewServer()
	conn := newMockConn()

	events := make(chan string, 1)
	server.SetMiddleware(func(
		ctx context.Context, channel, eventName string, next NextFunc,
	) (any, error) {
		switch eventName {
		case "ping":
			return "pong", nil // handle the event without calling next
		case "notify":
			events <- eventName
			return nil, nil
		}
		res, err := next(ctx)
		// Respond differently to unknown events on the "io" channel
		var noListener NoEventListenerError
		if errors.As(err, &noListener) && noListener.Channel == "io" {
			return nil, fmt.Errorf("unknown event %s/%s", channel, noListener.Event)
		}
		return res, err
	})

	if err := server.Accept(conn); err != nil {
		t.Fatal(err)
	}

	// Request handled by middleware alone
	reqID := 1
	conn.send(Message{
		RequestID: &reqID,
		Arguments: []json.RawMessage{[]byte(`"ping"`)},
	})
	resp := conn.waitWritten(t, time.Second)
	if resp.ResponseData != "pong" {
		t.Fatalf("expected response data 'pong', got %v", resp.ResponseData)
	}

	// Event (not a request) handled by middleware alone
	conn.send(Message{
		Arguments: []json.RawMessage{[]byte(`"notify"`)},
	})
	select {
	case ev := <-events:
		if ev != "notify" {
			t.Fatalf("expected event 'notify', got %q", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("middleware was not called for event with no handler")
	}

	// Middleware calls next, detects the NoEventListenerError, and responds
	// with its own error
	reqID = 2
	conn.send(Message{
		Channel:   "io",
		RequestID: &reqID,
		Arguments: []json.RawMessage{[]byte(`"unknown"`)},
	})
	resp = conn.waitWritten(t, time.Second)
	if exp := map[string]any{
		"message": "unknown event io/unknown",
	}; !reflect.DeepEqual(exp, resp.ResponseError) {
		t.Fatalf("expected error %v, got %v", exp, resp.ResponseError)
	}

	// Middleware passes the NoEventListenerError through unchanged
	reqID = 3
	conn.send(Message{
		RequestID: &reqID,
		Arguments: []json.RawMessage{[]byte(`"unknown"`)},
	})
	resp = conn.waitWritten(t, time.Second)
	if exp := map[string]any{
		"message": NoEventListenerError{Event: "unknown"}.Error(),
	}; !reflect.DeepEqual(exp, resp.ResponseError) {
		t.Fatalf("expected error %v, got %v", exp, resp.ResponseError)
	}

	conn.Close(StatusNormalClosure, "done")
}

// TestSetMiddlewareArgumentError verifies that next returns an ArgumentError
// when an event's arguments cannot be passed to the handler, so middleware can
// respond differently to invalid arguments.
func TestSetMiddlewareArgumentError(t *testing.T) {
	server := NewServer()
	conn := newMockConn()

	server.SetMiddleware(func(
		ctx context.Context, channel, eventName string, next NextFunc,
	) (any, error) {
		res, err := next(ctx)
		var argErr ArgumentError
		if errors.As(err, &argErr) {
			return nil, fmt.Errorf("bad request (argument %d)", argErr.Index)
		}
		return res, err
	})

	server.On("add", func(a, b int) (int, error) {
		return a + b, nil
	})

	if err := server.Accept(conn); err != nil {
		t.Fatal(err)
	}

	for i, tc := range []struct {
		args []json.RawMessage
		exp  string
	}{
		{[]json.RawMessage{[]byte(`1`)}, "bad request (argument -1)"},
		{[]json.RawMessage{[]byte(`1`), []byte(`"two"`)}, "bad request (argument 1)"},
	} {
		reqID := i + 1
		conn.send(Message{
			RequestID: &reqID,
			Arguments: append([]json.RawMessage{[]byte(`"add"`)}, tc.args...),
		})
		resp := conn.waitWritten(t, time.Second)
		if exp := map[string]any{
			"message": tc.exp,
		}; !reflect.DeepEqual(exp, resp.ResponseError) {
			t.Fatalf("expected error %v, got %v", exp, resp.ResponseError)
		}
	}

	conn.Close(StatusNormalClosure, "done")
}

// TestSetMiddlewareRecoversPanic verifies that middleware runs in the
// handler's goroutine and can therefore recover from a handler panic.
func TestSetMiddlewareRecoversPanic(t *testing.T) {
	server := NewServer()
	conn := newMockConn()

	server.SetMiddleware(func(
		ctx context.Context, channel, eventName string, next NextFunc,
	) (res any, err error) {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("handler panicked: %v", r)
			}
		}()
		return next(ctx)
	})

	server.On("boom", func() (string, error) {
		panic("boom")
	})

	if err := server.Accept(conn); err != nil {
		t.Fatal(err)
	}

	reqID := 1
	conn.send(Message{
		RequestID: &reqID,
		Arguments: []json.RawMessage{[]byte(`"boom"`)},
	})

	resp := conn.waitWritten(t, time.Second)
	if exp := map[string]any{
		"message": "handler panicked: boom",
	}; !reflect.DeepEqual(exp, resp.ResponseError) {
		t.Fatalf("expected error %v, got %v", exp, resp.ResponseError)
	}

	conn.Close(StatusNormalClosure, "done")
}

// TestSetMiddlewareReplaces verifies that SetMiddleware replaces previously
// set middleware and that calling it with no arguments removes all middleware.
func TestSetMiddlewareReplaces(t *testing.T) {
	server := NewServer()
	conn := newMockConn()

	suffix := func(s string) HandlerMiddleware {
		return func(
			ctx context.Context, channel, eventName string, next NextFunc,
		) (any, error) {
			res, err := next(ctx)
			return fmt.Sprint(res, s), err
		}
	}

	server.On("echo", func() (string, error) {
		return "echo", nil
	})

	if err := server.Accept(conn); err != nil {
		t.Fatal(err)
	}

	for i, tc := range []struct {
		mw  []HandlerMiddleware
		exp string
	}{
		{[]HandlerMiddleware{suffix("-a")}, "echo-a"},
		{[]HandlerMiddleware{suffix("-b"), suffix("-c")}, "echo-c-b"},
		{nil, "echo"},
	} {
		server.SetMiddleware(tc.mw...)
		reqID := i + 1
		conn.send(Message{
			RequestID: &reqID,
			Arguments: []json.RawMessage{[]byte(`"echo"`)},
		})
		resp := conn.waitWritten(t, time.Second)
		if resp.ResponseData != tc.exp {
			t.Fatalf("expected response data %q, got %v", tc.exp, resp.ResponseData)
		}
	}

	conn.Close(StatusNormalClosure, "done")
}

// TestSetMiddlewareRemoteCancellation verifies that a cancellation message
// from the remote end still reaches the handler through a context derived by
// middleware.
func TestSetMiddlewareRemoteCancellation(t *testing.T) {
	server := NewServer()
	conn := newMockConn()

	server.SetMiddleware(func(
		ctx context.Context, channel, eventName string, next NextFunc,
	) (any, error) {
		ctx, cancel := context.WithTimeout(ctx, time.Hour)
		defer cancel()
		return next(ctx)
	})

	handlerCause := make(chan error, 1)
	server.On("slow", func(ctx context.Context) (string, error) {
		select {
		case <-ctx.Done():
			handlerCause <- context.Cause(ctx)
			return "", ctx.Err()
		case <-time.After(5 * time.Second):
			return "done", nil
		}
	})

	if err := server.Accept(conn); err != nil {
		t.Fatal(err)
	}

	reqID := 1
	conn.send(Message{
		RequestID: &reqID,
		Arguments: []json.RawMessage{[]byte(`"slow"`)},
	})
	conn.send(Message{
		RequestID:    &reqID,
		CancelReason: "user aborted",
	})

	// Response is sent after the handler returns; the handler sends to
	// handlerCause before returning, so waitWritten guarantees it's ready.
	conn.waitWritten(t, 2*time.Second)
	if got := <-handlerCause; got == nil || got.Error() != "user aborted" {
		t.Fatalf("expected cause 'user aborted', got %v", got)
	}

	conn.Close(StatusNormalClosure, "done")
}

// TestSetMiddlewareAnonymousChannel verifies that an anonymous channel
// returned by a handler is opened when middleware passes the result through.
func TestSetMiddlewareAnonymousChannel(t *testing.T) {
	server := NewServer()
	conn := newMockConn()

	server.SetMiddleware(func(
		ctx context.Context, channel, eventName string, next NextFunc,
	) (any, error) {
		return next(ctx)
	})

	server.On("stream", func(ctx context.Context) (*AnonymousChannel, error) {
		return Channel(ctx), nil
	})

	if err := server.Accept(conn); err != nil {
		t.Fatal(err)
	}

	reqID := 1
	conn.send(Message{
		RequestID: &reqID,
		Arguments: []json.RawMessage{[]byte(`"stream"`)},
	})

	resp := conn.waitWritten(t, time.Second)
	if resp.AnonymousChannel == 0 {
		t.Fatalf("expected anonymous channel creation response, got %+v", resp)
	}

	conn.Close(StatusNormalClosure, "done")
}

// TestSetMiddlewareWithHandlerContext verifies that the deprecated handler
// context function still applies, before any middleware, when both are set.
func TestSetMiddlewareWithHandlerContext(t *testing.T) {
	type ctxKey string

	server := NewServer()
	conn := newMockConn()

	server.SetHandlerContext(func(ctx context.Context, channel, event string) context.Context {
		return context.WithValue(ctx, ctxKey("from"), "handlerCtx")
	})
	server.SetMiddleware(func(
		ctx context.Context, channel, eventName string, next NextFunc,
	) (any, error) {
		v, _ := ctx.Value(ctxKey("from")).(string)
		return next(context.WithValue(ctx, ctxKey("from"), v+"+middleware"))
	})

	server.On("from", func(ctx context.Context) (string, error) {
		v, _ := ctx.Value(ctxKey("from")).(string)
		return v, nil
	})

	if err := server.Accept(conn); err != nil {
		t.Fatal(err)
	}

	reqID := 1
	conn.send(Message{
		RequestID: &reqID,
		Arguments: []json.RawMessage{[]byte(`"from"`)},
	})

	resp := conn.waitWritten(t, time.Second)
	if exp := "handlerCtx+middleware"; resp.ResponseData != exp {
		t.Fatalf("expected response data %q, got %v", exp, resp.ResponseData)
	}

	conn.Close(StatusNormalClosure, "done")
}
