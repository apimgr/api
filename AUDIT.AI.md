# Audit Findings

Scope: implementation gaps against the latest AI.md updates in commits
`9f03a4a87cef` and `afef0c39ccb3`.

- [x] Fresh `security_reports` rows require `contact_enc`; key rotation handles legacy NULL values.
- [x] PGP metadata uses `security_pgp_key_metadata` with `id = 1`, migrates legacy metadata, and adopts an existing public key with no row.
- [ ] MSSQL `credit_name` upgrade to `NVARCHAR(200)` is missing; this checkout currently implements SQLite and libSQL database drivers only.
- [x] Trusted proxy configuration accepts only IP/CIDR entries and no longer resolves names.
- [x] `--maintenance config show` reports `DATABASE_DIR` in its environment group.
- [x] URL detection sample limits, trusted-proxy sampling, registrable base-domain lookup, and wildcard inference helpers are implemented.
- [x] `BuildStartupURL` resolves a request-independent URL from the current configuration and the startup banner omits unresolved origins.
- [x] Request, startup, and CORS URL resolution share the atomically published configuration, refreshed on config reload; startup URLs omit unresolved hosts.
- [x] `BuildStartupURL` consumes the persisted trusted-proxy scheme when URL learning and live reload are enabled; requests persist the validated scheme independently of the host sample threshold, as directed by the later URL-learning rule.
- [ ] AI.md's earlier "Scheme without a request" paragraph says no learned scheme is retained, contradicting the later rule that startup consumers read the persisted scheme. The implementation follows the later rule, added in commit `786c4719a0e0`.
- [x] GeoIP and blocklist freshness markers are per dataset/source; NVD staging uses rollback-safe data and marker replacement, and Trivy staging is cleaned.
- [ ] IDEA.md still lacks the required closed RFC set and per-requirement conformance/non-goal mapping.
- [ ] Init-only database environment handling does not yet support the full `DB_HOST`, `DB_PORT`, `DB_NAME`, `DB_USER`, and `DB_PASSWORD` separate-settings contract. The current configured database backends do not provide those driver implementations.
