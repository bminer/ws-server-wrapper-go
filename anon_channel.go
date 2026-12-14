package wrapper

import (
	"context"
	"errors"
	"strconv"
	"sync"
)

// errNotReady is returned by Emit and Request when called before the anonymous
// channel has been returned by the handler.
var errNotReady = errors.New("anonymous channel not yet ready")

// AnonymousChannel is a request-scoped channel created when a handler returns
// *AnonymousChannel in response to a request. It allows streaming or
// multi-message patterns over a single WebSocket connection.
//
// Emit and Request are only available once the channel has been delivered to
// the requestor (i.e. after the handler returns it). Before that point, both
// methods return errNotReady. On and Once may be called freely at any time,
// including inside the handler before the channel is returned.
type AnonymousChannel struct {
	id        int
	conn      *connection // the connection the channel belongs to
	mu        sync.Mutex  // protects client and ready
	client    *Client     // nil once the channel is closed
	ready     bool        // set once the creation response sent to the requestor
	ctx       context.Context
	ctxCancel context.CancelCauseFunc
}

// newAnonymousChannel creates an AnonymousChannel with the given ID on conn, a
// connection of client c. The channel's context is derived from the
// connection's, so it is cancelled when the connection is closed.
func newAnonymousChannel(
	conn *connection,
	reqCtx context.Context,
	id int,
	c *Client,
) *AnonymousChannel {
	ctx, ctxCancel := context.WithCancelCause(conn.ctx)
	anon := &AnonymousChannel{
		id:     id,
		conn:   conn,
		client: c,
		ctx:    ctx,
	}
	// When the caller's request context is cancelled, abort the anonymous
	// channel.
	stopReqCtxWatch := context.AfterFunc(reqCtx, func() {
		_ = anon.Abort(context.Cause(reqCtx))
	})
	anon.ctxCancel = func(cause error) {
		stopReqCtxWatch()
		ctxCancel(cause)
	}
	return anon
}

// On adds an event handler for the specified event on this anonymous channel.
// See ClientChannel.On for handler signature details.
func (ch *AnonymousChannel) On(eventName string, handler any) *AnonymousChannel {
	// ch.mu is held while registering, so closeWithCause cannot remove the
	// channel's handlers before this one is in place
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.client != nil {
		key := handlerName{AnonymousChannel: ch, Event: eventName}
		registerClientHandler(ch.client, key, handler, false)
	}
	return ch
}

// Once adds a one-time event handler for the specified event on this anonymous
// channel. See ClientChannel.On for handler signature details.
func (ch *AnonymousChannel) Once(eventName string, handler any) *AnonymousChannel {
	// ch.mu is held while registering; see On
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.client != nil {
		key := handlerName{AnonymousChannel: ch, Event: eventName}
		registerClientHandler(ch.client, key, handler, true)
	}
	return ch
}

// Emit sends an event on this anonymous channel. The passed context can be used
// to cancel writing the message to the client. The first argument must be
// the event name string. Returns an error if the channel is not yet ready,
// is closed, or if the message could not be sent.
func (ch *AnonymousChannel) Emit(ctx context.Context, arguments ...any) error {
	ch.mu.Lock()
	ready := ch.ready
	c := ch.client
	ch.mu.Unlock()
	if !ready {
		return errNotReady
	}
	if c == nil {
		return ChannelClosedError{Channel: strconv.Itoa(ch.id)}
	}
	_, err := checkEventName(arguments)
	if err != nil {
		return err
	}
	return ch.conn.sendEvent(ctx, "", ch.id, arguments...)
}

// Request sends a request on this anonymous channel and returns the response.
// The passed context can be used to cancel the request. The first argument must
// be the event name string. Returns an error if the channel is not yet ready
// or is closed.
func (ch *AnonymousChannel) Request(
	ctx context.Context, arguments ...any,
) (any, error) {
	ch.mu.Lock()
	ready := ch.ready
	c := ch.client
	ch.mu.Unlock()
	if !ready {
		return nil, errNotReady
	}
	if c == nil {
		return nil, ChannelClosedError{Channel: strconv.Itoa(ch.id)}
	}
	_, err := checkEventName(arguments)
	if err != nil {
		return nil, err
	}
	return ch.conn.sendRequest(ctx, "", ch.id, arguments...)
}

// Close removes all event handlers for this anonymous channel and cancels its
// context. It does NOT send an abort message to the remote end; use Abort for
// that. Close is idempotent and safe to call multiple times.
func (ch *AnonymousChannel) Close() error {
	ch.closeWithCause(context.Canceled)
	return nil
}

// closeWithCause closes the anonymous channel with a specific cause. This is
// used internally when the connection closes or when an abort is received from
// the remote end; it does not send an abort message.
func (ch *AnonymousChannel) closeWithCause(cause error) {
	ch.mu.Lock()
	c := ch.client
	if c == nil {
		ch.mu.Unlock()
		return // already closed
	}
	ch.client = nil
	ch.mu.Unlock()

	c.handlersMu.Lock()
	closeHandlersForChannel("", ch, c.handlers, c.handlersOnce)
	c.handlersMu.Unlock()
	ch.conn.mu.Lock()
	delete(ch.conn.anonChans, ch.id)
	ch.conn.mu.Unlock()
	ch.ctxCancel(cause)
}

// Abort sends an abort message to the remote end with the provided reason and
// closes this anonymous channel. If err is nil, it defaults to
// context.Canceled.
func (ch *AnonymousChannel) Abort(err error) error {
	if err == nil {
		err = context.Canceled
	}
	ch.mu.Lock()
	c := ch.client
	ch.mu.Unlock()
	if c == nil {
		return nil // already closed
	}
	defer ch.closeWithCause(err)
	return ch.conn.sendAnonCancel(ch.ctx, ch.id, err)
}

// Context returns a context that is cancelled when this anonymous channel is
// closed or aborted. The cancellation cause reflects the abort reason when the
// remote end sends an abort message.
func (ch *AnonymousChannel) Context() context.Context {
	return ch.ctx
}
