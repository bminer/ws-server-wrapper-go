package wrapper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"sync"
)

// errRebound is used when Bind replaces an existing connection. It is the
// cancellation cause of the old connection's context and its anonymous
// channels, the error returned by its pending requests, and the reason sent
// when closing the old connection.
var errRebound = errors.New("client bound to new connection")

// errClosed is returned when an operation is attempted on a closed connection.
var errClosed = errors.New("connection closed")

// outboundRequest tracks a pending outbound request, pairing the response
// channel with the context that was passed to Request/sendRequest. The context
// is used to abort the resulting AnonymousChannel if the caller cancels before
// the channel is closed.
type outboundRequest struct {
	respCh chan messageResponse
	ctx    context.Context
}

// Client represents a WebSocket client
type Client struct {
	ClientChannel             // the "main" client channel with no name
	connMu        sync.Mutex  // protects conn
	conn          *connection // current connection; nil if not connected
	handlersMu    sync.Mutex  // protects handlers and handlersOnce
	handlers      map[handlerName]any
	handlersOnce  map[handlerName]any
	dataMu        sync.Mutex
	data          map[string]any
	server        *Server // server associated with the Client
}

// NewClient creates a new Client not associated with any Server. Register
// event handlers on the returned Client, then call Client.Bind to attach a
// WebSocket connection and begin processing messages.
//
// Pass a non-nil conn to bind immediately (useful when no "open" handler is
// needed):
//
//	client := wrapper.NewClient(coder.Wrap(wsConn))
//
// Pass nil when you want to register handlers first — the recommended pattern
// because it ensures no inbound message can arrive before a handler is in
// place:
//
//	client := wrapper.NewClient(nil)
//	client.On("open", func(c *wrapper.Client) { /* ... */ })
//	client.On("news", func(headline string) error { /* ... */ return nil })
//	conn, _ := websocket.Dial(ctx, "ws://example.com/ws", nil)
//	client.Bind(coder.Wrap(conn))
func NewClient(conn Conn) *Client {
	// Create client
	c := &Client{
		// ClientChannel is set below
		// conn is assigned in Bind method
		handlers:     make(map[handlerName]any),
		handlersOnce: make(map[handlerName]any),
		data:         make(map[string]any),
		// server is set only by Server.Accept
	}
	// Set channel reference back to client, so channel methods work properly
	c.ClientChannel.client = c

	// Optionally bind the connection
	if conn != nil {
		c.Bind(conn)
	}
	return c
}

// Bind attaches conn to the Client and starts reading inbound messages. It can
// be called on a freshly created Client to establish the initial connection or
// called again after a disconnect to reconnect; all registered event handlers
// are preserved across calls.
//
// If the Client already has an active connection, it is closed with
// StatusGoingAway before the new connection is attached, and any pending
// outbound requests are cancelled.
//
// Bind(nil) is the same as Close(StatusNormalClosure, "").
//
// Bind fires the "open"/"connect" event handlers synchronously before
// returning. This guarantees that any handlers registered inside the "open"
// callback are registered before any inbound messages are processed.
//
// To implement reconnection, call Bind again inside the "close" handler. Use
// the userClosed parameter to distinguish a user-initiated close from a
// connection drop — only reconnect when userClosed is false:
//
//	client.On("close", func(
//		c *wrapper.Client,
//		status wrapper.StatusCode,
//		reason string,
//		userClosed bool,
//	 ) {
//		if userClosed {
//			return // don't reconnect when the user explicitly closed
//		}
//		conn, err := websocket.Dial(ctx, "ws://example.com/ws", nil)
//		if err == nil {
//			c.Bind(coder.Wrap(conn))
//		}
//	})
func (c *Client) Bind(conn Conn) {
	if conn == nil {
		_ = c.Close(StatusNormalClosure, "")
		return
	}
	newConn := newConnection(c, conn)
	c.connMu.Lock()
	old := c.conn
	// Close the old connection in the same critical section that replaces it.
	// Otherwise, for a moment c.conn would be newConn while old is still open,
	// and:
	//   - closeConn(old) would assume old is still current (it is not closed)
	//     and set c.conn to nil, detaching newConn
	//   - a handler still running on old could pass its context to Emit or
	//     Request and write to newConn, because that context is not cancelled
	//     yet
	if old != nil {
		old.close(errRebound)
	}
	c.conn = newConn
	c.connMu.Unlock()
	if old != nil {
		_ = old.ws.Close(StatusGoingAway, errRebound.Error())
	}

	// Fire "open" handlers synchronously before launching readMessages so that
	// any handlers registered inside the "open" callback are in place before
	// the first inbound message can arrive.
	c.emitOpen()
	if c.server != nil {
		c.server.emitOpen(c)
	}
	go c.readMessages(newConn)
}

// Close closes the active connection, aborts pending requets, and fires the
// "close"/"disconnect" event handlers synchronously before returning. If this
// Client is associated with a Server, Close removes it from the Server's set of
// connected clients.
func (c *Client) Close(status StatusCode, reason string) error {
	return c.close(status, reason, true, false)
}

// close closes the active connection. Internal calls to close the Client should
// use this method only. The public Close method is reserved for user-facing
// code.
func (c *Client) close(
	status StatusCode,
	reason string,
	userClosed bool,
	serverClosing bool,
) error {
	c.connMu.Lock()
	conn := c.conn
	c.connMu.Unlock()
	return c.closeConn(conn, status, reason, userClosed, serverClosing)
}

// closeConn closes conn and fires the "close" event handlers. Nothing is done
// if conn was already closed, which includes being replaced by Bind.
func (c *Client) closeConn(
	conn *connection,
	status StatusCode,
	reason string,
	userClosed bool,
	serverClosing bool,
) error {
	c.connMu.Lock()
	if conn == nil || !conn.close(errClosed) {
		c.connMu.Unlock()
		return nil
	}
	// conn is the Client's connection: Bind closes a connection before
	// replacing it
	c.conn = nil
	c.connMu.Unlock()

	// Note: Server.Close sets userClosed to false
	if !serverClosing && c.server != nil {
		c.server.clientsMu.Lock()
		delete(c.server.clients, c)
		c.server.clientsMu.Unlock()
	}

	// Emit "close" events and close the connection
	c.emitClose(status, reason, userClosed)
	if c.server != nil {
		c.server.emitClose(c, status, reason, userClosed)
	}
	return conn.ws.Close(status, reason)
}

// fail emits err and closes conn, unless conn was already closed or replaced
// by Bind.
func (c *Client) fail(conn *connection, err error) {
	if conn.ctx.Err() != nil {
		return
	}
	c.emitError(err)
	if c.server != nil {
		c.server.emitError(c, err)
	}
	c.closeConn(conn, StatusInternalError, err.Error(), false, false)
}

// Get returns the value stored under key in the client's data map. The data
// map is a simple key-value store for associating arbitrary per-client state
// (e.g. user ID, session token) without needing a separate lookup table.
// Returns nil if the key is not set. See also [Client.Set].
func (c *Client) Get(key string) any {
	c.dataMu.Lock()
	defer c.dataMu.Unlock()
	return c.data[key]
}

// Set stores value under key in the client's per-connection data map. See
// [Client.Get] for details on the data map.
func (c *Client) Set(key string, value any) {
	c.dataMu.Lock()
	defer c.dataMu.Unlock()
	c.data[key] = value
}

// Of returns a named channel scoped to this client. Handlers registered on
// the returned channel only fire for events on that named channel from this
// specific client. See [Server.Of] for the server-wide equivalent.
func (c *Client) Of(name string) *ClientChannel {
	return &ClientChannel{
		name:   name,
		client: c,
	}
}

// sendEvent sends an event on the named channel of the current connection.
func (c *Client) sendEvent(
	ctx context.Context, channel string, arguments ...any,
) error {
	c.connMu.Lock()
	conn := c.conn
	c.connMu.Unlock()
	if conn == nil {
		return errClosed
	}
	return conn.sendEvent(ctx, channel, 0, arguments...)
}

// sendRequest sends a request on the named channel of the current connection
// and returns the response.
func (c *Client) sendRequest(
	ctx context.Context, channel string, arguments ...any,
) (any, error) {
	c.connMu.Lock()
	conn := c.conn
	c.connMu.Unlock()
	if conn == nil {
		return nil, errClosed
	}
	return conn.sendRequest(ctx, channel, 0, arguments...)
}

// readMessages reads messages from conn and handles them until conn is closed.
func (c *Client) readMessages(conn *connection) {
	for {
		var msg Message
		err := conn.ws.ReadMessage(conn.ctx, &msg)
		if conn.ctx.Err() != nil {
			// Connection was closed or replaced by Bind; exit silently
			return
		} else if isDecodeError(err) {
			// Silently ignore malformed (e.g. non-JSON) messages, like the
			// ws-wrapper JavaScript library does
			continue
		} else if err != nil {
			c.fail(conn, fmt.Errorf("read message: %w", err))
			return
		}

		// Emit only valid messages
		msg.processed = make(chan struct{})
		c.emitMessage(msg)

		if msg.IgnoreIfFalse != nil && !*msg.IgnoreIfFalse {
			close(msg.processed)
			continue // ignore message
		}
		// "message" handlers, or Bind on another goroutine, may have closed or
		// replaced conn since it was read; its requests and channels are gone
		if conn.ctx.Err() != nil {
			close(msg.processed)
			return
		}

		// Note: handleMessage will close `msg.processed`
		err = c.handleMessage(conn, msg)
		if err != nil {
			c.fail(conn, fmt.Errorf("handle message: %w", err))
			return
		}
	}
}

// isDecodeError reports whether err, returned by Conn.ReadMessage, is a JSON
// decoding error. Such an error means the message was malformed, but the
// connection is still usable.
func isDecodeError(err error) bool {
	var syntaxErr *json.SyntaxError
	var typeErr *json.UnmarshalTypeError
	return errors.As(err, &syntaxErr) || errors.As(err, &typeErr)
}

// emitOpen fires the "open" and "connect" event handlers registered on the
// Client itself.
func (c *Client) emitOpen() bool {
	return emitReserved(
		func(f any) bool {
			if f, ok := f.(OpenHandler); ok {
				f(c)
				return true
			}
			return false
		},
		&c.handlersMu, c.handlers, c.handlersOnce,
		"open", "connect",
	)
}

// emitError calls the "error" event handler on the main channel
func (c *Client) emitError(err error) bool {
	return emitReserved(
		func(f any) bool {
			if f, ok := f.(ErrorHandler); ok {
				f(c, err)
				return true
			}
			return false
		},
		&c.handlersMu, c.handlers, c.handlersOnce,
		"error",
	)
}

// emitMessage calls the "message" event handler on the main channel
func (c *Client) emitMessage(msg Message) bool {
	return emitReserved(
		func(f any) bool {
			if f, ok := f.(MessageHandler); ok {
				f(c, msg)
				return true
			}
			return false
		},
		&c.handlersMu, c.handlers, c.handlersOnce,
		"message",
	)
}

// emitClose calls the "close" and "disconnect" event handlers on the main
// channel
func (c *Client) emitClose(s StatusCode, reason string, userClosed bool) bool {
	return emitReserved(
		func(f any) bool {
			switch f := f.(type) {
			case CloseHandler:
				f(c, s, reason, userClosed)
				return true
			case CloseHandlerOld:
				f(c, s, reason)
				return true
			}
			return false
		},
		&c.handlersMu, c.handlers, c.handlersOnce,
		"close", "disconnect",
	)
}

// handleMessage processes a message received on conn. Returns an error if there
// was an error sending the response to the client.
func (c *Client) handleMessage(conn *connection, msg Message) error {
	// Get message event name if any
	eventName := msg.EventName()
	if eventName != "" {
		return c.handleEvent(conn, msg, eventName)
	}
	// defer close(msg.processed) cannot go to the top of this function because
	// handleEvent creates a goroutine that is responsible for closing
	// msg.processed.
	defer close(msg.processed)

	// Inbound anonymous channel abort: {h, x} (no RequestID needed)
	if msg.AnonymousChannel != 0 && msg.CancelReason != nil {
		if ch := conn.anonChan(msg.AnonymousChannel); ch != nil {
			ch.closeWithCause(msg.CancelCause())
		}
		return nil
	}

	// Try processing response to prior request
	if msg.RequestID == nil {
		return nil // ignore message with no request ID
	}

	// Anonymous channel creation response: {i, h} (no Arguments; CancelReason
	// was handled above so it is nil here)
	if msg.AnonymousChannel != 0 {
		conn.mu.Lock()
		req, ok := conn.outbound[*msg.RequestID]
		var anon *AnonymousChannel
		if ok {
			chanID := *msg.RequestID
			anon = newAnonymousChannel(conn, req.ctx, chanID, c)
			anon.ready = true // requestor receives a ready channel
			delete(conn.outbound, *msg.RequestID)
			conn.anonChans[chanID] = anon
		}
		conn.mu.Unlock()
		if !ok {
			return nil // ignore message with invalid request ID
		}
		req.respCh <- messageResponse{anon, nil}
		close(req.respCh)
		return nil
	}

	// Handle request cancellation message (ws-wrapper v4)
	if msg.CancelReason != nil {
		if cancel, ok := conn.takeInbound(*msg.RequestID); ok {
			cancel(msg.CancelCause())
		}
		return nil
	}

	// Get outbound request handler
	req, ok := conn.takeRequest(*msg.RequestID)
	if !ok {
		return nil // ignore message with invalid request ID
	}

	// Process response
	res, err := msg.Response()
	req.respCh <- messageResponse{res, err}
	close(req.respCh)

	return nil
}

// handleEvent handles an inbound event or request received on conn on any
// channel.
func (c *Client) handleEvent(
	conn *connection, msg Message, eventName string,
) error {
	// Reserved events on the main channel are emitted locally and must never be
	// received from the remote end; otherwise, the lookup below would find (and
	// consume Once) reserved event handlers.
	if msg.Channel == "" && msg.AnonymousChannel == 0 &&
		IsReservedEvent(eventName) {
		defer close(msg.processed)
		if msg.RequestID != nil {
			return conn.sendReject(msg.RequestID, fmt.Errorf(
				"cannot receive reserved event %q on main channel", eventName,
			))
		}
		return nil
	}

	// For anonymous channels, verify the channel exists; send abort if not.
	var anon *AnonymousChannel
	if anonID := msg.AnonymousChannel; anonID != 0 {
		anon = conn.anonChan(anonID)
		if anon == nil {
			defer close(msg.processed)
			err := fmt.Errorf("anonymous channel %d not found", anonID)
			_ = conn.sendAnonCancel(conn.ctx, anonID, err)
			if msg.RequestID != nil {
				return conn.sendReject(msg.RequestID, err)
			}
			return nil
		}
	}

	// Look up handler (client-specific first). Anonymous channel handlers are
	// keyed by the channel itself, and the Channel field is empty.
	handlerID := handlerName{
		Channel:          msg.Channel,
		AnonymousChannel: anon,
		Event:            eventName,
	}
	c.handlersMu.Lock()
	handler, ok := c.handlersOnce[handlerID]
	if ok {
		delete(c.handlersOnce, handlerID)
	} else {
		handler = c.handlers[handlerID]
	}
	c.handlersMu.Unlock()

	// Get handlerCtxFunc and middleware and try to use server handlers for
	// regular channels.
	var handlerCtxFunc HandlerContextFunc
	var middleware HandlerMiddleware
	if c.server != nil {
		c.server.handlersMu.Lock()
		handlerCtxFunc = c.server.handlerCtxFunc
		middleware = c.server.middleware
		if anon == nil && handler == nil {
			handler, ok = c.server.handlersOnce[handlerID]
			if ok {
				delete(c.server.handlersOnce, handlerID)
			} else {
				handler = c.server.handlers[handlerID]
			}
		}
		c.server.handlersMu.Unlock()
	}

	// Handle missing handler. If there is middleware, it is still called and
	// next returns errNoHandler, so middleware can handle the event itself.
	var errNoHandler error
	if handler == nil {
		errNoHandler = NoEventListenerError{
			Channel:          msg.Channel,
			AnonymousChannel: msg.AnonymousChannel,
			Event:            eventName,
		}
		if middleware == nil {
			defer close(msg.processed)
			if msg.RequestID != nil {
				return conn.sendReject(msg.RequestID, errNoHandler)
			}
			return nil
		}
	}

	// Wrap context for handler execution
	handlerChanName := msg.Channel
	if anon != nil {
		handlerChanName = strconv.Itoa(anon.id)
	}
	handlerCtx := conn.ctx
	if handlerCtxFunc != nil {
		handlerCtx = handlerCtxFunc(handlerCtx, handlerChanName, eventName)
	}
	// For inbound requests, create a request-specific cancellable context and
	// inject the anonymous channel factory, so handlers can call Channel(ctx).
	var cancel context.CancelCauseFunc
	var anonChan *AnonymousChannel
	if msg.RequestID != nil {
		handlerCtx, cancel = context.WithCancelCause(handlerCtx)
		conn.addInbound(*msg.RequestID, cancel)

		handlerCtx = context.WithValue(
			handlerCtx, anonChannelKey{}, func() *AnonymousChannel {
				if anonChan == nil {
					// Inbound anonymous channels are not tied to a request
					// context, so pass context.Background() as reqCtx.
					anonChan = newAnonymousChannel(
						conn, context.Background(), *msg.RequestID, c,
					)
				}
				return anonChan
			},
		)
	}

	// Launch event handler in its own goroutine
	go func() {
		defer close(msg.processed)
		var (
			result any
			err    error
		)
		if middleware != nil {
			result, err = middleware(
				handlerCtx,
				handlerChanName,
				eventName,
				func(handlerCtx context.Context) (any, error) {
					if handler == nil {
						return nil, errNoHandler
					}
					return callHandler(
						handlerCtx, handler, msg.HandlerArguments(),
					)
				},
			)
		} else {
			result, err = callHandler(
				handlerCtx, handler, msg.HandlerArguments(),
			)
		}
		// We are done running the handler, so cancel the handler context
		if cancel != nil {
			cancel(context.Canceled)
		}

		// Silently ignore the response if it's not a request
		if msg.RequestID == nil {
			// Clean up the anonymous channel if one was created
			if anonChan != nil {
				anonChan.closeWithCause(context.Canceled)
			}
			return
		}

		// Clean up inbound cancellation
		conn.takeInbound(*msg.RequestID)

		// Handle request response: check the handler error first, then decide
		// whether the handler returned the factory anonymous channel.
		// Pointer identity is used intentionally: the handler must return the
		// exact *AnonymousChannel obtained from Channel(ctx) — not a copy or a
		// different channel with the same ID.
		var sendErr error
		if err != nil {
			// Clean up the anonymous channel if one was created
			if anonChan != nil {
				anonChan.closeWithCause(context.Canceled)
			}
			// Send error response
			sendErr = conn.sendReject(msg.RequestID, err)
		} else if anonChan != nil && result == anonChan {
			// Handler returned the anonymous channel; register and notify
			if conn.addAnon(anonChan) {
				anonChan.mu.Lock()
				sendErr = conn.sendResolveAnon(msg.RequestID)
				anonChan.ready = sendErr == nil
				anonChan.mu.Unlock()
			} else {
				anonChan.closeWithCause(context.Canceled)
			}
		} else {
			// Clean up the anonymous channel if one was created
			if anonChan != nil {
				anonChan.closeWithCause(context.Canceled)
			}
			// Send data response
			sendErr = conn.sendResolve(msg.RequestID, result)
		}
		if sendErr != nil {
			c.fail(conn, fmt.Errorf("responding to request: %w", sendErr))
		}
	}()
	return nil
}
