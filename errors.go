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
	return fmt.Sprintf("channel '%s' is closed", e.Channel)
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
			"no event listener for '%s' on anonymous channel %d",
			e.Event, e.AnonymousChannel,
		)
	} else if e.Channel == "" {
		return fmt.Sprintf("no event listener for '%s'", e.Event)
	}
	return fmt.Sprintf(
		"no event listener for '%s' on channel '%s'", e.Event, e.Channel,
	)
}
