# Audit Findings

Scope: implementation gaps against the current AI.md and IDEA.md requirements.

## Implemented and live-validated

- [x] Remote database drivers now have dialect-aware schema definitions and
  metadata introspection; `credit_name`, owner-token, scheduler, app-secret,
  and security-window migrations are implemented.
- [x] Init-only `DB_HOST`, `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD`,
  `DB_TYPE`, `DATABASE_DRIVER`, and `DB_TOKEN` handling is implemented.
- [x] MySQL/MariaDB server-version detection selects application timestamps
  below MySQL 8.0.28 and MariaDB 11.5.
- [x] PostgreSQL 17, MySQL 8.0.27, MariaDB 11.4.8, and SQL Server 2022 passed
  disposable live tests for legacy schema migration, config seed and trigger
  timestamps, mirror index preservation, incremental sync, encrypted secrets,
  journal replay during a live connection outage, conflict handling, full
  resync, and recovery audit events.
- [x] SQLite mirrors are enabled for remote drivers, journal degraded writes,
  replay in sequence, preserve secrets encrypted, and keep journaled data when
  cache reset or restored-cache replacement is attempted.
- [x] Mirror sync serializes writes, gates mutating HTTP requests with
  `503`/`Retry-After: 5`, audits conflicts and recovery, and sends the
  `database_recovered` notification.
- [x] The server maintenance tests assert `503`/`Retry-After`; live-engine
  tests close and restore each remote database while exercising journal writes,
  replay, and recovery audit events.
- [x] Routine mirror sync applies `updated_at` watermarks, replays changed rows,
  and prunes rows deleted from the remote table.
- [x] PostgreSQL, MySQL, and SQL Server `verify-ca` paths perform chain-only
  verification.
- [x] The homepage uses the IDEA.md tool-category definition, serves the same
  localized sections through HTML and the homepage API, and has translated
  content for every shipped locale.
- [x] HTTP content negotiation parses exact media ranges, ignores q=0 and
  malformed choices, and preserves the API/frontend priority rules; tests cover
  quality values, wildcards, parameters, aliases, and multiple Accept fields.
- [x] HTTP authority validation rejects empty and malformed Host values while
  accepting valid registered names, IPv4, IPv6 and IPvFuture literals; the
  RFC 9110 Allow/CORS tests cover GET/HEAD, POST, PATCH and DELETE route sets.
- [x] libSQL uses system trust by default; configured `ssl_ca` roots are added
  to the system pool, and `ssl_cert`/`ssl_key` are loaded as a client identity
  and routed only to that database host's HTTPS pipeline endpoint. Tests cover
  system trust defaults, configured CA verification, endpoint isolation,
  HTTP-to-HTTPS activation, and the `sslmode=disable` conflict.
- [x] Browser E2E covers replacement of a previous-build service worker across
  two loads, and service-worker navigation recovery after a 10-second server
  outage. It verifies the synthesized retry page's content, return link,
  10-second refresh and automatic successful reload without manual action.
- [x] The TLS post-quantum readiness test verifies that a hybrid-only client
  negotiates `X25519MLKEM768`, a classical-only client negotiates X25519, and
  the production server TLS config leaves `CurvePreferences` unset.
- [x] PART 16 now has a Go CSS/template conformance gate covering the allowed
  stylesheet set, cascade layers, token use, theme contrast, selectors, shared
  and project component classes, template accessibility and translations,
  JavaScript boundaries, and vendor inventory/page loading.
- [x] The server emits palette-backed runtime, Swagger, and GraphiQL theme CSS;
  configured accents are validated, invalid overrides are logged with source
  location, and generated stylesheet ETags handle weak tags, lists, and `*`.
- [x] Shared controls, page components, responsive discovery layouts, and
  print behavior use the PART 16 tokens and component rules. Password toggle
  helper text is translated in all eight shipped locales.

## Unresolved
- [ ] IDEA.md has the HTTP RFC set and HTTP/3 non-goal, but still needs the
  required normative-reference inventory and per-MUST conformance test or
  explicit non-goal mapping from AI.md PART 14.
- [ ] AI.md's earlier "Scheme without a request" paragraph says no learned
  scheme is retained, while its later URL-learning rule requires startup
  consumers to use the persisted scheme. The implementation follows the later
  rule; AI.md remains read-only without user confirmation.
- [ ] AI.md PART 10's earlier libSQL TLS paragraph says `ssl_ca` is undefined
  and ignored, while the later shared TLS rules explicitly apply `ssl_ca` to
  libSQL. The implementation follows the later shared rule and adds configured
  roots to system trust; AI.md remains read-only without user confirmation.
