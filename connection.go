package wrapper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
)

// connection is the state of one Conn bound to a Client. Request and anonymous
// channel IDs are scoped to a connection, so each connection keeps its own
// pending requests and anonymous channels. Bind replaces a Client's connection
// with a new one and closes the old one; work started on a connection keeps
// using its *connection and never sees the next one.
type connection struct {
	ws     Conn
	ctx    context.Context // cancelled when the connection is closed
	cancel context.CancelCauseFunc

	mu        sync.Mutex // protects the fields below
	closed    bool
	requestID int                       // last outbound request ID
	outbound  map[int]outboundRequest   // pending outbound requests
	inbound   map[int]func(error)       // cancel funcs for inbound requests
	anonChans map[int]*AnonymousChannel // open anonymous channels
}

// newConnection creates the connection state for ws bound to c.
func newConnection(c *Client, ws Conn) *connection {
	ctx, cancel := context.WithCancelCause(context.Background())
	return &connection{
		ws:        ws,
		ctx:       context.WithValue(ctx, clientKey{}, c),
		cancel:    cancel,
		outbound:  make(map[int]outboundRequest),
		inbound:   make(map[int]func(error)),
		anonChans: make(map[int]*AnonymousChannel),
	}
}

// close marks the connection closed and cancels its context with cause, which
// also cancels the contexts of its inbound requests. Pending outbound requests
// fail with cause, and anonymous channels are closed with cause. close does not
// close the underlying Conn. It returns false if the connection was already
// closed.
func (conn *connection) close(cause error) bool {
	conn.mu.Lock()
	if conn.closed {
		conn.mu.Unlock()
		return false
	}
	conn.closed = true
	conn.cancel(cause)
	outbound, anonChans := conn.outbound, conn.anonChans
	conn.outbound, conn.inbound, conn.anonChans = nil, nil, nil
	conn.mu.Unlock()

	for _, req := range outbound {
		req.respCh <- messageResponse{nil, cause}
		close(req.respCh)
	}
	for _, ch := range anonChans {
		ch.closeWithCause(cause)
	}
	return true
}

// addRequest registers a pending outbound request and returns its ID. It
// returns false if the connection is closed.
func (conn *connection) addRequest(req outboundRequest) (int, bool) {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	if conn.closed {
		return 0, false
	}
	conn.requestID++
	conn.outbound[conn.requestID] = req
	return conn.requestID, true
}

// takeRequest removes and returns the pending outbound request with ID id.
func (conn *connection) takeRequest(id int) (outboundRequest, bool) {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	req, ok := conn.outbound[id]
	delete(conn.outbound, id)
	return req, ok
}

// addInbound registers the cancel func of an inbound request. Nothing is
// registered if the connection is closed; the request's context was derived
// from the connection's, so it is already cancelled.
func (conn *connection) addInbound(id int, cancel func(error)) {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	if !conn.closed {
		conn.inbound[id] = cancel
	}
}

// takeInbound removes and returns the cancel func of an inbound request.
func (conn *connection) takeInbound(id int) (func(error), bool) {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	cancel, ok := conn.inbound[id]
	delete(conn.inbound, id)
	return cancel, ok
}

// addAnon registers an open anonymous channel. It returns false if the
// connection is closed.
func (conn *connection) addAnon(ch *AnonymousChannel) bool {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	if conn.closed {
		return false
	}
	conn.anonChans[ch.id] = ch
	return true
}

// anonChan returns the open anonymous channel with ID id, or nil.
func (conn *connection) anonChan(id int) *AnonymousChannel {
	conn.mu.Lock()
	defer conn.mu.Unlock()
	return conn.anonChans[id]
}

// write writes msg to the connection. Nothing is written if ctx is done: some
// Conn implementations close the connection when writing with a cancelled
// context, and Bind cancels the contexts of handlers that are still running on
// the previous connection.
func (conn *connection) write(ctx context.Context, msg *Message) error {
	if err := context.Cause(ctx); err != nil {
		return err
	}
	return conn.ws.WriteMessage(ctx, msg)
}

// sendReject sends a reject / error response to an inbound request.
func (conn *connection) sendReject(requestID *int, err error) error {
	return conn.write(conn.ctx, &Message{
		RequestID: requestID,
		// Write as JS error
		ResponseJSError: true,
		ResponseError: map[string]any{
			"message": err.Error(),
		},
	})
}

// sendResolve sends a resolve / data response to an inbound request.
func (conn *connection) sendResolve(requestID *int, data any) error {
	return conn.write(conn.ctx, &Message{
		RequestID:    requestID,
		ResponseData: data,
	})
}

// sendResolveAnon sends an anonymous channel creation response {i, h:1} to an
// inbound request. The channel ID is inferred from i on the remote end.
func (conn *connection) sendResolveAnon(requestID *int) error {
	return conn.write(conn.ctx, &Message{
		RequestID:        requestID,
		AnonymousChannel: 1, // send truthy value
	})
}

// sendCancel removes a pending outbound request and sends a cancellation
// signal for it, unless it already completed.
func (conn *connection) sendCancel(requestID int, reason error) error {
	if reason == nil {
		reason = errors.New("Request aborted")
	}
	if _, ok := conn.takeRequest(requestID); !ok {
		return nil // request complete or connection closed
	}
	return conn.write(conn.ctx, &Message{
		RequestID: &requestID,
		// Write as JS error
		ResponseJSError: true,
		CancelReason: map[string]any{
			"message": reason.Error(),
		},
	})
}

// sendAnonCancel sends an anonymous channel abort message.
func (conn *connection) sendAnonCancel(
	ctx context.Context, chanID int, reason error,
) error {
	return conn.write(ctx, &Message{
		AnonymousChannel: chanID,
		// Write as JS error
		ResponseJSError: true,
		CancelReason: map[string]any{
			"message": reason.Error(),
		},
	})
}

// sendEvent sends an event on the named channel, or on the anonymous channel
// with ID anonID if it is not zero.
func (conn *connection) sendEvent(
	ctx context.Context,
	channel string,
	anonID int,
	arguments ...any,
) error {
	msg, err := newEvent(channel, anonID, arguments)
	if err != nil {
		return err
	}
	return conn.write(ctx, msg)
}

// sendRequest sends a request on the named channel, or on the anonymous
// channel with ID anonID if it is not zero, and returns the response.
func (conn *connection) sendRequest(
	ctx context.Context,
	channel string,
	anonID int,
	arguments ...any,
) (any, error) {
	// Register the request before encoding its arguments, so nothing is encoded
	// if the connection is closed
	respCh := make(chan messageResponse, 1)
	requestID, ok := conn.addRequest(outboundRequest{respCh: respCh, ctx: ctx})
	if !ok {
		return nil, errClosed
	}
	msg, err := newEvent(channel, anonID, arguments)
	if err == nil {
		msg.RequestID = &requestID
		err = conn.write(ctx, msg)
		if err != nil {
			err = fmt.Errorf("sending request: %w", err)
		}
	}
	if err != nil {
		// request send failed; stop waiting for response
		conn.takeRequest(requestID)
		return nil, err
	}

	// Wait for response. If the connection is closed, close sends its cause on
	// respCh.
	select {
	case resp := <-respCh:
		return resp.Data, resp.Error
	case <-ctx.Done():
		cancelCause := context.Cause(ctx)
		_ = conn.sendCancel(requestID, cancelCause)
		return nil, fmt.Errorf("awaiting response: %w", cancelCause)
	}
}

// newEvent encodes arguments as JSON and returns an event message for the named
// channel, or for the anonymous channel with ID anonID if it is not zero.
func newEvent(channel string, anonID int, arguments []any) (*Message, error) {
	jsonArgs := make([]json.RawMessage, len(arguments))
	for i, arg := range arguments {
		buf, err := json.Marshal(arg)
		if err != nil {
			return nil, err
		}
		jsonArgs[i] = buf
	}
	msg := &Message{Arguments: jsonArgs}
	if anonID != 0 {
		msg.AnonymousChannel = anonID
	} else {
		msg.Channel = channel
	}
	return msg, nil
}
