# Local HTTP/2 server patches

This module is based on `golang.org/x/net v0.64.0`. Its upstream license is
in [LICENSE](LICENSE). The root `go.mod` replaces `golang.org/x/net` with this
copy so the project can use the patched HTTP/2 server while keeping the
upstream module's other packages.

The project changes are limited to `http2`:

- The deprecation markers on `ConfigureServer` and `Server` are removed because
  this fork deliberately retains that legacy server as the configured TLS
  implementation; the Go 1.27 standard server does not provide the required
  patched RFC 9113 behavior.
- The TLS server uses the legacy `x/net/http2` implementation through
  `http2.ConfigureServer`. The `http2.Transport` client continues to use the
  Go 1.27 `net/http.Transport` wrapper.
- DATA exceeding the connection receive window produces a connection-level
  `FLOW_CONTROL_ERROR`; DATA exceeding only a stream receive window produces
  a stream-level error.
- A malformed request that returns a stream error advances the highest client
  stream ID, so an in-flight reset for that closed stream does not turn into an
  idle-stream connection error.

When updating the upstream module, refresh this directory from the chosen
upstream version, reapply these server changes, and run the project's full
test and lint gates. Preserve any upstream security fixes and update this note
if the patch set changes.
