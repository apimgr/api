# Future External Provider Changes

- [ ] [Datamuse's API page](https://datamuse.com/api/) says an API key becomes required on 2027-02-01. Before that date, confirm the provider policy and add an encrypted operator-configured key or replace the dependency; the current thesaurus client sends no key.

## Configuration and session-rule alignment

- [ ] Complete AI.md PART 5 config support: finish canonical-section mapping for every declared key, migrate all legacy keys in place with `.bak` copies and conflict handling, log winning layers, implement `--maintenance config show` with masked secrets, and document all canonical keys in `docs/configuration.md`.
- [ ] Add the required homepage contract to `IDEA.md` after its product content is approved, then render each declared homepage section and component. The current homepage uses the specified empty-content fallback because `IDEA.md` has no `### Homepage` section.
