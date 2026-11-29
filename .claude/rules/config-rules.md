# Configuration Rules (PART 5, 6, 12)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never treat the database as the source of truth for operator configuration; `server.yml` is authoritative.
- Never enable debug endpoints merely because the application is in development mode.
- Never trust forwarded proxy headers from an untrusted peer or evaluate trust after rewriting the original TCP peer address.
- Never leak clearnet host or contact details in responses served through Tor.
- Never run permanently as root without a documented project exception.
- Never place operational retry metadata such as `Retry-After` in the JSON body.

## CRITICAL - ALWAYS DO
- Resolve config, modes, environment overrides, defaults, and reload behavior according to PARTs 5, 6, and 12.
- Use the shared boolean parser for every boolean input and validate paths with the specified safe-path helpers.
- Read listener configuration before binding privileged sockets; do not open `secrets.yml` during the early peek.
- Persist the selected initial port so it remains stable across restarts.
- Drop Unix privileges after privileged setup unless an explicit exception applies.
- Use only the critical maintenance-mode triggers specified by the spec and return canonical errors with operational metadata in headers.

## Key Rules Summary
- Respect the documented precedence between flags, environment, configuration, and defaults.
- Restrict proxy-derived host, scheme, port, prefix, and client IP data to trusted proxies.
- Contact, privacy, cache, database, and runtime settings must use the canonical keys and fallback rules in AI.md.

For complete details, see AI.md PART 5, 6, 12
