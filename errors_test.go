package wrapper

import (
	"errors"
	"testing"
)

func TestChannelClosedErrorMessage(t *testing.T) {
	if got := (ChannelClosedError{}).Error(); got != "channel is closed" {
		t.Errorf("main channel: expected 'channel is closed', got %q", got)
	}
	if got := (ChannelClosedError{Channel: "room"}).Error(); got != "channel 'room' is closed" {
		t.Errorf("named channel: expected \"channel 'room' is closed\", got %q", got)
	}
}

func TestNoEventListenerErrorMessage(t *testing.T) {
	for _, tc := range []struct {
		err NoEventListenerError
		exp string
	}{
		{NoEventListenerError{Event: "foo"}, "no event listener for 'foo'"},
		{
			NoEventListenerError{Channel: "io", Event: "foo"},
			"no event listener for 'foo' on channel 'io'",
		},
		{
			NoEventListenerError{AnonymousChannel: 3, Event: "foo"},
			"no event listener for 'foo' on anonymous channel 3",
		},
	} {
		if got := tc.err.Error(); got != tc.exp {
			t.Errorf("expected %q, got %q", tc.exp, got)
		}
	}
}

func TestClientErrorUnwrap(t *testing.T) {
	inner := errors.New("boom")
	err := ClientError{error: inner}
	if err.Error() != "boom" {
		t.Errorf("expected 'boom', got %q", err.Error())
	}
	if !errors.Is(err, inner) {
		t.Error("expected ClientError to unwrap to the inner error")
	}
}
