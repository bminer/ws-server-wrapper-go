package wrapper

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"strconv"
)

// weakBool is a boolean value that can be unmarshalled from a JSON boolean
// or integer (where 0 = false and 1 = true). Any other value, including null,
// is an error.
type weakBool bool

func (bit *weakBool) UnmarshalJSON(data []byte) error {
	asString := string(data)
	if asString == "1" || asString == "true" {
		*bit = true
	} else if asString == "0" || asString == "false" {
		*bit = false
	} else {
		// Return a JSON type error so readMessages treats the message as
		// malformed rather than as a connection error
		return &json.UnmarshalTypeError{
			Value: asString,
			Type:  reflect.TypeFor[weakBool](),
		}
	}
	return nil
}

// Message is a ws-wrapper JSON-encoded message.
// See https://github.com/bminer/ws-wrapper/blob/master/README.md#protocol
type Message struct {
	Channel          string            `json:"c,omitempty"`
	AnonymousChannel int               `json:"h,omitempty"`
	Arguments        []json.RawMessage `json:"a,omitempty"` // Arguments[0] is the event name
	RequestID        *int              `json:"i,omitempty"`
	ResponseData     any               `json:"d,omitempty"`
	ResponseError    any               `json:"e,omitempty"`
	ResponseJSError  weakBool          `json:"_,omitempty"`
	CancelReason     any               `json:"x,omitempty"` // Request cancellation signal
	IgnoreIfFalse    *weakBool         `json:"ws-wrapper,omitempty"`
	processed        chan struct{}
}

// EventName returns the name of the event or empty string if the message is
// invalid
func (m Message) EventName() string {
	// Parse first argument
	if len(m.Arguments) < 1 {
		return ""
	}
	var name string
	err := json.Unmarshal(m.Arguments[0], &name)
	if err != nil {
		return ""
	}
	return name
}

// HandlerArguments returns the arguments for the event handler
func (m Message) HandlerArguments() []json.RawMessage {
	if len(m.Arguments) < 2 {
		return nil
	}
	return m.Arguments[1:] // exclude event name
}

// Response returns the response data and error for this message.
func (m Message) Response() (any, error) {
	if m.RequestID == nil {
		return nil, errors.New("message is not a response")
	}
	if m.ResponseError == nil {
		// No error
		return m.ResponseData, nil
	}
	// Handle JavaScript error
	if m.ResponseJSError {
		jsErr, ok := m.ResponseError.(map[string]any)
		if !ok {
			return nil, errors.New(
				"response is a malformed JavaScript error: not an object",
			)
		}
		errMsg, ok := jsErr["message"].(string)
		if !ok {
			return nil, errors.New(
				"response is a malformed JavaScript error: " +
					"message key is not a string",
			)
		}
		return nil, errors.New(errMsg)
	}
	// Handle string error
	errMsg, ok := m.ResponseError.(string)
	if !ok {
		return nil, errors.New("response error is not a string")
	}
	return nil, errors.New(errMsg)
}

// CancelCause returns the cancel/abort reason from this message as an error.
// Works for both inbound request cancellations ({i, x}) and anonymous channel
// aborts ({h, x}). Returns "message is not a cancellation" if CancelReason is
// nil; returns context.Canceled if the reason cannot be parsed.
func (m Message) CancelCause() error {
	if m.CancelReason == nil {
		return errors.New("message is not a cancellation")
	}
	// Handle JavaScript error
	if m.ResponseJSError {
		jsErr, ok := m.CancelReason.(map[string]any)
		if !ok {
			return errors.New(
				"cancel reason is a malformed JavaScript error: not an object",
			)
		}
		errMsg, ok := jsErr["message"].(string)
		if !ok {
			return errors.New(
				"cancel reason is a malformed JavaScript error: " +
					"message key is not a string",
			)
		}
		return errors.New(errMsg)
	}
	// Handle string error
	errMsg, ok := m.CancelReason.(string)
	if !ok {
		return context.Canceled
	}
	return errors.New(errMsg)
}

func (m Message) LogValue() slog.Value {
	if m.IgnoreIfFalse != nil && !*m.IgnoreIfFalse {
		return slog.GroupValue(slog.Bool("ignored", true))
	}

	var attrs []slog.Attr
	eventName := m.EventName()
	const MaxArgLength = 1024
	if eventName != "" {
		if m.AnonymousChannel != 0 {
			attrs = []slog.Attr{
				slog.Int("anonCh", m.AnonymousChannel),
				slog.String("event", eventName),
			}
		} else {
			attrs = []slog.Attr{
				slog.String("ch", m.Channel),
				slog.String("event", eventName),
			}
		}
		for i, arg := range m.HandlerArguments() {
			if len(arg) > MaxArgLength {
				attrs = append(attrs,
					slog.String(
						"args["+strconv.Itoa(i)+"]",
						string(arg[:MaxArgLength-14])+"...(truncated)",
					),
				)
			} else {
				attrs = append(attrs,
					slog.String("args["+strconv.Itoa(i)+"]", string(arg)),
				)
			}
		}
		if m.RequestID != nil {
			attrs = append(attrs, slog.Int("reqID", *m.RequestID))
		}
	} else if m.AnonymousChannel != 0 && m.CancelReason != nil {
		// Anonymous channel abort: {h, x}
		attrs = []slog.Attr{
			slog.Int("anonCh", m.AnonymousChannel),
			slog.Any("cancelReason", m.CancelReason),
			slog.Bool("jsError", bool(m.ResponseJSError)),
		}
	} else if m.RequestID != nil {
		if m.AnonymousChannel != 0 {
			// Anonymous channel creation: {i, h} (channel ID == request ID)
			attrs = []slog.Attr{
				slog.Int("reqID", *m.RequestID),
				slog.Bool("anonChCreated", true),
			}
		} else if m.CancelReason != nil {
			// Request cancellation: {i, x}
			attrs = []slog.Attr{
				slog.Int("reqID", *m.RequestID),
				slog.Any("cancelReason", m.CancelReason),
				slog.Bool("jsError", bool(m.ResponseJSError)),
			}
		} else if m.ResponseError != nil {
			// Response rejection: {i, e}
			attrs = []slog.Attr{
				slog.Int("reqID", *m.RequestID),
				slog.Any("error", m.ResponseError),
				slog.Bool("jsError", bool(m.ResponseJSError)),
			}
		} else {
			// Response resolution: {i, d}
			attrs = []slog.Attr{
				slog.Int("reqID", *m.RequestID),
				slog.Any("data", m.ResponseData),
			}
		}
	} else {
		attrs = []slog.Attr{slog.Bool("invalid", true)}
	}
	return slog.GroupValue(attrs...)
}

// Processed returns a channel that is closed once a [Client] has finished
// processing this inbound message. For an event, this is after its handler
// returns; for a request, after its handler returns and the response is sent.
// To time event handlers, use [Server.SetMiddleware].
//
// Processed returns nil for a Message that was not received by a [Client].
func (m Message) Processed() <-chan struct{} {
	return m.processed
}

// messageResponse is a response to a message
type messageResponse struct {
	Data  any
	Error error
}
