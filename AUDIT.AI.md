# Audit Findings

Scope: implementation gaps against the current AI.md and IDEA.md requirements.

## Implemented; live-engine validation remains

- [x] Remote database drivers now have dialect-aware schema definitions and
  metadata introspection; `credit_name`, owner-token, scheduler, app-secret,
  and security-window migrations are implemented.
- [x] Init-only `DB_HOST`, `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD`,
  `DB_TYPE`, `DATABASE_DRIVER`, and `DB_TOKEN` handling is implemented.
- [x] MySQL/MariaDB server-version detection selects application timestamps
  below MySQL 8.0.28 and MariaDB 11.5.
- [x] SQLite mirrors are enabled for remote drivers, journal degraded writes,
  replay in sequence, preserve secrets encrypted, and keep journaled data when
  cache reset or restored-cache replacement is attempted.
- [x] Mirror sync serializes writes, gates mutating HTTP requests with
  `503`/`Retry-After: 5`, audits conflicts and recovery, and sends the
  `database_recovered` notification.
- [x] Routine mirror sync applies `updated_at` watermarks, replays changed rows,
  and prunes rows deleted from the remote table.
- [x] PostgreSQL, MySQL, and SQL Server `verify-ca` paths perform chain-only
  verification.
- [x] The homepage uses the IDEA.md tool-category definition, serves the same
  localized sections through HTML and the homepage API, and has translated
  content for every shipped locale.

## Unresolved

- [ ] Generic remote index preservation and live-engine mirror journal,
  incremental-sync, conflict, and recovery validation remain incomplete.
- [ ] MySQL/MariaDB legacy timestamp fallback does not yet cover direct SQL in
  config-trigger DDL and initial seed statements.
- [ ] IDEA.md lacks the closed HTTP RFC set, normative-reference inventory,
  per-MUST conformance tests, and explicit non-goals required by AI.md PART 14.
- [ ] IDEA.md still lacks the required project page-route and scoped
  JavaScript inventories from AI.md PART 0.
- [ ] AI.md PART 3 says libSQL uses only the system trust store and does not
  support TLS files, while PART 12 says libSQL follows the client-certificate
  file behavior. The implementation currently rejects libSQL TLS file options.
- [ ] AI.md's earlier "Scheme without a request" paragraph says no learned
  scheme is retained, while its later URL-learning rule requires startup
  consumers to use the persisted scheme. The implementation follows the later
  rule; AI.md remains read-only without user confirmation.
