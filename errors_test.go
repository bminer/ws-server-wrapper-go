package wrapper

import (
	"errors"
	"testing"
)

func TestChannelClosedErrorMessage(t *testing.T) {
	if got := (ChannelClosedError{}).Error(); got != "channel is closed" {
		t.Errorf("main channel: expected 'channel is closed', got %q", got)
	}
	if exp := `channel "room" is closed`; (ChannelClosedError{Channel: "room"}).Error() != exp {
		t.Errorf("named channel: expected %q, got %q", exp, (ChannelClosedError{Channel: "room"}).Error())
	}
}

func TestNoEventListenerErrorMessage(t *testing.T) {
	for _, tc := range []struct {
		err NoEventListenerError
		exp string
	}{
		{NoEventListenerError{Event: "foo"}, `no event listener for "foo"`},
		{
			NoEventListenerError{Channel: "io", Event: "foo"},
			`no event listener for "foo" on channel "io"`,
		},
		{
			NoEventListenerError{AnonymousChannel: 3, Event: "foo"},
			`no event listener for "foo" on anonymous channel 3`,
		},
	} {
		if got := tc.err.Error(); got != tc.exp {
			t.Errorf("expected %q, got %q", tc.exp, got)
		}
	}
}

func TestArgumentError(t *testing.T) {
	countErr := ArgumentError{Index: -1, Err: errors.New("wrong count")}
	if got := countErr.Error(); got != "wrong count" {
		t.Errorf("expected 'wrong count', got %q", got)
	}

	inner := errors.New("bad value")
	err := ArgumentError{Index: 2, Err: inner}
	if got := err.Error(); got != "argument 2: bad value" {
		t.Errorf("expected 'argument 2: bad value', got %q", got)
	}
	if !errors.Is(err, inner) {
		t.Error("expected ArgumentError to unwrap to the inner error")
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
