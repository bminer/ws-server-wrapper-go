# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to
[Semantic Versioning](https://semver.org/spec/v2.0.0.html).

Current ws-wrapper compatibility: **v4.3**.

## [Unreleased]

### Added

- `Server.SetMiddleware` and the `HandlerMiddleware` type for wrapping every
  event handler call. Middleware runs in the handler's goroutine, so it can
  release resources when the handler returns, recover from panics, or inspect
  and replace the handler's result. Middleware is also called for events with no
  registered handler, so it can handle them itself.
- `NoEventListenerError`, returned when an event has no registered handler.
  Middleware can detect it with `errors.As` to respond differently to unknown
  events.
- `ArgumentError`, returned when a received event has the wrong number of
  arguments or an argument cannot be decoded into the handler's parameter type.
  Its message includes the index of the invalid argument (e.g.
  `argument 0: json: cannot unmarshal ...`) or the expected and actual argument
  counts.

### Changed

- Error messages now quote names with double quotes instead of single quotes,
  e.g. `no event listener for "foo"` instead of `no event listener for 'foo'`.
- Malformed messages (e.g. non-JSON data) are now silently ignored, like the
  ws-wrapper JavaScript library does. Previously, they closed the connection
  with `StatusInternalError`. `Conn.ReadMessage` implementations should return
  JSON decoding errors (e.g. `*json.SyntaxError`) for such messages.

### Deprecated

- `Server.SetHandlerContext` and `HandlerContextFunc` are deprecated in favor of
  `Server.SetMiddleware`. A `HandlerContextFunc` cannot release resources when
  the handler returns, so contexts created with `context.WithTimeout` or
  `context.WithCancel` leak until they expire or the connection closes. This
  reverses the reasoning behind the 1.4.0 change that removed its `CancelFunc`
  return value.

### Fixed

- Reserved events (e.g. `close`) received on the main channel are now rejected.
  Previously, the remote end could send them as ordinary events, consuming
  reserved event handlers registered with `Once` so they never fired.
- The adapter modules now require `ws-server-wrapper-go` v1.7.0 instead of the
  nonexistent v0.0.0, so `go get` works for an adapter even when the main module
  has not been added first.
- Work from a previous connection could affect the connection attached by
  `Client.Bind`. A request still being handled could send its response on the
  new connection or close it (also through `Emit` or `Request` called with the
  request's context), and a message read just before `Bind` could cancel
  requests, close anonymous channels, or reach handlers on the new connection.
  Requests, responses, and anonymous channels now stay with the connection they
  belong to, and `Emit` and `Request` send nothing if their context is already
  done.
- A request whose arguments could not be encoded as JSON was left pending until
  the connection closed.
- A connection accepted while `Server.Close` was running could be left open.
- `Client.Bind(nil)` panicked. It now closes the Client like
  `Close(StatusNormalClosure, "")`.
- The `ClientChannel.On` documentation now describes how arguments are decoded
  from JSON; added documentation for `"open"`/`"connect"` events.

## [1.7.0] - 2026-05-06

### Added

- `AnonymousChannel` type: a request handler can now return an
  `*AnonymousChannel` to open a bidirectional, request-scoped sub-channel over
  the same WebSocket connection.
- `Channel(ctx)` helper to obtain the `*AnonymousChannel` for the current
  request handler context, creating it lazily on first call.
- Example demonstrating anonymous channel usage.

### Changed

- `ClientKey` context key has been removed. `ClientFromContext` still works as
  before; code that referenced `wrapper.ClientKey` directly should be updated to
  use `ClientFromContext` instead.
- `Message` gained an `AnonymousChannel` field (`"h"` JSON key) for the
  anonymous channel protocol.
- `Message.CancelCause` no longer requires a non-nil `RequestID`; it now also
  handles anonymous channel abort messages (`{h, x}`).
- `Message.LogValue` updated to log anonymous-channel-specific fields (`anonCh`,
  `anonChCreated`) for the new message types.

## [1.6.0] - 2026-04-23

### Added

- `NewClient` and `Client.Bind` for standalone client mode: create a `Client`
  independent of any `Server`, register handlers before connecting, and call
  `Bind` to attach a connection. `Bind` can be called again after a disconnect
  to reconnect while preserving all registered handlers.
- `Channel.Close` method to close a named channel (closes #7).
- `"close"`/`"disconnect"` handlers may now receive an additional `bool`
  parameter indicating whether the close was user-initiated, enabling
  reconnection logic for standalone clients.
- When a request's `context.Context` is cancelled, a cancellation message is now
  sent to the remote peer (closes #9).

### Changed

- Request tracking (request ID, mutex, response channels) moved from `Server` to
  `Client`, eliminating cross-client lock contention.

### Fixed

- `connReqMu` now correctly protects `conn` and `ctx` (was incorrectly using
  `dataMu`).
- The `"open"`/`"connect"` event now fires synchronously inside `Bind` before
  the goroutine starts to read inbound messages, ensuring event handlers added
  in `"open"` do not miss any messages.

## [1.5.0] - 2026-04-22

### Added

- `gorilla/websocket` adapter module.

### Changed

- Refactored module dependencies so the primary `ws-server-wrapper-go` module
  has no adapter-module dependencies.

## [1.4.0] - 2026-04-01

### Added

- Support for remote cancellation signals (ws-wrapper v4 support).
- Substantial test coverage.

### Changed

- [ws-wrapper](https://github.com/bminer/ws-wrapper) **v4.1** is supported.
- Request rejections are encoded as JavaScript errors for ws-wrapper v4
  compatibility.
- `HandlerContextFunc` now returns `Context` only.

### Fixed

- A rare race condition while client connections read messages.
- `Message.ResponseJSError` JSON parsing.

## [1.3.0] - 2025-10-02

### Changed

- Deferred JSON decoding of message arguments until handler invocation
  (`[]json.RawMessage`) so values can decode directly into event-handler
  parameter types (instead of first decoding object values as `map[string]any`).
- Updated dependencies.

### Fixed

- A bug in `ClientError.Error()`.

## [1.2.0] - 2025-05-02

### Added

- `Message.Processed`, a Go channel closed after a message is processed (useful
  for timing/synchronizing handler execution).

### Changed

- Improved event handler invocation behavior: nil interface-typed arguments are
  accepted when appropriate, and pointer-typed parameters are decoded correctly.

### Fixed

- Cleaned up request-response channels when sending a request fails.

## [1.1.0] - 2025-03-25

### Added

- `ClientFromContext` helper to return `*Client` from event-handler contexts.

### Changed

- `Accept` now closes client connections if the server has already been closed.

## [1.0.0] - 2025-03-25

### Added

- First stable release.
- Accept inbound WebSocket connections from any Go WebSocket library.
- Named channels per ws-wrapper specification.
- Client/server event handlers, including one-time handlers.
- Client request support and server broadcast support.
- Per-client thread-safe in-memory key/value storage.
- Reflection-based handler invocation with `context.Context` support and
  argument type conversions.
- `coder/websocket` adapter module.
- Example echo app.

[unreleased]:
  https://github.com/bminer/ws-server-wrapper-go/compare/v1.7.0...HEAD
[1.7.0]: https://github.com/bminer/ws-server-wrapper-go/compare/v1.6.0...v1.7.0
[1.6.0]: https://github.com/bminer/ws-server-wrapper-go/compare/v1.5.0...v1.6.0
[1.5.0]: https://github.com/bminer/ws-server-wrapper-go/compare/v1.4.0...v1.5.0
[1.4.0]: https://github.com/bminer/ws-server-wrapper-go/compare/v1.3.0...v1.4.0
[1.3.0]: https://github.com/bminer/ws-server-wrapper-go/compare/v1.2.0...v1.3.0
[1.2.0]: https://github.com/bminer/ws-server-wrapper-go/compare/v1.1.0...v1.2.0
[1.1.0]: https://github.com/bminer/ws-server-wrapper-go/compare/v1.0.0...v1.1.0
[1.0.0]: https://github.com/bminer/ws-server-wrapper-go/releases/tag/v1.0.0
