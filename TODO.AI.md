# Future External Provider Changes

- [ ] [Datamuse's API page](https://datamuse.com/api/) says an API key becomes required on 2027-02-01. Before that date, confirm the provider policy and add an encrypted operator-configured key or replace the dependency; the current thesaurus client sends no key.

## Configuration and session-rule alignment

- [ ] Finish AI.md PART 5 legacy configuration migration: audit every `Legacy Keys` row against implementation and add missing mappings/conflict handling. In particular, import legacy `app_secrets` into the database only when rows are absent, migrate encrypted legacy DNS credentials without writing plaintext, preserve failed/conflicting inputs and `.bak` copies, and report degraded health as specified. Add coverage for any remaining rows.
- [ ] Add the required homepage contract to `IDEA.md` after its product content is approved, then render each declared homepage section and component. The current homepage uses the specified empty-content fallback because `IDEA.md` has no `### Homepage` section.
