package wrapper

import "fmt"

// ClientError is an error associated with a specific client. It is returned
// (joined via [errors.Join]) by [ServerChannel.Emit] when sending to one or
// more clients fails. Use [errors.As] to extract individual ClientError values
// from a joined error.
type ClientError struct {
	Client *Client
	error  error
}

// Error returns the error message as a string.
func (ce ClientError) Error() string {
	return ce.error.Error()
}

// Unwrap returns the underlying error.
func (ce ClientError) Unwrap() error {
	return ce.error
}

// ChannelClosedError indicates the channel has been closed and cannot be used.
type ChannelClosedError struct {
	Channel string
}

// Error returns the error message as a string.
func (e ChannelClosedError) Error() string {
	if e.Channel == "" {
		return "channel is closed"
	}
	return fmt.Sprintf("channel %q is closed", e.Channel)
}

// NoEventListenerError indicates that an event was received for which no event
// handler is registered. When middleware is set, it is returned by the
// [NextFunc] passed to [HandlerMiddleware]; use [errors.As] to detect it, e.g.
// to respond differently to unknown events.
type NoEventListenerError struct {
	Channel          string // channel name; "" for the main channel
	AnonymousChannel int    // anonymous channel ID; 0 if not anonymous
	Event            string // event name
}

// Error returns the error message as a string.
func (e NoEventListenerError) Error() string {
	if e.AnonymousChannel != 0 {
		return fmt.Sprintf(
			"no event listener for %q on anonymous channel %d",
			e.Event, e.AnonymousChannel,
		)
	} else if e.Channel == "" {
		return fmt.Sprintf("no event listener for %q", e.Event)
	}
	return fmt.Sprintf(
		"no event listener for %q on channel %q", e.Event, e.Channel,
	)
}

// ArgumentError indicates that the arguments of a received event could not be
// passed to its handler: either the number of arguments is wrong, or an
// argument could not be decoded from JSON into the handler's parameter type.
// When middleware is set, it is returned by the [NextFunc] passed to
// [HandlerMiddleware]; use [errors.As] to detect it, e.g. to respond to invalid
// arguments differently than to errors returned by the handler.
type ArgumentError struct {
	// Index is the index of the argument that could not be decoded, not
	// counting the event name, or -1 if the number of arguments is wrong.
	Index int
	Err   error // the underlying error, e.g. from [encoding/json.Unmarshal]
}

// Error returns the error message as a string.
func (e ArgumentError) Error() string {
	if e.Index < 0 {
		return e.Err.Error()
	}
	return fmt.Sprintf("argument %d: %v", e.Index, e.Err)
}

// Unwrap returns the underlying error.
func (e ArgumentError) Unwrap() error {
	return e.Err
}
