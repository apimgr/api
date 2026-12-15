# Configuration Rules (PART 5, 6, 12)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never treat the database as the source of truth for operator configuration; `server.yml` is authoritative.
- Never enable debug endpoints merely because the application is in development mode.
- Never trust forwarded proxy headers from an untrusted peer or evaluate trust after rewriting the original TCP peer address.
- Never leak clearnet host or contact details in responses served through Tor.
- Never run permanently as root without a documented project exception.
- Never place operational retry metadata such as `Retry-After` in the JSON body.
- Never place settings outside the process identity/address keys under `server.*`; credentials belong in `secrets.yml`.
- Never let development mode implicitly enable debug diagnostics.

## CRITICAL - ALWAYS DO
- Resolve config, modes, environment overrides, defaults, and reload behavior according to PARTs 5, 6, and 12.
- Keep configuration in `server.yml`, byte-ordered `server.d/*.yml` overrides, and `secrets.yml`; flags and every-start variables have higher priority.
- Use the shared boolean parser for every boolean input and validate paths with the specified safe-path helpers.
- Read listener configuration before binding privileged sockets; do not open `secrets.yml` during the early peek.
- Persist the selected initial port so it remains stable across restarts.
- Drop Unix privileges after privileged setup unless an explicit exception applies.
- Use only the critical maintenance-mode triggers specified by the spec and return canonical errors with operational metadata in headers.

## Key Rules Summary
- Respect the documented precedence between flags, environment, configuration, and defaults.
- Keep `server.*` to identity/address keys; other settings use canonical top-level sections such as `db`, `log`, `debug`, `ssl`, `tor`, and `i2p`.
- Invalid configuration values fall through to lower layers with a warning; invalid connection URLs leave the server in database maintenance mode.
- The default port is a saved random 64xxx port outside application containers and port 80 inside them.
- Restrict proxy-derived host, scheme, port, prefix, and client IP data to trusted proxies.
- Contact, privacy, cache, database, and runtime settings must use the canonical keys and fallback rules in AI.md.

For complete details, see AI.md PART 5, 6, 12
