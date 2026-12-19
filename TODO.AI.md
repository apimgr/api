# Future External Provider Changes

- [ ] [Datamuse's API page](https://datamuse.com/api/) says an API key becomes required on 2027-02-01. Before that date, confirm the provider policy and add an encrypted operator-configured key or replace the dependency; the current thesaurus client sends no key.

## Owner follow-ups

- [ ] docs host not configured: enable Read the Docs or GitHub Pages and verify its URL answers before adding the README badge and published documentation links.
- [ ] Finish and validate all legacy schema/data migrations for PostgreSQL, MySQL/MariaDB, and SQL Server against each supported engine, including timestamp and version-sensitive DDL behavior.
- [ ] Finish and validate SQLite mirror recovery on every remote engine: preserve remote indexes; live-validate watermark-based incremental sync, encrypted `app_secrets` across write/replay, full-sync `503`/`Retry-After`, recovery notification/audit, conflicts, and journal retention.
- [ ] Complete and live-validate MySQL/MariaDB application-time fallback on versions before 8.0.28 and 11.5, including config-trigger and seed SQL; resolve the AI.md conflict over libSQL TLS file support.
- [ ] Complete the HTTP RFC closure in `IDEA.md` (each RFC's updates, obsoletes, and required normative references); map every MUST clause group to a conformance test or a specific non-goal as required by AI.md PART 14.
- [ ] Ask before changing the contradictory URL-scheme wording in AI.md; until then, retain the later persisted-scheme behavior and track the contradiction in `AUDIT.AI.md`.
