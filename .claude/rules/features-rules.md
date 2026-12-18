# Feature Rules (PART 17, 18, 19, 20, 21, 22)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never leave documented features as stubs, hardcoded placeholder responses, or silent no-ops.
- Never send notifications or email without the configured transport, validated destination, and appropriate error handling.
- Never treat GeoIP or external threat intelligence as a sole authorization/security decision.
- Never restore backups or apply updates without the required validation, integrity checks, and operator authorization.
- Never expose maintenance, scheduler, backup, or metrics internals through public surfaces unless AI.md explicitly permits it.

## CRITICAL - ALWAYS DO
- Implement feature behavior, defaults, configuration, failure handling, and operator visibility as specified in the matching PART.
- Keep scheduled work bounded, observable, cancellable, and safe to retry.
- Validate downloaded databases/artifacts and degrade gracefully where the specification requires it.
- Encrypt or protect backups and update artifacts according to the security requirements.
- Verify a restore archive before changing live files; use `{project_name}.new.version` only to select the official update digest and remove it on every completion path.
- Forward remote logs asynchronously through bounded per-sink queues, with debug forwarding disabled independently for each sink by default.
- Keep `GET /server/metrics/loki` as an authenticated delivery-status response that never exposes log streams or raw failure details.
- Use `auto-generated` for notification/system mail, `auto-replied` for a direct answer to received email, and RFC-specific DSN/MDN headers.
- Document enabled features and their operational controls in the current docs.
- Use the full SMTP configuration keys `notify.email.smtp_host`, `smtp_port`, `smtp_username`, `smtp_password`, `smtp_tls`, `from_name`, and `from_email`; nested SMTP names exist only as Email settings API fields.

## Key Rules Summary
- PART 17 covers email and notifications; PART 18 scheduler; PART 19 GeoIP; PART 20 metrics; PART 21 backup/restore; PART 22 update behavior.
- Feature settings belong in the canonical configuration and must not silently create alternate configuration sources.

For complete details, see AI.md PART 17, 18, 19, 20, 21, 22
