# Backend Rules (PART 9, 10, 11, 31)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never expose secrets, private user data, internal host/path details, or stack traces in public responses or logs.
- Never compare tokens, passwords, signatures, or hashes with ordinary equality; use constant-time comparison.
- Never distinguish authentication failures in a way that leaks identity or credential state.
- Never concatenate user input into SQL, shell commands, or filesystem paths.
- Never use destructive schema changes or migration files where the idempotent schema approach is required.
- Never let Tor absence prevent server startup or use the system Tor daemon/default ports.

## CRITICAL - ALWAYS DO
- Use parameterized queries, bounded connection pools, and context timeouts for database work.
- Apply idempotent schema creation and additive column changes on startup.
- Return the canonical success/error envelopes and log internal details with request IDs server-side.
- Sanitize all public output using the defined allow-list/redaction pipeline and escape or sanitize user content.
- Keep audit events append-only and avoid logging credentials or private key material.
- Persist legacy owner-cookie migration deadlines in non-secret `server_state`; restarts or config changes never extend the deadline.
- Keep one-time legacy adoption backup-first and data-preserving; follow the driver's transactional or atomic table-swap requirements and validate row counts and foreign keys.
- Keep local logs canonical; remote Loki and syslog sinks are optional, asynchronous, bounded, and redact secrets before enqueueing.
- Keep the Loki metrics route read-only delivery status; back up referenced syslog TLS files and restore them to the same `config_dir/ssl` paths with the client key at `0600`.
- Run sensitive maintenance through the specified maintenance dispatcher and audit it.
- Keep overlay listeners, Tor/I2P state, and privacy behavior aligned with PART 31.

## Key Rules Summary
- Follow the data exposure tiers and security header requirements in PART 11.
- Encrypt stored secrets as specified and include required secrets in backups without logging them.
- Use Goldmark with raw HTML disabled and sanitize rendered Markdown/operator HTML before serving.

For complete details, see AI.md PART 9, 10, 11, 31
