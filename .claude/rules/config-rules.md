# Configuration Rules (PART 5, 6, 12)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never treat the database as the source of truth for operator configuration; `server.yml`, `server.d/`, and `secrets.yml` are authoritative.
- Never enable debug endpoints merely because the application is in development mode.
- Never trust forwarded proxy headers from an untrusted peer or evaluate trust after rewriting the original TCP peer address.
- Never leak clearnet host or contact details in responses served through Tor.
- Never run permanently as root without a documented project exception.
- Never place operational retry metadata such as `Retry-After` in the JSON body.
- Never place non-identity settings under `server.*`; credentials belong in `secrets.yml`.
- Never let development mode implicitly enable debug diagnostics.
- Never move ordinary settings between `server.yml` and drop-ins, split the base file, or merge drop-ins together.
- Never write generated settings to `server.d/`; write each change to its supplying file, defaulting to `server.yml`.

## CRITICAL - ALWAYS DO
- Resolve config, modes, environment overrides, defaults, and reload behavior according to PARTs 5, 6, and 12.
- Keep configuration in `server.yml`, byte-ordered `server.d/*.yml` overrides, and `secrets.yml`; flags and every-start variables have higher priority.
- Rename legacy `server.yaml` and `yaml.d/` in place at startup when possible; if both drop-in directories exist, use `server.d/` and warn once.
- Keep file and directory permissions at `0600` and `0700`; reject unsafe files instead of silently loading them.
- Preserve comments and key order when updating one setting; use atomic replacement and a byte-for-byte `.bak` before legacy-key migration.
- Use the shared boolean parser for every boolean input and validate paths with the specified safe-path helpers.
- Read listener configuration before binding privileged sockets; do not open `secrets.yml` during the early peek.
- Give each multi-port raw protocol its own configured listener profile and include every profile in the early config peek.
- Ignore undeclared webhook transport keys with one unknown-key warning; custom transports must be declared in IDEA.md.
- Persist the selected initial port so it remains stable across restarts.
- Drop Unix privileges after privileged setup unless an explicit exception applies.
- Use only the critical maintenance-mode triggers specified by the spec and return canonical errors with operational metadata in headers.

## Key Rules Summary
- Respect the documented precedence between flags, environment, configuration, and defaults.
- Keep `server.*` to identity/address keys; other settings use canonical top-level sections such as `db`, `log`, `debug`, `ssl`, `tor`, and `i2p`.
- Apply legacy key renames in place, with the canonical destination taking precedence and documented conflict handling.
- Preserve differing legacy DNS credential aliases when no canonical value exists, degrade health with a reason code, and never replace unreadable `secrets.yml` with generated defaults.
- Validate legacy DNS providers and encrypted credential JSON before migration; merge only collision-free credentials, keep them encrypted at rest, and preserve failed source values with degraded health.
- Resolve mode and debug independently: `debug` mode defaults diagnostics on, explicit `--debug`/`DEBUG` wins, and development mode alone leaves debug endpoints off.
- Invalid configuration values fall through to lower layers with a warning; invalid connection URLs leave the server in database maintenance mode.
- The default port is a saved random 64xxx port outside application containers and port 80 inside them.
- Restrict proxy-derived host, scheme, port, prefix, and client IP data to trusted proxies.
- Contact, privacy, cache, database, and runtime settings must use the canonical keys and fallback rules in AI.md.

For complete details, see AI.md PART 5, 6, 12
